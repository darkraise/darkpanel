package headscale

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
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
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/npm"
	"github.com/darkraise/darkpanel/internal/modules/tailscale"
)

// things are what the changes of other modules made on the hosts, such as "h1 certificate".
type things struct {
	mu    sync.Mutex
	there []string
	fail  map[string]error // by action
}

func (w *things) refuses(action string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.fail[action]
}

func (w *things) set(thing string, there bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.there = slices.DeleteFunc(w.there, func(s string) bool { return s == thing })
	if there {
		w.there = append(w.there, thing)
	}
}

func (w *things) all() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.there)
}

// maker stands for a compensable action of another module: it makes one thing, which its undo takes away.
type maker[In, Out any] struct {
	w      *things
	action string
	thing  string
	made   func(there bool) // beside the thing itself
	out    func(In) Out
}

func (m maker[In, Out]) resource() string {
	return strings.Join(strings.Split(m.action, ".")[:2], ".") + ":" + m.thing
}

func (m maker[In, Out]) Plan(context.Context, core.Env, In) (core.PlanOutcome, error) {
	return core.PlanOutcome{Diff: []core.DiffLine{{Op: "+", Text: m.thing}}, StateHash: m.thing}, nil
}

func (m maker[In, Out]) Apply(ctx context.Context, env core.Env, in In) (out Out, err error) {
	seq, err := env.Effects.Intend(ctx, core.Effect{Kind: core.EffectCreate, Resource: strings.Replace(m.resource(), ":", ":?", 1),
		Recovery: &core.RecoveryID{Kind: "name", Value: m.thing}, Local: true, InverseLocal: true, Before: absent()}, nil)
	if err != nil {
		return out, err
	}
	if err := m.w.refuses(m.action); err != nil {
		return out, errors.Join(core.Definite(err), env.Effects.Skipped(ctx, seq))
	}
	m.set(env, true)
	return m.out(in), env.Effects.Made(ctx, seq, m.resource(), core.StateDoc{State: json.RawMessage(`{}`)})
}

func (m maker[In, Out]) set(env core.Env, there bool) {
	m.w.set(env.HostID+" "+m.thing, there)
	if m.made != nil {
		m.made(there)
	}
}

func (m maker[In, Out]) Verify(context.Context, core.Env, In, Out) error { return nil }

func (m maker[In, Out]) Observe(_ context.Context, env core.Env, _ core.Effect) (core.Observation, error) {
	if !slices.Contains(m.w.all(), env.HostID+" "+m.thing) {
		return core.Observation{Current: absent()}, nil
	}
	return core.Observation{Current: core.StateDoc{State: json.RawMessage(`{}`)}, Resource: m.resource(), Matches: 1, Exclusive: true}, nil
}

func (m maker[In, Out]) Inverse(_ context.Context, env core.Env, _ core.Effect) (core.InverseResult, error) {
	m.set(env, false)
	return core.InverseResult{}, nil
}

// makes is an action of module of as it is declared, which makes thing instead of what it does on a host.
func makes[In, Out any](of core.Module, action string, m maker[In, Out]) core.ActionDef {
	spec := declared(of, action).Spec
	spec.Task, spec.Available, m.action = false, nil, action
	return core.DefineMutating[In, Out](spec, m)
}

func declared(m core.Module, action string) core.ActionDef {
	for _, a := range m.Manifest().Actions {
		if a.Spec.Name == action && a.Spec.Version == 1 {
			return a
		}
	}
	panic("no action " + action)
}

// acting is a module of a test.
type acting struct {
	id      string
	actions []core.ActionDef
}

func (a acting) Manifest() core.Manifest {
	return core.Manifest{ID: a.id, Version: 1, Actions: a.actions}
}

// children are the engines that a composite's steps run on: that of the controller for host "", and those of the agents.
type children map[string]*lifecycle.Engine

func (c children) Plan(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
	return c[host].Plan(ctx, p, a, in, o)
}

func (c children) Apply(ctx context.Context, p core.Principal, host string, _ core.ActionRef, plan string, o core.ApplyOptions) (core.ChangeView, error) {
	return c[host].Apply(ctx, p, plan, o)
}

func (c children) Read(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
	return c[host].ReadInternal(ctx, p, a, in)
}

