package docker

import (
	"context"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// preflightTimeout bounds the check's call to the daemon.
const preflightTimeout = engine.Timeout

// preflight is the module's preflight (spec 3): the Docker daemon answers on
// its socket with an API version of at least dockerapi.MinAPIVersion.
func (k dk) preflight() []core.PreflightCheck {
	return []core.PreflightCheck{{
		ID: ID + ".engine",
		Run: func(ctx context.Context, env core.Env) error {
			// The controller repeats this check, and a connection would start a Docker
			// that somebody has stopped. Whoever uses the module then starts it.
			if firewall.DockerStopped(ctx, env) {
				return nil
			}
			return engine.Check(ctx, k.d.docker, env.Clock)
		},
	}}
}

// probe asks the daemon for its version once and returns it, or the reason
// the engine cannot be used.
func (k dk) probe(ctx context.Context) (dockerapi.VersionInfo, error) {
	return engine.Probe(ctx, k.d.docker)
}
