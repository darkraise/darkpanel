//go:build harness

package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/test/harness/vm"
)

var m14nFlag = flag.Bool("m14n", false, "run the scenarios of M14 with Docker on nftables; needs -os, and is a go test run of its own")

const (
	// m14nProbeDeadline stays under the 25-minute -timeout of the probe's step,
	// so the lab's cleanups run before go test kills the binary.
	m14nProbeDeadline = 20 * time.Minute
	// m14nPatience is how many seconds a connection waits for an answer.
	m14nPatience = 3
	// m14nLegacyOS is the system on which UFW also runs with iptables-legacy.
	m14nLegacyOS = "debian-12"

	m14nTestdata = "../../internal/modules/firewall/dockerfw/testdata"
	m14nServer   = "pebble-challtestsrv"
	m14nGateFile = "/etc/ufw/darkpanel-docker.nft"
	m14nGateUnit = "darkpanel-docker-gate.service"
	m14nLine     = "m14n-recording "

	// The host's own addresses, and on the internet side of it a source that
	// the rules allow, one that they deny, and a private one.
	m14nHost4, m14nHost6       = "203.0.113.1", "2001:db8:1::1"
	m14nAllowed4, m14nAllowed6 = "198.51.100.7", "2001:db8:1::2"
	m14nDenied4, m14nDenied6   = "203.0.113.2", "2001:db8:2::2"
	m14nPrivate4, m14nPrivate6 = "10.9.9.9", "fc00:9::5"
)

// m14nSettings runs before Docker is installed: it then starts with these from
// the first time on. Docker does not turn forwarding on by itself in this mode.
// After 15 seconds it would stop by force; the rule of a container it was just
// taking down then comes back with every start, and Docker 29.10.2 does not
// start that container again ("rule exists").
const m14nSettings = `#!/bin/bash
set -eu
mkdir -p /etc/docker
echo '{"firewall-backend": "nftables", "shutdown-timeout": 60}' >/etc/docker/daemon.json
printf '%s = 1\n' net.ipv4.ip_forward net.ipv6.conf.all.forwarding net.ipv6.conf.default.forwarding >/etc/sysctl.d/90-m14n.conf
sysctl -q -p /etc/sysctl.d/90-m14n.conf
`

// m14nNet is what stands around the host: the namespace cli as the internet
// behind ext0, the namespace lan as a machine behind br-lan, a bridge that is
// not Docker's, and port forwards to it, of which 2223 has no exemption.
const m14nNet = `#!/bin/bash
set -eu
for n in cli lan; do ip netns add $n; ip -n $n link set lo up; done
ip link add ext0 type veth peer name eth0 netns cli
ip addr add 203.0.113.1/24 dev ext0
ip addr add 2001:db8:1::1/64 dev ext0 nodad
ip link set ext0 up
for a in 203.0.113.2/24 198.51.100.7/32 10.9.9.9/32; do ip -n cli addr add $a dev eth0; done
for a in 2001:db8:1::2/64 2001:db8:2::2/128 fc00:9::5/128; do ip -n cli addr add $a dev eth0 nodad; done
ip -n cli link set eth0 up
ip -n cli route add default via 203.0.113.1
ip -n cli -6 route add default via 2001:db8:1::1
for r in 198.51.100.0/24 10.9.9.9/32; do ip route add $r dev ext0; done
for r in 2001:db8:2::/64 fc00:9::/64; do ip -6 route add $r dev ext0; done

ip link add br-lan type bridge
ip addr add 10.8.0.1/24 dev br-lan
ip addr add fd00:8::1/64 dev br-lan nodad
ip link set br-lan up
ip link add lan0 type veth peer name eth0 netns lan
ip link set lan0 master br-lan up
ip -n lan addr add 10.8.0.2/24 dev eth0
ip -n lan addr add fd00:8::2/64 dev eth0 nodad
ip -n lan link set eth0 up
ip -n lan route add default via 10.8.0.1
ip -n lan -6 route add default via fd00:8::1

iptables -t nat -A PREROUTING -d 203.0.113.1 -p tcp --dport 2222 -j DNAT --to-destination 10.8.0.2:22
iptables -t nat -A PREROUTING -d 203.0.113.1 -p tcp --dport 2223 -j DNAT --to-destination 10.8.0.2:2200
ip6tables -t nat -A PREROUTING -d 2001:db8:1::1 -p tcp --dport 2222 -j DNAT --to-destination '[fd00:8::2]:22'
`

