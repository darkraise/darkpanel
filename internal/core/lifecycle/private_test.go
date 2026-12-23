package lifecycle

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

var privateStepCall = &core.CallContext{ParentChangeID: "COMPOSITE1", ParentAction: "cfx.deploy.add", StepID: "one"}

// childAdd plans and applies fix.item.add as a composite's step.
func (f *fixture) childAdd(input string) (string, core.ChangeView) {
	f.t.Helper()
	pl, err := f.eng.Plan(context.Background(), alice, refAdd, json.RawMessage(input),
		core.PlanOptions{Call: privateStepCall})
	if err != nil {
		f.t.Fatal(err)
	}
	return pl.PlanID, f.apply(alice, pl.PlanID, core.ApplyOptions{Call: privateStepCall})
}

func (f *fixture) privateStored(changeID string) bool {
	f.t.Helper()
	return f.count(`SELECT count(*) FROM core_changes
		WHERE id = ? AND private_output_ct IS NOT NULL AND private_output_at IS NOT NULL`, changeID) == 1
}

func TestStepStoresItsPrivateOutput(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	planID, v := f.childAdd(`{"name":"a","value":"1"}`)
	if v.State != core.StateCompleted || v.ParentChangeID != privateStepCall.ParentChangeID {
		t.Fatalf("step = %s with parent %q, want completed with parent COMPOSITE1", v.State, v.ParentChangeID)
	}
	if !f.privateStored(v.ID) {
		t.Fatal("the step stored no private output")
	}
	var ct []byte
	if err := f.db.Read().QueryRow("SELECT private_output_ct FROM core_changes WHERE id = ?", v.ID).Scan(&ct); err != nil {
		t.Fatal(err)
	}
	if _, err := (coretest.Sealer{}).Open("core_changes.private_output_ct."+v.ID, ct); err != nil {
		t.Errorf("the private output does not open with its associated data: %v", err)
	}

	lk, err := f.eng.Lookup(ctx, planID, false)
	if err != nil || lk.Private != nil || string(lk.Output) != `{"previous":"","token":"[redacted]"}` {
		t.Errorf("lookup = %+v, %v; want the redacted output and no private one", lk, err)
	}
	lk, err = f.eng.Lookup(ctx, planID, true)
	if err != nil || string(lk.Private) != `{"previous":"","token":"tok-a"}` {
		t.Errorf("private lookup = %s, %v; want the unredacted output", lk.Private, err)
	}

	if err := f.eng.AckPrivate(ctx, v.ID, false); err != nil {
		t.Fatal(err)
	}
	if f.privateStored(v.ID) {
		t.Error("the acknowledged private output is still stored")
	}
	if lk, err = f.eng.Lookup(ctx, planID, true); err != nil || lk.Private != nil {
		t.Errorf("private lookup after the ack = %s, %v; want none", lk.Private, err)
	}
	if err := f.eng.AckPrivate(ctx, v.ID, false); err != nil {
		t.Errorf("a repeated ack: %v", err)
	}
	wantCode(t, f.eng.AckPrivate(ctx, "NOPE", false), errcode.ChangeNotFound)
	wantCode(t, f.eng.AckPrivate(ctx, "NOPE", true), errcode.ChangeNotFound)
}

