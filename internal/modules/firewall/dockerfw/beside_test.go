package dockerfw

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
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

// bsTo4 is the same for IPv4.
var bsTo4 = strings.NewReplacer("::/0", "0.0.0.0/0", "2001:db8::/32", "203.0.0.0/16", "2001:db8:bad::7", "203.0.113.7", "2001:db8:bad::9", "203.0.113.9",
	"2001:db8:1::/48", "198.51.100.0/24", "/128", "/32")

// bsWider are rules of the user's in user6.rules that let in more than one port, protocol
// or source of a container rule, or a part of its sources: each has a place of its own.
var bsWider = [][]string{
	{"allow any 8080 ::/0 any ::/0 in"},
	{"limit tcp 8000:8100 ::/0 any ::/0 in"},
	{"allow any any ::/0 any ::/0 in_eth0"},
	{"allow any any ::/0 any 2001:db8::/32 in"},
	{"allow any 8080 ::/0 any 2001:db8:bad::7 in"},
	{"allow tcp 443,8080 ::/0 any ::/0 Web - in"},
	// ufw takes no rule in between the lines of an application.
	{"allow udp 137,138 ::/0 any ::/0 Web - in", "allow tcp 139,8080 ::/0 any ::/0 Web - in"},
	{"allow tcp 8080 ::/0 any ::/0 in", "allow any 8080 ::/0 any ::/0 in"}, // the first has the place of a container rule
	{"deny any 8080 ::/0 any 2001:db8:bad::9 in", "allow any 8080 ::/0 any 2001:db8:bad::7 in", "allow udp 53 ::/0 any ::/0 in", "allow any 8080 ::/0 any ::/0 in"},
}

func bsUser(rules []model.Rule) []string {
	var out []string
	for _, r := range rules {
		if !IsContainerRule(r) {
			out = append(out, r.ID)
		}
	}
	return out
}

// bsOther are the rules for api's port, each with how many of the user's stand before it.
func bsOther(rules []model.Rule) []string {
	var out []string
	users := 0
	for _, r := range rules {
		switch {
		case !IsContainerRule(r):
			users++
		case r.ToPort == "8081":
			out = append(out, fmt.Sprint(r.ID, " behind ", users))
		}
	}
	return out
}

// bsBeside puts lines of the user's at every place among the rules that small sets of
// container rules need.
func bsBeside(t *testing.T, w rsWorld, lines []string) {
	t.Helper()
	family, to := fwstate.V6, strings.NewReplacer()
	if w.name == rsWorlds()[2].name { // the one that docker-proxy serves over IPv4
		family, to = fwstate.V4, bsTo4
	}
	file := func(cfg *fwstate.Config) *[]model.Tuple {
		if family == fwstate.V4 {
			return &cfg.Rules4
		}
		return &cfg.Rules6
	}
	var tuples []model.Tuple
	var user []model.Rule
	for _, line := range lines {
		tuple, err := model.ParseTuple("### tuple ### "+to.Replace(line), family == fwstate.V6)
		if err != nil {
			t.Fatal(err)
		}
		r, _ := tuple.Rule()
		tuples, user = append(tuples, tuple), append(user, r)
	}
	passed := 0
	denied := func(h *rsHost, settled bool) {
		t.Helper()
		rs := h.load(t, family, true)
		wanted, _ := Beside(rsHeld(h.cfg), h.wanted(true)) // whom the user allows in the place of the denial itself may get in
		for _, client := range rsClients[family] {
			src := netip.MustParseAddr(client)
			for _, b := range w.bindings {
				out := slices.ContainsFunc(wanted, func(r model.Rule) bool {
					return !letsIn(r) && r.ToPort == strconv.Itoa(int(b.HostPort)) && r.Family == model.Family(family) && rsHas(r, src)
				})
				got := eval.Evaluate(rs, rsArrives(family, src, b.HostPort), nil)
				if !out || got.Verdict == fwstate.Drop {
					continue
				}
				if settled {
					t.Fatalf("%s: the denied %s gets in to %d by %q\n%+v", h, src, b.HostPort, rsRule(rs, got.Decided), rsHeld(h.cfg))
				}
				passed++
				if !slices.ContainsFunc(wanted, func(r model.Rule) bool { return !letsIn(r) && len(Held{Rule: r, By: r}.Passed(rsHeld(h.cfg))) > 0 }) {
					t.Fatalf("%s: %s gets in by %q, which nothing names", h, src, rsRule(rs, got.Decided))
				}
			}
		}
	}
	visit := func(h *rsHost) {
		base := *h
		base.pass(t, true)
		// ufw keeps one rule for the same traffic.
		*file(&base.cfg) = slices.DeleteFunc(slices.Clone(*file(&base.cfg)), func(o model.Tuple) bool {
			r, _ := o.Rule()
			return slices.ContainsFunc(user, func(u model.Rule) bool { return u.Raw == "" && roSameTuple(u, r) })
		})
		for at := range len(*file(&base.cfg)) + 1 {
			host := base
			*file(&host.cfg) = slices.Insert(slices.Clone(*file(&base.cfg)), at, tuples...)
			for _, args := range []string{"allow in proto tcp from any to any port 9", "delete allow in proto tcp from any to any port 9"} { // ufw writes the file anew
				host.ufw(t, strings.Fields(args))
			}
			denied(&host, false)
			users, other := bsUser(rsHeld(host.cfg)), bsOther(rsHeld(host.cfg))
			stay := func(when string) {
				t.Helper()
				denied(&host, true)
				if now := bsUser(rsHeld(host.cfg)); !slices.Equal(now, users) {
					t.Fatalf("%s, %s: the user's rules are %q, were %q", &host, when, now, users)
				}
				if now := bsOther(rsHeld(host.cfg)); strings.Contains(lines[0], " 8080 ") && !slices.Equal(now, other) {
					t.Fatalf("%s, %s: the rules for the other port are %q, were %q", &host, when, now, other)
				}
			}
			host.pass(t, true)
			stay("after a pass")
			all := host.facts.Containers
			host.facts.Containers = all[1:]
			host.pass(t, true)
			host.facts.Containers = all
			host.pass(t, true)
			stay("made anew")
		}
	}
	rsEach(w, 2, visit)
	// Two denials of which the user's rule can let in one alone.
	one, two := to.Replace("2001:db8:1::/48"), to.Replace("2001:db8:bad::7/128")
	for _, froms := range [][]string{{one, two}, {two, one}} {
		h, _ := rsNew(w).with(w.bindings[0], Allow, "")
		for _, from := range froms {
			h, _ = h.with(w.bindings[0], Deny, from)
		}
		visit(&h)
	}
	if passed == 0 {
		t.Errorf("%s: the user's rule never stood in front of a denial", w.name)
	}
}

// TestADenialInFrontOfAWiderRuleOfTheUser: whom a container rule denies stays out beside
// any other rule of the user's that lets him in, wherever that one stands, and Passed names
// it until the next pass. A second pass changes nothing, the user's rules stay in their
// order, and those for another container's port stay where they are.
func TestADenialInFrontOfAWiderRuleOfTheUser(t *testing.T) {
	for _, lines := range bsWider {
		t.Run(strings.Join(lines, "; "), func(t *testing.T) {
			t.Parallel()
			for _, w := range []rsWorld{rsWorlds()[0], rsWorlds()[2], rsWorlds()[3]} {
				bsBeside(t, w, lines)
			}
		})
	}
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
