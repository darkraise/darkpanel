package controller_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/wireguard"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/controller"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

var (
	t0    = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	admin = core.Principal{Actor: "user:u1", UserID: "u1", Scope: core.ScopeAdmin}
)

// env is a controller whose hosts answer as the test says. The id of a host is
// its name.
type env struct {
	*testing.T
	db     *store.DB
	file   string // of the database
	clock  *coretest.FakeClock
	audit  *coretest.MemAudit
	log    bytes.Buffer
	engine *lifecycle.Engine

	mu       sync.Mutex
	sessions map[string]netip.Addr // of the hosts that are online
	hosts    map[string]*machine
	asked    []string // the hosts that were asked, in order
	plans    []order
	changes  []string // what the service changed on hosts, in order
}

// machine is what a host says.
type machine struct {
	check  mesh.HostCheck
	status mesh.HostStatus // instead of what it holds, when it has networks
	fails  error           // instead of an answer
	mute   bool            // it never answers
	kept
}

// newEnv has the controller's own host ctl, and web-1, web-2 and web-3 with a
// public address each.
func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	e := &env{T: t, file: filepath.Join(dir, "controller.db"), clock: coretest.NewFakeClock(t0), audit: &coretest.MemAudit{},
		sessions: map[string]netip.Addr{}, hosts: map[string]*machine{}}
	db, err := store.Open(t.Context(), e.file)
	if err != nil {
		t.Fatal(err)
	}
	e.db = db
	t.Cleanup(func() { _ = db.Close() })
	coreSet, err := store.CoreMigrations(store.SideController)
	if err != nil {
		t.Fatal(err)
	}
	sets := []store.MigrationSet{{Module: "wireguard", FS: wireguard.Module().Manifest().Migrations[core.SideController]}}
	opts := store.MigrateOptions{Side: store.SideController, BinaryVersion: "test", BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: t0}
	if _, err := store.Migrate(t.Context(), db, opts, coreSet, sets); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(&e.log, nil))
	reg, err := core.NewRegistry(wireguard.Module(), coreactions.Module(coreactions.Deps{}))
	if err != nil {
		t.Fatal(err)
	}
	e.engine, err = lifecycle.New(lifecycle.Config{Side: core.SideController, Registry: reg, Validator: schema.NewValidator(), Journal: e.audit, Redact: schema.Redact,
		Base: core.Env{DB: db, Sealer: coretest.Sealer{}, Clock: e.clock, Log: log}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.engine.Close)
	controller.Services(ext.Deps{DB: db, Clock: e.clock, Log: log, Audit: e.audit,
		Dispatch:  &coretest.FakeDispatcher{ReadFunc: e.answer, PlanFunc: e.hostPlan, ApplyFunc: e.hostApply},
		AgentAddr: func(host string) (netip.Addr, bool) { a, ok := e.sessions[host]; return a, ok }})
	e.host("ctl", "203.0.113.100/24", "127.0.0.1")
	e.sql(`UPDATE core_hosts SET is_local = 1 WHERE id = 'ctl'`)
	for i := range 3 {
		address := fmt.Sprintf("203.0.113.%d", i+1)
		e.host(fmt.Sprintf("web-%d", i+1), address+"/24", address)
	}
	return e
}

// host adds a host whose one interface has address, and whose agent comes from
// agent.
func (e *env) host(name, address, agent string) *machine {
	e.Helper()
	at := t0.Add(-24 * time.Hour).Format(time.RFC3339Nano)
	e.sql(`INSERT INTO core_hosts (id, name, state, created_at, enrolled_at, last_seen_at) VALUES (?1, ?1, 'enrolled', ?2, ?2, ?3)`, name, at, t0.Format(time.RFC3339Nano))
	e.sql(`INSERT INTO core_module_state (host_id, module_id, enabled, available, checked_at) VALUES (?1, 'wireguard', 1, 1, ?2), (?1, 'firewall', 1, 1, ?2)`, name, at)
	p := netip.MustParsePrefix(address)
	m := &machine{check: mesh.HostCheck{Kernel: mesh.KernelYes, Families: []string{"ipv4"}, UDPPorts: []uint16{}, Docker: mesh.DockerAbsent,
		Firewall: mesh.FirewallState{Installed: true, Active: true}, Taken: []netip.Prefix{p.Masked()}, Problems: []mesh.Problem{}, Networks: []mesh.HeldNetwork{},
		Addresses: []mesh.HostAddress{{Interface: "eth0", Address: p, MTU: 1500, Default: true}}}}
	e.hosts[name] = m
	e.sessions[name] = netip.MustParseAddr(agent)
	return m
}

