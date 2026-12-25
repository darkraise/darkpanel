//go:build harness

package harness

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/update"
)

const (
	// The deadlines of TestM14DockerNFT and TestM14DockerNFTMemory. Each workflow
	// step's -timeout keeps 10 minutes more for the cleanups that stop the VMs.
	dnftDeadline       = 60 * time.Minute
	dnftMemoryDeadline = 55 * time.Minute
	// dnftSoon is how long after Docker's start an allowed port may take to
	// answer again, and Darkpanel to have its rules in step.
	dnftSoon = 90 * time.Second
	// dnftHold is how long the agent stays away after a boot, with Docker up.
	dnftHold = 10 * time.Second
	// dnftWindow is how many seconds a change waits for a confirmation that
	// does not come.
	dnftWindow = 20
	// dnftMemory is how much more data of its own an idle agent may hold, in bytes,
	// once Docker is on nftables.
	dnftMemory = 1_000_000

	dnftIPT = string(dockerfw.BackendIPTables)
	dnftNFT = string(dockerfw.BackendNFTables)
)

// TestM14DockerNFT is the harness job of a Docker that keeps its firewall rules
// in nftables. The agent's host moves there and back as the guide on the
// Firewall page has an admin do it, and everything that Darkpanel protects on
// iptables is tried again: through UFW's reloads, restarts of Docker and of the
// host, a countdown, a killed agent, an emptied ruleset and an uninstall, while
// the scanner asks all the time for what has to stay closed. The controller's
// own host stays on iptables and shows the line that keeps Docker there. The
// workflow selects the test with -run, -os, -m2 and -m14n.
func TestM14DockerNFT(t *testing.T) {
	ctx, f := dnftLab(t, dnftDeadline)
	for _, a := range []string{dnftDenied4 + "/32", dnftDenied6 + "/128"} {
		m3dAddSource(ctx, t, f.scanner, netip.MustParsePrefix(a), m3dTrafficIface)
	}
	r, own := dnftOn(ctx, f), dnftOn(ctx, m6pController(f))
	// released is a step of TestM3Docker, which runs it on iptables.
	released := func(step func(context.Context, *testing.T, *fleet)) func(*testing.T) {
		return func(t *testing.T) {
			r.on(t, dnftNFT)
			step(ctx, t, f)
		}
	}
	dnftSteps(t, []dnftStep{
		{"ready", r, true, func(t *testing.T) { r.ready(t, "pebble", "pebble-challtestsrv") }},
		{"ready-controller", own, true, func(t *testing.T) {
			m3Run(ctx, t, own.f.agent, m6pAgentPortCommand())
			own.ready(t)
		}},
		{"move-by-reboot", r, false, r.moveByReboot},
		{"exposure-equals-scan", r, false, released(func(ctx context.Context, t *testing.T, f *fleet) { m3dExpoScan(ctx, t, f, "agent") })},
		{"traffic-unallowed-closed", r, false, released(m3dTrafficUnallowed)},
		{"traffic-new-network", r, false, released(m3dTrafficNewNetwork)},
		{"traffic-container-to-container", r, false, released(m3dTrafficContainers)},
		{"traffic-disjoint-bindings", r, false, released(m3dTrafficDisjoint)},
		{"traffic-deny-keeps-allow", r, false, released(m3dTrafficDenyKeeps)},
		{"traffic-proxied-ipv6", r, false, released(m3dTrafficProxied)},
		{"traffic-recreate-under-scan", r, false, released(m3dTrafficRecreate)},
		{"exposure-source-port", r, false, released(m3dExpoSourcePort)},
		{"exposure-private-class", r, false, released(m3dExpoPrivateClass)},
		{"reload-under-scan", r, false, r.reloadUnderScan},
		{"docker-restart", r, false, r.dockerRestart},
		{"reboot", r, false, r.reboot},
		{"reboot-without-unit", r, false, r.rebootWithoutUnit},
		{"countdown", r, false, r.countdown},
		{"killed", r, false, r.killed},
		{"flush", r, false, r.flush},
		{"move-back", r, false, r.moveBack},
		{"foreign-table", r, false, r.foreignTable},
		{"move-to-nftables", r, false, r.moveToNFTables},
		// The last one on each host: it takes Darkpanel off it.
		{"uninstall", r, false, r.uninstall},
		{"pin", own, false, own.pin},
	})
}

