package firewall

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/model"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
	"github.com/darkraise/darkpanel/internal/platform/wg"
)

func xvAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

func xvSocket(proto netstat.Proto, local string, comm string) netstat.Socket {
	state := netstat.StateListen
	if proto == netstat.ProtoUDP {
		state = netstat.StateClose
	}
	s := netstat.Socket{Proto: proto, Local: netip.MustParseAddrPort(local), State: state}
	if comm != "" {
		s.Processes = []netstat.Process{{PID: 100, Comm: comm}}
	}
	return s
}

// xvIfaces are the host's interfaces: loopback, eth0 with one address of
// each family and a link-local IPv6 address, and docker0.
func xvIfaces() []netstat.Interface {
	return []netstat.Interface{
		{Index: 1, Name: "lo", Up: true, Running: true, Loopback: true, Addrs: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/8"), netip.MustParsePrefix("::1/128")}},
		{Index: 2, Name: "eth0", Up: true, Running: true, Addrs: []netip.Prefix{
			netip.MustParsePrefix("fe80::1/64"), netip.MustParsePrefix("192.0.2.10/24"), netip.MustParsePrefix("2001:db8::10/64")}},
		{Index: 3, Name: "docker0", Up: true, Running: true, Addrs: []netip.Prefix{netip.MustParsePrefix("172.17.0.1/16")}},
	}
}

// xvRoute is an entry of the main table through iface.
func xvRoute(dst, iface string) netstat.Route {
	return netstat.Route{Type: "unicast", Table: 254, Dst: netip.MustParsePrefix(dst), OutIface: iface}
}

// xvRoutes are the host's routes: the default ones leave through eth0.
func xvRoutes(f netstat.Family) ([]netstat.Route, error) {
	if f == netstat.IPv4 {
		return []netstat.Route{xvRoute("0.0.0.0/0", "eth0"), xvRoute("192.0.2.0/24", "eth0"), xvRoute("172.17.0.0/16", "docker0")}, nil
	}
	return []netstat.Route{xvRoute("::/0", "eth0"), xvRoute("2001:db8::/64", "eth0")}, nil
}

const (
	xvSaveV4 = `*nat
:PREROUTING ACCEPT [0:0]
-A PREROUTING -p tcp -m tcp --dport 8080 -j DNAT --to-destination 172.17.0.2:80
COMMIT
*filter
:INPUT DROP [0:0]
:FORWARD DROP [0:0]
:OUTPUT ACCEPT [0:0]
-A INPUT -i lo -j ACCEPT
-A INPUT -p tcp -m tcp --dport 22 -j ACCEPT
-A FORWARD -d 172.17.0.2/32 -p tcp -m tcp --dport 80 -j ACCEPT
COMMIT
`
	xvSaveV6 = `*filter
:INPUT DROP [0:0]
:FORWARD DROP [0:0]
:OUTPUT ACCEPT [0:0]
-A INPUT -i lo -j ACCEPT
-A INPUT -p tcp -m tcp --dport 22 -j ACCEPT
COMMIT
`
)

func xvLoaded(t *testing.T) fwstate.Loaded {
	t.Helper()
	return fwstate.Loaded{Variant: "nft", V4: fhParse(t, xvSaveV4), V6: fhParse(t, xvSaveV6),
		Sysctl: map[string]string{"net/ipv4/ip_forward": "1", "net/ipv6/conf/all/forwarding": "1"}}
}

// xvDocker is Docker with web (8080 on both families, 127.0.0.1:8081, one
// IPv4 address) and api (9090 on IPv4 only, no proxy socket).
func xvDocker() dockerState {
	web := dockerfw.Container{ID: "c1", Name: "web",
		Ports: []dockerfw.Published{
			{HostAddr: xvAddr("0.0.0.0"), HostPort: 8080, ContainerPort: 80, Proto: "tcp"},
			{HostAddr: xvAddr("::"), HostPort: 8080, ContainerPort: 80, Proto: "tcp"},
			{HostAddr: xvAddr("127.0.0.1"), HostPort: 8081, ContainerPort: 80, Proto: "tcp"},
		},
		Endpoints: []dockerfw.Endpoint{{Network: "bridge", Bridge: "docker0", Addr4: xvAddr("172.17.0.2")}}}
	api := dockerfw.Container{ID: "c2", Name: "api",
		Ports:     []dockerfw.Published{{HostAddr: xvAddr("0.0.0.0"), HostPort: 9090, ContainerPort: 80, Proto: "tcp"}},
		Endpoints: []dockerfw.Endpoint{{Network: "bridge", Bridge: "docker0", Addr4: xvAddr("172.17.0.3")}}}
	return dockerState{
		available: true,
		cfg:       dockerConfig{Settings: dockerfw.DefaultSettings()},
		facts: dockerfw.Facts{
			Containers: []dockerfw.Container{api, web},
			Networks: []dockerfw.Network{{ID: "b1", Name: "bridge", Driver: "bridge", Bridge: "docker0",
				Subnets: []netip.Prefix{netip.MustParsePrefix("172.17.0.0/16")}}},
		},
	}
}

func xvSockets() []netstat.Socket {
	established := xvSocket(netstat.ProtoTCP, "192.0.2.10:22", "sshd")
	established.State = netstat.StateEstablished
	return []netstat.Socket{
		xvSocket(netstat.ProtoTCP, "0.0.0.0:22", "sshd"),
		xvSocket(netstat.ProtoTCP, "[::]:22", "sshd"),
		xvSocket(netstat.ProtoUDP, "0.0.0.0:123", "chronyd"),
		xvSocket(netstat.ProtoTCP, "[::]:3000", "node"),
		xvSocket(netstat.ProtoTCP, "[::ffff:192.0.2.10]:3306", "mysqld"),
		xvSocket(netstat.ProtoTCP, "127.0.0.1:5432", "postgres"),
		xvSocket(netstat.ProtoTCP, "0.0.0.0:7777", "docker-proxy"),
		xvSocket(netstat.ProtoTCP, "0.0.0.0:8080", "docker-proxy"),
		xvSocket(netstat.ProtoTCP, "[::]:8080", "docker-proxy"),
		established,
		xvSocket(netstat.ProtoTCP, "0.0.0.0:0", "sshd"),
	}
}

func xvInput(t *testing.T) exposureInput {
	t.Helper()
	return exposureInput{
		cfg: fwstate.Config{}, cur: xvLoaded(t), st: xvDocker(), sockets: xvSockets(), ifaces: xvIfaces(),
		routeGet: func(q netstat.RouteQuery) (netstat.Route, error) {
			return netstat.Route{}, fmt.Errorf("route to %s asked for", q.Dst)
		},
	}
}

func xvClass(r ExposureRow, name string) exposure.Verdict {
	for _, c := range r.Classes {
		if c.Class == name {
			return c
		}
	}
	return exposure.Verdict{Class: "(missing)"}
}

// xvLine summarizes a row: the key, the process, the merged container and
// the internet and localhost verdicts.
func xvLine(r ExposureRow) string {
	ctr := "-"
	if c := r.Container; c != nil {
		host := "all"
		if c.Binding.HostAddr.IsValid() {
			host = c.Binding.HostAddr.String()
		}
		ctr = fmt.Sprintf("%s>%d host=%s proxied=%t", c.Name, c.ContainerPort, host, c.Proxied)
	}
	return fmt.Sprintf("%s %s:%d %s proc=%q ctr=%s internet=%s localhost=%s",
		r.Proto, r.Addr, r.Port, r.Family, r.Process, ctr, xvClass(r, "internet").Verdict, xvClass(r, "localhost").Verdict)
}

// TestXvRows: listening sockets and published ports become one row each in
// port order; a docker-proxy socket merges into its container's binding,
// an unmatched one stays a process, a published port without a socket is
// listed, IPv4-mapped addresses are unmapped and sockets that do not listen
// are skipped. Each row carries the evaluator's verdicts for the loaded rules.
func TestXvRows(t *testing.T) {
	rows := exposureRows(xvInput(t))
	got := make([]string, len(rows))
	for i, r := range rows {
		got[i] = xvLine(r)
	}
	want := []string{
		`tcp 0.0.0.0:22 v4 proc="sshd" ctr=- internet=open localhost=open`,
		`tcp :::22 v6 proc="sshd" ctr=- internet=open localhost=open`,
		`udp 0.0.0.0:123 v4 proc="chronyd" ctr=- internet=filtered localhost=open`,
		`tcp 0.0.0.0:3000 v4 proc="node" ctr=- internet=filtered localhost=open`,
		`tcp :::3000 v6 proc="node" ctr=- internet=filtered localhost=open`,
		`tcp 192.0.2.10:3306 v4 proc="mysqld" ctr=- internet=filtered localhost=open`,
		`tcp 127.0.0.1:5432 v4 proc="postgres" ctr=- internet=closed localhost=open`,
		`tcp 0.0.0.0:7777 v4 proc="docker-proxy" ctr=- internet=filtered localhost=open`,
		`tcp 0.0.0.0:8080 v4 proc="" ctr=web>80 host=all proxied=false internet=open localhost=open`,
		`tcp :::8080 v6 proc="" ctr=web>80 host=all proxied=true internet=filtered localhost=open`,
		`tcp 127.0.0.1:8081 v4 proc="" ctr=web>80 host=127.0.0.1 proxied=false internet=closed localhost=open`,
		`tcp 0.0.0.0:9090 v4 proc="" ctr=api>80 host=all proxied=false internet=filtered localhost=open`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("rows\n got %q\nwant %q", got, want)
	}
}

func TestXvRowDetails(t *testing.T) {
	rows := exposureRows(xvInput(t))
	byKey := map[string]ExposureRow{}
	for _, r := range rows {
		byKey[fmt.Sprintf("%s/%s/%d", r.Proto, r.Family, r.Port)] = r
	}
	ssh := byKey["tcp/v4/22"]
	if got, want := xvClass(ssh, "internet").DecidedBy, "filter/INPUT#2: -A INPUT -p tcp -m tcp --dport 22 -j ACCEPT"; got != want {
		t.Errorf("internet decidedBy %q, want %q", got, want)
	}
	if lo := xvClass(byKey["tcp/v4/5432"], "internet"); lo.DecidedBy != "bound to loopback" {
		t.Errorf("loopback row decidedBy %q, want bound to loopback", lo.DecidedBy)
	}
	web := byKey["tcp/v4/8080"].Container
	want := dockerfw.Binding{Selector: "web", HostPort: 8080, Proto: "tcp"}
	if web == nil || web.Binding != want {
		t.Errorf("web binding %+v, want %+v: a wildcard publication has no host address", web, want)
	}
	for _, r := range rows {
		if r.Classes == nil {
			t.Errorf("row %s/%d has nil classes", r.Proto, r.Port)
		}
	}
}

// TestXvShieldsUp: with a tailscale0 interface up, the tailnet class is the
// host firewall's verdict, and closed by shields-up when tailscaled has them on.
func TestXvShieldsUp(t *testing.T) {
	in := xvInput(t)
	in.sockets = []netstat.Socket{xvSocket(netstat.ProtoTCP, "0.0.0.0:22", "sshd")}
	in.ifaces = append(in.ifaces, netstat.Interface{Index: 9, Name: "tailscale0", Up: true, Running: true,
		Addrs: []netip.Prefix{netip.MustParsePrefix("100.64.0.5/32")}})
	open := xvClass(exposureRows(in)[0], "tailnet")
	if open.Verdict != "open" || open.Note != "host firewall; tailnet policy not evaluated" {
		t.Errorf("tailnet %+v, want open with the host firewall note", open)
	}
	in.shieldsUp = true
	closed := xvClass(exposureRows(in)[0], "tailnet")
	if closed.Verdict != "closed" || closed.DecidedBy != "Tailscale shields-up" {
		t.Errorf("tailnet %+v, want closed by shields-up", closed)
	}
}

func TestXvRoute(t *testing.T) {
	var asked []netstat.RouteQuery
	routeGet := func(q netstat.RouteQuery) (netstat.Route, error) {
		asked = append(asked, q)
		switch q.Dst.String() {
		case "198.51.100.4":
			return netstat.Route{Type: "unicast", OutIface: "eth1"}, nil
		case "198.51.100.5":
			return netstat.Route{Type: "unicast"}, nil
		case "198.51.100.6":
			return netstat.Route{Type: "local"}, nil
		}
		return netstat.Route{}, errors.New("no route")
	}
	nets := []dockerfw.Network{{Name: "bridge", Bridge: "docker0", Subnets: []netip.Prefix{netip.MustParsePrefix("172.17.0.0/16")}}}
	sysctl := map[string]string{"net/ipv4/ip_forward": "1", "net/ipv6/conf/all/forwarding": "0"}
	route := exposureRoute(routeGet, xvIfaces(), nets, sysctl)
	for _, tt := range []struct {
		name      string
		p         fwstate.Packet
		path, out string
		err       string
		asks      int
	}{
		{"a host address", fwstate.Packet{Path: "forward", Dst: xvAddr("192.0.2.10")}, "input", "", "", 0},
		{"an IPv4-mapped host address", fwstate.Packet{Path: "forward", Dst: xvAddr("::ffff:192.0.2.10")}, "input", "", "", 0},
		{"loopback from output", fwstate.Packet{Path: "output", Dst: xvAddr("127.0.0.1")}, "output", "lo", "", 0},
		{"a Docker subnet needs no lookup", fwstate.Packet{Path: "forward", Dst: xvAddr("172.17.0.2")}, "forward", "docker0", "", 0},
		{"another address looks the route up", fwstate.Packet{Path: "forward", Src: xvAddr("203.0.113.7"), InIface: "eth0", Dst: xvAddr("198.51.100.4")}, "forward", "eth1", "", 1},
		{"a local route", fwstate.Packet{Path: "forward", Dst: xvAddr("198.51.100.6")}, "input", "", "", 1},
		{"a route with no single interface", fwstate.Packet{Path: "forward", Dst: xvAddr("198.51.100.5")}, "", "", "no single out-interface", 1},
		{"a lookup that fails", fwstate.Packet{Path: "forward", Dst: xvAddr("198.51.100.9")}, "", "", "no route", 1},
		{"an output route", fwstate.Packet{Path: "output", Src: xvAddr("192.0.2.10"), Dst: xvAddr("198.51.100.4")}, "output", "eth1", "", 1},
		{"forwarding off for IPv6", fwstate.Packet{Path: "forward", Dst: xvAddr("2001:db8:1::5")}, "", "", "forwarding is off", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			asked = nil
			path, out, err := route(tt.p)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("err = %v, want one containing %q", err, tt.err)
				}
			} else if err != nil || path != tt.path || out != tt.out {
				t.Fatalf("route = %q, %q, %v; want %q, %q", path, out, err, tt.path, tt.out)
			}
			if len(asked) != tt.asks {
				t.Errorf("asked the kernel %d times, want %d", len(asked), tt.asks)
			}
		})
	}
	asked = nil
	if _, _, err := route(fwstate.Packet{Path: "forward", Src: xvAddr("203.0.113.7"), InIface: "eth0", Mark: 5, Dst: xvAddr("198.51.100.4")}); err != nil {
		t.Fatal(err)
	}
	want := netstat.RouteQuery{Dst: xvAddr("198.51.100.4"), Src: xvAddr("203.0.113.7"), IIF: "eth0", Mark: 5}
	if len(asked) != 1 || asked[0] != want {
		t.Errorf("query %+v, want %+v: the lookup carries the source, the in-interface and the mark", asked, want)
	}
}

