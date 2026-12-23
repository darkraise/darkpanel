package netstat

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/platform/netlink"
)

// rtRoute builds an RTM_NEWROUTE payload.
func rtRoute(family, dstLen, table, proto, typ uint8, attrs ...[]byte) []byte {
	b := rtMsg(family, dstLen, 0, 0)
	b[4], b[5], b[7] = table, proto, typ
	for _, a := range attrs {
		b = append(b, a...)
	}
	return b
}

func TestParseRoute(t *testing.T) {
	// The header's table byte and the attribute differ so that ignoring the
	// attribute, which carries tables above 255, fails the comparison.
	m := rtRoute(unix.AF_INET6, 0, 252, RouteProtoRA, unix.RTN_UNICAST,
		netlink.Attr(unix.RTA_TABLE, nlUint32(1000)),
		netlink.Attr(unix.RTA_GATEWAY, netip.MustParseAddr("fe80::1").AsSlice()),
		netlink.Attr(unix.RTA_OIF, nlUint32(2)),
		netlink.Attr(unix.RTA_PRIORITY, nlUint32(1024)),
		netlink.Attr(unix.RTA_CACHEINFO, make([]byte, 32)),
	)
	r, err := parseRoute(m)
	if err != nil {
		t.Fatal(err)
	}
	want := []Route{{
		Type: "unicast", Table: 1000, Protocol: RouteProtoRA, Dst: netip.MustParsePrefix("::/0"),
		Gateway: netip.MustParseAddr("fe80::1"), OutIndex: 2, Priority: 1024,
	}}
	if !slices.Equal(r, want) {
		t.Fatalf("route = %+v, want %+v", r, want)
	}

	m = rtRoute(unix.AF_INET, 32, unix.RT_TABLE_LOCAL, RouteProtoKernel, unix.RTN_LOCAL,
		netlink.Attr(unix.RTA_DST, netip.MustParseAddr("127.0.0.1").AsSlice()),
		netlink.Attr(unix.RTA_PREFSRC, netip.MustParseAddr("127.0.0.1").AsSlice()),
	)
	want = []Route{{Type: "local", Table: unix.RT_TABLE_LOCAL, Protocol: RouteProtoKernel, Dst: netip.MustParsePrefix("127.0.0.1/32"),
		PrefSrc: netip.MustParseAddr("127.0.0.1")}}
	if r, err = parseRoute(m); err != nil || !slices.Equal(r, want) {
		t.Fatalf("lookup answer = %+v, %v; want %+v", r, err, want)
	}

	for name, bad := range map[string][]byte{
		"short header":   {2, 0, 0},
		"attr too long":  append(rtRoute(unix.AF_INET, 0, 254, 0, 1), 0xff, 0, 1, 0),
		"attr too short": append(rtRoute(unix.AF_INET, 0, 254, 0, 1), 2, 0, 1, 0),
		"dst length":     rtRoute(unix.AF_INET, 33, 254, 0, 1),
		"hop too long":   rtRoute(unix.AF_INET, 0, 254, 0, 1, netlink.Attr(unix.RTA_MULTIPATH, []byte{12, 0, 0, 0, 2, 0, 0, 0})),
		"hop too short":  rtRoute(unix.AF_INET, 0, 254, 0, 1, netlink.Attr(unix.RTA_MULTIPATH, []byte{4, 0, 0, 0, 2, 0, 0, 0})),
		"hop's gateway":  rtRoute(unix.AF_INET, 0, 254, 0, 1, netlink.Attr(unix.RTA_MULTIPATH, []byte{12, 0, 0, 0, 2, 0, 0, 0, 9, 0, 5, 0})),
	} {
		if _, err := parseRoute(bad); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
}

// TestParseRouteNextHops: a route with several next hops is listed once for
// each of them. The messages are Linux 7.0's for `ip route add default nexthop
// via <gateway> dev eth0 nexthop via <gateway> dev eth1`.
// TestRoutesOfFamily: the kernel answers for a family that it has not with the
// routes of the others, as Linux 7.0 does for AF_X25.
func TestRoutesOfFamily(t *testing.T) {
	v4 := rtRoute(unix.AF_INET, 0, unix.RT_TABLE_MAIN, RouteProtoStatic, unix.RTN_UNICAST, netlink.Attr(unix.RTA_GATEWAY, netip.MustParseAddr("192.0.2.254").AsSlice()))
	v6 := rtRoute(unix.AF_INET6, 0, unix.RT_TABLE_MAIN, RouteProtoRA, unix.RTN_UNICAST, netlink.Attr(unix.RTA_GATEWAY, netip.MustParseAddr("fe80::1").AsSlice()))
	for _, tt := range []struct {
		family Family
		answer [][]byte
		want   string
	}{
		{IPv4, [][]byte{v4}, "0.0.0.0/0"},
		{IPv6, [][]byte{v6}, "::/0"},
		{IPv6, [][]byte{v4, v4}, ""},
	} {
		routes, err := routesFrom(tt.family, func(uint16, uint16, []byte) ([][]byte, error) { return tt.answer, nil })
		got := ""
		for _, r := range routes {
			got += r.Dst.String()
		}
		if err != nil || got != tt.want {
			t.Errorf("the routes of family %v: %q, %v; want %q", tt.family, got, err, tt.want)
		}
	}
}

func TestParseRouteNextHops(t *testing.T) {
	for _, tt := range []struct {
		msg, dst string
		priority uint32
		gateways [2]string
	}{
		{"02000000fe0300010000000008000f00fe00000024000900100000000300000008000500c6120001100000000500000008000500c6120101",
			"0.0.0.0/0", 0, [2]string{"198.18.0.1", "198.18.1.1"}},
		{"0a000000fe0300010000000008000f00fe00000008000600000400003c0009001c000000030000001400050020010db80000000000000000000000011c00000005000000" +
			"14000500fe80000000000000000000000000000124000c0000000000000000000000000000000000000000000000000000000000000000000500140000000000",
			"::/0", 1024, [2]string{"2001:db8::1", "fe80::1"}},
	} {
		m, err := hex.DecodeString(tt.msg)
		if err != nil {
			t.Fatal(err)
		}
		var want []Route
		for i, index := range []int{3, 5} {
			want = append(want, Route{Type: "unicast", Table: unix.RT_TABLE_MAIN, Protocol: unix.RTPROT_BOOT, Dst: netip.MustParsePrefix(tt.dst),
				Gateway: netip.MustParseAddr(tt.gateways[i]), OutIndex: index, Priority: tt.priority})
		}
		if got, err := parseRoute(m); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %+v, %v; want %+v", tt.dst, got, err, want)
		}
	}
}

