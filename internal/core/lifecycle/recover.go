package lifecycle

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// ActorRecovery is the actor of what startup recovery does.
const ActorRecovery = "system:recovery"

var recoveryPrincipal = core.Principal{Actor: ActorRecovery, Scope: core.ScopeAdmin}

// Recover settles every change a previous process left unfinished (1.3,
// change recovery at start). It seeds the engine's ids, claims each
// unfinished change in a transaction of its own, voiding the owners the
// previous process left, sweeps the locks of finished changes, and starts
// the background pass, one goroutine per claimed change, before it
// returns. Its own part calls no handler, so a handler that hangs never
// keeps the process from serving. Plan, Apply, Undo, Repair, Release and
// Resolve answer core.recovering until every claimed change's work has
// started. Run it once, before the engine serves requests.
func (e *Engine) Recover(ctx context.Context) error {
	e.recovering.Store(true)
	if err := e.seedIDs(ctx); err != nil {
		return err
	}
	claims, claimErr := e.recoverClaims(ctx)
	sweepErr := e.recoverSweep(ctx)
	e.recoverPass(claims)
	e.recovering.Store(false)
	return errors.Join(claimErr, sweepErr)
}

// recoverKind is the work startup recovery claimed a change for.
type recoverKind string

const (
	recoverRevert recoverKind = "revert" // a revertible change: settled and reverted
	recoverSettle recoverKind = "settle" // a cut-off apply or recovery handler: settled, then the failure table
	recoverUndo   recoverKind = "undo"   // an undo run, resumed
	recoverRetry  recoverKind = "retry"  // a recovery handler that has not finished, run again
	recoverTask   recoverKind = "task"   // a task change, which follows its unit sequence
)

// recoverClaim is one change startup recovery claimed.
type recoverClaim struct {
	id     string
	def    core.ActionDef
	kind   recoverKind
	state  string // the state the claim left
	repair bool   // the change's plan repairs another change
}

type recoverCandidate struct {
	id, action, class, state, owner string
	version                         int
	retry, repair, unresolved       bool
}

// recoverClaims claims every unfinished change, one transaction each. An
// owner the previous process left is void: a claim replaces it, and an
// owned change nothing claims is released from it, except a target a
// repair change still runs under (owner repair) and a composite, which
// composite recovery claims. While the host is being uninstalled it claims
// nothing and voids no owner; it logs each change it skips, records its id
// and arms the uninstall poll, so the change is claimed without a restart
// once the barrier is cleared.
func (e *Engine) recoverClaims(ctx context.Context) ([]recoverClaim, error) {
	cands, err := e.recoverCandidates(ctx)
	if err != nil {
		return nil, err
	}
	if err := uninstallingErr(ctx, e.cfg.Base.DB.Read()); err != nil {
		var coded *errcode.Error
		if !errors.As(err, &coded) {
			return nil, err
		}
		skipped := make([]string, 0, len(cands))
		for _, c := range cands {
			e.cfg.Base.Log.Warn("lifecycle: recovery claim skipped: the host is being uninstalled", "change", c.id)
			skipped = append(skipped, c.id)
		}
		e.uninstallMu.Lock()
		e.uninstallSkipped = skipped
		e.uninstallMu.Unlock()
		if len(skipped) > 0 {
			e.armUninstallPoll()
		}
		return nil, nil
	}
	var claims []recoverClaim
	var errs []error
	for _, c := range cands {
		cl, err := e.recoverClaimOne(ctx, c)
		switch {
		case err != nil:
			errs = append(errs, err)
		case cl != nil:
			claims = append(claims, *cl)
		}
	}
	return claims, errors.Join(errs...)
}

