package firewall

import (
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// TestContainerRuleWhosePlaceIsTaken: docker-proxy serves web's port over IPv6, which a
// plain rule for the port decides about already, and UFW keeps one rule for the same
// traffic. The plan says which to delete, whatever that rule does.
func TestContainerRuleWhosePlaceIsTaken(t *testing.T) {
	for _, action := range []string{"allow", "deny"} {
		h := deeNewHost(t)
		h.deePublishV6(t)
		eng := deeEngine(t, h)
		deeConfirm(t, eng, "firewall.docker.enable", `{}`)
		deeConfirm(t, eng, "firewall.rule.add", `{"rule":{"action":"`+action+`","direction":"in","proto":"tcp","from":"any","to":"any","toPort":"8080","family":"both"}}`)
		_, err := eng.Plan(t.Context(), eeUser, core.ActionRef{Name: "firewall.container.allow", Version: 1}, []byte(`{"binding":`+deeBinding+`}`), core.PlanOptions{})
		if e := errcode.From(err); e.Code != errcode.InvalidInput || !strings.Contains(e.Detail, "delete it first: rule ") || !strings.Contains(e.Detail, action+" in") {
			t.Errorf("beside a plain %s: %v, want an invalid input that names the rule", action, err)
		}
	}
}
