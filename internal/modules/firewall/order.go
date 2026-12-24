package firewall

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
)

// maxOrderNotes is how many rules before a new one its plan names.
const maxOrderNotes = 5

// orderNotes says of each rule of ids, which a change adds to end up with cfg, when a
// rule before it decides the same traffic in another way: UFW goes by the first rule
// that matches and puts a new one last.
func orderNotes(cfg fwstate.Config, ids []string) []core.DiffLine {
	groups := ruleGroups(cfg)
	var out []core.DiffLine
	for _, id := range ids {
		at := slices.IndexFunc(groups, func(g ruleGroup) bool { return g.Rule.ID == id })
		if at < 0 {
			continue
		}
		var notes []core.DiffLine
		note := func(text string) {
			if line := (core.DiffLine{Op: " ", Text: text}); !slices.Contains(notes, line) {
				notes = append(notes, line)
			}
		}
		added := groups[at]
		name := "this rule"
		if id != planRuleID && len(ids) > 1 {
			name = "rule " + id
		}
		dead4, part4 := decidedBefore(groups, added, func(g ruleGroup) int { return g.I4 })
		dead6, part6 := decidedBefore(groups, added, func(g ruleGroup) int { return g.I6 })
		over4, over6 := " over IPv4", " over IPv6"
		if added.I4 < 0 || added.I6 < 0 || (dead4 != nil && dead6 != nil && dead4.ID == dead6.ID) {
			over4, over6 = "", ""
		}
		dead := func(by *model.Rule, over string) {
			if by == nil {
				return
			}
			way := "Delete that one and add it again after this one, or put this one before it with sudo ufw insert on the host"
			if row, ok := dockerfw.RuleOf(by.Comment); ok && by.Origin == model.OriginDarkpanel {
				way = "It belongs to the container rule " + row + ": "
				if !letsIn(added.Rule) {
					way += "use firewall.container.deny to close the port to some addresses, or "
				}
				way += "remove the container rule with firewall.container.remove"
			}
			note(fmt.Sprintf("%s has no effect%s: %s comes first and decides about all of its traffic. %s", name, over, ruleText(*by), way))
		}
		dead(dead4, over4)
		dead(dead6, over6)
		for _, r := range append(part4, part6...) {
			note(fmt.Sprintf("%s does not close what a rule before it lets in: %s", name, ruleText(r)))
		}
		if n := len(notes) - maxOrderNotes; n > 0 {
			notes = append(notes[:maxOrderNotes], core.DiffLine{Op: " ", Text: fmt.Sprintf("and %d more rules before it let traffic in", n)})
		}
		out = append(out, notes...)
	}
	return out
}

// decidedBefore looks in one family, in which place gives a rule's position or -1, at
// the rules before added: dead is the one that decides about all of its traffic in
// another way, which a limit is to an allow, and open are otherwise those that let in
// some of what added closes.
func decidedBefore(groups []ruleGroup, added ruleGroup, place func(ruleGroup) int) (dead *model.Rule, open []model.Rule) {
	before := slices.DeleteFunc(slices.Clone(groups), func(g ruleGroup) bool { return place(g) < 0 || place(g) >= place(added) })
	slices.SortFunc(before, func(a, b ruleGroup) int { return cmp.Compare(place(a), place(b)) })
	for _, g := range before {
		other := letsIn(g.Rule) != letsIn(added.Rule)
		switch {
		case model.Covers(g.Rule, added.Rule):
			if other || (g.Rule.Action == model.ActionLimit) != (added.Rule.Action == model.ActionLimit) {
				return &g.Rule, nil
			}
			return nil, open
		case other && !letsIn(added.Rule) && model.Overlaps(g.Rule, added.Rule):
			open = append(open, g.Rule)
		}
	}
	return nil, open
}