func TestFinalAckClearsAStepsEffectSecrets(t *testing.T) {
	u := newUfx(t)
	ctx := context.Background()
	pl, err := u.eng.Plan(ctx, alice, refUfx, json.RawMessage(`{"ops":[{"id":"a","value":"1"}]}`),
		core.PlanOptions{Call: privateStepCall})
	if err != nil {
		t.Fatal(err)
	}
	step := u.apply(alice, pl.PlanID, core.ApplyOptions{Call: privateStepCall})
	top := u.change(ufxOp{ID: "b", Value: "1"})
	for _, id := range []string{step.ID, top.ID} {
		u.sqlExec("UPDATE core_effects SET secret_ct = X'01' WHERE change_id = ? AND state = ?", id, string(core.EffectMade))
	}
	secrets := func(id string) int {
		return u.count("SELECT count(*) FROM core_effects WHERE change_id = ? AND secret_ct IS NOT NULL", id)
	}
	if secrets(step.ID) != 1 || secrets(top.ID) != 1 {
		t.Fatalf("seeded secrets: step %d, top-level %d; want one made effect each", secrets(step.ID), secrets(top.ID))
	}
	if err := u.eng.AckPrivate(ctx, step.ID, false); err != nil {
		t.Fatal(err)
	}
	if secrets(step.ID) != 1 {
		t.Error("an ack that is not final cleared a step's secret")
	}
	if err := u.eng.AckPrivate(ctx, step.ID, true); err != nil {
		t.Fatal(err)
	}
	if secrets(step.ID) != 0 {
		t.Error("a final ack left the step's made effect its secret")
	}
	if err := u.eng.AckPrivate(ctx, top.ID, true); err != nil {
		t.Fatal(err)
	}
	if secrets(top.ID) != 1 {
		t.Error("a final ack cleared the secret of a change that is no step")
	}
}

func TestOnlyASecretStepOutputIsStored(t *testing.T) {
	f := newFixture(t)
	top := f.apply(alice, f.plan(alice, refAdd, `{"name":"a","value":"1"}`).PlanID, core.ApplyOptions{})
	if f.privateStored(top.ID) {
		t.Error("a top-level change stored a private output")
	}

	u := newUfx(t)
	pl, err := u.eng.Plan(context.Background(), alice, refUfx, json.RawMessage(`{"ops":[{"id":"a","value":"1"}]}`),
		core.PlanOptions{Call: privateStepCall})
	if err != nil {
		t.Fatal(err)
	}
	step := u.apply(alice, pl.PlanID, core.ApplyOptions{Call: privateStepCall})
	if u.privateStored(step.ID) {
		t.Error("a step whose output has no secret stored a private output")
	}
}

