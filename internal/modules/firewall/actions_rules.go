package firewall

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/firewall/predict"
)

// RulesApplyInput is the input of firewall.rules.apply (v1): Darkpanel
// rules to add, with ids the caller chooses (ULIDs) and the batch's label
// as their comment, and rule ids to delete. A rule already present with
// the same definition, and an id already absent, are skipped, so run again
// with the same input it plans an empty diff (Converges).
type RulesApplyInput struct {
	core.Guarded
	Label      string       `json:"label,omitempty" jsonschema:"pattern=^[A-Za-z0-9 :._/-]{0\\,64}$" jsonschema_description:"The comment of every added rule, after the Darkpanel tag."`
	Add        []model.Rule `json:"add,omitempty" jsonschema:"maxItems=256" jsonschema_description:"Rules to add, each with its id and without a comment."`
	Delete     []string     `json:"delete,omitempty" jsonschema:"maxItems=256" jsonschema_description:"Ids of rules to delete."`
	Manual     bool         `json:"manual,omitempty" jsonschema_description:"Confirms deleting manual rules (spec 2.2)."`
	KeepManual bool         `json:"keepManual,omitempty" jsonschema_description:"Leaves out an added rule that a manual rule with another comment already holds in every family it covers."`
}

// maxBatch is the most rules one rules.apply adds, and the most it
// deletes: planning re-reads every rule after each one, so an unbounded
// batch could hold the agent for hours.
const maxBatch = 256

var (
	ruleIDRe = lazyregexp.New(`^([0-9A-HJKMNP-TV-Z]{26}|manual-[0-9a-f]{16})$`)
	ulidIDRe = lazyregexp.New(`^[0-9A-HJKMNP-TV-Z]{26}$`)
)

// labelProblem says why label cannot be a rule's comment, or "" when it can.
func labelProblem(label string) string {
	probe := model.Rule{Action: model.ActionAllow, Direction: model.DirIn, Proto: model.ProtoAny, From: model.Any, To: model.Any,
		Family: model.FamilyBoth, Comment: label}
	var e *errcode.Error
	if errors.As(probe.Validate(), &e) {
		for _, fe := range e.Fields {
			if fe.Path == "/comment" {
				return fe.Message
			}
		}
	}
	return ""
}

// batch validates a rules.apply input: the label, once; each rule to add
// carries a ULID of its own, no comment (the label is its comment) and is
// Darkpanel's; ids are unique and none is both added and deleted; every id
// to delete is a rule id.
func batch(in RulesApplyInput) ([]model.Rule, error) {
	var fields []errcode.FieldError
	bad := func(path, msg string) { fields = append(fields, errcode.FieldError{Path: path, Message: msg}) }
	if msg := labelProblem(in.Label); msg != "" {
		bad("/label", msg)
	}
	if len(in.Add) > maxBatch {
		bad("/add", fmt.Sprintf("at most %d rules are added at once", maxBatch))
	}
	if len(in.Delete) > maxBatch {
		bad("/delete", fmt.Sprintf("at most %d rules are deleted at once", maxBatch))
	}
	if len(fields) > 0 {
		return nil, &errcode.Error{Code: errcode.InvalidInput, Detail: "the batch is invalid", Fields: fields}
	}
	seen := map[string]bool{}
	var rules []model.Rule
	for i, r := range in.Add {
		path := fmt.Sprintf("/add/%d", i)
		switch {
		case !ulidIDRe.MatchString(r.ID):
			bad(path+"/id", "a rule to add carries its own ULID")
		case seen[r.ID]:
			bad(path+"/id", "the id is listed twice")
		}
		seen[r.ID] = true
		if r.Comment != "" {
			bad(path+"/comment", "the batch's label is every added rule's comment")
		}
		if len(fields) > 0 {
			continue
		}
		id := r.ID
		r.ID = ""
		nr, err := newRule(r, id, path)
		if err != nil {
			return nil, err
		}
		nr.Comment = in.Label
		if err := nr.Validate(); err != nil {
			return nil, fieldErrors(err, path)
		}
		rules = append(rules, nr)
	}
	for i, id := range in.Delete {
		path := fmt.Sprintf("/delete/%d", i)
		switch {
		case !ruleIDRe.MatchString(id):
			bad(path, "not a rule id")
		case seen[id]:
			bad(path, "the id is both added and deleted")
		}
	}
	if len(fields) > 0 {
		return nil, &errcode.Error{Code: errcode.InvalidInput, Detail: "the batch is invalid", Fields: fields}
	}
	return rules, nil
}

