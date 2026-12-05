package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
)

type arLogBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *arLogBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *arLogBuf) lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Split(strings.TrimSpace(l.buf.String()), "\n")
}

// arModule is a policy-deniable module with a hook that records its calls and
// may fail, a background task whose watch runs while the module is on, and a
// channel "hold" served by channel.
type arModule struct {
	id      string
	hookErr error
	channel func(ctx context.Context, c core.ChannelConn) error
	mu      *sync.Mutex
	hooks   *[]bool
	started *atomic.Int32
	stopped *atomic.Int32
}

func newArModule(id string) arModule {
	return arModule{id: id, mu: &sync.Mutex{}, hooks: &[]bool{}, started: &atomic.Int32{}, stopped: &atomic.Int32{}}
}

func (m arModule) Manifest() core.Manifest {
	return core.Manifest{ID: m.id, Version: 1, Actions: []core.ActionDef{
		core.DefineRead(core.ActionSpec{Name: m.id + ".item.get", Version: 1, Side: core.SideAgent}, echo{}),
	}}
}

func (m arModule) OnEnabled(_ context.Context, _ core.Env, enabled bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	*m.hooks = append(*m.hooks, enabled)
	return m.hookErr
}

func (m arModule) hookCalls() []bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(*m.hooks)
}

func (m arModule) BackgroundTasks() []core.BackgroundTask {
	return []core.BackgroundTask{{ID: m.id + ".watch", LockKeys: []string{m.id},
		Run: func(context.Context, core.TaskContext) error { return nil },
		Watch: func(ctx context.Context, _ core.Env, _ func()) error {
			m.started.Add(1)
			<-ctx.Done()
			m.stopped.Add(1)
			return nil
		}}}
}

func (m arModule) Channels() []core.ChannelDef {
	return []core.ChannelDef{core.DefineChannel("hold", func(ctx context.Context, _ core.Env, _ struct{}, c core.ChannelConn) error {
		if m.channel != nil {
			return m.channel(ctx, c)
		}
		<-ctx.Done()
		return nil
	})}
}

