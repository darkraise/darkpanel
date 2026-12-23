package subnets

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

func TestPublic(t *testing.T) {
	for _, s := range []string{
		"203.0.113.10", "8.8.8.8", "172.15.255.255", "172.32.0.1", "100.63.255.255", "100.128.0.1", "191.255.255.255", "192.0.1.0",
		"198.18.0.10", // what test networks have for the internet
		"::ffff:203.0.113.10",
		"2001:db8::1", "2606:4700::1111", "2002:cb00:710a::1",
	} {
		if !Public(netip.MustParseAddr(s)) {
			t.Errorf("%s is not public", s)
		}
	}
	for _, s := range []string{
		"10.0.0.5", "172.16.0.1", "172.31.255.255", "192.168.1.10", "::ffff:192.168.1.10", // private
		"100.64.0.1", "100.127.255.255", "::ffff:100.64.0.1", "fd7a:115c:a1e0::1", // Tailscale
		"192.0.0.0", "192.0.0.4", "192.0.0.255", "::ffff:192.0.0.4", // IPv4 through a provider's translation
		"127.0.0.1", "::1", "169.254.1.1", "fe80::1", // loopback and link-local
		"fc00::1", "fd12:3456::1", "fec0::1", "feff::1", // unique and site-local
		"0.0.0.0", "::", "224.0.0.1", "ff02::1", "255.255.255.255",
	} {
		if Public(netip.MustParseAddr(s)) {
			t.Errorf("%s is public", s)
		}
	}
	if Public(netip.Addr{}) {
		t.Error("no address is public")
	}
}

func prefixes(list ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range list {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

// host is a machine with Docker, as Taken reads it; an error stands for what cannot be read.
type host struct {
	networks                    []dockerapi.Network
	routes                      []netstat.Route
	interfaces                  []netstat.Interface
	noDocker, noRoutes, noIfcts error
}

func (h host) ListNetworks(_ context.Context, f dockerapi.Filters) ([]dockerapi.Network, error) {
	if f != nil {
		return nil, errors.New("fake: a filter would hide networks")
	}
	return h.networks, h.noDocker
}

func (h host) taken(docker Networks) ([]netip.Prefix, error) {
	return Taken(context.Background(), docker,
		func(f netstat.Family) ([]netstat.Route, error) {
			if f != netstat.IPv4 {
				return nil, errors.New("fake: only IPv4 is asked for")
			}
			return h.routes, h.noRoutes
		},
		func() ([]netstat.Interface, error) { return h.interfaces, h.noIfcts })
}

func network(subnets ...string) dockerapi.Network {
	var n dockerapi.Network
	for _, p := range prefixes(subnets...) {
		n.IPAM.Config = append(n.IPAM.Config, dockerapi.IPAMConfig{Subnet: p})
	}
	return n
}

func TestTaken(t *testing.T) {
	h := host{
		networks: []dockerapi.Network{network("172.17.0.0/16"), network(), {IPAM: dockerapi.IPAM{Config: []dockerapi.IPAMConfig{{}}}},
			network("fd00::/64", "172.18.0.0/16")},
		routes: []netstat.Route{
			{Type: "unicast", Table: 254, Dst: netip.MustParsePrefix("0.0.0.0/0")},
			{Type: "unicast", Table: 254, Dst: netip.MustParsePrefix("128.0.0.0/1")},
			{Type: "unicast", Table: 254, Dst: netip.MustParsePrefix("10.0.0.0/7")},
			{Type: "unicast", Table: 254, Dst: netip.MustParsePrefix("10.0.0.0/8")},
			{Type: "unicast", Table: 52, Dst: netip.MustParsePrefix("192.168.7.0/24")},
			{Type: "blackhole", Table: 254, Dst: netip.MustParsePrefix("192.168.8.0/24")},
			{Type: "unicast", Table: 254},
		},
		interfaces: []netstat.Interface{
			{Name: "eth0", Up: true, Addrs: prefixes("203.0.113.7/24", "2001:db8::7/64")},
			{Name: "wg0", Addrs: append(prefixes("10.83.7.1/24"), netip.Prefix{})},
		},
	}
	host := []string{"10.0.0.0/8", "192.168.7.0/24", "192.168.8.0/24", "203.0.113.7/24", "10.83.7.1/24"}
	got, err := h.taken(h)
	if want := prefixes(append([]string{"172.17.0.0/16", "172.18.0.0/16"}, host...)...); err != nil || !slices.Equal(got, want) {
		t.Errorf("taken = %v, %v; want %v", got, err, want)
	}
	got, err = h.taken(nil)
	if want := prefixes(host...); err != nil || !slices.Equal(got, want) {
		t.Errorf("taken without Docker = %v, %v; want %v", got, err, want)
	}
}

// TestTakenNeedsEverything: a range must not look free because something could not be read.
func TestTakenNeedsEverything(t *testing.T) {
	refused := errors.New("fake: refused")
	for what, h := range map[string]host{
		"list the Docker networks":            {noDocker: refused},
		"read the host's IPv4 routes":         {noRoutes: refused},
		"read the host's interface addresses": {noIfcts: refused},
	} {
		if got, err := h.taken(h); got != nil || !errors.Is(err, refused) || !strings.HasPrefix(err.Error(), "subnets: "+what+": ") {
			t.Errorf("taken = %v, %v; want no prefix and the reason, after %q", got, err, what)
		}
	}
}

func TestFree(t *testing.T) {
	pools := prefixes("172.31.254.0/24", "192.168.254.0/24")
	for _, tt := range []struct {
		name  string
		bits  int
		taken []netip.Prefix
		want  string // "" for none
	}{
		{"nothing taken", 28, nil, "172.31.254.240/28"},
		{"something else taken", 28, prefixes("172.31.255.0/24", "10.0.0.0/8", "fd00::/8"), "172.31.254.240/28"},
		{"the highest taken", 28, prefixes("172.31.254.240/28"), "172.31.254.224/28"},
		{"one address of it", 28, prefixes("172.31.254.250/32"), "172.31.254.224/28"},
		{"an address within its network", 28, prefixes("172.31.254.200/26"), "172.31.254.176/28"},
		{"all but the lowest", 28, prefixes("172.31.254.128/25", "172.31.254.64/26", "172.31.254.32/27", "172.31.254.16/28"), "172.31.254.0/28"},
		{"the first pool", 28, prefixes("172.16.0.0/12"), "192.168.254.240/28"},
		{"the first pool and the highest", 29, prefixes("172.16.0.0/12", "192.168.254.248/29"), "192.168.254.240/29"},
		{"a block as large as the pool", 24, prefixes("172.31.254.1/32"), "192.168.254.0/24"},
		{"both pools", 28, prefixes("172.16.0.0/12", "192.168.0.0/16"), ""},
	} {
		got, ok := Free(pools, tt.bits, tt.taken)
		if tt.want == "" {
			if ok {
				t.Errorf("%s: %v is free, want none", tt.name, got)
			}
			continue
		}
		if !ok || got != netip.MustParsePrefix(tt.want) {
			t.Errorf("%s: %v, %v; want %s", tt.name, got, ok, tt.want)
		}
	}
	if got, ok := Free(prefixes("172.31.254.77/24"), 28, nil); !ok || got != netip.MustParsePrefix("172.31.254.240/28") {
		t.Errorf("of a pool written with a host's address: %v, %v; want 172.31.254.240/28", got, ok)
	}
}