func TestRouteLookupResult(t *testing.T) {
	dst := netip.MustParseAddr("192.0.2.1")
	for _, errno := range []unix.Errno{unix.ENETUNREACH, unix.EHOSTUNREACH, unix.EACCES} {
		_, err := routeLookupResult(dst, nil, fmt.Errorf("netstat: wrapped: %w", errno))
		if !errors.Is(err, ErrNoRoute) || !errors.Is(err, errno) {
			t.Errorf("%v: err = %v, want ErrNoRoute wrapping the errno", errno, err)
		}
	}
	if _, err := routeLookupResult(dst, nil, unix.EPERM); err == nil || errors.Is(err, ErrNoRoute) || !errors.Is(err, unix.EPERM) {
		t.Errorf("EPERM err = %v, want a plain failure", err)
	}
	one := rtRoute(unix.AF_INET, 32, 254, RouteProtoKernel, unix.RTN_UNICAST, netlink.Attr(unix.RTA_DST, dst.AsSlice()))
	for _, msgs := range [][][]byte{nil, {one, one}} {
		if _, err := routeLookupResult(dst, msgs, nil); err == nil || !strings.Contains(err.Error(), "answered") {
			t.Errorf("%d messages: err = %v", len(msgs), err)
		}
	}
	r, err := routeLookupResult(dst, [][]byte{one}, nil)
	if err != nil || r.Dst != netip.MustParsePrefix("192.0.2.1/32") {
		t.Fatalf("one message = %+v, %v", r, err)
	}
}

