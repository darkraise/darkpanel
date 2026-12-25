package firewall

import (
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/oklog/ulid/v2"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
)

// newULID returns the source of ids for new UFW rules and new container
// rule rows: each call mints a fresh ULID at the time env's clock reads
// then.
func newULID(env core.Env) func() string {
	return func() string {
		return ulid.MustNew(ulid.Timestamp(env.Clock.Now()), rand.Reader).String()
	}
}

// containerRuleOps returns the ufw operations that bring cfg's container
// rules to desired beside those held, in the order dockerfw.RuleOps gives them; newID
// mints the id of each added rule. It reads no host state.
func containerRuleOps(cfg fwstate.Config, desired []model.Rule, held []dockerfw.Held, newID func() string) ([]ufwOp, error) {
	steps, err := dockerfw.RuleOps(familyOrder(cfg), desired, held, newID)
	if taken, ok := errors.AsType[*dockerfw.TakenError](err); ok {
		// The rules table has a rule for both families once, with an id of its own.
		for _, r := range model.Merge(cfg.Rules4, cfg.Rules6) {
			if dockerfw.SameTraffic(r, taken.Rule) {
				taken.Rule = r
				break
			}
		}
		return nil, errcode.Wrap(errcode.InvalidInput, err,
			"UFW keeps one rule for the same traffic, and a container rule needs the place of one that is there already; delete it first: "+ruleText(taken.Rule))
	}
	if err != nil {
		return nil, fmt.Errorf("firewall: container rule operations: %w", err)
	}
	if len(steps) == 0 {
		return nil, nil
	}
	rules := map[string][]ruleGroup{}
	for _, g := range ruleGroups(cfg) {
		rules[g.Rule.ID] = append(rules[g.Rule.ID], g)
	}
	ops := make([]ufwOp, 0, len(steps))
	for _, s := range steps {
		var op ufwOp
		switch {
		case s.Delete != "":
			found := rules[s.Delete]
			if len(found) != 1 {
				return nil, fmt.Errorf("firewall: container rule operations: %d rules carry the id %s", len(found), s.Delete)
			}
			op = deleteRuleOp(found[0].Rule)
		case s.Insert == 0:
			if op, err = addRuleOp(*s.Add); err != nil {
				return nil, err
			}
		default:
			// An insert is journaled as an add: the rule's tag, not its
			// position, is what recovery and the inverse find it by.
			op = ufwOp{Kind: core.EffectCreate, Resource: ruleResource(s.Add.ID), Args: model.InsertArgs(s.Insert, *s.Add)}
		}
		op.container = true
		ops = append(ops, op)
	}
	return ops, nil
}

// besideOthers splits desired by whether UFW has a place for the rule or a rule that is no
// container rule has it, as after a "ufw allow 8080/tcp" by hand, with a line for each of
// the latter. A change that is not about them has to go on: what a container with another
// address needs would be missing otherwise. Those of the container rules added stay in, so
// that containerRuleOps refuses them.
func besideOthers(cfg fwstate.Config, desired []model.Rule, added []dockerfw.ContainerRule) ([]model.Rule, []dockerfw.Held, []core.DiffLine) {
	isAdded := func(r model.Rule) bool {
		row, _ := dockerfw.RuleOf(r.Comment)
		return slices.ContainsFunc(added, func(a dockerfw.ContainerRule) bool { return a.ID == row })
	}
	_, held := dockerfw.Beside(model.Merge(cfg.Rules4, cfg.Rules6), desired)
	held = slices.DeleteFunc(held, func(h dockerfw.Held) bool { return isAdded(h.Rule) })
	rest := slices.DeleteFunc(slices.Clone(desired), func(r model.Rule) bool {
		return slices.ContainsFunc(held, func(h dockerfw.Held) bool { return h.Rule == r })
	})
	var notes []core.DiffLine
	for _, h := range held {
		row, _ := dockerfw.RuleOf(h.Rule.Comment)
		text := "container rule " + row + " is not in UFW" + over(h.Rule.Family) + ", which keeps one rule for the same traffic: " + ruleText(h.By) + " has its place"
		if overrules(h) {
			text += ", and " + doesTo(h.By) + over(h.Rule.Family)
			if other := otherFamily(h.Rule.Family); slices.ContainsFunc(rest, func(r model.Rule) bool { return r.Comment == h.Rule.Comment && r.Family == other }) {
				text += "." + stillCounts(other)
			}
		}
		notes = append(notes, core.DiffLine{Op: " ", Text: text})
	}
	return rest, held, notes
}

// over names the family of a container's rule in UFW, which is for one of the two.
func over(f model.Family) string {
	if f == model.FamilyV6 {
		return " over IPv6"
	}
	return " over IPv4"
}

func otherFamily(f model.Family) model.Family {
	if f == model.FamilyV4 {
		return model.FamilyV6
	}
	return model.FamilyV4
}

// stillCounts is said of the family in which nothing has the place of a container rule:
// "ufw deny 8080/tcp" reads as if it closed the port, and closes what docker-proxy serves.
func stillCounts(f model.Family) string {
	return strings.Replace(over(f), "over", "Over", 1) + " the container rule still counts"
}