func TestPurgeClearsUnacknowledgedPrivateOutputs(t *testing.T) {
	f := newFixture(t)
	_, old := f.childAdd(`{"name":"a","value":"1"}`)
	f.clock.Advance(PrivateOutputTTL / 2)
	_, fresh := f.childAdd(`{"name":"b","value":"1"}`)
	f.clock.Advance(PrivateOutputTTL / 2)
	if err := f.eng.Purge(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.privateStored(old.ID) {
		t.Error("a private output 24 hours old is still stored")
	}
	if !f.privateStored(fresh.ID) {
		t.Error("a private output 12 hours old was cleared")
	}
}

// An undo whose secret the purge cleared stays over, also once the change that
// took the key since is undone itself: it would find nothing to put back.
func TestPurgeEndsTheUndoWhoseSecretItClears(t *testing.T) {
	u := newUfx(t)
	ctx := context.Background()
	first := u.change(ufxOp{ID: "a", Value: "1"})
	u.sqlExec("UPDATE core_effects SET secret_ct = X'01' WHERE change_id = ?", first.ID)
	second := u.change(ufxOp{ID: "a", Value: "2"})
	if err := u.eng.Purge(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := u.eng.Undo(ctx, alice, second.ID, nil); err != nil {
		t.Fatal(err)
	}
	if v := u.settled(second.ID); v.State != core.StateReverted {
		t.Fatalf("second change = %s, want reverted", v.State)
	}
	_, err := u.eng.Undo(ctx, alice, first.ID, nil)
	wantCode(t, err, errcode.UndoConflict)
	if v := u.settled(first.ID); v.State != core.StateCompleted {
		t.Errorf("first change = %s, want it as it was", v.State)
	}
}

// The composite of a step can still undo it after the later steps, whose key was
// the same, so the purge leaves it its secret for as long as a composite may take.
func TestPurgeKeepsTheSecretOfAStep(t *testing.T) {
	u := newUfx(t)
	ctx := context.Background()
	pl, err := u.eng.Plan(ctx, alice, refUfx, json.RawMessage(`{"ops":[{"id":"a","value":"1"}]}`), core.PlanOptions{Call: privateStepCall})
	if err != nil {
		t.Fatal(err)
	}
	step := u.apply(alice, pl.PlanID, core.ApplyOptions{Call: privateStepCall})
	u.sqlExec("UPDATE core_effects SET secret_ct = X'01' WHERE change_id = ?", step.ID)
	u.change(ufxOp{ID: "a", Value: "2"})
	for _, tt := range []struct {
		after time.Duration
		want  int
	}{{0, 1}, {PrivateOutputTTL - time.Minute, 1}, {time.Minute, 0}} {
		u.clock.Advance(tt.after)
		if err := u.eng.Purge(ctx); err != nil {
			t.Fatal(err)
		}
		if n := u.count("SELECT count(*) FROM core_effects WHERE change_id = ? AND secret_ct IS NOT NULL", step.ID); n != tt.want {
			t.Errorf("%s later the step has %d secrets, want %d", tt.after, n, tt.want)
		}
	}
}

// A step whose key a later step of its composite holds can still be undone: the
// composite unwinds when that later step fails, also after a purge in between.
func TestPurgeLeavesTheUndoOfAStep(t *testing.T) {
	f := newCfxFixture(t)
	f.host.failNext("web-b", 1)
	f.host.setHooks(nil, func(name string) {
		if name != "web-b" {
			return
		}
		err := f.agentDB.Write(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE core_effects SET secret_ct = X'01' WHERE state = 'made'")
			return err
		})
		if err := errors.Join(err, f.agent.Purge(context.Background())); err != nil {
			t.Error(err)
		}
	})
	v := f.applyC(refCfxAdd, `{"name":"web"}`, core.ApplyOptions{})
	done := f.await(v.ID, core.StateReverted, core.StateFailed, core.StateNeedsRepair, core.StateCompleted)
	if _, there := f.host.item("web-a"); done.State != core.StateReverted || there {
		t.Errorf("composite = %s, error %+v, and what its first step made is there: %v; want it reverted", done.State, done.Error, there)
	}
}

func TestPurgeClearsSecretsOfChangesThatCanNoLongerBeUndone(t *testing.T) {
	u := newUfx(t)
	ctx := context.Background()
	first := u.change(ufxOp{ID: "a", Value: "1"}, ufxOp{ID: "b", Value: "1"})
	u.sqlExec("UPDATE core_effects SET secret_ct = X'01' WHERE change_id = ?", first.ID)
	u.setEffectState(first.ID, 2, core.EffectUnresolved, core.ReasonUncertain)
	secrets := func(seq int) int {
		return u.count("SELECT count(*) FROM core_effects WHERE change_id = ? AND seq = ? AND secret_ct IS NOT NULL",
			first.ID, seq)
	}
	if err := u.eng.Purge(ctx); err != nil {
		t.Fatal(err)
	}
	if secrets(1) != 1 {
		t.Fatal("the purge cleared a secret while the change can still be undone")
	}
	u.change(ufxOp{ID: "a", Value: "2"})
	if err := u.eng.Purge(ctx); err != nil {
		t.Fatal(err)
	}
	if secrets(1) != 0 {
		t.Error("the made effect kept its secret after a later change took its key")
	}
	if secrets(2) != 1 {
		t.Error("the purge cleared the secret of an effect that is not made")
	}
}

// ctkModule has one composite whose output carries a secret field.
type ctkModule struct{}

var refCtkAdd = core.ActionRef{Name: "ctk.kit.add", Version: 1}

type ctkOut struct {
	Name     string `json:"name"`
	Password string `json:"password" secret:"true"`
}

type ctkComposer struct{}

func (ctkComposer) Steps(context.Context, core.Env, cfxIn) ([]core.Step, error) {
	return []core.Step{cstStep("a", refCstAdd, `{"name":"${input.name}-a","value":"1"}`)}, nil
}

func (ctkComposer) Output(_ context.Context, _ core.Env, in cfxIn, _ map[string]json.RawMessage) (ctkOut, error) {
	return ctkOut{Name: in.Name, Password: "pw-" + in.Name}, nil
}

func (ctkModule) Manifest() core.Manifest {
	return core.Manifest{ID: "ctk", Version: 1, Actions: []core.ActionDef{
		core.DefineComposite(core.ActionSpec{Name: refCtkAdd.Name, Version: 1, Unwind: core.UnwindReverse}, ctkComposer{}),
	}}
}

func TestTopLevelCompositeOutputTaken(t *testing.T) {
	f := newCfxFixture(t, ctkModule{})
	ctx := context.Background()
	stored := func(db interface{ Read() *sql.DB }, id string) bool {
		t.Helper()
		var n int
		if err := db.Read().QueryRow(`SELECT count(*) FROM core_changes WHERE id = ? AND private_output_ct IS NOT NULL`, id).
			Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	other := core.Principal{Actor: "user:other", UserID: "other", Scope: core.ScopeAdmin, Source: "test"}

	release := make(chan struct{})
	f.host.mu.Lock()
	f.host.onApply = func(name string) {
		if name == "slow-a" {
			<-release
		}
	}
	f.host.mu.Unlock()
	slow := f.applyC(refCtkAdd, `{"name":"slow"}`, core.ApplyOptions{})
	if _, err := f.ctrl.TakeOutput(ctx, cfxRoot, slow.ID); errcode.From(err).Code != errcode.ChangeNotFound {
		t.Errorf("take while applying: %v, want %s", err, errcode.ChangeNotFound)
	}
	close(release)
	slow = f.await(slow.ID, core.StateCompleted)
	if out, err := f.ctrl.TakeOutput(ctx, cfxRoot, slow.ID); err != nil || string(out) != `{"name":"slow","password":"pw-slow"}` {
		t.Errorf("take once completed = %s, %v", out, err)
	}

	v := f.await(f.applyC(refCtkAdd, `{"name":"k"}`, core.ApplyOptions{}).ID, core.StateCompleted)
	if string(v.Output) != `{"name":"k","password":"[redacted]"}` {
		t.Errorf("recorded output %s, want the password redacted", v.Output)
	}
	if !stored(f.ctrlDB, v.ID) {
		t.Fatal("the composite stored no private output")
	}
	if _, err := f.ctrl.TakeOutput(ctx, other, v.ID); errcode.From(err).Code != errcode.ChangeNotFound {
		t.Errorf("take by another principal: %v, want %s", err, errcode.ChangeNotFound)
	}
	out, err := f.ctrl.TakeOutput(ctx, cfxRoot, v.ID)
	if err != nil || string(out) != `{"name":"k","password":"pw-k"}` {
		t.Errorf("take = %s, %v; want the unredacted output", out, err)
	}
	if stored(f.ctrlDB, v.ID) {
		t.Error("the taken output is still stored")
	}
	if _, err := f.ctrl.TakeOutput(ctx, cfxRoot, v.ID); errcode.From(err).Code != errcode.ChangeNotFound {
		t.Errorf("a second take: %v, want %s", err, errcode.ChangeNotFound)
	}
	if _, err := f.ctrl.TakeOutput(ctx, cfxRoot, "NOPE"); errcode.From(err).Code != errcode.ChangeNotFound {
		t.Errorf("take of an unknown change: %v, want %s", err, errcode.ChangeNotFound)
	}

	old := f.await(f.applyC(refCtkAdd, `{"name":"old"}`, core.ApplyOptions{}).ID, core.StateCompleted)
	f.ctrlClock.Advance(PrivateOutputTTL)
	if err := f.ctrl.Purge(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ctrl.TakeOutput(ctx, cfxRoot, old.ID); errcode.From(err).Code != errcode.ChangeNotFound {
		t.Errorf("take after the purge: %v, want %s", err, errcode.ChangeNotFound)
	}

	plain := f.await(f.applyC(refCfxAdd, `{"name":"plain"}`, core.ApplyOptions{}).ID, core.StateCompleted)
	if stored(f.ctrlDB, plain.ID) {
		t.Error("a composite output without secret fields was stored")
	}

	pl, err := f.agent.Plan(ctx, cfxRoot, refCstAdd, json.RawMessage(`{"name":"top","value":"1"}`), core.PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	top, err := f.agent.Apply(ctx, cfxRoot, pl.PlanID, core.ApplyOptions{})
	if err != nil || top.State != core.StateCompleted {
		t.Fatalf("top-level add: %+v, %v", top, err)
	}
	if stored(f.agentDB, top.ID) {
		t.Error("a top-level change that is no composite stored its output")
	}
	if _, err := f.agent.TakeOutput(ctx, cfxRoot, top.ID); errcode.From(err).Code != errcode.ChangeNotFound {
		t.Errorf("take of a top-level change: %v, want %s", err, errcode.ChangeNotFound)
	}
}

var refLroPlain = core.ActionRef{Name: "lro.item.plain", Version: 1}

type lroOut struct {
	Resource string `json:"resource"`
}

// lroPlain is jfx.item.slow with an output that has no secret field.
type lroPlain struct{ jUndoer }

func (p lroPlain) Apply(ctx context.Context, env core.Env, in jIn) (lroOut, error) {
	out, err := p.jUndoer.Apply(ctx, env, in)
	return lroOut{Resource: out.Resource}, err
}

func (p lroPlain) Verify(ctx context.Context, env core.Env, in jIn, _ lroOut) error {
	return p.jUndoer.Verify(ctx, env, in, jOut{})
}

type lroModule struct{ store *jstore }

func (m lroModule) Manifest() core.Manifest {
	return core.Manifest{ID: "lro", Version: 1, Actions: []core.ActionDef{
		core.DefineMutating(core.ActionSpec{
			Name: refLroPlain.Name, Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
			LockKeys: []string{"lro"}, LongRunning: true,
		}, lroPlain{jUndoer{jMutator{jObserver{m.store}, core.EffectModify}}}),
	}}
}

func wantNoOutput(t *testing.T, eng *Engine, p core.Principal, changeID, when string) {
	t.Helper()
	if out, err := eng.TakeOutput(context.Background(), p, changeID); errcode.From(err).Code != errcode.ChangeNotFound {
		t.Errorf("take %s = %s, %v; want %s", when, out, err, errcode.ChangeNotFound)
	}
}

func TestTopLevelLongRunningOutputTaken(t *testing.T) {
	ctx := context.Background()
	h, s := &fixHost{items: map[string]string{}}, newJStore()
	reg, err := core.NewRegistry(fixModule{h}, jfxModule{s, jfxOptions{}}, lroModule{s})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{
		t: t, host: h, reg: reg, path: filepath.Join(t.TempDir(), "agent.db"),
		clock: coretest.NewFakeClock(time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)),
	}
	f.open()
	slow := func(input string) core.ChangeView {
		t.Helper()
		v := f.apply(alice, f.plan(alice, refJSlow, input).PlanID, core.ApplyOptions{})
		if v.State != core.StateApplying || v.Output != nil {
			t.Fatalf("apply answered %+v, want the applying change with no output", v)
		}
		return v
	}

	v := slow(`{"name":"a","value":"1","local":true,"hangApply":true}`)
	s.waitEntered(t, "a")
	wantNoOutput(t, f.eng, alice, v.ID, "while applying")
	s.open("a")
	done := f.waitState(v.ID, core.StateCompleted)
	if string(done.Output) != `{"resource":"jfx.item:a","token":"[redacted]"}` {
		t.Errorf("recorded output %s, want the token redacted", done.Output)
	}
	if !f.privateStored(v.ID) {
		t.Fatal("the long-running change stored no private output")
	}
	wantNoOutput(t, f.eng, bob, v.ID, "by another principal")
	wantNoOutput(t, f.eng, core.Principal{Scope: core.ScopeAdmin}, v.ID, "by a principal without an actor")
	out, err := f.eng.TakeOutput(ctx, alice, v.ID)
	if err != nil || string(out) != `{"resource":"jfx.item:a","token":"tok-a"}` {
		t.Errorf("take = %s, %v; want the unredacted output", out, err)
	}
	if f.privateStored(v.ID) {
		t.Error("the taken output is still stored")
	}
	last := f.lastEntry()
	if last.Phase != phaseReveal || last.ChangeID != v.ID || last.Actor != alice.Actor || last.Action != refJSlow.Name {
		t.Errorf("the take journaled %+v, want a reveal entry of the change by alice", last)
	}
	for _, e := range f.rvJournal() {
		if b, err := json.Marshal(e); err != nil || strings.Contains(string(b), "tok-a") {
			t.Errorf("journal entry %s (%v) holds the token", b, err)
		}
	}
	wantNoOutput(t, f.eng, alice, v.ID, "a second time")

	failed := slow(`{"name":"b","value":"1","local":true,"failBeforeCall":true}`)
	f.waitState(failed.ID, core.StateFailed)
	if f.privateStored(failed.ID) {
		t.Error("a failed change stored a private output")
	}
	wantNoOutput(t, f.eng, alice, failed.ID, "of a failed change")

	old := slow(`{"name":"c","value":"1","local":true}`)
	f.waitState(old.ID, core.StateCompleted)
	if !f.privateStored(old.ID) {
		t.Fatal("the long-running change stored no private output")
	}
	f.clock.Advance(PrivateOutputTTL)
	if err := f.eng.Purge(ctx); err != nil {
		t.Fatal(err)
	}
	wantNoOutput(t, f.eng, alice, old.ID, "after the purge")

	sync := f.apply(alice, f.plan(alice, refJModify, `{"name":"d","value":"1","local":true}`).PlanID, core.ApplyOptions{})
	if sync.State != core.StateCompleted || string(sync.Output) != `{"resource":"jfx.item:d","token":"tok-d"}` {
		t.Fatalf("synchronous apply = %s with %s, want completed with its output", sync.State, sync.Output)
	}
	if f.privateStored(sync.ID) {
		t.Error("a change whose action is not LongRunning stored its output")
	}
	wantNoOutput(t, f.eng, alice, sync.ID, "of a synchronous change")

	plain := f.apply(alice, f.plan(alice, refLroPlain, `{"name":"e","value":"1","local":true}`).PlanID, core.ApplyOptions{})
	if got := f.waitState(plain.ID, core.StateCompleted); string(got.Output) != `{"resource":"jfx.item:e"}` {
		t.Errorf("plain output = %s", got.Output)
	}
	if f.privateStored(plain.ID) {
		t.Error("a long-running output without secret fields was stored")
	}
	wantNoOutput(t, f.eng, alice, plain.ID, "of an output without secrets")

	t.Run("task action", taskOutputTaken)
}

func taskOutputTaken(t *testing.T) {
	f := newTaskFixture(t)
	v := f.taskApplyStart(refTskInstall, `{"name":"a","value":"1"}`)
	name := TaskUnitName(v.ID, core.TaskOpApply, 1)
	f.taskArmed()
	f.taskPoll(func() {
		f.units.set(name, true)
		f.taskRowTo(v.ID, core.TaskOpApply, 1, taskRowRunning, "", "", "")
	})
	f.taskArmed()
	wantNoOutput(t, f.eng, alice, v.ID, "while the task unit runs")
	f.taskPoll(func() {
		f.tsk.set("a", "1")
		f.taskRowTo(v.ID, core.TaskOpApply, 1, taskRowSucceeded, `{"value":"1","token":"tok-a"}`, "", "")
		f.units.set(name, false)
	})
	if done := f.taskUntil(v.ID, core.StateCompleted); string(done.Output) != `{"token":"[redacted]","value":"1"}` {
		t.Errorf("recorded output %s, want the token redacted", done.Output)
	}
	if !f.privateStored(v.ID) {
		t.Fatal("the task change stored no private output")
	}
	wantNoOutput(t, f.eng, bob, v.ID, "by another principal")
	out, err := f.eng.TakeOutput(context.Background(), alice, v.ID)
	if err != nil || string(out) != `{"value":"1","token":"tok-a"}` {
		t.Errorf("take = %s, %v; want the task's unredacted output", out, err)
	}
	wantNoOutput(t, f.eng, alice, v.ID, "a second time")
}
