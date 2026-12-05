package events

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/store"
)

var pubStart = time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)

// pubEnv is a migrated controller database, a fake clock and a bus with
// one subscriber.
type pubEnv struct {
	t     *testing.T
	db    *store.DB
	clock *coretest.FakeClock
	bus   *Bus
	ch    <-chan Event
}

func newPubEnv(t *testing.T) *pubEnv {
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
	opts := store.MigrateOptions{Side: store.SideController, BinaryVersion: "test",
		BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: pubStart}
	if _, err := store.Migrate(ctx, db, opts, set, nil); err != nil {
		t.Fatal(err)
	}
	e := &pubEnv{t: t, db: db, clock: coretest.NewFakeClock(pubStart), bus: NewBus(nil)}
	e.ch, _ = e.bus.Subscribe(t.Context())
	return e
}

// start starts the watchers and stops them when the test ends.
func (e *pubEnv) start() {
	stop := StartWatchers(e.db, e.clock, e.bus, hideSecret, nil)
	e.t.Cleanup(stop)
}

// hideSecret hides the changes of demo.secret.reset version 1.
func hideSecret(v core.ChangeView) bool {
	return v.Action != "demo.secret.reset" || v.Version != 1
}

func (e *pubEnv) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Writer().ExecContext(context.Background(), query, args...); err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
}

// pubAt formats t as the lifecycle engine stores times.
func pubAt(t time.Time) string { return t.UTC().Format(timeFormat) }

// insertChange inserts change id of host in state, updated at.
func (e *pubEnv) insertChange(id, host, state string, at time.Time) {
	e.t.Helper()
	e.exec(`INSERT INTO core_plans (id, host_id, action, version, actor, input_hash, state_hash, diff_json, guards_json,
		confirmation, created_at, expires_at) VALUES (?, ?, 'demo.item.add', 1, 'user:u1', 'h', 's', '[]', '[]', '', ?, ?)`,
		"P"+id, host, pubAt(at), pubAt(at.Add(10*time.Minute)))
	e.exec(`INSERT INTO core_changes (id, plan_id, host_id, action, version, class, compensated_by, actor, state,
		input_json, created_at, updated_at) VALUES (?, ?, ?, 'demo.item.add', 1, 'compensable', '', 'user:u1', ?, '{}', ?, ?)`,
		id, "P"+id, host, state, pubAt(at), pubAt(at))
}

// next receives the next event within five seconds.
func (e *pubEnv) next() Event {
	e.t.Helper()
	return busRecv(e.t, e.ch)
}

// none fails if an event is waiting.
func (e *pubEnv) none() {
	e.t.Helper()
	busEmpty(e.t, e.ch)
}

func (e *pubEnv) want(eventType, data string) {
	e.t.Helper()
	ev := e.next()
	if ev.Type != eventType || string(ev.Data) != data {
		e.t.Fatalf("event = %s %s, want %s %s", ev.Type, ev.Data, eventType, data)
	}
}

func TestWatchChanges(t *testing.T) {
	e := newPubEnv(t)
	e.insertChange("OLD", "", "completed", pubStart.Add(-time.Minute))
	e.insertChange("RECENT", "", "completed", pubStart.Add(-2*time.Second))
	e.start()
	e.clock.Advance(PollInterval)
	e.none()

	e.insertChange("C1", "", "applying", e.clock.Now())
	e.clock.Advance(PollInterval)
	e.want(TypeChange, `{"hostId":"","changeId":"C1","action":"demo.item.add","state":"applying","updatedAt":"2026-10-22T12:00:01Z"}`)
	e.none()

	e.exec("UPDATE core_changes SET state = 'completed', updated_at = ? WHERE id = 'C1'", pubAt(e.clock.Now()))
	e.clock.Advance(PollInterval)
	e.want(TypeChange, `{"hostId":"","changeId":"C1","action":"demo.item.add","state":"completed","updatedAt":"2026-10-22T12:00:02Z"}`)

	e.clock.Advance(PollInterval)
	e.none()

	// A writer stamps updated_at before its commit, so a row can appear with
	// a time an earlier poll has passed.
	e.insertChange("C2", "h1", "pending", e.clock.Now().Add(-2*PollInterval))
	e.clock.Advance(PollInterval)
	e.want(TypeChange, `{"hostId":"h1","changeId":"C2","action":"demo.item.add","state":"pending","updatedAt":"2026-10-22T12:00:02Z"}`)
	e.clock.Advance(10 * PollInterval)
	e.none()
}