// TestM14DockerNFTMemory weighs the idle agent of a lab of its own with Docker on
// iptables and then on nftables. The workflow selects it as it does
// TestM14DockerNFT.
func TestM14DockerNFTMemory(t *testing.T) {
	ctx, f := dnftLab(t, dnftMemoryDeadline)
	r := dnftOn(ctx, f)
	dnftSteps(t, []dnftStep{
		{"ready", r, true, func(t *testing.T) {
			r.ready(t, "pebble")
			// A Docker that started without the file of names gives its containers
			// too little time to stop when memory restarts it.
			r.names(t, dnftIPT)
			r.root(t, dnftRestart)
		}},
		{"memory", r, false, r.memory},
	})
}

// dnftLab boots a lab and installs the harness build within deadline, which
// bounds the whole test. It skips the test unless -os, -m2 and -m14n are given.
func dnftLab(t *testing.T, deadline time.Duration) (context.Context, *fleet) {
	t.Helper()
	if *osFlag == "" || *m2Flag == "" || !*m14nFlag {
		t.Skip("no -os, -m2 or -m14n given: the VM tests run in .github/workflows/harness.yml")
	}
	ctx, cancel := context.WithTimeout(context.Background(), deadline)
	t.Cleanup(cancel)
	return ctx, m5dLab(ctx, t)
}

// dnftStep is one subtest on host; later ones need a gate.
type dnftStep struct {
	name string
	host *dnftRun
	gate bool
	run  func(t *testing.T)
}

func dnftSteps(t *testing.T, steps []dnftStep) {
	for _, s := range steps {
		if !t.Run(s.name, func(t *testing.T) {
			if err := s.host.ctx.Err(); err != nil {
				t.Fatalf("no time is left: %v", err)
			}
			began := time.Now()
			// Before the step's cleanups, which take away what it was about.
			defer func() {
				if t.Failed() {
					s.host.look(t, began)
				}
			}()
			s.run(t)
		}) && s.gate {
			return
		}
	}
}

// ready: the host's firewall is in step, and nothing keeps its Docker on
// iptables, where it is.
func (r *dnftRun) ready(t *testing.T, images ...string) {
	r.put(t, "/usr/local/sbin/dnft-state", "0755", []byte(dnftState))
	t.Logf("%s", r.root(t, "uname -r; nft --version; iptables --version; ufw --version | head -n 1; docker version --format 'Docker {{.Server.Version}}'; ufw status verbose"))
	for _, name := range images {
		ref, err := m3dxImage(name)
		if err != nil {
			t.Fatal(err)
		}
		r.retry(t, "docker pull --quiet "+ref)
	}
	m3WaitStatus(r.ctx, t, r.f.api, r.f.agentID, 2*time.Minute, m3Healthy)
	m3dDockWait(r.ctx, t, r.f.api, r.f.agentID, time.Minute, m3dxDockDetected)
	r.until(t, time.Minute, func(st dnftStatus) error {
		if b := st.Backend; b.Strategy != dnftIPT || b.Next != dnftIPT || b.SetIn != "" || b.Pin != "unset" || b.Table != "" || len(b.Against) > 0 {
			return fmt.Errorf("harness: Docker's backend is %s; want iptables, named nowhere, and nothing against nftables", m3JSON(b))
		}
		return nil
	})
	r.holds(t, "DROP")
}

// moveToNFTables is the move as the page describes it, on a host where a later file
// turns forwarding off again.
func (r *dnftRun) moveToNFTables(t *testing.T) {
	r.laterFile(t)
	r.moves(t, func(w *dnftWatch) { w.restartDocker(t) })
}

