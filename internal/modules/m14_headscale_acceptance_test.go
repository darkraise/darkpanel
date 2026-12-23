package modules_test

import (
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules"
)

// Whoever admits a device decides who is in the network of all hosts, so
// everything of the headscale module needs admin on the host, and what it
// changes is recorded for admins only. Nothing asks for an authenticator code.
func TestM14HeadscaleScopes(t *testing.T) {
	callers := map[string]core.Principal{
		"a viewer":              {Actor: "user:u1", UserID: "u1", Scope: core.ScopeRead},
		"an operator":           {Actor: "user:u2", UserID: "u2", Scope: core.ScopeOperate},
		"a token below admin":   {Actor: "token:t1", UserID: "u3", TokenID: "t1", Scope: core.ScopeOperate},
		"a read token of admin": {Actor: "token:t2", UserID: "u3", TokenID: "t2", Scope: core.ScopeRead},
	}
	seen := 0
	for _, m := range modules.All() {
		for _, a := range m.Manifest().Actions {
			s := a.Spec
			if !strings.HasPrefix(s.Name, "headscale.") && s.Name != "tailscale.control.check" {
				continue
			}
			seen++
			for who, p := range callers {
				if err := core.RequireScope(core.Env{HostID: "h1", Principal: p}, core.RequiredScope(s)); errcode.From(err).Code != errcode.Forbidden {
					t.Errorf("%s: %s is answered %v, want auth.forbidden", s.Name, who, err)
				}
			}
			if !core.ScopeAdmin.Allows(core.RequiredScope(s)) || s.StepUp || s.UndoStepUp {
				t.Errorf("%s is refused to an admin without a code", s.Name)
			}
			if change := s.Class != core.ClassRead; change != s.AdminRecord {
				t.Errorf("%s: AdminRecord is %v, want it for a change and not for a read", s.Name, s.AdminRecord)
			}
			if s.Class == core.ClassRead && s.Side == core.SideController && s.HostData != core.HostDataFleet {
				t.Errorf("%s has the host data class %q, want %q", s.Name, s.HostData, core.HostDataFleet)
			}
		}
	}
	if seen == 0 {
		t.Error("no action was checked")
	}
}