func (e *Engine) recoverCandidates(ctx context.Context) ([]recoverCandidate, error) {
	rows, err := e.cfg.Base.DB.Read().QueryContext(ctx,
		`SELECT c.id, c.action, c.version, c.class, c.state, c.recovery_owner, c.recovery_retry = 1,
		 coalesce(p.repairs, '') <> '',
		 EXISTS (SELECT 1 FROM core_effects f WHERE f.change_id = c.id AND f.state = ?)
		 FROM core_changes c LEFT JOIN core_plans p ON p.id = c.plan_id
		 WHERE c.state IN (?, ?, ?, ?, ?) OR c.recovery_owner <> ''
		 ORDER BY c.id`,
		string(core.EffectUnresolved), core.StateApplying, core.StatePending, core.StateRecovering,
		core.StateUndoing, core.StateNeedsRepair)
	if err != nil {
		return nil, fmt.Errorf("lifecycle: find unfinished changes: %w", err)
	}
	var out []recoverCandidate
	for rows.Next() {
		var c recoverCandidate
		if err := rows.Scan(&c.id, &c.action, &c.version, &c.class, &c.state, &c.owner,
			&c.retry, &c.repair, &c.unresolved); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("lifecycle: find unfinished changes: %w", err)
		}
		out = append(out, c)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("lifecycle: find unfinished changes: %w", err)
	}
	return out, nil
}

// recoverDecide is the claim of 1.3's change recovery at start for c, or
// ok false when nothing claims it. A pending revertible change is claimed
// back to applying, so a confirm arriving before its revert loses.
func recoverDecide(c recoverCandidate, def core.ActionDef) (kind recoverKind, owner, to string, ok bool) {
	unfinished := c.state == core.StateApplying || c.state == core.StateRecovering
	switch {
	case def.Spec.Task && unfinished:
		return recoverTask, core.OwnerModule, core.StateRecovering, true
	case def.Spec.Class == core.ClassRevertible && (c.state == core.StateApplying || c.state == core.StatePending):
		return recoverRevert, core.OwnerEngine, core.StateApplying, true
	case c.state == core.StateApplying && c.repair,
		(def.Spec.Class == core.ClassCompensable || def.Spec.Class == core.ClassIrreversible) && unfinished:
		return recoverSettle, core.OwnerEngine, c.state, true
	case c.state == core.StateUndoing:
		return recoverUndo, core.OwnerUndo, core.StateUndoing, true
	case c.state == core.StateNeedsRepair && c.retry && !c.unresolved:
		return recoverRetry, core.OwnerModule, core.StateRecovering, true
	}
	return "", "", "", false
}

// recoverClaimOne claims one change in a transaction of its own, or voids
// the owner a previous process left on it. It skips composites. A change
// whose action is no longer registered, which no handler can settle, goes to
// recoverUnregistered.
func (e *Engine) recoverClaimOne(ctx context.Context, c recoverCandidate) (*recoverClaim, error) {
	if core.Class(c.class) == core.ClassComposite {
		return nil, nil
	}
	ref := core.ActionRef{Name: c.action, Version: c.version}
	def, err := e.action(ref)
	if err != nil {
		return nil, e.recoverUnregistered(ctx, c, ref)
	}
	kind, owner, to, ok := recoverDecide(c, def)
	if kind == recoverRetry && def.Spec.Task {
		if err := e.taskLastInactive(ctx, c.id, core.TaskOpRecover); err != nil {
			e.cfg.Base.Log.Warn("lifecycle: recovery leaves a change whose last recover unit is active",
				"change", c.id, "error", err)
			return nil, nil
		}
	}
	err = e.cfg.Base.DB.Write(ctx, func(tx *sql.Tx) error {
		now := e.cfg.Base.Clock.Now()
		if ok {
			if err := claim(ctx, tx, now, c.id, c.owner, owner, c.state, to); err != nil {
				return err
			}
			if kind == recoverRetry && def.Spec.Task {
				_, err := e.startTask(ctx, tx, c.id, core.TaskOpRecover)
				return err
			}
			return nil
		}
		if c.owner == "" || c.owner == core.OwnerRepair {
			return nil
		}
		_, err := tx.ExecContext(ctx,
			"UPDATE core_changes SET recovery_owner = '', updated_at = ? WHERE id = ? AND recovery_owner = ?",
			formatTime(now), c.id, c.owner)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("lifecycle: claim change %s at start: %w", c.id, err)
	}
	if !ok {
		return nil, nil
	}
	return &recoverClaim{id: c.id, def: def, kind: kind, state: to, repair: c.repair}, nil
}

// recoverUnregistered handles a change whose action is no longer registered.
// A compensable or irreversible change cut off during apply is marked
// interrupted and its locks are released, without a handler; any other
// unfinished change goes to needs_repair with its locks kept, so an operator
// can release it; a change in needs_repair only loses the owner the
// previous process left. It never fails start-up for the missing action, so
// the agent still starts and can be updated.
func (e *Engine) recoverUnregistered(ctx context.Context, c recoverCandidate, ref core.ActionRef) error {
	e.cfg.Base.Log.Error("lifecycle: recovery skips a change of an unregistered action",
		"change", c.id, "action", ref.String(), "state", c.state)
	class := core.Class(c.class)
	if c.state == core.StateApplying && (class == core.ClassCompensable || class == core.ClassIrreversible) {
		_, err := e.transition(ctx, c.id, transition{
			from: core.StateApplying, to: core.StateInterrupted, release: true, owner: recovererOwner(""),
			phase: phaseInterrupt, result: resultError, actor: ActorRecovery,
			err: &core.ChangeError{
				Code:    string(errcode.Internal),
				Message: "interrupted by a restart during apply; " + e.verifyStored(ctx, c.id),
			},
		})
		if err != nil {
			return fmt.Errorf("lifecycle: interrupt change %s at start: %w", c.id, err)
		}
		return nil
	}
	switch c.state {
	case core.StateApplying, core.StatePending, core.StateRecovering, core.StateUndoing:
		_, err := e.transition(ctx, c.id, transition{
			from: c.state, to: core.StateNeedsRepair, keepLocks: true, owner: recovererOwner(""),
			phase: phaseInterrupt, result: resultError, actor: ActorRecovery,
			err: &core.ChangeError{
				Code:    string(errcode.ActionUnknown),
				Message: fmt.Sprintf("action %s is not registered, so no handler can finish this change; release it", ref),
			},
		})
		if err != nil {
			return fmt.Errorf("lifecycle: move change %s to needs_repair at start: %w", c.id, err)
		}
		return nil
	}
	if c.owner == "" || c.owner == core.OwnerRepair {
		return nil
	}
	err := e.cfg.Base.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"UPDATE core_changes SET recovery_owner = '', updated_at = ? WHERE id = ? AND recovery_owner = ?",
			formatTime(e.cfg.Base.Clock.Now()), c.id, c.owner)
		return err
	})
	if err != nil {
		return fmt.Errorf("lifecycle: claim change %s at start: %w", c.id, err)
	}
	return nil
}