// home adds a host without a public address, behind a router of its own.
func (e *env) home(name, address, router string) *machine {
	e.Helper()
	return e.host(name, address, router)
}

// answer is a host's side of a read.
func (e *env) answer(ctx context.Context, p core.Principal, host string, a core.ActionRef, input json.RawMessage) (json.RawMessage, error) {
	e.mu.Lock()
	e.asked = append(e.asked, host)
	m := e.hosts[host]
	e.mu.Unlock()
	switch {
	case p.Actor != admin.Actor && (p.Actor != service || a.Name != "wireguard.host.status"):
		return nil, fmt.Errorf("%s asks %s", p.Actor, host)
	case m.mute:
		<-ctx.Done()
		return nil, ctx.Err()
	case m.fails != nil:
		return nil, m.fails
	case a.Name == "wireguard.host.status" && m.status.Networks != nil:
		return json.Marshal(m.status)
	case a.Name == "wireguard.host.status":
		return json.Marshal(e.holds(host))
	case a.Name != "wireguard.host.check":
		return nil, errors.New("no such read")
	}
	var in mesh.HostCheckInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, err
	}
	out := m.check
	for _, taken := range out.Taken {
		if in.Range.IsValid() && taken.Overlaps(in.Range) {
			out.Problems = append(slices.Clone(out.Problems), mesh.Problem{Code: string(errcode.WireGuardRangeInUse),
				Detail: fmt.Sprintf("%s overlaps %s, which this host already uses", in.Range, taken)})
		}
	}
	return json.Marshal(out)
}

func (e *env) sql(query string, args ...any) {
	e.Helper()
	if _, err := e.db.Writer().Exec(query, args...); err != nil {
		e.Fatalf("%s: %v", query, err)
	}
}

