package wireguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// controllerUnit runs on the host of the controller, where the agents of all
// others come to.
const controllerUnit = "darkpanel-controller.service"

// controllerHere reports whether the controller runs on this host, and its
// process.
func controllerHere(ctx context.Context, env core.Env) (pid int, here bool, err error) {
	st, err := env.Units.State(ctx, controllerUnit)
	if err != nil {
		return 0, false, fmt.Errorf("wireguard: read the state of %s: %w", controllerUnit, err)
	}
	return int(st.MainPID), st.LoadState != "not-found" && st.ActiveState != "inactive", nil
}

// clients are the far ends of the TCP connections that this host accepted and
// that a process holds of which is true.
func clients(all []netstat.Socket, of func(netstat.Process) bool) []netip.Addr {
	accepted := func(s netstat.Socket) bool {
		return slices.ContainsFunc(all, func(l netstat.Socket) bool {
			return l.Proto == netstat.ProtoTCP && l.State == netstat.StateListen && l.Local.Port() == s.Local.Port() &&
				(l.Local.Addr().IsUnspecified() || l.Local.Addr().Unmap() == s.Local.Addr().Unmap())
		})
	}
	var out []netip.Addr
	for _, s := range all {
		if s.Proto == netstat.ProtoTCP && s.State == netstat.StateEstablished && slices.ContainsFunc(s.Processes, of) && accepted(s) {
			out = append(out, s.Remote.Addr().Unmap())
		}
	}
	return out
}

// sshClients are where the SSH sessions of this host come from. Which process
// holds a session depends on the version of OpenSSH.
func sshClients(all []netstat.Socket) []netip.Addr {
	return clients(all, func(p netstat.Process) bool {
		return slices.Contains([]string{"sshd", "sshd-session", "sshd-auth"}, p.Comm)
	})
}

// controllerEnds are the addresses at which this host reaches the controller:
// live those of the agent's connections, named those that its name stands for.
func (h host) controllerEnds(env core.Env, sockets []netstat.Socket) (live, named []netip.Addr, enrolled bool, err error) {
	address, err := h.controller()
	if err != nil {
		return nil, nil, false, fmt.Errorf("wireguard: read where the controller is: %w", err)
	}
	_, port, _ := net.SplitHostPort(address)
	for _, s := range sockets {
		if s.Proto == netstat.ProtoTCP && s.State == netstat.StateEstablished && strconv.Itoa(int(s.Remote.Port())) == port &&
			slices.ContainsFunc(s.Processes, func(p netstat.Process) bool { return p.PID == h.pid }) {
			live = append(live, s.Remote.Addr().Unmap())
		}
	}
	for _, text := range env.ControllerAddrs {
		if a, err := netip.ParseAddr(text); err == nil {
			named = append(named, a.Unmap())
		}
	}
	return live, named, address != "", nil
}

// told is what the controller says of its connections: with the plan, and once
// more with the apply.
func told(env core.Env, in core.Guarded) []*core.GuardContext {
	return slices.DeleteFunc([]*core.GuardContext{in.Guard, env.Call.GuardRefresh}, func(g *core.GuardContext) bool { return g == nil })
}

// agents are where the agents come from that are connected to the controller.
// all is false when it could not name every one of them.
func agents(guards []*core.GuardContext) (from []netip.Addr, all bool) {
	all = len(guards) > 0
	for _, g := range guards {
		all = all && g.AgentsComplete
		for _, a := range g.AgentPeers {
			from = append(from, a.Unmap())
		}
	}
	return from, all
}

var errUntold = errcode.New(errcode.WireGuardAgentsUnknown, "the controller cannot tell now who is connected to it")

// loss is what a change takes from the interface of a network.
type loss struct {
	record *record // of the network, nil when it is damaged
	name   string
	device wg.Device             // as it is
	gone   bool                  // the interface goes, or its address does
	whole  bool                  // that, or its key does
	after  map[netip.Addr]string // the public keys of the peers it will have, by address
}

