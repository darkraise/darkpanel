// Package subnets tells which network an address of a host belongs to.
package subnets

import "net/netip"

var (
	// tailnet4 is the shared address space, which Tailscale takes its IPv4
	// addresses from; its IPv6 range is a unique-local one.
	tailnet4 = netip.MustParsePrefix("100.64.0.0/10")
	// protocol4 is set aside for protocols. A host that reaches the IPv4
	// internet through a translation (464XLAT, DS-Lite) has an address of it.
	protocol4 = netip.MustParsePrefix("192.0.0.0/24")
	// siteLocal is the private IPv6 space from before the unique-local one.
	siteLocal = netip.MustParsePrefix("fec0::/10")
)

// Public reports whether a, an address of a host, is one that the internet
// could reach it at: a global unicast address that is neither private nor
// Tailscale's nor one of protocol4. An IPv4-mapped address counts as the IPv4
// address. It is no rule for addresses to connect to: other special ranges
// pass, such as 198.18.0.0/15, which test networks have for the internet.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && !tailnet4.Contains(a) && !protocol4.Contains(a) && !siteLocal.Contains(a)
}
