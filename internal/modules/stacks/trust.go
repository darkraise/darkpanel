package stacks

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

const (
	trustTimeout      = 30 * time.Second
	trustEffectPrefix = ID + ".trust:"
)

// TrustInput names the stack stacks.stack.trust or .untrust changes.
type TrustInput struct {
	Name string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,39}$" jsonschema_description:"The stack."`
}

// TrustOutput is whether the stack is trusted now.
type TrustOutput struct {
	Name    string `json:"name"`
	Trusted bool   `json:"trusted"`
}

func (m module) trustActions() []core.ActionDef {
	spec := func(verb, summary string, stepUp, undoStepUp bool) core.ActionSpec {
		return core.ActionSpec{
			Name: ID + ".stack." + verb, Version: 1, Class: core.ClassCompensable, Side: core.SideAgent, Summary: summary,
			StepUp: stepUp, UndoStepUp: undoStepUp,
			LockKeysFor: stackLockKeys, LockKeyPrefixes: []string{composeKeyPrefix, stackKeyPrefix},
			MinScope: core.ScopeAdmin, ApplyTimeout: trustTimeout,
		}
	}
	return []core.ActionDef{
		core.DefineMutating[TrustInput, TrustOutput](spec("trust", "Trust a stack with root: its deploys and updates no longer check "+
			"the untrusted stack policy, so its containers can hold root on the host.", true, false), trustSet{m: m, trusted: true}),
		core.DefineMutating[TrustInput, TrustOutput](spec("untrust", "Stop trusting a stack: its next deploy or update checks the "+
			"untrusted stack policy again.", false, true), trustSet{m: m, trusted: false}),
	}
}

// trustSet sets a stack's trust flag, which checkBeforeUp reads. Its effect
// is the flag alone; an edit that clears it takes the stack's locks, so the
// engine refuses an undo of the trust change after it.
type trustSet struct {
	m       module
	trusted bool
}

type trustDoc struct {
	Trusted bool `json:"trusted"`
}

func (d trustDoc) doc() core.StateDoc {
	b, _ := json.Marshal(d)
	return core.StateDoc{State: b}
}

func (h trustSet) target(ctx context.Context, env core.Env, in TrustInput) (row, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return row{}, err
	}
	switch {
	case r.Trusted == h.trusted && h.trusted:
		return row{}, refuse(errcode.InvalidInput, "stack %s is already trusted with root", r.Name)
	case r.Trusted == h.trusted:
		return row{}, refuse(errcode.InvalidInput, "stack %s is not trusted", r.Name)
	}
	return r, nil
}

func (h trustSet) Plan(ctx context.Context, env core.Env, in TrustInput) (core.PlanOutcome, error) {
	r, err := h.target(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	var diff []core.DiffLine
	if h.trusted {
		diff = []core.DiffLine{
			{Op: "+", Text: "stack " + r.Name + " is trusted with root: the untrusted stack policy is not checked for it"},
			{Op: " ", Text: "its deploys, updates, rollbacks and undos run its Compose files as they are, so its containers can hold root on this host"},
			{Op: " ", Text: "a new repository, branch, subdirectory or Compose file list clears the trust; an undo checks the policy again"},
		}
	} else {
		diff = []core.DiffLine{
			{Op: "-", Text: "stack " + r.Name + " is no longer trusted with root: its next deploy or update checks the untrusted stack policy"},
			{Op: " ", Text: "the containers that run now keep their configuration until then"},
			{Op: " ", Text: "an undo trusts the stack again and needs a fresh sign-in"},
		}
	}
	fields, _ := json.Marshal(r.fields)
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%t\x00%t\x00%s", r.Name, h.trusted, r.Trusted, fields))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:])}, nil
}

func (h trustSet) Apply(ctx context.Context, env core.Env, in TrustInput) (TrustOutput, error) {
	r, err := h.target(ctx, env, in)
	if err != nil {
		return TrustOutput{}, err
	}
	resource := trustEffectPrefix + r.Name
	after := trustDoc{Trusted: h.trusted}.doc()
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true, Before: trustDoc{Trusted: r.Trusted}.doc(), After: &after,
	}, nil)
	if err != nil {
		return TrustOutput{}, err
	}
	if err := setTrust(ctx, env, r.Name, h.trusted); err != nil {
		if core.IsDefinite(err) {
			err = errors.Join(err, env.Effects.Skipped(ctx, seq))
		}
		return TrustOutput{}, err
	}
	return TrustOutput{Name: r.Name, Trusted: h.trusted}, env.Effects.Made(ctx, seq, resource, after)
}

func setTrust(ctx context.Context, env core.Env, name string, trusted bool) error {
	var n int64
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE stacks_stacks SET trusted = ? WHERE name = ?", trusted, name)
		if err == nil {
			n, err = res.RowsAffected()
		}
		return err
	}); err != nil {
		return fmt.Errorf("stacks: write the trust of %s: %w", name, err)
	}
	if n == 0 {
		return refuse(errcode.NotFound, "stack %s does not exist", name)
	}
	return nil
}

func (h trustSet) Verify(ctx context.Context, env core.Env, in TrustInput, _ TrustOutput) error {
	r, err := loadRow(ctx, env.DB.Read(), in.Name)
	switch {
	case err != nil:
		return err
	case r == nil:
		return fmt.Errorf("stacks: stack %s is not recorded", in.Name)
	case r.Trusted != h.trusted:
		return fmt.Errorf("stacks: stack %s has trusted %t, want %t", in.Name, r.Trusted, h.trusted)
	}
	return nil
}

func (h trustSet) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	r, err := loadRow(ctx, env.DB.Read(), strings.TrimPrefix(e.Resource, trustEffectPrefix))
	if err != nil {
		return core.Observation{}, err
	}
	now := core.StateDoc{State: json.RawMessage("null")}
	if r != nil {
		now = trustDoc{Trusted: r.Trusted}.doc()
	}
	return core.Observation{Current: now, Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// Inverse puts the flag back as the change found it.
func (h trustSet) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	name := strings.TrimPrefix(e.Resource, trustEffectPrefix)
	if checkName(name) != nil {
		return core.InverseResult{}, core.Definite(fmt.Errorf("stacks: %q is not a stack's trust", e.Resource))
	}
	to := e.Before
	if e.UndoTo != nil {
		to = *e.UndoTo
	}
	var was trustDoc
	if err := json.Unmarshal(to.State, &was); err != nil {
		return core.InverseResult{}, core.Definite(errors.New("stacks: the recorded trust of " + name + " cannot be read"))
	}
	return core.InverseResult{}, setTrust(ctx, env, name, was.Trusted)
}
