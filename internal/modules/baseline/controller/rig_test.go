package controller_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/controller/dispatch"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/baseline"
	"github.com/darkraise/darkpanel/internal/modules/baseline/controller"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
	"github.com/darkraise/darkpanel/internal/modules/docker"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
	"github.com/darkraise/darkpanel/internal/modules/hostinfo"
	"github.com/darkraise/darkpanel/internal/modules/notify"
	"github.com/darkraise/darkpanel/internal/modules/users"
)

const day = 24 * time.Hour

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
	clock  core.Clock
	fake   *coretest.FakeClock // the same, where the test moves it
	reg    *core.Registry
	agents *dispatch.StaticClients
	hosts  *dispatch.Hosts
	engine *lifecycle.Engine
	notes  core.Notifier
	log    bytes.Buffer // of the service

	mu     sync.Mutex
	worlds map[string]*world
	calls  []*call
}

func newRig(t *testing.T) *rig {
	t.Helper()
	clock := coretest.NewFakeClock(time.Date(2026, 12, 22, 11, 59, 30, 123456789, time.UTC))
	r := newRigAt(t, clock)
	r.fake = clock
	return r
}

func newRigAt(t *testing.T, clock core.Clock) *rig {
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
	r := &rig{t: t, db: db, clock: clock, agents: dispatch.NewStaticClients(), worlds: map[string]*world{}}
	mods := []core.Module{hostinfo.Module(), docker.Module(), users.Module(), notify.Module(), baseline.Module()}
	var sets []store.MigrationSet
	for _, m := range mods {
		if man := m.Manifest(); man.Migrations[core.SideController] != nil {
			sets = append(sets, store.MigrationSet{Module: man.ID, FS: man.Migrations[core.SideController]})
		}
	}
	opts := store.MigrateOptions{Side: store.SideController, BinaryVersion: "test", BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: clock.Now()}
	if res, err := store.Migrate(ctx, db, opts, coreSet, sets); err != nil || len(res.Failed) != 0 {
		t.Fatalf("migrate: %+v, %v", res, err)
	}
	if r.reg, err = core.NewRegistry(append(mods, coreactions.Module(coreactions.Deps{Modules: mods}))...); err != nil {
		t.Fatal(err)
	}
	r.hosts = dispatch.NewHosts(dispatch.HostsConfig{DB: db, Registry: r.reg, Clients: r.agents, Clock: clock, Log: slog.New(slog.DiscardHandler)})
	r.engine, err = lifecycle.New(lifecycle.Config{Side: core.SideController, Registry: r.reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{},
		Redact: schema.Redact, Base: core.Env{DB: db, Sealer: coretest.Sealer{}, Clock: clock, Log: slog.New(slog.DiscardHandler), Agents: r.hosts}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.engine.Close)
	r.notes = notify.Module().(ext.NotifierProvider).Notifier(ext.Deps{Clock: clock})
	r.exec(`INSERT INTO core_users (id, username, role, state, password_hash, totp_secret_ct, created_at, updated_at) VALUES ('u1', 'mia', 'admin', 'active', '', x'', '', '')`)
	return r
}

func (r *rig) exec(query string, args ...any) {
	r.t.Helper()
	if _, err := r.db.Writer().Exec(query, args...); err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
}

// number is the one number a query answers.
func (r *rig) number(query string, args ...any) (n int) {
	r.t.Helper()
	if err := r.db.Read().QueryRow(query, args...).Scan(&n); err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	return n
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
		PreflightFunc: func(_ context.Context, id string) (core.ModuleStatus, error) {
			return core.ModuleStatus{ID: id, Version: 1, Available: true}, nil
		},
	})
	if err := r.hosts.Hello(context.Background(), id); err != nil {
		r.t.Fatal(err)
	}
}

// turn turns a module on or off on a host.
func (r *rig) turn(id, module, verb string) {
	r.t.Helper()
	def, ok := r.reg.Action(core.ActionRef{Name: "core.module." + verb, Version: 1})
	if !ok {
		r.t.Fatal("no action core.module." + verb)
	}
	raw, err := json.Marshal(coreactions.ModuleInput{HostID: id, ModuleID: module})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := def.Handler.Apply(context.Background(), r.env(admin), raw); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) turnOff(id, module string) {
	r.t.Helper()
	r.turn(id, module, "disable")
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
	for _, list := range []string{"checks", "hosts", "findings", "commands"} {
		if strings.Contains(string(got), `"`+list+`":null`) {
			r.t.Errorf("%s answers a list that is null: %s", name, got)
		}
	}
	if err := json.Unmarshal(got, out); err != nil {
		r.t.Fatal(err)
	}
	return nil
}