// recoverSweep deletes the locks of every change that is in none of the
// states that keep their locks across a restart and that no mechanism owns
// (1.3, locks across restarts). A reservation's owner is no change id, so
// the sweep never touches one.
func (e *Engine) recoverSweep(ctx context.Context) error {
	err := e.cfg.Base.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`DELETE FROM core_locks WHERE owner IN (SELECT id FROM core_changes
			 WHERE recovery_owner = '' AND state NOT IN (?, ?, ?, ?, ?, ?, ?, ?))`,
			core.StateApplying, core.StatePending, core.StateAwaitingConfirmation, core.StateUndoing,
			core.StateNeedsRepair, core.StateRecovering, core.StateReleasing, core.StateQuarantined)
		return err
	})
	if err != nil {
		return fmt.Errorf("lifecycle: release finished locks: %w", err)
	}
	return nil
}

// recoverPass starts the background pass: one goroutine per claimed change
// on the engine's run context, so a handler that hangs keeps only its own
// change owned and locked, and a failing one stops no other. It returns
// once every goroutine has started.
func (e *Engine) recoverPass(claims []recoverClaim) {
	var started sync.WaitGroup
	started.Add(len(claims))
	e.recoveryPass.Add(len(claims))
	for _, c := range claims {
		e.goRun(func() {
			defer e.recoveryPass.Done()
			started.Done()
			if err := e.recoverOne(e.runCtx, c); err != nil {
				e.cfg.Base.Log.Error("lifecycle: recovery", "change", c.id, "error", err)
			}
		})
	}
	started.Wait()
}

func (e *Engine) recoverOne(ctx context.Context, c recoverClaim) error {
	switch c.kind {
	case recoverRevert:
		return e.recoverRevert(ctx, c)
	case recoverSettle:
		return e.recoverSettle(ctx, c)
	case recoverUndo:
		return e.recoverUndo(ctx, c)
	case recoverRetry:
		_, err := e.runRecoverer(ctx, c.id)
		return err
	case recoverTask:
		return e.recoverTask(ctx, c)
	}
	return nil
}

