package dockerfw

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"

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

// Held is a desired rule that UFW does not hold because By, which is no container rule,
// has its place.
type Held struct{ Rule, By model.Rule }

// Beside returns the desired rules that UFW has a place for beside those of current that
// are no container rules, and the others.
func Beside(current, desired []model.Rule) (rest []model.Rule, held []Held) {
	for _, r := range desired {
		at := slices.IndexFunc(current, func(c model.Rule) bool { return !IsContainerRule(c) && roSameTuple(c, r) })
		if at < 0 {
			rest = append(rest, r)
		} else {
			held = append(held, Held{Rule: r, By: current[at]})
		}
	}
	return rest, held
}

func letsIn(r model.Rule) bool { return r.Action == model.ActionAllow || r.Action == model.ActionLimit }

// Replaced reports whether By does with the traffic what the container rule would.
func (h Held) Replaced() bool { return letsIn(h.Rule) == letsIn(h.By) }

// Passed returns the rules among current, those of both families in the order of their
// files, that leave a denial without effect: with a denial held, what lets somebody in in
// front of By, and with an allowance held, the denials of containers behind By. Only UFW's
// incoming rules decide by their order alone: the chain of a binding refuses its denied
// sources before a routed rule is asked.
func (h Held) Passed(current []model.Rule) []model.Rule {
	if h.Rule.Direction != model.DirIn || !h.Replaced() {
		return nil
	}
	var out []model.Rule
	inFront := true
	for _, c := range current {
		if !IsContainerRule(c) && roSameTuple(c, h.Rule) {
			inFront = false
			continue
		}
		if !roMeets(c, h.Rule) {
			continue
		}
		if letsIn(h.Rule) && !inFront && !letsIn(c) && IsContainerRule(c) || !letsIn(h.Rule) && inFront && letsIn(c) {
			out = append(out, c)
		}
	}
	return out
}

// roMeets reports whether some packet matches both c, any rule of UFW, and the incoming
// container rule r. An application's rule is outside the model, but its line says what it
// matches.
func roMeets(c, r model.Rule) bool {
	if c.Family != r.Family && c.Family != model.FamilyBoth && r.Family != model.FamilyBoth {
		return false
	}
	if c.Raw != "" {
		t, err := model.ParseTuple(c.Raw, c.Family == model.FamilyV6)
		if err != nil {
			return false
		}
		t.DApp, t.SApp = "", ""
		if c, _ = t.Rule(); c.Raw != "" {
			return false
		}
	}
	return model.Overlaps(c.Normalize(), r.Normalize())
}

// roApp names the application of a rule as ufw tells the lines of one apart, "" without.
func roApp(r model.Rule) string {
	if r.Raw == "" {
		return ""
	}
	t, err := model.ParseTuple(r.Raw, r.Family == model.FamilyV6)
	if err != nil || t.DApp == "" && t.SApp == "" {
		return ""
	}
	return strings.Join([]string{t.DApp, t.Dst, t.SApp, t.Src}, " ")
}

// roPrefix is the range of a rule's address, not ok for any.
func roPrefix(s string) (netip.Prefix, bool) {
	if a, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(a, a.BitLen()), true
	}
	p, err := netip.ParsePrefix(s)
	return p, err == nil
}

// roPort is what an incoming rule of a container is for in its family.
func roPort(r model.Rule) string { return string(r.Family) + " " + string(r.Proto) + " " + r.ToPort }

// roEntry is a rule in the numbering list of one family: des is the index of
// the desired rule it keeps, or -1 for a rule that is not a desired one, and cur its
// number in current then, from 1.
type roEntry struct{ des, cur int }

// roBounds says where a desired rule may stand among the rules of others: behind the one
// with the number after in current and in front of the one with the number before, 0 for
// anywhere. Only the desired rules of one group keep an order among each other.
type roBounds struct {
	group         string
	after, before int
}

// roBound returns the bounds of each desired rule. A rule of somebody else that has the
// place of a container rule stands for it: allowances go behind a denial, and denials in
// front of what lets in, as they do of every other rule that lets in some of whom they
// deny, such as one for the port and any protocol. The rules for such a port are a group
// of their own, so that those of other ports stay where they are.
func roBound(current, des []model.Rule, held []Held) []roBounds {
	out := make([]roBounds, len(des))
	for i, d := range des {
		out[i].group = string(d.Family)
	}
	for _, h := range held {
		h.Rule = h.Rule.Normalize()
		if h.Rule.Direction != model.DirIn || !h.Replaced() {
			continue
		}
		at := 1 + slices.IndexFunc(current, func(c model.Rule) bool { return !IsContainerRule(c) && roSameTuple(c, h.Rule) })
		for i, d := range des {
			if d.Direction != model.DirIn || roPort(d) != roPort(h.Rule) {
				continue
			}
			b := &out[i]
			b.group = roPort(d)
			switch {
			case letsIn(d) && !letsIn(h.By):
				b.after = max(b.after, at)
			case !letsIn(d) && letsIn(h.By) && (b.before == 0 || at < b.before):
				b.before = at
			}
		}
	}
	for i, d := range des {
		if d.Direction != model.DirIn || letsIn(d) {
			continue
		}
		at := slices.IndexFunc(current, func(c model.Rule) bool { return !IsContainerRule(c) && letsIn(c) && roMeets(c, d) })
		if at < 0 {
			continue
		}
		// ufw takes no rule in between the lines of an application.
		for at > 0 && current[at-1].Family == current[at].Family && roApp(current[at]) != "" && roApp(current[at-1]) == roApp(current[at]) {
			at--
		}
		if b := &out[i]; b.before == 0 || at+1 < b.before {
			b.before = at + 1
		}
		for j, o := range des {
			if o.Direction == model.DirIn && roPort(o) == roPort(d) {
				out[j].group = roPort(o)
			}
		}
	}
	// A denial that has to stand in front of a rule takes those before it in its group along.
	first := map[string]int{}
	for i := len(des) - 1; i >= 0; i-- {
		b := &out[i]
		if des[i].Direction != model.DirIn || letsIn(des[i]) {
			continue
		}
		if at := first[b.group]; at > 0 && (b.before == 0 || at < b.before) {
			b.before = at
		}
		first[b.group] = b.before
	}
	return out
}

