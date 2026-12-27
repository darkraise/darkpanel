package backups

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// container is one of the host's containers as a run or a restore meets it.
type container struct {
	dockerapi.ContainerJSON
	// level is 0 for one that goes on, 1 for one that goes down and needs none
	// of the others to start again, and else one more than the highest of
	// those it needs.
	level int
	// shares says whose network, processes or IPC it uses, when it goes down
	// only for that.
	shares string
}

// name is c as a person knows it.
func (c container) name() string {
	return cmp.Or(strings.TrimPrefix(c.Name, "/"), c.ID[:min(len(c.ID), 12)])
}

// need is a container, by its ID, short or not, or its name, that another does not start without,
// and what of it the other uses, "" when it is only linked to it.
type need struct{ of, what string }

// needs are the containers that must run before c starts. Once one was
// stopped, c is without the network, processes or IPC it used of it until c
// itself starts again.
func (c container) needs() []need {
	var out []need
	for _, n := range []need{{c.HostConfig.NetworkMode, "network"}, {c.HostConfig.PidMode, "processes"}, {c.HostConfig.IpcMode, "IPC"}} {
		if ref, ok := strings.CutPrefix(n.of, "container:"); ok {
			out = append(out, need{strings.TrimPrefix(ref, "/"), n.what})
		}
	}
	for _, link := range c.HostConfig.Links {
		name, _, _ := strings.Cut(link, ":")
		out = append(out, need{of: strings.TrimPrefix(name, "/")})
	}
	return out
}

func (c container) mounts(volume string) bool {
	return slices.ContainsFunc(c.Mounts, func(m dockerapi.MountPoint) bool { return m.Type == "volume" && m.Name == volume })
}

// unstoppable says how a stop and a start would not leave c as it was, "" when
// they do. running has the containers that run, as a need has them.
func (c container) unstoppable(running map[string]int) string {
	switch {
	case c.HostConfig.AutoRemove:
		return "was started with --rm, so stopping it would remove it"
	case c.Config.Labels["com.docker.swarm.task.id"] != "":
		return "belongs to a Swarm service, which would start another in its place"
	case c.State.Paused:
		return "is paused, and would no longer be once it was started again"
	}
	for _, n := range c.needs() {
		if _, ok := running[n.of]; ok {
			continue
		}
		if n.what == "" {
			return "is linked to a container that does not run, so it would not start again"
		}
		return "uses the " + n.what + " of a container that does not run, so it would not start again"
	}
	return ""
}

// containersOf are the containers that a list with opts has, in its order.
func containersOf(ctx context.Context, docker *dockerapi.Client, opts dockerapi.ListContainersOptions) ([]container, error) {
	ctx, cancel := context.WithTimeout(ctx, lookLimit)
	defer cancel()
	list, err := docker.ListContainers(ctx, opts)
	if err != nil {
		return nil, err
	}
	out := make([]container, 0, len(list))
	for _, s := range list {
		c, err := docker.InspectContainer(ctx, s.ID)
		switch {
		case dockerapi.IsNotFound(err):
			// Removed since it was listed.
		case err != nil:
			return nil, err
		default:
			out = append(out, container{ContainerJSON: c})
		}
	}
	return out, nil
}

// mounting are the containers that mount volume, running or not.
func mounting(ctx context.Context, docker *dockerapi.Client, volume string) ([]container, error) {
	list, err := containersOf(ctx, docker, dockerapi.ListContainersOptions{All: true, Filters: dockerapi.Filters{"volume": {volume}}})
	if err != nil {
		return nil, fmt.Errorf("list the containers that mount volume %s: %w", volume, err)
	}
	return list, nil
}

// volumeUse is who uses a volume that a run or a restore stops containers
// for.
type volumeUse struct {
	// keys are the lock keys (projectKeys) of the volume's own project, of the
	// containers that mount it and of those of stop.
	keys []string
	// stop are the running containers that go down meanwhile, in the order
	// they start in again: those that mount the volume, and those that use the
	// network, processes or IPC of one that goes down.
	stop []container
	// cannot says which of stop cannot go down, since a stop and a start would
	// not leave them as they were, and why; "" when all can.
	cannot string
}

