package mesh

import (
	"net/netip"
	"slices"
	"testing"
)

func TestParseEndpoint(t *testing.T) {
	ranges := map[string]netip.Prefix{"office": netip.MustParsePrefix("10.83.7.0/24"), "lab": netip.MustParsePrefix("10.84.0.0/22")}
	const (
		name    = "Enter an IP address, not a name."
		useless = "Enter an address other machines can use, such as 203.0.113.7."
		ports   = "Ports go from 1 to 65535."
	)
	for s, want := range map[string]struct {
		endpoint, wrong string
	}{
		"none":                  {"invalid AddrPort", ""},
		"203.0.113.7":           {"203.0.113.7:0", ""},
		"203.0.113.7:51821":     {"203.0.113.7:51821", ""},
		"10.0.0.5":              {"10.0.0.5:0", ""},
		"2001:db8::7":           {"[2001:db8::7]:0", ""},
		"[2001:db8::7]:51820":   {"[2001:db8::7]:51820", ""},
		"::ffff:203.0.113.7":    {"203.0.113.7:0", ""},
		"[::ffff:10.0.0.5]:443": {"10.0.0.5:443", ""},

		"":                      {wrong: name},
		"web-1.example.com":     {wrong: name},
		"web-1.example.com:443": {wrong: name},
		"203.0.113.7/24":        {wrong: name},
		"0.0.0.0":               {wrong: useless},
		"::":                    {wrong: useless},
		"127.0.0.1:51820":       {wrong: useless},
		"::1":                   {wrong: useless},
		"::ffff:127.0.0.1":      {wrong: useless},
		"169.254.1.1":           {wrong: useless},
		"[fe80::1]:51820":       {wrong: useless},
		"2001:db8::7%eth0":      {wrong: useless},
		"224.0.0.1":             {wrong: useless},
		"ff02::1":               {wrong: useless},
		"255.255.255.255":       {wrong: useless},
		"240.0.0.1":             {wrong: useless},
		"203.0.113.7:0":         {wrong: ports},
		"203.0.113.7:65536":     {wrong: ports},
		"203.0.113.7:":          {wrong: ports},
		"[2001:db8::7]:x":       {wrong: ports},
		"100.101.1.2":           {wrong: "100.101.1.2 is a Tailscale address. Its packets are too small for a second tunnel."},
		"[fd7a:115c:a1e0::1]:1": {wrong: "fd7a:115c:a1e0::1 is a Tailscale address. Its packets are too small for a second tunnel."},
		"10.83.7.5:51820":       {wrong: "10.83.7.5 is inside the network office."},
		"::ffff:10.84.3.255":    {wrong: "10.84.3.255 is inside the network lab."},
	} {
		got, wrong := ParseEndpoint(s, ranges)
		if want.endpoint == "" {
			want.endpoint = netip.AddrPort{}.String()
		}
		if got.String() != want.endpoint || wrong != want.wrong {
			t.Errorf("%q: %s, %q; want %s, %q", s, got, wrong, want.endpoint, want.wrong)
		}
	}
}

func TestProposeAddress(t *testing.T) {
	// host has these addresses, the first beside its default route.
	host := func(agent string, own ...string) Host {
		h := Host{Agent: netip.MustParseAddr(agent)}
		for i, a := range own {
			h.Addresses = append(h.Addresses, HostAddress{Address: netip.MustParsePrefix(a), Default: i == 0})
		}
		return h
	}
	router := host("198.51.100.4") // comes from the same router and was not asked
	for _, tt := range []struct {
		name   string
		host   Host
		others []Host
		taken  []netip.Addr
		want   []Endpoint
	}{
		{"its own public addresses, that beside the default route first",
			Host{Agent: netip.MustParseAddr("203.0.113.7"), Addresses: []HostAddress{
				{Address: netip.MustParsePrefix("10.0.0.7/24")}, {Address: netip.MustParsePrefix("198.51.100.7/24")},
				{Address: netip.MustParsePrefix("2001:db8::7/64"), Default: true}, {Address: netip.MustParsePrefix("203.0.113.7/24"), Default: true}}},
			[]Host{host("203.0.113.8", "203.0.113.8/24", "10.0.0.8/24")}, nil,
			[]Endpoint{{"203.0.113.7", "own"}, {"198.51.100.7", "own"}, {"2001:db8::7", "own"}, {"10.0.0.7", "private"}}},
		{"two servers behind one router",
			host("198.51.100.4", "192.168.1.10/24"), []Host{host("198.51.100.4", "192.168.1.11/24")}, nil,
			[]Endpoint{{"192.168.1.10", "private"}}},
		{"one beside the controller, over loopback",
			host("::ffff:127.0.0.1", "192.168.1.5/24", "2001:db8::5/64"), []Host{host("192.168.1.11", "192.168.1.11/24")}, nil,
			[]Endpoint{{"192.168.1.5", "private"}, {"2001:db8::5", "own"}}},
		{"one behind the controller's own router",
			host("192.168.1.11", "192.168.1.11/24"), []Host{host("127.0.0.1", "192.168.1.5/24")}, nil,
			[]Endpoint{{"192.168.1.11", "private"}}},
		{"a single one behind its router, with the address that another has at home",
			host("198.51.100.4", "192.168.1.10/24"), []Host{host("198.51.100.9", "192.168.1.10/24")}, nil,
			[]Endpoint{{"198.51.100.4", "seen"}}},
		{"a private network beside the internet",
			host("198.51.100.4", "10.0.0.5/24"), []Host{host("198.51.100.9", "10.0.0.6/24")}, nil,
			[]Endpoint{{"198.51.100.4", "seen"}, {"10.0.0.5", "private"}}},
		{"a router that another agent comes from as well",
			host("198.51.100.4", "192.168.1.10/24"), []Host{router}, nil, nil},
		{"only over Tailscale",
			host("100.101.1.2", "192.168.1.10/24"), []Host{host("198.51.100.9", "10.0.0.6/24")}, nil, nil},
		{"a bridge that both have is no common network",
			host("198.51.100.4", "10.0.0.5/24", "172.17.0.1/16"), []Host{host("198.51.100.4", "10.9.0.6/24", "172.17.0.1/16")}, nil, nil},
		{"what another host of the network has",
			host("198.51.100.4", "203.0.113.7/24", "10.0.0.5/24"), []Host{host("198.51.100.9", "10.0.0.6/24")}, addrs("203.0.113.7", "198.51.100.4"),
			[]Endpoint{{"10.0.0.5", "private"}}},
	} {
		if got := Propose(tt.host, tt.others, tt.taken); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}
