package firewall

import (
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/firewall/predict"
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
		return strings.Contains(l.Text, " is not in UFW over IPv6, which keeps one rule for the same traffic: rule manual-")
	}) {
		t.Errorf("the allowance of another port: %+v, %v; want it to go on and to name the rule", pv.Diff, err)
	}
}

// TestARuleByHandInADenialsPlace: docker-proxy serves web's port over IPv6, where UFW's
// incoming rules alone decide. Rules typed with ufw have the places of Darkpanel's there.
// Whom a container rule denies stays out, unless the admin allows him, the admin's rules
// stay where they are, and the status names them for as long as they are there.
func TestARuleByHandInADenialsPlace(t *testing.T) {
	const (
		denied, other = "2001:db8:1::7", "2001:db8:1::8"
		port          = " to any port 8080"
		all           = "in proto tcp from any" + port
		one           = "in proto tcp from " + denied + port
	)
	for name, start := range map[string]func(*testing.T) *gnHost{"iptables": gnOnIPTables, "nftables": gnOn} {
		for _, by := range []string{"the task", "a repair"} {
			t.Run(name+", "+by, func(t *testing.T) {
				h := start(t)
				h.deePublishV6(t)
				ports := h.deeContainer(t, "web").NetworkSettings.Ports
				deeConfirm(t, h.engine(t), "firewall.container.allow", `{"binding":`+deeBinding+`}`)
				deeConfirm(t, h.engine(t), "firewall.container.deny", `{"binding":`+deeBinding+`,"from":"`+denied+`/128"}`)
				rowOf := func(kind dockerfw.Kind, from netip.Prefix) string {
					rows := h.rows(t)
					return rows[slices.IndexFunc(rows, func(r dockerfw.ContainerRule) bool {
						return r.Kind == kind && r.From == from && r.Binding.Selector == "web"
					})].ID
				}
				allow, deny := rowOf(dockerfw.Allow, netip.Prefix{}), rowOf(dockerfw.Deny, netip.MustParsePrefix(denied+"/128"))

				getsIn := func(src string) bool {
					t.Helper()
					v := eval.Evaluate(h.loaded.Evaluated(fwstate.V6, true), fwstate.Packet{Family: fwstate.V6, Path: "input", InIface: "eth0", CtState: "NEW", Proto: "tcp",
						Src: netip.MustParseAddr(src), Dst: netip.MustParseAddr("2001:db8::10"), SrcPort: 40000, DstPort: 8080}, nil)
					if v.Verdict == fwstate.Unknown {
						t.Fatalf("%s: %s", src, v.Reason)
					}
					return v.Verdict == fwstate.Accept
				}
				// is checks who gets in and the one issue of the status, "" for none.
				is := func(when string, deniedIn, otherIn bool, level dockerfw.Level, row, text string) {
					t.Helper()
					h.clock.Advance(time.Minute)
					if d, o := getsIn(denied), getsIn(other); d != deniedIn || o != otherIn {
						t.Errorf("%s: the denied one gets in: %t, another: %t; want %t, %t", when, d, o, deniedIn, otherIn)
					}
					// The recorded networks have issues of their own.
					issues := slices.DeleteFunc(h.status(t).Issues, func(is dockerfw.Issue) bool { return strings.HasPrefix(is.Reason, "network ") })
					if text == "" {
						if len(issues) > 0 {
							t.Errorf("%s: %+v; want no issue", when, issues)
						}
						return
					}
					if len(issues) != 1 || issues[0].Level != level || !strings.HasPrefix(issues[0].Reason, "Container rule "+row+" is not in effect over IPv6: ") ||
						!strings.Contains(issues[0].Reason+" "+issues[0].Detail, text) || issues[0].Repairable != (level == dockerfw.Broken) {
						t.Errorf("%s: %+v; want one %s for %s with %q", when, issues, level, row, text)
					}
				}
				settle := func(when string) {
					t.Helper()
					if by == "a repair" {
						deeConfirm(t, h.engine(t), pkRepair, `{}`)
						h.passes(t, when+", after the repair", nil)
						return
					}
					h.passes(t, when, rgApply)
				}
				anew := func() {
					t.Helper()
					h.deeContainer(t, "web").NetworkSettings.Ports = nil
					h.pass(t)
					h.deeContainer(t, "web").NetworkSettings.Ports = ports
					h.passes(t, "once web is back", rgApply)
				}
				is("before", false, true, "", "", "")

				h.byHand(t, "delete deny "+one)
				h.byHand(t, "deny "+one)
				is("a denial behind the allowance", true, true, dockerfw.Broken, deny, "too far behind. In front of that rule stands rule ")
				settle("a denial behind the allowance")
				is("the allowance behind that denial", false, true, dockerfw.Degraded, deny, "That rule denies the same.")
				anew()
				is("web made anew behind that denial", false, true, dockerfw.Degraded, deny, "That rule denies the same.")
				h.byHand(t, "delete deny "+one)
				is("without that denial", true, true, dockerfw.Broken, deny, "UFW does not have it.")
				settle("without that denial")
				is("Darkpanel's denial again", false, true, "", "", "")

				h.byHand(t, "allow "+one)
				is("an allowance for the denied one", true, true, dockerfw.Degraded, deny, "That rule allows "+denied+" over IPv6. Delete")
				anew()
				is("web made anew beside that allowance", true, true, dockerfw.Degraded, deny, "That rule allows "+denied+" over IPv6. Delete")
				deeConfirm(t, h.engine(t), "firewall.docker.set-sources", `{"privateSources":["10.0.0.0/8"]}`)
				h.byHand(t, "delete allow "+one)
				h.passes(t, "without that allowance", rgApply)
				is("without the admin's allowance", false, true, "", "", "")

				lets := func() bool {
					pv, err := h.engine(t).Plan(t.Context(), eeUser, core.ActionRef{Name: "firewall.container.remove", Version: 1}, []byte(`{"id":"`+allow+`"}`), core.PlanOptions{})
					return err == nil && slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool {
						return strings.HasPrefix(l.Text, denied+"/128 may get in over IPv6 until then: rule manual-") && strings.HasSuffix(l.Text, "container rule "+deny+" no longer denies it")
					})
				}
				if lets() {
					t.Error("without a rule by hand the plan says that somebody may get in once the allowance is gone")
				}
				h.byHand(t, "allow "+all)
				is("the port allowed", false, true, "", "", "")
				if !lets() {
					t.Error("the plan does not say that the rule by hand lets in the denied one once the allowance is gone")
				}
				h.byHand(t, "delete deny "+one)
				h.pass(t)
				is("the denial back in front of what allows the port", false, true, "", "", "")
				anew()
				is("web made anew where the port is allowed", false, true, "", "", "")
				h.byHand(t, "delete allow "+all)
				h.byHand(t, "insert 1 allow "+all)
				is("the port allowed in front of the denial", true, true, dockerfw.Broken, deny, "stands in front of it in UFW. That rule allows everybody.")
				settle("the port allowed in front of the denial")
				is("the denial in front of that", false, true, "", "", "")
				h.byHand(t, "delete allow "+all)
				h.passes(t, "without what allows the port", rgApply)

				wide := "allow in from 2001:db8::/32" + port // for any protocol, a place of its own in UFW
				h.byHand(t, "insert "+strconv.Itoa(predict.RuleCount(h.config().Rules4)+1)+" "+wide)
				is("the port allowed for any protocol in front of the denial", true, true, dockerfw.Broken, deny, "stands in front of it in UFW. That rule allows 2001:db8::/32.")
				settle("the port allowed for any protocol in front of the denial")
				is("the denial in front of that one", false, true, "", "", "")
				h.byHand(t, "delete "+wide)

				h.byHand(t, "deny "+all)
				is("the port denied", false, false, dockerfw.Degraded, allow, "That rule denies everybody over IPv6. Over IPv4 the container rule still counts.")
				st, err := h.fw().dockerState(t.Context(), h.env(), h.loaded)
				if err != nil {
					t.Fatal(err)
				}
				if _, _, notes := besideOthers(h.config(), realizedRules(st), nil); len(notes) == 0 ||
					!strings.Contains(notes[0].Text, " is not in UFW over IPv6, ") || !strings.Contains(notes[0].Text, ", and denies everybody over IPv6") ||
					strings.HasSuffix(notes[0].Text, ". Over IPv4 the container rule still counts") != (name == "iptables") {
					t.Errorf("the port denied: the plan and the log say %+v", notes)
				}
				h.byHand(t, "delete deny "+all)
				h.passes(t, "without what denies the port", rgApply)
				is("after all of it", false, true, "", "", "")
			})
		}
	}
}

