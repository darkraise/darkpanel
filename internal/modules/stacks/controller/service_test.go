package controller

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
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

// hostStack is a stack as stacks.stack.list reports it.
type hostStack struct {
	Name        string       `json:"name"`
	PollMinutes int          `json:"pollMinutes"`
	AutoDeploy  bool         `json:"autoDeploy"`
	Deployed    string       `json:"deployed"`
	Head        string       `json:"head"`
	AutoDue     bool         `json:"autoDue"`
	FetchedAt   string       `json:"fetchedAt"`
	Auto        *hostAttempt `json:"auto"`
}

type hostAttempt struct {
	Commit   string `json:"commit"`
	Result   string `json:"result"`
	Code     string `json:"code"`
	ChangeID string `json:"changeId"`
	At       string `json:"at"`
}

// fakeHosts answers each host's stack list and fetch from its stacks and
// heads, and records fetches, plans and applies. A fetch stores the head and
// the time by the host's clock, and an applied plan its attempt, as the
// agent does.
type fakeHosts struct {
	mu       sync.Mutex
	now      func() time.Time
	ahead    time.Duration // how far the hosts' clocks are ahead
	stacks   map[string][]hostStack
	heads    map[string]string // the branch head, by stack name
	slow     map[string]chan struct{}
	planWait map[string]chan struct{}
	gitWait  chan struct{} // what every fetch waits for
	onFetch  func()
	fetchErr error
	planErr  error
	applyErr error
	// lost keeps an applied change from recording its attempt, as one whose
	// task unit does not start.
	lost     bool
	fetches  []string
	plans    []string
	actors   []string
	applies  int
	notified []string
}

// find is host's stack name; the caller holds mu.
func (f *fakeHosts) find(host, name string) *hostStack {
	for i := range f.stacks[host] {
		if f.stacks[host][i].Name == name {
			return &f.stacks[host][i]
		}
	}
	return nil
}

