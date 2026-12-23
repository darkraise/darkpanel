package stacks

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
	"github.com/darkraise/darkpanel/internal/modules/stacks/controller"
)

const pollerTick = 20 * time.Second

var refDeploy = core.ActionRef{Name: "stacks.stack.deploy", Version: 1}

// procUnits runs a task unit as the agent task process in this test: the
// unit is active until the process ends.
type procUnits struct {
	core.Units
	mu     sync.Mutex
	active map[string]bool
	run    func(changeID, op string, attempt int)
}

func (u *procUnits) set(name string, on bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.active[name] = on
}

func (u *procUnits) StartTransientService(_ context.Context, name string, svc core.TransientService) error {
	u.set(name, true)
	go func() {
		defer u.set(name, false)
		attempt, _ := strconv.Atoi(svc.ExecStart[5])
		u.run(svc.ExecStart[3], svc.ExecStart[4], attempt)
	}()
	return nil
}

func (u *procUnits) State(_ context.Context, name string) (core.UnitState, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.active[name] {
		return core.UnitState{LoadState: "loaded", ActiveState: "active"}, nil
	}
	return core.UnitState{LoadState: "not-found", ActiveState: "inactive"}, nil
}

// autoRig is a deploy rig whose stack shop has auto-deploy on, with an
// agent engine that runs task units and the stacks.poll service of a
// controller over it.
type autoRig struct {
	*deployRig
	clock *coretest.FakeClock
	units *procUnits
	ctl   *store.DB
	stop  func()

	callMu sync.Mutex
	calls  int // the service's calls that have not returned
	lists  int
	sent   []string // the dedupe keys of the events the service sent
}

func (r *autoRig) Emit(_ context.Context, _ *sql.Tx, e core.NotifyEvent) error {
	r.callMu.Lock()
	defer r.callMu.Unlock()
	r.sent = append(r.sent, e.DedupeKey)
	return nil
}

// call runs one call of the service, counted while it runs.
func call[T any](r *autoRig, ref core.ActionRef, f func() (T, error)) (T, error) {
	r.callMu.Lock()
	r.calls++
	if ref == refList {
		r.lists++
	}
	r.callMu.Unlock()
	defer func() {
		r.callMu.Lock()
		r.calls--
		r.callMu.Unlock()
	}()
	return f()
}

func newAutoRig(t *testing.T, change ...func(*deps)) *autoRig {
	t.Helper()
	r := newFreshRig(t, change...)
	r.push(c1)
	r.person(c1)
	r.follow()
	return r
}

