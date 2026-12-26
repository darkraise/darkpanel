package firewall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/firewall/predict"
)

// inverse undoes one made effect (spec 2.5) from the journal alone, never from
// the change's input: a rule added is deleted by the tuples in its Post; a rule
// deleted is inserted again at its place among the snapshot's rules, the IPv4
// and IPv6 halves of a both-family rule separately, because ufw puts the other
// half of one insert at the end; many rules for containers go and come back in
// the files at once; a default, the logging level or the enabled state is set
// back to its Before (after an enable or disable, with the snapshot's values of
// the sysctl keys not edited by hand since written back, since UFW's start
// applies its sysctl file); a file gets the snapshot's entry whose hash is its
// Before; a sysctl key gets its Before; the Docker flag and settings get their
// Before, a container rule created is deleted as its Post records it and one
// deleted is inserted again from its Before, and Darkpanel's Docker chains are
// cleaned up again or reloaded (undoDocker). The resource is then observed, and
// anything but its Before's State is an error.
func inverse(ctx context.Context, env core.Env, d deps, snap snapshot, e core.Effect) error {
	noun, ident, err := splitResource(e.Resource)
	if err != nil {
		return err
	}
	if e.Resource == deResourcePin {
		// It may stay out for a reason that settlePin logs, so what it leaves
		// is not compared.
		var before pinState
		if err = beforeValue(e, &before); err == nil {
			err = fw{d: d}.settlePin(ctx, env, before.Darkpanel)
		}
		if err != nil {
			return fmt.Errorf("firewall: undo effect %d (%s): %w", e.Seq, e.Resource, err)
		}
		return nil
	}
	if noun == nounGate {
		// The gate's three parts are undone together, also one that has no effect:
		// a host that started in the middle of the change has loaded the table from
		// the file. What the snapshot holds counts, and not the state that the effect
		// found: a table that was not the one of its file has no text.
		cur, err := d.readLoaded(ctx, env)
		if err == nil {
			err = fw{d: d}.undoGate(ctx, env, snap, cur, false)
		}
		if err != nil {
			return fmt.Errorf("firewall: undo effect %d (%s): %w", e.Seq, e.Resource, err)
		}
		return nil
	}
	switch noun {
	case nounRule:
		if e.Kind == core.EffectCreate {
			err = deleteAdded(ctx, env, e)
		} else {
			err = reinsert(ctx, env, d, snap, e)
		}
	case nounDefault:
		var policy string
		if err = beforeValue(e, &policy); err == nil {
			var op ufwOp
			if op, err = defaultOp(ident, policy); err == nil {
				err = ufw(ctx, env, op.Args)
			}
		}
	case nounLogging:
		var level string
		if err = beforeValue(e, &level); err == nil {
			var op ufwOp
			if op, err = loggingOp(level); err == nil {
				err = ufw(ctx, env, op.Args)
			}
		}
	case nounState:
		var enabled bool
		if err = beforeValue(e, &enabled); err == nil {
			var target map[string]string
			if target, err = sysctlTarget(ctx, env, d, snap, e); err == nil {
				if !enabled {
					err = fw{d: d}.settleKeptBlock(ctx, env, snap)
				}
				if err == nil {
					err = ufw(ctx, env, enableOp(enabled).Args)
				}
				if err == nil {
					err = writeBackLive(ctx, env, d, target)
				}
			}
		}
	case nounRealized:
		err = fw{d: d}.undoRealized(ctx, env, snap, e)
	case nounFile:
		err = restoreFile(ctx, env, snap, ident, e.Before)
	case nounSysctl:
		var value string
		if err = beforeValue(e, &value); err == nil {
			err = env.Files.WriteSysctl(ctx, ID, ident, value)
		}
	case nounSetting, nounContainer, nounChains:
		err = undoDocker(ctx, env, d, snap, noun, ident, e)
	default:
		err = fmt.Errorf("firewall: effect resource %q has no firewall noun", e.Resource)
	}
	if err != nil {
		return fmt.Errorf("firewall: undo effect %d (%s): %w", e.Seq, e.Resource, err)
	}
	obs, err := observe(ctx, env, d, e)
	if err != nil {
		return fmt.Errorf("firewall: undo effect %d (%s): %w", e.Seq, e.Resource, err)
	}
	if !jsonEqual(obs.Current.State, e.Before.State) {
		return fmt.Errorf("firewall: undo effect %d (%s) left %s, want %s", e.Seq, e.Resource, obs.Current.State, e.Before.State)
	}
	return nil
}