// m14nTool answers on ports, and asks for connections from any network
// namespace of the host. A connection counts when an answer comes back: a
// docker-proxy accepts one before it knows whether it can pass it on.
const m14nTool = `#!/usr/bin/python3
"""m14n serve <proto>:<port>...   answers on these ports
m14n ask <seconds>             tries the JSON list of connections on standard input, all at once, and prints what came of each
m14n hammer <seconds>          tries each of them again and again, and prints how often it was answered"""
import ctypes, errno, json, os, socket, subprocess, sys, threading, time

LIBC = ctypes.CDLL(None, use_errno=True)
CLONE_NEWNET, SO_MARK = 0x40000000, 36
QUERY = b"\x12\x34\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x04m14n\x04test\x00\x00\x01\x00\x01"


def serve(proto, port):
    s = socket.socket(socket.AF_INET6, socket.SOCK_DGRAM if proto == "udp" else socket.SOCK_STREAM)
    s.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("::", port))
    if proto == "udp":
        while True:
            data, peer = s.recvfrom(512)
            s.sendto(data, peer)
    s.listen(64)
    while True:
        c, _ = s.accept()
        with c:
            c.settimeout(5)
            try:
                c.recv(512)
                c.sendall(b"m14n\n")
            except OSError:
                pass


def namespace(name):
    if os.path.exists("/run/netns/" + name):
        return "/run/netns/" + name
    pid = subprocess.run(["docker", "inspect", "-f", "{{.State.Pid}}", name], check=True, capture_output=True, text=True).stdout.strip()
    return "/proc/%s/ns/net" % pid


def ask(a, seconds):
    udp, end = a["proto"] == "udp", time.monotonic() + seconds
    kind = socket.SOCK_DGRAM if udp else socket.SOCK_STREAM
    with socket.socket(socket.AF_INET6 if ":" in a["dst"] else socket.AF_INET, kind) as s:
        s.settimeout(0.5 if udp else seconds)
        try:
            if a.get("mark"):
                s.setsockopt(socket.SOL_SOCKET, SO_MARK, a["mark"])
            if a["src"]:
                s.bind((a["src"], a.get("sport", 0)))
            s.connect((a["dst"], a["port"]))
            if not udp:
                s.sendall(b"GET / HTTP/1.0\r\n\r\n")
                s.settimeout(max(0.1, end - time.monotonic()))
                return "answer" if s.recv(1) else "closed"
            while time.monotonic() < end:
                s.send(QUERY)
                try:
                    if s.recv(512):
                        return "answer"
                except socket.timeout:
                    pass
            return "nothing"
        except socket.timeout:
            return "nothing"
        except OSError as e:
            return errno.errorcode.get(e.errno, str(e))


def all_at_once(seconds, work):
    asks = json.load(sys.stdin)
    where = {n: namespace(n) for n in {a["from"] for a in asks} if n}
    out = [None] * len(asks)

    def run(i, a):
        if a["from"]:
            with open(where[a["from"]]) as f:
                if LIBC.setns(f.fileno(), CLONE_NEWNET):
                    out[i] = "setns: " + os.strerror(ctypes.get_errno())
                    return
        out[i] = work(a, seconds)

    threads = [threading.Thread(target=run, args=x) for x in enumerate(asks)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    json.dump(out, sys.stdout)


def hammer(a, seconds):
    end, tries, answers = time.monotonic() + seconds, 0, 0
    while time.monotonic() < end:
        tries += 1
        answers += ask(a, 0.7) == "answer"
        time.sleep(0.02)
    return {"tries": tries, "answers": answers}


if sys.argv[1] == "serve":
    for arg in sys.argv[2:]:
        proto, port = arg.split(":")
        threading.Thread(target=serve, args=(proto, int(port))).start()
else:
    all_at_once(float(sys.argv[2]), {"ask": ask, "hammer": hammer}[sys.argv[1]])
`

// m14nUnits bring the network up at every boot, before Docker publishes a port
// on an address of it, and hold the servers behind it.
var m14nUnits = map[string]string{
	"m14n-net.service": `[Unit]
After=ufw.service network.target
Before=docker.service
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/local/sbin/m14n-net
[Install]
WantedBy=multi-user.target
`,
	"m14n-cli.service": m14nServeUnit("cli", "tcp:9000 udp:9001"),
	"m14n-lan.service": m14nServeUnit("lan", "tcp:22 tcp:2200"),
	// The unit of the Docker integration.
	m14nGateUnit: `# Written by Darkpanel (firewall.docker); Darkpanel rewrites this file.
[Unit]
Description=Darkpanel table for Docker's published ports
DefaultDependencies=no
After=local-fs.target ufw.service nftables.service
Before=docker.service shutdown.target
Conflicts=shutdown.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/nft -f ` + m14nGateFile + `

[Install]
WantedBy=multi-user.target
`,
}

func m14nServeUnit(namespace, ports string) string {
	return `[Unit]
Requires=m14n-net.service
After=m14n-net.service
[Service]
ExecStart=/usr/sbin/ip netns exec ` + namespace + ` /usr/local/sbin/m14n serve ` + ports + `
[Install]
WantedBy=multi-user.target
`
}

// m14nUFW are the admin's own rules: for the machine behind br-lan, and the one
// for a port that docker-proxy serves, which is the host's own to UFW.
var m14nUFW = []string{
	"ufw route allow proto tcp from 198.51.100.0/24 to 10.8.0.2 port 22",
	"ufw route allow proto tcp from 198.51.100.0/24 to 10.8.0.2 port 2200",
	"ufw route allow proto tcp from 2001:db8:1::/64 to fd00:8::2 port 22",
	"ufw route allow proto tcp from 10.8.0.2 to 203.0.113.2 port 9000",
	"ufw allow proto tcp from ::/0 to any port 8080",
}

// The states in which every connection is tried, by the place of their letter in
// m14nAsk.want.
const (
	m14nBoth   = iota // the gate and the mark line
	m14nNoGate        // the mark line alone
	m14nNoMark        // the gate alone
	m14nNoUFW         // the gate, and UFW disabled
	m14nDocker        // neither, and UFW lets routed traffic pass: Docker decides
)

var m14nStates = [...]string{"gate and mark line", "no gate", "no mark line", "gate, UFW off", "Docker alone"}

// m14nAsk is one connection and what came of it in each state.
type m14nAsk struct {
	Name  string            `json:"name"`
	From  string            `json:"from"` // the namespace cli or lan, a container, or "" for the host
	In    string            `json:"in"`   // the interface it reaches the host on
	Proto string            `json:"proto"`
	Src   string            `json:"src"`
	Sport int               `json:"sport,omitempty"` // 0 for any
	Dst   string            `json:"dst"`
	Port  int               `json:"port"`
	Mark  uint32            `json:"mark,omitempty"` // that its sender sets
	Got   map[string]string `json:"got"`
	want  string            // for each state o for an answer and - for none
}

