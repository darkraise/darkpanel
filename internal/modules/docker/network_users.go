package docker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/dstate"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// sharedNetwork is the container, as ContainerJSON.Is takes it, whose network one
// with this network mode uses. When that one stops, the network is gone for both, and
// the user of it gets the new one only when it starts again itself.
func sharedNetwork(mode string) (ref string, ok bool) { return strings.CutPrefix(mode, "container:") }

const usesGone = " uses the network of a container that no longer exists"

// refuseStart refuses to start c while the container whose network it uses is gone or
// stopped, unless that one is among first, which start before c: Docker refuses it
// too, and a restart would only stop it.
func (k dk) refuseStart(ctx context.Context, c dockerapi.ContainerJSON, first ...string) error {
	ref, ok := sharedNetwork(c.HostConfig.NetworkMode)
	if !ok {
		return nil
	}
	name := "container " + containerName(c)
	owner, err := k.d.docker.InspectContainer(ctx, ref)
	switch {
	case dockerapi.IsNotFound(err):
		return core.Definite(errcode.New(errcode.DockerNotPossible, name+usesGone+", so it cannot start again; make it anew, with an up when a Compose project declares it"))
	case err != nil || owner.State.Running || slices.Contains(first, owner.ID):
		return nil
	}
	return core.Definite(errcode.New(errcode.DockerNotPossible, name+" uses the network of container "+containerName(owner)+", which is stopped, so it cannot start; start that one first"))
}

// networkUsers are the containers that use the network of one of owners, and those
// that use the network of one of these: each comes after the one whose network it uses,
// and otherwise they are sorted by name.
func (k dk) networkUsers(ctx context.Context, owners ...dockerapi.ContainerJSON) ([]dockerapi.ContainerJSON, error) {
	if len(owners) == 0 {
		return nil, nil
	}
	list, err := k.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true})
	if err != nil {
		return nil, engineError("container", "list", err)
	}
	var users []dockerapi.ContainerJSON
	for next := owners; len(next) > 0; users = append(users, next...) {
		var found []dockerapi.ContainerJSON
		var others []dockerapi.ContainerSummary
		for _, s := range list {
			ref, ok := sharedNetwork(s.HostConfig.NetworkMode)
			if !ok || !slices.ContainsFunc(next, func(o dockerapi.ContainerJSON) bool { return o.Is(ref) }) {
				others = append(others, s)
				continue
			}
			c, err := k.d.docker.InspectContainer(ctx, s.ID)
			if dockerapi.IsNotFound(err) {
				continue
			}
			if err != nil {
				return nil, engineError("container", s.ID, err)
			}
			found = append(found, c)
		}
		list, next = others, found
	}
	depth := depths(slices.Concat(owners, users))
	slices.SortFunc(users, func(a, b dockerapi.ContainerJSON) int {
		return cmp.Or(depth[a.ID]-depth[b.ID], strings.Compare(containerName(a), containerName(b)))
	})
	return users, nil
}

// depths is how many of cs stand one behind the other before each, by its ID, since it
// uses the network of the next one.
func depths(cs []dockerapi.ContainerJSON) map[string]int {
	depth := map[string]int{}
	for _, c := range cs {
		n := 0
		// Two may name each other, though neither ever starts.
		for at, ok := ownerIn(cs, c); ok && n < len(cs); at, ok = ownerIn(cs, at) {
			n++
		}
		depth[c.ID] = n
	}
	return depth
}

// ownerIn is the one of owners whose network user uses.
func ownerIn(owners []dockerapi.ContainerJSON, user dockerapi.ContainerJSON) (dockerapi.ContainerJSON, bool) {
	ref, ok := sharedNetwork(user.HostConfig.NetworkMode)
	i := slices.IndexFunc(owners, func(o dockerapi.ContainerJSON) bool { return ok && o.Is(ref) })
	if i < 0 {
		return dockerapi.ContainerJSON{}, false
	}
	return owners[i], true
}

// byName reports whether Docker has owner, whose network user uses, by the name, so
// that another one may take its place.
func byName(owner, user dockerapi.ContainerJSON) bool {
	ref, _ := sharedNetwork(user.HostConfig.NetworkMode)
	return !owner.HasID(ref)
}

// reconnectable reports whether a restart that nobody asked for leaves c as it was
// but for its network: a paused one would run on, and one of another module is for
// that one to restart. Docker itself starts one again that is restarting.
func reconnectable(c dockerapi.ContainerJSON) bool {
	return c.State.Running && !c.State.Paused && !c.State.Restarting && ownerOf(c.Config.Labels) == ""
}

