package headscale

import (
	"context"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

func (m module) serverRestart() core.ActionDef {
	return core.DefineMutating[wire.RestartInput, wire.Status](core.ActionSpec{
		Name: ID + ".server.restart", Summary: "Restart the Headscale server of this host, and make its container anew when it is gone.", Version: 1,
		Class: core.ClassCompensable, Side: core.SideAgent, LockKeys: []string{lockKey}, MinScope: core.ScopeAdmin, AdminRecord: true,
		ApplyTimeout: 10 * time.Minute, LongRunning: true, ForwardOnly: true, Converges: true,
	}, restartHandler{m: m})
}

type restartHandler struct{ m module }

// start is what a restart begins with.
type start struct {
	r     *row
	found objects
	// anew is set when the container is gone or is not the one that the record describes.
	anew bool
}

func (h restartHandler) prepare(ctx context.Context, env core.Env) (start, error) {
	r, err := h.m.deployed(ctx, env)
	if err != nil {
		return start{}, err
	}
	if r.Phase == wire.PhaseCreating {
		return start{}, refuse(errcode.HeadscaleNotReady, "the deployment of %s is under way or was cut off; wait for it, or remove the server", r.Domain)
	}
	s := start{r: r}
	if s.found, err = h.m.objects(ctx); err != nil {
		return start{}, err
	}
	if s.found.volume == nil {
		return start{}, refuse(errcode.HeadscaleDataMissing, "the volume %s does not exist; create it on the Docker tab, restore it in place on the Backups tab, "+
			"then press Start, or remove the server and deploy it again", volumeName)
	}
	if n := s.found.network; n != nil {
		if subnet, ok := subnetOf(n); !ok || subnet != r.Subnet {
			return start{}, refuse(errcode.DockerInUse, "the Docker network %s no longer has the range %s; remove it, then press Start", networkName, r.Subnet)
		}
	}
	s.anew = s.found.network == nil || !fits(s.found.container, r)
	return s, nil
}

// fits reports whether c is the container that r describes. The address is the one it was given, since a stopped
// container holds none.
func fits(c *dockerapi.ContainerJSON, r *row) bool {
	if c == nil || c.Config.Image != r.Image {
		return false
	}
	e := c.NetworkSettings.Networks[networkName]
	return e != nil && e.IPAMConfig != nil && e.IPAMConfig.IPv4Address == r.Address
}

func (h restartHandler) Plan(ctx context.Context, env core.Env, _ wire.RestartInput) (core.PlanOutcome, error) {
	s, err := h.prepare(ctx, env)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{line(" ", "Headscale server %s", s.r.Domain)}
	running := s.found.container != nil && s.found.container.State.Running
	switch {
	case s.found.container == nil:
		diff = append(diff, line("+", "container %s, made anew on the data that is still there", containerName))
	case s.anew:
		diff = append(diff, line("-", "container %s", containerName), line("+", "container %s, made anew on the same data", containerName))
	case running:
		diff = append(diff, line("+", "restart of the container %s; devices that are connected keep their connections", containerName))
	default:
		diff = append(diff, line("+", "start of the container %s", containerName))
	}
	id := ""
	if s.found.container != nil {
		id = s.found.container.ID
	}
	return core.PlanOutcome{Diff: diff, StateHash: stateHash(s.r.Domain, s.r.Image, s.r.Phase, s.anew, id, running)}, nil
}

func (h restartHandler) Apply(ctx context.Context, env core.Env, _ wire.RestartInput) (wire.Status, error) {
	s, err := h.prepare(ctx, env)
	if err != nil {
		return wire.Status{}, err
	}
	r := s.r
	if s.anew {
		if err := h.m.ensureImage(ctx, env, r.Image); err != nil {
			return wire.Status{}, err
		}
		if err := h.m.dropContainer(ctx); err != nil {
			return wire.Status{}, err
		}
		if s.found.network == nil {
			if _, err := h.m.d.docker.CreateNetwork(ctx, networkOf(r.Subnet)); err != nil {
				return wire.Status{}, dockerError("create the network "+networkName, err)
			}
		}
		if r.ContainerID, err = h.m.d.docker.CreateContainer(ctx, containerOf(r)); err != nil {
			return wire.Status{}, dockerError("create the container "+containerName, err)
		}
	}
	if err := h.m.configure(ctx, env, r, s.found.volume); err != nil {
		return wire.Status{}, err
	}
	if err := h.m.d.docker.RestartContainer(ctx, containerName, stopGrace); err != nil {
		return wire.Status{}, dockerError("start the container "+containerName, err)
	}
	if err := h.m.awaitHealthy(ctx, r); err != nil {
		return wire.Status{}, err
	}
	r.Phase = wire.PhaseReady
	if err := saveRow(ctx, env.DB, env.Clock.Now(), r); err != nil {
		return wire.Status{}, err
	}
	return h.m.status(ctx, env, r)
}

// configure writes the configuration of r anew. The volume v is the one it goes to: when Tailscale's relay list cannot
// be read, its file there stays.
func (m module) configure(ctx context.Context, env core.Env, r *row, v *dockerapi.Volume) error {
	relays := noRelays
	if !r.RelaysFrom.IsZero() {
		text, from, err := m.relays(ctx, env, v)
		if err != nil {
			return err
		}
		relays, r.RelaysFrom = text, from
	}
	files, err := configFiles(r, relays)
	if err != nil {
		return err
	}
	return m.put(ctx, env, files)
}

func (h restartHandler) Verify(ctx context.Context, env core.Env, _ wire.RestartInput, _ wire.Status) error {
	r, api, err := h.m.open(ctx, env)
	if err != nil {
		return err
	}
	return h.m.answer(ctx, env, r, api.Health(ctx))
}
