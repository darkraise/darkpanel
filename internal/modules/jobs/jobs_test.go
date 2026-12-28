package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/darkraise/darkpanel/internal/platform"
)

var (
	adminP  = core.Principal{Actor: "user:admin", UserID: "admin", Scope: core.ScopeAdmin, Source: "192.0.2.1"}
	viewerP = core.Principal{Actor: "user:viewer", UserID: "viewer", Scope: core.ScopeRead, Source: "192.0.2.2"}
)

// units is a core.Units and core.TimerReader in memory: Start makes a unit
// active and Stop inactive at once.
type units struct {
	mu     sync.Mutex
	calls  []string
	active map[string]bool
	timers []core.TimerInfo
	runs   map[string]core.ServiceRun
	// stopFails names the units whose Stop fails.
	stopFails map[string]bool
	// off makes Start, Restart and Enable of a job unit answer the runtime
	// guard's refusal, as when jobs is off; with refusals above 0, jobs
	// comes back on after that many refusals.
	off      bool
	refusals int
	// states overrides State for a unit; stateFails names the units whose
	// State fails.
	states     map[string]core.UnitState
	stateFails map[string]bool
	// afterStart runs after a Start that passed.
	afterStart func(unit string)
	// stubborn names the units whose run a Stop does not end; a Kill does.
	stubborn map[string]bool
	// polls counts the State calls of each unit.
	polls map[string]int
}

// guard is the runtime's jobs unit guard over this client.
func (u *units) guard(unit string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.off || !strings.HasPrefix(unit, "darkpanel-job-") {
		return nil
	}
	if u.refusals > 0 {
		u.refusals--
		u.off = u.refusals > 0
	}
	return errcode.New(errcode.ModuleUnavailable, "jobs is off on this host")
}

func (u *units) record(call string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, call)
}

func (u *units) set(unit string, on bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.active[unit] = on
}

func (u *units) StartTransientService(context.Context, string, core.TransientService) error {
	return errors.New("not here")
}
func (u *units) StartTransientTimer(context.Context, string, core.TransientTimer) error {
	return errors.New("not here")
}
func (u *units) Start(_ context.Context, unit string) error {
	if err := u.guard(unit); err != nil {
		return err
	}
	u.record("Start " + unit)
	u.set(unit, true)
	u.mu.Lock()
	after := u.afterStart
	u.mu.Unlock()
	if after != nil {
		after(unit)
	}
	return nil
}
func (u *units) Stop(_ context.Context, unit string) error {
	u.record("Stop " + unit)
	if u.stopFails[unit] {
		return errors.New("stop failed")
	}
	u.set(unit, false)
	u.end(unit, !u.stubborn[unit])
	return nil
}

// end lets the run that states has for unit end, as a run somebody ended.
func (u *units) end(unit string, ends bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if _, ok := u.states[unit]; ok && ends {
		u.states[unit] = core.UnitState{LoadState: "loaded", ActiveState: "failed"}
	}
}
func (u *units) Restart(_ context.Context, unit string) error {
	if err := u.guard(unit); err != nil {
		return err
	}
	u.record("Restart " + unit)
	u.set(unit, true)
	return nil
}
func (u *units) Kill(_ context.Context, unit string, sig syscall.Signal) error {
	u.record(fmt.Sprintf("Kill %s %d", unit, sig))
	u.end(unit, true)
	return nil
}
func (u *units) ResetFailed(_ context.Context, unit string) error {
	u.record("ResetFailed " + unit)
	return nil
}
func (u *units) Enable(_ context.Context, f ...string) error {
	for _, unit := range f {
		if err := u.guard(unit); err != nil {
			return err
		}
	}
	u.record("Enable " + strings.Join(f, " "))
	return nil
}
func (u *units) Disable(_ context.Context, f ...string) error {
	u.record("Disable " + strings.Join(f, " "))
	return nil
}
func (u *units) Reload(context.Context) error { u.record("Reload"); return nil }
func (u *units) List(context.Context, string) ([]core.UnitStatus, error) {
	return nil, errors.New("not here")
}
func (u *units) State(_ context.Context, unit string) (core.UnitState, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.polls != nil {
		u.polls[unit]++
	}
	if u.stateFails[unit] {
		return core.UnitState{}, errors.New("state failed")
	}
	if st, ok := u.states[unit]; ok {
		return st, nil
	}
	if u.active[unit] {
		return core.UnitState{LoadState: "loaded", ActiveState: "active"}, nil
	}
	return core.UnitState{LoadState: "loaded", ActiveState: "inactive"}, nil
}
func (u *units) Timers(context.Context) ([]core.TimerInfo, error) { return slices.Clone(u.timers), nil }
func (u *units) LastRun(_ context.Context, unit string) (core.ServiceRun, error) {
	return u.runs[unit], nil
}