// recoverTask resumes a re-claimed task change's unit sequence on its
// newest attempt (1.3c, agent restart): a recover attempt's end is decided
// by the recovery handler's recorded outcome, and an apply attempt's as at
// apply, in the name of the change's own actor: that end is all the journal
// says of the apply, and it tells an automatic change by its actor.
func (e *Engine) recoverTask(ctx context.Context, c recoverClaim) error {
	op, attempt, err := e.taskNewest(ctx, c.id, c.state)
	if err != nil {
		return err
	}
	if op == core.TaskOpRecover {
		_, err := e.runRecoverer(ctx, c.id)
		return err
	}
	end, err := e.taskAttempt(ctx, c.def, c.id, op, attempt)
	if err != nil {
		return err
	}
	p := core.Principal{Scope: core.ScopeAdmin}
	if err := e.cfg.Base.DB.Read().QueryRowContext(context.WithoutCancel(ctx),
		"SELECT actor FROM core_changes WHERE id = ?", c.id).Scan(&p.Actor); err != nil {
		return fmt.Errorf("lifecycle: read the actor of change %s: %w", c.id, err)
	}
	_, err = e.taskApplyEnd(ctx, p, c.def, c.id, end)
	return err
}

// recoverEnv is the Env of a claimed change's handler calls: the recovery
// principal, the change and its plan's call.
func (e *Engine) recoverEnv(ctx context.Context, c recoverClaim) (core.Env, error) {
	call, err := changeCall(ctx, e.cfg.Base.DB.Read(), c.id)
	if err != nil {
		return core.Env{}, err
	}
	return e.changeEnv(recoveryPrincipal, c.def, c.id, call), nil
}

// recoverSettleIntended settles a claimed change's intended effects, its
// observations bounded by the action's ApplyTimeout.
func (e *Engine) recoverSettleIntended(ctx context.Context, c recoverClaim, env core.Env) error {
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), e.applyTimeout(c.def))
	defer cancel()
	return e.settle(sctx, env, c.def, c.id)
}

// recoverSettle finishes a change cut off during its apply or its recovery
// handler. Its intended effects are settled; then an action with a module
// recovery handler runs it when no effect is unresolved, and every other
// change follows 1.2's failure table with interrupted in place of failed
// and Verify's report in its message. A repair change is recorded failed
// instead of interrupted, so its target's repair table applies as for a
// live failure.
func (e *Engine) recoverSettle(ctx context.Context, c recoverClaim) error {
	env, err := e.recoverEnv(ctx, c)
	if err != nil {
		return err
	}
	if err := e.recoverSettleIntended(ctx, c, env); err != nil {
		return err
	}
	n, err := unresolvedCount(ctx, e.cfg.Base.DB.Read(), c.id, false)
	if err != nil {
		return err
	}
	recoverable := c.def.Handler.Recover != nil && !c.repair
	if recoverable && n == 0 {
		if err := e.recovererClaim(ctx, recoveryPrincipal, c.def, c.id, nil); err != nil {
			return err
		}
		_, err := e.runRecoverer(ctx, c.id)
		return err
	}
	msg := "interrupted by a restart during apply; " + e.verifyStored(ctx, c.id)
	tr, err := e.failure(ctx, c.id, c.def, errcode.New(errcode.Internal, msg), !c.repair)
	if err != nil {
		return err
	}
	tr.from, tr.owner = c.state, recovererOwner("")
	tr.phase, tr.result, tr.actor, tr.source = phaseInterrupt, resultError, ActorRecovery, ""
	switch tr.to {
	case core.StateInterrupted, core.StateFailed:
		tr.err = &core.ChangeError{Code: string(errcode.Internal), Message: msg}
	case core.StateNeedsRepair:
		tr.retry = recovererFlag(recoverable)
	}
	rctx, cancel := e.cleanup()
	defer cancel()
	_, err = e.transition(rctx, c.id, tr)
	return err
}

