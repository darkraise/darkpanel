package controller

import (
	"context"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/control"
)

// HostGoes is hostGoes.
var HostGoes = hostGoes

// With is a controller that asks the names with probe.
type With struct {
	Probe func(ctx context.Context, origin string) control.Result
}

// Actions are the module's.
func (w With) Actions() []core.ActionDef { return ctl{probe: w.Probe}.actions() }

// Services are the module's.
func (w With) Services(deps ext.Deps) []ext.Service { return ctl{probe: w.Probe}.services(deps) }

// Pass is one pass of the service.
func (w With) Pass(ctx context.Context, env core.Env) error {
	return ctl{probe: w.Probe}.pass(ctx, env)
}
