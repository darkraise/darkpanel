package lifecycle

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

func TestUndoUndoesTheLastChangesNewestFirst(t *testing.T) {
	u := newUfx(t)
	ctx := context.Background()
	first := u.change(ufxOp{ID: "a", Value: "1"})
	second := u.change(ufxOp{ID: "a", Value: "2"}, ufxOp{ID: "b", Value: "x"})

	_, err := u.eng.Undo(ctx, bob, first.ID, nil)
	wantRefusal(t, err, errcode.UndoConflict, "lock ufx was taken by a later change, "+second.Action+" (change "+second.ID+"); undo that one first")

	u.sqlExec("UPDATE core_changes SET parent_change_id = 'comp1' WHERE id = ?", second.ID)
	_, err = u.eng.Undo(ctx, bob, first.ID, nil)
	wantRefusal(t, err, errcode.UndoConflict, "(change "+second.ID+", a step of composite comp1); undo or repair the composite first")
	u.sqlExec("UPDATE core_changes SET parent_change_id = NULL WHERE id = ?", second.ID)

	// The network never shows a change whose action it does not know, so nor does this.
	u.sqlExec("UPDATE core_changes SET action = 'gone.item.set' WHERE id = ?", second.ID)
	_, err = u.eng.Undo(ctx, bob, first.ID, nil)
	wantRefusal(t, err, errcode.UndoConflict, "lock ufx was taken by a later change")
	if strings.Contains(err.Error(), "gone.item.set") || strings.Contains(err.Error(), second.ID) {
		t.Errorf("the refusal names a change that the network hides: %v", err)
	}
	u.sqlExec("UPDATE core_changes SET action = ? WHERE id = ?", second.Action, second.ID)

	v, err := u.eng.Undo(ctx, bob, second.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v.State != core.StateUndoing || v.Owner != core.OwnerUndo {
		t.Fatalf("undo answered %s owned by %q, want undoing owned by undo", v.State, v.Owner)
	}
	if v = u.settled(second.ID); v.State != core.StateReverted || v.Owner != "" {
		t.Fatalf("after the undo: %s owned by %q, want reverted and unowned", v.State, v.Owner)
	}
	for seq := 1; seq <= 2; seq++ {
		if s := u.journalEffect(second.ID, seq).State; s != core.EffectUndone {
			t.Errorf("effect %d is %s, want undone", seq, s)
		}
	}
	if got, ok := u.store.get("a"); !ok || got != "1" {
		t.Errorf("object a = %q (present %v), want 1", got, ok)
	}
	if _, ok := u.store.get("b"); ok {
		t.Error("object b is still there")
	}

	if _, err := u.eng.Undo(ctx, bob, first.ID, nil); err != nil {
		t.Fatalf("undo of the first change once the second was undone: %v", err)
	}
	if v = u.settled(first.ID); v.State != core.StateReverted {
		t.Fatalf("first change = %s, want reverted", v.State)
	}
	if _, ok := u.store.get("a"); ok {
		t.Error("object a is still there")
	}
	if n := u.count("SELECT count(*) FROM core_locks"); n != 0 {
		t.Errorf("locks = %d, want none", n)
	}
	if n := u.count("SELECT coalesce(max(epoch), 0) FROM core_lock_epochs WHERE key = ?", ufxKey); n != 0 {
		t.Errorf("epoch of %s = %d, want 0 once both changes gave theirs back", ufxKey, n)
	}
	want := []string{"apply/ok", "apply/ok", "undo/ok", "undo/ok", "undo/ok", "undo/ok"}
	if got := u.phases(); !reflect.DeepEqual(got, want) {
		t.Errorf("journal = %v, want %v", got, want)
	}

	v, err = u.eng.Undo(ctx, bob, second.ID, nil)
	if err != nil || v.State != core.StateReverted {
		t.Fatalf("a repeated undo = %s, %v; want the reverted change", v.State, err)
	}
	if n := len(u.phases()); n != len(want) {
		t.Errorf("a repeated undo journaled %d entries", n-len(want))
	}
}

func TestUndoStopsAtAConflict(t *testing.T) {
	u := newUfx(t)
	c := u.change(ufxOp{ID: "a", Value: "1"}, ufxOp{ID: "b", Value: "1"})
	u.store.set("b", "changed")
	if _, err := u.eng.Undo(context.Background(), bob, c.ID, nil); err != nil {
		t.Fatal(err)
	}
	v := u.settled(c.ID)
	if v.State != core.StateNeedsRepair || v.Error == nil || v.Error.Code != string(errcode.NeedsRepair) {
		t.Fatalf("change = %s with error %+v, want needs_repair with core.needs_repair", v.State, v.Error)
	}
	if !strings.Contains(v.Error.Message, "effect 2") {
		t.Errorf("message %q does not name effect 2", v.Error.Message)
	}
	b := u.journalEffect(c.ID, 2)
	if b.State != core.EffectUnresolved || b.Reason != core.ReasonConflict || b.Current == nil ||
		!strings.Contains(string(b.Current.State), "changed") {
		t.Errorf("effect 2 = %s (%s), current %v; want unresolved conflict observing the changed value", b.State, b.Reason, b.Current)
	}
	if s := u.journalEffect(c.ID, 1).State; s != core.EffectMade {
		t.Errorf("effect 1 = %s, want made: an earlier effect is never undone past a conflict", s)
	}
	if got, _ := u.store.get("a"); got != "1" {
		t.Errorf("object a = %q, want 1", got)
	}
	if n := u.count("SELECT count(*) FROM core_locks WHERE owner = ?", c.ID); n != 1 {
		t.Errorf("locks held by the change = %d, want 1: needs_repair keeps them", n)
	}
	if got := u.phases(); got[len(got)-1] != "undo/error/core.needs_repair" {
		t.Errorf("journal = %v, want it to end with undo/error/core.needs_repair", got)
	}
}

// A change that failed before it did anything has given its epoch back. Its undo
// is refused and leaves it failed, and the later change can be undone still.
func TestUndoOfAFailedChangeKeepsTheNextUndoable(t *testing.T) {
	u := newUfx(t)
	ctx := context.Background()
	u.store.refuse = errors.New("ufx: refused")
	failed := u.apply(alice, u.plan(alice, refUfx, `{"ops":[{"id":"a","value":"1"}]}`).PlanID, core.ApplyOptions{})
	if failed.State != core.StateFailed {
		t.Fatalf("change = %s, want failed", failed.State)
	}
	u.store.refuse = nil
	later := u.change(ufxOp{ID: "a", Value: "1"})
	if _, err := u.eng.Undo(ctx, alice, failed.ID, nil); errcode.From(err).Code != errcode.ChangeNotPending || !strings.Contains(err.Error(), "nothing that it did is left") {
		t.Errorf("undo of a change that left nothing: %v, want %s", err, errcode.ChangeNotPending)
	}
	if v := u.settled(failed.ID); v.State != core.StateFailed {
		t.Errorf("the failed change is %s after the refused undo, want failed", v.State)
	}
	if _, err := u.eng.Undo(ctx, alice, later.ID, nil); err != nil {
		t.Fatal(err)
	}
	if v := u.settled(later.ID); v.State != core.StateReverted {
		t.Fatalf("the undone change is %s, want reverted", v.State)
	}
	if _, ok := u.store.get("a"); ok {
		t.Error("object a is still there")
	}
}

func TestUndoStopsAtAnAcceptedEffect(t *testing.T) {
	u := newUfx(t)
	c := u.change(ufxOp{ID: "a", Value: "1"}, ufxOp{ID: "b", Value: "1"}, ufxOp{ID: "d", Value: "1"})
	u.sqlExec(`UPDATE core_effects SET state = ?, resolution = ?, current_json = post_json
		WHERE change_id = ? AND seq = 2`, string(core.EffectAccepted), core.ResolutionAccept, c.ID)
	if _, err := u.eng.Undo(context.Background(), bob, c.ID, nil); err != nil {
		t.Fatal(err)
	}
	if v := u.settled(c.ID); v.State != core.StateKept {
		t.Fatalf("change = %s, want kept", v.State)
	}
	want := map[int]core.EffectState{1: core.EffectMade, 2: core.EffectAccepted, 3: core.EffectUndone}
	for seq, s := range want {
		if got := u.journalEffect(c.ID, seq).State; got != s {
			t.Errorf("effect %d = %s, want %s", seq, got, s)
		}
	}
	if _, ok := u.store.get("d"); ok {
		t.Error("object d, the newest effect, was not undone")
	}
	if got, _ := u.store.get("a"); got != "1" {
		t.Errorf("object a = %q, want 1: effects before the accepted one stay", got)
	}
	if n := u.count("SELECT count(*) FROM core_locks"); n != 0 {
		t.Errorf("locks = %d, want none: kept releases them", n)
	}
	if n := u.count("SELECT coalesce(max(epoch), 0) FROM core_lock_epochs WHERE key = ?", ufxKey); n != 1 {
		t.Errorf("epoch = %d, want 1: a kept change gives nothing back", n)
	}
}

func TestUndoInverseOutcomes(t *testing.T) {
	cases := []struct {
		name   string
		before string // the object's value before the change; "" when absent
		op     ufxOp
		mode   string
		state  core.EffectState
		reason string
		change string
		value  string // the object's value after the undo; "" when absent
	}{
		{"a local inverse", "1", ufxOp{ID: "a", Value: "2"}, "", core.EffectUndone, "", core.StateReverted, "1"},
		{"an inverse that recreates a deleted object", "1", ufxOp{ID: "a"}, "", core.EffectUndone, "", core.StateReverted, "1"},
		{"the undo of a creation", "", ufxOp{ID: "a", Value: "2"}, "", core.EffectUndone, "", core.StateReverted, ""},
		{"a definite refusal", "1", ufxOp{ID: "a", Value: "2"}, "definite", core.EffectMade, "", core.StateNeedsRepair, "2"},
		{"a local inverse failing before its write", "1", ufxOp{ID: "a", Value: "2"}, "fail", core.EffectMade, "", core.StateNeedsRepair, "2"},
		{"a local inverse failing after its write", "1", ufxOp{ID: "a", Value: "2"}, "fail-after-write",
			core.EffectUnresolved, core.ReasonAmbiguous, core.StateNeedsRepair, "1"},
		{"an inverse that changed nothing", "1", ufxOp{ID: "a", Value: "2"}, "noop",
			core.EffectUnresolved, core.ReasonConflict, core.StateNeedsRepair, "2"},
		{"a remote inverse failing", "1", ufxOp{ID: "a", Value: "2", InverseRemote: true}, "fail",
			core.EffectUnresolved, core.ReasonUncertain, core.StateNeedsRepair, "2"},
		{"a remote inverse refused definitely", "1", ufxOp{ID: "a", Value: "2", InverseRemote: true}, "definite",
			core.EffectMade, "", core.StateNeedsRepair, "2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := newUfx(t)
			if tc.before != "" {
				u.store.set("a", tc.before)
			}
			c := u.change(tc.op)
			u.store.inverse["a"] = tc.mode
			u.clock.Advance(time.Minute)
			if _, err := u.eng.Undo(context.Background(), bob, c.ID, nil); err != nil {
				t.Fatal(err)
			}
			v := u.settled(c.ID)
			eff := u.journalEffect(c.ID, 1)
			if eff.State != tc.state || eff.Reason != tc.reason || v.State != tc.change {
				t.Fatalf("effect %s (%q), change %s; want effect %s (%q), change %s",
					eff.State, eff.Reason, v.State, tc.state, tc.reason, tc.change)
			}
			got, ok := u.store.get("a")
			if got != tc.value || ok != (tc.value != "") {
				t.Errorf("object a = %q (present %v), want %q", got, ok, tc.value)
			}
			if tc.op.Value == "" && eff.UndoResource != "ufx.item:a" {
				t.Errorf("UndoResource = %q, want the recreated object ufx.item:a", eff.UndoResource)
			}
			if tc.op.InverseRemote && tc.state == core.EffectUnresolved &&
				!eff.CommitBy.Equal(u.clock.Now().Add(2*time.Minute)) {
				t.Errorf("CommitBy = %v, want the inverse's start plus CommitWait", eff.CommitBy)
			}
			wantLocks := 0
			if tc.change == core.StateNeedsRepair {
				wantLocks = 1
				if v.Error == nil || v.Error.Code != string(errcode.NeedsRepair) {
					t.Errorf("error = %+v, want core.needs_repair", v.Error)
				}
			}
			if n := u.count("SELECT count(*) FROM core_locks WHERE owner = ?", c.ID); n != wantLocks {
				t.Errorf("locks held = %d, want %d", n, wantLocks)
			}
		})
	}
}

