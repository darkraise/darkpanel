//go:build harness

package harness

import (
	"context"
	"flag"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/update"
)

var m14Flag = flag.Bool("m14", false, "run TestM14WireGuard; needs -os and -m2")

const (
	// m14wDeadline bounds TestM14WireGuard. The workflow step that runs it has
	// 40 minutes for it and its cleanups, and the rest of its -timeout for the
	// test of DNS records.
	m14wDeadline = 38 * time.Minute

	m14wName = "office" // the network of all steps but the last
	m14wUnit = "darkpanel-wg-" + m14wName + ".service"
	m14wDir  = "/var/lib/darkpanel/agent/wireguard/"
	// m14wPort is the UDP port of the agent's host in the first network. Its own
	// wg0 has the one before.
	m14wPort = mesh.DefaultPort + 1
	// m14wClosed is a TCP port that something listens on and no rule opens to
	// everyone.
	m14wClosed = 8099
	// m14wPublished is the port that the container m14wWeb is published on.
	m14wPublished = 8098
	m14wWeb       = "m14w-web"
	m14wHold      = "m14w-hold.service"
)

// m14wRun is what the steps of TestM14WireGuard share.
type m14wRun struct {
	ctx context.Context
	f   *fleet
	// own is the agent's own wg0 as it was made.
	own string
	// uninstalled reports that the agent's host has no agent any more.
	uninstalled bool
}

// TestM14WireGuard connects the two hosts of a lab through WireGuard networks
// made with the API, and a device on the third VM, on the kernel, the systemd
// and the UFW of -os. The agent's host has a WireGuard interface of its own,
// which every step has to leave as it is. The workflow selects the test with
// -run, -os, -m2 and -m14.
func TestM14WireGuard(t *testing.T) {
	if *osFlag == "" || *m2Flag == "" || !*m14Flag {
		t.Skip("no -os, -m2 or -m14 given: the VM tests run in .github/workflows/harness.yml")
	}
	ctx, cancel := context.WithTimeout(context.Background(), m14wDeadline)
	t.Cleanup(cancel)
	r := &m14wRun{ctx: ctx, f: m5dLab(ctx, t)}
	steps := []m12Step{
		{"foreign", true, r.foreign},
		{"create", true, r.create},
		{"switches", false, r.switches},
		{"device", false, r.device},
		{"offline", false, r.offline},
		{"port", false, r.port},
		{"reboot", false, r.reboot},
		{"revoke", false, r.revoke},
		{"remove", false, r.remove},
		{"uninstall", false, r.uninstall},
	}
	for i, s := range steps {
		steps[i].run = func(t *testing.T) {
			if ctx.Err() != nil {
				t.Fatalf("no time is left: %v", ctx.Err())
			}
			defer func() {
				if t.Failed() {
					r.look(t)
				}
			}()
			s.run(t)
			r.untouched(t)
		}
	}
	m12Steps(t, steps)
}

// foreign makes what an admin may have made on the agent's host before: wg0
// with wg-quick, on the port that networks begin with.
func (r *m14wRun) foreign(t *testing.T) {
	r.root(t, r.f.controller, m14wInstall("iputils-ping"))
	r.root(t, r.f.agent, m14wInstall("iputils-ping", "wireguard-tools", "conntrack"))
	r.root(t, r.f.agent, `umask 077
printf '[Interface]\nAddress = 192.168.214.1/24\nListenPort = `+strconv.Itoa(mesh.DefaultPort)+`\nPrivateKey = %s\n\n[Peer]\nPublicKey = %s\nAllowedIPs = 192.168.214.2/32\n' \
	"$(wg genkey)" "$(wg genkey | wg pubkey)" >/etc/wireguard/wg0.conf
systemctl enable --now wg-quick@wg0`)
	r.own = r.root(t, r.f.agent, m14wOwn)
}

