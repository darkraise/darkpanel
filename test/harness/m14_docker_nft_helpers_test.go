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
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/update"
)

const (
	// The containers of dnftRun.serve on their network, which has IPv6. Their
	// addresses are fixed, so that a restart changes no rule. dnftFour is on a
	// network without IPv6, so docker-proxy serves its port there.
	dnftNet, dnftNet4                 = "dnft", "dnft4"
	dnftFour                          = "dnft-four"
	dnftOpen, dnftShut                = "dnft-open", "dnft-shut"
	dnftOpen4, dnftShut4              = "10.14.0.2", "10.14.0.3"
	dnftOpenPort               uint16 = 18401 // everybody but the denied source may use it
	dnftShutPort               uint16 = 18402 // the scanner may not
	dnftFourPort               uint16 = 18403 // nobody may
	dnftDenied4, dnftDenied6          = "198.18.1.40", "2001:db8:d0::40"
	dnftWatchUnit, dnftWatched        = "dnft-watch", "/var/tmp/dnft-watch.log"
	// dnftTriesMin is how often a watch must have tried a connection to say
	// that nothing answered.
	dnftTriesMin = 20
)

// dnftRun is what the steps of TestM14DockerNFT and TestM14DockerNFTMemory share.
// The m12Run gives root, put, retry and eventually on the host that is the agent
// of f.
type dnftRun struct{ m12Run }

func dnftOn(ctx context.Context, f *fleet) *dnftRun {
	return &dnftRun{m12Run{m11Run: m11Run{ctx: ctx, f: f}}}
}

// dnftForwards mirrors dockerfw.Forwards.
type dnftForwards struct {
	Now    bool   `json:"now"`
	AtBoot bool   `json:"atBoot"`
	OffIn  string `json:"offIn,omitempty"`
}

// dnftIssue mirrors dockerfw.Issue.
type dnftIssue struct {
	Level      string `json:"level"`
	Reason     string `json:"reason"`
	Detail     string `json:"detail,omitempty"`
	Command    string `json:"command,omitempty"`
	Repairable bool   `json:"repairable,omitempty"`
}

// dnftStatus is m3dDockStatus with what the firewall.docker resource says of
// Docker's backend.
type dnftStatus struct {
	m3dDockStatus
	Issues  []dnftIssue `json:"issues"`
	Backend struct {
		Strategy   string   `json:"strategy"`
		Next       string   `json:"next"`
		SetIn      string   `json:"setIn,omitempty"`
		Pin        string   `json:"pin"`
		PinBlocked string   `json:"pinBlocked,omitempty"`
		Against    []string `json:"against,omitempty"`
		Table      string   `json:"table,omitempty"`
		AtBoot     bool     `json:"tableAtBoot,omitempty"`
		Published  string   `json:"published,omitempty"`
		OpenPorts  []string `json:"openPorts,omitempty"`
		WhenOff    string   `json:"whenOff"`
		Forwarding struct {
			IPv4     dnftForwards `json:"ipv4"`
			IPv6     dnftForwards `json:"ipv6"`
			AcceptRA []string     `json:"acceptRa,omitempty"`
		} `json:"forwarding"`
	} `json:"backend"`
}

// issue is the health issue with that text, empty when there is none.
func (st dnftStatus) issue(reason string) dnftIssue {
	i := slices.IndexFunc(st.Issues, func(i dnftIssue) bool { return i.Reason == reason })
	if i < 0 {
		return dnftIssue{}
	}
	return st.Issues[i]
}

// dnftHealthy accepts a host whose integration is on and has nothing to report,
// with its Docker on backend now and after its next start.
func dnftHealthy(backend string) func(dnftStatus) error {
	table, published := "", ""
	if backend == dnftNFT {
		table, published = "loaded", "darkpanel"
	}
	return func(st dnftStatus) error {
		b := st.Backend
		if !st.Enabled || st.Health != "ok" || b.Strategy != backend || b.Next != backend || b.Table != table || b.Published != published {
			return fmt.Errorf("harness: the integration is on: %t, its health %s with %s (%s; %q), Docker's backend %s; want it on and ok on %s, the table %q, published ports decided by %q",
				st.Enabled, st.Health, m3JSON(st.Issues), st.Reason, st.Unsupported, m3JSON(b), backend, table, published)
		}
		return nil
	}
}

// dnftUnguarded accepts what the page may say of a host whose UFW is gone from the
// kernel: that Darkpanel's rules do not decide, and no network is protected.
func dnftUnguarded(st dnftStatus) error {
	var protected []string
	for _, n := range st.Networks {
		if n.Protected {
			protected = append(protected, n.Name)
		}
	}
	if b := st.Backend; !st.Available || len(st.Networks) == 0 || b.Published == "" || b.Published == "darkpanel" || len(protected) > 0 {
		return fmt.Errorf("harness: Docker answers: %t, published ports are said to be %q, and of %d networks %q protected; want them not decided by Darkpanel, and none protected", st.Available, b.Published, len(st.Networks), protected)
	}
	return nil
}

