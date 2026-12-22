package subnets

import (
	"net/netip"
	"testing"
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
