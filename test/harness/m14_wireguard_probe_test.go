//go:build harness

package harness

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/paths"
	"github.com/darkraise/darkpanel/internal/update"
	"github.com/darkraise/darkpanel/test/harness/vm"
)

var (
	m14Flag       = flag.Bool("m14", false, "run the M14 scenarios; needs -os, and is a go test run of its own")
	m14wgTestFlag = flag.String("wireguard-test", "", "path of the compiled test binary of the wireguard module")
)

// m14wgDeadline stays under the 25-minute -timeout of the probe's step, so the
// lab's cleanups run before go test kills the binary.
const m14wgDeadline = 20 * time.Minute

const (
	m14wgUnit   = "darkpanel-wg-office.service"
	m14wgPort   = 51820
	m14wgRecord = "/var/lib/darkpanel/agent/wireguard/office.json"
	m14wgSeen   = "/var/lib/darkpanel/agent/wireguard/office.seen.json"
	// m14wgMount is the second host's mount of /var/lib/darkpanel.
	m14wgMount = "var-lib-darkpanel.mount"
	// m14wgTest is where the module's test binary is copied on a host.
	m14wgTest = "/var/tmp/wireguard.test"
	// m14wgHold is a unit that has the network's port.
	m14wgHold = "m14wg-hold"
)

// TestM14WireGuardProbe shows that the agent's own netlink code and one unit
// set a WireGuard interface up, change it and bring it back, on the kernel and
// the systemd of -os and without the package wireguard-tools: on two VMs whose
// kernel has not loaded the module. The second one has Darkpanel's data on a
// mount that waits for the network, as a mount from another machine does.
func TestM14WireGuardProbe(t *testing.T) {
	if *osFlag == "" || !*m14Flag {
		t.Skip("no -os or -m14 given: the VM tests run in .github/workflows/harness.yml")
	}
	if *m14wgTestFlag == "" {
		t.Fatal("harness: -wireguard-test is required: the path of the test binary the workflow builds")
	}
	ctx, cancel := context.WithTimeout(context.Background(), m14wgDeadline)
	t.Cleanup(cancel)
	lab := NewLab(t)
	o, img, _ := harnessImages(ctx, t)
	key, err := vm.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	var cfgs []vm.Config
	for i, name := range []string{"one", "two"} {
		host := 10 + i
		cfgs = append(cfgs, vm.Config{
			Name: lab.VMName(name), Image: img, MemoryMiB: 2048, CPUs: 2,
			MgmtMAC: lab.MAC(NICMgmt, host), InetMAC: lab.MAC(NICInet, host), InetAddrs: lab.InetAddrs(host),
			McastPort: lab.McastPort, Key: key, Provision: TargetScript(o) + "apt_get install --no-install-recommends iputils-ping\n",
		})
	}
	cfgs[1].Provision += "mkdir -p /srv/darkpanel /var/lib/darkpanel\n" +
		"echo '/srv/darkpanel /var/lib/darkpanel none bind,_netdev 0 0' >>/etc/fstab\n" +
		"systemctl daemon-reload\nsystemctl start " + m14wgMount + "\n"
	vms := lab.Boot(ctx, t, cfgs)
	f := &fleet{os: o, controller: vms[0], agent: vms[1]}
	p := &m14wgProbe{ctx: ctx, hosts: [2]m14wgHost{
		{"one", vms[0], lab.InetIPv4(10), lab.InetIPv6(10)}, {"two", vms[1], lab.InetIPv4(11), lab.InetIPv6(11)},
	}}
	p.copyTest(t)
	for i, h := range p.hosts {
		if s, err := p.status(i); err != nil || s.State != mesh.InterfaceMissing {
			t.Fatalf("%s: %s, %v; want no interface yet", h.name, m3JSON(s), err)
		}
		if out := p.module(t, i); out != "" {
			t.Fatalf("%s has loaded the module without an interface: %s", h.name, out)
		}
	}
	m14wgInstall(ctx, t, f, lab.InetIPv4(10)+":7443")
	p.steps(t)
}