// until reads firewall.docker of the host until check accepts it.
func (r *dnftRun) until(t *testing.T, limit time.Duration, check func(dnftStatus) error) dnftStatus {
	t.Helper()
	var st dnftStatus
	r.eventually(t, limit, func(ctx context.Context) error {
		st = dnftStatus{}
		if err := r.f.api.Resource(ctx, r.f.agentID, "firewall.docker", &st); err != nil {
			return err
		}
		return check(st)
	})
	return st
}

// settles waits until the integration is healthy with Docker on backend, for
// which there is dnftSoon from Docker's start.
func (r *dnftRun) settles(t *testing.T, backend string) {
	t.Helper()
	r.until(t, 3*time.Minute, dnftHealthy(backend))
	out := r.root(t, `echo $(( $(cut -d. -f1 /proc/uptime) - $(systemctl show -P ActiveEnterTimestampMonotonic docker.service) / 1000000 ))`)
	seconds, err := strconv.Atoi(out)
	if err != nil {
		t.Fatalf("the seconds since Docker's start are %q: %v", out, err)
	}
	t.Logf("the integration is healthy on %s %d s after Docker's start", backend, seconds)
	if took := time.Duration(seconds) * time.Second; took > dnftSoon {
		t.Errorf("the integration was healthy %s after Docker's start, want %s at most", took, dnftSoon)
	}
}

func (r *dnftRun) pause(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case <-r.ctx.Done():
		t.Fatal(r.ctx.Err())
	case <-time.After(d):
	}
}

// on begins a step: Docker keeps its rules with backend, also after its next
// start, and the integration is off.
func (r *dnftRun) on(t *testing.T, backend string) {
	t.Helper()
	waitHosts(r.ctx, t, r.f, 3*time.Minute, hostsAt(versionN, r.f.agentID))
	st := r.until(t, time.Minute, func(dnftStatus) error { return nil })
	if st.Enabled {
		t.Logf("a step before left the integration on, with the health %s and %s; turning it off", st.Health, m3JSON(st.Issues))
		if err := m3dDockSettle(r.ctx, t, r.f, "firewall.docker.disable", map[string]any{}, m3dxRefused); err != nil {
			t.Fatal(err)
		}
	}
	if b := st.Backend; !st.Available || b.Strategy != backend || b.Next != backend {
		r.names(t, backend)
		r.root(t, dnftRestart)
	}
	r.until(t, time.Minute, func(st dnftStatus) error {
		if b := st.Backend; !st.Available || !st.Supported || st.Enabled || b.Strategy != backend || b.Next != backend {
			return fmt.Errorf("harness: Docker answers: %t (%s), is supported: %t (%q), the integration is on: %t, the backend %s; want it answering, supported and on %s, the integration off",
				st.Available, st.Reason, st.Supported, st.Unsupported, st.Enabled, m3JSON(b), backend)
		}
		return nil
	})
}

// off turns the integration off at the end of a step.
func (r *dnftRun) off(t *testing.T) {
	st, err := r.f.api.m3dDockRead(r.ctx, r.f.agentID)
	if err != nil {
		t.Logf("cleanup: read firewall.docker: %v", err)
		return
	}
	if st.Enabled {
		m3dDockTry(r.ctx, t, r.f, "firewall.docker.disable", map[string]any{})
	}
}

// forwards runs the command that the page gives this host to turn forwarding on,
// as it would be with an IPv6 network of Docker's, and answers it.
func (r *dnftRun) forwards(t *testing.T) string {
	t.Helper()
	f := r.until(t, time.Minute, func(dnftStatus) error { return nil }).Backend.Forwarding
	six := dockerfw.Forwards(f.IPv6)
	command := dockerfw.Forwarding{IPv4: dockerfw.Forwards(f.IPv4), IPv6: &six, AcceptRA: f.AcceptRA}.Command()
	if command != "" {
		m3Run(r.ctx, t, r.f.agent, command)
	}
	return command
}

// names has Docker use backend from its next start on, with the commands of the
// page's guide. Docker does not turn forwarding on by itself on nftables, and
// needs it at its start. It has a minute to stop its containers, because one
// that it stops by force after its usual 15 seconds does not start again there.
func (r *dnftRun) names(t *testing.T, backend string) {
	t.Helper()
	if backend == dnftNFT {
		r.forwards(t)
	}
	r.root(t, `set -e
mkdir -p /etc/docker
echo '{"firewall-backend": "`+backend+`", "shutdown-timeout": 60}' >`+dockerfw.DaemonFile+`
dockerd --validate --config-file=`+dockerfw.DaemonFile)
}

