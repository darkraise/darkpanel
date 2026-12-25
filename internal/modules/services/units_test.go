package services

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// fakeUnits is a core.UnitAdmin over a fixed set of units. Methods the
// module must not call are left to the nil embedded core.Units.
type fakeUnits struct {
	core.Units
	units map[string]*core.UnitInfo
	calls []string
	// states are what State answers before it reads the unit itself, one a call.
	states []core.UnitState
	err    error // what Start and ReloadUnit answer
	held   map[string]int
	// forgets is systemd with a unit that nothing needs once it has ended.
	forgets bool
}

func newFakeUnits(units ...core.UnitInfo) *fakeUnits {
	f := &fakeUnits{units: map[string]*core.UnitInfo{}}
	for _, u := range units {
		f.units[u.ID] = &u
	}
	return f
}

// find looks a unit up by its ID or any of its names, as LoadUnit does.
func (f *fakeUnits) find(name string) *core.UnitInfo {
	for _, u := range f.units {
		if u.ID == name || slices.Contains(u.Names, name) {
			return u
		}
	}
	return nil
}

func (f *fakeUnits) Inspect(_ context.Context, name string) (core.UnitInfo, error) {
	if u := f.find(name); u != nil {
		info := *u
		if f.forgets && u.ActiveState == "inactive" && f.held[u.ID] == 0 {
			info.LeftInactive = 0
		}
		return info, nil
	}
	return core.UnitInfo{ID: name, LoadState: "not-found", ActiveState: "inactive"}, nil
}

