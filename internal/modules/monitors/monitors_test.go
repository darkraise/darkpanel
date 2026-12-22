package monitors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/agent/runtime"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/platform"
)

var (
	runRef = core.ActionRef{Name: "monitors.check.run", Version: 1}
	tryRef = core.ActionRef{Name: "monitors.check.try", Version: 1}
	system = core.Principal{Actor: "system:monitors.run", Scope: core.ScopeRead}
	admin  = core.Principal{Actor: "user:u1", Scope: core.ScopeAdmin, Source: "192.0.2.7"}
)

// newAgent is a real agent whose only module is this one.
func newAgent(t *testing.T) *runtime.Runtime {
	t.Helper()
	dir := t.TempDir()
	reg, err := core.NewRegistry(Module())
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(t.Context(), filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rt, err := runtime.Open(t.Context(), runtime.Config{DB: db, Sealer: coretest.Sealer{}, Clock: core.SystemClock{},
		Log: slog.New(slog.DiscardHandler), Registry: reg, HostID: "h1", BinaryVersion: "test",
		BackupDir: filepath.Join(dir, "backups"), Exec: platform.NewRunner(nil), FilesTestMode: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rt.Close)
	return rt
}

func TestAgentKeepsNothing(t *testing.T) {
	m := Module()
	man := m.Manifest()
	if len(man.OwnedPaths) != 0 || len(man.ExternalUnits) != 0 || man.Migrations[core.SideAgent] != nil || len(man.Preflight) != 0 {
		t.Errorf("the module declares the paths %v, the units %v and the agent migrations %v, want none", man.OwnedPaths, man.ExternalUnits, man.Migrations[core.SideAgent])
	}
	if _, ok := m.(core.Background); ok {
		t.Error("the module has background tasks on the agent")
	}
	if _, ok := m.(core.Streamer); ok {
		t.Error("the module has streams on the agent")
	}
	if _, ok := m.(core.Uninstaller); ok {
		t.Error("the module leaves something for an uninstall")
	}
	for _, a := range man.Actions {
		s := a.Spec
		if s.Side == core.SideAgent && (s.Class != core.ClassRead || s.Refreshes) {
			t.Errorf("%s changes the host or writes a table", s.Name)
		}
	}
}

// TestTraces shows that a scheduled batch leaves nothing in the agent's journal, and that a test by a person leaves
// one entry with the caller and the targets, without the paths and queries that can hold a token.
func TestTraces(t *testing.T) {
	rt := newAgent(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	in, err := json.Marshal(check.RunInput{At: time.Now(), Now: true, Checks: []check.Check{
		{ID: "a", Kind: check.KindTCP, Target: l.Addr().String(), TimeoutSeconds: 5},
		{ID: "b", Kind: check.KindHTTP, Target: "http://127.0.0.1:1/t0ken?key=t0ken", ExpectText: "t0ken", TimeoutSeconds: 5},
	}})
	if err != nil {
		t.Fatal(err)
	}
	results := func(raw json.RawMessage, err error) {
		t.Helper()
		var out check.RunOutput
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Results) != 2 || out.Results[0].Outcome != check.OK || out.Results[1].Reason != check.ConnectionRefused {
			t.Errorf("results %+v, want one that passed and one that was refused", out.Results)
		}
		if strings.Contains(string(raw), "t0ken") {
			t.Errorf("the answer repeats the address: %s", raw)
		}
	}
	entries := func() []core.JournalEntry {
		t.Helper()
		list, err := rt.Journal(t.Context(), 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	results(rt.Read(t.Context(), system, runRef, in))
	if list := entries(); len(list) != 0 {
		t.Errorf("a scheduled batch left %+v in the journal", list)
	}
	results(rt.Reveal(t.Context(), admin, tryRef, in, true))
	list := entries()
	if len(list) != 1 {
		t.Fatalf("a test left %d entries, want 1", len(list))
	}
	want := fmt.Sprintf(`{"identity":"test of %s, 127.0.0.1:1"}`, l.Addr())
	if e := list[0]; e.Actor != admin.Actor || e.Source != admin.Source || e.Action != tryRef.Name || string(e.Input) != want {
		t.Errorf("a test left %+v with %s, want %s", e, e.Input, want)
	}

	// So does a test whose caller leaves before it ends, because its requests were sent.
	ctx, leave := context.WithCancel(t.Context())
	inner := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		leave()
		<-r.Context().Done()
	}))
	defer inner.Close()
	in = batchOf(t, true, check.Check{Kind: check.KindHTTP, Target: inner.URL + "/delete?id=t0ken"})
	if _, err := rt.Reveal(ctx, admin, tryRef, in, true); !errors.Is(err, context.Canceled) {
		t.Errorf("a test whose caller left: %v", err)
	}
	if list = entries(); len(list) != 2 {
		t.Fatalf("a test whose caller left has left %d entries, want 1", len(list)-1)
	}
	want = fmt.Sprintf(`{"identity":"test of %s"}`, inner.Listener.Addr())
	if e := list[1]; e.Actor != admin.Actor || e.Source != admin.Source || e.Action != tryRef.Name || string(e.Input) != want || e.Result != "error" {
		t.Errorf("a test whose caller left has left %+v with %s, want %s", e, e.Input, want)
	}

	// A batch that is refused sent nothing.
	many := batchOf(t, true, make([]check.Check, 101)...)
	if _, err := rt.Reveal(t.Context(), admin, tryRef, many, true); err == nil {
		t.Error("101 checks are taken")
	}
	if list = entries(); len(list) != 2 {
		t.Errorf("a refused batch left %+v", list[2:])
	}
}

// batchOf is the input of either read; each check gets an id, and a timeout of 30 s.
func batchOf(t *testing.T, now bool, checks ...check.Check) json.RawMessage {
	t.Helper()
	for i := range checks {
		checks[i].ID, checks[i].TimeoutSeconds = fmt.Sprint(i), 30
	}
	raw, err := json.Marshal(check.RunInput{At: time.Now(), Now: now, Checks: checks})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestReads pins who can reach the two reads. One leaves no trace, so only the schedule may dispatch it; the other is
// for admins and hides from everybody else what was tested.
func TestReads(t *testing.T) {
	type flags struct {
		side                                                  core.Side
		class                                                 core.Class
		serviceOnly, internal, reveal, refreshes, adminRecord bool
		scope                                                 core.Scope
	}
	got := map[string]flags{}
	for _, a := range Module().Manifest().Actions {
		s := a.Spec
		got[s.Name] = flags{s.Side, s.Class, s.ServiceOnly, s.Internal, s.Reveal, s.Refreshes, s.AdminRecord, s.MinScope}
	}
	want := map[string]flags{
		runRef.Name: {side: core.SideAgent, class: core.ClassRead, serviceOnly: true},
		tryRef.Name: {side: core.SideAgent, class: core.ClassRead, internal: true, adminRecord: true, scope: core.ScopeAdmin},
	}
	if !maps.Equal(got, want) {
		t.Errorf("the reads are\n%+v\nwant\n%+v", got, want)
	}
}

// TestSharedLimits: the 64 open checks of a host are those of both reads.
func TestSharedLimits(t *testing.T) {
	rt := newAgent(t)
	release, arrived := make(chan struct{}), make(chan struct{}, 200)
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		arrived <- struct{}{}
		<-release
	}))
	defer slow.Close()
	tested := make(chan struct{}, 1)
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { tested <- struct{}{} }))
	defer other.Close()

	var both sync.WaitGroup
	both.Go(func() {
		checks := make([]check.Check, 64)
		for i := range checks {
			checks[i] = check.Check{Kind: check.KindHTTP, Target: slow.URL}
		}
		if _, err := rt.Read(t.Context(), system, runRef, batchOf(t, true, checks...)); err != nil {
			t.Error(err)
		}
	})
	for range 64 {
		<-arrived
	}
	both.Go(func() {
		in := batchOf(t, true, check.Check{Kind: check.KindHTTP, Target: other.URL})
		if _, err := rt.Reveal(t.Context(), admin, tryRef, in, true); err != nil {
			t.Error(err)
		}
	})
	select {
	case <-tested:
		t.Error("a test began while 64 checks of the schedule were open")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	both.Wait()
	if len(tested) != 1 {
		t.Error("the test did not run once there was room")
	}
}

func TestTested(t *testing.T) {
	checks := func(targets ...string) []check.Check {
		out := make([]check.Check, len(targets))
		for i, s := range targets {
			kind := check.KindTCP
			if strings.Contains(s, "://") {
				kind = check.KindHTTP
			}
			out[i] = check.Check{Kind: kind, Target: s}
		}
		return out
	}
	host := strings.Repeat("a", 60)
	many := make([]string, 100)
	for i := range many {
		many[i] = fmt.Sprintf("%s:%d", host, 100+i)
	}
	for _, tt := range []struct {
		checks []check.Check
		want   string
	}{
		{nil, "test of nothing"},
		{checks("https://user:s3cret@shop.test/", "https://shop.test/s3cret?s3cret", "[::1]:22"), "test of an invalid target, shop.test:443, [::1]:22"},
		{checks(many...), "test of " + strings.Join(many[:30], ", ") + " and 70 more"},
	} {
		got := tested(tt.checks)
		if got != tt.want || len(got) > maxTested+len("test of  and 100 more") {
			t.Errorf("%d checks read as %q, want %q", len(tt.checks), got, tt.want)
		}
	}
}