// routedAllowed has UFW let routed traffic pass until the end of the step.
func (r *dnftRun) routedAllowed(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo ufw default deny routed") })
	r.root(t, "ufw default allow routed")
}

func dnftBinding(container string, port uint16) m3dDockBinding {
	return m3dDockBinding{Selector: container, HostPort: port, Proto: "tcp"}
}

// serve runs three containers that come back with Docker, and stores the rules that
// let everybody but one source in to the first of them. The end of the step takes
// both away again. The integration has to be off when it is called.
func (r *dnftRun) serve(t *testing.T) {
	t.Helper()
	ref, err := m3dxImage("pebble")
	if err != nil {
		t.Fatal(err)
	}
	v := r.f.agent
	away := func() {
		m3dDockRemove(r.ctx, v, dnftOpen, dnftShut, dnftFour)
		_, _ = v.Run(r.ctx, "sudo docker network rm "+dnftNet+" "+dnftNet4)
	}
	away() // a step before may have left them while Docker did not answer
	t.Cleanup(func() { r.forget(t) })
	t.Cleanup(away)
	m3dDocker(r.ctx, t, v, "network", "create", "--ipv6", "--subnet", "10.14.0.0/24", "--subnet", "fd00:14::/64", dnftNet)
	for _, c := range []struct {
		name, addr4, addr6 string
		port               uint16
	}{{dnftOpen, dnftOpen4, "fd00:14::2", dnftOpenPort}, {dnftShut, dnftShut4, "fd00:14::3", dnftShutPort}} {
		m3dDocker(r.ctx, t, v, "run", "-d", "--restart", "always", "--name", c.name, "--network", dnftNet, "--ip", c.addr4, "--ip6", c.addr6,
			"-p", fmt.Sprintf("%d:14000", c.port), ref)
		m3dWaitRunning(r.ctx, t, v, c.name)
	}
	m3dDocker(r.ctx, t, v, "network", "create", "--subnet", "10.15.0.0/24", dnftNet4)
	m3dDocker(r.ctx, t, v, "run", "-d", "--restart", "always", "--name", dnftFour, "--network", dnftNet4, "-p", fmt.Sprintf("%d:14000", dnftFourPort), ref)
	m3dWaitRunning(r.ctx, t, v, dnftFour)
	open := dnftBinding(dnftOpen, dnftOpenPort)
	m3drApply(r.ctx, t, r.f, "firewall.containers.apply", map[string]any{"ops": []map[string]any{
		{"op": "allow", "binding": open},
		{"op": "deny", "binding": open, "from": dnftDenied4 + "/32"},
		{"op": "deny", "binding": open, "from": dnftDenied6 + "/128"},
	}})
}

// forget removes the stored rules for the containers of serve.
func (r *dnftRun) forget(t *testing.T) {
	st, err := r.f.api.m3dDockRead(r.ctx, r.f.agentID)
	if err != nil {
		t.Logf("cleanup: read firewall.docker: %v", err)
		return
	}
	var ops []map[string]any
	for _, rule := range st.Rules {
		if s := rule.Binding.Selector; s == dnftOpen || s == dnftShut {
			ops = append(ops, map[string]any{"op": "remove", "id": rule.ID})
		}
	}
	if len(ops) > 0 {
		m3dDockTry(r.ctx, t, r.f, "firewall.containers.apply", map[string]any{"ops": ops})
	}
}

// begin has Docker on backend, with the containers of serve behind the
// integration.
func (r *dnftRun) begin(t *testing.T, backend string) {
	t.Helper()
	r.on(t, backend)
	r.serve(t)
	m3dDockEnable(r.ctx, t, r.f)
	r.scanned(t)
}

// scanned waits until a scan from the internet finds the port with a rule open
// and those without closed, over IPv4 and IPv6.
func (r *dnftRun) scanned(t *testing.T) {
	t.Helper()
	for _, family := range []string{"-4", "-6"} {
		m3dTrafficWant(r.ctx, t, r.f, ScanOpts{Family: family}, map[uint16]string{dnftOpenPort: "open", dnftShutPort: "filtered", dnftFourPort: "filtered"})
	}
}

