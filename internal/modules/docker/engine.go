package docker

import (
	"context"
	"fmt"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// engineResource is docker.engine: the daemon's version and counts and what
// keeps Compose from running, or the reason the engine cannot be used.
func (k dk) engineResource() core.ResourceDef {
	return core.DefineResource(ID+".engine", k.engine)
}

// engine answers an unusable engine as a successful read carrying the
// reason, so the web page can show it; only a read cut off by its own
// context fails.
func (k dk) engine(ctx context.Context, _ core.Env) (Engine, error) {
	v, err := k.probe(ctx)
	if err == nil {
		info, infoErr := k.d.docker.Info(ctx)
		if infoErr == nil {
			return Engine{
				Available:  true,
				Version:    v.Version,
				APIVersion: v.APIVersion,
				OS:         v.Os,
				Arch:       v.Arch,
				Containers: info.Containers,
				Running:    info.ContainersRunning,
				Images:     info.Images,

				ComposeIssue: engine.FindComposeIssue(k.d.lstat, k.d.readFile),
			}, nil
		}
		err = fmt.Errorf("docker: read the engine's counts: %w", infoErr)
		if dockerapi.IsAnswer(infoErr) {
			err = engine.Unusable("read the engine's counts", infoErr)
		}
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return Engine{}, ctxErr
	}
	return Engine{Reason: err.Error()}, nil
}