// beforeValue decodes a value effect's Before into v. JSON null would
// decode to the zero value and undo to it, so a damaged journal is refused
// before anything is written.
func beforeValue(e core.Effect, v any) error {
	if raw := bytes.TrimSpace(e.Before.State); len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return fmt.Errorf("effect %d has no before state", e.Seq)
	}
	return json.Unmarshal(e.Before.State, v)
}

// undoDocker undoes a made Docker effect through the writes of the forward
// ops, each in one transaction as there. Chains that were absent, when
// snap's after files hold no block, are cleaned up again under the change's
// id, whether or not snap has an image: the cleanup keeps a foreign
// DOCKER-USER rule, which an image load would flush. Chains that were
// loaded come back from snap's before-image when it has one, with no UFW
// restart; without one they come back with a ufw reload, or from the snapshot
// itself where UFW was off or its files had lost the block. A load of the block's
// chains is undone the same way.
// An identity outside these resources is refused before anything is written.
func undoDocker(ctx context.Context, env core.Env, d deps, snap snapshot, noun, ident string, e core.Effect) error {
	switch {
	case e.Resource == deResourceFlag:
		var on bool
		if err := beforeValue(e, &on); err != nil {
			return err
		}
		return flagOp(on).apply(ctx, env)
	case e.Resource == deResourceSources:
		var s dockerfw.Settings
		if err := beforeValue(e, &s); err != nil {
			return err
		}
		return sourcesOp(s).apply(ctx, env)
	case e.Resource == deResourceRouted:
		var was string
		if err := beforeValue(e, &was); err != nil {
			return err
		}
		return routedOp(was).apply(ctx, env)
	case noun == nounContainer:
		doc, op := e.Before, rowCreateOp
		if e.Kind == core.EffectCreate {
			if e.Post == nil {
				return fmt.Errorf("effect %d has no post state", e.Seq)
			}
			doc, op = *e.Post, rowDeleteOp
		}
		if raw := bytes.TrimSpace(doc.State); len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
			return fmt.Errorf("effect %d records no container rule", e.Seq)
		}
		var r dockerfw.ContainerRule
		if err := json.Unmarshal(doc.State, &r); err != nil {
			return fmt.Errorf("container rule %s: %w", doc.State, err)
		}
		if r.ID != ident {
			return fmt.Errorf("effect %d records container rule %s, not %s", e.Seq, r.ID, ident)
		}
		return op(r).apply(ctx, env)
	case e.Resource == deResourceChains:
		var state string
		if err := beforeValue(e, &state); err != nil {
			return err
		}
		switch state {
		case "absent":
			return cleanChainsAgain(ctx, env, d)
		case "loaded":
			if snap.State.Image != nil {
				return loadImageChains(ctx, env, d, snap.State.Image)
			}
			cfg, err := d.readConfig(d.root)
			if err != nil {
				return err
			}
			// No reload brings back what only the kernel held.
			if snap.loadsBlock() && (!cfg.Enabled || len(snap.State.LeftBlock) > 0) {
				if err := (fw{d: d}).settleKeptBlock(ctx, env, snap); err != nil {
					return err
				}
			}
			if !cfg.Enabled {
				return nil
			}
			return ufw(ctx, env, reloadArgs)
		}
		return fmt.Errorf("chains state %q is neither loaded nor absent", state)
	case e.Resource == blockChainsResource:
		var before map[fwstate.Family]map[string][]string
		if err := beforeValue(e, &before); err != nil {
			return err
		}
		// The cleanup rewrites the after files unjournaled, so when the
		// snapshot's files hold the block nothing would write it back, and
		// the chains come out through the image load instead.
		if holdsNoChain(before) && !snapshotHoldsBlock(snap) {
			return cleanChainsAgain(ctx, env, d)
		}
		if snap.State.Image != nil {
			return loadImageChains(ctx, env, d, snap.State.Image)
		}
		return reloadIfActive(ctx, env, d)
	}
	return fmt.Errorf("effect resource %q is not a Docker resource", e.Resource)
}

