package docker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/dstate"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// sharedNetwork is the container, by ID, whose network one with this network mode
// uses. When that one stops, the network is gone for both, and the user of it gets
// the new one only when it starts again itself.
func sharedNetwork(mode string) (id string, ok bool) { return strings.CutPrefix(mode, "container:") }

const usesGone = " uses the network of a container that no longer exists"

// refuseGone refuses to start c when the container whose network it uses is gone.
// Docker has that one by its ID, so c never starts again, and a restart would only
// stop it.
func (k dk) refuseGone(ctx context.Context, c dockerapi.ContainerJSON) error {
	if _, _, gone := k.networkOf(ctx, c); !gone {
		return nil
	}
	return core.Definite(errcode.New(errcode.DockerNotPossible, "container "+containerName(c)+usesGone+", so it cannot start again; make it anew, with an up when a Compose project declares it"))
}

// networkUsers are the containers, sorted by name, that use the network of one of
// owners.
func (k dk) networkUsers(ctx context.Context, owners ...dockerapi.ContainerJSON) ([]dockerapi.ContainerJSON, error) {
	if len(owners) == 0 {
		return nil, nil
	}
	list, err := k.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true})
	if err != nil {
		return nil, engineError("container", "list", err)
	}
	var users []dockerapi.ContainerJSON
	for _, s := range list {
		id, ok := sharedNetwork(s.HostConfig.NetworkMode)
		if !ok || !slices.ContainsFunc(owners, func(o dockerapi.ContainerJSON) bool { return o.ID == id }) {
			continue
		}
		c, err := k.d.docker.InspectContainer(ctx, s.ID)
		if dockerapi.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, engineError("container", s.ID, err)
		}
		users = append(users, c)
	}
	slices.SortFunc(users, func(a, b dockerapi.ContainerJSON) int { return strings.Compare(containerName(a), containerName(b)) })
	return users, nil
}

// ownerIn is the one of owners whose network user uses.
func ownerIn(owners []dockerapi.ContainerJSON, user dockerapi.ContainerJSON) (dockerapi.ContainerJSON, bool) {
	id, _ := sharedNetwork(user.HostConfig.NetworkMode)
	i := slices.IndexFunc(owners, func(o dockerapi.ContainerJSON) bool { return o.ID == id })
	if i < 0 {
		return dockerapi.ContainerJSON{}, false
	}
	return owners[i], true
}

// reconnectable reports whether a restart that nobody asked for leaves c as it was
// but for its network: a paused one would run on, and one of another module is for
// that one to restart. Docker itself starts one again that is restarting.
func reconnectable(c dockerapi.ContainerJSON) bool {
	return c.State.Running && !c.State.Paused && !c.State.Restarting && ownerOf(c.Config.Labels) == ""
}

// userLines say what becomes of those of users that run when the ones of owners
// whose network they use start again.
func userLines(owners, users []dockerapi.ContainerJSON) []core.DiffLine {
	var lines []core.DiffLine
	for _, u := range users {
		owner, _ := ownerIn(owners, u)
		uses := "container " + containerName(u) + " uses the network of container " + containerName(owner)
		switch {
		case reconnectable(u):
			lines = append(lines, core.DiffLine{Op: "+", Text: uses + ", and is restarted after it"})
		case u.State.Running && !u.State.Restarting:
			lines = append(lines, core.DiffLine{Op: "-", Text: uses + untilRestarted})
		}
	}
	return lines
}

const untilRestarted = ", and has none from then on until you restart it"

