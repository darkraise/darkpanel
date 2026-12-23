package rules

import (
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
)

// runs starts containers on the host.
func runs(containers ...facts.Container) func(*fixture) {
	return func(f *fixture) { f.Facts.Docker.Containers = append(f.Facts.Docker.Containers, containers...) }
}

func mounts(sources ...string) []facts.Mount {
	var out []facts.Mount
	for _, s := range sources {
		out = append(out, facts.Mount{Source: s})
	}
	return out
}

func warned(addresses ...string) func(*fixture) {
	return func(f *fixture) { f.Facts.Docker.Warned = addresses }
}

// dockerd listens on an address, which docker.socket opened for it or not.
func dockerd(addr string, port int, systemd bool) func(*fixture) {
	return func(f *fixture) {
		f.Facts.Listeners = append(f.Facts.Listeners, facts.Listener{Proto: "tcp", Addr: addr, Port: port, Process: "dockerd", Systemd: systemd})
	}
}

func noDockerHere(f *fixture) { f.Facts.Docker = &facts.Docker{} }
func dockerLate(f *fixture)   { f.fail(facts.PartDocker, facts.ReasonLate) }

const (
	withoutDocker  = "Docker does not run on this host."
	moreContainers = "The host has more than 300 containers; the rest was not looked at."
	moreMounts     = "A container has more than 30 mounts; the rest was not looked at."
)

func manyContainers(f *fixture) {
	f.Facts.Docker.Containers = make([]facts.Container, facts.MaxContainers)
	for i := range f.Facts.Docker.Containers {
		f.Facts.Docker.Containers[i].Name = "worker"
	}
	f.Facts.Cut = []string{facts.PartDocker}
}

