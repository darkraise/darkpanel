package dispatch

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// recheckAgent answers Preflight per module from preflight, or err. Like a real agent it does not find a module that it
// does not have.
type recheckAgent struct {
	mu        sync.Mutex
	preflight map[string]core.ModuleStatus
	err       error
	hold      chan struct{} // when set, a preflight answers once it is closed
	asked     int
}

func (a *recheckAgent) check(ctx context.Context, moduleID string) (core.ModuleStatus, error) {
	a.mu.Lock()
	a.asked++
	hold := a.hold
	a.mu.Unlock()
	if hold != nil {
		<-hold
	}
	return a.answer(ctx, moduleID)
}

func (a *recheckAgent) preflights() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.asked
}

func (a *recheckAgent) answer(_ context.Context, moduleID string) (core.ModuleStatus, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return core.ModuleStatus{}, a.err
	}
	st, ok := a.preflight[moduleID]
	if !ok {
		return core.ModuleStatus{}, errcode.New(errcode.NotFound, "no module "+moduleID)
	}
	return st, nil
}

func (a *recheckAgent) availability(ctx context.Context, moduleID string) (core.ModuleAvailability, error) {
	st, err := a.answer(ctx, moduleID)
	return core.ModuleAvailability{Module: moduleID, Available: st.Available, Reason: st.Reason}, err
}

func (a *recheckAgent) set(moduleID string, st core.ModuleStatus) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.preflight[moduleID] = st
}

func newRecheckFixture(t *testing.T) (*Dispatcher, *harness, *recheckAgent) {
	t.Helper()
	h := newHarness(t)
	agent := &recheckAgent{preflight: map[string]core.ModuleStatus{}}
	rt := h.rt
	h.clients.Add(testHost, &coretest.FakeAgent{
		HelloFunc: rt.Hello, ReadFunc: rt.Read, PlanFunc: rt.Plan, ApplyFunc: rt.Apply, ChangeFunc: rt.Change,
		SetModuleEnabledFunc: rt.SetModuleEnabled, PreflightFunc: agent.check, AvailabilityFunc: agent.availability,
	})
	d, err := New(h.config(&coretest.MemAudit{}))
	if err != nil {
		t.Fatal(err)
	}
	return d, h, agent
}

func moduleRow(t *testing.T, h *harness, module string) (enabled, available int, reason, checked string) {
	t.Helper()
	err := h.db.Read().QueryRow(`SELECT enabled, available, COALESCE(reason, ''), checked_at FROM core_module_state
		WHERE host_id = ? AND module_id = ?`, testHost, module).Scan(&enabled, &available, &reason, &checked)
	if err != nil {
		t.Fatal(err)
	}
	return
}

