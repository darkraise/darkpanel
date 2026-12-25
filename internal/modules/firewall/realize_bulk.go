package firewall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
)

// resourceRealized stands for all of UFW's rules for containers together.
const (
	nounRealized     = "firewall.realized"
	resourceRealized = nounRealized + ":containers"
)

// maxSingleRules is up to how many rules for containers a change calls ufw for
// each. One call takes a fifth of a second, and a change has applyTimeout.
const maxSingleRules = 20

// userRuleFiles hold UFW's rules, IPv4 first.
var userRuleFiles = []string{"/etc/ufw/user.rules", "/etc/ufw/user6.rules"}

// realizedState is the State of resourceRealized: UFW's lines for these rules in
// each family, sorted, so that a rule that somebody adds beside them does not
// change it.
type realizedState struct {
	V4 []string `json:"v4"`
	V6 []string `json:"v6"`
}

// realizedDoc is the StateDoc of resourceRealized in cfg. Its Version has the
// hashes of both files, as that of a ufw command has.
func realizedDoc(cfg fwstate.Config) core.StateDoc {
	lines := func(ts []model.Tuple) []string {
		out := []string{}
		for _, t := range ts {
			_, label, _ := model.ParseTag(t.Comment)
			if _, ok := dockerfw.RuleOf(label); ok {
				out = append(out, t.Raw)
			}
		}
		slices.Sort(out)
		return out
	}
	hashes := map[string]string{}
	for _, p := range userRuleFiles {
		hashes[p] = fileHash(cfg.Files[p])
	}
	return core.StateDoc{State: mustJSON(realizedState{V4: lines(cfg.Rules4), V6: lines(cfg.Rules6)}), Version: mustJSON(ufwVersion{Files: hashes})}
}

// runOps makes the ufw commands of a change. More than maxSingleRules rules for
// containers go into UFW's files at once.
func (f fw) runOps(ctx context.Context, env core.Env, ops []ufwOp) error {
	isContainer := func(op ufwOp) bool { return op.container }
	if containers := slices.DeleteFunc(slices.Clone(ops), func(op ufwOp) bool { return !op.container }); len(containers) > maxSingleRules {
		if err := f.realizeAtOnce(ctx, env, containers); err != nil {
			return err
		}
		ops = slices.DeleteFunc(slices.Clone(ops), isContainer)
	}
	for _, op := range ops {
		if err := runUfw(ctx, env, f.d, op); err != nil {
			return err
		}
	}
	return nil
}

// realizeAtOnce does what the ufw commands ops would do, as one journaled effect. No
// ufw command runs meanwhile.
func (f fw) realizeAtOnce(ctx context.Context, env core.Env, ops []ufwOp) error {
	release, err := f.lockUFW(ctx)
	if err != nil {
		return err
	}
	defer release()
	cfg, err := f.d.readConfig(f.d.root)
	if err != nil {
		return fmt.Errorf("firewall: %s: %w", resourceRealized, err)
	}
	next, err := f.edit(cfg, vectors(ops)...)
	if err != nil {
		return err
	}
	after := realizedDoc(next)
	e := core.Effect{Kind: core.EffectModify, Resource: resourceRealized, Local: true, InverseLocal: true, Before: realizedDoc(cfg), After: &after}
	_, err = runJournaled(ctx, env, f.d, e, resourceRealized, func() (core.CmdResult, error) {
		return core.CmdResult{}, f.writeUserRules(ctx, env, cfg, next)
	})
	return err
}

// writeUserRules brings UFW's rule files, and the rules a running UFW has loaded
// from them, from those of old to those of next. When that fails, those of old are
// back.
func (f fw) writeUserRules(ctx context.Context, env core.Env, old, next fwstate.Config) error {
	err := f.loadUserRules(ctx, env, next)
	if err == nil {
		return nil
	}
	return errors.Join(err, f.loadUserRules(context.WithoutCancel(ctx), env, old))
}