func TestXvDescribe(t *testing.T) {
	rs := fhParse(t, `*raw
:PREROUTING ACCEPT [0:0]
-A PREROUTING -d 172.17.0.2/32 ! -i docker0 -j DROP
-A PREROUTING -i wg-office -m addrtype ! --dst-type LOCAL -j DROP
COMMIT
*filter
:INPUT DROP [0:0]
:ufw-before-input - [0:0]
:ufw-user-input - [0:0]
:ufw-user-forward - [0:0]
:DOCKER - [0:0]
:DOCKER-USER - [0:0]
:dp-b-0123456789ab - [0:0]
:ts-input - [0:0]
-A INPUT -p tcp -m tcp --dport 22 -j ACCEPT
-A ufw-before-input -i lo -j ACCEPT
-A ufw-user-input -p tcp -m tcp --dport 80 -j ACCEPT
-A ufw-user-input -p tcp -m tcp --dport 443 -j ACCEPT
-A ufw-user-forward -p tcp -m tcp --dport 80 -j ACCEPT
-A ufw-user-forward -p tcp -m tcp --dport 81 -j ACCEPT
-A ufw-user-forward -p tcp -m tcp --dport 82 -j ACCEPT
-A DOCKER -d 172.17.0.2/32 -j ACCEPT
-A DOCKER-USER ! -s 198.51.100.0/24 -i eth0 -j DROP
-A dp-b-0123456789ab -j DROP
-A ts-input -i tailscale0 -j ACCEPT
COMMIT
`)
	in1 := model.Rule{ID: "01J00000000000000000000001", Action: model.ActionAllow, Direction: model.DirIn, Proto: model.ProtoTCP, From: model.Any, To: model.Any, ToPort: "80", Family: model.FamilyV4}
	in2 := model.Rule{ID: "01J00000000000000000000002", Action: model.ActionAllow, Direction: model.DirIn, Proto: model.ProtoTCP, From: model.Any, To: model.Any, ToPort: "443", Family: model.FamilyV4, Comment: "web"}
	route1 := model.Rule{ID: "manual-0123456789abcdef", Action: model.ActionAllow, Direction: model.DirRoute, Proto: model.ProtoTCP, From: model.Any, To: model.Any, ToPort: "80", Family: model.FamilyV4, Origin: model.OriginManual}
	describe := exposureDescribe(rs, []model.Rule{in1, route1, in2})
	for _, tt := range []struct{ ref, want string }{
		{"filter/INPUT policy DROP", "filter/INPUT policy DROP"},
		{"filter/INPUT#1", "filter/INPUT#1: -A INPUT -p tcp -m tcp --dport 22 -j ACCEPT"},
		{"filter/ufw-user-input#2", "filter/ufw-user-input#2: -A ufw-user-input -p tcp -m tcp --dport 443 -j ACCEPT [ufw " + ruleText(in2) + "]"},
		{"filter/ufw-user-forward#1", "filter/ufw-user-forward#1: -A ufw-user-forward -p tcp -m tcp --dport 80 -j ACCEPT"},
		{"filter/ufw-before-input#1", "filter/ufw-before-input#1: -A ufw-before-input -i lo -j ACCEPT [UFW framework]"},
		{"filter/DOCKER#1", "filter/DOCKER#1: -A DOCKER -d 172.17.0.2/32 -j ACCEPT [Docker]"},
		{"filter/DOCKER-USER#1", "filter/DOCKER-USER#1: -A DOCKER-USER ! -s 198.51.100.0/24 -i eth0 -j DROP"},
		{"filter/dp-b-0123456789ab#1", "filter/dp-b-0123456789ab#1: -A dp-b-0123456789ab -j DROP [Darkpanel Docker block]"},
		{"filter/ts-input#1", "filter/ts-input#1: -A ts-input -i tailscale0 -j ACCEPT [tailscaled]"},
		{"raw/PREROUTING#1", "raw/PREROUTING#1: -A PREROUTING -d 172.17.0.2/32 ! -i docker0 -j DROP [Docker raw-table protection]"},
		{"raw/PREROUTING#2", "raw/PREROUTING#2: -A PREROUTING -i wg-office -m addrtype ! --dst-type LOCAL -j DROP"},
		{"filter/INPUT#9", "filter/INPUT#9"},
		{"filter/nope#1", "filter/nope#1"},
		{"mangle/INPUT#1", "mangle/INPUT#1"},
		{"garbage", "garbage"},
	} {
		if got := describe(tt.ref); got != tt.want {
			t.Errorf("describe(%q) = %q, want %q", tt.ref, got, tt.want)
		}
	}
	if got := exposureDescribe(nil, nil)("filter/INPUT#1"); got != "filter/INPUT#1" {
		t.Errorf("describe with no ruleset = %q, want the ref", got)
	}
}

