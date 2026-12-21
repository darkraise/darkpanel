package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform"
)

// fakeUnits is a core.Units and core.TimerReader in memory: Start makes a
// unit active and Stop inactive at once.
type fakeUnits struct {
	mu     sync.Mutex
	calls  []string
	active map[string]bool
	timers []core.TimerInfo
}

func (u *fakeUnits) record(call string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, call)
}

func (u *fakeUnits) set(unit string, active bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.active[unit] = active
}

func (u *fakeUnits) take() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := u.calls
	u.calls = nil
	return out
}

func (u *fakeUnits) StartTransientService(context.Context, string, core.TransientService) error {
	return errors.New("not here")
}
func (u *fakeUnits) StartTransientTimer(context.Context, string, core.TransientTimer) error {
	return errors.New("not here")
}
func (u *fakeUnits) Start(_ context.Context, unit string) error {
	u.record("Start " + unit)
	u.set(unit, true)
	return nil
}
func (u *fakeUnits) Stop(_ context.Context, unit string) error {
	u.record("Stop " + unit)
	u.set(unit, false)
	return nil
}
func (u *fakeUnits) Restart(_ context.Context, unit string) error {
	u.record("Restart " + unit)
	u.set(unit, true)
	return nil
}
func (u *fakeUnits) Kill(context.Context, string, syscall.Signal) error {
	return errors.New("not here")
}
func (u *fakeUnits) ResetFailed(context.Context, string) error { return errors.New("not here") }
func (u *fakeUnits) Enable(_ context.Context, f ...string) error {
	u.record("Enable " + strings.Join(f, " "))
	return nil
}
func (u *fakeUnits) Disable(_ context.Context, f ...string) error {
	u.record("Disable " + strings.Join(f, " "))
	return nil
}
func (u *fakeUnits) Reload(context.Context) error { u.record("Reload"); return nil }
func (u *fakeUnits) List(context.Context, string) ([]core.UnitStatus, error) {
	return nil, errors.New("not here")
}
func (u *fakeUnits) State(_ context.Context, unit string) (core.UnitState, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.active[unit] {
		return core.UnitState{LoadState: "loaded", ActiveState: "active"}, nil
	}
	return core.UnitState{LoadState: "loaded", ActiveState: "inactive"}, nil
}
func (u *fakeUnits) Timers(context.Context) ([]core.TimerInfo, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.timers), nil
}
func (u *fakeUnits) LastRun(context.Context, string) (core.ServiceRun, error) {
	return core.ServiceRun{}, nil
}

const (
	testBinary      = "/usr/local/bin/darkpanel"
	badSchedule     = "every tuesday-ish"
	badScheduleText = "Failed to parse calendar specification 'every tuesday-ish': Invalid argument"
)

var operator = core.Principal{Actor: "user:u2", UserID: "u2", Scope: core.ScopeOperate, Source: "test"}

// planRig is an agent database and engine over the backups module with a
// repository at destination D1, its unit directory in a temporary tree, the
// real file writer, fake units and a runner that answers systemd-analyze.
type planRig struct {
	t       *testing.T
	db      *store.DB
	run     *fakeRunner
	units   *fakeUnits
	m       module
	unitDir string
	// stateDir is the rig's stop-state tree, in place of StateDir.
	stateDir string
	writer   *platform.Files
	clock    *coretest.FakeClock
	engine   *lifecycle.Engine
}

// The paths, volumes and instances the rig's host has.
var (
	rigMissing = map[string]bool{"/nope": true}
	rigVolumes = map[string]bool{"appdata": true}
)

