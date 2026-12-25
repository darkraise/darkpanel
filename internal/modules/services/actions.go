package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
)

// UnitInput names the unit a mutating action changes.
type UnitInput struct {
	core.Guarded
	Unit string `json:"unit"`
}

// UnitChanged is the answer of a mutating action: the unit it acted on,
// under its own name when the input named an alias, and for start and
// restart the unit's InactiveExitTimestamp before the job, which Verify
// expects to advance.
type UnitChanged struct {
	Unit         string `json:"unit"`
	LeftInactive uint64 `json:"leftInactive,omitempty"` // microseconds
}

const (
	// verifyPoll is how often Verify reads the unit while a job runs.
	verifyPoll = 250 * time.Millisecond
	// verifyWatch is how long Verify goes on looking at a service after
	// its start: systemd ends the start job as soon as it has started the program,
	// which can fail a moment later.
	verifyWatch = time.Second
	// verifyWatchPoll is how often it looks meanwhile. systemd waits 100 ms by
	// default before it starts a unit again, and likes to do so when a question
	// wakes it: whoever asks more seldom finds the program running each time.
	verifyWatchPoll = 50 * time.Millisecond
	// jobTimeout bounds an apply with its verify: the longest a synchronous
	// action may take, since systemd gives a unit 90 seconds by default.
	jobTimeout = 45 * time.Second
	// verifyMargin is what Verify leaves of that time, so that it can still say
	// that systemd goes on.
	verifyMargin = 2 * time.Second
)

func (m module) mutations() []core.ActionDef {
	guards := []core.GuardSpec{{ID: GuardNetworkStack}, {ID: GuardTailnetLink}, {ID: GuardModuleChange}}
	def := func(o op, summary string, spec core.ActionSpec) core.ActionDef {
		spec.Name, spec.Summary, spec.Version = ID+".unit."+string(o), summary, 1
		spec.Class, spec.Side, spec.LockKeys = core.ClassCompensable, core.SideAgent, []string{ID}
		spec.TypedConfirmation, spec.Guards, spec.ApplyTimeout = true, guards, jobTimeout
		return core.DefineMutating[UnitInput, UnitChanged](spec, unitHandler{m: m, op: o})
	}
	return []core.ActionDef{
		def(opStart, "Start a service, socket or timer.", core.ActionSpec{CompensatedBy: ID + ".unit.stop"}),
		def(opStop, "Stop a service, socket or timer.", core.ActionSpec{CompensatedBy: ID + ".unit.start"}),
		def(opRestart, "Restart a service, socket or timer.", core.ActionSpec{ForwardOnly: true, Converges: true}),
		def(opReload, "Reload the configuration of a service, socket or timer.", core.ActionSpec{ForwardOnly: true, Converges: true}),
		def(opEnable, "Enable a service, socket or timer at boot.",
			core.ActionSpec{CompensatedBy: ID + ".unit.disable", MinScope: core.ScopeAdmin}),
		def(opDisable, "Disable a service, socket or timer at boot.",
			core.ActionSpec{CompensatedBy: ID + ".unit.enable", MinScope: core.ScopeAdmin}),
	}
}

// unitHandler is the handler of the action that does op.
type unitHandler struct {
	m  module
	op op
}

