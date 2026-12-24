package controller_test

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/controller"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
)

func TestCreate(t *testing.T) {
	e := newEnv(t)
	in := office("web-1", "web-2")
	in.Hosts[1].Endpoint = "none"
	p := e.planned("network.create", in)
	want := []string{
		"+ network office: 10.83.7.0/24, MTU 1420, port 51820",
		"+ hosts may reach every port of each other, devices open ports only",
		"+ web-1 in office: 10.83.7.1, reached at 203.0.113.1:51820",
		"+ web-2 in office: 10.83.7.2, only connects to others",
		"+ firewall rule on web-1: allow 51820/udp for everybody",
		"+ firewall rule on web-1 and web-2: allow every port for hosts, 10.83.7.0/25 on wg-office",
	}
	if got := lines(p); !slices.Equal(got, want) {
		t.Errorf("the plan says\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if v, err := e.apply(p); err != nil || v.State != core.StateCompleted {
		t.Fatalf("%v, %+v", err, v.Error)
	}
	got := e.office()
	if got.Network.State != "working" || got.Network.StateDetail != "0 of 2 hosts ready" || got.Network.Hosts != 2 || got.Network.Pairs != 1 || got.AsOf != nil {
		t.Errorf("the new network is %+v", got.Network)
	}
	if m := got.Members[0]; m.Host != "web-1" || m.Endpoint != "203.0.113.1:51820" || m.EndpointKind != "" || m.State != "working" || m.PublicKey != "" {
		t.Errorf("its first host is %+v", m)
	}
}

func TestCreateRange(t *testing.T) {
	e := newEnv(t)
	chosen := func(hosts ...string) string {
		e.Helper()
		in := office(hosts...)
		in.Range = ""
		first, _, _ := strings.Cut(lines(e.planned("network.create", in))[0], ",")
		return strings.TrimPrefix(first, "+ network office: ")
	}
	first := chosen("web-1", "web-2")
	if again := chosen("web-1", "web-2"); again != first || !netip.MustParsePrefix("10.64.0.0/11").Contains(netip.MustParsePrefix(first).Addr()) {
		t.Errorf("a range is %s, and then %s", first, again)
	}
	e.hosts["web-3"].check.Taken = []netip.Prefix{netip.MustParsePrefix(first)}
	if got := chosen("web-1", "web-3"); got == first {
		t.Errorf("web-3 uses %s, and it is chosen", got)
	}
	e.hosts["web-3"].check.Taken = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	e.clock.Advance(10 * time.Minute) // its good answer is asked for anew
	if got := chosen("web-1", "web-3"); !strings.HasPrefix(got, "172.16.") {
		t.Errorf("with 10.0.0.0/8 in use the range is %s, want one of 172.16.0.0/16", got)
	}

	in := office("web-1", "web-2", "web-3")
	in.Range = "10.83.7.0/24"
	_, err := e.plan("network.create", in)
	e.refused(err, errcode.WireGuardRangeInUse, "/hosts/2 web-3: 10.83.7.0/24 overlaps 10.0.0.0/8, which this host already uses")
	e.hosts["web-2"].check.Taken = e.hosts["web-3"].check.Taken
	e.clock.Advance(10 * time.Minute)
	_, err = e.plan("network.create", in)
	e.refused(err, errcode.InvalidInput, "/hosts/1 web-2: 10.83.7.0/24 overlaps 10.0.0.0/8, which this host already uses",
		"/hosts/2 web-3: 10.83.7.0/24 overlaps 10.0.0.0/8, which this host already uses")
}

func TestCreateRangeAgents(t *testing.T) {
	e := newEnv(t)
	e.sessions["web-3"] = netip.MustParseAddr("10.83.7.53")
	_, err := e.plan("network.create", office("ctl", "web-1"))
	e.refused(err, errcode.WireGuardRangeInUse, "10.83.7.0/24 holds 10.83.7.53, the agent of web-3")
	e.planned("network.create", office("web-1", "web-2")) // the controller's own host is no part of it
	e.sessions["web-3"] = netip.MustParseAddr("203.0.113.3")

	ctx := core.WithClientPeer(e.Context(), core.Peer{Addr: netip.MustParseAddr("10.83.7.130")})
	_, err = e.planFrom(ctx, "network.create", office("ctl", "web-1"))
	e.refused(err, errcode.WireGuardRangeInUse, "10.83.7.0/24 holds 10.83.7.130, the address your browser comes from")
	in := office("ctl", "web-1")
	in.Guard = &core.GuardContext{AgentPeers: []netip.Addr{netip.MustParseAddr("10.83.7.9")}}
	_, err = e.plan("network.create", in)
	e.refused(err, errcode.WireGuardRangeInUse, "10.83.7.0/24 holds 10.83.7.9, the address of an agent")
	in.Guard = &core.GuardContext{}
	_, err = e.plan("network.create", in)
	e.refused(err, errcode.WireGuardAgentsUnknown, "the controller cannot tell now who is connected to it")
	in.Guard = &core.GuardContext{AgentPeers: []netip.Addr{netip.MustParseAddr("127.0.0.1")}} // while a panel listener waits for its address
	e.planned("network.create", in)

	e.create("web-1")
	_, err = e.planFrom(ctx, "host.add", mesh.HostAddInput{Network: "office", HostID: "ctl"})
	e.refused(err, errcode.WireGuardRangeInUse, "10.83.7.0/24 holds 10.83.7.130, the address your browser comes from")
}

func TestLimits(t *testing.T) {
	e := newEnv(t)
	for i := range 64 {
		e.host(fmt.Sprintf("h-%d", i), fmt.Sprintf("198.51.100.%d/24", i+1), fmt.Sprintf("198.51.100.%d", i+1))
	}
	add := func(network, hosts string, rest string) {
		e.sql(`INSERT INTO wireguard_networks (id, name, range, port, mtu, hosts_open, devices_open, created_at, updated_at) VALUES (?1, ?1, ?2, 51820, 1420, 1, 0, 0, 0)`, network, rest)
		e.sql(`INSERT INTO wireguard_members (network_id, host_id, address, port, endpoint, endpoint_since, public_key, key_since, created_at)
			SELECT ?, id, 'a' || row_number() OVER (), 51820, '', 0, id, ?, 0 FROM core_hosts WHERE id LIKE ?`, network, t0.Unix(), hosts)
	}
	// The addresses of these members do not matter here, but they have to be read.
	number := func() { e.sql(`UPDATE wireguard_members SET address = '10.99.0.' || rowid WHERE address LIKE 'a%'`) }
	for i := range 8 {
		add(fmt.Sprintf("n%d", i), "web-1", fmt.Sprintf("10.90.%d.0/24", i))
	}
	add("full", "h-%", "10.91.0.0/24")
	number()
	_, err := e.plan("network.create", office("web-1"))
	e.refused(err, errcode.WireGuardLimitReached, "/hosts/0 web-1 is in 8 networks, and a host can be in no more")
	_, err = e.plan("host.add", mesh.HostAddInput{Network: "full", HostID: "web-2"})
	e.refused(err, errcode.WireGuardLimitReached, "/hostId a network holds at most 64 hosts")

	e.sql(`INSERT INTO wireguard_devices (network_id, name, address, public_key, created_at)
		WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 99) SELECT 'full', 'd' || i, '10.91.1.' || i, 'k' || i, 0 FROM n`)
	e.sql(`UPDATE wireguard_members SET endpoint = '203.0.113.9:51820' WHERE network_id = 'full' AND host_id = 'h-1'`)
	_, err = e.plan("device.add", mesh.DeviceAddInput{Network: "full", Name: "phone", Hosts: []string{"h-1"}})
	e.refused(err, errcode.WireGuardLimitReached, "a network holds at most 100 devices")

	e.sql(`UPDATE wireguard_networks SET range = '10.90.0.0/27' WHERE name = 'n0'`)
	e.sql(`UPDATE wireguard_members SET endpoint = '203.0.113.1:51820' WHERE network_id = 'n0'`)
	e.sql(`INSERT INTO wireguard_devices (network_id, name, address, public_key, created_at)
		WITH RECURSIVE n(i) AS (SELECT 17 UNION ALL SELECT i + 1 FROM n WHERE i < 29) SELECT 'n0', 'd' || i, '10.90.0.' || i, 'k' || i, 0 FROM n`)
	small := mesh.DeviceAddInput{Network: "n0", Name: "phone", Hosts: []string{"web-1"}}
	e.says(e.planned("device.add", small), "+ device phone in n0: 10.90.0.30, reaches open ports of web-1")
	e.sql(`INSERT INTO wireguard_devices (network_id, name, address, public_key, created_at) VALUES ('n0', 'last', '10.90.0.30', 'k', 0)`)
	_, err = e.plan("device.add", small)
	e.refused(err, errcode.WireGuardLimitReached, "10.90.0.0/27 has no address left for phone")

	in := office()
	in.Name, in.Range = "small", "10.92.0.0/27"
	for i := range 15 {
		in.Hosts = append(in.Hosts, mesh.HostChoice{HostID: fmt.Sprintf("h-%d", i)})
	}
	_, err = e.plan("network.create", in)
	e.refused(err, errcode.WireGuardLimitReached, "/hosts/14 10.92.0.0/27 has no address left for h-14")

	for i := range 11 {
		add(fmt.Sprintf("m%d", i), "nobody", fmt.Sprintf("10.93.%d.0/24", i))
	}
	_, err = e.plan("network.create", office("web-2"))
	e.refused(err, errcode.WireGuardLimitReached, "Darkpanel keeps at most 20 networks")
}

func TestMemberPort(t *testing.T) {
	e := newEnv(t)
	e.hosts["web-2"].check.UDPPorts = []uint16{51820, 51821}
	e.hosts["web-2"].check.Problems = []mesh.Problem{{Code: "wireguard.port_in_use", Detail: "51820/udp is in use by the WireGuard interface wg0"}}
	p := e.planned("network.create", office("web-1", "web-2"))
	e.says(p, "+ web-2 in office: 10.83.7.2, reached at 203.0.113.2:51822", "+ firewall rule on web-2: allow 51822/udp for everybody",
		"  web-2 listens on 51822/udp: 51820/udp is in use there by the WireGuard interface wg0")
	if _, err := e.apply(p); err != nil {
		t.Fatal(err)
	}
	e.settle(nil)
	of1, _, err := controller.Wanted(e.Context(), e.db, "office", "web-1")
	if err != nil || len(of1.Peers) != 1 || of1.Peers[0].Endpoint.String() != "203.0.113.2:51822" {
		t.Errorf("web-1 looks for web-2 at %+v, %v", of1.Peers, err)
	}
	if of2, _, err := controller.Wanted(e.Context(), e.db, "office", "web-2"); err != nil || of2.Port != 51822 {
		t.Errorf("web-2 listens on %d, %v", of2.Port, err)
	}
	e.says(e.planned("device.add", phone("web-1", "web-2")), "  web-2 listens on 51822/udp instead of 51820/udp", "not:   web-1 listens on 51820/udp instead of 51820/udp")
	// Another network of Darkpanel counts, whatever the host says.
	in := office("web-1")
	in.Name, in.Range, in.Port = "lab", "10.84.0.0/24", 51820
	e.says(e.planned("network.create", in), "  web-1 listens on 51821/udp: 51820/udp is in use there by the network office")
}

// TestNameHeldElsewhere: a host that has a network of this name from somebody
// else is refused in the plan, and not only when it is told.
func TestNameHeldElsewhere(t *testing.T) {
	e := newEnv(t)
	const text = "wg-office belongs to a network this controller does not know: remove it on the host's WireGuard tab"
	held := []mesh.HeldNetwork{{Network: "01KDHMZ8N0Q6M5R2V7T9X3W4YZ", Name: "office"}, {Network: "01KDHMZ8N0Q6M5R2V7T9X3W4YX", Name: "lab"}}
	e.hosts["web-2"].check.Networks = held
	_, err := e.plan("network.create", office("web-1", "web-2"))
	e.refused(err, errcode.WireGuardNameInUse, "/hosts/1 web-2: "+text)
	e.create("web-1")
	_, err = e.plan("host.add", mesh.HostAddInput{Network: "office", HostID: "web-2"})
	e.refused(err, errcode.WireGuardNameInUse, "/hostId web-2: "+text)
	id := e.column(`SELECT id FROM wireguard_networks`)
	e.hosts["web-3"].check.Networks = []mesh.HeldNetwork{{Network: id, Name: "office"}} // as after a restore of the controller
	e.sql(`INSERT INTO wireguard_removals (host_id, network_id, name, created_at) VALUES ('ctl', 'old', 'office', 0)`)
	e.hosts["ctl"].check.Networks = []mesh.HeldNetwork{{Network: "old", Name: "office"}}
	got := map[string]string{}
	for _, h := range get[mesh.HostList](e, "host.list", mesh.HostListInput{Network: "office"}).Hosts {
		got[h.Name] = h.State + ": " + h.Reason
	}
	for host, want := range map[string]string{"web-2": "refused: " + text, "web-3": "ready: ", "ctl": "refused: It still has to drop the network office that was deleted"} {
		if got[host] != want {
			t.Errorf("%s is %q, want %q", host, got[host], want)
		}
	}
	e.run("host.add", mesh.HostAddInput{Network: "office", HostID: "web-3"})
}

// TestHostileCheck: a host may say anything, and what it says about joining is
// cut like the rest.
func TestHostileCheck(t *testing.T) {
	e := newEnv(t)
	c := &e.hosts["web-2"].check
	long := strings.Repeat("x", 1000)
	c.Addresses = append(c.Addresses, mesh.HostAddress{Interface: long, Address: netip.MustParsePrefix("20.9.9.9/24"), MTU: 1500, Default: true})
	for i := range 3000 {
		c.Addresses = append(c.Addresses, mesh.HostAddress{Interface: "eth0", Address: netip.MustParsePrefix(fmt.Sprintf("20.0.%d.%d/24", i/250, i%250+1)), MTU: 1500})
		c.Taken = append(c.Taken, netip.MustParsePrefix(fmt.Sprintf("30.0.%d.%d/32", i/250, i%250+1)))
		c.UDPPorts = append(c.UDPPorts, uint16(51820+i))
		c.Problems = append(c.Problems, mesh.Problem{Code: "wireguard.port_in_use", Detail: "51820/udp is in use " + long})
		c.Networks = append(c.Networks, mesh.HeldNetwork{Network: "x", Name: long, SSHSessions: 1 << 40})
	}
	c.Docker = long
	for _, h := range get[mesh.HostList](e, "host.list", mesh.HostListInput{}).Hosts {
		if h.Name != "web-2" {
			continue
		}
		if h.State != "ready" || len(h.Endpoints) > 64 || h.Endpoints[0].Value != "203.0.113.2" {
			t.Errorf("web-2 is %s and has %d places, %s first", h.State, len(h.Endpoints), h.Endpoints[0].Value)
		}
	}
	p := e.planned("network.create", office("web-1", "web-2"))
	for _, l := range p.Diff {
		if len(l.Text) > 400 {
			t.Errorf("the plan has a line of %d bytes: %s…", len(l.Text), l.Text[:80])
		}
	}
	if v, err := e.apply(p); err != nil || v.State != core.StateCompleted {
		t.Fatalf("%v, %+v", err, v.Error)
	}
	if got := e.member("web-2").Port; got != 51820+64 {
		t.Errorf("web-2 listens on %d", got)
	}
}

func TestHostAddMTU(t *testing.T) {
	e := newEnv(t)
	e.create("web-1", "web-2")
	if got := e.office().Network.MTU; got != 1420 {
		t.Fatalf("the MTU is %d", got)
	}
	// It reaches the others through a provider's network.
	e.hosts["web-3"].check.Addresses[0].MTU = 1400
	add := mesh.HostAddInput{Network: "office", HostID: "web-3"}
	e.says(e.planned("host.add", add), "- MTU 1420", "+ MTU 1320, for web-3")
	e.run("host.add", add)
	if got := e.office().Network.MTU; got != 1320 {
		t.Errorf("with web-3 the MTU is %d, want 1320", got)
	}
	e.run("host.remove", mesh.HostRemoveInput{Network: "office", HostID: "web-3"})
	e.says(e.planned("host.add", mesh.HostAddInput{Network: "office", HostID: "ctl"}), "not: - MTU 1320")
	if got := e.office().Network.MTU; got != 1320 {
		t.Errorf("without web-3 the MTU is %d, and nothing raises it", got)
	}

	// It may be a host that was there before that needs it by now.
	e.sql(`UPDATE wireguard_networks SET mtu = 1420`)
	e.settle(func(host string, o *controller.Observation) {
		if host == "web-2" {
			o.Addresses = []mesh.HostAddress{{Interface: "eth0", Address: netip.MustParsePrefix("203.0.113.2/24"), MTU: 1450, Default: true}}
		}
	})
	e.says(e.planned("host.add", mesh.HostAddInput{Network: "office", HostID: "ctl"}), "- MTU 1420", "+ MTU 1370, for web-2")
}

func TestApplyAsksNoHost(t *testing.T) {
	e := newEnv(t)
	p := e.planned("network.create", office("web-1", "web-2"))
	if slices.Sort(e.asked); !slices.Equal(e.asked, []string{"web-1", "web-2"}) {
		t.Fatalf("the plan asked %q", e.asked)
	}
	e.clock.Advance(10*time.Minute - time.Second)
	if v, err := e.apply(p); err != nil || v.State != core.StateCompleted {
		t.Fatalf("%v, %+v", err, v.Error)
	}
	if len(e.asked) != 2 {
		t.Errorf("the apply asked %q", e.asked[2:])
	}
}

// TestPlanAsksAnew: what a host said once is good for the apply of that plan,
// and not for the next one that a person makes.
func TestPlanAsksAnew(t *testing.T) {
	e := newEnv(t)
	const off = "  web-2's firewall is off: every port of it can be reached through this network"
	e.hosts["web-2"].check.Firewall.Active = false
	e.says(e.planned("network.create", office("web-1", "web-2")), off)
	e.hosts["web-2"].check.Firewall.Active = true
	e.clock.Advance(3 * time.Minute)
	p := e.planned("network.create", office("web-1", "web-2"))
	e.says(p, "not: "+off)
	if v, err := e.apply(p); err != nil || v.State != core.StateCompleted {
		t.Fatalf("%v, %+v", err, v.Error)
	}

	remove := mesh.NetworkDeleteInput{Network: "office"}
	id := e.column(`SELECT id FROM wireguard_networks`)
	get[mesh.HostList](e, "host.list", mesh.HostListInput{})
	e.clock.Advance(5 * time.Minute)
	e.hosts["web-1"].check.Networks = []mesh.HeldNetwork{{Network: id, Name: "office", SSHSessions: 2}}
	p = e.planned("network.delete", remove)
	e.says(p, "  2 SSH sessions through it would end")
	e.asked = nil
	if v, err := e.apply(p); err != nil || v.State != core.StateCompleted || len(e.asked) > 0 {
		t.Errorf("the apply asked %q and ended %v, %+v", e.asked, err, v.Error)
	}

	const other = "01KDHMZ8N0Q6M5R2V7T9X3W4YZ"
	stray := mesh.HostClearInput{Network: other, HostID: "web-3"}
	_, err := e.plan("host.clear", stray)
	e.refused(err, errcode.NotFound, "web-3 does not hold this network")
	e.hosts["web-3"].check.Networks = []mesh.HeldNetwork{{Network: other, Name: "lab"}}
	e.says(e.planned("host.clear", stray), "- web-3: wg-lab of the network lab, which is no part of this fleet, and its firewall rules")
}

func TestPlanWarnings(t *testing.T) {
	e := newEnv(t)
	e.hosts["web-1"].check.Docker = mesh.DockerPresent
	e.hosts["web-2"].check.Firewall.Active = false
	e.hosts["web-3"].check.Firewall = mesh.FirewallState{}
	e.host("home-1", "192.168.1.5/24", "198.51.100.4")
	e.host("home-2", "192.168.2.5/24", "10.0.0.9")
	e.host("home-3", "192.168.3.5/24", "10.0.0.9")
	in := office("web-1", "web-2", "web-3", "home-1", "home-2", "home-3")
	in.Hosts[4].Endpoint = "192.168.2.5"
	caution := []string{
		"  web-1 runs Docker: private addresses, this network's too, may reach published container ports as set on the Docker tab",
		"  web-2's firewall is off: every port of it can be reached through this network",
		"  web-3 has no firewall Darkpanel manages: open 51820/udp yourself, and every port it leaves open can be reached",
		"  home-1 is reached at 198.51.100.4, which is on none of its interfaces: this works only if its router or provider passes 51820/udp on",
	}
	e.says(e.planned("network.create", in), append(caution,
		"  home-2 and home-3 may not reach each other: the one address they have is private, and the other host is not in its network",
		"+ firewall rule on web-1, web-2, home-1 and home-2: allow 51820/udp for everybody")...)
	in.Hosts[4].Endpoint, in.Hosts[5].Endpoint = "none", "none"
	e.says(e.planned("network.create", in), "  home-2 and home-3 cannot reach each other: neither has an address")
	in.Hosts[4].Endpoint, in.Hosts[5].Endpoint = "192.168.2.5", "192.168.3.5"
	p := e.planned("network.create", in)
	e.says(p, "  home-2 and home-3 may not reach each other: their addresses are private and in different networks")

	in.Hosts = in.Hosts[:5]
	e.run("network.create", in)
	e.settle(nil)
	e.says(e.planned("host.add", mesh.HostAddInput{Network: "office", HostID: "home-3", Endpoint: "none"}),
		"  home-2 and home-3 may not reach each other: the one address they have is private, and the other host is not in its network",
		"not: "+caution[1])
	e.says(e.planned("device.add", mesh.DeviceAddInput{Network: "office", Name: "phone", Hosts: []string{"web-1", "web-2", "web-3", "home-1", "home-2"}}),
		append(caution, "+ device phone in office: 10.83.7.129, reaches open ports of web-1, web-2, web-3, home-1 and home-2",
			"  phone reaches home-2 only inside 192.168.2.0/24")...)

	// The network office has their port already.
	lab := office("ctl")
	lab.Name, lab.Range, lab.Port = "lab", "10.85.0.0/24", 51820
	e.run("network.create", lab)
	for i, host := range []string{"web-1", "web-2", "web-3", "home-1"} {
		p := e.planned("host.add", mesh.HostAddInput{Network: "lab", HostID: host})
		e.says(p, strings.ReplaceAll(caution[i], "51820", "51821"), "  "+host+" listens on 51821/udp: 51820/udp is in use there by the network office")
	}

	// More pairs than a plan names.
	many := office()
	many.Name, many.Range = "many", "10.84.0.0/24"
	for i := range 6 {
		name := fmt.Sprintf("lone-%d", i)
		e.host(name, fmt.Sprintf("192.168.%d.5/24", i+10), "10.0.0.9")
		many.Hosts = append(many.Hosts, mesh.HostChoice{HostID: name})
	}
	got := lines(e.planned("network.create", many))
	if last := got[len(got)-1]; last != "  and 5 more pairs" {
		t.Errorf("the plan for hosts without an address ends with %q", last)
	}
}

func TestAddOffline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // a silent host takes ten seconds
		e := newEnv(t)
		e.create("web-1")
		delete(e.sessions, "web-2")
		_, err := e.plan("host.add", mesh.HostAddInput{Network: "office", HostID: "web-2"})
		e.refused(err, errcode.InvalidInput, "/hostId web-2: offline")
		e.hosts["web-3"].mute = true
		_, err = e.plan("host.add", mesh.HostAddInput{Network: "office", HostID: "web-3"})
		e.refused(err, errcode.InvalidInput, "/hostId web-3: no answer")
		in := office("ctl", "web-2", "web-3")
		in.Name, in.Range = "lab", "10.84.0.0/24"
		_, err = e.plan("network.create", in)
		e.refused(err, errcode.InvalidInput, "/hosts/1 web-2: offline", "/hosts/2 web-3: no answer")
	})
}

