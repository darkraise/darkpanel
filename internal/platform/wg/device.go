// Package wg sets up the WireGuard interfaces of the kernel and reads them. It
// talks to the kernel over netlink, and needs neither the program wg nor a
// configuration file.
package wg

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/platform/netlink"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

var (
	// ErrUnsupported is a kernel that does not know this kind of interface,
	// also after it looked for a module.
	ErrUnsupported = errors.New("wg: the kernel has no WireGuard")
	// ErrNotFound is the name of no interface.
	ErrNotFound = errors.New("wg: no such interface")
	// ErrForeign is an interface of another kind, which this package leaves
	// alone.
	ErrForeign = errors.New("wg: not a WireGuard interface")
)

// Peer is another end of an interface.
type Peer struct {
	PublicKey Key
	Endpoint  netip.AddrPort // where it is reached; not valid while nobody knows
	Keepalive uint16         // seconds, 0 for none
	Preshared bool           // it has a preshared key, which no Config wants
	Allowed   []netip.Prefix // what it may send from and is sent
	Handshake time.Time      // of its last session, zero before the first
	RX, TX    uint64
}

// silence is how long a connected peer may keep quiet: one that sends
// keepalives begins a new session every two minutes.
const silence = 3 * time.Minute

// Silent reports whether p has not been heard from for three minutes before
// now. A session that seems to begin later than that after now is as old: the
// clock was set back since.
func (p Peer) Silent(now time.Time) bool { return now.Sub(p.Handshake).Abs() > silence }

// Device is an interface as the kernel has it, without its private key.
type Device struct {
	Name      string
	PublicKey Key // zero while it has no key
	Port      uint16
	Mark      uint32 // on the packets it sends to its peers, 0 for none
	MTU       int
	Up        bool
	Addresses []netip.Prefix
	// Unrouted are the IPv4 addresses whose network the host no longer sends to
	// over the interface. The kernel makes that route with the address, and
	// somebody has deleted it since.
	Unrouted []netip.Prefix
	Peers    []Peer
}

// Sources is what can come in on the interface: its own networks when all
// addresses allowed to its peers lie in them, else the allowed prefixes,
// merged.
func (d Device) Sources() []netip.Prefix {
	var allowed []netip.Prefix
	for _, p := range d.Peers {
		allowed = append(allowed, p.Allowed...)
	}
	own := merge(d.Addresses)
	for _, a := range allowed {
		if !slices.ContainsFunc(own, func(n netip.Prefix) bool { return n.Bits() <= a.Bits() && n.Contains(a.Addr()) }) {
			return merge(allowed)
		}
	}
	return own
}

// merge returns the fewest prefixes that hold the same addresses.
func merge(prefixes []netip.Prefix) []netip.Prefix {
	sorted := make([]netip.Prefix, len(prefixes))
	for i, p := range prefixes {
		sorted[i] = p.Masked()
	}
	slices.SortFunc(sorted, netip.Prefix.Compare)
	var out []netip.Prefix
	for _, p := range sorted {
		if n := len(out); n > 0 && out[n-1].Overlaps(p) {
			continue // it lies in the one before, which starts no later and is no smaller
		}
		out = append(out, p)
		for n := len(out); n > 1; n-- {
			a, b := out[n-2], out[n-1]
			half := a.Bits() > 0 && a.Bits() == b.Bits()
			whole := netip.PrefixFrom(a.Addr(), a.Bits()-1).Masked()
			if !half || !whole.Contains(b.Addr()) {
				break
			}
			out = append(out[:n-2], whole)
		}
	}
	return out
}

// kernel is what the package asks; tests replace it.
type kernel struct {
	request   func(protocol int, typ, flags uint16, body []byte) ([][]byte, error)
	addresses func() ([]netstat.Address, error)
	now       func() time.Time
}

var system = kernel{request: netlink.Request, addresses: netstat.Addresses, now: time.Now}

// List names the WireGuard interfaces, whoever made them. It makes the kernel
// load no module.
func List() ([]string, error) { return system.list() }

// Read reads the interface name. It answers ErrNotFound without one and
// ErrForeign for one of another kind, and makes the kernel load no module.
func Read(name string) (Device, error) { return system.read(name) }

func (k kernel) read(name string) (Device, error) {
	l, err := k.link(name)
	if err != nil {
		return Device{}, err
	}
	return k.device(l)
}

