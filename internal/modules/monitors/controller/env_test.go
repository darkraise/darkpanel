package controller_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/metrics"
	"github.com/darkraise/darkpanel/internal/modules/monitors"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
	"github.com/darkraise/darkpanel/internal/modules/notify"
)

var t0 = time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC)

// The callers: an admin, an admin's token with less, and members of one host.
var (
	admin    = core.Principal{Actor: "user:u1", UserID: "u1", Scope: core.ScopeAdmin}
	reading  = core.Principal{Actor: "token:t1", UserID: "u1", TokenID: "t1", Access: core.Access{Fleet: true, All: core.ScopeRead}}
	viewer   = core.Principal{Actor: "user:u2", UserID: "u2", Access: core.Access{Hosts: map[string]core.Scope{"web-1": core.ScopeRead}}}
	operator = core.Principal{Actor: "user:u3", UserID: "u3", Access: core.Access{Hosts: map[string]core.Scope{"web-1": core.ScopeOperate}}}
)

type env struct {
	*testing.T
	db     *store.DB
	time   core.Clock
	clock  *coretest.FakeClock // the same, unless the test has another one
	audit  *coretest.MemAudit
	agents coretest.MapHosts // the hosts that are online
	engine *lifecycle.Engine
}

// newEnv is a controller with its own host ctl and the hosts web-1 and web-2, all enrolled, online and with the module
// on. The id of a host is its name.
func newEnv(t *testing.T) *env {
	t.Helper()
	clock := coretest.NewFakeClock(t0)
	e := newEnvAt(t, clock)
	e.clock = clock
	return e
}

