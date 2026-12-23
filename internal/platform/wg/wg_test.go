package wg

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/platform/netlink"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

const (
	fakeFamily = 34
	fakeIndex  = 7
)

// t0 is the fake kernel's time.
var t0 = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

// fakeKernel holds one interface. It answers reads as the kernel does, and
// takes down each change it is sent as a line. Of the changes it makes only
// those of addresses.
type fakeKernel struct {
	t       *testing.T
	kind    string // of the interface; "" is none
	d       Device
	split   int              // how many peers one message of a dump holds; 0 is all
	gone    string           // what finds the interface gone: "read", "route" or "delete"
	fail    map[string]error // the errors of changes, by the first word of their line
	sent    []string
	longest int      // the bytes of the longest request
	asked   []uint16 // the generic netlink families it was sent requests for
}

func (f *fakeKernel) kernel() kernel {
	return kernel{request: f.request, now: func() time.Time { return t0 }, addresses: func() ([]netstat.Address, error) {
		out := []netstat.Address{{Iface: "eth0", Prefix: netip.MustParsePrefix("203.0.113.7/24")}}
		for _, a := range f.d.Addresses {
			out = append(out, netstat.Address{Iface: f.d.Name, Prefix: a})
		}
		return out, nil
	}}
}

func (f *fakeKernel) request(protocol int, typ, flags uint16, body []byte) ([][]byte, error) {
	f.t.Helper()
	f.longest = max(f.longest, len(body))
	if protocol == unix.NETLINK_GENERIC {
		f.asked = append(f.asked, typ)
		if typ == unix.GENL_ID_CTRL {
			return [][]byte{append([]byte{1, 2, 0, 0}, netlink.Attr(unix.CTRL_ATTR_FAMILY_ID, u16(fakeFamily))...)}, nil
		}
		if typ != fakeFamily || body[1] != unix.WG_GENL_VERSION {
			f.t.Fatalf("message to family %d with version %d", typ, body[1])
		}
		if body[0] == unix.WG_CMD_GET_DEVICE {
			if flags != unix.NLM_F_DUMP {
				f.t.Errorf("the interface is read with flags %#x, want a dump", flags)
			}
			if f.gone == "read" {
				return nil, unix.ENODEV
			}
			return encode(f.d, f.split), nil
		}
		return nil, f.change(flags, f.setDevice(body))
	}
	switch typ {
	case unix.RTM_GETLINK:
		if f.kind == "" {
			if flags&unix.NLM_F_DUMP != 0 {
				return nil, nil
			}
			return nil, unix.ENODEV
		}
		var up uint32
		if f.d.Up {
			up = unix.IFF_UP
		}
		return [][]byte{slices.Concat(ifinfo(fakeIndex, up|unix.IFF_NOARP, 0), netlink.Attr(unix.IFLA_IFNAME, str(f.d.Name)), netlink.Attr(unix.IFLA_MTU, u32(uint32(f.d.MTU))), //nolint:gosec // G115: an MTU is a small number
			netlink.Nest(unix.IFLA_LINKINFO, netlink.Attr(unix.IFLA_INFO_KIND, str(f.kind))))}, nil
	case unix.RTM_NEWLINK:
		l, err := parseLink(body)
		if err != nil {
			f.t.Fatal(err)
		}
		if l.index == 0 {
			if flags != unix.NLM_F_ACK|unix.NLM_F_CREATE|unix.NLM_F_EXCL {
				f.t.Errorf("the interface is created with flags %#x", flags)
			}
			f.kind, f.d = l.kind, Device{Name: l.name, MTU: l.mtu}
			return nil, f.change(flags, fmt.Sprintf("create %s %s mtu %d", l.kind, l.name, l.mtu))
		}
		return nil, f.change(flags, fmt.Sprintf("link %d up %t of %#x mtu %d", l.index, l.up, binary.NativeEndian.Uint32(body[12:]), l.mtu))
	case unix.RTM_DELLINK:
		if f.gone == "delete" {
			return nil, unix.ENODEV
		}
		return nil, f.change(flags, fmt.Sprintf("delete %d", binary.NativeEndian.Uint32(body[4:])))
	case unix.RTM_GETROUTE:
		return f.route(body)
	case unix.RTM_NEWADDR, unix.RTM_DELADDR:
		verb := "address"
		if typ == unix.RTM_DELADDR {
			verb = "drop"
		} else if flags != unix.NLM_F_ACK|unix.NLM_F_CREATE|unix.NLM_F_REPLACE {
			f.t.Errorf("the address is given with flags %#x", flags)
		}
		var a netip.Addr
		if err := netlink.Walk(body[unix.SizeofIfAddrmsg:], func(_ uint16, v []byte) error { a, _ = netip.AddrFromSlice(v); return nil }); err != nil {
			f.t.Fatal(err)
		}
		p := netip.PrefixFrom(a, int(body[1]))
		if err := f.change(flags, fmt.Sprintf("%s %s on %d", verb, p, binary.NativeEndian.Uint32(body[4:]))); err != nil {
			return nil, err
		}
		if typ == unix.RTM_DELADDR {
			return nil, f.drop(p)
		}
		f.d.Addresses = append(f.d.Addresses, p)
		return nil, nil
	}
	f.t.Fatalf("request of type %d", typ)
	return nil, nil
}

