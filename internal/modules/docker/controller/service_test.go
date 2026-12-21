package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hash/fnv"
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
	offline  map[string]bool
	planErr  error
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

func (f *fakeHosts) Read(_ context.Context, p core.Principal, host string, a core.ActionRef, _ json.RawMessage) (json.RawMessage, error) {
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
		return json.Marshal(map[string]any{"projects": ps, "retryDue": f.retryDue[host]})
	}
	if a != refCheck {
		return nil, errors.New("fakeHosts: read " + a.Name)
	}
	f.checks = append(f.checks, host)
	f.actors = append(f.actors, p.Actor)
	if f.offline[host] {
		return nil, errors.New("fakeHosts: host offline")
	}
	delete(f.retryDue, host)
	return json.Marshal(map[string][]reference{"references": f.refs[host]})
}

func (f *fakeHosts) ReadInternal(context.Context, core.Principal, string, core.ActionRef, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("fakeHosts: internal read")
}

func (f *fakeHosts) Plan(_ context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, _ core.PlanOptions) (core.PlanView, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var input map[string]string
	if err := json.Unmarshal(in, &input); err != nil {
		return core.PlanView{}, err
	}
	f.planned = append(f.planned, planned{host: host, action: a.Name, actor: p.Actor, input: input})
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
	r := &rig{t: t, db: db, f: &fakeHosts{refs: map[string][]reference{}, projects: map[string][]project{}, retryDue: map[string]bool{}, offline: map[string]bool{}},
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