// scannedAll scans every port of the host and requires each open one to have a
// rule: SSH's or that of the container.
func (r *dnftRun) scannedAll(t *testing.T) {
	t.Helper()
	scans := []struct {
		family, target string
		ports          []PortState
		err            error
	}{{family: "-4", target: agentIPv4}, {family: "-6", target: agentIPv6}}
	var wg sync.WaitGroup
	for i := range scans {
		s := &scans[i]
		wg.Go(func() { s.ports, s.err = m3dScanErr(r.ctx, r.f.scanner, ScanOpts{Family: s.family, Target: s.target}) })
	}
	wg.Wait()
	for _, s := range scans {
		if s.err != nil {
			t.Fatal(s.err)
		}
		var open []uint16
		for _, p := range s.ports {
			if p.State == "open" {
				open = append(open, p.Port)
			}
		}
		t.Logf("%s has the open ports %d", s.target, open)
		if bare := slices.DeleteFunc(slices.Clone(open), func(p uint16) bool { return p == 22 || p == dnftOpenPort }); len(bare) > 0 || !slices.Contains(open, 22) {
			t.Errorf("%s has the open ports %d; want SSH's, and of the others only %d, which has a rule", s.target, open, dnftOpenPort)
		}
	}
}

// expires applies a change that nobody confirms, runs during before its window
// ends, and waits until the change is undone.
func (r *dnftRun) expires(t *testing.T, action string, input any, during func()) {
	t.Helper()
	p, err := r.f.api.m3Plan(r.ctx, r.f.agentID, action, input)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the plan of %s:\n%s", action, p.m3DiffText())
	var ch Change
	ctx, cancel := context.WithTimeout(r.ctx, m3dDockTryLocked)
	defer cancel()
	err = m3dxRetry(ctx, pollInterval, m3dxCleanupRetryable, func(ctx context.Context) error {
		var err error
		ch, err = r.f.api.m3Apply(ctx, r.f.agentID, action, input, dnftWindow)
		return err
	})
	m3RequirePending(t, ch, err)
	during()
	m3WaitChange(r.ctx, t, r.f.api, ch.ID, core.StateReverted, 2*time.Minute)
}

// dnftState prints all that the integration may change on a host, each line
// behind the part that it belongs to: files, the unit, Darkpanel's table, and of
// the loaded rules UFW's and Darkpanel's. One return in DOCKER-USER is Docker's.
const dnftState = `#!/bin/bash
for f in /etc/default/ufw /etc/ufw/{after,after6,user,user6}.rules ` + m14nGateFile + ` /etc/systemd/system/` + m14nGateUnit + ` ` + dockerfw.DaemonFile + `; do
	if [ -e "$f" ]; then
		awk -v f="$f" '{ print f ": " $0 }' "$f"
		echo "$f: $(sha256sum <"$f")"
	fi
done
echo "unit: $(systemctl is-enabled ` + m14nGateUnit + ` 2>/dev/null)"
nft list table inet ` + dockerfw.GateTable + ` 2>/dev/null | sed 's/^/gate: /'
for p in iptables ip6tables; do
	$p-save -t filter | grep -E '^-A (ufw6?-|DOCKER-USER |darkpanel-|dp-b-)' | grep -v '^-A DOCKER-USER -j RETURN$' | sed "s/^/$p: /"
done
true
`

// dnftTable names the part that is Darkpanel's table in the kernel.
const dnftTable = "the table"

// dnftNext stands for nftables as the backend of Docker's next start alone. The
// table is loaded by then, and UFW still has what a Docker on iptables needs.
const dnftNext = "nftables next"

// dnftPart is a part of the integration on a host with Docker on backend, by the
// beginning of a line that dnftState prints while the part is there. An early one
// is there for dnftNext too.
type dnftPart struct {
	backend, name, line string
	early               bool
}

// of reports whether the part belongs to one of backends.
func (p dnftPart) of(backends ...string) bool {
	return slices.Contains(backends, p.backend) || p.early && slices.Contains(backends, dnftNext)
}

var dnftAllParts = func() []dnftPart {
	mark := func(f fwstate.Family) string { return strings.Split(string(dockerfw.MarkBlock(f)), "\n")[1] }
	return []dnftPart{
		{dnftNFT, dnftTable, "gate: table inet " + dockerfw.GateTable + " {", true},
		{dnftNFT, "the table's file", m14nGateFile + ": table inet " + dockerfw.GateTable + " {", true},
		{dnftNFT, "the table's unit", "/etc/systemd/system/" + m14nGateUnit + ": ExecStart=", true},
		{dnftNFT, "the unit's link", "unit: enabled", true},
		{dnftNFT, "the mark line in after.rules", "/etc/ufw/after.rules: " + mark(fwstate.V4), false},
		{dnftNFT, "the mark line in after6.rules", "/etc/ufw/after6.rules: " + mark(fwstate.V6), false},
		{dnftNFT, "the loaded mark line for IPv4", "iptables: " + mark(fwstate.V4), false},
		{dnftNFT, "the loaded mark line for IPv6", "ip6tables: " + mark(fwstate.V6), false},
		{dnftIPT, "the block in after.rules", "/etc/ufw/after.rules: :" + dockerfw.ChainDeny + " ", false},
		{dnftIPT, "the block in after6.rules", "/etc/ufw/after6.rules: :" + dockerfw.ChainDeny + " ", false},
		{dnftIPT, "the loaded block for IPv4", "iptables: -A " + dockerfw.ChainDeny + " ", false},
		{dnftIPT, "the loaded block for IPv6", "ip6tables: -A " + dockerfw.ChainDeny + " ", false},
		{dnftIPT, "a routed rule for a container", "/etc/ufw/user.rules: ### tuple ### route:allow tcp 14000 10.14.0.", false},
	}
}()

