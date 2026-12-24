package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/dstate"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// The resource nouns of the docker effects. A resource is "<noun>:<identity>";
// a network or volume creation not yet named is "<noun>:?<name>".
const (
	nounContainer = "docker.container"
	nounEndpoint  = "docker.endpoint"
	nounNetwork   = "docker.network"
	nounVolume    = "docker.volume"
)

func containerResource(id string) string { return nounContainer + ":" + id }

func endpointResource(containerID, networkID string) string {
	return nounEndpoint + ":" + containerID + "@" + networkID
}

func networkResource(id string) string { return nounNetwork + ":" + id }

func volumeResource(name string) string { return nounVolume + ":" + name }

// identityOf returns the part of a resource after its noun.
func identityOf(resource string) string {
	_, identity, _ := strings.Cut(resource, ":")
	return identity
}

// dockerEffect is the effect of one Engine call. The post-state is not known
// before the call, so it has no After.
func dockerEffect(kind core.EffectKind, resource string, before json.RawMessage) core.Effect {
	e := core.Effect{
		Kind:       kind,
		Resource:   resource,
		CommitWait: commitWait,
		Before:     core.StateDoc{State: before},
	}
	if kind == core.EffectCreate {
		// The engine refuses a creation whose Before is not the null state.
		e.Before.State = json.RawMessage("null")
		if name, ok := strings.CutPrefix(identityOf(resource), "?"); ok {
			e.Recovery = &core.RecoveryID{Kind: "name", Value: name}
		}
	}
	return e
}

// run journals one Engine call: it records e as intended, makes the call, and
// records it made with the Recorded post-state of the resource do names (or
// e.Resource when do names none). An answer that refuses the call ends it; see
// refused. Any other failure leaves the effect intended for the engine to
// settle as uncertain, because the daemon may still carry the call out.
func (k dk) run(ctx context.Context, env core.Env, e core.Effect, do func(ctx context.Context) (resource string, err error)) error {
	return k.runFrom(ctx, env, e, e.Before.State, do)
}

// runFrom is run for an object whose state is from, which e.Before, the state
// an undo restores, may differ from.
func (k dk) runFrom(ctx context.Context, env core.Env, e core.Effect, from json.RawMessage, do func(ctx context.Context) (resource string, err error)) error {
	seq, err := env.Effects.Intend(ctx, e, nil)
	if err != nil {
		return fmt.Errorf("docker: journal %s: %w", e.Resource, err)
	}
	resource, err := do(ctx)
	if err != nil {
		return k.refused(ctx, env, seq, e, from, err)
	}
	if resource == "" {
		resource = e.Resource
	}
	if strings.HasPrefix(identityOf(resource), "?") {
		return fmt.Errorf("docker: the call that made %s did not name its object", resource)
	}
	made := e
	made.Resource = resource
	made.State = core.EffectIntended
	obs, err := k.observe(ctx, env, made)
	if err != nil {
		return fmt.Errorf("docker: %s is unsettled: %w", resource, err)
	}
	if err := env.Effects.Made(ctx, seq, resource, obs.Current); err != nil {
		return fmt.Errorf("docker: journal %s: %w", resource, err)
	}
	return nil
}

// partlyDone marks the error of a call of several steps, whose refusal does
// not prove that nothing changed, not even as a 4xx answer.
type partlyDone struct{ error }

func (p partlyDone) Unwrap() error { return p.error }

// refused settles the effect seq of a call that failed with err and returns
// the error of the action. A 4xx answer changed nothing. The daemon answers
// other refusals, a host port that is taken among them, with a 5xx, which ends
// the call too but may come after a part of it was done: when the object is
// still in the state from, nothing changed, and otherwise the effect is what
// became of the object. Without an answer, or when the object cannot be read,
// the effect stays intended.
func (k dk) refused(ctx context.Context, env core.Env, seq int, e core.Effect, from json.RawMessage, err error) error {
	var partly partlyDone
	if !dockerapi.IsAnswer(err) {
		return err
	}
	if !dockerapi.IsClientError(err) || errors.As(err, &partly) {
		seen := e
		if e.Kind == core.EffectModify {
			// A modification's Before is in the Restored form.
			seen.State = core.EffectUndone
		}
		obs, obsErr := k.observe(ctx, env, seen)
		switch {
		case obsErr != nil:
			return err
		case dstate.SameState(obs.Current.State, from):
		case e.Kind == core.EffectCreate:
			// Who made an object of that name is not known.
			return err
		default:
			seen.State = core.EffectIntended
			if obs, obsErr = k.observe(ctx, env, seen); obsErr != nil {
				return err
			}
			if madeErr := env.Effects.Made(ctx, seq, e.Resource, obs.Current); madeErr != nil {
				return errors.Join(err, fmt.Errorf("docker: journal %s: %w", e.Resource, madeErr))
			}
			return err
		}
	}
	if skipErr := env.Effects.Skipped(ctx, seq); skipErr != nil {
		return errors.Join(err, fmt.Errorf("docker: journal %s: %w", e.Resource, skipErr))
	}
	return core.Definite(err)
}

// notUndone is the error of an inverse whose Engine call on resource failed
// with err, or nil when the object is in the state the undo wants after all.
// An answer of the daemon ends the call, so it is Definite unless the object
// cannot be read; without one the undo stays uncertain.
func (k dk) notUndone(ctx context.Context, env core.Env, e core.Effect, err error) error {
	if !dockerapi.IsAnswer(err) {
		return err
	}
	if !dockerapi.IsClientError(err) {
		e.State = core.EffectUndoing
		obs, obsErr := k.observe(ctx, env, e)
		if obsErr != nil {
			return err
		}
		if dstate.SameState(obs.Current.State, e.Before.State) {
			return nil
		}
	}
	return core.Definite(err)
}

// engineError maps the dockerapi errors an action must tell its caller about
// to coded errors and returns any other error unchanged. The input stays the
// cause, so a Definite input stays Definite, and one that has a code keeps it.
func engineError(kind, name string, err error) error {
	var coded *errcode.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &coded):
		return err
	case errors.Is(err, dockerapi.ErrUnavailable):
		return errcode.Wrap(errcode.DockerEngineUnavailable, err, "the Docker Engine is not reachable")
	case dockerapi.IsNotFound(err):
		return errcode.Wrap(errcode.NotFound, err, kind+" "+name+" not found")
	case errors.Is(err, dockerapi.ErrEmptyID):
		return errcode.Wrap(errcode.InvalidInput, err, kind+" name or id is empty")
	case dockerapi.IsAnswer(err):
		return engine.Refused(strings.TrimSpace(kind+" "+name), err)
	default:
		return err
	}
}
