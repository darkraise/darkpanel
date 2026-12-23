// Package monitors is the module that watches websites, ports, certificates and machines from the hosts of the fleet.
// An agent only takes the checks it is sent: it keeps no list, no result and no schedule.
package monitors

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
)

// ID is the module id.
const ID = "monitors"

// maxTested is how many bytes of targets the audit entry of a test names.
const maxTested = 2000

//go:embed migrations
var migrations embed.FS

type module struct{ runner *check.Runner }

// Module returns the monitors module.
func Module() core.Module { return module{runner: check.NewRunner()} }

// Manifest implements core.Module.
func (m module) Manifest() core.Manifest {
	tables, err := fs.Sub(migrations, "migrations/controller")
	if err != nil {
		panic(err) // fs.Sub fails only for an invalid path, and this one is a constant
	}
	return core.Manifest{ID: ID, Version: 1, DefaultEnabled: true,
		Actions:    append([]core.ActionDef{m.checkRun(), m.checkTry()}, controller.Actions()...),
		Migrations: map[core.Side]fs.FS{core.SideController: tables}}
}

var _ ext.Controller = module{}

// Controller contributes the service that takes the checks.
func (module) Controller(deps ext.Deps) ([]ext.Route, []ext.Service, error) {
	return nil, controller.Services(deps), nil
}

// checkRun declares monitors.check.run, which carries the checks of the schedule. An admin's API token must not reach
// it, because it leaves no trace.
func (m module) checkRun() core.ActionDef {
	return core.DefineRead[check.RunInput, check.RunOutput](core.ActionSpec{
		Name: ID + ".check.run", Version: 1, Side: core.SideAgent, ServiceOnly: true,
		Summary: "Take a batch of checks from this host.",
	}, batches{m.runner})
}

type batches struct{ *check.Runner }

func (b batches) Read(ctx context.Context, env core.Env, in check.RunInput) (check.RunOutput, error) {
	return b.Run(ctx, env.Log, in)
}

// checkTry declares monitors.check.try, which takes the checks a person asks for and leaves an audit entry.
func (m module) checkTry() core.ActionDef {
	return core.DefineInternalRead(core.ActionSpec{
		Name: ID + ".check.try", Version: 1, Side: core.SideAgent, MinScope: core.ScopeAdmin, AdminRecord: true,
		Summary: "Take a batch of checks from this host for a person who tests a monitor.",
	}, func(ctx context.Context, env core.Env, in check.RunInput) (core.Revealed[check.RunOutput], error) {
		out, err := m.runner.Run(ctx, env.Log, in)
		if err != nil && ctx.Err() == nil { // the batch was refused, so nothing was sent
			return core.Revealed[check.RunOutput]{}, err
		}
		return core.Revealed[check.RunOutput]{Identity: tested(in.Checks), Value: out}, err
	})
}

// tested names the targets of a test for the audit, as host and port only: a path or a query can hold a token.
func tested(checks []check.Check) string {
	if len(checks) == 0 {
		return "test of nothing"
	}
	var b strings.Builder
	for i, c := range checks {
		name := "an invalid target"
		if t, err := check.ParseTarget(c.Kind, c.Target); err == nil {
			name = t.Address()
		}
		if i > 0 {
			name = ", " + name
		}
		if b.Len()+len(name) > maxTested {
			return fmt.Sprintf("test of %s and %d more", b.String(), len(checks)-i)
		}
		b.WriteString(name)
	}
	return "test of " + b.String()
}