func m14nAsks() []m14nAsk {
	cli := func(name, proto, src, dst string, port int, want string) m14nAsk {
		return m14nAsk{Name: name, From: "cli", In: "ext0", Proto: proto, Src: src, Dst: dst, Port: port, want: want}
	}
	from := func(name, from, proto, dst string, port int, want string) m14nAsk {
		return m14nAsk{Name: name, From: from, Proto: proto, Dst: dst, Port: port, want: want}
	}
	marked := cli("no rule, and the sender sets the mark", "tcp", m14nAllowed4, m14nHost4, 9090, "----o")
	marked.Mark = dockerfw.GateMark
	return []m14nAsk{
		cli("allowed, IPv4 TCP", "tcp", m14nAllowed4, m14nHost4, 8080, "o--oo"),
		cli("denied, IPv4 TCP", "tcp", m14nDenied4, m14nHost4, 8080, "----o"),
		cli("no rule, IPv4 TCP", "tcp", m14nAllowed4, m14nHost4, 9090, "----o"),
		cli("no rule, IPv4 TCP, a bridge with Docker's name", "tcp", m14nAllowed4, m14nHost4, 9191, "----o"),
		cli("allowed on one address, IPv4 TCP", "tcp", m14nDenied4, m14nHost4, 8082, "o--oo"),
		cli("allowed, IPv4 UDP", "udp", m14nAllowed4, m14nHost4, 5053, "o--oo"),
		cli("not among the allowed, IPv4 UDP", "udp", m14nDenied4, m14nHost4, 5053, "----o"),
		cli("denied, IPv4 UDP", "udp", m14nDenied4, m14nHost4, 5054, "----o"),
		cli("no rule, IPv4 UDP", "udp", m14nAllowed4, m14nHost4, 5055, "----o"),
		cli("allowed, IPv6 TCP", "tcp", m14nAllowed6, m14nHost6, 8443, "o--oo"),
		cli("not among the allowed, IPv6 TCP", "tcp", m14nDenied6, m14nHost6, 8443, "----o"),
		cli("no rule, IPv6 TCP", "tcp", m14nAllowed6, m14nHost6, 8444, "----o"),
		cli("allowed, IPv6 UDP", "udp", m14nAllowed6, m14nHost6, 5054, "o--oo"),
		cli("denied, IPv6 UDP", "udp", m14nDenied6, m14nHost6, 5054, "----o"),
		cli("no rule, IPv6 UDP", "udp", m14nAllowed6, m14nHost6, 5056, "----o"),
		marked,

		cli("private, IPv4 TCP", "tcp", m14nPrivate4, m14nHost4, 9090, "o--oo"),
		cli("private, IPv4 TCP, a bridge with Docker's name", "tcp", m14nPrivate4, m14nHost4, 9191, "o--oo"),
		cli("private, IPv4 UDP", "udp", m14nPrivate4, m14nHost4, 5055, "o--oo"),
		cli("private, IPv6 TCP", "tcp", m14nPrivate6, m14nHost6, 8444, "o--oo"),

		// Not forwarded: docker-proxy serves IPv6 to a container without it,
		// and what the host itself asks for.
		cli("docker-proxy, a port UFW allows", "tcp", m14nAllowed6, m14nHost6, 8080, "ooooo"),
		cli("docker-proxy, a port UFW does not allow", "tcp", m14nAllowed6, m14nHost6, 9090, "---o-"),
		from("the host, a port on loopback", "", "tcp", "127.0.0.1", 8081, "ooooo"),

		cli("straight to a container", "tcp", m14nAllowed4, "172.17.0.2", 80, "-----"),
		cli("straight to a container, private", "tcp", m14nPrivate4, "172.30.0.2", 80, "-----"),
		cli("straight to a container, routed", "tcp", m14nAllowed4, "172.20.0.2", 80, "----o"),
		cli("straight to a container, routed, private", "tcp", m14nPrivate4, "172.20.0.2", 80, "o--oo"),
		cli("straight to a container, routed, IPv6", "tcp", m14nAllowed6, "2001:db8:77::2", 80, "----o"),
		cli("straight to a container, routed, IPv6, private", "tcp", m14nPrivate6, "2001:db8:77::2", 80, "o--oo"),
		cli("straight to a container, unprotected", "tcp", m14nAllowed4, "172.21.0.2", 80, "----o"),
		cli("straight to a container, unprotected, private", "tcp", m14nPrivate4, "172.21.0.2", 80, "o--oo"),
		cli("straight to a container, trusted interface", "tcp", m14nAllowed4, "172.24.0.2", 80, "----o"),
		cli("straight to a container, trusted interface, private", "tcp", m14nPrivate4, "172.24.0.2", 80, "o--oo"),

		from("out of docker0, IPv4 TCP", "web", "tcp", m14nDenied4, 9000, "o--oo"),
		from("out of docker0, IPv4 UDP", "web", "udp", m14nDenied4, 9001, "o--oo"),
		from("out of a bridge with its own name", "app", "tcp", m14nDenied4, 9000, "o--oo"),
		from("out of a bridge with Docker's name", "plain", "tcp", m14nDenied4, 9000, "o--oo"),
		from("out, IPv6 TCP", "six", "tcp", m14nAllowed6, 9000, "o--oo"),
		from("out of an internal network", "internal", "tcp", m14nDenied4, 9000, "-----"),
		// It passes the forward hook because the network apart has Docker load
		// br_netfilter.
		from("between two containers of a network", "plain", "tcp", "172.19.0.3", 80, "o--oo"),
		from("to a container of another network", "plain", "tcp", "172.17.0.2", 80, "-----"),
		from("to a published port of another network", "plain", "tcp", m14nHost4, 8080, "o--oo"),

		cli("behind br-lan, UFW allows", "tcp", m14nAllowed4, "10.8.0.2", 22, "ooooo"),
		cli("behind br-lan, UFW has no rule", "tcp", m14nDenied4, "10.8.0.2", 22, "---oo"),
		cli("port forward with an exemption, UFW allows", "tcp", m14nAllowed4, m14nHost4, 2222, "ooooo"),
		cli("port forward with an exemption, UFW allows, IPv6", "tcp", m14nAllowed6, m14nHost6, 2222, "ooooo"),
		cli("port forward with an exemption, UFW has no rule", "tcp", m14nDenied4, m14nHost4, 2222, "---oo"),
		cli("port forward without an exemption, UFW allows", "tcp", m14nAllowed4, m14nHost4, 2223, "-o--o"),
		from("out of br-lan, UFW allows", "lan", "tcp", m14nDenied4, 9000, "ooooo"),
		from("out of br-lan, UFW has no rule", "lan", "udp", m14nDenied4, 9001, "---oo"),
		from("from br-lan to a published port", "lan", "tcp", m14nHost4, 8080, "o--oo"),
		from("from a container to br-lan", "web", "tcp", "10.8.0.2", 22, "o--oo"),
	}
}

