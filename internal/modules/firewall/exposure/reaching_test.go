package exposure

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
)

// TestReaching: who gets in is told for strangers and for each network that a rule
// lets in, one that nobody can evaluate apart; those of a list are asked for alone.
func TestReaching(t *testing.T) {
	in := func(rules string) Input {
		return Input{Rules: stParse(t, "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT ACCEPT [0:0]\n"+rules+"COMMIT\n"), Family: fwstate.V4,
			Ifaces: []Iface{{Name: "eth0", Up: true, Default: true, Addrs: []netip.Addr{netip.MustParseAddr("203.0.113.1")}},
				{Name: "wg0", Up: true, Addrs: []netip.Addr{netip.MustParseAddr("10.8.0.1")}, Sources: []netip.Prefix{netip.MustParsePrefix("10.8.0.2/32")}},
				{Name: "tailscale0", Up: true, Tailnet: true, Addrs: []netip.Addr{netip.MustParseAddr("100.100.0.1")}}}}
	}
	web := Target{Proto: "tcp", Port: 80}
	const lets = "-A INPUT -s 198.51.100.0/24 -p tcp -m tcp --dport 80 -j ACCEPT\n"
	for name, tt := range map[string]struct {
		rules, want string
		srcs        []netip.Addr
	}{
		"nobody":                  {"", "[] []", nil},
		"everybody":               {"-A INPUT -p tcp -m tcp --dport 80 -j ACCEPT\n", "[1.0.0.0 10.8.0.2 100.64.0.0] []", nil},
		"one network":             {"-A INPUT -s 198.51.100.0/24 -p tcp -m tcp --dport 80 -j ACCEPT\n", "[198.51.100.0] []", nil},
		"another port":            {"-A INPUT -s 198.51.100.0/24 -p tcp -m tcp --dport 81 -j ACCEPT\n", "[] []", nil},
		"who comes through wg0":   {"-A INPUT -i wg0 -j ACCEPT\n", "[10.8.0.2] []", nil},
		"a set that nobody reads": {"-A INPUT -m set --match-set office src -j ACCEPT\n", "[] [1.0.0.0 10.8.0.2 100.64.0.0]", nil},
		"those of a list": {"-A INPUT -s 198.51.100.0/24 -p tcp -m tcp --dport 80 -j ACCEPT\n", "[198.51.100.9] []",
			[]netip.Addr{netip.MustParseAddr("198.51.100.9"), netip.MustParseAddr("192.0.2.9"), netip.MustParseAddr("2001:db8::9")}},
		"a network that may connect only so often": {":ufw-user-limit-accept - [0:0]\n" +
			"-A INPUT -s 198.51.100.0/24 -p tcp -m tcp --dport 80 -j ufw-user-limit-accept\n-A ufw-user-limit-accept -j ACCEPT\n", "[198.51.100.0] []", nil},
		"a network but for its lower half": {"-A INPUT -s 198.51.100.0/25 -j DROP\n" + lets, "[198.51.100.128] []", nil},
		"a network whose halves are shut for one port each": {"-A INPUT -s 198.51.100.0/25 -p tcp -m tcp --dport 80 -j DROP\n" +
			"-A INPUT -s 198.51.100.128/25 -p tcp -m tcp --dport 22 -j DROP\n" + lets, "[198.51.100.128] []", nil},
		"whom a denial of all others leaves out": {"-A INPUT ! -s 198.51.100.0/24 -j DROP\n-A INPUT -p tcp -m tcp --dport 80 -j ACCEPT\n", "[198.51.100.0] []", nil},
		"the tailnet":                            {"-A INPUT -i tailscale0 -j ACCEPT\n", "[100.64.0.0] []", nil},
	} {
		to, unsure := Reaching(in(tt.rules))(web, tt.srcs)
		if got := fmt.Sprint(to, unsure); got != tt.want {
			t.Errorf("%s: %s, want %s", name, got, tt.want)
		}
	}

	many, last := in(""), "-A INPUT -s 198.51.100.7/32 -p tcp -m tcp --dport 80 -j ACCEPT\n"
	many.MaxProbes = 12
	for name, tt := range map[string]struct {
		rule string
		sure bool
	}{"bans": {"-A INPUT -s 192.0.2.%d/32 -j DROP\n", true}, "networks that another port is open to": {"-A INPUT -s 192.0.2.%d/32 -p tcp -m tcp --dport 81 -j ACCEPT\n", false}} {
		var rules strings.Builder
		for i := range 20 {
			fmt.Fprintf(&rules, tt.rule, 2*i)
		}
		many.Rules = in(rules.String() + last).Rules
		to, unsure := Reaching(many)(web, nil)
		if len(to) > 0 != tt.sure || len(unsure) > 0 == tt.sure {
			t.Errorf("beside twenty %s an allowed address gets in: %v, and cannot be told: %v", name, to, unsure)
		}
	}
	many.Rules = nil
	if to, unsure := Reaching(many)(web, nil); to != nil || unsure == nil {
		t.Errorf("without rules that were read: %v get in, and it cannot be told of %v", to, unsure)
	}
}
