package netstat

import (
	"errors"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// ifAddr builds an RTM_NEWADDR payload for interface 2: struct ifaddrmsg,
// then attrs.
func ifAddr(family, prefixLen, flags uint8, attrs ...[]byte) []byte {
	b := append([]byte{family, prefixLen, flags, 0}, nlUint32(2)...)
	for _, a := range attrs {
		b = append(b, a...)
	}
	return b
}

func TestParseAddress(t *testing.T) {
	addr := func(typ uint16, s string) []byte { return nlAttr(typ, netip.MustParseAddr(s).AsSlice()) }
	prefix := netip.MustParsePrefix
	const permanent = unix.IFA_F_PERMANENT
	for _, tt := range []struct {
		name string
		m    []byte
		want Address
	}{
		{"IPv4", ifAddr(unix.AF_INET, 24, permanent, addr(unix.IFA_ADDRESS, "203.0.113.10"), addr(unix.IFA_LOCAL, "203.0.113.10"),
			addr(unix.IFA_BROADCAST, "203.0.113.255"), nlAttr(unix.IFA_LABEL, []byte("eth0\x00")), nlAttr(unix.IFA_CACHEINFO, make([]byte, 16))),
			Address{Prefix: prefix("203.0.113.10/24")}},
		{"a second IPv4 address, whose flag is the one of temporary IPv6 addresses",
			ifAddr(unix.AF_INET, 24, permanent|unix.IFA_F_SECONDARY, addr(unix.IFA_LOCAL, "203.0.113.11")), Address{Prefix: prefix("203.0.113.11/24")}},
		{"an IPv4 address that is no source for new connections",
			ifAddr(unix.AF_INET, 32, permanent|unix.IFA_F_DEPRECATED, addr(unix.IFA_LOCAL, "203.0.113.12")), Address{Prefix: prefix("203.0.113.12/32")}},
		{"the own end of an IPv4 tunnel", ifAddr(unix.AF_INET, 32, permanent, addr(unix.IFA_ADDRESS, "198.51.100.1"), addr(unix.IFA_LOCAL, "198.51.100.2")),
			Address{Prefix: prefix("198.51.100.2/32")}},
		{"the own end of an IPv6 tunnel", ifAddr(unix.AF_INET6, 128, permanent, addr(unix.IFA_LOCAL, "2001:db8::2"), addr(unix.IFA_ADDRESS, "2001:db8::1")),
			Address{Prefix: prefix("2001:db8::2/128")}},
		{"IPv6", ifAddr(unix.AF_INET6, 64, permanent, addr(unix.IFA_ADDRESS, "2001:db8::10")), Address{Prefix: prefix("2001:db8::10/64")}},
		{"temporary", ifAddr(unix.AF_INET6, 64, unix.IFA_F_TEMPORARY, addr(unix.IFA_ADDRESS, "2001:db8::11")),
			Address{Prefix: prefix("2001:db8::11/64"), Temporary: true}},
		{"deprecated", ifAddr(unix.AF_INET6, 64, unix.IFA_F_DEPRECATED, addr(unix.IFA_ADDRESS, "2001:db8::12")),
			Address{Prefix: prefix("2001:db8::12/64"), Deprecated: true}},
		{"tentative", ifAddr(unix.AF_INET6, 64, permanent|unix.IFA_F_TENTATIVE, addr(unix.IFA_ADDRESS, "2001:db8::13")),
			Address{Prefix: prefix("2001:db8::13/64"), Tentative: true}},
		{"another family", ifAddr(unix.AF_PHONET, 0, 0, nlAttr(unix.IFA_LOCAL, []byte{1})), Address{}},
	} {
		if got, index, err := parseAddress(tt.m); err != nil || got != tt.want || index != 2 {
			t.Errorf("%s: %+v on interface %d, %v; want %+v on 2", tt.name, got, index, err, tt.want)
		}
	}

	v4 := addr(unix.IFA_LOCAL, "203.0.113.10")
	for name, bad := range map[string][]byte{
		"no message":              nil,
		"short header":            {unix.AF_INET, 24, 0, 0, 2, 0, 0},
		"no address":              ifAddr(unix.AF_INET, 24, 0, nlAttr(unix.IFA_LABEL, []byte("eth0\x00"))),
		"prefix too long":         ifAddr(unix.AF_INET, 33, 0, v4),
		"address of three bytes":  ifAddr(unix.AF_INET, 24, 0, nlAttr(unix.IFA_LOCAL, []byte{1, 2, 3})),
		"address of other family": ifAddr(unix.AF_INET6, 24, 0, v4),
		"attribute too long":      append(ifAddr(unix.AF_INET, 24, 0, v4), 0xff, 0, unix.IFA_LOCAL, 0),
		"attribute too short":     append(ifAddr(unix.AF_INET, 24, 0, v4), 2, 0, unix.IFA_LOCAL, 0),
	} {
		if got, _, err := parseAddress(bad); err == nil {
			t.Errorf("%s: parsed as %+v", name, got)
		}
	}
}

// TestAddressesDump: one dump asks for both families, is made again when an
// address changed meanwhile, and leaves out what is no IP address. An
// interface that is gone has no name.
func TestAddressesDump(t *testing.T) {
	calls := 0
	got, err := addressesFrom(func(typ, flags uint16, body []byte) ([][]byte, error) {
		if typ != unix.RTM_GETADDR || flags != unix.NLM_F_DUMP || len(body) != unix.SizeofIfAddrmsg || body[0] != unix.AF_UNSPEC {
			t.Errorf("request %d with flags %#x and body %v, want a dump of the addresses of every family", typ, flags, body)
		}
		if calls++; calls == 1 {
			return nil, errDumpInterrupted
		}
		gone := ifAddr(unix.AF_INET, 24, 0, nlAttr(unix.IFA_LOCAL, []byte{203, 0, 113, 10}))
		copy(gone[4:], nlUint32(1<<30))
		return [][]byte{ifAddr(unix.AF_PHONET, 0, 0), gone}, nil
	})
	if want := []Address{{Prefix: netip.MustParsePrefix("203.0.113.10/24")}}; err != nil || calls != 2 || !slices.Equal(got, want) {
		t.Errorf("addresses = %+v, %v after %d dumps; want %+v after 2", got, err, calls, want)
	}
	broken := func(uint16, uint16, []byte) ([][]byte, error) { return [][]byte{{1}}, nil }
	if _, err := addressesFrom(broken); err == nil {
		t.Error("a message that does not parse was passed over")
	}
	boom := errors.New("boom")
	if _, err := addressesFrom(func(uint16, uint16, []byte) ([][]byte, error) { return nil, boom }); !errors.Is(err, boom) ||
		!strings.Contains(err.Error(), "address dump") {
		t.Errorf("a failed dump: %v", err)
	}
}

// TestAddressesLive holds the kernel's answer to what the standard library
// reads: the same addresses on the same interfaces. An address may come or go
// between the two reads, so only a difference that stays counts.
func TestAddressesLive(t *testing.T) {
	lrNeedLoopbackUp(t)
	line := func(iface string, p netip.Prefix) string { return iface + " " + p.String() }
	var have, want []string
	for range 5 {
		have, want = nil, nil
		got, err := Addresses()
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range got {
			have = append(have, line(a.Iface, a.Prefix))
		}
		ifs, err := net.Interfaces()
		if err != nil {
			t.Fatal(err)
		}
		for _, ifc := range ifs {
			addrs, err := ifc.Addrs()
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range addrs {
				want = append(want, line(ifc.Name, netip.MustParsePrefix(a.String())))
			}
		}
		slices.Sort(have)
		slices.Sort(want)
		if slices.Contains(have, "lo 127.0.0.1/8") && slices.Equal(have, want) {
			return
		}
	}
	t.Errorf("addresses = %v, want %v", have, want)
}