func (f *fakeUnits) ListAll(context.Context) ([]core.UnitInfo, error) {
	out := []core.UnitInfo{}
	for _, u := range f.units {
		out = append(out, *u)
	}
	slices.SortFunc(out, func(a, b core.UnitInfo) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (f *fakeUnits) State(_ context.Context, name string) (core.UnitState, error) {
	if len(f.states) > 0 {
		st := f.states[0]
		f.states = f.states[1:]
		return st, nil
	}
	u := f.find(name)
	if u == nil {
		return core.UnitState{LoadState: "not-found", ActiveState: "inactive"}, nil
	}
	return core.UnitState{LoadState: u.LoadState, ActiveState: u.ActiveState, SubState: u.SubState}, nil
}

func (f *fakeUnits) set(call, name, active, file string) error {
	f.calls = append(f.calls, call+" "+name)
	if u := f.find(name); u != nil {
		if active != "" {
			u.ActiveState = active
		}
		if file != "" {
			u.UnitFileState = file
		}
	}
	return nil
}

func (f *fakeUnits) Start(_ context.Context, u string) error {
	if f.err != nil {
		return f.err
	}
	return f.set("start", u, "active", "")
}
func (f *fakeUnits) Stop(_ context.Context, u string) error { return f.set("stop", u, "inactive", "") }
func (f *fakeUnits) Restart(_ context.Context, u string) error {
	return f.set("restart", u, "active", "")
}
func (f *fakeUnits) Hold(_ context.Context, u string) error {
	if f.held == nil {
		f.held = map[string]int{}
	}
	f.held[u]++
	return nil
}
func (f *fakeUnits) Release(_ context.Context, u string) error {
	if f.held[u] > 0 {
		f.held[u]--
	}
	return nil
}
func (f *fakeUnits) ReloadUnit(_ context.Context, u string) error {
	if f.err != nil {
		return f.err
	}
	return f.set("reload", u, "", "")
}

func (f *fakeUnits) Enable(_ context.Context, files ...string) error {
	return f.set("enable", strings.Join(files, " "), "", "enabled")
}

func (f *fakeUnits) Disable(_ context.Context, files ...string) error {
	return f.set("disable", strings.Join(files, " "), "", "disabled")
}

func (f *fakeUnits) Reload(context.Context) error {
	f.calls = append(f.calls, "daemon-reload")
	return nil
}

// unit is a loaded, active, enabled unit with no action properties; edit
// changes it.
func unit(name string, edit ...func(*core.UnitInfo)) core.UnitInfo {
	u := core.UnitInfo{ID: name, Names: []string{name}, Description: "test unit " + name, LoadState: "loaded",
		ActiveState: "active", SubState: "running", UnitFileState: "enabled", SuccessAction: "none",
		FailureAction: "none", JobTimeoutAction: "none", StartLimitAction: "none"}
	for _, e := range edit {
		e(&u)
	}
	return u
}

const testHost = "h1"

var (
	adminP    = core.Principal{Actor: "user:admin", UserID: "admin", Scope: core.ScopeAdmin, Source: "192.0.2.1"}
	operatorP = core.Principal{Actor: "user:op", UserID: "op", Source: "192.0.2.2", Access: core.Access{All: core.ScopeOperate}}
)

// rig runs the module's handlers against fake units and a migrated agent
// database.
type rig struct {
	t         *testing.T
	units     *fakeUnits
	db        *store.DB
	onTailnet bool
}

func newRig(t *testing.T, units ...core.UnitInfo) *rig {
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
	if _, err := store.Migrate(ctx, db, store.MigrateOptions{Side: store.SideAgent, BinaryVersion: "test",
		BackupRoot: filepath.Join(t.TempDir(), "backups"), Keep: 5, Now: time.Now()}, set, nil); err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, units: newFakeUnits(units...), db: db}
}

func (r *rig) module() module {
	return module{agentOnTailnet: func(context.Context) (bool, error) { return r.onTailnet, nil }}
}

func (r *rig) env(p core.Principal) core.Env {
	return core.Env{HostID: testHost, Principal: p, DB: r.db, Units: r.units}
}

// plan plans o on name after putting the unit in a state o changes, so a
// rule, not a no-op, decides the answer.
func (r *rig) plan(o op, p core.Principal, name string) (core.PlanOutcome, error) {
	if u := r.units.find(name); u != nil {
		switch o {
		case opStart:
			u.ActiveState = "inactive"
		case opStop, opReload:
			u.ActiveState = "active"
		case opEnable:
			u.UnitFileState = "disabled"
		case opDisable:
			u.UnitFileState = "enabled"
		}
	}
	return unitHandler{m: r.module(), op: o}.Plan(context.Background(), r.env(p), UnitInput{Unit: name})
}

// pending records a change of action in state, as the lifecycle would.
func (r *rig) pending(action, state string) {
	r.t.Helper()
	RecordChange(r.t, r.db, testHost, action, state)
}

// lock has owner hold the lock key.
func (r *rig) lock(key, owner string) {
	r.t.Helper()
	if _, err := r.db.Writer().Exec("INSERT INTO core_locks (key, owner) VALUES (?, ?)", key, owner); err != nil {
		r.t.Fatal(err)
	}
}

// RecordChange records a change of action in state on hostID, as the
// lifecycle would. It is exported for the services_test acceptance tests.
func RecordChange(t testing.TB, db *store.DB, hostID, action, state string) {
	t.Helper()
	at := time.Now().UTC().Format(time.RFC3339Nano)
	id := "c-" + action + "-" + state
	if _, err := db.Writer().Exec(`INSERT INTO core_plans (id, host_id, action, version, actor, input_hash, state_hash,
		diff_json, guards_json, confirmation, created_at, expires_at) VALUES (?, ?, ?, 1, 'user:admin', '', '', '[]', '[]', '', ?, ?)`,
		"p-"+id, hostID, action, at, at); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Writer().Exec(`INSERT INTO core_changes (id, plan_id, host_id, action, version, class, compensated_by,
		actor, state, input_json, created_at, updated_at) VALUES (?, ?, ?, ?, 1, 'compensable', '', 'user:admin', ?, '{}', ?, ?)`,
		id, "p-"+id, hostID, action, state, at, at); err != nil {
		t.Fatal(err)
	}
}

func wantCode(t *testing.T, what string, err error, code errcode.Code) {
	t.Helper()
	if got := errcode.From(err).Code; err == nil || got != code {
		t.Errorf("%s: err = %v (%s), want %s", what, err, got, code)
	}
}

func TestUnitList(t *testing.T) {
	r := newRig(t,
		unit("nginx.service", func(u *core.UnitInfo) { u.MainPID = 42 }),
		unit("ssh.socket", func(u *core.UnitInfo) { u.SubState = "listening" }),
		unit("apt-daily.timer", func(u *core.UnitInfo) { u.ActiveState, u.SubState = "failed", "failed" }),
		unit("home.mount", func(u *core.UnitInfo) { u.SubState, u.UnitFileState = "mounted", "generated" }),
		unit("cups.path", func(u *core.UnitInfo) { u.SubState = "waiting" }),
		unit("multi-user.target", func(u *core.UnitInfo) { u.SubState, u.UnitFileState = "active", "static" }),
		unit("swapfile.swap"),
	)
	list := func(in ListInput) []Unit {
		t.Helper()
		out, err := listHandler{}.Read(context.Background(), r.env(operatorP), in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Units
	}
	all := list(ListInput{})
	var types []string
	for _, u := range all {
		types = append(types, u.Type)
	}
	slices.Sort(types)
	if want := []string{"mount", "path", "service", "socket", "target", "timer"}; !slices.Equal(types, want) {
		t.Errorf("types = %v, want %v", types, want)
	}
	nginx := Unit{Name: "nginx.service", Type: "service", Description: "test unit nginx.service", Load: "loaded",
		Active: "active", Sub: "running", Enabled: "enabled", MainPID: 42}
	if i := slices.IndexFunc(all, func(u Unit) bool { return u.Name == "nginx.service" }); i < 0 || all[i] != nginx {
		t.Errorf("nginx.service listed as %+v, want %+v", all, nginx)
	}
	if got := list(ListInput{Type: "service"}); len(got) != 1 || got[0].Name != "nginx.service" {
		t.Errorf("type=service lists %+v", got)
	}
	if got := list(ListInput{State: "failed"}); len(got) != 1 || got[0].Name != "apt-daily.timer" || got[0].Sub != "failed" {
		t.Errorf("state=failed lists %+v", got)
	}
	for _, in := range []ListInput{{Type: "swap"}, {State: "broken"}} {
		_, err := listHandler{}.Read(context.Background(), r.env(operatorP), in)
		wantCode(t, "list "+in.Type+in.State, err, errcode.InvalidInput)
	}
}

func TestUnitGet(t *testing.T) {
	mem, tasks := uint64(12<<20), uint64(3)
	started := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
	text := strings.Repeat("x", 64<<10)
	r := newRig(t, unit("nginx.service", func(u *core.UnitInfo) {
		u.MainPID, u.MemoryCurrent, u.TasksCurrent, u.Restarts, u.StartedAt = 42, &mem, &tasks, 2, started
		u.FragmentPath, u.FileText, u.FileTruncated = "/lib/systemd/system/nginx.service", text, true
		u.DropInPaths = []string{"/etc/systemd/system/nginx.service.d/override.conf"}
	}))
	got, err := getHandler{}.Read(context.Background(), r.env(adminP), GetInput{Unit: "nginx.service"})
	if err != nil {
		t.Fatal(err)
	}
	if got.MemoryCurrent == nil || *got.MemoryCurrent != mem || got.Tasks == nil || *got.Tasks != tasks || got.Restarts != 2 ||
		got.StartedAt == nil || !got.StartedAt.Equal(started) || got.UnitFile != "/lib/systemd/system/nginx.service" ||
		got.UnitFileText != text || !got.Truncated || !slices.Equal(got.DropIns, []string{"/etc/systemd/system/nginx.service.d/override.conf"}) ||
		got.Active != "active" || got.MainPID != 42 {
		t.Errorf("get = %+v", got)
	}
	for name, code := range map[string]errcode.Code{"nginx": errcode.InvalidInput, "missing.service": errcode.NotFound, "a b.service": errcode.InvalidInput} {
		_, err := getHandler{}.Read(context.Background(), r.env(operatorP), GetInput{Unit: name})
		wantCode(t, "get "+name, err, code)
	}
}

func TestUnitTextNeedsAdmin(t *testing.T) {
	const text = "[Service]\nEnvironment=DB_PASSWORD=x\nExecStart=/usr/bin/app\n"
	r := newRig(t, unit("app.service", func(u *core.UnitInfo) {
		u.FragmentPath, u.FileText = "/etc/systemd/system/app.service", text
	}))
	readP := core.Principal{Actor: "user:ro", UserID: "ro", Source: "192.0.2.3", Access: core.Access{All: core.ScopeRead}}
	for _, p := range []core.Principal{readP, operatorP} {
		got, err := getHandler{}.Read(context.Background(), r.env(p), GetInput{Unit: "app.service"})
		if err != nil {
			t.Fatal(err)
		}
		if got.UnitFileText != "" || got.UnitFile != "/etc/systemd/system/app.service" {
			t.Errorf("get as %s: unitFile %q, unitFileText %q, want the path and no text", p.Actor, got.UnitFile, got.UnitFileText)
		}
	}
	got, err := getHandler{}.Read(context.Background(), r.env(adminP), GetInput{Unit: "app.service"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.UnitFileText, "DB_PASSWORD=x") {
		t.Errorf("get as admin: unitFileText %q, want the unit text", got.UnitFileText)
	}
}

func TestUnitApplyAndVerify(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, unit("nginx.service", func(u *core.UnitInfo) {
		u.Names, u.ActiveState, u.UnitFileState = []string{"nginx.service", "web.service"}, "inactive", "disabled"
	}))
	env := r.env(adminP)
	for _, o := range []op{opStart, opEnable, opDisable, opStop} {
		h := unitHandler{m: r.module(), op: o}
		in := UnitInput{Unit: "web.service"}
		out, err := h.Apply(ctx, env, in)
		if err != nil || out.Unit != "nginx.service" {
			t.Fatalf("%s web.service: %+v, %v", o, out, err)
		}
		if err := h.Verify(ctx, env, in, out); err != nil {
			t.Errorf("verify %s: %v", o, err)
		}
	}
	want := []string{"start nginx.service", "enable nginx.service", "daemon-reload", "disable nginx.service", "daemon-reload", "stop nginx.service"}
	if !slices.Equal(r.units.calls, want) {
		t.Errorf("calls %v, want %v", r.units.calls, want)
	}
	nginx := r.units.units["nginx.service"]
	nginx.ActiveState = "failed"
	err := unitHandler{m: r.module(), op: opRestart}.Verify(ctx, env, UnitInput{Unit: "nginx.service"}, UnitChanged{})
	wantCode(t, "verify of a failed restart", err, errcode.ServicesUnitFailed)
	if err == nil || !strings.Contains(err.Error(), "failed after the restart") {
		t.Errorf("verify of a failed restart: %v", err)
	}
	// A start that leaves the unit inactive verifies only when the unit left
	// inactive after the apply, as a oneshot does.
	nginx.ActiveState, nginx.LeftInactive = "inactive", 100
	start := unitHandler{m: r.module(), op: opStart}
	if err := start.Verify(ctx, env, UnitInput{Unit: "nginx.service"}, UnitChanged{LeftInactive: 100}); err == nil ||
		!strings.Contains(err.Error(), "ended without starting") {
		t.Errorf("verify of a start that never ran: %v", err)
	}
	nginx.LeftInactive = 200
	if err := start.Verify(ctx, env, UnitInput{Unit: "nginx.service"}, UnitChanged{LeftInactive: 100}); err != nil {
		t.Errorf("verify of a oneshot that ran: %v", err)
	}

	// A change that changes nothing is refused, so its compensation cannot
	// change the unit.
	nginx.ActiveState, nginx.UnitFileState = "active", "enabled"
	for _, o := range []op{opStart, opEnable} {
		_, err := unitHandler{m: r.module(), op: o}.Plan(ctx, env, UnitInput{Unit: "nginx.service"})
		wantCode(t, string(o)+" of a unit already so", err, errcode.InvalidInput)
	}
	nginx.ActiveState, nginx.UnitFileState = "failed", "disabled"
	for _, o := range []op{opStop, opDisable} {
		_, err := unitHandler{m: r.module(), op: o}.Plan(ctx, env, UnitInput{Unit: "nginx.service"})
		wantCode(t, string(o)+" of a unit already so", err, errcode.InvalidInput)
	}
}

func TestStartOfAOneshotThatNothingNeeds(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, unit("once.service", func(u *core.UnitInfo) { u.ActiveState, u.UnitFileState = "inactive", "static" }))
	r.units.forgets = true
	env, h, in := r.env(adminP), unitHandler{m: r.module(), op: opStart}, UnitInput{Unit: "once.service"}
	out, err := h.Apply(ctx, env, in)
	if err != nil {
		t.Fatal(err)
	}
	once := r.units.units["once.service"]
	once.ActiveState, once.LeftInactive = "inactive", 200
	if err := h.Verify(ctx, env, in, out); err != nil {
		t.Errorf("verify of a oneshot that ran: %v", err)
	}
	if n := r.units.held["once.service"]; n != 0 {
		t.Errorf("the unit is held %d times after the change", n)
	}
	r.units.err = errors.New("no")
	if _, err := h.Apply(ctx, env, in); err == nil || r.units.held["once.service"] != 0 {
		t.Errorf("a refused start: %v, held %d times", err, r.units.held["once.service"])
	}
}

func TestReloadThatFails(t *testing.T) {
	for result, code := range map[string]errcode.Code{"": "", "success": "", "exit-code": errcode.ServicesUnitFailed} {
		r := newRig(t, unit("ssh.service", func(u *core.UnitInfo) { u.ReloadResult = result }))
		err := unitHandler{m: r.module(), op: opReload}.Verify(context.Background(), r.env(adminP), UnitInput{Unit: "ssh.service"}, UnitChanged{})
		if code == "" && err != nil || code != "" && errcode.From(err).Code != code {
			t.Errorf("a reload with the result %q: %v, want the code %q", result, err, code)
		}
	}
}

func TestReloadOfAUnitThatDoesNotRun(t *testing.T) {
	for _, state := range []string{"inactive", "failed"} {
		r := newRig(t, unit("nginx.service", func(u *core.UnitInfo) { u.ActiveState, u.ReloadResult = state, "success" }))
		_, err := unitHandler{m: r.module(), op: opReload}.Plan(context.Background(), r.env(adminP), UnitInput{Unit: "nginx.service"})
		wantCode(t, "a reload of a unit that is "+state, err, errcode.InvalidInput)
		if d := errcode.From(err).Detail; d != "nginx.service is not running, so there is nothing to reload; start it instead" {
			t.Errorf("detail %q", d)
		}
		err = unitHandler{m: r.module(), op: opReload}.Verify(context.Background(), r.env(adminP), UnitInput{Unit: "nginx.service"}, UnitChanged{})
		wantCode(t, "a reload during which the unit became "+state, err, errcode.ServicesUnitFailed)
	}
}

// TestStopNamesWhatStartsTheUnitAgain: the running triggers of a unit are in
// the plan of its stop and in the failure of one that did not last.
func TestStopNamesWhatStartsTheUnitAgain(t *testing.T) {
	r := newRig(t,
		unit("app.service", func(u *core.UnitInfo) { u.TriggeredBy = []string{"app.socket", "app.timer", "off.path"} }),
		unit("app.socket"), unit("app.timer"), unit("off.path", func(u *core.UnitInfo) { u.ActiveState = "inactive" }))
	out, err := r.plan(opStop, adminP, "app.service")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"stop app.service (now active)",
		"app.socket starts app.service again at the next connection; stop that too to keep it stopped",
		"app.timer starts app.service again at its next time; stop that too to keep it stopped"}
	var got []string
	for _, l := range out.Diff {
		got = append(got, l.Text)
	}
	if !slices.Equal(got, want) {
		t.Errorf("plan %q, want %q", got, want)
	}
	err = unitHandler{m: r.module(), op: opStop}.Verify(context.Background(), r.env(adminP), UnitInput{Unit: "app.service"}, UnitChanged{})
	if d := errcode.From(err).Detail; d != strings.Join(append([]string{"app.service is active after the stop"}, want[1:]...), "; ") {
		t.Errorf("failure %q", d)
	}
}