// m14wgHost is a host of the probe, and where the other one reaches it.
type m14wgHost struct {
	name       string
	vm         *vm.VM
	ipv4, ipv6 string
}

// run runs cmd as root.
func (h m14wgHost) run(ctx context.Context, cmd string) (string, error) {
	return h.vm.Run(ctx, "sudo bash -c "+m3Quote(cmd))
}

// m14wgInstall installs -bin on both VMs, the controller on the first, and
// enrolls the second one's agent.
func m14wgInstall(ctx context.Context, t *testing.T, f *fleet, controller string) {
	t.Helper()
	p := paths.Production()
	for _, v := range []*vm.VM{f.controller, f.agent} {
		const uploaded = "/var/tmp/darkpanel"
		if err := v.CopyFile(ctx, *binFlag, uploaded, 0o755); err != nil {
			t.Fatal(err)
		}
		m3Run(ctx, t, v, "sudo sh -c "+m3Quote(fmt.Sprintf("mkdir -p %s && mv %s %s && ln -sfn %s %s", p.BinaryDir, uploaded, p.Binary(), p.Binary(), p.BinaryLink)))
	}
	install := func(v *vm.VM, input, args string) {
		if _, err := v.RunInput(ctx, "sudo darkpanel system install "+args, strings.NewReader(input)); err != nil {
			journal, _ := v.Run(ctx, "sudo journalctl -u "+update.ControllerUnit+" -u "+update.AgentUnit+" --no-pager -n 80")
			t.Fatalf("%v\njournal:\n%s", err, journal)
		}
	}
	_, port, _ := strings.Cut(controller, ":")
	m3Run(ctx, t, f.controller, "sudo ufw allow in on dpinet to any port "+port+" proto tcp")
	install(f.controller, "", "--role controller --agent-listen "+controller)
	createAdmin(ctx, t, f)
	login(ctx, t, f)
	var grant core.EnrollmentGrant
	if _, err := f.api.Apply(ctx, "", "core.host.create/v1", core.HostCreateInput{Name: "two", ControllerAddress: controller}, &grant); err != nil {
		t.Fatal(err)
	}
	install(f.agent, grant.Token+"\n", "--role agent")
	waitHosts(ctx, t, f, 2*time.Minute, func(hosts []core.Host) error {
		for _, h := range hosts {
			if !h.Online {
				return fmt.Errorf("%s is offline", h.Name)
			}
		}
		if len(hosts) != 2 {
			return fmt.Errorf("%d hosts, want 2", len(hosts))
		}
		return nil
	})
}

// m14wgProbe is a network of two hosts. The first one opens the port. The
// second only connects out: its firewall lets nobody in, and the first is not
// told where it is.
type m14wgProbe struct {
	ctx   context.Context
	hosts [2]m14wgHost
	in    [2]mesh.InterfaceApplyInput // what each host was given last, without its peer
	keys  [2]string
	first string // where the second host looks for the first
}

func (p *m14wgProbe) copyTest(t *testing.T) {
	t.Helper()
	for _, h := range p.hosts {
		if err := h.vm.CopyFile(p.ctx, *m14wgTestFlag, m14wgTest, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func (p *m14wgProbe) steps(t *testing.T) {
	p.first = p.hosts[0].ipv4
	for i, h := range p.hosts {
		p.in[i] = mesh.InterfaceApplyInput{Network: "01JFR9B3T5Y6K7M8N9P0QRSTVW", Name: "office", Revision: "1", Port: m14wgPort, MTU: 1420,
			Address: netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 83, 7, byte(i + 1)}), 24)} //nolint:gosec // G115: 0 or 1
		p.keys[i] = p.record(t, i, false)
		t.Logf("%s: %s", h.name, p.run(t, i, "uname -r; systemctl --version | head -n 1; modinfo -n wireguard 2>&1 || true"))
	}
	for _, s := range []struct {
		name string
		gate bool // later steps need this one
		run  func(t *testing.T)
	}{
		{"start", true, p.start},
		{"mtu", false, p.mtu},
		{"key", false, p.key},
		{"repair", false, p.repair},
		{"restart", false, p.restart},
		{"port", false, p.port},
		{"reboot", false, p.reboot},
		{"remove", false, p.remove},
	} {
		if !t.Run(s.name, s.run) && s.gate {
			for i := range p.hosts {
				t.Logf("%s:\n%s", p.hosts[i].name, p.look(i))
			}
			return
		}
	}
}

