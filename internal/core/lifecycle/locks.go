package lifecycle

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// computedKeys returns the lock keys def computes from its canonical input
// with LockKeysFor, joined with resolved, the keys its Plan resolved from
// host state, sorted and without repeats. A key outside the action's
// LockKeyPrefixes fails the plan with an internal error naming it: the
// module computes keys its declaration does not allow. So does an empty
// set for an action without static keys, which would take no lock, and so
// would run beside an update's reservation.
func (e *Engine) computedKeys(def core.ActionDef, canonical json.RawMessage, resolved []string) ([]string, error) {
	keys := slices.Clone(resolved)
	if def.Spec.LockKeysFor != nil {
		var computed []string
		err := e.protect(def.Ref(), "LockKeysFor", func() error {
			var err error
			computed, err = def.Spec.LockKeysFor(canonical)
			return err
		})
		if err != nil {
			return nil, err
		}
		keys = append(keys, computed...)
	}
	for _, key := range keys {
		if !underPrefix(key, def.Spec.LockKeyPrefixes) {
			return nil, errcode.New(errcode.Internal, fmt.Sprintf(
				"%s computed the lock key %q, which starts with none of its lock key prefixes %q", def.Ref(), key,
				def.Spec.LockKeyPrefixes))
		}
	}
	if len(keys) == 0 && len(def.Spec.LockKeys) == 0 && def.Spec.LockKeysFor != nil {
		return nil, errcode.New(errcode.Internal, fmt.Sprintf("%s computed no lock key and declares no static one", def.Ref()))
	}
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

// underPrefix reports whether key is one of prefixes followed by at least
// one more byte.
func underPrefix(key string, prefixes []string) bool {
	return slices.ContainsFunc(prefixes, func(p string) bool { return len(key) > len(p) && strings.HasPrefix(key, p) })
}

// lockKeysColumn is the lock_keys value of computed keys: a JSON array, or
// NULL when there are none.
func lockKeysColumn(keys []string) (any, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(keys)
	if err != nil {
		return nil, fmt.Errorf("lifecycle: encode lock keys: %w", err)
	}
	return string(b), nil
}

// readLockKeys decodes a lock_keys value; NULL, which a plan or change
// recorded before the column existed also reads as, is no key.
func readLockKeys(raw sql.NullString) ([]string, error) {
	if !raw.Valid {
		return nil, nil
	}
	var keys []string
	if err := json.Unmarshal([]byte(raw.String), &keys); err != nil {
		return nil, fmt.Errorf("lifecycle: read lock keys: %w", err)
	}
	return keys, nil
}

// changeLockKeys returns the computed lock keys changeID's intent stored.
func changeLockKeys(ctx context.Context, q queryer, changeID string) ([]string, error) {
	var raw sql.NullString
	if err := q.QueryRowContext(ctx, "SELECT lock_keys FROM core_changes WHERE id = ?", changeID).Scan(&raw); err != nil {
		return nil, fmt.Errorf("lifecycle: read lock keys of %s: %w", changeID, err)
	}
	return readLockKeys(raw)
}

// ChangeLockKeys returns the computed lock keys stored with change
// changeID, sorted: what its action's LockKeysFor and its plan's
// PlanOutcome.LockKeys gave. An action whose Plan resolved keys from host
// state compares them with the state its Apply or Task finds.
func ChangeLockKeys(ctx context.Context, db *store.DB, changeID string) ([]string, error) {
	return changeLockKeys(ctx, db.Read(), changeID)
}

// lockSet is the keys a change takes: its action's static keys and the
// computed keys stored with its plan, sorted and without repeats.
func lockSet(static, stored []string) []string {
	keys := append(slices.Clone(static), stored...)
	slices.Sort(keys)
	return slices.Compact(keys)
}

// HoldLockKey gives key to owner, a holder that is not a change, such as a
// backup run (backup-run:<slug>), in a write transaction of its own. It
// returns false and takes nothing while another owner holds key or an
// update operation holds every lock; it returns true when owner already
// holds key. A change needing a key owner holds answers lock.held until
// ReleaseLockOwner frees it.
func HoldLockKey(ctx context.Context, db *store.DB, key, owner string) (bool, error) {
	if key == "" || key == ReserveAll || owner == "" {
		return false, fmt.Errorf("lifecycle: hold lock key %q for %q: want a key other than %q and an owner", key, owner, ReserveAll)
	}
	var held bool
	err := db.Write(ctx, func(tx *sql.Tx) error {
		held = false
		var holder string
		err := tx.QueryRowContext(ctx,
			"SELECT owner FROM core_locks WHERE key = ? AND owner <> ?", ReserveAll, owner).Scan(&holder)
		switch {
		case err == nil:
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO core_locks (key, owner) VALUES (?, ?) ON CONFLICT (key) DO NOTHING", key, owner); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT owner FROM core_locks WHERE key = ?", key).Scan(&holder); err != nil {
			return err
		}
		held = holder == owner
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("lifecycle: hold lock key %s for %s: %w", key, owner, err)
	}
	return held, nil
}

// ReleaseLockOwner deletes every lock row of owner, as Release does; it is
// the counterpart of HoldLockKey.
func ReleaseLockOwner(ctx context.Context, db *store.DB, owner string) error {
	return Release(ctx, db, owner)
}

// lending picks the unfinished changes of an action: those applying, and
// those that an agent start took over while their tasks went on, which are
// recovering.
const lending = `SELECT id FROM core_changes WHERE action = ? AND state IN ('` + core.StateApplying + `', '` + core.StateRecovering + `')`

// BorrowLockKey is HoldLockKey for an owner that a change of action waits
// for before it changes anything: a key that such a change holds while it is
// unfinished goes to owner. The key is taken over, not shared, since a
// change's rows go when it ends, whoever still relies on them.
// ReturnLockKeys gives it back.
func BorrowLockKey(ctx context.Context, db *store.DB, key, owner, action string) (bool, error) {
	held, err := HoldLockKey(ctx, db, key, owner)
	if err != nil || held {
		return held, err
	}
	err = db.Write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE core_locks SET owner = ? WHERE key = ? AND owner IN (`+lending+`)`, owner, key, action)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		held = n > 0
		return err
	})
	if err != nil {
		return false, fmt.Errorf("lifecycle: borrow lock key %s for %s: %w", key, owner, err)
	}
	return held, nil
}

// ReturnLockKeys frees every lock row of owner, as ReleaseLockOwner does,
// but gives a key that an unfinished change of action took back to that
// change.
func ReturnLockKeys(ctx context.Context, db *store.DB, owner, action string) error {
	const lender = lending + ` AND EXISTS (SELECT 1 FROM json_each(lock_keys) WHERE value = core_locks.key)`
	err := db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE core_locks SET owner = (`+lender+`) WHERE owner = ? AND EXISTS (`+lender+`)`,
			action, owner, action); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM core_locks WHERE owner = ?", owner)
		return err
	})
	if err != nil {
		return fmt.Errorf("lifecycle: return the locks of %s: %w", owner, err)
	}
	return nil
}

