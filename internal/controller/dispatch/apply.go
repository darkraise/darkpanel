package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// Apply applies a plan this dispatcher made for exactly hostID and a. A plan
// id core_plan_index does not hold, and one made for another host, action or
// version, are plan.not_found (register row 69, obligation 1): the caller
// authorized a, so a plan of another action must not run. An agent apply also
// needs a's module to be usable on hostID; its change is recorded in
// core_change_index and the host's journal is ingested, and its call context
// carries the guard context now (spec 1.5). A successful agent apply retires
// the host's cached availability of a's module, so the next request asks the
// agent again. A returned view of another host, action or version is refused
// before it is recorded. A repair plan whose target is a step of a composite
// being released is core.change_busy. The action's Sent records that the plan
// was sent, and that it did nothing only when the answer is a refusal.
func (d *Dispatcher) Apply(ctx context.Context, p core.Principal, hostID string, a core.ActionRef, planID string, opts core.ApplyOptions) (core.ChangeView, error) {
	if err := d.admitMutation(ctx); err != nil {
		return core.ChangeView{}, err
	}
	def, err := d.action(a, hostID)
	if err != nil {
		return core.ChangeView{}, err
	}
	if err := d.planFor(ctx, planID, hostID, a); err != nil {
		return core.ChangeView{}, err
	}
	if err := d.refuseReleasingRepair(ctx, planID); err != nil {
		return core.ChangeView{}, err
	}
	if err := d.available(ctx, hostID, def); err != nil {
		return core.ChangeView{}, err
	}
	apply := func() (core.ChangeView, error) { return d.cfg.Engine.Apply(ctx, p, planID, opts) }
	if def.Spec.Side == core.SideAgent {
		c, err := d.agent(ctx, hostID, a.Name)
		if err != nil {
			return core.ChangeView{}, err
		}
		if err := d.negotiate(hostID, def, nil); err != nil {
			return core.ChangeView{}, err
		}
		agentOpts := d.withGuardRefresh(ctx, opts)
		apply = func() (core.ChangeView, error) { return c.Apply(ctx, p, planID, agentOpts) }
	}
	// Marked before the call: the change may be committed even when this
	// process stops before the call returns, and its plan must stay indexed
	// so a repeated apply returns that change.
	// Applies of one plan run one at a time: otherwise a failed apply that
	// claimed the flag could clear it after a concurrent apply of the same
	// plan committed (register row 90).
	v, err := func() (core.ChangeView, error) {
		unlock, err := d.plans.lock(ctx, planID)
		if err != nil {
			return core.ChangeView{}, errcode.Wrap(errcode.LockHeld, err, "plan "+planID+" is being applied by another request")
		}
		defer unlock()
		claimed, err := d.markApplied(ctx, planID, hostID, def)
		if err != nil {
			return core.ChangeView{}, err
		}
		v, err := apply()
		if v.ID != "" {
			if refused := checkApplied(v, hostID, a); refused != nil {
				return core.ChangeView{}, refused
			}
		}
		if claimed && v.ID == "" && noChange(err) {
			d.takeBack(context.WithoutCancel(ctx), planID, hostID, def)
		}
		return v, err
	}()
	if v.ID != "" && def.Spec.Side == core.SideAgent {
		d.index(ctx, hostID, v)
		d.ingest(ctx, hostID)
		if err == nil && applySucceeded(v) {
			d.avail.retire(availabilityKey{hostID, moduleOf(a.Name)})
		}
	}
	return v, err
}

