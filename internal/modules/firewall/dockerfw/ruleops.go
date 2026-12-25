package dockerfw

import (
	"fmt"
	"slices"

	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/firewall/predict"
)

// RuleOp is one step that brings UFW's container rules to the desired ones:
// the deletion of a rule, or the addition of one.
type RuleOp struct {
	Delete string      // a rule id to delete; empty for an add
	Add    *model.Rule // a rule to add, with its new ID
	Insert int         // 1-based position for Add in UFW's numbering; 0 appends
}

// TakenError says that UFW holds Rule, which is no container rule, for the same traffic
// as a desired one and keeps only one of the two.
type TakenError struct{ Rule model.Rule }

func (e *TakenError) Error() string {
	return "dockerfw: a container rule would take over the rule " + e.Rule.ID + ": ufw keeps one rule per tuple"
}

// roEntry is a rule in the numbering list of one family: des is the index of
// the desired rule it keeps, or -1 for a rule that is not a desired one.
type roEntry struct{ des int }

// RuleOps returns the operations that bring the container rules in current,
// the configured rules of both families, to desired. In current the rules of
// each family stand in the order of its file, one for both families once in
// each. A desired rule equal to a current container rule in every field but its
// ID is kept; every other current container rule is deleted and every missing
// desired rule is added at the position that makes UFW's order match desired's.
// Other rules are never deleted or moved. It is pure; newID mints the ID of each
// added rule.
func RuleOps(current []model.Rule, desired []model.Rule, newID func() string) ([]RuleOp, error) {
	des, err := roDesired(current, desired)
	if err != nil {
		return nil, err
	}
	for _, c := range current {
		if roIsContainer(c) && c.Raw != "" {
			return nil, fmt.Errorf("dockerfw: container rule %s is outside the model and cannot be changed", c.ID)
		}
	}

	keeps := make([]int, len(current))
	for j := range keeps {
		keeps[j] = -1
	}
	last := map[model.Family]int{}
	for i, d := range des {
		for j, c := range current {
			if keeps[j] >= 0 || !roIsContainer(c) || roKey(c) != roKey(d) {
				continue
			}
			if j+1 > last[d.Family] {
				keeps[j] = i
				last[d.Family] = j + 1
			}
			break
		}
	}
	adds, beyond := roPlace(current, des, keeps)
	for beyond >= 0 {
		for j, k := range keeps {
			if k > beyond && des[k].Family == des[beyond].Family {
				keeps[j] = -1
			}
		}
		adds, beyond = roPlace(current, des, keeps)
	}

	var ops []RuleOp
	for j, c := range current {
		if roIsContainer(c) && keeps[j] < 0 {
			ops = append(ops, RuleOp{Delete: c.ID})
		}
	}
	for _, a := range adds {
		rule := des[a.des]
		rule.ID = newID()
		if err := rule.Validate(); err != nil {
			return nil, fmt.Errorf("dockerfw: rule for %q: %v", rule.Comment, err) //nolint:errorlint // wrapping would let the field errors reach a client as the request's own
		}
		ops = append(ops, RuleOp{Add: &rule, Insert: a.insert})
	}
	return ops, nil
}

// roAddition is the desired rule des and the position at which ufw inserts it, 0 to
// append it.
type roAddition struct{ des, insert int }

// roPlace returns the desired rules that keeps, by index of current, does not have, with
// their positions once the other container rules are deleted. ufw refuses a position
// beyond its own count of a family's rules, which has an application's rule of several
// protocols once, though its file has a line for each. For a rule that would stand there
// in front of kept ones beyond is its index in des, and those have to be added again
// behind it; otherwise beyond is -1.
func roPlace(current, des []model.Rule, keeps []int) (adds []roAddition, beyond int) {
	lists := map[model.Family][]roEntry{}
	for j, c := range current {
		if roIsContainer(c) && keeps[j] < 0 {
			continue
		}
		for _, f := range []model.Family{model.FamilyV4, model.FamilyV6} {
			if c.Family == f || c.Family == model.FamilyBoth {
				lists[f] = append(lists[f], roEntry{des: keeps[j]})
			}
		}
	}
	apart := map[model.Family]int{model.FamilyV4: roUncounted(current, model.FamilyV4), model.FamilyV6: roUncounted(current, model.FamilyV6)}
	for i, d := range des {
		if slices.Contains(keeps, i) {
			continue
		}
		list := lists[d.Family]
		p, insert := roPosition(list, des, i), 0
		switch {
		case p < len(list)-apart[d.Family]:
			insert = p + 1
			if d.Family == model.FamilyV6 {
				insert += len(lists[model.FamilyV4]) - apart[model.FamilyV4]
			}
		case slices.ContainsFunc(list[p:], func(e roEntry) bool { return e.des >= 0 }):
			return nil, i
		default:
			p = len(list)
		}
		lists[d.Family] = slices.Insert(list, p, roEntry{des: i})
		adds = append(adds, roAddition{des: i, insert: insert})
	}
	return adds, -1
}

