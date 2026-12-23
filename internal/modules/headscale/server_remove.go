package headscale

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// namedDevices is how many devices a plan names before it counts the rest.
const namedDevices = 20

func (m module) serverRemove() core.ActionDef {
	return core.DefineMutating[wire.RemoveInput, wire.Removed](core.ActionSpec{
		Name: ID + ".server.remove", Summary: "Remove the Headscale server of this host. Its data is kept unless deleteData is set.", Version: 1,
		Class: core.ClassIrreversible, Side: core.SideAgent, LockKeys: []string{lockKey}, MinScope: core.ScopeAdmin, AdminRecord: true,
		ApplyTimeout: 2 * time.Minute, LongRunning: true,
	}, removeHandler{m: m})
}

func (m module) dataDelete() core.ActionDef {
	return core.DefineMutating[wire.DataDeleteInput, wire.DataDeleted](core.ActionSpec{
		Name: ID + ".data.delete", Summary: "Delete the data that a removed Headscale server left on this host.", Version: 1,
		Class: core.ClassIrreversible, Side: core.SideAgent, LockKeys: []string{lockKey}, MinScope: core.ScopeAdmin, AdminRecord: true,
		ApplyTimeout: 45 * time.Second,
	}, dataHandler{m: m})
}

type removeHandler struct{ m module }

// prepare refuses what would fail or leave something behind that nobody could remove: a server in any state can be
// removed, also one that a cut-off change left, but not one that is still published.
func (h removeHandler) prepare(ctx context.Context, env core.Env) (*row, objects, error) {
	r, err := h.m.deployed(ctx, env)
	if err != nil {
		return nil, objects{}, err
	}
	proxy, err := proxyOf(ctx, env.DB)
	if err != nil {
		return nil, objects{}, err
	}
	if proxy == wire.ProxyNPM {
		return nil, objects{}, refuse(errcode.HeadscaleInUse, "%s is still published through Nginx Proxy Manager; stop publishing it first", r.Domain)
	}
	o, err := h.m.objects(ctx)
	if err == nil {
		err = h.m.alone(ctx, r)
	}
	if err == nil {
		err = h.m.refuseHeld(ctx)
	}
	return r, o, err
}

func (h removeHandler) Plan(ctx context.Context, env core.Env, in wire.RemoveInput) (core.PlanOutcome, error) {
	r, o, err := h.prepare(ctx, env)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{line("-", "Headscale server %s", r.Domain)}
	if o.container != nil {
		diff = append(diff, line("-", "container %s", containerName))
	}
	if o.network != nil {
		diff = append(diff, line("-", "network %s", networkName))
	}
	diff = append(diff, h.lost(ctx, env, r)...)
	switch {
	case o.volume == nil:
		diff = append(diff, line(" ", "the volume %s with the data is gone already", volumeName))
	case in.DeleteData:
		last, err := lastBackup(ctx, env, o.volume)
		if err != nil {
			return core.PlanOutcome{}, err
		}
		diff = append(diff, line("-", "volume %s with the data; every device would have to be signed in again", volumeName), last)
	default:
		diff = append(diff, line(" ", "the volume %s with the data stays, and the server can be deployed on it again", volumeName))
	}
	if in.DeleteData {
		older, err := h.m.lastCopy()
		if err != nil {
			return core.PlanOutcome{}, err
		}
		diff = append(diff, older...)
	}
	return core.PlanOutcome{Diff: diff, Confirmation: r.Domain,
		StateHash: stateHash(r.Domain, o.ids(), in.DeleteData)}, nil
}

// lost names the devices that lose their network.
func (h removeHandler) lost(ctx context.Context, env core.Env, r *row) []core.DiffLine {
	const how = "log them out while the server still runs, or afterwards on each host's Tailscale tab"
	var devices []string
	api, err := h.m.client(env, r)
	if err == nil {
		nodes, nerr := api.Nodes(ctx)
		for _, n := range nodes {
			devices = append(devices, n.Name)
		}
		err = nerr
	}
	switch {
	case err != nil:
		return []core.DiffLine{line(" ", "the server does not say which devices are in its network; they lose it; %s", how)}
	case len(devices) == 0:
		return []core.DiffLine{line(" ", "no device is in its network")}
	}
	return []core.DiffLine{line("-", "the network of %s", some(devices, namedDevices)), line(" ", "%s", how)}
}

// lastBackup says when the data in the volume v was last backed up on this host. A backup from before the volume was made
// holds the data of another server, or what this one was restored from.
func lastBackup(ctx context.Context, env core.Env, v *dockerapi.Volume) (core.DiffLine, error) {
	last, ok, err := backups.LastCovering(ctx, env.DB, nil, []string{volumeName})
	if err != nil {
		return core.DiffLine{}, err
	}
	if !ok {
		return line(" ", "never backed up"), nil
	}
	if made, err := time.Parse(time.RFC3339, v.CreatedAt); err == nil && last.At.Before(made) {
		return line(" ", "never backed up since the volume was made on %s", made.UTC().Format("2 Jan 2006, 15:04 MST")), nil
	}
	but := ""
	if len(last.Except) > 0 {
		but = ", without what its plan leaves out: " + strings.Join(last.Except, ", ")
	}
	return line(" ", "last backed up on %s%s", last.At.UTC().Format("2 Jan 2006, 15:04 MST"), but), nil
}

