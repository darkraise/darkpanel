package wg

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/platform/netlink"
)

// Config is an interface as it should be. No two peers share a key or an
// allowed address.
type Config struct {
	Name       string
	Address    netip.Prefix // IPv4, with the length of the network
	MTU        int
	Port       uint16
	PrivateKey Key    // clamped, as NewPrivateKey makes it
	Peers      []Peer // without their handshakes and counters
	// Changed are the peers whose wanted endpoint is new. The kernel is told
	// where such a peer is even while it hears from it elsewhere.
	Changed map[Key]bool
}

// Apply gives the interface c what differs from it, and makes the interface
// when there is none. A connected peer keeps its session, and where it is
// reached unless c.Changed names it: the kernel follows a peer by itself, and
// one that is looked for at a wrong address is cut off until it sends again.
// changed reports whether anything was sent, also with an error, which leaves
// the interface as far as it got. A port that is taken shows as
// unix.EADDRINUSE.
func Apply(c Config) (changed bool, err error) { return system.apply(c) }

// Cut takes the peers gone away from the interface name, whose session ends at
// once, and changes nothing else of it. One that it does not have is no error.
func Cut(name string, gone []Key) error { return system.cut(name, gone) }

// Remove deletes the WireGuard interface name. One that is not there is no
// error, and one of another kind is ErrForeign.
func Remove(name string) error { return system.remove(name) }

func (k kernel) apply(c Config) (changed bool, err error) {
	public, err := c.PrivateKey.Public()
	if err != nil {
		return false, err
	}
	l, err := k.link(c.Name)
	if errors.Is(err, ErrNotFound) {
		if err := k.create(c.Name, c.MTU); err != nil {
			return false, err
		}
		changed = true
		l, err = k.link(c.Name)
	}
	if err != nil {
		return changed, err
	}
	d, err := k.device(l)
	if err != nil {
		return changed, err
	}

	attrs := [][]byte{netlink.Attr(unix.WGDEVICE_A_IFINDEX, u32(l.index))}
	if d.PublicKey != public {
		attrs = append(attrs, netlink.Attr(unix.WGDEVICE_A_PRIVATE_KEY, c.PrivateKey[:]))
	}
	if d.Port != c.Port {
		attrs = append(attrs, netlink.Attr(unix.WGDEVICE_A_LISTEN_PORT, u16(c.Port)))
	}
	peers := peerAttrs(c, d, k.now())
	for len(attrs) > 1 || len(peers) > 0 {
		n := min(len(peers), peersAtOnce)
		if n > 0 {
			attrs = append(attrs, netlink.Nest(unix.WGDEVICE_A_PEERS, peers[:n]...))
		}
		changed = true
		if _, err := k.wireguard(unix.WG_CMD_SET_DEVICE, unix.NLM_F_ACK, attrs...); err != nil {
			return changed, fmt.Errorf("wg: set key, port and peers of %s: %w", c.Name, err)
		}
		attrs, peers = attrs[:1], peers[n:]
	}

	send := func(typ, flags uint16, body []byte) error {
		changed = true
		_, err := k.request(unix.NETLINK_ROUTE, typ, unix.NLM_F_ACK|flags, body)
		return err
	}
	extra := otherAddresses(c, d)
	if slices.Contains(d.Unrouted, c.Address) {
		extra = append(extra, c.Address) // the kernel makes the route only with the address
	}
	// The kernel may take a network's other addresses along with its first
	// one. They are gone when their turn comes, and the wanted one is given
	// again after a removal.
	for _, a := range extra {
		if err := send(unix.RTM_DELADDR, 0, ifaddr(l.index, a)); err != nil && !errors.Is(err, unix.EADDRNOTAVAIL) {
			return changed, fmt.Errorf("wg: take the address %s from %s: %w", a, c.Name, err)
		}
	}
	if len(extra) > 0 || !slices.Contains(d.Addresses, c.Address) {
		if err := send(unix.RTM_NEWADDR, unix.NLM_F_CREATE|unix.NLM_F_REPLACE, ifaddr(l.index, c.Address)); err != nil {
			return changed, fmt.Errorf("wg: give %s the address %s: %w", c.Name, c.Address, err)
		}
	}
	if d.MTU != c.MTU || !d.Up {
		body := append(ifinfo(l.index, unix.IFF_UP, unix.IFF_UP), netlink.Attr(unix.IFLA_MTU, u32(uint32(c.MTU)))...) //nolint:gosec // G115: an MTU is a small number
		if err := send(unix.RTM_NEWLINK, 0, body); err != nil {
			return changed, fmt.Errorf("wg: bring %s up: %w", c.Name, err)
		}
	}
	return changed, nil
}

