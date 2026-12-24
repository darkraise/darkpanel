package lifecycle

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

var refCfuAdd = core.ActionRef{Name: "cfu.deploy.add", Version: 1} // reverse with CompositeUndo: a, b, c

type cfuModule struct{}

func (cfuModule) Manifest() core.Manifest {
	return core.Manifest{ID: "cfu", Version: 1, Actions: []core.ActionDef{
		core.DefineComposite(core.ActionSpec{Name: refCfuAdd.Name, Version: 1, Unwind: core.UnwindReverse, CompositeUndo: true},
			cfxComposer{steps: func() []core.Step {
				return []core.Step{
					cstStep("a", refCstAdd, `{"name":"${input.name}-a","value":"1"}`),
					cstStep("b", refCstAdd, `{"name":"${input.name}-b","value":"2"}`, "a"),
					cstStep("c", refCstAdd, `{"name":"${input.name}-c","value":"3"}`, "b"),
				}
			}}),
	}}
}

func (f *cfxFixture) completedC(ref core.ActionRef, name string) core.ChangeView {
	f.t.Helper()
	v := f.applyC(ref, `{"name":"`+name+`"}`, core.ApplyOptions{})
	if v = f.await(v.ID, core.StateCompleted, core.StateFailed, core.StateNeedsRepair, core.StateReverted); v.State != core.StateCompleted {
		f.t.Fatalf("%s: %s (%+v), want completed", ref, v.State, v.Error)
	}
	return v
}

