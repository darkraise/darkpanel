package guard

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// wgHost sends by its table as the kernel does, a packet with a mark that marked
// knows or from an address that from knows by the table there, and reads its
// WireGuard interfaces.
type wgHost struct {
	*gHost
	marked     map[uint32][]netstat.Route
	from       map[netip.Addr][]netstat.Route
	tunnels    []wg.Device
	unread     error // why the peers cannot be read
	controller bool  // darkpanel-controller.service runs here
}

func (h *wgHost) WireGuards() ([]wg.Device, error) {
	if h.unread != nil {
		return nil, h.unread
	}
	return h.tunnels, nil
}

func (h *wgHost) RouteGet(q netstat.RouteQuery) (netstat.Route, error) {
	table := h.table
	if t, ok := h.marked[q.Mark]; ok {
		table = t
	} else if t, ok := h.from[q.Src]; ok {
		table = t
	}
	for _, i := range h.ifaces {
		for _, p := range i.Addrs {
			if p.Addr() == q.Dst {
				return netstat.Route{Type: "local", OutIface: "lo", PrefSrc: q.Dst}, nil
			}
		}
	}
	best := netstat.Route{}
	for _, rt := range table {
		if rt.Dst.Contains(q.Dst) && (best.Type == "" || rt.Dst.Bits() > best.Dst.Bits()) {
			best = rt
		}
	}
	if best.Type == "" {
		return netstat.Route{}, netstat.ErrNoRoute
	}
	for _, i := range h.ifaces {
		if i.Name == best.OutIface {
			best.PrefSrc = i.Addrs[0].Addr()
		}
	}
	return best, nil
}

func wgRoute(dst, iface string) netstat.Route {
	return netstat.Route{Type: "unicast", Table: 254, Dst: netip.MustParsePrefix(dst), OutIface: iface}
}

func wgPeer(n byte, endpoint string, allowed ...string) wg.Peer {
	p := wg.Peer{PublicKey: wg.Key{n}, Endpoint: netip.MustParseAddrPort(endpoint)}
	for _, a := range allowed {
		p.Allowed = append(p.Allowed, netip.MustParsePrefix(a))
	}
	return p
}

// wgOffice is a host with eth0, 192.0.2.1, and the interface wg-office of a
// network with the host 10.83.7.2 and the device 10.83.7.130.
func wgOffice(sockets ...netstat.Socket) *wgHost {
	const tcp, listen = netstat.ProtoTCP, netstat.StateListen
	return &wgHost{
		gHost: &gHost{
			ifaces: []netstat.Interface{
				gIfaces()[0],
				{Index: 2, Name: "eth0", Up: true, Running: true, Addrs: []netip.Prefix{netip.MustParsePrefix("192.0.2.1/24")}},
				{Index: 5, Name: "wg-office", Up: true, Running: true, Addrs: []netip.Prefix{netip.MustParsePrefix("10.83.7.1/24")}},
			},
			table:   []netstat.Route{wgRoute("0.0.0.0/0", "eth0"), wgRoute("192.0.2.0/24", "eth0"), wgRoute("10.83.7.0/24", "wg-office")},
			pid:     99,
			sockets: append([]netstat.Socket{flSock(tcp, listen, "0.0.0.0:22", "", "sshd", 10)}, sockets...),
		},
		tunnels: []wg.Device{{Name: "wg-office", Port: 51820, Up: true, Addresses: []netip.Prefix{netip.MustParsePrefix("10.83.7.1/24")},
			Peers: []wg.Peer{wgPeer(2, "198.51.100.2:51820", "10.83.7.2/32"), wgPeer(3, "198.51.100.130:40000", "10.83.7.130/32")}}},
	}
}

