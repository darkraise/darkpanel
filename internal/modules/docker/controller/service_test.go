package controller

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"path/filepath"
	"reflect"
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
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
)

// t0 is a midnight, so a host's slot of the day is t0 plus its minute.
var t0 = time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)

func digest(c byte) string { return "sha256:" + strings.Repeat(string(c), 64) }

// fakeHosts answers each host's image check from its references and
// records the checks and notifications.
type fakeHosts struct {
	mu       sync.Mutex
	refs     map[string][]reference
	projects map[string][]project // docker.images.updates' answer per host
	retryDue map[string]bool      // hosts with a rate-limited reference whose wait is over; a check clears it
	refused  map[string][]string  // the registries that refuse each host's sign-in
	offline  map[string]bool
	planErr  error
	applyErr error
	onPlan   func()
	hold     chan struct{} // what every check and plan waits for
	checks   []string
	actors   []string
	notified []string
	subjects []string
	planned  []planned
	applied  []string // plan ids
	reads    int      // docker.images.updates reads
}

// planned is one plan the service asked for.
type planned struct {
	host, action, actor string
	input               map[string]string
}

// held waits for hold or for ctx to end. The caller holds mu, which is free
// meanwhile.
func (f *fakeHosts) held(ctx context.Context) error {
	c := f.hold
	if c == nil {
		return nil
	}
	f.mu.Unlock()
	defer f.mu.Lock()
	select {
	case <-c:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeHosts) Read(ctx context.Context, p core.Principal, host string, a core.ActionRef, _ json.RawMessage) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a == refUpdates {
		f.reads++
		if f.offline[host] {
			return nil, errors.New("fakeHosts: host offline")
		}
		ps := f.projects[host]
		if ps == nil {
			ps = []project{}
		}
		return json.Marshal(map[string]any{"projects": ps, "retryDue": f.retryDue[host], "refusedSignIns": f.refused[host]})
	}
	if a != refCheck {
		return nil, errors.New("fakeHosts: read " + a.Name)
	}
	f.checks = append(f.checks, host)
	f.actors = append(f.actors, p.Actor)
	if err := f.held(ctx); err != nil {
		return nil, err
	}
	if f.offline[host] {
		return nil, errors.New("fakeHosts: host offline")
	}
	delete(f.retryDue, host)
	return json.Marshal(map[string][]reference{"references": f.refs[host]})
}

func (f *fakeHosts) ReadInternal(context.Context, core.Principal, string, core.ActionRef, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("fakeHosts: internal read")
}

func (f *fakeHosts) Plan(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, _ core.PlanOptions) (core.PlanView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var input map[string]string
	if err := json.Unmarshal(in, &input); err != nil {
		return core.PlanView{}, err
	}
	f.planned = append(f.planned, planned{host: host, action: a.Name, actor: p.Actor, input: input})
	if err := f.held(ctx); err != nil {
		return core.PlanView{}, err
	}
	if f.onPlan != nil {
		f.onPlan()
	}
	if a.Version != 1 {
		return core.PlanView{}, errors.New("fakeHosts: version")
	}
	if f.planErr != nil {
		return core.PlanView{}, f.planErr
	}
	return core.PlanView{PlanID: "plan-" + strconv.Itoa(len(f.planned))}, nil
}

func (f *fakeHosts) Apply(_ context.Context, p core.Principal, _ string, a core.ActionRef, planID string, _ core.ApplyOptions) (core.ChangeView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p.Actor != core.ActorAutoUpdate {
		return core.ChangeView{}, errors.New("fakeHosts: apply as " + p.Actor)
	}
	if f.applyErr != nil {
		return core.ChangeView{}, f.applyErr
	}
	f.applied = append(f.applied, planID)
	return core.ChangeView{ID: "chg-" + planID, Action: a.Name}, nil
}

func (f *fakeHosts) Emit(_ context.Context, _ *sql.Tx, e core.NotifyEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e.Facts == nil {
		return errors.New("fakeHosts: event without facts " + e.Kind)
	}
	f.notified = append(f.notified, e.DedupeKey)
	f.subjects = append(f.subjects, e.Facts.Subject)
	return nil
}

func (f *fakeHosts) set(host string, refs ...reference) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refs[host] = refs
}

func (f *fakeHosts) setProjects(host string, ps ...project) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.projects[host] = ps
}

// takePlans returns and clears the plans asked for and the notifications sent.
func (f *fakeHosts) takePlans() (plans []planned, notified []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	plans, notified = f.planned, f.notified
	f.planned, f.notified = nil, nil
	return
}

func (f *fakeHosts) take() (checks, notified []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	checks, notified = f.checks, f.notified
	f.checks, f.notified = nil, nil
	return
}