// dnftParts are the parts that a host has whose state dnftState printed.
func dnftParts(state string) []string {
	var out []string
	for _, p := range dnftAllParts {
		if strings.Contains("\n"+state, "\n"+p.line) {
			out = append(out, p.name)
		}
	}
	return out
}

// dnftHolds accepts a state with every part for the backends given and none for
// others, and with UFW's default for routed traffic.
func dnftHolds(state, routed string, backends ...string) error {
	has := dnftParts(state)
	var lacks, over []string
	for _, p := range dnftAllParts {
		switch want := p.of(backends...); {
		case want && !slices.Contains(has, p.name):
			lacks = append(lacks, p.name)
		case !want && slices.Contains(has, p.name):
			over = append(over, p.name)
		}
	}
	if line := `/etc/default/ufw: DEFAULT_FORWARD_POLICY="` + routed + `"`; !strings.Contains("\n"+state+"\n", "\n"+line+"\n") {
		lacks = append(lacks, "the line "+line)
	}
	if len(lacks)+len(over) > 0 {
		return fmt.Errorf("harness: of the integration for %q the host lacks %q, and it has %q beside it", backends, lacks, over)
	}
	return nil
}

// holds requires what dnftHolds accepts.
func (r *dnftRun) holds(t *testing.T, routed string, backends ...string) {
	t.Helper()
	if err := dnftHolds(r.root(t, "dnft-state"), routed, backends...); err != nil {
		t.Error(err)
	}
}

// remember keeps the state of the host for same.
func (r *dnftRun) remember(t *testing.T) {
	t.Helper()
	r.root(t, "dnft-state >/var/tmp/dnft-state")
}

// same requires the host to be as remember found it, but for the lines that
// match except, unless that is empty.
func (r *dnftRun) same(t *testing.T, when, except string) {
	t.Helper()
	if except == "" {
		except = "^$"
	}
	lines := " | grep -Ev " + m3Quote(except)
	if diff := r.root(t, "diff <(cat /var/tmp/dnft-state"+lines+") <(dnft-state"+lines+") || true"); diff != "" {
		t.Errorf("%s the host is not as it was, the lines before with <, those now with >:\n%s", when, diff)
	}
}

// dnftTarget is a connection that a watch tries. With byUFW docker-proxy takes it,
// which is a program of the host: UFW's incoming rules alone keep it out, and not
// while UFW is off or loads its rules anew.
type dnftTarget struct {
	what, from, to string
	port           uint16
	allowed, byUFW bool
}

var dnftTargets = []dnftTarget{
	{"the port with a rule, IPv4", scannerIPv4, agentIPv4, dnftOpenPort, true, false},
	{"the port with a rule, IPv6", scannerIPv6, agentIPv6, dnftOpenPort, true, false},
	{"the port with a rule from the denied source, IPv4", dnftDenied4, agentIPv4, dnftOpenPort, false, false},
	{"the port with a rule from the denied source, IPv6", dnftDenied6, agentIPv6, dnftOpenPort, false, false},
	{"the port without a rule, IPv4", scannerIPv4, agentIPv4, dnftShutPort, false, false},
	{"the port without a rule, IPv6", scannerIPv6, agentIPv6, dnftShutPort, false, false},
	{"the port on a network without IPv6, IPv4", scannerIPv4, agentIPv4, dnftFourPort, false, false},
	{"the port on a network without IPv6, IPv6", scannerIPv6, agentIPv6, dnftFourPort, false, true},
}

// dnftWatchScript tries each target, <from>,<to>,<port>, three times at once and
// again and again. It writes a line for each try as m3dTrafficProbeScript does,
// with the target's number for the port. A source address that the scanner does
// not have ends the tries, so that it cannot pass for a closed port.
const dnftWatchScript = `import os, socket, sys, threading, time
log = os.open(sys.argv[1], os.O_WRONLY | os.O_CREAT | os.O_APPEND, 0o644)
def tries(n, source, host, port):
    while True:
        s = socket.socket(socket.AF_INET6 if ":" in host else socket.AF_INET, socket.SOCK_STREAM)
        s.settimeout(0.4)
        s.bind((source, 0))
        t0, result = time.time_ns(), "ok"
        try:
            s.connect((host, port))
        except OSError:
            result = "fail"
        s.close()
        os.write(log, b"%d %s %d\n" % (n, result.encode(), t0))
        time.sleep(0.2 if result == "ok" else 0.02)
for n, target in enumerate(sys.argv[2:]):
    source, host, port = target.split(",")
    for _ in range(3):
        threading.Thread(target=tries, args=(n, source, host, int(port))).start()
`

