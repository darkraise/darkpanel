package guard

import (
	"errors"
	"net/netip"
	"slices"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// wireguarder is implemented by a Host that reads the WireGuard interfaces with
// their peers. It is optional: without it such an interface counts as any
// other.
type wireguarder interface {
	WireGuards() ([]wg.Device, error)
}

// WireGuards reads the WireGuard interfaces, whoever made them. One that cannot
// be read is left out, and err says why.
func (LiveHost) WireGuards() (devices []wg.Device, err error) {
	names, err := wg.List()
	for _, name := range names {
		d, readErr := wg.Read(name)
		switch {
		case readErr == nil:
			devices = append(devices, d)
		case !errors.Is(readErr, wg.ErrNotFound):
			err = errors.Join(err, readErr)
		}
	}
	return devices, err
}

// receives reports whether a packet from src can come in on iface. The kernel
// drops one that no peer of a WireGuard interface may send.
func (r *router) receives(iface string, src netip.Addr) bool {
	sources, ok := r.sources[iface]
	return !ok || slices.ContainsFunc(sources, func(p netip.Prefix) bool { return p.Contains(src) })
}

// peerOf returns the peer of d that a belongs to and the length of the prefix
// that gives it a, or -1 when a belongs to none.
func peerOf(d wg.Device, a netip.Addr) (peer wg.Peer, bits int) {
	bits = -1
	for _, p := range d.Peers {
		if n := longestContaining(p.Allowed, a); n > bits {
			peer, bits = p, n
		}
	}
	return peer, bits
}

// holders are the interfaces that have the address a.
func (r *router) holders(a netip.Addr) []string {
	var out []string
	for _, i := range r.f.ifaces {
		if slices.ContainsFunc(i.Addrs, func(p netip.Prefix) bool { return p.Addr().Unmap() == a }) {
			out = append(out, i.Name)
		}
	}
	return out
}

// own are the addresses of family f that d has and no other interface.
func (r *router) own(d wg.Device, f fwstate.Family) []netip.Addr {
	var out []netip.Addr
	for _, p := range d.Addresses {
		a := p.Addr().Unmap()
		if a.Is4() == (f == fwstate.V4) && !a.IsLinkLocalUnicast() && slices.Equal(r.holders(a), []string{d.Name}) {
			out = append(out, a)
		}
	}
	return out
}

// carrier returns the WireGuard interface that alone carries an incoming packet
// p, and the peer it comes from. There is one when a peer may use the source by
// a prefix that does not hold every address, every reply leaves through the
// interface, and p goes to an address that only the interface has or, before a
// listener on all addresses, to one that is not known.
func (r *router) carrier(p fwstate.Packet) (wg.Device, wg.Peer, bool) {
	for _, d := range r.f.wireguards {
		if !r.receives(d.Name, p.Src) {
			continue
		}
		peer, bits := peerOf(d, p.Src)
		if bits < 1 {
			continue
		}
		own := r.own(d, p.Family)
		var from []netip.Addr
		switch {
		case slices.Contains(own, p.Dst):
			from = []netip.Addr{p.Dst}
		case p.Dst.IsUnspecified() && len(own) > 0:
			from = r.wildcardDsts(own[0])
		default:
			continue
		}
		if r.repliesBy(d.Name, p, from...) {
			return d, peer, true
		}
	}
	return wg.Device{}, wg.Peer{}, false
}

// repliesBy reports whether every reply to the incoming packet p leaves through
// iface: from each of the addresses from, without a mark and with each mark that
// a policy rule asks for. A rule that selects by the user, the type of service or
// the port of the client, none of which is known here, may send a reply anywhere.
func (r *router) repliesBy(iface string, p fwstate.Packet, from ...netip.Addr) bool {
	policy := r.routeCuts(p.Family == fwstate.V6)
	if policy.rulesWhy != "" {
		return false
	}
	marks := []uint32{p.Mark}
	for _, rule := range policy.rules {
		if rule.UID || rule.TOS || rule.DstPort || rule.Mark && rule.FwMark == 0 {
			return false
		}
		if rule.Mark {
			marks = append(marks, rule.FwMark)
		}
	}
	q := r.selectors(netstat.RouteQuery{Dst: p.Src}, p.Proto, p.DstPort, 0)
	for _, q.Src = range from {
		for _, q.Mark = range marks {
			if rt, err := r.host.RouteGet(q); err != nil || rt.OutIface != iface {
				return false
			}
		}
	}
	return true
}

// dead reports whether the session whose packets are p is cut off already: its
// address is no longer one of this host's, or its replies leave through a
// WireGuard interface none of whose peers may use the source. The kernel may
// hold an address by a route alone, so it is asked for one no interface has.
func (r *router) dead(p fwstate.Packet) bool {
	if !r.local[p.Dst] {
		rt, err := r.host.RouteGet(netstat.RouteQuery{Dst: p.Dst})
		if err == nil && rt.Type != "local" || errors.Is(err, netstat.ErrNoRoute) {
			return true
		}
	}
	return slices.ContainsFunc(r.f.wireguards, func(d wg.Device) bool {
		_, bits := peerOf(d, p.Src)
		return bits < 0 && r.repliesBy(d.Name, p, p.Dst)
	})
}

// sealed reports whether only WireGuard interfaces have the address a, and none
// of them can receive a packet from src, so that nobody at src comes to a.
func (r *router) sealed(a, src netip.Addr) bool {
	if len(r.sources) == 0 {
		return false
	}
	holders := r.holders(a)
	return len(holders) > 0 && !slices.ContainsFunc(holders, func(name string) bool { return r.receives(name, src) })
}

// destinations are the addresses of this host that an incoming packet p to an
// address that is not known may go to: those of the WireGuard interface that
// carries it, or else those of wildcardDsts that are not sealed.
func (r *router) destinations(p fwstate.Packet, pref netip.Addr) []netip.Addr {
	if d, _, ok := r.carrier(p); ok {
		return r.own(d, p.Family)
	}
	all := r.wildcardDsts(pref)
	out := slices.DeleteFunc(slices.Clone(all), func(a netip.Addr) bool { return r.sealed(a, p.Src) })
	if len(out) == 0 {
		return all
	}
	return out
}

// used leaves out of flows the listeners that a client of the controller does
// not use. The controller names its clients and its listeners, and not who came
// to which. A client that a WireGuard interface carries to one of them, and
// whose replies from another would leave by that interface too, comes to the
// first. A connection that stands is a session, which stays in any case.
func (r *router) used(flows []flow) []flow {
	client := func(fl flow) string { return fl.label + " " + fl.pkt.Src.String() }
	through, by := make([]string, len(flows)), map[string]string{} // the interface that carries a flow, and that of a client
	for i, fl := range flows {
		if !fl.client {
			continue
		}
		if d, _, ok := r.carrier(fl.pkt); ok {
			through[i], by[client(fl)] = d.Name, d.Name
		}
	}
	var out []flow
	for i, fl := range flows {
		iface := by[client(fl)]
		if fl.client && !fl.session && iface != "" && through[i] == "" && r.repliesBy(iface, fl.pkt, fl.pkt.Dst) {
			continue
		}
		out = append(out, fl)
	}
	return out
}

// wireguardFlows are the packets in which WireGuard interfaces carry flows: UDP
// from where the peer is reached to the interface's port, and back. They are
// compared with the before-state, since a host that only connects out needs no
// open port, and a peer without a route has no connection to protect.
func (r *router) wireguardFlows(flows []flow) []flow {
	s := &flowSet{seen: map[flowKey]int{}}
	for _, fl := range flows {
		d, peer, ok := r.tunnel(fl)
		if !ok || !peer.Endpoint.IsValid() || fromHere(peer.Endpoint.Addr(), r.local) {
			continue
		}
		there, here := peer.Endpoint, anyAddr(peer.Endpoint.Addr())
		in := newPacket("input", there.Addr(), there.Port(), here, d.Port, "udp")
		out := newPacket("output", here, d.Port, there.Addr(), there.Port(), "udp")
		out.Mark = d.Mark
		for _, p := range []fwstate.Packet{in, out} {
			s.add(flow{label: "wireguard " + d.Name, pkt: p, standIn: true, compared: true})
		}
	}
	return s.flows
}

// tunnel returns the WireGuard interface that carries fl, or that it leaves
// through, and the peer at the other end.
func (r *router) tunnel(fl flow) (wg.Device, wg.Peer, bool) {
	p := fl.pkt
	switch {
	case fl.unknown != "" || fl.wild != wildNone || p.InIface != "":
	case p.Path == "input":
		return r.carrier(p)
	case p.Path == "output":
		q := netstat.RouteQuery{Dst: p.Dst, Mark: p.Mark}
		if !p.Src.IsUnspecified() {
			q.Src = p.Src
		}
		rt, err := r.host.RouteGet(r.selectors(q, p.Proto, p.SrcPort, p.DstPort))
		if err != nil {
			break
		}
		for _, d := range r.f.wireguards {
			if d.Name == rt.OutIface {
				peer, bits := peerOf(d, p.Dst)
				return d, peer, bits >= 0
			}
		}
	}
	return wg.Device{}, wg.Peer{}, false
}