type rig struct {
	t     *testing.T
	db    *store.DB
	f     *fakeHosts
	clock *coretest.FakeClock
	c     *checker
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
	res, err := store.Migrate(ctx, db, store.MigrateOptions{Side: store.SideController, BinaryVersion: "test",
		BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: t0}, set, []store.MigrationSet{{Module: moduleID, FS: Migrations()}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Failed) > 0 {
		t.Fatalf("migrations failed: %v", res.Failed[0].Err)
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
	r := &rig{t: t, db: db, f: &fakeHosts{refs: map[string][]reference{}, projects: map[string][]project{}, retryDue: map[string]bool{},
		refused: map[string][]string{}, offline: map[string]bool{}},
		clock: coretest.NewFakeClock(t0)}
	r.restart()
	return r
}

// restart replaces the service as a controller restart does, keeping its
// database.
func (r *rig) restart() {
	r.c = newChecker(ext.Deps{DB: r.db, Clock: r.clock, Log: slog.New(slog.DiscardHandler), Dispatch: r.f, Notifier: r.f})
}

// tickAt moves the clock d past t0 and ticks once, waiting for the checks
// it started.
func (r *rig) tickAt(d time.Duration) {
	r.t.Helper()
	if step := t0.Add(d).Sub(r.clock.Now()); step > 0 {
		r.clock.Advance(step)
	}
	if err := r.c.tick(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	r.c.wg.Wait()
}

func minuteOf(host string) time.Duration {
	h := fnv.New32()
	_, _ = h.Write([]byte(host))
	return time.Duration(h.Sum32()%1440) * time.Minute
}

func TestDailyCheckAndNotify(t *testing.T) {
	r := newRig(t, "h1", "h2")
	m1, m2 := minuteOf("h1"), minuteOf("h2")
	if m1 == m2 {
		t.Fatal("the two hosts share a minute; pick other ids")
	}
	if got := time.Duration(Minute("h1")) * time.Minute; got != m1 {
		t.Fatalf("Minute(h1) = %v, want fnv32 %% 1440 = %v", got, m1)
	}
	redis := reference{Ref: "redis:7", Status: "update_available", RegistryDigest: digest('f')}
	r.f.set("h1", redis, reference{Ref: "nginx:1.27", Status: "current", RegistryDigest: digest('d')})

	r.tickAt(m1 - time.Minute)
	if checks, _ := r.f.take(); len(checks) != 0 {
		t.Fatalf("checks before h1's minute: %v", checks)
	}
	r.tickAt(m1)
	checks, notified := r.f.take()
	if !slices.Equal(checks, []string{"h1"}) {
		t.Fatalf("checks at h1's minute = %v, want h1 alone", checks)
	}
	want := "image.update_available:h1:redis:7:" + digest('f')
	if !slices.Equal(notified, []string{want}) {
		t.Fatalf("notified %v, want %s", notified, want)
	}
	if r.f.actors[0] != "system:docker.imagecheck" || r.f.subjects[0] != "redis:7@sha256:ffffffffffff" {
		t.Errorf("actor %s, subject %s", r.f.actors[0], r.f.subjects[0])
	}
	r.tickAt(m1 + time.Minute)
	if checks, _ := r.f.take(); len(checks) != 0 {
		t.Errorf("a second check the same day: %v", checks)
	}

	// The next day, after a restart, the same digest is not announced again.
	r.restart()
	r.tickAt(24*time.Hour + m1)
	checks, notified = r.f.take()
	if !slices.Contains(checks, "h1") || len(notified) != 0 {
		t.Errorf("next day: checks %v, notified %v; want h1 checked and nothing sent", checks, notified)
	}
	// A newer digest is announced once.
	r.f.set("h1", reference{Ref: "redis:7", Status: "update_available", RegistryDigest: digest('g')})
	r.tickAt(48*time.Hour + m1)
	if _, notified := r.f.take(); !slices.Equal(notified, []string{"image.update_available:h1:redis:7:" + digest('g')}) {
		t.Errorf("newer digest: notified %v", notified)
	}
}

func TestCheckRetriesAnOfflineHost(t *testing.T) {
	r := newRig(t, "h1")
	m := minuteOf("h1")
	r.f.offline["h1"] = true
	r.tickAt(m)
	r.tickAt(m + 20*time.Second)
	if checks, _ := r.f.take(); len(checks) != 2 {
		t.Fatalf("checks of an offline host: %v, want one per tick", checks)
	}
	r.f.offline["h1"] = false
	r.tickAt(m + 40*time.Second)
	r.tickAt(m + time.Minute)
	if checks, _ := r.f.take(); len(checks) != 1 {
		t.Errorf("checks once back: %v, want one", checks)
	}
}

func TestRateLimitedReferenceIsAskedAgain(t *testing.T) {
	r := newRig(t, "h1", "h2")
	m := minuteOf("h1")
	r.tickAt(m)
	if checks, _ := r.f.take(); !slices.Contains(checks, "h1") {
		t.Fatalf("the daily check: %v", checks)
	}
	ask := func(step string, d time.Duration, want ...string) {
		t.Helper()
		r.tickAt(d)
		if checks, _ := r.f.take(); !slices.Equal(checks, want) {
			t.Errorf("%s: checks %v, want %v", step, checks, want)
		}
	}
	base := m + time.Minute
	ask("while the reference waits", base)
	// The host says when the wait is over; its answer to the check ends it.
	r.f.set("h1", reference{Ref: "redis:7", Status: "update_available", RegistryDigest: digest('f')})
	r.f.mu.Lock()
	r.f.retryDue["h1"] = true
	r.f.mu.Unlock()
	r.tickAt(base + 20*time.Second)
	if checks, notified := r.f.take(); !slices.Equal(checks, []string{"h1"}) || !slices.Equal(notified, []string{"image.update_available:h1:redis:7:" + digest('f')}) {
		t.Errorf("once the wait is over: checks %v, notified %v; want h1 checked and its update announced", checks, notified)
	}
	ask("after the retry", base+40*time.Second)
	// An unanswered retry is tried again, and the daily slot stays.
	r.f.mu.Lock()
	r.f.retryDue["h1"] = true
	r.f.mu.Unlock()
	r.c.mu.Lock()
	r.c.checking["h1"] = true
	r.c.mu.Unlock()
	ask("while a check runs", base+60*time.Second)
	r.c.mu.Lock()
	delete(r.c.checking, "h1")
	r.c.mu.Unlock()
	ask("after it ended", base+80*time.Second, "h1")
	r.tickAt(24*time.Hour + m)
	if checks, _ := r.f.take(); !slices.Contains(checks, "h1") {
		t.Errorf("the next day's checks %v lack h1", checks)
	}
}

func TestStartIsNoCheck(t *testing.T) {
	// A service started after a host's minute waits for the next day.
	start := minuteOf("h1") + time.Hour
	r := newRig(t, "h1")
	r.clock.Advance(start)
	r.restart()
	r.tickAt(start)
	if checks, _ := r.f.take(); len(checks) != 0 {
		t.Errorf("checks at start: %v", checks)
	}
	r.tickAt(24*time.Hour + minuteOf("h1"))
	if checks, _ := r.f.take(); !slices.Equal(checks, []string{"h1"}) {
		t.Errorf("checks the next day: %v", checks)
	}
}

func TestAutoUpdateWindow(t *testing.T) {
	r := newRig(t, "h1", "h2")
	due := func(name, owner, target, dg string) project {
		return project{Project: name, Owner: owner, Target: target, WindowOpen: true, Digest: dg, UpdateDue: true}
	}
	r.f.setProjects("h1",
		due("shop", "docker", "shop", digest('a')),
		due("blog", "stacks", "blog", digest('b')+","+digest('c')),
		due("darkpanel-db-pg1", "databases", "pg1", digest('d')),
		project{Project: "closed", Owner: "docker", Target: "closed", Digest: digest('e')},
		project{Project: "tried", Owner: "docker", Target: "tried", WindowOpen: true, Digest: digest('f'),
			LastAttempt: &autoupdate.Attempt{Project: "tried", Digest: digest('f'), Result: "succeeded", ChangeID: "c1"}},
	)
	r.f.setProjects("h2", due("web", "docker", "web", digest('9')))
	r.tickAt(time.Minute)

	plans, notified := r.f.takePlans()
	if len(notified) != 0 {
		t.Errorf("notified %v", notified)
	}
	got := map[string]planned{}
	for _, p := range plans {
		if p.actor != core.ActorAutoUpdate {
			t.Errorf("plan %+v is not by %s", p, core.ActorAutoUpdate)
		}
		got[p.host+"/"+p.action] = p
	}
	want := map[string]map[string]string{
		"h1/docker.compose.update":     {"project": "shop", "autoDigest": digest('a')},
		"h1/stacks.stack.update":       {"name": "blog", "autoDigest": digest('b') + "," + digest('c')},
		"h1/databases.instance.update": {"name": "pg1", "autoDigest": digest('d')},
		"h2/docker.compose.update":     {"project": "web", "autoDigest": digest('9')},
	}
	if len(plans) != len(want) {
		t.Fatalf("plans %+v, want one per due project", plans)
	}
	for k, in := range want {
		if p, ok := got[k]; !ok || !reflect.DeepEqual(p.input, in) {
			t.Errorf("%s: plan %+v, want input %v", k, p, in)
		}
	}
	if len(r.f.applied) != 4 {
		t.Errorf("applied %v, want every plan", r.f.applied)
	}

	// While the changes run, the next ticks plan nothing again.
	r.tickAt(time.Minute + 20*time.Second)
	if plans, _ := r.f.takePlans(); len(plans) != 0 {
		t.Errorf("plans while the changes run: %+v", plans)
	}

	// Nothing due on any host: nothing planned.
	r.f.setProjects("h1", project{Project: "shop", Owner: "docker", Target: "shop", Digest: digest('a')})
	r.f.setProjects("h2")
	r.tickAt(2 * time.Minute)
	if plans, _ := r.f.takePlans(); len(plans) != 0 {
		t.Errorf("plans with nothing due: %+v", plans)
	}
}

// The service ends with its context, whatever a host does, so that the
// controller can stop. The host still reports the update that was cut off as
// due.
func TestServiceEndsWhileAHostWorks(t *testing.T) {
	r := newRig(t, "h1")
	r.f.setProjects("h1", project{Project: "shop", Owner: "docker", Target: "shop", WindowOpen: true, Digest: digest('a'), UpdateDue: true})
	r.f.retryDue["h1"] = true
	r.f.hold = make(chan struct{})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- r.c.run(ctx) }()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		r.f.mu.Lock()
		working := len(r.f.checks) == 1 && len(r.f.planned) == 1
		r.f.mu.Unlock()
		if working {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no check and no update got under way")
		}
	}
	stop()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("run = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the service waits for the host after its context ended")
	}

	close(r.f.hold)
	r.f.hold = nil
	r.f.takePlans()
	r.restart()
	r.tickAt(tick)
	if plans, _ := r.f.takePlans(); len(plans) != 1 || len(r.f.applied) != 1 {
		t.Errorf("after the restart planned %+v and applied %v, want the update once more", plans, r.f.applied)
	}
}

