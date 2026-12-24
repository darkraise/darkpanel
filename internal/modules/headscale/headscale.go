// Package headscale is the module that runs a Headscale server in a container on a host of the fleet and signs the
// other hosts in to it.
package headscale

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/headscale/controller"
)

// ID is the module id.
const ID = "headscale"

type module struct{ d deps }

// Module returns the headscale module.
func Module() core.Module { return module{d: production()} }

// Manifest declares the module. It is on for every host, since it does nothing until an admin deploys a server.
func (m module) Manifest() core.Manifest {
	return core.Manifest{
		ID:             ID,
		Version:        1,
		DefaultEnabled: true,
		Actions:        slices.Concat(m.serverActions(), m.manageActions(), m.careActions(), controller.Actions()),
		OwnedPaths:     []core.OwnedPath{{Path: copiesDir, Kind: core.OwnedManagedDir, Pattern: copyPattern}},
		Preflight:      []core.PreflightCheck{{ID: ID + ".docker", Run: m.dockerCheck}},
		ExternalUnits:  firewall.DockerUnits(),
		Migrations:     map[core.Side]fs.FS{core.SideAgent: agentMigrations(), core.SideController: controllerMigrations()},
	}
}

// Controller contributes the service that watches the servers of the fleet.
func (module) Controller(deps ext.Deps) ([]ext.Route, []ext.Service, error) {
	return nil, controller.Services(deps), nil
}

var _ core.NameUser = module{}

// NamesInUse answers the names of the servers of the fleet.
func (module) NamesInUse(ctx context.Context, db *store.DB) ([]core.UsedName, error) {
	return controller.NamesInUse(ctx, db)
}

// dockerCheck says what an admin has to do on a host whose Docker Engine cannot be used.
func (m module) dockerCheck(ctx context.Context, env core.Env) error {
	// The controller repeats this check, and a connection would start a Docker that
	// somebody has stopped. Whoever uses the module then starts it.
	if firewall.DockerStopped(ctx, env) {
		return nil
	}
	if err := engine.Check(ctx, m.d.docker, env.Clock); err != nil {
		return errors.New("Install Docker to run a Headscale server: " + strings.TrimPrefix(err.Error(), "docker: "))
	}
	return nil
}