// fate is what a change does to a container, or to the network that it uses.
type fate int

const (
	stays    fate = iota
	restarts      // it starts, or starts again
	remade        // another one takes its name
	removed
	stops
	loses // it runs on without a network
)

// networkLines say what becomes of users, as networkUsers has them for owners, when a
// change does to the containers what fates has for them by their ID. again are those
// that reconnect restarts then.
func networkLines(owners, users []dockerapi.ContainerJSON, fates map[string]fate) (lines []core.DiffLine, again []dockerapi.ContainerJSON) {
	all, now := slices.Concat(owners, users), maps.Clone(fates)
	for _, u := range users {
		owner, _ := ownerIn(all, u)
		// The change itself sees to one that it starts or makes after the other.
		if fates[u.ID] == removed || fates[u.ID] != stays && fates[owner.ID] != stays {
			continue
		}
		op, text, becomes := "-", ", and has none from then on until you restart it", loses
		switch f := now[owner.ID]; {
		case f == stays:
			continue
		case f == remade && !byName(owner, u):
			text = ": once that one is recreated, it has none and does not start again until it is made anew too"
		case f == removed && !byName(owner, u):
			text = ": once that one is removed, it has none and does not start again until it is made anew too"
		case f == removed:
			text = ": once that one is removed, it has none and does not start again until there is another one of that name"
		case !u.State.Running || u.State.Restarting:
			continue
		case f == stops:
			text, becomes = ", and has none until both have started again", stops
		case f == loses:
			text = ", and has none from then on: first give that one its network again, then restart this one, or make it anew when that one was made anew"
		case reconnectable(u):
			op, text, becomes = "+", ", and is restarted after it", restarts
			again = append(again, u)
		}
		lines = append(lines, core.DiffLine{Op: op, Text: "container " + containerName(u) + " uses the network of container " + containerName(owner) + text})
		now[u.ID] = becomes
	}
	return lines, again
}

// mayReconnect is networkLines, and refuses when a backup holds one of again.
func (k dk) mayReconnect(ctx context.Context, owners, users []dockerapi.ContainerJSON, fates map[string]fate) (lines []core.DiffLine, again []dockerapi.ContainerJSON, err error) {
	lines, again = networkLines(owners, users, fates)
	for _, u := range again {
		if err := k.refuseHeld(ctx, u); err != nil {
			return nil, nil, err
		}
	}
	return lines, again, nil
}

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

// unanswered marks the error of a restart that the daemon may still carry out.
type unanswered struct{ error }

func (u unanswered) Unwrap() error { return u.error }

// reconnect restarts those of users, as they and owners were before a change, that the
// change left without a network, each once, after the one whose network it uses, and
// with timeout to stop. done says what went well before.
func (k dk) reconnect(ctx context.Context, done string, owners, users []dockerapi.ContainerJSON, timeout time.Duration) error {
	all, left := slices.Concat(owners, users), users
	var failed []dockerapi.ContainerJSON
	var first error
	for {
		cut, err := k.cutOff(ctx, all, left)
		if err != nil {
			return err
		}
		// One whose owner is cut off too would lose its network again.
		next := slices.DeleteFunc(slices.Clone(cut), func(c dockerapi.ContainerJSON) bool {
			_, waits := ownerIn(cut, c)
			return waits
		})
		if len(next) == 0 {
			break
		}
		// A restart that the deadline cuts off would leave the host's Docker locked.
		if end, ok := ctx.Deadline(); ok && time.Until(end) < max(timeout, stopTimeout)+3*time.Second {
			failed = append(failed, next...)
			first = cmp.Or(first, error(errcode.New(errcode.DockerNotPossible, "the change had no time left for it; restart it now")))
			break
		}
		for i, err := range k.restartAll(ctx, next, timeout) {
			if err == nil {
				continue
			}
			lost := !dockerapi.IsAnswer(err) && !core.IsDefinite(err)
			if err = engineError("container", containerName(next[i]), err); lost {
				err = unanswered{err}
			}
			if failed = append(failed, next[i]); first == nil || lost {
				failed[0], failed[len(failed)-1], first = failed[len(failed)-1], failed[0], err
			}
		}
		left = notIn(next, left)
	}
	if first == nil {
		return nil
	}
	// Docker stops a container before it finds that it cannot start it.
	says := func(c dockerapi.ContainerJSON, stopped, runs string) string {
		if now, err := k.d.docker.InspectContainer(ctx, c.ID); err == nil && !now.State.Running {
			return stopped
		}
		return runs
	}
	e := errcode.From(first)
	text := fmt.Sprintf("%s, but container %s, which uses the network of another one, %s: %s", done, containerName(failed[0]),
		says(failed[0], "is stopped now and did not start again", "was not restarted after it and has none now"), e.Detail)
	for _, c := range failed[1:] {
		text += "; container " + containerName(c) + says(c, " is stopped now", " was not restarted either")
	}
	if also := k.withoutNetwork(ctx, users, failed...); also != "" {
		text += "; " + also
	}
	// Around e and not the refusal by a backup, which is Definite: done is changed.
	err := error(errcode.Wrap(e.Code, e, text))
	if lost := (unanswered{}); errors.As(first, &lost) {
		err = unanswered{err}
	}
	return err
}

