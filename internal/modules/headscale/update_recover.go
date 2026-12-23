package headscale

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/headscale/wire"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// Recover ends an update that failed or was cut off, by how far that got: one that was done is complete, and any other
// has the release before run again.
func (h updateHandler) Recover(ctx context.Context, env core.Env) (core.RecoveryOutcome, error) {
	u, err := loadUpdate(ctx, env.DB, env.ChangeID)
	switch {
	case err != nil:
		return core.RecoveryOutcome{}, err
	case u == nil:
		why, err := h.m.told(ctx, env, nothingDone)
		return core.RecoveryOutcome{State: core.RecoveryFailed, Reason: why}, err
	case u.phase == updateDone:
		out, err := json.Marshal(wire.Updated{From: releaseOf(u.from), To: releaseOf(u.to)})
		return core.RecoveryOutcome{State: core.RecoveryCompleted, Output: out}, err
	case u.phase != updateRolledBack:
		if err := h.back(ctx, env, u); err != nil {
			return core.RecoveryOutcome{}, err
		}
	}
	why, err := h.m.told(ctx, env, "the update was cut off")
	return core.RecoveryOutcome{State: core.RecoveryFailed, Reason: why + "; the server runs Headscale " + releaseOf(u.from) + " as before"}, err
}

// nothingDone is what a change says that ended before it did anything, when the reason is not on record.
const nothingDone = "the change ended before it did anything; try again"

// told is why the last change of the server failed, which nobody has to know a second time, or otherwise when that is
// not on record.
func (m module) told(ctx context.Context, env core.Env, otherwise string) (string, error) {
	r, err := m.deployed(ctx, env)
	if err != nil {
		return "", err
	}
	return cmp.Or(r.Failure, otherwise), saveFailure(ctx, env.DB, "")
}

// back has the release of before the update run again. As long as the copy of the data was not whole, the update did no
// more than stop the server; after that the new release may have written to the data, so that the copy takes its place.
func (h updateHandler) back(ctx context.Context, env core.Env, u *update) error {
	r, err := h.m.deployed(ctx, env)
	if err != nil {
		return err
	}
	switch {
	case u.phase == updateRecorded:
	case u.sum == "":
		err = restartHandler(h).bringUp(ctx, env)
	default:
		err = h.restore(ctx, env, r, u)
	}
	if err != nil {
		if u.phase != updateRecorded {
			u.phase = updateFailed
			err = errors.Join(err, saveUpdate(ctx, env.DB, env.Clock.Now(), u, nil))
		}
		return err
	}
	// The record may have changed since it was read.
	if r, err = h.m.deployed(ctx, env); err != nil {
		return err
	}
	r.Phase, u.phase = wire.PhaseReady, updateRolledBack
	if err := saveUpdate(ctx, env.DB, env.Clock.Now(), u, r); err != nil {
		return err
	}
	h.tidy(ctx, env, u)
	return nil
}

// tidy leaves the copy that u made as the only one. The one of an earlier update stays when u made none.
func (h updateHandler) tidy(ctx context.Context, env core.Env, u *update) {
	if u.copy == "" {
		return
	}
	if err := h.m.dropCopies(ctx, env, u.copy); err != nil {
		env.Log.Warn("headscale: an older copy of the data stays", "error", err)
	}
}

// restore puts the copy of the data on a new volume and starts the release before on it. It can be run again from any
// point, as long as the copy is there.
func (h updateHandler) restore(ctx context.Context, env core.Env, r *row, u *update) error {
	data, err := h.readCopy(u.copy, u.sum)
	if err != nil {
		return err
	}
	if err := h.m.ensureImage(ctx, env, r.Image); err != nil {
		return err
	}
	relays, err := h.presentRelays(ctx, env, r)
	if err != nil {
		return err
	}
	files, err := configFiles(r, relays)
	if err != nil {
		return err
	}
	if err := h.m.dropContainer(ctx); err != nil {
		return err
	}
	if err := h.m.dropVolume(ctx); err != nil {
		return err
	}
	if _, err := h.m.d.docker.CreateVolume(ctx, dockerapi.VolumeCreate{Name: volumeName, Labels: labels()}); err != nil {
		return dockerError("create the volume "+volumeName, err)
	}
	if err := h.m.remake(ctx, env, r, files, data); err != nil {
		return err
	}
	if err := h.m.begin(ctx, r); err != nil {
		return err
	}
	return saveServer(ctx, env.DB, env.Clock.Now(), r)
}