func wait(ctx context.Context, c chan struct{}) error {
	if c == nil {
		return nil
	}
	select {
	case <-c:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeHosts) Read(ctx context.Context, _ core.Principal, host string, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
	f.mu.Lock()
	slow := f.slow[host]
	f.mu.Unlock()
	if err := wait(ctx, slow); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if a == refFetch && f.gitWait != nil {
		f.fetches = append(f.fetches, host+" waits")
		c := f.gitWait
		f.mu.Unlock()
		err := wait(ctx, c)
		f.mu.Lock()
		if err != nil {
			return nil, err
		}
	}
	switch a {
	case refList:
		out := slices.Clone(f.stacks[host])
		for i, s := range out {
			out[i].AutoDue = s.AutoDeploy && s.Deployed != "" && s.Head != "" && s.Head != s.Deployed && (s.Auto == nil || s.Auto.Commit != s.Head)
		}
		return json.Marshal(map[string][]hostStack{"stacks": out})
	case refFetch:
		var q struct{ Name string }
		_ = json.Unmarshal(in, &q)
		f.fetches = append(f.fetches, host+" "+q.Name)
		if f.fetchErr != nil {
			return nil, f.fetchErr
		}
		s := f.find(host, q.Name)
		if s == nil {
			return nil, errcode.New(errcode.NotFound, "no such stack")
		}
		s.Head, s.FetchedAt = f.heads[q.Name], f.now().Add(f.ahead).UTC().Format(timeFormat)
		if f.onFetch != nil {
			f.onFetch()
		}
		return json.Marshal(map[string]string{"head": s.Head, "fetchedAt": s.FetchedAt})
	}
	return nil, errors.New("fakeHosts: read " + a.Name)
}

func (f *fakeHosts) ReadInternal(context.Context, core.Principal, string, core.ActionRef, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("fakeHosts: internal read")
}

func (f *fakeHosts) Plan(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, _ core.PlanOptions) (core.PlanView, error) {
	var q struct{ Name, Commit string }
	_ = json.Unmarshal(in, &q)
	f.mu.Lock()
	f.plans = append(f.plans, host+" "+a.Name+" "+q.Name+" "+q.Commit[:2])
	f.actors = append(f.actors, p.Actor)
	slow := f.planWait[host]
	f.mu.Unlock()
	if err := wait(ctx, slow); err != nil {
		return core.PlanView{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.planErr != nil {
		if errcode.From(f.planErr).Code == errcode.StacksRestricted {
			f.find(host, q.Name).Auto = &hostAttempt{Commit: q.Commit, Result: "refused", Code: string(errcode.StacksRestricted), At: f.now().UTC().Format(timeFormat)}
		}
		return core.PlanView{}, f.planErr
	}
	return core.PlanView{PlanID: q.Name + " " + q.Commit}, nil
}

func (f *fakeHosts) Apply(_ context.Context, _ core.Principal, host string, _ core.ActionRef, planID string, _ core.ApplyOptions) (core.ChangeView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.applyErr != nil {
		return core.ChangeView{}, f.applyErr
	}
	f.applies++
	id := fmt.Sprintf("ch%d", f.applies)
	if name, commit, _ := strings.Cut(planID, " "); !f.lost {
		f.find(host, name).Auto = &hostAttempt{Commit: commit, Result: "started", ChangeID: id, At: f.now().UTC().Format(timeFormat)}
	}
	return core.ChangeView{ID: id}, nil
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

func (f *fakeHosts) set(host string, s ...hostStack) {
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
	db    *store.DB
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
		BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: t0}, set,
		[]store.MigrationSet{{Module: moduleID, FS: os.DirFS("../migrations/controller")}}); err != nil {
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
	clock := coretest.NewFakeClock(t0)
	f := &fakeHosts{now: clock.Now, stacks: map[string][]hostStack{}, heads: map[string]string{}, slow: map[string]chan struct{}{},
		planWait: map[string]chan struct{}{}}
	r := &rig{t: t, f: f, clock: clock, db: db}
	r.restart()
	return r
}

// restart replaces the poller, as a restart of the controller does.
func (r *rig) restart() {
	r.p = newPoller(ext.Deps{DB: r.db, Clock: r.clock, Log: slog.New(slog.DiscardHandler), Dispatch: r.f, Notifier: r.f})
}

// tickAt moves the clock to d past t0 and ticks once, waiting for the
// fetches and deploys it started.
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

// ticks ticks every 20 seconds from the time from to the time to.
func (r *rig) ticks(from, to time.Duration) {
	r.t.Helper()
	for at := from; at <= to; at += tick {
		r.tickAt(at)
	}
}

// eventually waits until ok holds, which reads the hosts under their lock.
func (r *rig) eventually(what string, ok func() bool) {
	r.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		r.f.mu.Lock()
		got := ok()
		r.f.mu.Unlock()
		if got {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatal(what)
		}
	}
}

func shop(deployed string, autoDeploy bool) hostStack {
	return hostStack{Name: "shop", PollMinutes: 15, AutoDeploy: autoDeploy, Deployed: deployed}
}

func TestPollInterval(t *testing.T) {
	r := newRig(t, "h1", "h2")
	r.f.set("h1", shop(c1, false))
	r.f.heads["shop"] = c2
	r.ticks(0, 15*time.Minute-tick)
	fetches, plans, _, _ := r.f.take()
	if !slices.Equal(fetches, []string{"h1 shop"}) || len(plans) != 0 {
		t.Errorf("in 15 minutes fetches %q and plans %q, want one fetch and no change", fetches, plans)
	}
	r.tickAt(15 * time.Minute)
	if fetches, _, _, _ := r.f.take(); !slices.Equal(fetches, []string{"h1 shop"}) {
		t.Errorf("at 15 minutes fetches %q, want the second", fetches)
	}

	t.Run("a slow host delays no other", func(*testing.T) {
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
		r.eventually("h1 was not fetched while h2's list hung", func() bool { return slices.Contains(r.f.fetches, "h1 shop") })
		close(release)
		<-done
	})

	t.Run("a slow plan delays nothing", func(t *testing.T) {
		r := newRig(t, "h1", "h2")
		r.f.heads["shop"] = c2
		due := shop(c1, true)
		due.Head, due.FetchedAt = c2, t0.Format(timeFormat)
		r.f.set("h1", due)
		r.f.set("h2", shop(c1, false))
		release := make(chan struct{})
		r.f.planWait["h1"] = release
		for range 3 {
			ended := make(chan error, 1)
			go func() { ended <- r.p.tick(context.Background()) }()
			select {
			case err := <-ended:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("a tick waits for the plan of a deploy")
			}
			r.eventually("no plan was made", func() bool { return len(r.f.plans) > 0 })
			r.clock.Advance(tick)
		}
		close(release)
		r.p.wg.Wait()
		fetches, plans, _, applies := r.f.take()
		if !slices.Contains(fetches, "h2 shop") || len(plans) != 1 || applies != 1 {
			t.Errorf("fetches %q, plans %q, applies %d; want h2 fetched and one deploy of h1's head", fetches, plans, applies)
		}
	})

	t.Run("a host with another clock is fetched as often", func(t *testing.T) {
		for _, ahead := range []time.Duration{24 * time.Hour, -24 * time.Hour} {
			r := newRig(t, "h1")
			r.f.ahead = ahead
			s := shop(c1, false)
			s.FetchedAt = t0.Add(ahead).Format(timeFormat)
			r.f.set("h1", s)
			r.f.heads["shop"] = c2
			r.ticks(0, time.Hour-tick)
			if fetches, _, _, _ := r.f.take(); len(fetches) != 4 {
				t.Errorf("with the host's clock %s ahead %d fetches in an hour, want 4", ahead, len(fetches))
			}
		}
	})

	t.Run("a fetch by a person puts the next one off", func(t *testing.T) {
		r := newRig(t, "h1")
		r.f.set("h1", shop(c1, false))
		r.ticks(0, 10*time.Minute)
		r.f.take()
		r.f.mu.Lock()
		r.f.find("h1", "shop").FetchedAt = r.clock.Now().Format(timeFormat)
		r.f.mu.Unlock()
		r.ticks(10*time.Minute+tick, 25*time.Minute)
		if fetches, _, _, _ := r.f.take(); len(fetches) != 0 {
			t.Errorf("fetches %q within 15 minutes of a person's", fetches)
		}
		r.tickAt(25*time.Minute + tick)
		if fetches, _, _, _ := r.f.take(); len(fetches) != 1 {
			t.Errorf("fetches %q 15 minutes after a person's, want one", fetches)
		}
	})

	t.Run("a restart keeps the interval and a new repository is fetched at once", func(t *testing.T) {
		r := newRig(t, "h1")
		r.f.set("h1", shop(c1, false))
		r.ticks(0, 5*time.Minute)
		r.f.take()
		r.restart()
		r.ticks(5*time.Minute+tick, 10*time.Minute)
		if fetches, _, _, _ := r.f.take(); len(fetches) != 0 {
			t.Errorf("fetches %q after a restart 10 minutes into the interval, want none", fetches)
		}
		r.f.set("h1", shop("", false))
		r.tickAt(10*time.Minute + tick)
		if fetches, _, _, _ := r.f.take(); len(fetches) != 1 {
			t.Errorf("fetches %q of a stack never fetched, want one", fetches)
		}
	})
}

func TestAutoDeploy(t *testing.T) {
	r := newRig(t, "h1")
	r.f.set("h1", shop(c1, true))
	r.f.heads["shop"] = c2
	r.tickAt(0)
	r.tickAt(tick)
	_, plans, _, applies := r.f.take()
	if !slices.Equal(plans, []string{"h1 stacks.stack.deploy shop c2"}) || applies != 1 || r.f.actors[0] != core.ActorAutoDeploy {
		t.Errorf("plans %q (actors %q), applies %d; want one deploy of c2 as %s", plans, r.f.actors, applies, core.ActorAutoDeploy)
	}

	off := newRig(t, "h1")
	off.f.set("h1", shop(c1, false))
	off.f.heads["shop"] = c2
	off.ticks(0, 32*time.Minute)
	if _, plans, _, _ := off.f.take(); len(plans) != 0 {
		t.Errorf("with auto-deploy off plans %q, want none", plans)
	}

	t.Run("the head a person fetched and deployed", func(t *testing.T) {
		r := newRig(t, "h1")
		r.f.set("h1", shop(c1, true))
		r.f.heads["shop"] = c1
		r.tickAt(0)
		s := shop(c2, true)
		s.Head, s.FetchedAt = c2, t0.Add(time.Minute).Format(timeFormat)
		r.f.set("h1", s)
		r.ticks(time.Minute, 5*time.Minute)
		if _, plans, _, _ := r.f.take(); len(plans) != 0 {
			t.Errorf("plans %q after a person deployed the head, want none", plans)
		}
	})

	t.Run("turned off during a fetch", func(t *testing.T) {
		r := newRig(t, "h1")
		r.f.set("h1", shop(c1, true))
		r.f.heads["shop"] = c2
		r.f.onFetch = func() { r.f.find("h1", "shop").AutoDeploy = false }
		r.ticks(0, 5*time.Minute)
		if fetches, plans, _, _ := r.f.take(); len(fetches) != 1 || len(plans) != 0 {
			t.Errorf("fetches %q, plans %q; want one fetch and no plan", fetches, plans)
		}
	})

	t.Run("a change that never starts is not repeated", func(t *testing.T) {
		r := newRig(t, "h1")
		r.f.set("h1", shop(c1, true))
		r.f.heads["shop"], r.f.lost = c2, true
		r.ticks(0, 5*time.Minute)
		if _, plans, _, applies := r.f.take(); len(plans) != 1 || applies != 1 {
			t.Errorf("plans %q, applies %d; want one deploy of c2", plans, applies)
		}
		r.f.heads["shop"] = c3
		r.ticks(5*time.Minute+tick, 16*time.Minute)
		if _, plans, _, _ := r.f.take(); !slices.Equal(plans, []string{"h1 stacks.stack.deploy shop c3"}) {
			t.Errorf("after a new head plans %q, want c3", plans)
		}
	})
}

// The service ends with its context, whatever a host does, so that the
// controller can stop. The host still reports what was cut off as due.
func TestServiceEndsWhileAHostWorks(t *testing.T) {
	r := newRig(t, "h1")
	due := shop(c1, true)
	due.Head = c2
	r.f.set("h1", due)
	r.f.heads["shop"] = c2
	r.f.gitWait, r.f.planWait["h1"] = make(chan struct{}), make(chan struct{})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- r.p.run(ctx) }()
	r.eventually("a fetch and a deploy under way", func() bool { return len(r.f.fetches) == 1 && len(r.f.plans) == 1 })
	stop()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("run = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the service waits for the host after its context ended")
	}

	close(r.f.gitWait)
	r.f.gitWait, r.f.planWait["h1"] = nil, nil
	r.f.take()
	r.restart()
	r.tickAt(tick)
	if fetches, plans, _, applies := r.f.take(); len(fetches) != 1 || len(plans) != 1 || applies != 1 {
		t.Errorf("after the restart fetches %q, plans %q, applies %d; want each once more", fetches, plans, applies)
	}
}

