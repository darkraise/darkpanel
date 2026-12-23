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
// changes is recorded for admins only.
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
			if s.Class != core.ClassRead && !s.AdminRecord {
				t.Errorf("%s shows what it records to callers below admin", s.Name)
			}
			for who, p := range callers {
				if err := core.RequireScope(core.Env{HostID: "h1", Principal: p}, core.RequiredScope(s)); errcode.From(err).Code != errcode.Forbidden {
					t.Errorf("%s: %s is answered %v, want auth.forbidden", s.Name, who, err)
				}
			}
		}
	}
	if seen == 0 {
		t.Error("no action was checked")
	}
}
