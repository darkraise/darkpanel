package exposure

import (
	"fmt"
	"net/netip"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
)

// TestReaching: who gets in is told for strangers and for each network that a rule
// lets in, one that nobody can evaluate apart; those of a list are asked for alone.
func TestReaching(t *testing.T) {
	in := func(rules string) Input {
		return Input{Rules: stParse(t, "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT ACCEPT [0:0]\n"+rules+"COMMIT\n"), Family: fwstate.V4,
			Ifaces: []Iface{{Name: "eth0", Up: true, Default: true, Addrs: []netip.Addr{netip.MustParseAddr("203.0.113.1")}},
				{Name: "wg0", Up: true, Addrs: []netip.Addr{netip.MustParseAddr("10.8.0.1")}, Sources: []netip.Prefix{netip.MustParsePrefix("10.8.0.2/32")}}}}
	}
	web := Target{Proto: "tcp", Port: 80}
	for name, tt := range map[string]struct {
		rules, want string
		srcs        []netip.Addr
	}{
		"nobody":                  {"", "[] []", nil},
		"everybody":               {"-A INPUT -p tcp -m tcp --dport 80 -j ACCEPT\n", "[1.0.0.0 10.8.0.2] []", nil},
		"one network":             {"-A INPUT -s 198.51.100.0/24 -p tcp -m tcp --dport 80 -j ACCEPT\n", "[198.51.100.0] []", nil},
		"another port":            {"-A INPUT -s 198.51.100.0/24 -p tcp -m tcp --dport 81 -j ACCEPT\n", "[] []", nil},
		"who comes through wg0":   {"-A INPUT -i wg0 -j ACCEPT\n", "[10.8.0.2] []", nil},
		"a set that nobody reads": {"-A INPUT -m set --match-set office src -j ACCEPT\n", "[] [1.0.0.0 10.8.0.2]", nil},
		"those of a list": {"-A INPUT -s 198.51.100.0/24 -p tcp -m tcp --dport 80 -j ACCEPT\n", "[198.51.100.9] []",
			[]netip.Addr{netip.MustParseAddr("198.51.100.9"), netip.MustParseAddr("192.0.2.9"), netip.MustParseAddr("2001:db8::9")}},
	} {
		to, unsure := Reaching(in(tt.rules), web, tt.srcs)
		if got := fmt.Sprint(to, unsure); got != tt.want {
			t.Errorf("%s: %s, want %s", name, got, tt.want)
		}
	}
}
