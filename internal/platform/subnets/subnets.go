// Package subnets tells which network an address of a host belongs to, and which ranges of addresses a host has free.
package subnets

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/netip"
	"slices"

	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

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

// Networks lists the Docker networks of a host; *dockerapi.Client implements it.
type Networks interface {
	ListNetworks(ctx context.Context, filters dockerapi.Filters) ([]dockerapi.Network, error)
}

// minRouteBits is the shortest route that counts as taken. A shorter one stands in for a default route (OpenVPN's def1
// splits 0.0.0.0/0 into two /1s) and names no network that another could shadow.
const minRouteBits = 8

// Taken returns the IPv4 prefixes a host already uses: the subnets of its Docker networks, then the destination of every
// route of /8 or longer in any table and of any type (a Tailscale subnet route lives in table 52, a blackhole route
// holds its range too), then the address of every interface, up or down. A nil docker is a host without Docker.
func Taken(ctx context.Context, docker Networks, routes func(netstat.Family) ([]netstat.Route, error), interfaces func() ([]netstat.Interface, error)) ([]netip.Prefix, error) {
	var taken []netip.Prefix
	if docker != nil {
		networks, err := docker.ListNetworks(ctx, nil)
		if err != nil {
			return nil, fmt.Errorf("subnets: list the Docker networks: %w", err)
		}
		for _, n := range networks {
			for _, c := range n.IPAM.Config {
				if c.Subnet.Addr().Is4() {
					taken = append(taken, c.Subnet)
				}
			}
		}
	}
	list, err := routes(netstat.IPv4)
	if err != nil {
		return nil, fmt.Errorf("subnets: read the host's IPv4 routes: %w", err)
	}
	for _, r := range list {
		if r.Dst.Addr().Is4() && r.Dst.Bits() >= minRouteBits {
			taken = append(taken, r.Dst)
		}
	}
	ifaces, err := interfaces()
	if err != nil {
		return nil, fmt.Errorf("subnets: read the host's interface addresses: %w", err)
	}
	for _, i := range ifaces {
		for _, a := range i.Addrs {
			if a.Addr().Is4() {
				taken = append(taken, a)
			}
		}
	}
	return taken, nil
}

// Free returns the highest block of bits that overlaps nothing of taken, in the first of pools that has one. The pools
// are IPv4 prefixes no longer than bits.
func Free(pools []netip.Prefix, bits int, taken []netip.Prefix) (netip.Prefix, bool) {
	size := uint32(1) << (32 - bits)
	for _, pool := range pools {
		base := pool.Masked().Addr().As4()
		first := binary.BigEndian.Uint32(base[:])
		for i := uint32(1) << (bits - pool.Bits()); i > 0; i-- {
			var a [4]byte
			binary.BigEndian.PutUint32(a[:], first+(i-1)*size)
			if block := netip.PrefixFrom(netip.AddrFrom4(a), bits); !slices.ContainsFunc(taken, block.Overlaps) {
				return block, true
			}
		}
	}
	return netip.Prefix{}, false
}
