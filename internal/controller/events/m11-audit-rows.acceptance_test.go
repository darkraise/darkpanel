package events_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/events"
	"github.com/darkraise/darkpanel/internal/core"
)

type arModule string

func (m arModule) Manifest() core.Manifest { return core.Manifest{ID: string(m), Version: 1} }

type arCall struct {
	host    string
	modules []string
}

// arRechecker records every recheck, the peak number in flight per host, and
// lets a test hold or fail a call.
type arRechecker struct {
	mu       sync.Mutex
	inflight map[string]int
	peak     map[string]int
	calls    []arCall
	started  chan arCall
	// behave runs inside the call, after it is recorded; its error is the call's.
	behave func(n int, c arCall) error
}

func newArRechecker(behave func(n int, c arCall) error) *arRechecker {
	return &arRechecker{inflight: map[string]int{}, peak: map[string]int{}, started: make(chan arCall, 1000), behave: behave}
}

func (r *arRechecker) RecheckModules(_ context.Context, host string, modules []string) error {
	c := arCall{host, slices.Clone(modules)}
	r.mu.Lock()
	r.inflight[host]++
	r.peak[host] = max(r.peak[host], r.inflight[host])
	r.calls = append(r.calls, c)
	n := len(r.calls)
	r.mu.Unlock()
	r.started <- c
	var err error
	if r.behave != nil {
		err = r.behave(n, c)
	}
	r.mu.Lock()
	r.inflight[host]--
	r.mu.Unlock()
	return err
}

func (r *arRechecker) snapshot() (calls []arCall, peak map[string]int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := map[string]int{}
	for k, v := range r.peak {
		p[k] = v
	}
	return slices.Clone(r.calls), p
}

func arEntry(modules ...string) core.JournalEntry {
	in, _ := json.Marshal(map[string][]string{"modules": modules})
	return core.JournalEntry{Action: "agent.policy.reload", Phase: "apply", Result: "ok", Input: in}
}