// create connects the two hosts, each at the address that Darkpanel picks. The
// one with wg0 listens on the next port.
func (r *m14wRun) create(t *testing.T) {
	// Without it the firewall of the controller's host refuses every change.
	m3Run(r.ctx, t, r.f.controller, m6pAgentPortCommand())
	d := r.connect(t, m14wName, "", "")
	r.pings(t, d, 10*time.Second)
	if n := d.Network; n.State != mesh.NetworkOK || n.Pairs != 1 || n.Connected != 1 || n.MTU != 1420 {
		t.Errorf("the network is %s; want it ok, its one pair connected and the MTU 1420", m3JSON(n))
	}
	for _, want := range []struct {
		host     m14wHost
		endpoint string
	}{
		{r.controller(), fmt.Sprintf("%s:%d", targetIPv4, mesh.DefaultPort)},
		{r.agent(), fmt.Sprintf("%s:%d", agentIPv4, m14wPort)},
	} {
		m := m14wMember(d, want.host.id)
		if m.Endpoint != want.endpoint || m.EndpointKind != mesh.EndpointOwn || m.PortState != mesh.PortOpened ||
			m.PortRule != mesh.RulePlaced || m.HostsRule != mesh.RulePlaced || m.DevicesRule != mesh.RuleNone {
			t.Errorf("%s: %s; want it reached at %s, which is its own, its port open, and the rules for the port and for hosts placed",
				want.host.name, m3JSON(m), want.endpoint)
		}
		if out := r.root(t, want.host.vm, "stat -c '%a %U' "+m14wDir+m14wName+".json"); out != "600 root" {
			t.Errorf("%s: mode and owner of the record are %q, want 600 root", want.host.name, out)
		}
	}
	if out := r.root(t, r.f.controller, "dpkg-query -W -f '${db:Status-Abbrev}' wireguard-tools 2>/dev/null || true"); out != "" {
		t.Errorf("the controller's host has wireguard-tools (%q), so this does not show that Darkpanel works without", out)
	}
}

// switches: what no rule opens to everyone is reached through the tunnel while
// the network lets hosts in to every port, and only then.
func (r *m14wRun) switches(t *testing.T) {
	d := r.ready(t, m14wName, time.Time{}, time.Minute)
	r.serve(t)
	for _, open := range []bool{true, false, true} {
		if d.Network.HostsOpen != open {
			r.change(t, "network.update", mesh.NetworkUpdateInput{Network: m14wName, HostsOpen: &open}, nil)
			d = r.ready(t, m14wName, time.Time{}, time.Minute)
		}
		for _, w := range r.ways(d) {
			if err := m3dDockReach(r.ctx, w.from.vm, w.addr, 22); err != nil {
				t.Errorf("hosts open %t: %s does not reach port 22 of %s, which is open to everyone: %v", open, w.from.name, w.to.name, err)
			}
			if err := m3dDockReach(r.ctx, w.from.vm, w.addr, m14wClosed); (err == nil) != open {
				t.Errorf("hosts open %t: %s reaches port %d of %s: %v", open, w.from.name, m14wClosed, w.to.name, err)
			}
		}
	}
}

