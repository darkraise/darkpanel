package controller_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/controller/dispatch"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/baseline"
	"github.com/darkraise/darkpanel/internal/modules/baseline/controller"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/docker"
	"github.com/darkraise/darkpanel/internal/modules/hostinfo"
)

var admin = core.Principal{Actor: "user:u1", UserID: "u1", Scope: core.ScopeAdmin}

// member is a principal with one scope on single hosts.
func member(scope core.Scope, hosts ...string) core.Principal {
	p := core.Principal{Actor: "user:u2", UserID: "u2", Access: core.Access{Hosts: map[string]core.Scope{}}}
	for _, h := range hosts {
		p.Access.Hosts[h] = scope
	}
	return p
}

// rig is a controller database with the module's tables, and the agents that
// report to it.
type rig struct {
	t      *testing.T
	db     *store.DB
	clock  *coretest.FakeClock
	reg    *core.Registry
	agents *dispatch.StaticClients
	hosts  *dispatch.Hosts
}

func newRig(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(dir, "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	coreSet, err := store.CoreMigrations(store.SideController)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, db: db, clock: coretest.NewFakeClock(time.Date(2026, 12, 22, 11, 59, 30, 123456789, time.UTC)), agents: dispatch.NewStaticClients()}
	man := baseline.Module().Manifest()
	opts := store.MigrateOptions{Side: store.SideController, BinaryVersion: "test", BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: r.clock.Now()}
	res, err := store.Migrate(ctx, db, opts, coreSet, []store.MigrationSet{{Module: man.ID, FS: man.Migrations[core.SideController]}})
	if err != nil || len(res.Failed) != 0 {
		t.Fatalf("migrate: %+v, %v", res, err)
	}
	mods := []core.Module{hostinfo.Module(), docker.Module(), baseline.Module()}
	if r.reg, err = core.NewRegistry(append(mods, coreactions.Module(coreactions.Deps{Modules: mods}))...); err != nil {
		t.Fatal(err)
	}
	r.hosts = dispatch.NewHosts(dispatch.HostsConfig{DB: db, Registry: r.reg, Clients: r.agents, Clock: r.clock, Log: slog.New(slog.DiscardHandler)})
	return r
}

func (r *rig) exec(query string, args ...any) {
	r.t.Helper()
	if _, err := r.db.Writer().Exec(query, args...); err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
}

// host adds a host. Its agent has reported modules, or nothing yet without
// any.
func (r *rig) host(id, state string, modules ...string) {
	r.t.Helper()
	r.exec(`INSERT INTO core_hosts (id, name, created_at, state) VALUES (?, ?, ?, ?)`, id, "web-"+id, "2026-12-01T00:00:00.000000000Z", state)
	if len(modules) > 0 {
		r.hello(id, modules...)
	}
}

// hello connects an agent that has modules.
func (r *rig) hello(id string, modules ...string) {
	r.t.Helper()
	h := core.AgentHello{ProtocolVersion: 1, HostID: id}
	for _, m := range modules {
		h.Modules = append(h.Modules, core.ModuleStatus{ID: m, Version: 1, Available: true})
	}
	r.agents.Add(id, &coretest.FakeAgent{
		HelloFunc:            func(context.Context) (core.AgentHello, error) { return h, nil },
		SetModuleEnabledFunc: func(context.Context, string, bool) error { return nil },
	})
	if err := r.hosts.Hello(context.Background(), id); err != nil {
		r.t.Fatal(err)
	}
}

// turnOff turns a module off on a host.
func (r *rig) turnOff(id, module string) {
	r.t.Helper()
	def, ok := r.reg.Action(core.ActionRef{Name: "core.module.disable", Version: 1})
	if !ok {
		r.t.Fatal("no action core.module.disable")
	}
	raw, err := json.Marshal(coreactions.ModuleInput{HostID: id, ModuleID: module})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := def.Handler.Apply(context.Background(), r.env(admin), raw); err != nil {
		r.t.Fatal(err)
	}
}

func action(t *testing.T, name string) core.ActionDef {
	t.Helper()
	i := slices.IndexFunc(controller.Actions(), func(d core.ActionDef) bool { return d.Spec.Name == name })
	if i < 0 {
		t.Fatalf("no action %s", name)
	}
	return controller.Actions()[i]
}

func (r *rig) env(p core.Principal) core.Env {
	return core.Env{DB: r.db, Principal: p, Clock: r.clock, Agents: r.hosts, Log: slog.New(slog.DiscardHandler)}
}

// read runs the read name with in as p and decodes its answer into out.
func (r *rig) read(p core.Principal, name string, in map[string]any, out any) error {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	got, err := action(r.t, name).Handler.Read(context.Background(), r.env(p), raw)
	if err != nil {
		return err
	}
	if strings.Contains(string(got), `"checks":null`) || strings.Contains(string(got), `"hosts":null`) {
		r.t.Errorf("%s answers a list that is null: %s", name, got)
	}
	if err := json.Unmarshal(got, out); err != nil {
		r.t.Fatal(err)
	}
	return nil
}

func wantCode(t *testing.T, err error, code errcode.Code, detail string) {
	t.Helper()
	if e := errcode.From(err); err == nil || e.Code != code || e.Detail != detail {
		t.Errorf("error %v, want %s with %q", err, code, detail)
	}
}

// Both reads say why a host has no report, and when it was checked last.
func TestReportStates(t *testing.T) {
	r := newRig(t)
	r.host("a-new", "enrolled")
	r.host("b-never", "enrolled", "hostinfo", "baseline")
	r.host("c-old", "enrolled", "hostinfo")
	r.host("d-off", "enrolled", "hostinfo", "baseline")
	r.turnOff("d-off", "baseline")
	r.host("e-pending", "pending")
	r.host("f-revoked", "revoked", "baseline")
	r.host("g-checked", "enrolled", "baseline")
	r.host("h-failed", "enrolled", "baseline")
	r.host("i-offline", "enrolled", "baseline")
	// The agent was put back to a version without the module.
	r.host("j-back", "enrolled", "hostinfo", "baseline")
	r.hello("j-back", "hostinfo")
	// Another module and this one, each turned off before the agent reported
	// any, and this one turned off where the agent lacks it.
	r.host("k-new", "enrolled")
	r.turnOff("k-new", "docker")
	r.host("l-new-off", "enrolled")
	r.turnOff("l-new-off", "baseline")
	r.host("m-old-off", "enrolled", "hostinfo")
	r.turnOff("m-old-off", "baseline")
	r.exec(`INSERT INTO baseline_reports (host_id, rule_set, checked_at) VALUES ('g-checked', 1, '2026-12-22T04:12:00Z')`)
	r.exec(`INSERT INTO baseline_reports (host_id, attempt_at, attempt_code, attempt_text) VALUES
		('h-failed', '2026-12-22T04:12:00Z', 'internal', 'The host did not answer in time.')`)
	r.exec(`INSERT INTO baseline_reports (host_id, rule_set, checked_at, attempt_at, attempt_code, attempt_text) VALUES
		('d-off', 1, '2026-12-21T04:12:00Z', '2026-12-22T04:12:00Z', 'internal', 'The host did not answer in time.'),
		('f-revoked', 1, '2026-12-21T04:12:00Z', '2026-12-22T04:12:00Z', 'internal', 'The host did not answer in time.'),
		('i-offline', 1, '2026-12-21T04:12:00Z', '2026-12-22T04:12:00Z', 'host.offline', 'The host is offline.'),
		('j-back', 1, '2026-12-21T04:12:00Z', '2026-12-22T04:12:00Z', 'internal', 'The host did not answer in time.')`)

	const seen, before, last = "2026-12-22T11:59:30Z", "2026-12-21T04:12:00Z", "2026-12-22T04:12:00Z"
	late := func(nextAt string) *report.Attempt {
		return &report.Attempt{At: last, Reason: "The host did not answer in time.", NextAt: nextAt}
	}
	want := []report.Row{
		{HostID: "a-new", State: report.StateNever},
		{HostID: "b-never", State: report.StateNever, LastSeenAt: seen},
		{HostID: "c-old", State: report.StateOldAgent, LastSeenAt: seen},
		{HostID: "d-off", State: report.StateOff, LastSeenAt: seen, CheckedAt: before, Failed: late("")},
		{HostID: "e-pending", State: report.StatePending},
		{HostID: "f-revoked", State: report.StateRevoked, LastSeenAt: seen, CheckedAt: before, Failed: late("")},
		{HostID: "g-checked", State: report.StateChecked, LastSeenAt: seen, CheckedAt: last},
		{HostID: "h-failed", State: report.StateFailed, LastSeenAt: seen, Failed: late("2026-12-22T05:12:00Z")},
		{HostID: "i-offline", State: report.StateChecked, LastSeenAt: seen, CheckedAt: before,
			Failed: &report.Attempt{At: last, Reason: "The host is offline."}},
		{HostID: "j-back", State: report.StateOldAgent, LastSeenAt: seen, CheckedAt: before, Failed: late("")},
		{HostID: "k-new", State: report.StateNever},
		{HostID: "l-new-off", State: report.StateOff},
		{HostID: "m-old-off", State: report.StateOff, LastSeenAt: seen},
	}
	var list report.List
	if err := r.read(admin, "baseline.report.list", nil, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Hosts) != len(want) {
		t.Fatalf("%d hosts, want %d: %+v", len(list.Hosts), len(want), list.Hosts)
	}
	for i, w := range want {
		w.HostName = "web-" + w.HostID
		if got, want := mustJSON(t, list.Hosts[i]), mustJSON(t, w); got != want {
			t.Errorf("row %d\n%s\nwant\n%s", i, got, want)
		}
		var rep report.Report
		if err := r.read(admin, "baseline.report.get", map[string]any{"hostId": w.HostID}, &rep); err != nil {
			t.Fatalf("%s: %v", w.HostID, err)
		}
		ruleSet := 0
		if w.CheckedAt != "" {
			ruleSet = 1
		}
		if got, want := mustJSON(t, rep), mustJSON(t, report.Report{HostID: w.HostID, State: w.State, CheckedAt: w.CheckedAt, RuleSet: ruleSet,
			Failed: w.Failed, Checks: []report.Check{}}); got != want {
			t.Errorf("report of %s\n%s\nwant\n%s", w.HostID, got, want)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReportListShowsTheCallersHosts(t *testing.T) {
	r := newRig(t)
	var list report.List
	if err := r.read(admin, "baseline.report.list", nil, &list); err != nil || len(list.Hosts) != 0 {
		t.Errorf("without a host: %+v, %v", list, err)
	}
	r.host("h1", "enrolled", "baseline")
	r.host("h2", "enrolled", "baseline")
	if err := r.read(member(core.ScopeRead, "h2"), "baseline.report.list", nil, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Hosts) != 1 || list.Hosts[0].HostID != "h2" {
		t.Errorf("a viewer of h2 sees %+v, want h2 alone", list.Hosts)
	}
	wantCode(t, r.read(admin, "baseline.report.get", map[string]any{"hostId": "h3"}, &report.Report{}), errcode.NotFound, "no host h3")
}

// Asking for a check needs operate on the host and a module that is on there.
// Nothing runs the checks here, as while the controller restores a backup.
func TestCheckNowSaysWhyNot(t *testing.T) {
	r := newRig(t)
	r.host("h1", "enrolled", "baseline")
	r.host("off", "enrolled", "baseline")
	r.turnOff("off", "baseline")
	r.host("old", "enrolled", "hostinfo")
	r.host("back", "enrolled", "hostinfo", "baseline")
	r.hello("back", "hostinfo")
	r.host("pending", "pending")
	r.host("revoked", "revoked", "baseline")
	for _, c := range []struct {
		p      core.Principal
		host   string
		code   errcode.Code
		detail string
	}{
		{member(core.ScopeRead, "h1"), "h1", errcode.Forbidden, "this request needs the operate scope"},
		{member(core.ScopeOperate, "off"), "h1", errcode.Forbidden, "this request needs the operate scope"},
		{member(core.ScopeOperate, "h1"), "h1", errcode.BaselineNotRunning,
			"The controller is starting or restoring a backup. Try again in a minute."},
		{admin, "off", errcode.ModuleUnavailable, "The Security module is turned off on this host."},
		{admin, "old", errcode.ModuleUnavailable, "This host's agent is too old for the security check. Update it."},
		{admin, "back", errcode.ModuleUnavailable, "This host's agent is too old for the security check. Update it."},
		{admin, "pending", errcode.ModuleUnavailable, "This host is not enrolled yet."},
		{admin, "revoked", errcode.ModuleUnavailable, "This host is revoked. It is not checked any more."},
		{admin, "h9", errcode.NotFound, "no host h9"},
	} {
		wantCode(t, r.read(c.p, "baseline.report.check", map[string]any{"hostId": c.host}, &controller.CheckResult{}), c.code, c.detail)
	}
}

// Before the first check a host has no finding to accept or to reopen.
func TestNoFindingToDecideOn(t *testing.T) {
	r := newRig(t)
	r.host("h1", "enrolled", "baseline")
	for name, in := range map[string]map[string]any{
		"baseline.finding.accept": {"hostId": "h1", "check": "ssh.password", "reason": "behind a VPN", "fingerprint": "0123456789abcdef", "severity": "high"},
		"baseline.finding.reopen": {"hostId": "h1", "check": "ssh.password"},
	} {
		def := action(t, name)
		plan := func() error {
			raw, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			_, err = def.Handler.Plan(context.Background(), r.env(admin), raw)
			return err
		}
		wantCode(t, plan(), errcode.NotFound, "No open finding ssh.password on web-h1")
		in["hostId"] = "h9"
		wantCode(t, plan(), errcode.NotFound, "no host h9")

		keys, err := def.Spec.LockKeysFor(json.RawMessage(`{"hostId":"h1","check":"ssh.password"}`))
		if err != nil || !slices.Equal(keys, []string{"baseline:h1"}) {
			t.Errorf("%s locks %v, %v; want the findings of its host", name, keys, err)
		}
	}
}
