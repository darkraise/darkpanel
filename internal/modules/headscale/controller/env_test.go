package controller_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/derp"
	"github.com/darkraise/darkpanel/internal/modules/headscale"
	"github.com/darkraise/darkpanel/internal/modules/headscale/controller"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/npm"
	"github.com/darkraise/darkpanel/internal/modules/tailscale"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
)

const (
	domain = "hs.example.com"
	origin = "https://" + domain
	key    = "mkey:84"

	status = "headscale.server.status"
	nodes  = "headscale.node.list"
	node   = "tailscale.status"
	check  = "tailscale.control.check"
	npmIs  = "npm.instance.status"
	hosted = "npm.proxyhost.list"
	certs  = "npm.certificate.list"
	relay  = "derp.server.status"
)

var (
	t0      = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	admin   = core.Principal{Actor: "user:u1", UserID: "u1", Scope: core.ScopeAdmin}
	watcher = core.Principal{Actor: "system:headscale.servers", Scope: core.ScopeAdmin}
)

// env is a controller with its own host ctl and the hosts web-1 to web-3, all enrolled and online. The id of a host is
// its name with an h- before it, so that a text with an id in it shows.
type env struct {
	*testing.T
	db    *store.DB
	clock *coretest.FakeClock

	mu     sync.Mutex
	hosts  map[string]map[string]any // by host and what is asked: the answer, an error or a func(input) that gives one
	asked  []string
	name   control.Result // what a probe finds
	probed []string
	// renew answers the renewal of an API key; tries are the hosts that were asked for one.
	renew func() (core.ChangeView, error)
	tries []string
	log   bytes.Buffer
}

func newEnv(t *testing.T) *env {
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
	opts := store.MigrateOptions{Side: store.SideController, BinaryVersion: "test", BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: t0}
	res, err := store.Migrate(t.Context(), db, opts, coreSet,
		[]store.MigrationSet{{Module: headscale.ID, FS: headscale.Module().Manifest().Migrations[core.SideController]},
			{Module: derp.ID, FS: derp.Module().Manifest().Migrations[core.SideController]}})
	if err != nil || len(res.Failed) > 0 {
		t.Fatalf("migrate: %v, %+v", err, res.Failed)
	}
	e := &env{T: t, db: db, clock: coretest.NewFakeClock(t0), hosts: map[string]map[string]any{},
		name: control.Result{State: control.OK, Version: "0.29.9", ServerKey: key}}
	for _, host := range []string{"ctl", "web-1", "web-2", "web-3"} {
		e.host(host)
	}
	e.sql(`UPDATE core_hosts SET is_local = 1 WHERE name = 'ctl'`)
	return e
}

func (e *env) sql(query string, args ...any) {
	e.Helper()
	if _, err := e.db.Writer().Exec(query, args...); err != nil {
		e.Fatalf("%s: %v", query, err)
	}
}

// host enrols a host that runs neither a server nor Tailscale.
func (e *env) host(name string) {
	e.Helper()
	at := t0.Format(time.RFC3339Nano)
	e.sql(`INSERT INTO core_hosts (id, name, state, created_at) VALUES (?, ?, 'enrolled', ?)`, "h-"+name, name, at)
	for _, module := range []string{"headscale", "tailscale"} {
		e.sql(`INSERT INTO core_module_state (host_id, module_id, enabled, available, checked_at) VALUES (?, ?, 1, 1, ?)`, "h-"+name, module, at)
	}
	e.hosts["h-"+name] = map[string]any{
		status: wire.Status{Facts: wire.Facts{Relays: []wire.Relay{}}, PinnedImage: image("0.29.9")},
		node:   errcode.New(errcode.TailscaleUnavailable, "tailscaled does not answer on its socket"),
	}
}

// says makes host answer what is asked with an answer, an error or a func.
func (e *env) says(host, what string, answer any) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hosts["h-"+host][what] = answer
}

func (e *env) offline(host string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.hosts["h-"+host] = nil
}

// asFunc is an answer that is made when it is asked for.
func asFunc(f func() any) func(json.RawMessage) any { return func(json.RawMessage) any { return f() } }

