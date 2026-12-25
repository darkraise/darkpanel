package docker

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/dstate"
	"github.com/darkraise/darkpanel/internal/modules/docker/logfilter"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

func (k dk) containerInspect() core.ActionDef {
	return core.DefineRead[ContainerInput, ContainerDetail](core.ActionSpec{
		Name: ID + ".container.inspect", Summary: "Show a container's configuration and state.", Version: 1,
		Side: core.SideAgent,
	}, containerInspectHandler{k: k})
}

// containerInspectHandler reads one container. Its answer never carries an
// environment value: those are served only by reveal-env, which is audited.
type containerInspectHandler struct{ k dk }

func (h containerInspectHandler) Read(ctx context.Context, env core.Env, in ContainerInput) (ContainerDetail, error) {
	if in.Container == "" {
		return ContainerDetail{}, inspectInvalid("/container", "container is required")
	}
	c, err := h.k.d.docker.InspectContainer(ctx, in.Container)
	if err != nil {
		return ContainerDetail{}, engineError("container", in.Container, err)
	}
	d, err := containerDetailOf(c)
	if err == nil {
		d.NetworkOf, d.NetworkLost, d.NetworkGone = h.k.networkOf(ctx, c)
		d.Health = h.k.healthDetail(ctx, env, c)
		if len(d.Unpublished) > 0 && h.k.publishesNothing(ctx, d.Networks) {
			d.Unpublished = nil
		}
	}
	return d, err
}

// networkOf names the container whose network c uses, "" when it uses none, and
// tells whether c runs without that network now, and whether Docker has that one no
// more. One that Docker does not describe is named by its ID, or as c has it.
func (k dk) networkOf(ctx context.Context, c dockerapi.ContainerJSON) (name string, lost, gone bool) {
	ref, ok := sharedNetwork(c.HostConfig.NetworkMode)
	if !ok {
		return "", false, false
	}
	owner, err := k.d.docker.InspectContainer(ctx, ref)
	if err != nil {
		gone = dockerapi.IsNotFound(err)
		if len(ref) == 64 {
			ref = ref[:12]
		}
		return ref, c.State.Running && gone, gone
	}
	return containerName(owner), c.State.Running && (!owner.State.Running || startedBefore(c, owner)), false
}

// maxHealthOutput is how many characters inspect shows of a check's output.
const maxHealthOutput = 1000

// minHiddenValue is the length from which an environment value is masked in what
// a check printed. Shorter ones, such as a port or "true", are common words there.
const minHiddenValue = 8

// healthDetail is the healthcheck of c. What the check printed is masked like
// the container's logs, and left out when its secrets cannot be read. The
// environment, which only reveal-env shows, is masked there too: a check often
// repeats a value of it.
func (k dk) healthDetail(ctx context.Context, env core.Env, c dockerapi.ContainerJSON) *Health {
	state := c.State.Health
	if !c.State.Running || state == nil || state.Status == "" || state.Status == "none" {
		return nil
	}
	h := &Health{Status: state.Status, FailingStreak: state.FailingStreak}
	if len(state.Log) == 0 {
		return h
	}
	last := state.Log[len(state.Log)-1]
	h.ExitCode = last.ExitCode
	if f, err := k.logFilter(ctx, env, c); err == nil {
		text := append(f.Push("stdout", []byte(last.Output)), f.Flush("stdout")...)
		var values [][]byte
		for _, v := range envVars(c.Config.Env, false) {
			if len(v.Value) >= minHiddenValue {
				values = append(values, []byte(v.Value))
			}
		}
		f = logfilter.New(values)
		text = append(f.Push("stdout", text), f.Flush("stdout")...)
		out := []rune(strings.TrimSpace(strings.ToValidUTF8(string(text), "")))
		h.Output = string(out[:min(len(out), maxHealthOutput)])
	}
	return h
}

// publishesNothing reports whether networks, those of a container, are all of a
// kind on which Docker publishes no port. A container that lost its network has
// none, and one that cannot be read may be of another kind.
func (k dk) publishesNothing(ctx context.Context, networks []EndpointView) bool {
	return len(networks) > 0 && !slices.ContainsFunc(networks, func(v EndpointView) bool {
		n, err := k.d.docker.InspectNetwork(ctx, cmp.Or(v.NetworkID, v.Network))
		return err != nil || !n.Internal && n.Driver != "macvlan" && n.Driver != "ipvlan"
	})
}

