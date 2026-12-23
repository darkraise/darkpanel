package guard

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// Input is what a guard check protects besides the host's live facts.
type Input struct {
	Plan    *core.GuardContext // the plan input's guard (nil for break-glass and system plans)
	Refresh *core.GuardContext // env.Call.GuardRefresh at apply; nil at plan
	Retired []string           // env.Call.Retired
	Before  *fwstate.Loaded    // the loaded state the change starts from; nil when there is none, and then a flow from any internet address must pass in every cell
	Compare string             // "", CompareClosed or CompareSame: which flows Before excuses
	Eval    func(rs *netfilter.Ruleset, p fwstate.Packet, route fwstate.Router) fwstate.Result
}

// What Before excuses, beside a flow from any internet address and the others
// that are compared with it always.
const (
	CompareClosed = "closed" // every flow that it drops or rejects
	CompareSame   = "same"   // these, and every flow whose walk ends as it did
)

// panelBridge is the Docker bridge of the panel network (spec 8).
const panelBridge = "dp-panel"

// unknownPort is the source port of a connection that does not exist yet:
// the evaluator treats a source-port match against it as undecidable.
const unknownPort uint16 = 0

// sshComms are the process names that hold an OpenSSH session's socket:
// OpenSSH before 9.8 keeps it in sshd, later releases in sshd-session, and
// 10.0 authenticates in sshd-auth.
var sshComms = []string{"sshd", "sshd-session", "sshd-auth"}

// tailscaled is the process name of the Tailscale daemon.
const tailscaled = "tailscaled"

// tailscaleMark is the bypass mark tailscaled puts on its own sockets, so
// policy routing sends its traffic around the tailnet's routes.
const tailscaleMark uint32 = 0x80000

// wildEnd names the end of a flow's packet that stands for every public
// address of its family.
type wildEnd int

const (
	wildNone wildEnd = iota
	wildSrc
	wildDst
)

// flow is one protected flow before routing: pkt has no in- or
// out-interface yet unless the flow fixes its in-interface. A flow with a
// non-empty unknown is not evaluated and fails with that reason. The wild
// end of pkt holds its family's unspecified address until a cell of the
// internet is chosen for it.
type flow struct {
	label      string
	pkt        fwstate.Packet
	wild       wildEnd
	span       string       // "<From>-<To>" of the cell this copy of the flow is checked in
	standIn    bool         // a missing route skips it rather than failing: a wild destination with no route of its family, or a wild source in a cell of a route without a path that no reply reaches, has nothing to protect
	blackhole  bool         // the cell lies in a blackhole route, whose lookup the kernel answers with EINVAL
	pathless   bool         // no routing table has a path to the cell, so no policy rule can route a reply there
	fwdReplies []netip.Addr // the DNAT targets that answer this flow; their replies are routed with those sources, arriving on panelBridge
	unicast    bool         // the wild end ranges over the whole unicast space, private and special-purpose ranges included, rather than the internet's
	compared   bool         // compared with the before-state as a wild-source flow is: a flow the rules already cut does not refuse a change
	session    bool         // a connection that a socket of this host holds; it protects nothing once it is dead
	client     bool         // a client of the controller at one of its listeners, of which it uses one that nobody names
	unknown    string
}

// flowSet collects flows in order without duplicates. Two flows with the
// same packet, wild end and source space are one flow, whichever label came
// first, and a session when one of them is. It keeps every forwarded reply, as
// checking every reply only skips fewer cells.
type flowSet struct {
	flows []flow
	seen  map[flowKey]int // the index of the kept flow
}

type flowKey struct {
	pkt            fwstate.Packet
	wild           wildEnd
	unicast        bool
	compared       bool
	label, unknown string // set only for a flow that is not evaluated
}

func (s *flowSet) add(f flow) {
	k := flowKey{pkt: f.pkt, wild: f.wild, unicast: f.unicast, compared: f.compared}
	if f.unknown != "" {
		k = flowKey{label: f.label, unknown: f.unknown}
	}
	if i, ok := s.seen[k]; ok {
		s.flows[i].session = s.flows[i].session || f.session
		for _, a := range f.fwdReplies {
			if !slices.Contains(s.flows[i].fwdReplies, a) {
				s.flows[i].fwdReplies = append(s.flows[i].fwdReplies, a)
			}
		}
		return
	}
	s.seen[k] = len(s.flows)
	s.flows = append(s.flows, f)
}

