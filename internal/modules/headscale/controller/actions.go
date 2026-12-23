// Package controller is the controller's half of the headscale module: what involves more than one host or a server's
// public name, and the service that watches the servers.
package controller

import (
	"context"
	"fmt"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
)

const (
	moduleID = "headscale"

	actionDeploy    = moduleID + ".server.deploy"
	actionUnpublish = moduleID + ".server.unpublish"
	// ActionPublish is the composite to which everything belongs in Nginx Proxy Manager that publishes a server.
	ActionPublish = moduleID + ".server.publish"
)

// ctl is what the actions and the service reach beside core.Env; tests replace it.
type ctl struct {
	// probe asks from the controller what a server's name leads to.
	probe func(ctx context.Context, origin string) control.Result
	// dispatch makes the changes of the service on the hosts; the actions have none.
	dispatch ext.Dispatcher
}

func production() ctl { return ctl{probe: control.Probe} }

// Actions are those that involve more than one host or the server's public name.
func Actions() []core.ActionDef { return production().actions() }

func (c ctl) actions() []core.ActionDef {
	relays := composite(actionRelays, core.UnwindReverse, "Set which relays the devices of a Headscale server may use: Tailscale's, and DERP servers of the fleet.")
	relays.CompositeUndo = true
	return []core.ActionDef{
		core.DefineComposite[wire.DeployInput, wire.Deployed](composite(actionDeploy, core.UnwindReverse,
			"Deploy a Headscale server on a host and publish it through Nginx Proxy Manager there or a proxy of yours."), deployComposer{}),
		core.DefineComposite[wire.HostInput, wire.Deployed](composite(ActionPublish, core.UnwindReverse,
			"Publish the Headscale server of a host through Nginx Proxy Manager there."), publishComposer{}),
		core.DefineComposite[wire.HostInput, wire.Unpublished](composite(actionUnpublish, core.UnwindForward,
			"Take back what publishes the Headscale server of a host through Nginx Proxy Manager; the certificate stays there."), unpublishComposer{}),
		core.DefineComposite[wire.RelaysSetInput, wire.Relays](relays, relaysComposer{}),
		core.DefineComposite[wire.JoinInput, wire.Joined](composite(moduleID+".host.join", core.UnwindReverse,
			"Sign a host of the fleet in to a Headscale server with a key that works once."), joinComposer{}),
		core.DefineRead[wire.ServerListInput, wire.Servers](read("server.list",
			"List the Headscale servers of the fleet as the controller last read them, and what their names lead to."), serverList{}),
		core.DefineRead[wire.HostInput, wire.Server](read("server.check",
			"Read the Headscale server of a host now, and check what its name leads to."), serverCheck{c}),
		core.DefineRead[wire.HostInput, wire.Hosts](read("host.list",
			"Show where each enrolled host stands towards the Headscale server of a host, and what to know before it joins or leaves."), hostList{}),
	}
}

func composite(name string, unwind core.Unwind, summary string) core.ActionSpec {
	return core.ActionSpec{Name: name, Version: 1, Summary: summary, Unwind: unwind, MinScope: core.ScopeAdmin, AdminRecord: true}
}

func read(name, summary string) core.ActionSpec {
	return core.ActionSpec{Name: moduleID + "." + name, Version: 1, Summary: summary, Side: core.SideController, MinScope: core.ScopeAdmin,
		HostData: core.HostDataFleet}
}

func refuse(code errcode.Code, format string, args ...any) error {
	return errcode.New(code, fmt.Sprintf(format, args...))
}

func invalid(field, format string, args ...any) error {
	message := fmt.Sprintf(format, args...)
	return &errcode.Error{Code: errcode.InvalidInput, Detail: message, Fields: []errcode.FieldError{{Path: field, Message: message}}}
}