// usersOf looks who uses volume now.
func usersOf(ctx context.Context, docker *dockerapi.Client, volume string) (volumeUse, error) {
	v, err := docker.InspectVolume(ctx, volume)
	if err != nil {
		return volumeUse{}, fmt.Errorf("inspect volume %s: %w", volume, err)
	}
	users, err := mounting(ctx, docker, volume)
	if err != nil {
		return volumeUse{}, err
	}
	var u volumeUse
	if slices.ContainsFunc(users, func(c container) bool { return c.State.Running }) {
		running, err := containersOf(ctx, docker, dockerapi.ListContainersOptions{})
		if err != nil {
			return volumeUse{}, fmt.Errorf("list the running containers: %w", err)
		}
		u.stop, u.cannot = goingDown(running, volume)
	}
	u.keys = projectKeys(v.Labels[composeProjectLabel], slices.Concat(users, u.stop))
	return u, nil
}

// volumeUsers is usersOf with the host's Docker.
func volumeUsers(ctx context.Context, volume string) (volumeUse, error) {
	docker := newDocker()
	defer docker.Close()
	return usersOf(ctx, docker, volume)
}

// goingDown picks of the running containers those that a stop of the users of
// volume takes down, and says which of them cannot go down, as in volumeUse.
func goingDown(running []container, volume string) (down []container, cannot string) {
	at := map[string]int{}
	for i, c := range running {
		at[c.ID[:min(len(c.ID), 12)]], at[c.ID], at[strings.TrimPrefix(c.Name, "/")] = i, i, i
	}
	// No chain of containers that need each other is longer than all of them.
	for range running {
		for i := range running {
			c := &running[i]
			if c.level == 0 && c.mounts(volume) {
				c.level = 1
			}
			for _, n := range c.needs() {
				j, ok := at[n.of]
				if !ok || running[j].level == 0 || c.level == 0 && n.what == "" {
					continue
				}
				if c.level == 0 {
					c.shares = " (uses the " + n.what + " of " + running[j].name() + ")"
				}
				c.level = max(c.level, running[j].level+1)
			}
		}
	}
	var reasons []string
	for _, c := range running {
		if c.level == 0 {
			continue
		}
		down = append(down, c)
		if why := c.unstoppable(at); why != "" {
			reasons = append(reasons, "container "+c.name()+" "+why)
		}
	}
	slices.SortStableFunc(down, func(a, b container) int { return cmp.Compare(a.level, b.level) })
	return down, strings.Join(reasons, "; ")
}

// missing says that the containers of stop with ids, which somebody else
// removed while they were down, are gone.
func (u volumeUse) missing(ids []string) string {
	var out []string
	for _, c := range u.stop {
		if slices.Contains(ids, c.ID) {
			out = append(out, "container "+c.name()+" no longer exists")
		}
	}
	return strings.Join(out, "; ")
}

// down are the containers of stop in the order they go down in: one that needs
// another first.
func (u volumeUse) down() []container {
	out := slices.Clone(u.stop)
	slices.SortStableFunc(out, func(a, b container) int { return cmp.Compare(b.level, a.level) })
	return out
}

// writers are the running containers but those of stop that can write to
// something at, below or above one of paths.
func writers(ctx context.Context, docker *dockerapi.Client, paths []string, stop []container) ([]container, error) {
	running, err := containersOf(ctx, docker, dockerapi.ListContainersOptions{})
	if err != nil {
		return nil, err
	}
	writes := func(m dockerapi.MountPoint) bool {
		if !m.RW || m.Source == "" {
			return false
		}
		at := hostPath(ctx, docker, m)
		return slices.ContainsFunc(paths, func(p string) bool { return nested(at, p) || nested(p, at) })
	}
	stopped := ids(stop)
	return slices.DeleteFunc(running, func(c container) bool {
		return slices.Contains(stopped, c.ID) || !slices.ContainsFunc(c.Mounts, writes)
	}), nil
}