// holdsNoChain reports whether a block chains state names no chain in any
// family.
func holdsNoChain(state map[fwstate.Family]map[string][]string) bool {
	for _, chains := range state {
		if len(chains) > 0 {
			return false
		}
	}
	return true
}

// snapshotHoldsBlock reports whether one of snap's after files holds the
// Docker block.
func snapshotHoldsBlock(snap snapshot) bool {
	return slices.ContainsFunc(snap.Entries, func(e core.RestoreEntry) bool {
		if !e.Present || !slices.Contains(cleanupFiles, e.Path) {
			return false
		}
		_, ok := kfwBlockRules(e.Data)
		return ok
	})
}

// cleanChainsAgain runs the owned-chain cleanup for the change being undone.
func cleanChainsAgain(ctx context.Context, env core.Env, d deps) error {
	if d.cleanChains == nil {
		return errors.New("no owned-chain cleanup: cleanChains is not set")
	}
	// A revert settles only the effects it read before it began, so an effect journaled here would stay made.
	clean := env
	clean.Effects = nil
	return d.cleanChains(ctx, clean, env.ChangeID)
}

// loadImageChains loads img's DOCKER-USER and Darkpanel chains with
// *-restore -n into the families the forward load covers: IPv4 when loaded,
// IPv6 when loaded and configured on. A family whose image holds none of
// those chains has every loaded Darkpanel chain removed.
func loadImageChains(ctx context.Context, env core.Env, d deps, img *beforeImage) error {
	if err := img.check(); err != nil {
		return err
	}
	cfg, err := d.readConfig(d.root)
	if err != nil {
		return err
	}
	// With UFW off nothing keeps foreign rules around the load, and the input
	// always flushes DOCKER-USER.
	if !cfg.Enabled {
		return nil
	}
	st, err := d.readLoaded(ctx, env)
	if err != nil {
		return err
	}
	for _, fam := range preserveFamilies {
		rs := familyRules(st, fam)
		if rs == nil || (fam == fwstate.V6 && !cfg.IPv6) {
			continue
		}
		block, ok := imageBlock(img, fam)
		if !ok {
			block = []byte("*filter\nCOMMIT\n")
		}
		cmd := core.Cmd{Path: restoreProgram(fam, st.Variant), Args: []string{"-n"}, Stdin: dockerfw.ChainsInput(block, rs)}
		res, err := env.Exec.Run(ctx, cmd)
		if err != nil || res.ExitCode != 0 {
			return fmt.Errorf("firewall: load the %s Docker chains from the before-image: %w", fam, runFailure(cmd, res, err))
		}
	}
	return nil
}

// ufw runs one ufw vector and fails on a non-zero exit.
func ufw(ctx context.Context, env core.Env, args []string) error {
	res, err := env.Exec.Run(ctx, core.Cmd{Path: ufwPath, Args: args})
	if err != nil || res.ExitCode != 0 {
		return ufwFailure(args, res, err)
	}
	return nil
}

