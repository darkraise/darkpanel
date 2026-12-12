package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/store"
)

var (
	t0 = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	c1 = strings.Repeat("c1", 20)
	c2 = strings.Repeat("c2", 20)
	c3 = strings.Repeat("c3", 20)
)

// fakeHosts answers each host's stack list and fetch from its stacks and
// heads, and records fetches, plans and applies.
type fakeHosts struct {
	mu       sync.Mutex
	stacks   map[string][]stack
	heads    map[string]string // by stack name
	slow     map[string]chan struct{}
	planErr  error
	fetches  []string
	plans    []string
	actors   []string
	applies  int
	notified []string
}

func (f *fakeHosts) Read(ctx context.Context, _ core.Principal, host string, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
	f.mu.Lock()
	wait := f.slow[host]
	f.mu.Unlock()
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch a {
	case refList:
		return json.Marshal(map[string][]stack{"stacks": f.stacks[host]})
	case refFetch:
		var q struct{ Name string }
		_ = json.Unmarshal(in, &q)
		f.fetches = append(f.fetches, host+" "+q.Name)
		return json.Marshal(fetched{Head: f.heads[q.Name]})
	}
	return nil, errors.New("fakeHosts: read " + a.Name)
}

func (f *fakeHosts) ReadInternal(context.Context, core.Principal, string, core.ActionRef, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("fakeHosts: internal read")
}

func (f *fakeHosts) Plan(_ context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, _ core.PlanOptions) (core.PlanView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var q struct{ Name, Commit string }
	_ = json.Unmarshal(in, &q)
	f.plans = append(f.plans, host+" "+a.Name+" "+q.Name+" "+q.Commit[:2])
	f.actors = append(f.actors, p.Actor)
	if f.planErr != nil {
		return core.PlanView{}, f.planErr
	}
	return core.PlanView{PlanID: "p1"}, nil
}

func (f *fakeHosts) Apply(context.Context, core.Principal, string, core.ActionRef, string, core.ApplyOptions) (core.ChangeView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applies++
	return core.ChangeView{ID: "ch1"}, nil
}

func (f *fakeHosts) Emit(_ context.Context, _ *sql.Tx, e core.NotifyEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e.Kind != core.NotifyStackDeployFailed || e.Facts == nil {
		return errors.New("fakeHosts: unexpected event")
	}
	f.notified = append(f.notified, e.DedupeKey)
	return nil
}

func (f *fakeHosts) set(host string, s ...stack) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stacks[host] = s
}

func (f *fakeHosts) take() (fetches, plans, notified []string, applies int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fetches, plans, notified, applies = f.fetches, f.plans, f.notified, f.applies
	f.fetches, f.plans, f.notified, f.applies = nil, nil, nil, 0
	return
}

type rig struct {
	t     *testing.T
	f     *fakeHosts
	clock *coretest.FakeClock
	p     *poller
}