// create makes the interface name, down and without a key. The kernel loads
// its module for it when it has one.
func (k kernel) create(name string, mtu int) error {
	body := slices.Concat(ifinfo(0, 0, 0), netlink.Attr(unix.IFLA_IFNAME, str(name)),
		netlink.Attr(unix.IFLA_MTU, u32(uint32(mtu))), //nolint:gosec // G115: an MTU is a small number
		netlink.Nest(unix.IFLA_LINKINFO, netlink.Attr(unix.IFLA_INFO_KIND, str(kind))))
	_, err := k.request(unix.NETLINK_ROUTE, unix.RTM_NEWLINK, unix.NLM_F_ACK|unix.NLM_F_CREATE|unix.NLM_F_EXCL, body)
	if errors.Is(err, unix.EOPNOTSUPP) {
		return ErrUnsupported
	}
	if err != nil {
		return fmt.Errorf("wg: create %s: %w", name, err)
	}
	return nil
}

func (k kernel) cut(name string, gone []Key) error {
	l, err := k.link(name)
	if err != nil {
		return err
	}
	for keys := range slices.Chunk(gone, peersAtOnce) {
		var peers [][]byte
		for _, key := range keys {
			peers = append(peers, removal(key))
		}
		if _, err := k.wireguard(unix.WG_CMD_SET_DEVICE, unix.NLM_F_ACK, netlink.Attr(unix.WGDEVICE_A_IFINDEX, u32(l.index)), netlink.Nest(unix.WGDEVICE_A_PEERS, peers...)); err != nil {
			return fmt.Errorf("wg: take peers from %s: %w", name, err)
		}
	}
	return nil
}

func (k kernel) remove(name string) error {
	l, err := k.link(name)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = k.request(unix.NETLINK_ROUTE, unix.RTM_DELLINK, unix.NLM_F_ACK, ifinfo(l.index, 0, 0))
	if err != nil && !errors.Is(err, unix.ENODEV) {
		return fmt.Errorf("wg: remove %s: %w", name, err)
	}
	return nil
}

// peersAtOnce is how many peers one message holds. They are in one attribute,
// which is shorter than 64 KiB.
const peersAtOnce = 256

// removal tells an interface to drop the peer key.
func removal(key Key) []byte {
	return netlink.Nest(0, netlink.Attr(unix.WGPEER_A_PUBLIC_KEY, key[:]), netlink.Attr(unix.WGPEER_A_FLAGS, u32(unix.WGPEER_F_REMOVE_ME)))
}

// peerAttrs are the peers of c that d has to be told of. Those to take away
// come first: an address that a peer to take away still has would go with it
// after another peer got it.
func peerAttrs(c Config, d Device, now time.Time) [][]byte {
	var out [][]byte
	for _, p := range d.Peers {
		if !hasPeer(c.Peers, p.PublicKey) {
			out = append(out, removal(p.PublicKey))
		}
	}
	for _, want := range c.Peers {
		i := slices.IndexFunc(d.Peers, func(p Peer) bool { return p.PublicKey == want.PublicKey })
		endpoint, preshared := want.Endpoint.IsValid(), false
		if i >= 0 {
			have := d.Peers[i]
			endpoint = endpoint && have.Endpoint != want.Endpoint && (c.Changed[want.PublicKey] || have.Silent(now))
			if !endpoint && samePeer(want, have) {
				continue
			}
			preshared = have.Preshared
		}
		attrs := [][]byte{netlink.Attr(unix.WGPEER_A_PUBLIC_KEY, want.PublicKey[:]), netlink.Attr(unix.WGPEER_A_FLAGS, u32(unix.WGPEER_F_REPLACE_ALLOWEDIPS))}
		if preshared {
			attrs = append(attrs, netlink.Attr(unix.WGPEER_A_PRESHARED_KEY, make([]byte, unix.WG_KEY_LEN))) // zeros are none
		}
		if endpoint {
			attrs = append(attrs, netlink.Attr(unix.WGPEER_A_ENDPOINT, sockaddr(want.Endpoint)))
		}
		var allowed [][]byte
		for _, a := range want.Allowed {
			allowed = append(allowed, netlink.Nest(0, netlink.Attr(unix.WGALLOWEDIP_A_FAMILY, u16(uint16(family(a.Addr())))),
				netlink.Attr(unix.WGALLOWEDIP_A_IPADDR, a.Addr().AsSlice()), netlink.Attr(unix.WGALLOWEDIP_A_CIDR_MASK, []byte{uint8(a.Bits())}))) //nolint:gosec // G115: a prefix has at most 128 bits
		}
		attrs = append(attrs, netlink.Attr(unix.WGPEER_A_PERSISTENT_KEEPALIVE_INTERVAL, u16(want.Keepalive)), netlink.Nest(unix.WGPEER_A_ALLOWEDIPS, allowed...))
		out = append(out, netlink.Nest(0, attrs...))
	}
	return out
}

