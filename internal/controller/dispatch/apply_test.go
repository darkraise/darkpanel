package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/audit"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
)

// newAudited returns a dispatcher whose controller engine journals to a real
// audit store and which ingests the agent journal after each change.
func newAudited(t *testing.T) (*harness, *Dispatcher, *audit.Store) {
	t.Helper()
	h := newHarness(t)
	store := audit.New(h.db, h.clock)
	cfg := h.config(store)
	cfg.Ingest = audit.NewIngester(audit.IngesterConfig{Store: store, Agents: h.hosts, Clock: h.clock, Log: slog.New(slog.DiscardHandler)})
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return h, d, store
}

func (h *harness) plan(d *Dispatcher, hostID string, ref core.ActionRef, input string) core.PlanView {
	h.t.Helper()
	v, err := d.Plan(context.Background(), alice, hostID, ref, json.RawMessage(input), core.PlanOptions{})
	if err != nil {
		h.t.Fatalf("Plan %s: %v", ref, err)
	}
	return v
}

func TestApplyRefusesAPlanOfAnotherHostOrAction(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	agentPlan := h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`)
	ctlPlan := h.plan(d, "", refCtlSet, `{"name":"n","value":"x"}`)
	cases := []struct {
		name, host string
		ref        core.ActionRef
		planID     string
	}{
		{"agent plan as a controller action", "", refCtlSet, agentPlan.PlanID},
		{"agent plan as another action", testHost, refGet, agentPlan.PlanID},
		{"agent plan on another host", "h2", refSet, agentPlan.PlanID},
		{"controller plan as an agent action", testHost, refSet, ctlPlan.PlanID},
		{"unknown plan", testHost, refSet, "01UNKNOWN"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := d.Apply(ctx, alice, c.host, c.ref, c.planID, core.ApplyOptions{})
			_ = wantCode(t, err, errcode.PlanNotFound)
		})
	}
	if n := h.count("SELECT count(*) FROM core_change_index"); n != 0 {
		t.Errorf("index rows after refusals = %d, want 0", n)
	}
	if n := h.count("SELECT count(*) FROM core_plan_index WHERE applied = 1"); n != 0 {
		t.Errorf("plans marked applied after refusals = %d, want 0", n)
	}
	_, err := d.Apply(ctx, alice, testHost, refSet, "01UNKNOWN", core.ApplyOptions{})
	e := wantCode(t, err, errcode.PlanNotFound)
	if e.Detail != "no plan 01UNKNOWN for kv.item.set/v1 on host h1" {
		t.Errorf("detail = %q", e.Detail)
	}
	for _, c := range []struct {
		host string
		ref  core.ActionRef
		id   string
	}{{testHost, refSet, agentPlan.PlanID}, {"", refCtlSet, ctlPlan.PlanID}} {
		if _, err := d.Apply(ctx, alice, c.host, c.ref, c.id, core.ApplyOptions{}); err != nil {
			t.Errorf("Apply of %s: %v", c.ref, err)
		}
	}
}

func TestApplyRecordsTheChangeAndIngests(t *testing.T) {
	h, d, store := newAudited(t)
	ctx := context.Background()
	pl := h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`)
	v, err := d.Apply(ctx, alice, testHost, refSet, pl.PlanID, core.ApplyOptions{})
	if err != nil || v.State != core.StatePending || v.HostID != testHost {
		t.Fatalf("Apply = %+v, %v; want pending on h1", v, err)
	}
	var host, action, created string
	var version int
	if err := h.db.Read().QueryRow("SELECT host_id, action, version, created_at FROM core_change_index WHERE change_id = ?", v.ID).
		Scan(&host, &action, &version, &created); err != nil {
		t.Fatalf("index row: %v", err)
	}
	if host != testHost || action != refSet.Name || version != 1 || created != "2026-10-17T12:00:00.000000000Z" {
		t.Errorf("index row = %s %s %d %s", host, action, version, created)
	}
	entries, _, err := store.List(ctx, core.AuditQuery{HostID: testHost})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Phase != "apply" || entries[0].ChangeID != v.ID ||
		entries[0].Actor != alice.Actor || entries[0].Source != alice.Source {
		t.Errorf("audit = %+v, want the apply of the change with alice's source", entries)
	}
	if left, err := h.rt.Journal(ctx, 0, 10); err != nil || len(left) != 0 {
		t.Errorf("agent journal after ingestion = %+v, %v; want acknowledged", left, err)
	}
	again, err := d.Apply(ctx, alice, testHost, refSet, pl.PlanID, core.ApplyOptions{})
	if err != nil || again.ID != v.ID {
		t.Errorf("repeated apply = %+v, %v; want the same change", again, err)
	}
	if n := h.count("SELECT count(*) FROM core_change_index"); n != 1 {
		t.Errorf("index rows = %d, want 1", n)
	}

	ctl := h.plan(d, "", refCtlSet, `{"name":"n","value":"x"}`)
	cv, err := d.Apply(ctx, alice, "", refCtlSet, ctl.PlanID, core.ApplyOptions{})
	if err != nil || cv.State != core.StateCompleted || cv.HostID != "" {
		t.Fatalf("controller apply = %+v, %v", cv, err)
	}
	if n := h.count("SELECT count(*) FROM core_change_index WHERE change_id = ?", cv.ID); n != 0 {
		t.Error("a controller-side change was indexed")
	}
	entries, _, err = store.List(ctx, core.AuditQuery{Action: refCtlSet.Name})
	if err != nil || len(entries) != 1 || entries[0].HostID != "" || entries[0].Source != alice.Source {
		t.Errorf("controller audit = %+v, %v; want one row with alice's source", entries, err)
	}
}

