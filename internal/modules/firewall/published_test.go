package firewall

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
)

// TestPlanNamesPublishedPortsPastTheRule: an incoming rule for a port that Docker sends
// on to a container does nothing about it. Of the capture's containers web and app have
// no IPv6 address, so docker-proxy serves them there, and six has one.
func TestPlanNamesPublishedPortsPastTheRule(t *testing.T) {
	const docker = ": Docker lets everyone in to published ports before UFW's rules are asked. Turn on the Docker integration to filter them"
	const rules = ": the container rules and private sources of the Docker integration do. Use Allow or Deny on the container's page, or firewall.container.allow and firewall.container.deny"
	h := deeNewHost(t)
	eng := deeEngine(t, h)
	check := func(eng *lifecycle.Engine, when, why string, cases map[string]string) {
		t.Helper()
		for rule, want := range cases {
			plan, err := eng.Plan(t.Context(), eeUser, core.ActionRef{Name: "firewall.rule.add", Version: 1}, []byte(`{"rule":{"direction":"in",`+rule+`}}`), core.PlanOptions{})
			if err != nil {
				t.Fatalf("%s, %s: %v", when, rule, err)
			}
			got := slices.DeleteFunc(pdLines(plan.Diff), func(l string) bool { return !strings.Contains(l, "does not decide about") })
			switch {
			case want == "" && len(got) > 0:
				t.Errorf("%s, %s: %q, want no such line", when, rule, got)
			case want != "" && !slices.Equal(got, []string{"this rule does not decide about " + want + why}):
				t.Errorf("%s, %s: %q, want %q", when, rule, got, want)
			}
		}
	}
	check(eng, "integration off", docker, map[string]string{
		`"action":"deny","proto":"tcp","from":"any","to":"any","toPort":"8080","family":"both"`:       "8080/tcp (web) over IPv4",
		`"action":"deny","proto":"tcp","from":"203.0.113.7","to":"any","toPort":"8080","family":"v4"`: "8080/tcp (web)",
		`"action":"allow","proto":"any","from":"any","to":"any","toPort":"8443","family":"both"`:      "8443/tcp (six)",
		`"action":"deny","proto":"any","from":"203.0.113.7","to":"any","family":"v4"`:                 "9090/tcp (app), 8443/tcp (six), 8080/tcp (web)",
		`"action":"deny","proto":"tcp","from":"any","to":"any","toPort":"8080","family":"v6"`:         "",
		`"action":"deny","proto":"tcp","from":"any","to":"any","toPort":"8081","family":"both"`:       "", // published on 127.0.0.1
		`"action":"deny","proto":"udp","from":"any","to":"any","toPort":"8080","family":"both"`:       "",
	})
	deeConfirm(t, eng, "firewall.docker.enable", `{}`)
	check(eng, "integration on", rules, map[string]string{
		`"action":"allow","proto":"tcp","from":"any","to":"any","toPort":"8080","family":"v4"`:         "8080/tcp (web)",
		`"action":"deny","proto":"tcp","from":"192.168.7.7","to":"any","toPort":"8080","family":"v4"`:  "8080/tcp (web)",
		`"action":"allow","proto":"tcp","from":"192.168.7.7","to":"any","toPort":"8080","family":"v4"`: "",
	})
}

func TestPublishedNotes(t *testing.T) {
	facts := dockerfw.Facts{Containers: []dockerfw.Container{{Name: "web",
		Ports:     []dockerfw.Published{{HostAddr: netip.MustParseAddr("192.0.2.1"), HostPort: 80, ContainerPort: 80, Proto: "tcp"}},
		Endpoints: []dockerfw.Endpoint{{Addr4: netip.MustParseAddr("172.18.0.2")}}}}}
	rule := func(id, to string) model.Rule {
		return model.Rule{ID: id, Action: model.ActionDeny, Direction: model.DirIn, Proto: model.ProtoTCP, From: model.Any, To: to, ToPort: "79:81", Family: model.FamilyV4}
	}
	rules := []model.Rule{rule("A", "192.0.2.0/24"), rule("B", "192.0.2.2")}
	on := deeNewHost(t).loaded
	if got := pdLines(publishedNotes(rules, true, on, dockerState{facts: facts})); len(got) != 1 || !strings.HasPrefix(got[0], "rule A does not decide about 80/tcp (web): Docker ") {
		t.Errorf("rules for two addresses: %q, want a line for the one where the port is published", got)
	}
	nft := fwstate.Loaded{NFT: &fwstate.DockerNFT{Docker4: &netfilter.Table{}}}
	if got := pdLines(publishedNotes(rules[:1], false, nft, dockerState{facts: facts})); len(got) != 1 || !strings.Contains(got[0], ": UFW's rules for routed traffic do.") {
		t.Errorf("Docker on nftables: %q, want UFW's routed rules named", got)
	}
	if got := publishedNotes(rules, true, fwstate.Loaded{}, dockerState{facts: facts}); got != nil {
		t.Errorf("a Docker that writes no rules: %q", pdLines(got))
	}
}