// laterFile: the command of the page does not help at boot against a file that comes
// after its own. The page names that file, and once it is changed, forwarding is on.
func (r *dnftRun) laterFile(t *testing.T) {
	const later = "/etc/sysctl.d/99-dnft.conf"
	says := func(value string) { r.put(t, later, "0644", []byte("net.ipv4.ip_forward = "+value+"\n")) }
	r.on(t, dnftIPT)
	t.Cleanup(func() { says("1") })
	r.root(t, "rm -f "+dockerfw.ForwardingFile)
	says("0")
	// boots applies the files as a start of the host does.
	boots := func(want string) {
		t.Helper()
		r.root(t, "systemctl restart systemd-sysctl.service")
		if got := r.root(t, "sysctl -n net.ipv4.ip_forward"); got != want {
			t.Errorf("after the files of a boot net.ipv4.ip_forward is %s, want %s", got, want)
		}
	}
	boots("0")
	if command := r.forwards(t); !strings.Contains(command, "'net.ipv4.ip_forward = 1'") {
		t.Errorf("the command of the page is %q; want it to turn IPv4 forwarding on now", command)
	}
	is := func(want dnftForwards) {
		t.Helper()
		r.until(t, time.Minute, func(st dnftStatus) error {
			if got := st.Backend.Forwarding.IPv4; got != want {
				return fmt.Errorf("harness: IPv4 forwarding is %+v, want %+v", got, want)
			}
			return nil
		})
	}
	is(dnftForwards{Now: true, OffIn: later})
	if command := r.forwards(t); strings.Contains(command, "ip_forward") {
		t.Errorf("the page gives the command %q again, which does not help", command)
	}
	boots("0")
	says("1")
	boots("1")
	is(dnftForwards{Now: true, AtBoot: true})
}

// moveByReboot is the move with a restart of the whole host in place of
// Docker's. The agent stays away for a while after that, and only what the page
// had the admin prepare keeps the denied source out until it is back.
func (r *dnftRun) moveByReboot(t *testing.T) {
	r.moves(t, func(w *dnftWatch) {
		start, _ := w.bootWithoutAgent(t)
		r.pause(t, dnftHold)
		start()
	})
}

func (r *dnftRun) moves(t *testing.T, restart func(w *dnftWatch)) {
	t.Helper()
	r.begin(t, dnftIPT)
	w := r.watch(t)
	r.prepare(t)
	restart(w)
	r.settles(t, dnftNFT)
	r.scanned(t)
	w.closed(t)
	r.holds(t, "DROP", dnftNFT)
}

// prepare follows the page's guide up to the restart: forwarding and Docker's
// setting by hand, and Darkpanel's table with the button "Prepare now".
func (r *dnftRun) prepare(t *testing.T) {
	t.Helper()
	r.names(t, dnftNFT)
	st := r.until(t, time.Minute, func(st dnftStatus) error {
		b := st.Backend
		if b.Strategy != dnftIPT || b.Next != dnftNFT || b.SetIn != dockerfw.DaemonFile || b.Pin != "none" || len(b.Against) > 0 {
			return fmt.Errorf("harness: Docker's backend is %s; want iptables now, nftables next because of %s, and nothing against it", m3JSON(b), dockerfw.DaemonFile)
		}
		if on := (dnftForwards{Now: true, AtBoot: true}); b.Forwarding.IPv4 != on || b.Forwarding.IPv6 != on {
			return fmt.Errorf("harness: forwarding is %s; want it on now and at boot, over IPv4 and IPv6", m3JSON(b.Forwarding))
		}
		return nil
	})
	// The background pass may have loaded the table already.
	if st.Backend.Table == "missing" {
		if i := st.issue("Docker starts with nftables next, and Darkpanel's table is not loaded."); i.Level != "degraded" || !i.Repairable {
			t.Errorf("health does not ask for the table: %s", m3JSON(st.Issues))
		}
	}
	m3drApply(r.ctx, t, r.f, "firewall.docker.repair", map[string]any{"gateOnly": true})
	r.until(t, time.Minute, func(st dnftStatus) error {
		if b := st.Backend; b.Strategy != dnftIPT || b.Table != "loaded" || !b.AtBoot || st.Health != "ok" {
			return fmt.Errorf("harness: the host is %s, its health %s with %s; want it on iptables, prepared also for a restart, and ok", m3JSON(b), st.Health, m3JSON(st.Issues))
		}
		return nil
	})
	r.holds(t, "DROP", dnftIPT, dnftNext)
}

