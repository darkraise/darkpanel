package firewall

import (
	"bytes"
	"context"
	"encoding/json"
	"net/netip"
	"reflect"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/guard"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

// The rules of a WireGuard network, as firewall.rules.apply is sent them.
var (
	wgPort = model.Rule{ID: "0WG00000000000000000000001", Action: model.ActionAllow, Direction: model.DirIn, Proto: model.ProtoUDP,
		From: model.Any, To: model.Any, ToPort: "51820", Family: model.FamilyBoth}
	wgHosts = model.Rule{ID: "0WG00000000000000000000002", Action: model.ActionAllow, Direction: model.DirIn, Proto: model.ProtoAny,
		From: "10.83.7.0/25", To: model.Any, InIface: "wg-office", Family: model.FamilyV4}
	wgDevices = model.Rule{ID: "0WG00000000000000000000003", Action: model.ActionAllow, Direction: model.DirIn, Proto: model.ProtoAny,
		From: "10.83.7.128/25", To: model.Any, InIface: "wg-office", Family: model.FamilyV4}
)

// wgManual is what "ufw allow 51820/udp" adds.
var wgManual = model.Rule{Action: model.ActionAllow, Direction: model.DirIn, Proto: model.ProtoUDP, From: model.Any, To: model.Any,
	ToPort: "51820", Family: model.FamilyBoth, Origin: model.OriginManual}

// wgUFW adds the rules with ufw.
func wgUFW(t *testing.T, h *e2eHost, rules ...model.Rule) {
	t.Helper()
	for _, r := range rules {
		if res := h.ufw(model.AddArgs(r)); res.ExitCode != 0 {
			t.Fatalf("ufw %q: %s", model.AddArgs(r), res.Stderr)
		}
	}
}

func TestHeldRules(t *testing.T) {
	rename := func(r model.Rule, id, label string) model.Rule {
		r.ID, r.Comment = id, label
		return r
	}
	moved, half := wgPort, wgPort
	moved.ToPort, half.Family = "51821", model.FamilyV6
	stray := rename(wgDevices, "0WG00000000000000000000009", "WireGuard lab")
	asked := []model.Rule{wgPort, wgHosts, wgDevices}
	for _, tt := range []struct {
		name, golden string
		held         []model.Rule
		then         func(h *e2eHost)
		want         string // of port, hosts and devices
		strays       []string
	}{
		{"as they were sent", "rules", []model.Rule{rename(wgPort, wgPort.ID, "WireGuard office"), rename(wgHosts, wgHosts.ID, "WireGuard office")}, nil, "held held missing", nil},
		{"a manual rule and one of the Firewall page", "rules", []model.Rule{wgManual, rename(wgHosts, "01J00000000000000000000077", "my own")}, nil, "other other missing", nil},
		{"another content under the id", "rules", []model.Rule{rename(moved, wgPort.ID, "WireGuard office")}, nil, "changed missing missing", nil},
		{"the same beside a manual rule", "rules", []model.Rule{rename(moved, wgPort.ID, "WireGuard office"), wgManual}, nil, "changed missing missing", nil},
		{"a rule that nobody asked about", "rules", []model.Rule{stray}, nil, "missing missing missing", []string{stray.ID}},
		{"somebody deleted the IPv6 half", "rules", []model.Rule{wgPort}, func(h *e2eHost) { h.ufw(model.DeleteArgs(half)) }, "part missing missing", nil},
		{"IPV6=no, as they were sent", "ipv6no", []model.Rule{wgPort, wgHosts}, nil, "held held missing", nil},
		{"IPV6=no, a manual rule", "ipv6no", []model.Rule{wgManual}, nil, "other missing missing", nil},
		{"IPV6=no when they were sent, and yes now", "ipv6no", []model.Rule{wgPort, wgHosts}, func(h *e2eHost) {
			h.write("/etc/default/ufw", bytes.Replace(h.config().Files["/etc/default/ufw"].Data, []byte("IPV6=no"), []byte("IPV6=yes"), 1))
		}, "part held missing", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newE2EHost(t, tt.golden, tt.golden)
			h.write(ufwPath, nil)
			wgUFW(t, h, tt.held...)
			if tt.then != nil {
				tt.then(h)
			}
			got, err := h.fw().heldRules(asked, "0WG0")
			if err != nil {
				t.Fatal(err)
			}
			if held := strings.Join([]string{got.Rules[wgPort.ID], got.Rules[wgHosts.ID], got.Rules[wgDevices.ID]}, " "); held != tt.want || !got.Installed || !got.Active {
				t.Errorf("held %q on %+v, want %q", held, got, tt.want)
			}
			var strays []string
			for _, r := range got.Strays {
				strays = append(strays, r.ID)
			}
			if !reflect.DeepEqual(strays, tt.strays) {
				t.Errorf("strays %q, want %q", strays, tt.strays)
			}
		})
	}
	t.Run("without UFW", func(t *testing.T) {
		got, err := fw{d: brNoUFW(t).deps()}.heldRules(asked[:1], "0WG0")
		if want := (Held{Rules: map[string]string{wgPort.ID: RuleMissing}}); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("held = %+v, %v; want %+v", got, err, want)
		}
	})
}

