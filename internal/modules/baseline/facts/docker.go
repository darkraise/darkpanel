package facts

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// DockerSocket is the unit that waits at Docker's socket while Docker does not
// run. The module's manifest declares it, as it does SSHSocket.
const DockerSocket = "docker.socket"

// engine is the part of the Docker Engine API that the facts use.
type engine interface {
	Info(ctx context.Context) (dockerapi.SystemInfo, error)
	ListContainers(ctx context.Context, opts dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error)
	InspectContainer(ctx context.Context, id string) (dockerapi.ContainerJSON, error)
	Close()
}

// readDocker reads what lets a container take over the host. The environment
// and the command of a container can hold secrets and stay here.
func (d *deps) readDocker(ctx context.Context, env core.Env, _ Input) (reading, error) {
	k, err := d.disk()
	if err != nil {
		return reading{}, err
	}
	out := &Docker{Warned: []string{}, Containers: []Container{}}
	got := reading{set: func(f *Facts) { f.Docker = out }}
	switch _, _, err := k.follow(dockerapi.DefaultSocket, nobody); {
	case errors.Is(err, fs.ErrNotExist):
		return k.with(got), nil
	case err != nil:
		return reading{}, err
	}
	if env.Units != nil {
		switch state, err := env.Units.State(ctx, DockerSocket); {
		case err != nil:
			return reading{}, err
		case state.SubState == "listening": // a connection would start Docker
			return reading{}, errors.New("Docker is stopped")
		}
	}
	out.Present = true
	docker := d.docker()
	defer docker.Close()
	info, err := docker.Info(ctx)
	switch {
	case errors.Is(err, dockerapi.ErrUnavailable) && ctx.Err() == nil:
		return reading{}, errors.New("the Docker daemon is not reachable")
	case err != nil:
		return reading{}, err
	}
	out.Warned = append(out.Warned, warnedAddresses(info.Warnings)...)
	running, err := docker.ListContainers(ctx, dockerapi.ListContainersOptions{})
	if err != nil {
		return reading{}, err
	}
	name := func(c dockerapi.ContainerSummary) string { return strings.Join(c.Names, " ") + " " + c.ID }
	slices.SortFunc(running, func(a, b dockerapi.ContainerSummary) int { return cmp.Compare(name(a), name(b)) })
	if len(running) > MaxContainers {
		running, got.cut = running[:MaxContainers], true
	}
	for _, c := range running {
		full, err := docker.InspectContainer(ctx, c.ID)
		if dockerapi.IsNotFound(err) { // it has ended meanwhile
			continue
		}
		if err != nil {
			return reading{}, err
		}
		container, cut := containerOf(full)
		out.Containers = append(out.Containers, container)
		got.cut = got.cut || cut
	}
	return k.with(got), nil
}

func containerOf(c dockerapi.ContainerJSON) (out Container, cut bool) {
	account, _, _ := strings.Cut(c.Config.User, ":")
	out = Container{
		Name: strings.TrimPrefix(c.Name, "/"), Image: c.Config.Image,
		Root: account == "" || account == "0" || account == "root", Privileged: c.HostConfig.Privileged, HostPID: c.HostConfig.PidMode == "host",
		Caps: []string{}, SecurityOpt: []string{}, Mounts: []Mount{},
	}
	// Without a free name of its own making Docker takes the start of the id.
	out.Made = madeUp(out.Name) || len(out.Name) == 12 && strings.HasPrefix(c.ID, out.Name)
	labels := c.Config.Labels
	out.Project, out.Service = labels["com.docker.compose.project"], labels["com.docker.compose.service"]
	if task := labels["com.docker.swarm.service.name"]; task != "" {
		out.Project, out.Service = "", task
	}
	for _, name := range c.HostConfig.CapAdd {
		out.Caps = append(out.Caps, strings.TrimPrefix(strings.ToUpper(name), "CAP_"))
	}
	for _, option := range c.HostConfig.SecurityOpt {
		// The command line of Docker puts the whole profile here.
		option, _, _ = strings.Cut(option, "{")
		out.SecurityOpt = append(out.SecurityOpt, option)
	}
	for _, m := range c.Mounts {
		if m.Type == "bind" {
			out.Mounts = append(out.Mounts, Mount{Source: m.Source, ReadOnly: !m.RW})
		}
	}
	slices.Sort(out.Caps)
	slices.SortFunc(out.Mounts, func(a, b Mount) int { return cmp.Compare(a.Source, b.Source) }) // Docker gives them in any order
	if len(out.Mounts) > MaxMounts {
		out.Mounts, cut = out.Mounts[:MaxMounts], true
	}
	return out, cut
}

// apiWarning is what Docker says of an API that answers over TCP without
// client certificates: "API is accessible on http://0.0.0.0:2375 without
// encryption" or "... on https://0.0.0.0:2376 without TLS client verification".
var apiWarning = lazyregexp.New(`API is accessible on https?://([^\s/]+) without`)

// warnedAddresses are the addresses of Docker's API in its own warnings.
func warnedAddresses(warnings []string) []string {
	var out []string
	for _, w := range warnings {
		if m := apiWarning.FindStringSubmatch(w); m != nil && !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

// madeName is the form of the names that Docker makes up, and moods are the
// words it begins them with (moby, pkg/namesgenerator).
var madeName = lazyregexp.New(`^([a-z]+)_[a-z]+[0-9]?$`)

const moods = " admiring adoring affectionate agitated amazing angry awesome beautiful blissful bold boring brave busy charming clever" +
	" compassionate competent condescending confident cool cranky crazy dazzling determined distracted dreamy eager ecstatic elastic" +
	" elated elegant eloquent epic exciting fervent festive flamboyant focused friendly frosty funny gallant gifted goofy gracious" +
	" great happy hardcore heuristic hopeful hungry infallible inspiring intelligent interesting jolly jovial keen kind laughing" +
	" loving lucid magical modest musing mystifying naughty nervous nice nifty nostalgic objective optimistic peaceful pedantic" +
	" pensive practical priceless quirky quizzical recursing relaxed reverent romantic sad serene sharp silly sleepy stoic strange" +
	" stupefied suspicious sweet tender thirsty trusting unruffled upbeat vibrant vigilant vigorous wizardly wonderful xenodochial" +
	" youthful zealous zen "

func madeUp(name string) bool {
	m := madeName.FindStringSubmatch(name)
	return m != nil && strings.Contains(moods, " "+m[1]+" ")
}