// roUncounted is how many lines of a family ufw leaves out of its count.
func roUncounted(rules []model.Rule, family model.Family) int {
	var lines []model.Tuple
	for _, r := range rules {
		if r.Raw == "" || r.Family != family {
			continue
		}
		if t, err := model.ParseTuple(r.Raw, family == model.FamilyV6); err == nil {
			lines = append(lines, t)
		}
	}
	return len(lines) - predict.RuleCount(lines)
}

// roDesired normalizes and checks the desired rules and returns the ones to
// realize: one per tuple, in order.
func roDesired(current, desired []model.Rule) ([]model.Rule, error) {
	var des []model.Rule
	for _, r := range desired {
		r = r.Normalize()
		if _, ok := RuleOf(r.Comment); !ok || r.Origin != model.OriginDarkpanel {
			return nil, fmt.Errorf("dockerfw: desired rule %q has no container label", r.Comment)
		}
		if r.Family != model.FamilyV4 && r.Family != model.FamilyV6 {
			return nil, fmt.Errorf("dockerfw: desired rule %q is for family %q, not one family", r.Comment, r.Family)
		}
		if slices.ContainsFunc(des, func(e model.Rule) bool { return e.Family == r.Family && roTuple(e) == roTuple(r) }) {
			continue
		}
		for _, c := range current {
			if !roIsContainer(c) && roSameTuple(c, r) {
				return nil, &TakenError{Rule: c}
			}
		}
		des = append(des, r)
	}
	return des, nil
}

// roIsContainer reports whether r is one of the rules the container rules
// own: a Darkpanel rule whose label names a container rule.
func roIsContainer(r model.Rule) bool {
	_, ok := RuleOf(r.Comment)
	return ok && (r.Origin == "" || r.Origin == model.OriginDarkpanel)
}

// roTuple is what UFW matches a rule on.
func roTuple(r model.Rule) model.Rule {
	r = r.Normalize()
	r.ID, r.Comment, r.Raw, r.Origin = "", "", "", ""
	return r
}

// SameTraffic reports whether UFW has one place for a and b.
func SameTraffic(a, b model.Rule) bool { return roSameTuple(a, b) }

// roSameTuple reports whether a and b are one rule to UFW, whatever they do with the
// traffic, family both being compatible with each single family.
func roSameTuple(a, b model.Rule) bool {
	ta, tb := roTuple(a), roTuple(b)
	if ta.Family != tb.Family && ta.Family != model.FamilyBoth && tb.Family != model.FamilyBoth {
		return false
	}
	ta.Family, ta.Action, ta.Log = "", "", ""
	tb.Family, tb.Action, tb.Log = "", "", ""
	return ta == tb
}

// roKey is a rule as the keep pass compares it: every field but its ID and
// Raw.
func roKey(r model.Rule) model.Rule {
	r = r.Normalize()
	r.ID, r.Raw = "", ""
	return r
}

// roPosition returns the 0-based index at which desired rule i enters list:
// right after the nearest earlier desired rule of its family the list
// holds, else at the nearest later one, else at the end.
func roPosition(list []roEntry, des []model.Rule, i int) int {
	for k := i - 1; k >= 0; k-- {
		if des[k].Family != des[i].Family {
			continue
		}
		if at := slices.Index(list, roEntry{des: k}); at >= 0 {
			return at + 1
		}
	}
	for k := i + 1; k < len(des); k++ {
		if des[k].Family != des[i].Family {
			continue
		}
		if at := slices.Index(list, roEntry{des: k}); at >= 0 {
			return at
		}
	}
	return len(list)
}
