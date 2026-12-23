package mesh

import (
	"net/netip"
	"slices"
	"testing"
)

func prefixes(list ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range list {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func addrs(list ...string) []netip.Addr {
	var out []netip.Addr
	for _, s := range list {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

func TestChooseRange(t *testing.T) {
	choose := func(name string, taken ...string) netip.Prefix {
		t.Helper()
		r, ok := ChooseRange(name, prefixes(taken...))
		if !ok {
			t.Fatalf("no range for %s beside %v", name, taken)
		}
		if again, _ := ChooseRange(name, prefixes(taken...)); again != r {
			t.Errorf("%s gets %s, then %s", name, r, again)
		}
		if text := r.String(); r.Bits() != 24 {
			t.Errorf("%s gets %s, want a /24", name, text)
		} else if _, wrong := ParseRange(text); wrong != "" {
			t.Errorf("%s gets %s, which is no range of a network: %s", name, text, wrong)
		}
		return r
	}
	first := choose("office")
	if !netip.MustParsePrefix("10.64.0.0/11").Overlaps(first) || choose("lab") == first {
		t.Errorf("office gets %s, and lab the same or both begin elsewhere", first)
	}
	// An address that a host has to go on reaching takes the whole range away.
	held := first.Addr().Next().String() + "/32"
	if next := choose("office", held); next == first || !netip.MustParsePrefix("10.64.0.0/11").Overlaps(next) {
		t.Errorf("with %s in use office gets %s", held, next)
	}
	for _, tt := range []struct {
		taken []string
		want  string
	}{
		{[]string{"10.0.0.0/8"}, "172.16.0.0/16"},
		{[]string{"10.0.0.0/8", "172.16.0.0/12"}, "192.168.128.0/17"},
	} {
		if r := choose("office", tt.taken...); !netip.MustParsePrefix(tt.want).Overlaps(r) {
			t.Errorf("beside %v office gets %s, want one of %s", tt.taken, r, tt.want)
		}
	}
	if r, ok := ChooseRange("office", prefixes("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")); ok {
		t.Errorf("office gets %s of a host that uses every private address", r)
	}
	for _, s := range []string{"10.83.7.0/21", "10.83.7.0/28", "203.0.113.0/24", "100.64.0.0/24", "fd00::/24", "10.83.7.0", "office"} {
		if r, wrong := ParseRange(s); wrong == "" {
			t.Errorf("%s is taken as %s", s, r)
		}
	}
}

func TestNextAddress(t *testing.T) {
	r, wrong := ParseRange("10.83.7.9/27")
	if wrong != "" || HostHalf(r) != netip.MustParsePrefix("10.83.7.0/28") || DeviceHalf(r) != netip.MustParsePrefix("10.83.7.16/28") {
		t.Fatalf("%s has the halves %s and %s; %s", r, HostHalf(r), DeviceHalf(r), wrong)
	}
	for half, want := range map[netip.Prefix][2]string{HostHalf(r): {"10.83.7.1", "10.83.7.14"}, DeviceHalf(r): {"10.83.7.17", "10.83.7.30"}} {
		var last netip.Addr
		var used []netip.Addr
		for range 14 {
			a, ok := NextAddress(half, last, used)
			if !ok || slices.Contains(used, a) || last.IsValid() && a != last.Next() {
				t.Fatalf("after %s of %s comes %s, %v", last, half, a, ok)
			}
			last, used = a, append(used, a)
		}
		if used[0] != netip.MustParseAddr(want[0]) || last != netip.MustParseAddr(want[1]) {
			t.Errorf("%s gives %s to %s, want %v", half, used[0], last, want)
		}
		if a, ok := NextAddress(half, last, used); ok {
			t.Errorf("%s is given of %s, which is full", a, half)
		}
	}
	half := HostHalf(r)
	if a, _ := NextAddress(half, addrs("10.83.7.3")[0], addrs("10.83.7.1", "10.83.7.3")); a != addrs("10.83.7.4")[0] {
		t.Errorf("%s is given while 10.83.7.4 never was", a)
	}
	if a, _ := NextAddress(half, addrs("10.83.7.14")[0], addrs("10.83.7.1", "10.83.7.3", "10.83.7.14")); a != addrs("10.83.7.2")[0] {
		t.Errorf("%s is given of a half that is used up, want 10.83.7.2", a)
	}
}

func TestMTU(t *testing.T) {
	// Each has a public address of a link with 1500; web-3's is a tunnel of its provider.
	web1 := Host{Endpoint: netip.MustParseAddrPort("203.0.113.1:51820"), Addresses: []HostAddress{
		{Address: netip.MustParsePrefix("203.0.113.1/24"), MTU: 1500, Default: true}, {Address: netip.MustParsePrefix("10.0.0.1/24"), MTU: 1400}}}
	web2 := Host{Endpoint: netip.MustParseAddrPort("198.51.100.2:51820"), Addresses: []HostAddress{
		{Address: netip.MustParsePrefix("10.0.0.2/24"), MTU: 1400}, {Address: netip.MustParsePrefix("198.51.100.2/24"), MTU: 1500, Default: true}}}
	web3 := Host{Endpoint: netip.MustParseAddrPort("[2001:db8::3]:51820"), Addresses: []HostAddress{
		{Address: netip.MustParsePrefix("2001:db8::3/64"), MTU: 1450, Default: true}}}
	private := web2
	private.Endpoint = netip.MustParseAddrPort("10.0.0.2:51820")
	out := web3
	out.Endpoint = netip.AddrPort{}
	tiny := Host{Addresses: []HostAddress{{Address: netip.MustParsePrefix("192.168.1.2/24"), MTU: 1300, Default: true}}}
	jumbo := Host{Addresses: []HostAddress{{Address: netip.MustParsePrefix("192.168.1.2/24"), MTU: 9000, Default: true}}}
	for _, tt := range []struct {
		name  string
		hosts []Host
		want  int
	}{
		{"both over the public link", []Host{web1, web2}, 1420},
		{"one over the private link beside it", []Host{web1, private}, 1320},
		{"a smaller link of the third", []Host{web1, web2, web3}, 1370},
		{"the same of one that only connects out", []Host{web1, out}, 1370},
		{"no smaller than IPv6 allows", []Host{web1, tiny}, 1280},
		{"no larger than WireGuard's own", []Host{jumbo, jumbo}, 1420},
		{"one host, for its devices", []Host{web3}, 1370},
		{"a host that has not said", []Host{web1, {}}, 1420},
	} {
		if got, _ := MTU(tt.hosts); got != tt.want {
			t.Errorf("%s: %d, want %d", tt.name, got, tt.want)
		}
	}
	web1.Name, web2.Name, web3.Name = "web-1", "web-2", "web-3"
	if _, of := MTU([]Host{web1, web3, web2}); of != "web-3" {
		t.Errorf("%q has the smallest MTU", of)
	}
	if _, of := MTU([]Host{web1, web2}); of != "" {
		t.Errorf("%q has a smaller MTU than needed", of)
	}
}