// dnftEvent is something that was done to the host during a watch, by the
// scanner's clock, and what UFW does from then on until the next one.
type dnftEvent struct {
	at   time.Time
	what string
	ufw  dnftUFW
}

type dnftUFW int

const (
	dnftUFWOn    dnftUFW = iota
	dnftUFWLoads         // it may let everything in for a moment
	dnftUFWIsOff         // it lets everything in
)

// dnftUFWAt is what UFW did at that time.
func dnftUFWAt(events []dnftEvent, at time.Time) dnftUFW {
	for _, e := range slices.Backward(events) {
		if !e.at.After(at) {
			return e.ufw
		}
	}
	return dnftUFWOn
}

// dnftWatch is the scanner trying dnftTargets until it is stopped.
type dnftWatch struct {
	r       *dnftRun
	events  []dnftEvent
	stopped bool
}

// watch starts a watch. The denied source reaches port 22, so that it is the
// rule that keeps it out elsewhere.
func (r *dnftRun) watch(t *testing.T) *dnftWatch {
	t.Helper()
	w, v := &dnftWatch{r: r}, r.f.scanner
	args := []string{dnftWatched}
	numbers := make([]uint16, len(dnftTargets))
	for i, g := range dnftTargets {
		numbers[i] = uint16(i) //nolint:gosec // G115: a handful
		args = append(args, fmt.Sprintf("%s,%s,%d", g.from, g.to, g.port))
		if g.from == dnftDenied4 || g.from == dnftDenied6 {
			m3Run(r.ctx, t, v, "python3 -c "+m3Quote(fmt.Sprintf("import socket; socket.create_connection((%q, 22), 5, (%q, 0))", g.to, g.from)))
		}
	}
	m3Run(r.ctx, t, v, "sudo rm -f "+dnftWatched)
	m3Run(r.ctx, t, v, "sudo systemd-run --quiet --collect --unit="+dnftWatchUnit+" /usr/bin/python3 -c "+m3Quote(dnftWatchScript)+" "+m3dxShell(args...))
	t.Cleanup(func() {
		if w.stopped {
			return
		}
		log, err := w.stop()
		report, _, _ := dnftJudge(log, w.events)
		t.Logf("what the scanner saw until the step ended (%v):\n%s", err, report)
	})
	r.eventually(t, 15*time.Second, func(ctx context.Context) error {
		log, err := v.Run(ctx, "sudo cat "+dnftWatched)
		if err != nil {
			return err
		}
		return m3dxTrafficProbed(log, numbers, 1)
	})
	return w
}

// event notes what is about to be done to the host while UFW is on.
func (w *dnftWatch) event(t *testing.T, what string) time.Time {
	t.Helper()
	return w.ufw(t, what, dnftUFWOn)
}

func (w *dnftWatch) ufw(t *testing.T, what string, ufw dnftUFW) time.Time {
	t.Helper()
	out := strings.TrimSpace(m3Run(w.r.ctx, t, w.r.f.scanner, "date +%s%N"))
	ns, err := strconv.ParseInt(out, 10, 64)
	if err != nil {
		t.Fatalf("the scanner's clock says %q: %v", out, err)
	}
	at := time.Unix(0, ns)
	w.events = append(w.events, dnftEvent{at, what, ufw})
	return at
}

// dnftRestart restarts Docker. systemd refuses a fourth start within a minute, and
// the steps restart it more often than an admin does.
const dnftRestart = "systemctl reset-failed docker.service && systemctl restart docker"

func (w *dnftWatch) restartDocker(t *testing.T) {
	t.Helper()
	w.event(t, "Docker restarts")
	w.r.root(t, dnftRestart)
	w.event(t, "Docker is back")
}