// runner answers systemd-analyze calendar: "every tuesday" fails and
// "2020-01-01" never elapses, as systemd-analyze says, and anything else
// elapses daily at 03:00 UTC.
type runner struct{ journal func(args []string) string }

func (r runner) Run(_ context.Context, cmd core.Cmd) (core.CmdResult, error) {
	if cmd.Path == platform.JournalctlPath {
		if r.journal == nil {
			return core.CmdResult{}, nil
		}
		return core.CmdResult{Stdout: []byte(r.journal(cmd.Args))}, nil
	}
	if cmd.Path != platform.SystemdAnalyzePath || len(cmd.Args) != 4 || !slices.Equal(cmd.Args[:3], platform.CalendarArgs("")[:3]) {
		return core.CmdResult{}, fmt.Errorf("unexpected command %s %q", cmd.Path, cmd.Args)
	}
	switch cmd.Args[3] {
	case "every tuesday":
		return core.CmdResult{ExitCode: 1, Stderr: []byte("Failed to parse calendar specification 'every tuesday': Invalid argument\n")}, nil
	case "2020-01-01":
		return core.CmdResult{Stdout: []byte("  Original form: 2020-01-01\nNormalized form: 2020-01-01 00:00:00\n    Next elapse: never\n")}, nil
	}
	return core.CmdResult{Stdout: []byte("Normalized form: " + cmd.Args[3] + "\n" +
		"    Next elapse: Fri 2026-11-27 10:00:00 +07\n       (in UTC): Fri 2026-11-27 03:00:00 UTC\n       From now: 10h left\n" +
		"   Iteration #2: Sat 2026-11-28 10:00:00 +07\n       (in UTC): Sat 2026-11-28 03:00:00 UTC\n" +
		"   Iteration #3: Sun 2026-11-29 10:00:00 +07\n       (in UTC): Sun 2026-11-29 03:00:00 UTC\n")}, nil
}

func (runner) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("not here")
}

func (runner) Pipe(context.Context, core.Cmd, io.Reader, io.Writer) error {
	return errors.New("runner: Pipe is not faked")
}

// rig is a host for the module: its unit and scripts directories in a
// temporary tree, the real file writer over an agent database, the units
// fake and canned account and cron files.
type rig struct {
	t        *testing.T
	root     string
	m        module
	units    *units
	files    map[string]string // canned files, by path
	gone     map[string]bool   // paths a read finds missing although a glob lists them
	gid      int               // alice's primary group
	db       *store.DB
	engine   *lifecycle.Engine
	journal  *coretest.MemJournal
	writer   *platform.Files
	ownStore *platform.Ownership
	logged   func(args []string) string // what journalctl answers
}

func newRig(t *testing.T) *rig {
	t.Helper()
	root := t.TempDir()
	r := &rig{t: t, root: root, units: &units{active: map[string]bool{}, runs: map[string]core.ServiceRun{}}, files: map[string]string{}, gone: map[string]bool{}}
	r.gid = os.Getegid()
	// carol's group is one an unprivileged run can give a file, as alice's is.
	carolGid := r.gid
	if os.Geteuid() == 0 {
		r.gid, carolGid = 4242, 4243
	}
	r.files[passwdFile] = fmt.Sprintf("root:x:0:0:root:/root:/bin/bash\nalice:x:1000:%d:Alice:/home/alice:/bin/bash\n"+
		"daemon:x:1:1:daemon:/usr/sbin:/usr/sbin/nologin\nbob:x:1001:1001:Bob:/home/bob:/usr/sbin/nologin\n"+
		"carol:x:1002:%d:Carol:/home/carol:/bin/bash\n", r.gid, carolGid)
	r.files[shellsFile] = "/bin/sh\n/bin/bash\n"
	unitDir := filepath.Join(root, "units")
	if err := os.Mkdir(unitDir, 0o750); err != nil {
		t.Fatal(err)
	}
	r.m = module{d: deps{readFile: r.readFile, glob: r.glob, zone: func() string { return "Asia/Ho_Chi_Minh" }}, unitDir: unitDir, scriptDir: filepath.Join(root, "jobs"), wait: time.Second}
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
	if _, err := store.Migrate(ctx, db, store.MigrateOptions{
		Side: store.SideAgent, BinaryVersion: "test", BackupRoot: filepath.Join(t.TempDir(), "backups"), Keep: 5, Now: time.Now(),
	}, set, []store.MigrationSet{{Module: ID, FS: r.m.Manifest().Migrations[core.SideAgent]}}); err != nil {
		t.Fatal(err)
	}
	r.db = db
	r.ownStore = platform.NewOwnership(db)
	r.writer = platform.NewFiles(platform.FilesConfig{
		Owned: map[string][]core.OwnedPath{ID: {
			{Path: unitDir, Kind: core.OwnedUnitSet, Pattern: UnitPattern},
			{Path: r.m.scriptDir, Kind: core.OwnedDir, Pattern: scriptPattern},
		}},
		Ownership: r.ownStore, Clock: coretest.NewFakeClock(time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)), TestMode: true,
	})
	r.journal = &coretest.MemJournal{}
	reg, err := core.NewRegistry(r.m)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: r.journal, Redact: schema.Redact,
		Base: r.env(adminP), ModuleUnits: func(string) core.Units { return r.units },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	r.engine = eng
	return r
}

