package mesh

import (
	"crypto/sha256"
	"encoding/binary"
	"net/netip"
	"slices"

	"github.com/darkraise/darkpanel/internal/platform/subnets"
)

// DefaultPort is where the search for the port of a network begins.
const DefaultPort = 51820

// The MTU of a network.
const (
	MinMTU = 1280
	MaxMTU = 1420

	tunnelBytes = 80 // that a packet grows by in a tunnel over IPv6, the larger of the two
)

// ParseRange reads the range of a network. The second result says what is
// wrong with it.
func ParseRange(s string) (netip.Prefix, string) {
	r, err := netip.ParsePrefix(s)
	if err != nil || !r.Addr().Is4() || !r.Addr().IsPrivate() || r.Bits() < 22 || r.Bits() > 27 {
		return netip.Prefix{}, "Enter a private range from /22 to /27, such as 10.83.7.0/24."
	}
	return r.Masked(), ""
}

// ranges are where a range is looked for when nobody names one.
var ranges = []netip.Prefix{
	netip.MustParsePrefix("10.64.0.0/11"),
	netip.MustParsePrefix("172.16.0.0/16"),
	netip.MustParsePrefix("192.168.128.0/17"),
}

const rangeBits = 24

// ChooseRange is a range for the network name that overlaps nothing of taken.
// Where it begins to look depends on the name alone, so a plan that is made
// again for the apply comes to the same range.
func ChooseRange(name string, taken []netip.Prefix) (netip.Prefix, bool) {
	sum := sha256.Sum256([]byte(name))
	start := binary.BigEndian.Uint32(sum[:])
	var blocks []netip.Prefix
	for _, r := range ranges {
		n := uint32(1) << (rangeBits - r.Bits())
		for i := range n {
			block := (start%n + i) % n
			blocks = append(blocks, netip.PrefixFrom(nth(r, block<<(32-rangeBits)), rangeBits))
		}
	}
	return subnets.Free(blocks, rangeBits, taken)
}

// HostHalf is the lower half of the range r, which hosts have their addresses
// from, so that one rule of a firewall can name all of them. r may also be the
// address of a host with the length of the range.
func HostHalf(r netip.Prefix) netip.Prefix {
	return netip.PrefixFrom(r.Masked().Addr(), r.Bits()+1)
}

// DeviceHalf is the upper half of the range r, for devices.
func DeviceHalf(r netip.Prefix) netip.Prefix {
	return netip.PrefixFrom(nth(r, 1<<(31-r.Bits())), r.Bits()+1)
}

// NextAddress is the address that the next host or device gets in its half of
// the range: the one after last, which was given before it, or one that was
// given back only once the half is used up. A rule that somebody wrote for an
// old address so does not soon meet another machine. The first and the last
// address of the half are never given.
func NextAddress(half netip.Prefix, last netip.Addr, used []netip.Addr) (netip.Addr, bool) {
	n := uint32(1)<<(32-half.Bits()) - 2
	given := uint32(0)
	if half.Contains(last) {
		given = number(last) - number(half.Addr())
	}
	for i := range n {
		if a := nth(half, 1+(given+i)%n); !slices.Contains(used, a) {
			return a, true
		}
	}
	return netip.Addr{}, false
}

// number is the IPv4 address a as a number.
func number(a netip.Addr) uint32 {
	b := a.As4()
	return binary.BigEndian.Uint32(b[:])
}

// nth is the address n places after the first one of the IPv4 prefix p.
func nth(p netip.Prefix, n uint32) netip.Addr {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], number(p.Masked().Addr())+n)
	return netip.AddrFrom4(b)
}

// FreePort is the lowest port from first on that none of used holds.
func FreePort(first uint16, used ...[]uint16) (uint16, bool) {
	for p := first; p >= first; p++ {
		if !slices.ContainsFunc(used, func(ports []uint16) bool { return slices.Contains(ports, p) }) {
			return p, true
		}
	}
	return 0, false
}

// MTU is the largest one with which no packet between hosts leaves in two
// pieces. The sender's interface decides that, so the smallest one that any of
// them sends through counts for all. The second result names the host that has
// it; empty when none needs less than WireGuard's own.
func MTU(hosts []Host) (mtu int, of string) {
	path := MaxMTU + tunnelBytes
	narrow := func(h Host, mtu int) {
		if mtu > 0 && mtu < path {
			path, of = mtu, h.Name
		}
	}
	for i, h := range hosts {
		for j, o := range hosts {
			if i != j {
				narrow(h, h.mtuTo(o.Endpoint.Addr()))
			}
		}
	}
	if len(hosts) == 1 { // it is there for its devices, which come from anywhere
		narrow(hosts[0], hosts[0].mtuTo(netip.Addr{}))
	}
	return TunnelMTU(path), of
}

// TunnelMTU is the MTU of a network whose packets leave through an interface
// with the MTU path.
func TunnelMTU(path int) int { return max(MinMTU, min(MaxMTU, path-tunnelBytes)) }
