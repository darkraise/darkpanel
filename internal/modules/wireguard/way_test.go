package wireguard

import (
	"fmt"
	"net/netip"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// TestAgentPath: no change of a network ends the way of an agent to the
// controller, that of this host or, where the controller runs, of another one.
func TestAgentPath(t *testing.T) {
	web2 := netip.MustParseAddr("10.83.7.2") // the controller, or an agent that comes to it
	otherKey := func(m *machine, in *mesh.InterfaceApplyInput) {
		_, in.Peers[0].PublicKey = newKey(m.t)
	}
	changes := map[string]func(m *machine, in *mesh.InterfaceApplyInput){
		"a new key":               func(m *machine, in *mesh.InterfaceApplyInput) { in.RetireKey = m.record().PublicKey },
		"another address":         func(_ *machine, in *mesh.InterfaceApplyInput) { in.Address = netip.MustParsePrefix("10.83.7.9/24") },
		"without the peer":        func(_ *machine, in *mesh.InterfaceApplyInput) { in.Peers = in.Peers[1:] },
		"a cut of the peer":       func(_ *machine, in *mesh.InterfaceApplyInput) { in.Peers, in.Cut = in.Peers[1:], true },
		"another key of it":       otherKey,
		"without the other peer":  func(_ *machine, in *mesh.InterfaceApplyInput) { in.Peers = in.Peers[:1] },
		"a cut of the other peer": func(_ *machine, in *mesh.InterfaceApplyInput) { in.Peers, in.Cut = in.Peers[:1], true },
		"another MTU":             func(_ *machine, in *mesh.InterfaceApplyInput) { in.MTU = 1380 },
	}
	// here makes the machine the controller's, to which its own agent comes
	// over loopback.
	here := func(m *machine, g *core.GuardContext) {
		m.controller = core.UnitState{LoadState: "loaded", ActiveState: "active", MainPID: controllerPID}
		m.sockets[2] = socket("tcp", "127.0.0.1:40000", "127.0.0.1:8443", agentPID, "darkpanel")
		m.env.ControllerAddrs = []string{"127.0.0.1"}
		m.env.Call.GuardRefresh = g
	}
	const self, cannot, untold = "this host reaches the controller through the network office, and this change would cut it off. Enroll it again with another controller address, or revoke it",
		"this host has no connection to the controller now and does not find its address", "the controller cannot tell now who is connected to it"
	for name, tt := range map[string]struct {
		way  func(m *machine)
		want string
		free []string // the changes that end nothing
	}{
		"by its session": {func(m *machine) {
			m.sockets[2] = socket("tcp", "10.83.7.1:40000", "10.83.7.2:8443", agentPID, "darkpanel")
			m.env.ControllerAddrs = []string{"198.51.100.10"} // the name leads elsewhere by now
		}, self, []string{"without the other peer", "a cut of the other peer", "another MTU"}},
		"by the name, without a session": {func(m *machine) {
			m.sockets, m.env.ControllerAddrs = m.sockets[:2], []string{"10.83.7.2"}
		}, self, []string{"without the other peer", "a cut of the other peer", "another MTU"}},
		"by a name of a family that the kernel has not": {func(m *machine) {
			m.sockets, m.env.ControllerAddrs = m.sockets[:2], []string{"2001:db8::10", "198.51.100.10"}
			real := m.h.route
			m.h.route = func(q netstat.RouteQuery) (netstat.Route, error) {
				if q.Dst.Is6() {
					return netstat.Route{}, fmt.Errorf("netstat: route lookup: %w", unix.EOPNOTSUPP)
				}
				return real(q)
			}
		}, "", []string{"a new key", "another address", "without the peer", "a cut of the peer", "another key of it", "without the other peer", "a cut of the other peer", "another MTU"}},
		"neither is known": {func(m *machine) { m.sockets, m.env.ControllerAddrs = m.sockets[:2], nil }, cannot, []string{"another MTU"}},
		"elsewhere, though the name leads here": {func(m *machine) { m.env.ControllerAddrs = []string{"10.83.7.2"} }, "",
			[]string{"a new key", "another address", "without the peer", "a cut of the peer", "another key of it", "without the other peer", "a cut of the other peer", "another MTU"}},
		"web-2 comes to the controller here": {func(m *machine) { here(m, &core.GuardContext{AgentsComplete: true, AgentPeers: []netip.Addr{web2}}) },
			"web-2 reaches the controller through the network office, and this change would cut it off.", []string{"another key of it", "without the other peer", "a cut of the other peer", "another MTU"}},
		"the controller's own agent at the address of the tunnel": {func(m *machine) {
			here(m, &core.GuardContext{AgentsComplete: true, AgentPeers: []netip.Addr{netip.MustParseAddr("10.83.7.1")}})
			m.sockets[2] = socket("tcp", "10.83.7.1:40000", "10.83.7.1:8443", agentPID, "darkpanel")
			m.env.ControllerAddrs = []string{"10.83.7.1"}
		}, self, []string{"a new key", "without the peer", "a cut of the peer", "another key of it", "without the other peer", "a cut of the other peer", "another MTU"}},
		"nobody comes here through it, while a panel listener waits for its address": {func(m *machine) {
			here(m, &core.GuardContext{AgentsComplete: true, AgentPeers: []netip.Addr{netip.MustParseAddr("198.51.100.77")}})
		}, "", []string{"a new key", "another address", "without the peer", "a cut of the peer", "another key of it", "without the other peer", "a cut of the other peer", "another MTU"}},
		"nobody knows who comes here": {func(m *machine) { here(m, &core.GuardContext{AgentPeers: []netip.Addr{web2}}) }, untold, []string{"another key of it", "another MTU"}},
	} {
		free, code := map[string]bool{}, errcode.WireGuardAgentPath
		if tt.want == untold {
			code = errcode.WireGuardAgentsUnknown
		}
		for _, c := range tt.free {
			free[c] = true
		}
		for what, change := range changes {
			m, in := member(t)
			tt.way(m)
			change(m, &in)
			before := len(m.applied)
			_, err := interfaceApply{m.h}.Plan(t.Context(), m.env, in)
			if free[what] {
				if err != nil {
					t.Errorf("%s, %s: %v", name, what, err)
				}
				continue
			}
			refusal(t, name+", "+what, err, code, tt.want)
			_, err = interfaceApply{m.h}.Apply(t.Context(), m.env, in)
			refusal(t, name+", "+what+" without a plan", err, code, tt.want)
			if len(m.applied) != before || len(m.devices["wg-office"].Peers) != 2 {
				t.Errorf("%s, %s: the interface was changed", name, what)
			}
		}
		m, _ := member(t)
		tt.way(m)
		_, err := m.drop()
		if tt.want == "" {
			if err != nil {
				t.Errorf("%s, a removal: %v", name, err)
			}
			continue
		}
		refusal(t, name+", a removal", err, code, tt.want)
	}
}