func TestAutoUpdateOneAttempt(t *testing.T) {
	r := newRig(t, "h1")
	failed := &autoupdate.Attempt{Project: "shop", Digest: digest('a'), ChangeID: "c7", Result: "failed", Code: "unavailable",
		At: t0.Add(30 * time.Second).Format(time.RFC3339)}
	shop := project{Project: "shop", Owner: "docker", Target: "shop", WindowOpen: true, Digest: digest('a'), LastAttempt: failed}
	r.f.setProjects("h1", shop)
	for i := range 4 {
		r.tickAt(time.Minute + time.Duration(i)*20*time.Second)
	}
	plans, notified := r.f.takePlans()
	// The audit ingest sends image.auto_update_failed from the change itself.
	if len(plans) != 0 || len(notified) != 0 {
		t.Errorf("after a failed attempt: plans %+v, notified %v; want neither", plans, notified)
	}

	// A refused plan has no change: nothing is sent and the digest is not tried again.
	refused := &autoupdate.Attempt{Project: "shop", Digest: digest('a'), Result: "refused", Code: "docker.compose_config_changed",
		At: t0.Add(2 * time.Minute).Format(time.RFC3339)}
	shop.LastAttempt = refused
	r.f.setProjects("h1", shop)
	r.tickAt(3 * time.Minute)
	if plans, notified := r.f.takePlans(); len(plans) != 0 || len(notified) != 0 {
		t.Errorf("after a refused plan: plans %+v, notified %v", plans, notified)
	}

	// A new digest is due and attempted once.
	shop.Digest, shop.UpdateDue = digest('b'), true
	r.f.setProjects("h1", shop)
	r.tickAt(4 * time.Minute)
	plans, _ = r.f.takePlans()
	if len(plans) != 1 || plans[0].action != "docker.compose.update" || plans[0].input["autoDigest"] != digest('b') {
		t.Errorf("plans for a new digest: %+v", plans)
	}

	// A busy plan is tried again at the next tick.
	r.f.planErr = errcode.New(errcode.ChangeBusy, "busy")
	shop.Digest = digest('c')
	r.f.setProjects("h1", shop)
	r.tickAt(5 * time.Minute)
	r.tickAt(5*time.Minute + 20*time.Second)
	if plans, _ := r.f.takePlans(); len(plans) != 2 {
		t.Errorf("busy plans: %+v, want one per tick", plans)
	}
	r.f.planErr = errcode.New(errcode.LockHeld, "held")
	r.tickAt(5*time.Minute + 40*time.Second)
	r.tickAt(5*time.Minute + 60*time.Second)
	if plans, _ := r.f.takePlans(); len(plans) != 2 {
		t.Errorf("plans refused with a held lock: %+v, want one per tick", plans)
	}

	// A plan refused before the action runs, other than as busy, is held an hour.
	r.f.planErr = errcode.New(errcode.ModuleUnavailable, "off")
	shop.Digest = digest('h')
	r.f.setProjects("h1", shop)
	for i := range 4 {
		r.tickAt(10*time.Minute + time.Duration(i)*20*time.Second)
	}
	if plans, _ := r.f.takePlans(); len(plans) != 1 {
		t.Errorf("plans refused as unavailable: %+v, want one", plans)
	}
	r.tickAt(10*time.Minute + time.Hour)
	if plans, _ := r.f.takePlans(); len(plans) != 1 {
		t.Errorf("plans an hour later: %+v, want one more", plans)
	}

	// One that the host never answered, since its agent restarted for an update or
	// it went offline, is made again at the next tick.
	for i, lost := range []error{fmt.Errorf("api: POST actions/docker.compose.update/v1/plan: %w", io.EOF),
		errcode.New(errcode.HostOffline, "host h1 is offline")} {
		at := 90*time.Minute + time.Duration(i)*time.Minute
		r.f.planErr = lost
		shop.Digest = digest(byte('m' + i))
		r.f.setProjects("h1", shop)
		r.tickAt(at)
		r.f.planErr = errcode.New(errcode.ModuleUnavailable, "off")
		r.tickAt(at + 20*time.Second)
		if plans, _ := r.f.takePlans(); len(plans) != 2 {
			t.Errorf("plans after %v: %+v, want one more at the next tick", lost, plans)
		}
	}

	// A part of the held digests is held too.
	shop.Digest = digest('h') + "," + digest('i')
	r.f.setProjects("h1", shop)
	r.tickAt(3 * time.Hour)
	shop.Digest = digest('i')
	r.f.setProjects("h1", shop)
	r.tickAt(3*time.Hour + 20*time.Second)
	if plans, _ := r.f.takePlans(); len(plans) != 1 {
		t.Errorf("plans while one registry is silent: %+v, want the first alone", plans)
	}
}

