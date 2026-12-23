package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

var _ core.DispatcherChangeOps = (*Dispatcher)(nil)

// changeSide returns where ch lives: nil for the controller engine, else the
// client of its host. It looks for the owner of that id again: unless
// core_change_index has it, that is what the hosts say, and one that claimed the
// change when ch was looked at can be silent now, so that another is found. A
// change of another host or action than ch is change.ambiguous, as nobody
// checked whether the caller may act on that one.
func (d *Dispatcher) changeSide(ctx context.Context, ch core.ChangeRef) (core.AgentClient, error) {
	v, err := d.cfg.Engine.Change(ctx, ch.ID)
	now := v.Ref()
	if isChangeNotFound(err) {
		now, err = d.owner(ctx, ch.ID)
	}
	switch {
	case err != nil:
		return nil, err
	case now != ch:
		d.cfg.Log.Warn("dispatch: a change is another's than when it was looked at; one host lies, or is a copy of another", "change", ch.ID,
			"then", ch.HostID+" "+ch.Action.String(), "now", now.HostID+" "+now.Action.String())
		return nil, errcode.New(errcode.ChangeAmbiguous, fmt.Sprintf(
			"change %s is not the one that this request was allowed for: another host has it now; the controller's log names both", ch.ID))
	case ch.HostID == "":
		return nil, nil
	}
	return d.cfg.Hosts.Agent(ctx, ch.HostID)
}

// changeSideInWindow is changeSide for undo, repair and resolve: an agent
// change is refused with host.version_unsupported while its agent is outside
// the support window, unless its action is a core.update action, as plan and
// apply are. Module enablement is not checked: disabling a module must not
// strand a pending or failed change.
func (d *Dispatcher) changeSideInWindow(ctx context.Context, ch core.ChangeRef) (core.AgentClient, error) {
	c, err := d.changeSide(ctx, ch)
	if err != nil || c == nil {
		return nil, err
	}
	return c, d.inWindow(ch.HostID, ch.Action.Name)
}

// Undo undoes a change where it lives, then ingests its host's journal. The
// operator's undo carries no call context; only a composite's unwind does.
func (d *Dispatcher) Undo(ctx context.Context, p core.Principal, ch core.ChangeRef) (core.ChangeView, error) {
	if err := d.admitMutation(ctx); err != nil {
		return core.ChangeView{}, err
	}
	c, err := d.changeSideInWindow(ctx, ch)
	if err != nil {
		return core.ChangeView{}, err
	}
	if c == nil {
		return d.cfg.Engine.Undo(ctx, p, ch.ID, nil)
	}
	v, err := c.Undo(ctx, p, ch.ID, nil)
	if err != nil {
		return v, err
	}
	d.ingest(ctx, ch.HostID)
	return checkChange(v, ch.HostID, ch.ID)
}

// Repair repairs a change where it lives (spec 1.3). A plan it answers is
// indexed with the change it repairs, so the client applies it through the
// ordinary apply route. A step of a composite being released is refused:
// the release decides that step.
func (d *Dispatcher) Repair(ctx context.Context, p core.Principal, ch core.ChangeRef, req core.RepairRequest) (core.RepairResult, error) {
	if err := d.admitMutation(ctx); err != nil {
		return core.RepairResult{}, err
	}
	if err := d.refuseReleasingParent(ctx, ch.ID); err != nil {
		return core.RepairResult{}, err
	}
	c, err := d.changeSideInWindow(ctx, ch)
	if err != nil {
		return core.RepairResult{}, err
	}
	var res core.RepairResult
	if c == nil {
		res, err = d.cfg.Engine.Repair(ctx, p, ch.ID, req)
	} else {
		res, err = c.Repair(ctx, p, ch.ID, req)
	}
	if err != nil {
		return core.RepairResult{}, err
	}
	switch {
	case res.Change != nil && res.Plan == nil:
		if c == nil {
			return res, nil
		}
		d.ingest(ctx, ch.HostID)
		v, err := checkChange(*res.Change, ch.HostID, ch.ID)
		if err != nil {
			return core.RepairResult{}, err
		}
		res.Change = &v
		return res, nil
	case res.Plan != nil && res.Change == nil:
		if res.Plan.HostID != ch.HostID {
			return core.RepairResult{}, fmt.Errorf("dispatch: repair of change %s on %q answered with a plan on %q",
				ch.ID, ch.HostID, res.Plan.HostID)
		}
		if err := d.rememberRepair(ctx, ch.HostID, *res.Plan, ch.ID); err != nil {
			return core.RepairResult{}, err
		}
		return res, nil
	}
	return core.RepairResult{}, fmt.Errorf("dispatch: repair of change %s answered neither a change nor a plan, or both", ch.ID)
}