// takes reports whether p goes. With key it also does when its address gets
// another key: this host's own connection then ends for good, while an agent
// that comes in with a new key has lost its old one already.
func (l loss) takes(p wg.Peer, key bool) bool {
	return l.whole || slices.ContainsFunc(p.Allowed, func(a netip.Prefix) bool {
		after, ok := l.after[a.Addr()]
		return !ok || !a.IsSingleIP() || key && after != p.PublicKey.Text()
	})
}

// any reports whether the change takes anything away.
func (l loss) any(key bool) bool {
	return l.whole || slices.ContainsFunc(l.device.Peers, func(p wg.Peer) bool { return l.takes(p, key) })
}

// peer is the name of the peer with the address a.
func (l loss) peer(a netip.Addr) string {
	if l.record != nil {
		for _, p := range l.record.Peers {
			if p.Address == a {
				return p.Name
			}
		}
	}
	return "the host at " + a.String()
}

// nowhere reports whether a route lookup that failed with err says that this host
// sends nothing there: it has no route, the route is a blackhole, or the kernel
// has no such address family, as when it was booted with ipv6.disable=1.
func nowhere(err error) bool {
	return errors.Is(err, netstat.ErrNoRoute) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EOPNOTSUPP)
}

// cuts reports whether l ends a connection of this host with a, which is one with
// itself when a is the address of the interface.
func (h host) cuts(l loss, a netip.Addr, key bool) (bool, error) {
	if slices.ContainsFunc(l.device.Addresses, func(own netip.Prefix) bool { return own.Addr() == a }) {
		return l.gone, nil
	}
	if !l.whole && !slices.ContainsFunc(l.device.Peers, func(p wg.Peer) bool {
		return l.takes(p, key) && slices.ContainsFunc(p.Allowed, func(n netip.Prefix) bool { return n.Contains(a) })
	}) {
		return false, nil
	}
	rt, err := h.route(netstat.RouteQuery{Dst: a, Proto: unix.IPPROTO_TCP})
	if err != nil && !nowhere(err) {
		return false, fmt.Errorf("wireguard: find the way to %s: %w", a, err)
	}
	return err == nil && rt.OutIface == l.device.Name, nil
}

// keepsAgents refuses a change that would cut an agent off from the controller:
// the one of this host, or where the controller runs, one that comes to it
// through the network. Nobody could undo that from the panel. A connection that
// nobody can tell anything of counts as one that would be cut.
func (h host) keepsAgents(ctx context.Context, env core.Env, in core.Guarded, sockets []netstat.Socket, l loss) error {
	refuse := func(who string) error {
		return errcode.New(errcode.WireGuardAgentPath, fmt.Sprintf("%s reaches the controller through the network %s, and this change would cut it off. "+
			"Enroll it again with another controller address, or revoke it", who, l.name))
	}
	ends, named, enrolled, err := h.controllerEnds(env, sockets)
	if err != nil {
		return err
	}
	if len(ends) == 0 {
		ends = named // which may lead elsewhere by now, so it does not count beside a connection
	}
	if enrolled && len(ends) == 0 && l.any(true) {
		return errcode.New(errcode.WireGuardAgentPath, fmt.Sprintf("this host has no connection to the controller now and does not find its address, "+
			"so the network %s may be its way to it", l.name))
	}
	for _, a := range ends {
		if cut, err := h.cuts(l, a, true); err != nil {
			return err
		} else if cut {
			return refuse("this host")
		}
	}
	if _, here, err := controllerHere(ctx, env); err != nil || !here {
		return err
	}
	from, all := agents(told(env, in))
	if !all && l.any(false) {
		return errUntold
	}
	for _, a := range from {
		if cut, err := h.cuts(l, a, false); err != nil {
			return err
		} else if cut {
			return refuse(l.peer(a))
		}
	}
	return nil
}