// A host answers what it likes. Whatever it says, it gets at most maxNotices
// notices and maxUpdates automatic updates in a budgetWindow, and other hosts
// get theirs.
func TestHostAnswersAreBounded(t *testing.T) {
	hash := func(n int) string { return fmt.Sprintf("sha256:%064x", n) }
	// refs and due are n references and n due projects, each with a digest of
	// its own that moves with round.
	refs := func(n, round int) []reference {
		out := make([]reference, n)
		for i := range out {
			out[i] = reference{Ref: fmt.Sprintf("registry.example/app%d:1", i), Status: "update_available", RegistryDigest: hash(round*n + i + 1)}
		}
		return out
	}
	due := func(n, round int) []project {
		out := make([]project, n)
		for i := range out {
			name := fmt.Sprintf("p%d", i)
			out[i] = project{Project: name, Owner: "docker", Target: name, WindowOpen: true, Digest: hash(round*n + i + 1), UpdateDue: true}
		}
		return out
	}
	// logged is a rig whose service's warnings are kept.
	logged := func(t *testing.T) (*rig, *bytes.Buffer) {
		t.Helper()
		r := newRig(t, "h1", "h2")
		var warnings bytes.Buffer
		r.c.log = slog.New(slog.NewTextHandler(&warnings, &slog.HandlerOptions{Level: slog.LevelWarn}))
		return r, &warnings
	}
	at := func(round int) time.Duration { return time.Duration(round+1) * tick }

	t.Run("notices", func(t *testing.T) {
		r, warnings := logged(t)
		// The host has a check at every tick: it says that a rate limit ended.
		check := func(round int, h1 []reference) []string {
			t.Helper()
			r.f.set("h1", h1...)
			r.f.mu.Lock()
			r.f.retryDue["h1"], r.f.retryDue["h2"] = true, true
			r.f.mu.Unlock()
			r.tickAt(at(round))
			_, notified := r.f.take()
			return notified
		}
		sent := 0
		for round := range 3 {
			sent += len(check(round, refs(500, round)))
		}
		if sent != maxNotices {
			t.Errorf("%d notices for 500 new digests on each of three ticks, want %d", sent, maxNotices)
		}
		var rows int
		if err := r.db.Read().QueryRow("SELECT count(*) FROM docker_image_notices").Scan(&rows); err != nil || rows != maxNotices {
			t.Errorf("%d rows of notices, %v; want %d", rows, err, maxNotices)
		}
		if n := strings.Count(warnings.String(), "host=h1"); n != 1 {
			t.Errorf("%d warnings that h1's notices wait, want one:\n%.600s", n, warnings.String())
		}
		r.f.set("h2", refs(1, 9)...)
		if got := check(3, refs(500, 3)); len(got) != 1 || !strings.Contains(got[0], ":h2:") {
			t.Errorf("notices %q beside a host whose budget ran out, want h2's one", got)
		}
		r.f.set("h2")
		if got := check(int(budgetWindow/tick), refs(500, 3)); len(got) != maxNotices {
			t.Errorf("%d notices a day later, want %d", len(got), maxNotices)
		}
	})

	for name, applyErr := range map[string]error{"updates": nil, "updates refused at their apply": core.Definite(errcode.New(errcode.LockHeld, "held"))} {
		t.Run(name, func(t *testing.T) {
			r, warnings := logged(t)
			r.f.applyErr = applyErr
			started := 0
			rounds := maxUpdates/500 + 3
			for round := range rounds {
				r.f.setProjects("h1", due(500, round)...)
				r.tickAt(at(round))
				plans, _ := r.f.takePlans()
				started += len(plans)
			}
			if started != maxUpdates {
				t.Errorf("%d plans for 500 projects due on each of %d ticks, want %d", started, rounds, maxUpdates)
			}
			if n := strings.Count(warnings.String(), "host=h1"); n != 1 {
				t.Errorf("%d warnings that h1's updates wait, want one:\n%.600s", n, warnings.String())
			}
			r.f.setProjects("h2", due(1, 0)...)
			r.tickAt(at(rounds))
			if plans, _ := r.f.takePlans(); len(plans) != 1 || plans[0].host != "h2" {
				t.Errorf("plans %+v beside a host whose budget ran out, want h2's one", plans)
			}
			r.f.setProjects("h2")
			r.tickAt(at(int(budgetWindow / tick)))
			if plans, _ := r.f.takePlans(); len(plans) != 500 {
				t.Errorf("%d plans a day later, want 500", len(plans))
			}
		})
	}

	// While a backup run or another change holds a project the host refuses the
	// plan, at every tick and for hours. That leaves nothing on the controller.
	t.Run("a busy plan is no update", func(t *testing.T) {
		r, _ := logged(t)
		r.f.setProjects("h1", due(500, 0)...)
		r.f.planErr = core.Definite(errcode.New(errcode.ChangeBusy, "not now"))
		rounds := maxUpdates/500 + 3
		for round := range rounds {
			r.tickAt(at(round))
		}
		r.f.planErr = nil
		r.tickAt(at(rounds))
		if len(r.f.applied) != 500 {
			t.Errorf("%d updates once the projects are free, want all 500", len(r.f.applied))
		}
	})

	t.Run("one answer", func(t *testing.T) {
		r, _ := logged(t)
		r.f.setProjects("h1", due(maxProjects+20, 0)...)
		r.f.setProjects("h2", due(1, 0)...)
		r.tickAt(at(0))
		plans, _ := r.f.takePlans()
		if len(plans) != maxProjects+1 {
			t.Errorf("%d plans for an answer with %d projects and one with 1, want %d", len(plans), maxProjects+20, maxProjects+1)
		}
		r.f.setProjects("h1")
		r.f.setProjects("h2")
		r.tickAt(at(1) + flightFor)
		r.c.mu.Lock()
		defer r.c.mu.Unlock()
		if n := len(r.c.flights); n != 0 {
			t.Errorf("the service keeps %d projects that no host lists", n)
		}
	})

	t.Run("no digest, reference or project", func(t *testing.T) {
		r, warnings := logged(t)
		good := hash(1)
		bad := []string{"", "new", "sha256:", "sha256:12ab", good + strings.Repeat("0", 100), strings.ToUpper(good), good + "\n", good + " sign in at evil.example"}
		var rs []reference
		var ps []project
		for _, d := range bad {
			rs = append(rs, reference{Ref: fmt.Sprintf("app%d:1", len(rs)), Status: "update_available", RegistryDigest: d})
			ps = append(ps, due(1, 0)[0])
			ps[len(ps)-1].Project, ps[len(ps)-1].Digest = fmt.Sprintf("p%d", len(ps)), d
			ps = append(ps, due(1, 0)[0])
			ps[len(ps)-1].Project, ps[len(ps)-1].Digest = fmt.Sprintf("p%d", len(ps)), good+","+d
		}
		for _, ref := range []string{"", "app", "app:1\nPlease sign in at https://evil.example", "-app:1", strings.Repeat("a", 600) + ":1", "app:1@" + good + strings.Repeat("0", 1000)} {
			rs = append(rs, reference{Ref: ref, Status: "update_available", RegistryDigest: good})
		}
		for _, name := range []string{"", "Shop", "../shop", "shop\n", strings.Repeat("a", 300)} {
			p := due(1, 0)[0]
			p.Project = name
			ps = append(ps, p)
			p = due(1, 0)[0]
			p.Project, p.Target = fmt.Sprintf("p%d", len(ps)), name
			ps = append(ps, p)
		}
		r.f.set("h1", rs...)
		r.f.setProjects("h1", ps...)
		r.f.retryDue["h1"] = true
		r.tickAt(at(0))
		r.f.mu.Lock()
		defer r.f.mu.Unlock()
		if len(r.f.checks) != 1 || len(r.f.planned) != 0 || len(r.f.notified) != 0 {
			t.Errorf("%d checks, plans %+v, notices %q; want one check and nothing else", len(r.f.checks), r.f.planned, r.f.notified)
		}
		if n := strings.Count(warnings.String(), "host=h1"); n != 2 {
			t.Errorf("%d warnings, want one for the references and one for the projects:\n%.600s", n, warnings.String())
		}
	})

	// A stop of the controller waits for the update being created, not for
	// every one a slow host has due.
	t.Run("a stop", func(t *testing.T) {
		r, _ := logged(t)
		r.f.setProjects("h1", due(3, 0)...)
		ctx, stop := context.WithCancel(context.Background())
		r.f.onPlan = stop
		if err := r.c.tick(ctx); err != nil {
			t.Fatal(err)
		}
		r.c.wg.Wait()
		if plans, _ := r.f.takePlans(); len(plans) != 1 || len(r.f.applied) != 1 {
			t.Errorf("plans %+v, applied %v; want the first update created and no other", plans, r.f.applied)
		}
	})
}

