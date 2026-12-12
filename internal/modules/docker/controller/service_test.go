package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hash/fnv"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// t0 is a midnight, so a host's slot of the day is t0 plus its minute.
var t0 = time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)

func digest(c byte) string { return "sha256:" + strings.Repeat(string(c), 64) }

// fakeHosts answers each host's image check from its references and
// records the checks and notifications.
type fakeHosts struct {
	mu       sync.Mutex
	refs     map[string][]reference
	offline  map[string]bool
	checks   []string
	actors   []string
	notified []string
	subjects []string
}

func (f *fakeHosts) Read(_ context.Context, p core.Principal, host string, a core.ActionRef, _ json.RawMessage) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a != refCheck {
		return nil, errors.New("fakeHosts: read " + a.Name)
	}
	f.checks = append(f.checks, host)
	f.actors = append(f.actors, p.Actor)
	if f.offline[host] {
		return nil, errors.New("fakeHosts: host offline")
	}
	return json.Marshal(map[string][]reference{"references": f.refs[host]})
}

func (f *fakeHosts) ReadInternal(context.Context, core.Principal, string, core.ActionRef, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("fakeHosts: internal read")
}

func (f *fakeHosts) Plan(context.Context, core.Principal, string, core.ActionRef, json.RawMessage, core.PlanOptions) (core.PlanView, error) {
	return core.PlanView{}, errors.New("fakeHosts: plan")
}

func (f *fakeHosts) Apply(context.Context, core.Principal, string, core.ActionRef, string, core.ApplyOptions) (core.ChangeView, error) {
	return core.ChangeView{}, errors.New("fakeHosts: apply")
}

func (f *fakeHosts) Emit(_ context.Context, _ *sql.Tx, e core.NotifyEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if e.Kind != core.NotifyImageUpdateAvailable || e.Facts == nil {
		return errors.New("fakeHosts: unexpected event")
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
	r := &rig{t: t, db: db, f: &fakeHosts{refs: map[string][]reference{}, offline: map[string]bool{}}, clock: coretest.NewFakeClock(t0)}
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