// agentUndoOrder is the step ids of composite id in the order the agent
// journaled their children's undos.
func (f *cfxFixture) agentUndoOrder(id string) []string {
	f.t.Helper()
	step := map[string]string{}
	for sid, s := range f.stepsOf(id) {
		step[s.ChildID] = sid
	}
	rows, err := f.agentDB.Read().Query("SELECT change_id FROM core_journal WHERE phase = ? ORDER BY rowid", phaseUndo)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var order []string
	for rows.Next() {
		var child string
		if err := rows.Scan(&child); err != nil {
			f.t.Fatal(err)
		}
		if sid, ok := step[child]; ok {
			order = append(order, sid)
		}
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	// An undo journals its start and its end.
	return slices.Compact(order)
}

func TestCompletedCompositeUndo(t *testing.T) {
	ctx := context.Background()

	t.Run("undone newest step first", func(t *testing.T) {
		f := newCfxFixture(t, cfuModule{})
		v := f.completedC(refCfuAdd, "web")
		if !v.CompositeUndo {
			t.Error("the change view does not say the composite can be undone")
		}
		u, err := f.ctrl.Undo(ctx, cfxRoot, v.ID, nil)
		if err != nil || u.State != core.StateUndoing {
			t.Fatalf("Undo: %+v, %v; want undoing", u, err)
		}
		if done := f.await(v.ID, core.StateReverted, core.StateNeedsRepair); done.State != core.StateReverted {
			t.Fatalf("composite %s (%+v), want reverted", done.State, done.Error)
		}
		if order := f.agentUndoOrder(v.ID); !slices.Equal(order, []string{"c", "b", "a"}) {
			t.Errorf("children undone in order %v, want c, b, a", order)
		}
		for _, name := range []string{"web-a", "web-b", "web-c"} {
			if _, ok := f.host.item(name); ok {
				t.Errorf("item %s is still on the host", name)
			}
		}
		if owner := f.lockOwner("composite:cfu"); owner != "" {
			t.Errorf("lock composite:cfu held by %s after the undo", owner)
		}
		if again, err := f.ctrl.Undo(ctx, cfxRoot, v.ID, nil); err != nil || again.State != core.StateReverted {
			t.Errorf("a second Undo: %+v, %v; want the reverted change", again, err)
		}
	})

	t.Run("refused without the flag", func(t *testing.T) {
		f := newCfxFixture(t)
		v := f.completedC(refCfxAdd, "web")
		if v.CompositeUndo {
			t.Error("a composite without CompositeUndo is shown as undoable")
		}
		if _, err := f.ctrl.Undo(ctx, cfxRoot, v.ID, nil); errcode.From(err).Code != errcode.ChangeNotPending {
			t.Fatalf("Undo: %v, want %s", err, errcode.ChangeNotPending)
		}
		if got := f.await(v.ID, core.StateCompleted); got.State != core.StateCompleted {
			t.Errorf("composite %s, want completed", got.State)
		}
	})

	t.Run("a child with an unresolved effect refuses it", func(t *testing.T) {
		f := newCfxFixture(t, cfuModule{})
		v := f.completedC(refCfuAdd, "web")
		child := f.stepsOf(v.ID)["b"].ChildID
		if _, err := f.agentDB.Writer().Exec("UPDATE core_effects SET state = ? WHERE change_id = ?",
			string(core.EffectUnresolved), child); err != nil {
			t.Fatal(err)
		}
		if _, err := f.ctrl.Undo(ctx, cfxRoot, v.ID, nil); errcode.From(err).Code != errcode.NeedsRepair {
			t.Fatalf("Undo: %v, want %s", err, errcode.NeedsRepair)
		}
		if got, _ := f.ctrl.Change(ctx, v.ID); got.State != core.StateCompleted {
			t.Errorf("composite %s, want completed", got.State)
		}
		if owner := f.lockOwner("composite:cfu"); owner != "" {
			t.Errorf("a refused undo took composite:cfu for %s", owner)
		}
		if _, ok := f.host.item("web-c"); !ok {
			t.Error("a refused undo removed web-c")
		}
	})

	t.Run("a later change on a child's lock refuses it", func(t *testing.T) {
		f := newCfxFixture(t, cfuModule{})
		v := f.completedC(refCfuAdd, "web")
		pl, err := f.agent.Plan(ctx, cfxRoot, refCstAdd, json.RawMessage(`{"name":"other","value":"9"}`), core.PlanOptions{})
		if err != nil {
			t.Fatal(err)
		}
		outside, err := f.agent.Apply(ctx, cfxRoot, pl.PlanID, core.ApplyOptions{})
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.ctrl.Undo(ctx, cfxRoot, v.ID, nil)
		wantCode(t, err, errcode.UndoConflict)
		if !strings.Contains(err.Error(), "step c") || !strings.Contains(err.Error(), "lock cst") {
			t.Errorf("Undo: %v; want the step and the lock named", err)
		}
		if got, _ := f.ctrl.Change(ctx, v.ID); got.State != core.StateCompleted || f.lockOwner("composite:cfu") != "" {
			t.Errorf("composite %s, its lock held by %q; want it completed as before", got.State, f.lockOwner("composite:cfu"))
		}
		if _, ok := f.host.item("web-c"); !ok {
			t.Error("a refused undo removed web-c")
		}

		if _, err := f.agent.Undo(ctx, cfxRoot, outside.ID, nil); err != nil {
			t.Fatal(err)
		}
		f.awaitAgent(outside.ID, core.StateReverted)
		if _, err := f.ctrl.Undo(ctx, cfxRoot, v.ID, nil); err != nil {
			t.Errorf("Undo once the later change is undone: %v", err)
		}
		f.await(v.ID, core.StateReverted)
	})

	t.Run("a child's undo conflict needs repair", func(t *testing.T) {
		f := newCfxFixture(t, cfuModule{})
		v := f.completedC(refCfuAdd, "web")
		f.kids.setRefusal("Undo", errcode.New(errcode.UndoConflict, "lock cst taken by a later change"))
		if _, err := f.ctrl.Undo(ctx, cfxRoot, v.ID, nil); err != nil {
			t.Fatal(err)
		}
		done := f.await(v.ID, core.StateNeedsRepair, core.StateReverted)
		if done.State != core.StateNeedsRepair || done.Error == nil || done.Error.Cause != string(errcode.UndoConflict) {
			t.Fatalf("composite %s (%+v), want needs_repair caused by %s", done.State, done.Error, errcode.UndoConflict)
		}
	})
	// Everybody who reads the composite reads its error and its steps'.
	t.Run("a refused undo keeps a program's words for admins", func(t *testing.T) {
		f := newCfxFixture(t, cfuModule{})
		v := f.completedC(refCfuAdd, "web")
		f.host.mu.Lock()
		f.host.undoErr = core.Definite(errcode.New(errcode.DatabasesEngineRefused, "password hunter2 is refused"))
		f.host.mu.Unlock()
		if _, err := f.ctrl.Undo(ctx, cfxRoot, v.ID, nil); err != nil {
			t.Fatal(err)
		}
		done := f.await(v.ID, core.StateNeedsRepair, core.StateReverted)
		for what, e := range map[string]*core.ChangeError{"the composite": done.Error, "its step": f.stepsOf(v.ID)["c"].Err} {
			if e == nil || !strings.Contains(e.Message, "hunter2") {
				t.Errorf("%s ended with %+v, want the words for admins", what, e)
				continue
			}
			if shown := errcode.ForEveryone(e.Message, e.Code, e.Cause); strings.Contains(shown, "hunter2") || !strings.Contains(shown, string(errcode.NeedsRepair)) {
				t.Errorf("%s shows everybody %q", what, shown)
			}
		}
	})
}