func (children) Confirm(context.Context, core.Principal, string, string) (core.ChangeView, error) {
	return core.ChangeView{}, errors.New("no step is confirmed")
}

func (children) Revert(context.Context, core.Principal, string, string) (core.ChangeView, error) {
	return core.ChangeView{}, errors.New("no step is reverted")
}

func (c children) Undo(ctx context.Context, p core.Principal, host, id string, call *core.CallContext) (core.ChangeView, error) {
	return c[host].Undo(ctx, p, id, call)
}

func (c children) Release(ctx context.Context, p core.Principal, host, id, reason string, call *core.CallContext) (core.ReleaseResult, error) {
	return c[host].Release(ctx, p, id, reason, call)
}

func (c children) Lookup(ctx context.Context, host, plan string, private bool) (core.PlanLookup, error) {
	return c[host].Lookup(ctx, plan, private)
}

func (c children) Retire(ctx context.Context, host, plan string) (core.PlanLookup, error) {
	return c[host].Retire(ctx, plan)
}

func (c children) AckPrivate(ctx context.Context, host, id string, final bool) error {
	return c[host].AckPrivate(ctx, id, final)
}

// fleet is a controller and the agents of the hosts h1, on which the module's own actions run against the fake Docker of
// the rig, and h2. The changes of other modules make things.
type fleet struct {
	*rig
	things *things
	kids   children
	dbs    map[string]*store.DB
	clock  *coretest.FakeClock // of the controller
	agents coretest.MapHosts
	says   map[string]any // what an agent answers beside the module: by "<host> <action or resource>"
}