func arRegistry(t *testing.T, ids ...string) *core.Registry {
	t.Helper()
	var mods []core.Module
	for _, id := range ids {
		mods = append(mods, arModule(id))
	}
	reg, err := core.NewRegistry(mods...)
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func arCovered(calls []arCall, host string) map[string]bool {
	out := map[string]bool{}
	for _, c := range calls {
		if c.host == host {
			for _, m := range c.modules {
				out[m] = true
			}
		}
	}
	return out
}

func arWaitCall(t *testing.T, r *arRechecker, d time.Duration) arCall {
	t.Helper()
	select {
	case c := <-r.started:
		return c
	case <-time.After(d):
		t.Fatal("no recheck started")
		return arCall{}
	}
}

func TestA4_ManyEntriesOneHostNeverRunTwoRechecksAtOnce(t *testing.T) {
	gate := make(chan struct{})
	rc := newArRechecker(func(int, arCall) error { <-gate; return nil })
	ids := []string{"m0", "m1", "m2", "m3", "m4", "m5", "m6", "m7", "m8", "m9", "late1", "late2"}
	on := events.PolicyReloads(t.Context(), func(string) { t.Error("repush without a failed recheck") }, nil,
		events.WithRegistry(arRegistry(t, ids...)), events.WithRechecker(rc))

	var entries []core.JournalEntry
	for i := range 100 {
		entries = append(entries, arEntry(fmt.Sprintf("m%d", i%10)))
	}
	on("h1", entries)
	arWaitCall(t, rc, 5*time.Second)
	on("h1", []core.JournalEntry{arEntry("late1"), arEntry("late2", "m0")})
	on("h1", []core.JournalEntry{arEntry("late1")})
	time.Sleep(300 * time.Millisecond)
	close(gate)

	deadline := time.Now().Add(10 * time.Second)
	for {
		calls, _ := rc.snapshot()
		got := arCovered(calls, "h1")
		if len(got) == len(ids) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("modules rechecked %v, want all of %v", got, ids)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, peak := rc.snapshot(); peak["h1"] != 1 {
		t.Errorf("peak rechecks in flight for h1 = %d, want 1", peak["h1"])
	}
}

func TestA4_FailingFirstAttemptNeverOverlapsAndRechecksLateModules(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the controller's 30 s retry")
	}
	hold := make(chan struct{})
	rc := newArRechecker(func(n int, _ arCall) error {
		if n == 1 {
			<-hold
			return errors.New("agent did not answer")
		}
		return nil
	})
	on := events.PolicyReloads(t.Context(), func(string) {}, nil,
		events.WithRegistry(arRegistry(t, "console", "jobs", "tuning", "users")), events.WithRechecker(rc))
	on("h1", []core.JournalEntry{arEntry("console")})
	arWaitCall(t, rc, 5*time.Second)
	on("h1", []core.JournalEntry{arEntry("jobs")})
	close(hold)
	time.Sleep(500 * time.Millisecond)
	on("h1", []core.JournalEntry{arEntry("tuning"), arEntry("users")})

	deadline := time.Now().Add(50 * time.Second)
	for {
		calls, _ := rc.snapshot()
		got := arCovered(calls, "h1")
		if got["jobs"] && got["tuning"] && got["users"] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the failing attempt the modules rechecked are %v, want jobs, tuning and users too", got)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, peak := rc.snapshot(); peak["h1"] != 1 {
		t.Errorf("peak rechecks in flight for h1 = %d, want 1", peak["h1"])
	}
}

func TestA4_TwoHostsRecheckBoth(t *testing.T) {
	rc := newArRechecker(nil)
	on := events.PolicyReloads(t.Context(), func(string) {}, nil,
		events.WithRegistry(arRegistry(t, "console", "jobs")), events.WithRechecker(rc))
	on("hostA", []core.JournalEntry{arEntry("console")})
	on("hostB", []core.JournalEntry{arEntry("jobs")})
	deadline := time.Now().Add(5 * time.Second)
	for {
		calls, _ := rc.snapshot()
		if arCovered(calls, "hostA")["console"] && arCovered(calls, "hostB")["jobs"] {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("calls %+v, want a recheck of console on hostA and jobs on hostB", calls)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestA4_UnknownModulesStartNothingAndLogOneWarningPerIngest(t *testing.T) {
	rc := newArRechecker(nil)
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	on := events.PolicyReloads(t.Context(), func(string) {}, log,
		events.WithRegistry(arRegistry(t, "console")), events.WithRechecker(rc))
	warns := func() int { return strings.Count(logs.String(), "level=WARN") }

	var entries []core.JournalEntry
	for i := range 100 {
		entries = append(entries, arEntry(fmt.Sprintf("ghost%d", i%7), "phantom"))
	}
	on("h1", entries)
	if got := warns(); got != 1 {
		t.Errorf("Warn lines after one ingest of unknown modules = %d, want 1:\n%s", got, logs.String())
	}
	on("h1", []core.JournalEntry{arEntry("ghost0")})
	if got := warns(); got != 2 {
		t.Errorf("Warn lines after a second ingest = %d, want 2", got)
	}
	time.Sleep(300 * time.Millisecond)
	if calls, _ := rc.snapshot(); len(calls) != 0 {
		t.Errorf("rechecks %+v ran for entries naming only unknown modules", calls)
	}
}

func TestA14_PolicyReloadsWithNoModulesRechecksNothing(t *testing.T) {
	rc := newArRechecker(nil)
	on := events.PolicyReloads(t.Context(), func(string) { t.Error("repush") }, nil,
		events.WithRegistry(arRegistry(t, "console")), events.WithRechecker(rc))
	on("h1", []core.JournalEntry{
		{Action: "agent.policy.reload", Phase: "apply", Result: "ok", Input: []byte(`{"modules":[]}`)},
		{Action: "agent.policy.reload", Phase: "apply", Result: "ok", Input: []byte(`{}`)},
		{Action: "agent.policy.reload", Phase: "apply", Result: "ok", Input: []byte(`not json`)},
		{Action: "agent.policy.reload", Phase: "apply", Result: "ok"},
	})
	time.Sleep(300 * time.Millisecond)
	if calls, _ := rc.snapshot(); len(calls) != 0 {
		t.Errorf("rechecks %+v for entries naming no modules", calls)
	}
}