// furtherLines name the running containers that use the network of one of users, or
// of one that does, and are not among users: with users they lose it, and nothing
// restarts them after these.
func (k dk) furtherLines(ctx context.Context, users []dockerapi.ContainerJSON) ([]core.DiffLine, error) {
	var lines []core.DiffLine
	known := slices.Clone(users)
	for next := users; len(next) > 0; known = append(known, next...) {
		all, err := k.networkUsers(ctx, next...)
		if err != nil {
			return nil, err
		}
		further := slices.DeleteFunc(notIn(known, all), func(u dockerapi.ContainerJSON) bool { return !u.State.Running || u.State.Restarting })
		for _, u := range further {
			owner, _ := ownerIn(next, u)
			lines = append(lines, core.DiffLine{Op: "-", Text: "container " + containerName(u) + " uses the network of container " + containerName(owner) + untilRestarted})
		}
		next = further
	}
	return lines, nil
}

// lostLines say of users that the ones of owners whose network they use are made
// anew or removed: Docker has that one by its ID.
func lostLines(owners, users []dockerapi.ContainerJSON, when string) []core.DiffLine {
	var lines []core.DiffLine
	for _, u := range users {
		owner, _ := ownerIn(owners, u)
		lines = append(lines, core.DiffLine{Op: "-", Text: "container " + containerName(u) + " uses the network of container " + containerName(owner) +
			": " + when + ", it has none and does not start again until it is made anew too"})
	}
	return lines
}

const (
	onceRecreated = "once that one is recreated"
	onceRemoved   = "once that one is removed"
)

// ownTimeout gives a container the time to stop that it was made with, as Compose
// does.
const ownTimeout time.Duration = -1

// restartAll restarts cs side by side, since each may take as long to stop as the
// time a change of a container has left. The errors are in the order of cs.
func (k dk) restartAll(ctx context.Context, cs []dockerapi.ContainerJSON, timeout time.Duration) []error {
	errs := make([]error, len(cs))
	var wg sync.WaitGroup
	for i, c := range cs {
		wg.Go(func() {
			// A backup may have stopped it since the change was planned.
			if errs[i] = k.refuseHeld(ctx, c); errs[i] == nil {
				errs[i] = k.d.docker.RestartContainer(ctx, c.ID, timeout)
			}
		})
	}
	wg.Wait()
	return errs
}

// notReconnected is the first of errs, those of restartAll for users, after done,
// which says what went well.
func notReconnected(done string, users []dockerapi.ContainerJSON, errs []error) error {
	for i, err := range errs {
		if err == nil {
			continue
		}
		name := containerName(users[i])
		e := errcode.From(engineError("container", name, err))
		// Around e and not err, whose refusal by a backup is Definite: done is changed.
		return errcode.Wrap(e.Code, e, fmt.Sprintf("%s, but container %s, which uses the network of another one, was not restarted after it and has none now: %s", done, name, e.Detail))
	}
	return nil
}

// notReconnectedEither is runErr, that of a restart, with what cutErr, the error of
// reconnectCutOff after it, says too.
func notReconnectedEither(runErr, cutErr error) error {
	e, cut := errcode.From(runErr), errcode.From(cutErr)
	if cutErr == nil || cut.Detail == "" {
		return errors.Join(runErr, cutErr)
	}
	code := e.Code
	if !code.AdminDetail() {
		code = cut.Code
	}
	return errcode.Wrap(code, errors.Join(runErr, cutErr), e.Detail+"; "+cut.Detail)
}

// reconnect restarts users, which use the network of a container that has just
// started, and journals that.
func (k dk) reconnect(ctx context.Context, env core.Env, done string, users []dockerapi.ContainerJSON) error {
	effects, err := k.intendRestarts(ctx, env, users)
	if err != nil {
		return err
	}
	errs := k.restartAll(ctx, users, stopTimeout)
	for i, err := range errs {
		// Of a call without an answer the engine settles the effect.
		if err != nil && !dockerapi.IsAnswer(err) && !core.IsDefinite(err) {
			continue
		}
		if err := k.settleRestart(ctx, env, effects[i:i+1], err != nil); err != nil {
			return err
		}
	}
	return notReconnected(done, users, errs)
}

