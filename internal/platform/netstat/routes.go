package netstat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/platform/netlink"
)

// ErrNoRoute is a lookup the kernel answers with an unreachable,
// prohibited or missing route.
var ErrNoRoute = errors.New("netstat: no route")

// sysClassNet is where the kernel lists the interfaces in sysfs.
var sysClassNet = "/sys/class/net"

// The route protocols (RTPROT_*) callers test for.
const (
	RouteProtoKernel uint8 = 2
	RouteProtoStatic uint8 = 4
	RouteProtoRA     uint8 = 9 // learned from IPv6 router advertisements
)

// routeTypes are the kernel's route types (RTN_*), by number.
var routeTypes = []string{
	"unspec", "unicast", "local", "broadcast", "anycast", "multicast",
	"blackhole", "unreachable", "prohibit", "throw", "nat", "xresolve",
}

// RouteQuery is one route lookup, as `ip route get` makes it: the kernel
// applies its policy rules and answers the route a packet would take.
type RouteQuery struct {
	Dst  netip.Addr // required
	Src  netip.Addr // optional: the packet's source address
	IIF  string     // optional: look up as for a packet received on this interface
	Mark uint32     // optional: the packet's firewall mark
	// Proto is the packet's IP protocol (optional). The kernel answers a
	// lookup only for TCP, UDP and, per family, ICMP or ICMPv6, and refuses
	// any other with EOPNOTSUPP.
	Proto   uint8
	SrcPort uint16 // optional: the packet's source port
	DstPort uint16 // optional: the packet's destination port
}

// Route is a route entry, or the answer to a lookup (whose Dst is the
// looked-up address as a host prefix). OutIface is empty for a route without
// an interface, such as a blackhole, or when the interface vanished before its
// name was read; OutIndex still holds the kernel's answer.
type Route struct {
	Type string
	// Table is the entry's table, or the table a lookup matched. While no
	// policy rule beyond the defaults exists the kernel merges the IPv4
	// local table into main, and a lookup then reports main for local
	// routes too.
	Table    uint32
	Protocol uint8
	Dst      netip.Prefix
	Gateway  netip.Addr
	PrefSrc  netip.Addr
	OutIndex int
	OutIface string
	Priority uint32
}

// RouteGet looks up the route for q.
func RouteGet(q RouteQuery) (Route, error) {
	if !q.Dst.IsValid() {
		return Route{}, errors.New("netstat: route lookup without a destination")
	}
	var iif uint32
	if q.IIF != "" {
		ifc, err := net.InterfaceByName(q.IIF)
		if err != nil {
			return Route{}, fmt.Errorf("netstat: interface %s: %w", q.IIF, err)
		}
		iif = uint32(ifc.Index) //nolint:gosec // G115: the kernel numbers interfaces from 1 as int32
	}
	body, err := routeRequest(q, iif)
	if err != nil {
		return Route{}, err
	}
	msgs, err := netlinkRequest(unix.RTM_GETROUTE, 0, body)
	r, err := routeLookupResult(q.Dst, msgs, err)
	if err != nil {
		return Route{}, err
	}
	r.OutIface = ifaceName(r.OutIndex, nil)
	return r, nil
}

// routeLookupResult turns the outcome of a lookup request into a route. The
// kernel answers a destination it cannot reach with an errno rather than a
// route, and a lookup has exactly one answer.
func routeLookupResult(dst netip.Addr, msgs [][]byte, err error) (Route, error) {
	if err != nil {
		var errno unix.Errno
		if errors.As(err, &errno) && (errno == unix.ENETUNREACH || errno == unix.EHOSTUNREACH || errno == unix.EACCES) {
			return Route{}, fmt.Errorf("%w to %s: %w", ErrNoRoute, dst, errno)
		}
		return Route{}, fmt.Errorf("netstat: route lookup: %w", err)
	}
	if len(msgs) != 1 {
		return Route{}, fmt.Errorf("netstat: route lookup answered %d messages", len(msgs))
	}
	rs, err := parseRoute(msgs[0])
	if err != nil {
		return Route{}, err
	}
	return rs[0], nil
}

