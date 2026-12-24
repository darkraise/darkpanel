package wireguard

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// TestStatusInPart: a host answers for all that it can read. The controller tells
// one that does not answer nothing at all, so a removed device would stay in.
func TestStatusInPart(t *testing.T) {
	unread := func(m *machine, broken string) {
		read := m.h.read
		m.h.read = func(name string) (wg.Device, error) {
			if name == broken {
				return wg.Device{}, fmt.Errorf("wg: read %s: %w", name, unix.EMSGSIZE)
			}
			return read(name)
		}
	}
	lookup := func(err error) func(m *machine) {
		return func(m *machine) {
			route := m.h.route
			m.h.route = func(q netstat.RouteQuery) (netstat.Route, error) {
				if q.Dst == netip.MustParseAddr("203.0.113.9") {
					return netstat.Route{}, fmt.Errorf("netstat: route lookup: %w", err)
				}
				return route(q)
			}
		}
	}
	for name, tt := range map[string]struct {
		change             func(m *machine)
		office, lab, other int // the peers that the host tells of, -1 for nothing
		state              string
		pathMTU            int
	}{
		"nothing is wrong":                         {func(*machine) {}, 2, 1, 3, mesh.InterfaceUp, 1500},
		"a peer in a blackhole route":              {lookup(unix.EINVAL), 2, 1, 3, mesh.InterfaceUp, 0},
		"a peer of a family the kernel has not":    {lookup(unix.EOPNOTSUPP), 2, 1, 3, mesh.InterfaceUp, 0},
		"a peer that cannot be looked up":          {lookup(unix.ENOBUFS), 2, 1, 3, mesh.InterfaceUp, 0},
		"an interface that cannot be read":         {func(m *machine) { unread(m, "wg-office") }, 2, 1, 3, mesh.InterfaceDifferent, 1500},
		"one of somebody else that cannot be read": {func(m *machine) { unread(m, "wg0") }, 2, 1, -1, mesh.InterfaceUp, 1500},
		"a record that cannot be read": {func(m *machine) {
			path := filepath.Join(m.dir, recordFile("office"))
			if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o700)); err != nil {
				m.t.Fatal(err)
			}
		}, -1, 1, 3, "", 0},
	} {
		m, _ := member(t)
		lab := wantedOffice(t)
		lab.Network, lab.Name, lab.Port, lab.Address = "01JFR9B3T5Y6K7M8N9P0QRSTVZ", "lab", 51821, netip.MustParsePrefix("10.84.1.1/24")
		lab.Peers = []mesh.InterfacePeer{{Name: "web-3", PublicKey: lab.Peers[0].PublicKey, Address: netip.MustParseAddr("10.84.1.2"), Endpoint: netip.MustParseAddrPort("198.51.100.3:51821")}}
		if _, err := m.set(lab); err != nil {
			t.Fatal(err)
		}
		m.devices["wg0"] = wg.Device{Name: "wg0", Port: 40000, Up: true, Peers: make([]wg.Peer, 3)}
		tt.change(m)
		s := m.status()
		got := map[string]int{"office": -1, "lab": -1, "wg0": -1}
		for _, n := range s.Networks {
			got[n.Name] = len(n.Peers)
			if n.Name == "office" && (n.State != tt.state || n.PathMTU != tt.pathMTU || !n.BootUnit) {
				t.Errorf("%s: the host says %+v, want it %s with the MTU %d", name, n, tt.state, tt.pathMTU)
			}
			if n.Name == "lab" && (n.State != mesh.InterfaceUp || n.PathMTU != 1500) {
				t.Errorf("%s: of the other network the host says %+v", name, n)
			}
		}
		for _, u := range s.Unmanaged {
			got[u.Interface] = u.Peers
		}
		delete(got, "wg-office") // whose record nobody can read
		if want := map[string]int{"office": tt.office, "lab": tt.lab, "wg0": tt.other}; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%s: the host tells of the peers %v, want %v", name, got, want)
		}
	}
}

