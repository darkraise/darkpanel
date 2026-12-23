package rules

import (
	"cmp"
	"net"
	"net/netip"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

var dockerChecks = []Check{
	{
		ID: "docker.api-tcp", Title: "Docker's API on the network", Group: "Docker", Since: 1,
		Expected: "The local socket only, or client certificates",
		Why:      "Whoever reaches this address controls the host without a password.",
		judge:    (*host).dockerAPI,
		remedies: []remedy{
			{cause: "daemon", scope: admin,
				text:     "Remove the address from hosts in /etc/docker/daemon.json, or from -H in Docker's unit, then restart Docker, which restarts its containers. From elsewhere use docker -H ssh://USER@HOST.",
				commands: []command{{label: "Restart Docker", line: "sudo systemctl daemon-reload && sudo systemctl restart docker.service"}}},
			{cause: "socket", scope: admin,
				text:     "Remove the line ListenStream= with this port in /etc/systemd/system/docker.socket.d, then restart Docker, which restarts its containers. From elsewhere use docker -H ssh://USER@HOST.",
				commands: []command{{label: "Restart Docker", line: "sudo systemctl daemon-reload && sudo systemctl restart docker.socket docker.service"}}},
		},
	},
	{
		ID: "docker.socket-mount", Title: "Containers with Docker's socket", Group: "Docker", Since: 1,
		Expected: "No container can reach the socket",
		Why:      "A program that controls Docker is root on the host. Mounting it read-only does not help.",
		judge:    (*host).socketMount,
		remedies: []remedy{
			{cause: "mount", page: "docker", scope: operate,
				text: "Leave the mount out {where}, or put a proxy that filters requests in between."},
		},
	},
	{
		ID: "docker.privileged", Title: "Containers with the host's rights", Group: "Docker", Since: 1,
		Expected: "Only the capability or device it needs",
		Why:      "Getting out of such a container is easy, so a hole in its program is a hole in the host.",
		judge:    (*host).privileged,
		remedies: []remedy{
			{cause: "privileged", page: "docker", scope: operate, text: "Replace privileged by cap_add or devices {where}."},
			{cause: "capability", page: "docker", scope: operate,
				text: "Take {rights} out of cap_add {where}, and leave only the capability it needs."},
			{cause: "processes", page: "docker", scope: operate, text: "Leave pid: host out {where}."},
			{cause: "unconfined", page: "docker", scope: operate, text: "Leave {rights} out of security_opt {where}."},
			{cause: "mount", page: "docker", scope: operate, text: "Mount only the folder it needs {where}, or mount it read-only."},
		},
	},
}

const noDocker = "Docker does not run on this host."

// docker says that the containers can be judged.
func (h *host) docker() (verdict, bool) {
	if g := h.gap(facts.PartDocker); g.all {
		return unknown(g.why), false
	}
	if !h.Facts.Docker.Present {
		return skipped(noDocker), false
	}
	return verdict{}, true
}

// apiPort is a TCP port at which Docker's API answers.
type apiPort struct {
	number    int
	addresses []string
	socket    bool // docker.socket opened it, and Docker gives no warning then
}

// readAPI lists the ports outside loopback of which Docker says that its API
// answers there without client certificates, and those that systemd holds for
// it. Whatever dockerd alone holds without a warning is something else, such
// as a swarm's.
func (h *host) readAPI() {
	add := func(address string, socket bool) {
		name, port, err := net.SplitHostPort(address)
		number, _ := strconv.Atoi(port)
		if ip, _ := netip.ParseAddr(name); err != nil || ip.IsLoopback() || name == "localhost" {
			return
		}
		i := slices.IndexFunc(h.api, func(p apiPort) bool { return p.number == number })
		if i < 0 {
			h.api = append(h.api, apiPort{number: number, socket: socket})
			i = len(h.api) - 1
		}
		h.api[i].addresses = append(h.api[i].addresses, address)
	}
	for _, address := range h.Facts.Docker.Warned {
		add(address, false)
	}
	for _, l := range h.Facts.Listeners {
		if l.Systemd && l.Proto == "tcp" && slices.Contains(strings.Split(l.Process, ", "), "dockerd") {
			add(net.JoinHostPort(l.Addr, strconv.Itoa(l.Port)), true)
		}
	}
}

// dockerAnswers reports whether Docker's API answers at a port.
func (h *host) dockerAnswers(p port) bool {
	return p.proto == "tcp" && slices.ContainsFunc(h.api, func(a apiPort) bool { return a.number == p.number })
}

func (h *host) dockerAPI() verdict {
	if v, _ := h.docker(); v.skip != "" {
		return v
	}
	var v verdict
	for _, p := range h.api {
		d := Data{Title: title("Docker's API answers on %s without client certificates", sorted(p.addresses)[0]), Value: list(p.addresses), Cause: "daemon"}
		if p.socket {
			d.Title, d.Cause = title("Docker's API answers on %s", sorted(p.addresses)[0]), "socket"
		}
		f := Finding{Object: port{proto: "tcp", number: p.number}.object("dockerd"), Severity: report.SeverityHigh}
		reach, _ := h.reach("tcp", p.number)
		reached := strconv.Itoa(p.number) + "/tcp " + reach
		switch reach {
		case reachOpen:
			f.Severity = report.SeverityCritical
		case reachUnknown:
			f.Severity, f.Sure, reached = report.SeverityCritical, report.SeverityHigh, "whether the port is open could not be read"
		}
		d.Read = read("address "+d.Value, reached)
		f.Data = d
		v.found = append(v.found, f)
	}
	if g := h.gap(facts.PartDocker); g.all {
		v.missing.add(g.why, "port:")
	}
	if g := h.gap(facts.PartListeners); g.why != "" {
		v.missing.add(g.why, "port:")
	}
	v.read = "no address outside this host"
	return v
}

// called is a container's object, and how titles and values call it. They stay
// the same when the container is made anew.
func called(c facts.Container) (object, short, whole string) {
	switch {
	case c.Service != "" && c.Project != "":
		return "compose:" + c.Project + "/" + c.Service, c.Service, c.Project + "/" + c.Service
	case c.Service != "":
		return "service:" + c.Service, c.Service, c.Service
	case c.Made && c.Image != "":
		image := repository(c.Image)
		return "image:" + image, image, image
	}
	return "container:" + c.Name, c.Name, c.Name
}

// where is how a sentence ends that says where a container gets other settings.
func where(c facts.Container) string {
	switch {
	case c.Service != "" && c.Project != "":
		return "in its Compose file"
	case c.Service != "":
		return "in its swarm service"
	}
	return "when you start it anew"
}

// repository is an image without its tag and digest. An image that was started
// by its id has no other name.
func repository(image string) string {
	if strings.HasPrefix(image, "sha256:") {
		return image
	}
	image, _, _ = strings.Cut(image, "@")
	if i := strings.LastIndex(image, ":"); i > strings.LastIndex(image, "/") {
		image = image[:i]
	}
	return image
}

// containerNamed is how values call the container that Docker calls name. known
// is false when nothing else is known of it.
func (h *host) containerNamed(name string) (whole string, known bool) {
	for _, c := range h.Facts.Docker.Containers {
		if c.Name == name {
			_, _, whole := called(c)
			return whole, true
		}
	}
	return name, false
}

// eachContainer makes one finding of the containers that share a name. judge
// returns what is wrong with one, nothing when all is well, and what else the
// finding says.
func (h *host) eachContainer(text string, judge func(facts.Container) (wrong []string, d Data)) verdict {
	if v, ok := h.docker(); !ok {
		return v
	}
	var v verdict
	why := h.gap(facts.PartDocker).why
	if why != "" {
		v.missing.add(why, "")
	}
	wrong := map[string][]string{}
	for _, c := range h.Facts.Docker.Containers {
		object, short, _ := called(c)
		v.missing.look(object)
		if why != "" && len(c.Mounts) >= facts.MaxMounts {
			v.missing.add(why, object)
		}
		values, d := judge(c)
		if len(values) == 0 {
			continue
		}
		if wrong[object] == nil {
			d.Title = title(text, short)
			d.Args["where"] = []string{where(c)}
			v.found = append(v.found, Finding{Object: object, Severity: report.SeverityHigh, Data: d})
		}
		wrong[object] = append(wrong[object], values...)
	}
	for i, f := range v.found {
		v.found[i].Data.Value = list(wrong[f.Object])
	}
	return v
}

func (h *host) socketMount() verdict {
	v := h.eachContainer("Container %s can control Docker", func(c facts.Container) ([]string, Data) {
		var wrong, looked []string
		for _, m := range c.Mounts {
			source := path.Clean(m.Source)
			socket := source == "/var/run/docker.sock" || source == "/run/docker.sock"
			if socket || c.Root && slices.Contains([]string{"/", "/run", "/var", "/var/run"}, source) {
				wrong = append(wrong, source)
				looked = append(looked, "mount "+source+mode(m))
			}
		}
		return wrong, Data{Read: read(append(looked, user(c))...), Cause: "mount", Args: args{}}
	})
	v.read = read(count(len(h.Facts.Docker.Containers), "container") + ", none with the socket")
	return v
}

func mode(m facts.Mount) string {
	if m.ReadOnly {
		return ", read-only"
	}
	return ", writable"
}

func user(c facts.Container) string {
	if c.Root {
		return "runs as root"
	}
	return "does not run as root"
}

func (h *host) privileged() verdict {
	v := h.eachContainer("Container %s has the rights of the host", func(c facts.Container) (wrong []string, d Data) {
		add := func(cause string, rights ...string) {
			if len(rights) == 0 {
				return
			}
			if d.Cause == "" {
				d.Cause, d.Args = cause, args{"rights": rights}
			}
			wrong = append(wrong, rights...)
		}
		if c.Privileged {
			add("privileged", "privileged")
		}
		var caps, open, mounts []string
		for _, name := range c.Caps {
			name = strings.TrimPrefix(strings.ToUpper(name), "CAP_")
			if slices.Contains([]string{"ALL", "SYS_ADMIN", "SYS_MODULE"}, name) {
				caps = append(caps, name)
			}
		}
		add("capability", caps...)
		if c.HostPID && c.Root {
			add("processes", "pid: host")
		}
		for _, option := range c.SecurityOpt {
			name, value, _ := strings.Cut(strings.Replace(option, ":", "=", 1), "=")
			if (name == "seccomp" || name == "apparmor") && value == "unconfined" {
				open = append(open, name+"=unconfined")
			}
		}
		add("unconfined", open...)
		for _, m := range c.Mounts {
			if source := path.Clean(m.Source); !m.ReadOnly && slices.Contains([]string{"/", "/etc", "/root", "/dev", "/var/lib/docker"}, source) {
				mounts = append(mounts, "mount "+source)
			}
		}
		add("mount", mounts...)
		d.Read = read("rights "+list(wrong), "capabilities "+cmp.Or(list(c.Caps), "none added"), user(c))
		return wrong, d
	})
	v.read = read(count(len(h.Facts.Docker.Containers), "container") + ", none with the host's rights")
	return v
}