// routeRequest encodes q as an RTM_GETROUTE body: struct rtmsg, then the
// destination, source, input interface index (0: none), mark, IP protocol
// and ports as attributes.
func routeRequest(q RouteQuery, iif uint32) ([]byte, error) {
	dst, src := q.Dst.Unmap(), q.Src.Unmap()
	family, bits := familyOf(dst)
	attrs := netlink.Attr(unix.RTA_DST, dst.AsSlice())
	srcLen := uint8(0)
	if src.IsValid() {
		if src.Is4() != dst.Is4() {
			return nil, errors.New("netstat: route lookup mixes address families")
		}
		attrs = append(attrs, netlink.Attr(unix.RTA_SRC, src.AsSlice())...)
		srcLen = bits
	}
	if iif != 0 {
		attrs = append(attrs, netlink.Attr(unix.RTA_IIF, nlUint32(iif))...)
	}
	if q.Mark != 0 {
		attrs = append(attrs, netlink.Attr(unix.RTA_MARK, nlUint32(q.Mark))...)
	}
	if q.Proto != 0 {
		attrs = append(attrs, netlink.Attr(unix.RTA_IP_PROTO, []byte{q.Proto})...)
	}
	if q.SrcPort != 0 {
		attrs = append(attrs, netlink.Attr(unix.RTA_SPORT, binary.BigEndian.AppendUint16(nil, q.SrcPort))...)
	}
	if q.DstPort != 0 {
		attrs = append(attrs, netlink.Attr(unix.RTA_DPORT, binary.BigEndian.AppendUint16(nil, q.DstPort))...)
	}
	return append(rtMsg(family, bits, srcLen, unix.RTM_F_LOOKUP_TABLE), attrs...), nil
}

// netlinkDump is the shape of netlinkRequest.
type netlinkDump func(typ, flags uint16, body []byte) ([][]byte, error)

func netlinkRequest(typ, flags uint16, body []byte) ([][]byte, error) {
	return netlink.Request(unix.NETLINK_ROUTE, typ, flags, body)
}

// Routes lists every route of every table for one family, a route with several
// next hops once for each of them.
func Routes(family Family) ([]Route, error) {
	return routesFrom(family, netlinkRequest)
}

func routesFrom(family Family, request netlinkDump) ([]Route, error) {
	af := uint8(unix.AF_INET)
	if family == IPv6 {
		af = unix.AF_INET6
	}
	msgs, err := request(unix.RTM_GETROUTE, unix.NLM_F_DUMP, rtMsg(af, 0, 0, 0))
	if err != nil {
		return nil, fmt.Errorf("netstat: route dump: %w", err)
	}
	names, err := ifaceNames()
	if err != nil {
		return nil, err
	}
	out := make([]Route, 0, len(msgs))
	for _, m := range msgs {
		if len(m) > 0 && m[0] != af {
			// A kernel that has no such family, as with ipv6.disable=1, answers
			// with the routes of all others.
			continue
		}
		rs, err := parseRoute(m)
		if err != nil {
			return nil, err
		}
		for _, r := range rs {
			r.OutIface = ifaceName(r.OutIndex, names)
			out = append(out, r)
		}
	}
	return out, nil
}

// Interface is a network interface with its addresses.
type Interface struct {
	Index    int
	Name     string
	MTU      int
	Up       bool // administratively up (IFF_UP)
	Running  bool // operationally up (IFF_RUNNING)
	Loopback bool
	// BridgePort is set for an interface enslaved to a bridge (sysfs brport).
	BridgePort bool
	Addrs      []netip.Prefix
}

// Interfaces lists the host's interfaces. The standard library reads them
// through rtnetlink.
func Interfaces() ([]Interface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("netstat: interfaces: %w", err)
	}
	out := make([]Interface, 0, len(ifs))
	for _, ifc := range ifs {
		addrs, err := ifc.Addrs()
		if err != nil {
			return nil, fmt.Errorf("netstat: addresses of %s: %w", ifc.Name, err)
		}
		i := Interface{
			Index:    ifc.Index,
			Name:     ifc.Name,
			MTU:      ifc.MTU,
			Up:       ifc.Flags&net.FlagUp != 0,
			Running:  ifc.Flags&net.FlagRunning != 0,
			Loopback: ifc.Flags&net.FlagLoopback != 0,
		}
		if _, err := os.Stat(filepath.Join(sysClassNet, ifc.Name, "brport")); err == nil {
			i.BridgePort = true
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			addr, ok := netip.AddrFromSlice(ipn.IP)
			if !ok {
				continue
			}
			ones, _ := ipn.Mask.Size()
			i.Addrs = append(i.Addrs, netip.PrefixFrom(addr.Unmap(), ones))
		}
		out = append(out, i)
	}
	return out, nil
}