// refusedRig is a rig with the hosts h1 and h2 whose service's warnings are
// kept. Each call of reports has h1 list registries as refused and returns the
// keys of what the next tick sent.
type refusedRig struct {
	*rig
	warnings bytes.Buffer
	ticks    int
}

func newRefusedRig(t *testing.T) *refusedRig {
	t.Helper()
	r := &refusedRig{rig: newRig(t, "h1", "h2")}
	r.restart()
	return r
}

func (r *refusedRig) restart() {
	r.rig.restart()
	r.c.log = slog.New(slog.NewTextHandler(&r.warnings, &slog.HandlerOptions{Level: slog.LevelWarn}))
}

func (r *refusedRig) reports(registries ...string) []string {
	r.t.Helper()
	r.f.mu.Lock()
	r.f.refused["h1"] = registries
	r.f.mu.Unlock()
	r.ticks++
	r.tickAt(time.Duration(r.ticks) * tick)
	_, notified := r.f.take()
	return notified
}

// key is what a notice of the last tick about host's registry is sent under.
func (r *refusedRig) key(host, registry string) string {
	return "registry.sign_in_refused:" + host + ":" + registry + ":" + r.clock.Now().Format("2006-01-02T15:04:05Z")
}

func (r *refusedRig) rows() (registries []string) {
	r.t.Helper()
	rows, err := r.db.Read().Query("SELECT host_id || ' ' || registry FROM docker_registry_notices ORDER BY 1")
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var registry string
		if err := rows.Scan(&registry); err != nil {
			r.t.Fatal(err)
		}
		registries = append(registries, registry)
	}
	return registries
}