// moveBack takes a host with many rules back to iptables as the page describes
// it. No trace of the table is left, and UFW has each of the rules.
func (r *dnftRun) moveBack(t *testing.T) {
	const many = 500
	r.on(t, dnftNFT)
	r.serve(t)
	ops := make([]map[string]any, many)
	for i := range ops {
		ops[i] = map[string]any{"op": "allow", "binding": dnftBinding(dnftShut, dnftShutPort), "from": fmt.Sprintf("%s.%d/32", []string{"198.51.100", "203.0.113"}[i%2], i/2+1)}
	}
	m3drApply(r.ctx, t, r.f, "firewall.containers.apply", map[string]any{"ops": ops})
	m3dDockEnable(r.ctx, t, r.f)
	r.scanned(t)
	w := r.watch(t)
	r.names(t, dnftIPT)
	w.restartDocker(t)
	r.settles(t, dnftIPT)
	r.scanned(t)
	w.closed(t)
	r.holds(t, "DROP", dnftIPT)
	if n := strings.Count(r.root(t, "cat /etc/ufw/user.rules"), "\n### tuple ### route:allow tcp 14000 "+dnftShut4+" "); n != many {
		t.Errorf("UFW has %d rules for the container with %d stored ones", n, many)
	}
}

// foreignTable: a host with the table of another program is switched to
// nftables. Darkpanel cannot judge such a table, so it loads its own, which only
// closes, and leaves UFW as it is. Once the other table is gone, a repair does
// the rest.
func (r *dnftRun) foreignTable(t *testing.T) {
	r.begin(t, dnftIPT)
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo nft delete table inet mine") })
	r.root(t, "nft 'table inet mine { chain input { type filter hook input priority 10; policy accept; tcp dport 9 counter drop; }; }'")
	m3WaitStatus(r.ctx, t, r.f.api, r.f.agentID, time.Minute, m3UnsupportedNamed("inet mine"))
	r.until(t, time.Minute, func(st dnftStatus) error {
		if !slices.ContainsFunc(st.Backend.Against, func(s string) bool { return strings.Contains(s, "inet mine") }) {
			return fmt.Errorf("harness: against nftables speaks %q, want the table inet mine", st.Backend.Against)
		}
		return nil
	})
	r.remember(t)
	w := r.watch(t)
	r.names(t, dnftNFT)
	w.restartDocker(t)
	r.until(t, 3*time.Minute, func(st dnftStatus) error {
		if b := st.Backend; b.Strategy != dnftNFT || b.Table != "loaded" {
			return fmt.Errorf("harness: Docker's backend is %s; want nftables, and Darkpanel's table loaded", m3JSON(b))
		}
		return nil
	})
	r.pause(t, dnftHold) // for a change that should not come
	m3WaitStatus(r.ctx, t, r.f.api, r.f.agentID, time.Minute, m3UnsupportedNamed("inet mine"))
	r.same(t, "beside a foreign table", "^(gate|unit|"+m14nGateFile+"|/etc/systemd|"+dockerfw.DaemonFile+")")
	w.closed(t)

	r.root(t, "nft delete table inet mine")
	m3drApply(r.ctx, t, r.f, "firewall.docker.repair", map[string]any{})
	r.until(t, time.Minute, dnftHealthy(dnftNFT))
	r.scanned(t)
	r.holds(t, "DROP", dnftNFT)
}

