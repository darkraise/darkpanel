//go:build harness

package harness

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/update"
	"github.com/darkraise/darkpanel/test/harness/vm"
)

// m14wHost is one of the two hosts that TestM14WireGuard connects.
type m14wHost struct {
	name, id string
	vm       *vm.VM
}

func (r *m14wRun) controller() m14wHost { return m14wHost{"controller", r.f.localID, r.f.controller} }
func (r *m14wRun) agent() m14wHost      { return m14wHost{"agent", r.f.agentID, r.f.agent} }
func (r *m14wRun) hosts() []m14wHost    { return []m14wHost{r.controller(), r.agent()} }

// m14wWay is a way through a tunnel: from one host to the address of the other.
type m14wWay struct {
	from, to m14wHost
	addr     string
}

// ways are both ways between the hosts of d. That of the agent's host comes
// first: after its restart it shows that this host found the other one by
// itself, before a packet of the other one brings the two together.
func (r *m14wRun) ways(d mesh.NetworkDetails) []m14wWay {
	c, a := r.controller(), r.agent()
	return []m14wWay{{a, c, m14wMember(d, c.id).Address}, {c, a, m14wMember(d, a.id).Address}}
}

// root runs a script as root on v, up to the first command that fails, which
// fails the test.
func (r *m14wRun) root(t *testing.T, v *vm.VM, script string) string {
	t.Helper()
	return strings.TrimSpace(m3Run(r.ctx, t, v, "sudo bash -ec "+m3Quote(script)))
}

// cleanup runs a script as root on v at the end of the step, whatever comes of
// it.
func (r *m14wRun) cleanup(t *testing.T, v *vm.VM, script string) {
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = v.Run(ctx, "sudo bash -c "+m3Quote(script))
	})
}

func (r *m14wRun) eventually(t *testing.T, limit time.Duration, check func(ctx context.Context) error) {
	t.Helper()
	if err := eventually(r.ctx, limit, check); err != nil {
		t.Fatal(err)
	}
}

// now is the time of the controller, whose clock the times on the page come
// from.
func (r *m14wRun) now(t *testing.T) time.Time {
	t.Helper()
	return time.Unix(vmNow(r.ctx, t, r.f.controller), 0)
}