// TestUndoSaysWhyItStopped: a change whose undo stopped keeps the reason in
// its error, with the reason's code as the cause. An error without a code
// goes to the log alone.
func TestUndoSaysWhyItStopped(t *testing.T) {
	for _, tc := range []struct {
		name, mode  string
		unobserved  bool
		cause       errcode.Code
		message     string
		notToAnyone string
	}{
		{name: "a refusal with a code", mode: "coded", cause: errcode.DockerInUse, message: "effect 1 (ufx.item:a), which is made: object a is in use"},
		{name: "a refusal without a code", mode: "definite", cause: errcode.Internal, message: "which is made: Internal error", notToAnyone: "was refused"},
		{name: "a failure after the write", mode: "fail-after-write", cause: errcode.Internal,
			message: "which is unresolved: Internal error; unresolved effects: 1 ufx.item:a (ambiguous)", notToAnyone: "after its write"},
		{name: "an object that cannot be observed", unobserved: true, cause: errcode.Internal, message: "which is made: Internal error", notToAnyone: "cannot observe"},
		{name: "an inverse that changed nothing", mode: "noop", message: "which is unresolved; unresolved effects: 1 ufx.item:a (conflict)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := newUfx(t)
			c := u.change(ufxOp{ID: "a", Value: "1"})
			u.store.inverse["a"], u.store.observeErr["a"] = tc.mode, tc.unobserved
			if _, err := u.eng.Undo(context.Background(), bob, c.ID, nil); err != nil {
				t.Fatal(err)
			}
			v := u.settled(c.ID)
			if v.State != core.StateNeedsRepair || v.Error == nil || v.Error.Code != string(errcode.NeedsRepair) || v.Error.Cause != string(tc.cause) {
				t.Fatalf("change = %s with error %+v, want needs_repair caused by %q", v.State, v.Error, tc.cause)
			}
			if !strings.Contains(v.Error.Message, tc.message) || tc.notToAnyone != "" && strings.Contains(v.Error.Message, tc.notToAnyone) {
				t.Errorf("message %q, want %q and not %q", v.Error.Message, tc.message, tc.notToAnyone)
			}
		})
	}
}