// run runs cmd as root on host i.
func (p *m14wgProbe) run(t *testing.T, i int, cmd string) string {
	t.Helper()
	out, err := p.hosts[i].run(p.ctx, cmd)
	if err != nil {
		t.Fatalf("%s: %s: %v\n%s\n%s", p.hosts[i].name, cmd, err, out, p.look(i))
	}
	return strings.TrimSpace(out)
}

// look is what there is to see of the network on host i.
func (p *m14wgProbe) look(i int) string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(p.ctx), 30*time.Second)
	defer cancel()
	out, _ := p.hosts[i].run(ctx, "grep '^wireguard ' /proc/modules; ip -d addr show wg-office; ip route show dev wg-office; ss -lunp | grep "+strconv.Itoa(m14wgPort)+
		"; ufw status; systemctl status --no-pager "+m14wgUnit+"; journalctl -u "+m14wgUnit+" --no-pager -n 20")
	return out
}

// record gives host i its record and its unit, and answers its public key.
func (p *m14wgProbe) record(t *testing.T, i int, newKey bool) string {
	t.Helper()
	in := p.in[i]
	if newKey {
		in.RetireKey = p.keys[i]
	}
	if other := p.keys[1-i]; other != "" {
		peer := mesh.InterfacePeer{Name: p.hosts[1-i].name, PublicKey: other, Address: p.in[1-i].Address.Addr(), Keepalive: 25}
		if i == 1 {
			peer.Endpoint = netip.AddrPortFrom(netip.MustParseAddr(p.first), m14wgPort)
		}
		in.Peers = []mesh.InterfacePeer{peer}
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	out := p.run(t, i, "printf %s "+m3Quote(string(b))+" >/run/m14wg.json && DARKPANEL_WIREGUARD_INPUT=/run/m14wg.json "+m14wgTest+" -test.run '^TestLiveRecord$'")
	key, ok := m14wgLine(out, "public key ")
	if !ok {
		t.Fatalf("%s: no public key in\n%s", p.hosts[i].name, out)
	}
	return key
}

// up brings the interface of host i to its record, as a change of the agent
// does.
func (p *m14wgProbe) up(t *testing.T, i int) {
	t.Helper()
	p.run(t, i, "darkpanel agent wireguard up office")
}

// module is the line of the WireGuard module in the list of those that the
// kernel of host i has loaded, "" without one.
func (p *m14wgProbe) module(t *testing.T, i int) string {
	t.Helper()
	return p.run(t, i, "grep '^wireguard ' /proc/modules || true")
}

func (p *m14wgProbe) status(i int) (mesh.NetworkStatus, error) {
	var s mesh.NetworkStatus
	out, err := p.hosts[i].run(p.ctx, "DARKPANEL_WIREGUARD_NETWORK=office "+m14wgTest+" -test.run '^TestLiveStatus$'")
	if err != nil {
		return s, err
	}
	line, ok := m14wgLine(out, "status ")
	if !ok {
		return s, fmt.Errorf("no status in %q", out)
	}
	return s, json.Unmarshal([]byte(line), &s)
}

// connected waits until each host has a session with the other's present key
// and reaches it, and tells how long that took.
func (p *m14wgProbe) connected(t *testing.T, limit time.Duration) {
	t.Helper()
	began := time.Now()
	for i, h := range p.hosts {
		if err := eventually(p.ctx, limit, func(ctx context.Context) error {
			if out, err := h.run(ctx, "ping -q -c 1 -W 1 "+p.in[1-i].Address.Addr().String()); err != nil {
				return fmt.Errorf("%w: %s", err, out)
			}
			s, err := p.status(i)
			if err != nil {
				return err
			}
			return m14wgSession(s, p.keys[i], p.keys[1-i])
		}); err != nil {
			t.Fatalf("%s is not connected after %s: %v\n%s", h.name, limit, err, p.look(i))
		}
		s, _ := p.status(i)
		t.Logf("%s is connected after %s: %s, module %q", h.name, time.Since(began).Round(100*time.Millisecond), m3JSON(s), p.module(t, i))
	}
}

// under runs change while the second host pings the first one 100 times a
// second, and tells how many packets were lost.
func (p *m14wgProbe) under(t *testing.T, change func()) (lost int) {
	t.Helper()
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := p.hosts[1].run(p.ctx, "ping -q -i 0.01 -c 1500 "+p.in[0].Address.Addr().String())
		done <- result{out, err}
	}()
	time.Sleep(time.Second)
	change()
	r := <-done
	lost, err := m14wgLost(r.out)
	if err != nil {
		t.Fatalf("%v (%v)", err, r.err)
	}
	return lost
}