// stateTuples parses a ruleState's tuple lines.
func stateTuples(raw json.RawMessage) (rs ruleState, v4, v6 []model.Tuple, err error) {
	if err := json.Unmarshal(raw, &rs); err != nil {
		return rs, nil, nil, fmt.Errorf("rule state %s: %w", raw, err)
	}
	if rs.Matches > 0 || (rs.V4 == "" && rs.V6 == "") {
		return rs, nil, nil, fmt.Errorf("rule state %s names no single rule", raw)
	}
	for _, f := range []struct {
		line string
		v6   bool
		dst  *[]model.Tuple
	}{{rs.V4, false, &v4}, {rs.V6, true, &v6}} {
		if f.line == "" {
			continue
		}
		t, err := model.ParseTuple(f.line, f.v6)
		if err != nil {
			return rs, nil, nil, err
		}
		*f.dst = []model.Tuple{t}
	}
	return rs, v4, v6, nil
}

// ruleOf converts one tuple, or one rule's two halves, into the rule the
// argument vectors render.
func ruleOf(v4, v6 []model.Tuple) (model.Rule, error) {
	rules := model.Merge(v4, v6)
	if len(rules) != 1 {
		return model.Rule{}, fmt.Errorf("the tuples are %d rules, not one", len(rules))
	}
	if rules[0].Raw != "" {
		return model.Rule{}, fmt.Errorf("rule %s is outside the model and cannot be written", rules[0].ID)
	}
	return rules[0], nil
}

// deleteAdded deletes the rule a "rule added" effect made, as its Post
// records it.
func deleteAdded(ctx context.Context, env core.Env, e core.Effect) error {
	if e.Post == nil {
		return fmt.Errorf("effect %d has no post state", e.Seq)
	}
	_, v4, v6, err := stateTuples(e.Post.State)
	if err != nil {
		return err
	}
	r, err := ruleOf(v4, v6)
	if err != nil {
		return err
	}
	return ufw(ctx, env, model.DeleteArgs(r))
}