// The undo of a task action runs in a unit, whose result says why it stopped.
func TestTaskUndoSaysWhyItStopped(t *testing.T) {
	f := newTaskFixture(t)
	f.taskProcess()
	id := f.taskApplyStart(refTskInstall, `{"name":"a","value":"1"}`).ID
	f.taskUntil(id, core.StateCompleted)
	f.tsk.inverseErr = core.Definite(errcode.New(errcode.DockerImageGone, "the image is no longer on this host"))
	if _, err := f.eng.Undo(context.Background(), bob, id, nil); err != nil {
		t.Fatal(err)
	}
	v := f.taskUntil(id, core.StateNeedsRepair)
	if v.Error == nil || v.Error.Cause != string(errcode.DockerImageGone) || !strings.Contains(v.Error.Message, "the image is no longer on this host") {
		t.Errorf("error = %+v, want the refusal of the undo in its unit", v.Error)
	}
}

func TestUndoResumesAnInterruptedInverse(t *testing.T) {
	cases := []struct {
		name          string
		inverseRemote bool
		found         string // the object's value at the restart; "" leaves it as the change made it
		state         core.EffectState
		reason        string
		change        string
		value         string
	}{
		{"the inverse had finished", false, "1", core.EffectUndone, "", core.StateReverted, "1"},
		{"the inverse had not run", false, "", core.EffectUndone, "", core.StateReverted, "1"},
		{"the object changed since", false, "9", core.EffectUnresolved, core.ReasonAmbiguous, core.StateNeedsRepair, "9"},
		{"a remote inverse", true, "1", core.EffectUnresolved, core.ReasonUncertain, core.StateNeedsRepair, "1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := newUfx(t)
			u.store.set("a", "1")
			c := u.change(ufxOp{ID: "a", Value: "2", InverseRemote: tc.inverseRemote})
			// The process died while the inverse ran: the effect is undoing
			// and the change kept its locks.
			u.sqlExec(`UPDATE core_effects SET state = ?, undo_to_json = '{"state":{"value":"1"}}'
				WHERE change_id = ? AND seq = 1`, string(core.EffectUndoing), c.ID)
			u.setNeedsRepair(c.ID, ufxKey)
			if tc.found != "" {
				u.store.set("a", tc.found)
			}
			u.restart()
			u.recoverAll()
			if _, err := u.eng.Undo(context.Background(), bob, c.ID, nil); err != nil {
				t.Fatal(err)
			}
			v := u.settled(c.ID)
			eff := u.journalEffect(c.ID, 1)
			if eff.State != tc.state || eff.Reason != tc.reason || v.State != tc.change {
				t.Fatalf("effect %s (%q), change %s; want effect %s (%q), change %s",
					eff.State, eff.Reason, v.State, tc.state, tc.reason, tc.change)
			}
			if got, _ := u.store.get("a"); got != tc.value {
				t.Errorf("object a = %q, want %q", got, tc.value)
			}
		})
	}
}

func TestUndoRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(u *ufxFixture, c core.ChangeView)
		code  errcode.Code
		part  string
	}{
		{"an unresolved effect", func(u *ufxFixture, c core.ChangeView) {
			u.setNeedsRepair(c.ID, ufxKey)
			u.setEffectState(c.ID, 1, core.EffectUnresolved, core.ReasonUncertain)
		}, errcode.NeedsRepair, "resolve its effects first"},
		{"a recovery handler that has not finished", func(u *ufxFixture, c core.ChangeView) {
			u.setNeedsRepair(c.ID, ufxKey)
			u.sqlExec("UPDATE core_changes SET recovery_retry = 1 WHERE id = ?", c.ID)
		}, errcode.NeedsRepair, "repair it: its recovery handler has not finished"},
		{"an owned change", func(u *ufxFixture, c core.ChangeView) {
			u.sqlExec("UPDATE core_changes SET recovery_owner = ? WHERE id = ?", core.OwnerResolve, c.ID)
		}, errcode.ChangeBusy, "owned by resolve"},
		{"a step of a composite", func(u *ufxFixture, c core.ChangeView) {
			u.sqlExec("UPDATE core_changes SET parent_change_id = 'COMPOSITE1' WHERE id = ?", c.ID)
		}, errcode.ChangeBusy, "COMPOSITE1"},
		{"a repair change", func(u *ufxFixture, c core.ChangeView) {
			u.sqlExec(`UPDATE core_plans SET repairs = 'TARGET1'
				WHERE id = (SELECT plan_id FROM core_changes WHERE id = ?)`, c.ID)
		}, errcode.ChangeBusy, "TARGET1"},
		{"an abandoned change", func(u *ufxFixture, c core.ChangeView) {
			u.sqlExec("UPDATE core_changes SET state = ? WHERE id = ?", core.StateAbandoned, c.ID)
		}, errcode.ChangeNotPending, "abandoned"},
		{"a lock another owner holds", func(u *ufxFixture, _ core.ChangeView) {
			u.sqlExec("INSERT INTO core_locks (key, owner) VALUES (?, 'someone')", ufxKey)
		}, errcode.LockHeld, "someone"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := newUfx(t)
			c := u.change(ufxOp{ID: "a", Value: "1"})
			tc.setup(u, c)
			before := u.state(c.ID)
			_, err := u.eng.Undo(context.Background(), bob, c.ID, nil)
			wantRefusal(t, err, tc.code, tc.part)
			if s := u.state(c.ID); s != before {
				t.Errorf("state = %s after the refusal, want %s", s, before)
			}
			if got, _ := u.store.get("a"); got != "1" {
				t.Errorf("object a = %q, want 1", got)
			}
		})
	}
}

