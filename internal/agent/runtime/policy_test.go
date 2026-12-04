package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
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
)

// writePolicy writes a policy file with text and mode in dir and returns its
// path.
func writePolicy(t *testing.T, dir, text string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, "agent-policy.json")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// policyModule is a module named id with one agent read action,
// id.item.get, a hook that records each call in calls and returns fail,
// and, when gate is set, a preflight check that waits at the gate while it
// is armed. With task it has a background task, and with channel a channel
// "hold" that stays open until its context ends.
type policyModule struct {
	id      string
	calls   *[]bool
	gate    *preflightGate
	fail    error
	task    bool
	channel bool
}

// preflightGate holds a preflight check, once armed, until released.
type preflightGate struct {
	mu      sync.Mutex
	armed   bool
	entered chan struct{}
	release chan struct{}
	fail    error // what the held check returns once released
}

func (g *preflightGate) arm() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.armed, g.entered, g.release = true, make(chan struct{}), make(chan struct{})
}

func (g *preflightGate) wait() error {
	g.mu.Lock()
	armed, entered, release, fail := g.armed, g.entered, g.release, g.fail
	g.armed = false
	g.mu.Unlock()
	if armed {
		close(entered)
		<-release
		return fail
	}
	return nil
}

func (m policyModule) Manifest() core.Manifest {
	man := core.Manifest{ID: m.id, Version: 1, Actions: []core.ActionDef{
		core.DefineRead(core.ActionSpec{Name: m.id + ".item.get", Version: 1, Side: core.SideAgent}, echo{}),
	}}
	if m.gate != nil {
		man.Preflight = []core.PreflightCheck{{ID: "gate", Run: func(context.Context, core.Env) error {
			return m.gate.wait()
		}}}
	}
	return man
}

func (m policyModule) OnEnabled(_ context.Context, _ core.Env, enabled bool) error {
	*m.calls = append(*m.calls, enabled)
	return m.fail
}

func (m policyModule) BackgroundTasks() []core.BackgroundTask {
	if !m.task {
		return nil
	}
	return []core.BackgroundTask{{ID: m.id + ".sync", LockKeys: []string{m.id},
		Run: func(context.Context, core.TaskContext) error { return nil }}}
}

func (m policyModule) Channels() []core.ChannelDef {
	if !m.channel {
		return nil
	}
	return []core.ChannelDef{core.DefineChannel("hold", func(ctx context.Context, _ core.Env, _ struct{}, _ core.ChannelConn) error {
		<-ctx.Done()
		return nil
	})}
}

// policyFixture is a runtime with the modules console and jobs, opened
// with the policy file text (none when text is "").
func policyFixture(t *testing.T, text string) (f *fixture, console, jobs *[]bool) {
	t.Helper()
	return policyFixtureGated(t, text, nil)
}

// policyFixtureGated is policyFixture whose jobs module waits at gate in
// its preflight check.
func policyFixtureGated(t *testing.T, text string, gate *preflightGate) (f *fixture, console, jobs *[]bool) {
	t.Helper()
	return policyFixtureWith(t, text, policyModule{id: "console"}, policyModule{id: "jobs", gate: gate}, nil)
}

// policyFixtureWith is policyFixture with the console and jobs modules
// given, their calls set here, logging to log when it is not nil.
func policyFixtureWith(t *testing.T, text string, cm, jm policyModule, log *slog.Logger) (f *fixture, console, jobs *[]bool) {
	t.Helper()
	console, jobs = &[]bool{}, &[]bool{}
	cm.calls, jm.calls = console, jobs
	h := &fixHost{}
	reg, err := core.NewRegistry(kvModule{}, badModule{h}, flakyModule{h}, boomModule{}, cm, jm)
	if err != nil {
		t.Fatal(err)
	}
	f = &fixture{t: t, host: h, clock: coretest.NewFakeClock(t0), reg: reg, dir: t.TempDir(), log: log}
	f.policy = filepath.Join(f.dir, "agent-policy.json")
	if text != "" {
		writePolicy(t, f.dir, text, 0o644)
	}
	f.open()
	return f, console, jobs
}