// A fetch that the host never answered, since its agent restarted for an update or
// it went offline, follows at the next tick. A host that did answer is asked again
// at the poll interval, whatever it said.
func TestFetchWithoutAnAnswer(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		next time.Duration
	}{
		{"the connection is lost", fmt.Errorf("api: POST actions/stacks.stack.fetch/v1/read: %w", io.EOF), tick},
		{"the host is offline", errcode.New(errcode.HostOffline, "host h1 is offline"), tick},
		{"the host fails", errcode.New(errcode.Internal, "Internal error"), 24 * time.Hour},
		{"the host is out of time", errcode.New(errcode.DeadlineExceeded, "host h1 did not answer within 5m15s"), 24 * time.Hour},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, "h1")
			s := shop(c1, false)
			s.PollMinutes = 24 * 60
			r.f.set("h1", s)
			r.f.fetchErr = c.err
			r.tickAt(0)
			r.f.fetchErr = nil
			r.f.take()
			r.ticks(tick, c.next-tick)
			if fetches, _, _, _ := r.f.take(); len(fetches) != 0 {
				t.Errorf("%d fetches before %s", len(fetches), c.next)
			}
			r.tickAt(c.next)
			if fetches, _, _, _ := r.f.take(); len(fetches) != 1 {
				t.Errorf("%d fetches after %s, want one", len(fetches), c.next)
			}
		})
	}
}