func TestXvManualNotes(t *testing.T) {
	tuple := func(line string) model.Tuple {
		tp, err := model.ParseTuple(line, false)
		if err != nil {
			t.Fatal(err)
		}
		return tp
	}
	cfg := fwstate.Config{Rules4: []model.Tuple{
		tuple("### tuple ### route:allow tcp 80 172.17.0.2 any 0.0.0.0/0 in_eth0!out_docker0"),
		tuple("### tuple ### route:allow tcp 25 203.0.113.7 any 0.0.0.0/0 in_eth0!out_eth1"),
		tuple("### tuple ### allow tcp 80 172.17.0.2 any 0.0.0.0/0 in"),
	}}
	facts := dockerfw.Facts{Networks: []dockerfw.Network{{Name: "bridge", Driver: "bridge", Bridge: "docker0",
		Subnets: []netip.Prefix{netip.MustParsePrefix("172.17.0.0/16")}}}}
	notes := exposureManualNotes(cfg, fwstate.Loaded{}, dockerState{facts: facts})
	if len(notes) != 1 || !strings.Contains(notes[0], "172.17.0.2") || !strings.HasSuffix(notes[0], "no effect without a Darkpanel binding") {
		t.Errorf("notes %q, want one for the manual route rule to a container", notes)
	}
}

