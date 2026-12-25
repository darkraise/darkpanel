package firewall

import (
	"context"
	"errors"
	"fmt"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
)

// RuleAddInput is the input of firewall.rule.add (v1): one rule without an
// id; the action tags it with its change's id.
type RuleAddInput struct {
	core.Guarded
	Rule   model.Rule `json:"rule"`
	Manual bool       `json:"manual,omitempty" jsonschema_description:"Confirms the manual rules the change removes, such as the IPv6 rules a reload with IPV6=no discards (spec 2.2)."`
}

// RuleDeleteInput is the input of firewall.rule.delete (v1).
type RuleDeleteInput struct {
	core.Guarded
	ID     string `json:"id" jsonschema:"pattern=^([0-9A-HJKMNP-TV-Z]{26}|manual-[0-9a-f]{16})$" jsonschema_description:"The rule's id, as firewall.status lists it."`
	Manual bool   `json:"manual,omitempty" jsonschema_description:"Confirms deleting a manual rule (spec 2.2)."`
}

// changeRuleID is the id rule.add gives its rule: the change's id, a ULID
// unique to the change; a plan, which has no change yet, uses planRuleID.
func changeRuleID(env core.Env) string {
	if env.ChangeID != "" {
		return env.ChangeID
	}
	return planRuleID
}

// fieldErrors prefixes the field paths of an invalid-input error.
func fieldErrors(err error, prefix string) error {
	var e *errcode.Error
	if !errors.As(err, &e) || e.Code != errcode.InvalidInput {
		return err
	}
	out := &errcode.Error{Code: e.Code, Detail: e.Detail}
	for _, fe := range e.Fields {
		out.Fields = append(out.Fields, errcode.FieldError{Path: prefix + fe.Path, Message: fe.Message})
	}
	return out
}

// newRule validates a rule a caller asks Darkpanel to add (spec 2.2): it
// carries no id, which the caller supplies, and is Darkpanel's; field
// paths start with path.
func newRule(r model.Rule, id, path string) (model.Rule, error) {
	var fields []errcode.FieldError
	if r.ID != "" {
		fields = append(fields, errcode.FieldError{Path: path + "/id", Message: "Darkpanel assigns the id"})
	}
	if r.Origin == model.OriginManual {
		fields = append(fields, errcode.FieldError{Path: path + "/origin", Message: "a rule Darkpanel adds is Darkpanel's"})
	}
	if len(fields) > 0 {
		return model.Rule{}, &errcode.Error{Code: errcode.InvalidInput, Detail: "the rule is not a new Darkpanel rule", Fields: fields}
	}
	r = r.Normalize()
	r.ID, r.Origin = id, model.OriginDarkpanel
	if err := r.Validate(); err != nil {
		return model.Rule{}, fieldErrors(err, path)
	}
	return r, nil
}

// errRuleHeld is the cause of a refusal because UFW has a rule for the same traffic.
var errRuleHeld = errors.New("UFW has a rule for the same traffic")

// addOp is the effect that adds r to cfg, with the configuration it
// leads to. UFW skips a rule it already holds under another comment, so a
// rule the prediction does not add is refused. So is one that would take the
// place of another rule, because UFW keeps one rule for the same traffic: undoing
// the addition would not bring the other one back.
func (f fw) addOp(cfg fwstate.Config, r model.Rule, path string) (ufwOp, fwstate.Config, error) {
	op, err := addRuleOp(r)
	if err != nil {
		return ufwOp{}, fwstate.Config{}, err
	}
	next, err := f.d.edit(cfg, op.Args)
	if err != nil {
		return ufwOp{}, fwstate.Config{}, &errcode.Error{Code: errcode.InvalidInput, Detail: "UFW cannot add the rule: " + err.Error(),
			Fields: []errcode.FieldError{{Path: path, Message: err.Error()}}}
	}
	if len(findRules(next, r.ID)) == 0 {
		return ufwOp{}, fwstate.Config{}, &errcode.Error{Code: errcode.InvalidInput, Detail: "UFW already holds this rule", Err: errRuleHeld,
			Fields: []errcode.FieldError{{Path: path, Message: "UFW already holds this rule under another comment"}}}
	}
	if replaces(cfg, next, r.ID) {
		msg := "UFW keeps one rule for the same traffic, and there is one already; delete it first"
		if old := replaced(cfg, next); old != "" {
			msg += ": " + old
		}
		return ufwOp{}, fwstate.Config{}, &errcode.Error{Code: errcode.InvalidInput, Detail: msg, Err: errRuleHeld,
			Fields: []errcode.FieldError{{Path: path, Message: msg}}}
	}
	return op, next, nil
}

// replaces reports whether the rule tagged id took the place of others on the
// way from cfg to next: neither family has grown by the rule's own tuples then.
// The rules' texts do not tell it, because UFW writes every line of its files
// anew, which gives a manual rule in an older form another id.
func replaces(cfg, next fwstate.Config, id string) bool {
	return len(next.Rules4)-len(cfg.Rules4) != taggedTuples(next.Rules4, id) ||
		len(next.Rules6)-len(cfg.Rules6) != taggedTuples(next.Rules6, id)
}