func TestUndoRefusesWhatItCannotUndo(t *testing.T) {
	u := newUfx(t)
	ctx := context.Background()
	reset := u.apply(alice, u.plan(alice, refUfxReset, `{"id":"a"}`).PlanID, core.ApplyOptions{})
	_, err := u.eng.Undo(ctx, bob, reset.ID, nil)
	wantRefusal(t, err, errcode.ChangeNotPending, "cannot be undone")
	take := u.apply(alice, u.plan(alice, refUfxTake, `{"id":"a"}`).PlanID, core.ApplyOptions{})
	_, err = u.eng.Undo(ctx, bob, take.ID, nil)
	wantRefusal(t, err, errcode.ChangeNotPending, "cannot be undone; use ufx.item.reset instead")
	_, err = u.eng.Undo(ctx, bob, "NOPE", nil)
	wantCode(t, err, errcode.ChangeNotFound)
}

func TestUndoOfAStep(t *testing.T) {
	ctx := context.Background()
	t.Run("by its composite", func(t *testing.T) {
		u := newUfx(t)
		c := u.change(ufxOp{ID: "a", Value: "1"})
		u.sqlExec("UPDATE core_changes SET parent_change_id = 'COMPOSITE1' WHERE id = ?", c.ID)
		call := &core.CallContext{ParentChangeID: "COMPOSITE1", ParentAction: "cfx.deploy.add", StepID: "one"}
		if _, err := u.eng.Undo(ctx, recoveryPrincipal, c.ID, call); err != nil {
			t.Fatal(err)
		}
		if v := u.settled(c.ID); v.State != core.StateReverted {
			t.Fatalf("step = %s, want reverted", v.State)
		}
	})
	t.Run("as its repair", func(t *testing.T) {
		u := newUfx(t)
		c := u.change(ufxOp{ID: "a", Value: "1"})
		u.sqlExec("UPDATE core_changes SET parent_change_id = 'COMPOSITE1' WHERE id = ?", c.ID)
		u.setNeedsRepair(c.ID, ufxKey)
		if _, err := u.eng.Undo(ctx, bob, c.ID, nil); err != nil {
			t.Fatal(err)
		}
		if v := u.settled(c.ID); v.State != core.StateReverted {
			t.Fatalf("step = %s, want reverted", v.State)
		}
	})
}