// env is the Env a handler of the module gets as p.
func (r *rig) env(p core.Principal) core.Env {
	return core.Env{HostID: "h1", DB: r.db, Files: r.writer, Exec: runner{func(args []string) string {
		if r.logged == nil {
			return ""
		}
		return r.logged(args)
	}}, Units: r.units, Sealer: coretest.Sealer{}, Principal: p,
		Clock: coretest.NewFakeClock(time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)), Log: slog.New(slog.DiscardHandler)}
}

// readFile serves the canned files and reads the rest from disk.
func (r *rig) readFile(name string) ([]byte, error) {
	if r.gone[name] {
		return nil, fs.ErrNotExist
	}
	if s, ok := r.files[name]; ok {
		return []byte(s), nil
	}
	if !strings.HasPrefix(name, r.root) {
		return nil, fs.ErrNotExist
	}
	return os.ReadFile(name) //nolint:gosec // G304: a path in the test's temporary tree
}

// glob matches the canned files and the temporary tree.
func (r *rig) glob(pattern string) ([]string, error) {
	if strings.HasPrefix(pattern, r.root) {
		return filepath.Glob(pattern)
	}
	var out []string
	for name := range r.files {
		if ok, _ := filepath.Match(pattern, name); ok {
			out = append(out, name)
		}
	}
	return out, nil
}

func (r *rig) apply(action, input string) core.ChangeView {
	r.t.Helper()
	ctx := context.Background()
	pv, err := r.engine.Plan(ctx, adminP, core.ActionRef{Name: action, Version: 1}, json.RawMessage(input), core.PlanOptions{})
	if err != nil {
		r.t.Fatalf("plan %s %s: %v", action, input, err)
	}
	cv, err := r.engine.Apply(ctx, adminP, pv.PlanID, core.ApplyOptions{})
	if err != nil || cv.State != core.StateCompleted {
		r.t.Fatalf("apply %s: %+v %+v, %v", action, cv, cv.Error, err)
	}
	return cv
}

func (r *rig) planErr(action, input string) error {
	r.t.Helper()
	_, err := r.engine.Plan(context.Background(), adminP, core.ActionRef{Name: action, Version: 1}, json.RawMessage(input), core.PlanOptions{})
	return err
}