// TestPortOpen: the network's own rule lets everybody in, and the loaded rules
// are asked only about who is silent. What they cannot say speaks against it only
// without that rule.
func TestPortOpen(t *testing.T) {
	unjudged := errors.New("the internet does not reach this host")
	yes, no := func(netip.Addr) (bool, error) { return true, nil }, func(netip.Addr) (bool, error) { return false, nil }
	internet := func(netip.Addr) (bool, error) { return false, unjudged }
	for name, tt := range map[string]struct {
		held   string
		silent []int // of web-2, which has an address, and the phone
		admits func(from netip.Addr) (bool, error)
		want   string
		asked  string // about whom
	}{
		"everybody is heard from":                         {firewall.RuleHeld, nil, no, mesh.PortYes, ""},
		"another rule comes before the network's":         {firewall.RuleHeld, []int{0, 1}, no, mesh.PortNo, "203.0.113.9"},
		"the phone sleeps":                                {firewall.RuleHeld, []int{1}, yes, mesh.PortYes, "0.0.0.0"},
		"the phone sleeps, on a host without a way out":   {firewall.RuleHeld, []int{1}, internet, mesh.PortYes, "0.0.0.0"},
		"the rule was deleted":                            {firewall.RuleMissing, nil, no, mesh.PortNo, "203.0.113.9"},
		"the rule was deleted, and a person made another": {firewall.RuleMissing, nil, yes, mesh.PortYes, "203.0.113.9"},
		"the rule was deleted, and nobody can tell":       {firewall.RuleMissing, nil, internet, mesh.PortUnknown, "203.0.113.9"},
	} {
		m, _ := member(t)
		d := m.devices["wg-office"]
		for i := range d.Peers {
			d.Peers[i].Handshake = m.now.Add(-time.Minute)
		}
		for _, i := range tt.silent {
			d.Peers[i].Handshake = m.now.Add(-time.Hour)
		}
		m.rules[mesh.RuleID(testNetwork, mesh.KindPort)] = tt.held
		asked := ""
		m.h.admits = func(_ context.Context, _ core.Env, _ string, from netip.Addr, _ uint16) (bool, error) {
			asked += from.String()
			return tt.admits(from)
		}
		if got := m.status().Networks[0].PortOpen; got != tt.want || asked != tt.asked {
			t.Errorf("%s: %q, want %q; the rules were asked about %q, want %q", name, got, tt.want, asked, tt.asked)
		}
	}
}

// TestUnitStates: only an uninstall takes the unit's file away. A unit that was
// stopped or that an older agent wrote is there, and not as it should be.
func TestUnitStates(t *testing.T) {
	for name, tt := range map[string]struct {
		change     func(m *machine) error
		boots, has bool
	}{
		"as it was made":      {func(*machine) error { return nil }, true, true},
		"stopped":             {func(m *machine) error { return m.Stop(m.t.Context(), unitName("office")) }, false, true},
		"of an older version": {func(m *machine) error { return os.WriteFile(m.unitFile(unitName("office")), []byte("[Unit]\n"), 0o600) }, false, true},
		"uninstalled": {func(m *machine) error {
			return errors.Join(m.Stop(m.t.Context(), unitName("office")), os.Remove(m.unitLink(unitName("office"))), os.Remove(m.unitFile(unitName("office"))))
		}, false, false},
	} {
		m, _ := member(t)
		if err := tt.change(m); err != nil {
			t.Fatal(err)
		}
		if n := m.status().Networks[0]; n.BootUnit != tt.boots || n.HasUnit != tt.has {
			t.Errorf("%s: the host says %+v", name, n)
		}
	}
}

// A question to a Docker that somebody has stopped would start it.
func TestStoppedDockerIsNotAsked(t *testing.T) {
	m := newMachine(t)
	m.noDocker, m.docker = false, listed{{Name: "bridge"}}
	if state, networks := m.h.dockerNetworks(t.Context(), m.env); state != mesh.DockerPresent || len(networks) != 1 {
		t.Fatalf("a Docker that runs is %q with %v", state, networks)
	}
	m.units[firewall.DockerSocket] = core.UnitState{LoadState: "loaded", ActiveState: "active", SubState: "listening"}
	if state, networks := m.h.dockerNetworks(t.Context(), m.env); state != mesh.DockerSilent || networks != nil {
		t.Errorf("a stopped Docker is %q with %v, want it left alone", state, networks)
	}
}
