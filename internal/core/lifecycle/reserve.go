package lifecycle

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// ReserveAll is the lock key of an operation that excludes every keyed change:
// while a row with this key exists, no change of another owner can take any
// lock (ADR 0012). A change whose action declares no lock keys takes no lock
// and is not stopped, so an action that must not run during an update has to
// declare a key; core.NewRegistry enforces that for revertible agent actions,
// which could otherwise stay unconfirmed across an update's restart.
const ReserveAll = "*"

// ReservationOwner is the lock owner of an update operation. No change id
// starts with "op:", so a sweep of reservations never touches a change's lock.
func ReservationOwner(operationID string) string { return opOwner + operationID }

const (
	// opOwner begins the lock owner of an update operation.
	opOwner = "op:"
	// runOwner begins the lock owner of a backup run (HoldLockKey).
	runOwner = "backup-run:"
)

// rowQuerier is a *sql.DB or a *sql.Tx.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Reserve gives key to owner in a write transaction of its own, so it must
// not run inside another Write. It succeeds without change when owner already
// holds key and nothing else is locked. It fails with update.in_progress
// while another owner holds ReserveAll, with lock.held while every lock is
// held by a backup run or a change that ends by itself, and with
// update.unconfirmed_changes, naming the first other lock, its owner and that
// owner's state, while any other lock is held or a revertible change is
// applying or pending. While the uninstall barrier is set it fails with
// core.uninstalling before any other check.
func Reserve(ctx context.Context, db *store.DB, key, owner string) error {
	err := db.Write(ctx, func(tx *sql.Tx) error {
		if err := uninstallingErr(ctx, tx); err != nil {
			return err
		}
		var holder string
		err := tx.QueryRowContext(ctx,
			"SELECT owner FROM core_locks WHERE key = ? AND owner <> ?", ReserveAll, owner).Scan(&holder)
		switch {
		case err == nil:
			return errcode.New(errcode.UpdateInProgress, fmt.Sprintf("update operation %s is in progress", holder))
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		var others, mine int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FILTER (WHERE NOT (key = ? AND owner = ?)), count(*) FILTER (WHERE key = ? AND owner = ?)
			 FROM core_locks`, key, owner, key, owner).Scan(&others, &mine); err != nil {
			return err
		}
		switch {
		case others > 0:
			return heldErr(ctx, tx, key, owner)
		case mine > 0:
			return nil
		}
		var unconfirmed int
		if err := tx.QueryRowContext(ctx,
			"SELECT count(*) FROM core_changes WHERE class = ? AND state IN (?, ?)",
			string(core.ClassRevertible), core.StateApplying, core.StatePending).Scan(&unconfirmed); err != nil {
			return err
		}
		if unconfirmed > 0 {
			return errcode.New(errcode.UpdateUnconfirmedChanges,
				"a revertible change is not confirmed yet; confirm or revert it first")
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO core_locks (key, owner) VALUES (?, ?)", key, owner)
		return err
	})
	var coded *errcode.Error
	switch {
	case errors.As(err, &coded):
		return err
	case err != nil:
		return fmt.Errorf("lifecycle: reserve %s for %s: %w", key, owner, err)
	}
	return nil
}

// HeldForNow fails with lock.held, as Reserve does, while every lock held is
// one that is given up without a person. An update's plan asks it, since
// every refused Reserve is a failed change in the host's history and a
// backup run or a restore can take hours.
func HeldForNow(ctx context.Context, db *store.DB) error {
	err := heldErr(ctx, db.Read(), "", "")
	var coded *errcode.Error
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case !errors.As(err, &coded):
		return fmt.Errorf("lifecycle: read the held locks: %w", err)
	case coded.Code != errcode.LockHeld:
		return nil
	}
	return err
}

// heldErr is Reserve's refusal while another owner than owner of key holds a
// lock (1.3, locks across restarts and updates). A backup run gives its locks
// up by itself, and so does a change that is applying, undoing or recovering,
// unless it is a revertible one, which somebody has to confirm: when only
// those hold one the refusal is lock.held, which a rollout waits out. Else it
// names the first other lock, by key, with its owner and that change's state.
func heldErr(ctx context.Context, q rowQuerier, key, owner string) error {
	var held, holder, action, state string
	var passes bool
	err := q.QueryRowContext(ctx,
		`SELECT l.key, l.owner, coalesce(c.action, ''), coalesce(c.state, ''),
		 l.owner LIKE ? OR coalesce(c.class <> ? AND c.state IN (?, ?, ?), 0) AS passes
		 FROM core_locks l LEFT JOIN core_changes c ON c.id = l.owner
		 WHERE NOT (l.key = ? AND l.owner = ?) ORDER BY passes, l.key, l.owner LIMIT 1`,
		runOwner+"%", string(core.ClassRevertible), core.StateApplying, core.StateUndoing, core.StateRecovering, key, owner).
		Scan(&held, &holder, &action, &state, &passes)
	if err != nil {
		return err
	}
	code := errcode.UpdateUnconfirmedChanges
	if passes {
		code = errcode.LockHeld
	}
	return errcode.New(code, Holder{Owner: holder, Action: action, State: state}.holds(held))
}

// lockHeld is the refusal of a change that needs key while owner has it.
func (e *Engine) lockHeld(ctx context.Context, q rowQuerier, key, owner string) error {
	v, err := scanChange(q.QueryRowContext(ctx, "SELECT "+changeColumns+" FROM core_changes WHERE id = ?", owner))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return errcode.New(errcode.LockHeld, Holder{Owner: owner}.holds(key))
	case err != nil:
		return fmt.Errorf("lifecycle: read the holder of lock %s: %w", key, err)
	}
	who := "another change"
	// The network shows neither one of an unknown action nor a break-glass one.
	if def, err := e.action(v.Ref().Action); err == nil && !def.Spec.BreakGlass {
		who = v.Action
		if !def.Spec.AdminRecord && v.Object != "" {
			who += " of " + v.Object
		}
		who += " (change " + v.ID + ")"
	}
	return errcode.New(errcode.LockHeld, holding(who, v.State, key))
}

// Holder is who holds a lock on a host: a change that has not ended, with its
// action and state, or, without them, a backup run or an update operation.
type Holder struct{ Owner, Action, State string }

func (h Holder) String() string {
	if run, ok := strings.CutPrefix(h.Owner, runOwner); ok {
		return "backup run " + run
	}
	if op, ok := strings.CutPrefix(h.Owner, opOwner); ok {
		return "update operation " + op
	}
	return fmt.Sprintf("%s (%s, %s)", h.Owner, h.Action, h.State)
}

// holds says that h runs and has the lock key, and what frees it.
func (h Holder) holds(key string) string {
	who := h.String()
	if h.Action != "" {
		who = fmt.Sprintf("%s (change %s)", h.Action, h.Owner)
	} else if !strings.Contains(h.Owner, ":") {
		who = "change " + h.Owner
	}
	return holding(who, h.State, key)
}

func holding(who, state, key string) string {
	switch state {
	case core.StatePending, core.StateAwaitingConfirmation:
		return fmt.Sprintf("%s waits for its confirmation and holds the lock %s; confirm or revert it, then try again", who, key)
	case core.StateNeedsRepair:
		return fmt.Sprintf("%s needs repair and holds the lock %s; repair or release it, then try again", who, key)
	}
	return fmt.Sprintf("%s is still running and holds the lock %s; try again when it has ended", who, key)
}

// Holders lists every holder but owner, by id: all that has not finished on a
// host, or, given prefixes, what holds a key that begins with one. Each action
// that changes a host has a lock key, and its change keeps the locks in every
// state it can still leave.
func Holders(ctx context.Context, db *store.DB, owner string, prefixes ...string) ([]Holder, error) {
	query := `SELECT DISTINCT l.owner, coalesce(c.action, ''), coalesce(c.state, '')
		FROM core_locks l LEFT JOIN core_changes c ON c.id = l.owner WHERE l.owner <> ?`
	args := []any{owner}
	if len(prefixes) > 0 {
		query += " AND (" + strings.TrimSuffix(strings.Repeat("instr(l.key, ?) = 1 OR ", len(prefixes)), " OR ") + ")"
		for _, p := range prefixes {
			args = append(args, p)
		}
	}
	rows, err := db.Read().QueryContext(ctx, query+" ORDER BY l.owner", args...)
	if err != nil {
		return nil, fmt.Errorf("lifecycle: read who holds a lock: %w", err)
	}
	var out []Holder
	for rows.Next() {
		var h Holder
		if err := rows.Scan(&h.Owner, &h.Action, &h.State); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("lifecycle: read who holds a lock: %w", err)
		}
		out = append(out, h)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("lifecycle: read who holds a lock: %w", err)
	}
	return out, nil
}

// Release deletes every lock row of owner.
func Release(ctx context.Context, db *store.DB, owner string) error {
	err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM core_locks WHERE owner = ?", owner)
		return err
	})
	if err != nil {
		return fmt.Errorf("lifecycle: release the locks of %s: %w", owner, err)
	}
	return nil
}

// notReserved fails with lock.held, naming key, when an owner other than
// owner holds ReserveAll.
func notReserved(ctx context.Context, q rowQuerier, owner, key string) error {
	var holder string
	err := q.QueryRowContext(ctx,
		"SELECT owner FROM core_locks WHERE key = ? AND owner <> ?", ReserveAll, owner).Scan(&holder)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("lifecycle: read lock %s: %w", ReserveAll, err)
	}
	return errcode.New(errcode.LockHeld,
		fmt.Sprintf("%s is still running and holds every lock, %s too; try again when it has ended", Holder{Owner: holder}, key))
}