// xvDeps is a deps over the fake host with Docker, the sockets, the
// interfaces and the tailscaled state the test scripts.
func xvDeps(h *fakeHost, d *fakeDocker, socks []netstat.Socket) deps {
	out := h.deps()
	out.docker = d
	out.readVariant = func(context.Context, core.Env, fwstate.Family, string, []string) (*netfilter.Ruleset, error) {
		return nil, nil
	}
	out.sockets = func() ([]netstat.Socket, error) { return socks, nil }
	out.interfaces = func() ([]netstat.Interface, error) { return xvIfaces(), nil }
	out.routes = xvRoutes
	out.routeGet = func(q netstat.RouteQuery) (netstat.Route, error) {
		return netstat.Route{}, fmt.Errorf("route to %s asked for", q.Dst)
	}
	out.shieldsUp = func(context.Context) (bool, bool, error) { return false, false, nil }
	return out
}

// xvHost is a fake host whose IPv4 UFW chain holds the rules of its two
// IPv4 tuples, so a deciding rule can be named after the tuple.
func xvHost(t *testing.T) *fakeHost {
	t.Helper()
	h := newFakeHost(t)
	h.writeFile(ufwPath, nil)
	h.loaded.V4 = fhParse(t, "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT ACCEPT [0:0]\n:ufw-user-input - [0:0]\n"+
		"-A INPUT -j ufw-user-input\n-A ufw-user-input -p tcp -m tcp --dport 22 -j ACCEPT\n"+
		"-A ufw-user-input -s 10.0.0.0/8 -p tcp -m tcp --dport 3000 -j ACCEPT\nCOMMIT\n")
	return h
}

func xvView(t *testing.T, h *fakeHost, d deps) ExposureView {
	t.Helper()
	raw, err := fw{d: d}.exposureResource().Read(context.Background(), h.env())
	if err != nil {
		t.Fatal(err)
	}
	var v ExposureView
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// TestXvResource: the resource reads the host and the Docker facts, names
// the deciding UFW rule after its tuple, and is registered as
// firewall.exposure.
func TestXvResource(t *testing.T) {
	h := xvHost(t)
	d := xvDeps(h, newFakeDocker(), []netstat.Socket{xvSocket(netstat.ProtoTCP, "0.0.0.0:22", "sshd")})
	if name := (fw{d: d}).exposureResource().Name; name != "firewall.exposure" {
		t.Fatalf("resource %q, want firewall.exposure", name)
	}
	v := xvView(t, h, d)
	if len(v.Rows) != 1 || len(v.Notes) != 0 {
		t.Fatalf("view %+v, want one row and no notes", v)
	}
	r := v.Rows[0]
	if r.Proto != "tcp" || r.Addr != "0.0.0.0" || r.Port != 22 || r.Family != "v4" || r.Process != "sshd" || r.Container != nil {
		t.Errorf("row %+v", r)
	}
	internet := xvClass(r, "internet")
	rule22 := model.Merge(h.config().Rules4, nil)[0]
	want := "filter/ufw-user-input#1: -A ufw-user-input -p tcp -m tcp --dport 22 -j ACCEPT [ufw " + ruleText(rule22) + "]"
	if internet.Verdict != "open" || internet.DecidedBy != want {
		t.Errorf("internet %+v, want open decided by %q", internet, want)
	}
}

func TestXvResourceShieldsUp(t *testing.T) {
	h := xvHost(t)
	d := xvDeps(h, newFakeDocker(), []netstat.Socket{xvSocket(netstat.ProtoTCP, "0.0.0.0:22", "sshd")})
	d.interfaces = func() ([]netstat.Interface, error) {
		return append(xvIfaces(), netstat.Interface{Index: 9, Name: "tailscale0", Up: true, Running: true,
			Addrs: []netip.Prefix{netip.MustParsePrefix("100.64.0.5/32")}}), nil
	}
	d.shieldsUp = func(context.Context) (bool, bool, error) { return true, true, nil }
	if tn := xvClass(xvView(t, h, d).Rows[0], "tailnet"); tn.Verdict != "closed" || tn.DecidedBy != "Tailscale shields-up" {
		t.Errorf("tailnet %+v, want closed by shields-up", tn)
	}
	d.shieldsUp = func(context.Context) (bool, bool, error) { return true, false, nil }
	if tn := xvClass(xvView(t, h, d).Rows[0], "tailnet"); tn.Verdict == "closed" && tn.DecidedBy == "Tailscale shields-up" {
		t.Errorf("tailnet %+v: shields-up counts only when tailscaled is known", tn)
	}
}

// TestXvWireGuard: the view reads what the peers of a WireGuard interface may
// send, and takes every address to come in on one whose peers it cannot read.
func TestXvWireGuard(t *testing.T) {
	h := xvHost(t)
	h.loaded.V4 = fhParse(t, "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT ACCEPT [0:0]\n"+
		"-A INPUT -i wg-office -j ACCEPT\nCOMMIT\n")
	d := xvDeps(h, newFakeDocker(), []netstat.Socket{xvSocket(netstat.ProtoTCP, "0.0.0.0:5432", "postgres")})
	own := []netip.Prefix{netip.MustParsePrefix("10.83.7.1/24")}
	d.interfaces = func() ([]netstat.Interface, error) {
		return append(xvIfaces(), netstat.Interface{Index: 9, Name: "wg-office", Up: true, Running: true, Addrs: own}), nil
	}
	d.wireguards = func() ([]wg.Device, error) {
		return []wg.Device{{Name: "wg-office", Addresses: own, Peers: []wg.Peer{{Allowed: []netip.Prefix{netip.MustParsePrefix("10.83.7.2/32")}}}}}, nil
	}
	v := xvView(t, h, d)
	private := xvClass(v.Rows[0], "private")
	if internet := xvClass(v.Rows[0], "internet"); internet.Verdict != "filtered" || private.Verdict != "partial" ||
		len(private.Allowed) != 1 || !slices.Equal(private.Allowed[0].Sources, []string{"10.83.7.0/24"}) || len(v.Notes) != 0 {
		t.Errorf("internet %+v, private %+v, notes %q; want the network alone let in", internet, private, v.Notes)
	}
	d.wireguards = func() ([]wg.Device, error) { return nil, errors.New("wg: read wg-office: denied") }
	v = xvView(t, h, d)
	if internet := xvClass(v.Rows[0], "internet"); internet.Verdict != "partial" || len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "denied") {
		t.Errorf("peers unread: internet %+v, notes %q; want it partial with a note", internet, v.Notes)
	}
}