// wgBusy has two addresses beside those of wgOffice: that of Tailscale, where a
// controller always listens, and that of the network lab with the host 10.84.1.2.
func wgBusy(sockets ...netstat.Socket) *wgHost {
	h := wgOffice(sockets...)
	h.ifaces = append(h.ifaces,
		netstat.Interface{Index: 6, Name: "tailscale0", Up: true, Running: true, Addrs: []netip.Prefix{netip.MustParsePrefix("100.101.1.1/32")}},
		netstat.Interface{Index: 7, Name: "wg-lab", Up: true, Running: true, Addrs: []netip.Prefix{netip.MustParsePrefix("10.84.1.1/24")}})
	h.table = append(h.table, wgRoute("100.64.0.0/10", "tailscale0"), wgRoute("10.84.1.0/24", "wg-lab"))
	h.tunnels = append(h.tunnels, wg.Device{Name: "wg-lab", Port: 51821, Up: true, Addresses: []netip.Prefix{netip.MustParsePrefix("10.84.1.1/24")},
		Peers: []wg.Peer{wgPeer(9, "198.51.100.3:51821", "10.84.1.2/32")}})
	return h.wgMark(0x80000, h.table...)
}

// wgSite makes wg0, 10.8.0.1, the interface to a peer with the allowed prefix.
func wgSite(allowed string, sockets ...netstat.Socket) *wgHost {
	h := wgOffice(sockets...)
	h.ifaces[2] = netstat.Interface{Index: 5, Name: "wg0", Up: true, Running: true, Addrs: []netip.Prefix{netip.MustParsePrefix("10.8.0.1/24")}}
	h.table = append(h.table[:2:2], wgRoute("10.8.0.0/24", "wg0"), wgRoute(allowed, "wg0"))
	if allowed == "0.0.0.0/0" {
		h.table = h.table[1:]
	}
	h.tunnels = []wg.Device{{Name: "wg0", Port: 51820, Mark: 51820, Up: true, Addresses: []netip.Prefix{netip.MustParsePrefix("10.8.0.1/24")},
		Peers: []wg.Peer{wgPeer(4, "198.51.100.2:51820", allowed)}}}
	return h
}

// wgMark is a policy rule that sends packets with mark by table.
func (h *wgHost) wgMark(mark uint32, table ...netstat.Route) *wgHost {
	h.rules = append(h.rules, netstat.Rule{Family: netstat.IPv4, Priority: 100, Table: 200, Mark: true, FwMark: mark})
	h.marked = map[uint32][]netstat.Route{mark: table}
	return h
}

func wgSSH(local, remote string) netstat.Socket {
	return flSock(netstat.ProtoTCP, netstat.StateEstablished, local, remote, "sshd-session", 11)
}

func wgListen(at string) netstat.Socket {
	return flSock(netstat.ProtoTCP, netstat.StateListen, at, "", "darkpanel-contr", 4242)
}