// device uses the configuration of a device with two hosts on the third VM, as
// it is, then asking for more than the device was given, and at last while the
// device is removed and let in again.
func (r *m14wRun) device(t *testing.T) {
	d := r.ready(t, m14wName, time.Time{}, time.Minute)
	r.root(t, r.f.scanner, m14wInstall("iputils-ping", "wireguard-tools"))
	r.serve(t)
	first, second := m14wMember(d, r.f.localID), m14wMember(d, r.f.agentID)
	var added mesh.DeviceAdded
	r.change(t, "device.add", mesh.DeviceAddInput{Network: m14wName, Name: "phone", Hosts: []string{first.HostID, second.HostID}}, &added)
	r.cleanup(t, r.f.scanner, "wg-quick down "+m14wName+"; rm -f /etc/wireguard/"+m14wName+".conf")

	r.tunnel(t, added.Config)
	r.answers(t, time.Minute, first.Address, second.Address)
	for _, m := range []mesh.Member{first, second} {
		if m3dDockReach(r.ctx, r.f.scanner, m.Address, m14wClosed) == nil {
			t.Errorf("the device reaches port %d of %s, which is not open to everyone", m14wClosed, m.Host)
		}
	}

	container := r.web(t)
	r.cleanup(t, r.f.agent, "systemctl stop m14w-outside; ip netns del m14w")
	r.root(t, r.f.agent, m14wOutside)
	for addr, port := range map[string]int{container: 14000, m14wOutsideAddr: m14wClosed} {
		r.eventually(t, 15*time.Second, func(ctx context.Context) error { return m3dDockReach(ctx, r.f.agent, addr, port) })
	}
	wide, err := m14wWiden(added.Config, second.Address, d.Network.Range, container+"/32", m14wOutsideAddr+"/32")
	if err != nil {
		t.Fatal(err)
	}
	r.tunnel(t, wide)
	r.answers(t, time.Minute, first.Address, second.Address)
	r.blocked(t, "a container of the agent's host", container, 14000)
	if m3dDockReach(r.ctx, r.f.scanner, m14wOutsideAddr, m14wClosed) == nil {
		t.Errorf("a connection of the device goes through the agent's host to %s", m14wOutsideAddr)
	}
	// UFW's own before.rules pass echo requests on, whoever sends them, once a
	// host forwards at all, as one with Docker does.
	_, err = r.f.scanner.Run(r.ctx, "ping -q -c 2 -W 2 "+m14wOutsideAddr)
	t.Logf("a ping of the device through the agent's host to %s is answered: %t", m14wOutsideAddr, err == nil)
	// Without its own connection to the first host the device has only the way
	// through the second.
	r.root(t, r.f.scanner, "wg set "+m14wName+" peer "+first.PublicKey+" remove")
	r.blocked(t, "the controller's host through the agent's", first.Address, 22)
	r.answers(t, 10*time.Second, second.Address)

	r.tunnel(t, added.Config)
	r.answers(t, time.Minute, first.Address, second.Address)
	remove := mesh.DeviceRemoveInput{Network: m14wName, Name: "phone"}
	removal := r.change(t, "device.remove", remove, nil)
	began := time.Now()
	r.eventually(t, 30*time.Second, func(ctx context.Context) error {
		for _, m := range []mesh.Member{first, second} {
			if _, err := r.f.scanner.Run(ctx, "ping -q -c 1 -W 1 "+m.Address); err == nil {
				return fmt.Errorf("harness: %s still answers the removed device", m.Host)
			}
		}
		return nil
	})
	t.Logf("the removed device is cut off after %s", time.Since(began).Round(time.Second))
	r.blocked(t, "the controller's host after its removal", first.Address, 22)
	r.blocked(t, "the agent's host after its removal", second.Address, 22)
	if err := m4Undo(r.ctx, r.f.api, removal.ID); err != nil {
		t.Fatal(err)
	}
	r.answers(t, time.Minute, first.Address, second.Address)
	r.change(t, "device.remove", remove, nil)
	r.ready(t, m14wName, time.Time{}, time.Minute)
}