// route answers the lookup of a route over the interface alone.
func (f *fakeKernel) route(body []byte) ([][]byte, error) {
	var to netip.Addr
	var over uint32
	if err := netlink.Walk(body[unix.SizeofRtMsg:], func(typ uint16, v []byte) error {
		switch typ {
		case unix.RTA_DST:
			to, _ = netip.AddrFromSlice(v)
		case unix.RTA_OIF:
			over = binary.NativeEndian.Uint32(v)
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	if body[0] != unix.AF_INET || body[1] != 32 || binary.NativeEndian.Uint32(body[8:]) != unix.RTM_F_FIB_MATCH || !to.Is4() || over != fakeIndex {
		f.t.Errorf("lookup %x of a route to %s over %d", body[:unix.SizeofRtMsg], to, over)
	}
	switch in := func(p netip.Prefix) bool { return p.Contains(to) && p.Addr() != to }; {
	case f.gone == "route":
		return nil, unix.ENODEV
	case !f.d.Up:
		return nil, unix.ENETUNREACH
	case !slices.ContainsFunc(f.d.Addresses, in) || slices.ContainsFunc(f.d.Unrouted, in):
		return nil, unix.EHOSTUNREACH
	}
	return [][]byte{make([]byte, unix.SizeofRtMsg)}, nil
}

// drop takes an address away, and with the first one of a network the others,
// as the kernel does unless a sysctl tells it to keep them.
func (f *fakeKernel) drop(p netip.Prefix) error {
	i := slices.Index(f.d.Addresses, p)
	if i < 0 {
		return unix.EADDRNOTAVAIL
	}
	same := func(a netip.Prefix) bool { return a.Masked() == p.Masked() }
	first := slices.IndexFunc(f.d.Addresses, same) == i
	f.d.Addresses = slices.DeleteFunc(slices.Clone(f.d.Addresses), func(a netip.Prefix) bool { return a == p || first && same(a) })
	return nil
}

// change takes down a line, which may stand for several.
func (f *fakeKernel) change(flags uint16, line string) error {
	if flags&unix.NLM_F_ACK == 0 {
		f.t.Errorf("%q is sent without asking for an answer", line)
	}
	f.sent = append(f.sent, strings.Split(line, "\n")...)
	verb, _, _ := strings.Cut(line, " ")
	return f.fail[verb]
}

// setDevice says a message that changes key, port and peers in lines.
func (f *fakeKernel) setDevice(m []byte) string {
	line := "set"
	var peers []string
	if err := walkGenl(m, func(typ uint16, v []byte) error {
		switch typ {
		case unix.WGDEVICE_A_IFINDEX:
			line += fmt.Sprintf(" %d", binary.NativeEndian.Uint32(v))
		case unix.WGDEVICE_A_PRIVATE_KEY:
			line += " key"
		case unix.WGDEVICE_A_LISTEN_PORT:
			line += fmt.Sprintf(" port %d", binary.NativeEndian.Uint16(v))
		case unix.WGDEVICE_A_PEERS:
			return netlink.Walk(v, func(_ uint16, v []byte) error {
				p, err := parsePeer(v)
				if err != nil {
					return err
				}
				var flags uint32
				preshared := ""
				if err := netlink.Walk(v, func(typ uint16, v []byte) error {
					switch typ {
					case unix.WGPEER_A_FLAGS:
						flags = binary.NativeEndian.Uint32(v)
					case unix.WGPEER_A_PRESHARED_KEY:
						preshared = fmt.Sprintf(" preshared key %x", v)
						if len(v) == len(Key{}) && !p.Preshared {
							preshared = " without a preshared key"
						}
					}
					return nil
				}); err != nil {
					return err
				}
				if flags == unix.WGPEER_F_REMOVE_ME {
					peers = append(peers, "- "+name(p.PublicKey))
					return nil
				}
				if flags != unix.WGPEER_F_REPLACE_ALLOWEDIPS {
					f.t.Errorf("a peer is sent with flags %#x", flags)
				}
				s := fmt.Sprintf("+ %s %v keepalive %d%s", name(p.PublicKey), p.Allowed, p.Keepalive, preshared)
				if p.Endpoint.IsValid() {
					s += " at " + p.Endpoint.String()
				}
				peers = append(peers, s)
				return nil
			})
		default:
			f.t.Errorf("attribute %d in a change", typ)
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	return strings.Join(append([]string{line}, peers...), "\n")
}

// name of a key made by peerKey.
func name(k Key) string { return string(k[:1]) }

func peerKey(name byte) Key { return Key{name, 1} }

// encode writes d as the kernel does, with at most split peers in a message.
func encode(d Device, split int) [][]byte {
	var peers [][]byte
	for _, p := range d.Peers {
		preshared := make([]byte, 32)
		if p.Preshared {
			preshared[31] = 1
		}
		attrs := [][]byte{netlink.Attr(unix.WGPEER_A_PUBLIC_KEY, p.PublicKey[:]), netlink.Attr(unix.WGPEER_A_PRESHARED_KEY, preshared),
			netlink.Attr(unix.WGPEER_A_LAST_HANDSHAKE_TIME, make([]byte, 16)), netlink.Attr(unix.WGPEER_A_PERSISTENT_KEEPALIVE_INTERVAL, u16(p.Keepalive)),
			netlink.Attr(unix.WGPEER_A_TX_BYTES, binary.NativeEndian.AppendUint64(nil, p.TX)), netlink.Attr(unix.WGPEER_A_RX_BYTES, binary.NativeEndian.AppendUint64(nil, p.RX))}
		if !p.Handshake.IsZero() {
			at := binary.NativeEndian.AppendUint64(binary.NativeEndian.AppendUint64(nil, uint64(p.Handshake.Unix())), uint64(p.Handshake.Nanosecond())) //nolint:gosec // G115: a time after 1970
			attrs = append(attrs, netlink.Attr(unix.WGPEER_A_LAST_HANDSHAKE_TIME, at))
		}
		if p.Endpoint.IsValid() {
			attrs = append(attrs, netlink.Attr(unix.WGPEER_A_ENDPOINT, sockaddr(p.Endpoint)))
		}
		var allowed [][]byte
		for _, a := range p.Allowed {
			allowed = append(allowed, netlink.Nest(0, netlink.Attr(unix.WGALLOWEDIP_A_FAMILY, u16(uint16(family(a.Addr())))),
				netlink.Attr(unix.WGALLOWEDIP_A_IPADDR, a.Addr().AsSlice()), netlink.Attr(unix.WGALLOWEDIP_A_CIDR_MASK, []byte{uint8(a.Bits())}))) //nolint:gosec // G115: a prefix has at most 128 bits
		}
		if len(allowed) > 0 {
			attrs = append(attrs, netlink.Nest(unix.WGPEER_A_ALLOWEDIPS, allowed...))
		}
		peers = append(peers, netlink.Nest(0, attrs...))
	}
	head := []byte{unix.WG_CMD_GET_DEVICE, unix.WG_GENL_VERSION, 0, 0}
	first := slices.Concat(head, netlink.Attr(unix.WGDEVICE_A_LISTEN_PORT, u16(d.Port)), netlink.Attr(unix.WGDEVICE_A_FWMARK, u32(0)),
		netlink.Attr(unix.WGDEVICE_A_IFINDEX, u32(fakeIndex)), netlink.Attr(unix.WGDEVICE_A_IFNAME, str(d.Name)))
	if d.PublicKey != (Key{}) {
		first = slices.Concat(first, netlink.Attr(unix.WGDEVICE_A_PRIVATE_KEY, slices.Repeat([]byte{0xee}, 32)), netlink.Attr(unix.WGDEVICE_A_PUBLIC_KEY, d.PublicKey[:]))
	}
	if split == 0 {
		split = max(len(peers), 1)
	}
	var msgs [][]byte
	for chunk := range slices.Chunk(peers, split) {
		msgs = append(msgs, append(slices.Clone(head), netlink.Nest(unix.WGDEVICE_A_PEERS, chunk...)...))
	}
	if len(msgs) == 0 {
		return [][]byte{first}
	}
	msgs[0] = append(first, msgs[0][len(head):]...)
	return msgs
}

func prefixes(s ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, p := range s {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

func addrPort(s string) netip.AddrPort {
	if s == "" {
		return netip.AddrPort{}
	}
	return netip.MustParseAddrPort(s)
}

// office is an interface with the peers A and B, and an address of it alone.
func office(t *testing.T) Config {
	t.Helper()
	private, err := NewPrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	return Config{Name: "wg-office", Address: netip.MustParsePrefix("10.83.7.1/24"), MTU: 1420, Port: 51820, PrivateKey: private, Peers: []Peer{
		{PublicKey: peerKey('A'), Endpoint: addrPort("203.0.113.9:51820"), Keepalive: 25, Allowed: prefixes("10.83.7.2/32")},
		{PublicKey: peerKey('B'), Endpoint: addrPort("[2001:db8::3]:51820"), Keepalive: 25, Allowed: prefixes("10.83.7.3/32")},
	}}
}

// as is the interface c as the kernel has it once its peers are connected.
func as(t *testing.T, c Config) Device {
	t.Helper()
	d := Device{Name: c.Name, PublicKey: public(t, c.PrivateKey), Port: c.Port, MTU: c.MTU, Up: true, Addresses: []netip.Prefix{c.Address}}
	for _, p := range c.Peers {
		p.Allowed, p.Handshake, p.RX, p.TX = slices.Clone(p.Allowed), t0.Add(-time.Minute), 1036, 1240
		d.Peers = append(d.Peers, p)
	}
	return d
}

func check(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: sent\n  %s\nwant\n  %s", what, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

// TestApplyCreates: a new interface gets key, port and peers in one message
// before it has an address and comes up.
func TestApplyCreates(t *testing.T) {
	f := &fakeKernel{t: t}
	c := office(t)
	if changed, err := f.kernel().apply(c); err != nil || !changed {
		t.Fatalf("apply = %t, %v", changed, err)
	}
	check(t, "a new interface", f.sent, []string{
		"create wireguard wg-office mtu 1420",
		"set 7 key port 51820", "+ A [10.83.7.2/32] keepalive 25 at 203.0.113.9:51820", "+ B [10.83.7.3/32] keepalive 25 at [2001:db8::3]:51820",
		"address 10.83.7.1/24 on 7",
		"link 7 up true of 0x1 mtu 1420",
	})
}

// TestApplyNothing: a configuration that the kernel already holds is not sent
// again, wherever its peers have moved meanwhile and in whatever order it
// lists them.
func TestApplyNothing(t *testing.T) {
	c := office(t)
	c.Peers[0].Allowed = prefixes("10.83.7.2/32", "10.90.0.0/16")
	d := as(t, c)
	slices.Reverse(d.Peers[0].Allowed)
	slices.Reverse(d.Peers)
	d.Peers[0].Endpoint = addrPort("198.51.100.4:50497")
	d.Addresses = append(d.Addresses, netip.MustParsePrefix("fd12::1/64"))
	f := &fakeKernel{t: t, kind: kind, d: d}
	if changed, err := f.kernel().apply(c); err != nil || changed || len(f.sent) != 0 {
		t.Errorf("apply = %t, %v, sent %q; want nothing sent", changed, err, f.sent)
	}
	if s := Difference(c, d); s != "" {
		t.Errorf("Difference = %q, want none", s)
	}
}

// TestApplyKeepsLearntAddress: only a peer that is new, has a new wanted
// address or keeps silent is told where the other end should be.
func TestApplyKeepsLearntAddress(t *testing.T) {
	const wanted, elsewhere = "203.0.113.9:51820", "198.51.100.4:50497"
	for _, tt := range []struct {
		name       string
		want, have string
		handshake  time.Time
		changed    bool
		sent       bool
	}{
		{"connected elsewhere", wanted, elsewhere, t0.Add(-2 * time.Minute), false, false},
		{"connected elsewhere, its wanted address is new", wanted, elsewhere, t0.Add(-2 * time.Minute), true, true},
		{"connected there, its wanted address is new", wanted, wanted, t0.Add(-2 * time.Minute), true, false},
		{"silent for three minutes, looked for elsewhere", wanted, elsewhere, t0.Add(-181 * time.Second), false, true},
		{"silent, looked for there", wanted, wanted, t0.Add(-time.Hour), false, false},
		{"never heard from, looked for elsewhere", wanted, elsewhere, time.Time{}, false, true},
		{"never heard from, looked for nowhere", wanted, "", time.Time{}, false, true},
		{"silent, and nobody knows where it is", "", elsewhere, time.Time{}, false, false},
		{"heard from before the clock was set back an hour", wanted, elsewhere, t0.Add(time.Hour), false, true},
	} {
		c := office(t)
		c.Peers = c.Peers[:1]
		c.Peers[0].Endpoint = addrPort(tt.want)
		if tt.changed {
			c.Changed = map[Key]bool{peerKey('A'): true}
		}
		d := as(t, c)
		d.Peers[0].Endpoint, d.Peers[0].Handshake = addrPort(tt.have), tt.handshake
		f := &fakeKernel{t: t, kind: kind, d: d}
		changed, err := f.kernel().apply(c)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
		}
		var want []string
		if tt.sent {
			want = []string{"set 7", "+ A [10.83.7.2/32] keepalive 25 at " + tt.want}
		}
		check(t, tt.name, f.sent, want)
		if changed != tt.sent {
			t.Errorf("%s: changed = %t", tt.name, changed)
		}
	}

	// Another setting of a connected peer is sent without its address.
	c := office(t)
	d := as(t, c)
	d.Peers[0].Endpoint, d.Peers[0].Keepalive = addrPort(elsewhere), 0
	f := &fakeKernel{t: t, kind: kind, d: d}
	if _, err := f.kernel().apply(c); err != nil {
		t.Fatal(err)
	}
	check(t, "a connected peer with another keepalive", f.sent, []string{"set 7", "+ A [10.83.7.2/32] keepalive 25"})
}

// TestApplySendsWhatDiffers changes one thing at a time, and holds Difference
// to what is sent.
func TestApplySendsWhatDiffers(t *testing.T) {
	for _, tt := range []struct {
		name       string
		change     func(d *Device)
		sent       []string
		difference string
	}{
		{"key", func(d *Device) { d.PublicKey = peerKey('X') }, []string{"set 7 key"}, "it uses another key"},
		{"no key", func(d *Device) { d.PublicKey = Key{} }, []string{"set 7 key"}, "it uses another key"},
		{"port", func(d *Device) { d.Port = 51900 }, []string{"set 7 port 51820"}, "it listens on port 51900 instead of 51820"},
		{"MTU", func(d *Device) { d.MTU = 1380 }, []string{"link 7 up true of 0x1 mtu 1420"}, "its MTU is 1380 instead of 1420"},
		{"down", func(d *Device) { d.Up = false }, []string{"link 7 up true of 0x1 mtu 1420"}, "it is down"},
		{"no address", func(d *Device) { d.Addresses = nil }, []string{"address 10.83.7.1/24 on 7"}, "it does not have the address 10.83.7.1/24"},
		{"another address", func(d *Device) { d.Addresses = prefixes("10.83.7.9/24") }, []string{"drop 10.83.7.9/24 on 7", "address 10.83.7.1/24 on 7"},
			"it does not have the address 10.83.7.1/24; it also has the address 10.83.7.9/24"},
		// The second one goes with the first, and the kernel says that it is not
		// there.
		{"two other addresses", func(d *Device) { d.Addresses = prefixes("10.83.7.7/24", "10.83.7.8/24") },
			[]string{"drop 10.83.7.7/24 on 7", "drop 10.83.7.8/24 on 7", "address 10.83.7.1/24 on 7"},
			"it does not have the address 10.83.7.1/24; it also has the address 10.83.7.7/24; it also has the address 10.83.7.8/24"},
		{"one address too many", func(d *Device) { d.Addresses = prefixes("10.83.7.9/24", "10.83.7.1/24") }, []string{"drop 10.83.7.9/24 on 7", "address 10.83.7.1/24 on 7"},
			"it also has the address 10.83.7.9/24"},
		{"no route", func(d *Device) { d.Unrouted = d.Addresses }, []string{"drop 10.83.7.1/24 on 7", "address 10.83.7.1/24 on 7"}, "it has no route to 10.83.7.0/24"},
		{"a peer missing", func(d *Device) { d.Peers = d.Peers[1:] }, []string{"set 7", "+ A [10.83.7.2/32] keepalive 25 at 203.0.113.9:51820"},
			"it does not have the peer 10.83.7.2"},
		{"a peer too many", func(d *Device) {
			d.Peers = append(d.Peers, Peer{PublicKey: peerKey('C'), Allowed: prefixes("10.83.7.4/32")})
		}, []string{"set 7", "- C"}, "it also has the peer 10.83.7.4"},
		// The kernel gives an address to one peer only: were C removed after A
		// got its address back, A would lose it.
		{"an address at another peer", func(d *Device) {
			d.Peers[0].Allowed = nil
			d.Peers = append(d.Peers, Peer{PublicKey: peerKey('C'), Allowed: prefixes("10.83.7.2/32")})
		}, []string{"set 7", "- C", "+ A [10.83.7.2/32] keepalive 25"}, "it has other settings for the peer 10.83.7.2; it also has the peer 10.83.7.2"},
		{"a peer with more addresses", func(d *Device) { d.Peers[1].Allowed = prefixes("10.83.7.3/32", "0.0.0.0/0") }, []string{"set 7", "+ B [10.83.7.3/32] keepalive 25"},
			"it has other settings for the peer 10.83.7.3"},
		{"a peer with a preshared key", func(d *Device) { d.Peers[1].Preshared = true }, []string{"set 7", "+ B [10.83.7.3/32] keepalive 25 without a preshared key"},
			"it has other settings for the peer 10.83.7.3"},
	} {
		c := office(t)
		d := as(t, c)
		tt.change(&d)
		f := &fakeKernel{t: t, kind: kind, d: d}
		if changed, err := f.kernel().apply(c); err != nil || !changed {
			t.Errorf("%s: apply = %t, %v", tt.name, changed, err)
		}
		if !slices.Contains(f.d.Addresses, c.Address) {
			t.Errorf("%s: the interface is left with the addresses %v", tt.name, f.d.Addresses)
		}
		check(t, tt.name, f.sent, tt.sent)
		if got := Difference(c, d); got != tt.difference {
			t.Errorf("%s: Difference = %q, want %q", tt.name, got, tt.difference)
		}
	}
}

// TestApplyManyPeers: a list of peers that is too long for one message goes in
// several, those to take away still first.
func TestApplyManyPeers(t *testing.T) {
	const n = 3000
	numbered := func(name byte, i int) Key { return Key{name, byte(i), byte(i >> 8)} } //nolint:gosec // G115: the two lower bytes
	c := office(t)
	c.Peers = nil
	d := as(t, c)
	for i := range n {
		c.Peers = append(c.Peers, Peer{PublicKey: numbered('W', i), Endpoint: addrPort("[2001:db8::3]:51820"), Keepalive: 25, Allowed: prefixes("10.83.7.2/32")})
		d.Peers = append(d.Peers, Peer{PublicKey: numbered('X', i)})
	}
	f := &fakeKernel{t: t, kind: kind, d: d, split: 100}
	if changed, err := f.kernel().apply(c); err != nil || !changed {
		t.Fatalf("apply = %t, %v", changed, err)
	}
	var signs string
	for _, line := range f.sent {
		if line != "set 7" {
			signs += line[:1]
		}
	}
	if want := strings.Repeat("-", n) + strings.Repeat("+", n); signs != want {
		t.Errorf("%d peers sent in the order %.20s…, want %d to take away and then as many to add", len(signs), signs, n)
	}
	if f.longest > 1<<15 {
		t.Errorf("a message of %d bytes, which leaves little room below the 64 KiB of an attribute", f.longest)
	}
}

// TestDifferenceNamesPeers: at most three peers are named, however many there
// are.
func TestDifferenceNamesPeers(t *testing.T) {
	for n, want := range map[int]string{
		1: "it does not have the peer 10.83.7.2",
		2: "it does not have the peers 10.83.7.2 and 10.83.7.3",
		3: "it does not have the peers 10.83.7.2, 10.83.7.3 and 10.83.7.4",
		4: "it does not have the peers 10.83.7.2, 10.83.7.3, 10.83.7.4 and 1 more",
		9: "it does not have the peers 10.83.7.2, 10.83.7.3, 10.83.7.4 and 6 more",
	} {
		c := office(t)
		c.Peers = nil
		for i := range n {
			c.Peers = append(c.Peers, Peer{PublicKey: peerKey(byte('A' + i)), Allowed: prefixes(fmt.Sprintf("10.83.7.%d/32", i+2))})
		}
		d := as(t, c)
		d.Peers = nil
		if got := Difference(c, d); got != want {
			t.Errorf("Difference = %q, want %q", got, want)
		}
	}
	c := office(t)
	c.Peers = nil
	d := as(t, c)
	d.Peers = []Peer{{PublicKey: peerKey('X')}, {PublicKey: peerKey('Y'), Allowed: prefixes("192.168.4.0/24")}}
	if got, want := Difference(c, d), "it also has the peers without an address and 192.168.4.0/24"; got != want {
		t.Errorf("Difference = %q, want %q", got, want)
	}
}

// TestApplyFails: an error names the step and its reason, and what was sent
// before it counts as a change.
func TestApplyFails(t *testing.T) {
	for _, tt := range []struct {
		verb    string
		errno   error
		changed bool
		want    error
	}{
		{"create", unix.EOPNOTSUPP, false, ErrUnsupported},
		{"create", unix.EPERM, false, unix.EPERM},
		{"set", unix.EINVAL, true, unix.EINVAL},
		{"address", unix.EINVAL, true, unix.EINVAL},
		{"link", unix.EADDRINUSE, true, unix.EADDRINUSE},
	} {
		f := &fakeKernel{t: t, fail: map[string]error{tt.verb: tt.errno}}
		c := office(t)
		changed, err := f.kernel().apply(c)
		if changed != tt.changed || !errors.Is(err, tt.want) || strings.Contains(fmt.Sprint(err), c.PrivateKey.Text()) {
			t.Errorf("%s fails with %v: apply = %t, %v; want %t and %v", tt.verb, tt.errno, changed, err, tt.changed, tt.want)
		}
	}
	// A taken port shows at once on an interface that is up.
	c := office(t)
	d := as(t, c)
	d.Port = 51900
	f := &fakeKernel{t: t, kind: kind, d: d, fail: map[string]error{"set": unix.EADDRINUSE}}
	if changed, err := f.kernel().apply(c); !changed || !errors.Is(err, unix.EADDRINUSE) {
		t.Errorf("a taken port = %t, %v", changed, err)
	}
}

// TestForeign: an interface of another kind is neither read nor changed, and
// WireGuard's messages are not asked for on its account, which would load the
// module.
func TestForeign(t *testing.T) {
	f := &fakeKernel{t: t, kind: "dummy", d: Device{Name: "wg-office", MTU: 1500, Up: true}}
	k := f.kernel()
	if changed, err := k.apply(office(t)); changed || !errors.Is(err, ErrForeign) {
		t.Errorf("apply = %t, %v; want ErrForeign", changed, err)
	}
	if err := k.remove("wg-office"); !errors.Is(err, ErrForeign) {
		t.Errorf("remove = %v, want ErrForeign", err)
	}
	if names, err := k.list(); err != nil || len(names) != 0 {
		t.Errorf("list = %q, %v; want none of another kind", names, err)
	}
	if len(f.sent) != 0 || len(f.asked) != 0 {
		t.Errorf("sent %q and asked the families %d, want nothing", f.sent, f.asked)
	}
	// The kernel finds an interface by an alternative name as well.
	f = &fakeKernel{t: t, kind: kind, d: Device{Name: "wg0", MTU: 1420, Up: true}}
	k = f.kernel()
	if changed, err := k.apply(office(t)); changed || !errors.Is(err, ErrForeign) {
		t.Errorf("apply to an interface that has the name beside its own = %t, %v; want ErrForeign", changed, err)
	}
	if err := k.remove("wg-office"); !errors.Is(err, ErrForeign) || len(f.sent) != 0 {
		t.Errorf("remove = %v, sent %q; want ErrForeign and nothing", err, f.sent)
	}
	f = &fakeKernel{t: t}
	k = f.kernel()
	if _, err := k.read("wg-office"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no interface: %v, want ErrNotFound", err)
	}
	if names, err := k.list(); err != nil || len(names) != 0 {
		t.Errorf("no interface: list = %q, %v", names, err)
	}
	if err := k.remove("wg-office"); err != nil || len(f.sent) != 0 || len(f.asked) != 0 {
		t.Errorf("no interface: remove = %v, sent %q and asked the families %d, want nothing", err, f.sent, f.asked)
	}
}

// TestGoneMeanwhile: an interface that goes away after it was found is one that
// is not there.
func TestGoneMeanwhile(t *testing.T) {
	for _, at := range []string{"read", "route"} {
		f := &fakeKernel{t: t, kind: kind, d: as(t, office(t)), gone: at}
		if d, err := f.kernel().read("wg-office"); !errors.Is(err, ErrNotFound) || d.Name != "" {
			t.Errorf("gone at the %s: %+v, %v; want ErrNotFound", at, d, err)
		}
	}
	f := &fakeKernel{t: t, kind: kind, d: as(t, office(t)), gone: "delete"}
	if err := f.kernel().remove("wg-office"); err != nil {
		t.Errorf("gone at the removal: %v, want no error", err)
	}
}

func TestRemove(t *testing.T) {
	f := &fakeKernel{t: t, kind: kind, d: as(t, office(t))}
	if err := f.kernel().remove("wg-office"); err != nil {
		t.Fatal(err)
	}
	check(t, "remove", f.sent, []string{"delete 7"})
}

// TestReadDevice reads an interface that arrives in pieces: one peer to a
// message, and the addresses of one peer in two.
// TestCut: a cut sends the peers to drop and nothing else, whatever else is not
// as it should be.
func TestCut(t *testing.T) {
	d := as(t, office(t))
	d.Up, d.Port, d.Addresses = false, 1, nil
	f := &fakeKernel{t: t, kind: kind, d: d}
	if err := f.kernel().cut("wg-office", []Key{d.Peers[1].PublicKey, peerKey('x')}); err != nil {
		t.Fatal(err)
	}
	check(t, "a cut", f.sent, []string{"set 7", "- B", "- x"})
	f = &fakeKernel{t: t}
	if err := f.kernel().cut("wg-office", []Key{peerKey('x')}); !errors.Is(err, ErrNotFound) || len(f.asked) != 0 {
		t.Errorf("no interface: %v, want ErrNotFound", err)
	}
}

func TestReadDevice(t *testing.T) {
	c := office(t)
	want := as(t, c)
	want.Peers[0].Allowed = prefixes("10.83.7.2/32", "fd12::2/128")
	want.Peers[1].Handshake, want.Peers[1].Preshared = time.Time{}, true
	want.Addresses = prefixes("10.83.7.1/24", "10.84.0.1/16", "10.85.0.1/31", "10.86.0.1/32", "fd12::1/64")
	want.Unrouted = prefixes("10.84.0.1/16")
	d := want
	first, rest := want.Peers[0], want.Peers[0]
	first.Allowed, rest = first.Allowed[:1], Peer{PublicKey: rest.PublicKey, Allowed: rest.Allowed[1:]}
	d.Peers = []Peer{first, rest, want.Peers[1]}
	k := (&fakeKernel{t: t, kind: kind, d: d, split: 1}).kernel()
	got, err := k.read("wg-office")
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprintf("%+v", got) == "" || got.Name != want.Name || got.PublicKey != want.PublicKey || got.Port != want.Port || got.MTU != want.MTU || !got.Up ||
		!slices.Equal(got.Addresses, want.Addresses) || !slices.Equal(got.Unrouted, want.Unrouted) || len(got.Peers) != len(want.Peers) {
		t.Fatalf("device = %+v, want %+v", got, want)
	}
	for i, p := range got.Peers {
		w := want.Peers[i]
		if p.PublicKey != w.PublicKey || p.Endpoint != w.Endpoint || p.Keepalive != w.Keepalive || p.Preshared != w.Preshared || p.RX != w.RX || p.TX != w.TX ||
			!p.Handshake.Equal(w.Handshake) || !slices.Equal(p.Allowed, w.Allowed) {
			t.Errorf("peer %d = %+v, want %+v", i, p, w)
		}
	}
	if names, err := k.list(); err != nil || !slices.Equal(names, []string{"wg-office"}) {
		t.Errorf("list = %q, %v", names, err)
	}
}

func TestSources(t *testing.T) {
	for _, tt := range []struct {
		name               string
		own, allowed, want []netip.Prefix
	}{
		{"every peer in the own network", prefixes("10.83.7.1/24"), prefixes("10.83.7.2/32", "10.83.7.130/32"), prefixes("10.83.7.0/24")},
		{"no peer", prefixes("10.83.7.1/24"), nil, prefixes("10.83.7.0/24")},
		{"a network behind a peer", prefixes("10.83.7.1/24"), prefixes("10.83.7.2/32", "192.168.4.0/24"), prefixes("10.83.7.2/32", "192.168.4.0/24")},
		{"everything", prefixes("10.8.0.2/32"), prefixes("0.0.0.0/0", "10.8.0.0/24", "::/0"), prefixes("0.0.0.0/0", "::/0")},
		{"a peer that is given more than the own network", prefixes("10.83.7.1/24"), prefixes("10.83.0.0/16"), prefixes("10.83.0.0/16")},
		{"parts that make a whole", nil, prefixes("10.0.0.128/25", "10.0.1.0/24", "10.0.0.0/25", "10.0.0.7/32", "10.0.4.0/24"), prefixes("10.0.0.0/23", "10.0.4.0/24")},
		{"neighbours that make none", nil, prefixes("10.0.1.0/24", "10.0.2.0/24"), prefixes("10.0.1.0/24", "10.0.2.0/24")},
		{"two families", prefixes("10.83.7.1/24", "fd12::1/64"), prefixes("fd12::2/128", "10.83.7.2/32"), prefixes("10.83.7.0/24", "fd12::/64")},
	} {
		d := Device{Addresses: tt.own}
		for _, a := range tt.allowed {
			d.Peers = append(d.Peers, Peer{Allowed: []netip.Prefix{a}})
		}
		if got := d.Sources(); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}