// wgCheck runs the guard with the real evaluator on a change of the incoming
// rules from before, nil for a state that was not read, to after. Both drop
// what no rule accepts.
func wgCheck(t *testing.T, h *wgHost, plan *core.GuardContext, before, after []string) core.Guard {
	t.Helper()
	text := func(rules []string) string {
		return strings.Replace(v1r21Table(rules...), ":INPUT ACCEPT", ":INPUT DROP", 1)
	}
	env, files, _ := gEnv()
	files.sysctl["net/ipv4/conf/all/rp_filter"] = "2"
	for _, i := range h.ifaces {
		files.sysctl["net/ipv4/conf/"+i.Name+"/rp_filter"] = "0"
	}
	env.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	if h.controller {
		ckRunning(env)
	}
	in := Input{Plan: plan, Eval: eval.Evaluate}
	if before != nil {
		st := v1r21State(t, text(before), v1r21Table())
		in.Before = &st
	}
	g, _, err := Checker{Host: h}.Check(context.Background(), env, v1r21State(t, text(after), v1r21Table()), in)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// wgAgents is a guard context of a controller that listens at each of the
// addresses at, with agents at peers and a panel client.
func wgAgents(at []string, client string, peers ...string) *core.GuardContext {
	gc := &core.GuardContext{Complete: true}
	for _, a := range at {
		gc.AgentListen = append(gc.AgentListen, netip.MustParseAddrPort(a+":7443"))
		gc.PanelListen = append(gc.PanelListen, netip.MustParseAddrPort(a+":443"))
	}
	for _, p := range peers {
		gc.AgentPeers = append(gc.AgentPeers, netip.MustParseAddr(p))
	}
	if client != "" {
		gc.Client = &core.Peer{Addr: netip.MustParseAddr(client), Port: 51000}
	}
	return gc
}

func wgWant(t *testing.T, what string, g core.Guard, refusal string) {
	t.Helper()
	switch {
	case refusal == "" && !g.OK:
		t.Errorf("%s: guard = %+v, want it to pass", what, g)
	case refusal != "" && (g.OK || !strings.Contains(g.Message, refusal)):
		t.Errorf("%s: guard = %+v, want a refusal with %q", what, g, refusal)
	}
}

// TestWireGuardInterface: an interface that is up makes the guard refuse no
// change that it would not refuse without it. It does where the peers cannot be
// read, so each case is one that needs them.
func TestWireGuardInterface(t *testing.T) {
	const (
		eth0   = "-A INPUT -i eth0 -p tcp -m tcp --dport 22 -j ACCEPT"
		office = "-A INPUT -i wg-office -p tcp -m tcp --dport 22 -j ACCEPT"
		public = "-A INPUT -d 192.0.2.1/32 -p tcp -m tcp --dport 7443 -j ACCEPT"
	)
	agents := wgOffice(wgListen("192.0.2.1:7443"), wgListen("10.83.7.1:7443"))
	agents.controller = true
	tunnel := wgSSH("10.83.7.1:22", "10.83.7.2:50000")
	tailscale := wgOffice(tunnel)
	tailscale.wgMark(0x80000, tailscale.table...)
	for _, tt := range []struct {
		name string
		h    *wgHost
		plan *core.GuardContext
		rule string
	}{
		{"an SSH rule bound to eth0", wgOffice(wgSSH("192.0.2.1:22", "203.0.113.7:50000")), nil, eth0},
		{"an SSH session through the tunnel, allowed there only", wgOffice(tunnel), nil, office},
		{"the same beside Tailscale's policy rules", tailscale, nil, office},
		{"the agent port open at the public address only", agents, wgAgents([]string{"192.0.2.1", "10.83.7.1"}, "", "198.51.100.7"), public},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rules := []string{tt.rule}
			wgWant(t, "another rule changes", wgCheck(t, tt.h, tt.plan, rules, rules), "")
			wgWant(t, "the rule goes", wgCheck(t, tt.h, tt.plan, rules, nil), "the change would cut ")
			tt.h.unread = errors.New("no such device")
			wgWant(t, "the peers cannot be read", wgCheck(t, tt.h, tt.plan, rules, rules), "the change would cut ")
		})
	}
}

