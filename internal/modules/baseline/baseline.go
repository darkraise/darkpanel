// Package baseline is the security check of hosts. The agent half, in facts,
// reads a host's sign-in, accounts, updates, ports, containers, files and
// kernel; the controller half, in controller, judges them, keeps the last
// report of each host and tells what is new. Neither changes anything on a
// host.
package baseline

import (
	"embed"
	"io/fs"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/baseline/controller"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
)

// ID is the module id.
const ID = "baseline"

//go:embed migrations
var migrationsFS embed.FS

func controllerMigrations() fs.FS {
	sub, err := fs.Sub(migrationsFS, "migrations/controller")
	if err != nil {
		// fs.Sub fails only for an invalid path, and this one is a constant.
		panic(err)
	}
	return sub
}

type module struct{}

// Module returns the baseline module.
func Module() core.Module { return module{} }

// Manifest declares the module. It is on for every host, since it only
// reads.
func (module) Manifest() core.Manifest {
	return core.Manifest{
		ID:             ID,
		Version:        1,
		DefaultEnabled: true,
		Actions:        append([]core.ActionDef{facts.Action()}, controller.Actions()...),
		Migrations:     map[core.Side]fs.FS{core.SideController: controllerMigrations()},
		ExternalUnits: []core.ExternalUnit{
			{Name: facts.SSHSocket, Ops: []string{core.UnitOpState}},
			{Name: firewall.DockerSocket, Ops: []string{core.UnitOpState}},
		},
	}
}

var _ ext.Controller = module{}

// Controller contributes the service that checks the hosts.
func (module) Controller(deps ext.Deps) ([]ext.Route, []ext.Service, error) {
	return nil, controller.Services(deps), nil
}