// bootWithoutAgent restarts the host with the agent turned off, and then the
// units of off, so that the agent cannot turn them on again. It returns when
// Docker and the containers of serve run, at up. start starts the agent, which
// the end of the step does too.
func (w *dnftWatch) bootWithoutAgent(t *testing.T, off ...string) (start func(), up time.Time) {
	t.Helper()
	r := w.r
	const enable = "systemctl enable --now " + update.AgentUnit
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo "+enable) })
	for _, unit := range append([]string{update.AgentUnit}, off...) {
		r.root(t, "systemctl disable --now "+unit)
	}
	w.event(t, "the host restarts")
	if err := r.f.agent.Reboot(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.eventually(t, 2*time.Minute, func(ctx context.Context) error {
		_, err := r.f.agent.Run(ctx, "systemctl -q is-active docker.service")
		return err
	})
	for _, name := range []string{dnftOpen, dnftShut, dnftFour} {
		m3dWaitRunning(r.ctx, t, r.f.agent, name)
	}
	up = w.event(t, "Docker and the containers run, the agent does not")
	if state := r.root(t, "systemctl is-active "+update.AgentUnit+" || true"); state != "inactive" {
		t.Errorf("%s is %s after a boot that it was turned off for", update.AgentUnit, state)
	}
	return func() {
		t.Helper()
		w.event(t, "the agent starts")
		r.root(t, enable)
	}, up
}

// shut requires that nothing was answered since the time given, not even what is
// allowed. The watch goes on.
func (w *dnftWatch) shut(t *testing.T, since time.Time) {
	t.Helper()
	tries, err := m3dxTrafficParse(m3Run(w.r.ctx, t, w.r.f.scanner, "sudo cat "+dnftWatched))
	if err != nil {
		t.Fatal(err)
	}
	count, answered := m3dxTrafficCount(slices.DeleteFunc(tries, func(a m3dxTrafficAttempt) bool { return a.At.Before(since) }))
	for i, g := range dnftTargets {
		if n := uint16(i); answered[n] > 0 || count[n] < dnftTriesMin { //nolint:gosec // G115: a handful
			t.Errorf("%s: %d of %d tries were answered since %s; want none, of %d at least", g.what, answered[n], count[n], dnftAt(w.events, since), dnftTriesMin)
		}
	}
}

// stop ends the watch and returns its log.
func (w *dnftWatch) stop() (string, error) {
	w.stopped = true
	_, err := w.r.f.scanner.Run(w.r.ctx, "sudo systemctl stop "+dnftWatchUnit)
	log, errRead := w.r.f.scanner.Run(w.r.ctx, "sudo cat "+dnftWatched)
	return log, errors.Join(err, errRead)
}

// closed ends the watch, logs what it saw, and fails the test if anything was
// answered that the rules do not allow. It returns the longest time without an
// answer of what they do.
func (w *dnftWatch) closed(t *testing.T) (silence time.Duration) {
	t.Helper()
	log, err := w.stop()
	if err != nil {
		t.Fatal(err)
	}
	report, silence, err := dnftJudge(log, w.events)
	t.Logf("what the scanner saw:\n%s", report)
	if err != nil {
		t.Error(err)
	}
	return silence
}

// dnftAt is a time during a watch, with the event before it.
func dnftAt(events []dnftEvent, at time.Time) string {
	text := at.UTC().Format("15:04:05.000")
	for _, e := range slices.Backward(events) {
		if !e.at.After(at) {
			return fmt.Sprintf("%s, %.1f s after %q", text, at.Sub(e.at).Seconds(), e.what)
		}
	}
	return text
}

// dnftJudge reads the log of a watch. The report has a line for each target,
// silence is the longest time in which one that is allowed was not answered, and
// the error names every other one that was, or that was hardly tried. What UFW alone
// keeps out may be answered while it does not, and has to be while UFW is off: else
// the tries before and after that say nothing.
func dnftJudge(log string, events []dnftEvent) (report string, silence time.Duration, err error) {
	tries, err := m3dxTrafficParse(log)
	if err != nil {
		return "", 0, err
	}
	slices.SortStableFunc(tries, func(a, b m3dxTrafficAttempt) int { return a.At.Compare(b.At) })
	lines := make([]string, len(dnftTargets))
	var errs []error
	for i, g := range dnftTargets {
		count, answered := 0, 0
		tried, let := map[dnftUFW]int{}, map[dnftUFW]int{} // of what UFW alone keeps out
		var first, last time.Time                          // of the answers
		var longest time.Duration                          // without one, from quiet on
		var quiet, since time.Time
		for _, a := range tries {
			if int(a.Port) != i {
				continue
			}
			if count++; count == 1 {
				since = a.At
			}
			if d := a.At.Sub(since); d >= longest {
				longest, quiet = d, since
			}
			ufw := dnftUFWOn
			if g.byUFW {
				ufw = dnftUFWAt(events, a.At)
			}
			tried[ufw]++
			if a.OK && ufw != dnftUFWOn {
				let[ufw]++
				continue
			}
			if a.OK {
				if answered++; answered == 1 {
					first = a.At
				}
				last, since = a.At, a.At
			}
		}
		lines[i] = fmt.Sprintf("%s: %d of %d tries answered", g.what, answered, count)
		switch {
		case g.allowed:
			lines[i] += fmt.Sprintf(", none for %.1f s from %s on", longest.Seconds(), dnftAt(events, quiet))
			silence = max(silence, longest)
		case answered > 0:
			lines[i] += fmt.Sprintf(", the first at %s, the last at %s", dnftAt(events, first), dnftAt(events, last))
			errs = append(errs, errors.New("harness: open that should not be: "+lines[i]))
		}
		if g.byUFW && tried[dnftUFWOn] != count {
			lines[i] += fmt.Sprintf(", beside %d of %d while UFW loaded its rules and %d of %d while it was off", let[dnftUFWLoads], tried[dnftUFWLoads], let[dnftUFWIsOff], tried[dnftUFWIsOff])
		}
		if tried[dnftUFWIsOff] > 0 && let[dnftUFWIsOff] == 0 {
			errs = append(errs, errors.New("harness: not reached while UFW was off, so the test does not try what it should: "+lines[i]))
		}
		if count < dnftTriesMin {
			errs = append(errs, fmt.Errorf("harness: %s was tried %d times, want %d at least", g.what, count, dnftTriesMin))
		}
	}
	return strings.Join(lines, "\n"), silence, errors.Join(errs...)
}

// look logs what there is to see after a step that failed: what the pages show,
// what was changed, and what the host itself has.
func (r *dnftRun) look(t *testing.T, began time.Time) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 90*time.Second)
	defer cancel()
	var docker dnftStatus
	err := r.f.api.Resource(ctx, r.f.agentID, "firewall.docker", &docker)
	rules := len(docker.Rules)
	docker.Rules, docker.Bindings = nil, nil
	t.Logf("firewall.docker (%v), without its %d rules: %s", err, rules, m3JSON(docker))
	st, err := r.f.api.m3Status(ctx, r.f.agentID)
	st.Rules = nil
	t.Logf("firewall.status (%v), without its rules: %s", err, m3JSON(st))

	var list struct {
		Changes []struct {
			CreatedAt time.Time         `json:"createdAt"`
			Action    string            `json:"action"`
			Actor     string            `json:"actor"`
			State     string            `json:"state"`
			Error     *core.ErrorDetail `json:"error"`
		} `json:"changes"`
	}
	err = r.f.api.do(ctx, http.MethodGet, "/api/v1/changes?"+url.Values{"hostId": {r.f.agentID}, "limit": {"15"}}.Encode(), nil, &list)
	lines := []string{fmt.Sprintf("the newest changes (%v):", err)}
	for _, c := range list.Changes {
		lines = append(lines, fmt.Sprintf("%s %s by %s: %s %s", c.CreatedAt.Format(time.TimeOnly), c.Action, c.Actor, c.State, m3JSON(c.Error)))
	}
	t.Log(strings.Join(lines, "\n"))

	for _, cmd := range []string{dnftLook, fmt.Sprintf(dnftJournal, int(time.Since(began).Seconds())+10)} {
		out, err := r.f.agent.Run(ctx, "sudo bash -c "+m3Quote(cmd))
		t.Logf("the host has (%v):\n%s", err, out)
	}
}