// rulesApply is firewall.rules.apply.
func (f fw) rulesApply() core.ActionDef {
	return defineMutation(core.ActionSpec{Name: "firewall.rules.apply", Summary: "Add and delete a batch of firewall rules.", Converges: true},
		mutation[RulesApplyInput]{
			f:       f,
			guarded: func(in RulesApplyInput) core.Guarded { return in.Guarded },
			manual:  func(in RulesApplyInput) bool { return in.Manual },
			build: func(ctx context.Context, env core.Env, in RulesApplyInput) buildFunc {
				return func(cfg fwstate.Config, _ fwstate.Loaded) (change, error) {
					for i, id := range in.Delete {
						if err := keptByContainerRule(ctx, env, cfg, id, fmt.Sprintf("/delete/%d", i)); err != nil {
							return change{}, err
						}
					}
					return f.batchChange(cfg, in)
				}
			},
			check: func(_ context.Context, _ core.Env, in RulesApplyInput, cfg fwstate.Config) error {
				var rules []model.Rule
				if in.KeepManual {
					var err error
					if rules, err = batch(in); err != nil {
						return err
					}
				}
				for i, r := range in.Add {
					n := len(findRules(cfg, r.ID))
					if n == 0 && in.KeepManual {
						if _, held := manualHolder(cfg, rules[i]); held {
							continue
						}
					}
					if n != 1 {
						return mismatch("%d rules carry the id %s after the change, not 1", n, r.ID)
					}
				}
				for _, id := range in.Delete {
					if len(findRules(cfg, id)) > 0 {
						return mismatch("rule %s is still there after the change", id)
					}
				}
				return nil
			},
			finish: func(_ context.Context, _ core.Env, in RulesApplyInput, cfg fwstate.Config, out *ChangeOutput) error {
				for _, r := range in.Add {
					if len(findRules(cfg, r.ID)) > 0 {
						out.Rules = append(out.Rules, r.ID)
					}
				}
				return nil
			},
		})
}

// sameRule reports whether held, a rule that cfg holds, is r. With IPV6=no UFW
// keeps only the IPv4 half of a rule for both families.
func sameRule(cfg fwstate.Config, held, r model.Rule) bool {
	if !cfg.IPv6 && r.Family == model.FamilyBoth && held.Family == model.FamilyV4 {
		r.Family = model.FamilyV4
	}
	return ruleText(held) == ruleText(r)
}

// batchChange adds, in order, each rule not present yet, then deletes each
// rule still present. A rule present under its id with another definition
// is refused. With keepManual, a rule that manual rules hold in every
// family it covers is left out and named in the plan instead. What the batch deletes
// goes last, so that no port closes in between.
func (f fw) batchChange(cfg fwstate.Config, in RulesApplyInput) (change, error) {
	rules, err := batch(in)
	if err != nil {
		return change{}, err
	}
	var c change
	for i, r := range rules {
		path := fmt.Sprintf("/add/%d", i)
		switch groups := findRules(cfg, r.ID); {
		case len(groups) == 1 && sameRule(cfg, groups[0].Rule, r):
			continue
		case len(groups) > 0:
			return change{}, &errcode.Error{Code: errcode.InvalidInput, Detail: fmt.Sprintf("rule %s exists with another definition", r.ID),
				Fields: []errcode.FieldError{{Path: path, Message: "a rule with this id exists with another definition"}}}
		}
		if in.KeepManual {
			if manual, held := manualHolder(cfg, r); held {
				c.held = append(c.held, core.DiffLine{Op: " ", Text: fmt.Sprintf("rule %s left out: manual rule %s already allows it", r.ID, manual)})
				continue
			}
		}
		op, next, err := f.addOp(cfg, r, path)
		if errors.Is(err, errRuleHeld) && len(in.Delete) > 0 {
			return change{}, ctrInvalid(path, errcode.From(err).Detail+". A batch adds its rules before it deletes any, so the deletion has to be a change of its own")
		}
		if err != nil {
			return change{}, err
		}
		c.ops, cfg, c.added = append(c.ops, op), next, append(c.added, r.ID)
	}
	for i, id := range in.Delete {
		if len(findRules(cfg, id)) == 0 {
			continue
		}
		op, err := deleteOp(cfg, id, fmt.Sprintf("/delete/%d", i))
		if err != nil {
			return change{}, err
		}
		next, err := f.d.edit(cfg, op.Args)
		if err != nil {
			return change{}, errcode.New(errcode.InvalidInput, fmt.Sprintf("Darkpanel cannot predict deleting rule %s: %v", id, err))
		}
		c.ops, cfg = append(c.ops, op), next
	}
	c.held = append(c.held, orderNotes(cfg, c.added)...)
	return c, nil
}

// manualHolder returns the id of the manual rule that holds r, with
// another comment only, in every family r covers; held is false when one
// of those families has no such rule.
func manualHolder(cfg fwstate.Config, r model.Rule) (id string, held bool) {
	return holder(cfg, r, func(h model.Rule) bool { return h.Origin == model.OriginManual })
}

// holder is manualHolder for the rules that count instead of the manual ones.
// With IPV6=no a rule for both families covers IPv4 alone.
func holder(cfg fwstate.Config, r model.Rule, counts func(model.Rule) bool) (id string, held bool) {
	fams := []model.Family{r.Family}
	if r.Family == model.FamilyBoth {
		fams = []model.Family{model.FamilyV4, model.FamilyV6}
		if !cfg.IPv6 {
			fams = fams[:1]
		}
	}
	groups := ruleGroups(cfg)
	for _, fam := range fams {
		rules := cfg.Rules4
		if fam == model.FamilyV6 {
			rules = cfg.Rules6
		}
		t, ok := predict.Holder(rules, r, fam, counts)
		if !ok {
			return "", false
		}
		i := slices.Index(rules, t)
		for _, g := range groups {
			if (fam == model.FamilyV6 && g.I6 == i) || (fam != model.FamilyV6 && g.I4 == i) {
				if id == "" {
					id = g.Rule.ID
				}
				break
			}
		}
	}
	return id, id != ""
}