func TestRouteGetRefusals(t *testing.T) {
	if _, err := RouteGet(RouteQuery{}); err == nil || !strings.Contains(err.Error(), "without a destination") {
		t.Fatalf("empty query err = %v", err)
	}
	q := RouteQuery{Dst: netip.MustParseAddr("192.0.2.1"), Src: netip.MustParseAddr("2001:db8::1")}
	if _, err := RouteGet(q); err == nil || !strings.Contains(err.Error(), "mixes address families") {
		t.Fatalf("mixed families err = %v", err)
	}
	q = RouteQuery{Dst: netip.MustParseAddr("192.0.2.1"), IIF: "no-such-if0"}
	if _, err := RouteGet(q); err == nil || !strings.Contains(err.Error(), "no-such-if0") {
		t.Fatalf("unknown interface err = %v", err)
	}
}

func TestRouteRequest(t *testing.T) {
	q := RouteQuery{Dst: netip.MustParseAddr("::ffff:192.0.2.1"), Src: netip.MustParseAddr("192.0.2.2"), Mark: 0x40000,
		Proto: unix.IPPROTO_TCP, SrcPort: 443, DstPort: 8443}
	b, err := routeRequest(q, 7)
	if err != nil {
		t.Fatal(err)
	}
	if b[0] != unix.AF_INET || b[1] != 32 || b[2] != 32 || binary.NativeEndian.Uint32(b[8:]) != unix.RTM_F_LOOKUP_TABLE {
		t.Fatalf("rtmsg = %v", b[:unix.SizeofRtMsg])
	}
	got := map[uint16][]byte{}
	if err := netlink.Walk(b[unix.SizeofRtMsg:], func(typ uint16, v []byte) error { got[typ] = v; return nil }); err != nil {
		t.Fatal(err)
	}
	want := map[uint16][]byte{
		unix.RTA_DST:      {192, 0, 2, 1},
		unix.RTA_SRC:      {192, 0, 2, 2},
		unix.RTA_IIF:      nlUint32(7),
		unix.RTA_MARK:     nlUint32(0x40000),
		unix.RTA_IP_PROTO: {unix.IPPROTO_TCP},
		unix.RTA_SPORT:    {0x01, 0xbb},
		unix.RTA_DPORT:    {0x20, 0xfb},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("attributes = %v, want %v", got, want)
	}
	b, err = routeRequest(RouteQuery{Dst: netip.MustParseAddr("2001:db8::1")}, 0)
	if err != nil || b[0] != unix.AF_INET6 || b[1] != 128 || b[2] != 0 || len(b) != unix.SizeofRtMsg+unix.SizeofRtAttr+16 {
		t.Fatalf("IPv6 request = %v, %v", b, err)
	}
}

