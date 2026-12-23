package wireguard

import (
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/wireguard/mesh"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// TestSupport: a host is judged by its files, and one without WireGuard is told
// what to do where. A read or a plan changes nothing, and so asks no more of the
// kernel than wg.List and wg.Read, which make it load no module.
func TestSupport(t *testing.T) {
	const container = `this container's machine has not loaded WireGuard: run "modprobe wireguard" there, and add wireguard to a file in its /etc/modules-load.d`
	const none = "the kernel of this host has no WireGuard. After a kernel update restart the host first"
	const dep = "lib/modules/7.0.14/modules.dep"
	for name, tt := range map[string]struct {
		loaded bool
		files  map[string]string
		kernel string
		want   string
	}{
		"loaded":                       {true, nil, mesh.KernelYes, ""},
		"a module that can be loaded":  {false, map[string]string{dep: "kernel/drivers/net/wireguard/wireguard.ko.zst: kernel/lib/crypto/libchacha.ko.zst\n"}, mesh.KernelYes, ""},
		"no module":                    {false, map[string]string{dep: "kernel/drivers/net/dummy.ko:\n"}, mesh.KernelNo, none},
		"the module of another kernel": {false, nil, mesh.KernelNo, none},
		"a container":                  {false, map[string]string{"run/systemd/container": "lxc"}, mesh.KernelContainer, container},
	} {
		m, in := newMachine(t), wantedOffice(t)
		if !tt.loaded {
			if err := os.Remove(filepath.Join(m.h.root, "sys/module/wireguard")); err != nil {
				t.Fatal(err)
			}
		}
		for file, text := range tt.files {
			m.file(file, text)
		}
		c := m.check(mesh.HostCheckInput{Name: "office"})
		_, err := interfaceApply{m.h}.Plan(t.Context(), m.env, in)
		m.status()
		if tt.want == "" {
			if err != nil || len(c.Problems) != 0 {
				t.Errorf("%s: %v, %+v", name, err, c.Problems)
			}
		} else {
			refusal(t, name, err, errcode.WireGuardUnsupported, tt.want)
			if len(c.Problems) != 1 || c.Problems[0] != (mesh.Problem{Code: "wireguard.unsupported", Detail: tt.want}) {
				t.Errorf("%s: the check says %+v", name, c.Problems)
			}
		}
		if c.Kernel != tt.kernel || len(m.applied) != 0 || m.steps != 0 {
			t.Errorf("%s: kernel %q, want %q; %d changes", name, c.Kernel, tt.kernel, m.steps)
		}
	}
}

// TestApplyRefusesRange: the range of a network stays clear of what the host
// uses and has to reach. A check says the same before anybody chose it.
func TestApplyRefusesRange(t *testing.T) {
	const holds = "10.83.7.0/24 holds 10.83.7.53, "
	at := netip.MustParseAddr("10.83.7.53")
	for name, tt := range map[string]struct {
		change func(m *machine, in *mesh.InterfaceApplyInput)
		want   string
	}{
		"a route of another table": {func(m *machine, _ *mesh.InterfaceApplyInput) {
			m.extra = []netstat.Route{{Type: "unicast", Table: 52, Dst: netip.MustParsePrefix("10.83.0.0/16"), OutIface: "tailscale0"}}
		}, "10.83.7.0/24 overlaps 10.83.0.0/16, which this host already uses"},
		"an interface": {func(m *machine, _ *mesh.InterfaceApplyInput) {
			m.ifaces = append(m.ifaces, netstat.Interface{Name: "eth1", Addrs: prefixes("10.83.7.200/25")})
		}, "10.83.7.0/24 overlaps 10.83.7.128/25, which this host already uses"},
		"a Docker network": {func(m *machine, _ *mesh.InterfaceApplyInput) {
			m.noDocker, m.docker = false, []dockerapi.Network{{Name: "shop", IPAM: dockerapi.IPAM{Config: []dockerapi.IPAMConfig{{Subnet: netip.MustParsePrefix("10.83.0.0/20")}}}}}
		}, "10.83.7.0/24 overlaps 10.83.0.0/20, which this host already uses"},
		"a gateway": {func(m *machine, _ *mesh.InterfaceApplyInput) {
			m.extra = []netstat.Route{{Type: "unicast", Dst: netip.MustParsePrefix("0.0.0.0/0"), Gateway: at, OutIface: "eth0"}}
		}, holds + "a gateway of this host"},
		"a DNS server": {func(m *machine, _ *mesh.InterfaceApplyInput) {
			m.file("etc/resolv.conf", "# made by hand\nsearch example.net\nnameserver 127.0.0.53\nnameserver 10.83.7.53\n")
		}, holds + "a DNS server of this host"},
		"a DNS server behind systemd-resolved": {func(m *machine, _ *mesh.InterfaceApplyInput) {
			m.file("run/systemd/resolve/resolv.conf", "nameserver 10.83.7.53\n")
		}, holds + "a DNS server of this host"},
		"the controller": {func(m *machine, _ *mesh.InterfaceApplyInput) {
			m.sockets = append(m.sockets, socket("tcp", "203.0.113.7:40001", "10.83.7.53:8443", agentPID, "darkpanel"))
		}, holds + "the controller"},
		"the controller by its name": {func(m *machine, _ *mesh.InterfaceApplyInput) { m.env.ControllerAddrs = []string{"10.83.7.53"} }, holds + "the controller"},
		"an SSH client": {func(m *machine, _ *mesh.InterfaceApplyInput) {
			m.sockets = append(m.sockets, socket("tcp", "203.0.113.7:22", "10.83.7.53:50000", 301, "sshd"))
		}, holds + "the client of an SSH session"},
		"a peer's address": {func(_ *machine, in *mesh.InterfaceApplyInput) {
			in.Peers[0].Endpoint = netip.AddrPortFrom(at, 51820)
		}, holds + "the address of web-2"},
		"half of the internet": {func(m *machine, _ *mesh.InterfaceApplyInput) {
			m.extra = []netstat.Route{{Type: "unicast", Dst: netip.MustParsePrefix("0.0.0.0/1"), OutIface: "tun0"}}
		}, ""},
	} {
		m, in := newMachine(t), wantedOffice(t)
		if err := os.MkdirAll(filepath.Join(m.h.root, "etc"), 0o700); err != nil {
			t.Fatal(err)
		}
		tt.change(m, &in)
		_, err := interfaceApply{m.h}.Plan(t.Context(), m.env, in)
		problems := m.check(mesh.HostCheckInput{Range: netip.MustParsePrefix("10.83.7.0/24")}).Problems
		if tt.want == "" {
			if err != nil || len(problems) != 0 {
				t.Errorf("%s: %v, %+v; want it taken", name, err, problems)
			}
			continue
		}
		refusal(t, name, err, errcode.WireGuardRangeInUse, tt.want)
		if name != "a peer's address" && (len(problems) != 1 || problems[0].Detail != tt.want) {
			t.Errorf("%s: the check says %+v, want %q", name, problems, tt.want)
		}
	}
	// The interface is gone, but a session through it still seems to stand.
	m, in := member(t)
	if err := m.Stop(t.Context(), unitName("office")); err != nil {
		t.Fatal(err)
	}
	m.sockets = append(m.sockets, socket("tcp", "10.83.7.1:22", "10.83.7.130:50000", 301, "sshd"), socket("tcp", "10.83.7.1:40000", "10.83.7.1:8443", agentPID, "darkpanel"))
	if _, err := m.set(in); err != nil {
		t.Errorf("an interface that was there before is not brought back: %v", err)
	}
}

// TestApplyRefusesAgents: where the controller runs, a range is also kept clear
// of everybody who is connected to it.
func TestApplyRefusesAgents(t *testing.T) {
	somebody := netip.MustParseAddr("10.83.7.53")
	for name, tt := range map[string]struct {
		guard   *core.GuardContext
		refresh *core.GuardContext
		client  bool // the controller has accepted a connection from there
		code    errcode.Code
		want    string
	}{
		"an agent":              {&core.GuardContext{AgentsComplete: true, AgentPeers: []netip.Addr{somebody}}, nil, false, errcode.WireGuardRangeInUse, "where an agent comes from"},
		"an agent of the apply": {&core.GuardContext{AgentsComplete: true}, &core.GuardContext{AgentsComplete: true, AgentPeers: []netip.Addr{somebody}}, false, errcode.WireGuardRangeInUse, "where an agent comes from"},
		"the browser":           {&core.GuardContext{AgentsComplete: true, Client: &core.Peer{Addr: somebody}}, nil, false, errcode.WireGuardRangeInUse, "the address your browser comes from"},
		"another client":        {&core.GuardContext{AgentsComplete: true}, nil, true, errcode.WireGuardRangeInUse, "where a client of the controller comes from"},
		"not everybody known":   {&core.GuardContext{}, nil, false, errcode.WireGuardAgentsUnknown, "the controller cannot tell now who is connected to it"},
		"nobody known":          {nil, nil, false, errcode.WireGuardAgentsUnknown, "the controller cannot tell now who is connected to it"},
	} {
		for _, here := range []bool{true, false} {
			m, in := newMachine(t), wantedOffice(t)
			if here {
				m.controller = core.UnitState{LoadState: "loaded", ActiveState: "active", MainPID: controllerPID}
			}
			m.sockets = append(m.sockets, socket("tcp", "0.0.0.0:443", "", controllerPID, "darkpanel"))
			if tt.client {
				m.sockets = append(m.sockets, socket("tcp", "203.0.113.7:443", "10.83.7.53:50000", controllerPID, "darkpanel"))
			}
			in.Guard, m.env.Call.GuardRefresh = tt.guard, tt.refresh
			_, err := interfaceApply{m.h}.Plan(t.Context(), m.env, in)
			if !here {
				if err != nil {
					t.Errorf("%s, on another host: %v", name, err)
				}
				continue
			}
			refusal(t, name, err, tt.code, tt.want)
		}
	}
}

func FuzzNameservers(f *testing.F) {
	for _, s := range []string{"nameserver 10.0.0.53\n", "nameserver fe80::1%eth0\nnameserver ::ffff:10.0.0.1", "nameserver", "options edns0\r\nnameserver\t9.9.9.9 # quad9", "search a b"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, conf string) {
		got := nameservers(conf)
		if len(got) > strings.Count(conf, "nameserver") {
			t.Fatalf("%d servers in %q", len(got), conf)
		}
		for _, a := range got {
			if !a.IsValid() || a.Zone() != "" || a.Is4In6() {
				t.Errorf("%q has the server %s", conf, a)
			}
		}
	})
}