// buildFlows returns every protected flow of spec 2.3 for in and f, in the
// spec's order, with Plan and Refresh merged.
func buildFlows(in Input, f facts) []flow {
	s := &flowSet{seen: map[flowKey]int{}}
	local := localAddrs(f.ifaces)
	var ctxs []*core.GuardContext
	for _, g := range []*core.GuardContext{in.Plan, in.Refresh} {
		if g != nil {
			ctxs = append(ctxs, g)
			if !g.Complete {
				s.add(flow{label: "controller topology", unknown: "the controller's topology is incomplete"})
			}
		}
	}
	sshFlows(s, f, local)
	if f.controller != 0 || listensHere(ctxs, local) {
		panelFlows(s, ctxs, local)
		viaFlows(s, ctxs, in.Retired, local)
		relayFlows(s, ctxs, in.Retired, f)
		agentLinkFlows(s, ctxs, local)
	}
	controllerSessionFlows(s, f, local)
	controllerListenFlows(s, f, local)
	agentOutboundFlows(s, f, local)
	tailscaleFlows(s, f)
	return s.flows
}

// localAddrs are the addresses of every interface of the host.
func localAddrs(ifaces []netstat.Interface) map[netip.Addr]bool {
	out := map[netip.Addr]bool{}
	for _, i := range ifaces {
		for _, p := range i.Addrs {
			out[p.Addr().Unmap()] = true
		}
	}
	return out
}

// fromHere reports whether a packet from a reaches this host only through
// the loopback interface, which no flow is checked on.
func fromHere(a netip.Addr, local map[netip.Addr]bool) bool {
	a = a.Unmap()
	return a.IsLoopback() || local[a]
}

// listensHere reports whether a guard context names a listener on one of
// this host's addresses, so the controller runs here. Loopback tells
// nothing: every controller listens there, and every host has it.
func listensHere(ctxs []*core.GuardContext, local map[netip.Addr]bool) bool {
	for _, g := range ctxs {
		for _, l := range slices.Concat(g.PanelListen, g.AgentListen) {
			if a := l.Addr().Unmap(); local[a] && !a.IsLoopback() {
				return true
			}
		}
	}
	return false
}

// newPacket is a new TCP or UDP connection from src to dst on path.
func newPacket(path string, src netip.Addr, sport uint16, dst netip.Addr, dport uint16, proto string) fwstate.Packet {
	src, dst = src.Unmap(), dst.Unmap()
	fam := fwstate.V6
	if src.Is4() {
		fam = fwstate.V4
	}
	return fwstate.Packet{Family: fam, Path: path, Src: src, SrcPort: sport, Dst: dst, DstPort: dport, Proto: proto, CtState: "NEW"}
}

// listenFor is the destination a client at src reaches a listener on l
// through, or false when the listener does not take src's family, is an
// address of another host, or is a loopback address src is not on: the
// kernel drops a loopback destination arriving on any other interface. An
// unspecified IPv6 listener is dual-stack, as Go's listeners are; the
// unspecified destination stays for routing to resolve.
func listenFor(src, l netip.Addr, local map[netip.Addr]bool) (netip.Addr, bool) {
	src, l = src.Unmap(), l.Unmap()
	switch {
	case !l.IsUnspecified() && !local[l], l.IsLoopback() && !src.IsLoopback():
		return netip.Addr{}, false
	case l.IsUnspecified() && l.Is6() && src.Is4():
		return netip.IPv4Unspecified(), true
	case l.Is4() == src.Is4():
		return l, true
	}
	return netip.Addr{}, false
}

// heldBy reports whether a process named one of comms, or with pid, holds s.
// Any local user can set a process's comm, so a name match only ever adds
// a protected flow: a forged "sshd" can make a change fail the
// overridable guard, never let a lockout through.
func heldBy(s netstat.Socket, pid int, comms ...string) bool {
	for _, p := range s.Processes {
		if (pid != 0 && p.PID == pid) || slices.Contains(comms, p.Comm) {
			return true
		}
	}
	return false
}

// inbound reports whether the established TCP socket s was accepted on a
// listening socket of this host, whichever process holds that listener
// (systemd holds sshd's under socket activation).
func inbound(socks []netstat.Socket, s netstat.Socket) bool {
	for _, l := range socks {
		if l.Proto == netstat.ProtoTCP && l.State == netstat.StateListen && l.Local.Port() == s.Local.Port() &&
			(l.Local.Addr().IsUnspecified() || l.Local.Addr().Unmap() == s.Local.Addr().Unmap()) {
			return true
		}
	}
	return false
}

