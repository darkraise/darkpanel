package system

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// sortedDockerPackages are dockerPackages sorted, the order undo and
// uninstall pass them in.
var sortedDockerPackages = func() []string { s := slices.Clone(dockerPackages); slices.Sort(s); return s }()

// installedDockerPackages is the part of order (dockerPackages or
// sortedDockerPackages) the host has installed. Uninstall and engine-update
// act on it, so a host without one of the plugins is not refused; it is
// refused only without docker-ce itself.
func installedDockerPackages(ctx context.Context, env core.Env, order []string) ([]string, error) {
	versions, err := installedVersions(ctx, env)
	if err != nil {
		return nil, err
	}
	if _, ok := versions["docker-ce"]; !ok {
		return nil, errcode.New(errcode.SystemNameInvalid, "Docker Engine (docker-ce) is not installed")
	}
	var out []string
	for _, name := range order {
		if _, ok := versions[name]; ok {
			out = append(out, name)
		}
	}
	return out, nil
}

// dockerConflicts are the distribution's Docker packages, which conflict
// with Docker's own repository.
var dockerConflicts = []string{"docker.io", "docker-doc", "docker-compose", "docker-compose-v2", "podman-docker", "containerd", "runc"}

// DockerState is the docker resource.
type DockerState struct {
	State           string     `json:"state"` // "absent", "docker-ce" or "distro"
	Version         string     `json:"version,omitempty"`
	UpdateAvailable *bool      `json:"updateAvailable,omitempty" jsonschema:"nullable"`
	Running         *bool      `json:"running,omitempty" jsonschema:"nullable"`
	Conflicts       []string   `json:"conflicts,omitempty"`
	Containers      *int       `json:"containers,omitempty" jsonschema:"nullable"`
	Images          *int       `json:"images,omitempty" jsonschema:"nullable"`
	Volumes         *int       `json:"volumes,omitempty" jsonschema:"nullable"`
	Labelled        []Labelled `json:"labelled,omitempty"`
}

// Labelled is a container a Darkpanel module created.
type Labelled struct {
	Name   string `json:"name"`
	Module string `json:"module"`
	Stack  string `json:"stack,omitempty" jsonschema_description:"The Git stack the container belongs to; empty for one of another module."`
}

func (l Labelled) String() string {
	if l.Stack != "" {
		return l.Name + " (stack " + l.Stack + ")"
	}
	return l.Name + " (" + l.Module + ")"
}

func (m module) dockerResource() core.ResourceDef {
	return core.DefineResource(ID+".docker", m.dockerState)
}

// dockerState reads which Docker the host has and, when the daemon answers,
// its counts and the containers Darkpanel modules created.
func (m module) dockerState(ctx context.Context, env core.Env) (DockerState, error) {
	versions, err := installedVersions(ctx, env)
	if err != nil {
		return DockerState{}, err
	}
	var conflicts []string
	for _, n := range dockerConflicts {
		if _, ok := versions[n]; ok {
			conflicts = append(conflicts, n)
		}
	}
	slices.Sort(conflicts)
	version, ce := versions["docker-ce"]
	if !ce {
		if len(conflicts) == 0 {
			return DockerState{State: "absent"}, nil
		}
		return DockerState{State: "distro", Conflicts: conflicts}, nil
	}
	out := DockerState{State: "docker-ce", Version: version, Conflicts: conflicts}
	policy, err := aptPolicy(ctx, env, []string{"docker-ce"})
	if err != nil {
		return DockerState{}, err
	}
	update := policy["docker-ce"].candidate != "" && debVersionCompare(policy["docker-ce"].candidate, version) > 0
	out.UpdateAvailable = &update
	running := false
	out.Running = &running
	// Asking a Docker that somebody has stopped would start it.
	if errors.Is(firewall.MayAskDocker(ctx, env.Units), firewall.ErrDockerStopped) {
		return out, nil
	}
	info, err := m.d.docker.Info(ctx)
	if err != nil {
		return out, nil
	}
	running = true
	containers, images := info.Containers, info.Images
	out.Containers, out.Images = &containers, &images
	if vols, err := m.d.docker.ListVolumes(ctx, nil); err == nil {
		n := len(vols)
		out.Volumes = &n
	}
	if labelled, err := m.labelledContainers(ctx); err == nil {
		out.Labelled = labelled
	}
	return out, nil
}

// labelledContainers lists the containers, running or not, that belong to a
// Darkpanel module, sorted by name. Those of a Git stack carry no module in
// their label, so the docker module tells the owner.
func (m module) labelledContainers(ctx context.Context) ([]Labelled, error) {
	list, err := m.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true})
	if err != nil {
		return nil, err
	}
	var out []Labelled
	for _, c := range list {
		if module, stack := docker.ContainerOwner(c.Labels); module != "" && len(c.Names) > 0 {
			out = append(out, Labelled{Name: strings.TrimPrefix(c.Names[0], "/"), Module: module, Stack: stack})
		}
	}
	slices.SortFunc(out, func(a, b Labelled) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}