// hostPath is the directory or file of the host that m mounts.
func hostPath(ctx context.Context, docker *dockerapi.Client, m dockerapi.MountPoint) string {
	if m.Type == "volume" {
		if v, err := docker.InspectVolume(ctx, m.Name); err == nil {
			if at, err := dataOf(m.Name, v); err == nil {
				return at.real
			}
		}
	}
	if at, err := evalSymlinks(m.Source); err == nil {
		return at
	}
	return m.Source
}

// nested reports whether p is dir or lies below it.
func nested(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// silent is what, a question that Docker did not answer, with the reason err as
// everybody who sees a plan may read it. The agent's log has all of it.
func silent(what string, err error) string {
	slog.Warn("backups: "+what, "error", err)
	return what + ": " + engine.ForEveryone(err)
}

// goingOn are the lines of a restore's plan that name the containers which can
// write to paths and are not among stop, and their ids.
func goingOn(ctx context.Context, env core.Env, docker *dockerapi.Client, paths []string, stop []container) ([]core.DiffLine, []string) {
	if firewall.DockerStopped(ctx, env) {
		return nil, nil // no container runs
	}
	switch list, err := writers(ctx, docker, paths, stop); {
	case errors.Is(err, fs.ErrNotExist):
		// A host without Docker has no socket.
		return nil, nil
	case err != nil:
		return []core.DiffLine{{Op: " ", Text: silent("Docker did not say which running containers can write there", err)}}, nil
	case len(list) == 0:
		return nil, nil
	default:
		return []core.DiffLine{{Op: " ", Text: "running containers can write there and go on during the restore: " + named(list) +
			"; before you apply, stop any that keeps files open there, as a database does"}}, ids(list)
	}
}

// neverStarted is when Docker says a container was started that never was.
const neverStarted = "0001-01-01T00:00:00Z"

// watch tells whether the containers that mount volume stay down once a run or
// a restore has stopped them. Nothing keeps somebody from starting one with
// Docker, or Docker itself, which follows its restart policy.
type watch struct {
	docker *dockerapi.Client
	volume string
	// started is when each container was last started, at the first look.
	started map[string]string
}

// look fails when a container runs or, since the first look, was started, or
// when Docker does not say, in words that begin with result. One that was
// made, ran and was removed between two looks is not noticed.
func (w *watch) look(ctx context.Context, result string) error {
	list, err := mounting(ctx, w.docker, w.volume)
	if err != nil {
		return engine.Failed(result+": Docker did not say which containers ran meanwhile", err)
	}
	if w.started == nil {
		w.started = map[string]string{}
		for _, c := range list {
			w.started[c.ID] = c.State.StartedAt
		}
	}
	// The two times are only compared: the clock may have been set meanwhile.
	ran := slices.DeleteFunc(list, func(c container) bool {
		return !c.State.Running && c.State.StartedAt == cmp.Or(w.started[c.ID], neverStarted)
	})
	if len(ran) > 0 {
		return errcode.New(errcode.DockerInUse, result+": containers that use it ran meanwhile: "+named(ran))
	}
	return nil
}

// projectKeys are the lock keys, sorted, of project own, "" for none, and of the
// containers of list: compose:<project> for those of a Compose project, and
// container:<name> for one that a module of Darkpanel made outside any project.
// The module's own actions take that key before they stop the container.
func projectKeys(own string, list []container) []string {
	var keys []string
	if own != "" {
		keys = append(keys, composeKeyPrefix+own)
	}
	for _, c := range list {
		switch p := c.Config.Labels[composeProjectLabel]; {
		case p != "":
			keys = append(keys, composeKeyPrefix+p)
		case c.Config.Labels[core.LabelModule] != "":
			keys = append(keys, containerKeyPrefix+strings.TrimPrefix(c.Name, "/"))
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func ids(list []container) []string {
	out := make([]string, len(list))
	for i, c := range list {
		out[i] = c.ID
	}
	return out
}

// named names the containers of list for a plan or an error.
func named(list []container) string {
	out := make([]string, len(list))
	for i, c := range list {
		out[i] = c.name() + c.shares
	}
	return strings.Join(out, ", ")
}

// pathWriters are the running containers that can write to one of paths, by the
// host's Docker; none on a host without it.
func pathWriters(ctx context.Context, paths []string) ([]container, error) {
	docker := newDocker()
	defer docker.Close()
	reads := make([]string, len(paths))
	for i, p := range paths {
		reads[i] = p
		if at, err := evalSymlinks(p); err == nil {
			reads[i] = at
		}
	}
	list, err := writers(ctx, docker, reads, nil)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return list, err
}

// containerLines say what the host's containers mean for a run of src now.
func (m module) containerLines(ctx context.Context, env core.Env, src Sources) []core.DiffLine {
	if firewall.DockerStopped(ctx, env) {
		if len(src.Volumes)+len(src.Instances) == 0 {
			return nil
		}
		return []core.DiffLine{{Op: " ", Text: "Docker is stopped, and a run starts it, because it asks Docker for the volumes and databases"}}
	}
	out := append(m.stopLines(ctx, src.Volumes), m.writeLines(ctx, src.Volumes)...)
	if len(src.Paths) == 0 {
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, planLookLimit)
	defer cancel()
	switch list, err := m.d.writers(ctx, src.Paths); {
	case err != nil:
		out = append(out, core.DiffLine{Op: " ", Text: silent("Docker did not say which running containers can write to the paths", err)})
	case len(list) > 0:
		out = append(out, core.DiffLine{Op: core.DiffWarning, Text: "running containers can write to the paths while a run reads them: " + named(list) +
			"; a copy of the files of a running database may not start, so back up a dump of it instead, or stop its container for the run"})
	}
	return out
}

// stopLines say what a run would do to the containers of each volume with the
// stop setting as they are now, and which volume is gone.
func (m module) stopLines(ctx context.Context, volumes []VolumeSource) []core.DiffLine {
	ctx, cancel := context.WithTimeout(ctx, planLookLimit)
	defer cancel()
	var out []core.DiffLine
	for _, v := range volumes {
		if _, ok, err := m.d.volume(ctx, v.Name); err == nil && !ok {
			out = append(out, core.DiffLine{Op: "-", Text: "there is no Docker volume " + v.Name + " now, and a run fails for it"})
			continue
		}
		if !v.StopContainers {
			continue
		}
		switch use, err := m.d.users(ctx, v.Name); {
		case err != nil:
			out = append(out, core.DiffLine{Op: " ", Text: silent("Docker did not say which containers a run would stop while it reads volume "+v.Name, err)})
		case use.cannot != "":
			out = append(out, core.DiffLine{Op: " ", Text: "a run now would not read volume " + v.Name + ": " + use.cannot})
		case len(use.stop) > 0:
			out = append(out, core.DiffLine{Op: " ", Text: "a run now would stop these running containers while it reads volume " + v.Name +
				", then start them again: " + named(use.stop)})
		}
	}
	return out
}

// writeLines name the running containers that go on writing to a volume while a
// run reads it, for each volume without the stop setting.
func (m module) writeLines(ctx context.Context, volumes []VolumeSource) []core.DiffLine {
	ctx, cancel := context.WithTimeout(ctx, planLookLimit)
	defer cancel()
	var out []core.DiffLine
	written := false
	for _, v := range volumes {
		if v.StopContainers {
			continue
		}
		at, ok, err := m.d.volume(ctx, v.Name)
		var list []container
		if err == nil && ok && at.real != "" {
			list, err = m.d.writers(ctx, []string{at.real})
		}
		switch {
		case err != nil:
			out = append(out, core.DiffLine{Op: " ", Text: silent("Docker did not say which running containers can write to volume "+v.Name, err)})
		case len(list) > 0:
			written = true
			out = append(out, core.DiffLine{Op: " ", Text: "running containers can write to volume " + v.Name + " while a run reads it: " + named(list)})
		}
	}
	if written {
		out = append(out, core.DiffLine{Op: core.DiffWarning, Text: "a copy of the files of a running database may not start: " +
			"for its volume, turn on Stop containers while reading, or back up a dump of it instead"})
	}
	return out
}