// established lists the established TCP sockets of the table.
func established(socks []netstat.Socket) []netstat.Socket {
	var out []netstat.Socket
	for _, s := range socks {
		if s.Proto == netstat.ProtoTCP && s.State == netstat.StateEstablished {
			out = append(out, s)
		}
	}
	return out
}

// sshFlows is flow 1: a new connection from each SSH session's peer to its
// local address and port.
func sshFlows(s *flowSet, f facts, local map[netip.Addr]bool) {
	for _, so := range established(f.sockets) {
		if !heldBy(so, 0, sshComms...) || !inbound(f.sockets, so) || fromHere(so.Remote.Addr(), local) {
			continue
		}
		s.add(flow{label: "ssh", session: true, pkt: newPacket("input", so.Remote.Addr(), unknownPort, so.Local.Addr(), so.Local.Port(), "tcp")})
	}
}

// panelFlows is flow 2: each client that reached the controller directly,
// to every panel listener.
func panelFlows(s *flowSet, ctxs []*core.GuardContext, local map[netip.Addr]bool) {
	var listen []netip.AddrPort
	for _, g := range ctxs {
		listen = append(listen, g.PanelListen...)
	}
	for _, g := range ctxs {
		if g.Via != nil || g.Client == nil || !g.Client.Addr.IsValid() || fromHere(g.Client.Addr, local) {
			continue
		}
		for _, l := range listen {
			if dst, ok := listenFor(g.Client.Addr, l.Addr(), local); ok {
				s.add(flow{label: "panel", client: true, pkt: newPacket("input", g.Client.Addr, unknownPort, dst, l.Port(), "tcp")})
			}
		}
	}
}

// viaFlows is flow 3: the exposure a request came through, unless a
// composite has retired it. A public address that is not one of this
// host's arrives through upstream address translation (a cloud's 1:1 NAT),
// so its packets reach the host's own address and the destination is left
// unspecified for routing to resolve. For NPM, the concrete client of the
// request is also checked against each public binding of its family, since
// the internet cells leave out private and special-purpose sources.
func viaFlows(s *flowSet, ctxs []*core.GuardContext, retired []string, local map[netip.Addr]bool) {
	for _, g := range ctxs {
		v := g.Via
		if v == nil || slices.Contains(retired, v.ExposureID) {
			continue
		}
		label := "exposure " + v.ExposureID
		if !v.ProxyAddr.IsValid() || !v.ListenerAddr.IsValid() {
			s.add(flow{label: label, unknown: "the exposure has no proxy or listener address"})
			continue
		}
		proxy := newPacket("input", v.ProxyAddr, unknownPort, v.ListenerAddr.Addr(), v.ListenerAddr.Port(), "tcp")
		proxy.InIface = panelBridge
		s.add(flow{label: label + " proxy", pkt: proxy})
		switch v.Kind {
		case core.ProxyKindNPM:
			if len(v.Public) == 0 {
				s.add(flow{label: label + " public", unknown: "the exposure has no public bindings"})
			}
			for _, pub := range v.Public {
				npmPublicFlows(s, label+" public", false, v, pub, local)
			}
			npmClientFlows(s, label, g.Client, v, local)
		case core.ProxyKindTunnel:
			for _, out := range []struct {
				proto string
				port  uint16
			}{{"udp", 7844}, {"tcp", 7844}, {"tcp", 443}} {
				p := newPacket("forward", v.ProxyAddr, unknownPort, anyAddr(v.ProxyAddr), out.port, out.proto)
				p.InIface = panelBridge
				s.add(flow{label: label + " tunnel", pkt: p, wild: wildDst, standIn: true})
			}
		default:
			s.add(flow{label: label, unknown: "the exposure kind " + v.Kind + " is not npm or tunnel"})
		}
	}
}