var dockerCases = []testCase{
	{check: "docker.api-tcp", name: "the socket only", outcome: pass, read: "no address outside this host"},
	{check: "docker.api-tcp", name: "open", change: both(warned("0.0.0.0:2375", "[::]:2375"), listens(row("tcp", "0.0.0.0", 2375, "dockerd", "open", "policy"))), outcome: finding,
		found: []result{{severity: critical, cause: "daemon", object: "port:tcp/2375", title: "Docker's API answers on 0.0.0.0:2375 without client certificates",
			value: "0.0.0.0:2375, [::]:2375", read: "address 0.0.0.0:2375, [::]:2375; 2375/tcp open"}}},
	{check: "docker.api-tcp", name: "limited", change: both(warned("192.0.2.10:2375"), listens(row("tcp", "192.0.2.10", 2375, "dockerd", "refused", ""))), outcome: finding,
		found: []result{{severity: high, cause: "daemon", object: "port:tcp/2375", title: "Docker's API answers on 192.0.2.10:2375 without client certificates",
			value: "192.0.2.10:2375", read: "address 192.0.2.10:2375; 2375/tcp limited"}}},
	{check: "docker.api-tcp", name: "a private host", change: both(warned("0.0.0.0:2375"), listens(row("tcp", "0.0.0.0", 2375, "dockerd", "inside", "policy"))), outcome: finding,
		found: []result{{severity: high, cause: "daemon", object: "port:tcp/2375", title: "Docker's API answers on 0.0.0.0:2375 without client certificates", value: "0.0.0.0:2375"}}},
	{check: "docker.api-tcp", name: "the firewall is unknown", change: both(warned("0.0.0.0:2375"), noExposure), outcome: finding,
		found: []result{{severity: critical, cause: "daemon", object: "port:tcp/2375", title: "Docker's API answers on 0.0.0.0:2375 without client certificates",
			value: "0.0.0.0:2375", read: "address 0.0.0.0:2375; whether the port is open could not be read"}}},
	{check: "docker.api-tcp", name: "docker.socket opened it", change: both(dockerd("0.0.0.0", 2375, true), listens(row("tcp", "0.0.0.0", 2375, "dockerd, systemd", "open", "ufw"))), outcome: finding,
		found: []result{{severity: critical, cause: "socket", object: "port:tcp/2375", title: "Docker's API answers on 0.0.0.0:2375", value: "0.0.0.0:2375"}}},
	{check: "docker.api-tcp", name: "loopback, a swarm and metrics", change: both(warned("127.0.0.1:2375", "[::1]:2375", "localhost:2375"), dockerd("127.0.0.1", 2375, true),
		dockerd("0.0.0.0", 2377, false), dockerd("0.0.0.0", 9323, false)), outcome: pass, read: "no address outside this host"},
	{check: "docker.api-tcp", name: "no Docker", change: noDockerHere, outcome: spared, reason: withoutDocker},
	{check: "docker.api-tcp", name: "Docker is late", change: dockerLate, outcome: unsure, reason: late},
	{check: "docker.api-tcp", name: "Docker is late, and docker.socket opened a port", change: both(dockerLate, dockerd("0.0.0.0", 2375, true)), outcome: finding, reason: late,
		found: []result{{severity: high, cause: "socket", object: "port:tcp/2375", title: "Docker's API answers on 0.0.0.0:2375", value: "0.0.0.0:2375"}}},
	{check: "docker.api-tcp", name: "the listeners are late", change: func(f *fixture) { f.fail(facts.PartListeners, facts.ReasonLate) }, outcome: unsure, reason: late},

	{check: "docker.socket-mount", name: "none", outcome: pass, read: "1 container, none with the socket"},
	{check: "docker.socket-mount", name: "traefik", change: runs(facts.Container{Name: "traefik", Mounts: []facts.Mount{{Source: "/var/run/docker.sock", ReadOnly: true}}}), outcome: finding,
		found: []result{{severity: high, cause: "mount", object: "container:traefik", title: "Container traefik can control Docker", value: "/var/run/docker.sock",
			read: "mount /var/run/docker.sock, read-only; does not run as root"}}},
	{check: "docker.socket-mount", name: "root with a folder that holds it", change: runs(facts.Container{Name: "backup", Root: true, Mounts: mounts("/srv", "/var/run/")},
		facts.Container{Name: "agent", Mounts: mounts("/", "/run")}), outcome: finding,
		found: []result{{severity: high, cause: "mount", object: "container:backup", title: "Container backup can control Docker", value: "/var/run", read: "mount /var/run, writable; runs as root"}}},
	{check: "docker.socket-mount", name: "two containers of a service", change: runs(facts.Container{Name: "ops-proxy-1", Project: "ops", Service: "proxy", Mounts: mounts("/run/docker.sock")},
		facts.Container{Name: "ops-proxy-2", Project: "ops", Service: "proxy", Mounts: mounts("/run/docker.sock")}), outcome: finding,
		found: []result{{severity: high, cause: "mount", object: "compose:ops/proxy", title: "Container proxy can control Docker", value: "/run/docker.sock"}}},
	{check: "docker.socket-mount", name: "names that change", change: runs(facts.Container{Name: "brave_curie", Made: true, Image: "reg.example.com:5000/portainer/portainer-ce:2.21@sha256:ab", Mounts: mounts("/run/docker.sock")},
		facts.Container{Name: "watch.1.x8d", Service: "watch", Made: true, Image: "watchtower", Mounts: mounts("/run/docker.sock")}), outcome: finding, found: []result{
		{severity: high, cause: "mount", object: "image:reg.example.com:5000/portainer/portainer-ce", title: "Container reg.example.co…er/portainer-ce can control Docker", value: "/run/docker.sock"},
		{severity: high, cause: "mount", object: "service:watch", title: "Container watch can control Docker", value: "/run/docker.sock"},
	}},
	{check: "docker.socket-mount", name: "no Docker", change: noDockerHere, outcome: spared, reason: withoutDocker},
	{check: "docker.socket-mount", name: "too many", change: manyContainers, outcome: unsure, reason: moreContainers},
	{check: "docker.socket-mount", name: "too many mounts", change: func(f *fixture) {
		f.Facts.Docker.Containers[0].Mounts = make([]facts.Mount, facts.MaxMounts)
		f.Facts.Cut = []string{facts.PartDocker}
	}, outcome: unsure, reason: moreMounts},

	{check: "docker.privileged", name: "none", outcome: pass, read: "1 container, none with the host's rights"},
	{check: "docker.privileged", name: "each way", change: runs(
		facts.Container{Name: "a", Root: true, Privileged: true, Caps: []string{"CAP_SYS_ADMIN"}},
		facts.Container{Name: "b", Caps: []string{"NET_ADMIN", "CAP_SYS_MODULE", "SYS_ADMIN"}},
		facts.Container{Name: "c", Root: true, HostPID: true},
		facts.Container{Name: "d", SecurityOpt: []string{"no-new-privileges", "seccomp=unconfined", "apparmor:unconfined"}},
		facts.Container{Name: "e", Mounts: mounts("/var/lib/docker", "/etc", "/srv", "/etc/nginx")},
	), outcome: finding, found: []result{
		{severity: high, cause: "privileged", object: "container:a", title: "Container a has the rights of the host", value: "SYS_ADMIN, privileged"},
		{severity: high, cause: "capability", object: "container:b", title: "Container b has the rights of the host", value: "SYS_ADMIN, SYS_MODULE"},
		{severity: high, cause: "processes", object: "container:c", title: "Container c has the rights of the host", value: "pid: host"},
		{severity: high, cause: "unconfined", object: "container:d", title: "Container d has the rights of the host", value: "apparmor=unconfined, seccomp=unconfined"},
		{severity: high, cause: "mount", object: "container:e", title: "Container e has the rights of the host", value: "mount /etc, mount /var/lib/docker"},
	}},
	{check: "docker.privileged", name: "ways that are fine", change: runs(facts.Container{Name: "vpn", Root: true, Caps: []string{"NET_ADMIN", "CAP_NET_RAW"}, SecurityOpt: []string{"label=disable"},
		Mounts: []facts.Mount{{Source: "/", ReadOnly: true}, {Source: "/dev/net/tun"}}}, facts.Container{Name: "top", HostPID: true}), outcome: pass, read: "3 containers, none with the host's rights"},
	{check: "docker.privileged", name: "no Docker", change: noDockerHere, outcome: spared, reason: withoutDocker},
	{check: "docker.privileged", name: "late", change: dockerLate, outcome: unsure, reason: late},
}