func TestXvResourceNotes(t *testing.T) {
	socks := []netstat.Socket{xvSocket(netstat.ProtoTCP, "0.0.0.0:22", "sshd")}
	t.Run("an unsupported host has no rows", func(t *testing.T) {
		h := xvHost(t)
		h.loaded.Unsupported = []string{"a foreign nftables hook"}
		v := xvView(t, h, xvDeps(h, newFakeDocker(), socks))
		if len(v.Rows) != 0 || len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "unsupported configuration") || !strings.Contains(v.Notes[0], "a foreign nftables hook") {
			t.Errorf("view %+v", v)
		}
	})
	t.Run("an out-of-sync host keeps its rows", func(t *testing.T) {
		h := xvHost(t)
		h.diffs = []fwstate.ChainDiff{{Family: fwstate.V4, Table: "filter", Chain: "ufw-user-input", OnlyB: []string{"k"}}}
		v := xvView(t, h, xvDeps(h, newFakeDocker(), socks))
		if len(v.Rows) != 1 || len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "out of sync") || !strings.Contains(v.Notes[0], "v4 filter/ufw-user-input") {
			t.Errorf("view %+v", v)
		}
	})
	t.Run("Docker unavailable is a note", func(t *testing.T) {
		h := xvHost(t)
		d := newFakeDocker()
		d.err = dockerapi.ErrUnavailable
		v := xvView(t, h, xvDeps(h, d, socks))
		if len(v.Rows) != 1 || len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "Docker is unavailable") {
			t.Errorf("view %+v", v)
		}
	})
	t.Run("unreadable shields-up is a note", func(t *testing.T) {
		h := xvHost(t)
		d := xvDeps(h, newFakeDocker(), socks)
		d.shieldsUp = func(context.Context) (bool, bool, error) { return false, false, errors.New("tailscaled said no") }
		v := xvView(t, h, d)
		if len(v.Rows) != 1 || len(v.Notes) != 1 || !strings.Contains(v.Notes[0], "shields-up") || !strings.Contains(v.Notes[0], "tailscaled said no") {
			t.Errorf("view %+v", v)
		}
	})
	t.Run("a socket table that cannot be read fails", func(t *testing.T) {
		h := xvHost(t)
		d := xvDeps(h, newFakeDocker(), nil)
		d.sockets = func() ([]netstat.Socket, error) { return nil, errors.New("no /proc") }
		_, err := fw{d: d}.exposureView(context.Background(), h.env())
		if err == nil || !strings.Contains(err.Error(), "no /proc") {
			t.Errorf("err = %v, want the read failure", err)
		}
	})
}

// TestXvViewJSON: the resource's JSON never holds a null rows or classes
// list, for an unsupported host, a host with no socket or one with a row,
// and a view with nothing to say omits notes.
func TestXvViewJSON(t *testing.T) {
	read := func(t *testing.T, h *fakeHost, d deps) string {
		t.Helper()
		raw, err := fw{d: d}.exposureResource().Read(context.Background(), h.env())
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	sshd := []netstat.Socket{xvSocket(netstat.ProtoTCP, "0.0.0.0:22", "sshd")}
	unsupported := xvHost(t)
	unsupported.loaded.Unsupported = []string{"a foreign nftables hook"}
	if got := read(t, unsupported, xvDeps(unsupported, newFakeDocker(), sshd)); !strings.Contains(got, `"rows":[]`) {
		t.Errorf("unsupported host: %s, want an empty rows list", got)
	}
	empty, idle := xvHost(t), newFakeDocker()
	idle.containers = nil
	if got := read(t, empty, xvDeps(empty, idle, nil)); !strings.HasPrefix(got, `{"rows":[]`) || strings.Contains(got, `"notes"`) {
		t.Errorf("host without sockets: %s, want an empty rows list and no notes", got)
	}
	one := xvHost(t)
	got := read(t, one, xvDeps(one, newFakeDocker(), sshd))
	if strings.Contains(got, "null") || !strings.Contains(got, `"classes":[{`) {
		t.Errorf("host with a row: %s, want classes listed and no null", got)
	}
}

// TestW12dEvalIfacesKeepBridgePorts: the exposure input marks a container's
// veth as a bridge port, so the view never probes it as a way in.
func TestW12dEvalIfacesKeepBridgePorts(t *testing.T) {
	got := xvEvalIfaces([]netstat.Interface{
		{Name: "eth0", Up: true},
		{Name: "veth1a2b3c", Up: true, BridgePort: true},
	}, nil)
	if len(got) != 2 || got[0].BridgePort || !got[1].BridgePort {
		t.Errorf("xvEvalIfaces = %+v, want only veth1a2b3c a bridge port", got)
	}
}

// xvWithRoutes is xvInput with the host's routes.
func xvWithRoutes(t *testing.T) exposureInput {
	t.Helper()
	in := xvInput(t)
	for _, f := range []netstat.Family{netstat.IPv4, netstat.IPv6} {
		routes, _ := xvRoutes(f)
		in.routes = append(in.routes, routes...)
	}
	return in
}

// xvStrangers lists the stranger and the origin of each row.
func xvStrangers(rows []ExposureRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		v := xvClass(r, "internet")
		out[i] = strings.TrimSpace(fmt.Sprintf("%s %s:%d %s %s", r.Proto, r.Addr, r.Port, v.Stranger, v.Origin))
	}
	return out
}

func xvWantLines(t *testing.T, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("\n got %q\nwant %q", got, want)
	}
}

func TestExposureStranger(t *testing.T) {
	xvWantLines(t, xvStrangers(exposureRows(xvWithRoutes(t))), []string{
		"tcp 0.0.0.0:22 open other", "tcp :::22 open other", "udp 0.0.0.0:123 refused policy", "tcp 0.0.0.0:3000 refused policy", "tcp :::3000 refused policy",
		"tcp 192.0.2.10:3306 refused policy", "tcp 127.0.0.1:5432 unreachable", "tcp 0.0.0.0:7777 refused policy", "tcp 0.0.0.0:8080 open other",
		"tcp :::8080 refused policy", "tcp 127.0.0.1:8081 unreachable", "tcp 0.0.0.0:9090 refused policy",
	})

	home := func(t *testing.T, routes ...netstat.Route) []string {
		in := xvInput(t)
		in.cur.V4 = fhParse(t, "*filter\n:INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\nCOMMIT\n")
		in.sockets, in.st.facts.Containers = []netstat.Socket{xvSocket(netstat.ProtoTCP, "0.0.0.0:6379", "redis")}, nil
		in.ifaces = []netstat.Interface{{Name: "eth0", Up: true, Addrs: []netip.Prefix{netip.MustParsePrefix("192.168.1.10/24"), netip.MustParsePrefix("fe80::1/64")}},
			{Name: "docker0", Up: true, Addrs: []netip.Prefix{netip.MustParsePrefix("172.17.0.1/16")}}}
		in.routes = routes
		return xvStrangers(exposureRows(in))
	}
	inside, outside := []string{"tcp 0.0.0.0:6379 inside policy"}, []string{"tcp 0.0.0.0:6379 unreachable"}
	other := xvRoute("0.0.0.0/0", "eth0")
	other.Table = 100
	dead := xvRoute("0.0.0.0/0", "eth0")
	dead.Type = "blackhole"
	for _, tt := range []struct {
		name   string
		routes []netstat.Route
		want   []string
	}{
		{"a default route", []netstat.Route{xvRoute("0.0.0.0/0", "eth0")}, inside},
		{"one of another table", []netstat.Route{other}, inside},
		{"one that names no interface", []netstat.Route{xvRoute("0.0.0.0/0", "")}, outside},
		{"none", []netstat.Route{xvRoute("192.168.1.0/24", "eth0"), xvRoute("0.0.0.0/1", "eth0")}, outside},
		{"one of the other family", []netstat.Route{xvRoute("::/0", "eth0")}, outside},
		{"one that leads nowhere", []netstat.Route{dead}, outside},
		{"one through another interface", []netstat.Route{xvRoute("0.0.0.0/0", "wg0")}, outside},
	} {
		t.Run(tt.name, func(t *testing.T) { xvWantLines(t, home(t, tt.routes...), tt.want) })
	}
}