// finishRestart restarts the containers of r, as they were in was, that Compose
// did not restart before its restart failed with runErr. Its error is nil when all
// that Compose failed on was a container that uses the network of another one by
// its name: Compose knows no order between the two, and Docker does not start the
// one while the other is stopped.
func (k dk) finishRestart(ctx context.Context, env core.Env, r composeRun, was []dockerapi.ContainerJSON, runErr error) error {
	var left, failed []dockerapi.ContainerJSON
	outran := false
	for _, c := range was {
		if s, ok := r.Config.Services[serviceOf(c.Config.Labels)]; !ok || s.Containers() == 0 {
			continue
		}
		now, err := k.d.docker.InspectContainer(ctx, c.ID)
		if err == nil && now.State.StartedAt != c.State.StartedAt {
			continue
		}
		_, shares := ownerIn(was, c)
		outran = outran || shares && err == nil && c.State.Running && !now.State.Running
		left = append(left, c)
	}
	if len(left) == 0 {
		return runErr
	}
	// why has a reason for each of failed.
	var why []*errcode.Error
	for {
		waiting := slices.Concat(left, failed)
		next := slices.DeleteFunc(slices.Clone(left), func(c dockerapi.ContainerJSON) bool {
			_, waits := ownerIn(waiting, c)
			return waits
		})
		ordered := slices.DeleteFunc(slices.Clone(next), func(c dockerapi.ContainerJSON) bool {
			return slices.ContainsFunc(waiting, func(on dockerapi.ContainerJSON) bool {
				return restartsAfter(c.Config.Labels, serviceOf(on.Config.Labels))
			})
		})
		// Nothing keeps files from having each of two wait for the other, one for its
		// network by a name and one by depends_on. The network counts then.
		if len(ordered) > 0 || len(failed) > 0 {
			next = ordered
		}
		if len(next) == 0 {
			break
		}
		left = notIn(next, left)
		for i, err := range k.restartAll(ctx, next, ownTimeout) {
			if err == nil {
				continue
			}
			failed = append(failed, next[i])
			why = append(why, errcode.From(engineError("container", containerName(next[i]), err)))
		}
	}
	name := r.Project.Name
	switch {
	case len(why) == 0 && outran:
		return nil
	case len(why) == 0:
		e := errcode.From(runErr)
		return errcode.Wrap(e.Code, runErr, "the containers of project "+name+" were restarted, but "+e.Detail)
	}
	var says []string
	for _, c := range slices.Concat(failed, left) {
		what := " was not restarted"
		if now, err := k.d.docker.InspectContainer(ctx, c.ID); err == nil && !now.State.Running {
			what = " is stopped now"
		}
		says = append(says, "container "+containerName(c)+what)
	}
	text := "project " + name + " was not restarted completely: " + strings.Join(says, ", ")
	code := errcode.From(runErr).Code
	var errs []error
	for _, e := range why {
		errs = append(errs, e)
		if e.Code == errcode.Internal {
			env.Log.Error("docker: finish the restart of a project", "project", name, "error", e)
			continue
		}
		text += "; " + e.Detail
		if !code.AdminDetail() {
			code = e.Code
		}
	}
	// Around errors without the mark of a Definite one, as in notReconnected.
	return errcode.Wrap(code, errors.Join(errs...), text)
}

// usersFirst has each of cs that uses the network of another one before that one. An
// undo goes from the last effect to the first, and so starts the owner first.
func usersFirst(cs []dockerapi.ContainerJSON) []dockerapi.ContainerJSON {
	depth := map[string]int{}
	for _, c := range cs {
		for at, ok := ownerIn(cs, c); ok; at, ok = ownerIn(cs, at) {
			depth[c.ID]++
		}
	}
	out := slices.Clone(cs)
	slices.SortStableFunc(out, func(a, b dockerapi.ContainerJSON) int { return depth[b.ID] - depth[a.ID] })
	return out
}