// ifaceNames returns the names of the host's interfaces by their index.
func ifaceNames() (map[int]string, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("netstat: interfaces: %w", err)
	}
	names := make(map[int]string, len(ifs))
	for _, ifc := range ifs {
		names[ifc.Index] = ifc.Name
	}
	return names, nil
}

func ifaceName(index int, names map[int]string) string {
	if index == 0 {
		return ""
	}
	if names != nil {
		return names[index]
	}
	if ifc, err := net.InterfaceByIndex(index); err == nil {
		return ifc.Name
	}
	return ""
}

func familyOf(a netip.Addr) (family, bits uint8) {
	if a.Is4() {
		return unix.AF_INET, 32
	}
	return unix.AF_INET6, 128
}

// rtMsg encodes struct rtmsg: family, dst_len, src_len, tos, table,
// protocol, scope, type, then the 32-bit flags.
func rtMsg(family, dstLen, srcLen uint8, flags uint32) []byte {
	b := make([]byte, unix.SizeofRtMsg)
	b[0], b[1], b[2] = family, dstLen, srcLen
	binary.NativeEndian.PutUint32(b[8:], flags)
	return b
}

func nlUint32(v uint32) []byte {
	return binary.NativeEndian.AppendUint32(nil, v)
}

// parseRoute decodes an RTM_NEWROUTE payload: struct rtmsg, then
// attributes. A route with several next hops gives one Route for each.
func parseRoute(m []byte) ([]Route, error) {
	if len(m) < unix.SizeofRtMsg {
		return nil, fmt.Errorf("netstat: route message of %d bytes", len(m))
	}
	family, dstLen := m[0], int(m[1])
	r := Route{Table: uint32(m[4]), Protocol: m[5], Type: "unknown"}
	if int(m[7]) < len(routeTypes) {
		r.Type = routeTypes[m[7]]
	}
	var dst netip.Addr
	var hops []byte
	err := netlink.Walk(m[unix.SizeofRtMsg:], func(typ uint16, v []byte) error {
		switch typ {
		case unix.RTA_DST:
			dst, _ = netip.AddrFromSlice(v)
		case unix.RTA_GATEWAY:
			r.Gateway, _ = netip.AddrFromSlice(v)
		case unix.RTA_PREFSRC:
			r.PrefSrc, _ = netip.AddrFromSlice(v)
		case unix.RTA_OIF:
			if len(v) == 4 {
				r.OutIndex = int(binary.NativeEndian.Uint32(v))
			}
		case unix.RTA_PRIORITY:
			if len(v) == 4 {
				r.Priority = binary.NativeEndian.Uint32(v)
			}
		case unix.RTA_TABLE:
			if len(v) == 4 {
				r.Table = binary.NativeEndian.Uint32(v)
			}
		case unix.RTA_MULTIPATH:
			hops = v
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("netstat: route: %w", err)
	}
	if !dst.IsValid() {
		dst = netip.IPv4Unspecified()
		if family == unix.AF_INET6 {
			dst = netip.IPv6Unspecified()
		}
	}
	if r.Dst, err = dst.Prefix(dstLen); err != nil {
		return nil, fmt.Errorf("netstat: route destination %s/%d: %w", dst, dstLen, err)
	}
	var out []Route
	// A struct rtnexthop is its length, two bytes of flags and weight and the
	// interface, with attributes of its own behind it.
	for len(hops) >= unix.SizeofRtNexthop {
		l := int(binary.NativeEndian.Uint16(hops[0:]))
		if l < unix.SizeofRtNexthop || l > len(hops) {
			return nil, fmt.Errorf("netstat: next hop of length %d in %d bytes", l, len(hops))
		}
		hop := r
		hop.OutIndex = int(binary.NativeEndian.Uint32(hops[4:]))
		err := netlink.Walk(hops[unix.SizeofRtNexthop:l], func(typ uint16, v []byte) error {
			if typ == unix.RTA_GATEWAY {
				hop.Gateway, _ = netip.AddrFromSlice(v)
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("netstat: next hop: %w", err)
		}
		out = append(out, hop)
		hops = hops[min((l+3)&^3, len(hops)):] // each starts at a multiple of 4 bytes
	}
	if out == nil {
		out = []Route{r}
	}
	return out, nil
}