// relayFlows is the leg of an NPM exposure's IPv6 visitors from Docker's
// userland proxy to NPM's container. NPM's networks are IPv4 only, so
// docker-proxy accepts an IPv6 visitor on the host's socket and opens a new
// connection to the container's IPv4 address, which leaves on the host's
// output path. The target is read from the holder's command line. The flow
// is compared with the before-state, so a relay the rules already cut does
// not refuse an unrelated change.
func relayFlows(s *flowSet, ctxs []*core.GuardContext, retired []string, f facts) {
	for _, g := range ctxs {
		v := g.Via
		if v == nil || v.Kind != core.ProxyKindNPM || slices.Contains(retired, v.ExposureID) {
			continue
		}
		label := "exposure " + v.ExposureID + " IPv6 relay"
		for _, pub := range v.Public {
			if a := pub.Addr(); !a.Is6() || a.Is4In6() {
				continue
			}
			if so, ok := relayListener(f.sockets, pub); ok {
				relayFlow(s, label, so, f.cmdlines)
			}
		}
	}
}

// relayListener is the listening TCP socket that serves pub: on its port, at
// [::] or at pub's own address.
func relayListener(socks []netstat.Socket, pub netip.AddrPort) (netstat.Socket, bool) {
	for _, so := range socks {
		if so.Proto == netstat.ProtoTCP && so.State == netstat.StateListen && so.Local.Port() == pub.Port() &&
			(so.Local.Addr() == netip.IPv6Unspecified() || so.Local.Addr() == pub.Addr()) {
			return so, true
		}
	}
	return netstat.Socket{}, false
}

// errNoCmdline stands for a command line the host cannot read at all.
var errNoCmdline = errors.New("the host cannot read command lines")

// relayFlow adds the relay of the first docker-proxy that holds so. An IPv6
// target needs no relay over IPv4, so it gives no flow.
func relayFlow(s *flowSet, label string, so netstat.Socket, cmdlines map[int]cmdline) {
	var comms []string
	for _, p := range so.Processes {
		if p.Comm != dockerProxy {
			comms = append(comms, p.Comm)
			continue
		}
		c, ok := cmdlines[p.PID]
		if !ok {
			c.err = errNoCmdline
		}
		if c.err != nil {
			s.add(flow{label: label, unknown: fmt.Sprintf("the command line of docker-proxy (pid %d) cannot be read: %v", p.PID, c.err)})
			return
		}
		target, ok := relayTarget(c.args)
		switch {
		case !ok:
			s.add(flow{label: label, unknown: fmt.Sprintf("docker-proxy (pid %d) names no container address and port", p.PID)})
		case target.Addr().Is4():
			s.add(flow{label: label + " to " + target.String(), compared: true,
				pkt: newPacket("output", netip.IPv4Unspecified(), unknownPort, target.Addr(), target.Port(), "tcp")})
		}
		return
	}
	holder := "no process the agent can see"
	if len(comms) > 0 {
		holder = strings.Join(comms, ", ")
	}
	s.add(flow{label: label, unknown: fmt.Sprintf("the listener on %s is held by %s, not docker-proxy", so.Local, holder)})
}

