package lifecycle

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

var (
	refSlow = core.ActionRef{Name: "slow.tree.restore", Version: 1} // says that its Plan may take minutes
	refTree = core.ActionRef{Name: "slow.tree.touch", Version: 1}   // of the same lock key
)

type slowModule struct{ h *slowHandler }

func (m slowModule) Manifest() core.Manifest {
	spec := func(ref core.ActionRef, answer time.Duration) core.ActionSpec {
		return core.ActionSpec{Name: ref.Name, Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
			LockKeys: []string{"tree"}, AnswerTimeout: answer}
	}
	return core.Manifest{ID: "slow", Version: 1, Actions: []core.ActionDef{
		core.DefineMutating[struct{}, struct{}](spec(refSlow, 2*time.Minute), m.h),
		core.DefineMutating[struct{}, struct{}](spec(refTree, 0), &slowHandler{}),
	}}
}

// slowHandler changes one object, of which its plan never sees anything.
// onPlan, when set, runs in each Plan.
type slowHandler struct {
	mu      sync.Mutex
	onPlan  func()
	plans   int
	changed bool
}

func (h *slowHandler) doc() core.StateDoc {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.changed {
		return core.StateDoc{State: []byte(`"after"`)}
	}
	return core.StateDoc{State: []byte(`"before"`)}
}

func (h *slowHandler) set(changed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.changed = changed
}

func (h *slowHandler) Plan(ctx context.Context, _ core.Env, _ struct{}) (core.PlanOutcome, error) {
	h.mu.Lock()
	h.plans++
	on := h.onPlan
	h.mu.Unlock()
	if on != nil {
		on()
	}
	return core.PlanOutcome{Diff: []core.DiffLine{}, Guards: []core.Guard{}, StateHash: "same"}, ctx.Err()
}

func (h *slowHandler) Apply(ctx context.Context, env core.Env, _ struct{}) (struct{}, error) {
	seq, err := env.Effects.Intend(ctx, core.Effect{Kind: core.EffectModify, Resource: "slow.tree:a", Local: true, InverseLocal: true, Before: h.doc()}, nil)
	if err != nil {
		return struct{}{}, err
	}
	h.set(true)
	return struct{}{}, env.Effects.Made(ctx, seq, "slow.tree:a", h.doc())
}

func (*slowHandler) Verify(context.Context, core.Env, struct{}, struct{}) error { return nil }

func (h *slowHandler) Observe(context.Context, core.Env, core.Effect) (core.Observation, error) {
	return core.Observation{Resource: "slow.tree:a", Matches: 1, Exclusive: true, Current: h.doc()}, nil
}

func (h *slowHandler) Inverse(context.Context, core.Env, core.Effect) (core.InverseResult, error) {
	h.set(false)
	return core.InverseResult{}, nil
}

type slowApplied struct {
	v   core.ChangeView
	err error
}

// applySlowly applies a plan of refSlow and returns while the apply plans it
// again; release lets that plan end, and the apply answers on the channel.
func applySlowly(t *testing.T, f *fixture, h *slowHandler) (release func(), answer <-chan slowApplied) {
	t.Helper()
	pl := f.plan(alice, refSlow, `{}`)
	entered, held := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h.mu.Lock()
	h.onPlan = func() {
		once.Do(func() { close(entered) })
		<-held
	}
	h.mu.Unlock()
	out := make(chan slowApplied, 1)
	go func() {
		v, err := f.eng.Apply(context.Background(), alice, pl.PlanID, core.ApplyOptions{})
		out <- slowApplied{v, err}
	}()
	release = sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	select {
	case <-entered:
	case r := <-out:
		t.Fatalf("the apply answered %s, %v and planned nothing again", r.v.State, r.err)
	}
	return release, out
}

// within runs do, which must not wait for the slow plan.
func within(t *testing.T, what string, do func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- do() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s waited for the plan of another change", what)
	}
}

// An apply plans again, which an action may say takes minutes. Nothing else
// on the host waits for that: its caller would have no answer in time.
func TestASlowPlanHoldsUpNoOtherChange(t *testing.T) {
	h := &slowHandler{}
	f := newFixtureWith(t, slowModule{h})
	first := f.apply(alice, f.plan(alice, refAdd, `{"name":"a","value":"1"}`).PlanID, core.ApplyOptions{})
	other := f.plan(alice, refRemove, `{"name":"b","value":"2"}`)
	release, answer := applySlowly(t, f, h)

	within(t, "an apply", func() error {
		v, err := f.eng.Apply(context.Background(), alice, other.PlanID, core.ApplyOptions{Confirmation: "b"})
		if err == nil && v.State != core.StateCompleted {
			err = errors.New("the change is " + v.State)
		}
		return err
	})
	within(t, "an undo", func() error {
		_, err := f.eng.Undo(context.Background(), alice, first.ID, nil)
		if errcode.From(err).Code == errcode.UndoConflict || errcode.From(err).Code == errcode.ChangeNotPending {
			err = nil // refused, but at once
		}
		return err
	})
	within(t, "a purge", func() error { return f.eng.Purge(context.Background()) })

	release()
	if r := <-answer; r.err != nil || r.v.State != core.StateCompleted {
		t.Errorf("the slow change: %s, %+v, %v; want it completed", r.v.State, r.v.Error, r.err)
	}
	if h.plans != 2 {
		t.Errorf("the action planned %d times, want once for the plan and once for the apply", h.plans)
	}
}

