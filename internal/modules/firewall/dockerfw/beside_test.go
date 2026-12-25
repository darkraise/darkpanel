package dockerfw

import (
	"fmt"
	"net/netip"
	"slices"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
)

// pass brings UFW's rules to those that the container rules need beside the user's own, as
// the reconcile task does, and returns the ones that have no place.
func (h *rsHost) pass(t *testing.T, nft bool) []Held {
	t.Helper()
	rest, held := Beside(rsHeld(h.cfg), h.wanted(nft))
	ops, err := RuleOps(rsHeld(h.cfg), rest, held, h.newID)
	if err != nil {
		t.Fatalf("%s: %v", h, err)
	}
	h.run(t, ops)
	if again, err := RuleOps(rsHeld(h.cfg), rest, held, h.newID); err != nil || len(again) > 0 {
		t.Fatalf("%s: a second pass wants\n%s (%v)", h, roShow(again), err)
	}
	return held
}

// rsHas reports whether r is for src.
func rsHas(r model.Rule, src netip.Addr) bool {
	p, ok := roPrefix(r.From)
	return !ok || p.Contains(src)
}

// TestARuleOfTheUserInAContainerRulesPlace: ufw takes a rule that the user types for the
// same traffic in place of a container rule, whatever it does. Nobody whom the container
// rules deny gets in then but by the user's own allowance in the place of that very denial,
// and nobody whom they allow stays out but by the user's own denial: after a pass, and
// after the container was made anew, beside another container's rules and beside a rule
// whose lines ufw counts as one. Before the pass Passed names what lets a denied one in.
func TestARuleOfTheUserInAContainerRulesPlace(t *testing.T) {
	route := func(fwstate.Packet) (string, string, error) { return "forward", "docker0", nil }
	worlds := rsWorlds()
	for _, w := range worlds[:4] {
		for _, nft := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, nftables %t", w.name, nft), func(t *testing.T) {
				t.Parallel()
				typed, passed := 0, 0
				check := func(h *rsHost, r, mine model.Rule, by string, settled bool) {
					t.Helper()
					family := fwstate.Family(r.Family)
					_, held := Beside(rsHeld(h.cfg), h.wanted(nft))
					open := slices.ContainsFunc(held, func(x Held) bool { return len(x.Passed(rsHeld(h.cfg))) > 0 })
					if open && settled {
						t.Fatalf("%s, beside %q: a denial is still without effect after the pass: %+v", h, by, rsHeld(h.cfg))
					}
					if open {
						passed++
					}
					rs := h.load(t, family, nft)
					for _, client := range rsClients[family] {
						src := netip.MustParseAddr(client)
						for _, b := range w.bindings {
							got := eval.Evaluate(rs, rsArrives(family, src, b.HostPort), route)
							in, want := got.Verdict == fwstate.Accept, h.promised(b.HostPort, src)
							user := rsRule(rs, got.Decided) == by
							// The user allows whom r denies, and no other container rule denies him.
							allowed := !letsIn(r) && letsIn(mine) && rsHas(r, src) &&
								(user || !slices.ContainsFunc(h.rows, func(o ContainerRule) bool {
									return o.Kind == Deny && LabelPrefix+o.ID != r.Comment && o.Binding.HostPort == b.HostPort && o.From.Contains(src)
								}))
							switch {
							case got.Verdict == fwstate.Unknown:
								t.Fatalf("%s, beside %q: %s to port %d: %s", h, by, src, b.HostPort, got.Reason)
							case in == want, !in && user, in && allowed, !settled && in && open:
							default:
								t.Fatalf("%s, beside %q in the place of %s, nftables %t, settled %t: %s to port %d is let in: %t, by %q\n%+v", h, by, r.Comment, nft, settled, src, b.HostPort, in, rsRule(rs, got.Decided), rsHeld(h.cfg))
							}
						}
					}
				}
				most := 2
				if nft && (w.name == worlds[0].name || w.name == worlds[3].name) { // no routed rules, which nothing here moves
					most = 3
				}
				rsEach(w, most, func(h *rsHost) {
					for _, crowded := range []bool{false, true} {
						base := *h
						if crowded {
							base.cfg = rsAllowCIFS(t, base.cfg)
						}
						base.pass(t, nft)
						for _, r := range base.wanted(nft) {
							for _, action := range []model.Action{model.ActionAllow, model.ActionDeny} {
								mine := r
								mine.Action, mine.Comment, mine.ID = action, "", ""
								alone := rsNew(w)
								args := model.AddArgs(mine)
								args = args[:len(args)-2] // the comment, which is Darkpanel's
								alone.ufw(t, args)
								chain := map[bool]string{true: "ufw6", false: "ufw"}[r.Family == model.FamilyV6] + map[bool]string{true: "-user-input", false: "-user-forward"}[r.Direction == model.DirIn]
								by := alone.load(t, fwstate.Family(r.Family), nft).Table("filter").Chain(chain).Rules[0].Text
								for _, deleted := range []bool{false, true} {
									typed++
									host := base
									if deleted {
										all := rsHeld(host.cfg)
										host.ufw(t, model.DeleteArgs(all[slices.IndexFunc(all, func(o model.Rule) bool { return roSameTuple(o, r) })]))
									}
									host.ufw(t, args)
									check(&host, r, mine, by, false)
									host.pass(t, nft)
									check(&host, r, mine, by, true)
									all := host.facts.Containers
									host.facts.Containers = all[1:]
									host.pass(t, nft)
									host.facts.Containers = all
									host.pass(t, nft)
									check(&host, r, mine, by, true)
								}
							}
						}
					}
				})
				t.Logf("%d rules typed, %d of them leave a denial without effect until the pass", typed, passed)
			})
		}
	}
}