func (k kernel) list() ([]string, error) {
	// A kernel that knows the kind lists no other link; one that does not
	// passes over the filter and lists all of them.
	body := append(ifinfo(0, 0, 0), netlink.Nest(unix.IFLA_LINKINFO, netlink.Attr(unix.IFLA_INFO_KIND, str(kind)))...)
	msgs, err := k.request(unix.NETLINK_ROUTE, unix.RTM_GETLINK, unix.NLM_F_DUMP, body)
	if err != nil {
		return nil, fmt.Errorf("wg: list the interfaces: %w", err)
	}
	var names []string
	for _, m := range msgs {
		l, err := parseLink(m)
		if err != nil {
			return nil, err
		}
		if l.kind == kind {
			names = append(names, l.name)
		}
	}
	return names, nil
}

// kind is the name the kernel has for WireGuard interfaces.
const kind = "wireguard"

// link is what an interface of any kind has.
type link struct {
	name, kind string
	index      uint32
	mtu        int
	up         bool
}

// link finds the WireGuard interface name.
func (k kernel) link(name string) (link, error) {
	msgs, err := k.request(unix.NETLINK_ROUTE, unix.RTM_GETLINK, 0, append(ifinfo(0, 0, 0), netlink.Attr(unix.IFLA_IFNAME, str(name))...))
	if errors.Is(err, unix.ENODEV) {
		return link{}, fmt.Errorf("%w: %s", ErrNotFound, name)
	}
	if err != nil {
		return link{}, fmt.Errorf("wg: find %s: %w", name, err)
	}
	if len(msgs) != 1 {
		return link{}, fmt.Errorf("wg: find %s: %d answers", name, len(msgs))
	}
	l, err := parseLink(msgs[0])
	if err != nil {
		return link{}, err
	}
	// The kernel also finds an interface by an alternative name.
	if l.kind != kind || l.name != name {
		return link{}, fmt.Errorf("%w: %s", ErrForeign, name)
	}
	return l, nil
}

// device reads what the kernel holds of l.
func (k kernel) device(l link) (Device, error) {
	msgs, err := k.wireguard(unix.WG_CMD_GET_DEVICE, unix.NLM_F_DUMP, netlink.Attr(unix.WGDEVICE_A_IFINDEX, u32(l.index)))
	if err != nil {
		return Device{}, l.notRead(err)
	}
	d, err := parseDevice(msgs)
	if err != nil {
		return Device{}, err
	}
	addresses, err := k.addresses()
	if err != nil {
		return Device{}, fmt.Errorf("wg: read the addresses of %s: %w", l.name, err)
	}
	d.Name, d.MTU, d.Up = l.name, l.mtu, l.up
	for _, a := range addresses {
		if a.Iface != l.name {
			continue
		}
		d.Addresses = append(d.Addresses, a.Prefix)
		// Neither an interface that is down nor an address alone has the route.
		if !l.up || !a.Prefix.Addr().Is4() || a.Prefix.IsSingleIP() {
			continue
		}
		routed, err := k.routed(l, a.Prefix)
		if err != nil {
			return Device{}, l.notRead(err)
		}
		if !routed {
			d.Unrouted = append(d.Unrouted, a.Prefix)
		}
	}
	return d, nil
}

// notRead is the error of a read of l that failed. An interface that went away
// after it was found is one that is not there.
func (l link) notRead(err error) error {
	if errors.Is(err, unix.ENODEV) {
		return fmt.Errorf("%w: %s", ErrNotFound, l.name)
	}
	return fmt.Errorf("wg: read %s: %w", l.name, err)
}

// routed reports whether the host can send to the network of its address a over
// l. The lookup names the interface, so a policy rule that prefers another way
// does not count.
func (k kernel) routed(l link, a netip.Prefix) (bool, error) {
	other := a.Addr().Next()
	if !a.Contains(other) {
		other = a.Addr().Prev()
	}
	// struct rtmsg: the family, the bits of the destination, and the flags at
	// the end. Without the flag the kernel makes a route up where it has none.
	lookup := append([]byte{unix.AF_INET, 32, 0, 0, 0, 0, 0, 0}, u32(unix.RTM_F_FIB_MATCH)...)
	_, err := k.request(unix.NETLINK_ROUTE, unix.RTM_GETROUTE, 0,
		slices.Concat(lookup, netlink.Attr(unix.RTA_DST, other.AsSlice()), netlink.Attr(unix.RTA_OIF, u32(l.index))))
	if errors.Is(err, unix.EHOSTUNREACH) || errors.Is(err, unix.ENETUNREACH) {
		return false, nil
	}
	return err == nil, err
}