// The live tests ask the running kernel about loopback, which every Linux
// host and container has up; a fresh network namespace (unshare -n) has it
// down and without addresses, so they skip there.
func TestRouteGetLive(t *testing.T) {
	lrNeedLoopbackUp(t)
	r, err := RouteGet(RouteQuery{Dst: netip.MustParseAddr("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	if r.Type != "local" || r.OutIface != "lo" || r.Dst != netip.MustParsePrefix("127.0.0.1/32") {
		t.Fatalf("route to 127.0.0.1 = %+v", r)
	}
	back, err := RouteGet(RouteQuery{Dst: netip.MustParseAddr("::ffff:127.0.0.1"), Src: netip.MustParseAddr("127.0.0.1")})
	if err != nil || back.OutIface != "lo" {
		t.Fatalf("reverse lookup from the local address = %+v, %v", back, err)
	}
	if !lrHasIPv6Loopback(t) {
		return
	}
	r6, err := RouteGet(RouteQuery{Dst: netip.MustParseAddr("::1")})
	if err != nil || r6.Type != "local" || r6.OutIface != "lo" {
		t.Fatalf("route to ::1 = %+v, %v", r6, err)
	}
}

// TestRouteGetIncomingLive looks up an incoming flow: a packet from a
// documentation address arriving on the default route's interface for that
// interface's own address is delivered locally. It uses the default route's
// interface so reverse-path filtering accepts the source.
func TestRouteGetIncomingLive(t *testing.T) {
	routes, err := Routes(IPv4)
	if err != nil {
		t.Fatal(err)
	}
	// The kernel answers a lookup through a blackhole or prohibit default
	// route with an error, so only a unicast one can carry the flow.
	i := slices.IndexFunc(routes, func(r Route) bool {
		return r.Table == unix.RT_TABLE_MAIN && r.Dst == netip.MustParsePrefix("0.0.0.0/0")
	})
	if i < 0 {
		t.Skip("no IPv4 default route")
	}
	if routes[i].Type != "unicast" {
		t.Skipf("the IPv4 default route is %s, not unicast", routes[i].Type)
	}
	remote := netip.MustParseAddr("192.0.2.10")
	out, err := RouteGet(RouteQuery{Dst: remote})
	if errors.Is(err, ErrNoRoute) {
		t.Skip("no IPv4 default route")
	}
	if err != nil {
		t.Fatal(err)
	}
	ifs, err := Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range ifs {
		if i.Name != out.OutIface {
			continue
		}
		for _, a := range i.Addrs {
			if !a.Addr().Is4() {
				continue
			}
			in, err := RouteGet(RouteQuery{Dst: a.Addr(), Src: remote, IIF: i.Name})
			if err != nil || in.Type != "local" || in.OutIface != "lo" {
				t.Fatalf("incoming %s on %s = %+v, %v", a.Addr(), i.Name, in, err)
			}
			return
		}
	}
	t.Skipf("default route interface %q has no IPv4 address", out.OutIface)
}

func TestRoutesAndInterfacesLive(t *testing.T) {
	lrNeedLoopbackUp(t)
	routes, err := Routes(IPv4)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range routes {
		if r.Type == "local" && r.Table == unix.RT_TABLE_LOCAL && r.Dst == netip.MustParsePrefix("127.0.0.0/8") && r.OutIface == "lo" {
			found = true
		}
	}
	if !found {
		t.Fatalf("no local 127.0.0.0/8 route on lo in %+v", routes)
	}
	if _, err := Routes(IPv6); err != nil {
		t.Fatal(err)
	}
	ifs, err := Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	mtu, err := os.ReadFile("/sys/class/net/lo/mtu")
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range ifs {
		if i.Name == "lo" {
			if !i.Loopback || !i.Up || strconv.Itoa(i.MTU) != strings.TrimSpace(string(mtu)) || !slices.Contains(i.Addrs, netip.MustParsePrefix("127.0.0.1/8")) {
				t.Fatalf("lo = %+v, want it up with the MTU %s", i, mtu)
			}
			return
		}
	}
	t.Fatalf("no lo in %+v", ifs)
}

// lrNeedLoopbackUp skips unless lo is up in this network namespace. It asks
// through an ioctl, not the netlink code under test, so a fault there cannot
// turn the live tests into skips.
func lrNeedLoopbackUp(t *testing.T) {
	t.Helper()
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd) //nolint:errcheck // a datagram socket that sent nothing
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		t.Fatalf("read the flags of lo: %v", err)
	}
	if ifr.Uint16()&unix.IFF_UP == 0 {
		t.Skip("lo is down in this network namespace, as in a fresh one")
	}
}

func lrHasIPv6Loopback(t *testing.T) bool {
	t.Helper()
	ifs, err := Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range ifs {
		if i.Name == "lo" && slices.Contains(i.Addrs, netip.MustParsePrefix("::1/128")) {
			return true
		}
	}
	return false
}

// TestInterfacesBridgePort: an interface whose sysfs directory holds brport
// is a bridge port; one without it is not.
func TestInterfacesBridgePort(t *testing.T) {
	for _, tc := range []struct {
		name   string
		brport bool
	}{{"an enslaved interface", true}, {"a free interface", false}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.brport {
				if err := os.MkdirAll(filepath.Join(dir, "lo", "brport"), 0o750); err != nil {
					t.Fatal(err)
				}
			}
			old := sysClassNet
			sysClassNet = dir
			t.Cleanup(func() { sysClassNet = old })
			ifs, err := Interfaces()
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(ifs, func(i Interface) bool { return i.Name == "lo" })
			if i < 0 {
				t.Skip("no lo interface on this host")
			}
			if ifs[i].BridgePort != tc.brport {
				t.Errorf("lo BridgePort = %v, want %v", ifs[i].BridgePort, tc.brport)
			}
		})
	}
}