func TestUndoAnEarlierChangeAfterALaterOneWasUndone(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (*ufxFixture, core.ChangeView) {
		u := newUfx(t)
		first := u.change(ufxOp{ID: "a", Value: "1"})
		second := u.change(ufxOp{ID: "a", Value: "2"})
		if _, err := u.eng.Undo(ctx, bob, second.ID, nil); err != nil {
			t.Fatal(err)
		}
		if v := u.settled(second.ID); v.State != core.StateReverted {
			t.Fatalf("second change = %s, want reverted", v.State)
		}
		return u, first
	}
	t.Run("a local inverse failing before its write", func(t *testing.T) {
		u, first := setup(t)
		u.store.inverse["a"] = "fail"
		if _, err := u.eng.Undo(ctx, bob, first.ID, nil); err != nil {
			t.Fatal(err)
		}
		if v := u.settled(first.ID); v.State != core.StateNeedsRepair {
			t.Fatalf("first change = %s, want needs_repair", v.State)
		}
		if eff := u.journalEffect(first.ID, 1); eff.State != core.EffectMade || eff.Reason != "" {
			t.Fatalf("effect 1 = %s (%q), want made with no reason", eff.State, eff.Reason)
		}
		if got, _ := u.store.get("a"); got != "1" {
			t.Errorf("object a = %q, want 1", got)
		}
		u.store.inverse["a"] = ""
		if _, err := u.eng.Undo(ctx, bob, first.ID, nil); err != nil {
			t.Fatalf("the undo run again: %v", err)
		}
		if v := u.settled(first.ID); v.State != core.StateReverted {
			t.Fatalf("first change = %s, want reverted", v.State)
		}
		if _, ok := u.store.get("a"); ok {
			t.Error("object a is still there")
		}
	})
	t.Run("a resumed inverse that had not run", func(t *testing.T) {
		u, first := setup(t)
		u.sqlExec(`UPDATE core_effects SET state = ?, undo_to_json = '{"state":null}' WHERE change_id = ? AND seq = 1`,
			string(core.EffectUndoing), first.ID)
		u.setNeedsRepair(first.ID, ufxKey)
		u.restart()
		u.recoverAll()
		if _, err := u.eng.Undo(ctx, bob, first.ID, nil); err != nil {
			t.Fatal(err)
		}
		if v := u.settled(first.ID); v.State != core.StateReverted {
			t.Fatalf("first change = %s, want reverted", v.State)
		}
		if eff := u.journalEffect(first.ID, 1); eff.State != core.EffectUndone {
			t.Errorf("effect 1 = %s (%q), want undone", eff.State, eff.Reason)
		}
		if _, ok := u.store.get("a"); ok {
			t.Error("object a is still there")
		}
	})
}