// A failed change is announced from the agent's journal, not by the service.
func TestAutoDeployFailureStops(t *testing.T) {
	r := newRig(t, "h1")
	r.f.heads["shop"] = c2
	failed := shop(c1, true)
	failed.Auto = &hostAttempt{Commit: c2, Result: "failed", Code: "unavailable", ChangeID: "ch1", At: t0.Format(timeFormat)}
	r.f.set("h1", failed)
	r.ticks(0, 16*time.Minute)
	if _, plans, notified, _ := r.f.take(); len(plans) != 0 || len(notified) != 0 {
		t.Errorf("plans %q, notified %q; want none", plans, notified)
	}
	r.f.heads["shop"] = c3
	r.ticks(16*time.Minute+tick, 32*time.Minute)
	if _, plans, _, _ := r.f.take(); !slices.Equal(plans, []string{"h1 stacks.stack.deploy shop c3"}) {
		t.Errorf("after a new head plans %q, want c3", plans)
	}
}

func TestAutoDeployRefusedPlan(t *testing.T) {
	r := newRig(t, "h1")
	r.f.set("h1", shop(c1, true))
	r.f.heads["shop"] = c2
	r.f.planErr = core.Definite(errcode.New(errcode.StacksRestricted, "refused"))
	r.tickAt(0)
	// The controller stops before it reads the refusal.
	r.tickAt(tick)
	_, plans, early, applies := r.f.take()
	r.restart()
	r.ticks(12*time.Minute, 14*time.Minute)
	r.restart()
	r.ticks(26*time.Minute, 28*time.Minute)
	_, more, notified, _ := r.f.take()
	if len(plans) != 1 || len(more) != 0 || applies != 0 || len(early) != 0 || !slices.Equal(notified, []string{"stack.deploy_failed:h1:shop:" + c2}) {
		t.Errorf("plans %q then %q, applies %d, notified %q then %q; want one refused plan, no change and one notice", plans, more, applies, early, notified)
	}
	r.f.heads["shop"] = c3
	r.ticks(28*time.Minute+tick, 45*time.Minute)
	if _, plans, notified, _ := r.f.take(); len(plans) != 1 || !slices.Equal(notified, []string{"stack.deploy_failed:h1:shop:" + c3}) {
		t.Errorf("after a refused new head plans %q, notified %q; want one of each for c3", plans, notified)
	}

	for _, code := range []errcode.Code{errcode.ChangeBusy, errcode.HostOffline} {
		t.Run(string(code), func(t *testing.T) {
			r := newRig(t, "h1")
			r.f.set("h1", shop(c1, true))
			r.f.heads["shop"] = c2
			r.f.planErr = core.Definite(errcode.New(code, "not now"))
			r.ticks(0, 12*time.Minute)
			if _, plans, notified, applies := r.f.take(); len(plans) < 2 || applies != 0 || len(notified) != 0 {
				t.Errorf("%d plans, applies %d, notified %q; want a try at each tick and no notice", len(plans), applies, notified)
			}
			r.f.planErr = nil
			r.tickAt(12*time.Minute + tick)
			if _, _, _, applies := r.f.take(); applies != 1 {
				t.Errorf("applies %d once the host takes the plan, want 1", applies)
			}
		})
	}
}