// helloStatus is module's status in the runtime's Hello.
func (f *fixture) helloStatus(module string) core.ModuleStatus {
	f.t.Helper()
	h, err := f.rt.Hello(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	for _, st := range h.Modules {
		if st.ID == module {
			return st
		}
	}
	f.t.Fatalf("Hello reports no module %s", module)
	return core.ModuleStatus{}
}

// wantDenied checks module reports unavailable with the policy's reason and
// that its actions are refused.
func (f *fixture) wantDenied(module string) {
	f.t.Helper()
	if st := f.helloStatus(module); st.Available || st.Reason != PolicyReason {
		f.t.Errorf("Hello: %s available %t reason %q, want unavailable with %q", module, st.Available, st.Reason, PolicyReason)
	}
	av, err := f.rt.Availability(context.Background(), module)
	if err != nil {
		f.t.Fatal(err)
	}
	if av.Available || av.Reason != PolicyReason {
		f.t.Errorf("Availability: %s available %t reason %q, want unavailable with %q", module, av.Available, av.Reason, PolicyReason)
	}
	_, err = f.rt.Read(context.Background(), alice, core.ActionRef{Name: module + ".item.get", Version: 1}, json.RawMessage(`{"name":"a"}`))
	if e := wantCode(f.t, err, errcode.ModuleUnavailable); !strings.Contains(e.Detail, PolicyReason) {
		f.t.Errorf("Read of a denied module: %q, want the policy's reason", e.Detail)
	}
}

func (f *fixture) wantAllowed(module string) {
	f.t.Helper()
	if st := f.helloStatus(module); !st.Available {
		f.t.Errorf("Hello: %s unavailable (%q), want available", module, st.Reason)
	}
	if _, err := f.rt.Read(context.Background(), alice, core.ActionRef{Name: module + ".item.get", Version: 1}, json.RawMessage(`{"name":"a"}`)); err != nil {
		f.t.Errorf("Read of %s: %v", module, err)
	}
}

func TestDeniedModule(t *testing.T) {
	f, console, _ := policyFixture(t, `{"denyModules":["console","jobs"]}`)
	e := wantCode(t, f.rt.SetModuleEnabled(context.Background(), "console", true), errcode.ModuleUnavailable)
	if !strings.Contains(e.Detail, PolicyReason) {
		t.Errorf("SetModuleEnabled(console, true): %q, want the policy's reason", e.Detail)
	}
	f.wantDenied("console")
	f.wantDenied("jobs")
	if !f.rt.Policy().Denied("jobs") || !f.rt.Policy().Denied("console") || f.rt.Policy().Denied("kv") {
		t.Errorf("Denied: console %t jobs %t kv %t, want true true false",
			f.rt.Policy().Denied("console"), f.rt.Policy().Denied("jobs"), f.rt.Policy().Denied("kv"))
	}
	if want := []bool{false, false}; !slices.Equal(*console, want) {
		t.Errorf("console hook calls %v, want %v", *console, want)
	}
	f.wantAllowed("kv")
}

func TestPolicyValidation(t *testing.T) {
	uid := uint32(os.Getuid()) //nolint:gosec // G115: a uid fits in 32 bits
	for _, tc := range []struct {
		name  string
		text  string
		mode  os.FileMode
		owner uint32
		err   string // "" when the file is valid
		deny  []string
	}{
		{name: "both", text: `{"denyModules":["console","jobs"]}`, mode: 0o644, owner: uid, deny: []string{"console", "jobs"}},
		{name: "one", text: `{"denyModules":["jobs"]}`, mode: 0o600, owner: uid, deny: []string{"jobs"}},
		{name: "none", text: `{"denyModules":[]}`, mode: 0o644, owner: uid},
		{name: "another module", text: `{"denyModules":["console","firewall"]}`, mode: 0o644, owner: uid, err: "firewall"},
		{name: "group writable", text: `{"denyModules":["jobs"]}`, mode: 0o664, owner: uid, err: "writable"},
		{name: "others writable", text: `{"denyModules":["jobs"]}`, mode: 0o646, owner: uid, err: "writable"},
		{name: "not root's", text: `{"denyModules":["jobs"]}`, mode: 0o644, owner: uid + 1, err: "owned"},
		{name: "unknown member", text: `{"denyModules":["jobs"],"allow":["console"]}`, mode: 0o644, owner: uid, err: "allow"},
		{name: "not JSON", text: `deny console`, mode: 0o644, owner: uid, err: "invalid"},
		{name: "trailing data", text: `{"denyModules":[]} {"denyModules":["jobs"]}`, mode: 0o644, owner: uid, err: "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writePolicy(t, t.TempDir(), tc.text, tc.mode)
			p, err := ReadPolicy(path, tc.owner)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("ReadPolicy = %v, want an error naming %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range []string{"console", "jobs"} {
				if p.Denied(m) != slices.Contains(tc.deny, m) {
					t.Errorf("Denied(%s) = %t, want %t", m, p.Denied(m), slices.Contains(tc.deny, m))
				}
			}
		})
	}
	t.Run("directory", func(t *testing.T) {
		for _, mode := range []os.FileMode{0o770, 0o757} {
			dir := filepath.Join(t.TempDir(), "etc")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			path := writePolicy(t, dir, `{"denyModules":[]}`, 0o644)
			if err := os.Chmod(dir, mode); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadPolicy(path, uid); err == nil || !strings.Contains(err.Error(), "directory") {
				t.Errorf("directory mode %04o: ReadPolicy = %v, want the directory refused", mode, err)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadPolicy(path, uid); err == nil {
				t.Errorf("directory mode %04o: an absent file in it read as a policy denying nothing", mode)
			}
		}
		if _, err := ReadPolicy(filepath.Join(t.TempDir(), "agent-policy.json"), uid+1); err == nil || !strings.Contains(err.Error(), "directory") {
			t.Errorf("a directory not root's: ReadPolicy = %v, want it refused", err)
		}
		p, err := ReadPolicy(filepath.Join(t.TempDir(), "missing", "agent-policy.json"), uid)
		if err != nil || p.Denied("jobs") {
			t.Errorf("a missing directory: ReadPolicy = %v, %v; want a policy denying nothing", p, err)
		}
	})
	t.Run("absent", func(t *testing.T) {
		p, err := ReadPolicy(filepath.Join(t.TempDir(), "agent-policy.json"), uid)
		if err != nil || p.Denied("console") || p.Denied("jobs") {
			t.Errorf("ReadPolicy of an absent file = %v, %v; want a policy denying nothing", p, err)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := writePolicy(t, dir, `{"denyModules":[]}`, 0o644)
		link := filepath.Join(dir, "link.json")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadPolicy(link, uid); err == nil {
			t.Error("ReadPolicy followed a symlink")
		}
	})
	t.Run("invalid at start denies both", func(t *testing.T) {
		f, _, jobs := policyFixture(t, `{"denyModules":["firewall"]}`)
		f.wantDenied("console")
		f.wantDenied("jobs")
		if want := []bool{false}; !slices.Equal(*jobs, want) {
			t.Errorf("jobs hook calls %v, want %v", *jobs, want)
		}
	})
	t.Run("invalid at a reload keeps the previous policy", func(t *testing.T) {
		f, _, _ := policyFixture(t, `{"denyModules":["jobs"]}`)
		writePolicy(t, f.dir, `{"denyModules":["shell"]}`, 0o644)
		if err := f.rt.ReloadPolicy(context.Background()); err == nil || !strings.Contains(err.Error(), "shell") {
			t.Fatalf("ReloadPolicy of an invalid file = %v, want an error naming shell", err)
		}
		f.wantDenied("jobs")
		f.wantAllowed("console")
	})
}

func TestPolicyReloadDenies(t *testing.T) {
	ctx := context.Background()
	f, console, jobs := policyFixture(t, "")
	for _, m := range []string{"console", "jobs"} {
		if err := f.rt.SetModuleEnabled(ctx, m, true); err != nil {
			t.Fatal(err)
		}
		f.wantAllowed(m)
	}
	writePolicy(t, f.dir, `{"denyModules":["console","jobs"]}`, 0o644)
	if err := f.rt.ReloadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"console", "jobs"} {
		f.wantDenied(m)
		if v, ok := f.enMeta(m); !ok || v != "1" {
			t.Errorf("module_enabled.%s = %q (present %t) after the policy denied it, want 1", m, v, ok)
		}
	}
	// A reload that changes nothing calls no hook.
	if err := f.rt.ReloadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.policy); err != nil {
		t.Fatal(err)
	}
	if err := f.rt.ReloadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"console", "jobs"} {
		f.wantAllowed(m)
	}
	// start (DefaultEnabled false), the push of true, the deny, the allow.
	for name, calls := range map[string][]bool{"console": *console, "jobs": *jobs} {
		if want := []bool{false, true, false, true}; !slices.Equal(calls, want) {
			t.Errorf("%s hook calls %v, want %v", name, calls, want)
		}
	}
}