func newEnvAt(t *testing.T, clock core.Clock) *env {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(t.Context(), filepath.Join(dir, "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	coreSet, err := store.CoreMigrations(store.SideController)
	if err != nil {
		t.Fatal(err)
	}
	var sets []store.MigrationSet
	for _, m := range []core.Module{notify.Module(), metrics.Module(), monitors.Module()} {
		man := m.Manifest()
		sets = append(sets, store.MigrationSet{Module: man.ID, FS: man.Migrations[core.SideController]})
	}
	opts := store.MigrateOptions{Side: store.SideController, BinaryVersion: "test", BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: t0}
	if _, err := store.Migrate(t.Context(), db, opts, coreSet, sets); err != nil {
		t.Fatal(err)
	}
	e := &env{T: t, db: db, time: clock, audit: &coretest.MemAudit{}, agents: coretest.MapHosts{}}
	for _, host := range []string{"ctl", "web-1", "web-2"} {
		e.host(host)
	}
	e.sql(`UPDATE core_hosts SET is_local = 1 WHERE id = 'ctl'`)
	e.engine = e.start(monitors.Module())
	return e
}

// start is an engine over e's database with module m.
func (e *env) start(m core.Module) *lifecycle.Engine {
	e.Helper()
	reg, err := core.NewRegistry(m)
	if err != nil {
		e.Fatal(err)
	}
	eng, err := lifecycle.New(lifecycle.Config{
		Side: core.SideController, Registry: reg, Validator: schema.NewValidator(), Journal: e.audit, Redact: schema.Redact,
		Base: core.Env{DB: e.db, Sealer: coretest.Sealer{}, Clock: e.time, Log: slog.New(slog.DiscardHandler), Agents: e.agents},
	})
	if err != nil {
		e.Fatal(err)
	}
	e.Cleanup(eng.Close)
	return eng
}

func (e *env) sql(query string, args ...any) {
	e.Helper()
	if _, err := e.db.Writer().Exec(query, args...); err != nil {
		e.Fatalf("%s: %v", query, err)
	}
}

// number is the one number a query answers.
func (e *env) number(query string, args ...any) (n int) {
	e.Helper()
	if err := e.db.Read().QueryRow(query, args...).Scan(&n); err != nil {
		e.Fatalf("%s: %v", query, err)
	}
	return n
}

func (e *env) host(name string) {
	e.Helper()
	at := t0.Format(time.RFC3339Nano)
	e.sql(`INSERT INTO core_hosts (id, name, state, created_at) VALUES (?, ?, 'enrolled', ?)`, name, name, at)
	e.sql(`INSERT INTO core_module_state (host_id, module_id, enabled, available, checked_at) VALUES (?, 'monitors', 1, 1, ?)`, name, at)
	e.agents[name] = &coretest.FakeAgent{}
}

// channel adds a notification channel that takes every event, or only those of the hosts of group.
func (e *env) channel(name, group string) {
	e.Helper()
	groups := "[]"
	if group != "" {
		groups = `["` + group + `"]`
	}
	e.sql(`INSERT INTO notify_channels (id, kind, name, config_json, secret_ct, min_severity, kinds_json, group_ids_json, enabled, created_at)
		VALUES (?, 'ntfy', ?, '{}', x'00', 'info', '[]', ?, 1, ?)`, name, name, groups, t0.Format("2006-01-02T15:04:05.000000000Z"))
}

func ref(name string) core.ActionRef { return core.ActionRef{Name: "monitors." + name, Version: 1} }

func (e *env) plan(name string, in any) (core.PlanView, error) {
	e.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		e.Fatal(err)
	}
	return e.engine.Plan(e.Context(), admin, ref(name), raw, core.PlanOptions{})
}

func (e *env) apply(p core.PlanView) (core.ChangeView, error) {
	return e.engine.Apply(e.Context(), admin, p.PlanID, core.ApplyOptions{Confirmation: p.Confirmation})
}

// run plans and applies a change that has to succeed and answers it with the monitors it names, by name.
func (e *env) run(name string, in any) (core.ChangeView, map[string]string) {
	e.Helper()
	p, err := e.plan(name, in)
	if err != nil {
		e.Fatalf("plan %s: %v %+v", name, err, errcode.From(err).Fields)
	}
	v, err := e.apply(p)
	if err != nil || v.State != core.StateCompleted {
		e.Fatalf("apply %s: %v, state %s, error %+v", name, err, v.State, v.Error)
	}
	var out struct {
		controller.Named
		controller.NamedList
	}
	if err := json.Unmarshal(v.Output, &out); err != nil {
		e.Fatal(err)
	}
	ids := map[string]string{}
	for _, m := range append(out.Monitors, out.Named) {
		if m.ID != "" {
			ids[m.Name] = m.ID
		}
	}
	return v, ids
}

// add creates a monitor and answers its id.
func (e *env) add(d controller.Definition) string {
	e.Helper()
	_, ids := e.run("monitor.create", d)
	return ids[d.Name]
}

func website(name string) controller.Definition {
	return controller.Definition{Name: name, Kind: "http", Target: "https://" + name + ".example.com/health?key=t0ken"}
}

// lines are a plan's lines, each after its sign.
func lines(p core.PlanView) []string {
	out := make([]string, len(p.Diff))
	for i, l := range p.Diff {
		out[i] = l.Op + " " + l.Text
	}
	return out
}

func (e *env) wantLines(p core.PlanView, want ...string) {
	e.Helper()
	if got := lines(p); !slices.Equal(got, want) {
		e.Errorf("the plan says\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// undo undoes a change and answers how it ended.
func (e *env) undo(id string) core.ChangeView {
	e.Helper()
	if _, err := e.engine.Undo(e.Context(), admin, id, nil); err != nil {
		e.Fatalf("undo: %v", err)
	}
	return e.settled(e.engine, id)
}

// settled waits until eng is done with a change.
func (e *env) settled(eng *lifecycle.Engine, id string) core.ChangeView {
	e.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		v, err := eng.Change(e.Context(), id)
		switch {
		case err != nil:
			e.Fatal(err)
		case v.State != core.StateUndoing && v.State != core.StateApplying:
			return v
		case time.Now().After(deadline):
			e.Fatalf("change %s is still %s", id, v.State)
		}
	}
}

// refusedUndo wants the undo of a change to be refused with text, before it takes a lock or changes a state.
func (e *env) refusedUndo(id, text string) {
	e.Helper()
	_, err := e.engine.Undo(e.Context(), admin, id, nil)
	e.wantErr(err, errcode.MonitorsUndoRefused, text)
	if v, err := e.engine.Change(e.Context(), id); err != nil || v.State != core.StateCompleted {
		e.Errorf("after a refused undo the change is %s (%v), want completed", v.State, err)
	}
	if n := e.number(`SELECT count(*) FROM core_locks`); n != 0 {
		e.Errorf("a refused undo holds %d locks", n)
	}
}

func (e *env) wantErr(err error, code errcode.Code, text string) {
	e.Helper()
	if got := errcode.From(err); err == nil || got.Code != code || got.Detail != text {
		e.Errorf("answered %v, want %s: %s", err, code, text)
	}
}

// wantFields wants err to refuse the input with exactly these field errors, each "<path>: <message>".
func (e *env) wantFields(err error, want ...string) {
	e.Helper()
	var got []string
	for _, f := range errcode.From(err).Fields {
		got = append(got, f.Path+": "+f.Message)
	}
	slices.Sort(got)
	slices.Sort(want)
	if err == nil || errcode.From(err).Code != errcode.InvalidInput || !slices.Equal(got, want) {
		e.Errorf("refused %v with\n%s\nwant\n%s", err, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// reveals lets answer play the hosts that a person tests from.
func (e *env) reveals(answer func(p core.Principal, host string, in check.RunInput) (check.RunOutput, error)) {
	controller.Services(ext.Deps{Dispatch: &coretest.FakeDispatcher{ReadInternalFunc: func(_ context.Context, p core.Principal, host string, a core.ActionRef, input json.RawMessage) (json.RawMessage, error) {
		var in check.RunInput
		if err := json.Unmarshal(input, &in); err != nil || a != ref("check.try") {
			e.Errorf("%s was asked for %s with %s", host, a, input)
		}
		out, err := answer(p, host, in)
		if err != nil {
			return nil, err
		}
		return json.Marshal(out)
	}}})
}

// read runs a read as p.
func (e *env) read(p core.Principal, name string, in any) (json.RawMessage, error) {
	e.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		e.Fatal(err)
	}
	return e.engine.Read(context.Background(), p, ref(name), raw)
}

// get is read for an answer that has to come.
func get[Out any](e *env, p core.Principal, name string, in any) (out Out) {
	e.Helper()
	raw, err := e.read(p, name, in)
	if err != nil {
		e.Fatalf("%s as %s: %v", name, p.Actor, err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		e.Fatal(err)
	}
	return out
}

func (e *env) list(p core.Principal) controller.MonitorList {
	e.Helper()
	return get[controller.MonitorList](e, p, "monitor.list", controller.NoInput{})
}

func (e *env) details(p core.Principal, id string) controller.MonitorDetails {
	e.Helper()
	return get[controller.MonitorDetails](e, p, "monitor.get", controller.IDInput{ID: id})
}

func short(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%+v", v)
	}
	return string(b)
}