// start makes both interfaces through their units, on hosts that have never
// had one: creating the first makes the kernel load the module.
func (p *m14wgProbe) start(t *testing.T) {
	p.run(t, 0, "ufw allow "+strconv.Itoa(m14wgPort)+"/udp")
	for i := range p.hosts {
		p.record(t, i, false)
		p.run(t, i, "systemd-analyze verify /etc/systemd/system/"+m14wgUnit+" && systemctl daemon-reload && systemctl enable --now "+m14wgUnit)
	}
	p.connected(t, 30*time.Second)
	for i, h := range p.hosts {
		s, err := p.status(i)
		if err != nil {
			t.Fatal(err)
		}
		if s.State != mesh.InterfaceUp || s.Address != p.in[i].Address || s.Port != m14wgPort || s.MTU != 1420 {
			t.Errorf("%s: %s, want the interface as its record has it", h.name, m3JSON(s))
		}
		if out := p.run(t, i, "stat -c '%a %U' "+m14wgRecord+"; dpkg-query -W -f '${db:Status-Abbrev}' wireguard-tools 2>/dev/null || true"); out != "600 root" {
			t.Errorf("%s: mode and owner of the record, and the state of wireguard-tools: %q; want 600 root and no package", h.name, out)
		}
	}
}

// mtu lowers the MTU of both ends under a running ping.
func (p *m14wgProbe) mtu(t *testing.T) {
	lost := p.under(t, func() {
		for i := range p.hosts {
			p.in[i].MTU = 1380
			p.record(t, i, false)
			p.up(t, i)
		}
	})
	t.Logf("%d of 1500 packets lost while the MTU changed", lost)
	if lost > 5 {
		t.Errorf("a new MTU cost %d packets, want next to none", lost)
	}
	for i, h := range p.hosts {
		if s, err := p.status(i); err != nil || s.MTU != 1380 {
			t.Errorf("%s: %s, %v; want the MTU 1380", h.name, m3JSON(s), err)
		}
	}
}

// key gives the first host a new key and tells the second, which looks for it
// at its IPv6 address from then on.
func (p *m14wgProbe) key(t *testing.T) {
	p.first = p.hosts[0].ipv6
	before := p.keys[0]
	lost := p.under(t, func() {
		p.keys[0] = p.record(t, 0, true)
		p.up(t, 0)
		p.record(t, 1, false)
		p.up(t, 1)
	})
	if p.keys[0] == before {
		t.Fatal("the host kept its key")
	}
	t.Logf("%d of 1500 packets lost while the key changed", lost)
	p.connected(t, 30*time.Second)
	if s, err := p.status(1); err != nil || s.Peers[0].Endpoint.Addr().String() != p.first {
		t.Errorf("the second host has %s, %v; want the first at %s", m3JSON(s), err, p.first)
	}
}