func TestWatchHidesInvisibleChanges(t *testing.T) {
	e := newPubEnv(t)
	e.start()
	e.insertChange("HIDDEN", "", "applying", e.clock.Now())
	e.exec("UPDATE core_changes SET action = 'demo.secret.reset' WHERE id = 'HIDDEN'")
	e.insertChange("C1", "", "applying", e.clock.Now())
	e.clock.Advance(PollInterval)
	e.want(TypeChange, `{"hostId":"","changeId":"C1","action":"demo.item.add","state":"applying","updatedAt":"2026-10-22T12:00:00Z"}`)
	e.none()

	e.exec("UPDATE core_changes SET state = 'completed', updated_at = ? WHERE id = 'HIDDEN'", pubAt(e.clock.Now()))
	e.clock.Advance(PollInterval)
	e.none()
}

func TestWatchSkipsUnparsableTime(t *testing.T) {
	e := newPubEnv(t)
	e.start()
	e.insertChange("BAD", "", "applying", e.clock.Now())
	e.exec("UPDATE core_changes SET updated_at = ? WHERE id = 'BAD'", pubAt(e.clock.Now())+"x")
	e.insertChange("C1", "", "applying", e.clock.Now())
	e.clock.Advance(PollInterval)
	e.want(TypeChange, `{"hostId":"","changeId":"C1","action":"demo.item.add","state":"applying","updatedAt":"2026-10-22T12:00:00Z"}`)
	e.want(TypeReset, `{}`)
	e.clock.Advance(PollInterval)
	e.none()
}

func TestWatchModules(t *testing.T) {
	e := newPubEnv(t)
	for _, h := range []string{"h1", "h2"} {
		e.exec("INSERT INTO core_hosts (id, name, created_at) VALUES (?, ?, ?)", h, "host-"+h, pubAt(pubStart))
	}
	module := func(host string, enabled, available int) {
		e.exec(`INSERT INTO core_module_state (host_id, module_id, enabled, available, checked_at) VALUES (?, 'demo', ?, ?, ?)
			ON CONFLICT (host_id, module_id) DO UPDATE SET enabled = excluded.enabled, available = excluded.available`,
			host, enabled, available, pubAt(e.clock.Now()))
	}
	module("h1", 1, 1)
	e.start()
	e.clock.Advance(PollInterval)
	e.none()

	module("h1", 0, 1)
	e.clock.Advance(PollInterval)
	e.want(TypeModule, `{"hostId":"h1","moduleId":"demo","enabled":false,"available":true}`)
	module("h1", 0, 0)
	e.clock.Advance(PollInterval)
	e.want(TypeModule, `{"hostId":"h1","moduleId":"demo","enabled":false,"available":false}`)
	module("h2", 1, 1)
	e.clock.Advance(PollInterval)
	e.want(TypeModule, `{"hostId":"h2","moduleId":"demo","enabled":true,"available":true}`)
	e.clock.Advance(PollInterval)
	e.none()
}

func TestWatchStop(t *testing.T) {
	e := newPubEnv(t)
	stop := StartWatchers(e.db, e.clock, e.bus, hideSecret, nil)
	stop()
	if n := e.clock.Pending(); n != 0 {
		t.Fatalf("%d timers armed after stop, want 0", n)
	}
	e.insertChange("C1", "", "applying", e.clock.Now())
	e.clock.Advance(PollInterval)
	e.none()
}