func TestEnableOfAUnitWithoutABootState(t *testing.T) {
	for state, want := range map[string]string{
		"masked":    "x.service is masked; run systemctl unmask x.service on the host first",
		"static":    "x.service is static: its unit file has no [Install] section, so it cannot be enabled",
		"generated": "x.service is generated; only an enabled or disabled unit can be enabled",
		"":          "x.service is without a unit file; only an enabled or disabled unit can be enabled",
	} {
		r := newRig(t, unit("x.service", func(u *core.UnitInfo) { u.UnitFileState = state }))
		_, err := unitHandler{m: r.module(), op: opEnable}.Plan(context.Background(), r.env(adminP), UnitInput{Unit: "x.service"})
		wantCode(t, "enable of a unit that is "+state, err, errcode.InvalidInput)
		if d := errcode.From(err).Detail; d != want {
			t.Errorf("detail %q, want %q", d, want)
		}
	}
}

// TestOnlyAStopWorksOnAMaskedUnit: the plan refuses the rest, also when only the
// unit file says that the unit is masked.
func TestOnlyAStopWorksOnAMaskedUnit(t *testing.T) {
	for _, state := range []core.UnitInfo{{LoadState: "masked"}, {LoadState: "loaded", UnitFileState: "masked"}, {LoadState: "loaded", UnitFileState: "masked-runtime"}} {
		r := newRig(t, unit("x.service", func(u *core.UnitInfo) { u.LoadState, u.UnitFileState = state.LoadState, state.UnitFileState }))
		for _, o := range []op{opStart, opRestart, opReload} {
			_, err := r.plan(o, adminP, "x.service")
			wantCode(t, fmt.Sprintf("%s of a unit that is %s, %s", o, state.LoadState, state.UnitFileState), err, errcode.InvalidInput)
			if d := errcode.From(err).Detail; d != "x.service is masked; run systemctl unmask x.service on the host first" {
				t.Errorf("detail %q", d)
			}
		}
		if _, err := r.plan(opStop, adminP, "x.service"); err != nil {
			t.Errorf("stop of a running unit that is masked: %v", err)
		}
	}
}