// reloadUnderScan: UFW drops its rules for a moment at each reload and lets
// everything pass while it is off. Darkpanel's table stays, and closes what is
// forwarded. What docker-proxy serves is UFW's alone, like every port of the host.
func (r *dnftRun) reloadUnderScan(t *testing.T) {
	r.begin(t, dnftNFT)
	w := r.watch(t)
	for i := range 10 {
		w.ufw(t, fmt.Sprintf("ufw reload %d", i+1), dnftUFWLoads)
		r.root(t, "ufw reload")
		w.event(t, fmt.Sprintf("ufw reload %d is over", i+1))
	}
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo ufw --force enable") })
	w.ufw(t, "ufw disable", dnftUFWLoads)
	r.root(t, "ufw disable")
	w.ufw(t, "UFW is off", dnftUFWIsOff)
	// docker-proxy serves a port without a rule by now, and the page says so.
	r.until(t, time.Minute, func(st dnftStatus) error {
		if st.Backend.Published != "past" || len(st.Backend.OpenPorts) == 0 {
			return fmt.Errorf("harness: published ports are said to be %q, open %q; want some open past Darkpanel's rules", st.Backend.Published, st.Backend.OpenPorts)
		}
		return dnftUnguarded(st)
	})
	r.pause(t, 5*time.Second)
	w.ufw(t, "ufw enable", dnftUFWLoads)
	r.root(t, "ufw --force enable")
	w.event(t, "UFW is on")
	r.pause(t, 5*time.Second)
	r.scanned(t)
	w.closed(t)
	m3WaitStatus(r.ctx, t, r.f.api, r.f.agentID, time.Minute, m3Healthy)
	r.until(t, time.Minute, dnftHealthy(dnftNFT))
}

func (r *dnftRun) dockerRestart(t *testing.T) {
	r.begin(t, dnftNFT)
	w := r.watch(t)
	w.restartDocker(t)
	r.settles(t, dnftNFT)
	r.scanned(t)
	if silence := w.closed(t); silence > dnftSoon {
		t.Errorf("the port with a rule was silent for %s, want %s at most", silence.Round(time.Second), dnftSoon)
	}
}

// reboot: the unit loads the table before Docker starts.
func (r *dnftRun) reboot(t *testing.T) {
	r.begin(t, dnftNFT)
	gate := m3Run(r.ctx, t, r.f.agent, "sudo cat "+m14nGateFile)
	w := r.watch(t)
	w.event(t, "the host restarts")
	(&m14nProbe{m12Run: r.m12Run, gate: []byte(gate)}).again(t)
	waitHosts(r.ctx, t, r.f, 3*time.Minute, hostsAt(versionN, r.f.agentID))
	w.event(t, "the agent is back")
	r.settles(t, dnftNFT)
	r.scanned(t)
	w.closed(t)
}

// rebootWithoutUnit: without the table every published port is closed. The agent
// loads it as soon as it runs, and turns the unit on again.
func (r *dnftRun) rebootWithoutUnit(t *testing.T) {
	r.begin(t, dnftNFT)
	w := r.watch(t)
	start, up := w.bootWithoutAgent(t, m14nGateUnit)
	r.pause(t, dnftHold)
	w.shut(t, up)
	start()
	r.settles(t, dnftNFT)
	r.scanned(t)
	w.closed(t)
	r.holds(t, "DROP", dnftNFT)
}

// countdown: on a host whose UFW lets routed traffic pass, three changes that
// nobody confirms leave everything as it was. Enabling takes that default away,
// which stops what passes through the host, so it is asked for first; disabling
// gives it back.
func (r *dnftRun) countdown(t *testing.T) {
	r.on(t, dnftNFT)
	r.routedAllowed(t)
	r.serve(t)
	const enable, disable = "firewall.docker.enable", "firewall.docker.disable"
	m3dDockRefused(r.ctx, t, r.f, enable, map[string]any{}, string(errcode.FirewallManualRequired), "dpinet to dpmgmt")
	manual := map[string]any{"manual": true}

	r.remember(t)
	r.expires(t, enable, manual, func() { r.holds(t, "DROP", dnftNFT) })
	r.same(t, "at the end of the countdown after enabling", "")

	t.Cleanup(func() { r.off(t) })
	m3drApply(r.ctx, t, r.f, enable, manual)
	if st := r.until(t, time.Minute, dnftHealthy(dnftNFT)); st.Backend.WhenOff != "open" {
		t.Errorf("published ports are said to be %q once the integration is off, want open, because the default was allow", st.Backend.WhenOff)
	}
	r.scanned(t)

	r.remember(t)
	r.expires(t, disable, map[string]any{}, func() { r.holds(t, "ACCEPT") })
	r.same(t, "at the end of the countdown after disabling", "")
	r.expires(t, "firewall.container.allow", m3dTrafficAllowed(dnftShut, dnftShutPort, ""), func() {
		m3dTrafficWant(r.ctx, t, r.f, ScanOpts{Family: "-4"}, map[uint16]string{dnftShutPort: "open"})
	})
	r.same(t, "at the end of the countdown after a container rule", "")
	r.until(t, time.Minute, dnftHealthy(dnftNFT))
	r.scanned(t)

	m3drApply(r.ctx, t, r.f, disable, map[string]any{})
	r.holds(t, "ACCEPT")
}