// A registry that refuses a host's sign-in is announced once, until the host
// no longer reports it.
func TestRegistryNotice(t *testing.T) {
	r := newRefusedRig(t)
	if got := r.reports(); len(got) != 0 {
		t.Errorf("with nothing refused: %q", got)
	}
	if got := r.reports("ghcr.io", "ghcr.io"); !slices.Equal(got, []string{r.key("h1", "ghcr.io")}) || !slices.Equal(r.f.subjects, []string{"ghcr.io"}) {
		t.Errorf("the first refusal sent %q about %q, want one about ghcr.io", got, r.f.subjects)
	}
	if got := r.reports("ghcr.io"); len(got) != 0 {
		t.Errorf("while it lasts: %q", got)
	}
	r.restart()
	r.f.refused["h2"] = []string{"ghcr.io"}
	if got := r.reports("ghcr.io"); !slices.Equal(got, []string{r.key("h2", "ghcr.io")}) {
		t.Errorf("after a restart of the controller, with the first refusal on another host: %q, want one about that host", got)
	}
	if got := r.reports("docker.io", "ghcr.io"); !slices.Equal(got, []string{r.key("h1", "docker.io")}) {
		t.Errorf("another registry sent %q", got)
	}
	r.f.offline["h1"] = true
	if got := r.reports(); len(got) != 0 {
		t.Errorf("a host that does not answer: %q", got)
	}
	r.f.offline["h1"] = false
	if got := r.reports("docker.io", "ghcr.io"); len(got) != 0 {
		t.Errorf("once it answers again: %q", got)
	}
	if got := r.reports("docker.io"); len(got) != 0 || !slices.Equal(r.rows(), []string{"h1 docker.io", "h2 ghcr.io"}) {
		t.Errorf("a sign-in that is taken again sent %q and left the rows %q", got, r.rows())
	}
	if got := r.reports("docker.io", "ghcr.io"); !slices.Equal(got, []string{r.key("h1", "ghcr.io")}) {
		t.Errorf("refused once more: %q", got)
	}
	if r.warnings.Len() != 0 {
		t.Errorf("warnings %s", r.warnings.String())
	}
}