// intendRestarts journals that the running ones of cs are about to be restarted.
func (k dk) intendRestarts(ctx context.Context, env core.Env, cs []dockerapi.ContainerJSON) ([]restarted, error) {
	var effects []restarted
	for _, c := range usersFirst(cs) {
		if !c.State.Running {
			continue
		}
		before, err := dstate.ContainerRunning(c.ID, c.Created, true)
		if err != nil {
			return nil, fmt.Errorf("docker: render container %s: %w", c.ID, err)
		}
		seq, err := env.Effects.Intend(ctx, dockerEffect(core.EffectModify, containerResource(c.ID), before), nil)
		if err != nil {
			return nil, fmt.Errorf("docker: journal %s: %w", containerResource(c.ID), err)
		}
		effects = append(effects, restarted{seq: seq, was: c})
	}
	return effects, nil
}

// cutOff are those of users, as they and owners were before a run of Compose, that
// the run left without a network: their owner has started since, and they did not
// after it. A restart also starts the stopped ones of owners, the containers of its
// project, and one of these may have started before its owner stopped.
func (k dk) cutOff(ctx context.Context, owners, users []dockerapi.ContainerJSON, restart bool) ([]dockerapi.ContainerJSON, error) {
	var out []dockerapi.ContainerJSON
	for _, u := range users {
		was, ok := ownerIn(owners, u)
		started := restart && len(notIn(owners, []dockerapi.ContainerJSON{u})) == 0
		if !ok || !started && !reconnectable(u) {
			continue
		}
		owner, err := k.d.docker.InspectContainer(ctx, was.ID)
		if err == nil && owner.State.Running && owner.State.StartedAt != was.State.StartedAt {
			var now dockerapi.ContainerJSON
			now, err = k.d.docker.InspectContainer(ctx, u.ID)
			if err == nil && reconnectable(now) && (now.State.StartedAt == u.State.StartedAt || startedBefore(now, owner)) {
				out = append(out, now)
			}
		}
		if err != nil && !dockerapi.IsNotFound(err) {
			return nil, engineError("container", containerName(u), err)
		}
	}
	return out, nil
}

// reconnectCutOff restarts what cutOff finds of users and, after a restart, then what
// lost its network by that, each container once.
func (k dk) reconnectCutOff(ctx context.Context, done string, owners, users []dockerapi.ContainerJSON, restart bool) error {
	for left := users; ; {
		cut, err := k.cutOff(ctx, owners, left, restart)
		if err != nil || len(cut) == 0 {
			return err
		}
		// One whose owner is cut off too would lose its network again.
		cut = slices.DeleteFunc(slices.Clone(cut), func(c dockerapi.ContainerJSON) bool {
			_, waits := ownerIn(cut, c)
			return waits
		})
		if err := notReconnected(done, cut, k.restartAll(ctx, cut, ownTimeout)); err != nil || !restart {
			return err
		}
		left = notIn(cut, left)
	}
}

func startedBefore(a, b dockerapi.ContainerJSON) bool {
	at := func(c dockerapi.ContainerJSON) time.Time {
		t, _ := time.Parse(time.RFC3339Nano, c.State.StartedAt)
		return t
	}
	return at(a).Before(at(b))
}

// startAgain starts container id for an undo, and then restarts the containers that
// had no network while it was stopped, each with timeout to stop. That one of these
// fails is in the agent's log alone, because the container that the undo is of is
// back.
func (k dk) startAgain(ctx context.Context, env core.Env, id string, timeout time.Duration) error {
	started, err := k.d.docker.StartContainer(ctx, id)
	if err != nil || !started {
		return err
	}
	users, err := k.networkUsers(ctx, dockerapi.ContainerJSON{ID: id})
	users = slices.DeleteFunc(users, func(u dockerapi.ContainerJSON) bool {
		return !reconnectable(u) || k.refuseHeld(ctx, u) != nil
	})
	if err == nil {
		err = notReconnected("container "+id+" runs again", users, k.restartAll(ctx, users, timeout))
	}
	if err != nil {
		env.Log.Error("docker: restart the containers that use the network of one that an undo started", "container", id, "error", err)
	}
	return nil
}