// TestARoutedRuleByHandInAContainersPlace: over IPv4 a denial by hand in the place of the
// allowance closes web's port, which the status says for as long as it is there. The other
// way round nothing opens, because the port's own chain refuses whom Darkpanel denies.
func TestARoutedRuleByHandInAContainersPlace(t *testing.T) {
	h := gnOnIPTables(t)
	deeConfirm(t, h.engine(t), "firewall.container.allow", `{"binding":`+deeBinding+`}`)
	deeConfirm(t, h.engine(t), "firewall.container.deny", `{"binding":`+deeBinding+`,"from":"198.51.100.7/32"}`)
	to := " to " + h.deeAddr(t, "web").String() + " port 80"
	is := func(when string, denials int, text string) {
		t.Helper()
		h.clock.Advance(time.Minute)
		h.passes(t, when, nil)
		st := h.status(t)
		if len(st.ManualRoutes) > 0 || len(st.ManualDenials) != denials || (len(st.Issues) > 0) != (text != "") || text != "" && !strings.Contains(st.Issues[0].Reason+" "+st.Issues[0].Detail, text) {
			t.Errorf("%s: routes %q, denials %q, issues %+v; want %d denials and an issue with %q", when, st.ManualRoutes, st.ManualDenials, st.Issues, denials, text)
		}
	}
	is("before", 0, "")
	h.byHand(t, "route allow out on docker0 proto tcp from 198.51.100.7"+to)
	is("the denied one allowed", 0, "")
	h.byHand(t, "route deny out on docker0 proto tcp from any"+to)
	is("the port denied", 1, " is not in effect over IPv4: rule manual-")
	if notes := deeRead[ExposureView](t, h.deeHost, "firewall.exposure").Notes; !slices.ContainsFunc(notes, func(n string) bool {
		return strings.HasSuffix(n, "closes a container's port, whatever Darkpanel allows")
	}) ||
		slices.ContainsFunc(notes, func(n string) bool { return strings.Contains(n, "no effect") }) {
		t.Errorf("the exposure page says %q, want that the denial closes the port", notes)
	}
	h.byHand(t, "route delete deny out on docker0 proto tcp from any"+to)
	h.passes(t, "without that denial", rgApply)
	is("Darkpanel's allowance again", 0, "")
}

