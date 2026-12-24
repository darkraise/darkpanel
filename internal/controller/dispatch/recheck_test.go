package dispatch

import (
	"context"
	"database/sql"
	"errors"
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
		SetModuleEnabledFunc: rt.SetModuleEnabled, PreflightFunc: agent.answer, AvailabilityFunc: agent.availability,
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