// repair puts right what somebody changed by hand on the first host: two other
// addresses in the place of its own, and then no route to the network.
func (p *m14wgProbe) repair(t *testing.T) {
	own, network := p.in[0].Address.String(), p.in[0].Address.Masked().String()
	for _, spoil := range []string{
		"ip addr flush dev wg-office && ip addr add 10.83.7.7/24 dev wg-office && ip addr add 10.83.7.8/24 dev wg-office",
		"ip route del " + network + " dev wg-office",
	} {
		p.run(t, 0, spoil)
		p.up(t, 0)
		addresses, routes := p.run(t, 0, "ip -o -4 addr show dev wg-office"), p.run(t, 0, "ip -4 route show dev wg-office")
		if strings.Count(addresses, " inet ") != 1 || !strings.Contains(addresses, " "+own+" ") || !strings.HasPrefix(routes, network+" ") {
			t.Errorf("after %q and a repair the interface has\n%s\n%s\nwant the address %s alone and a route to %s", spoil, addresses, routes, own, network)
		}
	}
	p.connected(t, 15*time.Second)
}

// restart stops and starts the unit of the first host. The second notices only
// minutes later, so they are connected soon because the first looks for it
// where it was last seen.
func (p *m14wgProbe) restart(t *testing.T) {
	p.run(t, 0, "systemctl stop "+m14wgUnit)
	if out := p.run(t, 0, "ip link show wg-office 2>&1 || true"); !strings.Contains(out, "does not exist") {
		t.Errorf("after the stop there is still an interface: %s", out)
	}
	t.Logf("saved: %s", p.run(t, 0, "cat "+m14wgSeen))
	p.run(t, 0, "systemctl start "+m14wgUnit+" && test ! -e "+m14wgSeen)
	p.connected(t, 15*time.Second)
}