// offline: a host whose agent was away during three changes takes them in one.
func (r *m14wRun) offline(t *testing.T) {
	r.ready(t, m14wName, time.Time{}, time.Minute)
	was, err := r.held(r.ctx, r.f.agentID, m14wName)
	if err != nil {
		t.Fatal(err)
	}
	before, err := r.changes(r.ctx, r.f.agentID)
	if err != nil {
		t.Fatal(err)
	}
	start := r.stopAgent(t, r.agent())
	r.change(t, "host.update", mesh.HostUpdateInput{Network: m14wName, HostID: r.f.localID, Endpoint: targetIPv6}, nil)
	r.change(t, "network.update", mesh.NetworkUpdateInput{Network: m14wName, MTU: 1380}, nil)
	r.change(t, "device.add", mesh.DeviceAddInput{Network: m14wName, Name: "tablet", Hosts: []string{r.f.agentID}}, nil)
	start()
	r.ready(t, m14wName, time.Time{}, 2*time.Minute)
	is, err := r.held(r.ctx, r.f.agentID, m14wName)
	if err != nil {
		t.Fatal(err)
	}
	if is.State != mesh.InterfaceUp || is.MTU != 1380 || len(is.Peers) != len(was.Peers)+1 {
		t.Errorf("the agent's host had %s and has %s; want the MTU 1380 and the device as another peer", m3JSON(was), m3JSON(is))
	}
	after, err := r.changes(r.ctx, r.f.agentID)
	if err != nil {
		t.Fatal(err)
	}
	made := slices.DeleteFunc(after, func(c m14wChange) bool {
		return slices.ContainsFunc(before, func(o m14wChange) bool { return o.ID == c.ID })
	})
	if len(made) != 1 || made[0].Action != "wireguard.interface.apply" || made[0].State != core.StateCompleted {
		t.Errorf("the three changes reached the agent's host as %v, want one wireguard.interface.apply that is completed", made)
	}
	r.change(t, "device.remove", mesh.DeviceRemoveInput{Network: m14wName, Name: "tablet"}, nil)
	r.ready(t, m14wName, time.Time{}, time.Minute)
}

// port: once somebody has deleted the rule for its port, a host that has to be
// reached there is not connected any more when a session begins anew, and the
// page says why. "Try again" puts the rule back.
func (r *m14wRun) port(t *testing.T) {
	r.onlyOut(t)
	st, err := r.f.api.m3Status(r.ctx, r.f.agentID)
	if err != nil {
		t.Fatal(err)
	}
	rule, ok := m3FindRule(st.Rules, func(o model.Rule) bool {
		return o.Comment == mesh.RuleLabel(m14wName) && o.ToPort == strconv.Itoa(m14wPort)
	})
	if !ok {
		t.Fatalf("the Firewall page of the agent's host has no rule %q for port %d: %s", mesh.RuleLabel(m14wName), m14wPort, m3JSON(st.Rules))
	}
	m3dDockApply(r.ctx, t, r.f, "firewall.rule.delete", map[string]any{"id": rule.ID})

	// The agents stop first. One that sees its interface without its unit would
	// have it set up again, with the rule.
	for _, h := range r.hosts() {
		r.root(t, h.vm, "systemctl stop "+update.AgentUnit+" && systemctl stop "+m14wUnit+" && rm -f "+m14wDir+m14wName+".seen.json")
	}
	r.root(t, r.f.agent, m14wForget)
	for _, h := range r.hosts() {
		r.root(t, h.vm, "systemctl start "+m14wUnit+" && systemctl start "+update.AgentUnit)
	}
	var d mesh.NetworkDetails
	r.eventually(t, 3*time.Minute, func(ctx context.Context) error {
		var err error
		if d, err = r.details(ctx, m14wName); err != nil {
			return err
		}
		return m14wDown(d, fmt.Sprintf("The firewall of agent does not let %d/udp in", m14wPort))
	})
	m := m14wMember(d, r.f.agentID)
	if m.State != mesh.MemberCurrent || m.PortState != mesh.PortClosed || m.PortRule != mesh.RuleDeleted {
		t.Errorf("the agent's host is %s; want it current, its port closed and the rule deleted", m3JSON(m))
	}
	if _, err := r.f.controller.Run(r.ctx, "ping -q -c 2 -W 2 "+m.Address); err == nil {
		t.Error("the controller's host still reaches the agent's through the tunnel")
	}

	r.change(t, "host.sync", mesh.HostSyncInput{Network: m14wName, HostID: r.f.agentID}, nil)
	d = r.ready(t, m14wName, time.Time{}, 2*time.Minute)
	if m := m14wMember(d, r.f.agentID); m.PortState != mesh.PortOpened || m.PortRule != mesh.RulePlaced {
		t.Errorf("after another try the agent's host is %s; want its port open and the rule placed", m3JSON(m))
	}
	r.pings(t, d, 10*time.Second)
}