// relayTarget reads the container address and port of a docker-proxy
// command line.
func relayTarget(args []string) (netip.AddrPort, bool) {
	var addr, port string
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "-container-ip":
			addr = args[i+1]
		case "-container-port":
			port = args[i+1]
		}
	}
	a, err := netip.ParseAddr(addr)
	if err != nil {
		return netip.AddrPort{}, false
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil || p == 0 {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(a.Unmap(), uint16(p)), true
}

// npmPublicFlows adds the flows of one public binding of an NPM exposure,
// with label, their wild source over the unicast space when unicast is set. A
// forwarded reply is kept only on a flow of the proxy's family, so a reply
// lookup never mixes families.
func npmPublicFlows(s *flowSet, label string, unicast bool, v *core.ProxyPath, pub netip.AddrPort, local map[netip.Addr]bool) {
	replies := func(a netip.Addr) []netip.Addr {
		if a.Unmap().Is4() == v.ProxyAddr.Unmap().Is4() {
			return []netip.Addr{v.ProxyAddr}
		}
		return nil
	}
	if pub.Addr() == netip.IPv6Unspecified() {
		v4, v6 := netip.IPv4Unspecified(), netip.IPv6Unspecified()
		s.add(flow{label: label, pkt: newPacket("input", v4, unknownPort, v4, pub.Port(), "tcp"), wild: wildSrc, fwdReplies: replies(v4), unicast: unicast})
		// The record cannot say whether Docker publishes the port on IPv6. The
		// leg is a stand-in whose cells are skipped when their reply has no
		// route, so any non-loopback IPv6 address, link-local included, is
		// enough to build it: a host whose only IPv6 addresses are link-local
		// still accepts IPv6 clients on the local link or after it learns a
		// default route.
		for a := range local {
			if a.Is6() && !a.IsLoopback() {
				s.add(flow{label: label, pkt: newPacket("input", v6, unknownPort, v6, pub.Port(), "tcp"), wild: wildSrc, standIn: true, fwdReplies: replies(v6), unicast: unicast})
				break
			}
		}
		return
	}
	dst := pub.Addr().Unmap()
	switch {
	case dst.IsUnspecified() || local[dst]:
	case dst.Is4():
		dst = netip.IPv4Unspecified()
	default:
		dst = netip.IPv6Unspecified()
	}
	src := anyAddr(pub.Addr())
	s.add(flow{label: label, pkt: newPacket("input", src, unknownPort, dst, pub.Port(), "tcp"), wild: wildSrc, fwdReplies: replies(src), unicast: unicast})
}

// npmClientFlows adds the flow from the concrete client of a request that
// came through an NPM exposure to each public binding that takes the
// client's family. The flow has a concrete source, so it is not compared
// with the rules before the change. A client that is an address of this host
// is what NPM records when Docker's userland proxy carries the real client to
// it, as it does for IPv6: the real client is then unknown, so each binding
// gets the public leg's flows over the whole unicast space instead, and a
// change that blocks any source there the rules did not block before fails.
func npmClientFlows(s *flowSet, label string, client *core.Peer, v *core.ProxyPath, local map[netip.Addr]bool) {
	if client == nil || !client.Addr.IsValid() {
		return
	}
	if fromHere(client.Addr, local) {
		for _, pub := range v.Public {
			npmPublicFlows(s, label+" hidden client", true, v, pub, local)
		}
		return
	}
	src := client.Addr.Unmap()
	for _, pub := range v.Public {
		dst := pub.Addr().Unmap()
		switch {
		case pub.Addr() == netip.IPv6Unspecified():
			dst = anyAddr(src)
		case dst.Is4() != src.Is4():
			continue
		case dst.IsUnspecified() || local[dst]:
		default:
			dst = anyAddr(dst)
		}
		s.add(flow{label: label + " client", pkt: newPacket("input", src, unknownPort, dst, pub.Port(), "tcp")})
	}
}

// anyAddr is the unspecified address of a's family.
func anyAddr(a netip.Addr) netip.Addr {
	if a.Unmap().Is4() {
		return netip.IPv4Unspecified()
	}
	return netip.IPv6Unspecified()
}

// agentLinkFlows is flow 4 from the guard context: every live agent's
// address to every agent listener.
func agentLinkFlows(s *flowSet, ctxs []*core.GuardContext, local map[netip.Addr]bool) {
	var peers []netip.Addr
	var listen []netip.AddrPort
	for _, g := range ctxs {
		peers = append(peers, g.AgentPeers...)
		listen = append(listen, g.AgentListen...)
	}
	for _, p := range peers {
		if !p.IsValid() || fromHere(p, local) {
			continue
		}
		for _, l := range listen {
			if dst, ok := listenFor(p, l.Addr(), local); ok {
				s.add(flow{label: "agent link", client: true, pkt: newPacket("input", p, unknownPort, dst, l.Port(), "tcp")})
			}
		}
	}
}

// controllerSessionFlows is flow 4 from live facts: each established
// session a local controller accepted, from its peer to its local address
// and port. Without a guard context these are the panel and agent links a
// --local change must keep.
func controllerSessionFlows(s *flowSet, f facts, local map[netip.Addr]bool) {
	if f.controller == 0 {
		return
	}
	for _, so := range established(f.sockets) {
		if !heldBy(so, f.controller) || !inbound(f.sockets, so) || fromHere(so.Remote.Addr(), local) {
			continue
		}
		p := newPacket("input", so.Remote.Addr(), unknownPort, so.Local.Addr(), so.Local.Port(), "tcp")
		// A session to the runtime listener comes from a container of the
		// panel bridge, so its packets enter there, as the listener's flow
		// does; the rule that admits it names that bridge.
		if _, onBridge := panelProxy(f.ifaces, so.Local.Addr().Unmap()); onBridge {
			p.InIface = panelBridge
		}
		s.add(flow{label: "controller session", session: true, pkt: p})
	}
}

// controllerListenFlows is flow 4 from live facts, too: every listening TCP
// socket of a local controller (its direct panel, runtime and agent
// listeners), reached from an internet address, so a --local change keeps
// them open whether or not a client is connected. A loopback listener
// is reached through lo only, and a listener bound to an address of
// another host is not reached at all. The runtime listener sits on the
// panel bridge's gateway address and only the proxy container, the next
// address of the bridge's network, may reach it, so that flow enters on
// the bridge from the proxy's address; with no such address the flow
// cannot be placed and is unknown.
func controllerListenFlows(s *flowSet, f facts, local map[netip.Addr]bool) {
	if f.controller == 0 {
		return
	}
	for _, so := range f.sockets {
		l := so.Local.Addr().Unmap()
		if so.Proto != netstat.ProtoTCP || so.State != netstat.StateListen || !heldBy(so, f.controller) || l.IsLoopback() {
			continue
		}
		if proxy, onBridge := panelProxy(f.ifaces, l); onBridge {
			if !proxy.IsValid() {
				s.add(flow{label: "controller listener", unknown: "the runtime listener " +
					netip.AddrPortFrom(l, so.Local.Port()).String() + " on dp-panel has no proxy address in its network"})
				continue
			}
			p := newPacket("input", proxy, unknownPort, l, so.Local.Port(), "tcp")
			p.InIface = panelBridge
			s.add(flow{label: "controller listener", pkt: p})
			continue
		}
		for _, src := range []netip.Addr{netip.IPv4Unspecified(), netip.IPv6Unspecified()} {
			if dst, ok := listenFor(src, l, local); ok {
				s.add(flow{label: "controller listener", pkt: newPacket("input", src, unknownPort, dst, so.Local.Port(), "tcp"), wild: wildSrc})
			}
		}
	}
}

// panelProxy reports whether l is an address of the panel bridge and, when
// the next address lies in the same network, that address: the proxy
// container's.
func panelProxy(ifaces []netstat.Interface, l netip.Addr) (proxy netip.Addr, onBridge bool) {
	for _, i := range ifaces {
		if i.Name != panelBridge {
			continue
		}
		for _, p := range i.Addrs {
			if p.Addr().Unmap() != l {
				continue
			}
			if next := l.Next(); p.Contains(next) {
				return next, true
			}
			return netip.Addr{}, true
		}
	}
	return netip.Addr{}, false
}

// agentOutboundFlows is flow 5: every outbound TCP session of the agent
// itself, which includes its link to the controller.
func agentOutboundFlows(s *flowSet, f facts, local map[netip.Addr]bool) {
	for _, so := range established(f.sockets) {
		if !heldBy(so, f.pid) || inbound(f.sockets, so) || fromHere(so.Remote.Addr(), local) {
			continue
		}
		s.add(flow{label: "controller link", pkt: newPacket("output", so.Local.Addr(), so.Local.Port(), so.Remote.Addr(), so.Remote.Port(), "tcp")})
	}
}

// tailscaleFlows is flow 6: when tailscaled runs, its WireGuard UDP port to
// any destination and TCP 443 to any destination (DERP and the control
// plane). The source address is left for routing to choose.
func tailscaleFlows(s *flowSet, f facts) {
	running := false
	var ports []uint16
	for _, so := range f.sockets {
		if !heldBy(so, 0, tailscaled) {
			continue
		}
		running = true
		if so.Proto == netstat.ProtoUDP && so.Listening() && so.Local.Port() != 0 && !so.Local.Addr().IsLoopback() && !slices.Contains(ports, so.Local.Port()) {
			ports = append(ports, so.Local.Port())
		}
	}
	if !running {
		return
	}
	slices.Sort(ports)
	for _, src := range []netip.Addr{netip.IPv4Unspecified(), netip.IPv6Unspecified()} {
		dst := anyAddr(src)
		for _, port := range ports {
			p := newPacket("output", src, port, dst, 41641, "udp")
			p.Mark = tailscaleMark
			s.add(flow{label: "tailscale", pkt: p, wild: wildDst, standIn: true})
		}
		p := newPacket("output", src, unknownPort, dst, 443, "tcp")
		p.Mark = tailscaleMark
		s.add(flow{label: "tailscale", pkt: p, wild: wildDst, standIn: true})
	}
}
