package firewall

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// How UFW holds a rule that another module asks for.
const (
	RuleHeld    = "held"    // under its id, as it was sent
	RuleOther   = "other"   // by a rule that is no stray: a manual one, or one made on the Firewall page, has the same content
	RulePart    = "part"    // under its id for one of its two address families: somebody deleted the other half, or UFW had no IPv6 when it was sent
	RuleChanged = "changed" // under its id with another content; firewall.rules.apply adds none beside it
	RuleMissing = "missing"
)

// Held is what UFW's configuration has of the rules of another module.
type Held struct {
	Installed bool              // UFW and its files are there
	Active    bool              // UFW is turned on
	Rules     map[string]string // by id: RuleHeld or another of these words
	Strays    []model.Rule      // Darkpanel's rules whose id starts with the prefix and that were not asked about
}

// HeldRules reads from UFW's files how it holds rules, each with the id it was
// sent to firewall.rules.apply with, and which other rules of Darkpanel have an
// id that starts with prefix.
func HeldRules(rules []model.Rule, prefix string) (Held, error) {
	return productionFW().heldRules(rules, prefix)
}

func (f fw) heldRules(rules []model.Rule, prefix string) (Held, error) {
	cfg, installed, err := f.bareConfig()
	if err != nil {
		return Held{}, fmt.Errorf("firewall: read UFW's rules: %w", err)
	}
	out := Held{Installed: installed, Active: cfg.Enabled, Rules: make(map[string]string, len(rules))}
	for _, r := range rules {
		r = r.Normalize()
		out.Rules[r.ID] = heldAs(cfg, r)
		if is := out.Rules[r.ID]; is == RuleHeld || is == RuleChanged {
			continue
		}
		if _, ok := holder(cfg, r, func(h model.Rule) bool { return h.ID != r.ID && !strings.HasPrefix(h.ID, prefix) }); ok {
			out.Rules[r.ID] = RuleOther
		}
	}
	for _, g := range ruleGroups(cfg) {
		_, asked := out.Rules[g.Rule.ID]
		if g.Rule.Origin == model.OriginDarkpanel && strings.HasPrefix(g.Rule.ID, prefix) && !asked {
			out.Strays = append(out.Strays, g.Rule)
		}
	}
	return out, nil
}

// heldAs is how cfg holds r under its id, whatever label it has there.
func heldAs(cfg fwstate.Config, r model.Rule) string {
	groups := findRules(cfg, r.ID)
	if len(groups) == 0 {
		return RuleMissing
	}
	held := groups[0].Rule
	r.Comment = held.Comment
	whole := held
	whole.Family = r.Family
	switch {
	case len(groups) > 1:
		return RuleChanged
	case sameRule(cfg, held, r):
		return RuleHeld
	case r.Family == model.FamilyBoth && ruleText(whole) == ruleText(r):
		return RulePart
	}
	return RuleChanged
}

// Admits reports whether the loaded rules let the first packet of proto, "tcp" or
// "udp", from an address in to port, bound to every address of this host. An
// unspecified address, 0.0.0.0 or ::, stands for the internet of its family: an
// address that no rule names. It is an error when that cannot be judged, as on a
// host that the internet does not reach at all. Each call reads the loaded rules
// anew.
func Admits(ctx context.Context, env core.Env, proto string, from netip.Addr, port uint16) (bool, error) {
	return productionFW().admits(ctx, env, proto, from, port)
}

func (f fw) admits(ctx context.Context, env core.Env, proto string, from netip.Addr, port uint16) (bool, error) {
	cur, err := f.d.readLoaded(ctx, env)
	if err != nil {
		return false, fmt.Errorf("firewall: read the loaded state: %w", err)
	}
	if reasons := hostUnsupported(fwstate.Config{}, cur); len(reasons) > 0 {
		return false, errors.New("firewall: the loaded rules cannot be judged: " + strings.Join(reasons, "; "))
	}
	in := exposureInput{cur: cur}
	if _, err := f.exposureNet(&in); err != nil {
		return false, fmt.Errorf("firewall: %w", err)
	}
	from = from.Unmap()
	inputs, _ := exposureInputs(in)
	input, target := inputs[1], exposure.Target{Proto: proto, Port: port}
	if from.Is4() {
		input = inputs[0]
	}
	if from.IsUnspecified() {
		word, note := exposure.Stranger(input, target)
		if word == exposure.StrangerUnknown || word == exposure.StrangerUnreachable {
			return false, notJudged(proto, from, note)
		}
		return word == exposure.StrangerOpen || word == exposure.StrangerInside, nil
	}
	// The packets come in where the answers leave. Those of a tunnel itself do
	// not leave by it, whatever a lookup without their mark says.
	rt, err := f.d.routeGet(netstat.RouteQuery{Dst: from})
	if err == nil && !slices.ContainsFunc(in.wireguards, func(d wg.Device) bool { return d.Name == rt.OutIface }) {
		input.Ifaces = slices.DeleteFunc(slices.Clone(input.Ifaces), func(i exposure.Iface) bool { return i.Name != rt.OutIface })
	}
	switch res := exposure.First(input, target, from); res.Verdict {
	case fwstate.Accept:
		return true, nil
	case fwstate.Drop, fwstate.Reject:
		return false, nil
	default:
		return false, notJudged(proto, from, res.Reason)
	}
}

func notJudged(proto string, from netip.Addr, why string) error {
	return fmt.Errorf("firewall: whether the rules let %s from %s in cannot be judged: %s", proto, from, cmp.Or(why, "no interface receives it"))
}
