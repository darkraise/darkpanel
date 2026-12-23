package docker

import (
	"context"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// refuseHeld refuses a change to container c while a backup run or a restore
// keeps it stopped, or works on a volume it mounts.
func (k dk) refuseHeld(ctx context.Context, c dockerapi.ContainerJSON) error {
	var volumes []string
	for _, m := range c.Mounts {
		if m.Type == "volume" {
			volumes = append(volumes, m.Name)
		}
	}
	return core.Definite(k.d.held(ctx, c.ID, volumes...))
}

// refuseHeldUndo refuses to undo effect e of a container or volume that
// refuseHeld would refuse to change. One it cannot look at is left to the undo.
func (k dk) refuseHeldUndo(ctx context.Context, e core.Effect) error {
	if volume, ok := strings.CutPrefix(e.Resource, volumeResource("")); ok {
		return core.Definite(k.d.held(ctx, "", volume))
	}
	id := strings.TrimPrefix(e.Resource, containerResource(""))
	if c, err := k.d.docker.InspectContainer(ctx, id); err == nil {
		return k.refuseHeld(ctx, c)
	}
	return nil
}

// checkHeldUndo is the UndoCheck of the actions whose Inverse begins with
// refuseHeldUndo.
func (k dk) checkHeldUndo(ctx context.Context, effects []core.Effect) error {
	for _, e := range effects {
		if e.State != core.EffectMade {
			continue
		}
		if err := k.refuseHeldUndo(ctx, e); err != nil {
			return err
		}
	}
	return nil
}
