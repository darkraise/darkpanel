//go:build harness

package harness

import (
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

// m14wUnitNetwork is a network of two hosts that are connected and answered at
// at, with a device that is not.
func m14wUnitNetwork(at time.Time) mesh.NetworkDetails {
	member := func(id, other string) mesh.Member {
		return mesh.Member{HostID: "id-" + id, Host: id, State: mesh.MemberCurrent, ReadAt: &at, Peers: []mesh.Connection{
			{Host: other, State: mesh.PairConnected}, {Device: "phone", State: mesh.DeviceNever},
		}}
	}
	return mesh.NetworkDetails{Network: mesh.Network{Name: "office"}, Members: []mesh.Member{member("agent", "controller"), member("controller", "agent")}}
}

func TestM14wUnitReady(t *testing.T) {
	at := time.Unix(1_800_000_000, 0)
	for _, c := range []struct {
		name  string
		spoil func(d *mesh.NetworkDetails)
		since time.Time
		want  string // "" accepts
	}{
		{"ready", func(*mesh.NetworkDetails) {}, at.Add(-time.Second), ""},
		{"no answer since", func(*mesh.NetworkDetails) {}, at, "agent has not answered lately"},
		{"no answer at all", func(d *mesh.NetworkDetails) { d.Members[1].ReadAt = nil }, time.Time{}, "controller has not answered lately"},
		{"a refusal", func(d *mesh.NetworkDetails) {
			next := time.Date(2027, 1, 15, 9, 0, 0, 0, time.UTC)
			d.Members[0].State, d.Members[0].Detail, d.Members[0].RetryAt = mesh.MemberRefused, "51821/udp is in use by dnsmasq", &next
		}, time.Time{}, "agent is refused (51821/udp is in use by dnsmasq), with the next try at 09:00:00"},
		{"one end is not connected", func(d *mesh.NetworkDetails) {
			d.Members[1].Peers[0] = mesh.Connection{Host: "agent", State: mesh.PairDown, Why: "Nothing arrives", Hint: "Look at the firewall."}
		}, time.Time{}, "controller to agent is down (Nothing arrives; Look at the firewall.)"},
		{"one host", func(d *mesh.NetworkDetails) { d.Members = d.Members[:1] }, time.Time{}, "it has 1 hosts with 1 connections in all"},
		{"no connection", func(d *mesh.NetworkDetails) { d.Members[0].Peers = nil }, time.Time{}, "it has 2 hosts with 1 connections in all"},
	} {
		d := m14wUnitNetwork(at)
		c.spoil(&d)
		if err := m14wReady(d, c.since); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.name, err, c.want)
		}
	}
}

func TestM14wUnitDown(t *testing.T) {
	const why = "The firewall of agent does not let 51821/udp in"
	down := func() mesh.NetworkDetails {
		d := m14wUnitNetwork(time.Unix(1_800_000_000, 0))
		for i := range d.Members {
			d.Members[i].Peers[0].State, d.Members[i].Peers[0].Why = mesh.PairDown, why
		}
		return d
	}
	if err := m14wDown(down(), why); err != nil {
		t.Errorf("a pair that is down for the reason: %v", err)
	}
	for name, spoil := range map[string]func(d *mesh.NetworkDetails){
		"still connected at one end": func(d *mesh.NetworkDetails) { d.Members[1].Peers[0].State = mesh.PairConnected },
		"for another reason":         func(d *mesh.NetworkDetails) { d.Members[0].Peers[0].Why = "Nothing from controller arrives at agent" },
		"no pair":                    func(d *mesh.NetworkDetails) { d.Members = nil },
	} {
		d := down()
		spoil(&d)
		if m14wDown(d, why) == nil {
			t.Errorf("%s: passed", name)
		}
	}
}

func TestM14wUnitWiden(t *testing.T) {
	addr := netip.MustParseAddr
	config := mesh.DeviceConfig("private", addr("10.83.7.129"), 1420, []mesh.InterfacePeer{
		{PublicKey: "one", Address: addr("10.83.7.1"), Endpoint: netip.MustParseAddrPort("198.18.0.10:51820")},
		{PublicKey: "two", Address: addr("10.83.7.2"), Endpoint: netip.MustParseAddrPort("198.18.0.11:51821")},
	})
	got, err := m14wWiden(config, "10.83.7.2", "10.83.7.0/24", "172.17.0.2/32")
	if want := strings.Replace(config, "10.83.7.2/32", "10.83.7.2/32, 10.83.7.0/24, 172.17.0.2/32", 1); err != nil || got != want {
		t.Errorf("widened: %v\n%s\nwant\n%s", err, got, want)
	}
	if _, err := m14wWiden(config, "10.83.7.3", "10.83.7.0/24"); err == nil || strings.Contains(err.Error(), "private") {
		t.Errorf("a host that the device does not have: %v, want an error without the configuration", err)
	}
}

// m14wUnitShow is what systemctl show prints of a unit.
func m14wUnitShow(id string, began, up, ended int) string {
	return fmt.Sprintf("Id=%s\nInactiveExitTimestampMonotonic=%d\nActiveEnterTimestampMonotonic=%d\nInactiveEnterTimestampMonotonic=%d\n\n", id, began, up, ended)
}

func TestM14wUnitOrder(t *testing.T) {
	ufw, wg := m14wUnitShow("ufw.service", 10, 20, 0), m14wUnitShow(m14wUnit, 22, 30, 0)
	docker, agent := m14wUnitShow("docker.service", 35, 60, 0), m14wUnitShow("darkpanel-agent.service", 61, 62, 0)
	good := ufw + wg + docker + agent
	if err := m14wOrder(good); err != nil {
		t.Errorf("the order wanted: %v", err)
	}
	for name, change := range map[string][2]string{
		"UFW later":           {ufw, m14wUnitShow("ufw.service", 10, 25, 0)},
		"no UFW":              {ufw, m14wUnitShow("ufw.service", 0, 0, 0)},
		"Docker sooner":       {docker, m14wUnitShow("docker.service", 29, 60, 0)},
		"no Docker":           {docker, ""},
		"the agent sooner":    {agent, m14wUnitShow("darkpanel-agent.service", 5, 6, 0)},
		"the unit is not up":  {wg, m14wUnitShow(m14wUnit, 22, 0, 0)},
		"the unit is missing": {wg, ""},
	} {
		if m14wOrder(strings.Replace(good, change[0], change[1], 1)) == nil {
			t.Errorf("%s: passed", name)
		}
	}
}

func TestM14wUnitLate(t *testing.T) {
	const second = 1_000_000
	for _, c := range []struct {
		name string
		show string
		want time.Duration
		ok   bool
	}{
		{"after the port", m14wUnitShow(m14wHold, 5*second, 6*second, 66*second) + m14wUnitShow(m14wUnit, 7*second, 84*second, 80*second), 18 * time.Second, true},
		{"while the port was held", m14wUnitShow(m14wHold, 5*second, 6*second, 66*second) + m14wUnitShow(m14wUnit, 7*second, 8*second, 0), 0, false},
		{"the port still held", m14wUnitShow(m14wHold, 5*second, 6*second, 0) + m14wUnitShow(m14wUnit, 7*second, 8*second, 0), 0, false},
		{"not up", m14wUnitShow(m14wHold, 5*second, 6*second, 66*second) + m14wUnitShow(m14wUnit, 7*second, 0, 0), 0, false},
	} {
		if got, err := m14wLate(c.show); got != c.want || (err == nil) != c.ok {
			t.Errorf("%s: %s, %v; want %s, ok %t", c.name, got, err, c.want, c.ok)
		}
	}
}