// port starts the unit while a program has the port. The unit leaves nothing
// behind and tries on, and is up within 30 seconds after the port is free.
func (p *m14wgProbe) port(t *testing.T) {
	p.run(t, 0, "systemctl stop "+m14wgUnit)
	p.run(t, 0, "systemd-run --quiet --unit="+m14wgHold+" python3 -c "+m3Quote(fmt.Sprintf(
		"import socket, time; s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind(('0.0.0.0', %d)); time.sleep(600)", m14wgPort)))
	if err := eventually(p.ctx, 10*time.Second, func(ctx context.Context) error {
		_, err := p.hosts[0].run(ctx, "ss -lun | grep -q :"+strconv.Itoa(m14wgPort))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if out, err := p.hosts[0].run(p.ctx, "systemctl start "+m14wgUnit+" 2>&1"); err == nil {
		t.Errorf("the unit started with a taken port: %s", out)
	}
	if out := p.run(t, 0, "journalctl -u "+m14wgUnit+" --no-pager -n 5"); !strings.Contains(out, "51820/udp is in use") {
		t.Errorf("the journal does not name the port:\n%s", out)
	}
	if out := p.run(t, 0, "ip link show wg-office 2>&1 || true"); !strings.Contains(out, "does not exist") {
		t.Errorf("after the failed start there is an interface: %s", out)
	}
	p.run(t, 0, "systemctl stop "+m14wgHold)
	freed := time.Now()
	if err := eventually(p.ctx, 30*time.Second, func(ctx context.Context) error {
		_, err := p.hosts[0].run(ctx, "systemctl -q is-active "+m14wgUnit)
		return err
	}); err != nil {
		t.Fatalf("the unit did not come up after the port was free: %v\n%s", err, p.look(0))
	}
	t.Logf("up %s after the port was free", time.Since(freed).Round(time.Second))
	p.connected(t, 15*time.Second)
}

// reboot restarts both hosts. Each interface is up again after UFW and before
// Docker and the agent, whatever the network does meanwhile, and on the second
// host after the mount that holds its record, which waits for the network.
func (p *m14wgProbe) reboot(t *testing.T) {
	errs := make([]error, len(p.hosts))
	var wg sync.WaitGroup
	for i, h := range p.hosts {
		wg.Go(func() { errs[i] = h.vm.Reboot(p.ctx) })
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	p.connected(t, 60*time.Second)
	for i, h := range p.hosts {
		if err := eventually(p.ctx, time.Minute, func(ctx context.Context) error {
			_, err := h.run(ctx, "systemctl -q is-active docker.service darkpanel-agent.service")
			return err
		}); err != nil {
			t.Errorf("%s: %v", h.name, err)
		}
		first := []string{"ufw.service"}
		if i == 1 {
			first = append(first, m14wgMount)
		}
		out := p.run(t, i, "for u in "+strings.Join(first, " ")+" network-pre.target "+m14wgUnit+" network.target docker.service darkpanel-agent.service; do "+
			"systemctl show -p Id,InactiveExitTimestampMonotonic,ActiveEnterTimestampMonotonic $u; echo; done")
		if err := m14wgOrder(out, first...); err != nil {
			t.Errorf("%s: %v\n%s", h.name, err, out)
		}
		if out := p.run(t, i, "journalctl -b _PID=1 --no-pager | grep -i 'ordering cycle' || true"); out != "" {
			t.Errorf("%s: systemd left something out of the boot:\n%s", h.name, out)
		}
		// systemd-analyze answers only after the boot has finished.
		t.Logf("%s:\n%s\n%s", h.name, p.run(t, i, "systemctl is-system-running --wait >/dev/null; systemd-analyze critical-chain "+m14wgUnit+" 2>&1 || true"),
			p.run(t, i, "journalctl -b -u "+m14wgUnit+" --no-pager"))
	}
}

// remove takes the network off both hosts, and looks for keys in what the
// unit wrote.
func (p *m14wgProbe) remove(t *testing.T) {
	p.run(t, 0, "ufw delete allow "+strconv.Itoa(m14wgPort)+"/udp")
	for i, h := range p.hosts {
		if out := p.run(t, i, "journalctl -u "+m14wgUnit+" --no-pager"); m14wgKeyRE.MatchString(out) {
			t.Errorf("%s: a key in the journal:\n%s", h.name, out)
		}
		p.run(t, i, "systemctl disable --now "+m14wgUnit+" && rm -f /etc/systemd/system/"+m14wgUnit+" "+m14wgRecord+" "+m14wgSeen+" "+m14wgTest+" /run/m14wg.json && systemctl daemon-reload")
		if out := p.run(t, i, "ip link show wg-office 2>&1 || true"); !strings.Contains(out, "does not exist") {
			t.Errorf("%s: after the removal there is still an interface: %s", h.name, out)
		}
	}
}

// m14wgKeyRE finds what looks like a key of WireGuard.
var m14wgKeyRE = regexp.MustCompile(`[A-Za-z0-9+/]{43}=`)

// m14wgLine is the rest of the line of out that starts with prefix.
func m14wgLine(out, prefix string) (string, bool) {
	for line := range strings.Lines(out) {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSpace(rest), true
		}
	}
	return "", false
}

// m14wgSession checks that a host uses the key own and has a session, not
// older than three minutes, with a peer that has the key other.
func m14wgSession(s mesh.NetworkStatus, own, other string) error {
	if s.PublicKey != own || len(s.Peers) != 1 || s.Peers[0].PublicKey != other {
		return fmt.Errorf("other keys than %s and %s: %s", own, other, m3JSON(s))
	}
	if age := s.Peers[0].HandshakeAge; age == nil || *age > 180 {
		return fmt.Errorf("no session: %s", m3JSON(s))
	}
	return nil
}

// m14wgLost is how many packets a ping lost, from its summary.
func m14wgLost(out string) (int, error) {
	m := regexp.MustCompile(`(\d+) packets transmitted, (\d+) received`).FindStringSubmatch(out)
	if m == nil {
		return 0, fmt.Errorf("no summary of ping in %q", out)
	}
	sent, _ := strconv.Atoi(m[1])
	received, _ := strconv.Atoi(m[2])
	return sent - received, nil
}

// m14wgOrder checks, from what systemctl show says of each, that the unit
// started after the units first were up, and was up before Docker and the
// agent began to start.
func m14wgOrder(show string, first ...string) error {
	type times struct{ began, up int }
	units := map[string]times{}
	for block := range strings.SplitSeq(show, "\n\n") {
		var id string
		var at times
		for line := range strings.Lines(block) {
			k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
			switch k {
			case "Id":
				id = v
			case "InactiveExitTimestampMonotonic":
				at.began, _ = strconv.Atoi(v)
			case "ActiveEnterTimestampMonotonic":
				at.up, _ = strconv.Atoi(v)
			}
		}
		units[id] = at
	}
	wg := units[m14wgUnit]
	if wg.began == 0 || wg.up == 0 {
		return errors.New("the unit has not started")
	}
	var errs []error
	for _, id := range first {
		if at := units[id]; at.up == 0 || at.up > wg.began {
			errs = append(errs, fmt.Errorf("%s was up at %d, the unit began at %d", id, at.up, wg.began))
		}
	}
	for _, id := range []string{"docker.service", "darkpanel-agent.service"} {
		if at := units[id]; at.began < wg.up {
			errs = append(errs, fmt.Errorf("%s began at %d, the interface was up at %d", id, at.began, wg.up))
		}
	}
	return errors.Join(errs...)
}

func TestM14wgUnitParsing(t *testing.T) {
	if got, ok := m14wgLine("=== RUN\npublic key abc=\nPASS\n", "public key "); !ok || got != "abc=" {
		t.Errorf("line = %q, %t", got, ok)
	}
	if _, ok := m14wgLine("PASS\n", "public key "); ok {
		t.Error("a line that is not there was found")
	}
	if lost, err := m14wgLost("PING\n\n--- 10.83.7.1 ping statistics ---\n400 packets transmitted, 397 received, 0.75% packet loss, time 4012ms\n"); err != nil || lost != 3 {
		t.Errorf("lost = %d, %v", lost, err)
	}
	if _, err := m14wgLost("connect: Network is unreachable"); err == nil {
		t.Error("a ping without a summary was read")
	}
	young, old := int64(5), int64(181)
	peer := func(key string, age *int64) mesh.NetworkStatus {
		return mesh.NetworkStatus{PublicKey: "own", Peers: []mesh.PeerStatus{{PublicKey: key, HandshakeAge: age}}}
	}
	for name, tt := range map[string]struct {
		s  mesh.NetworkStatus
		ok bool
	}{
		"a session": {peer("other", &young), true}, "an old one": {peer("other", &old), false}, "none": {peer("other", nil), false},
		"with another key": {peer("before", &young), false}, "no peer": {mesh.NetworkStatus{PublicKey: "own"}, false},
	} {
		if err := m14wgSession(tt.s, "own", "other"); (err == nil) != tt.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestM14wgUnitOrder(t *testing.T) {
	show := func(id string, began, up int) string {
		return fmt.Sprintf("Id=%s\nInactiveExitTimestampMonotonic=%d\nActiveEnterTimestampMonotonic=%d\n\n", id, began, up)
	}
	good := show("ufw.service", 10, 20) + show("network-pre.target", 21, 21) + show("network.target", 21, 21) + show(m14wgMount, 21, 22) +
		show(m14wgUnit, 22, 30) + show("docker.service", 35, 60) + show("darkpanel-agent.service", 61, 62)
	if err := m14wgOrder(good, "ufw.service", m14wgMount); err != nil {
		t.Errorf("the order wanted: %v", err)
	}
	for name, change := range map[string][2]string{
		"UFW later":           {show("ufw.service", 10, 20), show("ufw.service", 10, 25)},
		"no UFW":              {show("ufw.service", 10, 20), show("ufw.service", 0, 0)},
		"the mount later":     {show(m14wgMount, 21, 22), show(m14wgMount, 21, 23)},
		"no mount":            {show(m14wgMount, 21, 22), show(m14wgMount, 0, 0)},
		"Docker sooner":       {show("docker.service", 35, 60), show("docker.service", 29, 60)},
		"the agent sooner":    {show("darkpanel-agent.service", 61, 62), show("darkpanel-agent.service", 5, 6)},
		"no Docker":           {show("docker.service", 35, 60), ""},
		"the unit is not up":  {show(m14wgUnit, 22, 30), show(m14wgUnit, 22, 0)},
		"the unit is missing": {show(m14wgUnit, 22, 30), ""},
	} {
		if err := m14wgOrder(strings.Replace(good, change[0], change[1], 1), "ufw.service", m14wgMount); err == nil {
			t.Errorf("%s: passed", name)
		}
	}
}
