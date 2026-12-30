package lifecycle

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// lockEpoch returns the stored epoch of key, 0 when it has none.
func (f *fixture) lockEpoch(key string) int64 {
	f.t.Helper()
	var epoch int64
	err := f.db.Read().QueryRow("SELECT epoch FROM core_lock_epochs WHERE key = ?", key).Scan(&epoch)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		f.t.Fatal(err)
	}
	return epoch
}

// lockRecorded returns the lock epochs change id recorded at its intent.
func (f *fixture) lockRecorded(id string) map[string]int64 {
	f.t.Helper()
	epochs, err := recordedEpochs(context.Background(), f.db.Read(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return epochs
}

func (f *fixture) lockWindow(id string) string {
	f.t.Helper()
	key, err := windowOpen(context.Background(), f.db.Read(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return key
}

// lockedChange stores a completed change id whose intent took keys, as
// begin's intent transaction takes them, and releases its locks.
func (f *fixture) lockedChange(id string, keys ...string) {
	f.t.Helper()
	ctx := context.Background()
	now := formatTime(f.clock.Now())
	err := f.db.Write(ctx, func(tx *sql.Tx) error {
		epochs, err := f.eng.takeLocks(ctx, tx, id, keys, true)
		if err != nil {
			return err
		}
		recorded, err := json.Marshal(epochs)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO core_plans (id, host_id, action, version, actor, input_hash, state_hash, diff_json,
			 guards_json, confirmation, created_at, expires_at) VALUES (?, '', 'fix.item.add', 1, '', '', '', '[]', '[]', '', ?, ?)`,
			"plan-"+id, now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO core_changes (id, plan_id, host_id, action, version, class, compensated_by, actor, state,
			 input_json, lock_epochs, created_at, updated_at)
			 VALUES (?, ?, '', 'fix.item.add', 1, 'compensable', '', '', 'completed', '{}', ?, ?, ?)`,
			id, "plan-"+id, string(recorded), now, now); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM core_locks WHERE owner = ?", id)
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func TestIntentBumpsLockEpochs(t *testing.T) {
	f := newFixture(t)
	first := f.apply(alice, f.plan(alice, refAdd, `{"name":"a","value":"1"}`).PlanID, core.ApplyOptions{})
	second := f.apply(alice, f.plan(alice, refAdd, `{"name":"b","value":"1"}`).PlanID, core.ApplyOptions{})
	if got := f.lockRecorded(first.ID); !reflect.DeepEqual(got, map[string]int64{"fix": 1}) {
		t.Errorf("first change recorded %v, want fix 1", got)
	}
	if got := f.lockRecorded(second.ID); !reflect.DeepEqual(got, map[string]int64{"fix": 2}) {
		t.Errorf("second change recorded %v, want fix 2", got)
	}
	if f.lockWindow(first.ID) != "fix" || f.lockWindow(second.ID) != "" {
		t.Errorf("windows = %q, %q; want the first closed by fix and the second open", f.lockWindow(first.ID), f.lockWindow(second.ID))
	}
}

func TestAKeyListedTwiceBumpsOnce(t *testing.T) {
	f := newFixture(t)
	v := f.apply(alice, f.plan(alice, refRemove, `{"name":"a"}`).PlanID, core.ApplyOptions{Confirmation: "a"})
	if got := f.lockRecorded(v.ID); !reflect.DeepEqual(got, map[string]int64{"fix": 1}) || f.lockEpoch("fix") != 1 {
		t.Errorf("recorded %v, stored epoch %d; want fix 1 once", got, f.lockEpoch("fix"))
	}
}

func TestChangesThatLeftNothingGiveTheirEpochBack(t *testing.T) {
	cases := []struct {
		name  string
		ref   core.ActionRef
		input string
		end   func(f *fixture, id string)
		state string
	}{
		{"failed with nothing made", refAdd, `{"name":"b","value":"2","failApply":true}`, nil, core.StateFailed},
		{"failed apply of a revertible change", refSet, `{"name":"b","value":"2","failApply":true}`, nil, core.StateReverted},
		{"reverted by the operator", refSet, `{"name":"b","value":"2"}`, func(f *fixture, id string) {
			if _, err := f.eng.Revert(context.Background(), alice, id); err != nil {
				f.t.Fatal(err)
			}
		}, core.StateReverted},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			earlier := f.apply(alice, f.plan(alice, refAdd, `{"name":"a","value":"1"}`).PlanID, core.ApplyOptions{})
			later := f.apply(alice, f.plan(alice, c.ref, c.input).PlanID, core.ApplyOptions{})
			if c.end != nil {
				if f.lockWindow(earlier.ID) != "fix" {
					t.Fatalf("earlier window = %q while the later change holds fix, want closed", f.lockWindow(earlier.ID))
				}
				c.end(f, later.ID)
			}
			if s := f.state(later.ID); s != c.state {
				t.Fatalf("later change is %s, want %s", s, c.state)
			}
			if f.lockEpoch("fix") != 1 || f.lockWindow(earlier.ID) != "" {
				t.Errorf("epoch = %d, earlier window = %q; want 1 and open again", f.lockEpoch("fix"), f.lockWindow(earlier.ID))
			}
		})
	}
}

func TestAFailedChangeThatMadeAnEffectKeepsItsEpoch(t *testing.T) {
	f := newJFixture(t, jfxOptions{})
	earlier := f.apply(alice, f.plan(alice, refJModify, `{"name":"a","value":"1","local":true}`).PlanID, core.ApplyOptions{})
	later := f.apply(alice, f.plan(alice, refJModify, `{"name":"a","value":"2","local":true,"failAfterCall":true}`).PlanID, core.ApplyOptions{})
	if later.State != core.StateFailed {
		t.Fatalf("later change is %s, want failed", later.State)
	}
	if f.lockEpoch("jfx") != 2 || f.lockWindow(earlier.ID) != "jfx" {
		t.Errorf("epoch = %d, earlier window = %q; want 2 and closed", f.lockEpoch("jfx"), f.lockWindow(earlier.ID))
	}
}

func TestWindowOpenNamesTheMovedKey(t *testing.T) {
	f := newFixture(t)
	f.lockedChange("c1", "a", "b")
	if f.lockWindow("c1") != "" {
		t.Fatalf("window = %q, want open", f.lockWindow("c1"))
	}
	f.lockedChange("c2", "b")
	if got := f.lockWindow("c1"); got != "b" {
		t.Errorf("window = %q, want closed by b", got)
	}
	f.lockedChange("c3", "a")
	if got := f.lockWindow("c1"); got != "a" {
		t.Errorf("window = %q, want the first moved key in key order, a", got)
	}
	if _, err := windowOpen(context.Background(), f.db.Read(), "nope"); err == nil {
		t.Error("windowOpen of a missing change succeeded")
	}
}

func TestTakeLocksWithoutBumpLeavesEpochs(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.lockedChange("c1", "a")
	err := f.db.Write(ctx, func(tx *sql.Tx) error {
		epochs, err := f.eng.takeLocks(ctx, tx, "c1", []string{"a"}, false)
		if epochs != nil {
			t.Errorf("epochs = %v, want nil without bump", epochs)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if f.lockEpoch("a") != 1 || f.lockWindow("c1") != "" || f.count("SELECT count(*) FROM core_locks WHERE owner = 'c1'") != 1 {
		t.Errorf("epoch = %d, window = %q; want the lock taken and the epoch unchanged", f.lockEpoch("a"), f.lockWindow("c1"))
	}
}

func TestGiveBackOnlyWhileTheEpochIsTheRecordedOne(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.lockedChange("c1", "g")
	f.lockedChange("c2", "g")
	giveBack := func(id string) {
		if err := f.db.Write(ctx, func(tx *sql.Tx) error { return giveBackEpochs(ctx, tx, id) }); err != nil {
			t.Fatal(err)
		}
	}
	giveBack("c1")
	if f.lockEpoch("g") != 2 {
		t.Errorf("epoch = %d after giving back a superseded change, want 2", f.lockEpoch("g"))
	}
	giveBack("c2")
	if f.lockEpoch("g") != 1 || f.lockWindow("c1") != "" {
		t.Errorf("epoch = %d, c1 window = %q; want 1 and open", f.lockEpoch("g"), f.lockWindow("c1"))
	}
}

// A change that finds nothing to do leaves the one before it undoable, and does not
// give back what a later change took.
func TestKeepUndoWindow(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.lockedChange("c1", "a", "b")
	f.lockedChange("nothing", "a")
	if err := KeepUndoWindow(ctx, f.db, "nothing"); err != nil {
		t.Fatal(err)
	}
	if f.lockEpoch("a") != 1 || f.lockWindow("c1") != "" || f.lockWindow("nothing") != "" {
		t.Errorf("epoch = %d, windows = %q, %q; want 1 and both open", f.lockEpoch("a"), f.lockWindow("c1"), f.lockWindow("nothing"))
	}
	f.lockedChange("c2", "a")
	if err := f.db.Write(ctx, func(tx *sql.Tx) error { return giveBackEpochs(ctx, tx, "nothing") }); err != nil {
		t.Fatal(err)
	}
	if f.lockWindow("c1") != "a" || f.lockWindow("c2") != "" {
		t.Errorf("windows = %q, %q; want the first closed by the later change and that one open", f.lockWindow("c1"), f.lockWindow("c2"))
	}
	if err := KeepUndoWindow(ctx, f.db, "nope"); errcode.From(err).Code != errcode.ChangeNotFound {
		t.Errorf("of a change that is not there: %v, want %s", err, errcode.ChangeNotFound)
	}
}

// Whoever deletes what the changes of a key made ends their undo, and no change
// of the key that fails or is undone later opens it again.
func TestCloseUndoWindow(t *testing.T) {
	u := newUfx(t)
	ctx := context.Background()
	closeWindow := func(key string) {
		t.Helper()
		if err := u.db.Write(ctx, func(tx *sql.Tx) error { return CloseUndoWindow(ctx, tx, key) }); err != nil {
			t.Fatal(err)
		}
	}
	first := u.change(ufxOp{ID: "a", Value: "1"})
	u.sqlExec("UPDATE core_effects SET secret_ct = X'01' WHERE change_id = ?", first.ID)
	closeWindow("another")
	if n := u.count("SELECT count(*) FROM core_lock_epochs WHERE key = 'another'"); n != 0 {
		t.Errorf("a key that no change took has %d epochs, want none", n)
	}
	if u.lockWindow(first.ID) != "" {
		t.Fatal("the window of another key's change is closed")
	}
	closeWindow(ufxKey)
	if got := u.lockWindow(first.ID); got != ufxKey {
		t.Errorf("window = %q, want it closed by %s", got, ufxKey)
	}
	if _, err := u.eng.Undo(ctx, alice, first.ID, nil); errcode.From(err).Code != errcode.UndoConflict {
		t.Errorf("Undo = %v, want %s", err, errcode.UndoConflict)
	}
	if err := u.db.Write(ctx, func(tx *sql.Tx) error { return giveBackEpochs(ctx, tx, first.ID) }); err != nil {
		t.Fatal(err)
	}
	second := u.change(ufxOp{ID: "b", Value: "1"})
	if _, err := u.eng.Undo(ctx, alice, second.ID, nil); err != nil {
		t.Fatal(err)
	}
	if v := u.settled(second.ID); v.State != core.StateReverted {
		t.Fatalf("the undo of the change after it ended %s", v.State)
	}
	if u.lockWindow(first.ID) == "" {
		t.Error("the undo of a later change opened the window again")
	}
	if err := u.eng.Purge(ctx); err != nil {
		t.Fatal(err)
	}
	if n := u.count("SELECT count(*) FROM core_effects WHERE change_id = ? AND secret_ct IS NOT NULL", first.ID); n != 0 {
		t.Error("the purge left the secret of an undo that is over")
	}

	third := u.change(ufxOp{ID: "c", Value: "1"})
	u.setNeedsRepair(third.ID, ufxKey)
	closeWindow(ufxKey)
	if _, err := u.eng.Repair(ctx, alice, third.ID, core.RepairRequest{}); errcode.From(err).Code != errcode.UndoConflict {
		t.Errorf("Repair = %v, want %s", err, errcode.UndoConflict)
	}
	if res, err := u.eng.Release(ctx, alice, third.ID, "what it made is gone", nil); err != nil || res.Change.State != core.StateAbandoned {
		t.Errorf("Release = %s, %v", res.Change.State, err)
	}
	if v := u.change(ufxOp{ID: "d", Value: "1"}); v.State != core.StateCompleted {
		t.Errorf("the next change of the key ended %s", v.State)
	}
}

// The test module "lkx" computes lock keys: LockKeysFor gives compose:<id>
// for every object its input names, and Plan adds the host-state keys
// lkxHost.planKeys. lkx.item.change has an undo handler over ufxStore,
// lkx.item.reset converges and is repaired by applying it again, and
// lkx.item.probe holds only its computed key, so its apply shows whether
// another owner holds that key.

const lkxKey = "lkx"

var (
	refLkx      = core.ActionRef{Name: "lkx.item.change", Version: 1}
	refLkxReset = core.ActionRef{Name: "lkx.item.reset", Version: 1}
	refLkxProbe = core.ActionRef{Name: "lkx.item.probe", Version: 1}
)

type lkxHost struct {
	mu       sync.Mutex
	keysFor  func(json.RawMessage) ([]string, error) // nil computes compose:<id>
	planKeys []string
	crash    bool          // Apply stops its goroutine once its effects are made
	gate     chan struct{} // Apply, Verify and Observe wait for it to close
	entered  chan struct{} // signalled by every call that waits on gate
}

// hold makes Apply, Verify and Observe wait until release, which the
// test's cleanup also calls so a closing engine never waits on the gate.
func (h *lkxHost) hold(t *testing.T) (release func()) {
	h.mu.Lock()
	h.gate, h.entered = make(chan struct{}), make(chan struct{}, 16)
	gate := h.gate
	h.mu.Unlock()
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	return release
}

func (h *lkxHost) wait() {
	h.mu.Lock()
	gate, entered := h.gate, h.entered
	h.mu.Unlock()
	if gate == nil {
		return
	}
	select {
	case entered <- struct{}{}:
	default:
	}
	<-gate
}

// waitEntered waits until a handler call waits on the gate.
func (h *lkxHost) waitEntered(t *testing.T) {
	t.Helper()
	h.mu.Lock()
	entered := h.entered
	h.mu.Unlock()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("no handler call reached the gate")
	}
}

func (h *lkxHost) lockKeysFor(input json.RawMessage) ([]string, error) {
	h.mu.Lock()
	keysFor := h.keysFor
	h.mu.Unlock()
	if keysFor != nil {
		return keysFor(input)
	}
	var in struct {
		Ops []ufxOp `json:"ops"`
		ID  string  `json:"id"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, err
	}
	var keys []string
	for _, op := range in.Ops {
		keys = append(keys, "compose:"+op.ID)
	}
	if in.ID != "" {
		keys = append(keys, "compose:"+in.ID)
	}
	return keys, nil
}

func (h *lkxHost) resolved() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.planKeys)
}

type lkxHandler struct {
	ufxHandler
	h *lkxHost
}

func (x lkxHandler) Plan(ctx context.Context, env core.Env, in ufxIn) (core.PlanOutcome, error) {
	out, err := x.ufxHandler.Plan(ctx, env, in)
	out.LockKeys = x.h.resolved()
	return out, err
}

func (x lkxHandler) Apply(ctx context.Context, env core.Env, in ufxIn) (ufxOut, error) {
	x.h.wait()
	out, err := x.ufxHandler.Apply(ctx, env, in)
	x.h.mu.Lock()
	crash := x.h.crash
	x.h.mu.Unlock()
	if crash {
		runtime.Goexit()
	}
	return out, err
}

func (x lkxHandler) Verify(ctx context.Context, env core.Env, in ufxIn, out ufxOut) error {
	x.h.wait()
	return x.ufxHandler.Verify(ctx, env, in, out)
}

type lkxResetHandler struct {
	ufxResetHandler
	h *lkxHost
}

func (x lkxResetHandler) Plan(ctx context.Context, env core.Env, in ufxResetIn) (core.PlanOutcome, error) {
	out, err := x.ufxResetHandler.Plan(ctx, env, in)
	out.LockKeys = x.h.resolved()
	return out, err
}

func (x lkxResetHandler) Apply(ctx context.Context, env core.Env, in ufxResetIn) (ufxResetOut, error) {
	x.h.wait()
	return x.ufxResetHandler.Apply(ctx, env, in)
}

type lkxModule struct {
	s *ufxStore
	h *lkxHost
}

func (m lkxModule) Manifest() core.Manifest {
	spec := func(ref core.ActionRef, keys ...string) core.ActionSpec {
		return core.ActionSpec{
			Name: ref.Name, Version: 1, Class: core.ClassCompensable, Side: core.SideAgent, LockKeys: keys,
			LockKeysFor: m.h.lockKeysFor, LockKeyPrefixes: []string{"compose:"},
		}
	}
	reset, probe := spec(refLkxReset, lkxKey), spec(refLkxProbe)
	reset.ForwardOnly, reset.Converges = true, true
	probe.ForwardOnly, probe.Converges = true, true
	return core.Manifest{ID: "lkx", Version: 1, Actions: []core.ActionDef{
		core.DefineMutating(spec(refLkx, lkxKey), lkxHandler{ufxHandler{m.s}, m.h}),
		core.DefineMutating(reset, lkxResetHandler{ufxResetHandler{m.s}, m.h}),
		core.DefineMutating(probe, ufxResetHandler{m.s}),
	}}
}

type lkxFixture struct {
	*fixture
	store *ufxStore
	lk    *lkxHost
}

func newLkx(t *testing.T) *lkxFixture {
	t.Helper()
	s, h := newUfxStore(), &lkxHost{planKeys: []string{"compose:db"}}
	s.onObserve = h.wait
	reg, err := core.NewRegistry(lkxModule{s, h})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{
		t: t, reg: reg, path: filepath.Join(t.TempDir(), "agent.db"),
		clock: coretest.NewFakeClock(time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)),
	}
	f.open()
	return &lkxFixture{fixture: f, store: s, lk: h}
}

// heldBy lists the keys owner holds, in key order.
func (f *fixture) heldBy(owner string) []string {
	f.t.Helper()
	rows, err := f.db.Read().Query("SELECT key FROM core_locks WHERE owner = ? ORDER BY key", owner)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			f.t.Fatal(err)
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	return keys
}

// storedKeys reads the lock_keys column of row id of table.
func (f *fixture) storedKeys(table, id string) []string {
	f.t.Helper()
	var raw sql.NullString
	if err := f.db.Read().QueryRow("SELECT lock_keys FROM "+table+" WHERE id = ?", id).Scan(&raw); err != nil {
		f.t.Fatal(err)
	}
	var keys []string
	if raw.Valid {
		if err := json.Unmarshal([]byte(raw.String), &keys); err != nil {
			f.t.Fatal(err)
		}
	}
	return keys
}

// applyAsync applies a plan on a goroutine of its own and returns the
// channel its answer arrives on: a synchronous apply waits for its run,
// which the gate holds.
func (l *lkxFixture) applyAsync(planID string) <-chan core.ChangeView {
	done := make(chan core.ChangeView, 1)
	go func() {
		v, err := l.eng.Apply(context.Background(), alice, planID, core.ApplyOptions{})
		if err != nil {
			l.t.Errorf("Apply %s: %v", planID, err)
		}
		done <- v
	}()
	return done
}

// wantHeld fails unless an apply of a change that needs only compose:<id>
// answers lock.held.
func (l *lkxFixture) wantHeld(id string) {
	l.t.Helper()
	pl := l.plan(alice, refLkxProbe, `{"id":"`+id+`"}`)
	_, err := l.eng.Apply(context.Background(), alice, pl.PlanID, core.ApplyOptions{})
	wantCode(l.t, err, errcode.LockHeld)
}

func TestComputedKeysStored(t *testing.T) {
	l := newLkx(t)
	ctx := context.Background()
	all := []string{"compose:db", "compose:web", lkxKey}
	computed := []string{"compose:db", "compose:web"}

	pl := l.plan(alice, refLkx, `{"ops":[{"id":"web","value":"1"}]}`)
	if got := l.storedKeys("core_plans", pl.PlanID); !slices.Equal(got, computed) {
		t.Fatalf("plan stored lock keys %v, want %v", got, computed)
	}
	release := l.lk.hold(t)
	done := l.applyAsync(pl.PlanID)
	l.lk.waitEntered(t)
	id := l.changeOf(pl.PlanID)
	if got := l.heldBy(id); !slices.Equal(got, all) {
		t.Errorf("apply holds %v, want %v", got, all)
	}
	if got := l.storedKeys("core_changes", id); !slices.Equal(got, computed) {
		t.Errorf("change stored lock keys %v, want %v", got, computed)
	}
	if got, err := ChangeLockKeys(ctx, l.db, id); err != nil || !slices.Equal(got, computed) {
		t.Errorf("ChangeLockKeys = %v, %v; want the computed keys %v without the static one", got, err, computed)
	}
	if _, err := ChangeLockKeys(ctx, l.db, "01JZZZZZZZZZZZZZZZZZZZZZZZ"); err == nil {
		t.Error("ChangeLockKeys of a change that does not exist gave no error")
	}
	if got := l.lockRecorded(id); len(got) != len(all) {
		t.Errorf("intent recorded epochs %v, want one for each of %v", got, all)
	}
	l.wantHeld("web")
	release()
	if v := <-done; v.State != core.StateCompleted {
		t.Fatalf("change = %s, want completed", v.State)
	}

	release = l.lk.hold(t)
	if _, err := l.eng.Undo(ctx, alice, id, nil); err != nil {
		t.Fatalf("Undo: %v", err)
	}
	l.lk.waitEntered(t)
	if got := l.heldBy(id); !slices.Equal(got, all) {
		t.Errorf("undo holds %v, want %v", got, all)
	}
	l.wantHeld("web")
	release()
	if v := l.settled(id); v.State != core.StateReverted {
		t.Fatalf("undone change = %s, want reverted", v.State)
	}

	// A converging change in needs_repair recorded before lock_keys existed
	// holds only its static key; its repair takes the computed keys itself.
	reset := l.apply(alice, l.plan(alice, refLkxReset, `{"id":"web"}`).PlanID, core.ApplyOptions{})
	var resetPlan string
	if err := l.db.Read().QueryRow("SELECT plan_id FROM core_changes WHERE id = ?", reset.ID).Scan(&resetPlan); err != nil {
		t.Fatal(err)
	}
	l.setNeedsRepair(reset.ID, lkxKey)
	l.sqlExec("UPDATE core_changes SET lock_keys = NULL WHERE id = ?", reset.ID)
	sealed, err := coretest.Sealer{}.Seal(planInputAD(resetPlan), []byte(`{"id":"web"}`))
	if err != nil {
		t.Fatal(err)
	}
	l.sqlExec("UPDATE core_plans SET input_ct = ? WHERE id = ?", sealed, resetPlan)
	res, err := l.eng.Repair(ctx, alice, reset.ID, core.RepairRequest{})
	if err != nil || res.Plan == nil {
		t.Fatalf("Repair = %+v, %v; want a plan", res, err)
	}
	release = l.lk.hold(t)
	done = l.applyAsync(res.Plan.PlanID)
	l.lk.waitEntered(t)
	repair := l.changeOf(res.Plan.PlanID)
	if got := l.heldBy(repair); !slices.Equal(got, all) {
		t.Errorf("repair holds %v, want %v", got, all)
	}
	l.wantHeld("web")
	release()
	if v := <-done; v.State != core.StateCompleted {
		t.Fatalf("repair change = %s, want completed", v.State)
	}
	if n := l.count("SELECT count(*) FROM core_locks"); n != 0 {
		t.Errorf("locks = %d after the repair, want none", n)
	}
}

func TestComputedKeyOutsidePrefix(t *testing.T) {
	cases := []struct {
		name, input, want string
		ref               core.ActionRef
		set               func(h *lkxHost)
	}{
		{"LockKeysFor", `{"ops":[{"id":"web","value":"1"}]}`, "other:x", refLkx, func(h *lkxHost) {
			h.keysFor = func(json.RawMessage) ([]string, error) { return []string{"compose:web", "other:x"}, nil }
		}},
		{"PlanOutcome.LockKeys", `{"ops":[{"id":"web","value":"1"}]}`, "other:x", refLkx,
			func(h *lkxHost) { h.planKeys = []string{"other:x"} }},
		{"the prefix alone", `{"ops":[{"id":"web","value":"1"}]}`, `"compose:"`, refLkx,
			func(h *lkxHost) { h.planKeys = []string{"compose:"} }},
		{"no key and no static one", `{}`, "computed no lock key", refLkxProbe, func(*lkxHost) {}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			l := newLkx(t)
			c.set(l.lk)
			_, err := l.eng.Plan(context.Background(), alice, c.ref, json.RawMessage(c.input), core.PlanOptions{})
			wantCode(t, err, errcode.Internal)
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want it to name %s", err, c.want)
			}
			if n := l.count("SELECT count(*) FROM core_plans"); n != 0 {
				t.Errorf("plans = %d, want none stored", n)
			}
		})
	}
}

func TestRecoveryTakesStoredKeys(t *testing.T) {
	l := newLkx(t)
	l.lk.crash = true
	_, id := l.crash(refLkx, `{"ops":[{"id":"web","value":"1"}]}`, core.ApplyOptions{})
	l.lk.crash = false
	l.restart()
	release := l.lk.hold(t)
	if err := l.eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	l.lk.waitEntered(t)
	if got, want := l.heldBy(id), []string{"compose:db", "compose:web", lkxKey}; !slices.Equal(got, want) {
		t.Errorf("recovery holds %v, want %v", got, want)
	}
	l.wantHeld("web")
	release()
	l.eng.recoveryPass.Wait()
	if got := l.heldBy(id); len(got) != 0 {
		t.Errorf("the recovered change still holds %v", got)
	}
}

func TestRunLockRows(t *testing.T) {
	l := newLkx(t)
	ctx := context.Background()
	const owner = "backup-run:a"
	ok, err := HoldLockKey(ctx, l.db, "compose:web", owner)
	if err != nil || !ok {
		t.Fatalf("HoldLockKey = %v, %v; want the key taken", ok, err)
	}
	if ok, err := HoldLockKey(ctx, l.db, "compose:web", owner); err != nil || !ok {
		t.Errorf("HoldLockKey again by its owner = %v, %v; want true", ok, err)
	}
	l.wantHeld("web")
	if ok, err := HoldLockKey(ctx, l.db, "compose:web", "backup-run:b"); err != nil || ok {
		t.Errorf("HoldLockKey by another owner = %v, %v; want false", ok, err)
	}
	if err := ReleaseLockOwner(ctx, l.db, owner); err != nil {
		t.Fatal(err)
	}
	if got := l.heldBy(owner); len(got) != 0 {
		t.Fatalf("owner still holds %v after ReleaseLockOwner", got)
	}
	v := l.apply(alice, l.plan(alice, refLkxProbe, `{"id":"web"}`).PlanID, core.ApplyOptions{})
	if v.State != core.StateCompleted {
		t.Errorf("probe change = %s once the run released compose:web, want completed", v.State)
	}
	if err := Reserve(ctx, l.db, ReserveAll, ReservationOwner("u1")); err != nil {
		t.Fatal(err)
	}
	if ok, err := HoldLockKey(ctx, l.db, "compose:web", owner); err != nil || ok {
		t.Errorf("HoldLockKey while an update holds every lock = %v, %v; want false", ok, err)
	}
}

// A run borrows a key only from an unfinished change of the one action it
// names, and gives it back while that change still wants it. A task goes on
// through a restart of the agent, which leaves its change recovering.
func TestBorrowLockKey(t *testing.T) {
	for _, state := range []string{core.StateApplying, core.StateRecovering} {
		t.Run(state, func(t *testing.T) { testBorrowLockKey(t, state) })
	}
}

func testBorrowLockKey(t *testing.T, state string) {
	l := newLkx(t)
	ctx := context.Background()
	const owner = "backup-run:a"
	borrow := func(key, action string) bool {
		t.Helper()
		ok, err := BorrowLockKey(ctx, l.db, key, owner, action)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	giveBack := func() {
		t.Helper()
		if err := ReturnLockKeys(ctx, l.db, owner, refLkx.Name); err != nil {
			t.Fatal(err)
		}
		if got := l.heldBy(owner); len(got) != 0 {
			t.Errorf("the run still holds %v after it gave its keys back", got)
		}
	}
	unblock := l.lk.hold(t)
	pl := l.plan(alice, refLkx, `{"ops":[{"id":"web","value":"1"}]}`)
	done := l.applyAsync(pl.PlanID)
	l.lk.waitEntered(t)
	id := l.changeOf(pl.PlanID)
	in := func(state string) { l.sqlExec("UPDATE core_changes SET state = ? WHERE id = ?", state, id) }
	in(state)

	if borrow("compose:web", refLkxProbe.Name) {
		t.Error("borrowed from a change of another action")
	}
	for _, key := range []string{"compose:web", "compose:web", "compose:other"} {
		if !borrow(key, refLkx.Name) {
			t.Errorf("%s was not taken: want a key of the change, the same again and a free one", key)
		}
	}
	if ok, err := BorrowLockKey(ctx, l.db, "compose:web", "backup-run:b", refLkx.Name); err != nil || ok {
		t.Errorf("another run borrowed the key from the first: %v, %v", ok, err)
	}
	if got, want := l.heldBy(owner), []string{"compose:other", "compose:web"}; !slices.Equal(got, want) {
		t.Errorf("the run holds %v, want %v", got, want)
	}
	if got, want := l.heldBy(id), []string{"compose:db", lkxKey}; !slices.Equal(got, want) {
		t.Errorf("the change holds %v while the run borrows a key, want %v", got, want)
	}
	giveBack()
	if got, want := l.heldBy(id), []string{"compose:db", "compose:web", lkxKey}; !slices.Equal(got, want) {
		t.Errorf("the change holds %v, want all its keys %v and not the run's own", got, want)
	}

	// The change ends while the run has its key: the run keeps it.
	if !borrow("compose:web", refLkx.Name) {
		t.Fatal("the key was not borrowed again")
	}
	in(core.StateApplying)
	unblock()
	if v := <-done; v.State != core.StateCompleted {
		t.Fatalf("the change is %s, want completed", v.State)
	}
	if got := l.heldBy(owner); !slices.Equal(got, []string{"compose:web"}) {
		t.Errorf("the run holds %v once the change ended, want compose:web still", got)
	}
	giveBack()
	if got := l.heldBy(id); len(got) != 0 {
		t.Errorf("a change that ended was given %v back", got)
	}

	// A change that did not end well and waits for a repair is no lender.
	l.lk.crash = true
	_, stuck := l.crash(refLkx, `{"ops":[{"id":"web","value":"2"}]}`, core.ApplyOptions{})
	l.setNeedsRepair(stuck, "compose:web")
	if borrow("compose:web", refLkx.Name) {
		t.Error("borrowed from a change that needs a repair")
	}
}