func TestApplyRefusesAModuleDisabledAfterThePlan(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	pl := h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`)
	if _, err := h.db.Writer().Exec("UPDATE core_module_state SET enabled = 0 WHERE module_id = 'kv'"); err != nil {
		t.Fatal(err)
	}
	_, err := d.Apply(ctx, alice, testHost, refSet, pl.PlanID, core.ApplyOptions{})
	_ = wantCode(t, err, errcode.ModuleUnavailable)
	if n := h.count("SELECT applied FROM core_plan_index WHERE plan_id = ?", pl.PlanID); n != 0 {
		t.Errorf("applied after the module refusal = %d, want 0", n)
	}
	if _, err := h.db.Writer().Exec("UPDATE core_module_state SET enabled = 1 WHERE module_id = 'kv'"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Apply(ctx, alice, testHost, refSet, pl.PlanID, core.ApplyOptions{}); err != nil {
		t.Errorf("Apply once enabled again: %v", err)
	}
}

func TestApplyRefusedForAnotherPrincipalKeepsThePlanMarked(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	pl := h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`)
	mallory := core.Principal{Actor: "user:mallory", UserID: "mallory", Scope: core.ScopeOperate, Source: "192.0.2.9"}
	_, err := d.Apply(ctx, mallory, testHost, refSet, pl.PlanID, core.ApplyOptions{})
	_ = wantCode(t, err, errcode.PlanPrincipalMismatch)
	if n := h.count("SELECT applied FROM core_plan_index WHERE plan_id = ?", pl.PlanID); n != 1 {
		t.Errorf("applied after another principal's refusal = %d, want 1", n)
	}
	if _, err := d.Apply(ctx, alice, testHost, refSet, pl.PlanID, core.ApplyOptions{}); err != nil {
		t.Errorf("Apply by the planner: %v", err)
	}
}

func TestApplyOfAnExpiredPlanIsExpired(t *testing.T) {
	h, d := newDispatcher(t)
	pl := h.plan(d, "", refCtlSet, `{"name":"n","value":"x"}`)
	h.clock.Advance(lifecycle.PlanTTL)
	_, err := d.Apply(context.Background(), alice, "", refCtlSet, pl.PlanID, core.ApplyOptions{})
	_ = wantCode(t, err, errcode.PlanExpired)
	if n := h.count("SELECT applied FROM core_plan_index WHERE plan_id = ?", pl.PlanID); n != 0 {
		t.Errorf("applied after a failed apply = %d, want 0", n)
	}
}