// TestWireGuardAsToday: what a tunnel does not carry for certain is checked
// wherever it may come in.
func TestWireGuardAsToday(t *testing.T) {
	ssh := wgSSH("192.0.2.1:22", "203.0.113.7:50000")
	eth0, both := wgRoute("0.0.0.0/0", "eth0"), []string{"192.0.2.1", "10.8.0.1"}
	agent, exit, half := wgSite("203.0.113.0/24").wgMark(1, eth0), wgSite("0.0.0.0/0"), wgSite("128.0.0.0/1")
	linked := wgSite("203.0.113.0/24", wgListen("192.0.2.1:7443"), wgListen("10.8.0.1:7443"),
		flSock(netstat.ProtoTCP, netstat.StateEstablished, "192.0.2.1:7443", "203.0.113.7:50000", "darkpanel-contr", 4242))
	agent.controller, exit.controller, half.controller, linked.controller = true, true, true, true
	half.rules = []netstat.Rule{{Family: netstat.IPv4, Priority: 100, Table: 200, Src: netip.MustParsePrefix("192.0.2.1/32")}}
	half.from = map[netip.Addr][]netstat.Route{netip.MustParseAddr("192.0.2.1"): {eth0}}
	byRoute := wgOffice(wgSSH("203.0.113.65:22", "198.51.100.9:50000"))
	byRoute.table = append(byRoute.table, netstat.Route{Type: "local", Table: 255, Dst: netip.MustParsePrefix("203.0.113.64/28"), OutIface: "lo"})
	for _, tt := range []struct {
		name    string
		h       *wgHost
		plan    *core.GuardContext
		port    string
		refusal string
	}{
		{"all addresses through the tunnel, answers kept on eth0 by a mark", wgSite("0.0.0.0/0", ssh).wgMark(1, eth0), nil, "22",
			"ssh from 203.0.113.7 to 192.0.2.1:22 on eth0: drop"},
		{"a site's public range through the tunnel", wgSite("203.0.113.0/24", ssh), nil, "22",
			"ssh from 203.0.113.7 to 192.0.2.1:22 on eth0: drop"},
		{"an agent in a site's range, answers kept on eth0 by a mark", agent, wgAgents(both, "", "203.0.113.7"), "7443",
			"agent link from 203.0.113.7 to 192.0.2.1:7443 on eth0: drop"},
		{"an agent, all addresses through the tunnel", exit, wgAgents(both, "", "203.0.113.7"), "7443",
			"agent link from 203.0.113.7 to 192.0.2.1:7443 on eth0: drop"},
		{"an agent, half of all addresses through the tunnel, eth0's own answers kept there", half, wgAgents(both, "", "203.0.113.7"), "7443",
			"agent link from 203.0.113.7 to 192.0.2.1:7443 on eth0: drop"},
		{"the connection of an agent in a site's range to the public address", linked, wgAgents(both, "", "203.0.113.7"), "7443",
			"agent link from 203.0.113.7 to 192.0.2.1:7443 on eth0: drop"},
		{"an address that only a local route holds", byRoute, nil, "22",
			"203.0.113.65 is not an address of this host"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rule := "-A INPUT -p tcp -m tcp --dport " + tt.port + " -j ACCEPT"
			onTunnel := "-A INPUT -i wg0 -p tcp -m tcp --dport " + tt.port + " -j ACCEPT"
			wgWant(t, "the port closes but for the tunnel", wgCheck(t, tt.h, tt.plan, []string{rule}, []string{onTunnel}), tt.refusal)
		})
	}
}

// TestWireGuardListeners: a listener of the controller concerns only who can come
// to it. The port is open to the internet at the public address, and in the
// tunnels.
func TestWireGuardListeners(t *testing.T) {
	at := []string{"192.0.2.1", "10.83.7.1", "10.84.1.1", "100.101.1.1"}
	h := wgBusy()
	for _, a := range at {
		h.sockets = append(h.sockets, wgListen(a+":7443"))
	}
	h.controller = true
	const all, public = "-A INPUT -p tcp -m tcp --dport 7443 -j ACCEPT", "-A INPUT -d 192.0.2.1/32 -p tcp -m tcp --dport 7443 -j ACCEPT"
	inside := []string{"-A INPUT -i wg-office -j ACCEPT", "-A INPUT -i wg-lab -j ACCEPT", "-A INPUT -i tailscale0 -j ACCEPT"}
	rules := append(inside, public)
	agents := wgAgents(at[:3], "", "198.51.100.7", "10.83.7.2", "10.84.1.2")
	wgWant(t, "agents from everywhere", wgCheck(t, h, agents, rules, rules), "")
	wgWant(t, "the public address closes", wgCheck(t, h, agents, rules, inside), "agent link from 198.51.100.7 to 192.0.2.1:7443 on eth0: drop")
	wgWant(t, "a network closes", wgCheck(t, h, agents, rules, rules[1:]), "agent link from 10.83.7.2 to 10.83.7.1:7443 on wg-office: drop")
	tailnet := wgAgents(at, "", "100.101.1.9")
	wgWant(t, "an agent of the tailnet", wgCheck(t, h, tailnet, rules, rules), "")

	h.sockets = h.sockets[:len(h.sockets)-1] // without the one of Tailscale, where strangers count as they did
	wgWant(t, "the addresses of the tunnels close to strangers", wgCheck(t, h, nil, append(inside, all), rules), "")
}

