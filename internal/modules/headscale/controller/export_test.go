package controller

import (
	"context"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
)

// HostGoes is what the plans of a host say that is revoked or deleted.
var HostGoes = hostGoes

// With is a controller that asks the names with Probe and changes hosts through Dispatch.
type With struct {
	Probe    func(ctx context.Context, origin string) control.Result
	Dispatch ext.Dispatcher
}

func (w With) ctl() ctl { return ctl{probe: w.Probe, dispatch: w.Dispatch} }

// Actions are the module's.
func (w With) Actions() []core.ActionDef { return w.ctl().actions() }

// Services are the module's.
func (w With) Services(deps ext.Deps) []ext.Service { return w.ctl().services(deps) }

// Pass is one pass of the service.
func (w With) Pass(ctx context.Context, env core.Env) error { return w.ctl().pass(ctx, env) }