// takeLocks gives every key to owner, or fails with lock.held when another
// owner has one or an update operation holds every lock. A key listed twice
// is taken once. With bump, which only a new change's intent sets, each
// key's epoch in core_lock_epochs goes up by one and the new epochs are
// returned, so the change can later tell whether a later change took one of
// its keys (spec 1.2, undo window). Without bump the result is nil.
func (e *Engine) takeLocks(ctx context.Context, tx *sql.Tx, owner string, keys []string, bump bool) (map[string]int64, error) {
	if len(keys) > 0 {
		if err := notReserved(ctx, tx, owner, keys[0]); err != nil {
			return nil, err
		}
	}
	var epochs map[string]int64
	if bump {
		epochs = map[string]int64{}
	}
	for _, key := range keys {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO core_locks (key, owner) VALUES (?, ?) ON CONFLICT (key) DO NOTHING", key, owner); err != nil {
			return nil, err
		}
		var held string
		if err := tx.QueryRowContext(ctx, "SELECT owner FROM core_locks WHERE key = ?", key).Scan(&held); err != nil {
			return nil, err
		}
		if held != owner {
			return nil, e.lockHeld(ctx, tx, key, held)
		}
		if _, seen := epochs[key]; !bump || seen {
			continue
		}
		var epoch int64
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO core_lock_epochs (key, epoch) VALUES (?, 1)
			 ON CONFLICT (key) DO UPDATE SET epoch = epoch + 1 RETURNING epoch`, key).Scan(&epoch); err != nil {
			return nil, err
		}
		epochs[key] = epoch
	}
	return epochs, nil
}

// recordedEpochs returns the epochs a change's intent recorded. A change
// recorded before epochs existed has none.
func recordedEpochs(ctx context.Context, q queryer, changeID string) (map[string]int64, error) {
	var raw sql.NullString
	err := q.QueryRowContext(ctx, "SELECT lock_epochs FROM core_changes WHERE id = ?", changeID).Scan(&raw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, errcode.New(errcode.ChangeNotFound, fmt.Sprintf("no change %s", changeID))
	case err != nil:
		return nil, fmt.Errorf("lifecycle: read lock epochs of %s: %w", changeID, err)
	}
	epochs := map[string]int64{}
	if raw.Valid {
		if err := json.Unmarshal([]byte(raw.String), &epochs); err != nil {
			return nil, fmt.Errorf("lifecycle: read lock epochs of %s: %w", changeID, err)
		}
	}
	return epochs, nil
}

// giveBackEpochs sets each key of changeID whose epoch is still the one the
// change recorded back to that value minus one: the change left nothing
// behind, so the change before it on that key becomes undoable again. Call it
// in the transaction that makes the change reverted, or failed with nothing
// left (nothingLeft).
func giveBackEpochs(ctx context.Context, tx *sql.Tx, changeID string) error {
	epochs, err := recordedEpochs(ctx, tx, changeID)
	if err != nil {
		return err
	}
	for key, epoch := range epochs {
		if _, err := tx.ExecContext(ctx,
			"UPDATE core_lock_epochs SET epoch = epoch - 1 WHERE key = ? AND epoch = ?", key, epoch); err != nil {
			return fmt.Errorf("lifecycle: give back lock epoch %s: %w", key, err)
		}
	}
	return nil
}

// endEpochs gives back the epochs of changeID, which left nothing behind, and
// forgets them: an undo of it that comes later, and finds nothing to do, would
// give back those that a change since took under the same number.
func endEpochs(ctx context.Context, tx *sql.Tx, changeID string) error {
	if err := giveBackEpochs(ctx, tx, changeID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE core_changes SET lock_epochs = NULL WHERE id = ?", changeID); err != nil {
		return fmt.Errorf("lifecycle: forget the lock epochs of %s: %w", changeID, err)
	}
	return nil
}

// takenSince counts, for each key changeID's intent recorded, how far its epoch
// moved since: by the later changes that took it, less those that gave theirs
// back.
func takenSince(ctx context.Context, q queryer, changeID string) (map[string]int64, error) {
	epochs, err := recordedEpochs(ctx, q, changeID)
	if err != nil {
		return nil, err
	}
	for key, epoch := range epochs {
		var cur int64
		err := q.QueryRowContext(ctx, "SELECT epoch FROM core_lock_epochs WHERE key = ?", key).Scan(&cur)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("lifecycle: read lock epoch %s: %w", key, err)
		}
		epochs[key] = cur - epoch
	}
	return epochs, nil
}

// windowOpen returns the first key, in key order, whose epoch moved since
// changeID's intent recorded it, or "" while every key still has its epoch:
// the change's undo window is open.
func windowOpen(ctx context.Context, q queryer, changeID string) (string, error) {
	since, err := takenSince(ctx, q, changeID)
	if err != nil {
		return "", err
	}
	for _, key := range slices.Sorted(maps.Keys(since)) {
		if since[key] != 0 {
			return key, nil
		}
	}
	return "", nil
}

// CloseUndoWindow closes the undo window of every change that took key so far,
// as a later change of key would, inside the caller's transaction. It is for a
// module that deletes for good what those changes made, whoever holds key: no
// undo has anything left to act on, and the next purge erases the secrets that
// the changes kept for one. One of them that needs repair, which would be its
// undo, can only be released then.
func CloseUndoWindow(ctx context.Context, tx *sql.Tx, key string) error {
	if _, err := tx.ExecContext(ctx, "UPDATE core_lock_epochs SET epoch = epoch + 1 WHERE key = ?", key); err != nil {
		return fmt.Errorf("lifecycle: close the undo window of %s: %w", key, err)
	}
	return nil
}

// KeepUndoWindow leaves the undo window of the changes before changeID open, as
// if it had not come. It is for a module whose change finds, while it applies,
// that there is nothing to do.
func KeepUndoWindow(ctx context.Context, db *store.DB, changeID string) error {
	err := db.Write(ctx, func(tx *sql.Tx) error { return endEpochs(ctx, tx, changeID) })
	if err != nil {
		return fmt.Errorf("lifecycle: keep the undo window before %s: %w", changeID, err)
	}
	return nil
}

// leftStates are the states of an effect that nothingLeft looks for, as SQL.
const leftStates = "'" + string(core.EffectIntended) + "', '" + string(core.EffectMade) + "', '" +
	string(core.EffectUndoing) + "', '" + string(core.EffectUnresolved) + "'"

// nothingLeft reports whether no effect is left that a change may still have
// made: none is intended, made, undoing or unresolved.
func nothingLeft(effects []core.Effect) bool {
	for _, eff := range effects {
		switch eff.State {
		case core.EffectIntended, core.EffectMade, core.EffectUndoing, core.EffectUnresolved:
			return false
		}
	}
	return true
}