// TestReloadJournals checks that a reload journals the modules whose
// availability it changed, and that a reload changing nothing journals
// nothing.
func TestReloadJournals(t *testing.T) {
	ctx := context.Background()
	f, _, _ := policyFixture(t, "")
	reloads := func() []core.JournalEntry {
		t.Helper()
		es, err := f.rt.Journal(ctx, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		var out []core.JournalEntry
		for _, e := range es {
			if e.Action == "agent.policy.reload" {
				out = append(out, e)
			}
		}
		return out
	}
	writePolicy(t, f.dir, `{"denyModules":["jobs","console"]}`, 0o644)
	if err := f.rt.ReloadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	es := reloads()
	if len(es) != 1 {
		t.Fatalf("reload entries after denying console and jobs = %+v, want one", es)
	}
	e := es[0]
	if string(e.Input) != `{"modules":["console","jobs"]}` || e.Phase != "apply" || e.Result != "ok" ||
		e.Actor != "local:root@"+f.rt.cfg.HostID || e.Version != 1 || !e.At.Equal(t0) || e.ChangeID != "" {
		t.Errorf("reload entry = %+v, want input {\"modules\":[\"console\",\"jobs\"]}, phase apply, result ok, actor local:root@<host>, at the runtime's clock", e)
	}
	if err := f.rt.ReloadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	if es := reloads(); len(es) != 1 {
		t.Errorf("reload entries after a reload that changed nothing = %d, want 1", len(es))
	}
	writePolicy(t, f.dir, `{"denyModules":["console"]}`, 0o644)
	if err := f.rt.ReloadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	if es := reloads(); len(es) != 2 || string(es[1].Input) != `{"modules":["jobs"]}` {
		t.Errorf("reload entries after allowing jobs = %+v, want a second naming jobs only", es)
	}
}

// TestPolicyReloadDuringPreflight denies jobs while a preflight check of jobs
// that began under the old policy still runs: the check's result must not
// store jobs as available.
func TestPolicyReloadDuringPreflight(t *testing.T) {
	ctx := context.Background()
	gate := &preflightGate{}
	f, _, _ := policyFixtureGated(t, "", gate)
	if err := f.rt.SetModuleEnabled(ctx, "jobs", true); err != nil {
		t.Fatal(err)
	}
	gate.arm()
	done := make(chan core.ModuleStatus)
	go func() {
		st, err := f.rt.Preflight(ctx, "jobs")
		if err != nil {
			t.Error(err)
		}
		done <- st
	}()
	<-gate.entered
	writePolicy(t, f.dir, `{"denyModules":["jobs"]}`, 0o644)
	if err := f.rt.ReloadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	close(gate.release)
	if st := <-done; st.Available || st.Reason != PolicyReason {
		t.Errorf("Preflight that overlapped the reload = available %t reason %q, want the policy's reason", st.Available, st.Reason)
	}
	f.wantDenied("jobs")
	if f.rt.taskModuleAvailable("jobs") {
		t.Error("background tasks may run for jobs after the reload denied it")
	}
}

// TestPreflightAfterReload drops a module check that a policy reload
// outdated: a jobs check held across a deny and an allow returns a result
// from before them, which must not overwrite the status the reloads stored.
// A held jobs check also keeps no other module waiting.
func TestPreflightAfterReload(t *testing.T) {
	ctx := context.Background()
	gate := &preflightGate{}
	f, _, _ := policyFixtureGated(t, "", gate)
	gate.arm()
	gate.fail = errors.New("jobs: the host is not ready")
	done := make(chan core.ModuleStatus, 1)
	go func() {
		st, err := f.rt.Preflight(ctx, "jobs")
		if err != nil {
			t.Error(err)
		}
		done <- st
	}()
	<-gate.entered
	for _, text := range []string{`{"denyModules":["jobs"]}`, `{"denyModules":[]}`} {
		writePolicy(t, f.dir, text, 0o644)
		if err := f.rt.ReloadPolicy(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if st := f.helloStatus("jobs"); !st.Available {
		t.Fatalf("jobs after the reloads = %+v, want available", st)
	}
	close(gate.release)
	select {
	case st := <-done:
		if !st.Available {
			t.Errorf("Preflight held across the reloads = %+v, want available from a check made after them", st)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the held Preflight never returned")
	}
	if st := f.helloStatus("jobs"); !st.Available {
		t.Errorf("jobs after the held Preflight = %+v, want available", st)
	}

	gate.arm()
	gate.fail = nil
	held := make(chan error, 1)
	go func() {
		_, err := f.rt.Preflight(ctx, "jobs")
		held <- err
	}()
	<-gate.entered
	within := func(name string, call func() error) {
		t.Helper()
		res := make(chan error, 1)
		go func() { res <- call() }()
		select {
		case err := <-res:
			if err != nil {
				t.Errorf("%s while a jobs check is held: %v", name, err)
			}
		case <-time.After(time.Second):
			t.Errorf("%s waited for the held jobs check", name)
		}
	}
	within(`usable("console.terminal")`, func() error { return f.rt.usable("console.terminal") })
	within(`Preflight(console)`, func() error {
		st, err := f.rt.Preflight(ctx, "console")
		if err == nil && !st.Available {
			err = fmt.Errorf("console = %+v, want available", st)
		}
		return err
	})
	close(gate.release)
	if err := <-held; err != nil {
		t.Error(err)
	}
}

// lockedLog is a log writer the runtime's goroutines may share.
type lockedLog struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func (f *fixture) tasksRunning(module string) bool {
	f.rt.bg.mu.Lock()
	defer f.rt.bg.mu.Unlock()
	return f.rt.bg.running[module] != nil
}

// TestReloadPolicyHookFailure checks that a module whose hook fails keeps
// no other module from following the policy: the reload logs the failure
// and goes on.
func TestReloadPolicyHookFailure(t *testing.T) {
	ctx := context.Background()
	log := &lockedLog{}
	f, console, jobs := policyFixtureWith(t, "", policyModule{id: "console", fail: errors.New("console: the hook broke")},
		policyModule{id: "jobs", task: true}, slog.New(slog.NewTextHandler(log, nil)))
	for _, m := range []string{"console", "jobs"} {
		if err := f.rt.SetModuleEnabled(ctx, m, true); err != nil {
			t.Fatal(err)
		}
	}
	if !f.tasksRunning("jobs") {
		t.Fatal("jobs runs no task once enabled")
	}
	*console, *jobs = nil, nil
	writePolicy(t, f.dir, `{"denyModules":["console","jobs"]}`, 0o644)
	if err := f.rt.ReloadPolicy(ctx); err != nil {
		t.Fatalf("ReloadPolicy with a failing console hook: %v, want nil", err)
	}
	if text := log.String(); !strings.Contains(text, `level=WARN msg="runtime: enablement hook" module=console`) ||
		!strings.Contains(text, "console: the hook broke") {
		t.Errorf("log lacks the console hook's failure:\n%s", text)
	}
	f.wantDenied("jobs")
	if !slices.Equal(*console, []bool{false}) || !slices.Equal(*jobs, []bool{false}) {
		t.Errorf("hook calls console %v, jobs %v; want [false] each", *console, *jobs)
	}
	if f.tasksRunning("jobs") {
		t.Error("jobs's task still runs after the policy denied jobs")
	}
}

// TestReloadPolicyFlagReadFailure checks that an enabled flag that cannot
// be read keeps no module from following the policy: statuses change, a
// denied module's channels close, and the error names both modules.
func TestReloadPolicyFlagReadFailure(t *testing.T) {
	ctx := context.Background()
	f, _, _ := policyFixtureWith(t, "", policyModule{id: "console", channel: true}, policyModule{id: "jobs", task: true}, nil)
	for _, m := range []string{"console", "jobs"} {
		if err := f.rt.SetModuleEnabled(ctx, m, true); err != nil {
			t.Fatal(err)
		}
	}
	writePolicy(t, f.dir, `{"denyModules":["jobs"]}`, 0o644)
	if err := f.rt.ReloadPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	here, there := net.Pipe()
	t.Cleanup(func() { _ = there.Close() })
	ended := make(chan error, 1)
	go func() { ended <- f.rt.OpenChannel(ctx, alice, "console", "hold", url.Values{}, here) }()
	for deadline := time.Now().Add(5 * time.Second); len(f.rt.channels.snapshot("console")) != 1; {
		if time.Now().After(deadline) {
			t.Fatal("the console channel did not open")
		}
		time.Sleep(10 * time.Millisecond)
	}

	if _, err := f.db.Writer().ExecContext(ctx, "ALTER TABLE core_meta RENAME TO core_meta_gone"); err != nil {
		t.Fatal(err)
	}
	writePolicy(t, f.dir, `{"denyModules":["console"]}`, 0o644)
	err := f.rt.ReloadPolicy(ctx)
	if err == nil || !strings.HasPrefix(err.Error(), "runtime: the policy is in force, but") ||
		!strings.Contains(err.Error(), "console") || !strings.Contains(err.Error(), "jobs") {
		t.Errorf("ReloadPolicy with core_meta unreadable: %v; want the policy in force, naming console and jobs", err)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("the console channel ended with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the console channel stayed open after the policy denied console")
	}
	if _, err := io.ReadAll(there); err != nil {
		t.Errorf("the channel's peer: %v", err)
	}
	if _, err := f.db.Writer().ExecContext(ctx, "ALTER TABLE core_meta_gone RENAME TO core_meta"); err != nil {
		t.Fatal(err)
	}
	f.wantDenied("console")
	f.wantAllowed("jobs")
}

// TestReloadPolicyOverlap runs two reloads at once, each after renaming its
// own policy into place: the policy in force must be the file's last text,
// which only holds when the file is read under enableMu.
func TestReloadPolicyOverlap(t *testing.T) {
	ctx := context.Background()
	f, _, _ := policyFixture(t, "")
	texts := []string{`{"denyModules":["console"]}`, `{"denyModules":["jobs"]}`}
	for round := range 200 {
		var wg sync.WaitGroup
		for i, text := range texts {
			wg.Go(func() {
				tmp := filepath.Join(f.dir, fmt.Sprintf("policy-%d-%d.tmp", round, i))
				if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil { //nolint:gosec // G306: the policy file is world-readable
					t.Error(err)
					return
				}
				if err := os.Rename(tmp, f.policy); err != nil {
					t.Error(err)
					return
				}
				if err := f.rt.ReloadPolicy(ctx); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		onDisk, err := ReadPolicy(f.policy, f.rt.cfg.PolicyOwner)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.rt.Policy(); got.String() != onDisk.String() {
			t.Fatalf("round %d: policy in force %s, file %s", round, got, onDisk)
		}
	}
}
