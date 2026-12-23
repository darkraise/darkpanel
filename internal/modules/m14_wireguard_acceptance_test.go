package modules_test

import (
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/wireguard"
)

// TestM14WireGuardScopes shows that everything about WireGuard networks is for
// admins alone: what they read names other hosts and their addresses, and so
// does what a change records.
func TestM14WireGuardScopes(t *testing.T) {
	for _, a := range wireguard.Module().Manifest().Actions {
		s := a.Spec
		if need := core.RequiredScope(s); need != core.ScopeAdmin || s.AnyHostScope {
			t.Errorf("%s needs the %s scope, on any host: %v; want admin, on every host", s.Name, need, s.AnyHostScope)
		}
		switch {
		case s.Class != core.ClassRead && !s.AdminRecord:
			t.Errorf("%s shows its record to others than admins", s.Name)
		case s.Class == core.ClassRead && s.Side == core.SideController && s.HostData != core.HostDataFleet:
			t.Errorf("%s is served as host data %q, want %q", s.Name, s.HostData, core.HostDataFleet)
		}
	}
}