// A change that takes the same lock key may alter what the slow plan has read
// by then, also when it has ended and freed the key before the plan ends.
func TestASlowPlanSeesAChangeOfItsKey(t *testing.T) {
	for name, meanwhile := range map[string]func(t *testing.T, f *fixture, earlier core.ChangeView, plan core.PlanView){
		"an apply": func(t *testing.T, f *fixture, _ core.ChangeView, plan core.PlanView) {
			if v := f.apply(alice, plan.PlanID, core.ApplyOptions{}); v.State != core.StateCompleted {
				t.Fatalf("the other change: %s, %+v", v.State, v.Error)
			}
		},
		"an undo": func(t *testing.T, f *fixture, earlier core.ChangeView, _ core.PlanView) {
			if _, err := f.eng.Undo(context.Background(), alice, earlier.ID, nil); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := &slowHandler{}
			f := newFixtureWith(t, slowModule{h})
			earlier := f.apply(alice, f.plan(alice, refTree, `{}`).PlanID, core.ApplyOptions{})
			plan := f.plan(alice, refTree, `{}`)
			release, answer := applySlowly(t, f, h)
			within(t, name, func() error { meanwhile(t, f, earlier, plan); return nil })
			for deadline := time.Now().Add(10 * time.Second); f.count("SELECT count(*) FROM core_locks") != 0; time.Sleep(time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the other change keeps the lock key")
				}
			}
			release()
			r := <-answer
			wantCode(t, r.err, errcode.PlanStateChanged)
			if n := f.count("SELECT count(*) FROM core_changes WHERE action = ?", refSlow.Name); n != 0 {
				t.Errorf("the slow action has %d changes, want none", n)
			}
		})
	}
}

// What an apply checks before it plans again holds afterwards too.
func TestASlowPlanIsCheckedAgain(t *testing.T) {
	t.Run("applied twice", func(t *testing.T) {
		h := &slowHandler{}
		f := newFixtureWith(t, slowModule{h})
		pl := f.plan(alice, refSlow, `{}`)
		ids := make([]string, 4)
		var wg sync.WaitGroup
		for i := range ids {
			wg.Go(func() {
				if v, err := f.eng.Apply(context.Background(), alice, pl.PlanID, core.ApplyOptions{}); err != nil {
					t.Errorf("Apply: %v", err)
				} else {
					ids[i] = v.ID
				}
			})
		}
		wg.Wait()
		if len(slices.Compact(ids)) != 1 || f.count("SELECT count(*) FROM core_changes") != 1 {
			t.Errorf("the applies answered the changes %q, want one", ids)
		}
	})
	// The plan was good when it was applied.
	t.Run("expired meanwhile", func(t *testing.T) {
		h := &slowHandler{}
		f := newFixtureWith(t, slowModule{h})
		release, answer := applySlowly(t, f, h)
		f.clock.Advance(PlanTTL)
		release()
		if r := <-answer; r.err != nil || r.v.State != core.StateCompleted {
			t.Errorf("the change: %s, %+v, %v; want it completed", r.v.State, r.v.Error, r.err)
		}
	})
	t.Run("purged meanwhile", func(t *testing.T) {
		h := &slowHandler{}
		f := newFixtureWith(t, slowModule{h})
		release, answer := applySlowly(t, f, h)
		f.clock.Advance(PlanTTL)
		within(t, "a purge", func() error { return f.eng.Purge(context.Background()) })
		release()
		wantCode(t, (<-answer).err, errcode.PlanNotFound)
	})
	t.Run("retired meanwhile", func(t *testing.T) {
		h := &slowHandler{}
		f := newFixtureWith(t, slowModule{h})
		release, answer := applySlowly(t, f, h)
		var id string
		if err := f.db.Read().QueryRow("SELECT id FROM core_plans").Scan(&id); err != nil {
			t.Fatal(err)
		}
		within(t, "a retire", func() error { _, err := f.eng.Retire(context.Background(), id); return err })
		release()
		wantCode(t, (<-answer).err, errcode.PlanNotFound)
		if n := f.count("SELECT count(*) FROM core_changes"); n != 0 {
			t.Errorf("the retired plan has %d changes, want none", n)
		}
	})
	t.Run("a key that is held", func(t *testing.T) {
		h := &slowHandler{}
		f := newFixtureWith(t, slowModule{h})
		pl := f.plan(alice, refSlow, `{}`)
		if ok, err := HoldLockKey(context.Background(), f.db, "tree", "backup-run:nightly"); !ok || err != nil {
			t.Fatal(ok, err)
		}
		_, err := f.eng.Apply(context.Background(), alice, pl.PlanID, core.ApplyOptions{})
		wantCode(t, err, errcode.LockHeld)
		if h.plans != 1 {
			t.Errorf("the action planned %d times, want no plan again while its key is held", h.plans)
		}
	})
}

// The apply of a composite's step plans again too, so the runner waits for its
// answer that much longer: a step cut off meanwhile counts as failed.
func TestAStepWithASlowPlanIsWaitedFor(t *testing.T) {
	defer func(d time.Duration) { childAnswer = d }(childAnswer)
	childAnswer = 50 * time.Millisecond
	slow := func() { time.Sleep(200 * time.Millisecond) }
	for name, step := range map[string]core.Step{
		"whose action says so":     cstStep("a", refSlow, `{}`),
		"whose action says little": cstStep("a", refCstAdd, `{"name":"web-a","value":"1"}`),
	} {
		t.Run(name, func(t *testing.T) {
			f := newCfxFixture(t, slowModule{&slowHandler{onPlan: slow}})
			f.host.setHooks(func(string) { slow() }, nil)
			f.bad.set(step)
			v := f.applyC(refCfxBad, `{"name":"web"}`, core.ApplyOptions{})
			if v = f.await(v.ID, core.StateCompleted, core.StateFailed, core.StateReverted, core.StateNeedsRepair); v.State != core.StateCompleted {
				t.Errorf("the composite ended %s: %+v; want it completed", v.State, v.Error)
			}
		})
	}
}