// killed: the agent dies while enabling has loaded the table and not yet UFW's
// part. At its start it takes back what it did.
func (r *dnftRun) killed(t *testing.T) {
	r.on(t, dnftNFT)
	r.serve(t)
	t.Cleanup(func() { r.off(t) })
	st := r.until(t, time.Minute, func(dnftStatus) error { return nil })
	r.remember(t)
	m3dDockKilled(r.ctx, t, r.f, st.UFWVariant, "firewall.docker.enable", map[string]any{}, func() {
		got := dnftParts(r.root(t, "dnft-state"))
		t.Logf("the agent is killed when the host has %q", got)
		if !slices.Contains(got, dnftTable) {
			t.Errorf("the table is not loaded yet, so the change was not cut off in the middle")
		}
	})
	r.same(t, "after the agent was killed", "")
	r.until(t, time.Minute, func(st dnftStatus) error {
		if st.Enabled || st.Backend.Table != "" {
			return fmt.Errorf("harness: the integration is on: %t, with the table %q; want it off without one", st.Enabled, st.Backend.Table)
		}
		return nil
	})
}

// flush empties the ruleset of the kernel, UFW's, Docker's and Darkpanel's. The
// table comes back by itself, UFW's rules with the repair that the firewall's
// status asks for, and Docker's with the restart that health asks for. Until UFW is
// back the host is open, and the page does not say that Darkpanel's rules decide.
func (r *dnftRun) flush(t *testing.T) {
	r.begin(t, dnftNFT)
	open := func(when string) {
		t.Helper()
		if err := dnftUnguarded(r.until(t, time.Minute, func(dnftStatus) error { return nil })); err != nil {
			t.Errorf("%s: %v", when, err)
		}
	}
	r.root(t, "nft flush ruleset")
	open("after the flush")
	began := time.Now()
	r.eventually(t, 6*time.Minute, func(ctx context.Context) error {
		_, err := r.f.agent.Run(ctx, "sudo nft list table inet "+dockerfw.GateTable+" >/dev/null")
		return err
	})
	t.Logf("Darkpanel's table is back after %s", time.Since(began).Round(time.Second))
	open("with Darkpanel's table back")
	const incomplete, restart = "Docker's nftables rules are incomplete.", "sudo systemctl restart docker"
	r.until(t, time.Minute, func(st dnftStatus) error {
		if i := st.issue(incomplete); i.Level != "broken" || i.Command != restart {
			return fmt.Errorf("harness: health does not ask for a restart of Docker: %s", m3JSON(st.Issues))
		}
		return nil
	})
	m3WaitStatus(r.ctx, t, r.f.api, r.f.agentID, time.Minute, m3xOutOfSync)
	open("just before the repair of UFW")
	m3drApply(r.ctx, t, r.f, "firewall.state.repair", map[string]any{})
	m3WaitStatus(r.ctx, t, r.f.api, r.f.agentID, time.Minute, m3Healthy)
	r.scannedAll(t)
	r.root(t, strings.TrimPrefix(restart, "sudo "))
	r.settles(t, dnftNFT)
	r.scanned(t)
}

