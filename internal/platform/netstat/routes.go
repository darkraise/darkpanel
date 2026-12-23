package netstat

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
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
	attrs := nlAttr(unix.RTA_DST, dst.AsSlice())
	srcLen := uint8(0)
	if src.IsValid() {
		if src.Is4() != dst.Is4() {
			return nil, errors.New("netstat: route lookup mixes address families")
		}
		attrs = append(attrs, nlAttr(unix.RTA_SRC, src.AsSlice())...)
		srcLen = bits
	}
	if iif != 0 {
		attrs = append(attrs, nlAttr(unix.RTA_IIF, nlUint32(iif))...)
	}
	if q.Mark != 0 {
		attrs = append(attrs, nlAttr(unix.RTA_MARK, nlUint32(q.Mark))...)
	}
	if q.Proto != 0 {
		attrs = append(attrs, nlAttr(unix.RTA_IP_PROTO, []byte{q.Proto})...)
	}
	if q.SrcPort != 0 {
		attrs = append(attrs, nlAttr(unix.RTA_SPORT, binary.BigEndian.AppendUint16(nil, q.SrcPort))...)
	}
	if q.DstPort != 0 {
		attrs = append(attrs, nlAttr(unix.RTA_DPORT, binary.BigEndian.AppendUint16(nil, q.DstPort))...)
	}
	return append(rtMsg(family, bits, srcLen, unix.RTM_F_LOOKUP_TABLE), attrs...), nil
}

// netlinkDump is the shape of netlinkRequest.
type netlinkDump func(typ, flags uint16, body []byte) ([][]byte, error)

// dumpAttempts is how many times an interrupted dump is tried.
const dumpAttempts = 3

// retryDump runs dump again when the kernel reports that a table changed
// while it was being read, and returns the last result.
func retryDump(dump func() ([][]byte, error)) ([][]byte, error) {
	var msgs [][]byte
	var err error
	for range dumpAttempts {
		msgs, err = dump()
		if !errors.Is(err, errDumpInterrupted) {
			return msgs, err
		}
	}
	return msgs, err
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
	msgs, err := retryDump(func() ([][]byte, error) {
		return request(unix.RTM_GETROUTE, unix.NLM_F_DUMP, rtMsg(af, 0, 0, 0))
	})
	if err != nil {
		return nil, fmt.Errorf("netstat: route dump: %w", err)
	}
	names, err := ifaceNames()
	if err != nil {
		return nil, err
	}
	out := make([]Route, 0, len(msgs))
	for _, m := range msgs {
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

// nlAttr encodes one attribute, padded to 4 bytes.
func nlAttr(typ uint16, payload []byte) []byte {
	n := unix.SizeofRtAttr + len(payload)
	b := make([]byte, nlAlign(n))
	binary.NativeEndian.PutUint16(b[0:], uint16(n)) //nolint:gosec // G115: an attribute holds a few bytes
	binary.NativeEndian.PutUint16(b[2:], typ)
	copy(b[unix.SizeofRtAttr:], payload)
	return b
}

func nlAlign(n int) int { return (n + 3) &^ 3 }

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
	err := eachAttr(m[unix.SizeofRtMsg:], func(typ uint16, v []byte) {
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
	})
	if err != nil {
		return nil, err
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
		err := eachAttr(hops[unix.SizeofRtNexthop:l], func(typ uint16, v []byte) {
			if typ == unix.RTA_GATEWAY {
				hop.Gateway, _ = netip.AddrFromSlice(v)
			}
		})
		if err != nil {
			return nil, err
		}
		out = append(out, hop)
		hops = hops[min(nlAlign(l), len(hops)):]
	}
	if out == nil {
		out = []Route{r}
	}
	return out, nil
}

// eachAttr calls f with the type and the value of each attribute in b.
func eachAttr(b []byte, f func(typ uint16, v []byte)) error {
	for len(b) >= unix.SizeofRtAttr {
		l := int(binary.NativeEndian.Uint16(b[0:]))
		if l < unix.SizeofRtAttr || l > len(b) {
			return fmt.Errorf("netstat: route attribute of length %d in %d bytes", l, len(b))
		}
		f(binary.NativeEndian.Uint16(b[2:]), b[unix.SizeofRtAttr:l])
		b = b[min(nlAlign(l), len(b)):]
	}
	return nil
}

// netlinkTimeout bounds the whole answer to one request, however many
// datagrams from other senders arrive meanwhile.
const netlinkTimeout = 5 * time.Second

// errNetlinkTimeout is a request whose answer did not complete within
// netlinkTimeout.
var errNetlinkTimeout = fmt.Errorf("netstat: no netlink answer within %s: %w", netlinkTimeout, os.ErrDeadlineExceeded)

// netlinkRequest sends one rtnetlink request and returns the payloads of
// its answer: one message, or every message of a dump. An error message
// is returned as its errno.
func netlinkRequest(typ, flags uint16, body []byte) ([][]byte, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return nil, fmt.Errorf("netstat: netlink socket: %w", err)
	}
	defer func() { _ = unix.Close(fd) }()
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return nil, fmt.Errorf("netstat: netlink bind: %w", err)
	}
	// A random sequence number keeps another local process from predicting
	// the one that identifies this request's answer.
	var rnd [4]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, fmt.Errorf("netstat: netlink sequence: %w", err)
	}
	seq := binary.NativeEndian.Uint32(rnd[:])
	msg := make([]byte, unix.SizeofNlMsghdr, unix.SizeofNlMsghdr+len(body))
	binary.NativeEndian.PutUint32(msg[0:], uint32(unix.SizeofNlMsghdr+len(body))) //nolint:gosec // G115: a request is well under 64 KiB
	binary.NativeEndian.PutUint16(msg[4:], typ)
	binary.NativeEndian.PutUint16(msg[6:], unix.NLM_F_REQUEST|flags)
	binary.NativeEndian.PutUint32(msg[8:], seq)
	msg = append(msg, body...)
	deadline := time.Now().Add(netlinkTimeout)
	if err := unix.Sendto(fd, msg, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return nil, fmt.Errorf("netstat: netlink send: %w", err)
	}
	r := netlinkReader{
		recv: func(buf []byte) (int, unix.Sockaddr, error) { return unix.Recvfrom(fd, buf, 0) },
		setWait: func(d time.Duration) error {
			// NsecToTimeval rounds up to a microsecond, so a positive wait
			// never becomes the zero timeout, which would block forever.
			tv := unix.NsecToTimeval(d.Nanoseconds())
			return unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
		},
		now: time.Now,
	}
	return r.answer(seq, flags&unix.NLM_F_DUMP != 0, deadline)
}

