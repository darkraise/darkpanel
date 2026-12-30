package lifecycle

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// undoComposite undoes a completed top-level composite whose action sets
// CompositeUndo: the unwind's start check runs over every step first, and a
// child that is blocked, or whose undo window a later change closed, refuses
// the undo and leaves the composite completed.
// Otherwise one transaction takes the composite's lock again, turns the
// direction to unwind from the last step and moves the change to undoing,
// and the runner undoes the children newest first, ending reverted or
// needs_repair as an unwind does. ok is false for any other change, which
// Undo then answers as before.
func (e *Engine) undoComposite(ctx context.Context, p core.Principal, id string, call *core.CallContext) (core.ChangeView, bool, error) {
	if call != nil {
		return core.ChangeView{}, false, nil
	}
	composite, err := e.isComposite(ctx, id)
	if err != nil || !composite {
		return core.ChangeView{}, err != nil, err
	}
	ctx = context.WithoutCancel(ctx)
	unlock := e.compositeLock(id)
	defer unlock()
	c, steps, err := loadComposite(ctx, e.cfg.Base.DB.Read(), id)
	if err != nil {
		return core.ChangeView{}, true, err
	}
	def, err := e.compositeDef(c)
	if err != nil {
		return core.ChangeView{}, true, err
	}
	if !def.Spec.CompositeUndo {
		return core.ChangeView{}, false, nil
	}
	switch c.State {
	case core.StateReverted:
		v, err := e.Change(ctx, id)
		return v, true, err
	case core.StateCompleted:
	default:
		return core.ChangeView{}, true, errcode.New(errcode.ChangeNotPending,
			fmt.Sprintf("change %s is %s; only a completed composite is undone", id, c.State))
	}
	block, why, _, err := e.unwindBlocker(ctx, c, steps, len(steps)-1)
	if err != nil {
		return core.ChangeView{}, true, err
	}
	if block != nil {
		return core.ChangeView{}, true, e.undoBlocked(ctx, *block, why)
	}
	if err := e.windowsOpen(ctx, steps); err != nil {
		return core.ChangeView{}, true, err
	}
	err = e.cfg.Base.DB.Write(ctx, func(tx *sql.Tx) error {
		if err := uninstallingErr(ctx, tx); err != nil {
			return err
		}
		if _, err := e.takeLocks(ctx, tx, id, def.Spec.LockKeys, false); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE core_composites SET direction = ?, cursor = ? WHERE change_id = ?",
			dirUnwind, len(steps)-1, id); err != nil {
			return err
		}
		now := e.cfg.Base.Clock.Now()
		res, err := tx.ExecContext(ctx,
			"UPDATE core_changes SET state = ?, recovery_owner = ?, updated_at = ? WHERE id = ? AND state = ? AND recovery_owner = ''",
			core.StateUndoing, core.OwnerComposite, formatTime(now), id, core.StateCompleted)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			if err == nil {
				err = errcode.New(errcode.ChangeNotPending, fmt.Sprintf("composite %s is no longer completed", id))
			}
			return err
		}
		return e.journalChange(ctx, tx, now, id, p, phaseUndo, resultOK, "", nil)
	})
	var coded *errcode.Error
	switch {
	case errors.As(err, &coded):
		return core.ChangeView{}, true, err
	case err != nil:
		return core.ChangeView{}, true, fmt.Errorf("lifecycle: undo composite %s: %w", id, err)
	}
	e.goRun(func() { e.runComposite(id, nil) })
	v, err := e.Change(ctx, id)
	return v, true, err
}

// windowsOpen refuses the undo of a composite one of whose children can no
// longer be undone, since a change from outside took one of its lock keys: the
// unwind would stop there, with the steps after it undone and the composite's
// lock held. The steps after it may have taken the key too, and give it back as
// they are undone.
func (e *Engine) windowsOpen(ctx context.Context, steps []stepRow) error {
	kids, err := e.kids()
	if err != nil {
		return err
	}
	type lock struct{ host, key string }
	own := map[lock]int64{} // how often the later steps took it
	for _, s := range slices.Backward(steps) {
		if s.PlanID == "" || e.isReadStep(s) {
			continue
		}
		lk, err := lookupChild(ctx, kids, s)
		if err != nil {
			return err
		}
		for _, key := range slices.Sorted(maps.Keys(lk.TakenSince)) {
			if lk.TakenSince[key] != own[lock{s.Host, key}] {
				return errcode.New(errcode.UndoConflict, stepFailure(s, "lock "+key+" was taken by a later change").Message)
			}
			own[lock{s.Host, key}]++
		}
	}
	return nil
}

// undoBlocked is the refusal of an undo whose start check stopped at step
// s: change_busy while its child is owned, needs_repair otherwise.
func (e *Engine) undoBlocked(ctx context.Context, s stepRow, why *core.ChangeError) error {
	code := errcode.NeedsRepair
	if kids, err := e.kids(); err == nil {
		if lk, err := lookupChild(ctx, kids, s); err == nil && lk.Owner != "" {
			code = errcode.ChangeBusy
		}
	}
	return errcode.New(code, why.Message)
}