func (r *rig) read(p core.Principal, action, input string, out any) {
	r.t.Helper()
	raw, err := r.engine.Read(context.Background(), p, core.ActionRef{Name: action, Version: 1}, json.RawMessage(input))
	if err != nil {
		r.t.Fatalf("read %s: %v", action, err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) path(dir, name string) string { return filepath.Join(r.root, dir, name) }

func (r *rig) text(path string) string {
	r.t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // G304: a path in the test's temporary tree
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

func golden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name)) //nolint:gosec // G304: a golden file of the test
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const backupInput = `{"slug":"backup","description":"Nightly 100% backup","schedule":"*-*-* 03:00:00","user":"alice",` +
	`"command":"tar czf /tmp/x.tgz /etc","timeoutSeconds":3600,"catchUp":true,"randomDelaySeconds":300}`

// TestCreateUnits is M11 spec section 6's job: a oneshot service, its timer
// and a root-only 0700 script in a 0700 directory, which systemd hands to the
// job through LoadCredential=.
func TestCreateUnits(t *testing.T) {
	r := newRig(t)
	r.apply("jobs.job.create", backupInput)
	for _, name := range []string{"darkpanel-job-backup.service", "darkpanel-job-backup.timer"} {
		if got, want := r.text(r.path("units", name)), golden(t, name); got != want {
			t.Errorf("%s:\n%s\nwant:\n%s", name, got, want)
		}
	}
	script := r.path("jobs", "backup.sh")
	if got := r.text(script); got != "tar czf /tmp/x.tgz /etc\n" {
		t.Errorf("script %q", got)
	}
	info, err := os.Stat(script)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	if info.Mode().Perm() != 0o700 || int(st.Gid) != os.Getegid() || int(st.Uid) != os.Geteuid() {
		t.Errorf("script mode %o owner %d:%d, want 700 %d:%d", info.Mode().Perm(), st.Uid, st.Gid, os.Geteuid(), os.Getegid())
	}
	if dir, err := os.Stat(filepath.Join(r.root, "jobs")); err != nil || dir.Mode().Perm() != 0o700 {
		t.Errorf("jobs directory %v, %v; want mode 0700", dir, err)
	}
	if want := []string{"Reload", "Enable darkpanel-job-backup.timer", "Start darkpanel-job-backup.timer"}; !slices.Equal(r.units.calls, want) {
		t.Errorf("unit calls %q, want %q", r.units.calls, want)
	}
	for _, name := range []string{"create", "update"} {
		def := findAction(t, r.m, "jobs.job."+name)
		if !def.Spec.StepUp || def.Spec.MinScope != core.ScopeAdmin {
			t.Errorf("jobs.job.%s: StepUp %t, MinScope %s; want step-up and admin", name, def.Spec.StepUp, def.Spec.MinScope)
		}
	}
	for _, name := range []string{"delete", "enable", "disable", "run"} {
		if def := findAction(t, r.m, "jobs.job."+name); def.Spec.StepUp || def.Spec.MinScope != core.ScopeAdmin {
			t.Errorf("jobs.job.%s: StepUp %t, MinScope %s; want admin without step-up", name, def.Spec.StepUp, def.Spec.MinScope)
		}
	}
	if err := r.planErr("jobs.job.create", backupInput); !isInvalid(err) {
		t.Errorf("creating backup twice: %v", err)
	}
	// The journal, which the controller's audit log copies for read-scope
	// principals too, never holds the command text (spec section 0).
	for _, e := range r.journal.Entries() {
		if strings.Contains(string(e.Input), "tar czf") {
			t.Errorf("journal entry %s %s holds the command: %s", e.Action, e.Phase, e.Input)
		}
	}
	planted := r.path("units", "darkpanel-job-planted.service")
	if err := os.WriteFile(planted, []byte("[Service]\nUser=root\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = r.planErr("jobs.job.create", strings.Replace(backupInput, `"backup"`, `"planted"`, 1))
	if !isInvalid(err) || !strings.Contains(err.Error(), "Darkpanel did not write it") {
		t.Errorf("creating over a planted unit: %v", err)
	}
	for field, input := range map[string]string{
		"a nologin user":  strings.NewReplacer(`"alice"`, `"bob"`, `"backup"`, `"other"`).Replace(backupInput),
		"a system user":   strings.NewReplacer(`"alice"`, `"daemon"`, `"backup"`, `"other"`).Replace(backupInput),
		"/timeoutSeconds": `{"slug":"other","schedule":"daily","user":"root","command":"true","timeoutSeconds":30}`,
	} {
		if err := r.planErr("jobs.job.create", input); !isInvalid(err) {
			t.Errorf("create with a bad %s: %v", field, err)
		}
	}
}

func isInvalid(err error) bool {
	var e *errcode.Error
	return errors.As(err, &e) && e.Code == errcode.InvalidInput
}

func findAction(t *testing.T, m module, name string) core.ActionDef {
	t.Helper()
	for _, a := range m.Manifest().Actions {
		if a.Spec.Name == name {
			return a
		}
	}
	t.Fatalf("no action %s", name)
	return core.ActionDef{}
}

// TestScheduleInvalid refuses a schedule systemd-analyze cannot parse with
// its message and shows the next three runs of a valid one.
func TestScheduleInvalid(t *testing.T) {
	r := newRig(t)
	err := r.planErr("jobs.job.create", strings.Replace(backupInput, `*-*-* 03:00:00`, `every tuesday`, 1))
	if !isInvalid(err) || !strings.Contains(err.Error(), "Failed to parse calendar specification 'every tuesday': Invalid argument") {
		t.Errorf("plan with every tuesday: %v", err)
	}
	var check ScheduleCheck
	r.read(adminP, "jobs.schedule.check", `{"schedule":"*-*-* 03:00:00"}`, &check)
	if want := []string{"2026-11-27T03:00:00Z", "2026-11-28T03:00:00Z", "2026-11-29T03:00:00Z"}; !slices.Equal(check.Next, want) {
		t.Errorf("next runs %q, want %q", check.Next, want)
	}
	// A host in UTC prints no "(in UTC)" lines.
	next, err := parseCalendar("Normalized form: daily\n    Next elapse: Fri 2026-11-27 00:00:00 UTC\n" +
		"   Iteration #2: Sat 2026-11-28 00:00:00 UTC\n   Iteration #3: Sun 2026-11-29 00:00:00 UTC\n")
	if want := []string{"2026-11-27T00:00:00Z", "2026-11-28T00:00:00Z", "2026-11-29T00:00:00Z"}; err != nil || !slices.Equal(next, want) {
		t.Errorf("next runs in UTC %q, %v; want %q", next, err, want)
	}
}

// undoChange undoes a change and waits until the undo has settled.
func (r *rig) undoChange(changeID string) core.ChangeView {
	r.t.Helper()
	ctx := context.Background()
	if _, err := r.engine.Undo(ctx, adminP, changeID, nil); err != nil {
		r.t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		v, err := r.engine.Change(ctx, changeID)
		if err != nil {
			r.t.Fatal(err)
		}
		if v.State != core.StateUndoing || time.Now().After(deadline) {
			return v
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestUpdateUndo undoes an update to the previous units and script byte for
// byte, and runs a job now with no typed phrase.
func TestUpdateUndo(t *testing.T) {
	r := newRig(t)
	r.apply("jobs.job.create", backupInput)
	paths := []string{r.path("units", "darkpanel-job-backup.service"), r.path("units", "darkpanel-job-backup.timer"), r.path("jobs", "backup.sh")}
	var before []string
	for _, p := range paths {
		before = append(before, r.text(p))
	}
	updated := strings.NewReplacer(`*-*-* 03:00:00`, `daily`, `tar czf /tmp/x.tgz /etc`, `rsync -a /srv /backup`, `"alice"`, `"carol"`).Replace(backupInput)
	r.units.calls = nil
	cv := r.apply("jobs.job.update", updated)
	if want := []string{"Reload", "Restart darkpanel-job-backup.timer"}; !slices.Equal(r.units.calls, want) {
		t.Errorf("update calls %q, want %q: a running timer takes its new schedule on a restart", r.units.calls, want)
	}
	if got := r.text(paths[2]); got != "rsync -a /srv /backup\n" {
		t.Fatalf("updated script %q", got)
	}
	if got := r.text(paths[1]); !strings.Contains(got, "OnCalendar=daily\n") {
		t.Fatalf("updated timer:\n%s", got)
	}
	if def := findAction(t, r.m, "jobs.job.update"); def.Spec.Class != core.ClassCompensable || def.Spec.TypedConfirmation {
		t.Errorf("update class %s, typed confirmation %t", def.Spec.Class, def.Spec.TypedConfirmation)
	}
	// A viewer reads a change's effects, and the command text is admin-only
	// (spec section 0): the effect names each script by its digest.
	views, err := r.engine.Effects(context.Background(), cv.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(views)
	if len(views) == 0 || strings.Contains(string(raw), "tar czf") || strings.Contains(string(raw), "rsync -a") {
		t.Errorf("the update's effects show a command: %s", raw)
	}
	if v := r.undoChange(cv.ID); v.State != core.StateReverted {
		t.Fatalf("undo: %+v", v)
	}
	for i, p := range paths {
		if got := r.text(p); got != before[i] {
			t.Errorf("%s after the undo:\n%s\nwant:\n%s", p, got, before[i])
		}
	}
	info, err := os.Stat(paths[2])
	if err != nil {
		t.Fatal(err)
	}
	if int(info.Sys().(*syscall.Stat_t).Gid) != os.Getegid() || info.Mode().Perm() != 0o700 {
		t.Errorf("the undone script's group is %d mode %o, want the agent's %d and 700", info.Sys().(*syscall.Stat_t).Gid, info.Mode().Perm(), os.Getegid())
	}

	r.units.calls = nil
	r.apply("jobs.job.run", `{"slug":"backup"}`)
	if want := []string{"Start darkpanel-job-backup.service"}; !slices.Equal(r.units.calls, want) {
		t.Errorf("run calls %q, want %q", r.units.calls, want)
	}
	// The fake counts the started service as active, as one that still runs.
	for _, state := range []string{"active", "activating"} {
		r.units.states = map[string]core.UnitState{"darkpanel-job-backup.service": {LoadState: "loaded", ActiveState: state}}
		h := runHandler{m: r.m}
		if _, err := h.Plan(context.Background(), r.env(adminP), SlugInput{Slug: "backup"}); errcode.From(err).Code != errcode.InvalidInput {
			t.Errorf("a plan to run a job that is %s: %v", state, err)
		}
		if _, err := h.Apply(context.Background(), r.env(adminP), SlugInput{Slug: "backup"}); errcode.From(err).Code != errcode.InvalidInput {
			t.Errorf("a run of a job that is %s: %v", state, err)
		}
	}
	r.units.states = nil
	r.units.set("darkpanel-job-backup.service", false)
	if def := findAction(t, r.m, "jobs.job.run"); !def.Spec.ForwardOnly || def.Spec.TypedConfirmation {
		t.Errorf("run: forward-only %t, typed confirmation %t", def.Spec.ForwardOnly, def.Spec.TypedConfirmation)
	}

	// Delete removes every file and the timer; its undo brings them back.
	r.units.calls = nil
	r.units.states = map[string]core.UnitState{"darkpanel-job-backup.service": {LoadState: "loaded", ActiveState: "failed"}}
	cv = r.apply("jobs.job.delete", `{"slug":"backup"}`)
	r.units.states = nil
	for _, p := range paths {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s after delete: %v", p, err)
		}
	}
	if want := []string{"Stop darkpanel-job-backup.timer", "Disable darkpanel-job-backup.timer", "ResetFailed darkpanel-job-backup.service", "Reload"}; !slices.Equal(r.units.calls, want) {
		t.Errorf("delete calls %q, want %q", r.units.calls, want)
	}
	if v := r.undoChange(cv.ID); v.State != core.StateReverted {
		t.Fatalf("undo the delete: %+v", v)
	}
	for i, p := range paths {
		if got := r.text(p); got != before[i] {
			t.Errorf("%s after undoing the delete differs", p)
		}
	}
	if !r.units.active["darkpanel-job-backup.timer"] {
		t.Error("undoing the delete left the timer stopped")
	}
}

// A form that was opened before somebody else's change holds the old fields, so
// the plan of an update says each field that it changes.
func TestUpdatePlanNamesFields(t *testing.T) {
	r := newRig(t)
	r.apply("jobs.job.create", backupInput)
	pv, err := r.engine.Plan(context.Background(), adminP, core.ActionRef{Name: "jobs.job.update", Version: 1}, json.RawMessage(
		`{"slug":"backup","schedule":"daily","user":"alice","command":"tar czf /tmp/token.tgz /etc","timeoutSeconds":60,"randomDelaySeconds":300}`), core.PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range pv.Diff {
		if d.Op != " " {
			got = append(got, d.Op+" "+d.Text)
		}
	}
	want := []string{
		"- description: Nightly 100% backup", "+ description: none",
		"- schedule: *-*-* 03:00:00", "+ schedule: daily",
		"- command: 23 bytes", "+ command: another one, of 27 bytes",
		"- timeout: 3600 seconds", "+ timeout: 60 seconds",
		"- catch up a missed run: yes", "+ catch up a missed run: no",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the plan says %q, want %q", got, want)
	}
}

func TestScriptDelivery(t *testing.T) {
	r := newRig(t)
	pv, err := r.engine.Plan(context.Background(), adminP, core.ActionRef{Name: "jobs.job.create", Version: 1}, json.RawMessage(backupInput), core.PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool {
		return strings.HasSuffix(l.Text, "/var/lib/darkpanel/jobs/backup.sh (mode 0700, root only; systemd hands it to the job)")
	}) {
		t.Errorf("create plan %+v; want the script line saying it is root only", pv.Diff)
	}
	r.apply("jobs.job.create", backupInput)
	svc := r.text(r.path("units", "darkpanel-job-backup.service"))
	for _, line := range []string{"LoadCredential=script:/var/lib/darkpanel/jobs/backup.sh\n", "ExecStart=/bin/sh ${CREDENTIALS_DIRECTORY}/script\n"} {
		if !strings.Contains(svc, line) {
			t.Errorf("service text\n%s\nholds no %q", svc, line)
		}
	}
	info, err := os.Stat(r.path("jobs", "backup.sh"))
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	if info.Mode().Perm() != 0o700 || int(st.Gid) != os.Getegid() {
		t.Errorf("script mode %o group %d, want 700 and the agent's group %d", info.Mode().Perm(), st.Gid, os.Getegid())
	}
	if dir, err := os.Stat(filepath.Join(r.root, "jobs")); err != nil || dir.Mode().Perm() != 0o700 {
		t.Errorf("jobs directory %v, %v; want mode 0700", dir, err)
	}
}

func (r *rig) note(cv core.ChangeView) string {
	r.t.Helper()
	var out Changed
	if err := json.Unmarshal(cv.Output, &out); err != nil {
		r.t.Fatalf("output %s: %v", cv.Output, err)
	}
	return out.Note
}

func (r *rig) isActive(unit string) bool {
	r.t.Helper()
	st, err := r.units.State(context.Background(), unit)
	if err != nil {
		r.t.Fatal(err)
	}
	return st.ActiveState == "active"
}

// TestPausedOutcome is the paused outcome of spec section 4: a job change
// that meets jobs turned off completes with its files written, its timer
// stopped, disabled and remembered for the on hook, and a note.
func TestPausedOutcome(t *testing.T) {
	const timer = "darkpanel-job-backup.timer"
	ctx := context.Background()
	t.Run("refused start", func(t *testing.T) {
		r := newRig(t)
		r.units.off = true
		cv := r.apply("jobs.job.create", backupInput)
		if got := r.note(cv); got != pausedNote {
			t.Errorf("note %q, want %q", got, pausedNote)
		}
		calls := r.units.calls
		if slices.Contains(calls, "Start "+timer) || !slices.Contains(calls, "Stop "+timer) || !slices.Contains(calls, "Disable "+timer) {
			t.Errorf("calls %q: want the timer stopped and disabled, never started", calls)
		}
		if got := r.paused(); !slices.Equal(got, []string{timer}) {
			t.Errorf("paused %q, want %q", got, timer)
		}
		if r.isActive(timer) {
			t.Error("the timer runs while jobs is off")
		}
		f, err := r.m.readJob(ctx, r.env(adminP), "backup")
		if err != nil || f == nil || !f.Enabled || f.Service == "" {
			t.Errorf("readJob = %+v, %v; want the job's files with Enabled true", f, err)
		}
	})
	t.Run("paused while waiting", func(t *testing.T) {
		r := newRig(t)
		r.units.afterStart = r.offHook(t, timer)
		cv := r.apply("jobs.job.create", backupInput)
		r.units.mu.Lock()
		polls := r.units.polls[timer]
		r.units.mu.Unlock()
		// Verify reads the state too; a wait to the deadline polls about 20 times.
		if polls >= 5 {
			t.Errorf("the timer's state was read %d times after the off hook remembered it: the wait must end at once", polls)
		}
		if got := r.note(cv); got != pausedNote {
			t.Errorf("note %q, want %q", got, pausedNote)
		}
		if got := r.paused(); !slices.Equal(got, []string{timer}) || r.isActive(timer) {
			t.Errorf("paused %q, active %t; want the timer remembered and stopped", got, r.isActive(timer))
		}
	})
	t.Run("back on", func(t *testing.T) {
		r := newRig(t)
		r.units.off, r.units.refusals = true, 1
		cv := r.apply("jobs.job.create", backupInput)
		if got := r.note(cv); got != "" {
			t.Errorf("note %q, want none once jobs is back on", got)
		}
		if got := r.paused(); len(got) != 0 || !r.isActive(timer) {
			t.Errorf("paused %q, active %t; want the timer started and not remembered", got, r.isActive(timer))
		}
	})
	t.Run("off again after the retry", func(t *testing.T) {
		r := newRig(t)
		r.units.off, r.units.refusals = true, 1
		r.units.afterStart = r.offHook(t, timer)
		cv := r.apply("jobs.job.create", backupInput)
		if got := r.note(cv); got != pausedNote {
			t.Errorf("note %q, want %q", got, pausedNote)
		}
		if got := r.paused(); !slices.Equal(got, []string{timer}) || r.isActive(timer) {
			t.Errorf("paused %q, active %t; want the off hook's record kept and the timer stopped", got, r.isActive(timer))
		}
	})
	t.Run("update while paused", func(t *testing.T) {
		r := newRig(t)
		r.units.off = true
		r.apply("jobs.job.create", backupInput)
		cv := r.apply("jobs.job.update", strings.Replace(backupInput, `"command":"tar`, `"command":"nice tar`, 1))
		if got := r.note(cv); got != pausedNote {
			t.Errorf("update of a paused job: note %q, want %q", got, pausedNote)
		}
	})
	t.Run("undo of a delete", func(t *testing.T) {
		r := newRig(t)
		r.apply("jobs.job.create", backupInput)
		cv := r.apply("jobs.job.delete", `{"slug":"backup"}`)
		r.units.off = true
		r.units.calls = nil
		if v := r.undoChange(cv.ID); v.State != core.StateReverted {
			t.Fatalf("undo of the delete while jobs is off: %+v %+v", v, v.Error)
		}
		if got := r.paused(); !slices.Equal(got, []string{timer}) || r.isActive(timer) {
			t.Errorf("paused %q, active %t; want the timer remembered and stopped", got, r.isActive(timer))
		}
		if calls := r.units.calls; slices.Contains(calls, "Start "+timer) || !slices.Contains(calls, "Disable "+timer) {
			t.Errorf("calls %q: want the timer disabled, never started", calls)
		}
		if r.text(r.path("units", serviceName("backup"))) == "" {
			t.Error("the undo did not write the service back")
		}
	})
	t.Run("disabled while paused", func(t *testing.T) {
		r := newRig(t)
		r.apply("jobs.job.create", backupInput)
		r.units.off = true
		if err := r.m.OnEnabled(ctx, r.env(adminP), false); err != nil {
			t.Fatal(err)
		}
		r.apply("jobs.job.disable", `{"slug":"backup"}`)
		if got := r.paused(); len(got) != 0 {
			t.Errorf("paused %q after the disable, want none", got)
		}
		r.units.off = false
		r.units.calls = nil
		if err := r.m.OnEnabled(ctx, r.env(adminP), true); err != nil || len(r.units.calls) != 0 {
			t.Errorf("on after the disable: calls %q, %v; want none", r.units.calls, err)
		}
	})
	t.Run("refused run", func(t *testing.T) {
		r := newRig(t)
		r.apply("jobs.job.create", backupInput)
		r.units.off = true
		_, err := runHandler{m: r.m}.Apply(ctx, r.env(adminP), SlugInput{Slug: "backup"})
		if !core.IsDefinite(err) || errcode.From(err).Code != errcode.ModuleUnavailable {
			t.Errorf("run while jobs is off: %v (definite %t), want a definite module.unavailable", err, core.IsDefinite(err))
		}
	})
}

// offHook is an afterStart that plays the off hook running right after the
// start of timer passed: it remembers the timer as the hook does, stops it
// and turns jobs off. It starts counting the timer's State calls.
func (r *rig) offHook(t *testing.T, timer string) func(string) {
	return func(unit string) {
		if unit != timer {
			return
		}
		ctx := context.Background()
		if err := r.db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO jobs_paused (timer) VALUES (?) ON CONFLICT (timer) DO NOTHING`, unit)
			return err
		}); err != nil {
			t.Error(err)
		}
		r.units.mu.Lock()
		r.units.off, r.units.active[unit], r.units.polls = true, false, map[string]int{}
		r.units.mu.Unlock()
	}
}

// TestParseCalendarSystemd249: Ubuntu 22.04's systemd-analyze names the later
// elapses "Iter. #2", and on a UTC host prints no "(in UTC)" lines.
func TestParseCalendarSystemd249(t *testing.T) {
	for zone, out := range map[string]string{
		"UTC": "  Original form: *-*-* 03:30\nNormalized form: *-*-* 03:30:00\n" +
			"    Next elapse: Tue 2026-12-22 03:30:00 UTC\n       From now: 5h 21min left\n" +
			"       Iter. #2: Wed 2026-12-23 03:30:00 UTC\n       From now: 1 day 5h left\n" +
			"       Iter. #3: Thu 2026-12-24 03:30:00 UTC\n       From now: 2 days left\n",
		"+07": "  Original form: *-*-* 10:30\nNormalized form: *-*-* 10:30:00\n" +
			"    Next elapse: Tue 2026-12-22 10:30:00 +07\n       (in UTC): Tue 2026-12-22 03:30:00 UTC\n       From now: 5h 21min left\n" +
			"       Iter. #2: Wed 2026-12-23 10:30:00 +07\n       (in UTC): Wed 2026-12-23 03:30:00 UTC\n       From now: 1 day 5h left\n" +
			"       Iter. #3: Thu 2026-12-24 10:30:00 +07\n       (in UTC): Thu 2026-12-24 03:30:00 UTC\n       From now: 2 days left\n",
	} {
		got, err := parseCalendar(out)
		if want := []string{"2026-12-22T03:30:00Z", "2026-12-23T03:30:00Z", "2026-12-24T03:30:00Z"}; err != nil || !slices.Equal(got, want) {
			t.Errorf("a host in %s: %q, %v; want %q", zone, got, err, want)
		}
	}
}