func TestStopWaitsForAUnitThatIsDeactivating(t *testing.T) {
	r := newRig(t, unit("nginx.service", func(u *core.UnitInfo) { u.ActiveState = "inactive" }))
	r.units.states = []core.UnitState{{LoadState: "loaded", ActiveState: "deactivating"}}
	stop := unitHandler{m: r.module(), op: opStop}
	if err := stop.Verify(context.Background(), r.env(adminP), UnitInput{Unit: "nginx.service"}, UnitChanged{}); err != nil {
		t.Errorf("verify of a stop still ending: %v", err)
	}
}

// TestVerifyOfAUnitThatRestarts: with Restart= systemd never calls a service
// failed that ends right after its start.
func TestVerifyOfAUnitThatRestarts(t *testing.T) {
	for _, sub := range []string{"auto-restart", "auto-restart-queued"} {
		r := newRig(t, unit("nginx.service"))
		r.units.states = []core.UnitState{
			{LoadState: "loaded", ActiveState: "activating", SubState: "auto-restart", PendingJob: "restart"},
			{LoadState: "loaded", ActiveState: "activating", SubState: sub},
		}
		err := unitHandler{m: r.module(), op: opRestart}.Verify(context.Background(), r.env(adminP), UnitInput{Unit: "nginx.service"}, UnitChanged{})
		wantCode(t, "verify of a restart that systemd repeats", err, errcode.ServicesUnitFailed)
		if d := errcode.From(err).Detail; d != "nginx.service ended right after the restart and systemd starts it again; its logs say why" {
			t.Errorf("detail %q", d)
		}
	}
	r := newRig(t, unit("nginx.service"))
	r.units.states = []core.UnitState{{LoadState: "loaded", ActiveState: "activating", SubState: "start-pre"}}
	if err := (unitHandler{m: r.module(), op: opStart}).Verify(context.Background(), r.env(adminP), UnitInput{Unit: "nginx.service"}, UnitChanged{}); err != nil {
		t.Errorf("verify of a start under way: %v", err)
	}
}