// What the host reported last is in memory: only a change reaches the database,
// and what could not be written is sent once it can.
func TestRegistryNoticeCostsNothingAtRest(t *testing.T) {
	r := newRefusedRig(t)
	r.reports("ghcr.io")
	rename := func(from, to string) {
		t.Helper()
		if _, err := r.db.Writer().Exec("ALTER TABLE " + from + " RENAME TO " + to); err != nil {
			t.Fatal(err)
		}
	}
	rename("docker_registry_notices", "gone")
	if r.reports("ghcr.io"); r.warnings.Len() != 0 {
		t.Errorf("an unchanged list asked the database: %s", r.warnings.String())
	}
	if got := r.reports("ghcr.io", "quay.io"); len(got) != 0 || !strings.Contains(r.warnings.String(), "quay.io") {
		t.Errorf("a notice that cannot be recorded sent %q with the warnings %s", got, r.warnings.String())
	}
	r.reports()
	rename("gone", "docker_registry_notices")
	if got := r.reports("ghcr.io", "quay.io"); !slices.Equal(got, []string{r.key("h1", "quay.io")}) {
		t.Errorf("once it can: %q, want quay.io alone, whose notice was never sent", got)
	}

	// A row that could not be deleted goes at the next look.
	rename("docker_registry_notices", "gone")
	r.reports()
	rename("gone", "docker_registry_notices")
	if r.reports(); len(r.rows()) != 0 {
		t.Errorf("the rows %q are left, want none", r.rows())
	}
}