// recoverUndo resumes the undo run of a change cut off while undoing, from
// its journal alone, and records the undo settle. A shutdown that stops the
// run leaves the change undoing for the next start.
func (e *Engine) recoverUndo(ctx context.Context, c recoverClaim) error {
	if c.def.Spec.Task {
		_, err := e.taskUndo(ctx, recoveryPrincipal, c.def, c.id)
		return err
	}
	env, err := e.recoverEnv(ctx, c)
	if err != nil {
		return err
	}
	runErr := e.undoRun(ctx, env, c.def, c.id)
	if runErr != nil && ctx.Err() != nil {
		return runErr
	}
	rctx, cancel := e.cleanup()
	defer cancel()
	_, err = e.undoSettle(rctx, recoveryPrincipal, c.id, e.undoReason(c.def, c.id, runErr))
	return err
}

// recoverRevert settles a claimed revertible change, reverts it from its
// snapshot and records the outcome by 1.2's revert table (revertAtStart).
func (e *Engine) recoverRevert(ctx context.Context, c recoverClaim) error {
	_, err := e.revertAtStart(ctx, c.id, transition{
		from: core.StateApplying, to: core.StateReverted, release: true, giveBack: true, owner: recovererOwner(""),
		phase: phaseRecover, result: resultOK, actor: ActorRecovery,
	})
	return err
}

// revertAtStart settles a revertible change cut off by the restart, reverts
// it from its snapshot and records the outcome through recordRevert; tr is
// the transition of a complete revert.
func (e *Engine) revertAtStart(ctx context.Context, changeID string, tr transition) (core.ChangeView, error) {
	def, err := e.changeDef(ctx, changeID)
	if err != nil {
		return core.ChangeView{}, err
	}
	call, err := changeCall(ctx, e.cfg.Base.DB.Read(), changeID)
	if err != nil {
		return core.ChangeView{}, err
	}
	hctx, cancel := e.cleanupCall(def)
	defer cancel()
	if err := e.settle(hctx, e.changeEnv(recoveryPrincipal, def, changeID, call), def, changeID); err != nil {
		return core.ChangeView{}, err
	}
	out, revertErr := e.runRevert(hctx, recoveryPrincipal, changeID)
	// Recorded even when Recover's ctx ends after the revert: the host is
	// restored, and an unrecorded revert would run again at the next start.
	tctx, cancelTx := context.WithTimeout(context.WithoutCancel(ctx), CleanupTxTimeout)
	defer cancelTx()
	return e.recordRevert(tctx, recoveryPrincipal, changeID, out, revertErr, tr)
}

// verifyStored runs the action's Verify against the plan's stored input, so
// the operator learns whether the interrupted mutation took effect.
func (e *Engine) verifyStored(ctx context.Context, changeID string) string {
	var action, planID string
	var version int
	var ct []byte
	if err := e.cfg.Base.DB.Read().QueryRowContext(ctx,
		`SELECT c.action, c.version, p.id, p.input_ct FROM core_changes c
		 JOIN core_plans p ON p.id = c.plan_id WHERE c.id = ?`, changeID).
		Scan(&action, &version, &planID, &ct); err != nil {
		return "verify not run: the stored input is unreadable"
	}
	def, ok := e.cfg.Registry.Action(core.ActionRef{Name: action, Version: version})
	if !ok {
		return "verify not run: the action is not registered"
	}
	input, err := e.cfg.Base.Sealer.Open(planInputAD(planID), ct)
	if err != nil {
		return "verify not run: the stored input does not open"
	}
	call, err := changeCall(ctx, e.cfg.Base.DB.Read(), changeID)
	if err != nil {
		return "verify not run: the stored call context is unreadable"
	}
	env := e.changeEnv(recoveryPrincipal, def, changeID, call)
	return e.verifyRecovery(ctx, def, env, input, json.RawMessage("null"))
}

// Purge deletes expired plans that never became a change, clears private
// outputs nobody acknowledged or took within PrivateOutputTTL, the sealed
// inputs and outputs of the steps of a composite that ended, and the
// sealed secret of every made effect whose undo window has closed (spec
// 1.2, 1.3); a step whose composite is terminal is cleared by AckPrivate's
// final acknowledgement instead. It runs every 10 minutes, more often than
// the hourly purge the spec requires. A plan with a change is kept, so a
// repeated apply still returns that change (spec section 3). Whatever the
// pass's outcome, it then checkpoints the WAL into the database file and
// truncates it, so the pages that held what this pass and the changes'
// ends deleted leave the disk.
func (e *Engine) Purge(ctx context.Context) error {
	err := e.purge(ctx)
	e.checkpoint(ctx)
	return err
}