func TestAdmits(t *testing.T) {
	for _, tt := range []struct {
		name, rule, from string
		want             bool
	}{
		{"a peer that may come in", "-A INPUT -i eth0 -p udp -m udp --dport 51820 -j ACCEPT", "203.0.113.7", true},
		{"a peer on another interface than the rule's", "-A INPUT -i eth1 -p udp -m udp --dport 51820 -j ACCEPT", "203.0.113.7", false},
		{"the internet", "-A INPUT -p udp -m udp --dport 51820 -j ACCEPT", "0.0.0.0", true},
		{"the internet where one peer may come in", "-A INPUT -s 203.0.113.7/32 -p udp -m udp --dport 51820 -j ACCEPT", "0.0.0.0", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newFakeHost(t)
			h.loaded.V4 = fhParse(t, "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT ACCEPT [0:0]\n"+tt.rule+"\nCOMMIT\n")
			d := xvDeps(h, newFakeDocker(), nil)
			d.interfaces = func() ([]netstat.Interface, error) {
				return append(xvIfaces(), netstat.Interface{Index: 4, Name: "eth1", Up: true, Addrs: []netip.Prefix{netip.MustParsePrefix("10.1.0.1/24")}}), nil
			}
			d.routeGet = func(netstat.RouteQuery) (netstat.Route, error) { return xvRoute("0.0.0.0/0", "eth0"), nil }
			got, err := fw{d: d}.admits(context.Background(), h.env(), "udp", netip.MustParseAddr(tt.from), 51820)
			if err != nil || got != tt.want {
				t.Errorf("admits = %v, %v; want %v", got, err, tt.want)
			}
			if tt.from != "0.0.0.0" {
				return
			}
			// A host of a private network without a way out.
			d.interfaces = func() ([]netstat.Interface, error) {
				return []netstat.Interface{{Index: 2, Name: "eth0", Up: true, Addrs: []netip.Prefix{netip.MustParsePrefix("10.0.0.5/24")}}}, nil
			}
			d.routes = func(netstat.Family) ([]netstat.Route, error) {
				return []netstat.Route{xvRoute("10.0.0.0/24", "eth0")}, nil
			}
			if got, err := (fw{d: d}).admits(context.Background(), h.env(), "udp", netip.IPv4Unspecified(), 51820); err == nil {
				t.Errorf("where the internet reaches nothing admits = %v, want an error", got)
			}
		})
	}
}

// TestRulesApplyIPv6Off: with IPV6=no UFW keeps the IPv4 half of a rule for both
// families, which the next push finds, and a manual rule holds it as well.
func TestRulesApplyIPv6Off(t *testing.T) {
	raw, err := json.Marshal(RulesApplyInput{Label: "WireGuard office", Add: []model.Rule{wgPort}, KeepManual: true})
	if err != nil {
		t.Fatal(err)
	}
	apply := func(t *testing.T, h *e2eHost) []string {
		t.Helper()
		env := h.env()
		env.ChangeID, env.Effects = ruChange, &fhJournal{}
		plan, _ := ruApply(t, env, h.fw().rulesApply(), string(raw))
		if !plan.Guards[0].OK {
			t.Errorf("guard %+v, want it to pass", plan.Guards[0])
		}
		return acDiff(plan)
	}

	h := newE2EHost(t, "ipv6no", "ipv6no")
	if diff := apply(t, h); len(diff) != 1 || !strings.HasPrefix(diff[0], "+ rule "+wgPort.ID+": ") {
		t.Errorf("the first push plans %q, want the rule added", diff)
	}
	if again, err := e2ePlan(t, h, "firewall.rules.apply", string(raw)); err != nil || len(again.Diff) != 0 {
		t.Errorf("the second push plans %q, %v; want nothing", acDiff(again), err)
	}

	h = newE2EHost(t, "ipv6no", "ipv6no")
	wgUFW(t, h, wgManual)
	before := h.config().Files["/etc/ufw/user.rules"]
	if diff := apply(t, h); len(diff) != 1 || !strings.Contains(diff[0], wgPort.ID+" left out: manual rule ") {
		t.Errorf("beside a manual rule the push plans %q, want the rule left out", diff)
	}
	if after := h.config().Files["/etc/ufw/user.rules"]; string(after.Data) != string(before.Data) {
		t.Errorf("the manual rule changed:\n%s", after.Data)
	}
}

// rwNet is a host that an SSH session reaches through wg-office and that only
// connects out to its peer, so its port is closed.
type rwNet struct{ e2eNet }