func newFleet(t *testing.T) *fleet {
	f := &fleet{rig: newRig(t), things: &things{fail: map[string]error{}}, kids: children{}, clock: coretest.NewFakeClock(rigT0), agents: coretest.MapHosts{},
		says: map[string]any{
			"h1 npm.instance.status":  npm.InstanceStatus{Deployed: true, Public: "confirmed"},
			"h1 npm.proxyhost.list":   npm.ProxyHostList{},
			"h1 npm.certificate.list": npm.CertificateList{},
		}}
	proxy, client := npm.Module(), tailscale.Module()
	joins := func(there bool) {
		f.docker.change(func() {
			if there {
				f.docker.proxy("darkpanel-npm")
			} else {
				delete(f.docker.containers, "darkpanel-npm")
			}
		})
	}
	reg, err := core.NewRegistry(f.m, acting{npm.ID, []core.ActionDef{
		declared(proxy, "npm.public.check"),
		makes(proxy, "npm.network.attach", maker[npm.AttachInput, npm.Attachment]{w: f.things, thing: "claim", made: joins,
			out: func(in npm.AttachInput) npm.Attachment {
				return npm.Attachment{Network: in.Network, Claimant: in.Claimant, Attached: true}
			}}),
		makes(proxy, "npm.certificate.request", maker[npm.CertificateInput, npm.CertificateView]{w: f.things, thing: "certificate",
			out: func(in npm.CertificateInput) npm.CertificateView {
				return npm.CertificateView{ID: 5, Domains: in.Domains}
			}}),
		makes(proxy, "npm.proxyhost.add", maker[npm.ProxyHostInput, npm.ProxyHostView]{w: f.things, thing: "proxy host",
			out: func(in npm.ProxyHostInput) npm.ProxyHostView {
				return npm.ProxyHostView{ID: 3, Domains: in.Domains, ForwardHost: in.ForwardHost, CertificateID: in.CertificateID}
			}}),
		makes(proxy, "npm.proxyhost.remove", maker[npm.ProxyHostRemoveInput, npm.ProxyHostView]{w: f.things, thing: "removed proxy host",
			out: func(in npm.ProxyHostRemoveInput) npm.ProxyHostView {
				return npm.ProxyHostView{ID: 3, Domains: []string{in.Domain}}
			}}),
		makes(proxy, "npm.network.detach", maker[npm.DetachInput, npm.Attachment]{w: f.things, thing: "released claim",
			out: func(in npm.DetachInput) npm.Attachment { return npm.Attachment{Claimant: in.Claimant} }}),
	}}, acting{tailscale.ID, []core.ActionDef{
		makes(client, "tailscale.package.install", maker[tailscale.PackageInstallInput, tailscale.PackageInstalled]{w: f.things, thing: "package",
			out: func(tailscale.PackageInstallInput) tailscale.PackageInstalled { return tailscale.PackageInstalled{} }}),
		makes(client, "tailscale.node.login", maker[tailscale.LoginInput, tailscale.LoginResult]{w: f.things, thing: "sign-in",
			out: func(in tailscale.LoginInput) tailscale.LoginResult {
				if !strings.HasPrefix(in.AuthKey, "hskey-auth-") || in.LoginServer != "https://"+rigDomain {
					t.Errorf("signed in with %q at %s", in.AuthKey, in.LoginServer)
				}
				return tailscale.LoginResult{DNSName: "h2.tailnet.internal", Addresses: []string{"100.64.0.2"}}
			}}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	h2, controller := f.database(core.SideAgent), f.database(core.SideController)
	f.dbs = map[string]*store.DB{"": controller, "h1": f.db, "h2": h2}
	for host, db := range f.dbs {
		base := core.Env{HostID: host, DB: db, Sealer: coretest.Sealer{}, Clock: f.rig.clock, Log: slog.New(slog.NewTextHandler(f.log, nil))}
		side := core.SideAgent
		if host == "" {
			side, base.Clock, base.Agents = core.SideController, f.clock, f.agents
		} else {
			f.agents[host] = f.agent(host)
			if _, err := controller.Writer().Exec(`INSERT INTO core_hosts (id, name, state, created_at) VALUES (?, ?, 'enrolled', '')`, host, "web-"+host[1:]); err != nil {
				t.Fatal(err)
			}
		}
		e, err := lifecycle.New(lifecycle.Config{Side: side, Registry: reg, Validator: schema.NewValidator(), Journal: f.journal, Redact: schema.Redact, Base: base})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(e.Close)
		f.kids[host] = e
		if err := e.Recover(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	f.engine = f.kids["h1"]
	f.kids[""].SetChildren(f.kids)
	return f
}

// database is a new one of a side with the module's tables.
func (f *fleet) database(side core.Side) *store.DB {
	f.t.Helper()
	dir := f.t.TempDir()
	db, err := store.Open(f.t.Context(), filepath.Join(dir, "x.db"))
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = db.Close() })
	at, own := store.SideAgent, agentMigrations()
	if side == core.SideController {
		at, own = store.SideController, controllerMigrations()
	}
	set, err := store.CoreMigrations(at)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := store.Migrate(f.t.Context(), db, store.MigrateOptions{Side: at, BinaryVersion: "test", BackupRoot: filepath.Join(dir, "b"), Keep: 5, Now: rigT0},
		set, []store.MigrationSet{{Module: ID, FS: own}}); err != nil {
		f.t.Fatal(err)
	}
	return db
}

// agent answers for a host what the composers ask.
func (f *fleet) agent(host string) core.AgentClient {
	said := func(what string) (json.RawMessage, error) {
		v, ok := f.says[host+" "+what]
		if err, bad := v.(error); bad {
			return nil, err
		} else if !ok {
			return nil, errcode.New(errcode.ActionUnknown, "unknown action "+what)
		}
		return json.Marshal(v)
	}
	return &coretest.FakeAgent{
		ReadFunc: func(ctx context.Context, p core.Principal, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
			if strings.HasPrefix(a.Name, ID+".") {
				return f.kids[host].Read(ctx, p, a, in)
			}
			return said(a.Name)
		},
		ResourceFunc: func(_ context.Context, _ core.Principal, name string) (json.RawMessage, error) { return said(name) },
	}
}

// compose runs a composite to its end.
func (f *fleet) compose(name string, in any) core.ChangeView {
	f.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		f.t.Fatal(err)
	}
	p, err := f.kids[""].Plan(f.t.Context(), rigAdmin, action(name), raw, core.PlanOptions{})
	if err != nil {
		f.t.Fatalf("plan %s: %v", name, err)
	}
	c, err := f.kids[""].Apply(f.t.Context(), rigAdmin, p.PlanID, core.ApplyOptions{})
	if err != nil {
		f.t.Fatalf("apply %s: %v", name, err)
	}
	return f.settled(c)
}

// settled waits until a change of the controller is no longer under way.
func (f *fleet) settled(c core.ChangeView) core.ChangeView {
	f.t.Helper()
	// Slower each time, or on a busy machine the clock passes the deadline of the steps
	// before the step that runs has ended.
	wait := time.Millisecond
	for deadline := time.Now().Add(30 * time.Second); c.State == core.StateApplying || c.State == core.StateUndoing; time.Sleep(wait) {
		if time.Now().After(deadline) {
			f.t.Fatalf("%s is still %s", c.Action, c.State)
		}
		if f.clock.Pending() > 0 {
			f.clock.Advance(lifecycle.ChildPoll)
			wait = min(wait+wait/10+10*time.Microsecond, 50*time.Millisecond)
		}
		var err error
		if c, err = f.kids[""].Change(f.t.Context(), c.ID); err != nil {
			f.t.Fatal(err)
		}
	}
	return c
}

// failed checks that a step of c failed with reason and the ones before it were undone, and that nobody holds a lock.
func (f *fleet) failed(c core.ChangeView, reason string) {
	f.t.Helper()
	if c.State != core.StateReverted || c.Error == nil || !strings.Contains(c.Error.Message, reason) {
		f.t.Errorf("the change ended %s: %+v; want it undone after: %s", c.State, c.Error, reason)
	}
	for host, db := range f.dbs {
		var keys int
		if err := db.Read().QueryRow(`SELECT count(*) FROM core_locks`).Scan(&keys); err != nil || keys != 0 {
			f.t.Errorf("%d locks are held at %q, %v", keys, host, err)
		}
	}
}

func TestDeployUnwinds(t *testing.T) {
	in := wire.DeployInput{HostID: "h1", Domain: rigDomain, Proxy: wire.ProxyNPM}
	everything := []string{"h1 claim", "h1 certificate", "h1 proxy host"}
	for _, step := range []struct {
		action string
		code   errcode.Code
	}{{"npm.network.attach", errcode.NPMUnhealthy}, {"npm.certificate.request", errcode.NPMCertificateFailed}, {"npm.proxyhost.add", errcode.NPMUnhealthy}} {
		t.Run(step.action, func(t *testing.T) {
			f := newFleet(t)
			f.things.fail[step.action] = errcode.New(step.code, "it did not work")
			f.failed(f.compose("server.deploy", in), string(step.code)+": it did not work")
			if left, made := f.docker.left(), f.things.all(); len(left)+len(made) != 0 {
				t.Errorf("left are %v and %v", left, made)
			}
			// Nothing of it stands in the way of the next try.
			delete(f.things.fail, step.action)
			if c := f.compose("server.deploy", in); c.State != core.StateCompleted || string(c.Output) != `{"url":"https://hs.example.com"}` {
				t.Errorf("the next deployment ended %s with %s: %+v", c.State, c.Output, c.Error)
			}
			if left, made := f.docker.left(), f.things.all(); len(left) != 3 || !slices.Equal(made, everything) {
				t.Errorf("made are %v and %v", left, made)
			}
		})
	}

	t.Run("on kept data", func(t *testing.T) {
		f := newFleet(t)
		f.deploy(wire.RunInput{Domain: rigDomain})
		data := f.docker.server()
		if c := f.apply("server.remove", wire.RemoveInput{}); c.State != core.StateCompleted {
			t.Fatalf("the removal ended %s: %+v", c.State, c.Error)
		}
		f.things.fail["npm.proxyhost.add"] = errcode.New(errcode.NPMUnhealthy, "it did not work")
		kept := in
		kept.UseExisting = true
		f.failed(f.compose("server.deploy", kept), "it did not work")
		if left, made := f.docker.left(), f.things.all(); !slices.Equal(left, []string{"volume"}) || len(made) != 0 || f.docker.server() != data {
			t.Errorf("left are %v and %v, want the data alone, as it was", left, made)
		}
	})
}

func TestJoinUnwinds(t *testing.T) {
	f := newFleet(t)
	keys := func() int {
		raw, err := f.engine.Read(t.Context(), rigAdmin, action("key.list"), json.RawMessage(`{}`))
		var out wire.JoinKeys
		if err = errors.Join(err, json.Unmarshal(raw, &out)); err != nil {
			t.Fatal(err)
		}
		return len(out.Keys)
	}
	f.compose("server.deploy", wire.DeployInput{HostID: "h1", Domain: rigDomain, Proxy: wire.ProxyOwn})
	f.says["h2 tailscale.control.check"] = tailscale.ControlCheck{State: "ok", ServerKey: f.status().ServerKey}
	in := wire.JoinInput{ServerHostID: "h1", HostID: "h2", Tags: []string{"tag:server"}}
	f.things.fail["tailscale.node.login"] = errcode.New(errcode.TailscaleLoginFailed, "tailscaled could not sign in: authkey expired")
	for _, install := range []bool{false, true} {
		in.Install = install
		f.says["h2 tailscale.status"] = tailscale.Status{Version: "1.106.7", BackendState: "NeedsLogin", ControlServer: "https://controlplane.tailscale.com"}
		if install {
			f.says["h2 tailscale.status"] = errcode.New(errcode.TailscaleUnavailable, "tailscaled does not answer on its socket")
		}
		f.failed(f.compose("host.join", in), "tailscale.login_failed: tailscaled could not sign in: authkey expired")
		if made := f.things.all(); len(made)+keys() != 0 {
			t.Errorf("after a join that failed, with install %v, there are %v and %d keys", install, made, keys())
		}
	}
	delete(f.things.fail, "tailscale.node.login")
	if c := f.compose("host.join", in); c.State != core.StateCompleted || string(c.Output) != `{"addresses":["100.64.0.2"],"dnsName":"h2.tailnet.internal"}` {
		t.Errorf("the next join ended %s with %s: %+v", c.State, c.Output, c.Error)
	}
	if made := f.things.all(); !slices.Equal(made, []string{"h2 package", "h2 sign-in"}) || keys() != 1 {
		t.Errorf("made are %v and %d keys", made, keys())
	}
}

// TestRelaysSet: the relays of a finished change are taken back by its undo.
func TestRelaysSet(t *testing.T) {
	f := newFleet(t)
	f.deploy(wire.RunInput{Domain: rigDomain})
	f.says["h2 derp.server.status"] = derp.ServerStatus{Installed: true, Mode: "ip", HostName: home.HostName, CertName: home.CertName}
	own := home
	own.HostID = "h2"
	c := f.compose("relays.set", wire.RelaysSetInput{HostID: "h1", Relays: []wire.RelayChoice{{HostID: "h2", RegionID: 900, Code: "home", Name: "Home"}}})
	if out := decoded[wire.Relays](f.rig, c.Output); c.State != core.StateCompleted || out.RelaysFrom != nil || !slices.Equal(out.Relays, []wire.Relay{own}) {
		t.Fatalf("the change ended %s with %s: %+v", c.State, c.Output, c.Error)
	}
	f.goesBy(false, own)
	c, err := f.kids[""].Undo(t.Context(), rigAdmin, c.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c = f.settled(c); c.State != core.StateReverted {
		t.Errorf("the undo ended %s: %+v", c.State, c.Error)
	}
	f.goesBy(true)

	// The DERP module also runs relays at an IPv6 address, which has no name.
	six := own
	six.HostName, six.IPv4, six.IPv6 = "2001:db8::9", "", "2001:db8::9"
	f.says["h2 derp.server.status"] = derp.ServerStatus{Installed: true, Mode: "ip", HostName: six.HostName, CertName: home.CertName}
	c = f.compose("relays.set", wire.RelaysSetInput{HostID: "h1", Relays: []wire.RelayChoice{{HostID: "h2", RegionID: 900, Code: "home", Name: "Home"}}})
	if c.State != core.StateCompleted {
		t.Fatalf("a relay at an IPv6 address ended the change %s: %+v", c.State, c.Error)
	}
	f.goesBy(false, six)
	file, err := os.ReadFile(filepath.Join(f.docker.volumes[volumeName].Mountpoint, ownRelaysFile))
	if want := `"nodes":[{"name":"900a","regionid":900,"hostname":"2001:db8::9","certname":"` + home.CertName + `","ipv6":"2001:db8::9","stunport":3478,"derpport":443}]`; err != nil || !strings.Contains(string(file), want) {
		t.Errorf("the server reads %s, %v; want %s", file, err, want)
	}
}

// TestAPIKeyStaysOnItsHost: the key to the server is in nothing that the controller plans, answers, records, journals or
// logs while its composites make a server and change it, nor in what the agents journal, which its audit log holds too.
func TestAPIKeyStaysOnItsHost(t *testing.T) {
	f := newFleet(t)
	said := []any{f.compose("server.deploy", wire.DeployInput{HostID: "h1", Domain: rigDomain, Proxy: wire.ProxyOwn})}
	f.says["h2 derp.server.status"] = derp.ServerStatus{Installed: true, Mode: "ip", HostName: home.HostName, CertName: home.CertName}
	f.says["h2 tailscale.status"] = tailscale.Status{Version: "1.106.7", BackendState: "NeedsLogin", ControlServer: "https://controlplane.tailscale.com"}
	f.says["h2 tailscale.control.check"] = tailscale.ControlCheck{State: "ok", ServerKey: f.status().ServerKey}
	said = append(said, f.compose("relays.set", wire.RelaysSetInput{HostID: "h1", Tailscale: true, Relays: []wire.RelayChoice{{HostID: "h2", RegionID: 900, Code: "home", Name: "Home"}}}),
		f.compose("host.join", wire.JoinInput{ServerHostID: "h1", HostID: "h2", Tags: []string{"tag:server"}}), f.done("apikey.renew", wire.APIKeyInput{Force: true}))
	said = append(said, f.compose("server.publish", wire.HostInput{HostID: "h1"}))
	// The proxy host of the test is made, and nothing is reserved for it.
	f.exec(`INSERT INTO npm_reserved (kind, object_id, owner, exposure, change_id) VALUES ('proxy_host', 3, 'headscale.server.publish', 'hs.example.com', 'c1')`)
	said = append(said, f.compose("server.unpublish", wire.HostInput{HostID: "h1"}))
	for _, c := range said {
		if c := c.(core.ChangeView); c.State != core.StateCompleted {
			t.Fatalf("%s ended %s: %+v", c.Action, c.State, c.Error)
		}
	}
	text, err := json.Marshal(append(said, f.status(), f.journal.Entries()))
	if err != nil {
		t.Fatal(err)
	}
	var file string
	if err := f.dbs[""].Read().QueryRow("SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&file); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{file, file + "-wal"} {
		stored, err := os.ReadFile(name) //nolint:gosec // G304: the test's own database
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		text = append(text, stored...)
	}
	text = append(text, f.log.String()...)
	if !strings.Contains(string(text), "headscale.server.run") || len(f.docker.keys) != 2 {
		t.Fatalf("%d keys were made, and %d bytes were said of them", len(f.docker.keys), len(text))
	}
	for _, key := range f.docker.keys {
		if strings.Contains(string(text), key[strings.LastIndexByte(key, '-')+1:]) {
			t.Error("the API key left its host")
		}
	}
}

// A server counts as published for as long as something in Nginx Proxy Manager is reserved for it, and as long it is not
// removed: nobody could take that away afterwards.
func TestPublishedServer(t *testing.T) {
	r := newRig(t)
	r.deploy(wire.RunInput{Domain: rigDomain})
	if got := r.status().Proxy; got != wire.ProxyOwn {
		t.Errorf("a server that nobody published is behind the proxy %q", got)
	}
	r.exec(`INSERT INTO npm_reserved (kind, object_id, owner, exposure, change_id) VALUES ('proxy_host', 3, 'headscale.server.publish', 'hs.example.com', 'c1')`)
	if got := r.status().Proxy; got != wire.ProxyNPM {
		t.Errorf("a published server is behind the proxy %q", got)
	}
	_, err := r.plan("server.remove", wire.RemoveInput{})
	if got := errcode.From(err); got.Code != errcode.HeadscaleInUse || got.Detail != "hs.example.com is still published through Nginx Proxy Manager; stop publishing it first" {
		t.Errorf("the removal of a published server: %v", err)
	}
	r.exec(`DELETE FROM npm_reserved`)
	if _, err := r.plan("server.remove", wire.RemoveInput{}); err != nil {
		t.Errorf("the removal after the publication ended: %v", err)
	}
}