func arFixture(t *testing.T, console, jobs arModule) (*fixture, *arLogBuf) {
	t.Helper()
	reg, err := core.NewRegistry(console, jobs)
	if err != nil {
		t.Fatal(err)
	}
	logs := &arLogBuf{}
	f := &fixture{t: t, host: &fixHost{}, clock: coretest.NewFakeClock(t0), reg: reg, dir: t.TempDir(),
		log: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	f.policy = filepath.Join(f.dir, "agent-policy.json")
	f.open()
	return f, logs
}

func arWait(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("not within 5 s: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func arAvailable(t *testing.T, f *fixture, id string) bool {
	t.Helper()
	h, err := f.rt.Hello(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range h.Modules {
		if m.ID == id {
			return m.Available
		}
	}
	t.Fatalf("Hello lists no module %s", id)
	return false
}

func TestA9_AHookFailureIsLoggedAndTheOtherModuleStillFollowsThePolicy(t *testing.T) {
	ctx := context.Background()
	console, jobs := newArModule("console"), newArModule("jobs")
	console.hookErr = errors.New("hook broke on purpose")
	f, logs := arFixture(t, console, jobs)
	for _, id := range []string{"console", "jobs"} {
		if err := f.rt.SetModuleEnabled(ctx, id, true); err != nil && id != "console" {
			t.Fatal(err)
		}
	}
	arWait(t, "both watches started", func() bool { return console.started.Load() == 1 && jobs.started.Load() == 1 })
	before := len(jobs.hookCalls())

	writePolicy(t, f.dir, `{"denyModules":["console","jobs"]}`, 0o644)
	if err := f.rt.ReloadPolicy(ctx); err != nil {
		t.Fatalf("ReloadPolicy returned %v after a hook failure; want nil", err)
	}
	var warn string
	for _, l := range logs.lines() {
		if strings.Contains(l, "level=WARN") && strings.Contains(l, "console") && strings.Contains(l, "hook broke on purpose") {
			warn = l
		}
	}
	if warn == "" {
		t.Errorf("no Warn line names console and the hook's error:\n%s", strings.Join(logs.lines(), "\n"))
	}
	if arAvailable(t, f, "console") || arAvailable(t, f, "jobs") {
		t.Error("a denied module is still available")
	}
	if calls := jobs.hookCalls(); len(calls) != before+1 || calls[len(calls)-1] {
		t.Errorf("jobs hook calls %v; want one more call, with false", calls)
	}
	arWait(t, "jobs task stopped after the reload", func() bool { return jobs.stopped.Load() == 1 })
}

func TestA9_AFlagReadFailureStillAppliesThePolicyAndNamesEachModule(t *testing.T) {
	ctx := context.Background()
	console, jobs := newArModule("console"), newArModule("jobs")
	f, _ := arFixture(t, console, jobs)
	for _, id := range []string{"console", "jobs"} {
		if err := f.rt.SetModuleEnabled(ctx, id, true); err != nil {
			t.Fatal(err)
		}
	}
	here, there := net.Pipe()
	t.Cleanup(func() { _ = there.Close() })
	ended := make(chan error, 1)
	go func() { ended <- f.rt.OpenChannel(ctx, alice, "console", "hold", url.Values{}, here) }()
	arWait(t, "console channel open", func() bool { return len(f.rt.channels.snapshot("console")) == 1 })

	if _, err := f.db.Writer().ExecContext(ctx, "ALTER TABLE core_meta RENAME TO core_meta_unreadable"); err != nil {
		t.Fatal(err)
	}
	writePolicy(t, f.dir, `{"denyModules":["console","jobs"]}`, 0o644)
	err := f.rt.ReloadPolicy(ctx)
	if err == nil {
		t.Fatal("ReloadPolicy returned nil though the enabled flags could not be read")
	}
	if !strings.HasPrefix(err.Error(), "runtime: the policy is in force, but") {
		t.Errorf("error %q does not start with the policy-in-force text", err)
	}
	for _, id := range []string{"console", "jobs"} {
		if !strings.Contains(err.Error(), id) {
			t.Errorf("error %q does not name %s", err, id)
		}
		if arAvailable(t, f, id) {
			t.Errorf("%s is available although the policy denies it", id)
		}
	}
	select {
	case <-ended: //nolint:errcheck // only the close is under test, not the channel's own error
	case <-time.After(5 * time.Second):
		t.Error("the denied module's open channel was not closed")
	}
}

func TestA10_OverlappingReloadsLeaveThePolicyOfTheFileRead(t *testing.T) {
	ctx := context.Background()
	f, _ := arFixture(t, newArModule("console"), newArModule("jobs"))
	denies := [][]string{{"console"}, {"jobs"}}
	for round := range 200 {
		var wg sync.WaitGroup
		for i, deny := range denies {
			wg.Add(1)
			go func() {
				defer wg.Done()
				b, _ := json.Marshal(map[string][]string{"denyModules": deny})
				tmp := filepath.Join(f.dir, fmt.Sprintf("agent-policy.json.%d.%d", round, i))
				if err := os.WriteFile(tmp, b, 0o644); err != nil { //nolint:gosec // G306: the policy file is read by its owner
					t.Error(err)
					return
				}
				if err := os.Chmod(tmp, 0o644); err != nil { //nolint:gosec // G302: as written by an installer
					t.Error(err)
				}
				if err := os.Rename(tmp, f.policy); err != nil {
					t.Error(err)
					return
				}
				if err := f.rt.ReloadPolicy(ctx); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		raw, err := os.ReadFile(f.policy)
		if err != nil {
			t.Fatal(err)
		}
		var pf PolicyFile
		if err := json.Unmarshal(raw, &pf); err != nil {
			t.Fatal(err)
		}
		slices.Sort(pf.DenyModules)
		if got := f.rt.Policy().Modules(); !slices.Equal(got, pf.DenyModules) {
			t.Fatalf("round %d: the policy in force denies %v, the file holds %v", round, got, pf.DenyModules)
		}
	}
}

func TestA10_TestRaceRunsThePolicyOverlapTestInTheRuntimePackage(t *testing.T) {
	mk, err := os.ReadFile("../../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`(?m)^\s*go test -race\b.*?-run\s+(\S+)\s+\./internal/agent/runtime/\s*$`).FindStringSubmatch(string(mk))
	if line == nil {
		t.Fatal("the Makefile has no go test -race ... -run <pattern> ./internal/agent/runtime/ line")
	}
	const overlap = "TestReloadPolicyOverlap"
	pattern := regexp.MustCompile(strings.Trim(line[1], `'"`))
	if !pattern.MatchString(overlap) {
		t.Errorf("the -run pattern %q does not match %s", line[1], overlap)
	}
	files, _ := filepath.Glob("*_test.go")
	found := false
	for _, name := range files {
		src, err := os.ReadFile(name) //nolint:gosec // G304: a test file of this package, from filepath.Glob
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`(?m)^func (Test\w+)\(t \*testing\.T\)`).FindAllStringSubmatch(string(src), -1) {
			if m[1] == overlap {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("no test file of the runtime package declares %s", overlap)
	}
}

func TestA11_AHandlerErrorAfterAnOutsideCloseIsLoggedOnceAndACloseErrorNever(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		handler func(ctx context.Context, c core.ChannelConn) error
		logged  int
	}{
		{"an error of the handler's own", func(ctx context.Context, _ core.ChannelConn) error {
			<-ctx.Done()
			return errors.New("QA-HANDLER-OWN-ERROR")
		}, 1},
		{"the context's own error", func(ctx context.Context, _ core.ChannelConn) error {
			<-ctx.Done()
			return ctx.Err()
		}, 0},
		{"the read error of the closed connection", func(_ context.Context, c core.ChannelConn) error {
			_, _, err := c.ReadFrame()
			return err
		}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			console := newArModule("console")
			console.channel = tc.handler
			f, logs := arFixture(t, console, newArModule("jobs"))
			if err := f.rt.SetModuleEnabled(ctx, "console", true); err != nil {
				t.Fatal(err)
			}
			here, there := net.Pipe()
			t.Cleanup(func() { _ = there.Close() })
			ended := make(chan error, 1)
			go func() { ended <- f.rt.OpenChannel(ctx, alice, "console", "hold", url.Values{}, here) }()
			arWait(t, "channel open", func() bool { return len(f.rt.channels.snapshot("console")) == 1 })
			go func() { _, _ = bufioDiscard(there) }()
			f.rt.CloseModuleChannels("console")
			select {
			case <-ended: //nolint:errcheck // the log lines checked below are what A11 asks about
			case <-time.After(5 * time.Second):
				t.Fatal("OpenChannel did not return after the close")
			}
			n := 0
			for _, l := range logs.lines() {
				if strings.Contains(l, "level=WARN") || strings.Contains(l, "level=ERROR") {
					n++
					if tc.logged == 1 && !strings.Contains(l, "QA-HANDLER-OWN-ERROR") {
						t.Errorf("the line %q does not carry the handler's error", l)
					}
				}
			}
			if n != tc.logged {
				t.Errorf("%d Warn or Error lines, want %d:\n%s", n, tc.logged, strings.Join(logs.lines(), "\n"))
			}
		})
	}
}

func bufioDiscard(c net.Conn) (int64, error) {
	var n int64
	buf := make([]byte, 4096)
	for {
		k, err := c.Read(buf)
		n += int64(k)
		if err != nil {
			return n, err
		}
	}
}

// arUnits records the calls of the module's unit client.
type arUnits struct {
	core.Units
	mu    sync.Mutex
	calls []string
}

func (u *arUnits) Start(_ context.Context, unit string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, "Start "+unit)
	return nil
}

func (u *arUnits) Timers(context.Context) ([]core.TimerInfo, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, "Timers")
	return nil, nil
}

func (u *arUnits) LastRun(context.Context, string) (core.ServiceRun, error) {
	return core.ServiceRun{}, nil
}

func (u *arUnits) seen() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.calls)
}

// arJobsModule is a jobs module whose list reads the timers and tries to start
// a job unit, through the client its env carries.
type arJobsModule struct{ got chan core.Units }

type arListOut struct {
	StartErr string `json:"startErr"`
}

type arLister struct{ m arJobsModule }

func (l arLister) Read(ctx context.Context, env core.Env, _ itemIn) (arListOut, error) {
	l.m.got <- env.Units
	if tr, ok := env.Units.(core.TimerReader); ok {
		if _, err := tr.Timers(ctx); err != nil {
			return arListOut{}, err
		}
	}
	var out arListOut
	if err := env.Units.Start(ctx, "darkpanel-job-qa.timer"); err != nil {
		out.StartErr = err.Error()
	}
	return out, nil
}

func (m arJobsModule) Manifest() core.Manifest {
	return core.Manifest{ID: "jobs", Version: 1, Actions: []core.ActionDef{
		core.DefineRead(core.ActionSpec{Name: "jobs.job.list", Version: 1, Side: core.SideAgent}, arLister{m}),
	}, OwnedPaths: []core.OwnedPath{{Path: "/etc/systemd/system", Kind: core.OwnedUnitSet, Pattern: `^darkpanel-job-[a-z0-9][a-z0-9-]{0,39}\.(service|timer)$`}}}
}

func (m arJobsModule) OnEnabled(context.Context, core.Env, bool) error { return nil }

func TestA14_AJobsListRunsThroughTheRuntimesGuardedEnv(t *testing.T) {
	ctx := context.Background()
	units := &arUnits{}
	got := make(chan core.Units, 4)
	reg, err := core.NewRegistry(arJobsModule{got: got})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, host: &fixHost{}, clock: coretest.NewFakeClock(t0), reg: reg, dir: t.TempDir(), units: units}
	f.policy = filepath.Join(f.dir, "agent-policy.json")
	f.open()
	list := func() arListOut {
		t.Helper()
		raw, err := f.rt.Read(ctx, alice, core.ActionRef{Name: "jobs.job.list", Version: 1}, json.RawMessage(`{"name":"a"}`))
		if err != nil {
			t.Fatalf("jobs list: %v", err)
		}
		var out arListOut
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if err := f.rt.SetModuleEnabled(ctx, "jobs", true); err != nil {
		t.Fatal(err)
	}
	if out := list(); out.StartErr != "" {
		t.Errorf("with jobs on, a job unit's Start through the list's env failed: %s", out.StartErr)
	}
	if err := f.rt.SetModuleEnabled(ctx, "jobs", false); err != nil {
		t.Fatal(err)
	}
	before := len(units.seen())
	out := list()
	if !strings.Contains(out.StartErr, "jobs is off on this host") {
		t.Errorf("with jobs off, a Start through the list's env: %q; want the refusal \"jobs is off on this host\"", out.StartErr)
	}
	for _, c := range units.seen()[before:] {
		if strings.HasPrefix(c, "Start ") {
			t.Errorf("the module's unit client got %q while jobs was off", c)
		}
	}
}