// loadUserRules writes the rule files of cfg and loads them into a running UFW as
// ufw itself does after each edit.
func (f fw) loadUserRules(ctx context.Context, env core.Env, cfg fwstate.Config) error {
	for _, p := range userRuleFiles {
		if err := env.Files.Restore(ctx, ID, cfg.Files[p]); err != nil {
			return fmt.Errorf("firewall: write %s: %w", p, err)
		}
	}
	st, err := f.d.readLoaded(ctx, env)
	if err != nil {
		return fmt.Errorf("firewall: load the rules for containers: %w", err)
	}
	if !cfg.Enabled || !ufwRunning(st) {
		return nil
	}
	for i, family := range preserveFamilies {
		if familyRules(st, family) == nil || family == fwstate.V6 && !cfg.IPv6 {
			continue
		}
		cmd := core.Cmd{Path: restoreProgram(family, st.Variant), Args: []string{"-n"}, Stdin: cfg.Files[userRuleFiles[i]].Data}
		if res, err := env.Exec.Run(ctx, cmd); err != nil || res.ExitCode != 0 {
			return fmt.Errorf("firewall: load %s: %w", userRuleFiles[i], runFailure(cmd, res, err))
		}
	}
	return nil
}

// undoRealized takes the rules that e added out of UFW's files as they are by now
// and puts those that it deleted back, each at its place in the snapshot's files.
func (f fw) undoRealized(ctx context.Context, env core.Env, snap snapshot, e core.Effect) error {
	var before, after realizedState
	if err := beforeValue(e, &before); err != nil {
		return err
	}
	if e.Post == nil {
		return fmt.Errorf("effect %d has no post state", e.Seq)
	}
	if err := json.Unmarshal(e.Post.State, &after); err != nil {
		return err
	}
	return f.editRules(ctx, env, func(next *fwstate.Config) (err error) {
		if next.Rules4, err = undoTuples(next.Rules4, before.V4, after.V4, snapshotTuples(snap, userRuleFiles[0], false), false); err != nil {
			return err
		}
		next.Rules6, err = undoTuples(next.Rules6, before.V6, after.V6, snapshotTuples(snap, userRuleFiles[1], true), true)
		return err
	})
}

// editRules writes UFW's rules as edit leaves them, without ufw, and loads them. No ufw
// command runs meanwhile.
func (f fw) editRules(ctx context.Context, env core.Env, edit func(next *fwstate.Config) error) error {
	release, err := f.lockUFW(ctx)
	if err != nil {
		return err
	}
	defer release()
	cfg, err := f.d.readConfig(f.d.root)
	if err != nil {
		return err
	}
	next := cfg
	if err := edit(&next); err != nil {
		return err
	}
	files, err := f.d.files(next)
	if err != nil {
		return err
	}
	next.Files = maps.Clone(cfg.Files)
	for _, p := range userRuleFiles {
		entry := next.Files[p]
		entry.Data = files[p]
		next.Files[p] = entry
	}
	return f.writeUserRules(ctx, env, cfg, next)
}

// undoTuples is cur without the lines that only after has and with those that only
// before has, which are in snap, the lines of the snapshot in their order.
func undoTuples(cur []model.Tuple, before, after, snap []string, v6 bool) ([]model.Tuple, error) {
	out := slices.DeleteFunc(slices.Clone(cur), func(t model.Tuple) bool {
		return slices.Contains(after, t.Raw) && !slices.Contains(before, t.Raw)
	})
	for _, line := range snap {
		if !slices.Contains(before, line) || slices.ContainsFunc(out, func(t model.Tuple) bool { return t.Raw == line }) {
			continue
		}
		t, err := model.ParseTuple(line, v6)
		if err != nil {
			return nil, err
		}
		place, _ := placeAmong(snap, line, out)
		out = slices.Insert(out, place-1, t)
	}
	return out, nil
}