// Agent makes e the directory of its hosts.
func (e *env) Agent(_ context.Context, id string) (core.AgentClient, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.hosts[id] == nil {
		return nil, errcode.New(errcode.HostOffline, "host "+id+" is offline")
	}
	answer := func(p core.Principal, what string, input json.RawMessage) (json.RawMessage, error) {
		e.mu.Lock()
		e.asked = append(e.asked, strings.TrimPrefix(id, "h-")+" "+what)
		v, known := e.hosts[id][what]
		e.mu.Unlock()
		if p.Actor != admin.Actor && p.Actor != watcher.Actor || p.Scope != core.ScopeAdmin {
			e.Errorf("%s was asked for %s as %+v", id, what, p)
		}
		if f, ok := v.(func(json.RawMessage) any); ok {
			v = f(input)
		}
		if err, ok := v.(error); ok {
			return nil, err
		}
		if !known {
			return nil, errcode.New(errcode.ActionUnknown, "unknown action "+what+"/v1")
		}
		return json.Marshal(v)
	}
	return &coretest.FakeAgent{
		ReadFunc: func(_ context.Context, p core.Principal, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
			return answer(p, a.Name, in)
		},
		ResourceFunc: func(_ context.Context, p core.Principal, name string) (json.RawMessage, error) {
			return answer(p, name, nil)
		},
	}, nil
}

func (e *env) with() controller.With {
	return controller.With{
		Probe: func(_ context.Context, origin string) control.Result {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.probed = append(e.probed, origin)
			return e.name
		},
		Dispatch: &coretest.FakeDispatcher{
			PlanFunc: func(_ context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, _ core.PlanOptions) (core.PlanView, error) {
				e.mu.Lock()
				defer e.mu.Unlock()
				if p.Actor != watcher.Actor || p.Scope != core.ScopeAdmin || a.String() != "headscale.apikey.renew/v1" || string(in) != "{}" {
					e.Errorf("%s with %s on %s was planned as %+v", a, in, host, p)
				}
				e.tries = append(e.tries, host)
				if e.hosts[host] == nil {
					return core.PlanView{}, errcode.New(errcode.HostOffline, "host "+host+" is offline")
				}
				return core.PlanView{PlanID: "p1"}, nil
			},
			ApplyFunc: func(_ context.Context, _ core.Principal, _ string, _ core.ActionRef, plan string, _ core.ApplyOptions) (core.ChangeView, error) {
				if plan != "p1" {
					e.Errorf("applied was the plan %s", plan)
				}
				return e.renew()
			},
		},
	}
}

func (e *env) core(p core.Principal) core.Env {
	return core.Env{Principal: p, DB: e.db, Clock: e.clock, Log: slog.New(slog.NewTextHandler(&e.log, nil)), Agents: e}
}

// engine is one with the actions of m on the environment's database.
func (e *env) engine(m core.Module) *lifecycle.Engine {
	e.Helper()
	reg, err := core.NewRegistry(m)
	if err != nil {
		e.Fatal(err)
	}
	base := e.core(admin)
	base.Sealer = coretest.Sealer{}
	eng, err := lifecycle.New(lifecycle.Config{Side: core.SideController, Registry: reg, Validator: schema.NewValidator(), Journal: &coretest.MemJournal{},
		Redact: schema.Redact, Base: base})
	if err != nil {
		e.Fatal(err)
	}
	e.Cleanup(eng.Close)
	return eng
}

func (e *env) handler(name string) core.ErasedHandler {
	e.Helper()
	for _, a := range e.with().Actions() {
		if a.Spec.Name == "headscale."+name {
			return a.Handler
		}
	}
	e.Fatalf("there is no action headscale.%s", name)
	return core.ErasedHandler{}
}

func text(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return raw
}

