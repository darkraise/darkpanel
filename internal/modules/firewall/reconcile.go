package firewall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// The background task that keeps the Docker integration in step with the
// containers and networks (spec 2.8).
const (
	reconcileID    = ID + ".reconcile"
	reconcileEvery = 5 * time.Minute
	// reconcileTries is how often one pass reads a host that changes under its change.
	reconcileTries = 3
)

// reconcileTask declares firewall.reconcile: a pass every five minutes and
// on each Docker event that can change what the stored rows realize.
func (f fw) reconcileTask() core.BackgroundTask {
	return core.BackgroundTask{
		ID:       reconcileID,
		Every:    reconcileEvery,
		LockKeys: []string{lockKey},
		Run:      f.reconcile,
		Watch:    f.reconcileWatch,
	}
}

// reconcile is one pass. It changes nothing itself: what it finds out of
// step it hands to tc.Apply as a recorded change. It never discards a
// foreign DOCKER-USER rule, never takes the gate away but at the end of a change to
// iptables, and leaves UFW's default for routed traffic and Docker's own settings to
// a person.
func (f fw) reconcile(ctx context.Context, tc core.TaskContext) error {
	env := tc.Env
	// The first pass after an agent start is what repeats a cleanup a crash
	// interrupted, so this runs whatever the integration flag says.
	unlock := f.lockWrite()
	err := f.finishCleanups(ctx, env)
	if pinErr := f.forgetPin(ctx, env); pinErr != nil {
		env.Log.Warn("reconcile: cannot tell whether Docker is still kept on iptables", "error", pinErr)
	}
	unlock()
	if err != nil {
		return fmt.Errorf("firewall: reconcile: finish the owned-chain cleanups: %w", err)
	}
	for try := 1; ; try++ {
		cfg, cur, st, skip, err := f.reconcileRead(ctx, env)
		if err != nil || skip {
			return err
		}
		err = f.reconcileWith(ctx, tc, cfg, cur, st)
		// A container that is made anew gets its address while the change is planned.
		if err == nil || try == reconcileTries || errcode.From(err).Code != errcode.PlanStateChanged {
			return err
		}
		env.Log.Debug("reconcile: the host changed meanwhile, reading it again", "error", err)
	}
}

// isNews reports whether notes, what a pass leaves out, are others than those of the
// pass before.
func (f fw) isNews(notes []core.DiffLine) bool {
	if f.logged == nil {
		return true
	}
	if slices.Equal(*f.logged, notes) {
		return false
	}
	*f.logged = notes
	return true
}

// logNotes logs what a pass left out, once until it changes.
func (f fw) logNotes(log *slog.Logger, notes []core.DiffLine) {
	if !f.isNews(notes) {
		return
	}
	for _, n := range notes {
		log.Warn("reconcile: " + n.Text)
	}
}

// reconcileRead reads, under the host-state lock for reading, what a pass
// decides from: the configuration, the loaded state and the Docker state. skip
// reports that the pass has nothing to do: the integration is off, or nothing
// but the gate could be settled and the host has none, which is told without
// asking Docker. The lock is released before the pass applies anything, because
// the change it applies takes the lock again through the engine.
func (f fw) reconcileRead(ctx context.Context, env core.Env) (cfg fwstate.Config, cur fwstate.Loaded, st dockerState, skip bool, err error) {
	defer f.lockRead()()
	fail := func(err error) (fwstate.Config, fwstate.Loaded, dockerState, bool, error) {
		return cfg, cur, st, false, fmt.Errorf("firewall: reconcile: %w", err)
	}
	dc, err := readDockerConfig(ctx, env.DB)
	if err != nil {
		return fail(err)
	}
	if !dc.Enabled {
		return cfg, cur, st, true, nil
	}
	if cfg, err = f.d.readConfig(f.d.root); err != nil {
		return fail(err)
	}
	gate, err := f.hostGate()
	if err != nil {
		return fail(err)
	}
	// With UFW off no block is loaded; firewall.state.enable writes it.
	if !cfg.Enabled && !gate.file.Present {
		return cfg, cur, st, true, nil
	}
	if cur, err = f.d.readLoaded(ctx, env); err != nil {
		return fail(err)
	}
	inUse, err := foreignInUse(cur, withLeftBlock(cfg, cur, dc.Settings))
	if err != nil {
		return fail(err)
	}
	if inUse != nil {
		if st, err = f.dockerStored(ctx, env, cur); err != nil {
			return fail(err)
		}
		if !st.onNFT() && !st.nftNext() && !st.gateLoaded && st.gateFile == nil {
			if f.isNews([]core.DiffLine{{Text: inUse.Error()}}) {
				env.Log.Warn("reconcile skipped: DOCKER-USER holds foreign rules", "error", inUse)
			}
			return cfg, cur, st, true, nil
		}
	}
	if st, err = f.dockerState(ctx, env, cur); err != nil {
		return fail(err)
	}
	return cfg, cur, st, false, nil
}

// foreignInUse is the refusal of dockerUserInUse, which is no failure of the pass.
func foreignInUse(cur fwstate.Loaded, cfg fwstate.Config) (refusal, err error) {
	err = dockerUserInUse(cur, cfg, true)
	var e *errcode.Error
	if errors.As(err, &e) && e.Code == errcode.FirewallDockerUserInUse {
		return err, nil
	}
	return nil, err
}

