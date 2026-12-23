// Package headscale is the module that runs a Headscale server in a container on a host of the fleet and signs the
// other hosts in to it.
package headscale

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/headscale/controller"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// ID is the module id.
const ID = "headscale"

type module struct{ docker engine.API }

// Module returns the headscale module.
func Module() core.Module { return module{docker: dockerapi.New(dockerapi.DefaultSocket)} }

// Manifest declares the module. It is on for every host, since it does nothing until an admin deploys a server.
func (m module) Manifest() core.Manifest {
	return core.Manifest{
		ID:             ID,
		Version:        1,
		DefaultEnabled: true,
		Actions:        slices.Concat(m.serverActions(), m.manageActions(), m.careActions(), controller.Actions()),
		Preflight:      []core.PreflightCheck{{ID: ID + ".docker", Run: m.dockerCheck}},
	}
}

// dockerCheck says what an admin has to do on a host whose Docker Engine cannot be used.
func (m module) dockerCheck(ctx context.Context, env core.Env) error {
	if err := engine.Check(ctx, m.docker, env.Clock); err != nil {
		return errors.New("Install Docker to run a Headscale server: " + strings.TrimPrefix(err.Error(), "docker: "))
	}
	return nil
}