// overrules reports whether somebody else's rule decides otherwise than the container
// rule whose place it has. For a forwarded packet a binding's own chain has refused its
// denied sources before.
func overrules(h dockerfw.Held) bool {
	return !h.Replaced() && (h.Rule.Direction == model.DirIn || letsIn(h.Rule))
}

func doesTo(r model.Rule) string {
	does, who := "denies ", r.From
	if letsIn(r) {
		does = "allows "
	}
	switch who {
	case model.Any:
		who = "everybody"
	case "": // an application's rule, whose text says it
		who = "whom it names"
	}
	return does + who
}

// heldIssues are the container rules that are not in effect because of what somebody has
// done with ufw. Darkpanel never deletes or moves a rule of somebody else.
func heldIssues(cfg fwstate.Config, st dockerState) []dockerfw.Issue {
	var out []dockerfw.Issue
	add := func(is dockerfw.Issue, r model.Rule, why string) {
		row, _ := dockerfw.RuleOf(r.Comment)
		is.Reason = "Container rule " + row + " is not in effect" + over(r.Family) + ": " + why
		if !slices.Contains(out, is) {
			out = append(out, is)
		}
	}
	const back = "Delete that rule, and Darkpanel's is back within 5 minutes"
	all := model.Merge(cfg.Rules4, cfg.Rules6)
	order := familyOrder(cfg)
	listed := func(r model.Rule) model.Rule { return listedIn(all, r) }
	rest, held, _ := besideOthers(cfg, realizedRules(st), nil)
	// Where Docker uses nftables Darkpanel's table decides about what is forwarded, not UFW.
	counts := func(comment string, f model.Family) bool {
		return slices.ContainsFunc(st.realized.Rules, func(r model.Rule) bool {
			return r.Comment == comment && r.Family == f && (st.onNFT() && r.Direction == model.DirRoute ||
				slices.ContainsFunc(order, func(o model.Rule) bool { return dockerfw.IsContainerRule(o) && dockerfw.SameTraffic(o, r) }))
		})
	}
	for _, r := range rest {
		if letsIn(r) {
			continue
		}
		at := slices.IndexFunc(order, func(o model.Rule) bool { return dockerfw.SameTraffic(o, r) })
		if at < 0 {
			at = len(order)
		}
		// Without the allowances either, as before a new container's first pass, nobody gets in.
		passed := dockerfw.Held{Rule: r, By: r}.Passed(order[:at])
		switch {
		case len(passed) == 0:
		case at == len(order):
			add(dockerfw.Issue{Level: dockerfw.Broken, Detail: r.From + " may get in.", Repairable: true}, r, "UFW does not have it.")
		default:
			add(dockerfw.Issue{Level: dockerfw.Broken, Detail: "That rule " + doesTo(passed[0]) + ". A repair puts the container rule in front of it.", Repairable: true},
				r, ruleText(listed(passed[0]))+" stands in front of it in UFW.")
		}
	}
	for _, h := range held {
		by, passed := ruleText(h.By), h.Passed(order)
		switch {
		case overrules(h):
			does := "That rule " + doesTo(h.By) + over(h.Rule.Family) + "."
			if other := otherFamily(h.Rule.Family); counts(h.Rule.Comment, other) {
				does += stillCounts(other) + "."
			}
			add(dockerfw.Issue{Level: dockerfw.Degraded, Detail: does + " " + back + ", or remove the container rule if yours is to count."},
				h.Rule, by+" has its place in UFW.")
		case letsIn(h.Rule): // what it lets in too early is said of the denial above
		case len(passed) > 0:
			first := listed(passed[0])
			is := dockerfw.Issue{Level: dockerfw.Degraded, Detail: "In front of that rule stands " + ruleText(first) + ". " + back + "."}
			if slices.ContainsFunc(passed, dockerfw.IsContainerRule) {
				is = dockerfw.Issue{Level: dockerfw.Broken, Detail: "In front of that rule stands " + ruleText(first) + ". A repair puts Darkpanel's allowances behind it.", Repairable: true}
			}
			add(is, h.Rule, by+" has its place in UFW, too far behind.")
		case h.Rule.Direction == model.DirIn:
			add(dockerfw.Issue{Level: dockerfw.Degraded, Detail: "That rule denies the same. " + back + "."}, h.Rule, by+" has its place in UFW.")
		}
	}
	return out
}

// listedIn is the rule r of one family as the rules table (all) has it: one for both
// families is there once, with an id of its own.
func listedIn(all []model.Rule, r model.Rule) model.Rule {
	if at := slices.IndexFunc(all, func(o model.Rule) bool { return dockerfw.SameTraffic(o, r) }); r.Raw == "" && at >= 0 {
		return all[at]
	}
	return r
}

// familyOrder are UFW's rules in the order of each family's file, one for both families
// once in each.
func familyOrder(cfg fwstate.Config) []model.Rule {
	return slices.Concat(model.Merge(cfg.Rules4, nil), model.Merge(nil, cfg.Rules6))
}