// change makes a change of the module on the controller.
func (r *m14wRun) change(t *testing.T, action string, input, out any) Change {
	t.Helper()
	ch, err := r.f.api.Apply(r.ctx, "", "wireguard."+action+"/v1", input, out)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// details is a network as its page shows it.
func (r *m14wRun) details(ctx context.Context, name string) (mesh.NetworkDetails, error) {
	var d mesh.NetworkDetails
	err := r.f.api.Read(ctx, "", "wireguard.network.get/v1", mesh.NetworkGetInput{Network: name}, &d)
	return d, err
}

// held is what a host itself says of a network.
func (r *m14wRun) held(ctx context.Context, hostID, name string) (mesh.NetworkStatus, error) {
	var s mesh.HostStatus
	if err := r.f.api.Read(ctx, hostID, "wireguard.host.status/v1", mesh.NoInput{}, &s); err != nil {
		return mesh.NetworkStatus{}, err
	}
	i := slices.IndexFunc(s.Networks, func(n mesh.NetworkStatus) bool { return n.Name == name })
	if i < 0 {
		return mesh.NetworkStatus{}, fmt.Errorf("harness: the host has no network %s: %s", name, m3JSON(s))
	}
	return s.Networks[i], nil
}

// connect makes a network of the two hosts, each reached at the address given,
// or for "" at the one that Darkpanel picks. A minute later at most the page
// shows them connected, and each reaches the other.
func (r *m14wRun) connect(t *testing.T, name, controller, agent string) mesh.NetworkDetails {
	t.Helper()
	r.change(t, "network.create", mesh.NetworkCreateInput{Name: name, Hosts: []mesh.HostChoice{
		{HostID: r.f.localID, Endpoint: controller}, {HostID: r.f.agentID, Endpoint: agent},
	}}, nil)
	d := r.ready(t, name, time.Time{}, time.Minute)
	for _, w := range r.ways(d) {
		if err := m3dDockReach(r.ctx, w.from.vm, w.addr, 22); err != nil {
			t.Fatalf("%s does not reach port 22 of %s through the tunnel: %v", w.from.name, w.to.name, err)
		}
	}
	return d
}

// ready waits until the page shows both hosts of a network up to date and
// connected, by answers they gave after since.
func (r *m14wRun) ready(t *testing.T, name string, since time.Time, limit time.Duration) mesh.NetworkDetails {
	t.Helper()
	began := time.Now()
	var d mesh.NetworkDetails
	r.eventually(t, limit, func(ctx context.Context) error {
		var err error
		if d, err = r.details(ctx, name); err != nil {
			return err
		}
		return m14wReady(d, since)
	})
	t.Logf("the network %s is ready after %s", name, time.Since(began).Round(time.Second))
	return d
}

// pings waits until each host of d gets an answer from the other one's address.
func (r *m14wRun) pings(t *testing.T, d mesh.NetworkDetails, limit time.Duration) {
	t.Helper()
	began := time.Now()
	for _, w := range r.ways(d) {
		r.eventually(t, limit-time.Since(began), func(ctx context.Context) error {
			_, err := w.from.vm.Run(ctx, "ping -q -c 1 -W 1 "+w.addr)
			return err
		})
	}
	t.Logf("the hosts reach each other after %s", time.Since(began).Round(100*time.Millisecond))
}

// onlyOut leaves the controller's host in the network without an address, so
// that it only connects to the other one.
func (r *m14wRun) onlyOut(t *testing.T) mesh.NetworkDetails {
	t.Helper()
	d := r.ready(t, m14wName, time.Time{}, time.Minute)
	if m14wMember(d, r.f.localID).Endpoint != "" {
		r.change(t, "host.update", mesh.HostUpdateInput{Network: m14wName, HostID: r.f.localID, Endpoint: mesh.NoEndpoint}, nil)
		d = r.ready(t, m14wName, time.Time{}, time.Minute)
	}
	if m := m14wMember(d, r.f.localID); m.Endpoint != "" || m.PortRule != mesh.RuleNone {
		t.Errorf("the controller's host is %s; want it without an address and without a rule for its port", m3JSON(m))
	}
	return d
}

// untouched checks that the agent's own wg0 is as it was made, and that the
// host's tab lists it as one that Darkpanel leaves alone.
func (r *m14wRun) untouched(t *testing.T) {
	t.Helper()
	r.eventually(t, 30*time.Second, func(ctx context.Context) error { // after a reboot it comes with the network
		out, err := r.f.agent.Run(ctx, "sudo bash -ec "+m3Quote(m14wOwn))
		if out = strings.TrimSpace(out); err == nil && out != r.own {
			err = fmt.Errorf("harness: the agent's own wg0 was\n%s\nand is\n%s", r.own, out)
		}
		return err
	})
	if r.uninstalled {
		return
	}
	var d mesh.HostDetails
	if err := r.f.api.Read(r.ctx, "", "wireguard.host.get/v1", mesh.HostGetInput{HostID: r.f.agentID}, &d); err != nil {
		t.Fatal(err)
	}
	if want := []mesh.Unmanaged{{Interface: "wg0", Port: mesh.DefaultPort, Peers: 1}}; !slices.Equal(d.Unmanaged, want) {
		t.Errorf("the tab of the agent's host lists other interfaces than wg0: %s", m3JSON(d))
	}
}

// serve has both hosts listen on m14wClosed.
func (r *m14wRun) serve(t *testing.T) {
	t.Helper()
	for _, h := range r.hosts() {
		r.root(t, h.vm, "systemctl -q is-active m14w-serve || systemd-run --quiet --collect --unit=m14w-serve "+m14wServe)
		r.eventually(t, 15*time.Second, func(ctx context.Context) error { return m3dDockReach(ctx, h.vm, "127.0.0.1", m14wClosed) })
	}
}

// web runs a container on the agent's host that serves 14000/tcp and comes back
// after a restart, and answers its own address.
func (r *m14wRun) web(t *testing.T, publish ...string) string {
	t.Helper()
	ref, err := m3dxImage("pebble")
	if err != nil {
		t.Fatal(err)
	}
	r.root(t, r.f.agent, "docker pull --quiet "+ref+" || { sleep 5; docker pull --quiet "+ref+"; }")
	args := []string{"run", "-d", "--restart", "always", "--name", m14wWeb}
	for _, p := range publish {
		args = append(args, "-p", p)
	}
	r.cleanup(t, r.f.agent, "docker rm -f "+m14wWeb)
	m3dDocker(r.ctx, t, r.f.agent, append(args, ref)...)
	m3dWaitRunning(r.ctx, t, r.f.agent, m14wWeb)
	return strings.TrimSpace(m3dDocker(r.ctx, t, r.f.agent, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", m14wWeb))
}

// tunnel gives the device this configuration, in the place of the one before.
func (r *m14wRun) tunnel(t *testing.T, config string) {
	t.Helper()
	script := "wg-quick down " + m14wName + " </dev/null 2>&1 || true\numask 077\ncat >/etc/wireguard/" + m14wName + ".conf\nwg-quick up " + m14wName
	if _, err := r.f.scanner.RunInput(r.ctx, "sudo bash -ec "+m3Quote(script), strings.NewReader(config)); err != nil {
		t.Fatal(err)
	}
}

// answers waits until each of these addresses answers the device's pings and
// takes its connections to port 22.
func (r *m14wRun) answers(t *testing.T, limit time.Duration, addrs ...string) {
	t.Helper()
	for _, addr := range addrs {
		r.eventually(t, limit, func(ctx context.Context) error {
			if _, err := r.f.scanner.Run(ctx, "ping -q -c 1 -W 2 "+addr); err != nil {
				return err
			}
			return m3dDockReach(ctx, r.f.scanner, addr, 22)
		})
	}
}

// blocked checks that neither a ping nor a connection of the device gets
// through to what is at addr.
func (r *m14wRun) blocked(t *testing.T, what, addr string, port int) {
	t.Helper()
	if _, err := r.f.scanner.Run(r.ctx, "ping -q -c 2 -W 2 "+addr); err == nil {
		t.Errorf("a ping of the device reaches %s at %s", what, addr)
	}
	if m3dDockReach(r.ctx, r.f.scanner, addr, port) == nil {
		t.Errorf("a connection of the device reaches %s at %s, port %d", what, addr, port)
	}
}

// stopAgent stops the agent of h and waits until the host is offline. start
// starts it again, which the end of the step does too.
func (r *m14wRun) stopAgent(t *testing.T, h m14wHost) (start func()) {
	t.Helper()
	r.cleanup(t, h.vm, "systemctl start "+update.AgentUnit)
	r.root(t, h.vm, "systemctl stop "+update.AgentUnit)
	waitHosts(r.ctx, t, r.f, time.Minute, func(hosts []core.Host) error {
		if o, ok := findHost(hosts, h.id); !ok || o.Online {
			return fmt.Errorf("host %s is listed %t, online %t", h.name, ok, o.Online)
		}
		return nil
	})
	return func() {
		t.Helper()
		r.root(t, h.vm, "systemctl start "+update.AgentUnit)
	}
}

// active waits until a unit of v is active.
func (r *m14wRun) active(t *testing.T, v *vm.VM, unit string, limit time.Duration) {
	t.Helper()
	r.eventually(t, limit, func(ctx context.Context) error {
		out, err := v.Run(ctx, "systemctl is-active "+unit+" || true")
		if state := strings.TrimSpace(out); err == nil && state != "active" {
			err = fmt.Errorf("harness: %s is %s", unit, state)
		}
		return err
	})
}

// goes checks that change takes every trace of its network off h within limit.
func (r *m14wRun) goes(t *testing.T, h m14wHost, limit time.Duration, change func()) {
	t.Helper()
	before := "\n" + r.root(t, h.vm, m14wTraces)
	for _, kind := range []string{"interface", "unit", "record", "rule", "drop"} {
		if !strings.Contains(before, "\n"+kind+" ") {
			t.Errorf("%s: no %s of the network is found while it is there:%s", h.name, kind, before)
		}
	}
	change()
	r.eventually(t, limit, func(ctx context.Context) error {
		out, err := h.vm.Run(ctx, "sudo bash -ec "+m3Quote(m14wTraces))
		if left := strings.TrimSpace(out); err == nil && left != "" {
			err = fmt.Errorf("harness: %s still has\n%s", h.name, left)
		}
		return err
	})
}

// m14wChange is a change in the list of changes.
type m14wChange struct {
	ID        string            `json:"id"`
	HostID    *string           `json:"hostId"`
	Action    string            `json:"action"`
	State     string            `json:"state"`
	Actor     string            `json:"actor"`
	CreatedAt time.Time         `json:"createdAt"`
	Error     *core.ErrorDetail `json:"error"`
}

func (c m14wChange) String() string {
	s := fmt.Sprintf("%s %s by %s: %s", c.CreatedAt.Format(time.TimeOnly), c.Action, c.Actor, c.State)
	if c.Error != nil {
		s += fmt.Sprintf(" (%s: %s)", c.Error.Code, c.Error.Message)
	}
	return s
}

// changes are the newest changes of a host, or of all with no id.
func (r *m14wRun) changes(ctx context.Context, hostID string) ([]m14wChange, error) {
	var out struct {
		Changes []m14wChange `json:"changes"`
	}
	q := url.Values{"limit": {"50"}}
	if hostID != "" {
		q.Set("hostId", hostID)
	}
	err := r.f.api.do(ctx, http.MethodGet, "/api/v1/changes?"+q.Encode(), nil, &out)
	return out.Changes, err
}

// look logs what there is to see of WireGuard after a step that failed: what
// the pages show, what each host says, what was changed, and what the machines
// themselves have.
func (r *m14wRun) look(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), time.Minute)
	defer cancel()
	show := func(what string, v any, err error) {
		if err != nil {
			t.Logf("%s: %v", what, err)
			return
		}
		t.Logf("%s: %s", what, m3JSON(v))
	}
	var list mesh.NetworkList
	show("the networks", &list, r.f.api.Read(ctx, "", "wireguard.network.list/v1", mesh.NoInput{}, &list))
	for _, n := range list.Networks {
		d, err := r.details(ctx, n.Name)
		show("the network "+n.Name, d, err)
	}
	names := map[string]string{}
	for _, h := range r.hosts() {
		names[h.id] = h.name
		var s mesh.HostStatus
		show(h.name+" says", &s, r.f.api.Read(ctx, h.id, "wireguard.host.status/v1", mesh.NoInput{}, &s))
	}
	changes, err := r.changes(ctx, "")
	lines := []string{fmt.Sprintf("the newest changes (%v):", err)}
	for _, c := range changes {
		where := "the controller"
		if c.HostID != nil {
			where = names[*c.HostID]
		}
		lines = append(lines, where+": "+c.String())
	}
	t.Log(strings.Join(lines, "\n"))
	for _, m := range []m14wHost{r.controller(), r.agent(), {"scanner", "", r.f.scanner}} {
		out, err := m.vm.Run(ctx, "sudo bash -c "+m3Quote(m14wLook))
		t.Logf("%s has (%v):\n%s", m.name, err, out)
	}
}

// m14wLook prints what a machine has of WireGuard. wg hides private keys.
const m14wLook = `exec 2>&1
uname -r; uptime; grep '^wireguard ' /proc/modules
ip -br addr; ip -4 route; ip -6 route; ss -Hlunp
if command -v wg >/dev/null; then wg show; fi
if command -v conntrack >/dev/null; then conntrack -L -p udp; conntrack -L -f ipv6 -p udp; fi
ls -la ` + m14wDir + `
if command -v ufw >/dev/null; then ufw status; fi
if command -v docker >/dev/null; then docker ps -a; fi
systemctl status --no-pager --lines=0 'darkpanel-wg-*'
journalctl --no-pager -b -n 100 -u 'darkpanel-wg-*' -u ` + update.AgentUnit + ` -u ` + update.ControllerUnit + `
true`

// m14wOwn prints the agent's own wg0 without what it counts.
const m14wOwn = `wg show wg0
ip -br addr show dev wg0
ip route show dev wg0
sha256sum /etc/wireguard/wg0.conf`

// m14wTraces prints a line for each interface, unit, record and firewall rule
// that a host has of networks, those included by which it passes nothing on.
const m14wTraces = `for i in /sys/class/net/wg-*; do [ ! -e "$i" ] || echo "interface ${i##*/}"; done
find /etc/systemd/system -name 'darkpanel-wg-*' -printf 'unit %p\n'
systemctl list-units --all --plain --no-legend 'darkpanel-wg-*' | sed 's/^/unit loaded: /'
find ` + m14wDir + ` -mindepth 1 -printf 'record %p\n' 2>/dev/null || true
ufw status | grep 'WireGuard ' | sed 's/^/rule /' || true
iptables-save -t raw | sed -n 's/^-A PREROUTING -i wg-/drop &/p'`

// m14wServe takes connections to m14wClosed until it is stopped.
var m14wServe = "/usr/bin/python3 -c " + m3Quote(fmt.Sprintf("import socket\ns = socket.create_server((\"\", %d))\nwhile True: s.accept()[0].close()\n", m14wClosed))

// m14wOutsideAddr is the address of a machine behind the agent's host.
const m14wOutsideAddr = "198.51.100.2"

// m14wOutside makes that machine, a network namespace that listens on
// m14wClosed. Its only way out is the host, so whatever the host passes on to it
// is answered.
var m14wOutside = `ip netns add m14w
ip link add m14w type veth peer name eth0 netns m14w
ip addr add 198.51.100.1/24 dev m14w
ip link set m14w up
ip -n m14w addr add ` + m14wOutsideAddr + `/24 dev eth0
ip -n m14w link set eth0 up
ip -n m14w route add default via 198.51.100.1
systemd-run --quiet --collect --unit=m14w-outside "$(command -v ip)" netns exec m14w ` + m14wServe

// m14wForget makes the agent's host forget the packets that came to the
// network's port. UFW lets more of them in without a rule while it remembers.
var m14wForget = fmt.Sprintf(`conntrack -L -p udp >/dev/null
for family in ipv4 ipv6; do for side in src dst; do
	conntrack -D -f $family -p udp --orig-port-$side %d || true
done; done`, m14wPort)

// m14wHoldUnit has the network's port for the first minute after a boot. It has
// started when the port is taken, and the network's unit waits for that.
var m14wHoldUnit = fmt.Sprintf(`[Unit]
Description=Hold %[1]d/udp for a minute
Before=%[2]s

[Service]
ExecStart=/usr/bin/python3 -c "import socket, time; s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind(('0.0.0.0', %[1]d)); time.sleep(60)"
ExecStartPost=/bin/sh -c "until ss -Hlun 'sport = :%[1]d' | grep -q .; do sleep 0.1; done"

[Install]
WantedBy=multi-user.target
`, m14wPort, m14wUnit)

// m14wInstall installs packages. An apt run that the image began by itself may
// have the lock.
func m14wInstall(packages ...string) string {
	return "DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 -y install --no-install-recommends " + strings.Join(packages, " ")
}

// m14wMember is the host of d with that id, empty when it is not in d.
func m14wMember(d mesh.NetworkDetails, id string) mesh.Member {
	i := slices.IndexFunc(d.Members, func(m mesh.Member) bool { return m.HostID == id })
	if i < 0 {
		return mesh.Member{}
	}
	return d.Members[i]
}

// m14wPairs are the connections between the hosts of d, as each end has them.
func m14wPairs(d mesh.NetworkDetails) (names []string, pairs []mesh.Connection) {
	for _, m := range d.Members {
		for _, p := range m.Peers {
			if p.Host != "" {
				names, pairs = append(names, m.Host+" to "+p.Host), append(pairs, p)
			}
		}
	}
	return names, pairs
}

// m14wStanding is how a host stands in its network, in the words of the page.
func m14wStanding(m mesh.Member) string {
	s := fmt.Sprintf("%s is %s (%s)", m.Host, m.State, m.Detail)
	if m.RetryAt != nil {
		s += ", with the next try at " + m.RetryAt.Format(time.TimeOnly)
	}
	return s
}

// m14wReady accepts a network whose two hosts have answered after since, are up
// to date and connected. Its error has the words of the page.
func m14wReady(d mesh.NetworkDetails, since time.Time) error {
	var wrong []string
	add := func(format string, args ...any) { wrong = append(wrong, fmt.Sprintf(format, args...)) }
	for _, m := range d.Members {
		if m.State != mesh.MemberCurrent {
			add("%s", m14wStanding(m))
		}
		if m.ReadAt == nil || !m.ReadAt.After(since) {
			add("%s has not answered lately", m.Host)
		}
	}
	names, pairs := m14wPairs(d)
	for i, p := range pairs {
		if p.State != mesh.PairConnected {
			add("%s is %s (%s; %s)", names[i], p.State, p.Why, p.Hint)
		}
	}
	if len(d.Members) != 2 || len(pairs) != 2 {
		add("it has %d hosts with %d connections in all, want 2 and 2", len(d.Members), len(pairs))
	}
	if len(wrong) > 0 {
		return fmt.Errorf("harness: the network %s: %s", d.Network.Name, strings.Join(wrong, "; "))
	}
	return nil
}

// m14wDown accepts a network whose two hosts are not connected for the reason
// why.
func m14wDown(d mesh.NetworkDetails, why string) error {
	names, pairs := m14wPairs(d)
	for i, p := range pairs {
		if p.State != mesh.PairDown || p.Why != why {
			return fmt.Errorf("harness: %s is %s (%s), want it down (%s)", names[i], p.State, p.Why, why)
		}
	}
	if len(pairs) != 2 {
		return fmt.Errorf("harness: %d connections, want 2", len(pairs))
	}
	return nil
}

// m14wWiden has a device with this configuration send what is for all of more
// to its host with the address at. Its error does not show the configuration,
// which has a private key.
func m14wWiden(config, at string, more ...string) (string, error) {
	allowed := "AllowedIPs = " + at + "/32"
	if n := strings.Count(config, allowed+"\n"); n != 1 {
		return "", fmt.Errorf("harness: the configuration has the line %q %d times, want once", allowed, n)
	}
	return strings.Replace(config, allowed+"\n", strings.Join(append([]string{allowed}, more...), ", ")+"\n", 1), nil
}

// m14wTimes is when a unit began to start, was up, and ended, after the boot.
type m14wTimes struct{ began, up, ended time.Duration }

// m14wShowTimes prints the times of units for m14wUnits.
func m14wShowTimes(units ...string) string {
	return "for u in " + strings.Join(units, " ") + "; do systemctl show -p Id,InactiveExitTimestampMonotonic,ActiveEnterTimestampMonotonic,InactiveEnterTimestampMonotonic $u; echo; done"
}

// m14wUnits reads what m14wShowTimes printed.
func m14wUnits(show string) map[string]m14wTimes {
	units := map[string]m14wTimes{}
	for block := range strings.SplitSeq(show, "\n\n") {
		var id string
		var at m14wTimes
		for line := range strings.Lines(block) {
			k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
			n, _ := strconv.ParseInt(v, 10, 64)
			d := time.Duration(n) * time.Microsecond
			switch k {
			case "Id":
				id = v
			case "InactiveExitTimestampMonotonic":
				at.began = d
			case "ActiveEnterTimestampMonotonic":
				at.up = d
			case "InactiveEnterTimestampMonotonic":
				at.ended = d
			}
		}
		units[id] = at
	}
	return units
}

// m14wOrder checks that the network's unit started when UFW was up, and was up
// itself before Docker and the agent began to start.
func m14wOrder(show string) error {
	units := m14wUnits(show)
	wg := units[m14wUnit]
	if wg.began == 0 || wg.up == 0 {
		return errors.New("harness: the network's unit has not started")
	}
	var errs []error
	if ufw := units["ufw.service"]; ufw.up == 0 || ufw.up > wg.began {
		errs = append(errs, fmt.Errorf("harness: UFW was up after %s, the network's unit began after %s", ufw.up, wg.began))
	}
	for _, id := range []string{"docker.service", update.AgentUnit} {
		if at := units[id]; at.began < wg.up {
			errs = append(errs, fmt.Errorf("harness: %s began after %s, the interface was up after %s", id, at.began, wg.up))
		}
	}
	return errors.Join(errs...)
}

// m14wLate is how long after the end of m14wHold the network's unit was up.
func m14wLate(show string) (time.Duration, error) {
	units := m14wUnits(show)
	free, up := units[m14wHold].ended, units[m14wUnit].up
	if free == 0 || up < free {
		return 0, fmt.Errorf("harness: the port was free after %s and the interface up after %s, so it was not taken", free, up)
	}
	return up - free, nil
}