// reconcileWith decides, from the configuration cfg, the loaded state cur
// and the Docker state st, which action brings the host in step, the gate
// included, and applies it. Only differences that are Darkpanel's own are
// repaired: no automatic operation rewrites chains Darkpanel does not own, and a
// change applied over such a difference would fail its plan's guard. Where the pass
// has to leave UFW alone, it still settles the gate that the host needs.
func (f fw) reconcileWith(ctx context.Context, tc core.TaskContext, cfg fwstate.Config, cur fwstate.Loaded, st dockerState) error {
	log := tc.Env.Log
	c, err := f.withGate(change{}, cfg, cur, st)
	if err != nil {
		return fmt.Errorf("firewall: reconcile: %w", err)
	}
	why, args, diffs, err := f.leavesUFW(cfg, cur, st)
	if err != nil {
		return fmt.Errorf("firewall: reconcile: %w", err)
	}
	var action string
	var input any
	switch {
	case why != "" && c.gate != nil && c.gate.text != nil:
		action, input = "firewall.docker.repair", DockerRepairInput{GateOnly: true}
	case why != "":
		if cfg.Enabled {
			log.Warn("reconcile skipped: "+why, args...)
		}
		return nil
	default:
		gate, err := f.gateDiffs(cur)
		if err != nil {
			return fmt.Errorf("firewall: reconcile: %w", err)
		}
		if len(diffs)+len(gate) > 0 {
			action, input = "firewall.docker.repair", DockerRepairInput{}
			break
		}
		files, err := blockFiles(cfg, st, true)
		if err != nil {
			return fmt.Errorf("firewall: reconcile: %w", err)
		}
		rules, held, notes := besideOthers(cfg, realizedRules(st), nil)
		f.logNotes(log, notes)
		ops, err := containerRuleOps(cfg, rules, held, newULID(tc.Env))
		if err != nil {
			return fmt.Errorf("firewall: reconcile: %w", err)
		}
		inStep := len(ops) == 0 && c.gate == nil && !st.stray()
		for _, p := range cleanupFiles {
			inStep = inStep && bytes.Equal(files[p], cfg.Files[p].Data)
		}
		if inStep {
			log.Debug("reconcile: the host is in step")
			return nil
		}
		action, input = "firewall.containers.apply", ContainersApplyInput{Ops: []ContainerOp{}}
	}
	v, err := tc.Apply(ctx, action, input)
	if err != nil {
		return fmt.Errorf("firewall: reconcile: %s: %w", action, err)
	}
	if v.Error != nil {
		// No failure of the pass, which would be tried again within seconds and make a
		// change each time.
		log.Warn("reconcile: "+action+" failed", "action", action, "change", v.ID, "state", v.State, "error", v.Error.Message)
		return nil
	}
	log.Info("reconcile applied "+action, "action", action)
	return nil
}

// leavesUFW says why a pass changes nothing of UFW's, with what belongs into the
// log beside it; "" when it may. Then diffs are where the kernel differs from UFW's
// files, all of it Darkpanel's own.
func (f fw) leavesUFW(cfg fwstate.Config, cur fwstate.Loaded, st dockerState) (why string, args []any, diffs []fwstate.ChainDiff, err error) {
	if !cfg.Enabled {
		return "UFW is off", nil, nil, nil
	}
	inUse, err := foreignInUse(cur, withLeftBlock(cfg, cur, st.cfg.Settings))
	switch {
	case err != nil:
		return "", nil, nil, err
	case inUse != nil:
		return "DOCKER-USER holds foreign rules", []any{"error", inUse}, nil, nil
	case !st.available:
		return "the integration is on and Docker is unavailable", []any{"reason", st.reason}, nil, nil
	}
	if reasons := append(dockerUnsupported(st), hostUnsupported(cfg, cur)...); len(reasons) > 0 {
		return "unsupported Docker integration", []any{"reasons", reasons}, nil, nil
	}
	if diffs, err = f.syncDiffs(cfg, cur); err != nil {
		return "", nil, nil, err
	}
	var outside []string
	for _, d := range diffs {
		if !ownedChainDiffs([]fwstate.ChainDiff{d}) {
			outside = append(outside, string(d.Family)+" "+d.Table+" "+d.Chain)
		}
	}
	if len(outside) > 0 {
		return "the host is out of sync outside the Docker integration's chains; firewall.state.repair is the operator's call", []any{"chains", outside}, nil, nil
	}
	return "", nil, diffs, nil
}

// reconcileWatch wakes the task for each Docker event reconcileEvent
// accepts, until ctx ends (nil) or the stream fails. The stream's end is an
// error too, so the runtime restarts the watch and wakes a full pass. It waits for a
// Docker that somebody has stopped, and wakes the pass once it is back.
func (f fw) reconcileWatch(ctx context.Context, env core.Env, wake func()) error {
	waited, err := AwaitDocker(ctx, env)
	var stream dockerEvents
	if err == nil {
		stream, err = f.d.docker.Events(ctx, dockerapi.EventsOptions{Filters: dockerapi.Filters{
			"type":  {"container", "network"},
			"event": {"start", "die", "destroy", "connect", "disconnect", "create"},
		}})
	}
	if err == nil {
		defer func() { _ = stream.Close() }()
		if waited {
			wake()
		}
		for {
			var ev dockerapi.Event
			if ev, err = stream.Next(); err != nil {
				break
			}
			if reconcileEvent(ev) {
				wake()
			}
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return fmt.Errorf("firewall: reconcile: watch Docker events: %w", err)
}

// reconcileEvent reports whether ev is one of the events of spec 2.8.
// Docker's event filter alone also lets container create through, and
// actions such as "exec_start: sh" carry a suffix, so the whole action is
// compared.
func reconcileEvent(ev dockerapi.Event) bool {
	switch ev.Type {
	case "container":
		switch ev.Action {
		case "start", "die", "destroy":
			return true
		}
	case "network":
		switch ev.Action {
		case "connect", "disconnect", "create", "destroy":
			return true
		}
	}
	return false
}