func TestOldAgent(t *testing.T) {
	e := newEnv(t)
	e.sql(`UPDATE core_module_state SET available = 0, reason = 'not reported by the host yet' WHERE host_id = 'web-1' AND module_id = 'wireguard'`)
	e.sql(`UPDATE core_module_state SET enabled = 0 WHERE host_id = 'web-2' AND module_id = 'wireguard'`)
	const load = `this container's machine has not loaded WireGuard: run "modprobe wireguard" there`
	e.hosts["web-3"].check.Kernel = mesh.KernelContainer
	e.hosts["web-3"].check.Problems = []mesh.Problem{{Code: "wireguard.unsupported", Detail: load}}
	delete(e.sessions, "ctl")
	got := map[string]string{}
	for _, h := range get[mesh.HostList](e, "host.list", mesh.HostListInput{}).Hosts {
		got[h.Name] = h.State + ": " + h.Reason
	}
	for host, want := range map[string]string{
		"ctl": "offline: Offline", "web-1": "old: Update its agent", "web-2": "off: Turned off on this host",
		"web-3": "container: " + load,
	} {
		if got[host] != want {
			t.Errorf("%s reads %q, want %q", host, got[host], want)
		}
	}
	_, err := e.plan("network.create", office("web-1"))
	e.refused(err, errcode.InvalidInput, "/hosts/0 web-1: update its agent")
	_, err = e.plan("network.create", office("web-3"))
	e.refused(err, errcode.WireGuardUnsupported, "/hosts/0 web-3: "+load)
}

// TestHostList tells which hosts a network can take, and where it would reach
// them.
func TestHostList(t *testing.T) {
	e := newEnv(t)
	e.create("web-1")
	e.hosts["web-2"].check.Taken = []netip.Prefix{netip.MustParsePrefix("10.83.0.0/16")}
	got := map[string]string{}
	for _, h := range get[mesh.HostList](e, "host.list", mesh.HostListInput{Network: "office"}).Hosts {
		got[h.Name] = fmt.Sprint(h.State, ", ", h.Reason, ", ", h.Endpoints)
	}
	for host, want := range map[string]string{
		"web-1": "member, In this network already, [{203.0.113.1 own}]",
		"web-2": "refused, 10.83.7.0/24 overlaps 10.83.0.0/16, which this host already uses, [{203.0.113.2 own}]",
		"web-3": "ready, , [{203.0.113.3 own}]",
	} {
		if got[host] != want {
			t.Errorf("%s is %q, want %q", host, got[host], want)
		}
	}
}