// replaced is the text of the first rule of cfg that next lacks, by what it
// does and not by its id, "" when each has its like there.
func replaced(cfg, next fwstate.Config) string {
	plain := func(r model.Rule) string {
		r.ID = ""
		return ruleText(r)
	}
	left := map[string]int{}
	for _, r := range model.Merge(next.Rules4, next.Rules6) {
		left[plain(r)]++
	}
	for _, r := range model.Merge(cfg.Rules4, cfg.Rules6) {
		if left[plain(r)]--; left[plain(r)] < 0 {
			return ruleText(r)
		}
	}
	return ""
}

// ruleAdd is firewall.rule.add.
func (f fw) ruleAdd() core.ActionDef {
	return defineMutation(core.ActionSpec{Name: "firewall.rule.add", Summary: "Add a firewall rule."}, mutation[RuleAddInput]{
		f:       f,
		guarded: func(in RuleAddInput) core.Guarded { return in.Guarded },
		manual:  func(in RuleAddInput) bool { return in.Manual },
		build: func(_ context.Context, env core.Env, in RuleAddInput) buildFunc {
			return func(cfg fwstate.Config, _ fwstate.Loaded) (change, error) {
				r, err := newRule(in.Rule, changeRuleID(env), "/rule")
				if err != nil {
					return change{}, err
				}
				op, next, err := f.addOp(cfg, r, "/rule")
				if err != nil {
					return change{}, err
				}
				return change{ops: []ufwOp{op}, held: orderNotes(next, []string{r.ID}), added: []string{r.ID}}, nil
			}
		},
		check: func(_ context.Context, env core.Env, _ RuleAddInput, cfg fwstate.Config) error {
			if n := len(findRules(cfg, env.ChangeID)); n != 1 {
				return mismatch("%d rules carry the tag %s after the change, not 1", n, env.ChangeID)
			}
			return nil
		},
		finish: func(_ context.Context, env core.Env, _ RuleAddInput, _ fwstate.Config, out *ChangeOutput) error {
			out.Rules = []string{env.ChangeID}
			return nil
		},
	})
}

// deleteOp is the effect that deletes the rule with id from cfg. A manual
// rule outside the model is kept by every operation (spec 2.2).
func deleteOp(cfg fwstate.Config, id, path string) (ufwOp, error) {
	refuse := func(msg string) error {
		return &errcode.Error{Code: errcode.InvalidInput, Detail: msg, Fields: []errcode.FieldError{{Path: path, Message: msg}}}
	}
	groups := findRules(cfg, id)
	switch {
	case len(groups) == 0:
		return ufwOp{}, refuse(fmt.Sprintf("no rule has the id %s", id))
	case len(groups) > 1:
		return ufwOp{}, refuse(fmt.Sprintf("%d rules carry the id %s", len(groups), id))
	case groups[0].Rule.Raw != "":
		return ufwOp{}, refuse(fmt.Sprintf("rule %s is outside the rules Darkpanel can write, so Darkpanel keeps it", id))
	}
	return deleteRuleOp(groups[0].Rule), nil
}

// keptByContainerRule refuses to delete the rule with id when it realizes a stored
// container rule: the reconcile task would draw it again and the port stay open.
func keptByContainerRule(ctx context.Context, env core.Env, cfg fwstate.Config, id, path string) error {
	for _, g := range findRules(cfg, id) {
		row, ok := dockerfw.RuleOf(g.Rule.Comment)
		if !ok || g.Rule.Origin != model.OriginDarkpanel {
			continue
		}
		r, stored, err := containerRule(ctx, env.DB, row)
		if err != nil {
			return err
		}
		if stored {
			return ctrInvalid(path, fmt.Sprintf("rule %s belongs to the container rule for %s:%d/%s and would come back; "+
				"remove the container rule %s with firewall.container.remove instead", id, r.Binding.Selector, r.Binding.HostPort, r.Binding.Proto, r.ID))
		}
	}
	return nil
}

// ruleDelete is firewall.rule.delete.
func (f fw) ruleDelete() core.ActionDef {
	return defineMutation(core.ActionSpec{Name: "firewall.rule.delete", Summary: "Delete a firewall rule."}, mutation[RuleDeleteInput]{
		f:       f,
		guarded: func(in RuleDeleteInput) core.Guarded { return in.Guarded },
		manual:  func(in RuleDeleteInput) bool { return in.Manual },
		build: func(ctx context.Context, env core.Env, in RuleDeleteInput) buildFunc {
			return func(cfg fwstate.Config, _ fwstate.Loaded) (change, error) {
				if err := keptByContainerRule(ctx, env, cfg, in.ID, "/id"); err != nil {
					return change{}, err
				}
				op, err := deleteOp(cfg, in.ID, "/id")
				if err != nil {
					return change{}, err
				}
				return change{ops: []ufwOp{op}}, nil
			}
		},
		check: func(_ context.Context, _ core.Env, in RuleDeleteInput, cfg fwstate.Config) error {
			if len(findRules(cfg, in.ID)) > 0 {
				return mismatch("rule %s is still there after the change", in.ID)
			}
			return nil
		},
	})
}