// withoutNetwork names those of users that run without a network now and are not among
// known, "" for none.
func (k dk) withoutNetwork(ctx context.Context, users []dockerapi.ContainerJSON, known ...dockerapi.ContainerJSON) string {
	var names []string
	cut := map[string]bool{}
	for _, u := range users {
		c, err := k.d.docker.InspectContainer(ctx, u.ID)
		if err != nil || c.State.Restarting {
			continue
		}
		owner, lost, _ := k.networkOf(ctx, c)
		if lost = lost || c.State.Running && cut[owner]; !lost {
			continue
		}
		cut[containerName(c)] = true
		if !slices.ContainsFunc(known, func(o dockerapi.ContainerJSON) bool { return o.ID == c.ID }) {
			names = append(names, containerName(c))
		}
	}
	switch len(names) {
	case 0:
		return ""
	case 1:
		return "container " + names[0] + " runs without a network now"
	}
	return "containers " + strings.Join(names, ", ") + " run without a network now"
}

// withDetail is err with text, what else became of the host, after what it says.
func withDetail(err error, text string) error {
	if text == "" {
		return err
	}
	e := errcode.From(err)
	return errcode.Wrap(e.Code, err, e.Detail+"; "+text)
}

// notReconnectedEither is runErr, that of a change, with what cutErr, the error of
// reconnect after it, says too.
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

// finishRestart restarts the containers of r, as they were in was, that Compose
// did not restart before its restart failed with runErr. Its error is nil when all
// that Compose failed on was a container that uses the network of another one by
// its name, whether it ran before or not: Compose knows no order between the two, and
// Docker does not start the one while the other is stopped.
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
		outran = outran || shares && err == nil && !now.State.Running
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
	// Around errors without the mark of a Definite one, as in reconnect.
	return errcode.Wrap(code, errors.Join(errs...), text)
}

// usersFirst has each of cs that uses the network of another one before that one. An
// undo goes from the last effect to the first, and so starts the owner first.
func usersFirst(cs []dockerapi.ContainerJSON) []dockerapi.ContainerJSON {
	depth, out := depths(cs), slices.Clone(cs)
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

// cutOff are those of users, as they and owners were before a change, that it left
// without a network: the container whose network they use started since, or another one
// of its name did, and they did not after it.
func (k dk) cutOff(ctx context.Context, owners, users []dockerapi.ContainerJSON) ([]dockerapi.ContainerJSON, error) {
	var out []dockerapi.ContainerJSON
	for _, u := range users {
		was, ok := ownerIn(owners, u)
		if !ok {
			continue
		}
		ref, _ := sharedNetwork(u.HostConfig.NetworkMode)
		owner, err := k.d.docker.InspectContainer(ctx, ref)
		if err == nil && owner.State.Running && (!was.State.Running || owner.State.StartedAt != was.State.StartedAt) {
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
	was, err := k.d.docker.InspectContainer(ctx, id)
	if err != nil {
		return err
	}
	users, usersErr := k.networkUsers(ctx, was)
	started, err := k.d.docker.StartContainer(ctx, id)
	if err != nil || !started {
		return err
	}
	if usersErr == nil {
		usersErr = k.reconnect(ctx, "container "+containerName(was)+" runs again", []dockerapi.ContainerJSON{was}, users, timeout)
	}
	if usersErr != nil {
		env.Log.Error("docker: restart the containers that use the network of one that an undo started", "container", id, "error", usersErr)
	}
	return nil
}
