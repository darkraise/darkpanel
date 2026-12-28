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
	goruntime "runtime"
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
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// fakeUnits is a core.Units and core.TimerReader in memory: Start makes a
// unit active and Stop inactive at once. A plan's unit is what its file in
// dir says: it is read when first needed and at a Reload, and one without a
// file cannot be started, stopped or disabled, as systemd refuses it.
type fakeUnits struct {
	mu      sync.Mutex
	calls   []string
	active  map[string]bool
	failed  map[string]bool // units whose last run failed
	timers  []core.TimerInfo
	dir     string
	enabled map[string]bool
	// loaded are the texts of the units it knows, runs those the active
	// ones were started with.
	loaded, runs map[string]string
	// hook, when set, is called at each step of a change before it is made.
	hook func(step string) error
	// noDocker is a Docker that somebody has stopped, with systemd at its socket.
	noDocker bool
}

func newFakeUnits(dir string) *fakeUnits {
	return &fakeUnits{active: map[string]bool{}, failed: map[string]bool{}, dir: dir, enabled: map[string]bool{}, loaded: map[string]string{}, runs: map[string]string{}}
}

func (u *fakeUnits) record(call string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, call)
}

// step records call and asks the hook.
func (u *fakeUnits) step(call string) error {
	u.record(call)
	return u.ask(call)
}

func (u *fakeUnits) ask(step string) error {
	u.mu.Lock()
	hook := u.hook
	u.mu.Unlock()
	if hook == nil {
		return nil
	}
	return hook(step)
}

func (u *fakeUnits) setHook(hook func(string) error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.hook = hook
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

func (u *fakeUnits) file(unit string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(u.dir, unit)) //nolint:gosec // G304: the test's temporary tree
	return string(b), err == nil
}

// known reports whether unit is loaded, loading it from its file; only the
// units of plans have files. u.mu is held.
func (u *fakeUnits) known(unit string) bool {
	if _, ok := u.loaded[unit]; ok || !strings.HasPrefix(unit, unitPrefix) {
		return true
	}
	text, ok := u.file(unit)
	if ok {
		u.loaded[unit] = text
	}
	return ok
}