// dnftLook prints what a host has of Docker and of the firewall. Of UFW's rules
// it leaves out all but the end of the chain that has the mark line.
const dnftLook = `exec 2>&1
uname -r; uptime; free -m | sed -n 2p
echo "== Docker"; docker info --format '{{.ServerVersion}} on {{.FirewallBackend.Driver}}, live-restore {{.LiveRestoreEnabled}}'
docker ps -a --format '{{.Names}}: {{.Status}}, {{.Ports}}' | cut -c1-300; docker network ls
systemctl show -p Id,ActiveState,SubState,ExecMainStartTimestamp,ActiveEnterTimestamp docker.service ` + m14nGateUnit + ` ` + update.AgentUnit + `
echo "== kernel"; sysctl net.ipv4.ip_forward net.ipv6.conf.all.forwarding net.ipv6.conf.default.forwarding
ip -br addr; ip route; ss -Hltn | awk '{ print $4 }' | sort -u | tr '\n' ' '
echo; echo "== firewall"; ufw status verbose | head -n 40; nft list tables
dnft-state | grep -E '^(gate|unit|` + dockerfw.DaemonFile + `|/etc/systemd|/etc/default/ufw: DEFAULT|ip6?tables: -A (DOCKER|dark|dp-b|ufw6?-after-forward))' | head -n 150
for f in ip ip6; do nft list table $f docker-bridges | grep -E 'chain|dport|policy' | head -n 60; done
true`

// dnftJournal prints what the services wrote in the last seconds.
const dnftJournal = `journalctl --no-pager -o short-iso-precise --since "-%ds" -u ` + update.AgentUnit + ` -u docker -u ufw -u ` + m14nGateUnit + ` 2>&1 | cut -c1-600 | tail -n 160`
