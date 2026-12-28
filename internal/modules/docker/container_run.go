package docker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/dstate"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// containerOp is the run-state change one of the three container actions makes.
type containerOp int

const (
	opContainerStart containerOp = iota
	opContainerStop
	opContainerRestart
)

func (k dk) containerStart() core.ActionDef {
	return k.containerRunAction(ID+".container.start", "Start a container.", opContainerStart)
}

func (k dk) containerStop() core.ActionDef {
	return k.containerRunAction(ID+".container.stop", "Stop a container.", opContainerStop)
}

func (k dk) containerRestart() core.ActionDef {
	return k.containerRunAction(ID+".container.restart", "Restart a container.", opContainerRestart)
}

func (k dk) containerRunAction(name, summary string, op containerOp) core.ActionDef {
	return core.DefineMutating[ContainerInput, ContainerState](core.ActionSpec{
		Name: name, Summary: summary, Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
		// The containers behind it on a network restart one after the other.
		LockKeys: []string{lockKey}, ApplyTimeout: 45 * time.Second,
	}, runHandler{k: k, op: op})
}

// runHandler starts, stops or restarts one container. Its undo restores the
// running flag the container had before, except that a restart is not
// reversed: its undo only starts the container again if it is stopped. A start and
// a restart then restart the containers that use its network, which have none
// otherwise.
type runHandler struct {
	k  dk
	op containerOp
}

// inspect reads the container in names and refuses one another module owns or
// a backup holds, and to start one that cannot start. Nothing has changed when it
// fails, so every failure is Definite.
func (h runHandler) inspect(ctx context.Context, in ContainerInput) (dockerapi.ContainerJSON, error) {
	if in.Container == "" {
		msg := "container is required"
		return dockerapi.ContainerJSON{}, core.Definite(&errcode.Error{Code: errcode.InvalidInput, Detail: msg,
			Fields: []errcode.FieldError{{Path: "/container", Message: msg}}})
	}
	c, err := h.k.d.docker.InspectContainer(ctx, in.Container)
	if err != nil {
		return dockerapi.ContainerJSON{}, core.Definite(engineError("container", in.Container, err))
	}
	if err := refuseOwned("container", containerName(c), c.Config.Labels); err != nil {
		return dockerapi.ContainerJSON{}, err
	}
	if err := h.k.refuseHeld(ctx, c); err != nil {
		return c, err
	}
	if h.op == opContainerRestart || h.op == opContainerStart && !c.State.Running {
		return c, h.k.refuseStart(ctx, c)
	}
	return c, nil
}

// networkUsers are the containers that use the network of c, or of one that does, what
// the plan says of them, and those that are restarted when this change starts c, which
// a backup must not hold.
func (h runHandler) networkUsers(ctx context.Context, c dockerapi.ContainerJSON) (users []dockerapi.ContainerJSON, lines []core.DiffLine, again []dockerapi.ContainerJSON, err error) {
	if h.op != opContainerRestart && c.State.Running != (h.op == opContainerStop) {
		return nil, nil, nil, nil
	}
	if users, err = h.k.networkUsers(ctx, c); err != nil {
		return nil, nil, nil, core.Definite(err)
	}
	becomes := restarts
	if h.op == opContainerStop {
		becomes = stops
	}
	lines, again, err = h.k.mayReconnect(ctx, []dockerapi.ContainerJSON{c}, users, map[string]fate{c.ID: becomes})
	return users, lines, again, err
}

// containerName is the container's name without Docker's leading "/".
func containerName(c dockerapi.ContainerJSON) string { return strings.TrimPrefix(c.Name, "/") }