// A host may send what it likes: its answer starts no work for names no stack
// has, causes at most maxNotices notices a day, and leaves no state behind.
func TestHostAnswersAreBounded(t *testing.T) {
	r := newRig(t, "h1", "h2")
	refused := func(from, n int) []hostStack {
		var out []hostStack
		for i := range n {
			out = append(out, hostStack{Name: fmt.Sprintf("s%d", from+i), PollMinutes: 1e6, FetchedAt: t0.Format(timeFormat),
				Auto: &hostAttempt{Commit: c1, Result: "refused", At: t0.Format(timeFormat)}})
		}
		return out
	}
	r.f.set("h1", append(refused(0, maxNotices+50), hostStack{Name: "../etc"}, hostStack{Name: strings.Repeat("a", 41)},
		hostStack{Name: "odd", PollMinutes: 1e6, FetchedAt: t0.Format(timeFormat), Auto: &hostAttempt{Commit: "not a commit", Result: "refused"}})...)
	r.f.set("h2", refused(0, 1)...)
	r.tickAt(0)
	fetches, _, notified, _ := r.f.take()
	if len(fetches) != 0 || len(notified) != maxNotices+1 || !slices.Contains(notified, "stack.deploy_failed:h2:s0:"+c1) {
		t.Errorf("fetches %q and %d notices; want no fetch, %d notices of h1 and the one of h2", fetches, len(notified), maxNotices)
	}
	r.f.set("h1", refused(1000, 50)...)
	r.tickAt(tick)
	if _, _, notified, _ := r.f.take(); len(notified) != 0 {
		t.Errorf("%d notices of h1 after its budget ran out", len(notified))
	}
	r.tickAt(noticeWindow)
	if _, _, notified, _ := r.f.take(); len(notified) != 50 {
		t.Errorf("%d notices of h1 a day later, want the 50 that waited", len(notified))
	}

	r.f.set("h1", refused(0, maxStacks+100)...)
	r.f.set("h2")
	r.tickAt(noticeWindow + tick)
	if len(r.p.stacks) != maxStacks {
		t.Errorf("the service keeps %d stacks of an answer of %d, want %d", len(r.p.stacks), maxStacks+100, maxStacks)
	}
	r.f.set("h1")
	r.tickAt(noticeWindow + 2*tick)
	if len(r.p.stacks) != 0 {
		t.Errorf("the service keeps %d stacks that no host lists", len(r.p.stacks))
	}
}

