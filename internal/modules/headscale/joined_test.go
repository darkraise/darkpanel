package headscale

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/tailscale"
)

// planned is the plan of a composite, or why there is none.
func (f *fleet) planned(name string, in any) (core.PlanView, error) {
	f.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		f.t.Fatal(err)
	}
	return f.kids[""].Plan(f.t.Context(), rigAdmin, action(name), raw, core.PlanOptions{})
}

// TestNameOfNewServer: the moment that a deployment from the command line has ended its name is taken, before the service
// has read the host.
func TestNameOfNewServer(t *testing.T) {
	f := newFleet(t)
	second := wire.DeployInput{HostID: "h2", Domain: rigDomain, Proxy: wire.ProxyOwn}
	began := f.clock.Now()
	early, err := f.planned("server.deploy", second)
	if err != nil {
		t.Fatalf("before there is a server: %v", err)
	}
	if c := f.compose("server.deploy", wire.DeployInput{HostID: "h1", Domain: rigDomain, Proxy: wire.ProxyOwn}); c.State != core.StateCompleted {
		t.Fatalf("the deployment ended %s: %+v", c.State, c.Error)
	}
	const why = "hs.example.com is served by web-1; remove that server first, or remove web-1 from the fleet if it no longer exists"
	if _, err := f.planned("server.deploy", second); errcode.From(err).Code != errcode.HeadscaleNameTaken || errcode.From(err).Detail != why {
		t.Errorf("a second server of the name: %v, want %s: %s", err, errcode.HeadscaleNameTaken, why)
	}
	// The deployment moves the clock on for as long as the machine makes it wait, which can be longer than a plan is valid.
	f.clock.StepBack(f.clock.Now().Sub(began))
	if c, err := f.kids[""].Apply(t.Context(), rigAdmin, early.PlanID, core.ApplyOptions{}); errcode.From(err).Code != errcode.HeadscaleNameTaken {
		t.Errorf("a plan from before the first server was applied: %+v, %v", c, err)
	}
	// Once that server is gone its host says so, and the name is free.
	if c := f.apply("server.remove", wire.RemoveInput{DeleteData: true}); c.State != core.StateCompleted {
		t.Fatalf("the removal ended %s: %+v", c.State, c.Error)
	}
	if _, err := f.planned("server.deploy", second); err != nil {
		t.Errorf("after the removal: %v", err)
	}
}

// TestJoinOnlyOurServer: no host joins a server that only the server's host tells of, in the plan and at the apply, and no
// key is made for it.
func TestJoinOnlyOurServer(t *testing.T) {
	f := newFleet(t)
	f.deploy(wire.RunInput{Domain: rigDomain})
	f.says["h2 tailscale.status"] = tailscale.Status{Version: "1.106.7", BackendState: "NeedsLogin", ControlServer: "https://controlplane.tailscale.com"}
	f.says["h2 tailscale.control.check"] = tailscale.ControlCheck{State: "ok", ServerKey: f.status().ServerKey}
	in := wire.JoinInput{ServerHostID: "h1", HostID: "h2", Tags: []string{"tag:server"}}
	refused := func(when string, err error) {
		t.Helper()
		if e := errcode.From(err); e.Code != errcode.InvalidInput || !strings.HasPrefix(e.Detail, "only web-1 says that it runs hs.example.com") {
			t.Errorf("%s: %v, want it refused for the server", when, err)
		}
	}
	_, err := f.planned("host.join", in)
	refused("the plan for a server that was run on its host", err)

	sql := func(query string) {
		t.Helper()
		if _, err := f.dbs[""].Writer().Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	sql(`INSERT INTO headscale_servers (host_id, domain, recorded, checked_at) VALUES ('h1', 'hs.example.com', 1, '')`)
	p, err := f.planned("host.join", in)
	if err != nil {
		t.Fatalf("the plan for a server of ours: %v", err)
	}
	sql(`UPDATE headscale_servers SET recorded = 0`)
	_, err = f.kids[""].Apply(t.Context(), rigAdmin, p.PlanID, core.ApplyOptions{})
	refused("the apply", err)
	raw, err := f.engine.Read(t.Context(), rigAdmin, action("key.list"), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if keys := decoded[wire.JoinKeys](f.rig, raw); len(keys.Keys) != 0 || len(f.things.all()) != 0 {
		t.Errorf("the refused join left %+v and %v", keys.Keys, f.things.all())
	}
}