// reboot restarts the agent's host twice: as it is, and with a program that has
// the network's port for the first minute.
func (r *m14wRun) reboot(t *testing.T) {
	d, v := r.onlyOut(t), r.f.agent
	addr := m14wMember(d, r.f.agentID).Address
	r.web(t, fmt.Sprintf("%s:%d:14000", addr, m14wPublished))
	published := func(ctx context.Context) error { return m3dDockReach(ctx, r.f.controller, addr, m14wPublished) }
	r.eventually(t, 15*time.Second, published)

	if err := v.Reboot(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.active(t, v, m14wUnit, time.Minute)
	// The restarted host can begin only where it saw the other one last, which
	// has no address of its own.
	r.pings(t, d, 15*time.Second)
	r.active(t, v, "docker.service", 2*time.Minute)
	r.active(t, v, update.AgentUnit, time.Minute)
	out := r.root(t, v, m14wShowTimes("ufw.service", m14wUnit, "docker.service", update.AgentUnit))
	if err := m14wOrder(out); err != nil {
		t.Errorf("%v\n%s", err, out)
	}
	m3dWaitRunning(r.ctx, t, v, m14wWeb)
	r.eventually(t, 30*time.Second, published)

	r.root(t, v, "docker rm -f "+m14wWeb+"\ncat >/etc/systemd/system/"+m14wHold+" <<'EOF'\n"+m14wHoldUnit+"EOF\nsystemctl daemon-reload\nsystemctl enable "+m14wHold)
	if err := v.Reboot(r.ctx); err != nil {
		t.Fatal(err)
	}
	since := r.now(t)
	r.active(t, v, m14wUnit, 3*time.Minute)
	out = r.root(t, v, m14wShowTimes(m14wHold, m14wUnit))
	late, err := m14wLate(out)
	if err != nil || late > 30*time.Second {
		t.Errorf("the interface was up %s after its port was free (%v), want at most 30s:\n%s", late, err, out)
	}
	t.Logf("the interface was up %s after its port was free", late.Round(time.Millisecond))
	if out := r.root(t, v, "journalctl -b -u "+m14wUnit+" --no-pager"); !strings.Contains(out, fmt.Sprintf("%d/udp is in use", m14wPort)) {
		t.Errorf("the journal of %s does not name the taken port:\n%s", m14wUnit, out)
	}
	r.root(t, v, "systemctl disable "+m14wHold+"\nrm /etc/systemd/system/"+m14wHold+"\nsystemctl daemon-reload")
	r.pings(t, d, 15*time.Second)
	r.ready(t, m14wName, since, 3*time.Minute)
}

// revoke: a host that is revoked loses its connections. Enrolled again it keeps
// its address and gets another key, and again another one when its former
// record comes back. Its first key opens no door again.
func (r *m14wRun) revoke(t *testing.T) {
	first := m14wMember(r.ready(t, m14wName, time.Time{}, time.Minute), r.f.agentID)
	r.root(t, r.f.agent, "cp -p "+m14wDir+m14wName+".json /root/m14w-record.json")
	peers := func(ctx context.Context) ([]string, error) {
		s, err := r.held(ctx, r.f.localID, m14wName)
		keys := make([]string, len(s.Peers))
		for i, p := range s.Peers {
			keys[i] = p.PublicKey
		}
		return keys, err
	}
	if keys, err := peers(r.ctx); err != nil || !slices.Contains(keys, first.PublicKey) {
		t.Fatalf("the controller's host has the peers %v (%v), want the agent's key %s among them", keys, err, first.PublicKey)
	}

	if _, err := r.f.api.Apply(r.ctx, "", "core.host.revoke/v1", core.HostIDInput{HostID: r.f.agentID}, nil); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	r.eventually(t, 2*time.Minute, func(ctx context.Context) error {
		keys, err := peers(ctx)
		if err == nil && slices.Contains(keys, first.PublicKey) {
			err = fmt.Errorf("harness: the controller's host still has the peer %s", first.PublicKey)
		}
		return err
	})
	t.Logf("the revoked host is dropped after %s", time.Since(began).Round(time.Second))

	back := false // the first key, at the controller's host
	// renewed waits until the agent's host is connected with a key that is none
	// of old.
	renewed := func(old ...string) mesh.Member {
		t.Helper()
		var m mesh.Member
		r.eventually(t, 3*time.Minute, func(ctx context.Context) error {
			keys, err := peers(ctx)
			if err != nil {
				return err
			}
			back = back || slices.Contains(keys, first.PublicKey)
			d, err := r.details(ctx, m14wName)
			if err != nil {
				return err
			}
			if m = m14wMember(d, r.f.agentID); slices.Contains(old, m.PublicKey) {
				return fmt.Errorf("harness: the agent's host still has the key %s; %s", m.PublicKey, m14wStanding(m))
			}
			return m14wReady(d, time.Time{})
		})
		if m.Address != first.Address {
			t.Errorf("the agent's host has the address %s, and had %s", m.Address, first.Address)
		}
		return m
	}
	enrollAgain(r.ctx, t, r.f)
	second := renewed(first.PublicKey)

	r.root(t, r.f.agent, "systemctl stop "+update.AgentUnit+" && systemctl stop "+m14wUnit+
		" && cp -p /root/m14w-record.json "+m14wDir+m14wName+".json && rm -f "+m14wDir+m14wName+".seen.json /root/m14w-record.json"+
		" && systemctl start "+m14wUnit)
	if key := r.root(t, r.f.agent, "wg show "+mesh.Interface(m14wName)+" public-key"); key != first.PublicKey {
		t.Errorf("with its former record the agent's host has the key %s, want its first one %s", key, first.PublicKey)
	}
	r.root(t, r.f.agent, "systemctl start "+update.AgentUnit)
	third := renewed(first.PublicKey, second.PublicKey)
	if back {
		t.Errorf("the controller's host had the first key %s as a peer again", first.PublicKey)
	}
	t.Logf("the keys of the agent's host: %s, %s, %s", first.PublicKey, second.PublicKey, third.PublicKey)
}

// remove takes the agent's host out of the network, and then deletes the
// network while the agent of the other host is away.
func (r *m14wRun) remove(t *testing.T) {
	r.goes(t, r.agent(), 90*time.Second, func() {
		r.change(t, "host.remove", mesh.HostRemoveInput{Network: m14wName, HostID: r.f.agentID}, nil)
	})
	list := func(ctx context.Context) (mesh.NetworkList, error) {
		var l mesh.NetworkList
		err := r.f.api.Read(ctx, "", "wireguard.network.list/v1", mesh.NoInput{}, &l)
		return l, err
	}
	r.goes(t, r.controller(), 2*time.Minute, func() {
		start := r.stopAgent(t, r.controller())
		r.change(t, "network.delete", mesh.NetworkDeleteInput{Network: m14wName}, nil)
		if l, err := list(r.ctx); err != nil || len(l.Networks) != 0 || !slices.ContainsFunc(l.Removals, func(o mesh.Removal) bool {
			return o.HostID == r.f.localID && o.State == mesh.MemberOffline
		}) {
			t.Errorf("while the agent of the controller's host is away the list is %s (%v); want no network, and what that host still has to take down", m3JSON(l), err)
		}
		start()
	})
	r.eventually(t, time.Minute, func(ctx context.Context) error {
		l, err := list(ctx)
		if err == nil && len(l.Networks)+len(l.Removals) > 0 {
			err = fmt.Errorf("harness: the list is not empty: %s", m3JSON(l))
		}
		return err
	})
}

// uninstall connects the hosts once more, over IPv6 alone, and uninstalls
// Darkpanel on the agent's.
func (r *m14wRun) uninstall(t *testing.T) {
	r.connect(t, "last", mesh.NoEndpoint, agentIPv6)
	r.goes(t, r.agent(), 10*time.Second, func() {
		if out, err := r.f.agent.Run(r.ctx, "sudo darkpanel uninstall --yes"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		r.uninstalled = true
	})
}