// TestUndoCheck shows that a handler's UndoCheck refuses an undo before the
// engine claims it: the change stays completed, unowned and unlocked, and
// nothing is journalled or inverted.
func TestUndoCheck(t *testing.T) {
	ctx := context.Background()
	checks := func(u *ufxFixture) int {
		u.store.mu.Lock()
		defer u.store.mu.Unlock()
		return u.store.undoChecks
	}
	refuse := func(u *ufxFixture, err error) {
		u.store.mu.Lock()
		defer u.store.mu.Unlock()
		u.store.undoCheck = func([]core.Effect) error { return err }
	}
	refusal := errcode.New(errcode.ChangeBusy, "the object holds work")

	t.Run("a refusal leaves the change as it was", func(t *testing.T) {
		u := newUfx(t)
		c := u.change(ufxOp{ID: "a", Value: "1"})
		var got []core.Effect
		u.store.mu.Lock()
		u.store.undoCheck = func(effects []core.Effect) error { got = effects; return core.Definite(refusal) }
		u.store.mu.Unlock()
		before := len(u.phases())
		v, err := u.eng.Undo(ctx, bob, c.ID, nil)
		wantRefusal(t, err, errcode.ChangeBusy, "the object holds work")
		if v.ID != "" {
			t.Errorf("the refused undo answered the change %+v, want none", v)
		}
		if len(got) != 1 || got[0].ChangeID != c.ID || got[0].State != core.EffectMade {
			t.Errorf("UndoCheck got the effects %+v, want the change's one made effect", got)
		}
		now, err := u.eng.Change(ctx, c.ID)
		if err != nil || now.State != core.StateCompleted || now.Owner != "" {
			t.Fatalf("after the refusal: %s owned by %q (%v), want completed and unowned", now.State, now.Owner, err)
		}
		if n := u.count("SELECT count(*) FROM core_locks WHERE owner = ?", c.ID); n != 0 {
			t.Errorf("locks held by the change = %d, want none", n)
		}
		if phases := u.phases(); len(phases) != before {
			t.Errorf("the refused undo journalled %v", phases[before:])
		}
		if s := u.journalEffect(c.ID, 1).State; s != core.EffectMade {
			t.Errorf("effect 1 is %s, want made: Inverse must not run", s)
		}
		if value, ok := u.store.get("a"); !ok || value != "1" {
			t.Errorf("object a = %q (present %v), want 1", value, ok)
		}

		refuse(u, nil)
		if _, err := u.eng.Undo(ctx, bob, c.ID, nil); err != nil {
			t.Fatal(err)
		}
		if v := u.settled(c.ID); v.State != core.StateReverted {
			t.Fatalf("with the check answering nil the undo ended %s, want reverted", v.State)
		}
	})

	t.Run("the engine's own rules answer first", func(t *testing.T) {
		u := newUfx(t)
		c := u.change(ufxOp{ID: "a", Value: "1"})
		u.store.set("a", "changed")
		if _, err := u.eng.Undo(ctx, bob, c.ID, nil); err != nil {
			t.Fatal(err)
		}
		if v := u.settled(c.ID); v.State != core.StateNeedsRepair {
			t.Fatalf("change = %s, want needs_repair with an unresolved effect", v.State)
		}
		refuse(u, refusal)
		asked := checks(u)
		_, err := u.eng.Undo(ctx, bob, c.ID, nil)
		wantRefusal(t, err, errcode.NeedsRepair, "unresolved effect")
		if checks(u) != asked {
			t.Error("UndoCheck was asked about a change the engine's own rules refuse")
		}
	})

	// repaired is a change of a and b in needs_repair, which its undo left
	// there at effect seq in state want, and whose UndoCheck refuses now.
	repaired := func(t *testing.T, stop func(u *ufxFixture), seq int, want core.EffectState) (*ufxFixture, string) {
		t.Helper()
		u := newUfx(t)
		c := u.change(ufxOp{ID: "a", Value: "1"}, ufxOp{ID: "b", Value: "1"})
		stop(u)
		if _, err := u.eng.Undo(ctx, bob, c.ID, nil); err != nil {
			t.Fatal(err)
		}
		if v, s := u.settled(c.ID), u.journalEffect(c.ID, seq).State; v.State != core.StateNeedsRepair || s != want {
			t.Fatalf("change = %s with effect %d %s, want needs_repair with it %s", v.State, seq, s, want)
		}
		refuse(u, refusal)
		return u, c.ID
	}
	// repair repairs change id and fails unless it ends in state.
	repair := func(t *testing.T, u *ufxFixture, id, state string) {
		t.Helper()
		if _, err := u.eng.Repair(ctx, bob, id, core.RepairRequest{}); err != nil {
			t.Fatalf("Repair: %v", err)
		}
		if v := u.settled(id); v.State != state {
			t.Fatalf("the repair ended %s: %+v, want %s", v.State, v.Error, state)
		}
	}

	t.Run("the repair of a change with an accepted effect", func(t *testing.T) {
		u, id := repaired(t, func(u *ufxFixture) { u.store.set("b", "changed") }, 2, core.EffectUnresolved)
		if _, err := u.eng.Resolve(ctx, bob, id, 2, core.ResolveRequest{Resolution: core.ResolutionAccept}); err != nil {
			t.Fatal(err)
		}
		repair(t, u, id, core.StateKept)
		if n := u.count("SELECT count(*) FROM core_locks"); n != 0 {
			t.Errorf("locks = %d, want none once the change is kept", n)
		}
	})

	t.Run("the repair of a change whose object is gone", func(t *testing.T) {
		u, id := repaired(t, func(u *ufxFixture) { u.store.inverse["b"] = "definite" }, 2, core.EffectMade)
		u.store.set("b", "")
		repair(t, u, id, core.StateNeedsRepair)
		if _, err := u.eng.Resolve(ctx, bob, id, 2, core.ResolveRequest{Resolution: core.ResolutionReconcile}); err != nil {
			t.Fatal(err)
		}
		repair(t, u, id, core.StateReverted)
	})

	t.Run("the check answers before the undo window rule", func(t *testing.T) {
		u := newUfx(t)
		first := u.change(ufxOp{ID: "a", Value: "1"})
		u.change(ufxOp{ID: "a", Value: "2"})
		refuse(u, refusal)
		_, err := u.eng.Undo(ctx, bob, first.ID, nil)
		wantRefusal(t, err, errcode.ChangeBusy, "the object holds work")
		refuse(u, nil)
		_, err = u.eng.Undo(ctx, bob, first.ID, nil)
		wantRefusal(t, err, errcode.UndoConflict, "lock ufx was taken by a later change")
	})
}