// TestExposureWithSeveralGateways: a default route with several gateways,
// which netstat lists once for each, leaves through their interfaces alone. A
// trusted VPN beside them stays inside, and so do the ports bound to it, and
// an address of lo is reached through them.
func TestExposureWithSeveralGateways(t *testing.T) {
	via := func(ifaces ...string) (out []netstat.Route) {
		for _, i := range ifaces {
			out = append(out, xvRoute("0.0.0.0/0", i))
		}
		return append(out, xvRoute("10.8.0.0/24", "wg0"))
	}
	iface := func(name string, addrs ...string) netstat.Interface {
		i := netstat.Interface{Name: name, Up: true, Loopback: name == "lo"}
		for _, a := range addrs {
			i.Addrs = append(i.Addrs, netip.MustParsePrefix(a))
		}
		return i
	}
	for name, routes := range map[string][]netstat.Route{
		"one gateway": via("eth0"), "two on one interface": via("eth0", "eth0"), "two on two interfaces": via("eth0", "eth1"),
	} {
		in := xvInput(t)
		in.st.facts.Containers, in.routes = nil, routes
		in.cur.V4 = fhParse(t, "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT ACCEPT [0:0]\n-A INPUT -i wg0 -j ACCEPT\n"+
			"-A INPUT -p tcp -m tcp --dport 6380 -j ACCEPT\n-A FORWARD -i wg0 -j ACCEPT\nCOMMIT\n")
		in.sockets = []netstat.Socket{xvSocket(netstat.ProtoTCP, "10.8.0.1:5432", "postgres"), xvSocket(netstat.ProtoTCP, "0.0.0.0:6379", "redis"),
			xvSocket(netstat.ProtoTCP, "203.0.113.80:6380", "redis")}
		in.ifaces = []netstat.Interface{{}, iface("eth0", "10.0.0.2/24"), iface("eth1", "10.0.1.2/24"), iface("wg0", "10.8.0.1/24")}
		for _, lo := range []struct {
			addrs []string
			bound string
		}{{[]string{"127.0.0.1/8"}, "unreachable"}, {[]string{"127.0.0.1/8", "203.0.113.80/32"}, "open other"}} {
			in.ifaces[0] = iface("lo", lo.addrs...)
			got := append(xvStrangers(exposureRows(in)), fmt.Sprint(exposureDefaults(in, false)[0]))
			want := []string{"tcp 10.8.0.1:5432 unreachable", "tcp 0.0.0.0:6379 refused policy", "tcp 203.0.113.80:6380 " + lo.bound, "{v4 refused refused}"}
			if !slices.Equal(got, want) {
				t.Errorf("%s, lo with %s:\n got %q\nwant %q", name, lo.addrs, got, want)
			}
		}
	}
}

