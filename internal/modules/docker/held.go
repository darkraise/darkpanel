package docker

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/dstate"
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

// heldUsers name the containers that a backup keeps stopped and that cannot start
// again once c is stopped, whose network they use.
func (k dk) heldUsers(ctx context.Context, c dockerapi.ContainerJSON) ([]core.DiffLine, error) {
	if !c.State.Running {
		return nil, nil
	}
	users, err := k.networkUsers(ctx, c)
	if err != nil {
		return nil, core.Definite(err)
	}
	var lines []core.DiffLine
	for _, u := range users {
		if _, uses := ownerIn([]dockerapi.ContainerJSON{c}, u); !uses || u.State.Running {
			continue
		}
		// A backup starts what it stopped, and not all that mounts its volume.
		if errcode.From(k.d.held(ctx, u.ID)).Code == errcode.BackupsBusy {
			lines = append(lines, core.DiffLine{Op: "-", Text: "container " + containerName(u) + " uses the network of container " + containerName(c) +
				": a backup or a restore stopped it, and it does not start again until that one runs"})
		}
	}
	return lines, nil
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

// checkUndo is the UndoCheck of the actions that change one object of Docker: it
// refuses what refuseHeldUndo refuses, an object that was changed since, at which
// the undo would stop halfway and keep Docker's lock, and one that cannot start
// again. An object it cannot look at is left to the undo.
func (k dk) checkUndo(ctx context.Context, env core.Env, effects []core.Effect) error {
	for _, e := range effects {
		if e.State != core.EffectMade {
			continue
		}
		if err := k.refuseHeldUndo(ctx, e); err != nil {
			return err
		}
		if e.Post == nil {
			continue
		}
		obs, err := k.observe(ctx, env, e)
		if err != nil {
			continue
		}
		if !dstate.SameState(obs.Current.State, e.Post.State) {
			what := " was changed or removed since"
			// The recorded state of these two says that nothing uses them.
			if noun, _, _ := strings.Cut(e.Resource, ":"); noun == nounNetwork || noun == nounVolume {
				what = " was changed, used or removed since"
			}
			return core.Definite(errcode.New(errcode.UndoConflict, k.nameOf(ctx, e.Resource)+what+", so nothing was undone"))
		}
		if err := k.refuseStartUndo(ctx, e, effects); err != nil {
			return err
		}
	}
	return nil
}

// refuseStartUndo is refuseStart for a container that undoing e, one of effects,
// starts, and for one that a backup holds and that would have to restart after it. The
// undo starts the one whose network another uses first.
func (k dk) refuseStartUndo(ctx context.Context, e core.Effect, effects []core.Effect) error {
	starts := func(e core.Effect) (id string, ok bool) {
		id, ok = strings.CutPrefix(e.Resource, containerResource(""))
		return id, ok && e.State == core.EffectMade && runs(e.Before.State)
	}
	id, ok := starts(e)
	if !ok {
		return nil
	}
	var first []string
	for _, o := range effects {
		if id, ok := starts(o); ok {
			first = append(first, id)
		}
	}
	c, err := k.d.docker.InspectContainer(ctx, id)
	if err != nil || c.State.Running {
		return nil
	}
	if err := k.refuseStart(ctx, c, first...); err != nil {
		return err
	}
	users, err := k.networkUsers(ctx, c)
	if err != nil {
		return nil
	}
	_, _, err = k.mayReconnect(ctx, []dockerapi.ContainerJSON{c}, users, map[string]fate{c.ID: restarts})
	return err
}

// runs reports whether state is that of a running container.
func runs(state json.RawMessage) bool {
	var doc struct {
		Running bool `json:"running"`
	}
	return json.Unmarshal(state, &doc) == nil && doc.Running
}

// nameOf is the object of an effect for a person: by its name, or by its short ID
// when Docker does not describe it any more.
func (k dk) nameOf(ctx context.Context, resource string) string {
	container := func(id string) string {
		if c, err := k.d.docker.InspectContainer(ctx, id); err == nil {
			return "container " + containerName(c)
		}
		return "container " + id[:min(len(id), 12)]
	}
	network := func(id string) string {
		if n, err := k.d.docker.InspectNetwork(ctx, id); err == nil {
			return "network " + n.Name
		}
		return "network " + id[:min(len(id), 12)]
	}
	noun, identity, _ := strings.Cut(resource, ":")
	switch noun {
	case nounContainer:
		return container(identity)
	case nounNetwork:
		return network(identity)
	case nounEndpoint:
		c, n, _ := strings.Cut(identity, "@")
		return "the connection of " + container(c) + " to " + network(n)
	default:
		return "volume " + identity
	}
}