// column is what a query answers, a line for each row.
func (e *env) column(query string, args ...any) string {
	e.Helper()
	rows, err := e.db.Read().Query(query, args...)
	if err != nil {
		e.Fatalf("%s: %v", query, err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			e.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

func ref(name string) core.ActionRef {
	if !strings.HasPrefix(name, "core.") {
		name = "wireguard." + name
	}
	return core.ActionRef{Name: name, Version: 1}
}

func (e *env) plan(name string, in any) (core.PlanView, error) {
	e.Helper()
	return e.planFrom(e.Context(), name, in)
}

func (e *env) planFrom(ctx context.Context, name string, in any) (core.PlanView, error) {
	e.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		e.Fatal(err)
	}
	return e.engine.Plan(ctx, admin, ref(name), raw, core.PlanOptions{})
}

func (e *env) apply(p core.PlanView) (core.ChangeView, error) {
	return e.engine.Apply(e.Context(), admin, p.PlanID, core.ApplyOptions{Confirmation: p.Confirmation})
}

// planned is a plan that has to succeed.
func (e *env) planned(name string, in any) core.PlanView {
	e.Helper()
	p, err := e.plan(name, in)
	if err != nil {
		e.Fatalf("plan %s: %v %+v", name, err, errcode.From(err).Fields)
	}
	return p
}

// run is a change that has to succeed.
func (e *env) run(name string, in any) core.ChangeView {
	e.Helper()
	v, err := e.apply(e.planned(name, in))
	if err != nil || v.State != core.StateCompleted {
		e.Fatalf("apply %s: %v, state %s, error %+v", name, err, v.State, v.Error)
	}
	return v
}

// create makes the network office of hosts, each with the address it proposes.
func (e *env) create(hosts ...string) {
	e.Helper()
	e.run("network.create", office(hosts...))
}

func office(hosts ...string) mesh.NetworkCreateInput {
	in := mesh.NetworkCreateInput{Name: "office", Range: "10.83.7.0/24"}
	for _, h := range hosts {
		in.Hosts = append(in.Hosts, mesh.HostChoice{HostID: h})
	}
	return in
}

// settle lets the hosts of the network office be as wanted, and answer now what
// change makes of what they say.
func (e *env) settle(change func(host string, o *controller.Observation)) {
	e.Helper()
	err := controller.Settle(e.Context(), e.db, "office", e.clock.Now(), func(host string) controller.Observation {
		c := e.hosts[host].check
		o := controller.Observation{Addresses: c.Addresses, Families: c.Families, Docker: c.Docker, Firewall: c.Firewall}
		if change != nil {
			change(host, &o)
		}
		return o
	})
	if err != nil {
		e.Fatal(err)
	}
}

func get[Out any](e *env, name string, in any) (out Out) {
	e.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		e.Fatal(err)
	}
	answer, err := e.engine.Read(e.Context(), admin, ref(name), raw)
	if err == nil {
		err = json.Unmarshal(answer, &out)
	}
	if err != nil {
		e.Fatalf("%s: %v", name, err)
	}
	return out
}

func (e *env) office() mesh.NetworkDetails {
	e.Helper()
	return get[mesh.NetworkDetails](e, "network.get", mesh.NetworkGetInput{Network: "office"})
}

// member is the host in the network office.
func (e *env) member(host string) mesh.Member {
	e.Helper()
	for _, m := range e.office().Members {
		if m.Host == host {
			return m
		}
	}
	e.Fatalf("%s is not in the network", host)
	return mesh.Member{}
}

// device is the one in the network office.
func (e *env) device(name string) mesh.Device {
	e.Helper()
	for _, d := range e.office().Devices {
		if d.Name == name {
			return d
		}
	}
	e.Fatalf("there is no device %s", name)
	return mesh.Device{}
}

// lines are those of a plan, each after its sign.
func lines(p core.PlanView) []string {
	out := make([]string, len(p.Diff))
	for i, l := range p.Diff {
		out[i] = l.Op + " " + l.Text
	}
	return out
}

// says reports lines that a plan lacks, or has although it must not: those that
// begin with "not: ".
func (e *env) says(p core.PlanView, want ...string) {
	e.Helper()
	got := lines(p)
	for _, w := range want {
		unwanted, not := strings.CutPrefix(w, "not: ")
		if slices.Contains(got, unwanted) == not {
			e.Errorf("the plan says\n%s\nwant %q", strings.Join(got, "\n"), w)
		}
	}
}

// refused wants err to have the code, and at each path the text that follows it.
func (e *env) refused(err error, code errcode.Code, want ...string) {
	e.Helper()
	got := errcode.From(err)
	var fields []string
	for _, f := range got.Fields {
		fields = append(fields, f.Path+" "+f.Message)
	}
	if len(fields) == 0 && got.Detail != "" {
		fields = []string{got.Detail}
	}
	if err == nil || got.Code != code || !slices.Equal(fields, want) {
		e.Errorf("answered %v with %q, want %s with %q", err, fields, code, want)
	}
}

// undo undoes a change and waits for its end.
func (e *env) undo(v core.ChangeView) core.ChangeView {
	e.Helper()
	if _, err := e.engine.Undo(e.Context(), admin, v.ID, nil); err != nil {
		e.Fatalf("undo: %v", err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		v, err := e.engine.Change(e.Context(), v.ID)
		switch {
		case err != nil:
			e.Fatal(err)
		case v.State != core.StateUndoing:
			return v
		case time.Now().After(deadline):
			e.Fatal("the undo does not end")
		}
	}
}