// Release gives up a change where it lives, then ingests its host's journal.
func (d *Dispatcher) Release(ctx context.Context, p core.Principal, ch core.ChangeRef, reason string) (core.ReleaseResult, error) {
	if err := d.admitMutation(ctx); err != nil {
		return core.ReleaseResult{}, err
	}
	c, err := d.changeSide(ctx, ch)
	if err != nil {
		return core.ReleaseResult{}, err
	}
	if c == nil {
		return d.cfg.Engine.Release(ctx, p, ch.ID, reason, nil)
	}
	res, err := c.Release(ctx, p, ch.ID, reason, nil)
	if err != nil {
		return core.ReleaseResult{}, err
	}
	d.ingest(ctx, ch.HostID)
	if res.Change, err = checkChange(res.Change, ch.HostID, ch.ID); err != nil {
		return core.ReleaseResult{}, err
	}
	return res, nil
}

// Effects lists a change's effects where it lives.
func (d *Dispatcher) Effects(ctx context.Context, p core.Principal, ch core.ChangeRef) ([]core.EffectView, error) {
	c, err := d.changeSide(ctx, ch)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return d.cfg.Engine.Effects(ctx, ch.ID)
	}
	return c.Effects(ctx, p, ch.ID)
}

// Observe reads one effect's resource where its change lives.
func (d *Dispatcher) Observe(ctx context.Context, p core.Principal, ch core.ChangeRef, seq int) (core.ObserveResult, error) {
	c, err := d.changeSide(ctx, ch)
	if err != nil {
		return core.ObserveResult{}, err
	}
	if c == nil {
		return d.cfg.Engine.Observe(ctx, p, ch.ID, seq)
	}
	return c.Observe(ctx, p, ch.ID, seq)
}

// Resolve resolves an effect where its change lives, then ingests its
// host's journal.
func (d *Dispatcher) Resolve(ctx context.Context, p core.Principal, ch core.ChangeRef, seq int, req core.ResolveRequest) (core.EffectView, error) {
	if err := d.admitMutation(ctx); err != nil {
		return core.EffectView{}, err
	}
	c, err := d.changeSideInWindow(ctx, ch)
	if err != nil {
		return core.EffectView{}, err
	}
	if c == nil {
		return d.cfg.Engine.Resolve(ctx, p, ch.ID, seq, req)
	}
	v, err := c.Resolve(ctx, p, ch.ID, seq, req)
	if err != nil {
		return v, err
	}
	d.ingest(ctx, ch.HostID)
	return v, nil
}

// Steps lists a composite's steps. Composites run on the controller, so an
// agent change has none.
func (d *Dispatcher) Steps(ctx context.Context, _ core.Principal, ch core.ChangeRef) ([]core.StepView, error) {
	c, err := d.changeSide(ctx, ch)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return d.cfg.Engine.Steps(ctx, ch.ID)
	}
	return []core.StepView{}, nil
}

// refuseReleasingParent answers core.change_busy when changeID is the child
// of a composite being released.
func (d *Dispatcher) refuseReleasingParent(ctx context.Context, changeID string) error {
	var parent string
	err := d.cfg.DB.Read().QueryRowContext(ctx, `SELECT s.change_id FROM core_composite_steps s
		JOIN core_changes c ON c.id = s.change_id
		WHERE s.child_change_id = ? AND c.state = ? LIMIT 1`, changeID, core.StateReleasing).Scan(&parent)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("dispatch: read composite steps: %w", err)
	}
	return errcode.New(errcode.ChangeBusy,
		fmt.Sprintf("change %s is a step of composite %s, which is being released", changeID, parent))
}

// refuseReleasingRepair refuses the apply of a repair plan whose target is a
// step of a composite being released. planFor has checked the plan's row.
func (d *Dispatcher) refuseReleasingRepair(ctx context.Context, planID string) error {
	var repairs sql.NullString
	if err := d.cfg.DB.Read().QueryRowContext(ctx,
		"SELECT repairs FROM core_plan_index WHERE plan_id = ?", planID).Scan(&repairs); err != nil {
		return fmt.Errorf("dispatch: read plan index: %w", err)
	}
	if !repairs.Valid {
		return nil
	}
	return d.refuseReleasingParent(ctx, repairs.String)
}

// rememberRepair indexes a repair plan as remember indexes any plan, with the
// change it repairs.
func (d *Dispatcher) rememberRepair(ctx context.Context, hostID string, v core.PlanView, target string) error {
	return d.remember(ctx, hostID, core.ActionRef{Name: v.Action, Version: v.Version}, v, target, nil)
}