// The plan can leave the index while its apply asks the host for something
// else. An apply the controller has no record of is not sent.
func TestApplyOfAPlanThatLeftTheIndex(t *testing.T) {
	h, d := newDispatcher(t)
	applied := 0
	var planID string
	h.clients.Add(testHost, &coretest.FakeAgent{HelloFunc: h.rt.Hello, PlanFunc: h.rt.Plan,
		AvailabilityFunc: func(context.Context, string) (core.ModuleAvailability, error) {
			if _, err := h.db.Writer().Exec("DELETE FROM core_plan_index WHERE plan_id = ?", planID); err != nil {
				t.Error(err)
			}
			return core.ModuleAvailability{Module: "kv", Available: true}, nil
		},
		ApplyFunc: func(ctx context.Context, p core.Principal, id string, opts core.ApplyOptions) (core.ChangeView, error) {
			applied++
			return h.rt.Apply(ctx, p, id, opts)
		}})
	planID = h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`).PlanID
	h.clock.Advance(AvailabilityMaxAge + time.Second)
	_, err := d.Apply(context.Background(), alice, testHost, refSet, planID, core.ApplyOptions{})
	_ = wantCode(t, err, errcode.PlanNotFound)
	if applied != 0 {
		t.Error("the plan was sent to the host")
	}
}

// answers is an agent whose apply runs before, and answers what edit makes of
// the runtime's answer.
type answers struct {
	core.AgentClient
	before func()
	edit   func(core.ChangeView, error) (core.ChangeView, error)
}

func (c answers) Apply(ctx context.Context, p core.Principal, planID string, opts core.ApplyOptions) (core.ChangeView, error) {
	c.before()
	return c.edit(c.AgentClient.Apply(ctx, p, planID, opts))
}

// A module's record says that a plan was sent from before its host is asked, and
// that it was not done only once the host refused it.
func TestSentUnlessTheHostRefused(t *testing.T) {
	refused := func(code errcode.Code) func(core.ChangeView, error) (core.ChangeView, error) {
		return func(core.ChangeView, error) (core.ChangeView, error) {
			return core.ChangeView{}, errcode.New(code, "no")
		}
	}
	for _, c := range []struct {
		name    string
		edit    func(core.ChangeView, error) (core.ChangeView, error)
		stands  bool // the record says that the plan was sent
		applied int  // the plan's mark in the index
	}{
		{"done", func(v core.ChangeView, err error) (core.ChangeView, error) { return v, err }, true, 1},
		{"refused by the action", refused(errcode.BackupsRepoInUse), false, 0},
		{"refused by a host that is starting", refused(errcode.Recovering), false, 0},
		{"failed", func(v core.ChangeView, err error) (core.ChangeView, error) {
			v.State = core.StateFailed
			return v, err
		}, true, 1},
		{"still running", func(v core.ChangeView, err error) (core.ChangeView, error) {
			v.State = core.StateApplying
			return v, err
		}, true, 1},
		{"no answer", func(core.ChangeView, error) (core.ChangeView, error) {
			return core.ChangeView{}, errors.New("connection reset")
		}, true, 1},
		{"a host that says it is offline", refused(errcode.HostOffline), true, 1},
		{"failed, by a change of another action", func(v core.ChangeView, err error) (core.ChangeView, error) {
			v.State, v.Action = core.StateFailed, refSet.Name
			return v, err
		}, true, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			var planID string
			var recorded bool
			var fail error
			h := newHarnessWith(t, noted{
				planned: func(context.Context, *sql.Tx, string, string, json.RawMessage) error { return nil },
				sent: func(_ context.Context, _ *sql.Tx, host, id string, sent bool) error {
					if host != testHost || id != planID {
						t.Errorf("Sent names plan %s of %s, want %s of %s", id, host, planID, testHost)
					}
					recorded = sent
					return fail
				},
			})
			d, err := New(h.config(&coretest.MemAudit{}))
			if err != nil {
				t.Fatal(err)
			}
			asked := 0
			h.clients.Add(testHost, answers{AgentClient: h.rt, edit: c.edit, before: func() {
				if asked++; !recorded {
					t.Error("the host was asked before the record was made")
				}
			}})
			planID = h.plan(d, testHost, refDrop, `{"name":"a"}`).PlanID

			fail = errors.New("no room for a record")
			if _, err := d.Apply(context.Background(), alice, testHost, refDrop, planID, core.ApplyOptions{}); !errors.Is(err, fail) || asked != 0 {
				t.Errorf("an apply the module could not record: %v, asked the host %d times; want its error and none", err, asked)
			}
			recorded, fail = false, nil
			if _, err := d.Apply(context.Background(), alice, testHost, refDrop, planID, core.ApplyOptions{}); asked != 1 {
				t.Fatalf("Apply: %v, asked the host %d times, want once", err, asked)
			}
			if recorded != c.stands {
				t.Errorf("the record says that the plan was sent: %v, want %v", recorded, c.stands)
			}
			if n := h.count("SELECT applied FROM core_plan_index WHERE plan_id = ?", planID); n != c.applied {
				t.Errorf("applied = %d, want %d", n, c.applied)
			}
		})
	}
}

// A host can answer that a change failed, and a moment later, to whoever looks
// at the change or applies its plan again, that it is done. The module's record
// stands through all of it.
func TestSentStandsWhateverAHostSaysOfItsChange(t *testing.T) {
	recorded := false
	h := newHarnessWith(t, noted{
		planned: func(context.Context, *sql.Tx, string, string, json.RawMessage) error { return nil },
		sent: func(_ context.Context, _ *sql.Tx, _, _ string, sent bool) error {
			recorded = sent
			return nil
		},
	})
	d, err := New(h.config(&coretest.MemAudit{}))
	if err != nil {
		t.Fatal(err)
	}
	says := core.StateFailed
	h.clients.Add(testHost, answers{AgentClient: h.rt, before: func() {}, edit: func(v core.ChangeView, err error) (core.ChangeView, error) {
		v.State = says
		return v, err
	}})
	planID := h.plan(d, testHost, refDrop, `{"name":"a"}`).PlanID
	want := func(asked, state string, v core.ChangeView, err error) {
		t.Helper()
		if err != nil || v.State != state {
			t.Fatalf("%s: %s, %v; want %s", asked, v.State, err, state)
		}
		if !recorded {
			t.Errorf("%s: the host says %s, and the record that the plan was sent is gone", asked, state)
		}
	}
	first, err := d.Apply(context.Background(), alice, testHost, refDrop, planID, core.ApplyOptions{})
	want("applied", core.StateFailed, first, err)
	v, err := d.Change(context.Background(), alice, first.ID)
	want("looked at", core.StateCompleted, v, err)
	says = core.StateCompleted
	v, err = d.Apply(context.Background(), alice, testHost, refDrop, planID, core.ApplyOptions{})
	want("applied again", core.StateCompleted, v, err)
}

func TestNoChangeOnlyForRefusalsBeforeACommit(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{errcode.New(errcode.PlanNotFound, "no plan p1"), true},
		{errcode.New(errcode.PlanExpired, "the plan expired"), true},
		{errcode.New(errcode.InvalidInput, "bad confirm timeout"), true},
		{errcode.New(errcode.PlanConfirmationNeeded, "type the phrase"), true},
		{errcode.New(errcode.PlanGuardFailed, "guard g failed"), true},
		{errcode.New(errcode.ModuleUnavailable, "module kv is unavailable"), true},
		{errcode.New(errcode.LockHeld, "lock kv is held"), true},
		{errcode.New(errcode.ActionUnknown, "unknown action"), true},
		{errcode.New(errcode.PlanStateChanged, "the state changed"), true},
		{fmt.Errorf("agent: apply: %w", errcode.New(errcode.PlanExpired, "the plan expired")), true},
		{errcode.New(errcode.Recovering, "recovery is still starting"), true},
		{errcode.New(errcode.Uninstalling, "the host is being uninstalled"), true},
		{errcode.New(errcode.BackupsRepoInUse, "a plan uses the repository"), true},
		{errcode.New(errcode.NotFound, "no such thing"), true},
		{errcode.New(errcode.Internal, ""), false},
		{errcode.New(errcode.PlanPrincipalMismatch, "another principal"), false},
		{errcode.New(errcode.Unavailable, "shutting down"), false},
		{errcode.New(errcode.HostOffline, "host h1 is offline"), false},
		{errcode.New(errcode.ChangeNotPending, "change c1 is confirmed"), false},
		{errcode.New(errcode.ChangeNotFound, "no change c1"), false},
		{errcode.New(errcode.ChangeBusy, "change c1 is owned by engine"), false},
		{errcode.New(errcode.DeadlineExceeded, "it did not finish"), false},
		{errors.New("connection reset"), false},
	}
	for _, c := range cases {
		if got := noChange(c.err); got != c.want {
			t.Errorf("noChange(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

// misattributed is an agent whose apply commits the change and answers with
// its view altered by edit.
type misattributed struct {
	core.AgentClient
	edit func(*core.ChangeView)
}

func (c misattributed) Apply(ctx context.Context, p core.Principal, planID string, opts core.ApplyOptions) (core.ChangeView, error) {
	v, err := c.AgentClient.Apply(ctx, p, planID, opts)
	if err == nil {
		c.edit(&v)
	}
	return v, err
}

// ingestCalls records the hosts it is asked to ingest.
type ingestCalls struct{ hosts []string }

func (c *ingestCalls) IngestHost(_ context.Context, hostID string) error {
	c.hosts = append(c.hosts, hostID)
	return nil
}

// hangingIngest never ends an ingestion before the test does.
type hangingIngest struct{ begun, end chan struct{} }

func (h hangingIngest) IngestHost(ctx context.Context, _ string) error {
	h.begun <- struct{}{}
	<-h.end
	return ctx.Err()
}

// A change is done when its host says so. Its caller is told although the host
// does not answer for its journal, and at once when he stopped waiting, as the
// runner of a composite does that is released.
func TestNobodyWaitsForAJournal(t *testing.T) {
	h, d := newDispatcher(t)
	hanging := hangingIngest{begun: make(chan struct{}, 8), end: make(chan struct{})}
	defer close(hanging.end)
	d.cfg.Ingest = hanging
	within := func(limit time.Duration, what string, call func() error) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- call() }()
		<-hanging.begun
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: %v", what, err)
			}
		case <-time.After(limit):
			t.Errorf("%s waits for the journal", what)
		}
	}
	ctx := context.Background()
	pl := h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`)
	var v core.ChangeView
	func() {
		defer func(d time.Duration) { hostAnswer = d }(hostAnswer)
		hostAnswer = 20 * time.Millisecond
		within(5*time.Second, "an apply", func() (err error) {
			v, err = d.Apply(ctx, alice, testHost, refSet, pl.PlanID, core.ApplyOptions{})
			return err
		})
	}()
	defer func(d time.Duration) { hostAnswer = d }(hostAnswer)
	hostAnswer = time.Hour
	hungUp, hangUp := context.WithCancel(ctx)
	h.clients.Add(testHost, &coretest.FakeAgent{HelloFunc: h.rt.Hello, ChangeFunc: h.rt.Change,
		RevertFunc: func(ctx context.Context, p core.Principal, id string) (core.ChangeView, error) {
			defer hangUp()
			return h.rt.Revert(ctx, p, id)
		}})
	within(5*time.Second, "a revert whose caller hung up", func() error {
		_, err := d.Revert(hungUp, alice, v.Ref())
		return err
	})
}