// newFreshRig is an autoRig whose stack nobody has deployed, with auto-deploy
// off and the service not started. change alters the deps of its module.
func newFreshRig(t *testing.T, change ...func(*deps)) *autoRig {
	t.Helper()
	ctx := context.Background()
	r := &autoRig{deployRig: newDeployRig(t), units: &procUnits{active: map[string]bool{}}}
	for _, f := range change {
		f(&r.m.d)
	}
	r.clock = r.env.Clock.(*coretest.FakeClock)
	r.env.Exec = deployRunner{w: r.w, f: r.run}
	r.engine.Close()
	open := func(units core.Units) *lifecycle.Engine {
		reg, err := core.NewRegistry(r.m)
		if err != nil {
			t.Fatal(err)
		}
		eng, err := lifecycle.New(lifecycle.Config{
			Side: core.SideAgent, Validator: schema.NewValidator(), Journal: r.journal, Redact: schema.Redact, Base: r.env, Registry: reg,
			Units: units, TaskBinary: "/usr/bin/darkpanel",
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(eng.Close)
		return eng
	}
	proc := open(nil)
	r.units.run = func(changeID, op string, attempt int) {
		if err := proc.RunTask(ctx, changeID, op, attempt); err != nil {
			t.Errorf("RunTask %s %s: %v", changeID, op, err)
		}
	}
	r.engine = open(r.units)

	dir := t.TempDir()
	var err error
	if r.ctl, err = store.Open(ctx, filepath.Join(dir, "controller.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.ctl.Close() })
	set, err := store.CoreMigrations(store.SideController)
	if err != nil {
		t.Fatal(err)
	}
	var own []store.MigrationSet
	if fsys := r.m.Manifest().Migrations[core.SideController]; fsys != nil {
		own = append(own, store.MigrationSet{Module: ID, FS: fsys})
	}
	if _, err := store.Migrate(ctx, r.ctl, store.MigrateOptions{Side: store.SideController, BinaryVersion: "test",
		BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: rigT0}, set, own); err != nil {
		t.Fatal(err)
	}
	if err := r.ctl.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO core_hosts (id, name, created_at, state) VALUES ('h1', 'one', ?, 'enrolled')`, rigT0.Format(time.RFC3339))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	return r
}

// follow turns auto-deploy on and starts the service.
func (r *autoRig) follow() {
	r.t.Helper()
	r.done(refEdit, EditInput{Name: "shop", PollMinutes: ptr(5), AutoDeploy: ptr(true)})
	r.serve()
}

// serve starts the service, ending the one that runs, as a restart of the
// controller does.
func (r *autoRig) serve() {
	r.t.Helper()
	if r.stop != nil {
		r.stop()
	}
	services := controller.Services(ext.Deps{DB: r.ctl, Clock: r.clock, Log: slog.New(slog.DiscardHandler), Notifier: r, Dispatch: &coretest.FakeDispatcher{
		ReadFunc: func(ctx context.Context, p core.Principal, _ string, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
			return call(r, a, func() (json.RawMessage, error) { return r.engine.Read(ctx, p, a, in) })
		},
		PlanFunc: func(ctx context.Context, p core.Principal, _ string, a core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
			return call(r, a, func() (core.PlanView, error) { return r.engine.Plan(ctx, p, a, in, o) })
		},
		ApplyFunc: func(ctx context.Context, p core.Principal, _ string, a core.ActionRef, id string, o core.ApplyOptions) (core.ChangeView, error) {
			return call(r, a, func() (core.ChangeView, error) { return r.engine.Apply(ctx, p, id, o) })
		},
	}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := services[0].Run(ctx); err != nil {
			r.t.Errorf("stacks.poll ended: %v", err)
		}
	}()
	var once sync.Once
	r.stop = func() { once.Do(func() { cancel(); <-done }) }
	r.t.Cleanup(r.stop)
	r.idle()
}

// idle waits until the service made no call for a moment.
func (r *autoRig) idle() {
	r.t.Helper()
	quiet, deadline := 0, time.Now().Add(30*time.Second)
	for last := -1; quiet < 10; time.Sleep(2 * time.Millisecond) {
		r.callMu.Lock()
		calls, lists := r.calls, r.lists
		r.callMu.Unlock()
		if quiet++; calls > 0 || lists != last {
			quiet, last = 0, lists
		}
		if time.Now().After(deadline) {
			r.t.Fatal("the service did not come to rest")
		}
	}
}

// pass moves the clock d ahead, tick by tick, and lets every deploy the
// service starts end.
func (r *autoRig) pass(d time.Duration) {
	r.t.Helper()
	for ; d > 0; d -= pollerTick {
		r.clock.Advance(pollerTick)
		r.idle()
		r.ended()
	}
}

// ended lets every change end, following its task unit.
func (r *autoRig) ended() {
	r.t.Helper()
	for deadline := time.Now().Add(30 * time.Second); r.unfinished() > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatal("a change does not end")
		}
		r.clock.Advance(lifecycle.TaskPoll)
	}
}

func (r *autoRig) unfinished() int {
	r.t.Helper()
	var n int
	if err := r.db.Read().QueryRow(`SELECT count(*) FROM core_changes WHERE state IN ('applying', 'recovering', 'undoing')`).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// person deploys commit as rigAdmin and waits for the change's end.
func (r *autoRig) person(commit string) core.ChangeView {
	r.t.Helper()
	pv, err := r.plan(refDeploy, DeployInput{Name: "shop", Commit: commit})
	if err != nil {
		r.t.Fatalf("plan a deploy of %s: %v", commit[:2], err)
	}
	return r.applied(pv)
}

func (r *autoRig) applied(pv core.PlanView) core.ChangeView {
	r.t.Helper()
	v, err := r.engine.Apply(context.Background(), rigAdmin, pv.PlanID, core.ApplyOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	r.ended()
	if v, err = r.engine.Change(context.Background(), v.ID); err != nil {
		r.t.Fatal(err)
	}
	return v
}

// push adds a commit with a change of its own to the branch.
func (r *autoRig) push(commit string, images ...string) {
	image := "nginx:1"
	if len(images) > 0 {
		image = images[0]
	}
	r.w.commit(commit, map[string]string{"compose.yaml": strings.Replace(webCompose, "nginx:1", image, 1) + "    environment:\n      A: \"" + commit[:4] + "\"\n"})
}

// attempts are the commits automatic deploys were started for, oldest
// first.
func (r *autoRig) attempts() []string {
	r.t.Helper()
	rows, err := r.db.Read().Query(`SELECT json_extract(input_json, '$.commit') FROM core_changes WHERE actor = ? ORDER BY rowid`, core.ActorAutoDeploy)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := []string{}
	for rows.Next() {
		var commit string
		if err := rows.Scan(&commit); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, commit[:2])
	}
	return out
}

func (r *autoRig) notices() []string {
	r.callMu.Lock()
	defer r.callMu.Unlock()
	return slices.Clone(r.sent)
}

// is checks the commit shop runs and the commits automatic deploys tried.
func (r *autoRig) is(when, deployed string, attempts ...string) StackRow {
	r.t.Helper()
	s := r.list()[0]
	if got := r.attempts(); s.Deployed != deployed || !slices.Equal(got, attempts) {
		r.t.Fatalf("%s: shop runs %.2s and automatic deploys tried %q, want %.2s and %q (auto %+v)", when, s.Deployed, got, deployed, attempts, s.Auto)
	}
	return s
}

var c4 = strings.Repeat("c4", 20)

func TestAutoDeployAfterAPerson(t *testing.T) {
	const interval = 6 * time.Minute
	// stopped is a rig whose automatic deploy of c2 failed before c3 was
	// pushed, which no fetch has found yet.
	stopped := func(t *testing.T) *autoRig {
		t.Helper()
		r := newAutoRig(t)
		r.w.unhealthy["sha256:bad-1-1"] = true
		r.push(c2, "bad:1")
		r.pass(interval)
		r.is("after the push of c2", c1, "c2")
		r.push(c3)
		return r
	}
	// planned is a person's plan to deploy commit, with time passing before
	// and after it.
	planned := func(r *autoRig, commit string) core.PlanView {
		r.t.Helper()
		r.clock.Advance(time.Second)
		pv, err := r.plan(refDeploy, DeployInput{Name: "shop", Commit: commit})
		if err != nil {
			r.t.Fatalf("plan a deploy of %s: %v", commit[:2], err)
		}
		r.clock.Advance(time.Second)
		return pv
	}

	t.Run("goes back to an older commit", func(t *testing.T) {
		r := newAutoRig(t)
		r.push(c2)
		r.pass(interval)
		r.is("after a push", c2, "c2")
		if v := r.person(c1); v.State != core.StateCompleted {
			t.Fatalf("the deploy of c1 ended %s", v.State)
		}
		r.pass(interval)
		if s := r.is("after the return to c1", c1, "c2"); s.Auto != nil {
			t.Errorf("auto = %+v after a deploy by a person, want none", s.Auto)
		}
		r.push(c3)
		r.pass(interval)
		r.is("after the next push", c3, "c2", "c3")
	})

	t.Run("fails to deploy the head", func(t *testing.T) {
		r := newAutoRig(t)
		r.w.unhealthy["sha256:bad-1-1"] = true
		r.push(c2, "bad:1")
		if v := r.person(c2); v.State != core.StateFailed {
			t.Fatalf("the deploy of a broken commit ended %s", v.State)
		}
		r.pass(interval)
		r.is("after the failed deploy", c1)
		r.push(c3)
		r.pass(interval)
		r.is("after the next push", c3, "c3")
	})

	t.Run("deploys a newer commit between polls", func(t *testing.T) {
		r := newAutoRig(t)
		r.push(c2)
		r.pass(interval)
		r.push(c3)
		r.person(c3)
		r.pass(interval)
		r.is("after the deploy of c3", c3, "c2")
		r.push(c4)
		r.pass(interval)
		r.is("after the next push", c4, "c2", "c4")
	})

	t.Run("applies a plan older than the head", func(t *testing.T) {
		r := newAutoRig(t)
		r.push(c2)
		r.pass(interval)
		pv, err := r.plan(refDeploy, DeployInput{Name: "shop", Commit: c1})
		if err != nil {
			t.Fatal(err)
		}
		r.push(c3)
		r.clock.Advance(time.Second)
		if v := r.applied(pv); v.State != core.StateCompleted {
			t.Fatalf("the deploy of c1 ended %s", v.State)
		}
		r.pass(interval)
		r.is("after the person's deploy", c3, "c2", "c3")
	})

	t.Run("applies a plan that was the first to find the head", func(t *testing.T) {
		r := stopped(t)
		r.applied(planned(r, c2))
		r.pass(interval)
		r.is("after the person's deploy of c2", c3, "c2", "c3")
	})

	t.Run("plans again once the head is known", func(t *testing.T) {
		r := stopped(t)
		planned(r, c2)
		r.applied(planned(r, c2))
		r.pass(interval)
		r.is("after the second plan's deploy", c1, "c2")
	})

	t.Run("undoes a deploy of the head its plan found", func(t *testing.T) {
		r := newAutoRig(t)
		r.push(c2)
		v := r.applied(planned(r, c2))
		if v.State != core.StateCompleted {
			t.Fatalf("the deploy of c2 ended %s", v.State)
		}
		if _, err := r.engine.Undo(context.Background(), rigAdmin, v.ID, nil); err != nil {
			t.Fatal(err)
		}
		r.ended()
		r.pass(interval)
		r.is("after the undo", c1)
	})

	t.Run("fails to deploy the head its plan found", func(t *testing.T) {
		r := newAutoRig(t)
		r.w.unhealthy["sha256:bad-1-1"] = true
		r.push(c2, "bad:1")
		if v := r.applied(planned(r, c2)); v.State != core.StateFailed {
			t.Fatalf("the deploy of a broken commit ended %s", v.State)
		}
		r.pass(interval)
		r.is("after the failed deploy", c1)
	})

	t.Run("lifts the stop a failed one left", func(t *testing.T) {
		r := newAutoRig(t)
		r.w.unhealthy["sha256:bad-1-1"] = true
		r.push(c2, "bad:1")
		r.pass(interval)
		if s := r.is("after the push", c1, "c2"); s.Auto == nil || s.Auto.Commit != c2 || s.Auto.Result != "failed" || s.Auto.Code != string(errcode.Unavailable) {
			t.Errorf("auto = %+v, want c2 failed", s.Auto)
		}
		r.person(c1)
		r.pass(interval)
		if s := r.is("after the deploy of c1", c1, "c2"); s.Auto != nil {
			t.Errorf("auto = %+v after a deploy by a person, want none", s.Auto)
		}
	})
}

// A stack nobody has deployed yet may still lack its secrets, so its head
// waits for a person. Their first try, one that failed too, is enough.
func TestAutoDeployWaitsForAFirstTry(t *testing.T) {
	const interval = 6 * time.Minute
	waiting := func(t *testing.T, images ...string) *autoRig {
		t.Helper()
		r := newFreshRig(t)
		r.push(c1, images...)
		r.follow()
		r.pass(interval)
		if s := r.is("before anybody deployed it", ""); s.Head != c1 || s.AutoDue {
			t.Fatalf("head %.2s, due %t; want c1 found and not due", s.Head, s.AutoDue)
		}
		return r
	}

	t.Run("that worked", func(t *testing.T) {
		r := waiting(t)
		raw, _ := json.Marshal(DeployInput{Name: "shop", Commit: c1})
		_, err := r.engine.Plan(context.Background(), autoDeployer, refDeploy, raw, core.PlanOptions{})
		wantCode(t, err, errcode.ChangeBusy)
		r.person(c1)
		r.push(c2)
		r.pass(interval)
		r.is("after the next push", c2, "c2")
	})

	t.Run("that failed", func(t *testing.T) {
		r := waiting(t, "bad:1")
		r.w.unhealthy["sha256:bad-1-1"] = true
		if v := r.person(c1); v.State != core.StateFailed {
			t.Fatalf("the deploy of a broken commit ended %s", v.State)
		}
		r.pass(interval)
		r.is("after the failed deploy", "")
		r.push(c2)
		r.pass(interval)
		r.is("after the next push", c2, "c2")
	})

	t.Run("that failed while a newer commit was found", func(t *testing.T) {
		r := waiting(t, "bad:1")
		r.w.unhealthy["sha256:bad-1-1"] = true
		pv, err := r.plan(refDeploy, DeployInput{Name: "shop", Commit: c1})
		if err != nil {
			t.Fatal(err)
		}
		r.push(c2)
		r.clock.Advance(time.Second)
		r.fetch(context.Background(), "shop")
		if v := r.applied(pv); v.State != core.StateFailed {
			t.Fatalf("the deploy of a broken commit ended %s", v.State)
		}
		r.pass(interval)
		r.is("after the failed deploy", c2, "c2")
	})
}

// A person who asks for a plan while a fetch runs has not seen the head that
// fetch is about to find, so it counts as found after the plan.
func TestPlanWaitsForTheFetchThatFindsTheHead(t *testing.T) {
	ctx := context.Background()
	r := newAutoRig(t)
	r.stop()
	h, shop := r.handler(), *r.row("shop")
	h.m.d.planLock = time.Minute
	unlock, ok, err := tryLockStack(filepath.Join(r.treeDir, "shop"))
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	r.push(c2)
	time.AfterFunc(200*time.Millisecond, func() {
		defer unlock()
		if err := storeFetch(ctx, r.env, shop, fetched{deployed: c1, head: c2, commits: []Commit{}}, fetchOK, ""); err != nil {
			t.Error(err)
		}
	})
	if _, err := h.Plan(ctx, r.planEnv(), DeployInput{Name: "shop", Commit: c1}); err != nil {
		t.Fatal(err)
	}
	var head, at string
	if err := r.db.Read().QueryRow("SELECT head, head_at FROM stacks_fetch WHERE stack = 'shop'").Scan(&head, &at); err != nil {
		t.Fatal(err)
	}
	if now := r.clock.Now().UTC().Format(headTimeFormat); head != c2 || at <= now {
		t.Errorf("after the plan of %s the head %.2s was found at %s, want c2 found after it", now, head, at)
	}
}

// A deploy whose process is killed leaves its commit attempted.
func TestAutoDeployCutOff(t *testing.T) {
	r := newAutoRig(t)
	var during *AutoAttempt
	r.w.mu.Lock()
	r.w.onPull = func() {
		during = r.list()[0].Auto
		runtime.Goexit()
	}
	r.w.mu.Unlock()
	r.push(c2)
	r.pass(6 * time.Minute)
	if during == nil || during.Commit != c2 || during.Result != "started" || during.ChangeID == "" {
		t.Errorf("while the deploy ran auto = %+v, want c2 started", during)
	}
	s := r.is("after the cut-off deploy", c1, "c2")
	if s.Auto == nil || s.Auto.Commit != c2 || s.Auto.Result != "failed" || s.Auto.Code != string(errcode.NeedsRepair) {
		t.Errorf("auto = %+v, want c2 failed with the change's code", s.Auto)
	}
	if got := r.notices(); len(got) != 0 {
		t.Errorf("the service sent %q for a change, which the journal's ingest does", got)
	}
}

// A deploy that is killed between its checkout and the policy's check leaves
// files nothing has passed. It holds the stack until somebody undoes it, which
// checks the commit before out first: Compose would run the program a service
// names as its provider, as root.
func TestUndoAfterACheckoutThatWasCutOff(t *testing.T) {
	r := newFreshRig(t)
	r.push(c1)
	first := r.person(c1)

	// export-ignore and export-subst can keep a key out of the plan's preview.
	r.push(c2)
	r.w.checkouts[c2] = map[string]string{"compose.yaml": "services:\n  web:\n    provider:\n      type: ./run-as-root\n"}
	r.w.onCheckout = runtime.Goexit
	cut := r.person(c2)
	if cut.State != core.StateNeedsRepair {
		t.Fatalf("the deploy that was cut off ended %s", cut.State)
	}
	r.w.onCheckout = nil
	if got := r.w.at[r.repo("shop")]; got != c2 || r.deployedNow("shop") != c1 {
		t.Fatalf("the checkout holds %.2s and shop runs %.2s, want c2 and c1", got, r.deployedNow("shop"))
	}

	ctx := context.Background()
	if _, err := r.engine.Undo(ctx, rigAdmin, first.ID, nil); err == nil {
		t.Error("the deploy before it can be undone meanwhile")
	}
	at, runs := r.w.mark(), r.w.running("shop")["web"]
	if _, err := r.engine.Resolve(ctx, rigAdmin, cut.ID, 1, core.ResolveRequest{Resolution: core.ResolutionReconcile}); err != nil {
		t.Fatal(err)
	}
	r.undone(cut.ID, runs)
	if got := r.w.since(at); len(got) == 0 || got[0] != "checkout c1" {
		t.Errorf("events = %q, want the commit before checked out first", got)
	}
	if got := r.w.at[r.repo("shop")]; got != c1 || r.deployedNow("shop") != c1 {
		t.Errorf("the checkout holds %.2s and shop runs %.2s, want c1", got, r.deployedNow("shop"))
	}
	r.undone(first.ID, "")
}

// A container that dies between the task's end and the check of the agent
// fails the change, and the attempt with it.
func TestAutoDeployVerifyFails(t *testing.T) {
	r := newAutoRig(t)
	run := r.units.run
	r.units.run = func(changeID, op string, attempt int) {
		run(changeID, op, attempt)
		r.w.mu.Lock()
		defer r.w.mu.Unlock()
		for id, ct := range r.w.containers {
			ct.State.Restarting = true
			r.w.containers[id] = ct
		}
	}
	r.push(c2)
	r.pass(6 * time.Minute)
	s := r.is("after the failed check", c2, "c2")
	if s.Auto == nil || s.Auto.Commit != c2 || s.Auto.Result != "failed" || s.Auto.Code != string(errcode.Unavailable) || s.Auto.ChangeID == "" {
		t.Errorf("auto = %+v, want c2 failed as unavailable", s.Auto)
	}
}

// The engine runs Verify as the recovery after a restart, and stops it
// when it closes, to run it again at the next start.
func TestAutoDeployVerifyAfterRestart(t *testing.T) {
	r := newDeployRig(t)
	r.w.commit(c1, map[string]string{"compose.yaml": webCompose})
	env, _ := r.changeEnv(autoDeployer)
	in := DeployInput{Name: "shop", Commit: c1}
	out, err := r.handler().Task(context.Background(), env, in)
	if err != nil {
		t.Fatal(err)
	}
	env.Principal = core.Principal{Actor: lifecycle.ActorRecovery, Scope: core.ScopeAdmin}
	for id, ct := range r.w.containers {
		ct.State.Restarting = true
		r.w.containers[id] = ct
	}
	closing, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.handler().Verify(closing, env, in, out); err == nil {
		t.Fatal("Verify passed with a restarting container")
	}
	if a := r.list()[0].Auto; a == nil || a.Result != autoSucceeded {
		t.Errorf("a Verify the closing engine stopped left auto %+v, want it unchanged", a)
	}
	other := env
	other.ChangeID = "c-other"
	if err := r.handler().Verify(context.Background(), other, in, out); err == nil {
		t.Fatal("Verify passed with a restarting container")
	}
	if a := r.list()[0].Auto; a == nil || a.Result != autoSucceeded {
		t.Errorf("another change's Verify left auto %+v, want it unchanged", a)
	}
	if err := r.handler().Verify(context.Background(), env, in, out); err == nil {
		t.Fatal("Verify passed with a restarting container")
	}
	if a := r.list()[0].Auto; a == nil || a.Result != autoFailed || a.Code != string(errcode.Unavailable) || a.ChangeID != env.ChangeID {
		t.Errorf("after the failed Verify auto = %+v, want it failed", a)
	}
}

func TestAutoDeployRefusedOnce(t *testing.T) {
	r := newAutoRig(t)
	r.w.commit(c2, map[string]string{"compose.yaml": privilegedCompose})
	r.pass(6 * time.Minute)
	want := []string{"stack.deploy_failed:h1:shop:" + c2}
	if s := r.is("after the refusal", c1); s.Auto == nil || s.Auto.Commit != c2 || s.Auto.Result != autoRefused || !slices.Equal(r.notices(), want) {
		t.Errorf("auto = %+v, notified %q; want c2 refused and %q", s.Auto, r.notices(), want)
	}
	r.serve()
	r.pass(12 * time.Minute)
	if got := r.notices(); !slices.Equal(got, want) {
		t.Errorf("after a controller restart notified %q, want no second notice", got)
	}
	r.push(c3)
	r.pass(6 * time.Minute)
	r.is("after the next push", c3, "c3")
}

// A deploy that a registry refused is tried again once somebody signed in, and
// not before.
func TestRegistryAttemptAgain(t *testing.T) {
	const interval = 6 * time.Minute
	r := newAutoRig(t)
	r.w.refused = func(c composeCall) []byte {
		if c.verb == "pull" && r.signIns.Entries()["ghcr.io"] != "right" {
			return registryauthtest.Denied("ghcr.io/acme/web:1")
		}
		return nil
	}
	r.push(c2, "ghcr.io/acme/web:1")
	r.pass(interval)
	s := r.is("after a push that the registry refuses", c1, "c2")
	const want = "ghcr.io refused the image of service web in project shop: it asks for a sign-in, or has no such image; " +
		"an admin can sign in under Registries on the host's Docker tab"
	if s.Auto == nil || s.Auto.Code != string(errcode.DockerRegistryRefused) || s.AutoDue {
		t.Errorf("auto = %+v, due %t; want it refused by the registry and not due", s.Auto, s.AutoDue)
	}
	if v, err := r.engine.Change(context.Background(), s.Auto.ChangeID); err != nil || !strings.HasPrefix(v.Error.Message, want) {
		t.Errorf("the change says %+v, %v; want %q", v.Error, err, want)
	}
	r.pass(2 * interval)
	r.is("two polls later", c1, "c2")

	// The next one is refused too, and while the stack is put back somebody signs
	// in once more. That one is used at the next tick.
	signIn := func(password string) {
		r.clock.Advance(time.Second)
		registryauthtest.SignIn(t, r.env, "ghcr.io", password)
	}
	signIn("lacks access")
	r.w.onCheckout = func() {
		if r.w.at[r.repo("shop")] == c1 {
			r.w.onCheckout = nil
			signIn("right")
		}
	}
	if !r.list()[0].AutoDue {
		t.Error("the deploy is not due after the sign-in")
	}
	r.pass(interval)
	r.is("after both sign-ins", c2, "c2", "c2", "c2")
}

// A busy host cuts a plan short as a greedy repository does, and only the next
// one tells which it was.
func TestAutoDeployAfterAPlanCutShort(t *testing.T) {
	const poll = 5 * time.Minute
	// slow is a rig whose branch moved to c2 and whose plan of that ran out of
	// time. plans counts the plans that did.
	slow := func(t *testing.T) (r *autoRig, plans *int) {
		t.Helper()
		r, plans = newAutoRig(t, func(d *deps) { d.config = 50 * time.Millisecond }), new(int)
		r.w.onConfig = func(ctx context.Context) (core.CmdResult, error) {
			*plans++
			return core.CmdResult{}, ends(ctx)
		}
		r.push(c2)
		for range 2 * poll / pollerTick {
			if r.pass(pollerTick); *plans > 0 {
				break
			}
		}
		// Every tick until the next poll finds nothing to do.
		r.pass(poll - 2*pollerTick)
		if s := r.is("after a plan that ran out of time", c1); *plans != 1 || s.Head != c2 || s.Auto != nil || len(r.notices()) != 0 {
			t.Fatalf("%d plans, head %.2s, auto %+v, notified %q; want one plan of c2 and nothing stopped", *plans, s.Head, s.Auto, r.notices())
		}
		return r, plans
	}

	t.Run("by the host", func(t *testing.T) {
		r, _ := slow(t)
		r.w.onConfig = nil
		r.pass(4 * pollerTick)
		if r.is("after the next poll", c2, "c2"); len(r.notices()) != 0 {
			t.Errorf("notified %q of a deploy that worked", r.notices())
		}
	})

	t.Run("by the repository", func(t *testing.T) {
		r, plans := slow(t)
		r.pass(3 * poll)
		want := []string{"stack.deploy_failed:h1:shop:" + c2}
		s := r.is("after three more polls", c1)
		if *plans != 2 || s.Auto == nil || s.Auto.Commit != c2 || s.Auto.Result != autoRefused || !slices.Equal(r.notices(), want) {
			t.Errorf("%d plans, auto %+v, notified %q; want two plans, c2 refused and %q", *plans, s.Auto, r.notices(), want)
		}
		r.w.onConfig = nil
		r.push(c3)
		r.pass(poll + 4*pollerTick)
		r.is("after the next push", c3, "c3")
	})
}

// The lock of a git that runs in the checkout is gone at the next poll, and that
// of one that was killed is not: somebody has to hear of it.
func TestAutoDeployWhileGitIsLocked(t *testing.T) {
	const poll = 5 * time.Minute
	r := newAutoRig(t)
	lock := filepath.Join(r.repo("shop"), ".git", "index.lock")
	locked := func() {
		t.Helper()
		if err := os.WriteFile(lock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	locked()
	r.push(c2)
	r.pass(poll + 2*pollerTick)
	if s := r.is("while git runs", c1); s.Auto != nil || len(r.notices()) != 0 {
		t.Errorf("auto %+v, notified %q; want nothing stopped after one plan", s.Auto, r.notices())
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	r.pass(poll + 2*pollerTick)
	r.is("once it has ended", c2, "c2")

	locked()
	r.push(c3)
	r.pass(4 * poll)
	want := []string{"stack.deploy_failed:h1:shop:" + c3}
	if s := r.is("after a git that was killed", c2, "c2"); s.Auto == nil || s.Auto.Commit != c3 || s.Auto.Result != autoRefused || s.Auto.Code != string(errcode.ChangeBusy) || !slices.Equal(r.notices(), want) {
		t.Errorf("auto = %+v, notified %q; want c3 refused and %q", s.Auto, r.notices(), want)
	}
}

// An automatic deploy runs only while its commit is still due: the setting,
// the branch and the deployed commit can change after the controller read
// them.
func TestAutoDeployPlanChecksDue(t *testing.T) {
	r := newAutoRig(t)
	r.stop()
	r.push(c2)
	r.fetch(context.Background(), "shop")
	plan := func(commit string) error {
		raw, _ := json.Marshal(DeployInput{Name: "shop", Commit: commit})
		_, err := r.engine.Plan(context.Background(), autoDeployer, refDeploy, raw, core.PlanOptions{})
		return err
	}
	if err := plan(c2); err != nil {
		t.Fatalf("a plan of the head: %v", err)
	}
	wantCode(t, plan(c1), errcode.ChangeBusy)
	r.push(c3)
	wantCode(t, plan(c2), errcode.ChangeBusy)
	r.done(refEdit, EditInput{Name: "shop", AutoDeploy: ptr(false)})
	wantCode(t, plan(c3), errcode.ChangeBusy)
	if s := r.list()[0]; s.Auto != nil {
		t.Errorf("auto = %+v after plans that were not due, want none", s.Auto)
	}
}

// While a backup holds the stack's Compose project, an automatic deploy is
// refused at its plan: the controller asks at every tick, and keeps a row for
// each plan it is given.
func TestAutoDeployWaitsForTheLock(t *testing.T) {
	ctx := context.Background()
	r := newAutoRig(t)
	const owner = "backup-run:nightly"
	if ok, err := lifecycle.HoldLockKey(ctx, r.db, "compose:shop", owner); err != nil || !ok {
		t.Fatal(ok, err)
	}
	r.push(c2)
	r.pass(10 * time.Minute)
	var plans int
	if err := r.db.Read().QueryRow("SELECT count(*) FROM core_plans WHERE actor = ?", core.ActorAutoDeploy).Scan(&plans); err != nil {
		t.Fatal(err)
	}
	if s := r.is("while a backup holds the stack", c1); plans != 0 || !s.AutoDue || s.Auto != nil {
		t.Errorf("%d plans, due %t, auto %+v; want none, and c2 still due", plans, s.AutoDue, s.Auto)
	}
	if _, err := r.plan(refDeploy, DeployInput{Name: "shop", Commit: c2}); err != nil {
		t.Errorf("a person's plan meanwhile: %v", err)
	}
	if err := lifecycle.ReleaseLockOwner(ctx, r.db, owner); err != nil {
		t.Fatal(err)
	}
	r.pass(time.Minute)
	r.is("after the backup", c2, "c2")
}

// A stack moved to another branch forgets the head of the branch before,
// which would be deployed otherwise.
func TestEditForgetsTheFetch(t *testing.T) {
	r := newAutoRig(t)
	r.stop()
	r.push(c2)
	if got := r.fetch(context.Background(), "shop"); got.Head != c2 {
		t.Fatalf("fetch = %+v", got)
	}
	r.done(refEdit, EditInput{Name: "shop", PollMinutes: ptr(10)})
	if s := r.list()[0]; s.Head != c2 || !s.AutoDue {
		t.Errorf("after an edit of the poll interval head %.2s, due %t; want c2 due", s.Head, s.AutoDue)
	}
	r.done(refEdit, EditInput{Name: "shop", Branch: ptr("next")})
	if s := r.list()[0]; s.Head != "" || s.AutoDue || s.FetchedAt != "" {
		t.Errorf("after an edit of the branch head %.2s, due %t, fetched %q; want nothing until the next fetch", s.Head, s.AutoDue, s.FetchedAt)
	}
	old := *r.row("shop")
	old.Branch = "main"
	if err := storeFetch(context.Background(), r.env, old, fetched{head: c2, commits: []Commit{}}, fetchOK, ""); err != nil {
		t.Fatal(err)
	}
	if s := r.list()[0]; s.Head != "" {
		t.Errorf("a fetch of the branch before stored its head %.2s", s.Head)
	}

	// The next fetch and deploy use the new branch, whose head is c3 while
	// main moved on to c4.
	r.push(c3)
	r.push(c4)
	r.w.heads = map[string]string{"next": c3}
	r.run.calls = nil
	if got := r.fetch(context.Background(), "shop"); got.Result != fetchOK || got.Head != c3 {
		t.Errorf("the fetch after the edit = %+v, want the head of next, c3", got)
	}
	want := "-C " + r.repo("shop") + " fetch --prune --no-tags -- " + shopHTTPS.URL + " +refs/heads/next:refs/remotes/origin/next"
	if got := r.gitVectors(); len(got) == 0 || got[0] != want {
		t.Errorf("the fetch after the edit ran %q, want %q first", got, want)
	}
	if s := r.list()[0]; s.Head != c3 || !s.AutoDue {
		t.Errorf("after the fetch the head is %.2s, due %t; want c3 due", s.Head, s.AutoDue)
	}
	r.serve()
	r.pass(time.Minute)
	r.is("after the edit of the branch", c3, "c3")
	if got := r.w.at[r.repo("shop")]; got != c3 {
		t.Errorf("the checkout holds %.2s, want c3", got)
	}
}

// An automatic deploy leaves the stack's data alone, one that is rolled back
// too.
func TestAutoDeployKeepsTheData(t *testing.T) {
	r := newAutoRig(t)
	keep := filepath.Join(r.treeDir, "shop", dataDir, "db", "keep.txt")
	if err := os.WriteFile(keep, []byte("rows"), 0o600); err != nil {
		t.Fatal(err)
	}
	kept := func() {
		t.Helper()
		if b, err := os.ReadFile(keep); err != nil || string(b) != "rows" { //nolint:gosec // G304: a test's own file
			t.Errorf("the data file holds %q (%v), want it as it was", b, err)
		}
	}
	r.push(c2)
	r.pass(6 * time.Minute)
	r.is("after a push", c2, "c2")
	kept()
	r.w.unhealthy["sha256:bad-1-1"] = true
	r.push(c3, "bad:1")
	r.pass(6 * time.Minute)
	r.is("after a broken push", c2, "c2", "c3")
	kept()
}

var _ core.Notifier = (*autoRig)(nil)

// hangingGit is a runner whose git fetch gets no answer.
type hangingGit struct{ deployRunner }

func (h hangingGit) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	if slices.Contains(cmd.Args, "fetch") {
		<-ctx.Done()
		return core.CmdResult{}, ctx.Err()
	}
	return h.deployRunner.Run(ctx, cmd)
}

// A Git server that stopped answering after the head was found does not keep
// the automatic deploy planning: the plan deploys what is on the host.
func TestAutoDeployPlansPastAHangingFetch(t *testing.T) {
	r := newAutoRig(t)
	r.stop()
	r.push(c2)
	r.fetch(context.Background(), "shop")
	env := r.planEnv()
	env.Exec, env.Principal = hangingGit{deployRunner{w: r.w, f: r.run}}, autoDeployer
	h := r.handler()
	h.m.d.planFetch = 50 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := h.Plan(ctx, env, DeployInput{Name: "shop", Commit: c2})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if !slices.ContainsFunc(out.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, "ended "+fetchTimeout) }) {
		t.Errorf("the plan does not say that the fetch timed out: %+v", out.Diff)
	}
}

// An up and a down run the program that a service names as its provider, on the
// host and as root. Whatever brings one about on an untrusted stack, the whole
// check comes right before it: of the raw files, which it writes back, and of
// what Compose makes of them. Nothing changes a file of the checkout between.
func TestEveryUpAndDownFollowsTheWholeCheck(t *testing.T) {
	r := newFreshRig(t)
	type check struct {
		files    string
		resolved int
	}
	var (
		mu   sync.Mutex
		runs []string
		// passed is what the last config in a project directory read, and how
		// many configurations were checked by then. A unit starts without any.
		passed = map[string]check{}
	)
	forget := func() {
		mu.Lock()
		defer mu.Unlock()
		runs = nil
		clear(passed)
	}
	unit := r.units.run
	r.units.run = func(changeID, op string, attempt int) {
		forget()
		unit(changeID, op, attempt)
	}
	r.w.onCompose = func(c composeCall) {
		mu.Lock()
		defer mu.Unlock()
		r.w.mu.Lock()
		now := check{strings.Join(snapshot(t, c.dir), "\n"), len(r.w.resolvedSeen)}
		r.w.mu.Unlock()
		verb, _, _ := strings.Cut(c.verb, " ")
		if verb == "config" {
			passed[c.dir] = now
			return
		}
		if was, ok := passed[c.dir]; !ok || was.files != now.files || now.resolved != was.resolved+1 {
			t.Errorf("a %s without the check of its files right before: checked %t, unchanged %t, %d configurations checked since", verb, ok,
				was.files == now.files, now.resolved-was.resolved)
		}
		for _, f := range c.files {
			if b, err := os.ReadFile(f); err != nil || !strings.HasPrefix(string(b), checkedHeader) { //nolint:gosec // G304: a test's own file
				t.Errorf("a %s on %s, which holds what was committed (%v)", verb, f, err)
			}
		}
		if verb != "pull" {
			runs = append(runs, verb)
			delete(passed, c.dir)
		}
	}

	// bad makes the next pull bring an image whose container is never healthy.
	bad := func(on bool) {
		r.w.mu.Lock()
		defer r.w.mu.Unlock()
		r.w.next, r.w.unhealthy = map[string]string{}, map[string]bool{}
		if on {
			r.w.next["nginx:1"], r.w.unhealthy["sha256:bad"] = "sha256:bad", true
		}
	}
	update := func(p core.Principal) core.ChangeView {
		in, _ := json.Marshal(UpdateInput{Name: "shop", AutoDigest: "sha256:next"})
		pv, err := r.engine.Plan(context.Background(), p, refUpdate, in, core.PlanOptions{})
		if err != nil {
			t.Fatal(err)
		}
		v, err := r.engine.Apply(context.Background(), p, pv.PlanID, core.ApplyOptions{})
		if err != nil {
			t.Fatal(err)
		}
		r.ended()
		return v
	}
	undo := func(v core.ChangeView) {
		if _, err := r.engine.Undo(context.Background(), rigAdmin, v.ID, nil); err != nil {
			t.Fatal(err)
		}
		r.ended()
	}
	var last core.ChangeView
	for _, step := range []struct {
		name string
		run  func()
		want string
	}{
		{"a first deploy that fails", func() { bad(true); r.push(c1); r.person(c1); bad(false) }, "up down"},
		{"a first deploy", func() { last = r.person(c1) }, "up"},
		{"its undo", func() { undo(last) }, "down"},
		{"another first deploy", func() { r.person(c1) }, "up"},
		{"a deploy", func() { r.push(c2); last = r.person(c2) }, "up"},
		{"its undo", func() { undo(last) }, "up"},
		{"a deploy that fails", func() { bad(true); r.person(c2); bad(false) }, "up up"},
		{"an update", func() { last = update(rigAdmin) }, "up"},
		{"its undo", func() { undo(last) }, "up"},
		{"an update that fails", func() { bad(true); update(rigAdmin); bad(false) }, "up up"},
		{"an automatic update", func() {
			update(core.Principal{Actor: core.ActorAutoUpdate, Scope: core.ScopeOperate, Source: "service"})
		}, "up"},
		{"an automatic deploy", func() { r.follow(); r.push(c3); r.pass(6 * time.Minute); r.stop() }, "up"},
		{"a delete", func() { forget(); _, _, _ = r.remove(DeleteInput{Name: "shop"}, "shop") }, "down"},
	} {
		step.run()
		mu.Lock()
		if got := strings.Join(runs, " "); got != step.want {
			t.Errorf("%s ran %q, want %q", step.name, got, step.want)
		}
		mu.Unlock()
	}
	if r.row("shop") != nil {
		t.Error("the stack is still there after its delete")
	}
}
