package docker

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// The conditions of what a service waits for before it starts.
const (
	waitHealthy   = "service_healthy"
	waitCompleted = "service_completed_successfully"
)

// serviceOf is the service of a container with labels, "" for a container of
// docker compose run, which no up touches.
func serviceOf(labels map[string]string) string {
	if isOneOff(labels) {
		return ""
	}
	return labels[serviceLabel]
}

// isOneOff reports whether labels are of a container that docker compose run made.
func isOneOff(labels map[string]string) bool { return strings.EqualFold(labels[oneOffLabel], "true") }

func containersOf(cs []dockerapi.ContainerJSON, service string) []dockerapi.ContainerJSON {
	return slices.DeleteFunc(slices.Clone(cs), func(c dockerapi.ContainerJSON) bool { return serviceOf(c.Config.Labels) != service })
}

// waitsFor has the services that the one of a container waits for with
// condition, as Compose wrote it on the container.
func waitsFor(labels map[string]string, condition string) []string {
	var names []string
	for dependency := range strings.SplitSeq(labels[dependsLabel], ",") {
		name, how, _ := strings.Cut(dependency, ":")
		if how, _, _ = strings.Cut(how, ":"); how == condition {
			names = append(names, name)
		}
	}
	return names
}

// restartsAfter reports whether Compose restarts a container with labels after those
// of service: its own depends on that one, with restart: true.
func restartsAfter(labels map[string]string, service string) bool {
	for dependency := range strings.SplitSeq(labels[dependsLabel], ",") {
		name, how, _ := strings.Cut(dependency, ":")
		if _, restart, _ := strings.Cut(how, ":"); name == service && restart == "true" {
			return true
		}
	}
	return false
}

// serviceContainer is what updatedServices reads of a container.
type serviceContainer struct {
	labels  map[string]string
	running bool
}

// updatedServices are the services of a project with the containers cs that an
// update acts on: those that run, and the jobs whose end one of them waits for,
// which run again with it. A paused one does not run: an up fails on it.
func updatedServices(cs []serviceContainer) map[string]bool {
	acts := map[string]bool{}
	var add func(service string)
	add = func(service string) {
		if service == "" || acts[service] {
			return
		}
		acts[service] = true
		for _, c := range cs {
			if serviceOf(c.labels) == service {
				for _, job := range waitsFor(c.labels, waitCompleted) {
					add(job)
				}
			}
		}
	}
	for _, c := range cs {
		if c.running {
			add(serviceOf(c.labels))
		}
	}
	return acts
}

// includes reports whether a Compose file of p takes in others, or cannot be
// read.
func (k dk) includes(p projectRow) bool {
	return slices.ContainsFunc(p.Files, func(path string) bool {
		file, err := k.d.readRegular(path, compose.MaxConfigBytes)
		return err != nil || compose.Includes(file)
	})
}

// drift says what the containers cs of service have otherwise than the files of
// r declare it now, beside the configuration that Compose hashes: networks,
// volumes, and the files of configs and secrets.
func (k dk) drift(ctx context.Context, r composeRun, service string, cs []dockerapi.ContainerJSON) ([]string, error) {
	var out []string
	differs := func(what string, has func(c dockerapi.ContainerJSON) bool) {
		if slices.ContainsFunc(cs, func(c dockerapi.ContainerJSON) bool { return !has(c) }) {
			out = append(out, fmt.Sprintf("service %s runs with another %s than the project's files declare now", service, what))
		}
	}
	hashes, err := compose.NetworkHashes(r.Resolved)
	if err != nil {
		return nil, err
	}
	s := r.Config.Services[service]
	for _, key := range s.Networks {
		n, err := k.d.docker.InspectNetwork(ctx, r.Config.Networks[key].Name)
		if err != nil && !dockerapi.IsNotFound(err) {
			return nil, validationEngineError("network", key, err)
		}
		label := n.Labels[configHashLabel]
		same := err == nil && (r.Config.Networks[key].External || label == "" || label == hashes[key])
		differs("network "+key, func(c dockerapi.ContainerJSON) bool {
			// A container that never started knows its networks by name alone.
			_, ok := c.NetworkSettings.Networks[n.Name]
			for _, e := range c.NetworkSettings.Networks {
				ok = ok || e != nil && e.NetworkID == n.ID
			}
			return same && ok
		})
	}
	mounts := func(m func(dockerapi.MountPoint) bool) func(dockerapi.ContainerJSON) bool {
		return func(c dockerapi.ContainerJSON) bool { return slices.ContainsFunc(c.Mounts, m) }
	}
	for _, key := range s.Volumes {
		name := r.Config.Volumes[key].Name
		differs("volume "+key, mounts(func(m dockerapi.MountPoint) bool { return m.Type == "volume" && m.Name == name }))
	}
	given := func(kind string, keys []string, objects map[string]compose.Object) {
		for _, key := range keys {
			if file := objects[key].File; file != "" {
				differs(kind+" "+key, mounts(func(m dockerapi.MountPoint) bool { return m.Source == file }))
			}
		}
	}
	given("config", s.Configs, r.Config.Configs)
	given("secret", s.Secrets, r.Config.Secrets)
	return out, nil
}

// standing leaves out of the containers cs of a service each that an up which
// was cut off had only made to replace one that runs: both have one number.
func standing(cs []dockerapi.ContainerJSON) []dockerapi.ContainerJSON {
	runs := map[string]bool{}
	for _, c := range cs {
		if c.State.Running {
			runs[c.Config.Labels[update.NumberLabel]] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(cs), func(c dockerapi.ContainerJSON) bool {
		return !c.State.Running && runs[c.Config.Labels[update.NumberLabel]]
	})
}

// startLines names the containers of a service that do not run and that an up
// starts.
func startLines(cs []dockerapi.ContainerJSON) []core.DiffLine {
	var lines []core.DiffLine
	for _, c := range standing(cs) {
		if !c.State.Running {
			lines = append(lines, core.DiffLine{Op: "+", Text: "container " + containerName(c) + " does not run now and is started again"})
		}
	}
	return lines
}