// check reads the unit and applies every rule: the refusals, the scope the
// unit asks for and the unit file state enable and disable need. It only
// reads, so its refusals are Definite.
func (h unitHandler) check(ctx context.Context, env core.Env, in UnitInput) (core.UnitInfo, demands, error) {
	if err := checkUnitName(in.Unit); err != nil {
		return core.UnitInfo{}, demands{}, err
	}
	u, err := inspect(ctx, env, in.Unit)
	if err != nil {
		return core.UnitInfo{}, demands{}, err
	}
	if err := refusal(ctx, u, h.op, func(ctx context.Context, name string) (core.UnitInfo, error) {
		return inspect(ctx, env, name)
	}); err != nil {
		return core.UnitInfo{}, demands{}, err
	}
	d := demandsOf(u, h.op)
	if h.op.starts() && (unitType(u.ID) == "timer" || unitType(u.ID) == "socket") {
		// Starting a timer or socket starts what it triggers, so it asks
		// what starting those asks.
		for _, name := range u.Triggers {
			t, err := inspect(ctx, env, name)
			if err != nil {
				return core.UnitInfo{}, demands{}, err
			}
			d.merge(demandsOf(t, opStart))
		}
	}
	admin, err := unitAdmin(env)
	if err != nil {
		return core.UnitInfo{}, demands{}, err
	}
	if d.pulled, err = pulledUnits(ctx, admin, u, h.op); err != nil {
		return core.UnitInfo{}, demands{}, err
	}
	if err := pulledRefusal(d.pulled); err != nil {
		return core.UnitInfo{}, demands{}, err
	}
	if d.admin {
		if err := core.RequireScope(env, core.ScopeAdmin); err != nil {
			return core.UnitInfo{}, demands{}, core.Definite(err)
		}
	}
	for _, p := range d.pulled {
		if p.need.admin && core.RequireScope(env, core.ScopeAdmin) != nil {
			return core.UnitInfo{}, demands{}, core.Definite(errcode.New(errcode.Forbidden, p.text+", which needs admin"))
		}
		d.merge(p.need)
	}
	if why := h.masked(u); why != "" {
		return core.UnitInfo{}, demands{}, invalid("/unit", why)
	}
	if why := h.noBoot(u); why != "" {
		return core.UnitInfo{}, demands{}, invalid("/unit", why)
	}
	if why := h.noChange(u); why != "" {
		return core.UnitInfo{}, demands{}, invalid("/unit", why)
	}
	return u, d, nil
}

// masked is why nothing but a stop can work on u, or "". systemd does not load
// a masked unit that nothing uses, so its unit file can be all that says so.
func (h unitHandler) masked(u core.UnitInfo) string {
	if h.op == opStop || (u.LoadState != "masked" && u.UnitFileState != "masked" && u.UnitFileState != "masked-runtime") {
		return ""
	}
	return fmt.Sprintf("%s is masked; run systemctl unmask %s on the host first", u.ID, u.ID)
}

// noBoot is why u can be neither enabled nor disabled, or "".
func (h unitHandler) noBoot(u core.UnitInfo) string {
	if h.op != opEnable && h.op != opDisable {
		return ""
	}
	switch u.UnitFileState {
	case "enabled", "disabled":
		return ""
	case "static":
		return fmt.Sprintf("%s is static: its unit file has no [Install] section, so it cannot be %sd", u.ID, h.op)
	case "":
		return fmt.Sprintf("%s is without a unit file; only an enabled or disabled unit can be %sd", u.ID, h.op)
	}
	return fmt.Sprintf("%s is %s; only an enabled or disabled unit can be %sd", u.ID, u.UnitFileState, h.op)
}

// noChange is why op would leave u as it is, or "". Such a change is
// refused: its compensation would then change the unit, such as stopping a
// service that ran before the start.
func (h unitHandler) noChange(u core.UnitInfo) string {
	switch {
	case h.op == opStart && slices.Contains([]string{"active", "activating", "reloading"}, u.ActiveState):
		return u.ID + " is already " + u.ActiveState
	case h.op == opStop && (u.ActiveState == "inactive" || u.ActiveState == "failed"):
		return u.ID + " is already " + u.ActiveState
	case h.op == opEnable && u.UnitFileState == "enabled", h.op == opDisable && u.UnitFileState == "disabled":
		return u.ID + " is already " + u.UnitFileState
	case h.op == opReload && (u.ActiveState == "inactive" || u.ActiveState == "failed"):
		return u.ID + " is not running, so there is nothing to reload; start it instead"
	}
	return ""
}

// triggerTimes says when a trigger of each type starts its unit.
var triggerTimes = map[string]string{"socket": "at the next connection", "timer": "at its next time", "path": "when its files change"}

// startedAgain names the running units that start u again after a stop, one
// sentence each.
func startedAgain(ctx context.Context, env core.Env, u core.UnitInfo) ([]string, error) {
	var out []string
	for _, name := range u.TriggeredBy {
		when := triggerTimes[unitType(name)]
		if when == "" {
			continue
		}
		t, err := inspect(ctx, env, name)
		if err != nil {
			return nil, err
		}
		if t.ActiveState == "active" {
			out = append(out, fmt.Sprintf("%s starts %s again %s; stop that too to keep it stopped", t.ID, u.ID, when))
		}
	}
	return out, nil
}