func TestAgentChanges(t *testing.T) {
	at := time.Date(2026, 10, 22, 12, 0, 0, 0, time.UTC)
	entries := []core.JournalEntry{
		{Phase: "apply", ChangeID: "A"}, {Phase: "confirm", ChangeID: "A"}, {Phase: "plan"}, {Phase: "apply", ChangeID: "B"},
	}
	cases := []struct {
		name    string
		failing string
		hidden  string
		want    []string
	}{
		{"both read", "", "", []string{
			`change {"hostId":"h1","changeId":"A","action":"demo.item.add","state":"confirmed","updatedAt":"2026-10-22T12:00:00Z"}`,
			`change {"hostId":"h1","changeId":"B","action":"demo.item.add","state":"confirmed","updatedAt":"2026-10-22T12:00:00Z"}`,
		}},
		{"A fails", "A", "", []string{
			`change {"hostId":"h1","changeId":"B","action":"demo.item.add","state":"confirmed","updatedAt":"2026-10-22T12:00:00Z"}`,
			`reset {}`,
		}},
		{"A hidden", "", "A", []string{
			`change {"hostId":"h1","changeId":"B","action":"demo.item.add","state":"confirmed","updatedAt":"2026-10-22T12:00:00Z"}`,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bus := NewBus(nil)
			ch, _ := bus.Subscribe(t.Context())
			var mu sync.Mutex
			reads := map[string]int{}
			var buf bytes.Buffer
			publish := AgentChanges(bus, func(_ context.Context, hostID, changeID string) (core.ChangeView, error) {
				mu.Lock()
				defer mu.Unlock()
				reads[hostID+"/"+changeID]++
				if changeID == tc.failing {
					return core.ChangeView{}, errors.New("host.offline")
				}
				action := "demo.item.add"
				if changeID == tc.hidden {
					action = "demo.secret.reset"
				}
				return core.ChangeView{ID: changeID, HostID: hostID, Action: action, Version: 1, State: core.StateConfirmed, UpdatedAt: at}, nil
			}, hideSecret, slog.New(slog.NewTextHandler(&buf, nil)))
			publish("h1", entries)
			for _, want := range tc.want {
				if ev := busRecv(t, ch); ev.Type+" "+string(ev.Data) != want {
					t.Fatalf("event = %s %s, want %s", ev.Type, ev.Data, want)
				}
			}
			// The reads end with the page; a late reset would follow them.
			time.Sleep(50 * time.Millisecond)
			busEmpty(t, ch)
			mu.Lock()
			defer mu.Unlock()
			if len(reads) != 2 || reads["h1/A"] != 1 || reads["h1/B"] != 1 {
				t.Fatalf("reads = %v, want h1/A and h1/B once each", reads)
			}
			if logged := strings.Contains(buf.String(), "events: read an ingested change"); logged != (tc.failing != "") {
				t.Fatalf("log = %q, want the failed read logged: %v", buf.String(), tc.failing != "")
			}
		})
	}
	publish := AgentChanges(NewBus(nil), func(context.Context, string, string) (core.ChangeView, error) {
		t.Error("a page without change ids read a change")
		return core.ChangeView{}, nil
	}, hideSecret, nil)
	publish("h1", []core.JournalEntry{{Phase: "plan"}})
}

// syncBuffer is a log sink safe for the goroutines that write to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// fakeAfter records the callbacks a retryingRechecker schedules, for the
// test to run.
type fakeAfter struct {
	mu      sync.Mutex
	pending []func()
	added   chan struct{}
}

func newFakeAfter() *fakeAfter { return &fakeAfter{added: make(chan struct{}, 100)} }

func (a *fakeAfter) after(_ time.Duration, f func()) {
	a.mu.Lock()
	a.pending = append(a.pending, f)
	a.mu.Unlock()
	a.added <- struct{}{}
}

// wait waits until a callback is scheduled.
func (a *fakeAfter) wait(t *testing.T) {
	t.Helper()
	select {
	case <-a.added:
	case <-time.After(5 * time.Second):
		t.Fatal("no retry was scheduled")
	}
}

