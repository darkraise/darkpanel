package mesh

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
)

func TestRules(t *testing.T) {
	const network = "01JFR9B3T5Y6K7M8N9P0QRSTVW"
	want := map[string]string{
		KindPort:    "allow in udp from any to any port 51821 on * both",
		KindHosts:   "allow in any from 10.83.7.0/25 to any port  on wg-office v4",
		KindDevices: "allow in any from 10.83.7.128/25 to any port  on wg-office v4",
	}
	ids := map[string]bool{}
	for _, kind := range Kinds {
		// A host knows the range from its own address.
		r := Rule(kind, network, "office", netip.MustParsePrefix("10.83.7.3/24"), 51821)
		on := r.InIface
		if on == "" {
			on = "*"
		}
		got := strings.Join([]string{string(r.Action), string(r.Direction), string(r.Proto), "from", r.From, "to", r.To, "port", r.ToPort, "on", on, string(r.Family)}, " ")
		if got != want[kind] {
			t.Errorf("%s is %q, want %q", kind, got, want[kind])
		}
		r.Comment = RuleLabel("office")
		if err := r.Validate(); err != nil {
			t.Errorf("the firewall refuses %s: %v", kind, err)
		}
		if r.Normalize().From != r.From {
			t.Errorf("the firewall writes the source of %s as %s", kind, r.Normalize().From)
		}
		if id, label, ok := model.ParseTag(model.Tag(r.ID, r.Comment)); !ok || id != r.ID || label != "WireGuard office" || !strings.HasPrefix(id, RulePrefix) {
			t.Errorf("%s has the tag %q, %q", kind, id, label)
		}
		if other := Rule(kind, network, "office", netip.MustParsePrefix("10.83.7.3/24"), 51999); other.ID != r.ID {
			t.Errorf("%s changes its id with the port", kind)
		}
		ids[r.ID], ids[RuleID("01JFR9B3T5Y6K7M8N9P0QRSTVX", kind)] = true, true
	}
	if len(ids) != 6 {
		t.Errorf("three rules of two networks have the ids %v", ids)
	}

	address := netip.MustParseAddrPort("203.0.113.7:51821")
	for _, tt := range []struct {
		name                   string
		endpoint               netip.AddrPort
		hostsOpen, devicesOpen bool
		devices                int
		want                   string
	}{
		{"an address", address, false, false, 1, "port"},
		{"no address", netip.AddrPort{}, true, false, 1, "hosts"},
		{"devices without a device", address, true, true, 0, "port hosts"},
		{"everything", address, true, true, 2, "port hosts devices"},
		{"nothing", netip.AddrPort{}, false, false, 0, ""},
	} {
		if got := strings.Join(WantedRules(tt.endpoint, tt.hostsOpen, tt.devicesOpen, tt.devices), " "); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}

	h := Host{Rules: Kinds[:], Firewall: FirewallState{Installed: true}, Held: RuleStates{Port: RuleMissing, Hosts: RuleMissing, Devices: RuleMissing}}
	if got := h.RulesToAdd(); !slices.Equal(got, Kinds[:]) {
		t.Errorf("a host without rules gets %v", got)
	}
	h.Held.Port, h.Placed = RuleOther, []string{KindDevices}
	if got := h.RulesToAdd(); !slices.Equal(got, []string{KindHosts}) {
		t.Errorf("a host with another rule for its port, whose rule for devices was deleted, gets %v", got)
	}
	h.Firewall.Installed = false
	if got := h.RulesToAdd(); got != nil {
		t.Errorf("a host without UFW gets %v", got)
	}
}

// TestRuleState: what is said of a rule by how the host holds it, and whether the
// service replaces it. A rule that a person took away, or half of it, stays so.
func TestRuleState(t *testing.T) {
	for _, tt := range []struct {
		held           string
		wanted, placed bool
		refused        bool // the firewall did not do what it was told
		want           string
		outdated       bool
	}{
		{RuleHeld, true, true, false, RulePlaced, false},
		{RuleHeld, false, true, true, RuleRefused, false},
		{RuleOther, true, false, false, RuleOther, false},
		{RuleMissing, true, true, false, RuleDeleted, false},
		{RuleMissing, true, false, true, RuleRefused, false},
		{RuleMissing, true, false, false, RuleNone, false},
		{RulePart, true, true, false, RuleDeleted, false},
		{RulePart, true, true, true, RuleDeleted, false},
		{RulePart, true, false, false, RulePlaced, true},
		{RulePart, true, false, true, RuleRefused, true},
		{RuleChanged, true, true, false, RulePlaced, true},
		{RuleChanged, true, true, true, RuleRefused, true},
		{RuleChanged, false, true, true, RuleRefused, true},
	} {
		h := member("web-2", "203.0.113.2:51820")
		h.Rules, h.Placed, h.Held.Port, h.RulesError = nil, nil, tt.held, ""
		if tt.wanted {
			h.Rules = []string{KindPort}
		}
		if tt.placed {
			h.Placed = []string{KindPort}
		}
		if tt.refused {
			h.RulesError = "the change would cut ssh"
		}
		if got := h.RuleState(KindPort); got != tt.want || h.Outdated(KindPort) != tt.outdated {
			t.Errorf("%+v: it reads %s and is outdated: %t", tt, got, h.Outdated(KindPort))
		}
	}
}