// m14nRules are the container rules, and m14nExemptions the settings, that the
// probe's gate realizes.
func m14nRules() []dockerfw.ContainerRule {
	var rows []dockerfw.ContainerRule
	add := func(selector, addr string, port uint16, proto string, kind dockerfw.Kind, sources ...string) {
		b := dockerfw.Binding{Selector: selector, HostPort: port, Proto: proto}
		if addr != "" {
			b.HostAddr = netip.MustParseAddr(addr)
		}
		for _, s := range sources {
			r := dockerfw.ContainerRule{ID: fmt.Sprintf("%02d", len(rows)), Binding: b, Kind: kind}
			if s != "any" {
				r.From = netip.MustParsePrefix(s)
			}
			rows = append(rows, r)
		}
	}
	add("web", "", 8080, "tcp", dockerfw.Allow, "any")
	add("web", "", 8080, "tcp", dockerfw.Deny, "203.0.113.0/24")
	add("web", m14nHost4, 8082, "tcp", dockerfw.Allow, "any")
	add("web", "", 5053, "udp", dockerfw.Allow, "198.51.100.0/24")
	add("six", "", 8443, "tcp", dockerfw.Allow, "198.51.100.0/24", "2001:db8:1::/64")
	add("six", "", 5054, "udp", dockerfw.Allow, "any")
	add("six", "", 5054, "udp", dockerfw.Deny, "203.0.113.0/24", "2001:db8:2::/64")
	return rows
}

func m14nExemptions() dockerfw.Settings {
	s := dockerfw.DefaultSettings()
	s.ForwardExemptions = []dockerfw.Exemption{
		{InInterface: "ext0", OrigDestination: netip.MustParseAddr(m14nHost4), OrigPort: 2222, Destination: netip.MustParseAddr("10.8.0.2"), Proto: "tcp", Port: 22},
		{OrigDestination: netip.MustParseAddr(m14nHost6), OrigPort: 2222, Destination: netip.MustParseAddr("fd00:8::2"), Proto: "tcp", Port: 22},
	}
	return s
}

// m14nProbe is a host with Docker on nftables. The m12Run gives root and put on
// it.
type m14nProbe struct {
	m12Run
	commands []string
	asks     []m14nAsk
	gate     []byte
	sports   int // how many source ports ask has used
}

// TestM14DockerNFTProbe shows with the kernel, nft, UFW and Docker of -os what
// the Docker integration rests on when Docker keeps its rules in nftables: that
// the gate loads and reads back as it was written, that UFW lets through what
// the gate marks and nothing else, also while it reloads and after a reboot,
// and that everything is closed when one of the two is missing. It prints a
// recording of the host and of what came of every connection, which
//
//	sed -n 's/.*m14n-recording //p' <log> | base64 -d | tar -xz -C internal/modules/firewall/dockerfw/testdata/nftables
//
// turns into the test data of the firewall's Docker integration.
func TestM14DockerNFTProbe(t *testing.T) {
	if *osFlag == "" || !*m14nFlag {
		t.Skip("no -os or -m14n given: the VM tests run in .github/workflows/harness.yml")
	}
	ctx, cancel := context.WithTimeout(context.Background(), m14nProbeDeadline)
	t.Cleanup(cancel)
	lab := NewLab(t)
	o, img, _ := harnessImages(ctx, t)
	pins, err := LoadPins(PinsFile)
	if err != nil {
		t.Fatal(err)
	}
	server, err := pins.Container(m14nServer)
	if err != nil {
		t.Fatal(err)
	}
	key, err := vm.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	host := lab.Boot(ctx, t, []vm.Config{{
		Name: lab.VMName("docker"), Image: img, MemoryMiB: 2048, CPUs: 2,
		MgmtMAC: lab.MAC(NICMgmt, 11), InetMAC: lab.MAC(NICInet, 11), InetAddrs: lab.InetAddrs(11),
		McastPort: lab.McastPort, Key: key,
		Provision: m14nSettings + TargetScript(o) + "apt_get install --no-install-recommends jq\n" +
			PullScript(server) + "docker create --name seed '" + server.Ref + "'\n",
	}})[0]
	p := &m14nProbe{m12Run: m12Run{m11Run: m11Run{ctx: ctx, f: &fleet{os: o, agent: host}}}, asks: m14nAsks()}
	steps := []m12Step{
		{"start", true, p.start},
		{"gate-text", false, p.gateText},
		{"gate-size", false, p.gateSize},
		{"packets", false, p.packets},
		{"record", false, p.record},
		{"reload", false, p.reload},
		{"reboot", false, p.reboot},
	}
	if o.ID == m14nLegacyOS {
		steps = append(steps, m12Step{"packets-legacy", false, p.packetsLegacy})
	}
	m12Steps(t, steps)
	if t.Failed() {
		p.look(t)
	}
}

// look logs what there is to see on the host.
func (p *m14nProbe) look(t *testing.T) {
	for _, cmd := range []string{"docker ps -a", "ip -br addr", "ip route; ip -6 route", "ufw status verbose", "nft list ruleset", "iptables-save", "ip6tables-save",
		"systemctl status --no-pager 'm14n*' " + m14nGateUnit, "journalctl -b -u docker -u ufw -u 'm14n*' -u " + m14nGateUnit + " --no-pager"} {
		ctx, cancel := w10hxDiagnosticContext(p.ctx)
		out, err := p.f.agent.Run(ctx, "sudo bash -c "+m3Quote(cmd+" 2>&1"))
		cancel()
		t.Logf("$ %s (%v)\n%s", cmd, err, m5dCapDiagnostic(out, strings.HasPrefix(cmd, "journalctl")))
	}
}