func read[Out any](e *env, name string, in any) (out Out) {
	e.Helper()
	raw, err := e.handler(name).Read(e.Context(), e.core(admin), text(in))
	if err != nil {
		e.Fatalf("%s: %v", name, err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		e.Fatal(err)
	}
	return out
}

func (e *env) steps(name string, in any) ([]core.Step, error) {
	e.Helper()
	steps, err := e.handler(name).Steps(e.Context(), e.core(admin), text(in))
	coretest.StepsSay(e.T, steps)
	return steps, err
}

// wantSteps compares each step with "<id> <host> <action> <input>", which ends in "at its turn" for one that is planned
// then. Each must follow the one before.
func (e *env) wantSteps(name string, in any, want ...string) {
	e.Helper()
	steps, err := e.steps(name, in)
	if err != nil {
		e.Fatalf("%s: %v", name, err)
	}
	got := make([]string, len(steps))
	for i, s := range steps {
		got[i] = fmt.Sprintf("%s %s %s %s", s.ID, s.Host, s.Action, s.Input)
		if s.DeferPlan {
			got[i] += " at its turn"
		}
		if after := s.After; i == 0 && len(after) != 0 || i > 0 && !slices.Equal(after, []string{steps[i-1].ID}) {
			e.Errorf("step %s follows %v", s.ID, after)
		}
	}
	if !slices.Equal(got, want) {
		e.Errorf("the steps are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// refused fails the test unless err is refused with code and says detail.
func (e *env) refused(what string, err error, code errcode.Code, detail string) {
	e.Helper()
	if got := errcode.From(err); err == nil || got.Code != code || got.Detail != detail {
		e.Errorf("%s: %v\nwant %s: %s", what, err, code, detail)
	}
}

func image(release string) string {
	return "ghcr.io/juanfont/headscale:" + release + "@sha256:283bc78297214ae91da36c90ac0ee71c81a98afc2d47e0f4bd1eecde049ae1c8"
}

// server is what a host says whose server runs and is published through Nginx Proxy Manager.
func server(change ...func(*wire.Status)) wire.Status {
	two, one, yes := 2, 1, true
	ends := t0.Add(80 * 24 * time.Hour)
	st := wire.Status{Facts: wire.Facts{Deployed: true, Phase: wire.PhaseReady, URL: origin, Domain: domain, BaseDomain: "tailnet.internal",
		Address: "172.31.254.242", Proxy: wire.ProxyNPM, Container: wire.ContainerRunning, Healthy: true, ServerKey: key, Version: "0.29.9", Key: wire.KeyOK,
		KeyExpires: &ends, Nodes: &two, NodesOnline: &one, CacheLine: &yes, Relays: []wire.Relay{}},
		Network: "darkpanel-headscale", Image: image("0.29.9"), PinnedImage: image("0.29.9")}
	for _, f := range change {
		f(&st)
	}
	return st
}

// publishes gives host a public Nginx Proxy Manager with these proxy hosts.
func (e *env) publishes(host string, proxies ...npm.ProxyHostView) {
	e.says(host, npmIs, npm.InstanceStatus{Deployed: true, Running: true, Public: "confirmed"})
	e.says(host, hosted, npm.ProxyHostList{Items: append([]npm.ProxyHostView{}, proxies...)})
	e.says(host, certs, npm.CertificateList{Items: []npm.CertificateView{}})
}

// proxied is the proxy host that publishes the server.
func proxied() npm.ProxyHostView {
	return npm.ProxyHostView{ID: 3, Enabled: true, Domains: []string{domain}, Websockets: true, Reserved: controller.ActionPublish}
}

// signedIn is a host's Tailscale in the network of a control server.
func signedIn(server, nodeKey string, change ...func(*tailscale.Status)) tailscale.Status {
	st := tailscale.Status{Version: "1.106.7-t0a1b2c3d4", BackendState: "Running", ControlServer: server,
		Self: &tailscale.Node{NodeKey: nodeKey, Addresses: []string{"100.64.0.5", "fd7a:115c:a1e0::5"}}}
	for _, f := range change {
		f(&st)
	}
	return st
}

// signedOut is a host's Tailscale in no network.
func signedOut(change ...func(*tailscale.Status)) tailscale.Status {
	return signedIn(tailscaleControl, "", append([]func(*tailscale.Status){func(st *tailscale.Status) { st.BackendState, st.Self = "NeedsLogin", nil }}, change...)...)
}

const tailscaleControl = "https://controlplane.tailscale.com"

// deployed records that this controller made a server of the name on host.
func (e *env) deployed(host, action, state, url string) {
	e.Helper()
	id, at := fmt.Sprintf("c-%s-%s-%s-%s", host, action, state, url), t0.Format(time.RFC3339Nano)
	e.sql(`INSERT INTO core_plans (id, host_id, action, version, input_hash, state_hash, actor, diff_json, guards_json, confirmation, created_at, expires_at)
		VALUES (?, '', ?, 1, '', '', 'user:u1', '[]', '[]', '', ?, ?)`, id, action, at, at)
	e.sql(`INSERT INTO core_changes (id, plan_id, host_id, action, version, class, compensated_by, actor, state, input_json, output_json, created_at, updated_at)
		VALUES (?, ?, '', ?, 1, 'composite', '', 'user:u1', ?, ?, ?, ?, ?)`, id, id, action, state,
		string(text(map[string]string{"hostId": "h-" + host})), string(text(wire.Deployed{URL: url})), at, at)
}

func (e *env) pass() {
	e.Helper()
	if err := e.with().Pass(e.Context(), e.core(watcher)); err != nil {
		e.Fatalf("the pass: %v", err)
	}
}

// list are the servers by the name of their host.
func (e *env) list() map[string]wire.Server {
	e.Helper()
	out := map[string]wire.Server{}
	for _, s := range read[wire.Servers](e, "server.list", wire.ServerListInput{}).Servers {
		out[s.Host] = s
	}
	return out
}

func names[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