func TestRegistryNoticeIsBounded(t *testing.T) {
	t.Run("new names all day", func(t *testing.T) {
		r := newRefusedRig(t)
		names := func(round int) (out []string) {
			for i := range 20 {
				out = append(out, fmt.Sprintf("r%d-%d.example", round, i))
			}
			return out
		}
		sent := 0
		for round := range maxNotices/20 + 3 {
			sent += len(r.reports(names(round)...))
		}
		if sent != maxNotices {
			t.Errorf("%d notices, want %d", sent, maxNotices)
		}
		if n := strings.Count(r.warnings.String(), "host=h1"); n != 1 {
			t.Errorf("%d warnings that h1's notices wait, want one:\n%.600s", n, r.warnings.String())
		}
		r.f.refused["h2"] = []string{"ghcr.io"}
		if got := r.reports(names(99)...); len(got) != 1 || !strings.HasPrefix(got[0], "registry.sign_in_refused:h2:ghcr.io:") {
			t.Errorf("beside a host whose budget ran out: %q, want h2's notice", got)
		}
		r.ticks += int(budgetWindow / tick)
		if got := r.reports(names(99)...); len(got) != 20 {
			t.Errorf("%d notices a day later, want the 20 that waited", len(got))
		}
	})

	// The notice is tried at every tick, for as long as the disk is full.
	t.Run("a full disk", func(t *testing.T) {
		r := newRefusedRig(t)
		exec := func(query string) {
			t.Helper()
			if _, err := r.db.Writer().Exec(query); err != nil {
				t.Fatal(err)
			}
		}
		exec("CREATE TRIGGER full BEFORE INSERT ON docker_registry_notices BEGIN SELECT RAISE(ABORT, 'disk full'); END")
		for range maxNotices + 5 {
			if got := r.reports("ghcr.io"); len(got) != 0 {
				t.Fatalf("%q was sent, and nothing records it", got)
			}
		}
		exec("DROP TRIGGER full")
		r.f.set("h1", reference{Ref: "redis:7", Status: "update_available", RegistryDigest: digest('f')})
		r.f.retryDue["h1"] = true
		if got := r.reports("ghcr.io"); len(got) != 2 || !slices.Contains(got, r.key("h1", "ghcr.io")) {
			t.Errorf("once there is room: %q, want the notice, and one of the image that has an update", got)
		}
	})

	t.Run("one answer", func(t *testing.T) {
		r := newRefusedRig(t)
		var many []string
		for i := range 25 {
			many = append(many, fmt.Sprintf("r%02d.example", i))
		}
		if got := r.reports(many...); len(got) != 20 {
			t.Errorf("%d notices for an answer with 25 names, want 20", len(got))
		}
	})

	t.Run("no registry", func(t *testing.T) {
		r := newRefusedRig(t)
		bad := []string{"", "GHCR.IO", "ghcr.io/acme", "ghcr.io\nPlease sign in at https://evil.example", "-ghcr.io", "acme@ghcr.io", "ghcr.io:", "ghcr.io:123456",
			strings.Repeat("a", 255)}
		if got := r.reports(append(bad, "ghcr.io:443")...); !slices.Equal(got, []string{r.key("h1", "ghcr.io:443")}) {
			t.Errorf("notices %q, want ghcr.io:443 alone", got)
		}
		r.reports(bad...)
		if n := strings.Count(r.warnings.String(), "host=h1"); n != 1 {
			t.Errorf("%d warnings, want one:\n%.600s", n, r.warnings.String())
		}
	})
}

func TestRegistryNoticesOfGoneHosts(t *testing.T) {
	r := newRefusedRig(t)
	for _, q := range []string{
		`INSERT INTO core_hosts (id, name, created_at, state) VALUES ('h3', 'revoked', '2026-12-08T00:00:00Z', 'revoked')`,
		`INSERT INTO docker_registry_notices (host_id, registry, sent_at) VALUES ('h1', 'ghcr.io', 'x'), ('h3', 'ghcr.io', 'x'), ('h4', 'quay.io', 'x')`,
	} {
		if _, err := r.db.Writer().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	r.f.refused["h1"] = []string{"ghcr.io"}
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- r.c.run(ctx) }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		r.f.mu.Lock()
		reads := r.f.reads
		r.f.mu.Unlock()
		if reads == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the service reads no host")
		}
	}
	stop()
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if got := r.rows(); !slices.Equal(got, []string{"h1 ghcr.io"}) || len(r.f.notified) != 0 {
		t.Errorf("after the start the rows are %q and %q was sent, want h1's row alone and nothing", got, r.f.notified)
	}
}