func (rwNet) Sockets() ([]netstat.Socket, error) {
	sshd := []netstat.Process{{PID: 700, Comm: "sshd"}}
	return []netstat.Socket{
		{Proto: netstat.ProtoTCP, State: netstat.StateListen, Local: netip.MustParseAddrPort("0.0.0.0:22"), Processes: sshd},
		{Proto: netstat.ProtoTCP, State: netstat.StateEstablished, Local: netip.MustParseAddrPort("10.83.7.1:22"),
			Remote: netip.MustParseAddrPort("10.83.7.2:50000"), Processes: sshd},
	}, nil
}

func (rwNet) Interfaces() ([]netstat.Interface, error) {
	ifaces, _ := e2eNet{}.Interfaces()
	return append(ifaces, netstat.Interface{Index: 3, Name: "wg-office", Up: true, Addrs: []netip.Prefix{netip.MustParsePrefix("10.83.7.1/24")}}), nil
}

func (rwNet) RouteGet(q netstat.RouteQuery) (netstat.Route, error) {
	if !netip.MustParsePrefix("10.83.7.0/24").Contains(q.Dst) {
		return e2eNet{}.RouteGet(q)
	}
	return netstat.Route{Type: "unicast", PrefSrc: netip.MustParseAddr("10.83.7.1"), OutIface: "wg-office"}, nil
}

func (rwNet) WireGuards() ([]wg.Device, error) {
	return []wg.Device{{Name: "wg-office", Port: 51820, Up: true, Addresses: []netip.Prefix{netip.MustParsePrefix("10.83.7.1/24")},
		Peers: []wg.Peer{{Endpoint: netip.MustParseAddrPort("198.51.100.2:51820"), Allowed: []netip.Prefix{netip.MustParsePrefix("10.83.7.2/32")}}}}}, nil
}

// rwController is rwNet as the host of a controller, which listens at its
// address of Tailscale as well.
type rwController struct{ rwNet }

func (rwController) Sockets() ([]netstat.Socket, error) { return nil, nil }

func (rwController) Interfaces() ([]netstat.Interface, error) {
	ifaces, _ := rwNet{}.Interfaces()
	return append(ifaces, netstat.Interface{Index: 9, Name: "tailscale0", Up: true, Addrs: []netip.Prefix{netip.MustParsePrefix("100.101.1.1/32")}}), nil
}

// TestRevertWireGuard: neither the closed port of a tunnel that carries a session
// nor a listener that the client in the tunnel does not use makes a revert
// restore the whole snapshot over a manual edit; a session that is cut does.
func TestRevertWireGuard(t *testing.T) {
	agent := &core.GuardContext{Complete: true, AgentPeers: []netip.Addr{netip.MustParseAddr("10.83.7.2")},
		AgentListen: []netip.AddrPort{netip.MustParseAddrPort("10.83.7.1:7443"), netip.MustParseAddrPort("100.101.1.1:7443")}}
	for name, tt := range map[string]struct {
		host     guard.Host
		agent    *core.GuardContext
		rule     string
		override bool
	}{
		"the session passes":        {rwNet{}, nil, "-A INPUT -i wg-office -p tcp -m tcp --dport 22 -j ACCEPT", false},
		"the session was cut":       {rwNet{}, nil, "-A INPUT -i eth0 -p tcp -m tcp --dport 22 -j ACCEPT", true},
		"the agent of another host": {rwController{}, agent, "-A INPUT -i wg-office -p tcp -m tcp --dport 7443 -j ACCEPT", false},
		"that agent was cut":        {rwController{}, agent, "-A INPUT -i eth0 -p tcp -m tcp --dport 7443 -j ACCEPT", true},
	} {
		t.Run(name, func(t *testing.T) {
			h, snap := rvTestSetup(t)
			rvTestRemoveOwnRule(h)
			h.loaded = fwstate.Loaded{Variant: "nft", V6: fhParse(t, fhSave),
				V4: fhParse(t, "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT ACCEPT [0:0]\n"+tt.rule+"\nCOMMIT\n")}
			h.sysctl["net/ipv4/conf/wg-office/rp_filter"], h.sysctl["net/ipv4/conf/tailscale0/rp_filter"] = "0", "0"
			d, env := h.deps(), h.env()
			check := lockoutVia(guard.Checker{Host: tt.host}.Check)
			d.lockout = func(ctx context.Context, env core.Env, st fwstate.Loaded, _ *core.GuardContext) (bool, string, error) {
				return check(ctx, env, st, tt.agent)
			}
			env.Units = e2eUnits{}
			out, err := revert(context.Background(), env, d, []byte(snap.ID))
			if err != nil {
				t.Fatal(err)
			}
			if out.Override != tt.override {
				t.Errorf("override = %v (%s), want %v", out.Override, out.Detail, tt.override)
			}
		})
	}
}