// memory weighs the agent with Docker on iptables and then on nftables, with the
// same containers and rules. Huge pages are off for that: where the kernel gives
// them to every process, one alone weighs twice what the agent may gain.
func (r *dnftRun) memory(t *testing.T) {
	r.on(t, dnftIPT)
	r.root(t, "echo never >/sys/kernel/mm/transparent_hugepage/enabled")
	r.serve(t)
	m3dDockEnable(r.ctx, t, r.f)
	before := r.weigh(t, dnftIPT)
	r.names(t, dnftNFT)
	r.root(t, dnftRestart)
	r.settles(t, dnftNFT)
	after := r.weigh(t, dnftNFT)
	t.Logf("the idle agent holds %+.2f MB of its own data with Docker on nftables", float64(after-before)/1e6)
	if after-before > dnftMemory {
		t.Errorf("the idle agent holds %d bytes of its own data with Docker on nftables and %d on iptables, want %d more at most", after, before, dnftMemory)
	}
}

// quiet waits until the agent's host has had no new change for 20 seconds and none
// runs: an agent that is stopped amid one repairs and repeats it after its start,
// and holds more memory from then on.
func (r *dnftRun) quiet(t *testing.T) {
	t.Helper()
	var last dnftChange
	since := time.Now()
	r.eventually(t, 3*time.Minute, func(context.Context) error {
		if now := r.newest(t); now != last {
			last, since = now, time.Now()
		}
		runs := slices.Contains([]string{core.StateApplying, core.StatePending, core.StateUndoing, core.StateRecovering}, last.State)
		if runs || time.Since(since) < 20*time.Second {
			return fmt.Errorf("harness: %s is %s since %s", last.Action, last.State, time.Since(since).Round(time.Second))
		}
		return nil
	})
}

type dnftChange struct {
	ID     string `json:"id"`
	Action string `json:"action"`
	State  string `json:"state"`
}

// newest is the host's newest change.
func (r *dnftRun) newest(t *testing.T) dnftChange {
	t.Helper()
	var list struct {
		Changes []dnftChange `json:"changes"`
	}
	if err := r.f.api.do(r.ctx, http.MethodGet, "/api/v1/changes?"+url.Values{"hostId": {r.f.agentID}, "limit": {"1"}}.Encode(), nil, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Changes) == 0 {
		t.Fatal("the host has no change")
	}
	return list.Changes[0]
}

// weigh starts the agent anew and answers how much data of its own it holds once it
// is idle, in bytes: the mean of three whole rounds of two minutes, after each of
// which it gives memory back. The first round is left out. What it occupies in all is
// only logged: that counts the pages of its program file too, which the kernel loads
// and drops as it likes, up to 5 MB more or less from one time to the next.
func (r *dnftRun) weigh(t *testing.T, backend string) int64 {
	t.Helper()
	r.quiet(t)
	r.root(t, "systemctl restart "+update.AgentUnit)
	waitHosts(r.ctx, t, r.f, 3*time.Minute, hostsAt(versionN, r.f.agentID))
	pid, err := fpMainPID(r.ctx, r.f.agent, update.AgentUnit)
	if err != nil {
		t.Fatal(err)
	}
	r.pause(t, 130*time.Second)
	before := r.newest(t)
	samples := make([]int64, 3*24)
	var sum, own int64
	for i := range samples {
		var kb, anon int64
		out := r.root(t, fmt.Sprintf("awk '/^(VmRSS|RssAnon)/{print $2}' /proc/%d/status", pid))
		if _, err := fmt.Sscan(out, &kb, &anon); err != nil || kb <= 0 || anon <= 0 {
			t.Fatalf("the agent's memory reads %q: %v", out, err)
		}
		samples[i] = kb * 1024
		sum, own = sum+samples[i], own+anon*1024
		r.pause(t, 5*time.Second)
	}
	if now := r.newest(t); now.ID != before.ID || now.State != before.State {
		t.Errorf("the agent was not idle while it was weighed: %s is %s", now.Action, now.State)
	}
	n := int64(len(samples))
	t.Logf("with Docker on %s the idle agent uses %d bytes in the mean, from %d to %d; %d of the mean are its own data", backend, sum/n,
		slices.Min(samples), slices.Max(samples), own/n)
	return own / n
}