// RuleOps returns the operations that bring the container rules in current,
// the configured rules of both families, to desired. In current the rules of
// each family stand in the order of its file, one for both families once in
// each. A desired rule equal to a current container rule in every field but its
// ID is kept; every other current container rule is deleted and every missing
// desired rule is added at the position that makes UFW's order match desired's.
// Other rules are never deleted or moved. held are the container rules whose place
// others have, as Beside returns them: a denial stays effective beside those. It is
// pure; newID mints the ID of each added rule.
func RuleOps(current, desired []model.Rule, held []Held, newID func() string) ([]RuleOp, error) {
	des, err := roDesired(current, desired)
	if err != nil {
		return nil, err
	}
	for _, c := range current {
		if IsContainerRule(c) && c.Raw != "" {
			return nil, fmt.Errorf("dockerfw: container rule %s is outside the model and cannot be changed", c.ID)
		}
	}

	keeps := make([]int, len(current))
	for j := range keeps {
		keeps[j] = -1
	}
	bounds := roBound(current, des, held)
	last := map[string]int{}
	for i, d := range des {
		for j, c := range current {
			if keeps[j] >= 0 || !IsContainerRule(c) || roKey(c) != roKey(d) {
				continue
			}
			b := bounds[i]
			if j+1 > max(last[b.group], b.after) && (b.before == 0 || j+1 < b.before) {
				keeps[j] = i
				last[b.group] = j + 1
			}
			break
		}
	}
	front := map[string]bool{}
	adds, beyond := roPlace(current, des, keeps, bounds, front)
	for beyond >= 0 {
		b := bounds[beyond]
		front[b.group] = b.before > 0
		for j, k := range keeps {
			if k < 0 || bounds[k].group != b.group {
				continue
			}
			if b.before > 0 && bounds[k].before > 0 || b.before == 0 && k > beyond {
				keeps[j] = -1
			}
		}
		adds, beyond = roPlace(current, des, keeps, bounds, front)
	}

	var ops []RuleOp
	for j, c := range current {
		if IsContainerRule(c) && keeps[j] < 0 {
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
// behind it. It is that of a denial, too, that ufw cannot put right in front of a rule of
// somebody else: the denials of its group have to go to the very front then. Otherwise
// beyond is -1.
func roPlace(current, des []model.Rule, keeps []int, bounds []roBounds, front map[string]bool) (adds []roAddition, beyond int) {
	lists := map[model.Family][]roEntry{}
	for j, c := range current {
		if IsContainerRule(c) && keeps[j] < 0 {
			continue
		}
		for _, f := range []model.Family{model.FamilyV4, model.FamilyV6} {
			if c.Family == f || c.Family == model.FamilyBoth {
				lists[f] = append(lists[f], roEntry{des: keeps[j], cur: j + 1})
			}
		}
	}
	apart := map[model.Family]int{model.FamilyV4: roUncounted(current, model.FamilyV4), model.FamilyV6: roUncounted(current, model.FamilyV6)}
	for i, d := range des {
		if slices.Contains(keeps, i) {
			continue
		}
		list, b := lists[d.Family], bounds[i]
		p, insert := roPosition(list, bounds, i, front[b.group]), 0
		switch {
		case p < len(list)-apart[d.Family]:
			insert = p + 1
			if d.Family == model.FamilyV6 {
				insert += len(lists[model.FamilyV4]) - apart[model.FamilyV4]
			}
		case b.before > 0 || slices.ContainsFunc(list[p:], func(e roEntry) bool { return e.des >= 0 && bounds[e.des].group == b.group }):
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
			if !IsContainerRule(c) && roSameTuple(c, r) {
				return nil, &TakenError{Rule: c}
			}
		}
		des = append(des, r)
	}
	return des, nil
}

// IsContainerRule reports whether r is one of the rules the container rules
// own: a Darkpanel rule whose label names a container rule.
func IsContainerRule(r model.Rule) bool {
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
// right after the nearest earlier desired rule of its group the list
// holds, else at the nearest later one, else at the end, or at the start for front, and
// within its bounds.
func roPosition(list []roEntry, bounds []roBounds, i int, front bool) int {
	b, p := bounds[i], len(list)
	if front {
		p = 0
	}
	near := func(k int) int {
		if bounds[k].group != b.group {
			return -1
		}
		return slices.IndexFunc(list, func(e roEntry) bool { return e.des == k })
	}
	earlier := -1
	for k := i - 1; k >= 0 && earlier < 0; k-- {
		earlier = near(k)
	}
	if earlier >= 0 {
		p = earlier + 1
	}
	for k := i + 1; k < len(bounds) && earlier < 0 && !front; k++ {
		if at := near(k); at >= 0 {
			p = at
			break
		}
	}
	number := func(cur int) int { return slices.IndexFunc(list, func(e roEntry) bool { return e.cur == cur }) }
	if b.after > 0 {
		p = max(p, number(b.after)+1)
	}
	if b.before > 0 {
		p = min(p, number(b.before))
	}
	return p
}