// start sets the network up around the host, starts the containers that
// capture.sh starts too, and renders the gate they need.
func (p *m14nProbe) start(t *testing.T) {
	p.put(t, "/usr/local/sbin/m14n", "0755", []byte(m14nTool))
	p.put(t, "/usr/local/sbin/m14n-net", "0755", []byte(m14nNet))
	for name, text := range m14nUnits {
		p.put(t, "/etc/systemd/system/"+name, "0644", []byte(text))
	}
	p.root(t, "systemctl daemon-reload && systemctl enable --now m14n-net m14n-cli m14n-lan")
	t.Logf("%s", p.root(t, "uname -r; nft --version; iptables --version; ufw --version | head -n 1; docker version --format 'Docker {{.Server.Version}}'"))
	if got := p.root(t, "docker info --format '{{.FirewallBackend.Driver}}'"); got != "nftables" {
		t.Fatalf("Docker's firewall backend is %q, want nftables", got)
	}
	list, err := os.ReadFile(m14nTestdata + "/capture/nftables.txt")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(list)) {
		if !strings.HasPrefix(line, "#") {
			p.command(t, strings.TrimSpace(line))
		}
	}
	for _, rule := range m14nUFW {
		p.command(t, rule)
	}

	facts, err := m14nFacts(p.root(t, "docker network ls -q | xargs docker network inspect"), p.root(t, "docker ps -q | xargs docker inspect"))
	if err != nil {
		t.Fatal(err)
	}
	p.gate = dockerfw.RenderGate(dockerfw.Realize(m14nRules(), facts, m14nExemptions()).Block, []string{"br-lan"}, true)
	t.Logf("the gate:\n%s", p.gate)
	for i := range p.asks {
		if err := p.asks[i].locate(facts); err != nil {
			t.Fatal(err)
		}
	}
}

// command runs one of the commands that commands.txt of a recording lists.
func (p *m14nProbe) command(t *testing.T, cmd string) {
	t.Helper()
	p.root(t, cmd)
	p.commands = append(p.commands, "0\t"+cmd+"\n")
}

// m14nFacts reads what the firewall module reads of Docker's networks and
// running containers from the output of docker inspect.
func m14nFacts(networks, containers string) (dockerfw.Facts, error) {
	var nets []dockerapi.Network
	var cts []dockerapi.ContainerJSON
	if err := errors.Join(json.Unmarshal([]byte(networks), &nets), json.Unmarshal([]byte(containers), &cts)); err != nil {
		return dockerfw.Facts{}, err
	}
	var facts dockerfw.Facts
	bridges := map[string]string{}
	for _, n := range nets {
		f := dockerfw.Network{ID: n.ID, Name: n.Name, Driver: n.Driver, Bridge: n.Options["com.docker.network.bridge.name"]}
		if n.Driver == "bridge" {
			f.Bridge = dockerfw.Bridge(f)
			bridges[n.Name] = f.Bridge
		}
		facts.Networks = append(facts.Networks, f)
	}
	for _, c := range cts {
		f := dockerfw.Container{ID: c.ID, Name: strings.TrimPrefix(c.Name, "/")}
		for key, bindings := range c.NetworkSettings.Ports {
			port, proto, _ := strings.Cut(key, "/")
			to, err := strconv.ParseUint(port, 10, 16)
			for _, b := range bindings {
				if b.HostPort == "" {
					continue // a network without NAT: nothing listens on the host
				}
				addr, errAddr := netip.ParseAddr(b.HostIP)
				at, errPort := strconv.ParseUint(b.HostPort, 10, 16)
				if err := errors.Join(err, errAddr, errPort); err != nil {
					return dockerfw.Facts{}, fmt.Errorf("harness: container %s: port %s: %w", f.Name, key, err)
				}
				f.Ports = append(f.Ports, dockerfw.Published{HostAddr: addr, HostPort: uint16(at), ContainerPort: uint16(to), Proto: proto})
			}
		}
		for name, e := range c.NetworkSettings.Networks {
			f.Endpoints = append(f.Endpoints, dockerfw.Endpoint{Network: name, Bridge: bridges[name], Addr4: e.IPAddress, Addr6: e.GlobalIPv6Address})
		}
		facts.Containers = append(facts.Containers, f)
	}
	return facts, nil
}

// locate fills in where the connection comes from, unless it is told already.
func (a *m14nAsk) locate(facts dockerfw.Facts) error {
	v6 := strings.Contains(a.Dst, ":")
	switch a.From {
	case "cli", "":
		return nil
	case "lan":
		a.In, a.Src = "br-lan", map[bool]string{false: "10.8.0.2", true: "fd00:8::2"}[v6]
		return nil
	}
	for _, c := range facts.Containers {
		if c.Name != a.From {
			continue
		}
		for _, e := range c.Endpoints {
			if addr := map[bool]netip.Addr{false: e.Addr4, true: e.Addr6}[v6]; addr.IsValid() {
				a.In, a.Src = e.Bridge, addr.String()
				return nil
			}
		}
	}
	return fmt.Errorf("harness: %s: no running container %s with an address of its family", a.Name, a.From)
}

// m14nHead is the part of a gate that removes the table, and m14nListed what
// nft list table prints of it: the table, with the names that /etc/protocols
// has for the protocols.
func m14nHead(gate string) string {
	return gate[:strings.LastIndex(gate, "\ntable inet ")+1]
}

func m14nListed(gate string) string {
	return strings.NewReplacer(" meta l4proto 6 ", " meta l4proto tcp ", " meta l4proto 17 ", " meta l4proto udp ").Replace(gate[len(m14nHead(gate)):])
}

// nft loads text as the agent does, after a check that changes nothing.
func (p *m14nProbe) nft(t *testing.T, text string) {
	t.Helper()
	for _, cmd := range []string{"sudo nft -c -f -", "sudo nft -f -"} {
		if out, err := p.f.agent.RunInput(p.ctx, cmd, strings.NewReader(text)); err != nil {
			t.Fatalf("%v\n%s\n%s", err, out, m5dCapDiagnostic(text, false))
		}
	}
}

// reads requires the loaded table to read as gate was written.
func (p *m14nProbe) reads(t *testing.T, what, gate string) {
	t.Helper()
	got := m3Run(p.ctx, t, p.f.agent, "sudo nft list table inet "+dockerfw.GateTable)
	if want := m14nListed(gate); got != want {
		t.Errorf("%s: %s", what, m14nDifference(want, got))
	}
}