// reinsert adds the rule a "rule deleted" effect removed back at its place
// among the snapshot's rules: the IPv4 half among user.rules' tuples, then
// the IPv6 half among user6.rules' tuples, which ufw numbers after every
// IPv4 rule. The place is right after the nearest rule before it in the
// snapshot's file that is still there, so rules added or deleted by hand
// since keep the snapshot's order; the position its Before records is used
// only when the snapshot does not hold the rule. A place past the end
// appends, since ufw refuses to insert there. It also refuses one beyond its own
// count, which has an application's rule of several protocols once, though the
// file has a line for each: such a rule goes into the file without ufw.
func reinsert(ctx context.Context, env core.Env, d deps, snap snapshot, e core.Effect) error {
	_, v4, v6, err := stateTuples(e.Before.State)
	if err != nil {
		return err
	}
	var ver ufwVersion
	if err := json.Unmarshal(e.Before.Version, &ver); err != nil {
		return fmt.Errorf("rule positions %s: %w", e.Before.Version, err)
	}
	for _, half := range []struct {
		tuples []model.Tuple
		pos    int
		v6     bool
	}{{v4, ver.Pos4, false}, {v6, ver.Pos6, true}} {
		if half.tuples == nil {
			continue
		}
		var r model.Rule
		if half.v6 {
			r, err = ruleOf(nil, half.tuples)
		} else {
			r, err = ruleOf(half.tuples, nil)
		}
		if err != nil {
			return err
		}
		cfg, err := d.readConfig(d.root)
		if err != nil {
			return err
		}
		cur, offset, file := cfg.Rules4, 0, "/etc/ufw/user.rules"
		if half.v6 {
			cur, offset, file = cfg.Rules6, predict.RuleCount(cfg.Rules4), "/etc/ufw/user6.rules"
		}
		place := half.pos
		if p, ok := placeAmong(snapshotTuples(snap, file, half.v6), half.tuples[0].Raw, cur); ok {
			place = p
		}
		switch count := predict.RuleCount(cur); {
		case place >= 1 && place <= count:
			err = ufw(ctx, env, model.InsertArgs(offset+place, r))
		case place > count && place <= len(cur):
			err = fw{d: d}.editRules(ctx, env, func(next *fwstate.Config) error {
				rules := &next.Rules4
				if half.v6 {
					rules = &next.Rules6
				}
				*rules = slices.Insert(slices.Clone(*rules), min(place, len(*rules)+1)-1, half.tuples...)
				return nil
			})
		default:
			err = ufw(ctx, env, model.AddArgs(r))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// snapshotTuples are the tuple lines of the snapshot's copy of file.
func snapshotTuples(snap snapshot, file string, v6 bool) []string {
	var lines []string
	for _, e := range snap.Entries {
		if e.Path != file || !e.Present {
			continue
		}
		for _, line := range strings.Split(string(e.Data), "\n") {
			if !strings.HasPrefix(line, model.TuplePrefix) {
				continue
			}
			if t, err := model.ParseTuple(line, v6); err == nil {
				lines = append(lines, t.Raw)
			}
		}
	}
	return lines
}

// placeAmong returns the 1-based place among cur at which the tuple line raw goes
// to keep its order in lines: after the nearest tuple before it there that cur
// still holds, or first when cur holds none of them. ok is false when lines does
// not hold raw.
func placeAmong(lines []string, raw string, cur []model.Tuple) (place int, ok bool) {
	i := slices.Index(lines, raw)
	if i < 0 {
		return 0, false
	}
	for j := i - 1; j >= 0; j-- {
		if m := slices.IndexFunc(cur, func(t model.Tuple) bool { return t.Raw == lines[j] }); m >= 0 {
			return m + 2, true
		}
	}
	return 1, true
}

// restoreFile writes back the snapshot's entry of path, which must be the
// file as before (its hash is before's State).
func restoreFile(ctx context.Context, env core.Env, snap snapshot, path string, before core.StateDoc) error {
	for _, entry := range snap.Entries {
		if entry.Path == path && jsonEqual(mustJSON(fileHash(entry)), before.State) {
			return env.Files.Restore(ctx, ID, entry)
		}
	}
	return fmt.Errorf("snapshot %s holds no entry of %s with hash %s", snap.ID, path, before.State)
}

// sysctlTarget returns the sysctl values undoing the enable or disable e
// should leave, read before its ufw vector runs: the snapshot's value of
// every key the change left at the snapshot's value or at the value its
// transition predicts, and the live value of any other key, which was
// edited by hand since and stays (spec 2.5). Keys absent now are left out.
func sysctlTarget(ctx context.Context, env core.Env, d deps, snap snapshot, e core.Effect) (map[string]string, error) {
	if e.Post == nil {
		return nil, fmt.Errorf("effect %d has no post state", e.Seq)
	}
	var enabled bool
	if err := json.Unmarshal(e.Post.State, &enabled); err != nil {
		return nil, err
	}
	tr := fwstate.TransDisable
	if enabled {
		tr = fwstate.TransEnable
	}
	pre, err := d.readLoaded(ctx, env)
	if err != nil {
		return nil, err
	}
	cfg, err := d.readConfig(d.root)
	if err != nil {
		return nil, err
	}
	fwd, err := d.sysctl(cfg, snap.State.Sysctl, tr)
	if err != nil {
		return nil, err
	}
	target := make(map[string]string, len(snap.State.Sysctl))
	for k, v := range snap.State.Sysctl {
		cur, ok := pre.Sysctl[k]
		switch {
		case !ok:
		case cur == v || cur == fwd[k]:
			target[k] = v
		default:
			target[k] = cur
		}
	}
	return target, nil
}

// writeBackLive writes target's sysctl values back over the live ones; the
// keys the kernel no longer has are skipped and logged.
func writeBackLive(ctx context.Context, env core.Env, d deps, target map[string]string) error {
	st, err := d.readLoaded(ctx, env)
	if err != nil {
		return err
	}
	vanished, err := writeBackSysctl(ctx, env, target, st.Sysctl)
	logVanished(env, vanished)
	return err
}