// checkpoint runs a truncating WAL checkpoint and logs a warning when a
// reader or a writer kept it from completing; the next purge tries again.
func (e *Engine) checkpoint(ctx context.Context) {
	var busy, log, done int
	err := e.cfg.Base.DB.Writer().QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &log, &done)
	switch {
	case err != nil:
		e.cfg.Base.Log.Warn("lifecycle: the WAL checkpoint after a purge failed; deleted secrets may stay in the WAL until the next purge",
			"error", err)
	case busy != 0 || log != done:
		e.cfg.Base.Log.Warn("lifecycle: the WAL checkpoint after a purge did not complete; deleted secrets may stay in the WAL until the next purge",
			"busy", busy, "walFrames", log, "checkpointed", done)
	}
}

func (e *Engine) purge(ctx context.Context) error {
	// An apply that loaded a plan before it expired inserts its change later;
	// deleting the plan in between would fail that insert's foreign key.
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	now := e.cfg.Base.Clock.Now()
	err := e.cfg.Base.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM core_plans WHERE expires_at <= ?
			 AND NOT EXISTS (SELECT 1 FROM core_changes WHERE plan_id = core_plans.id)`, formatTime(now)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE core_changes SET private_output_ct = NULL, private_output_at = NULL
			 WHERE private_output_at IS NOT NULL AND private_output_at <= ?`,
			formatTime(now.Add(-PrivateOutputTTL))); err != nil {
			return err
		}
		if err := e.eraseExpired(ctx, tx, now); err != nil {
			return err
		}
		if e.cfg.Side == core.SideController {
			if err := purgeStepValues(ctx, tx); err != nil {
				return err
			}
		}
		return purgeEffectSecrets(ctx, tx, now)
	})
	if err != nil {
		return fmt.Errorf("lifecycle: purge plans: %w", err)
	}
	return nil
}