// TestVerifyLooksAgain: systemd ends the start job when it has started the
// program, so the first look finds one running that fails a moment later.
func TestVerifyLooksAgain(t *testing.T) {
	running := core.UnitState{LoadState: "loaded", ActiveState: "active", SubState: "running"}
	again := core.UnitState{LoadState: "loaded", ActiveState: "activating", SubState: "auto-restart"}
	failed := core.UnitState{LoadState: "loaded", ActiveState: "failed", SubState: "failed"}
	for name, tt := range map[string]struct {
		unit, result string
		states       []core.UnitState
		problem      string // "" when the start completes
	}{
		"a crash":                           {"app.service", "exit-code", []core.UnitState{running, failed}, "app.service failed after the start; its logs say why"},
		"a crash with Restart=":             {"app.service", "exit-code", []core.UnitState{running, again}, "app.service ended right after the start and systemd starts it again; its logs say why"},
		"a crash with a program at the end": {"app.service", "exit-code", []core.UnitState{{ActiveState: "deactivating"}, failed}, "app.service failed after the start; its logs say why"},
		"a program that works by rounds":    {"app.service", "success", []core.UnitState{running, again, again, again, again, again}, ""},
		"a crash that is seen for a moment": {"app.service", "exit-code", append(slices.Repeat([]core.UnitState{running}, 8), again), "app.service ended right after the start and systemd starts it again; its logs say why"},
		"a program that has done its work":  {"app.service", "success", []core.UnitState{running, {LoadState: "loaded", ActiveState: "inactive", SubState: "dead"}}, ""},
		"a timer, judged at once":           {"app.timer", "success", []core.UnitState{{ActiveState: "active", SubState: "waiting"}, failed}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, unit(tt.unit, func(u *core.UnitInfo) { u.Result = tt.result }))
			r.units.states = tt.states
			err := unitHandler{m: r.module(), op: opStart}.Verify(context.Background(), r.env(adminP), UnitInput{Unit: tt.unit}, UnitChanged{})
			switch {
			case tt.problem == "" && err != nil:
				t.Errorf("verify: %v", err)
			case tt.problem != "":
				wantCode(t, "verify", err, errcode.ServicesUnitFailed)
				if d := errcode.From(err).Detail; d != tt.problem {
					t.Errorf("detail %q, want %q", d, tt.problem)
				}
			}
		})
	}
}

