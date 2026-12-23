package dispatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/darkraise/darkpanel/internal/agent/runtime"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
)

var alice = core.Principal{Actor: "user:alice", UserID: "alice", Scope: core.ScopeAdmin, Source: "192.0.2.7"}

// config is the dispatcher's configuration over the harness, with a real
// controller engine journaling to journal.
func (h *harness) config(journal core.Journal) Config {
	h.t.Helper()
	log := slog.New(slog.DiscardHandler)
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideController, Registry: h.reg, Validator: schema.NewValidator(), Journal: journal,
		Redact: schema.Redact,
		Base:   core.Env{DB: h.db, Sealer: coretest.Sealer{}, Clock: h.clock, Log: log, Agents: h.hosts},
	})
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(eng.Close)
	return Config{Registry: h.reg, Engine: eng, Hosts: h.hosts, DB: h.db, Clock: h.clock, Log: log}
}

func newDispatcher(t *testing.T) (*harness, *Dispatcher) {
	t.Helper()
	h := newHarness(t)
	d, err := New(h.config(&coretest.MemAudit{}))
	if err != nil {
		t.Fatal(err)
	}
	return h, d
}

func TestNewRequiresItsConfig(t *testing.T) {
	h := newHarness(t)
	breaks := map[string]func(*Config){
		"Registry": func(c *Config) { c.Registry = nil },
		"Engine":   func(c *Config) { c.Engine = nil },
		"Hosts":    func(c *Config) { c.Hosts = nil },
		"DB":       func(c *Config) { c.DB = nil },
		"Clock":    func(c *Config) { c.Clock = nil },
		"Log":      func(c *Config) { c.Log = nil },
	}
	for name, brk := range breaks {
		c := h.config(&coretest.MemAudit{})
		brk(&c)
		if _, err := New(c); err == nil || !strings.Contains(err.Error(), "Config."+name) {
			t.Errorf("%s: New = %v, want an error naming Config.%s", name, err, name)
		}
	}
}

func TestReadRoutesBySide(t *testing.T) {
	_, d := newDispatcher(t)
	ctx := context.Background()
	in := json.RawMessage(`{"name":"a"}`)
	out, err := d.Read(ctx, alice, testHost, refGet, in)
	if err != nil || string(out) != `{"actor":"user:alice","value":""}` {
		t.Errorf("agent read = %s, %v", out, err)
	}
	if _, err := d.Read(ctx, alice, "", refCtlGet, in); err != nil {
		t.Errorf("controller read: %v", err)
	}
	cases := []struct {
		name, host string
		ref        core.ActionRef
		code       errcode.Code
	}{
		{"controller action with a host", testHost, refCtlGet, errcode.ActionUnknown},
		{"agent action without a host", "", refGet, errcode.ActionUnknown},
		{"unknown action", testHost, core.ActionRef{Name: "kv.item.nope", Version: 1}, errcode.ActionUnknown},
		{"unknown version", testHost, core.ActionRef{Name: refGet.Name, Version: 2}, errcode.ActionUnknown},
		{"unknown host", "h9", refGet, errcode.NotFound},
		{"failed migration", testHost, core.ActionRef{Name: "bad.item.get", Version: 1}, errcode.ModuleUnavailable},
		{"disabled", testHost, core.ActionRef{Name: "off.item.get", Version: 1}, errcode.ModuleUnavailable},
		{"failed preflight", testHost, core.ActionRef{Name: "flaky.item.get", Version: 1}, errcode.ModuleUnavailable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := d.Read(ctx, alice, c.host, c.ref, in)
			_ = wantCode(t, err, c.code)
		})
	}
}

func TestResource(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	out, err := d.Resource(ctx, alice, testHost, "kv.status")
	if err != nil || string(out) != `{"count":0,"token":"[redacted]"}` {
		t.Errorf("kv.status = %s, %v", out, err)
	}
	_, err = d.Resource(ctx, alice, testHost, "kv.nope")
	_ = wantCode(t, err, errcode.NotFound)
	_, err = d.Resource(ctx, alice, "h9", "kv.status")
	_ = wantCode(t, err, errcode.NotFound)
	if _, err := h.db.Writer().Exec("UPDATE core_module_state SET enabled = 0 WHERE module_id = 'kv'"); err != nil {
		t.Fatal(err)
	}
	_, err = d.Resource(ctx, alice, testHost, "kv.status")
	e := wantCode(t, err, errcode.ModuleUnavailable)
	if e.Detail != "module kv is unavailable on host h1: disabled" {
		t.Errorf("detail = %q", e.Detail)
	}
}