// netlinkReader receives the answer to one request: recv reads a datagram,
// setWait sets how long the next recv may wait, and now is the clock. Tests
// replace all three.
type netlinkReader struct {
	recv    func(buf []byte) (int, unix.Sockaddr, error)
	setWait func(time.Duration) error
	now     func() time.Time
}

// answer reads the datagrams answering request seq until the answer is
// complete. Each read waits only for what remains until deadline, because a
// local process that knows the socket's port id can send datagrams, which
// are dropped, and a timeout restarted per read would let it keep the
// request waiting forever.
func (r netlinkReader) answer(seq uint32, dump bool, deadline time.Time) ([][]byte, error) {
	var out [][]byte
	buf := make([]byte, 1<<16)
	for {
		wait := deadline.Sub(r.now())
		if wait <= 0 {
			return nil, errNetlinkTimeout
		}
		if err := r.setWait(wait); err != nil {
			return nil, fmt.Errorf("netstat: netlink timeout: %w", err)
		}
		n, from, err := r.recv(buf)
		if errors.Is(err, unix.EAGAIN) {
			return nil, errNetlinkTimeout
		}
		if err != nil {
			return nil, fmt.Errorf("netstat: netlink receive: %w", err)
		}
		if !fromKernel(from) {
			continue
		}
		msgs, done, err := parseNetlink(buf[:n], seq)
		if err != nil {
			return nil, err
		}
		out = append(out, msgs...)
		if done || (!dump && len(out) > 0) {
			return out, nil
		}
	}
}

// fromKernel reports whether a datagram's sender is the kernel, which has
// netlink port id 0. Any other process can unicast datagrams to this socket,
// and its answers must not be taken for the kernel's.
func fromKernel(from unix.Sockaddr) bool {
	sa, ok := from.(*unix.SockaddrNetlink)
	return ok && sa.Pid == 0
}

// errDumpInterrupted is returned when the kernel flags a dump as
// inconsistent because the table changed while it was being read.
var errDumpInterrupted = errors.New("netstat: netlink dump interrupted by a concurrent change")

// parseNetlink splits one datagram into message payloads. done reports a
// NLMSG_DONE or a zero error (an acknowledgement); a non-zero error, also in
// the status a NLMSG_DONE carries, is returned as its errno.
func parseNetlink(b []byte, seq uint32) (msgs [][]byte, done bool, err error) {
	for len(b) > 0 {
		if len(b) < unix.SizeofNlMsghdr {
			return nil, false, fmt.Errorf("netstat: netlink header of %d bytes", len(b))
		}
		l := int(binary.NativeEndian.Uint32(b[0:]))
		typ := binary.NativeEndian.Uint16(b[4:])
		flags := binary.NativeEndian.Uint16(b[6:])
		if l < unix.SizeofNlMsghdr || l > len(b) {
			return nil, false, fmt.Errorf("netstat: netlink message of length %d in %d bytes", l, len(b))
		}
		payload := b[unix.SizeofNlMsghdr:l]
		if got := binary.NativeEndian.Uint32(b[8:]); got != seq {
			return nil, false, fmt.Errorf("netstat: netlink answer with sequence %d, want %d", got, seq)
		}
		if flags&unix.NLM_F_DUMP_INTR != 0 {
			return nil, false, errDumpInterrupted
		}
		switch typ {
		case unix.NLMSG_DONE:
			if len(payload) >= 4 {
				if code := int32(binary.NativeEndian.Uint32(payload)); code != 0 { //nolint:gosec // G115: the status field is a signed errno
					return nil, false, unix.Errno(-code) //nolint:gosec // G115: the kernel sends a negative errno
				}
			}
			return msgs, true, nil
		case unix.NLMSG_ERROR:
			if len(payload) < 4 {
				return nil, false, errors.New("netstat: truncated netlink error")
			}
			if code := int32(binary.NativeEndian.Uint32(payload)); code != 0 { //nolint:gosec // G115: the error field is a signed errno
				return nil, false, unix.Errno(-code) //nolint:gosec // G115: the kernel sends a negative errno
			}
			return msgs, true, nil
		default:
			msgs = append(msgs, append([]byte(nil), payload...))
		}
		b = b[min(nlAlign(l), len(b)):]
	}
	return msgs, false, nil
}