// unpublished are the ports that a running container is set up to publish and
// that Docker does not publish, as when it lost its network. In the host's
// network and without any there is nothing to publish.
func unpublished(c dockerapi.ContainerJSON) []Port {
	mode := c.HostConfig.NetworkMode
	if !c.State.Running || c.State.Restarting || mode == "host" || mode == "none" || strings.HasPrefix(mode, "container:") {
		return nil
	}
	var out []Port
	for key, bindings := range c.HostConfig.PortBindings {
		port, proto, ok := strings.Cut(key, "/")
		private, err := strconv.ParseUint(port, 10, 16)
		if !ok || err != nil || len(bindings) == 0 || len(c.NetworkSettings.Ports[key]) > 0 {
			continue
		}
		for _, b := range bindings {
			// A binding without a port, or with a range, has none to name.
			public, _ := strconv.ParseUint(b.HostPort, 10, 16)
			out = append(out, Port{IP: b.HostIP, PrivatePort: uint16(private), PublicPort: uint16(public), Proto: proto})
		}
	}
	sortPorts(out)
	return out
}

func sortPorts(ports []Port) {
	slices.SortFunc(ports, func(a, b Port) int {
		return cmp.Or(cmp.Compare(a.PrivatePort, b.PrivatePort), cmp.Compare(a.Proto, b.Proto),
			cmp.Compare(a.PublicPort, b.PublicPort), cmp.Compare(a.IP, b.IP))
	})
}

func (k dk) containerRevealEnv() core.ActionDef {
	return core.DefineReveal[ContainerInput, RevealedEnv](core.ActionSpec{
		Name: ID + ".container.reveal-env", Summary: "Reveal a container's environment values.", Version: 1,
		Side: core.SideAgent, MinScope: core.ScopeAdmin,
	}, func(ctx context.Context, env core.Env, in ContainerInput) (core.Revealed[RevealedEnv], error) {
		if in.Container == "" {
			return core.Revealed[RevealedEnv]{}, inspectInvalid("/container", "container is required")
		}
		c, err := k.d.docker.InspectContainer(ctx, in.Container)
		if err != nil {
			return core.Revealed[RevealedEnv]{}, engineError("container", in.Container, err)
		}
		name := containerName(c)
		// A module's container holds the secrets that module manages, which
		// it alone may hand out.
		if owner, _ := ContainerOwner(c.Config.Labels); owner != "" {
			return core.Revealed[RevealedEnv]{}, core.Definite(errcode.New(errcode.DockerOwned, "container "+name+" belongs to module "+owner))
		}
		return core.Revealed[RevealedEnv]{
			Identity: "environment of container " + name + ", host " + env.HostID,
			Value:    RevealedEnv{Env: envVars(c.Config.Env, false)},
		}, nil
	})
}

// inspectInvalid refuses an input member at path.
func inspectInvalid(path, message string) error {
	return &errcode.Error{Code: errcode.InvalidInput, Detail: message,
		Fields: []errcode.FieldError{{Path: path, Message: message}}}
}

// envVars splits "NAME=value" entries at their first "="; an entry without
// one is a name with an empty value. With redact, every value is the mask.
func envVars(entries []string, redact bool) []EnvVar {
	vars := make([]EnvVar, 0, len(entries))
	for _, e := range entries {
		name, value, _ := strings.Cut(e, "=")
		if redact {
			value = logfilter.Mask
		}
		vars = append(vars, EnvVar{Name: name, Value: value})
	}
	return vars
}

// shownLabels are the label keys whose values inspect shows: those Compose
// and the OCI image annotations define, which hold no secret, and
// Darkpanel's owner label.
var shownLabels = map[string]bool{
	core.LabelModule:                              true,
	"com.docker.compose.project":                  true,
	"com.docker.compose.service":                  true,
	"com.docker.compose.version":                  true,
	"com.docker.compose.config-hash":              true,
	"com.docker.compose.oneoff":                   true,
	"com.docker.compose.container-number":         true,
	"com.docker.compose.depends_on":               true,
	"com.docker.compose.image":                    true,
	"com.docker.compose.project.working_dir":      true,
	"com.docker.compose.project.config_files":     true,
	"com.docker.compose.project.environment_file": true,
	"org.opencontainers.image.title":              true,
	"org.opencontainers.image.description":        true,
	"org.opencontainers.image.version":            true,
	"org.opencontainers.image.revision":           true,
	"org.opencontainers.image.source":             true,
	"org.opencontainers.image.url":                true,
	"org.opencontainers.image.created":            true,
	"org.opencontainers.image.vendor":             true,
	"org.opencontainers.image.licenses":           true,
	"org.opencontainers.image.authors":            true,
	"org.opencontainers.image.documentation":      true,
}