// A host may report what it likes as due: it gets at most maxFlying automatic
// deploys in a tick, those that have not ended included, and maxDeploys in a
// day.
func TestAutomaticDeploysAreBounded(t *testing.T) {
	// due are n stacks that wait for a deploy, whose heads moved round times.
	due := func(n, round int) []hostStack {
		out := make([]hostStack, n)
		for i := range out {
			out[i] = hostStack{Name: fmt.Sprintf("s%d", i), PollMinutes: 1e6, AutoDeploy: true, Deployed: c1,
				Head: fmt.Sprintf("%040x", round*n+i), FetchedAt: t0.Format(timeFormat)}
		}
		return out
	}
	// rounds is more ticks than a day's deploys take.
	const rounds = maxDeploys/maxFlying + 5

	t.Run("at a time", func(t *testing.T) {
		r := newRig(t, "h1", "h2")
		release := make(chan struct{})
		r.f.planWait["h1"] = release
		for round := range 3 {
			r.f.set("h1", due(maxStacks, round)...)
			r.f.set("h2", due(1, round)...)
			if err := r.p.tick(context.Background()); err != nil {
				t.Fatal(err)
			}
			r.eventually("h2's deploy did not start", func() bool {
				return slices.ContainsFunc(r.f.plans, func(p string) bool { return strings.HasPrefix(p, "h2 ") })
			})
			r.clock.Advance(tick)
		}
		close(release)
		r.p.wg.Wait()
		_, plans, _, _ := r.f.take()
		if plans = slices.DeleteFunc(plans, func(p string) bool { return strings.HasPrefix(p, "h2 ") }); len(plans) != maxFlying {
			t.Errorf("%d plans waited for h1, want %d", len(plans), maxFlying)
		}
	})

	for name, applyErr := range map[string]error{"in a day": nil, "in a day, each refused at its apply": core.Definite(errcode.New(errcode.LockHeld, "held"))} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "h1", "h2")
			var warnings bytes.Buffer
			r.p.log = slog.New(slog.NewTextHandler(&warnings, &slog.HandlerOptions{Level: slog.LevelWarn}))
			r.f.applyErr = applyErr
			started := 0
			for round := range rounds {
				r.f.set("h1", due(maxStacks, round)...)
				r.tickAt(time.Duration(round) * tick)
				_, plans, _, _ := r.f.take()
				if len(plans) > maxFlying {
					t.Fatalf("tick %d started %d deploys, want at most %d", round, len(plans), maxFlying)
				}
				started += len(plans)
			}
			if started != maxDeploys {
				t.Errorf("%d deploys in %d ticks, want %d", started, rounds, maxDeploys)
			}
			if n := strings.Count(warnings.String(), "host=h1"); n != 1 {
				t.Errorf("%d warnings that h1's deploys wait, want one:\n%s", n, warnings.String())
			}
			r.f.set("h2", due(1, 0)...)
			r.tickAt(rounds * tick)
			if _, plans, _, _ := r.f.take(); len(plans) != 1 {
				t.Errorf("plans %q beside a host whose deploys ran out, want h2's one", plans)
			}
			r.f.set("h2")
			r.tickAt(noticeWindow)
			if _, plans, _, _ := r.f.take(); len(plans) != maxFlying {
				t.Errorf("%d deploys a day later, want %d", len(plans), maxFlying)
			}
		})
	}

	t.Run("50 stacks with a new head at every fetch meet none", func(t *testing.T) {
		r := newRig(t, "h1")
		for round := range 96 {
			r.f.set("h1", due(50, round)...)
			r.tickAt(time.Duration(round) * 15 * time.Minute)
			if _, _, _, applies := r.f.take(); applies != 50 {
				t.Fatalf("%d deploys after fetch %d of the day, want every stack's", applies, round+1)
			}
		}
	})

	// A backup or a change that waits for a repair can hold a stack for
	// hours, in which it is asked for at every tick.
	t.Run("a busy plan is none", func(t *testing.T) {
		r := newRig(t, "h1")
		r.f.set("h1", due(maxFlying, 0)...)
		r.f.planErr = core.Definite(errcode.New(errcode.ChangeBusy, "not now"))
		r.ticks(0, rounds*tick)
		r.f.planErr = nil
		r.tickAt((rounds + 1) * tick)
		if _, _, _, applies := r.f.take(); applies != maxFlying {
			t.Errorf("%d deploys once the stacks are free, want %d", applies, maxFlying)
		}
	})

	t.Run("a head that is no commit", func(t *testing.T) {
		r := newRig(t, "h1")
		stacks := due(5, 0)
		for i, head := range []string{"not a commit", "--upload-pack=x", strings.ToUpper(c2), c2 + "\n", c2 + "00"} {
			stacks[i].Head = head
		}
		r.f.set("h1", stacks...)
		r.ticks(0, 3*tick)
		if _, plans, _, _ := r.f.take(); len(plans) != 0 {
			t.Errorf("plans %q, want none", plans)
		}
	})
}