// run runs the oldest scheduled callback.
func (a *fakeAfter) run(t *testing.T) {
	t.Helper()
	a.mu.Lock()
	if len(a.pending) == 0 {
		a.mu.Unlock()
		t.Fatal("no retry is scheduled")
	}
	f := a.pending[0]
	a.pending = a.pending[1:]
	a.mu.Unlock()
	f()
}

func (a *fakeAfter) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.pending)
}

// funcRechecker is a Rechecker calling f.
type funcRechecker func(ctx context.Context, host string, modules []string) error

func (f funcRechecker) RecheckModules(ctx context.Context, host string, modules []string) error {
	return f(ctx, host, modules)
}

func TestPolicyReloadRechecks(t *testing.T) {
	reload := []core.JournalEntry{{Action: "agent.policy.reload", Phase: "apply", Result: "ok",
		Input: []byte(`{"modules":["console","jobs"]}`)}}
	t.Run("off the ingestion lock", func(t *testing.T) {
		entered, release, saw := make(chan struct{}), make(chan struct{}), make(chan string, 1)
		rc := funcRechecker(func(_ context.Context, host string, modules []string) error {
			close(entered)
			<-release
			saw <- host + ":" + strings.Join(modules, ",")
			return nil
		})
		on := policyReloads(t.Context(), func(string) { t.Error("repush after a recheck that passed") },
			newFakeAfter().after, nil, []Option{WithRechecker(rc)})
		on("h1", reload)
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("the rechecker was not called")
		}
		close(release)
		select {
		case got := <-saw:
			if got != "h1:console,jobs" {
				t.Errorf("recheck = %s, want h1:console,jobs", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the recheck did not end")
		}
	})
	t.Run("retries spent", func(t *testing.T) {
		var mu sync.Mutex
		calls, repushed := 0, []string{}
		rc := funcRechecker(func(context.Context, string, []string) error {
			mu.Lock()
			defer mu.Unlock()
			calls++
			return context.DeadlineExceeded
		})
		var logs syncBuffer
		a := newFakeAfter()
		on := policyReloads(t.Context(), func(h string) {
			mu.Lock()
			defer mu.Unlock()
			repushed = append(repushed, h)
		}, a.after, slog.New(slog.NewTextHandler(&logs, nil)), []Option{WithRechecker(rc)})
		on("h1", reload)
		a.wait(t)
		for range recheckRetries {
			a.run(t)
		}
		mu.Lock()
		defer mu.Unlock()
		if calls != 1+recheckRetries {
			t.Errorf("calls = %d, want 1 + %d retries", calls, recheckRetries)
		}
		if len(repushed) != 1 || repushed[0] != "h1" {
			t.Errorf("repushed %v, want h1 once", repushed)
		}
		if n := a.count(); n != 0 {
			t.Errorf("%d retries scheduled after the retries were spent, want none", n)
		}
		var spent []string
		for line := range strings.Lines(logs.String()) {
			if strings.Contains(line, "retries spent") {
				spent = append(spent, line)
			}
		}
		if len(spent) != 1 || !strings.Contains(spent[0], "host=h1") || !strings.Contains(spent[0], "modules=\"[console jobs]\"") {
			t.Errorf("retries spent warnings = %q, want one naming h1 and [console jobs]", spent)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		var mu sync.Mutex
		calls := 0
		rc := funcRechecker(func(context.Context, string, []string) error {
			mu.Lock()
			defer mu.Unlock()
			calls++
			return context.DeadlineExceeded
		})
		ctx, cancel := context.WithCancel(t.Context())
		a := newFakeAfter()
		on := policyReloads(ctx, func(string) { t.Error("repush after the context ended") }, a.after, nil,
			[]Option{WithRechecker(rc)})
		on("h1", reload)
		a.wait(t)
		cancel()
		a.run(t)
		mu.Lock()
		defer mu.Unlock()
		if calls != 1 {
			t.Errorf("calls = %d, want only the first: a retry after the context ended made a call", calls)
		}
		if n := a.count(); n != 0 {
			t.Errorf("%d retries scheduled after the context ended, want none", n)
		}
	})
	t.Run("other entries", func(t *testing.T) {
		rc := funcRechecker(func(context.Context, string, []string) error {
			t.Error("an entry that is no policy reload rechecked modules")
			return nil
		})
		var logs syncBuffer
		on := policyReloads(t.Context(), func(string) { t.Error("repush for an entry that is no policy reload") },
			newFakeAfter().after, slog.New(slog.NewTextHandler(&logs, nil)), []Option{WithRechecker(rc)})
		on("h1", []core.JournalEntry{
			{Action: "console.terminal.open", Phase: "open", Input: []byte(`{"modules":["console"]}`)},
			{Action: "agent.policy.reload", Phase: "apply", Input: []byte(`{"modules":`)},
		})
		time.Sleep(50 * time.Millisecond)
		if !strings.Contains(logs.String(), "agent.policy.reload") {
			t.Errorf("log = %q, want the unreadable reload entry logged", logs.String())
		}
	})
}

// stubModule is a module with this id and no actions, so a registry knows it.
type stubModule string

func (m stubModule) Manifest() core.Manifest { return core.Manifest{ID: string(m), Version: 1} }

// reloadEntry is an agent.policy.reload entry naming modules.
func reloadEntry(modules ...string) core.JournalEntry {
	in, _ := json.Marshal(map[string][]string{"modules": modules})
	return core.JournalEntry{Action: "agent.policy.reload", Phase: "apply", Result: "ok", Input: in}
}

// gateRechecker records each recheck and its concurrency per host; while
// gate is open (nil) calls return at once, otherwise they wait for it.
type gateRechecker struct {
	mu       sync.Mutex
	gate     chan struct{}
	fail     bool
	inflight map[string]int
	peak     map[string]int
	calls    []string // host:modules, in call order
	called   chan string
}

func newGateRechecker(gate chan struct{}) *gateRechecker {
	return &gateRechecker{gate: gate, inflight: map[string]int{}, peak: map[string]int{}, called: make(chan string, 1000)}
}

func (r *gateRechecker) RecheckModules(_ context.Context, host string, modules []string) error {
	call := host + ":" + strings.Join(modules, ",")
	r.mu.Lock()
	r.inflight[host]++
	r.peak[host] = max(r.peak[host], r.inflight[host])
	r.calls = append(r.calls, call)
	gate, fail := r.gate, r.fail
	r.mu.Unlock()
	r.called <- call
	if gate != nil {
		<-gate
	}
	r.mu.Lock()
	r.inflight[host]--
	r.mu.Unlock()
	if fail {
		return context.DeadlineExceeded
	}
	return nil
}

func (r *gateRechecker) setFail(fail bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fail = fail
}

// next waits for the next recheck call.
func (r *gateRechecker) next(t *testing.T) string {
	t.Helper()
	select {
	case c := <-r.called:
		return c
	case <-time.After(5 * time.Second):
		t.Fatal("no recheck was called")
		return ""
	}
}

// none checks that no recheck is called for a short while.
func (r *gateRechecker) none(t *testing.T) {
	t.Helper()
	select {
	case c := <-r.called:
		t.Fatalf("recheck %s was called, want none", c)
	case <-time.After(100 * time.Millisecond):
	}
}

func (r *gateRechecker) snapshot() (calls []string, peak map[string]int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls), maps.Clone(r.peak)
}

func TestPolicyReloadsOnePerHost(t *testing.T) {
	gate := make(chan struct{})
	rc := newGateRechecker(gate)
	on := policyReloads(t.Context(), func(string) { t.Error("repush after rechecks that passed") },
		newFakeAfter().after, nil, []Option{WithRechecker(rc)})
	var entries []core.JournalEntry
	for i := range 100 {
		entries = append(entries, reloadEntry([]string{"console", "jobs"}[i%2]))
	}
	on("h1", entries)
	first := rc.next(t)
	time.Sleep(50 * time.Millisecond) // a recheck per entry would be running by now
	close(gate)
	seen := map[string]bool{}
	for call := first; ; call = rc.next(t) {
		_, mods, _ := strings.Cut(call, ":")
		for m := range strings.SplitSeq(mods, ",") {
			seen[m] = true
		}
		if seen["console"] && seen["jobs"] {
			break
		}
	}
	rc.none(t)
	calls, peak := rc.snapshot()
	if peak["h1"] != 1 {
		t.Errorf("peak concurrent rechecks of h1 = %d, want 1 (calls %q)", peak["h1"], calls)
	}
	if len(calls) > 2 {
		t.Errorf("calls = %q, want the first entry's and one for the rest", calls)
	}
}

func TestPolicyReloadsFoldIntoRetry(t *testing.T) {
	rc := newGateRechecker(nil)
	rc.setFail(true)
	var mu sync.Mutex
	var repushed []string
	a := newFakeAfter()
	on := policyReloads(t.Context(), func(h string) {
		mu.Lock()
		defer mu.Unlock()
		repushed = append(repushed, h)
	}, a.after, nil, []Option{WithRechecker(rc)})
	on("h1", []core.JournalEntry{reloadEntry("console")})
	rc.next(t)
	a.wait(t)
	on("h1", []core.JournalEntry{reloadEntry("jobs"), reloadEntry("users"), reloadEntry("services", "jobs")})
	rc.none(t)
	a.run(t)
	if got := rc.next(t); got != "h1:console,jobs,services,users" {
		t.Errorf("first retry = %s, want h1:console,jobs,services,users", got)
	}
	for range recheckRetries - 1 {
		a.wait(t)
		a.run(t)
		rc.next(t)
	}
	calls, peak := rc.snapshot()
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1+recheckRetries || peak["h1"] != 1 {
		t.Errorf("calls = %q (peak %d), want 1 + %d retries, one at a time", calls, peak["h1"], recheckRetries)
	}
	if !slices.Equal(repushed, []string{"h1"}) {
		t.Errorf("repushed %v, want h1 once", repushed)
	}
	if n := a.count(); n != 0 {
		t.Errorf("%d retries scheduled after the retries were spent, want none", n)
	}
}

func TestPolicyReloadsPendingAfterSuccess(t *testing.T) {
	gate := make(chan struct{})
	rc := newGateRechecker(gate)
	on := policyReloads(t.Context(), func(string) { t.Error("repush after rechecks that passed") },
		newFakeAfter().after, nil, []Option{WithRechecker(rc)})
	on("h1", []core.JournalEntry{reloadEntry("console")})
	if got := rc.next(t); got != "h1:console" {
		t.Fatalf("recheck = %s, want h1:console", got)
	}
	on("h1", []core.JournalEntry{reloadEntry("jobs")})
	rc.none(t)
	close(gate)
	if got := rc.next(t); got != "h1:jobs" {
		t.Errorf("recheck after the first passed = %s, want h1:jobs", got)
	}
	rc.none(t)
	if calls, peak := rc.snapshot(); peak["h1"] != 1 {
		t.Errorf("peak concurrent rechecks of h1 = %d, want 1 (calls %q)", peak["h1"], calls)
	}
}

func TestPolicyReloadsBackToIdle(t *testing.T) {
	t.Run("after a recheck that passed", func(t *testing.T) {
		rc := newGateRechecker(nil)
		on := policyReloads(t.Context(), func(string) { t.Error("repush after rechecks that passed") },
			newFakeAfter().after, nil, []Option{WithRechecker(rc)})
		on("h1", []core.JournalEntry{reloadEntry("console")})
		if got := rc.next(t); got != "h1:console" {
			t.Fatalf("recheck = %s, want h1:console", got)
		}
		rc.none(t)
		on("h1", []core.JournalEntry{reloadEntry("jobs")})
		if got := rc.next(t); got != "h1:jobs" {
			t.Errorf("recheck after idle = %s, want h1:jobs", got)
		}
	})
	t.Run("after the retries were spent", func(t *testing.T) {
		rc := newGateRechecker(nil)
		rc.setFail(true)
		a := newFakeAfter()
		on := policyReloads(t.Context(), func(string) {}, a.after, nil, []Option{WithRechecker(rc)})
		on("h1", []core.JournalEntry{reloadEntry("console")})
		rc.next(t)
		for range recheckRetries {
			a.wait(t)
			a.run(t)
			rc.next(t)
		}
		rc.setFail(false)
		on("h1", []core.JournalEntry{reloadEntry("jobs")})
		if got := rc.next(t); got != "h1:jobs" {
			t.Errorf("recheck after spent retries = %s, want h1:jobs", got)
		}
	})
}

func TestPolicyReloadsUnknownModules(t *testing.T) {
	reg, err := core.NewRegistry(stubModule("console"), stubModule("jobs"))
	if err != nil {
		t.Fatal(err)
	}
	rc := newGateRechecker(nil)
	var logs syncBuffer
	on := policyReloads(t.Context(), func(string) {}, newFakeAfter().after, slog.New(slog.NewTextHandler(&logs, nil)),
		[]Option{WithRegistry(reg), WithRechecker(rc)})
	var entries []core.JournalEntry
	for i := 1; i <= 10; i++ {
		entries = append(entries, reloadEntry(fmt.Sprintf("nope%d", i)))
	}
	on("h1", entries)
	rc.none(t)
	var warns []string
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, "names modules the controller does not know") {
			warns = append(warns, line)
		}
	}
	if len(warns) != 1 || !strings.Contains(warns[0], "host=h1") || !strings.Contains(warns[0], "more=2") ||
		strings.Count(warns[0], "nope") != 8 {
		t.Errorf("unknown-module warnings = %q, want one naming 8 modules and more=2", warns)
	}

	long := strings.Repeat("x", 100)
	on("h2", []core.JournalEntry{reloadEntry(long)})
	rc.none(t)
	if !strings.Contains(logs.String(), strings.Repeat("x", 64)) || strings.Contains(logs.String(), strings.Repeat("x", 65)) {
		t.Errorf("log = %q, want the 100-byte name cut to 64 bytes", logs.String())
	}

	on("h3", []core.JournalEntry{reloadEntry("console", "nope")})
	if got := rc.next(t); got != "h3:console" {
		t.Errorf("recheck = %s, want h3:console", got)
	}
}