// eraseExpired reseals, without its secret:"erase" fields, the input of
// every expired plan whose change has not ended and that no mechanism
// holds. A change that ended already lost its whole sealed input; a held
// change (an apply, a task, an undo, a repair) may still read the fields.
func (e *Engine) eraseExpired(ctx context.Context, tx *sql.Tx, now time.Time) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT p.id, p.action, p.version, p.input_ct FROM core_plans p JOIN core_changes c ON c.plan_id = p.id
		 WHERE p.expires_at <= ? AND p.input_ct IS NOT NULL AND c.recovery_owner = ''`, formatTime(now))
	if err != nil {
		return err
	}
	type sealedPlan struct {
		id  string
		ref core.ActionRef
		ct  []byte
	}
	var plans []sealedPlan
	for rows.Next() {
		var p sealedPlan
		if err := rows.Scan(&p.id, &p.ref.Name, &p.ref.Version, &p.ct); err != nil {
			_ = rows.Close()
			return err
		}
		plans = append(plans, p)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, p := range plans {
		def, ok := e.cfg.Registry.Action(p.ref)
		if !ok || !hasEraseField(def.InputType, map[reflect.Type]bool{}) {
			continue
		}
		// A plan whose input cannot be read is left for its change's own
		// end; it must not stop the purge of every other plan.
		input, err := e.cfg.Base.Sealer.Open(planInputAD(p.id), p.ct)
		if err != nil {
			e.cfg.Base.Log.Error("lifecycle: open an expired plan's input to erase it", "plan", p.id, "error", err)
			continue
		}
		kept, changed, err := eraseFields(def.InputType, input)
		if err != nil {
			e.cfg.Base.Log.Error("lifecycle: erase an expired plan's input", "plan", p.id, "error", err)
			continue
		}
		if !changed {
			continue
		}
		sealed, err := e.cfg.Base.Sealer.Seal(planInputAD(p.id), kept)
		if err != nil {
			e.cfg.Base.Log.Error("lifecycle: reseal an expired plan's erased input", "plan", p.id, "error", err)
			continue
		}
		if _, err := tx.ExecContext(ctx, "UPDATE core_plans SET input_ct = ? WHERE id = ?", sealed, p.id); err != nil {
			return err
		}
	}
	return nil
}

// hasEraseField reports whether t, or a type it contains, has a field
// tagged secret:"erase".
func hasEraseField(t reflect.Type, seen map[reflect.Type]bool) bool {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || seen[t] {
		return false
	}
	seen[t] = true
	for i := range t.NumField() {
		f := t.Field(i)
		if f.Tag.Get("secret") == core.SecretTagErase || hasEraseField(f.Type, seen) {
			return true
		}
	}
	return false
}

// eraseFields removes every secret:"erase" field of t from raw, a JSON
// value of t, and reports whether it removed any.
func eraseFields(t reflect.Type, raw json.RawMessage) (json.RawMessage, bool, error) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return raw, false, nil
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, false, err
		}
		changed := false
		for i, it := range items {
			v, c, err := eraseFields(t.Elem(), it)
			if err != nil {
				return nil, false, err
			}
			items[i], changed = v, changed || c
		}
		if !changed {
			return raw, false, nil
		}
		out, err := json.Marshal(items)
		return out, true, err
	case reflect.Map:
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, false, err
		}
		changed := false
		for k, v := range m {
			nv, c, err := eraseFields(t.Elem(), v)
			if err != nil {
				return nil, false, err
			}
			m[k], changed = nv, changed || c
		}
		if !changed {
			return raw, false, nil
		}
		out, err := json.Marshal(m)
		return out, true, err
	case reflect.Struct:
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, false, err
		}
		changed, err := eraseStruct(t, m)
		if err != nil || !changed {
			return raw, false, err
		}
		out, err := json.Marshal(m)
		return out, true, err
	}
	return raw, false, nil
}

// eraseStruct removes t's erase fields from m, the members of one JSON
// object; an embedded struct without a JSON name shares the object.
func eraseStruct(t reflect.Type, m map[string]json.RawMessage) (bool, error) {
	changed := false
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" || (!f.IsExported() && !f.Anonymous) {
			continue
		}
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		if f.Anonymous && name == "" && ft.Kind() == reflect.Struct {
			c, err := eraseStruct(ft, m)
			if err != nil {
				return false, err
			}
			changed = changed || c
			continue
		}
		if name == "" {
			name = f.Name
		}
		v, ok := m[name]
		if !ok {
			continue
		}
		if f.Tag.Get("secret") == core.SecretTagErase {
			delete(m, name)
			changed = true
			continue
		}
		nv, c, err := eraseFields(f.Type, v)
		if err != nil {
			return false, err
		}
		m[name], changed = nv, changed || c
	}
	return changed, nil
}

func purgeStepValues(ctx context.Context, tx *sql.Tx) error {
	ended, err := json.Marshal(sealedInputDoneStates)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE core_composite_steps SET input_ct = NULL, output_ct = NULL
		WHERE (input_ct IS NOT NULL OR output_ct IS NOT NULL)
		AND change_id IN (SELECT id FROM core_changes WHERE state IN (SELECT value FROM json_each(?)))`, string(ended))
	return err
}

// purgeEffectSecrets clears the sealed secret of every made effect whose
// change can no longer be undone because a later change took one of its
// lock keys (spec 1.2). A secret exists only for an inverse, so it has no
// use once the undo window has closed. The window then stays closed: the undo
// of the later change would open it again, for an inverse without its secret.
// But a composite undoes a step only after the later steps that took its key, so
// the window of a step may open again. A step keeps its secret for as long as a
// private output is kept, unless its composite says before that it has ended.
func purgeEffectSecrets(ctx context.Context, tx *sql.Tx, now time.Time) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT DISTINCT e.change_id FROM core_effects e JOIN core_changes c ON c.id = e.change_id
		 WHERE e.state = ? AND e.secret_ct IS NOT NULL AND (coalesce(c.parent_change_id, '') = '' OR c.updated_at <= ?)`,
		string(core.EffectMade), formatTime(now.Add(-PrivateOutputTTL)))
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, id := range ids {
		key, err := windowOpen(ctx, tx, id)
		if err != nil {
			return err
		}
		if key == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, "UPDATE core_effects SET secret_ct = NULL WHERE change_id = ? AND state = ?",
			id, string(core.EffectMade)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE core_changes SET lock_epochs =
			(SELECT json_group_object(key, -1) FROM json_each(core_changes.lock_epochs))
			WHERE id = ? AND coalesce(parent_change_id, '') = ''`, id); err != nil {
			return err
		}
	}
	return nil
}