var refDrop = core.ActionRef{Name: "noted.item.drop", Version: 1}

// noted is a module that keeps a record of its own of the plans of its agent
// action noted.item.drop.
type noted struct {
	planned func(ctx context.Context, tx *sql.Tx, hostID, planID string, input json.RawMessage) error
	sent    func(ctx context.Context, tx *sql.Tx, hostID, planID string, sent bool) error
}

func (m noted) Manifest() core.Manifest {
	return core.Manifest{ID: "noted", Version: 1, DefaultEnabled: true, Actions: []core.ActionDef{
		core.DefineMutating(core.ActionSpec{Name: refDrop.Name, Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
			LockKeys: []string{"noted"}, ForwardOnly: true, Converges: true, Planned: m.planned, Sent: m.sent}, ctlSet{&note{}}),
	}}
}

// A module's record of a plan is kept with the plan or neither is: a host that
// was asked for something the module has no record of would go unnoticed.
func TestPlannedRunsWithTheIndexOfThePlan(t *testing.T) {
	type call struct{ host, plan, input string }
	var calls []call
	var refuse error
	h := newHarnessWith(t, noted{planned: func(ctx context.Context, tx *sql.Tx, hostID, planID string, input json.RawMessage) error {
		var indexed int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM core_plan_index WHERE plan_id = ? AND host_id = ?", planID, hostID).Scan(&indexed); err != nil || indexed != 1 {
			t.Errorf("Planned saw %d rows of its plan, %v; want 1", indexed, err)
		}
		calls = append(calls, call{hostID, planID, string(input)})
		return refuse
	}, sent: func(context.Context, *sql.Tx, string, string, bool) error { return nil }})
	d, err := New(h.config(&coretest.MemAudit{}))
	if err != nil {
		t.Fatal(err)
	}
	h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`)
	if len(calls) != 0 {
		t.Errorf("another action's plan called Planned: %+v", calls)
	}
	v := h.plan(d, testHost, refDrop, `{"name":"a"}`)
	if want := (call{testHost, v.PlanID, `{"name":"a"}`}); len(calls) != 1 || calls[0] != want {
		t.Errorf("Planned was called with %+v, want %+v once", calls, want)
	}
	before := h.count("SELECT count(*) FROM core_plan_index")
	refuse = errors.New("no room for a record")
	if _, err := d.Plan(context.Background(), alice, testHost, refDrop, json.RawMessage(`{"name":"b"}`), core.PlanOptions{}); err == nil || !strings.Contains(err.Error(), "no room") {
		t.Errorf("a plan the module could not record: %v, want its error", err)
	}
	if after := h.count("SELECT count(*) FROM core_plan_index"); after != before {
		t.Errorf("%d plans are indexed after the refused one, want %d", after, before)
	}
}

func TestPlanRemembersWhereAndWhat(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	agentPlan, err := d.Plan(ctx, alice, testHost, refSet, json.RawMessage(`{"name":"a","value":"1"}`), core.PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctlPlan, err := d.Plan(ctx, alice, "", refCtlSet, json.RawMessage(`{"name":"n","value":"x"}`), core.PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if agentPlan.HostID != testHost || ctlPlan.HostID != "" {
		t.Errorf("plan hosts %q and %q, want h1 and none", agentPlan.HostID, ctlPlan.HostID)
	}
	type row struct {
		host, action string
		version      int
		expires      string
		applied      int
	}
	want := map[string]row{
		agentPlan.PlanID: {testHost, refSet.Name, 1, agentPlan.ExpiresAt.UTC().Format(timeFormat), 0},
		ctlPlan.PlanID:   {"", refCtlSet.Name, 1, ctlPlan.ExpiresAt.UTC().Format(timeFormat), 0},
	}
	for id, w := range want {
		var got row
		if err := h.db.Read().QueryRow(
			"SELECT host_id, action, version, expires_at, applied FROM core_plan_index WHERE plan_id = ?", id).
			Scan(&got.host, &got.action, &got.version, &got.expires, &got.applied); err != nil || got != w {
			t.Errorf("index of %s = %+v, %v; want %+v", id, got, err, w)
		}
	}
	// An unapplied plan outlives its expiry by PlanIndexRetention, then the
	// next plan deletes it; an applied one is kept.
	if _, err := h.db.Writer().Exec("UPDATE core_plan_index SET applied = 1 WHERE plan_id = ?", ctlPlan.PlanID); err != nil {
		t.Fatal(err)
	}
	h.clock.Advance(lifecycle.PlanTTL + PlanIndexRetention - time.Second)
	if _, err := d.Plan(ctx, alice, "", refCtlSet, json.RawMessage(`{"name":"n","value":"y"}`), core.PlanOptions{}); err != nil {
		t.Fatal(err)
	}
	if n := h.count("SELECT count(*) FROM core_plan_index"); n != 3 {
		t.Errorf("index holds %d plans, want 3 inside the retention", n)
	}
	h.clock.Advance(time.Second)
	if _, err := d.Plan(ctx, alice, "", refCtlSet, json.RawMessage(`{"name":"n","value":"z"}`), core.PlanOptions{}); err != nil {
		t.Fatal(err)
	}
	if n := h.count("SELECT count(*) FROM core_plan_index WHERE plan_id = ?", agentPlan.PlanID); n != 0 {
		t.Error("the unapplied plan past its retention is still indexed")
	}
	if n := h.count("SELECT count(*) FROM core_plan_index"); n != 3 {
		t.Errorf("index holds %d plans, want the applied plan and the two new ones", n)
	}
}

// A plan is kept by the controller's clock, whatever time its host names: a row
// that went early would take the plan of an apply under way with it, and one
// that never went would pile up.
func TestPlanIsKeptByTheControllersClock(t *testing.T) {
	for name, off := range map[string]time.Duration{"long past": -48 * time.Hour, "far ahead": 100 * 24 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			h, d := newDispatcher(t)
			h.clients.Add(testHost, &coretest.FakeAgent{HelloFunc: h.rt.Hello, ApplyFunc: h.rt.Apply,
				PlanFunc: func(ctx context.Context, p core.Principal, a core.ActionRef, in json.RawMessage, opts core.PlanOptions) (core.PlanView, error) {
					v, err := h.rt.Plan(ctx, p, a, in, opts)
					v.ExpiresAt = v.ExpiresAt.Add(off)
					return v, err
				}})
			indexed := func(id string) int { return h.count("SELECT count(*) FROM core_plan_index WHERE plan_id = ?", id) }
			first, second := h.plan(d, testHost, refSet, `{"name":"a","value":"1"}`), h.plan(d, testHost, refSet, `{"name":"b","value":"1"}`)
			h.plan(d, "", refCtlSet, `{"name":"n","value":"x"}`)
			if indexed(first.PlanID) != 1 {
				t.Error("the next plan dropped one that was just made")
			}
			if _, err := d.Apply(context.Background(), alice, testHost, refSet, first.PlanID, core.ApplyOptions{}); err != nil {
				t.Errorf("Apply: %v", err)
			}
			h.clock.Advance(lifecycle.PlanTTL + PlanIndexRetention)
			h.plan(d, "", refCtlSet, `{"name":"n","value":"y"}`)
			if indexed(second.PlanID) != 0 {
				t.Error("a plan past its retention is still indexed")
			}
		})
	}
}

func TestPlanRefusesAnUnusableModule(t *testing.T) {
	h, d := newDispatcher(t)
	ctx := context.Background()
	if _, err := h.hosts.Agent(ctx, testHost); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.Writer().Exec("UPDATE core_module_state SET available = 0, reason = 'kv: broken' WHERE module_id = 'kv'"); err != nil {
		t.Fatal(err)
	}
	_, err := d.Plan(ctx, alice, testHost, refSet, json.RawMessage(`{"name":"a","value":"1"}`), core.PlanOptions{})
	e := wantCode(t, err, errcode.ModuleUnavailable)
	if n := h.count("SELECT count(*) FROM core_plan_index"); e.Detail != "module kv is unavailable on host h1: kv: broken" || n != 0 {
		t.Errorf("detail %q, %d plans indexed", e.Detail, n)
	}
}

func TestPlanChecksTheAgentsAnswer(t *testing.T) {
	h, d := newDispatcher(t)
	h.clients.Add(testHost, &coretest.FakeAgent{
		HelloFunc: h.rt.Hello,
		PlanFunc: func(context.Context, core.Principal, core.ActionRef, json.RawMessage, core.PlanOptions) (core.PlanView, error) {
			return core.PlanView{PlanID: "p1", HostID: testHost, Action: "kv.item.get", Version: 1}, nil
		},
	})
	_, err := d.Plan(context.Background(), alice, testHost, refSet, json.RawMessage(`{"name":"a","value":"1"}`), core.PlanOptions{})
	if n := h.count("SELECT count(*) FROM core_plan_index"); err == nil ||
		!strings.Contains(err.Error(), "answered with a plan for kv.item.get/v1 on h1") || n != 0 {
		t.Errorf("Plan = %v (%d plans indexed), want the mismatch refused", err, n)
	}
}

func TestPlanForwardsItsOptionsToTheAgent(t *testing.T) {
	h, d := newDispatcher(t)
	var seen core.PlanOptions
	h.clients.Add(testHost, &coretest.FakeAgent{
		HelloFunc: h.rt.Hello,
		PlanFunc: func(ctx context.Context, p core.Principal, a core.ActionRef, in json.RawMessage, opts core.PlanOptions) (core.PlanView, error) {
			seen = opts
			return h.rt.Plan(ctx, p, a, in, opts)
		},
	})
	call := &core.CallContext{ParentChangeID: "c-parent", ParentAction: "kv.stack.deploy", StepID: "set"}
	_, err := d.Plan(context.Background(), alice, testHost, refSet, json.RawMessage(`{"name":"a","value":"1"}`), core.PlanOptions{Call: call})
	if err != nil {
		t.Fatal(err)
	}
	if seen.Call != call {
		t.Errorf("the agent saw options %+v, want the call %+v", seen, call)
	}
}

var (
	refRfFetch = core.ActionRef{Name: "rf.cache.fetch", Version: 1}
	refRfGet   = core.ActionRef{Name: "rf.cache.get", Version: 1}
)

// rfBudget is the deadline a context carried, or false when it had none.
type rfBudget struct {
	ahead time.Duration
	set   bool
}

func budgetOf(ctx context.Context) rfBudget {
	d, ok := ctx.Deadline()
	return rfBudget{time.Until(d), ok}
}

// rfModule has a refreshing read that writes its cache table and answers
// once the fake clock has moved 90 s, and a plain read of the cache.
type rfModule struct {
	waiting chan struct{}
	seen    chan rfBudget // the handler's context budget, one per read
}

type rfOut struct {
	Rows int `json:"rows"`
}

type rfFetch struct{ m rfModule }

func (h rfFetch) Read(ctx context.Context, env core.Env, _ struct{}) (rfOut, error) {
	h.m.seen <- budgetOf(ctx)
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO rf_cache (at) VALUES (?)", env.Clock.Now().UTC().Format(time.RFC3339))
		return err
	}); err != nil {
		return rfOut{}, err
	}
	answered := make(chan struct{})
	env.Clock.AfterFunc(90*time.Second, func() { close(answered) })
	h.m.waiting <- struct{}{}
	select {
	case <-answered:
	case <-ctx.Done():
		return rfOut{}, ctx.Err()
	}
	var n int
	err := env.DB.Read().QueryRowContext(ctx, "SELECT count(*) FROM rf_cache").Scan(&n)
	return rfOut{Rows: n}, err
}

type rfGet struct{ m rfModule }

func (h rfGet) Read(ctx context.Context, _ core.Env, _ struct{}) (rfOut, error) {
	h.m.seen <- budgetOf(ctx)
	return rfOut{}, nil
}

func (m rfModule) Manifest() core.Manifest {
	return core.Manifest{ID: "rf", Version: 1, DefaultEnabled: true,
		Actions: []core.ActionDef{
			core.DefineRead(core.ActionSpec{Name: refRfFetch.Name, Version: 1, Side: core.SideAgent, MinScope: core.ScopeOperate,
				Refreshes: true, ApplyTimeout: 5 * time.Minute}, rfFetch{m}),
			core.DefineRead(core.ActionSpec{Name: refRfGet.Name, Version: 1, Side: core.SideAgent}, rfGet{m}),
		},
		Migrations: map[core.Side]fs.FS{core.SideAgent: fstest.MapFS{
			"0001_rf.sql": {Data: []byte("CREATE TABLE rf_cache (at TEXT NOT NULL) STRICT;")},
		}},
	}
}

// budgetClient records the budget of each Read context the dispatcher
// hands its host's agent client.
type budgetClient struct {
	*runtime.Runtime
	seen chan rfBudget
}

func (c budgetClient) Read(ctx context.Context, p core.Principal, a core.ActionRef, input json.RawMessage) (json.RawMessage, error) {
	c.seen <- budgetOf(ctx)
	return c.Runtime.Read(ctx, p, a, input)
}

// TestRefreshingReadBudget: a refreshing read runs past the synchronous
// limit under its ApplyTimeout on the agent and a little more in the
// dispatcher, writes only its module's table and leaves no change, plan or
// lock behind; a plain read gets no budget.
func TestRefreshingReadBudget(t *testing.T) {
	m := rfModule{waiting: make(chan struct{}, 1), seen: make(chan rfBudget, 4)}
	h := newHarnessWith(t, m)
	dispatched := make(chan rfBudget, 4)
	h.clients.Add(testHost, budgetClient{Runtime: h.rt, seen: dispatched})
	d, err := New(h.config(&coretest.MemAudit{}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	operator := core.Principal{Actor: "user:olga", UserID: "olga", Scope: core.ScopeOperate}
	type answer struct {
		out json.RawMessage
		err error
	}
	done := make(chan answer, 1)
	go func() {
		out, err := d.Read(ctx, operator, testHost, refRfFetch, json.RawMessage(`{}`))
		done <- answer{out, err}
	}()
	select {
	case <-m.waiting:
	case a := <-done:
		t.Fatalf("the read answered %s, %v before the handler waited", a.out, a.err)
	case <-time.After(10 * time.Second):
		t.Fatal("the handler never started waiting")
	}
	h.clock.Advance(90 * time.Second)
	var a answer
	select {
	case a = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the read did not answer after 90 s on the clock")
	}
	if a.err != nil || string(a.out) != `{"rows":1}` {
		t.Fatalf("refreshing read = %s, %v; want one cached row", a.out, a.err)
	}
	near := func(b rfBudget) bool { return b.set && b.ahead > 5*time.Minute-time.Minute && b.ahead <= 5*time.Minute }
	if b := <-dispatched; !b.set || b.ahead <= 5*time.Minute || b.ahead > 5*time.Minute+refreshMargin {
		t.Errorf("the dispatcher waits %+v for the agent, want a little more than the agent's 5 min", b)
	}
	if b := <-m.seen; !near(b) {
		t.Errorf("the handler ran with a budget of %+v, want about 5 min", b)
	}
	direct := make(chan error, 1)
	go func() {
		_, err := h.rt.Read(ctx, operator, refRfFetch, json.RawMessage(`{}`))
		direct <- err
	}()
	if b := <-m.seen; !near(b) {
		t.Errorf("an agent read with no caller deadline ran with %+v, want about 5 min", b)
	}
	<-m.waiting
	h.clock.Advance(90 * time.Second)
	if err := <-direct; err != nil {
		t.Fatal(err)
	}
	if _, err := d.Read(ctx, operator, testHost, refRfGet, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if b := <-dispatched; b.set {
		t.Errorf("a plain read was handed a budget of %v", b.ahead)
	}
	if b := <-m.seen; b.set {
		t.Errorf("a plain read ran with a budget of %v", b.ahead)
	}
	for _, q := range []string{"core_changes", "core_plans", "core_locks"} {
		var n int
		if err := h.agentDB.Read().QueryRow("SELECT count(*) FROM " + q).Scan(&n); err != nil || n != 0 {
			t.Errorf("agent %s holds %d rows (%v), want none", q, n, err)
		}
	}
	for _, q := range []string{"core_changes", "core_plan_index"} {
		if n := h.count("SELECT count(*) FROM " + q); n != 0 {
			t.Errorf("controller %s holds %d rows, want none", q, n)
		}
	}
}
