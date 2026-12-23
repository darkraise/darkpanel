package backups

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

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

// need is a container, by id or name, that another does not start without,
// and what of it the other uses, "" when it is only linked to it.
type need struct{ of, what string }

// needs are the containers that must run before c starts. Once one was
// stopped, c is without the network, processes or IPC it used of it until c
// itself starts again.
func (c container) needs() []need {
	var out []need
	for _, n := range []need{{c.HostConfig.NetworkMode, "network"}, {c.HostConfig.PidMode, "processes"}, {c.HostConfig.IpcMode, "IPC"}} {
		if id, ok := strings.CutPrefix(n.of, "container:"); ok {
			out = append(out, need{id, n.what})
		}
	}
	for _, link := range c.HostConfig.Links {
		name, _, _ := strings.Cut(link, ":")
		out = append(out, need{of: name})
	}
	return out
}

func (c container) mounts(volume string) bool {
	return slices.ContainsFunc(c.Mounts, func(m dockerapi.MountPoint) bool { return m.Type == "volume" && m.Name == volume })
}

// containersOf are the containers that a list with opts has, in its order.
func containersOf(ctx context.Context, docker *dockerapi.Client, opts dockerapi.ListContainersOptions) ([]container, error) {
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
	// keys are the compose:<project> keys, sorted, of every project that a
	// container that mounts the volume or one of stop belongs to.
	keys []string
	// stop are the running containers that go down meanwhile, in the order
	// they start in again: those that mount the volume, and those that use the
	// network, processes or IPC of one that goes down.
	stop []container
}

func usersOf(ctx context.Context, docker *dockerapi.Client, volume string) (volumeUse, error) {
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
		u.stop = goingDown(running, volume)
	}
	u.keys = projectKeys(slices.Concat(users, u.stop))
	return u, nil
}

// goingDown picks of the running containers those that a stop of the users of
// volume takes down.
func goingDown(running []container, volume string) []container {
	at := map[string]int{}
	for i, c := range running {
		at[c.ID], at[c.Name] = i, i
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
	down := slices.DeleteFunc(running, func(c container) bool { return c.level == 0 })
	slices.SortStableFunc(down, func(a, b container) int { return cmp.Compare(a.level, b.level) })
	return down
}

// down are the containers of stop in the order they go down in: one that needs
// another first.
func (u volumeUse) down() []container {
	out := slices.Clone(u.stop)
	slices.SortStableFunc(out, func(a, b container) int { return cmp.Compare(b.level, a.level) })
	return out
}

// projectKeys are the compose:<project> keys of the containers' projects,
// sorted.
func projectKeys(list []container) []string {
	var keys []string
	for _, c := range list {
		if p := c.Config.Labels[composeProjectLabel]; p != "" {
			keys = append(keys, composeKeyPrefix+p)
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