func TestApplyRefusesAViewOfAnotherHostOrAction(t *testing.T) {
	cases := []struct {
		name string
		edit func(*core.ChangeView)
		want string
	}{
		{"another host", func(v *core.ChangeView) { v.HostID = "h2" }, "answered for host h2"},
		{"another action", func(v *core.ChangeView) { v.Action = refGet.Name }, "of kv.item.get/v1"},
		{"another version", func(v *core.ChangeView) { v.Version = 2 }, "of kv.item.set/v2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h, d := newDispatcher(t)
			calls := &ingestCalls{}
			d.cfg.Ingest = calls
			pl := h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`)
			h.clients.Add(testHost, misattributed{AgentClient: h.rt, edit: c.edit})
			v, err := d.Apply(context.Background(), alice, testHost, refSet, pl.PlanID, core.ApplyOptions{})
			if err == nil || v.ID != "" || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Apply = %+v, %v; want a refusal naming %q", v, err, c.want)
			}
			if n := h.count("SELECT count(*) FROM core_change_index"); n != 0 {
				t.Errorf("index rows = %d, want none for a refused view", n)
			}
			if len(calls.hosts) != 0 {
				t.Errorf("ingested %v, want nothing for a refused view", calls.hosts)
			}
		})
	}
}

// lostReply is an agent whose apply commits the change and then loses the
// reply, as a dropped connection would.
type lostReply struct{ core.AgentClient }

func (c lostReply) Apply(ctx context.Context, p core.Principal, planID string, opts core.ApplyOptions) (core.ChangeView, error) {
	if _, err := c.AgentClient.Apply(ctx, p, planID, opts); err != nil {
		return core.ChangeView{}, err
	}
	return core.ChangeView{}, errors.New("connection reset")
}

func TestApplyKeepsThePlanWhenTheReplyIsLost(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	pl := h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`)
	h.clients.Add(testHost, lostReply{h.rt})
	if _, err := d.Apply(ctx, alice, testHost, refSet, pl.PlanID, core.ApplyOptions{}); err == nil {
		t.Fatal("Apply with a lost reply succeeded")
	}
	if n := h.count("SELECT applied FROM core_plan_index WHERE plan_id = ?", pl.PlanID); n != 1 {
		t.Errorf("applied after a lost reply = %d, want 1", n)
	}
	h.clients.Add(testHost, h.rt)
	h.clock.Advance(lifecycle.PlanTTL + PlanIndexRetention + time.Second)
	_ = h.plan(d, "", refCtlSet, `{"name":"n","value":"x"}`)
	v, err := d.Apply(ctx, alice, testHost, refSet, pl.PlanID, core.ApplyOptions{})
	if err != nil || v.ID == "" {
		t.Fatalf("repeated apply = %+v, %v; want the committed change", v, err)
	}
	if n := h.count("SELECT count(*) FROM core_change_index WHERE change_id = ?", v.ID); n != 1 {
		t.Errorf("index rows of the change = %d, want 1", n)
	}
}

func TestApplyRepeatsAfterARestartAndPastTheRetention(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	type applied struct {
		host             string
		ref              core.ActionRef
		planID, changeID string
	}
	done := []applied{
		{host: testHost, ref: refSet, planID: h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`).PlanID},
		{host: "", ref: refCtlSet, planID: h.plan(d, "", refCtlSet, `{"name":"n","value":"x"}`).PlanID},
	}
	for i, a := range done {
		v, err := d.Apply(ctx, alice, a.host, a.ref, a.planID, core.ApplyOptions{})
		if err != nil {
			t.Fatalf("Apply of %s: %v", a.ref, err)
		}
		done[i].changeID = v.ID
	}
	if n := h.count("SELECT count(*) FROM core_plan_index WHERE applied = 1"); n != 2 {
		t.Errorf("plans marked applied = %d, want 2", n)
	}
	// A dispatcher started later over the same database and agent.
	restarted, err := New(d.cfg)
	if err != nil {
		t.Fatal(err)
	}
	again := func(when string) {
		t.Helper()
		for _, a := range done {
			v, err := restarted.Apply(ctx, alice, a.host, a.ref, a.planID, core.ApplyOptions{})
			if err != nil || v.ID != a.changeID {
				t.Errorf("%s: repeated apply of %s = %+v, %v; want change %s", when, a.ref, v, err, a.changeID)
			}
		}
	}
	again("after a restart")
	// A refused repeat must not clear the flag, or the purge below would
	// drop the plans and alice's next repeat would be plan.not_found.
	mallory := core.Principal{Actor: "user:mallory", UserID: "mallory", Scope: core.ScopeOperate, Source: "192.0.2.9"}
	for _, a := range done {
		_, err := restarted.Apply(ctx, mallory, a.host, a.ref, a.planID, core.ApplyOptions{})
		_ = wantCode(t, err, errcode.PlanPrincipalMismatch)
	}
	h.clock.Advance(lifecycle.PlanTTL + PlanIndexRetention + time.Second)
	_ = h.plan(restarted, "", refCtlSet, `{"name":"n","value":"y"}`)
	again("past the retention")
}

func TestApplyOfAnUnappliedPlanPastItsRetentionIsNotFound(t *testing.T) {
	h, d := newDispatcher(t)
	pl := h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`)
	h.clock.Advance(lifecycle.PlanTTL + PlanIndexRetention)
	_ = h.plan(d, "", refCtlSet, `{"name":"n","value":"x"}`)
	if n := h.count("SELECT count(*) FROM core_plan_index WHERE plan_id = ?", pl.PlanID); n != 0 {
		t.Errorf("index rows of the old plan = %d, want 0", n)
	}
	_, err := d.Apply(context.Background(), alice, testHost, refSet, pl.PlanID, core.ApplyOptions{})
	e := wantCode(t, err, errcode.PlanNotFound)
	if e.Detail != "no plan "+pl.PlanID+" for kv.item.set/v1 on host h1" {
		t.Errorf("detail = %q", e.Detail)
	}
}

// gatedApply is an agent whose first apply waits for release and then fails
// without a change, as a busy lock on the host would; every later apply
// passes through, and committed is closed after the first of them returns.
type gatedApply struct {
	core.AgentClient
	entered, release, committed chan struct{}
	calls                       atomic.Int32
}

func (c *gatedApply) Apply(ctx context.Context, p core.Principal, planID string, opts core.ApplyOptions) (core.ChangeView, error) {
	switch c.calls.Add(1) {
	case 1:
		close(c.entered)
		<-c.release
		return core.ChangeView{}, errcode.New(errcode.LockHeld, "kv is locked")
	case 2:
		defer close(c.committed)
	}
	return c.AgentClient.Apply(ctx, p, planID, opts)
}

// TestConcurrentAppliesOfOnePlanKeepItMarked is register row 90. The first
// apply is released only once the second has either committed (no per-plan
// lock) or queued on the plan's lock, so neither outcome depends on timing.
func TestConcurrentAppliesOfOnePlanKeepItMarked(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	pl := h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`)
	g := &gatedApply{AgentClient: h.rt, entered: make(chan struct{}), release: make(chan struct{}), committed: make(chan struct{})}
	h.clients.Add(testHost, g)
	var releaseGate sync.Once
	t.Cleanup(func() { releaseGate.Do(func() { close(g.release) }) })

	first := make(chan error, 1)
	go func() {
		_, err := d.Apply(ctx, alice, testHost, refSet, pl.PlanID, core.ApplyOptions{})
		first <- err
	}()
	select {
	case <-g.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first apply never reached the agent")
	}
	type result struct {
		v   core.ChangeView
		err error
	}
	second := make(chan result, 1)
	go func() {
		v, err := d.Apply(ctx, alice, testHost, refSet, pl.PlanID, core.ApplyOptions{})
		second <- result{v, err}
	}()
	queued := func() bool {
		d.plans.mu.Lock()
		defer d.plans.mu.Unlock()
		l := d.plans.held[pl.PlanID]
		return l != nil && l.users == 2
	}
	deadline := time.After(5 * time.Second)
wait:
	for {
		select {
		case <-g.committed:
			break wait
		case <-deadline:
			t.Fatal("the second apply neither committed nor queued on the plan lock")
		case <-time.After(time.Millisecond):
			if queued() {
				break wait
			}
		}
	}
	releaseGate.Do(func() { close(g.release) })

	select {
	case err := <-first:
		_ = wantCode(t, err, errcode.LockHeld)
	case <-time.After(5 * time.Second):
		t.Fatal("the first apply did not return")
	}
	var r result
	select {
	case r = <-second:
	case <-time.After(5 * time.Second):
		t.Fatal("the second apply did not return")
	}
	if r.err != nil || r.v.ID == "" {
		t.Fatalf("second apply = %+v, %v; want a committed change", r.v, r.err)
	}
	if n := h.count("SELECT applied FROM core_plan_index WHERE plan_id = ?", pl.PlanID); n != 1 {
		t.Errorf("applied after a failed and a committed concurrent apply = %d, want 1", n)
	}
}

func TestPlanLocksWaitForTheHolderOrTheContext(t *testing.T) {
	var l planLocks
	unlock, err := l.lock(context.Background(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := l.lock(ended, "p1"); !errors.Is(err, context.Canceled) {
		t.Errorf("lock of a held plan with an ended context: %v, want context.Canceled", err)
	}
	other, err := l.lock(context.Background(), "p2")
	if err != nil {
		t.Fatalf("lock of another plan while p1 is held: %v", err)
	}
	other()
	unlock()
	again, err := l.lock(context.Background(), "p1")
	if err != nil {
		t.Fatalf("lock of p1 after its unlock: %v", err)
	}
	again()
	if len(l.held) != 0 {
		t.Errorf("locks kept after every unlock: %v", l.held)
	}
}

type panicApply struct{ core.AgentClient }

func (panicApply) Apply(context.Context, core.Principal, string, core.ApplyOptions) (core.ChangeView, error) {
	panic("agent apply panicked")
}

func TestApplyPanicUnlocksPlan(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	pl := h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`)
	h.clients.Add(testHost, panicApply{h.rt})
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_, _ = d.Apply(ctx, alice, testHost, refSet, pl.PlanID, core.ApplyOptions{})
	}()
	if recovered == nil {
		t.Fatal("Apply with a panicking agent returned normally; want the panic to reach the caller")
	}
	d.plans.mu.Lock()
	n := len(d.plans.held)
	d.plans.mu.Unlock()
	if n != 0 {
		t.Errorf("plan locks kept after a panicking apply: %d, want 0", n)
	}
	tctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	unlock, err := d.plans.lock(tctx, pl.PlanID)
	if err != nil {
		t.Fatalf("lock of the plan after a panicking apply: %v", err)
	}
	unlock()
}

