package headscale

import (
	"encoding/json"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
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

