package firewall

import (
	"crypto/rand"
	"errors"
	"fmt"
	"slices"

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
// rules to desired, in the order dockerfw.RuleOps gives them; newID mints
// the id of each added rule. It reads no host state.
func containerRuleOps(cfg fwstate.Config, desired []model.Rule, newID func() string) ([]ufwOp, error) {
	steps, err := dockerfw.RuleOps(slices.Concat(model.Merge(cfg.Rules4, nil), model.Merge(nil, cfg.Rules6)), desired, newID)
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