// m14nDifference is where got begins to differ from want.
func m14nDifference(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	for i := range min(len(w), len(g)) {
		if w[i] != g[i] {
			return fmt.Sprintf("line %d reads %q, was written %q", i+1, g[i], w[i])
		}
	}
	return fmt.Sprintf("%d lines, were written %d", len(g), len(w))
}

// gateText loads the gates that TestRenderGate has the renderer write.
func (p *m14nProbe) gateText(t *testing.T) {
	files, err := filepath.Glob(m14nTestdata + "/gate/*.nft")
	if err != nil || len(files) < 3 {
		t.Fatalf("%d gates in the test data (%v), want every form", len(files), err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f) //nolint:gosec // G304: a file of the repository
		if err != nil {
			t.Fatal(err)
		}
		p.nft(t, string(b))
		p.reads(t, filepath.Base(f), string(b))
	}
	p.nft(t, string(p.gate))
	p.reads(t, "this host's gate", string(p.gate))
	for range 2 {
		p.nft(t, m14nHead(string(p.gate)))
		if out := p.root(t, "nft list tables"); strings.Contains(out, dockerfw.GateTable) {
			t.Errorf("after its first lines alone the table is still there: %s", out)
		}
	}
}

// gateSize loads a gate of 500 bindings and 64 bridges, and replaces it.
func (p *m14nProbe) gateSize(t *testing.T) {
	in := dockerfw.BlockInput{Settings: m14nExemptions()}
	for i := range 64 {
		in.CustomBridges = append(in.CustomBridges, fmt.Sprintf("dpbridge%d", i))
	}
	for i := range 500 {
		b := dockerfw.Binding{Selector: fmt.Sprintf("web%d", i), HostPort: uint16(10000 + i), Proto: "tcp"} //nolint:gosec // G115: under 10500
		in.Lines = append(in.Lines, dockerfw.BindingLine{
			Proto: "tcp", ContainerAddr: netip.AddrFrom4([4]byte{172, 17, byte(i / 250), byte(i%250 + 2)}), ContainerPort: 80, HostPort: b.HostPort, Chain: b.Chain(), //nolint:gosec // G115: under 252
		})
		in.Chains = append(in.Chains, dockerfw.BindingChain{Name: b.Chain(),
			Deny: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}, Allow: []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}})
	}
	gate := string(dockerfw.RenderGate(in, []string{"br-lan"}, true))
	p.nft(t, gate)
	p.reads(t, "500 bindings", gate)
	p.put(t, "/run/m14n-size.nft", "0600", []byte(gate))
	t.Logf("%d bytes; to replace them, twice, and to list them took\n%s", len(gate), p.root(t, `exec 2>&1
TIMEFORMAT="%R s"
time nft -f - </run/m14n-size.nft
time nft -f - </run/m14n-size.nft
time nft list table inet `+dockerfw.GateTable+" >/dev/null"))
}

// ufw brings UFW to a state: with or without the line that accepts what the
// gate marks, and with its default for routed traffic.
func (p *m14nProbe) ufw(t *testing.T, markLine bool, routed string) {
	t.Helper()
	for path, f := range map[string]fwstate.Family{"/etc/ufw/after.rules": fwstate.V4, "/etc/ufw/after6.rules": fwstate.V6} {
		file, err := dockerfw.WithoutBlock([]byte(m3Run(p.ctx, t, p.f.agent, "sudo cat "+path)))
		if err == nil && markLine {
			file, err = dockerfw.WithBlock(file, dockerfw.MarkBlock(f))
		}
		if err != nil {
			t.Fatal(err)
		}
		p.put(t, path, "0640", file)
	}
	p.root(t, "ufw default "+routed+" routed && ufw reload")
}

// tool runs m14nTool on every connection for some seconds.
func (p *m14nProbe) tool(ctx context.Context, mode string, seconds int, asks []m14nAsk, out any) error {
	in, err := json.Marshal(asks)
	if err != nil {
		return err
	}
	b, err := p.f.agent.RunInput(ctx, fmt.Sprintf("sudo m14n %s %d", mode, seconds), bytes.NewReader(in))
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(b), out)
}

// fresh are the connections with a source port for each over UDP that none had
// before. The kernel remembers a UDP connection for 30 seconds and lets it go on in
// whatever state comes next, so a port that comes again by chance looks open. The
// ports lie below those the kernel gives out itself.
func (p *m14nProbe) fresh() []m14nAsk {
	asks := slices.Clone(p.asks)
	for i := range asks {
		if asks[i].Proto == "udp" {
			asks[i].Sport = 20000 + p.sports
			p.sports++
		}
	}
	return asks
}

// ask tries every connection in a state. What should be answered and is not is
// tried again, with all others, because a container may still be starting; one
// answer too many fails at once.
func (p *m14nProbe) ask(t *testing.T, what string, state int) {
	t.Helper()
	var got []string
	missing := eventually(p.ctx, time.Minute, func(ctx context.Context) error {
		if err := p.tool(ctx, "ask", m14nPatience, p.fresh(), &got); err != nil {
			return err
		}
		var errs []error
		for i, a := range p.asks {
			switch {
			case a.want[state] == 'o' && got[i] != "answer":
				errs = append(errs, fmt.Errorf("%s: %s", a.Name, got[i]))
			case a.want[state] == '-' && got[i] == "answer":
				t.Errorf("%s: %s is open", what, a.Name)
			}
		}
		return errors.Join(errs...)
	})
	if missing != nil {
		t.Errorf("%s: %v", what, missing)
	}
	var b strings.Builder
	for i, a := range p.asks {
		if i < len(got) {
			fmt.Fprintf(&b, "%-8s %-60s %s %s:%d from %s\n", got[i], a.Name, a.Proto, a.Dst, a.Port, a.Src)
		}
	}
	t.Logf("%s:\n%s", what, b.String())
	for i := range got {
		if p.asks[i].Got == nil {
			p.asks[i].Got = map[string]string{}
		}
		p.asks[i].Got[what] = got[i]
	}
}