func insertModuleRow(t *testing.T, h *harness) {
	t.Helper()
	err := h.db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO core_module_state (host_id, module_id, enabled, available, reason, checked_at)
			VALUES (?, 'docker', 1, 0, 'daemon not running', '2026-11-19T00:00:00Z')`, testHost)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRecheckModulesUpsertsAvailabilityOnly(t *testing.T) {
	d, h, agent := newRecheckFixture(t)
	insertModuleRow(t, h)
	agent.preflight["docker"] = core.ModuleStatus{ID: "docker", Available: true}
	key := availabilityKey{host: testHost, module: "docker"}
	d.avail.put(key, availabilityEntry{answer: core.ModuleAvailability{}, askedAt: time.Now(), checkedAt: "2026-11-19T00:00:00Z"})
	if err := d.RecheckModules(context.Background(), testHost, []string{"docker"}); err != nil {
		t.Fatal(err)
	}
	enabled, available, reason, checked := moduleRow(t, h, "docker")
	if enabled != 1 || available != 1 || reason != "" || checked == "2026-11-19T00:00:00Z" {
		t.Fatalf("got enabled=%d available=%d reason=%q checked=%s", enabled, available, reason, checked)
	}
	if _, ok := d.avail.get(key); ok {
		t.Fatal("cache entry not retired")
	}
}

func TestRecheckModulesInventsNoRowForAModuleWithout(t *testing.T) {
	d, h, agent := newRecheckFixture(t)
	agent.preflight["docker"] = core.ModuleStatus{ID: "docker", Available: true}
	if err := d.RecheckModules(context.Background(), testHost, []string{"docker"}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := h.db.Read().QueryRow(`SELECT COUNT(*) FROM core_module_state WHERE host_id = ? AND module_id = 'docker'`, testHost).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("the recheck inserted a row the host's Hello had not seeded")
	}
}

// TestRecheckModulesPassesOverAModuleTheAgentLacks: an agent older than a module cannot answer for it, however often it
// is asked, and that keeps no other module from being checked.
func TestRecheckModulesPassesOverAModuleTheAgentLacks(t *testing.T) {
	d, h, agent := newRecheckFixture(t)
	insertModuleRow(t, h)
	agent.preflight["docker"] = core.ModuleStatus{ID: "docker", Available: true}
	if err := d.RecheckModules(context.Background(), testHost, []string{"stacks", "docker"}); err != nil {
		t.Errorf("RecheckModules = %v, which the caller would try again for", err)
	}
	if _, available, _, _ := moduleRow(t, h, "docker"); available != 1 {
		t.Error("docker was not checked again")
	}
}

func TestRecheckModulesRecordsTheReasonAndLeavesARowOnAnUnreachableAgent(t *testing.T) {
	d, h, agent := newRecheckFixture(t)
	insertModuleRow(t, h)
	agent.preflight["docker"] = core.ModuleStatus{ID: "docker", Available: false, Reason: "docker is not installed"}
	if err := d.RecheckModules(context.Background(), testHost, []string{"docker"}); err != nil {
		t.Fatal(err)
	}
	if _, available, reason, _ := moduleRow(t, h, "docker"); available != 0 || reason != "docker is not installed" {
		t.Fatalf("got available=%d reason=%q", available, reason)
	}
	agent.err = errors.New("host offline")
	_, _, _, before := moduleRow(t, h, "docker")
	if err := d.RecheckModules(context.Background(), testHost, []string{"docker"}); err == nil {
		t.Fatal("an unreachable agent was not returned, so the recheck would never be retried")
	}
	if _, available, reason, checked := moduleRow(t, h, "docker"); available != 0 || reason != "docker is not installed" || checked != before {
		t.Fatalf("row changed on an unreachable agent: available=%d reason=%q checked=%s", available, reason, checked)
	}
}

// TestUnavailableModuleIsAskedForAgain: a package installed by hand is no change of Darkpanel, so the request for the
// module that waits for it finds it, at most once in UnavailableMaxAge.
func TestUnavailableModuleIsAskedForAgain(t *testing.T) {
	ctx := context.Background()
	requests := map[string]func(*Dispatcher) error{
		"a use":            func(d *Dispatcher) error { _, err := d.agent(ctx, testHost, "flaky.items"); return err },
		"its availability": func(d *Dispatcher) error { _, err := d.Availability(ctx, testHost, "flaky"); return err },
	}
	for name, request := range requests {
		t.Run(name, func(t *testing.T) {
			d, h, agent := newRecheckFixture(t)
			agent.set("flaky", core.ModuleStatus{ID: "flaky", Reason: "it is too old"})
			steps := []struct {
				after     time.Duration
				installed bool
				available int
				reason    string
			}{
				{0, false, 0, "flaky: the host is not ready"},
				{UnavailableMaxAge + time.Second, false, 0, "it is too old"},
				{0, true, 0, "it is too old"},
				{UnavailableMaxAge + time.Second, true, 1, ""},
			}
			for i, s := range steps {
				if s.installed {
					agent.set("flaky", core.ModuleStatus{ID: "flaky", Available: true})
				}
				h.clock.Advance(s.after)
				err := request(d)
				if _, available, reason, _ := moduleRow(t, h, "flaky"); available != s.available || reason != s.reason {
					t.Errorf("step %d: available=%d reason=%q, want %d and %q", i, available, reason, s.available, s.reason)
				}
				if s.available == 1 && err != nil {
					t.Errorf("step %d: the request after the installation: %v", i, err)
				}
			}
		})
	}
}

// TestUnavailableModuleThatDoesNotAnswer: a check that hangs holds up the requests that share it for a moment, those
// after it not at all, and none starts another; its late answer counts.
func TestUnavailableModuleThatDoesNotAnswer(t *testing.T) {
	old := unavailableWait
	unavailableWait = 100 * time.Millisecond
	t.Cleanup(func() { unavailableWait = old })
	ctx := context.Background()
	d, h, agent := newRecheckFixture(t)
	if err := h.hosts.Hello(ctx, testHost); err != nil {
		t.Fatal(err)
	}
	agent.set("flaky", core.ModuleStatus{ID: "flaky", Available: true})
	agent.hold = make(chan struct{})
	h.clock.Advance(UnavailableMaxAge + time.Second)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := d.agent(ctx, testHost, "flaky.items"); errcode.From(err).Code != errcode.ModuleUnavailable {
				t.Errorf("a use = %v, want module.unavailable", err)
			}
		})
	}
	wg.Wait()
	start := time.Now()
	for range 20 {
		m, err := d.Availability(ctx, testHost, "flaky")
		if err != nil || m.Available || m.Reason != "flaky: the host is not ready" {
			t.Fatalf("Availability = %+v, %v; want the recorded reason", m, err)
		}
	}
	if took := time.Since(start); took > 10*unavailableWait {
		t.Errorf("20 requests after the first took %s, so they waited again", took)
	}
	if n := agent.preflights(); n != 1 {
		t.Errorf("the host was asked %d times, want once", n)
	}
	close(agent.hold)
	for i := 0; ; i++ {
		if _, available, _, _ := moduleRow(t, h, "flaky"); available == 1 {
			break
		} else if i == 500 {
			t.Fatal("the late answer was not recorded")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestUnavailableModuleWhoseCheckFails: a check without an answer counts as asked, and is logged once.
func TestUnavailableModuleWhoseCheckFails(t *testing.T) {
	ctx := context.Background()
	d, h, agent := newRecheckFixture(t)
	var logged bytes.Buffer
	d.cfg.Log = slog.New(slog.NewTextHandler(&logged, nil))
	if err := h.hosts.Hello(ctx, testHost); err != nil {
		t.Fatal(err)
	}
	agent.err = errors.New("no answer")
	for want := 1; want <= 3; want++ {
		h.clock.Advance(UnavailableMaxAge + time.Second)
		for range 3 {
			if _, err := d.agent(ctx, testHost, "flaky.items"); errcode.From(err).Code != errcode.ModuleUnavailable {
				t.Errorf("a use = %v, want module.unavailable", err)
			}
		}
		if n := agent.preflights(); n != want {
			t.Errorf("the host was asked %d times, want %d", n, want)
		}
	}
	if n := strings.Count(logged.String(), "check an unavailable module again"); n != 1 {
		t.Errorf("%d lines in the log, want 1:\n%s", n, logged.String())
	}
}

// TestUnavailableModuleThatIsOffIsNotAskedFor: what an admin turned off, or the agent does not have, needs no check.
func TestUnavailableModuleThatIsOffIsNotAskedFor(t *testing.T) {
	ctx := context.Background()
	for _, set := range []string{"enabled = 0", "reason = 'not reported by the host yet'"} {
		d, h, agent := newRecheckFixture(t)
		if err := h.hosts.Hello(ctx, testHost); err != nil {
			t.Fatal(err)
		}
		if _, err := h.db.Writer().ExecContext(ctx, "UPDATE core_module_state SET "+set+" WHERE module_id = 'flaky'"); err != nil {
			t.Fatal(err)
		}
		agent.set("flaky", core.ModuleStatus{ID: "flaky", Available: true})
		h.clock.Advance(time.Minute)
		if _, err := d.agent(ctx, testHost, "flaky.items"); errcode.From(err).Code != errcode.ModuleUnavailable {
			t.Errorf("%s: err = %v, want module.unavailable", set, err)
		}
		if _, available, _, _ := moduleRow(t, h, "flaky"); available != 0 {
			t.Errorf("%s: the host was asked", set)
		}
	}
}

// TestAvailableModuleThatIsGone: the agent answers that a module is unavailable, whose package was removed by hand, so
// its record follows. An answer that fails for another reason starts no check.
func TestAvailableModuleThatIsGone(t *testing.T) {
	ctx := context.Background()
	requests := map[string]func(*Dispatcher) error{
		"a resource": func(d *Dispatcher) error { _, err := d.Resource(ctx, alice, testHost, "kv.status"); return err },
		"a read": func(d *Dispatcher) error {
			_, err := d.Read(ctx, alice, testHost, refGet, json.RawMessage(`{"name":"a"}`))
			return err
		},
		"a plan": func(d *Dispatcher) error {
			_, err := d.Plan(ctx, alice, testHost, refSet, json.RawMessage(`{"name":"a","value":"1"}`), core.PlanOptions{})
			return err
		},
	}
	for name, request := range requests {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			agent := &recheckAgent{preflight: map[string]core.ModuleStatus{"kv": {ID: "kv", Reason: "it is not installed"}}}
			answer := errcode.New(errcode.Internal, "something else")
			h.clients.Add(testHost, &coretest.FakeAgent{
				HelloFunc: h.rt.Hello, SetModuleEnabledFunc: h.rt.SetModuleEnabled, PreflightFunc: agent.check,
				AvailabilityFunc: func(_ context.Context, module string) (core.ModuleAvailability, error) {
					return core.ModuleAvailability{Module: module, Available: true}, nil
				},
				ResourceFunc: func(context.Context, core.Principal, string) (json.RawMessage, error) { return nil, answer },
				ReadFunc: func(context.Context, core.Principal, core.ActionRef, json.RawMessage) (json.RawMessage, error) {
					return nil, answer
				},
				PlanFunc: func(context.Context, core.Principal, core.ActionRef, json.RawMessage, core.PlanOptions) (core.PlanView, error) {
					return core.PlanView{}, answer
				},
			})
			d, err := New(h.config(&coretest.MemAudit{}))
			if err != nil {
				t.Fatal(err)
			}
			_ = wantCode(t, request(d), errcode.Internal)
			if n := agent.preflights(); n != 0 {
				t.Errorf("%d checks after another failure, want none", n)
			}
			answer = errcode.New(errcode.ModuleUnavailable, "it is not installed")
			_ = wantCode(t, request(d), errcode.ModuleUnavailable)
			for i := 0; ; i++ {
				if _, available, reason, _ := moduleRow(t, h, "kv"); available == 0 {
					if reason != "it is not installed" {
						t.Errorf("reason %q", reason)
					}
					break
				} else if i == 500 {
					t.Fatal("the module is still recorded as available")
				}
				time.Sleep(10 * time.Millisecond)
			}
			// The background check ends after its record.
			d.rechecks.mu.Lock()
			done := d.rechecks.entries[availabilityKey{testHost, "kv"}].done
			d.rechecks.mu.Unlock()
			if done != nil {
				<-done
			}
		})
	}
}
