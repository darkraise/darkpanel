package hostinfo

import (
	"cmp"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/subnets"
)

// maxPublicAddresses is how many addresses the summary holds at most.
const maxPublicAddresses = 8

// internet4 and internet6 are documentation addresses that stand for any
// address of the internet.
var (
	internet4 = netip.MustParseAddr("198.51.100.1")
	internet6 = netip.MustParseAddr("2001:db8:ffff::1")
)

// publicAddresses lists the public addresses that a DNS record could name
// this host by: those its default routes send from come first, then IPv4
// before IPv6. It leaves out an address that does not stay or is not in use
// yet, and the ones Docker gives its bridges.
func (m module) publicAddresses() ([]string, error) {
	ifaces, err := m.src.Interfaces()
	if err != nil {
		return nil, err
	}
	addrs, err := m.src.Addresses()
	if err != nil {
		return nil, err
	}
	usable := map[string]bool{}
	for _, i := range ifaces {
		usable[i.Name] = i.Flags&net.FlagUp != 0 && i.Flags&net.FlagLoopback == 0 && !dockerBridge(i.Name)
	}
	var public []netip.Addr
	for _, a := range addrs {
		addr := a.Prefix.Addr()
		if usable[a.Iface] && !a.Temporary && !a.Deprecated && !a.Tentative && subnets.Public(addr) && !slices.Contains(public, addr) {
			public = append(public, addr)
		}
	}
	sources := map[netip.Addr]bool{}
	for _, dst := range []netip.Addr{internet4, internet6} {
		// Without a route of the family the addresses keep their order.
		if r, err := m.src.RouteGet(netstat.RouteQuery{Dst: dst}); err == nil {
			sources[r.PrefSrc] = true
		}
	}
	rank := func(a netip.Addr) int {
		switch {
		case sources[a] && a.Is4():
			return 0
		case sources[a]:
			return 1
		case a.Is4():
			return 2
		}
		return 3
	}
	slices.SortStableFunc(public, func(a, b netip.Addr) int { return cmp.Compare(rank(a), rank(b)) })
	out := make([]string, 0, maxPublicAddresses)
	for _, a := range public[:min(len(public), maxPublicAddresses)] {
		out = append(out, a.String())
	}
	return out, nil
}

// dockerBridge reports whether an interface has the name that Docker gives
// its default bridge or, from the first 12 digits of the network's id,
// another one.
func dockerBridge(name string) bool {
	id, ok := strings.CutPrefix(name, "br-")
	return name == "docker0" || ok && len(id) == 12 && strings.Trim(id, "0123456789abcdef") == ""
}