// presentRelays is the file with Tailscale's relays that the server goes by. Without it, as after a restore that was cut
// off, the list is read anew.
func (h updateHandler) presentRelays(ctx context.Context, env core.Env, r *row) (string, error) {
	if r.RelaysFrom.IsZero() {
		return noRelays, nil
	}
	if v, err := h.m.d.docker.InspectVolume(ctx, volumeName); err == nil {
		if text, err := kept(&v, relaysFile, maxRelayFile); err == nil {
			return string(text), nil
		}
	}
	text, _, err := h.m.relays(ctx, env, nil)
	return text, err
}

// Observe goes by the record, which names the new image only once that has replaced the old one.
func (h updateHandler) Observe(ctx context.Context, env core.Env, _ core.Effect) (core.Observation, error) {
	r, err := loadRow(ctx, env.DB)
	if err != nil {
		return core.Observation{}, err
	}
	obs := core.Observation{Current: absent(), Matches: 1, Exclusive: true}
	if r != nil {
		obs.Current = imageState(r.Image)
	}
	return obs, nil
}

func imageOf(e core.Effect) (string, error) {
	var state struct{ Image string }
	if err := json.Unmarshal(e.Before.State, &state); err != nil || state.Image == "" {
		return "", fmt.Errorf("headscale: the update does not say what ran before it: %w", err)
	}
	return state.Image, nil
}

// UndoCheck refuses what the undo could not do. A server that does not answer can still go back, which may be why
// somebody asks for it.
func (h updateHandler) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	r, err := h.m.deployed(ctx, env)
	if err != nil {
		return err
	}
	if r.Phase != wire.PhaseReady {
		return refuse(errcode.HeadscaleNotReady, "%s", h.m.trouble(ctx, env, r))
	}
	if err := h.m.refuseHeld(ctx); err != nil {
		return err
	}
	for _, e := range effects {
		if e.State != core.EffectMade {
			continue
		}
		image, err := imageOf(e)
		if err != nil {
			return err
		}
		if _, err := h.m.d.docker.InspectImage(ctx, image); dockerapi.IsNotFound(err) {
			return refuse(errcode.DockerImageGone, "the image of Headscale %s is no longer on this host; pull %s on the Docker tab, then undo the update", releaseOf(image), image)
		} else if err != nil {
			return dockerError("look for the image "+image, err)
		}
	}
	return nil
}

// Inverse has the release before run on the present data, so that nobody is lost who joined since: every release of one
// minor release runs on the data of every other.
func (h updateHandler) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	image, err := imageOf(e)
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	r, err := h.m.deployed(ctx, env)
	if err == nil {
		err = h.m.refuseHeld(ctx)
	}
	if err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	r.Phase = wire.PhaseUpdating
	if err := saveServer(ctx, env.DB, env.Clock.Now(), r); err != nil {
		return core.InverseResult{}, core.Definite(err)
	}
	if err := h.run(ctx, env, *r, image); err != nil {
		back, cancel := context.WithTimeout(context.WithoutCancel(ctx), backTime)
		defer cancel()
		return core.InverseResult{}, errors.Join(err, h.run(back, env, *r, r.Image))
	}
	return core.InverseResult{}, nil
}

// run has the server of r run image on its present data, and records that.
func (h updateHandler) run(ctx context.Context, env core.Env, r row, image string) error {
	if err := h.m.ensureImage(ctx, env, image); err != nil {
		return err
	}
	v, err := h.m.volume(ctx)
	if err != nil {
		return err
	}
	r.Image, r.Phase = image, wire.PhaseReady
	files, err := h.m.config(ctx, env, &r, v)
	if err != nil {
		return err
	}
	if err := h.m.remake(ctx, env, &r, files, nil); err != nil {
		return err
	}
	if err := h.m.begin(ctx, &r); err != nil {
		return err
	}
	return saveServer(ctx, env.DB, env.Clock.Now(), &r)
}