func TestPolicyReloadsTwoHosts(t *testing.T) {
	gate := make(chan struct{})
	rc := newGateRechecker(gate)
	on := policyReloads(t.Context(), func(string) {}, newFakeAfter().after, nil, []Option{WithRechecker(rc)})
	on("h1", []core.JournalEntry{reloadEntry("console")})
	on("h2", []core.JournalEntry{reloadEntry("jobs")})
	got := []string{rc.next(t), rc.next(t)}
	close(gate)
	slices.Sort(got)
	if !slices.Equal(got, []string{"h1:console", "h2:jobs"}) {
		t.Errorf("rechecks = %q, want h1:console and h2:jobs", got)
	}
}

func TestPolicyReloadsNoModules(t *testing.T) {
	rc := newGateRechecker(nil)
	var logs syncBuffer
	on := policyReloads(t.Context(), func(string) {}, newFakeAfter().after, slog.New(slog.NewTextHandler(&logs, nil)),
		[]Option{WithRechecker(rc)})
	on("h1", []core.JournalEntry{{Action: "agent.policy.reload", Phase: "apply", Input: []byte(`{"modules":[]}`)}})
	rc.none(t)
	if !strings.Contains(logs.String(), "names no modules") {
		t.Errorf("log = %q, want the per-entry warning", logs.String())
	}
}