// packets tries every connection in every state. Where Docker alone decides
// every published port is open, so what is closed in the others is closed by
// what they load.
func (p *m14nProbe) packets(t *testing.T) {
	p.nft(t, m14nHead(string(p.gate)))
	p.ufw(t, false, "allow")
	p.ask(t, m14nStates[m14nDocker], m14nDocker)
	p.ufw(t, true, "deny")
	p.ask(t, m14nStates[m14nNoGate], m14nNoGate)
	p.nft(t, string(p.gate))
	p.ufw(t, false, "deny")
	p.ask(t, m14nStates[m14nNoMark], m14nNoMark)
	p.root(t, "ufw disable")
	p.ask(t, m14nStates[m14nNoUFW], m14nNoUFW)
	p.root(t, "ufw --force enable")
	p.ufw(t, true, "deny")
	p.ask(t, m14nStates[m14nBoth], m14nBoth)

	const mark = "PREROUTING -i ext0 -j MARK --set-xmark 0x1000000/0x1000000"
	p.root(t, "iptables -t mangle -A "+mark+" && ip6tables -t mangle -A "+mark)
	p.ask(t, "gate and mark line, and a rule before them sets the mark", m14nBoth)
	p.root(t, "iptables -t mangle -D "+mark+" && ip6tables -t mangle -D "+mark)
}

