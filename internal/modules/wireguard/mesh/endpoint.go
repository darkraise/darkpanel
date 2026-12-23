package mesh

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"

	"github.com/darkraise/darkpanel/internal/netguard"
	"github.com/darkraise/darkpanel/internal/platform/subnets"
)

// NoEndpoint stands for a host that only connects to others.
const NoEndpoint = "none"

// The kinds of an address that others reach a host at.
const (
	EndpointOwn     = "own"     // on an interface of the host
	EndpointPrivate = "private" // in a private network
	EndpointSeen    = "seen"    // of the router or provider in front of the host, which has to pass the port on
)

// ParseEndpoint reads where the others reach a host: NoEndpoint, or an IP
// address with or without a port, which is then 0 and stands for the host's
// own. ranges are those of all networks, by name. The second result says what
// is wrong with it.
func ParseEndpoint(s string, ranges map[string]netip.Prefix) (netip.AddrPort, string) {
	if s == NoEndpoint {
		return netip.AddrPort{}, ""
	}
	a, err := netip.ParseAddr(s)
	port := uint64(0)
	if err != nil {
		host, text, _ := net.SplitHostPort(s)
		if a, err = netip.ParseAddr(host); err != nil {
			return netip.AddrPort{}, "Enter an IP address, not a name."
		}
		if port, err = strconv.ParseUint(text, 10, 16); err != nil || port == 0 {
			return netip.AddrPort{}, "Ports go from 1 to 65535."
		}
	}
	a = a.Unmap()
	if problem := unusable(a); problem != "" {
		return netip.AddrPort{}, problem
	}
	for name, r := range ranges {
		if r.Contains(a) {
			return netip.AddrPort{}, fmt.Sprintf("%s is inside the network %s.", a, name)
		}
	}
	return netip.AddrPortFrom(a, uint16(port)), "" //nolint:gosec // G115: read as 16 bits
}

// unusable says why the others cannot reach a host at a, or nothing.
func unusable(a netip.Addr) string {
	switch {
	case netguard.Network(a) == "tailnet":
		return fmt.Sprintf("%s is a Tailscale address. Its packets are too small for a second tunnel.", a)
	case !netguard.Named.Allows(a) || !subnets.Public(a) && !a.IsPrivate():
		return "Enter an address other machines can use, such as 203.0.113.7."
	}
	return ""
}

// EndpointKind is the kind of the address a of a host that has own on its
// interfaces, and empty for none.
func EndpointKind(a netip.Addr, own []HostAddress) string {
	switch {
	case !a.IsValid():
		return ""
	case a.IsPrivate():
		return EndpointPrivate
	case slices.ContainsFunc(own, func(o HostAddress) bool { return o.Address.Addr() == a }):
		return EndpointOwn
	}
	return EndpointSeen
}

// Propose lists where the others may reach h, the best first. others are the
// other hosts of the fleet; one that was not asked has only its Agent. taken
// are the addresses of the network's other hosts: two of them never have one.
func Propose(h Host, others []Host, taken []netip.Addr) []Endpoint {
	var out []Endpoint
	add := func(a netip.Addr) {
		e := Endpoint{Value: a.String(), Kind: EndpointKind(a, h.Addresses)}
		if unusable(a) == "" && !slices.Contains(taken, a) && !slices.Contains(out, e) {
			out = append(out, e)
		}
	}
	// own adds the addresses of h that fit, those beside the default route first.
	own := func(fits func(HostAddress) bool) {
		for _, first := range []bool{true, false} {
			for _, a := range h.Addresses {
				if a.Default == first && fits(a) {
					add(a.Address.Addr())
				}
			}
		}
	}
	agent := h.Agent.Unmap()
	together := func(o Host) bool { // behind one router, or beside the controller
		return agent.IsPrivate() || agent.IsLoopback() || agent.IsValid() && agent == o.Agent.Unmap()
	}

	own(func(a HostAddress) bool { return a.Address.Addr().Is4() && subnets.Public(a.Address.Addr()) })
	own(func(a HostAddress) bool {
		return slices.ContainsFunc(others, func(o Host) bool { return together(o) && a.sharedWith(o) })
	})
	if subnets.Public(agent) && !slices.ContainsFunc(others, func(o Host) bool { return o.Agent.Unmap() == agent }) {
		add(agent)
	}
	own(func(a HostAddress) bool { return a.Address.Addr().Is6() && subnets.Public(a.Address.Addr()) })
	own(func(a HostAddress) bool { return slices.ContainsFunc(others, a.sharedWith) })
	return out
}

// sharedWith reports whether a is private and o has another address in its
// network. A virtual bridge has the same address on every host and connects
// none of them.
func (a HostAddress) sharedWith(o Host) bool {
	return a.Address.Addr().IsPrivate() && slices.ContainsFunc(o.Addresses, func(b HostAddress) bool {
		return a.Address.Masked() == b.Address.Masked() && a.Address.Addr() != b.Address.Addr()
	})
}