// TestVerifyKeepsAGoodLook: a service that took nearly all of the change's time
// to start is not called one that systemd still has to start.
func TestVerifyKeepsAGoodLook(t *testing.T) {
	r := newRig(t, unit("nginx.service"))
	ctx, cancel := context.WithTimeout(context.Background(), verifyMargin)
	defer cancel()
	if err := (unitHandler{m: r.module(), op: opStart}).Verify(ctx, r.env(adminP), UnitInput{Unit: "nginx.service"}, UnitChanged{}); err != nil {
		t.Errorf("verify of a slow start: %v", err)
	}
}

func TestVerifySaysThatSystemdGoesOn(t *testing.T) {
	r := newRig(t, unit("nginx.service"))
	r.units.states = []core.UnitState{{LoadState: "loaded", ActiveState: "deactivating", PendingJob: "stop"}}
	ctx, cancel := context.WithTimeout(context.Background(), verifyMargin)
	defer cancel()
	err := unitHandler{m: r.module(), op: opStop}.Verify(ctx, r.env(adminP), UnitInput{Unit: "nginx.service"}, UnitChanged{})
	wantCode(t, "verify of a stop that takes too long", err, errcode.ServicesStillRunning)
	if ctx.Err() != nil {
		t.Error("the verify ended after its time, so its answer would be lost")
	}
}