// TestTaskUndoCheck shows that the undo of a task change asks the action's
// UndoCheck too, in the agent and before it starts a unit: Inverse, which
// refuses for the same reason, would run after the claim and leave the
// change in needs_repair with its locks held.
func TestTaskUndoCheck(t *testing.T) {
	ctx := context.Background()
	refusal := core.Definite(errcode.New(errcode.DockerImageGone, "the image is no longer on this host"))
	// installed is a fixture with a completed tsk.pkg.install, whose
	// UndoCheck answers check; asked counts its calls.
	installed := func(t *testing.T, check func(ctx context.Context) error) (f *taskFixture, id string, asked *int) {
		t.Helper()
		f, asked = newTaskFixture(t), new(int)
		f.taskProcess()
		v := f.taskApplyStart(refTskInstall, `{"name":"a","value":"1"}`)
		f.taskUntil(v.ID, core.StateCompleted)
		f.tsk.undoCheck = func(ctx context.Context, effects []core.Effect) error {
			*asked++
			if len(effects) != 1 || effects[0].ChangeID != v.ID || effects[0].State != core.EffectMade {
				t.Errorf("UndoCheck got the effects %+v, want the change's one made effect", effects)
			}
			return check(ctx)
		}
		return f, v.ID, asked
	}
	// untouched fails unless change id is still completed, its unit of the
	// apply is the only one that ran and its locks are free.
	untouched := func(t *testing.T, f *taskFixture, id string) {
		t.Helper()
		v, err := f.eng.Change(ctx, id)
		if err != nil || v.State != core.StateCompleted || v.Owner != "" {
			t.Errorf("after the refusal: %s owned by %q (%v), want completed and unowned", v.State, v.Owner, err)
		}
		if n := f.count("SELECT count(*) FROM core_locks WHERE owner = ?", id); n != 0 {
			t.Errorf("the change holds %d locks, want none", n)
		}
		if n := f.count("SELECT count(*) FROM core_task_runs WHERE change_id = ? AND op = ?", id, core.TaskOpUndo); n != 0 {
			t.Errorf("the refused undo recorded %d task runs", n)
		}
		if units := f.units.startedUnits(); len(units) != 1 {
			t.Errorf("units started: %q, want the apply's alone", units)
		}
		if got := f.tsk.get("a"); got != "1" {
			t.Errorf("item a = %q, want 1", got)
		}
	}

	t.Run("a refusal leaves the change as it was", func(t *testing.T) {
		refused := refusal
		f, id, asked := installed(t, func(context.Context) error { return refused })
		_, err := f.eng.Undo(ctx, bob, id, nil)
		wantRefusal(t, err, errcode.DockerImageGone, "no longer on this host")
		untouched(t, f, id)
		refused = nil
		if _, err := f.eng.Undo(ctx, bob, id, nil); err != nil {
			t.Fatal(err)
		}
		f.taskUntil(id, core.StateReverted)
		if *asked != 2 || f.tsk.get("a") != "" {
			t.Errorf("UndoCheck ran %d times and item a = %q, want 2 and the undone item", *asked, f.tsk.get("a"))
		}
	})

	t.Run("not asked about a repair, which is the undo", func(t *testing.T) {
		f, id, asked := installed(t, func(context.Context) error { return refusal })
		f.setNeedsRepair(id, "tsk")
		if _, err := f.eng.Repair(ctx, bob, id, core.RepairRequest{}); err != nil {
			t.Fatal(err)
		}
		f.taskUntil(id, core.StateReverted)
		if *asked != 0 {
			t.Error("UndoCheck was asked about a change that holds its locks already")
		}
	})

	t.Run("not asked while another owner holds a key", func(t *testing.T) {
		f, id, asked := installed(t, func(context.Context) error { return refusal })
		f.sqlExec("INSERT INTO core_locks (key, owner) VALUES ('tsk', 'backup-run:nightly')")
		_, err := f.eng.Undo(ctx, bob, id, nil)
		wantRefusal(t, err, errcode.LockHeld, "backup run nightly")
		if *asked != 0 {
			t.Error("UndoCheck read a host that the holder of the lock may be changing")
		}
		untouched(t, f, id)
	})

	t.Run("not asked while the last undo's unit runs", func(t *testing.T) {
		f, id, asked := installed(t, func(context.Context) error { return refusal })
		f.recoverExec(`INSERT INTO core_task_runs (change_id, op, attempt, state, started_at) VALUES (?, ?, 1, ?, ?)`,
			id, core.TaskOpUndo, taskRowFailed, formatTime(f.clock.Now()))
		f.units.set(TaskUnitName(id, core.TaskOpUndo, 1), true)
		_, err := f.eng.Undo(ctx, bob, id, nil)
		wantRefusal(t, err, errcode.ChangeBusy, "still active")
		if *asked != 0 {
			t.Error("UndoCheck ran beside the change's own undo unit")
		}
	})

	t.Run("a check that runs out of time decides nothing", func(t *testing.T) {
		f, id, asked := installed(t, func(ctx context.Context) error {
			if d, ok := ctx.Deadline(); !ok || time.Until(d) > SyncAnswer {
				t.Errorf("the check may run until %v (%t), want at most %s: the caller waits for its answer", d, ok, SyncAnswer)
			}
			<-ctx.Done()
			return errcode.Wrap(errcode.Unavailable, ctx.Err(), "Docker did not answer")
		})
		f.eng.cfg.SyncAnswer = 20 * time.Millisecond
		if _, err := f.eng.Undo(ctx, bob, id, nil); err != nil {
			t.Fatalf("the undo was refused although nothing speaks against it: %v", err)
		}
		f.taskUntil(id, core.StateReverted)
		if *asked != 1 {
			t.Errorf("UndoCheck ran %d times, want once", *asked)
		}
	})
}