func (u *fakeUnits) StartTransientService(context.Context, string, core.TransientService) error {
	return errors.New("not here")
}
func (u *fakeUnits) StartTransientTimer(context.Context, string, core.TransientTimer) error {
	return errors.New("not here")
}
func (u *fakeUnits) Start(_ context.Context, unit string) error {
	return u.run("Start ", unit, false)
}
func (u *fakeUnits) Restart(_ context.Context, unit string) error {
	return u.run("Restart ", unit, true)
}
func (u *fakeUnits) run(call, unit string, again bool) error {
	if err := u.step(call + unit); err != nil {
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.known(unit) {
		return errors.New("Unit " + unit + " not found.")
	}
	if again || !u.active[unit] {
		u.active[unit], u.runs[unit] = true, u.loaded[unit]
	}
	return nil
}
func (u *fakeUnits) Stop(_ context.Context, unit string) error {
	if err := u.step("Stop " + unit); err != nil {
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.known(unit) {
		return errors.New("Unit " + unit + " not loaded.")
	}
	u.active[unit] = false
	return nil
}
func (u *fakeUnits) Kill(context.Context, string, syscall.Signal) error {
	return errors.New("not here")
}
func (u *fakeUnits) ResetFailed(_ context.Context, unit string) error {
	if err := u.step("ResetFailed " + unit); err != nil {
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.failed[unit] {
		return errors.New("Unit " + unit + " not loaded.")
	}
	delete(u.failed, unit)
	return nil
}
func (u *fakeUnits) Enable(_ context.Context, f ...string) error {
	return u.enable("Enable ", f, true)
}
func (u *fakeUnits) Disable(_ context.Context, f ...string) error {
	return u.enable("Disable ", f, false)
}
func (u *fakeUnits) enable(call string, files []string, on bool) error {
	if err := u.step(call + strings.Join(files, " ")); err != nil {
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, f := range files {
		// Disabling removes the link of a unit whose file is gone.
		if _, ok := u.file(f); !ok && (on || !u.enabled[f]) {
			return errors.New("Unit " + f + " does not exist")
		}
		u.enabled[f] = on
	}
	return nil
}
func (u *fakeUnits) Reload(context.Context) error {
	if err := u.step("Reload"); err != nil {
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.loaded = map[string]string{}
	return nil
}
func (u *fakeUnits) List(context.Context, string) ([]core.UnitStatus, error) {
	return nil, errors.New("not here")
}
func (u *fakeUnits) State(_ context.Context, unit string) (core.UnitState, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	st := core.UnitState{LoadState: "loaded", ActiveState: "inactive"}
	if u.noDocker && unit == firewall.DockerSocket {
		return core.UnitState{LoadState: "loaded", ActiveState: "active", SubState: "listening"}, nil
	}
	if !u.known(unit) {
		st.LoadState = "not-found"
	}
	switch {
	case u.active[unit]:
		st.ActiveState = "active"
	case u.failed[unit]:
		st.ActiveState = "failed"
	}
	return st, nil
}
func (u *fakeUnits) Timers(context.Context) ([]core.TimerInfo, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.timers), nil
}
func (u *fakeUnits) LastRun(context.Context, string) (core.ServiceRun, error) {
	return core.ServiceRun{}, nil
}

// hookedFiles asks the units' hook before each write and removal of a unit
// file.
type hookedFiles struct {
	*platform.Files
	units *fakeUnits
}

func (f hookedFiles) WriteUnitInSet(ctx context.Context, module, name string, data []byte) error {
	if err := f.units.ask("write " + name); err != nil {
		return err
	}
	return f.Files.WriteUnitInSet(ctx, module, name, data)
}

func (f hookedFiles) RemoveUnitInSet(ctx context.Context, module, name string) error {
	if err := f.units.ask("remove " + name); err != nil {
		return err
	}
	return f.Files.RemoveUnitInSet(ctx, module, name)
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
	r := &planRig{t: t, db: db, run: &fakeRunner{answer: calendarAnswer}, units: newFakeUnits(unitDir), unitDir: unitDir,
		stateDir: filepath.Join(t.TempDir(), "backups"), clock: coretest.NewFakeClock(agentT0)}
	oldTree, oldEval := openStateTree, evalSymlinks
	evalSymlinks = func(p string) (string, error) { return p, nil }
	openStateTree = func() (core.TreeFiles, error) {
		return platform.NewFiles(platform.FilesConfig{
			Owned: map[string][]core.OwnedPath{ID: {{Path: r.stateDir, Kind: core.OwnedTree}}}, TestMode: true,
		}).Tree(r.stateDir)
	}
	t.Cleanup(func() { openStateTree, evalSymlinks = oldTree, oldEval })
	dirInfo, err := os.Stat(unitDir)
	if err != nil {
		t.Fatal(err)
	}
	r.m = module{d: deps{
		unitDir: unitDir, binary: testBinary, readFile: os.ReadFile, zone: func() string { return "Europe/Berlin" },
		stat: func(p string) (fs.FileInfo, error) {
			if rigMissing[p] {
				return nil, fs.ErrNotExist
			}
			return dirInfo, nil
		},
		volume: func(_ context.Context, name string) (place, bool, error) {
			mount := "/var/lib/docker/volumes/" + name + "/_data"
			return place{named: mount, real: mount}, rigVolumes[name], nil
		},
		users:    func(context.Context, string) (volumeUse, error) { return volumeUse{}, nil },
		writers:  func(context.Context, []string) ([]container, error) { return nil, nil },
		instance: managedInstance,
	}}
	// The agent runs every module's migrations; instance sources read the
	// databases module's tables.
	if _, err := store.Migrate(ctx, db, store.MigrateOptions{
		Side: store.SideAgent, BinaryVersion: "test", BackupRoot: filepath.Join(t.TempDir(), "backups"), Keep: 5, Now: agentT0,
	}, set, []store.MigrationSet{
		{Module: ID, FS: r.m.Manifest().Migrations[core.SideAgent]},
		{Module: databases.ID, FS: databases.Module(nil).Manifest().Migrations[core.SideAgent]},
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
	r.engine = r.newEngine()
	return r
}

// newEngine is an agent's engine over the rig's database.
func (r *planRig) newEngine() *lifecycle.Engine {
	r.t.Helper()
	reg, err := core.NewRegistry(r.m)
	if err != nil {
		r.t.Fatal(err)
	}
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{}, Redact: schema.Redact,
		Base: r.env(agentAdmin), ModuleUnits: func(string) core.Units { return r.units },
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(eng.Close)
	return eng
}

func (r *planRig) env(p core.Principal) core.Env {
	return core.Env{HostID: runHost, DB: r.db, Exec: r.run, Files: hookedFiles{r.writer, r.units}, Units: r.units, Tools: fakeTools{}, Sealer: coretest.Sealer{},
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
	r.clock.Advance(time.Millisecond)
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
	if _, err := r.engine.Undo(context.Background(), agentAdmin, id, nil); err != nil {
		r.t.Fatal(err)
	}
	if v := r.undone(id); v.State != core.StateReverted {
		r.t.Fatalf("undo of %s ended %s: %+v", id, v.State, v.Error)
	}
}

// undone waits until the undo of change id has ended.
func (r *planRig) undone(id string) core.ChangeView {
	r.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		v, err := r.engine.Change(context.Background(), id)
		if err != nil {
			r.t.Fatal(err)
		}
		if v.State != core.StateUndoing {
			return v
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
	// Every run leaves these out, so a source in one would store nothing.
	const copied = "/var/lib/darkpanel-data/restores/01JRESTORE"
	for _, p := range []string{"/var/lib/darkpanel-data/restores", copied, "/var/cache/darkpanel-restic", "/var/cache/darkpanel-restic/x"} {
		cases = append(cases, struct {
			name   string
			mutate func(*PlanInput)
			code   errcode.Code
			detail string
		}{"left out " + p, func(in *PlanInput) { in.Sources.Paths = []string{p} }, errcode.BackupsSourceRefused, "copy the files elsewhere"})
	}
	for _, p := range []string{"/var/lib/darkpanel-data", "/var/lib/darkpanel-data/restores-old", "/var/cache", "/", "/etc", "/srv"} {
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
			t.Errorf("%s: detail %q, want %q in it", c.name, e.Detail, c.detail)
		}
	}
	in := validPlan("nightly")
	in.Sources.Paths = []string{"/srv", copied}
	if _, err := r.planAs(agentAdmin, "create", in); len(errcode.From(err).Fields) != 1 || errcode.From(err).Fields[0].Path != "/sources/paths/1" {
		t.Errorf("a restored copy as the second source: %v, want it refused at its field", err)
	}
}

// TestPlanRefusesExcludesThatEmptyASource: restic stores a directory whose
// content the excludes take in as an empty one, and the run would read
// succeeded.
func TestPlanRefusesExcludesThatEmptyASource(t *testing.T) {
	r, base := linkRig(t, []string{"disk/srv", "home/al"}, map[string]string{"srv": "disk/srv"})
	file := filepath.Join(base, "home/al/app.conf")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d := r.useStopDocker()
	oldDocker, dirs := newDocker, r.m.d.stat
	newDocker = func() *dockerapi.Client { return dockerapi.New(d.sock) }
	t.Cleanup(func() { newDocker = oldDocker })
	r.m.d.volume = dockerVolume
	r.m.d.stat = func(p string) (fs.FileInfo, error) {
		if strings.HasPrefix(p, base) {
			return os.Stat(p)
		}
		return dirs(p)
	}
	r.engine = r.newEngine()
	path := func(p string) Sources { return Sources{Paths: []string{"/etc", base + p}} }
	volume := func(name string) Sources { return Sources{Volumes: []VolumeSource{{Name: "cache"}, {Name: name}}} }

	al, srv := path("/home/al"), path("/srv") // which a link leads to B/disk/srv
	for _, c := range []struct {
		sources  Sources
		excludes []string
		refused  int    // the exclude that is, -1 for none
		names    string // the source the refusal names
	}{
		{al, []string{"B/home/al"}, 0, "B/home/al"},
		{al, []string{"B/home"}, 0, "B/home/al"},
		{al, []string{"B/home/"}, 0, "B/home/al"},
		{al, []string{"*.tmp", "B/home/cache", "B/h*/a[l]"}, 2, "B/home/al"},
		{al, []string{"/**/al"}, 0, "B/home/al"},
		// A name alone matches in the source's own path as well.
		{al, []string{"al"}, 0, "B/home/al"},
		{al, []string{"home/al"}, 0, "B/home/al"},
		{al, []string{"hom?"}, 0, "B/home/al"},
		{volume("pgdata"), []string{"_data"}, 0, "volume cache (/var/lib/docker/volumes/cache/_data)"},
		// So does all that is in it.
		{al, []string{"B/home/al/*"}, 0, "B/home/al"},
		{al, []string{"B/home/al/**"}, 0, "B/home/al"},
		{al, []string{"/"}, 0, "/etc"},
		{al, []string{"*"}, 0, "/etc"},
		// By either of its paths.
		{srv, []string{"B/srv"}, 0, "B/srv (B/disk/srv)"},
		{srv, []string{"B/disk"}, 0, "B/srv (B/disk/srv)"},
		{volume("pgdata"), []string{"/var/lib/docker/volumes/pgdata"}, 0, "volume pgdata (" + pgdataPath + ")"},
		{volume("data"), []string{"/data"}, 0, "volume data (/data/lib)"},
		{volume("data"), []string{"/var/lib/docker/volumes/data"}, 0, "volume data (/data/lib)"},

		// All but one directory of a source.
		{al, []string{"B/home/al/*", "!B/home/al/keep"}, -1, ""},
		{al, []string{"B/home/al/**", "!B/home/al/keep/**"}, -1, ""},
		{al, []string{"B/home", "!keep"}, -1, ""},
		{srv, []string{"B/srv/*", "!B/disk/srv/keep"}, -1, ""},
		{al, []string{"B/home", "!B/home/al"}, -1, ""},
		{srv, []string{"B/disk", "!B/srv"}, -1, ""},
		// restic does not walk down to what a later pattern brings back.
		{al, []string{"B/home", "!B/home/al/x/y"}, 0, "B/home/al"},
		{al, []string{"B/home", "!"}, 0, "B/home/al"},
		{al, []string{"!B/home/al", "B/home"}, 1, "B/home/al"},
		{al, []string{"B/home", "!B/home/al", "B/home/al/*"}, 2, "B/home/al"},

		{al, []string{"B/home/al/cache", "cache", "B/home/a", "B/home/al/*/*", "../al", ".", "B/home/bob"}, -1, ""},
		// restic knows only the real path, and a name alone is not followed.
		{volume("data"), []string{"docker"}, 0, "volume cache (/var/lib/docker/volumes/cache/_data)"},
		{Sources{Volumes: []VolumeSource{{Name: "data"}}}, []string{"docker"}, -1, ""},
		{Sources{Volumes: []VolumeSource{{Name: "data"}}}, []string{"/data", "!volumes/data"}, 0, "volume data (/data/lib)"},
		// restic stores a source that is a file, whatever the excludes say.
		{Sources{Paths: []string{file}}, []string{"*.conf", "B/home/al"}, -1, ""},
		// Its run fails, and tells why.
		{Sources{Volumes: []VolumeSource{{Name: "disk"}}}, []string{"/var/lib/docker"}, -1, ""},
	} {
		at := strings.NewReplacer("B/", base+"/")
		in := validPlan("a")
		in.Sources = c.sources
		for _, x := range c.excludes {
			in.Excludes = append(in.Excludes, at.Replace(x))
		}
		_, err := r.planAs(agentAdmin, "create", in)
		if c.refused < 0 {
			if err != nil {
				t.Errorf("excludes %q of %+v: %v, want them accepted", c.excludes, c.sources, err)
			}
			continue
		}
		e := errcode.From(err)
		if e.Code != errcode.InvalidInput || len(e.Fields) != 1 || e.Fields[0].Path != fmt.Sprintf("/excludes/%d", c.refused) ||
			!strings.HasPrefix(e.Detail, in.Excludes[c.refused]+" ") || !strings.Contains(e.Detail, " "+at.Replace(c.names)+":") {
			t.Errorf("excludes %q of %+v: %v, want exclude %d refused, naming it and %s", c.excludes, c.sources, err, c.refused, c.names)
			continue
		}
		// What the refusal says to add lets the plan through.
		_, add, _ := strings.Cut(e.Detail, "or add ")
		add, _, ok := strings.Cut(add, " after it")
		in.Excludes = slices.Insert(in.Excludes, c.refused+1, add)
		if _, err := r.planAs(agentAdmin, "create", in); !ok || err != nil && strings.Contains(err.Error(), at.Replace(c.names)) {
			t.Errorf("%q: with the exclude %q added as it says: %v", e.Detail, add, err)
		}
	}

	r.apply("create", validPlan("a"))
	in := validPlan("a")
	in.Excludes = []string{"/srv"}
	if _, err := r.planAs(agentAdmin, "update", in); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("an update that excludes the plan's source: %v, want %s", err, errcode.InvalidInput)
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
	if calls := r.units.take(); !slices.Equal(calls, []string{"Reload", "Enable " + tmr, "Restart " + tmr}) {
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
	if calls := r.units.take(); !slices.Equal(calls, []string{"Reload", "Enable " + tmr, "Restart " + tmr}) {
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
	if calls := r.units.take(); !slices.Equal(calls, []string{"Reload", "Enable " + tmr, "Restart " + tmr}) {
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

// planHost is a plan on its host: its record, its unit files, and its timer
// with the text it runs by.
type planHost struct {
	record, service, timer, runs string
	active, enabled              bool
}

func (r *planRig) host(slug string) planHost {
	r.t.Helper()
	h := planHost{record: string(r.m.doc(r.row(slug)).State), service: r.unitFile(serviceName(slug)), timer: r.unitFile(timerName(slug))}
	r.units.mu.Lock()
	defer r.units.mu.Unlock()
	if h.active, h.enabled = r.units.active[timerName(slug)], r.units.enabled[timerName(slug)]; h.active {
		h.runs = r.units.runs[timerName(slug)]
	}
	return h
}

// at makes the n-th step from now, counted from 1, do act in place of the
// step.
func (r *planRig) at(n int, act func() error) {
	r.units.setHook(func(string) error {
		if n--; n == 0 {
			return act()
		}
		return nil
	})
}

// counted are the steps do takes.
func (r *planRig) counted(do func()) int {
	n := 0
	r.units.setHook(func(string) error { n++; return nil })
	do()
	r.units.setHook(nil)
	return n
}

// TestPlanChangesCutOff: a plan is its record and its units, and a change
// or an undo that fails or is cut off between any two of them is put back
// whole by the undo.
func TestPlanChangesCutOff(t *testing.T) {
	ctx := context.Background()
	changed := validPlan("a")
	changed.Schedule, changed.TimeoutSeconds = "*-*-* 03:00:00", 7200
	slug := SlugInput{Slug: "a"}
	for _, tt := range []struct {
		name     string
		prepare  []string
		verb     string
		in       any
		minSteps int
	}{
		{"create", nil, "create", validPlan("a"), 5},
		{"update", []string{"create"}, "update", changed, 4},
		{"update of a disabled plan", []string{"create", "disable"}, "update", changed, 3},
		{"enable", []string{"create", "disable"}, "enable", slug, 2},
		{"disable", []string{"create"}, "disable", slug, 2},
		{"delete", []string{"create"}, "delete", slug, 5},
		{"delete of a disabled plan", []string{"create", "disable"}, "delete", slug, 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newPlanRig(t)
			for _, verb := range tt.prepare {
				if verb == "create" {
					r.apply(verb, validPlan("a"))
				} else {
					r.apply(verb, slug)
				}
			}
			before := r.host("a")
			back := func(what string, id string) {
				t.Helper()
				if v := r.undone(id); v.State != core.StateReverted {
					t.Fatalf("%s: the undo ended %s: %+v", what, v.State, v.Error)
				}
				if got := r.host("a"); got != before {
					t.Fatalf("%s: after the undo the host has\n%+v\nwant\n%+v", what, got, before)
				}
			}
			var cv core.ChangeView
			steps := r.counted(func() { cv = r.apply(tt.verb, tt.in) })
			undoSteps := r.counted(func() { r.undo(cv.ID) })
			back("an undisturbed change", cv.ID)
			if steps < tt.minSteps || undoSteps < 2 {
				t.Fatalf("the change took %d steps and its undo %d, want at least %d and 2", steps, undoSteps, tt.minSteps)
			}

			broken := errors.New("broken")
			for n := 1; n <= steps; n++ {
				what := fmt.Sprintf("step %d of %d failed", n, steps)
				r.at(n, func() error { return broken })
				cv, err := r.applyAs(agentAdmin, tt.verb, tt.in)
				r.units.setHook(nil)
				if err == nil || cv.State != core.StateFailed {
					t.Fatalf("%s: change %s, %v; want failed, its locks free", what, cv.State, err)
				}
				effects, err := r.engine.Effects(ctx, cv.ID)
				if err != nil || len(effects) != 1 || effects[0].State != core.EffectMade {
					t.Fatalf("%s: effects %+v, %v; want one made", what, effects, err)
				}
				if _, err := r.engine.Undo(ctx, agentAdmin, cv.ID, nil); err != nil {
					t.Fatalf("%s: undo: %v", what, err)
				}
				back(what, cv.ID)
			}
			for n := 1; n <= undoSteps; n++ {
				what := fmt.Sprintf("step %d of %d of the undo failed", n, undoSteps)
				cv := r.apply(tt.verb, tt.in)
				r.at(n, func() error { return broken })
				if _, err := r.engine.Undo(ctx, agentAdmin, cv.ID, nil); err != nil {
					t.Fatal(err)
				}
				v := r.undone(cv.ID)
				r.units.setHook(nil)
				if v.State != core.StateNeedsRepair {
					t.Fatalf("%s: the change is %s, want needs_repair", what, v.State)
				}
				if _, err := r.engine.Repair(ctx, agentAdmin, cv.ID, core.RepairRequest{}); err != nil {
					t.Fatalf("%s: repair: %v", what, err)
				}
				back(what, cv.ID)

				what = fmt.Sprintf("the agent died at step %d of %d of the undo", n, undoSteps)
				cv = r.apply(tt.verb, tt.in)
				r.at(n, func() error { goruntime.Goexit(); return nil })
				if _, err := r.engine.Undo(ctx, agentAdmin, cv.ID, nil); err != nil {
					t.Fatal(err)
				}
				r.engine.Close()
				r.units.setHook(nil)
				if v, err := r.engine.Change(ctx, cv.ID); err != nil || v.State != core.StateUndoing {
					t.Fatalf("%s: the change is %s, %v; want undoing until the next start", what, v.State, err)
				}
				r.engine = r.newEngine()
				if err := r.engine.Recover(ctx); err != nil {
					t.Fatal(err)
				}
				back(what, cv.ID)
			}
		})
	}
}

// TestPlanChangeAfterAFailedOne: a failed change that nobody undid leaves
// units that differ from the record, which the next change puts right.
func TestPlanChangeAfterAFailedOne(t *testing.T) {
	failed := func(r *planRig, verb string, in any) {
		t.Helper()
		r.at(1, func() error { return errors.New("broken") })
		if _, err := r.applyAs(agentAdmin, verb, in); err == nil {
			t.Fatalf("%s did not fail", verb)
		}
		r.units.setHook(nil)
	}
	slug := SlugInput{Slug: "a"}

	r := newPlanRig(t)
	r.apply("create", validPlan("a"))
	in := validPlan("a")
	in.Schedule = "*-*-* 03:00:00"
	failed(r, "update", in)
	in.Excludes = []string{"*.tmp"}
	r.apply("update", in)
	want := renderUnits(testBinary, *r.row("a"))
	if h := r.host("a"); h.service != want.Service || h.timer != want.Timer || h.runs != want.Timer {
		t.Errorf("an update that changes no unit after one that failed: %+v, want the units of its schedule", h)
	}

	failed(r, "disable", slug)
	r.apply("delete", slug)
	if h := r.host("a"); h != (planHost{record: "null"}) {
		t.Errorf("a delete after a disable that failed left %+v", h)
	}

	// Units that something else removed.
	for _, verb := range []string{"disable", "delete"} {
		r.apply("create", validPlan("a"))
		for _, name := range []string{serviceName("a"), timerName("a")} {
			if err := os.Remove(filepath.Join(r.unitDir, name)); err != nil {
				t.Fatal(err)
			}
		}
		r.units.active, r.units.enabled = map[string]bool{}, map[string]bool{}
		if err := r.units.Reload(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.apply(verb, slug)
		if h := r.host("a"); h.active || h.enabled {
			t.Errorf("%s of a plan without unit files: %+v, want no timer", verb, h)
		}
		if verb == "disable" {
			r.apply("delete", slug)
		}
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

// A delay of an hour would move the runs of a plan with a short schedule at random.
func TestTheDefaultDelayFitsTheSchedule(t *testing.T) {
	for schedule, want := range map[string]int{
		"daily": 3600, "weekly": 3600, "*-*-* 02:30": 3600, "Mon..Fri 02:30:00 Europe/Berlin": 3600, "Sun *-*-01..07 04:00": 3600,
		"hourly": 600, "*-*-* *:15": 600, "*:00:00": 600, "0/4:00": 600, "Mon..Fri 09..17:30": 600, "06,18:00": 600,
		"minutely": 0, "*:0/2": 0, "*:*": 0, "*-*-* *:00/15:00": 0, "02:00,30": 0, "*:*:0/30": 0,
	} {
		if got := defaultDelay(schedule); got != want {
			t.Errorf("a plan of %q is delayed by up to %d s, want %d", schedule, got, want)
		}
	}
}

func TestScheduleCheck(t *testing.T) {
	r := newPlanRig(t)
	ref := core.ActionRef{Name: ID + ".schedule.check", Version: 1}
	out, err := r.engine.Read(context.Background(), agentAdmin, ref, []byte(`{"schedule":"daily"}`))
	if want := `{"defaultDelaySeconds":3600,"next":["2026-12-07T03:00:00Z","2026-12-08T03:00:00Z","2026-12-09T03:00:00Z"],"timeZone":"Europe/Berlin"}`; err != nil || string(out) != want {
		t.Errorf("schedule.check of daily: %s, %v, want %s", out, err, want)
	}
	_, err = r.engine.Read(context.Background(), agentAdmin, ref, []byte(`{"schedule":"`+badSchedule+`"}`))
	e := errcode.From(err)
	if e.Code != errcode.InvalidInput || len(e.Fields) != 1 || e.Fields[0].Path != "/schedule" || e.Fields[0].Message != badScheduleText {
		t.Errorf("schedule.check of %q: %+v, want systemd's words at /schedule", badSchedule, e)
	}
}

// TestPlanDeleteAfterAFailedRun: systemd goes on listing a failed unit whose
// file is gone, so the delete clears its state.
func TestPlanDeleteAfterAFailedRun(t *testing.T) {
	r := newPlanRig(t)
	r.apply("create", validPlan("nightly"))
	svc, tmr := serviceName("nightly"), timerName("nightly")
	r.units.failed[svc] = true
	r.units.take()
	r.apply("delete", SlugInput{Slug: "nightly"})
	if calls := r.units.take(); !slices.Equal(calls, []string{"Stop " + tmr, "Disable " + tmr, "ResetFailed " + svc, "Reload"}) || r.units.failed[svc] {
		t.Errorf("delete: calls %q, the service still failed: %t", calls, r.units.failed[svc])
	}
}

func TestPlansOfAnInstance(t *testing.T) {
	r := newPlanRig(t)
	for slug, instances := range map[string][]string{"a": {"pg1", "pg2"}, "b": {"pg2"}, "c": nil} {
		p := validPlan(slug)
		p.Sources.Instances = instances
		sources, err := json.Marshal(p.Sources)
		if err != nil {
			t.Fatal(err)
		}
		r.apply("create", validPlan(slug))
		if err := r.db.Write(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE backups_plans SET sources_json = ? WHERE slug = ?`, string(sources), slug)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string][]string{"pg1": {"a"}, "pg2": {"a", "b"}, "pg3": nil} {
		if got, err := PlansOf(t.Context(), r.db, name); err != nil || !slices.Equal(got, want) {
			t.Errorf("the plans of %s: %q, %v, want %q", name, got, err, want)
		}
	}
}