// redactCmd is a container's command as inspect shows it: one mask per
// element. A command line is free text that may hold a secret anywhere, and
// Docker hands the command to the entrypoint as its arguments, so even the
// first element is not known to be a program and none is shown.
func redactCmd(args []string) []string {
	return maskFrom(args, 0)
}

// redactArgs is an entrypoint as inspect shows it: the first element, which
// is the program, then one mask per argument. An argument is free text that
// may hold a secret anywhere, and the spec asks inspect to show none.
func redactArgs(args []string) []string {
	return maskFrom(args, 1)
}

func maskFrom(args []string, first int) []string {
	if len(args) == 0 {
		return args
	}
	out := make([]string, len(args))
	copy(out, args[:first])
	for i := first; i < len(out); i++ {
		out[i] = logfilter.Mask
	}
	return out
}

// redactLabels masks the values of labels outside shownLabels. It applies
// to every container: ownership is read from labels an image can set too.
func redactLabels(labels map[string]string) map[string]string {
	if labels == nil {
		return nil
	}
	out := make(map[string]string, len(labels))
	for k, v := range labels {
		out[k] = logfilter.Mask
		if shownLabels[k] {
			out[k] = v
		}
	}
	return out
}

// containerDetailOf renders an inspected container with its environment
// values, its command, its entrypoint's arguments and the labels outside
// shownLabels redacted.
func containerDetailOf(c dockerapi.ContainerJSON) (ContainerDetail, error) {
	created, err := time.Parse(time.RFC3339Nano, c.Created)
	if err != nil {
		return ContainerDetail{}, fmt.Errorf("docker: container %s: created: %w", c.ID, err)
	}
	started, err := dstate.Instant(c.State.StartedAt)
	if err != nil {
		return ContainerDetail{}, fmt.Errorf("docker: container %s: started: %w", c.ID, err)
	}
	finished, err := dstate.Instant(c.State.FinishedAt)
	if err != nil {
		return ContainerDetail{}, fmt.Errorf("docker: container %s: finished: %w", c.ID, err)
	}
	name := containerName(c)
	d := ContainerDetail{
		ID: c.ID, Name: name, Image: c.Config.Image, ImageID: c.Image, Created: created.UTC(),
		State: c.State.Status, Running: c.State.Running, StartedAt: started, FinishedAt: finished,
		ExitCode: c.State.ExitCode, RestartPolicy: c.HostConfig.RestartPolicy.Name,
		Cmd: redactCmd(c.Config.Cmd), Entrypoint: redactArgs(c.Config.Entrypoint), WorkingDir: c.Config.WorkingDir, User: c.Config.User,
		Env: envVars(c.Config.Env, true), Labels: redactLabels(c.Config.Labels),
		Ports: []Port{}, Mounts: make([]Mount, 0, len(c.Mounts)), Networks: []EndpointView{},
		Project: c.Config.Labels["com.docker.compose.project"], Service: c.Config.Labels["com.docker.compose.service"],
		Owner: ownerOf(c.Config.Labels),
	}
	for key, bindings := range c.NetworkSettings.Ports {
		port, proto, ok := strings.Cut(key, "/")
		private, err := strconv.ParseUint(port, 10, 16)
		if !ok || err != nil {
			continue
		}
		for _, b := range bindings {
			public, err := strconv.ParseUint(b.HostPort, 10, 16)
			if err != nil {
				continue
			}
			d.Ports = append(d.Ports, Port{IP: b.HostIP, PrivatePort: uint16(private), PublicPort: uint16(public), Proto: proto})
		}
	}
	sortPorts(d.Ports)
	d.Unpublished = unpublished(c)
	for _, m := range c.Mounts {
		d.Mounts = append(d.Mounts, Mount{Type: m.Type, Name: m.Name, Source: m.Source, Destination: m.Destination, RW: m.RW})
	}
	for network, ep := range c.NetworkSettings.Networks {
		if ep == nil {
			continue
		}
		v := EndpointView{Network: network, NetworkID: ep.NetworkID, Container: name, EndpointID: ep.EndpointID, Aliases: ep.Aliases}
		if ep.IPAddress.IsValid() {
			v.IPv4 = ep.IPAddress.String()
		}
		if ep.GlobalIPv6Address.IsValid() {
			v.IPv6 = ep.GlobalIPv6Address.String()
		}
		d.Networks = append(d.Networks, v)
	}
	slices.SortFunc(d.Networks, func(a, b EndpointView) int { return cmp.Compare(a.Network, b.Network) })
	return d, nil
}