// record prints the host as record.sh writes it, beside the commands that made
// it so and the connections of packets, as an archive in lines of base64.
func (p *m14nProbe) record(t *testing.T) {
	script, err := os.ReadFile(m14nTestdata + "/capture/record.sh")
	if err != nil {
		t.Fatal(err)
	}
	asks, err := json.MarshalIndent(p.asks, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	dir := "/run/m14n/" + p.f.os.ID
	p.put(t, "/run/record.sh", "0600", script)
	p.root(t, "umask 022 && bash /run/record.sh "+dir)
	p.put(t, dir+"/commands.txt", "0644", []byte(strings.Join(p.commands, "")))
	p.put(t, dir+"/packets.json", "0644", append(asks, '\n'))
	for line := range strings.Lines(p.root(t, "tar -C /run/m14n -cz "+p.f.os.ID+" | base64 -w 120")) {
		fmt.Println(m14nLine + strings.TrimSpace(line))
	}
}

// reload tries every connection again and again while UFW reloads, which for a
// moment lets everything pass that it alone closes.
func (p *m14nProbe) reload(t *testing.T) {
	type result struct{ Tries, Answers int }
	var got []result
	done := make(chan error, 1)
	go func() { done <- p.tool(p.ctx, "hammer", 4*m14nPatience, p.asks, &got) }()
	reloads := 0
	var err error
	for running := true; running; {
		select {
		case err = <-done:
			running = false
		case <-time.After(time.Second):
			p.root(t, "ufw reload")
			reloads++
		}
	}
	if err != nil || len(got) != len(p.asks) {
		t.Fatalf("%d results: %v", len(got), err)
	}
	var b strings.Builder
	for i, a := range p.asks {
		fmt.Fprintf(&b, "%4d of %4d  %s\n", got[i].Answers, got[i].Tries, a.Name)
		switch {
		case a.want[m14nNoUFW] == '-' && got[i].Answers > 0:
			t.Errorf("%s is open while UFW reloads: %d answers", a.Name, got[i].Answers)
		case a.want[m14nBoth] == 'o' && got[i].Answers == 0:
			t.Errorf("%s got no answer in %d tries while UFW reloads", a.Name, got[i].Tries)
		}
	}
	t.Logf("answers during %d reloads:\n%s", reloads, b.String())
}

// reboot has the unit load the gate from its file.
func (p *m14nProbe) reboot(t *testing.T) {
	p.put(t, m14nGateFile, "0640", p.gate)
	p.root(t, "systemd-analyze verify /etc/systemd/system/"+m14nGateUnit+" && systemctl enable "+m14nGateUnit)
	p.again(t)
	p.ask(t, "after a reboot", m14nBoth)
}

// again reboots the host and requires the gate to be there again, loaded after
// UFW and before Docker.
func (p *m14nProbe) again(t *testing.T) {
	t.Helper()
	if err := p.f.agent.Reboot(p.ctx); err != nil {
		t.Fatal(err)
	}
	p.eventually(t, 2*time.Minute, func(ctx context.Context) error {
		_, err := p.f.agent.Run(ctx, "systemctl -q is-active docker.service")
		return err
	})
	p.reads(t, "after the reboot", string(p.gate))
	up, began := "systemctl show -P ActiveEnterTimestampMonotonic ", "systemctl show -P InactiveExitTimestampMonotonic "
	if err := m14nOrder(p.root(t, up+"ufw.service; "+began+m14nGateUnit+"; "+up+m14nGateUnit+"; "+began+"docker.service")); err != nil {
		t.Error(err)
	}
}

// m14nOrder checks four times since the boot, in microseconds: when UFW was up,
// when the gate's unit began and was up, and when Docker began.
func m14nOrder(times string) error {
	var last, count int
	for _, f := range strings.Fields(times) {
		n, err := strconv.Atoi(f)
		if err != nil || n == 0 || n < last {
			return fmt.Errorf("harness: UFW up, the gate's unit begun and up, Docker begun at %q, want these in order", times)
		}
		last = n
		count++
	}
	if count != 4 {
		return fmt.Errorf("harness: %d times in %q, want 4", count, times)
	}
	return nil
}

// packetsLegacy boots the host with UFW on iptables-legacy, and tries every
// connection with and without the gate.
func (p *m14nProbe) packetsLegacy(t *testing.T) {
	p.root(t, "update-alternatives --set iptables /usr/sbin/iptables-legacy && update-alternatives --set ip6tables /usr/sbin/ip6tables-legacy")
	p.again(t)
	if out := p.root(t, "iptables --version; nft list tables"); !strings.Contains(out, "(legacy)") || strings.Contains(out, " filter") {
		t.Fatalf("UFW is not on iptables-legacy alone:\n%s", out)
	}
	if out := p.root(t, "iptables-legacy-save -t filter"); !strings.Contains(out, "-A ufw-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT") {
		t.Errorf("the mark line is not loaded:\n%s", out)
	}
	p.ask(t, "iptables-legacy, gate and mark line", m14nBoth)
	p.nft(t, m14nHead(string(p.gate)))
	p.ask(t, "iptables-legacy, no gate", m14nNoGate)
}

func TestM14nUnitAsks(t *testing.T) {
	names := map[string]bool{}
	closed, open := false, false
	for _, a := range m14nAsks() {
		if names[a.Name] {
			t.Errorf("%s stands there twice", a.Name)
		}
		names[a.Name] = true
		if len(a.want) != len(m14nStates) || strings.Trim(a.want, "o-") != "" {
			t.Errorf("%s: want is %q, want o or - for each of %q", a.Name, a.want, m14nStates)
			continue
		}
		// Without these two the test would pass with a gate that does nothing.
		closed = closed || a.want == "----o"
		open = open || a.want == "o--oo"
	}
	if !closed || !open {
		t.Error("nothing is closed by the gate, or nothing opened by it alone")
	}
}

func TestM14nUnitFresh(t *testing.T) {
	p := &m14nProbe{asks: m14nAsks()}
	seen := map[int]bool{}
	// Many more tries than the test makes, and no port that the kernel gives out.
	for range 100 {
		for _, a := range p.fresh() {
			if udp := a.Proto == "udp"; udp != (a.Sport != 0) || udp && (seen[a.Sport] || a.Sport >= 32768 || a.Src == "" && a.From == "cli") {
				t.Fatalf("%s: source port %d", a.Name, a.Sport)
			}
			seen[a.Sport] = true
		}
	}
	if slices.ContainsFunc(p.asks, func(a m14nAsk) bool { return a.Sport != 0 }) {
		t.Error("the ports stay with the connections")
	}
}

func TestM14nUnitFacts(t *testing.T) {
	facts, err := m14nFacts(`[{"Name":"bridge","Id":"a1","Driver":"bridge","Options":{"com.docker.network.bridge.name":"docker0"}},
		{"Name":"v6net","Id":"0123456789abcdef","Driver":"bridge","Options":{}},{"Name":"host","Id":"a2","Driver":"host","Options":{}}]`,
		`[{"Name":"/web","Id":"c1","NetworkSettings":{"Ports":{"80/tcp":[{"HostIp":"0.0.0.0","HostPort":"8080"},{"HostIp":"::","HostPort":"8080"}],"53/udp":null,"81/tcp":[{"HostIp":"::","HostPort":""}]},
		"Networks":{"bridge":{"IPAddress":"172.17.0.2"}}}},
		{"Name":"/six","Id":"c2","NetworkSettings":{"Ports":{},"Networks":{"v6net":{"IPAddress":"172.18.0.2","GlobalIPv6Address":"fd00:dead::2"}}}}]`)
	if err != nil {
		t.Fatal(err)
	}
	gate := string(dockerfw.RenderGate(dockerfw.Realize(m14nRules(), facts, m14nExemptions()).Block, nil, true))
	if want := "ip daddr 172.17.0.2 tcp dport 80 ct original proto-dst 8080 jump dp-b-76d26265fc2a\n"; !strings.Contains(gate, want) {
		t.Errorf("the gate lacks %q:\n%s", want, gate)
	}
	for _, tt := range []struct {
		ask     m14nAsk
		in, src string
	}{
		{m14nAsk{From: "web", Dst: "203.0.113.2"}, "docker0", "172.17.0.2"},
		{m14nAsk{From: "six", Dst: "2001:db8:1::2"}, "br-0123456789ab", "fd00:dead::2"},
		{m14nAsk{From: "lan", Dst: "203.0.113.2"}, "br-lan", "10.8.0.2"},
		{m14nAsk{From: "cli", In: "ext0", Src: "10.9.9.9", Dst: "203.0.113.1"}, "ext0", "10.9.9.9"},
	} {
		if err := tt.ask.locate(facts); err != nil || tt.ask.In != tt.in || tt.ask.Src != tt.src {
			t.Errorf("from %s: %q at %q (%v), want %q at %q", tt.ask.From, tt.ask.Src, tt.ask.In, err, tt.src, tt.in)
		}
	}
	if err := (&m14nAsk{From: "web", Dst: "2001:db8:1::2"}).locate(facts); err == nil {
		t.Error("a container without IPv6 has an IPv6 address")
	}
	if _, err := m14nFacts(`[]`, `[{"Name":"/web","NetworkSettings":{"Ports":{"80/tcp":[{"HostIp":"","HostPort":"8080"}]}}}]`); err == nil {
		t.Error("a published port without an address was read")
	}
}

func TestM14nUnitGate(t *testing.T) {
	b, err := os.ReadFile(m14nTestdata + "/gate/marks.nft")
	if err != nil {
		t.Fatal(err)
	}
	gate := string(b)
	if head := m14nHead(gate); strings.Count(head, "\n") != 4 || !strings.HasSuffix(head, "\ndelete table inet darkpanel_docker\n") {
		t.Errorf("the lines that remove the table are %q", head)
	}
	listed := m14nListed(gate)
	if !strings.HasPrefix(listed, "table inet darkpanel_docker {\n\tchain gate {\n") || !strings.Contains(listed, " meta l4proto udp ct ") || strings.Contains(listed, " l4proto 6 ") {
		t.Errorf("nft lists the gate as\n%s", listed)
	}
	if got := m14nDifference("a\nb\n", "a\nc\n"); got != `line 2 reads "c", was written "b"` {
		t.Errorf("the difference is %q", got)
	}
	for times, ok := range map[string]bool{"5\n7\n9\n11\n": true, "5\n5\n5\n5": true, "5\n7\n12\n11": false, "9\n7\n12\n13": false, "5\n0\n0\n11": false, "0\n0\n0\n0": false, "5\n7": false, "": false} {
		if err := m14nOrder(times); (err == nil) != ok {
			t.Errorf("the order of %q: %v", times, err)
		}
	}
}