func newPlanRig(t *testing.T) *planRig {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	set, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	unitDir := t.TempDir()
	r := &planRig{t: t, db: db, run: &fakeRunner{answer: calendarAnswer}, units: &fakeUnits{active: map[string]bool{}}, unitDir: unitDir,
		stateDir: filepath.Join(t.TempDir(), "backups"), clock: coretest.NewFakeClock(agentT0)}
	oldTree := openStateTree
	openStateTree = func() (core.TreeFiles, error) {
		return platform.NewFiles(platform.FilesConfig{
			Owned: map[string][]core.OwnedPath{ID: {{Path: r.stateDir, Kind: core.OwnedTree}}}, TestMode: true,
		}).Tree(r.stateDir)
	}
	t.Cleanup(func() { openStateTree = oldTree })
	dirInfo, err := os.Stat(unitDir)
	if err != nil {
		t.Fatal(err)
	}
	r.m = module{d: deps{
		unitDir: unitDir, binary: testBinary, readFile: os.ReadFile,
		stat: func(p string) (fs.FileInfo, error) {
			if rigMissing[p] {
				return nil, fs.ErrNotExist
			}
			return dirInfo, nil
		},
		volume:   func(_ context.Context, name string) (bool, error) { return rigVolumes[name], nil },
		instance: managedInstance,
	}}
	// The agent runs every module's migrations; instance sources read the
	// databases module's tables.
	if _, err := store.Migrate(ctx, db, store.MigrateOptions{
		Side: store.SideAgent, BinaryVersion: "test", BackupRoot: filepath.Join(t.TempDir(), "backups"), Keep: 5, Now: agentT0,
	}, set, []store.MigrationSet{
		{Module: ID, FS: r.m.Manifest().Migrations[core.SideAgent]},
		{Module: databases.ID, FS: databases.Module().Manifest().Migrations[core.SideAgent]},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO backups_repos (destination_id, destination_name, location, target_json,
			credentials_version, password_ct, secret_ct, created_at) VALUES ('D1', 'offsite', 's3:https://minio:9000/b/p/web-1', '{}', 1, x'00', x'00', ?)`,
			agentT0.Format(timeFormat))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.writer = platform.NewFiles(platform.FilesConfig{
		Owned:     map[string][]core.OwnedPath{ID: {{Path: unitDir, Kind: core.OwnedUnitSet, Pattern: UnitPattern}}},
		Ownership: platform.NewOwnership(db), Clock: coretest.NewFakeClock(agentT0), TestMode: true,
	})
	reg, err := core.NewRegistry(r.m)
	if err != nil {
		t.Fatal(err)
	}
	r.engine, err = lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{}, Redact: schema.Redact,
		Base: r.env(agentAdmin), ModuleUnits: func(string) core.Units { return r.units },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.engine.Close)
	return r
}

func (r *planRig) env(p core.Principal) core.Env {
	return core.Env{HostID: "h1", DB: r.db, Exec: r.run, Files: r.writer, Units: r.units, Tools: fakeTools{}, Sealer: coretest.Sealer{},
		Principal: p, Clock: r.clock, Log: slog.New(slog.DiscardHandler)}
}

// calendarAnswer is systemd-analyze calendar, with or without a base time:
// badSchedule fails as systemd says, anything else elapses daily at 03:00
// UTC.
func calendarAnswer(cmd core.Cmd) (core.CmdResult, error) {
	if cmd.Path != platform.SystemdAnalyzePath || len(cmd.Args) != 4 && len(cmd.Args) != 5 {
		return core.CmdResult{}, fmt.Errorf("unexpected command %s %q", cmd.Path, cmd.Args)
	}
	if cmd.Args[len(cmd.Args)-1] == badSchedule {
		return core.CmdResult{ExitCode: 1, Stderr: []byte(badScheduleText + "\n")}, nil
	}
	return core.CmdResult{Stdout: []byte("    Next elapse: Mon 2026-12-07 03:00:00 UTC\n   Iteration #2: Tue 2026-12-08 03:00:00 UTC\n" +
		"   Iteration #3: Wed 2026-12-09 03:00:00 UTC\n")}, nil
}

func validPlan(slug string) PlanInput {
	return PlanInput{Slug: slug, Repo: "D1", Sources: Sources{Paths: []string{"/srv"}}}
}

func (r *planRig) planAs(p core.Principal, verb string, in any) (core.PlanView, error) {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.engine.Plan(context.Background(), p, core.ActionRef{Name: ID + ".plan." + verb, Version: 1}, raw, core.PlanOptions{})
}

func (r *planRig) applyAs(p core.Principal, verb string, in any) (core.ChangeView, error) {
	r.t.Helper()
	pv, err := r.planAs(p, verb, in)
	if err != nil {
		return core.ChangeView{}, err
	}
	// Time passes while somebody reads the plan.
	r.clock.Advance(time.Second)
	cv, err := r.engine.Apply(context.Background(), p, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
	if err == nil && cv.Error != nil {
		err = errcode.New(errcode.Code(cv.Error.Code), cv.Error.Message)
	}
	return cv, err
}

func (r *planRig) apply(verb string, in any) core.ChangeView {
	r.t.Helper()
	cv, err := r.applyAs(agentAdmin, verb, in)
	if err != nil || cv.State != core.StateCompleted {
		r.t.Fatalf("apply backups.plan.%s: %+v, %v", verb, cv, err)
	}
	return cv
}

func (r *planRig) undo(id string) {
	r.t.Helper()
	ctx := context.Background()
	if _, err := r.engine.Undo(ctx, agentAdmin, id, nil); err != nil {
		r.t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		v, err := r.engine.Change(ctx, id)
		if err != nil {
			r.t.Fatal(err)
		}
		if v.State != core.StateUndoing {
			if v.State != core.StateReverted {
				r.t.Fatalf("undo of %s ended %s: %+v", id, v.State, v.Error)
			}
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("undo of %s still running", id)
		}
	}
}

// row is plan slug's record, nil when there is none.
func (r *planRig) row(slug string) *planRecord {
	r.t.Helper()
	p, err := loadPlan(context.Background(), r.db.Read(), slug)
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

// unitFile is the text of a unit in the rig's unit directory, "" when the
// file is missing.
func (r *planRig) unitFile(name string) string {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.unitDir, name)) //nolint:gosec // G304: the test's temporary tree
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func (r *planRig) owned(name string) bool {
	r.t.Helper()
	ok, err := r.writer.Owns(context.Background(), ID, filepath.Join(r.unitDir, name))
	if err != nil {
		r.t.Fatal(err)
	}
	return ok
}

// resticCalls are the commands run that were not systemd-analyze.
func (r *planRig) resticCalls() []core.Cmd {
	var out []core.Cmd
	for _, c := range r.run.calls {
		if c.Path != platform.SystemdAnalyzePath {
			out = append(out, c)
		}
	}
	return out
}

func TestPlanValidation(t *testing.T) {
	r := newPlanRig(t)
	excludes := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("*.tmp%d", i)
		}
		return out
	}
	cases := []struct {
		name   string
		mutate func(*PlanInput)
		code   errcode.Code // "" accepts
		detail string
	}{
		{"slug Nightly", func(p *PlanInput) { p.Slug = "Nightly" }, errcode.InvalidInput, ""},
		{"50 excludes", func(p *PlanInput) { p.Excludes = excludes(50) }, "", ""},
		{"51 excludes", func(p *PlanInput) { p.Excludes = excludes(51) }, errcode.InvalidInput, ""},
		{"schedule daily", func(p *PlanInput) { p.Schedule = "daily" }, "", ""},
		{"schedule refused", func(p *PlanInput) { p.Schedule = badSchedule }, errcode.InvalidInput, badScheduleText},
		{"timeout 5 min", func(p *PlanInput) { p.TimeoutSeconds = 300 }, errcode.InvalidInput, ""},
		{"timeout 25 h", func(p *PlanInput) { p.TimeoutSeconds = 25 * 3600 }, errcode.InvalidInput, ""},
		{"timeout 10 min", func(p *PlanInput) { p.TimeoutSeconds = 600 }, "", ""},
		{"no source", func(p *PlanInput) { p.Sources = Sources{} }, errcode.InvalidInput, ""},
		{"relative path", func(p *PlanInput) { p.Sources.Paths = []string{"srv"} }, errcode.InvalidInput, ""},
		{"trailing slash", func(p *PlanInput) { p.Sources.Paths = []string{"/srv/"} }, errcode.InvalidInput, ""},
		{"dot dot", func(p *PlanInput) { p.Sources.Paths = []string{"/srv/../proc"} }, errcode.InvalidInput, ""},
		{"missing path", func(p *PlanInput) { p.Sources.Paths = []string{"/nope"} }, errcode.InvalidInput, ""},
		{"missing volume", func(p *PlanInput) { p.Sources.Volumes = []VolumeSource{{Name: "gone"}} }, errcode.InvalidInput, ""},
		{"volume", func(p *PlanInput) { p.Sources.Volumes = []VolumeSource{{Name: "appdata", StopContainers: true}} }, "", ""},
		{"missing instance", func(p *PlanInput) { p.Sources.Instances = []string{"shop"} }, errcode.InvalidInput, ""},
		{"unknown repository", func(p *PlanInput) { p.Repo = "D9" }, errcode.InvalidInput, ""},
		{"no retention", func(p *PlanInput) { p.Retention = &Retention{} }, errcode.InvalidInput, ""},
	}
	for _, p := range []string{"/proc", "/proc/1", "/sys", "/dev", "/run/x", "/etc/darkpanel", "/var/lib/darkpanel", "/var/lib/darkpanel/agent"} {
		cases = append(cases, struct {
			name   string
			mutate func(*PlanInput)
			code   errcode.Code
			detail string
		}{"refused " + p, func(in *PlanInput) { in.Sources.Paths = []string{p} }, errcode.BackupsSourceRefused, ""})
	}
	for _, p := range []string{"/var/lib/darkpanel-data", "/", "/etc", "/srv"} {
		cases = append(cases, struct {
			name   string
			mutate func(*PlanInput)
			code   errcode.Code
			detail string
		}{"accepted " + p, func(in *PlanInput) { in.Sources.Paths = []string{p} }, "", ""})
	}
	for _, c := range cases {
		in := validPlan("nightly")
		c.mutate(&in)
		_, err := r.planAs(agentAdmin, "create", in)
		e := errcode.From(err)
		switch {
		case c.code == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.code != "" && e.Code != c.code:
			t.Errorf("%s: %v, want %s", c.name, err, c.code)
		case c.detail != "" && !strings.Contains(e.Detail, c.detail):
			t.Errorf("%s: detail %q, want the calendar tool's %q", c.name, e.Detail, c.detail)
		}
	}
}

func TestPlanLifecycle(t *testing.T) {
	r := newPlanRig(t)
	svc, tmr := serviceName("nightly"), timerName("nightly")
	cv := r.apply("create", validPlan("nightly"))
	got := r.row("nightly")
	if got == nil || !got.Enabled || got.Schedule != "daily" || got.RandomDelaySeconds != 3600 || got.TimeoutSeconds != 6*3600 ||
		got.Retention != defaultRetention() {
		t.Fatalf("created record %+v: want enabled, daily, 1 h delay, 6 h timeout, default retention", got)
	}
	want := renderUnits(testBinary, *got)
	if r.unitFile(svc) != want.Service || r.unitFile(tmr) != want.Timer || !r.owned(svc) || !r.owned(tmr) {
		t.Fatalf("create wrote service %q and timer %q (owned %t %t)", r.unitFile(svc), r.unitFile(tmr), r.owned(svc), r.owned(tmr))
	}
	if calls := r.units.take(); !slices.Equal(calls, []string{"Reload", "Enable " + tmr, "Start " + tmr}) {
		t.Errorf("create: calls %q", calls)
	}

	dis := r.apply("disable", SlugInput{Slug: "nightly"})
	if calls := r.units.take(); !slices.Equal(calls, []string{"Stop " + tmr, "Disable " + tmr}) {
		t.Errorf("disable: calls %q, want only the timer stopped and disabled", calls)
	}
	if r.row("nightly").Enabled || r.unitFile(tmr) != want.Timer {
		t.Errorf("disable: record %+v, timer %q", r.row("nightly"), r.unitFile(tmr))
	}
	if _, err := r.planAs(agentAdmin, "disable", SlugInput{Slug: "nightly"}); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("disable of a disabled plan: %v", err)
	}
	r.undo(dis.ID)
	if calls := r.units.take(); !slices.Equal(calls, []string{"Enable " + tmr, "Start " + tmr}) || !r.row("nightly").Enabled {
		t.Errorf("undo of disable: calls %q, enabled %t", calls, r.row("nightly").Enabled)
	}
	r.apply("disable", SlugInput{Slug: "nightly"})
	en := r.apply("enable", SlugInput{Slug: "nightly"})
	r.units.take()
	r.undo(en.ID)
	if calls := r.units.take(); !slices.Equal(calls, []string{"Stop " + tmr, "Disable " + tmr}) || r.row("nightly").Enabled {
		t.Errorf("undo of enable: calls %q, enabled %t", calls, r.row("nightly").Enabled)
	}
	r.apply("enable", SlugInput{Slug: "nightly"})
	r.units.take()

	upd := validPlan("nightly")
	upd.Schedule, upd.TimeoutSeconds = "*-*-* 03:00:00", 7200
	up := r.apply("update", upd)
	if p := r.row("nightly"); p.Schedule != upd.Schedule || p.TimeoutSeconds != 7200 || !p.Enabled || p.CreatedAt != got.CreatedAt {
		t.Errorf("updated record %+v", p)
	}
	if !strings.Contains(r.unitFile(tmr), "OnCalendar=*-*-* 03:00:00") || !strings.Contains(r.unitFile(svc), "TimeoutStartSec=10800") {
		t.Errorf("updated units:\n%s\n%s", r.unitFile(svc), r.unitFile(tmr))
	}
	if calls := r.units.take(); !slices.Equal(calls, []string{"Reload", "Restart " + tmr}) {
		t.Errorf("update: calls %q", calls)
	}
	r.undo(up.ID)
	if p := r.row("nightly"); p.Schedule != "daily" || p.TimeoutSeconds != 6*3600 || r.unitFile(svc) != want.Service || r.unitFile(tmr) != want.Timer {
		t.Errorf("undo of update: record %+v, service %q, timer %q", p, r.unitFile(svc), r.unitFile(tmr))
	}
	r.units.take()

	del := r.apply("delete", SlugInput{Slug: "nightly"})
	if r.row("nightly") != nil || r.unitFile(svc) != "" || r.unitFile(tmr) != "" || r.owned(svc) || r.owned(tmr) {
		t.Errorf("delete left record %+v, service %q, timer %q", r.row("nightly"), r.unitFile(svc), r.unitFile(tmr))
	}
	if calls := r.units.take(); !slices.Equal(calls, []string{"Stop " + tmr, "Disable " + tmr, "Reload"}) {
		t.Errorf("delete: calls %q", calls)
	}
	r.undo(del.ID)
	if p := r.row("nightly"); p == nil || !p.Enabled || p.CreatedAt != got.CreatedAt || r.unitFile(svc) != want.Service || !r.owned(tmr) {
		t.Errorf("undo of delete: record %+v, service %q", p, r.unitFile(svc))
	}
	if calls := r.units.take(); !slices.Equal(calls, []string{"Reload", "Enable " + tmr, "Start " + tmr}) {
		t.Errorf("undo of delete: calls %q", calls)
	}
	// A later change on the lock ends an earlier change's undo, so the undo
	// of a create is checked on a plan of its own.
	cv = r.apply("create", validPlan("weekly"))
	r.units.take()
	r.undo(cv.ID)
	if r.row("weekly") != nil || r.unitFile(serviceName("weekly")) != "" || r.owned(timerName("weekly")) {
		t.Errorf("undo of create left record %+v", r.row("weekly"))
	}
	if calls := r.units.take(); !slices.Equal(calls, []string{"Stop " + timerName("weekly"), "Disable " + timerName("weekly"), "Reload"}) {
		t.Errorf("undo of create: calls %q", calls)
	}
	if calls := r.resticCalls(); len(calls) != 0 {
		t.Errorf("plan changes ran %v; snapshots are never touched", calls)
	}
}

func TestPlanList(t *testing.T) {
	r := newPlanRig(t)
	r.apply("create", validPlan("a"))
	b := validPlan("b")
	b.Schedule, b.RandomDelaySeconds = "*-*-* 03:30:00", new(0)
	r.apply("create", b)
	next := time.Date(2026, 12, 7, 0, 12, 0, 0, time.UTC)
	r.units.timers = []core.TimerInfo{{Name: timerName("a"), Unit: serviceName("a"), ActiveState: "active", Next: next}}
	r.units.set(serviceName("a"), true)
	ctx := context.Background()
	if err := r.db.Write(ctx, func(tx *sql.Tx) error {
		for i, st := range []string{"failed", "succeeded"} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO backups_runs (id, plan, started_at, state) VALUES (?, 'a', ?, ?)`,
				fmt.Sprintf("r%d", i), agentT0.Add(time.Duration(i)*time.Hour).Format(timeFormat), st); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	viewer := core.Principal{Actor: "user:v", UserID: "v", Scope: core.ScopeRead, Source: "test"}
	raw, err := r.engine.Read(ctx, viewer, core.ActionRef{Name: ID + ".plan.list", Version: 1}, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var list PlanList
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Plans) != 2 {
		t.Fatalf("plans %+v", list.Plans)
	}
	pa, pb := list.Plans[0], list.Plans[1]
	if pa.Slug != "a" || pa.ScheduleText != "Every day at 00:00, up to 1 h later" || pa.NextRun != "2026-12-07T00:12:00Z" ||
		pa.LastRunState != "succeeded" || !pa.Running || !pa.Enabled {
		t.Errorf("plan a: %+v", pa)
	}
	if pb.Slug != "b" || pb.ScheduleText != "Every day at 03:30" || pb.NextRun != "" || pb.LastRunState != "" || pb.Running {
		t.Errorf("plan b: %+v", pb)
	}
}

func TestPlanRun(t *testing.T) {
	r := newPlanRig(t)
	r.apply("create", validPlan("a"))
	r.units.take()
	for _, def := range r.m.Manifest().Actions {
		s := def.Spec
		switch {
		case s.Name == ID+".plan.run" && (s.MinScope != core.ScopeOperate || !s.ForwardOnly || !s.Converges ||
			!slices.Equal(s.LockKeys, []string{LockKey})):
			t.Errorf("backups.plan.run spec %+v", s)
		case strings.HasPrefix(s.Name, ID+".plan.") && s.Name != ID+".plan.run" && s.Name != ID+".plan.list" &&
			(s.MinScope != core.ScopeAdmin || s.ForwardOnly || !slices.Equal(s.LockKeys, []string{LockKey}) || s.ApplyTimeout != 30*time.Second):
			t.Errorf("%s spec %+v: want admin, compensable, lock backups, 30 s", s.Name, s)
		case s.Name == ID+".plan.list" && s.MinScope != core.ScopeRead:
			t.Errorf("backups.plan.list scope %s, want read", s.MinScope)
		}
	}
	if _, err := r.applyAs(operator, "run", SlugInput{Slug: "a"}); err != nil {
		t.Fatal(err)
	}
	if calls := r.units.take(); !slices.Equal(calls, []string{"Start " + serviceName("a")}) {
		t.Errorf("run: calls %q", calls)
	}
	if _, err := r.planAs(operator, "run", SlugInput{Slug: "a"}); errcode.From(err).Code != errcode.BackupsRunning {
		t.Errorf("run of a running plan: %v, want %s", err, errcode.BackupsRunning)
	}
	if _, err := r.planAs(operator, "run", SlugInput{Slug: "zz"}); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("run of no plan: %v", err)
	}
	if _, err := r.planAs(agentAdmin, "delete", SlugInput{Slug: "a"}); errcode.From(err).Code != errcode.BackupsRunning {
		t.Errorf("delete of a running plan: %v, want %s", err, errcode.BackupsRunning)
	}
}

func TestScheduleCheck(t *testing.T) {
	r := newPlanRig(t)
	ref := core.ActionRef{Name: ID + ".schedule.check", Version: 1}
	out, err := r.engine.Read(context.Background(), agentAdmin, ref, []byte(`{"schedule":"daily"}`))
	if want := `{"next":["2026-12-07T03:00:00Z","2026-12-08T03:00:00Z","2026-12-09T03:00:00Z"]}`; err != nil || string(out) != want {
		t.Errorf("schedule.check of daily: %s, %v, want %s", out, err, want)
	}
	_, err = r.engine.Read(context.Background(), agentAdmin, ref, []byte(`{"schedule":"`+badSchedule+`"}`))
	e := errcode.From(err)
	if e.Code != errcode.InvalidInput || len(e.Fields) != 1 || e.Fields[0].Path != "/schedule" || e.Fields[0].Message != badScheduleText {
		t.Errorf("schedule.check of %q: %+v, want systemd's words at /schedule", badSchedule, e)
	}
}
