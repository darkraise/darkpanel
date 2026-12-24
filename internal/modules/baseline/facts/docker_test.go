package facts

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

func dockerHost(t *testing.T) *fakeHost {
	h := newHost(t)
	h.link("/var/run", "/run")
	h.put("/run/docker.sock", node{inode: inode{mode: unix.S_IFSOCK | 0o660}})
	h.engine = &fakeEngine{containers: map[string]dockerapi.ContainerJSON{}}
	return h
}

func TestDocker(t *testing.T) {
	h := dockerHost(t)
	h.engine.info.Warnings = []string{"WARNING: No swap limit support",
		"[DEPRECATION NOTICE]: API is accessible on http://0.0.0.0:2375 without encryption.\n         Access to the remote API is equivalent to root access on the host."}
	h.engine.containers["c1"] = dockerapi.ContainerJSON{ID: "c1", Name: "/shop-proxy-1",
		Config: dockerapi.ContainerConfig{Image: "traefik:v3.6", User: "1000:1000", Env: []string{"TOKEN=s3cret"},
			Labels: map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": "proxy"}},
		HostConfig: dockerapi.HostConfig{Privileged: true, PidMode: "host", CapAdd: []string{"CAP_SYS_ADMIN", "net_admin", "ALL"},
			SecurityOpt: []string{"apparmor=unconfined", `seccomp={"defaultAction":"SCMP_ACT_ERRNO"}`}},
		Mounts: []dockerapi.MountPoint{{Type: "volume", Name: "data", Source: "/var/lib/docker/volumes/data/_data", RW: true},
			{Type: "bind", Source: "/var/run/docker.sock"}, {Type: "bind", Source: "/etc", RW: true}}}
	h.engine.containers["c2"] = dockerapi.ContainerJSON{ID: "c2", Name: "/stack_web.1.xyz", Config: dockerapi.ContainerConfig{Image: "nginx@sha256:abc", User: "root",
		Labels: map[string]string{"com.docker.swarm.service.name": "stack_web", "com.docker.stack.namespace": "stack"}}}
	h.engine.containers["c3"] = dockerapi.ContainerJSON{ID: "c3", Name: "/quirky_hopper7", Config: dockerapi.ContainerConfig{Image: "redis", User: "node"}}
	h.engine.containers["c4"] = dockerapi.ContainerJSON{ID: "c4", Name: "/ended", State: dockerapi.ContainerState{Dead: true}}
	f, got := h.read(PartDocker, testEnv(t), Input{})
	none := Container{Caps: []string{}, SecurityOpt: []string{}, Mounts: []Mount{}}
	web, made := none, none
	web.Name, web.Image, web.Service, web.Root = "stack_web.1.xyz", "nginx@sha256:abc", "stack_web", true
	made.Name, made.Image, made.Made = "quirky_hopper7", "redis", true
	want := &Docker{Present: true, Warned: []string{"0.0.0.0:2375"}, Containers: []Container{made,
		{Name: "shop-proxy-1", Image: "traefik:v3.6", Project: "shop", Service: "proxy", Privileged: true, HostPID: true, Caps: []string{"ALL", "NET_ADMIN", "SYS_ADMIN"},
			SecurityOpt: []string{"apparmor=unconfined", "seccomp="}, Mounts: []Mount{{Source: "/etc"}, {Source: "/var/run/docker.sock", ReadOnly: true}}}, web}}
	if !reflect.DeepEqual(f.Docker, want) || got.cut || len(got.missed) != 0 {
		t.Errorf("%+v\nwant\n%+v", f.Docker, want)
	}
}

func TestDockerIsAbsentOrSilent(t *testing.T) {
	h := newHost(t)
	if f, got := h.read(PartDocker, testEnv(t), Input{}); !reflect.DeepEqual(f.Docker, &Docker{Warned: []string{}, Containers: []Container{}}) || got.failed != "" {
		t.Errorf("without Docker: %+v", f.Docker)
	}
	h = dockerHost(t)
	h.engine.err = fmt.Errorf("dockerapi: GET /info: %w: dial unix", dockerapi.ErrUnavailable)
	if _, err := h.deps().readDocker(t.Context(), testEnv(t), Input{}); err == nil || reason(err) != "the Docker daemon is not reachable" {
		t.Errorf("a daemon that does not answer: %v", err)
	}
	h.engine.err = fmt.Errorf("dockerapi: GET /info: %w", &dockerapi.APIError{StatusCode: 500, Message: "open /run/hunter2"})
	if _, err := h.deps().readDocker(t.Context(), testEnv(t), Input{}); err == nil || reason(err) != "Refused by Docker" {
		t.Errorf("a daemon that refuses: %v, want no words of its own", err)
	}
	late, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	h.engine.err = fmt.Errorf("%w: %w", dockerapi.ErrUnavailable, context.DeadlineExceeded)
	if _, err := h.deps().readDocker(late, testEnv(t), Input{}); err == nil || reason(err) != ReasonLate {
		t.Errorf("a daemon that answers too late: %v", err)
	}
}

// A connection to its socket would start a Docker that somebody has stopped.
func TestAStoppedDockerStaysStopped(t *testing.T) {
	h := dockerHost(t)
	// running: Docker runs; dead: somebody started Docker without its units;
	// listening: systemd waits for a connection.
	// "stopping" is a socket that is still running while the service ends.
	for state, reads := range map[string]bool{"running": true, "dead": true, "listening": false, "stopping": false} {
		asked, all := false, units{sub: map[string]string{firewall.DockerSocket: state}}
		if state == "stopping" {
			all = units{sub: map[string]string{firewall.DockerSocket: "running"}, active: map[string]string{"docker.service": "deactivating"}}
		}
		d := h.deps()
		d.docker = func() engine { asked = true; return h.engine }
		env := testEnv(t)
		env.Units = all
		_, err := d.readDocker(t.Context(), env, Input{})
		if asked != reads || reads != (err == nil) || !reads && reason(err) != "Docker is stopped" {
			t.Errorf("a socket that is %s: asked %t, %v; want %t", state, asked, err, reads)
		}
	}
}

func TestContainerRoot(t *testing.T) {
	for user, want := range map[string]bool{"": true, "0": true, "root": true, "0:0": true, "root:docker": true, "1000": false, "1000:0": false, "node": false, "rooted": false} {
		if c, _ := containerOf(dockerapi.ContainerJSON{Config: dockerapi.ContainerConfig{User: user}}); c.Root != want {
			t.Errorf("user %q runs as root: %t, want %t", user, c.Root, want)
		}
	}
}

func TestMadeUpNames(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	for name, want := range map[string]bool{"quirky_hopper": true, "zen_bell3": true, "0123456789ab": true, "0": false, "my_app": false, "nginx_proxy": false,
		"quirky-hopper": false, "quirky_hopper_1": false, "quirky": false, "Quirky_hopper": false, "": false} {
		if c, _ := containerOf(dockerapi.ContainerJSON{ID: id, Name: "/" + name}); c.Made != want {
			t.Errorf("%q made up: %t, want %t", name, c.Made, want)
		}
	}
}

func TestContainersAreLimited(t *testing.T) {
	h := dockerHost(t)
	for i := range MaxContainers + 1 {
		id := fmt.Sprintf("%064d", MaxContainers-i)
		h.engine.containers[id] = dockerapi.ContainerJSON{ID: id, Name: fmt.Sprintf("/c%03d", i)}
	}
	f, got := h.read(PartDocker, testEnv(t), Input{})
	if len(f.Docker.Containers) != MaxContainers || !got.cut || f.Docker.Containers[0].Name != "c000" {
		t.Errorf("%d containers from %s on, cut %t", len(f.Docker.Containers), f.Docker.Containers[0].Name, got.cut)
	}
	h = dockerHost(t)
	c := dockerapi.ContainerJSON{ID: "c1", Name: "/c1"}
	for i := range MaxMounts + 1 {
		c.Mounts = append(c.Mounts, dockerapi.MountPoint{Type: "bind", Source: fmt.Sprintf("/srv/%02d", MaxMounts-i)})
	}
	h.engine.containers["c1"] = c
	f, got = h.read(PartDocker, testEnv(t), Input{})
	if m := f.Docker.Containers[0].Mounts; len(m) != MaxMounts || m[0].Source != "/srv/00" || !got.cut {
		t.Errorf("%d mounts from %+v on, cut %t", len(m), m[0], got.cut)
	}
}

func FuzzWarnings(f *testing.F) {
	f.Add("WARNING: API is accessible on http://0.0.0.0:2375 without encryption.")
	f.Add("[DEPRECATION NOTICE]: API is accessible on https://[::]:2376 without TLS client verification.")
	f.Add("API is accessible on http://a b without")
	f.Fuzz(func(t *testing.T, warning string) {
		for _, a := range warnedAddresses([]string{warning, warning}) {
			if a == "" || slices.ContainsFunc([]rune(a), func(r rune) bool { return r == ' ' || r == '\n' || r == '/' }) {
				t.Errorf("the address %q", a)
			}
		}
		if len(warnedAddresses([]string{warning, warning})) > 1 {
			t.Errorf("%q names an address twice", warning)
		}
	})
}