func (h runHandler) Plan(ctx context.Context, _ core.Env, in ContainerInput) (core.PlanOutcome, error) {
	c, err := h.inspect(ctx, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	_, lines, _, err := h.networkUsers(ctx, c)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	doc, err := dstate.ContainerRun(c, dstate.Restored)
	if err != nil {
		return core.PlanOutcome{}, fmt.Errorf("docker: render container %s: %w", c.ID, err)
	}
	diff := []core.DiffLine{{Op: " ", Text: "container " + containerName(c) + " (" + c.ID[:min(len(c.ID), 12)] + ")"}}
	diff = append(diff, h.runDiff(c.State.Running)...)
	if h.op == opContainerStop {
		held, err := h.k.heldUsers(ctx, c)
		if err != nil {
			return core.PlanOutcome{}, err
		}
		lines = append(lines, held...)
		if _, _, gone := h.k.networkOf(ctx, c); gone && c.State.Running {
			lines = append(lines, core.DiffLine{Op: "-", Text: "container " + containerName(c) + usesGone + ", and does not start again until it is made anew"})
		}
	}
	for _, l := range lines {
		doc = append(doc, "\n"+l.Text...)
	}
	sum := sha256.Sum256(doc)
	return core.PlanOutcome{Diff: append(diff, lines...), StateHash: hex.EncodeToString(sum[:]), Object: containerName(c)}, nil
}

func (h runHandler) runDiff(running bool) []core.DiffLine {
	change := func(from, to string) []core.DiffLine {
		return []core.DiffLine{{Op: "-", Text: "state: " + from}, {Op: "+", Text: "state: " + to}}
	}
	switch {
	case h.op == opContainerStop && running:
		return change("running", "stopped")
	case h.op == opContainerStop:
		return []core.DiffLine{{Op: " ", Text: "state: stopped (already stopped)"}}
	case !running:
		return change("stopped", "running")
	case h.op == opContainerRestart:
		return []core.DiffLine{{Op: " ", Text: "state: running"},
			{Op: "+", Text: fmt.Sprintf("restart: stop with a %d s timeout, then start", int(stopTimeout.Seconds()))}}
	default:
		return []core.DiffLine{{Op: " ", Text: "state: running (already running)"}}
	}
}

func (h runHandler) Apply(ctx context.Context, env core.Env, in ContainerInput) (ContainerState, error) {
	c, err := h.inspect(ctx, in)
	if err != nil {
		return ContainerState{}, err
	}
	users, _, again, err := h.networkUsers(ctx, c)
	if err != nil {
		return ContainerState{}, err
	}
	before, err := dstate.ContainerRunning(c.ID, c.Created, c.State.Running || h.op == opContainerRestart)
	if err != nil {
		return ContainerState{}, fmt.Errorf("docker: render container %s: %w", c.ID, err)
	}
	from, err := dstate.ContainerRunning(c.ID, c.Created, c.State.Running)
	if err != nil {
		return ContainerState{}, fmt.Errorf("docker: render container %s: %w", c.ID, err)
	}
	resource := containerResource(c.ID)
	err = h.k.runFrom(ctx, env, dockerEffect(core.EffectModify, resource, before), from, func(ctx context.Context) (string, error) {
		var err error
		switch h.op {
		case opContainerStart:
			_, err = h.k.d.docker.StartContainer(ctx, c.ID)
		case opContainerStop:
			_, err = h.k.d.docker.StopContainer(ctx, c.ID, stopTimeout)
		default:
			// The Engine stops the container before it finds that it cannot start it.
			if err = h.k.d.docker.RestartContainer(ctx, c.ID, stopTimeout); err != nil && c.State.Running {
				err = partlyDone{err}
			}
		}
		return resource, err
	})
	if err != nil {
		err = engineError("container", in.Container, err)
		if h.op == opContainerRestart && c.State.Running && dockerapi.IsAnswer(err) {
			if after, inspectErr := h.k.d.docker.InspectContainer(ctx, c.ID); inspectErr == nil && !after.State.Running {
				e := errcode.From(err)
				err = withDetail(errcode.Wrap(e.Code, err, "the container is stopped now and did not start again; "+e.Detail), h.k.withoutNetwork(ctx, users))
			}
		}
		return ContainerState{}, err
	}
	after, err := h.k.d.docker.InspectContainer(ctx, c.ID)
	if err != nil {
		return ContainerState{}, engineError("container", in.Container, err)
	}
	// One that ended at once has no network to give, and Verify says that it did.
	if h.op != opContainerStop && after.State.Running {
		effects, err := h.k.intendRestarts(ctx, env, again)
		if err != nil {
			return ContainerState{}, err
		}
		err = h.k.reconnect(ctx, "container "+containerName(after)+" runs", []dockerapi.ContainerJSON{c}, users, stopTimeout)
		// The engine settles the effects of a call without an answer.
		if errors.As(err, &unanswered{}) {
			return ContainerState{}, err
		}
		if err := errors.Join(err, h.k.settleRestart(ctx, env, effects, err != nil)); err != nil {
			return ContainerState{}, err
		}
	}
	return ContainerState{ID: after.ID, Name: containerName(after), Running: after.State.Running}, nil
}

// Verify checks the container from in alone, because recovery passes the
// zero output.
func (h runHandler) Verify(ctx context.Context, _ core.Env, in ContainerInput, _ ContainerState) error {
	c, err := h.k.d.docker.InspectContainer(ctx, in.Container)
	if err != nil {
		return engineError("container", in.Container, err)
	}
	switch want := h.op != opContainerStop; {
	case c.State.Running == want:
	case want:
		return errcode.New(errcode.DockerNotPossible, fmt.Sprintf("container %s started and ended at once with exit code %d; its log may say why",
			in.Container, c.State.ExitCode))
	default:
		return fmt.Errorf("docker: container %s is %s, want %s", in.Container, runWord(c.State.Running), runWord(want))
	}
	return nil
}

func runWord(running bool) string {
	if running {
		return "running"
	}
	return "stopped"
}

func (h runHandler) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	return h.k.observe(ctx, env, e)
}

func (h runHandler) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	return h.k.checkUndo(ctx, env, effects)
}

// Inverse leaves the container in the running state its effect's Before
// names. One that it starts gives those that use its network a new one, for which
// they are restarted; it touches nothing else.
func (h runHandler) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	id, ok := strings.CutPrefix(e.Resource, containerResource(""))
	if !ok || id == "" {
		return core.InverseResult{}, fmt.Errorf("docker: %q is not a container", e.Resource)
	}
	var before struct {
		Running *bool `json:"running"`
	}
	if err := json.Unmarshal(e.Before.State, &before); err != nil {
		return core.InverseResult{}, fmt.Errorf("docker: read the state container %s is restored to: %w", id, err)
	}
	if before.Running == nil {
		return core.InverseResult{}, fmt.Errorf("docker: container %s has no running flag to restore", id)
	}
	err := h.k.refuseHeldUndo(ctx, e)
	if err != nil {
		return core.InverseResult{}, err
	}
	if *before.Running {
		err = h.k.startAgain(ctx, env, id, stopTimeout)
	} else {
		_, err = h.k.d.docker.StopContainer(ctx, id, stopTimeout)
	}
	if err != nil {
		return core.InverseResult{}, h.k.notUndone(ctx, env, e, engineError("container", id, err))
	}
	return core.InverseResult{}, nil
}