func newRig(t *testing.T, hosts ...string) *rig {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(dir, "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	set, err := store.CoreMigrations(store.SideController)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(ctx, db, store.MigrateOptions{Side: store.SideController, BinaryVersion: "test",
		BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: t0}, set, nil); err != nil {
		t.Fatal(err)
	}
	for _, h := range hosts {
		if err := db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO core_hosts (id, name, created_at, state) VALUES (?, ?, ?, 'enrolled')`,
				h, "name-"+h, t0.Format(time.RFC3339))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeHosts{stacks: map[string][]stack{}, heads: map[string]string{}, slow: map[string]chan struct{}{}}
	clock := coretest.NewFakeClock(t0)
	p := newPoller(ext.Deps{DB: db, Clock: clock, Log: slog.New(slog.DiscardHandler), Dispatch: f, Notifier: f})
	return &rig{t: t, f: f, clock: clock, p: p}
}

// tickAt moves the clock d past t0 and ticks once, waiting for the fetches
// it started.
func (r *rig) tickAt(d time.Duration) {
	r.t.Helper()
	if step := t0.Add(d).Sub(r.clock.Now()); step > 0 {
		r.clock.Advance(step)
	}
	if err := r.p.tick(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	r.p.wg.Wait()
}

func shop(deployed string, autoDeploy bool) stack {
	return stack{Name: "shop", PollMinutes: 15, AutoDeploy: autoDeploy, Deployed: deployed}
}

func TestPollInterval(t *testing.T) {
	r := newRig(t, "h1", "h2")
	r.f.set("h1", shop(c1, false))
	r.f.heads["shop"] = c2
	for _, at := range []time.Duration{0, 5 * time.Minute, 14 * time.Minute} {
		r.tickAt(at)
	}
	fetches, plans, _, _ := r.f.take()
	if !slices.Equal(fetches, []string{"h1 shop"}) || len(plans) != 0 {
		t.Errorf("in 14 minutes fetches %q and plans %q, want one fetch and no change", fetches, plans)
	}
	r.tickAt(15 * time.Minute)
	if fetches, _, _, _ := r.f.take(); !slices.Equal(fetches, []string{"h1 shop"}) {
		t.Errorf("at 15 minutes fetches %q, want the second", fetches)
	}

	t.Run("a slow host delays no other", func(t *testing.T) {
		release := make(chan struct{})
		r.f.mu.Lock()
		r.f.slow["h2"] = release
		r.f.mu.Unlock()
		r.f.set("h2", shop(c1, false))
		done := make(chan struct{})
		go func() {
			r.tickAt(30 * time.Minute)
			close(done)
		}()
		deadline := time.Now().Add(5 * time.Second)
		for {
			r.f.mu.Lock()
			got := slices.Contains(r.f.fetches, "h1 shop")
			r.f.mu.Unlock()
			if got {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("h1 was not fetched while h2's list hung")
			}
			time.Sleep(time.Millisecond)
		}
		close(release)
		<-done
	})
}

func TestAutoDeploy(t *testing.T) {
	r := newRig(t, "h1")
	r.f.set("h1", shop(c1, true))
	r.f.heads["shop"] = c2
	r.tickAt(0)
	_, plans, _, applies := r.f.take()
	if !slices.Equal(plans, []string{"h1 stacks.stack.deploy shop c2"}) || applies != 1 || r.f.actors[0] != core.ActorAutoDeploy {
		t.Errorf("plans %q (actors %q), applies %d; want one deploy of c2 as %s", plans, r.f.actors, applies, core.ActorAutoDeploy)
	}

	off := newRig(t, "h1")
	off.f.set("h1", shop(c1, false))
	off.f.heads["shop"] = c2
	for _, at := range []time.Duration{0, 16 * time.Minute, 32 * time.Minute} {
		off.tickAt(at)
	}
	if _, plans, _, _ := off.f.take(); len(plans) != 0 {
		t.Errorf("with auto-deploy off plans %q, want none", plans)
	}
}

func TestAutoDeployFailureStops(t *testing.T) {
	r := newRig(t, "h1")
	r.f.heads["shop"] = c2
	failed := shop(c1, true)
	failed.Auto = &auto{Commit: c2, Result: "failed", Code: "unavailable", ChangeID: "ch1", At: t0.Format(timeFormat)}
	r.f.set("h1", failed)
	for _, at := range []time.Duration{0, time.Minute, 16 * time.Minute} {
		r.tickAt(at)
	}
	_, plans, notified, _ := r.f.take()
	if len(plans) != 0 || !slices.Equal(notified, []string{"stack.deploy_failed:h1:ch1"}) {
		t.Errorf("plans %q, notified %q; want none and one stack.deploy_failed for ch1", plans, notified)
	}

	r.f.heads["shop"] = c3
	r.tickAt(32 * time.Minute)
	if _, plans, _, _ := r.f.take(); !slices.Equal(plans, []string{"h1 stacks.stack.deploy shop c3"}) {
		t.Errorf("after a new head plans %q, want c3", plans)
	}

	again := shop(c1, true)
	again.Auto = &auto{Commit: c3, Result: "failed", Code: "unavailable", ChangeID: "ch2", At: t0.Add(32 * time.Minute).Format(timeFormat)}
	r.f.set("h1", again)
	r.tickAt(33 * time.Minute)
	if _, plans, notified, _ := r.f.take(); len(plans) != 0 || !slices.Equal(notified, []string{"stack.deploy_failed:h1:ch2"}) {
		t.Errorf("after c3 failed plans %q, notified %q; want none and its notice", plans, notified)
	}
	r.f.set("h1", shop(c1, true))
	r.tickAt(34 * time.Minute)
	if _, plans, notified, _ := r.f.take(); !slices.Equal(plans, []string{"h1 stacks.stack.deploy shop c3"}) || len(notified) != 0 {
		t.Errorf("after a person cleared the row plans %q, notified %q; want c3 again at the next tick and no notice", plans, notified)
	}
}

func TestAutoDeployRefusedPlan(t *testing.T) {
	r := newRig(t, "h1")
	r.f.set("h1", shop(c1, true))
	r.f.heads["shop"] = c2
	r.f.planErr = core.Definite(errcode.New(errcode.StacksRestricted, "refused"))
	r.tickAt(0)
	_, plans, notified, applies := r.f.take()
	if len(plans) != 1 || applies != 0 || !slices.Equal(notified, []string{"stack.deploy_failed:h1:shop:" + c2}) {
		t.Errorf("plans %q, applies %d, notified %q; want one refused plan, no change and one notice", plans, applies, notified)
	}
	refused := shop(c1, true)
	refused.Auto = &auto{Commit: c2, Result: "refused", Code: string(errcode.StacksRestricted), At: t0.Format(timeFormat)}
	r.f.set("h1", refused)
	r.tickAt(time.Minute)
	if _, plans, notified, _ := r.f.take(); len(plans) != 0 || len(notified) != 0 {
		t.Errorf("after the refusal plans %q, notified %q; want none", plans, notified)
	}

	busy := newRig(t, "h1")
	busy.f.set("h1", shop(c1, true))
	busy.f.heads["shop"] = c2
	busy.f.planErr = core.Definite(errcode.New(errcode.ChangeBusy, "busy"))
	busy.tickAt(0)
	busy.f.planErr = nil
	busy.tickAt(20 * time.Second)
	_, plans, notified, applies = busy.f.take()
	if len(plans) != 2 || applies != 1 || len(notified) != 0 {
		t.Errorf("busy: plans %q, applies %d, notified %q; want a retry at the next tick and no notice", plans, applies, notified)
	}
}
