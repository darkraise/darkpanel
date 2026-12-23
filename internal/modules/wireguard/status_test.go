package wireguard

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// TestPortOpen: the network's own rule lets everybody in, and the loaded rules
// are asked only about who is silent. What they cannot say speaks against it only
// without that rule.
func TestPortOpen(t *testing.T) {
	unjudged := errors.New("the internet does not reach this host")
	yes, no := func(netip.Addr) (bool, error) { return true, nil }, func(netip.Addr) (bool, error) { return false, nil }
	internet := func(netip.Addr) (bool, error) { return false, unjudged }
	for name, tt := range map[string]struct {
		held   string
		silent []int // of web-2, which has an address, and the phone
		admits func(from netip.Addr) (bool, error)
		want   string
		asked  string // about whom
	}{
		"everybody is heard from":                         {firewall.RuleHeld, nil, no, mesh.PortYes, ""},
		"another rule comes before the network's":         {firewall.RuleHeld, []int{0, 1}, no, mesh.PortNo, "203.0.113.9"},
		"the phone sleeps":                                {firewall.RuleHeld, []int{1}, yes, mesh.PortYes, "0.0.0.0"},
		"the phone sleeps, on a host without a way out":   {firewall.RuleHeld, []int{1}, internet, mesh.PortYes, "0.0.0.0"},
		"the rule was deleted":                            {firewall.RuleMissing, nil, no, mesh.PortNo, "203.0.113.9"},
		"the rule was deleted, and a person made another": {firewall.RuleMissing, nil, yes, mesh.PortYes, "203.0.113.9"},
		"the rule was deleted, and nobody can tell":       {firewall.RuleMissing, nil, internet, mesh.PortUnknown, "203.0.113.9"},
	} {
		m, _ := member(t)
		d := m.devices["wg-office"]
		for i := range d.Peers {
			d.Peers[i].Handshake = m.now.Add(-time.Minute)
		}
		for _, i := range tt.silent {
			d.Peers[i].Handshake = m.now.Add(-time.Hour)
		}
		m.rules[mesh.RuleID(testNetwork, mesh.KindPort)] = tt.held
		asked := ""
		m.h.admits = func(_ context.Context, _ core.Env, _ string, from netip.Addr, _ uint16) (bool, error) {
			asked += from.String()
			return tt.admits(from)
		}
		if got := m.status().Networks[0].PortOpen; got != tt.want || asked != tt.asked {
			t.Errorf("%s: %q, want %q; the rules were asked about %q, want %q", name, got, tt.want, asked, tt.asked)
		}
	}
}