// TestTwoBindingsOfOnePort: web's port has a binding for every host address and one for a
// single address. What either denies stays out, also once that one allows nobody any more,
// and the plans say so.
func TestTwoBindingsOfOnePort(t *testing.T) {
	const denied = "198.51.100.7/32"
	for name, start := range map[string]func(*testing.T) *gnHost{"iptables": gnOnIPTables, "nftables": gnOn} {
		t.Run(name, func(t *testing.T) {
			h := start(t)
			one := `{"selector":"web","hostAddr":"192.0.2.10","hostPort":8080,"proto":"tcp"}`
			deeConfirm(t, h.engine(t), "firewall.container.allow", `{"binding":`+deeBinding+`}`)
			deeConfirm(t, h.engine(t), "firewall.container.allow", `{"binding":`+one+`,"from":"203.0.113.0/24"}`)
			deeConfirm(t, h.engine(t), "firewall.container.deny", `{"binding":`+one+`,"from":"`+denied+`"}`)
			row := func(kind dockerfw.Kind) string {
				rows := h.rows(t)
				return rows[slices.IndexFunc(rows, func(r dockerfw.ContainerRule) bool { return r.Kind == kind && r.Binding.HostAddr.IsValid() })].ID
			}
			staysOut := func(when string) {
				t.Helper()
				h.clock.Advance(time.Minute)
				h.passes(t, when, nil)
				route := func(fwstate.Packet) (string, string, error) { return "forward", "docker0", nil }
				for src, want := range map[string]fwstate.Verdict{"198.51.100.7": fwstate.Drop, "198.51.100.8": fwstate.Accept} {
					got := eval.Evaluate(h.loaded.Evaluated(fwstate.V4, false), fwstate.Packet{Family: fwstate.V4, Path: "input", InIface: "eth0", CtState: "NEW", Proto: "tcp",
						Src: netip.MustParseAddr(src), Dst: netip.MustParseAddr("192.0.2.10"), SrcPort: 40000, DstPort: 8080}, route)
					if got.Verdict != want {
						t.Errorf("%s: %s is %s by %s (%s), want %s", when, src, got.Verdict, got.Decided, got.Reason, want)
					}
				}
			}
			staysOut("with both bindings")
			pv, err := h.engine(t).Plan(t.Context(), eeUser, core.ActionRef{Name: "firewall.container.allow", Version: 1}, []byte(`{"binding":`+deeBinding+`,"from":"`+denied+`"}`), core.PlanOptions{})
			if err != nil || !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool {
				return strings.HasPrefix(l.Text, denied+" stays out: container rule "+row(dockerfw.Deny)+" denies it")
			}) {
				t.Errorf("an allowance of the other binding for the denied one: %+v, %v; want the denial named", pv.Diff, err)
			}
			pv, cv, err := deePlanApply(t, h.engine(t), "firewall.container.remove", `{"id":"`+row(dockerfw.Allow)+`"}`)
			if err != nil || slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, " applies again once ") }) {
				t.Fatalf("without the allowance: %+v, %v; want no word that the denial rests", pv.Diff, err)
			}
			if _, err := h.engine(t).Confirm(t.Context(), eeUser, cv.ID); err != nil {
				t.Fatal(err)
			}
			staysOut("with a denial alone")
		})
	}
}

// TestRestoreBesideARuleInAContainersPlace: a snapshot from before Docker's switch to
// nftables has a rule by hand in the place of a container rule, and comes back.
func TestRestoreBesideARuleInAContainersPlace(t *testing.T) {
	h := gnOnIPTables(t)
	h.deePublishV6(t)
	deeConfirm(t, h.engine(t), "firewall.container.allow", `{"binding":`+deeBinding+`}`)
	h.byHand(t, "allow in proto tcp from any to any port 8080")
	h.clock.Advance(time.Minute)
	deeConfirm(t, h.engine(t), "firewall.logging.set", `{"level":"high"}`)
	list := deeRead[SnapshotList](t, h.deeHost, "firewall.snapshots").Snapshots
	h.toNFT(t)
	h.pass(t)
	h.clock.Advance(time.Minute)
	deeConfirm(t, h.engine(t), "firewall.snapshot.restore", `{"id":"`+list[0].ID+`","manual":true}`)
	h.passes(t, "after the restore", nil)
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