// report is the report of a host as p reads it.
func (r *rig) report(p core.Principal, host string) (out report.Report) {
	r.t.Helper()
	if err := r.read(p, "baseline.report.get", map[string]any{"hostId": host}, &out); err != nil {
		r.t.Fatal(err)
	}
	return out
}

// outcome is what one check of a host came to.
func (r *rig) outcome(host, check string) report.Check {
	r.t.Helper()
	for _, c := range r.report(admin, host).Checks {
		if c.ID == check {
			return c
		}
	}
	r.t.Fatalf("the report of %s has no check %s", host, check)
	return report.Check{}
}

// only is the one finding of a check of a host.
func (r *rig) only(host, check string) report.Finding {
	r.t.Helper()
	c := r.outcome(host, check)
	if len(c.Findings) != 1 {
		r.t.Fatalf("%s of %s has %d findings, want 1: %+v", check, host, len(c.Findings), c)
	}
	return c.Findings[0]
}

func wantCode(t *testing.T, err error, code errcode.Code, detail string) {
	t.Helper()
	if e := errcode.From(err); err == nil || e.Code != code || e.Detail != detail {
		t.Errorf("error %v, want %s with %q", err, code, detail)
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

// world is a host as its agent finds it. The times of its package lists and of
// its automatic updates follow the clock, unless it is stale.
type world struct {
	offline, stale bool
	fails          map[string]error // the reads that fail, by name
	takes          time.Duration    // how long reading the facts takes

	facts    facts.Facts
	exposure firewall.ExposureView
	updates  rules.Updates
	auto     rules.AutoUpdates
	reboot   rules.Reboot
	fail2ban rules.Fail2ban
}

// call is a read that reached a host.
type call struct {
	host, read string
	by         core.Principal
	input      string
	limit      time.Duration
	at, end    time.Time // end is zero while it is on its way
}

// world adds a host whose checks find nothing: a fresh Debian 13 as it was
// recorded, behind a firewall that refuses redirects, and with automatic
// updates.
func (r *rig) world(id string) {
	r.t.Helper()
	raw, err := fs.ReadFile(os.DirFS("../rules/testdata/fresh"), "debian-13.json")
	if err != nil {
		r.t.Fatal(err)
	}
	var recorded struct {
		Facts    facts.Facts           `json:"baseline.host.facts"`
		Exposure firewall.ExposureView `json:"firewall.exposure"`
		Updates  rules.Updates         `json:"system.updates"`
		Reboot   rules.Reboot          `json:"system.reboot"`
		Fail2ban rules.Fail2ban        `json:"fail2ban.status.get"`
	}
	if err := json.Unmarshal(raw, &recorded); err != nil {
		r.t.Fatal(err)
	}
	w := &world{fails: map[string]error{}, facts: recorded.Facts, exposure: recorded.Exposure, updates: recorded.Updates, reboot: recorded.Reboot,
		fail2ban: recorded.Fail2ban, auto: rules.AutoUpdates{Installed: true, Enabled: true, Timers: true, IntervalDays: 1}}
	w.firewall("on", "refused", "refused")
	refused := "0"
	for i, s := range w.facts.Sysctls {
		if strings.HasSuffix(s.Key, "/accept_redirects") {
			w.facts.Sysctls[i].Value = &refused
		}
	}
	r.host(id, core.HostEnrolled, "hostinfo", "docker", "baseline")
	r.mu.Lock()
	defer r.mu.Unlock()
	r.worlds[id] = w
}

// change changes what the agent of a host finds from now on.
func (r *rig) change(host string, changes ...func(w *world)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range changes {
		c(r.worlds[host])
	}
}

// answer is what a host answers a read.
func (r *rig) answer(ctx context.Context, p core.Principal, host, read, input string) (json.RawMessage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.clock.Now()
	c := &call{host: host, read: read, by: p, input: input, at: now}
	if end, ok := ctx.Deadline(); ok {
		c.limit = time.Until(end)
	}
	r.calls = append(r.calls, c)
	defer func() { c.end = r.clock.Now() }()
	w, offline := r.worlds[host], errcode.New(errcode.HostOffline, "host "+host+" is offline")
	if w == nil || w.offline {
		return nil, offline
	}
	if err := w.fails[read]; err != nil {
		return nil, err
	}
	if read == facts.Ref().Name && w.takes > 0 {
		took := time.NewTimer(w.takes)
		r.mu.Unlock()
		var err error
		select {
		case <-took.C:
		case <-ctx.Done():
			err = fmt.Errorf("api: POST actions/%s: %w", read, ctx.Err())
		}
		r.mu.Lock()
		if err != nil {
			return nil, err
		}
		if w.offline {
			return nil, offline
		}
	}
	if !w.stale {
		for _, at := range []**string{&w.updates.RefreshedAt, &w.updates.SecurityArchiveAt, &w.auto.LastRunAt} {
			hourAgo := now.Add(-time.Hour).UTC().Format(time.RFC3339)
			*at = &hourAgo
		}
	}
	switch read {
	case facts.Ref().Name:
		return w.answered()
	case "firewall.exposure":
		return json.Marshal(w.exposure)
	case "system.updates":
		return json.Marshal(w.updates)
	case "system.autoupdates":
		return json.Marshal(w.auto)
	case "system.reboot":
		return json.Marshal(w.reboot)
	case "fail2ban.status.get":
		return json.Marshal(w.fail2ban)
	}
	return nil, errcode.New(errcode.NotFound, "no read "+read)
}

// answered are the facts as an agent sends them: with nothing in a part that
// it could not read.
func (w *world) answered() (json.RawMessage, error) {
	raw, err := json.Marshal(w.facts)
	if err != nil {
		return nil, err
	}
	var parts map[string]json.RawMessage
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, err
	}
	for _, g := range w.facts.Failed {
		if !g.Partly {
			parts[g.Part] = json.RawMessage("null")
		}
	}
	return json.Marshal(parts)
}

// deps is what the assembly gives the service.
func (r *rig) deps() ext.Deps {
	d := &coretest.FakeDispatcher{
		ReadFunc: func(ctx context.Context, p core.Principal, host string, a core.ActionRef, input json.RawMessage) (json.RawMessage, error) {
			return r.answer(ctx, p, host, a.Name, string(input))
		},
		ResourceFunc: func(ctx context.Context, p core.Principal, host, name string) (json.RawMessage, error) {
			return r.answer(ctx, p, host, name, "")
		},
	}
	return ext.Deps{DB: r.db, Clock: r.clock, Log: slog.New(slog.NewTextHandler(&r.log, nil)), Dispatch: d, Resources: d, Notifier: r.notes}
}

// check checks a host now, by hand as it were, and wants it to succeed.
func (r *rig) check(host string) {
	r.t.Helper()
	if why, err := controller.Check(context.Background(), r.deps(), host); err != nil {
		r.t.Fatalf("the check of %s failed: %v, %q", host, err, why)
	}
}

// message is a notification: its severity and its two texts.
type message struct{ host, severity, title, body string }

// messages are all that were sent about a host, or about any with "".
func (r *rig) messages(host string) []message {
	r.t.Helper()
	rows, err := r.db.Read().Query(`SELECT host_id, severity, title, body FROM notify_events WHERE kind = 'baseline.new_findings' AND (host_id = ?1 OR ?1 = '') ORDER BY id`, host)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []message
	for rows.Next() {
		var m message
		if err := rows.Scan(&m.host, &m.severity, &m.title, &m.body); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// titles are those of the messages about a host.
func (r *rig) titles(host string) []string {
	r.t.Helper()
	var out []string
	for _, m := range r.messages(host) {
		out = append(out, m.title)
	}
	return out
}

// What can be wrong with a host.

// firewall sets what UFW is like, and what happens to a stranger at a port
// that no rule names.
func (w *world) firewall(ufw, in, forward string) {
	origin := "policy"
	if in == "refused" {
		origin = "ufw"
	}
	w.exposure.UFW = ufw
	w.exposure.Defaults = []exposure.Default{{Family: "v4", In: in, Forward: forward}, {Family: "v6", In: "unreachable", Forward: "refused"}}
	for _, row := range w.exposure.Rows {
		if row.Port == 22 && row.Family == "v4" {
			row.Classes[0].Origin = origin
		}
	}
}

// listens opens a TCP port at every address, to strangers or not.
func (w *world) listens(port uint16, process, stranger, origin string) {
	w.exposure.Rows = append(w.exposure.Rows, firewall.ExposureRow{Proto: "tcp", Addr: "0.0.0.0", Port: port, Family: "v4", Process: process,
		Classes: []exposure.Verdict{{Class: "internet", Stranger: stranger, Origin: origin}}})
	w.facts.Listeners = append(w.facts.Listeners, facts.Listener{Proto: "tcp", Addr: "0.0.0.0", Port: int(port), Process: process})
}

func (w *world) closes(port uint16) {
	w.exposure.Rows = slices.DeleteFunc(w.exposure.Rows, func(r firewall.ExposureRow) bool { return r.Port == port })
	w.facts.Listeners = slices.DeleteFunc(w.facts.Listeners, func(l facts.Listener) bool { return l.Port == int(port) })
}

// redis opens a port at which everybody gets in without a login: critical.
func redis(w *world) { w.listens(6379, "redis-server", "open", "ufw") }

// account adds an account; toor has the rights of root: critical.
func (w *world) account(a facts.Account) {
	a.Login, a.Groups = true, []string{a.Name}
	w.facts.Accounts = append(w.facts.Accounts, a)
}

func (w *world) without(name string) {
	w.facts.Accounts = slices.DeleteFunc(w.facts.Accounts, func(a facts.Account) bool { return a.Name == name })
}

func toor(w *world)   { w.account(facts.Account{Name: "toor", Password: "locked"}) }
func noToor(w *world) { w.without("toor") }

// outdated gives an account a password in an old form: medium.
func outdated(name string) func(*world) {
	return func(w *world) {
		w.account(facts.Account{Name: name, UID: 1000 + len(w.facts.Accounts), Password: "set", Scheme: "md5"})
	}
}

// unlocked is an account without a password: high.
func unlocked(name string) func(*world) {
	return func(w *world) {
		w.account(facts.Account{Name: name, UID: 1000 + len(w.facts.Accounts), Password: "none"})
	}
}

// runs starts a container with the rights of the host: high.
func runs(name string) func(*world) {
	return func(w *world) {
		w.exposure.DockerUnavailable = ""
		if w.facts.Docker == nil || !w.facts.Docker.Present {
			w.facts.Docker = &facts.Docker{Present: true, Warned: []string{}}
		}
		w.facts.Docker.Containers = append(w.facts.Docker.Containers, facts.Container{Name: name, Image: name, Root: true, Privileged: true})
	}
}

// sharesProcesses gives a container one more right of the host.
func sharesProcesses(name string) func(*world) {
	return func(w *world) {
		for i := range w.facts.Docker.Containers {
			if c := &w.facts.Docker.Containers[i]; c.Name == name {
				c.HostPID = true
			}
		}
	}
}

func stops(name string) func(*world) {
	return func(w *world) {
		w.facts.Docker.Containers = slices.DeleteFunc(w.facts.Docker.Containers, func(c facts.Container) bool { return c.Name == name })
	}
}

// waits lets security updates wait, in place of those that did.
func waits(names ...string) func(*world) {
	return func(w *world) {
		w.updates.Upgradable = nil
		for _, name := range names {
			w.updates.Upgradable = append(w.updates.Upgradable, rules.Upgradable{Name: name, From: "1.0", Origin: "Debian-Security:13/stable-security", Security: true})
		}
	}
}

// loses takes a part of the facts away, and finds gives it back.
func loses(part string) func(*world) {
	return func(w *world) {
		w.facts.Failed = append(w.facts.Failed, facts.Gap{Part: part, Reason: facts.ReasonLate})
	}
}

func finds(part string) func(*world) {
	return func(w *world) {
		w.facts.Failed = slices.DeleteFunc(w.facts.Failed, func(g facts.Gap) bool { return g.Part == part })
	}
}

// fails lets a read of the host fail, or succeed again with nil.
func fails(read string, err error) func(*world) {
	return func(w *world) { w.fails[read] = err }
}

// plan plans a decision on a finding as p.
func (r *rig) plan(p core.Principal, name string, in any) (core.PlanView, error) {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.engine.Plan(context.Background(), p, core.ActionRef{Name: name, Version: 1}, raw, core.PlanOptions{})
}

// decide plans and applies a decision that has to succeed.
func (r *rig) decide(name string, in any) (out controller.Decision) {
	r.t.Helper()
	p, err := r.plan(admin, name, in)
	if err != nil {
		r.t.Fatalf("plan %s: %v, %+v", name, err, errcode.From(err).Fields)
	}
	v, err := r.engine.Apply(context.Background(), admin, p.PlanID, core.ApplyOptions{})
	if err != nil || v.State != core.StateCompleted {
		r.t.Fatalf("apply %s: %v, state %s, %+v", name, err, v.State, v.Error)
	}
	if err := json.Unmarshal(v.Output, &out); err != nil {
		r.t.Fatal(err)
	}
	return out
}

// shown is the input that accepts a finding as the report shows it.
func (r *rig) shown(host, check, object string) controller.AcceptInput {
	r.t.Helper()
	for _, f := range r.outcome(host, check).Findings {
		if f.Object == object {
			return controller.AcceptInput{FindingInput: controller.FindingInput{HostID: host, Check: check, Object: object},
				Reason: "It is fine here", Fingerprint: f.Fingerprint, Severity: f.Severity}
		}
	}
	r.t.Fatalf("%s of %s has no finding %q", check, host, object)
	return controller.AcceptInput{}
}

// accept accepts a finding as the report shows it. more changes the input.
func (r *rig) accept(host, check, object string, more func(in *controller.AcceptInput)) controller.Decision {
	r.t.Helper()
	in := r.shown(host, check, object)
	if more != nil {
		more(&in)
	}
	return r.decide("baseline.finding.accept", in)
}

// accepted is the acceptance of the one finding of a check.
func (r *rig) accepted(host, check string) *report.Acceptance {
	r.t.Helper()
	return r.only(host, check).Acceptance
}