// planFor refuses planID unless core_plan_index holds it for hostID and a.
func (d *Dispatcher) planFor(ctx context.Context, planID, hostID string, a core.ActionRef) error {
	var found bool
	err := d.cfg.DB.Read().QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM core_plan_index
		 WHERE plan_id = ? AND host_id = ? AND action = ? AND version = ?)`,
		planID, hostID, a.Name, a.Version).Scan(&found)
	switch {
	case err != nil:
		return fmt.Errorf("dispatch: read plan index: %w", err)
	case found:
		return nil
	}
	return noPlan(planID, hostID, a)
}

func noPlan(planID, hostID string, a core.ActionRef) error {
	detail := fmt.Sprintf("no plan %s for %s", planID, a)
	if hostID != "" {
		detail += " on host " + hostID
	}
	return errcode.New(errcode.PlanNotFound, detail)
}

// markApplied sets the applied flag of planID, runs the action's Sent and
// reports whether this call set the flag. Only that call may clear it again: a
// refused repeat of a plan that already has a change, such as another
// principal's, must leave it set. An applied plan is kept in core_plan_index;
// an unapplied one is deleted after its retention, which may pass after planFor
// saw it. The plan is refused then: its apply would leave no record.
func (d *Dispatcher) markApplied(ctx context.Context, planID, hostID string, def core.ActionDef) (bool, error) {
	var claimed bool
	err := d.cfg.DB.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "UPDATE core_plan_index SET applied = 1 WHERE plan_id = ? AND applied = 0", planID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if claimed = n == 1; !claimed {
			var held bool
			err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM core_plan_index WHERE plan_id = ?)", planID).Scan(&held)
			if err != nil || held {
				return err
			}
			return noPlan(planID, hostID, def.Ref())
		}
		if def.Spec.Sent == nil {
			return nil
		}
		return def.Spec.Sent(ctx, tx, hostID, planID, true)
	})
	var coded *errcode.Error
	switch {
	case errors.As(err, &coded):
		return false, err
	case err != nil:
		return false, fmt.Errorf("dispatch: mark plan %s: %w", planID, err)
	}
	return claimed, nil
}

// takeBack unmarks planID, which was refused, and records that it did nothing.
// A change that failed is no reason for that: only its host says that it did,
// and it can say otherwise to whoever asks next.
func (d *Dispatcher) takeBack(ctx context.Context, planID, hostID string, def core.ActionDef) {
	err := d.cfg.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE core_plan_index SET applied = 0 WHERE plan_id = ?", planID); err != nil {
			return err
		}
		if def.Spec.Sent == nil {
			return nil
		}
		return def.Spec.Sent(ctx, tx, hostID, planID, false)
	})
	if err != nil {
		d.cfg.Log.Error("dispatch: unmark plan", "plan", planID, "error", err)
	}
}

// checkApplied refuses the view of an apply that names another host, action
// or version than the apply was authorized for, as checkChange does for the
// other change calls.
func checkApplied(v core.ChangeView, hostID string, a core.ActionRef) error {
	if v.Action != a.Name || v.Version != a.Version {
		return fmt.Errorf("dispatch: apply of %s on host %s answered as change %s of %s/v%d",
			a, hostID, v.ID, v.Action, v.Version)
	}
	_, err := checkHost(v, hostID)
	return err
}

// noChange reports whether err is a refusal that was answered before any
// change was committed, so the plan may be unmarked. The engines answer a code
// only then: what a handler returns once its change is committed is recorded in
// the change. An error without a code keeps the plan marked, since a lost reply
// may follow a committed change, and so does a code that is no answer. So do
// these: three name a change, and plan.principal_mismatch is checked before the
// plan's change is looked up, so another principal's concurrent apply may hold
// one.
func noChange(err error) bool {
	var coded *errcode.Error
	if !errors.As(err, &coded) {
		return false
	}
	switch coded.Code {
	case errcode.PlanPrincipalMismatch, errcode.ChangeNotFound, errcode.ChangeNotPending, errcode.ChangeBusy:
		return false
	}
	return coded.Code.Answered()
}

// index records the host of an agent change, so Change, Confirm and Revert
// find it. The answer to an apply is the word of its host alone: a change that
// the audit log has from another enrolled host stays off the record, and find
// decides each time. A failure is logged, not returned: the change exists and
// its apply response may carry a secret output shown only once.
func (d *Dispatcher) index(ctx context.Context, hostID string, v core.ChangeView) {
	ctx = context.WithoutCancel(ctx)
	err := d.cfg.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO core_change_index (change_id, host_id, action, version, created_at)
			 SELECT ?, ?, ?, ?, ? WHERE NOT EXISTS (
			   SELECT 1 FROM core_audit a JOIN core_hosts h ON h.id = a.host_id
			   WHERE a.id >= ? AND a.change_id = ? AND a.host_id <> ? AND h.state = ?)
			 ON CONFLICT (change_id) DO NOTHING`,
			v.ID, hostID, v.Action, v.Version, v.CreatedAt.UTC().Format(timeFormat),
			dayBefore(v.ID), v.ID, hostID, core.HostEnrolled)
		return err
	})
	if err != nil {
		d.cfg.Log.Error("dispatch: index change", "change", v.ID, "host", hostID, "error", err)
	}
}

// ingest copies hostID's journal into the audit log now; the ingester's loop
// retries what fails here. The change it follows is done, so its caller waits
// for the copy no longer than hostAnswer or his own ctx; it goes on without him.
func (d *Dispatcher) ingest(ctx context.Context, hostID string) {
	if d.cfg.Ingest == nil {
		return
	}
	copied, done := context.WithTimeout(ctx, hostAnswer)
	go func() {
		defer done()
		if err := d.cfg.Ingest.IngestHost(context.WithoutCancel(ctx), hostID); err != nil {
			d.cfg.Log.Warn("dispatch: journal ingestion", "host", hostID, "error", err)
		}
	}()
	<-copied.Done()
}

// planLocks are per-plan locks of this process. One process is enough: the
// controller lock keeps the controller to one instance.
type planLocks struct {
	mu   sync.Mutex
	held map[string]*planLock
}

type planLock struct {
	slot  chan struct{} // holds a value while the plan is locked
	users int           // holders and waiters; guarded by planLocks.mu
}

// lock locks planID, waiting until it is free or ctx ends, and returns the
// function that unlocks it.
func (l *planLocks) lock(ctx context.Context, planID string) (func(), error) {
	l.mu.Lock()
	if l.held == nil {
		l.held = make(map[string]*planLock)
	}
	pl := l.held[planID]
	if pl == nil {
		pl = &planLock{slot: make(chan struct{}, 1)}
		l.held[planID] = pl
	}
	pl.users++
	l.mu.Unlock()
	release := func() {
		l.mu.Lock()
		if pl.users--; pl.users == 0 {
			delete(l.held, planID)
		}
		l.mu.Unlock()
	}
	select {
	case pl.slot <- struct{}{}:
		return func() {
			<-pl.slot
			release()
		}, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}