func TestDeadSessions(t *testing.T) {
	for _, tt := range []struct {
		name    string
		session netstat.Socket
		refusal string
	}{
		{"from an address no peer may use any more", wgSSH("10.83.7.1:22", "10.83.7.9:50000"), ""},
		{"to an address the host no longer has", wgSSH("10.83.9.1:22", "10.83.9.2:50000"), ""},
		{"from the address of a peer", wgSSH("10.83.7.1:22", "10.83.7.2:50000"), "ssh from 10.83.7.2 to 10.83.7.1:22 on wg-office: drop"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wgWant(t, "nothing is allowed", wgCheck(t, wgOffice(tt.session), nil, nil, nil), tt.refusal)
		})
	}
}

// TestWireGuardFlow: a session needs the port of the tunnel below it and the
// rule that lets it in.
func TestWireGuardFlow(t *testing.T) {
	const (
		port  = "-A INPUT -p udp -m udp --dport 51820 -j ACCEPT"
		hosts = "-A INPUT -i wg-office -s 10.83.7.0/24 -j ACCEPT"
	)
	here := func() *wgHost {
		h := wgBusy()
		h.controller = true
		return h
	}
	at := []string{"192.0.2.1", "10.83.7.1", "10.84.1.1", "100.101.1.1"}
	for _, tt := range []struct {
		name string
		h    *wgHost
		plan *core.GuardContext
		in   string // what goes without the rule that lets the session in, "" when it leaves
		peer string
	}{
		{"this host's agent", wgOffice(flSock(netstat.ProtoTCP, netstat.StateEstablished, "10.83.7.1:40100", "10.83.7.2:7443", "darkpanel-agent", 99)),
			nil, "", "198.51.100.2"},
		{"another host's agent", here(), wgAgents(at, "", "10.83.7.2"), "agent link from 10.83.7.2 to 10.83.7.1:7443 on wg-office: drop", "198.51.100.2"},
		{"an SSH session", wgOffice(wgSSH("10.83.7.1:22", "10.83.7.2:50000")), nil, "ssh from 10.83.7.2 to 10.83.7.1:22 on wg-office: drop", "198.51.100.2"},
		{"the panel's client", here(), wgAgents(at, "10.83.7.130"), "panel from 10.83.7.130 to 10.83.7.1:443 on wg-office: drop", "198.51.100.130"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			both := []string{port, hosts}
			wgWant(t, "nothing goes", wgCheck(t, tt.h, tt.plan, both, both), "")
			wgWant(t, "the port goes", wgCheck(t, tt.h, tt.plan, both, []string{hosts}),
				"wireguard wg-office udp from "+tt.peer+" to 192.0.2.1:51820 on eth0: drop")
			wgWant(t, "the session's rule goes", wgCheck(t, tt.h, tt.plan, both, []string{port}), tt.in)
			wgWant(t, "the port was closed", wgCheck(t, tt.h, tt.plan, []string{hosts}, []string{hosts}), "")
			wgWant(t, "no state before", wgCheck(t, tt.h, tt.plan, nil, []string{hosts}), "")
		})
	}

	// Everything of this host but the tunnel's own packets leaves through wg0.
	link := flSock(netstat.ProtoTCP, netstat.StateEstablished, "10.8.0.1:40100", "203.0.113.9:7443", "darkpanel-agent", 99)
	h := wgSite("0.0.0.0/0", link).wgMark(51820, wgRoute("0.0.0.0/0", "eth0"))
	in, out := "-A OUTPUT -o wg0 -j ACCEPT", "-A OUTPUT -d 198.51.100.2/32 -o eth0 -p udp -m udp --dport 51820 -j ACCEPT"
	wgWant(t, "the way of the tunnel's packets goes", wgCheck(t, h, nil, []string{in, out, "-A OUTPUT -j DROP"}, []string{in, "-A OUTPUT -j DROP"}),
		"wireguard wg0 udp from 192.0.2.1 to 198.51.100.2:51820 out eth0: drop")
}
