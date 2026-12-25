package firewall

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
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

// TestARuleByHandInAContainersPlace: "ufw allow 8080/tcp" takes the place of the rule for
// web's port over IPv6. That stops no change for something else, nor the one that a
// container with another address needs, nor the repair of chains that lost their rules.
func TestARuleByHandInAContainersPlace(t *testing.T) {
	h := gnOnIPTables(t)
	h.deePublishV6(t)
	deeConfirm(t, h.engine(t), "firewall.container.allow", `{"binding":`+deeBinding+`}`)
	h.byHand(t, "allow in proto tcp from any to any port 8080")
	h.recreate(t, "web", netip.MustParseAddr("172.17.0.77"))

	routedTo := func(addr string) {
		t.Helper()
		if rules := deeContainerRules(h.config()); len(rules) != 1 || rules[0].Direction != model.DirRoute || rules[0].To != addr {
			t.Errorf("UFW's rules for containers are %+v, want the routed one to %s", rules, addr)
		}
	}
	h.passes(t, "once web has another address", rgApply)
	routedTo("172.17.0.77")

	if res := h.restore(fwstate.V4, []byte("*filter\n-F darkpanel-docker-bindings\nCOMMIT\n")); res.ExitCode != 0 {
		t.Fatal(string(res.Stderr))
	}
	h.recreate(t, "web", rgNew)
	h.passes(t, "once the rules of a chain are gone too", []rcApplied{{pkRepair, `{}`}})
	routedTo(rgNew.String())
	if st := deeRead[DockerStatus](t, h.deeHost, "firewall.docker"); st.Health != "ok" || deeBindingLine(h.deeHost, rgNew) == "" {
		t.Errorf("after the repair: health %s, issues %+v; want ok, with the binding's rule loaded", st.Health, st.Issues)
	}

	pv, _, err := deePlanApply(t, h.engine(t), "firewall.container.allow", `{"binding":{"selector":"api","hostPort":9090,"proto":"tcp"}}`)
	if err != nil || !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool {
		return strings.Contains(l.Text, " is not in UFW, which keeps one rule for the same traffic: rule manual-")
	}) {
		t.Errorf("the allowance of another port: %+v, %v; want it to go on and to name the rule", pv.Diff, err)
	}
}

// TestAllowAndDenyForTheSameRange: a denial and an allowance for the same range of web's
// port, whichever came first. UFW has the denial alone, the plan of the allowance says so,
// and every later change of the rules for containers goes through.
func TestAllowAndDenyForTheSameRange(t *testing.T) {
	// web's port 8080 is forwarded over IPv4 and served by docker-proxy over IPv6.
	for _, from := range []string{"198.51.100.7/32", "2001:db8:1::7/128"} {
		t.Run(from, func(t *testing.T) {
			h := deeNewHost(t)
			h.deePublishV6(t)
			eng := deeEngine(t, h)
			one, everyone := `{"binding":`+deeBinding+`,"from":"`+from+`"}`, `{"binding":`+deeBinding+`}`
			denied := func(when string) {
				t.Helper()
				var got []model.Action
				for _, r := range deeContainerRules(h.config()) {
					if r.From != model.Any {
						got = append(got, r.Action)
					}
				}
				if !slices.Equal(got, []model.Action{model.ActionDeny}) {
					t.Errorf("%s: UFW's rules for the range are %q, want one denial", when, got)
				}
			}
			deeConfirm(t, eng, "firewall.docker.enable", `{}`)
			deeConfirm(t, eng, "firewall.container.allow", one)
			deeConfirm(t, eng, "firewall.container.allow", everyone)
			deeConfirm(t, eng, "firewall.container.deny", one)
			denied("after the denial")

			var allow, deny string
			for _, r := range deeRead[DockerStatus](t, h, "firewall.docker").Rules {
				if r.Kind == dockerfw.Deny {
					deny = r.ID
				} else if r.From.IsValid() {
					allow = r.ID
				}
			}
			deeConfirm(t, eng, "firewall.container.remove", `{"id":"`+allow+`"}`)
			pv, cv, err := deePlanApply(t, eng, "firewall.container.allow", one)
			if err != nil || cv.State != core.StatePending || !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool {
				return strings.HasPrefix(l.Text, from+" stays out: container rule "+deny+" denies it")
			}) {
				t.Fatalf("the allowance again: %+v, %v, plan %+v; want a line that names the denial %s", cv, err, pv.Diff, deny)
			}
			if _, err := eng.Confirm(t.Context(), eeUser, cv.ID); err != nil {
				t.Fatal(err)
			}
			denied("after the allowance")
			pv, err = eng.Plan(t.Context(), eeUser, core.ActionRef{Name: "firewall.container.allow", Version: 1}, []byte(one), core.PlanOptions{})
			if err != nil || !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, " stays out: ") }) {
				t.Errorf("the same allowance once more: %+v, %v; want the denial named", pv.Diff, err)
			}

			was := h.deeAddr(t, "web")
			for _, addr := range []netip.Addr{netip.MustParseAddr("172.17.0.77"), was} {
				h.deeContainer(t, "web").NetworkSettings.Networks["bridge"].IPAddress = addr
				deeConfirm(t, eng, "firewall.containers.apply", `{"ops":[]}`)
				denied("with the address " + addr.String())
				for _, r := range deeContainerRules(h.config()) {
					if r.Direction == model.DirRoute && r.To != addr.String() {
						t.Errorf("a routed rule goes to %s, want the container's address %s", r.To, addr)
					}
				}
			}
			deeConfirm(t, eng, "firewall.docker.disable", `{}`)
			deeConfirm(t, eng, "firewall.docker.enable", `{}`)
			denied("off and on again")
			if st := deeRead[DockerStatus](t, h, "firewall.docker"); st.Health != "ok" || len(st.Bindings) != 1 || !slices.Equal(st.Bindings[0].Proxied, []string{"v6"}) {
				t.Errorf("health %s, bindings %+v; want ok, with IPv6 through docker-proxy", st.Health, st.Bindings)
			}

			deeConfirm(t, eng, "firewall.container.remove", `{"id":"`+deny+`"}`)
			if rules := deeContainerRules(h.config()); slices.ContainsFunc(rules, func(r model.Rule) bool { return r.Action == model.ActionDeny }) {
				t.Errorf("UFW still denies after the denial is gone: %+v", rules)
			}
		})
	}
}