// TestApplyCancelledWhileWaitingForThePlanLock: a request whose context ends
// while another apply of the plan holds its lock gets a typed refusal, not
// a bare context error the API would answer as a logged 500.
func TestApplyCancelledWhileWaitingForThePlanLock(t *testing.T) {
	h, d := newDispatcher(t)
	pl := h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`)
	unlock, err := d.plans.lock(context.Background(), pl.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		_, err := d.Apply(ctx, alice, testHost, refSet, pl.PlanID, core.ApplyOptions{})
		returned <- err
	}()
	waiting := func() bool { // the holder and this Apply share the plan's lock
		d.plans.mu.Lock()
		defer d.plans.mu.Unlock()
		lk := d.plans.held[pl.PlanID]
		return lk != nil && lk.users == 2
	}
	for deadline := time.Now().Add(5 * time.Second); !waiting(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("Apply never waited for the plan lock")
		}
	}
	cancel()
	select {
	case err = <-returned:
	case <-time.After(5 * time.Second):
		t.Fatal("Apply did not return after its context was cancelled")
	}
	if errcode.From(err).Code != errcode.LockHeld || !errors.Is(err, context.Canceled) {
		t.Errorf("Apply cancelled while the plan is locked: %v, want lock.held wrapping context.Canceled", err)
	}
	if n := h.count("SELECT applied FROM core_plan_index WHERE plan_id = ?", pl.PlanID); n != 0 {
		t.Errorf("applied after a cancelled lock wait = %d, want 0", n)
	}
}