// genlHeader is the size of struct genlmsghdr: a command, a version and two
// bytes that are not used.
const genlHeader = 4

// wireguard sends one of WireGuard's own messages, whose family has another
// number at each boot. Asking for the number makes the kernel load the module,
// so it is asked only about an interface of the kind, which has it loaded.
func (k kernel) wireguard(cmd uint8, flags uint16, attrs ...[]byte) ([][]byte, error) {
	msgs, err := k.request(unix.NETLINK_GENERIC, unix.GENL_ID_CTRL, 0,
		append([]byte{unix.CTRL_CMD_GETFAMILY, 1, 0, 0}, netlink.Attr(unix.CTRL_ATTR_FAMILY_NAME, str(unix.WG_GENL_NAME))...))
	if err != nil {
		return nil, fmt.Errorf("netlink family: %w", err)
	}
	var family uint16
	for _, m := range msgs {
		if err := walkGenl(m, func(typ uint16, v []byte) error {
			if typ == unix.CTRL_ATTR_FAMILY_ID && len(v) == 2 {
				family = binary.NativeEndian.Uint16(v)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	if family == 0 {
		return nil, errors.New("netlink family without a number")
	}
	return k.request(unix.NETLINK_GENERIC, family, flags, append([]byte{cmd, unix.WG_GENL_VERSION, 0, 0}, slices.Concat(attrs...)...))
}

// walkGenl walks the attributes of a generic netlink message.
func walkGenl(m []byte, f func(typ uint16, v []byte) error) error {
	if len(m) < genlHeader {
		return fmt.Errorf("message of %d bytes", len(m))
	}
	return netlink.Walk(m[genlHeader:], f)
}

// parseLink decodes an RTM_NEWLINK payload: struct ifinfomsg, then
// attributes.
func parseLink(m []byte) (link, error) {
	if len(m) < unix.SizeofIfInfomsg {
		return link{}, fmt.Errorf("wg: link message of %d bytes", len(m))
	}
	l := link{index: binary.NativeEndian.Uint32(m[4:]), up: binary.NativeEndian.Uint32(m[8:])&unix.IFF_UP != 0}
	err := netlink.Walk(m[unix.SizeofIfInfomsg:], func(typ uint16, v []byte) error {
		switch {
		case typ == unix.IFLA_IFNAME:
			l.name = unix.ByteSliceToString(v)
		case typ == unix.IFLA_MTU && len(v) == 4:
			l.mtu = int(binary.NativeEndian.Uint32(v))
		case typ == unix.IFLA_LINKINFO:
			return netlink.Walk(v, func(typ uint16, v []byte) error {
				if typ == unix.IFLA_INFO_KIND {
					l.kind = unix.ByteSliceToString(v)
				}
				return nil
			})
		}
		return nil
	})
	if err != nil {
		return link{}, fmt.Errorf("wg: link: %w", err)
	}
	return l, nil
}

// parseDevice decodes the messages about one interface. Of the secrets among
// them, the private key is passed over and of a preshared key only noted that
// it is there.
func parseDevice(msgs [][]byte) (Device, error) {
	var d Device
	for _, m := range msgs {
		err := walkGenl(m, func(typ uint16, v []byte) error {
			switch {
			case typ == unix.WGDEVICE_A_PUBLIC_KEY && len(v) == len(Key{}):
				d.PublicKey = Key(v)
			case typ == unix.WGDEVICE_A_LISTEN_PORT && len(v) == 2:
				d.Port = binary.NativeEndian.Uint16(v)
			case typ == unix.WGDEVICE_A_FWMARK && len(v) == 4:
				d.Mark = binary.NativeEndian.Uint32(v)
			case typ == unix.WGDEVICE_A_PEERS:
				return netlink.Walk(v, func(_ uint16, v []byte) error {
					p, err := parsePeer(v)
					if err != nil {
						return err
					}
					// A peer whose addresses do not fit into one message goes
					// on in the next one, with its key and more of them.
					if n := len(d.Peers); n > 0 && d.Peers[n-1].PublicKey == p.PublicKey {
						d.Peers[n-1].Allowed = append(d.Peers[n-1].Allowed, p.Allowed...)
						return nil
					}
					d.Peers = append(d.Peers, p)
					return nil
				})
			}
			return nil
		})
		if err != nil {
			return Device{}, fmt.Errorf("wg: device: %w", err)
		}
	}
	return d, nil
}

func parsePeer(b []byte) (Peer, error) {
	var p Peer
	err := netlink.Walk(b, func(typ uint16, v []byte) error {
		switch {
		case typ == unix.WGPEER_A_PUBLIC_KEY && len(v) == len(Key{}):
			p.PublicKey = Key(v)
		case typ == unix.WGPEER_A_ENDPOINT:
			p.Endpoint = parseSockaddr(v)
		case typ == unix.WGPEER_A_PRESHARED_KEY:
			// The kernel sends zeros for a peer that has none.
			p.Preshared = slices.ContainsFunc(v, func(b byte) bool { return b != 0 })
		case typ == unix.WGPEER_A_PERSISTENT_KEEPALIVE_INTERVAL && len(v) == 2:
			p.Keepalive = binary.NativeEndian.Uint16(v)
		case typ == unix.WGPEER_A_LAST_HANDSHAKE_TIME && len(v) == 16:
			s, ns := int64(binary.NativeEndian.Uint64(v)), int64(binary.NativeEndian.Uint64(v[8:])) //nolint:gosec // G115: the kernel sends two signed numbers
			if s != 0 || ns != 0 {
				p.Handshake = time.Unix(s, ns)
			}
		case typ == unix.WGPEER_A_RX_BYTES && len(v) == 8:
			p.RX = binary.NativeEndian.Uint64(v)
		case typ == unix.WGPEER_A_TX_BYTES && len(v) == 8:
			p.TX = binary.NativeEndian.Uint64(v)
		case typ == unix.WGPEER_A_ALLOWEDIPS:
			return netlink.Walk(v, func(_ uint16, v []byte) error {
				var addr netip.Addr
				bits := -1
				if err := netlink.Walk(v, func(typ uint16, v []byte) error {
					switch {
					case typ == unix.WGALLOWEDIP_A_IPADDR:
						addr, _ = netip.AddrFromSlice(v)
					case typ == unix.WGALLOWEDIP_A_CIDR_MASK && len(v) == 1:
						bits = int(v[0])
					}
					return nil
				}); err != nil {
					return err
				}
				allowed := netip.PrefixFrom(addr, bits)
				if !allowed.IsValid() {
					return fmt.Errorf("allowed address %s with %d bits", addr, bits)
				}
				p.Allowed = append(p.Allowed, allowed)
				return nil
			})
		}
		return nil
	})
	return p, err
}

// parseSockaddr decodes a struct sockaddr_in or sockaddr_in6; anything else is
// no address.
func parseSockaddr(b []byte) netip.AddrPort {
	switch len(b) {
	case unix.SizeofSockaddrInet4:
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte(b[4:8])), binary.BigEndian.Uint16(b[2:]))
	case unix.SizeofSockaddrInet6:
		return netip.AddrPortFrom(netip.AddrFrom16([16]byte(b[8:24])), binary.BigEndian.Uint16(b[2:]))
	}
	return netip.AddrPort{}
}

// sockaddr encodes a struct sockaddr_in or sockaddr_in6.
func sockaddr(a netip.AddrPort) []byte {
	b, at, family := make([]byte, unix.SizeofSockaddrInet6), 8, uint16(unix.AF_INET6)
	if a.Addr().Is4() {
		b, at, family = make([]byte, unix.SizeofSockaddrInet4), 4, unix.AF_INET
	}
	binary.NativeEndian.PutUint16(b, family)
	binary.BigEndian.PutUint16(b[2:], a.Port())
	copy(b[at:], a.Addr().AsSlice())
	return b
}

// ifinfo encodes struct ifinfomsg: of the flags, those in change are set.
func ifinfo(index, flags, change uint32) []byte {
	b := make([]byte, unix.SizeofIfInfomsg)
	binary.NativeEndian.PutUint32(b[4:], index)
	binary.NativeEndian.PutUint32(b[8:], flags)
	binary.NativeEndian.PutUint32(b[12:], change)
	return b
}

func u16(v uint16) []byte { return binary.NativeEndian.AppendUint16(nil, v) }
func u32(v uint32) []byte { return binary.NativeEndian.AppendUint32(nil, v) }
func str(s string) []byte { return append([]byte(s), 0) }