// uninstall takes Darkpanel off a host whose UFW let routed traffic pass before.
// Nothing of it is left, that default is back, and Docker alone decides about
// published ports. Its output says so; the plan at its beginning names both ways.
func (r *dnftRun) uninstall(t *testing.T) {
	r.on(t, dnftNFT)
	r.routedAllowed(t)
	r.serve(t)
	m3drApply(r.ctx, t, r.f, "firewall.docker.enable", map[string]any{"manual": true})
	r.until(t, time.Minute, dnftHealthy(dnftNFT))
	r.scanned(t)
	out := m3Run(r.ctx, t, r.f.agent, "sudo darkpanel uninstall --yes 2>&1")
	if !strings.Contains(out, "published ports are open again to every address UFW does not deny") {
		t.Errorf("the uninstall does not say that published ports are open:\n%s", out)
	}
	r.holds(t, "ACCEPT")
	for _, family := range []string{"-4", "-6"} {
		m3dTrafficWant(r.ctx, t, r.f, ScanOpts{Family: family}, map[uint16]string{dnftOpenPort: "open", dnftShutPort: "open"})
	}
}

// pin keeps Docker on iptables with one line in its own file. The line goes
// without a trace when the integration does, when nobody confirms it, and with
// Darkpanel. Docker is not restarted for it, and starts with it.
func (r *dnftRun) pin(t *testing.T) {
	// As somebody may have written it: with tabs, and without an end to the last
	// line.
	const mine = "{\n\t\"shutdown-timeout\": 60,\n\t\"labels\": [ \"dnft=pin\" ]\n}"
	r.root(t, "mkdir -p /etc/docker")
	r.put(t, dockerfw.DaemonFile, "0644", []byte(mine))
	r.root(t, dnftRestart)
	file := func(when, want string) {
		t.Helper()
		if got := m3Run(r.ctx, t, r.f.agent, "sudo cat "+dockerfw.DaemonFile); (got == mine) != (want == "unset") || strings.Contains(got, `"firewall-backend": "iptables"`) != (want == "darkpanel") {
			t.Errorf("%s %s is\n%s\nwhich was\n%s", when, dockerfw.DaemonFile, got, mine)
		}
	}
	is := func(when, want string) {
		t.Helper()
		file(when, want)
		r.until(t, time.Minute, func(st dnftStatus) error {
			if b := st.Backend; !st.Available || b.Strategy != dnftIPT || b.Next != dnftIPT || b.Pin != want || (b.SetIn == dockerfw.DaemonFile) != (want == "darkpanel") {
				return fmt.Errorf("harness: %s Docker answers: %t, and its backend is %s; want iptables with the pin %s", when, st.Available, m3JSON(b), want)
			}
			return nil
		})
	}
	const enable, repair, run = "firewall.docker.enable", "firewall.docker.repair", "systemctl show -P InvocationID docker.service"
	pinned := map[string]any{"pinBackend": true}
	is("before", "unset")

	t.Cleanup(func() { r.off(t) })
	docker := r.root(t, run)
	m3drApply(r.ctx, t, r.f, enable, pinned)
	is("after enabling", "darkpanel")
	if now := r.root(t, run); now != docker {
		t.Errorf("enabling restarted Docker: it ran as %s and runs as %s", docker, now)
	}
	if err := r.f.agent.Reboot(r.ctx); err != nil {
		t.Fatal(err)
	}
	waitHosts(r.ctx, t, r.f, 3*time.Minute, hostsAt(versionN, r.f.agentID))
	r.until(t, 2*time.Minute, dnftHealthy(dnftIPT))
	is("after a restart of the host", "darkpanel")
	m3drApply(r.ctx, t, r.f, "firewall.docker.disable", map[string]any{})
	is("after disabling", "unset")

	m3drApply(r.ctx, t, r.f, enable, map[string]any{})
	is("after enabling without the line", "unset")
	r.remember(t)
	r.expires(t, repair, pinned, func() { is("in the countdown of the repair", "darkpanel") })
	is("at the end of the countdown", "unset")
	r.same(t, "at the end of the countdown", "")
	m3drApply(r.ctx, t, r.f, repair, pinned)
	is("after the repair", "darkpanel")
	m3Run(r.ctx, t, r.f.agent, "sudo darkpanel uninstall --yes 2>&1")
	file("after the uninstall", "unset")
	r.holds(t, "DROP")
}