// Plan reports what op does to the unit, the guards it trips and, for a
// unit that asks for it, the unit name as the phrase apply repeats.
func (h unitHandler) Plan(ctx context.Context, env core.Env, in UnitInput) (core.PlanOutcome, error) {
	u, d, err := h.check(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	guards, notes, err := h.m.guards(ctx, env, u, h.op, d)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{h.line(u)}
	for _, p := range d.pulled {
		if p.need.admin {
			diff = append(diff, core.DiffLine{Op: " ", Text: p.text})
		}
	}
	diff = append(diff, notes...)
	if h.op == opStop {
		again, err := startedAgain(ctx, env, u)
		if err != nil {
			return core.PlanOutcome{}, err
		}
		for _, text := range again {
			diff = append(diff, core.DiffLine{Op: " ", Text: text})
		}
	}
	sum := sha256.Sum256([]byte(strings.Join([]string{string(h.op), u.ID, u.LoadState, u.ActiveState, u.UnitFileState}, "\n")))
	out := core.PlanOutcome{Diff: diff, Guards: guards, StateHash: hex.EncodeToString(sum[:])}
	if d.phrase {
		out.Confirmation = u.ID
	}
	return out, nil
}

// line is the diff line of op on u.
func (h unitHandler) line(u core.UnitInfo) core.DiffLine {
	switch h.op {
	case opStart:
		return core.DiffLine{Op: "+", Text: fmt.Sprintf("start %s (now %s)", u.ID, u.ActiveState)}
	case opStop:
		return core.DiffLine{Op: "-", Text: fmt.Sprintf("stop %s (now %s)", u.ID, u.ActiveState)}
	case opEnable:
		return core.DiffLine{Op: "+", Text: fmt.Sprintf("enable %s at boot (now %s)", u.ID, u.UnitFileState)}
	case opDisable:
		return core.DiffLine{Op: "-", Text: fmt.Sprintf("disable %s at boot (now %s)", u.ID, u.UnitFileState)}
	}
	return core.DiffLine{Op: " ", Text: fmt.Sprintf("%s %s (now %s)", h.op, u.ID, u.ActiveState)}
}

// Apply checks the unit again and queues op's job, or changes its unit
// file links and reloads systemd.
func (h unitHandler) Apply(ctx context.Context, env core.Env, in UnitInput) (UnitChanged, error) {
	u, _, err := h.check(ctx, env, in)
	if err != nil {
		return UnitChanged{}, err
	}
	admin, err := unitAdmin(env)
	if err != nil {
		return UnitChanged{}, err
	}
	if h.op.starts() {
		// Verify reads what the run left, also of a oneshot that ends at once.
		if err := admin.Hold(ctx, u.ID); err != nil {
			env.Log.Warn("services: the unit is not kept loaded while it starts", "unit", u.ID, "err", err)
		}
	}
	switch h.op {
	case opStart:
		err = admin.Start(ctx, u.ID)
	case opStop:
		err = admin.Stop(ctx, u.ID)
	case opRestart:
		err = admin.Restart(ctx, u.ID)
	case opReload:
		err = admin.ReloadUnit(ctx, u.ID)
	case opEnable:
		if err = admin.Enable(ctx, u.ID); err == nil {
			err = admin.Reload(ctx)
		}
	case opDisable:
		if err = admin.Disable(ctx, u.ID); err == nil {
			err = admin.Reload(ctx)
		}
	}
	if err != nil && h.op.starts() {
		_ = admin.Release(context.WithoutCancel(ctx), u.ID) // No Verify follows.
	}
	if cause := platform.SystemdCause(err, u.ID); cause != "" {
		return UnitChanged{}, errcode.Wrap(errcode.ServicesNotPossible, err, fmt.Sprintf("systemd refused to %s %s: %s", h.op, u.ID, cause))
	}
	if reason := platform.SystemdReason(err); reason != "" {
		return UnitChanged{}, errcode.Wrap(errcode.ServicesRefused, err, fmt.Sprintf("systemd refused to %s %s: %s", h.op, u.ID, reason))
	}
	if err != nil {
		return UnitChanged{}, err
	}
	return UnitChanged{Unit: u.ID, LeftInactive: u.LeftInactive}, nil
}

// Verify waits for the unit's job to finish and checks the state it left:
// started units run, or ran and ended without failing, stopped units are
// inactive or failed, and unit files are enabled or disabled as asked. A
// service that has not ended is looked at for verifyWatch.
func (h unitHandler) Verify(ctx context.Context, env core.Env, in UnitInput, out UnitChanged) error {
	admin, err := unitAdmin(env)
	if err != nil {
		return err
	}
	u, err := admin.Inspect(ctx, in.Unit)
	if err != nil {
		return err
	}
	if h.op.starts() {
		defer func() { _ = admin.Release(context.WithoutCancel(ctx), u.ID) }()
	}
	var good time.Time // when nothing was wrong for the first time
	for {
		st, err := admin.State(ctx, u.ID)
		if err != nil {
			return err
		}
		if h.op != opStop {
			// After the state, so that they are not those of an earlier run.
			if u, err = admin.Inspect(ctx, u.ID); err != nil {
				return err
			}
		}
		if !good.IsZero() && st.ActiveState == "inactive" && st.PendingJob == "" {
			return nil // It ran and ended well. By now systemd may have forgotten when.
		}
		done, problem := h.settled(u, st, out.LeftInactive)
		if done && problem != "" {
			if h.op == opStop {
				if again, err := startedAgain(ctx, env, u); err == nil {
					problem = strings.Join(append([]string{problem}, again...), "; ")
				}
			}
			return errcode.New(errcode.ServicesUnitFailed, problem)
		}
		if done && good.IsZero() {
			good = time.Now()
		}
		if done && (!h.watched(u, st) || time.Since(good) >= verifyWatch) {
			return nil
		}
		if end, ok := ctx.Deadline(); ok && time.Until(end) < verifyMargin {
			if done {
				return nil
			}
			return errcode.New(errcode.ServicesStillRunning, fmt.Sprintf(
				"systemd still has to %s %s, which is %s, and goes on with it; look at its state again in a while", h.op, u.ID, st.ActiveState))
		}
		wait := verifyPoll
		if done {
			wait = verifyWatchPoll
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("services: %s of %s did not finish: the unit is %s with job %q: %w", h.op, u.ID, st.ActiveState, st.PendingJob, ctx.Err())
		case <-time.After(wait):
		}
	}
}

// settled reports whether op's effect can be judged yet, and what is wrong
// when it can. A start or restart that left the unit inactive counts only
// when the unit left inactive after before: a oneshot that ran and ended,
// not a job that never started it (a failed dependency, a cancel). A
// Verify after recovery has no before and accepts any such exit.
func (h unitHandler) settled(u core.UnitInfo, st core.UnitState, before uint64) (bool, string) {
	switch h.op {
	case opEnable:
		return true, wrongFileState(u, "enabled", "enabled-runtime")
	case opDisable:
		return true, wrongFileState(u, "disabled")
	}
	if st.PendingJob != "" {
		return false, ""
	}
	if h.op == opStop {
		if st.ActiveState == "deactivating" {
			return false, ""
		}
		if st.ActiveState != "inactive" && st.ActiveState != "failed" {
			return true, fmt.Sprintf("%s is %s after the stop", u.ID, st.ActiveState)
		}
		return true, ""
	}
	if st.ActiveState == "failed" {
		return true, fmt.Sprintf("%s failed after the %s; its logs say why", u.ID, h.op)
	}
	// With Restart= a unit that ended is not failed: systemd waits to start it
	// again. Newer releases also say auto-restart-queued. The result tells a
	// program that failed from one that works by rounds.
	if h.op.starts() && st.ActiveState == "activating" && strings.HasPrefix(st.SubState, "auto-restart") && u.Result != "success" {
		return true, fmt.Sprintf("%s ended right after the %s and systemd starts it again; its logs say why", u.ID, h.op)
	}
	if h.op == opReload && st.ActiveState == "inactive" {
		return true, u.ID + " is no longer running, so it did not reload"
	}
	if h.op == opReload && u.ReloadResult != "" && u.ReloadResult != "success" {
		return true, fmt.Sprintf("%s did not take its new configuration and goes on with the old one; its logs say why", u.ID)
	}
	if h.op.starts() && st.ActiveState == "inactive" && (u.LeftInactive == 0 || u.LeftInactive <= before) {
		return true, fmt.Sprintf("the %s job ended without starting %s; its logs say why", h.op, u.ID)
	}
	return true, ""
}

// watched reports whether op has started a program that can still fail: that of
// a service which has not ended yet.
func (h unitHandler) watched(u core.UnitInfo, st core.UnitState) bool {
	return h.op.starts() && unitType(u.ID) == "service" && st.ActiveState != "inactive"
}

func wrongFileState(u core.UnitInfo, want ...string) string {
	if slices.Contains(want, u.UnitFileState) {
		return ""
	}
	return fmt.Sprintf("%s is %s, want %s", u.ID, u.UnitFileState, want[0])
}