func hasPeer(peers []Peer, key Key) bool {
	return slices.ContainsFunc(peers, func(p Peer) bool { return p.PublicKey == key })
}

// samePeer reports whether have is set as want is, wherever it is reached.
func samePeer(want, have Peer) bool {
	sorted := func(p []netip.Prefix) []netip.Prefix {
		return slices.SortedFunc(slices.Values(p), netip.Prefix.Compare)
	}
	return !have.Preshared && want.Keepalive == have.Keepalive && slices.Equal(sorted(want.Allowed), sorted(have.Allowed))
}

// otherAddresses are the IPv4 addresses of d that are not c's. IPv6 has no
// part in c, so what somebody added of it stays.
func otherAddresses(c Config, d Device) []netip.Prefix {
	var out []netip.Prefix
	for _, a := range d.Addresses {
		if a != c.Address && a.Addr().Is4() {
			out = append(out, a)
		}
	}
	return out
}

func family(a netip.Addr) uint8 {
	if a.Is4() {
		return unix.AF_INET
	}
	return unix.AF_INET6
}

// ifaddr encodes struct ifaddrmsg and address a of an interface.
func ifaddr(index uint32, a netip.Prefix) []byte {
	b := append([]byte{family(a.Addr()), uint8(a.Bits()), 0, 0}, u32(index)...) //nolint:gosec // G115: a prefix has at most 128 bits
	return slices.Concat(b, netlink.Attr(unix.IFA_LOCAL, a.Addr().AsSlice()), netlink.Attr(unix.IFA_ADDRESS, a.Addr().AsSlice()))
}

// Difference says in what d is not as c wants it, "" when it is. Where its
// peers are reached does not count, because the kernel follows them.
func Difference(c Config, d Device) string {
	var out []string
	say := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	if !d.Up {
		say("it is down")
	}
	if public, err := c.PrivateKey.Public(); err != nil || d.PublicKey != public {
		say("it uses another key")
	}
	if d.Port != c.Port {
		say("it listens on port %d instead of %d", d.Port, c.Port)
	}
	if d.MTU != c.MTU {
		say("its MTU is %d instead of %d", d.MTU, c.MTU)
	}
	if !slices.Contains(d.Addresses, c.Address) {
		say("it does not have the address %s", c.Address)
	}
	for _, a := range otherAddresses(c, d) {
		say("it also has the address %s", a)
	}
	if slices.Contains(d.Unrouted, c.Address) {
		say("it has no route to %s", c.Address.Masked())
	}
	var missing, changed, extra []Peer
	for _, want := range c.Peers {
		i := slices.IndexFunc(d.Peers, func(p Peer) bool { return p.PublicKey == want.PublicKey })
		switch {
		case i < 0:
			missing = append(missing, want)
		case !samePeer(want, d.Peers[i]):
			changed = append(changed, want)
		}
	}
	for _, p := range d.Peers {
		if !hasPeer(c.Peers, p.PublicKey) {
			extra = append(extra, p)
		}
	}
	for _, s := range []struct {
		words string
		peers []Peer
	}{{"it does not have", missing}, {"it has other settings for", changed}, {"it also has", extra}} {
		if len(s.peers) > 0 {
			say("%s the %s", s.words, peerNames(s.peers))
		}
	}
	return strings.Join(out, "; ")
}

// peerNames names peers by their addresses, at most three of them.
func peerNames(peers []Peer) string {
	const most = 3
	if len(peers) == 1 {
		return "peer " + peerName(peers[0])
	}
	var names []string
	for _, p := range peers[:min(len(peers), most)] {
		names = append(names, peerName(p))
	}
	last := names[len(names)-1]
	if n := len(peers) - most; n > 0 {
		last = fmt.Sprintf("%d more", n)
	} else {
		names = names[:len(names)-1]
	}
	return "peers " + strings.Join(names, ", ") + " and " + last
}

func peerName(p Peer) string {
	switch {
	case len(p.Allowed) == 0:
		return "without an address"
	case p.Allowed[0].IsSingleIP():
		return p.Allowed[0].Addr().String()
	}
	return p.Allowed[0].String()
}