// TestSystemdRefusalIsShown: a refusal whose reason is known is told to
// everybody, and any other in systemd's words, under a code for admins alone.
func TestSystemdRefusalIsShown(t *testing.T) {
	for _, tt := range []struct {
		name, says string
		code       errcode.Code
		want       string
	}{
		{"JobTypeNotApplicable", "Job type reload is not applicable for unit nginx.service.", errcode.ServicesNotPossible, "unit nginx.service does not support it"},
		{"UnitMasked", "Unit dep.socket is masked.", errcode.ServicesNotPossible, "unit dep.socket is masked; run systemctl unmask dep.socket on the host first"},
		{"OnlyByDependency", "Operation refused, unit nginx.service may be requested by dependency only (it is configured to refuse manual start/stop).",
			errcode.ServicesNotPossible, "only other units start or stop unit nginx.service, by its own settings"},
		{"Strange", "something with token=x", errcode.ServicesRefused, "something with token=x"},
	} {
		r := newRig(t, unit("nginx.service"))
		r.units.err = fmt.Errorf("platform: reload nginx.service: %w", dbus.Error{Name: "org.freedesktop.systemd1." + tt.name, Body: []any{tt.says}})
		_, err := unitHandler{m: r.module(), op: opReload}.Apply(context.Background(), r.env(adminP), UnitInput{Unit: "nginx.service"})
		wantCode(t, tt.name, err, tt.code)
		if got, want := errcode.From(err).Detail, "systemd refused to reload nginx.service: "+tt.want; got != want {
			t.Errorf("%s: detail %q, want %q", tt.name, got, want)
		}
	}
}

func TestTemplateIsNoUnit(t *testing.T) {
	r := newRig(t, unit("app@one.service"))
	_, err := r.plan(opStop, adminP, "app@.service")
	wantCode(t, "a stop of a template", err, errcode.InvalidInput)
	if err == nil || !strings.Contains(err.Error(), "such as app@name.service") {
		t.Errorf("the refusal names no instance: %v", err)
	}
	if _, err := r.plan(opStop, adminP, "app@one.service"); err != nil {
		t.Errorf("a stop of an instance: %v", err)
	}
}