// TestExposureOverIPv6: the way in over IPv6 follows IPv6's own default
// routes, for an address on lo as for unique-local ones.
func TestExposureOverIPv6(t *testing.T) {
	for _, tt := range []struct{ name, lo, eth0, want string }{
		{"an address on lo beside a trusted VPN", "2001:db8:80::1/128", "fd00::2/64", "tcp :::6379 refused policy"},
		{"unique-local addresses only", "::1/128", "fd00::2/64", "tcp :::6379 refused policy"},
		{"no address to come in at", "::1/128", "fe80::2/64", "tcp :::6379 unreachable"},
	} {
		h := xvHost(t)
		h.loaded.V6 = fhParse(t, "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT ACCEPT [0:0]\n-A INPUT -i wg0 -j ACCEPT\nCOMMIT\n")
		d := xvDeps(h, newFakeDocker(), []netstat.Socket{xvSocket(netstat.ProtoTCP, "[::]:6379", "redis")})
		d.interfaces = func() ([]netstat.Interface, error) {
			return []netstat.Interface{{Name: "lo", Up: true, Loopback: true, Addrs: []netip.Prefix{netip.MustParsePrefix(tt.lo)}},
				{Name: "eth0", Up: true, Addrs: []netip.Prefix{netip.MustParsePrefix(tt.eth0)}}, {Name: "wg0", Up: true}}, nil
		}
		got := slices.DeleteFunc(xvStrangers(xvView(t, h, d).Rows), func(l string) bool { return strings.HasPrefix(l, "tcp 0.0.0.0") })
		if !slices.Equal(got, []string{tt.want}) {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// TestExposureOriginOfAContainersRule: docker-proxy serves a port in the
// family the container has no address of, so the rule that opens it for the
// container is an incoming one of UFW's. It is Darkpanel's all the same,
// and an admin's own rule for that port is not.
func TestExposureOriginOfAContainersRule(t *testing.T) {
	v6 := func(tuples ...string) []ExposureRow {
		in := xvWithRoutes(t)
		in.sockets = nil
		in.cur.V6 = fhParse(t, "*filter\n:INPUT DROP [0:0]\n:FORWARD DROP [0:0]\n:OUTPUT ACCEPT [0:0]\n:ufw6-user-input - [0:0]\n-A INPUT -j ufw6-user-input\n"+
			"-A ufw6-user-input -p tcp -m tcp --dport 8080 -j ACCEPT\nCOMMIT\n")
		for _, line := range tuples {
			tuple, err := model.ParseTuple(line, true)
			if err != nil {
				t.Fatal(err)
			}
			in.cfg.Rules6 = append(in.cfg.Rules6, tuple)
		}
		return slices.DeleteFunc(exposureRows(in), func(r ExposureRow) bool { return r.Family != "v6" })
	}
	comment := func(text string) string { return " comment=" + hex.EncodeToString([]byte(text)) }
	const rule = "### tuple ### allow tcp 8080 ::/0 any ::/0 in"
	const tag = "darkpanel:01J00000000000000000000001 "
	ctr := comment(tag + "ctr 01J00000000000000000000002")
	for _, tt := range []struct {
		name   string
		tuples []string
		want   string
	}{
		{"the container's rule", []string{rule + ctr}, "open darkpanel"},
		{"a rule from the firewall page", []string{rule + comment(tag+"web")}, "open ufw"},
		{"a rule made by hand", []string{rule}, "open ufw"},
		{"a rule made by hand beside the container's for one network", []string{strings.Replace(rule, "any ::/0 in", "any 2001:db8:5::/48 in", 1) + ctr, rule}, "open ufw"},
		{"the container's rule for another port", []string{strings.Replace(rule, "8080", "8081", 1) + ctr}, "open ufw"},
		{"the container's rule for the other protocol", []string{strings.Replace(rule, "tcp", "udp", 1) + ctr, rule}, "open ufw"},
	} {
		if got := xvStrangers(v6(tt.tuples...)); !slices.Equal(got, []string{"tcp :::8080 " + tt.want}) {
			t.Errorf("%s: %q, want %s", tt.name, got, tt.want)
		}
	}
}

func xvDefaults(v ExposureView) string {
	var out []string
	for _, d := range v.Defaults {
		out = append(out, d.Family+" "+d.In+" "+d.Forward)
	}
	return strings.Join(out, ", ")
}

// TestExposureDefaults: both families say what happens to a packet that no
// rule names. On a host whose rules cannot all be read, only a refusal and a
// missing address are certain.
func TestExposureDefaults(t *testing.T) {
	const foreign = "a foreign nftables hook"
	accept := "*filter\n:INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\nCOMMIT\n"
	only4 := []netstat.Interface{{Name: "eth0", Up: true, Addrs: []netip.Prefix{netip.MustParsePrefix("192.0.2.10/24")}}}
	for _, tt := range []struct {
		name string
		edit func(h *fakeHost, d *deps)
		want string
	}{
		{"UFW's policies", func(*fakeHost, *deps) {}, "v4 refused refused, v6 refused refused"},
		{"nothing filters IPv6", func(h *fakeHost, _ *deps) { h.loaded.V6 = fhParse(t, accept) }, "v4 refused refused, v6 open open"},
		{"no ip6tables", func(h *fakeHost, _ *deps) { h.loaded.V6 = nil }, "v4 refused refused, v6 unknown unknown"},
		{"no IPv6 address", func(_ *fakeHost, d *deps) { d.interfaces = func() ([]netstat.Interface, error) { return only4, nil } }, "v4 refused refused, v6 unreachable refused"},
		{"unread rules beside UFW", func(h *fakeHost, _ *deps) { h.loaded.Unsupported = []string{foreign} }, "v4 refused refused, v6 refused refused"},
		{"unread rules alone", func(h *fakeHost, _ *deps) {
			h.loaded.V4, h.loaded.V6, h.loaded.Unsupported = fhParse(t, accept), fhParse(t, accept), []string{foreign}
		}, "v4 unknown unknown, v6 unknown unknown"},
		{"unread rules that drop by default", func(h *fakeHost, _ *deps) {
			h.loaded.V4, h.loaded.V6, h.loaded.Unsupported = fhParse(t, accept), fhParse(t, accept), []string{foreign}
			h.loaded.Refuses = []fwstate.Refusal{{Hook: "ip input"}, {Hook: "ip6 forward"}}
		}, "v4 refused unknown, v6 unknown refused"},
		{"unread rules that drop by default, some interfaces trusted", func(h *fakeHost, _ *deps) {
			h.loaded.V4, h.loaded.V6, h.loaded.Unsupported = fhParse(t, accept), fhParse(t, accept), []string{foreign}
			h.loaded.Refuses = []fwstate.Refusal{{Hook: "ip input", Trusts: []string{"lo", "docker0", "wg*"}}, {Hook: "ip forward", Trusts: []string{"lo", "eth0"}},
				{Hook: "ip6 input", Trusts: []string{"et*"}}, {Hook: "ip6 forward", Trusts: []string{"eth"}}}
		}, "v4 refused unknown, v6 unknown refused"},
		{"unread rules, the second chain trusts nobody", func(h *fakeHost, _ *deps) {
			h.loaded.V4, h.loaded.V6, h.loaded.Unsupported = fhParse(t, accept), fhParse(t, accept), []string{foreign}
			h.loaded.Refuses = []fwstate.Refusal{{Hook: "ip input", Trusts: []string{"eth0"}}, {Hook: "ip input"}}
		}, "v4 refused unknown, v6 unknown unknown"},
		{"unread rules that trust an interface, no default route", func(h *fakeHost, d *deps) {
			h.loaded.V4, h.loaded.V6, h.loaded.Unsupported = fhParse(t, accept), fhParse(t, accept), []string{foreign}
			h.loaded.Refuses = []fwstate.Refusal{{Hook: "ip input", Trusts: []string{"eth0"}}, {Hook: "ip6 input", Trusts: []string{"lo"}}}
			d.routes = func(netstat.Family) ([]netstat.Route, error) { return nil, nil }
		}, "v4 unknown unknown, v6 refused unknown"},
		{"unread rules, no IPv6 address", func(h *fakeHost, d *deps) {
			h.loaded.V4, h.loaded.V6, h.loaded.Unsupported = fhParse(t, accept), fhParse(t, accept), []string{foreign}
			d.interfaces = func() ([]netstat.Interface, error) { return only4, nil }
		}, "v4 unknown unknown, v6 unreachable unknown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := xvHost(t)
			d := xvDeps(h, newFakeDocker(), []netstat.Socket{xvSocket(netstat.ProtoTCP, "0.0.0.0:22", "sshd")})
			tt.edit(h, &d)
			v := xvView(t, h, d)
			if got := xvDefaults(v); got != tt.want {
				t.Errorf("defaults %q, want %q", got, tt.want)
			}
			if unread := h.loaded.Unsupported; !slices.Equal(v.Unsupported, unread) || (len(v.Rows) == 0) != (len(unread) > 0) {
				t.Errorf("unsupported %q with %d rows, want %q and rows only without one", v.Unsupported, len(v.Rows), unread)
			}
		})
	}
	h := xvHost(t)
	d := xvDeps(h, newFakeDocker(), nil)
	d.routes = func(netstat.Family) ([]netstat.Route, error) { return nil, errors.New("no netlink") }
	if _, err := (fw{d: d}).exposureView(context.Background(), h.env()); err == nil || !strings.Contains(err.Error(), "read the routes: no netlink") {
		t.Errorf("err = %v, want the read failure", err)
	}
}

func TestExposureUFW(t *testing.T) {
	const (
		unprinted = "# Table `filter' is incompatible, use 'nft' tool.\n"
		more      = "# Table `filter' contains incompatible base-chains, use 'nft' tool to list them.\n"
	)
	for _, tt := range []struct {
		name    string
		enabled bool
		loaded  string
		want    string
	}{
		{"on", true, fhSave, "on"},
		{"turned on, its table not printed", true, unprinted, "on"},
		{"turned on, its chains gone from a table with others", true, more + "*filter\n:INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\nCOMMIT\n", "not loaded"},
		{"off, its table not printed", false, unprinted, "off"},
		{"turned on, its chains gone", true, "*filter\n:INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\nCOMMIT\n", "not loaded"},
		{"off", false, "*filter\n:INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\nCOMMIT\n", "off"},
	} {
		h := xvHost(t)
		s := h.state()
		s.Enabled = tt.enabled
		h.setState(s)
		h.loaded.V4 = fhParse(t, tt.loaded)
		if v := xvView(t, h, xvDeps(h, newFakeDocker(), nil)); v.UFW != tt.want {
			t.Errorf("%s: ufw %q, want %q", tt.name, v.UFW, tt.want)
		}
		h.loaded.Unsupported = []string{"a foreign nftables hook"}
		if v := xvView(t, h, xvDeps(h, newFakeDocker(), nil)); v.UFW != tt.want {
			t.Errorf("%s, with unread rules: ufw %q, want %q", tt.name, v.UFW, tt.want)
		}
	}
}

// TestReadsAfterUFWIsGone: the agent learns that UFW was removed only when
// it connects again. Until then the read says so itself, with the code of a
// module that is not available.
func TestReadsAfterUFWIsGone(t *testing.T) {
	for _, tt := range []struct {
		name string
		edit func(h *fakeHost)
	}{
		{"purged", func(h *fakeHost) {
			if err := os.RemoveAll(filepath.Join(h.root, "etc")); err != nil {
				t.Fatal(err)
			}
		}},
		{"removed, its files left", func(h *fakeHost) {
			h.loaded.V4 = fhParse(t, "*filter\n:INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\nCOMMIT\n")
		}},
	} {
		h := xvHost(t)
		tt.edit(h)
		if err := os.Remove(filepath.Join(h.root, ufwPath)); err != nil {
			t.Fatal(err)
		}
		f := fw{d: xvDeps(h, newFakeDocker(), nil)}
		for name, read := range map[string]func() error{
			"exposure": func() error { _, err := f.exposureView(context.Background(), h.env()); return err },
			"status":   func() error { _, err := f.status(context.Background(), h.env()); return err },
			"docker":   func() error { _, err := f.dockerStatus(context.Background(), h.env()); return err },
			"a plan": func() error {
				_, err := f.stateEnable().Handler.Plan(context.Background(), h.env(), json.RawMessage(`{}`))
				return err
			},
		} {
			e := errcode.From(read())
			if e.Code != errcode.ModuleUnavailable || !strings.Contains(e.Detail, "/usr/sbin/ufw is missing") || !strings.Contains(e.Detail, "sudo apt install ufw") {
				t.Errorf("%s, %s: %v, want %s", tt.name, name, e, errcode.ModuleUnavailable)
			}
		}
	}
	h := xvHost(t)
	if err := os.Remove(filepath.Join(h.root, "/etc/ufw/ufw.conf")); err != nil {
		t.Fatal(err)
	}
	if _, err := (fw{d: xvDeps(h, newFakeDocker(), nil)}).exposureView(context.Background(), h.env()); err == nil || !strings.Contains(err.Error(), "ufw.conf is missing") {
		t.Errorf("err = %v, want the missing file of a UFW that is there", err)
	}
}

// TestExposureDockerUnavailable: Docker costs its published ports alone, also
// when it fails or hangs: it has a time of its own, and so has Tailscale.
func TestExposureDockerUnavailable(t *testing.T) {
	socks := []netstat.Socket{xvSocket(netstat.ProtoTCP, "0.0.0.0:22", "sshd")}
	unreachable, broken := newFakeDocker(), newFakeDocker()
	unreachable.err, broken.err = dockerapi.ErrUnavailable, errors.New("dockerapi: GET /networks: 500")
	slow := &xvSlowDocker{fakeDocker: newFakeDocker()}
	for _, tt := range []struct {
		d    dockerAPI
		want string
	}{{newFakeDocker(), ""}, {unreachable, dfUnreachable}, {broken, "dockerapi: GET /networks: 500"}, {slow, "Docker did not answer in time"}} {
		h := xvHost(t)
		d := xvDeps(h, nil, socks)
		d.docker = tt.d
		d.shieldsUp = func(ctx context.Context) (bool, bool, error) {
			if given := xvGiven(ctx); given <= 0 || given > exposureDaemon {
				t.Errorf("Tailscale has %s to answer, want at most %s", given, exposureDaemon)
			}
			if tt.d == slow && slow.over() == nil {
				t.Error("Tailscale shares Docker's time")
			}
			return false, false, nil
		}
		v := xvView(t, h, d)
		if v.DockerUnavailable != tt.want {
			t.Errorf("dockerUnavailable %q, want %q", v.DockerUnavailable, tt.want)
		}
		xvWantLines(t, xvStrangers(v.Rows), []string{"tcp 0.0.0.0:22 open ufw"})
	}
	if slow.given <= 0 || slow.given > exposureDaemon {
		t.Errorf("Docker had %s to answer, want at most %s", slow.given, exposureDaemon)
	}
}

// TestExposureLeavesAStoppedDockerAlone: while systemd waits at Docker's socket
// a connection would start the Docker that somebody has stopped. So neither
// read asks it, and both say why its published ports are missing.
func TestExposureLeavesAStoppedDockerAlone(t *testing.T) {
	// running: Docker runs; dead: somebody started Docker without its units.
	for _, tt := range []struct {
		units mfUnits
		want  string // why Docker is not asked
	}{{mfUnits{sub: "running"}, ""}, {mfUnits{sub: "dead"}, ""}, {mfUnits{sub: "listening"}, "Docker is stopped"}, {mfUnits{sub: "running", active: "deactivating"}, "Docker is stopped"},
		{mfUnits{err: errors.New("no bus")}, "no bus"}} {
		for name, read := range map[string]func(units core.Units, d *fakeDocker) ExposureView{
			"the module's": func(units core.Units, d *fakeDocker) ExposureView {
				h := xvHost(t)
				h.units = units
				return xvView(t, h, xvDeps(h, d, []netstat.Socket{xvSocket(netstat.ProtoTCP, "0.0.0.0:22", "sshd")}))
			},
			"the bare one": func(units core.Units, d *fakeDocker) ExposureView {
				h := brNoUFW(t)
				h.units = units
				return brView(t, h, d)
			},
		} {
			units, d := tt.units, newFakeDocker()
			v := read(&units, d)
			if v.DockerUnavailable != tt.want || len(v.Rows) == 0 || (d.calls != nil) != (tt.want == "") {
				t.Errorf("%s, of a socket that is %q, %v: dockerUnavailable %q with %d rows, and Docker was asked %q; want %q", name, tt.units.sub, tt.units.err, v.DockerUnavailable, len(v.Rows), d.calls, tt.want)
			}
			if want := []string{"docker.socket", "docker.service"}; !slices.Equal(units.asked, want[:len(units.asked)]) || tt.units.err == nil && len(units.asked) != 2 {
				t.Errorf("%s asked for the state of %q", name, units.asked)
			}
		}
	}
}

// xvGiven is the time that is left of ctx, 0 without an end.
func xvGiven(ctx context.Context) time.Duration {
	until, ok := ctx.Deadline()
	if !ok {
		return 0
	}
	return time.Until(until)
}

// xvSlowDocker is a daemon that would never answer: it keeps how long it was
// given, and over says whether that time has ended.
type xvSlowDocker struct {
	*fakeDocker
	given time.Duration
	over  func() error
}

func (d *xvSlowDocker) ListNetworks(ctx context.Context, _ dockerapi.Filters) ([]dockerapi.Network, error) {
	d.given, d.over = xvGiven(ctx), ctx.Err
	return nil, context.DeadlineExceeded
}

// TestExposurePrivateSources: the module's own settings decide what counts as
// private.
func TestExposurePrivateSources(t *testing.T) {
	h := xvHost(t)
	settings := dockerfw.DefaultSettings()
	settings.PrivateSources = []netip.Prefix{netip.MustParsePrefix("10.9.0.0/16")}
	if err := h.db.Write(context.Background(), func(tx *sql.Tx) error {
		return writeDockerConfig(context.Background(), tx, dockerConfig{Settings: settings})
	}); err != nil {
		t.Fatal(err)
	}
	v := xvView(t, h, xvDeps(h, newFakeDocker(), []netstat.Socket{xvSocket(netstat.ProtoTCP, "0.0.0.0:22", "sshd")}))
	if got := xvClass(v.Rows[0], "private").Range; got != "10.9.0.0/16" {
		t.Errorf("private range %q, want the one of the settings", got)
	}
}