// dropData deletes the server's data and the copy of it from before the last update.
func (m module) dropData(ctx context.Context, env core.Env) error {
	if err := m.dropVolume(ctx); err != nil {
		return err
	}
	return m.dropCopies(ctx, env, "")
}

// lastCopy says that the copy from before the last update goes with the data, when there is one.
func (m module) lastCopy() ([]core.DiffLine, error) {
	names, err := m.copies()
	if err != nil || len(names) == 0 {
		return nil, err
	}
	return []core.DiffLine{line("-", "the copy of the data from before the last update")}, nil
}

// Apply deletes the record last, so that a removal that was cut off can be run again.
func (h removeHandler) Apply(ctx context.Context, env core.Env, in wire.RemoveInput) (wire.Removed, error) {
	r, o, err := h.prepare(ctx, env)
	if err != nil {
		return wire.Removed{}, err
	}
	out := wire.Removed{Domain: r.Domain}
	if err := h.m.dropContainer(ctx); err != nil {
		return wire.Removed{}, err
	}
	if err := h.m.dropNetwork(ctx); err != nil {
		return wire.Removed{}, err
	}
	switch {
	case in.DeleteData:
		if err := h.m.dropData(ctx, env); err != nil {
			return wire.Removed{}, err
		}
	case o.volume != nil:
		out.KeptVolume = volumeName
	}
	return out, forget(ctx, env.DB)
}

func (h removeHandler) Verify(ctx context.Context, env core.Env, in wire.RemoveInput, _ wire.Removed) error {
	r, err := loadRow(ctx, env.DB)
	if err != nil {
		return err
	}
	o, err := h.m.objects(ctx)
	switch {
	case err != nil:
		return err
	case r != nil, o.container != nil, o.network != nil, in.DeleteData && o.volume != nil:
		return fmt.Errorf("headscale: something of the server is still there")
	}
	return nil
}

type dataHandler struct{ m module }

// prepare returns the volume with the data, nil when only the copy from before the last update is left.
func (h dataHandler) prepare(ctx context.Context, env core.Env) (*dockerapi.Volume, error) {
	r, err := loadRow(ctx, env.DB)
	switch {
	case err != nil:
		return nil, err
	case r != nil:
		return nil, refuse(errcode.HeadscaleInUse, "the server %s runs on this data; remove the server first", r.Domain)
	}
	v, err := h.m.d.docker.InspectVolume(ctx, volumeName)
	switch {
	case dockerapi.IsNotFound(err):
		if names, err := h.m.copies(); err != nil || len(names) > 0 {
			return nil, err
		}
		return nil, refuse(errcode.NotFound, "this host has no volume %s", volumeName)
	case err != nil:
		return nil, dockerError("look for the volume "+volumeName, err)
	}
	users, err := h.m.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true, Filters: dockerapi.Filters{"volume": {volumeName}}})
	if err != nil {
		return nil, dockerError("list the containers with the volume "+volumeName, err)
	}
	if len(users) > 0 {
		return nil, refuse(errcode.HeadscaleInUse, "the volume %s is still used by the container %s; remove that first", volumeName, strings.Join(names(users), ", "))
	}
	return &v, h.m.refuseHeld(ctx)
}

func (h dataHandler) Plan(ctx context.Context, env core.Env, _ wire.DataDeleteInput) (core.PlanOutcome, error) {
	v, err := h.prepare(ctx, env)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	older, err := h.m.lastCopy()
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if v == nil {
		return core.PlanOutcome{Diff: older, Confirmation: volumeName, StateHash: stateHash("copy")}, nil
	}
	last, err := lastBackup(ctx, env, v)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	k, _ := keptOn(v)
	whose := "a Headscale server"
	if k.Domain != "" {
		whose = k.Domain
	}
	diff := []core.DiffLine{line("-", "volume %s with the data of %s; every device would have to be signed in again", volumeName, whose), last}
	return core.PlanOutcome{Diff: append(diff, older...), Confirmation: volumeName, StateHash: stateHash(v.CreatedAt, k)}, nil
}

func (h dataHandler) Apply(ctx context.Context, env core.Env, _ wire.DataDeleteInput) (wire.DataDeleted, error) {
	if _, err := h.prepare(ctx, env); err != nil {
		return wire.DataDeleted{}, err
	}
	return wire.DataDeleted{Volume: volumeName}, h.m.dropData(ctx, env)
}

func (h dataHandler) Verify(ctx context.Context, _ core.Env, _ wire.DataDeleteInput, _ wire.DataDeleted) error {
	if _, err := h.m.d.docker.InspectVolume(ctx, volumeName); !dockerapi.IsNotFound(err) {
		return fmt.Errorf("headscale: the volume %s is still there: %w", volumeName, err)
	}
	return nil
}
