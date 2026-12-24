package firewall

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/eval"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
	"github.com/darkraise/darkpanel/internal/modules/firewall/fwstate"
	"github.com/darkraise/darkpanel/internal/modules/firewall/loaded"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/platform/netfilter"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

const nbForwards = "net.ipv4.ip_forward = 1\nnet.ipv6.conf.default.forwarding = 1\nnet.ipv6.conf.all.forwarding = 1\n"

// nbHost is a host of the recordings whose Docker 29.10.2 uses nftables. The
// integration is on, and everybody may reach the container web on port 8080 but
// 203.0.113.0/24. Darkpanel's table, its unit and UFW's line are there.
type nbHost struct {
	*deeHost
	ip, ip6 string // Docker's tables as nft lists them
	routes  []netstat.Route
	active  bool // nftables.service runs
}

func nbRecorded(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("dockerfw/testdata/nftables/debian-13", name)) //nolint:gosec // G304: a recording under testdata
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func nbNewHost(t *testing.T) *nbHost {
	t.Helper()
	h := &nbHost{deeHost: &deeHost{e2eHost: newE2EHost(t, "enabled", "enabled"), docker: newFakeDocker(), ifaces: strings.Fields(nbRecorded(t, "interfaces.txt"))},
		ip: nbRecorded(t, "nft/ip-docker-bridges.txt"), ip6: nbRecorded(t, "nft/ip6-docker-bridges.txt")}
	for _, rel := range []string{"/etc/ufw/after.rules", "/etc/ufw/after6.rules", "/etc/ufw/user.rules", "/etc/ufw/user6.rules", "/etc/default/ufw"} {
		h.write(rel, []byte(nbRecorded(t, "files"+rel)))
	}
	for path, content := range map[string]string{"/usr/sbin/nft": "", gateUnit: gateUnitText, gateWants: "", "/etc/sysctl.d/60-docker-forwarding.conf": nbForwards} {
		h.write(path, []byte(content))
	}
	for _, key := range []string{"net/ipv4/ip_forward", "net/ipv6/conf/all/forwarding", "net/ipv6/conf/default/forwarding"} {
		h.sysctl[key] = "1"
	}
	h.docker.networks, h.docker.containers = nil, nil
	for name, into := range map[string]any{"info.json": &h.docker.info, "networks.json": &h.docker.networks, "containers.json": &h.docker.containers} {
		if err := json.Unmarshal([]byte(nbRecorded(t, name)), into); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	web := dockerfw.Binding{Selector: "web", HostPort: 8080, Proto: "tcp"}
	h.store(t, dockerConfig{Enabled: true, Settings: nbSettings()},
		dockerfw.ContainerRule{ID: "01J00000000000000000000001", Binding: web, Kind: dockerfw.Allow},
		dockerfw.ContainerRule{ID: "01J00000000000000000000002", Binding: web, Kind: dockerfw.Deny, From: netip.MustParsePrefix("203.0.113.0/24")})
	h.loaded = fwstate.Loaded{Variant: "nft", V4: nbSave(t, "v4"), V6: nbSave(t, "v6")}
	h.load(t, h.ip, h.ip6, "")
	h.write(gatePath, []byte(h.gate(t)))
	h.load(t, h.ip, h.ip6, h.gate(t))
	return h
}

// nbSettings exempt the port forwards of the recorded host.
func nbSettings() dockerfw.Settings {
	s := dockerfw.DefaultSettings()
	forward := func(from string, port uint16, to string, toPort uint16) dockerfw.Exemption {
		return dockerfw.Exemption{OrigDestination: netip.MustParseAddr(from), OrigPort: port, Destination: netip.MustParseAddr(to), Proto: "tcp", Port: toPort}
	}
	s.ForwardExemptions = []dockerfw.Exemption{forward("203.0.113.1", 2222, "10.8.0.2", 22), forward("203.0.113.1", 2223, "10.8.0.2", 2200), forward("2001:db8:1::1", 2222, "fd00:8::2", 22)}
	return s
}

func nbSave(t *testing.T, family string) *netfilter.Ruleset {
	t.Helper()
	out := &netfilter.Ruleset{}
	for _, table := range netfilter.Tables() {
		out.Tables = append(out.Tables, fhParse(t, nbRecorded(t, "save/nft-"+family+"-"+table+".txt")).Tables...)
	}
	return out
}

func (h *nbHost) store(t *testing.T, cfg dockerConfig, rows ...dockerfw.ContainerRule) {
	t.Helper()
	ctx := context.Background()
	if err := h.db.Write(ctx, func(tx *sql.Tx) error {
		if err := writeDockerConfig(ctx, tx, cfg); err != nil {
			return err
		}
		return replaceContainerRules(ctx, tx, rows, dfT0)
	}); err != nil {
		t.Fatal(err)
	}
}

// load puts nftables tables into the kernel; one without text is not there.
func (h *nbHost) load(t *testing.T, ip, ip6, gate string) {
	t.Helper()
	h.loaded.NFT = &fwstate.DockerNFT{}
	if ip != "" {
		loaded.SetDocker(h.loaded.NFT, fwstate.V4, []byte(ip), nil)
	}
	if ip6 != "" {
		loaded.SetDocker(h.loaded.NFT, fwstate.V6, []byte(ip6), nil)
	}
	if gate != "" {
		loaded.SetGate(h.loaded.NFT, []byte(gate), nil)
	}
}

// unlisted makes nft fail to list Docker's table for IPv4.
func (h *nbHost) unlisted() {
	n := *h.loaded.NFT
	n.Docker4, n.Missing = nil, nil
	loaded.SetDocker(&n, fwstate.V4, nil, errors.New("loaded: /usr/sbin/nft list table ip docker-bridges: exec: timed out"))
	h.loaded.NFT = &n
}

// gate is the text of the table that the host should have.
func (h *nbHost) gate(t *testing.T) string {
	t.Helper()
	st, err := h.fw().dockerState(t.Context(), h.env(), h.loaded)
	if err != nil {
		t.Fatal(err)
	}
	return string(gateText(h.config(), st))
}

func (h *nbHost) fw() fw {
	f := h.deeHost.fw()
	f.d.routes = func(netstat.Family) ([]netstat.Route, error) { return h.routes, nil }
	return f
}

type nbUnits struct {
	core.Units
	active bool
}

func (u nbUnits) State(_ context.Context, unit string) (core.UnitState, error) {
	if unit == "nftables.service" && u.active {
		return core.UnitState{LoadState: "loaded", ActiveState: "active", SubState: "exited"}, nil
	}
	return core.UnitState{LoadState: "loaded", ActiveState: "inactive"}, nil
}

func (h *nbHost) status(t *testing.T) DockerStatus {
	t.Helper()
	env := h.env()
	env.Units = nbUnits{active: h.active}
	ds, err := h.fw().dockerStatus(t.Context(), env)
	if err != nil {
		t.Fatal(err)
	}
	return ds
}

// edit changes the loaded iptables rules of a family through their text.
func (h *nbHost) edit(t *testing.T, family, table string, pairs ...string) {
	t.Helper()
	text := nbRecorded(t, "save/nft-"+family+"-"+table+".txt")
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(text, pairs[i]) {
			t.Fatalf("the recorded %s %s table has no %q", family, table, pairs[i])
		}
	}
	rs := &h.loaded.V4
	if family == "v6" {
		rs = &h.loaded.V6
	}
	next := fhParse(t, strings.NewReplacer(pairs...).Replace(text))
	out := &netfilter.Ruleset{}
	for _, tb := range (*rs).Tables {
		if tb.Name == table {
			tb = next.Tables[0]
		}
		out.Tables = append(out.Tables, tb)
	}
	*rs = out
}

// routed makes UFW let routed traffic pass by default.
func (h *nbHost) routed(t *testing.T) {
	t.Helper()
	h.edit(t, "v4", "filter", ":FORWARD DROP", ":FORWARD ACCEPT", "-A ufw-skip-to-policy-forward -j DROP", "-A ufw-skip-to-policy-forward -j ACCEPT")
	h.edit(t, "v6", "filter", ":FORWARD DROP", ":FORWARD ACCEPT", "-A ufw6-skip-to-policy-forward -j DROP", "-A ufw6-skip-to-policy-forward -j ACCEPT")
}

// nbUnread is a rule of UFW's for routed traffic that nobody can evaluate.
const nbUnread = "-A ufw-user-forward -m set --match-set office src -j ACCEPT\nCOMMIT"

// own6 makes the rule that opens port 8080 over IPv6 Darkpanel's, in UFW's files and
// in the kernel.
func (h *nbHost) own6(t *testing.T) {
	t.Helper()
	const rule = "allow|proto|tcp|from|::/0|to|::/0|port|8080"
	for _, vector := range []string{"delete|" + rule, rule + "|comment|darkpanel:01J0000000000000000000000B ctr 01J00000000000000000000001"} {
		if res := h.ufw(strings.Split(vector, "|")); res.ExitCode != 0 {
			t.Fatalf("ufw %s: %s", vector, res.Stderr)
		}
	}
}

const nbNoUFW = "*filter\n:INPUT ACCEPT [0:0]\n:FORWARD ACCEPT [0:0]\n:OUTPUT ACCEPT [0:0]\nCOMMIT\n"

// off turns UFW off by hand.
func (h *nbHost) off(t *testing.T) {
	t.Helper()
	h.write("/etc/ufw/ufw.conf", []byte("ENABLED=no\nLOGLEVEL=low\n"))
	for _, rs := range []**netfilter.Ruleset{&h.loaded.V4, &h.loaded.V6} {
		out := &netfilter.Ruleset{Tables: slices.Clone((*rs).Tables)}
		*out.Table("filter") = fhParse(t, nbNoUFW).Tables[0]
		*rs = out
	}
}

// TestHealthNFT: every row of the health table appears for its cause, alone and
// with what belongs to it, and none for a setting with which nothing is wrong.
func TestHealthNFT(t *testing.T) {
	const (
		restart = "sudo systemctl restart docker"
		conf    = "| sudo tee -a /etc/sysctl.d/60-docker-forwarding.conf && sudo sysctl -p /etc/sysctl.d/60-docker-forwarding.conf"
		lines6  = "'net.ipv6.conf.default.forwarding = 1' 'net.ipv6.conf.all.forwarding = 1' "
		sysctls = "/etc/sysctl.d/60-docker-forwarding.conf"
		daemon  = "/etc/docker/daemon.json"
	)
	broken := func(reason, detail string, repairable bool, command string) dockerfw.Issue {
		return dockerfw.Issue{Level: dockerfw.Broken, Reason: reason, Detail: detail, Repairable: repairable, Command: command}
	}
	degraded := func(reason, detail string, repairable bool, command string) dockerfw.Issue {
		return dockerfw.Issue{Level: dockerfw.Degraded, Reason: reason, Detail: detail, Repairable: repairable, Command: command}
	}
	without := func(text, line string) string {
		return strings.Join(slices.DeleteFunc(strings.Split(text, "\n"), func(l string) bool { return strings.Contains(l, line) }), "\n")
	}
	noUnit := func(detail string) dockerfw.Issue {
		return degraded("Darkpanel's table is not loaded at boot: its unit is missing or off.", "After the next start "+detail, true, "")
	}
	remove := func(t *testing.T, h *nbHost, path string) {
		if err := os.Remove(filepath.Join(h.root, path)); err != nil {
			t.Fatal(err)
		}
	}
	const opensPort = "-A ufw-user-forward -d 172.30.0.2/32 -p tcp -m tcp --dport 80 -j ACCEPT\nCOMMIT"
	routedRow := degraded("UFW lets routed traffic pass by default.", "If Darkpanel's table fails to load, published ports are open.", true, "")

	// The rule that opens port 8080 by hand over IPv6 goes: UFW then closes every port.
	newHost := func(t *testing.T) *nbHost {
		h := nbNewHost(t)
		h.own6(t)
		return h
	}
	healthy := newHost(t).status(t)
	if !healthy.Supported || !healthy.RawProtection || healthy.DockerVariant != "" || healthy.Backend.Table != dockerfw.TableLoaded || !healthy.Backend.AtBoot {
		t.Fatalf("the recorded host: %+v, %+v; want it supported with Darkpanel's table loaded", healthy, healthy.Backend)
	}
	for _, is := range healthy.Issues {
		if !strings.HasSuffix(is.Reason, "bypasses the DNAT gate") {
			t.Errorf("the recorded host has the issue %+v", is)
		}
	}

	for name, tt := range map[string]struct {
		cause func(t *testing.T, h *nbHost)
		want  []dockerfw.Issue
	}{
		"no table": {func(t *testing.T, h *nbHost) { h.load(t, h.ip, h.ip6, "") }, []dockerfw.Issue{
			broken("Darkpanel's table for Docker is not loaded.", "Published ports are closed, and containers have no connections.", true, "")}},
		"no table, and a rule of the admin's opens a port": {func(t *testing.T, h *nbHost) {
			h.load(t, h.ip, h.ip6, "")
			h.edit(t, "v4", "filter", "COMMIT", opensPort)
		}, []dockerfw.Issue{broken("Darkpanel's table for Docker is not loaded.", "Published ports are closed but for those that rules of UFW open, and containers have no connections.", true, "")}},
		"no table, and a rule there cannot be evaluated": {func(t *testing.T, h *nbHost) {
			h.load(t, h.ip, h.ip6, "")
			h.edit(t, "v4", "filter", "COMMIT", nbUnread)
		}, []dockerfw.Issue{broken("Darkpanel's table for Docker is not loaded.", "Published ports may be open: who reaches them cannot be told. Containers have no connections.", true, "")}},
		"no unit, and a rule there cannot be evaluated": {func(t *testing.T, h *nbHost) { remove(t, h, gateUnit); h.edit(t, "v4", "filter", "COMMIT", nbUnread) },
			[]dockerfw.Issue{noUnit("published ports may be open until the agent runs.")}},
		"no table, and routed traffic passes": {func(t *testing.T, h *nbHost) { h.load(t, h.ip, h.ip6, ""); h.routed(t) }, []dockerfw.Issue{
			broken("Darkpanel's table for Docker is not loaded.", "UFW lets routed traffic pass, so published ports are open.", true, ""), routedRow}},
		"another table": {func(t *testing.T, h *nbHost) {
			h.load(t, h.ip, h.ip6, without(h.gate(t), "ip saddr 203.0.113.0/24 jump deny"))
		}, []dockerfw.Issue{broken("Darkpanel's table for Docker differs from the stored rules.", "Chain dp-b-76d26265fc2a.", true, "")}},
		"no line for the mark": {func(t *testing.T, h *nbHost) {
			h.edit(t, "v4", "filter", "-A ufw-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT\n", "")
		}, []dockerfw.Issue{broken("UFW lacks the rule for traffic that Darkpanel's table allows (IPv4).", "Containers have no connections.", true, "")}},
		"no line for the mark, IPv6": {func(t *testing.T, h *nbHost) {
			h.edit(t, "v6", "filter", "-A ufw6-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT\n", "")
		}, []dockerfw.Issue{broken("UFW lacks the rule for traffic that Darkpanel's table allows (IPv6).", "Containers have no connections.", true, "")}},
		"no rule for replies": {func(t *testing.T, h *nbHost) {
			h.edit(t, "v4", "filter", "-A ufw-before-forward -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT\n", "")
		}, []dockerfw.Issue{broken("UFW lacks the rule for replies to containers (IPv4).", "/etc/ufw/before.rules does not accept established forwarded traffic.", false, "")}},
		"a chain of Docker's is missing": {func(t *testing.T, h *nbHost) {
			h.load(t, strings.Replace(h.ip, "chain filter-forward-out__docker0 {", "chain other {", 1), h.ip6, h.gate(t))
		}, []dockerfw.Issue{broken("Docker's nftables rules are incomplete.", "Missing: ip docker-bridges filter-forward-out__docker0.", false, restart)}},
		"a rule that protects a container is missing": {func(t *testing.T, h *nbHost) {
			h.load(t, without(h.ip, "ip daddr 172.17.0.2 iifname"), h.ip6, h.gate(t))
		}, []dockerfw.Issue{broken("Docker's nftables rules are incomplete.", "Missing: ip docker-bridges raw-PREROUTING.", false, restart)}},
		"a network without its rules": {func(_ *testing.T, h *nbHost) {
			h.docker.networks = append(h.docker.networks, fdNetwork("late", "", "172.40.0.0/24"))
		}, []dockerfw.Issue{broken("Docker's nftables rules are incomplete.", "Missing: ip docker-bridges filter-forward-in__br-"+fdHexID("network:late")[:12]+".", false, restart)}},
		"Docker's tables were flushed": {func(t *testing.T, h *nbHost) { h.load(t, "", "", h.gate(t)) },
			[]dockerfw.Issue{broken("Docker's nftables rules are incomplete.", "Missing: ip docker-bridges, ip6 docker-bridges.", false, restart)}},
		"IPv4 forwarding is off": {func(_ *testing.T, h *nbHost) { h.sysctl["net/ipv4/ip_forward"] = "0" }, []dockerfw.Issue{
			broken("IPv4 forwarding is off.", "Containers have no connections, and Docker does not start again.", false, "sudo sysctl -w net.ipv4.ip_forward=1")}},
		"IPv4 forwarding is off, and Docker does not look": {func(_ *testing.T, h *nbHost) {
			h.sysctl["net/ipv4/ip_forward"] = "0"
			h.write(daemon, []byte(`{"ip-forward": false}`))
		}, []dockerfw.Issue{broken("IPv4 forwarding is off.", "Containers have no connections.", false, "sudo sysctl -w net.ipv4.ip_forward=1")}},
		"IPv6 forwarding is off": {func(_ *testing.T, h *nbHost) { h.sysctl["net/ipv6/conf/all/forwarding"] = "0" }, []dockerfw.Issue{
			broken("IPv6 forwarding is off.", "Containers have no IPv6 connections, and Docker loses its networks with IPv6 at its next start.", false, `printf '%s\n' `+lines6+conf)}},
		"IPv6 forwarding is off, and Docker does not look": {func(_ *testing.T, h *nbHost) {
			h.sysctl["net/ipv6/conf/all/forwarding"] = "0"
			h.write(daemon, []byte(`{"ip-forward": false}`))
		}, []dockerfw.Issue{broken("IPv6 forwarding is off.", "Containers have no IPv6 connections.", false, `printf '%s\n' `+lines6+conf)}},
		"routed traffic passes":   {func(t *testing.T, h *nbHost) { h.routed(t) }, []dockerfw.Issue{routedRow}},
		"the unit is off":         {func(t *testing.T, h *nbHost) { remove(t, h, gateWants) }, []dockerfw.Issue{noUnit("published ports stay closed until the agent runs.")}},
		"the unit is another one": {func(_ *testing.T, h *nbHost) { h.write(gateUnit, []byte("[Service]\nExecStart=/bin/true\n")) }, []dockerfw.Issue{noUnit("published ports stay closed until the agent runs.")}},
		"the unit has no file":    {func(t *testing.T, h *nbHost) { remove(t, h, gatePath) }, []dockerfw.Issue{noUnit("published ports stay closed until the agent runs.")}},
		"nor does UFW close all":  {func(t *testing.T, h *nbHost) { remove(t, h, gateUnit); h.edit(t, "v4", "filter", "COMMIT", opensPort) }, []dockerfw.Issue{noUnit("published ports that rules of UFW open are open until the agent runs.")}},
		"nor does UFW close any":  {func(t *testing.T, h *nbHost) { remove(t, h, gateUnit); h.routed(t) }, []dockerfw.Issue{routedRow, noUnit("published ports are open until the agent runs.")}},
		"IPv4 forwarding is off at boot": {func(_ *testing.T, h *nbHost) {
			h.write(sysctls, []byte(strings.Replace(nbForwards, "ip_forward = 1", "ip_forward = 0", 1)))
		}, []dockerfw.Issue{degraded("IPv4 forwarding is not turned on at boot.", "After the next start Docker does not start.", false, `printf '%s\n' 'net.ipv4.ip_forward = 1' `+conf)}},
		"forwarding is off at boot, and Docker does not look": {func(_ *testing.T, h *nbHost) {
			h.write(sysctls, nil)
			h.write(daemon, []byte(`{"ip-forward": false}`))
		}, []dockerfw.Issue{
			degraded("IPv4 forwarding is not turned on at boot.", "After the next start containers have no connections.", false, `printf '%s\n' 'net.ipv4.ip_forward = 1' `+lines6+conf),
			degraded("IPv6 forwarding is not turned on at boot.", "After the next start containers have no IPv6 connections.", false, `printf '%s\n' 'net.ipv4.ip_forward = 1' `+lines6+conf)}},
		"a later file turns IPv4 forwarding off at boot": {func(_ *testing.T, h *nbHost) {
			h.write("/etc/sysctl.d/99-sysctl.conf", []byte("net.ipv4.ip_forward = 0\n"))
		}, []dockerfw.Issue{degraded("IPv4 forwarding is not turned on at boot.",
			"After the next start Docker does not start. /etc/sysctl.d/99-sysctl.conf turns it off: change it there.", false, "")}},
		"a later file turns IPv6 forwarding off at boot": {func(_ *testing.T, h *nbHost) {
			h.write("/etc/sysctl.d/60-netipv6_sysctl.conf", []byte("net.ipv6.conf.default.forwarding = 0\n"))
		}, []dockerfw.Issue{degraded("IPv6 forwarding is not turned on at boot.",
			"After the next start Docker loses its networks with IPv6. /etc/sysctl.d/60-netipv6_sysctl.conf turns it off: change it there.", false, "")}},
		"an earlier file turns IPv4 forwarding off at boot": {func(_ *testing.T, h *nbHost) {
			h.write(sysctls, []byte("net.ipv6.conf.default.forwarding = 1\nnet.ipv6.conf.all.forwarding = 1\n"))
			h.write("/etc/sysctl.d/10-network-security.conf", []byte("net.ipv4.ip_forward = 0\n"))
		}, []dockerfw.Issue{degraded("IPv4 forwarding is not turned on at boot.", "After the next start Docker does not start.", false, `printf '%s\n' 'net.ipv4.ip_forward = 1' `+conf)}},
		"UFW turns IPv4 forwarding off at boot": {func(_ *testing.T, h *nbHost) {
			h.write("/etc/ufw/sysctl.conf", []byte("net/ipv4/ip_forward=0\n"))
		}, []dockerfw.Issue{degraded("IPv4 forwarding is not turned on at boot.",
			"After the next start Docker does not start. /etc/ufw/sysctl.conf turns it off: change it there.", false, "")}},
		"IPv4 forwarding is off now, and a later file turns it off at boot": {func(_ *testing.T, h *nbHost) {
			h.sysctl["net/ipv4/ip_forward"] = "0"
			h.write("/etc/sysctl.d/99-sysctl.conf", []byte("net.ipv4.ip_forward = 0\n"))
		}, []dockerfw.Issue{
			broken("IPv4 forwarding is off.", "Containers have no connections, and Docker does not start again.", false, "sudo sysctl -w net.ipv4.ip_forward=1"),
			degraded("IPv4 forwarding is not turned on at boot.", "After the next start Docker does not start. /etc/sysctl.d/99-sysctl.conf turns it off: change it there.", false,
				`printf '%s\n' 'net.ipv4.ip_forward = 1' `+conf)}},
		"UFW turns IPv4 forwarding on at boot": {func(_ *testing.T, h *nbHost) {
			h.write(sysctls, []byte(strings.Replace(nbForwards, "ip_forward = 1", "ip_forward = 0", 1)))
			h.write("/etc/ufw/sysctl.conf", []byte("net/ipv4/ip_forward=1\n"))
		}, nil},
		"IPv6 forwarding is off at boot": {func(_ *testing.T, h *nbHost) { h.write(sysctls, []byte("net.ipv4.ip_forward = 1\n")) },
			[]dockerfw.Issue{degraded("IPv6 forwarding is not turned on at boot.", "After the next start Docker loses its networks with IPv6.", false, `printf '%s\n' `+lines6+conf)}},
		"a route that forwarding takes away": {func(_ *testing.T, h *nbHost) {
			h.sysctl["net/ipv6/conf/all/forwarding"], h.sysctl["net/ipv6/conf/eth0.100/accept_ra"], h.sysctl["net/ipv6/conf/eth1/accept_ra"] = "0", "1", "2"
			for _, name := range []string{"eth0.100", "eth1"} {
				h.routes = append(h.routes, netstat.Route{Type: "unicast", Protocol: netstat.RouteProtoRA, Dst: netip.MustParsePrefix("::/0"), OutIface: name})
			}
		}, []dockerfw.Issue{
			broken("IPv6 forwarding is off.", "Containers have no IPv6 connections, and Docker loses its networks with IPv6 at its next start.", false,
				`printf '%s\n' 'net/ipv6/conf/eth0.100/accept_ra = 2' `+lines6+conf),
			degraded("eth0.100 loses its IPv6 route when forwarding is turned on.", "The kernel then drops the route it learned from the router.", false,
				`printf '%s\n' 'net/ipv6/conf/eth0.100/accept_ra = 2' `+lines6+conf)}},
		"the backend is set twice": {func(_ *testing.T, h *nbHost) {
			h.write(daemon, []byte(`{"firewall-backend": "nftables"}`))
			h.write("/usr/lib/systemd/system/docker.service", []byte("[Service]\nExecStart=/usr/bin/dockerd --firewall-backend=nftables\n"))
		}, []dockerfw.Issue{degraded(`Docker does not start again: "firewall-backend" is set twice.`, "In /etc/docker/daemon.json and in /usr/lib/systemd/system/docker.service.", false, "")}},
		"Darkpanel wrote one of the two": {func(t *testing.T, h *nbHost) {
			h.write(daemon, []byte(`{"firewall-backend": "nftables"}`))
			h.write("/usr/lib/systemd/system/docker.service", []byte("[Service]\nExecStart=/usr/bin/dockerd --firewall-backend=nftables\n"))
			if err := writeDockerHost(t.Context(), h.db, dockerHost{Pinned: true}); err != nil {
				t.Fatal(err)
			}
		}, []dockerfw.Issue{degraded(`Docker does not start again: "firewall-backend" is set twice.`, "In /etc/docker/daemon.json and in /usr/lib/systemd/system/docker.service. "+
			"Darkpanel wrote the first. It goes when you turn the integration off, or delete it by hand.", false, "")}},
		"Docker is told to write no rules": {func(_ *testing.T, h *nbHost) { h.write(daemon, []byte(`{"iptables": false}`)) }, []dockerfw.Issue{
			degraded("Docker writes no firewall rules after its next start.", `"iptables" is false in /etc/docker/daemon.json. Containers then lose their connections, and the integration is not supported.`, false, "")}},
		"nftables.service runs": {func(_ *testing.T, h *nbHost) {
			h.active = true
			h.write("/etc/systemd/system/sysinit.target.wants/nftables.service", nil)
		}, []dockerfw.Issue{
			degraded("nftables.service is running.", "Stopping or restarting it clears every firewall rule of this host.", false, "sudo systemctl disable nftables")}},
		"nftables.service runs until the next start": {func(_ *testing.T, h *nbHost) { h.active = true }, nil},
		"a rule in DOCKER-USER": {func(t *testing.T, h *nbHost) {
			h.edit(t, "v4", "filter", "COMMIT", ":DOCKER-USER - [0:0]\n"+dstForeign4+"COMMIT")
		}, []dockerfw.Issue{degraded("DOCKER-USER holds rules that stop working at the next start.", "v4 -A DOCKER-USER -s 203.0.113.9/32 -j DROP", false, "")}},
		"a part of Docker's tables is unknown": {func(t *testing.T, h *nbHost) {
			h.load(t, strings.Replace(h.ip, "tcp dport 9090 ", "tcp dport 9090 ip dscp cs1 ", 1), h.ip6, h.gate(t))
		}, []dockerfw.Issue{degraded("Docker's tables have parts that Darkpanel does not know.",
			`ip docker-bridges nat-prerouting-and-output: nft statement "ip dscp". Who reaches published ports cannot be told until Darkpanel is updated.`, false, "")}},
		"nft does not list a table": {func(_ *testing.T, h *nbHost) { h.unlisted() }, []dockerfw.Issue{degraded("Docker's tables could not be read.",
			"ip docker-bridges: exec: timed out. Who reaches published ports cannot be told until nft lists them.", false, "")}},
		"UFW is off": {func(t *testing.T, h *nbHost) { h.off(t) }, []dockerfw.Issue{
			degraded("UFW is off.", "Darkpanel's table still filters published ports, but for those that docker-proxy serves: they are open to everyone.", false, "")}},
		"UFW leaves IPv6 out": {func(_ *testing.T, h *nbHost) {
			h.write("/etc/default/ufw", []byte(strings.Replace(nbRecorded(t, "files/etc/default/ufw"), "IPV6=yes", "IPV6=no", 1)))
		}, []dockerfw.Issue{degraded("IPV6=no in /etc/default/ufw: UFW drops the IPv6 traffic of Docker network routed6", "", false, ""),
			degraded("IPV6=no in /etc/default/ufw: UFW drops the IPv6 traffic of Docker network v6net", "", false, "")}},

		"direct access is allowed": {func(t *testing.T, h *nbHost) {
			h.write(daemon, []byte(`{"allow-direct-routing": true}`))
			h.load(t, without(h.ip, "DROP DIRECT ACCESS"), without(h.ip6, "DROP DIRECT ACCESS"), h.gate(t))
		}, nil},
		"Docker writes no rules for IPv6": {func(t *testing.T, h *nbHost) {
			h.write(daemon, []byte(`{"ip6tables": false}`))
			h.load(t, h.ip, "", h.gate(t))
		}, nil},
		"Docker does not look at forwarding": {func(_ *testing.T, h *nbHost) { h.write(daemon, []byte(`{"ip-forward": false}`)) }, nil},
	} {
		h := newHost(t)
		tt.cause(t, h)
		ds := h.status(t)
		got := slices.DeleteFunc(slices.Clone(ds.Issues), func(is dockerfw.Issue) bool { return slices.Contains(healthy.Issues, is) })
		if !ds.Supported || !slices.Equal(got, tt.want) {
			t.Errorf("%s: supported %t (%q)\n got %+v\nwant %+v", name, ds.Supported, ds.Unsupported, got, tt.want)
		}
	}
}

// TestHealthBeforeTheMove: a host whose Docker still uses iptables and starts
// with nftables next has to have Darkpanel's table before that, loaded and with what
// loads it at boot.
func TestHealthBeforeTheMove(t *testing.T) {
	h := &nbHost{deeHost: deeNewHost(t)}
	h.write("/usr/sbin/nft", nil)
	h.write("/etc/docker/daemon.json", []byte(`{"firewall-backend": "nftables"}`))
	h.store(t, dockerConfig{Enabled: true, Settings: dockerfw.DefaultSettings()})
	const noTable, noUnit = "Docker starts with nftables next, and Darkpanel's table is not loaded.", "Darkpanel's table is not loaded at boot: its unit is missing or off."
	check := func(name, table, reason string, atBoot bool) {
		t.Helper()
		ds := h.status(t)
		if b := ds.Backend; b.Strategy != dockerfw.BackendIPTables || b.Next != dockerfw.BackendNFTables || b.SetIn != "/etc/docker/daemon.json" || b.Pin != pinNone || b.Table != table || b.AtBoot != atBoot {
			t.Errorf("%s: %+v", name, b)
		}
		for _, row := range []string{noTable, noUnit} {
			if slices.Contains(ds.Issues, dockerfw.Issue{Level: dockerfw.Degraded, Reason: row, Detail: "Do not restart the host yet.", Repairable: true}) != (row == reason) {
				t.Errorf("%s: issues %+v, want %q", name, ds.Issues, reason)
			}
		}
	}
	check("nothing is there", dockerfw.TableMissing, noTable, false)
	h.load(t, "", "", h.gate(t))
	check("the table alone", dockerfw.TableLoaded, noUnit, false)
	h.write(gatePath, []byte(h.gate(t)))
	check("the table and its file", dockerfw.TableLoaded, noUnit, false)
	h.write(gateUnit, []byte(gateUnitText))
	check("a unit that is off", dockerfw.TableLoaded, noUnit, false)
	h.write(gateWants, nil)
	check("everything", dockerfw.TableLoaded, "", true)
	h.write(gatePath, []byte("another table"))
	check("the file of another table", dockerfw.TableLoaded, "", false)

	h.write("/etc/sysctl.d/60-docker-forwarding.conf", []byte(nbForwards))
	rows := func() []string {
		out := []string{}
		for _, is := range h.status(t).Issues {
			out = append(out, string(is.Level)+" "+is.Reason)
		}
		return out
	}
	before := rows()
	h.write("/etc/sysctl.d/60-docker-forwarding.conf", nil)
	h.sysctl["net/ipv4/ip_forward"], h.sysctl["net/ipv6/conf/all/forwarding"], h.sysctl["net/ipv6/conf/eth0/accept_ra"] = "0", "0", "1"
	h.routes = []netstat.Route{{Type: "unicast", Protocol: netstat.RouteProtoRA, Dst: netip.MustParsePrefix("::/0"), OutIface: "eth0"}}
	h.active = true
	h.write("/etc/systemd/system/sysinit.target.wants/nftables.service", nil)
	got := slices.DeleteFunc(rows(), func(row string) bool { return slices.Contains(before, row) })
	if want := []string{"broken IPv4 forwarding is off.", "broken IPv6 forwarding is off.", "degraded IPv4 forwarding is not turned on at boot.",
		"degraded IPv6 forwarding is not turned on at boot.", "degraded eth0 loses its IPv6 route when forwarding is turned on.", "degraded nftables.service is running."}; !slices.Equal(got, want) {
		t.Errorf("without forwarding: issues %q, want %q", got, want)
	}
}

// TestNamedTwice: a Docker whose backend stands both in its settings and on its command
// line does not start again, also when both name iptables. The host says so.
func TestNamedTwice(t *testing.T) {
	h := &nbHost{deeHost: deeNewHost(t)}
	h.store(t, dockerConfig{Enabled: true, Settings: dockerfw.DefaultSettings()})
	h.write("/usr/lib/systemd/system/docker.service", []byte("[Service]\nExecStart=/usr/bin/dockerd\n"))
	h.write("/etc/docker/daemon.json", []byte(`{"firewall-backend": "iptables"}`))
	const reason = `Docker does not start again: "firewall-backend" is set twice.`
	row := func() string {
		for _, is := range h.status(t).Issues {
			if is.Reason == reason {
				return string(is.Level) + " " + is.Detail
			}
		}
		return ""
	}
	if got := row(); got != "" {
		t.Errorf("named once: %q", got)
	}
	h.write("/etc/systemd/system/docker.service.d/10.conf", []byte("[Service]\nExecStart=\nExecStart=/usr/bin/dockerd --firewall-backend=iptables\n"))
	const where = "degraded In /etc/docker/daemon.json and in /etc/systemd/system/docker.service.d/10.conf."
	if got := row(); got != where {
		t.Errorf("an admin's line: %q", got)
	}
	if err := writeDockerHost(t.Context(), h.db, dockerHost{Pinned: true}); err != nil {
		t.Fatal(err)
	}
	if got := row(); got != where+" Darkpanel wrote the first. It goes when you turn the integration off, or delete it by hand." {
		t.Errorf("Darkpanel's line: %q", got)
	}
}

// TestDockerFiles: the card names the file that Docker reads, and the second one
// that names a backend, also while Docker does not answer because of that.
func TestDockerFiles(t *testing.T) {
	const daemon, other, unit = "/etc/docker/daemon.json", "/etc/docker/other.json", "/usr/lib/systemd/system/docker.service"
	for name, tt := range map[string]struct {
		files                     map[string]string
		setIn, alsoIn, configFile string
	}{
		"nothing":           {nil, "", "", daemon},
		"another file":      {map[string]string{unit: "--config-file=" + other, other: "{}", daemon: `{"firewall-backend": "nftables"}`}, "", "", other},
		"no file":           {map[string]string{unit: "--config-file="}, "", "", ""},
		"set twice":         {map[string]string{unit: "--firewall-backend=nftables", daemon: `{"firewall-backend": "nftables"}`}, daemon, unit, daemon},
		"on the start line": {map[string]string{unit: "--firewall-backend=nftables"}, unit, "", daemon},
	} {
		h := nbNewHost(t)
		for path, text := range tt.files {
			if path == unit {
				text = "[Service]\nExecStart=/usr/bin/dockerd " + text + "\n"
			}
			h.write(path, []byte(text))
		}
		for _, answers := range []bool{true, false} {
			if !answers {
				h.docker.err = dockerapi.ErrUnavailable
			}
			ds := h.status(t)
			if b := ds.Backend; ds.Available != answers || b.SetIn != tt.setIn || b.AlsoIn != tt.alsoIn || b.ConfigFile != tt.configFile {
				t.Errorf("%s, Docker answers %t: set in %q and %q, Docker reads %q; want %q, %q and %q", name, ds.Available, b.SetIn, b.AlsoIn, b.ConfigFile, tt.setIn, tt.alsoIn, tt.configFile)
			}
		}
	}
}

// TestRepairBlocked: on a host with something that Darkpanel cannot judge no
// issue counts as repairable, because the repair is refused until that is gone.
func TestRepairBlocked(t *testing.T) {
	h := gnSwitched(t)
	h.pass(t)
	const table = "nftables table inet mine has a base chain with rules"
	repairable := func(ds DockerStatus) bool {
		return slices.ContainsFunc(ds.Issues, func(is dockerfw.Issue) bool { return is.Repairable })
	}
	h.load(t, h.ip, h.ip6, "")
	if ds := h.status(t); !repairable(ds) || ds.RepairBlocked != nil {
		t.Errorf("without the table: blocked by %q, issues %+v", ds.RepairBlocked, ds.Issues)
	}
	h.loaded.Foreign, h.loaded.Unsupported = []string{"inet mine"}, []string{table}
	if ds := h.status(t); ds.Health != "broken" || repairable(ds) || !slices.Equal(ds.RepairBlocked, []string{table}) {
		t.Errorf("beside a foreign table: health %s, blocked by %q, issues %+v", ds.Health, ds.RepairBlocked, ds.Issues)
	}
	if _, err := h.plan(t, "firewall.docker.repair", `{}`); errcode.From(err).Code != errcode.FirewallUnsupportedConfiguration {
		t.Errorf("the repair: %v", err)
	}
}

// TestPublished: who decides on published ports, and what they are once the
// integration is off, is what comes of a connection from the internet, also with a
// routed rule of the admin's for a container.
func TestPublished(t *testing.T) {
	route := func(p fwstate.Packet) (string, string, error) {
		if out := map[string]string{"172.17.0.2": "docker0", "172.30.0.2": "dpcustom"}[p.Dst.String()]; out != "" {
			return "forward", out, nil
		}
		return "input", "", nil
	}
	open := func(h *nbHost, port uint16) bool {
		p := fwstate.Packet{Family: fwstate.V4, Path: "input", InIface: "ext0", Src: netip.MustParseAddr("198.51.100.7"), Dst: netip.MustParseAddr("203.0.113.1"),
			SrcPort: 40000, DstPort: port, Proto: "tcp", CtState: "NEW"}
		return eval.Evaluate(h.loaded.Evaluated(fwstate.V4, true), p, route).Verdict == fwstate.Accept
	}
	// docker-proxy serves both ports for IPv6. Darkpanel's rule for it opens 8080 in
	// UFW, as long as the integration is on.
	served := func(h *nbHost, port uint16) bool {
		p := fwstate.Packet{Family: fwstate.V6, Path: "input", InIface: "ext0", Src: netip.MustParseAddr("2001:db8:9::7"), Dst: netip.MustParseAddr("2001:db8:1::1"),
			SrcPort: 40000, DstPort: port, Proto: "tcp", CtState: "NEW"}
		return eval.Evaluate(h.loaded.Evaluated(fwstate.V6, true), p, route).Verdict == fwstate.Accept
	}
	seen := map[string]bool{}
	for i := range 32 * 3 {
		gate, line, on, routed, changed := i&1 > 0, i&2 > 0, i&4 > 0, i&8 > 0, i&16 > 0
		manual := []string{"", "172.17.0.2", "172.30.0.2"}[i/32]
		name := fmt.Sprintf("gate %t, mark line %t, UFW %t, routed traffic %t, changed by the integration %t, a routed rule to %q", gate, line, on, routed, changed, manual)
		h := nbNewHost(t)
		if changed {
			if err := writeDockerHost(t.Context(), h.db, dockerHost{RoutedBefore: "allow"}); err != nil {
				t.Fatal(err)
			}
		}
		if h.own6(t); manual != "" {
			if res := h.ufw(strings.Fields("route allow proto tcp from any to " + manual + " port 80")); res.ExitCode != 0 {
				t.Fatal(string(res.Stderr))
			}
		}
		set := func(line, routed bool) {
			var pairs []string
			if routed {
				pairs = append(pairs, ":FORWARD DROP", ":FORWARD ACCEPT")
			}
			if manual != "" {
				pairs = append(pairs, "COMMIT", "-A ufw-user-forward -d "+manual+"/32 -p tcp -m tcp --dport 80 -j ACCEPT\nCOMMIT")
			}
			if !line {
				pairs = append(pairs, "-A ufw-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT\n", "")
			}
			h.edit(t, "v4", "filter", pairs...)
			pairs = pairs[:0]
			if routed {
				pairs = append(pairs, ":FORWARD DROP", ":FORWARD ACCEPT")
			}
			if !line {
				pairs = append(pairs, "-A ufw6-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT\n", "")
			}
			h.edit(t, "v6", "filter", pairs...)
		}
		if set(line, routed); !on {
			h.off(t)
		}
		if routed {
			h.write("/etc/default/ufw", []byte(strings.Replace(nbRecorded(t, "files/etc/default/ufw"), `DEFAULT_FORWARD_POLICY="DROP"`, `DEFAULT_FORWARD_POLICY="ACCEPT"`, 1)))
		}
		if !gate {
			h.load(t, h.ip, h.ip6, "")
		}
		b := h.status(t).Backend
		// Port 8080 has a rule of Darkpanel's, and 9090 has none.
		var want string
		switch web, app := open(h, 8080), open(h, 9090); {
		case web && app:
			want = portsOpen
		case gate && (line || routed || !on) && served(h, 9090):
			want = portsPast
		case gate && (line || routed || !on):
			want = portsDarkpanel
		case web || app || served(h, 8080):
			want = portsSome
		default:
			want = portsClosed
		}
		if b.Published != want {
			t.Errorf("%s: published %q, want %q", name, b.Published, want)
		}

		h.load(t, h.ip, h.ip6, "")
		if on {
			set(false, routed || changed)
		}
		want = portsClosed
		switch web, app := open(h, 8080), open(h, 9090); {
		case web && app:
			want = portsOpen
		case web || app:
			want = portsSome
		}
		if b.WhenOff != want {
			t.Errorf("%s: %q once the integration is off, want %q", name, b.WhenOff, want)
		}
		seen[b.Published], seen["off "+b.WhenOff] = true, true
	}
	if len(seen) != 7 {
		t.Errorf("the states give %v", seen)
	}
}

// TestPastDarkpanel: Darkpanel's table sees what is forwarded alone. What reaches
// docker-proxy goes past it: with UFW off that is a port of a container without IPv6,
// and after the kernel's rules were flushed every port, although the table is back.
// The card and the networks say so, and they agree with the exposure page.
func TestPastDarkpanel(t *testing.T) {
	ports := []string{"port 7004/tcp of apart over IPv6", "port 5055/udp of app over IPv6", "port 9090/tcp of app over IPv6"}
	reasons := func(ds DockerStatus) map[string]string {
		out := map[string]string{}
		for _, n := range ds.Networks {
			if n.Protected != (n.Reason == "") {
				t.Errorf("network %s: protected %t, %q", n.Name, n.Protected, n.Reason)
			}
			out[n.Name] = n.Reason
		}
		return out
	}
	flushed := func(t *testing.T, h *nbHost) {
		h.loaded.V4, h.loaded.V6 = fhParse(t, nbNoUFW), fhParse(t, nbNoUFW)
	}
	const bridge, custom, six = "bridge", "custom", "v6net"
	for name, tt := range map[string]struct {
		host             func(t *testing.T, h *nbHost)
		published        string
		open, unsure     []string // the first that are named
		web, app, sealed string   // why the networks of web, app and six are not protected
	}{
		"UFW and the table": {func(*testing.T, *nbHost) {}, portsDarkpanel, nil, nil, "", "", ""},
		"UFW is off":        {func(t *testing.T, h *nbHost) { h.off(t) }, portsPast, ports, nil, "UFW is off", "UFW is off", "UFW is off"},
		"a rule of the admin's for docker-proxy": {func(t *testing.T, h *nbHost) {
			h.edit(t, "v6", "filter", "COMMIT", "-A ufw6-user-input -s 2001:db8:5::/48 -p tcp -m tcp --dport 9090 -j ACCEPT\nCOMMIT")
		}, portsPast, ports[2:], nil, "", ports[2] + " is open past Darkpanel's rules", ""},
		"flushed, and the table is back": {func(t *testing.T, h *nbHost) { flushed(t, h); h.load(t, "", "", h.gate(t)) }, portsOpen, nil, nil,
			"UFW's rules are not loaded", "UFW's rules are not loaded", "UFW's rules are not loaded"},
		"flushed": {func(t *testing.T, h *nbHost) { flushed(t, h); h.load(t, "", "", "") }, portsOpen, nil, nil,
			"Darkpanel's table for Docker is not loaded", "Darkpanel's table for Docker is not loaded", "Darkpanel's table for Docker is not loaded"},
		"flushed without a published port, and the table is back": {func(t *testing.T, h *nbHost) {
			flushed(t, h)
			h.load(t, "", "", h.gate(t))
			h.docker.containers = nil
		}, portsOpen, nil, nil, "UFW's rules are not loaded", "UFW's rules are not loaded", "UFW's rules are not loaded"},
		"flushed, and UFW is back as well": {func(t *testing.T, h *nbHost) { h.load(t, "", "", h.gate(t)) }, portsDarkpanel, nil, nil, "", "", ""},
		"a rule for docker-proxy that nobody can evaluate": {func(t *testing.T, h *nbHost) {
			h.edit(t, "v6", "filter", "COMMIT", "-A ufw6-user-input -p tcp -m tcp --dport 9090 -m set --match-set office src -j ACCEPT\nCOMMIT")
		}, portsUnknown, nil, ports[2:], "", "whether " + ports[2] + " is closed cannot be told", ""},
		"a table of Docker's that nft does not list": {func(_ *testing.T, h *nbHost) { h.unlisted() }, portsUnknown, nil, []string{"port 7004/tcp of apart"},
			"whether port 5053/udp of web is closed cannot be told", "whether port 5055/udp of app is closed cannot be told", "whether port 5054/udp of six is closed cannot be told"},
	} {
		h := nbNewHost(t)
		h.write(ufwPath, nil)
		tt.host(t, h)
		ds := h.status(t)
		if b := ds.Backend; b.Published != tt.published || !slices.Equal(b.OpenPorts[:min(len(b.OpenPorts), len(tt.open))], tt.open) || !slices.Equal(b.Unsure[:min(len(b.Unsure), len(tt.unsure))], tt.unsure) ||
			len(b.OpenPorts) > 0 != (len(tt.open) > 0) || len(b.Unsure) > 0 != (len(tt.unsure) > 0) {
			t.Errorf("%s: published %q, open %q, unsure %q; want %q, %q, %q", name, b.Published, b.OpenPorts, b.Unsure, tt.published, tt.open, tt.unsure)
		}
		if got := reasons(ds); got[bridge] != tt.web || got[custom] != tt.app || got[six] != tt.sealed {
			t.Errorf("%s: the networks of web, app and six: %q, %q, %q; want %q, %q, %q", name, got[bridge], got[custom], got[six], tt.web, tt.app, tt.sealed)
		}
		view, err := h.fw().exposureView(t.Context(), h.env())
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range view.Rows {
			if row.Port != 9090 || row.Proto != "tcp" {
				continue
			}
			i := slices.IndexFunc(row.Classes, func(c exposure.Verdict) bool { return c.Class == "internet" })
			if verdict := row.Classes[i].Verdict; tt.published == portsDarkpanel && verdict != "filtered" || tt.published == portsOpen && verdict != "open" {
				t.Errorf("%s: published %q, and the exposure page has port 9090 on %s as %s", name, ds.Backend.Published, row.Addr, verdict)
			}
		}
	}

	h := nbNewHost(t)
	h.docker.err = dockerapi.ErrUnavailable
	if b := h.status(t).Backend; b.Published != portsUnknown || b.WhenOff != portsUnknown {
		t.Errorf("without Docker's answer: published %q, %q once the integration is off", b.Published, b.WhenOff)
	}
}

// slowInfo is a Docker that takes a request and never answers. It ends the wait at
// once when the caller has limited it.
type slowInfo struct {
	*fakeDocker
	limit time.Duration
}

func (d *slowInfo) Info(ctx context.Context) (dockerapi.SystemInfo, error) {
	end, ok := ctx.Deadline()
	if !ok {
		return dockerapi.SystemInfo{}, errors.New("nobody limits the wait")
	}
	d.limit = time.Until(end)
	return dockerapi.SystemInfo{}, context.DeadlineExceeded
}

// TestDockerHangs: a Docker that hangs holds the firewall's lock for a few seconds
// only, and the status says so.
func TestDockerHangs(t *testing.T) {
	h := nbNewHost(t)
	d := &slowInfo{fakeDocker: h.docker}
	f := h.fw()
	f.d.docker = d
	ds, err := f.dockerStatus(t.Context(), h.env())
	if err != nil || ds.Available || ds.Reason != "Docker did not answer in time" || d.limit > 8*time.Second {
		t.Errorf("available %t, %q, %v, after %s", ds.Available, ds.Reason, err, d.limit)
	}
}

// TestBackendInUse: without an answer of Docker its backend is told by what is
// loaded, by its settings, or by Darkpanel's own file; the part about forwarding
// is there, too.
func TestBackendInUse(t *testing.T) {
	const ipt, nft = dockerfw.BackendIPTables, dockerfw.BackendNFTables
	docker := "*nat\n:PREROUTING ACCEPT [0:0]\n:DOCKER - [0:0]\nCOMMIT\n"
	settings := func(backend string) map[string]string {
		return map[string]string{"/etc/docker/daemon.json": `{"firewall-backend": "` + backend + `"}`}
	}
	for name, tt := range map[string]struct {
		tables, chains bool
		files          map[string]string
		use, next      dockerfw.Backend
		setIn          string
	}{
		"Docker's nftables tables":            {true, false, nil, nft, nft, ""},
		"those, and it is told to go back":    {true, true, settings("iptables"), nft, ipt, "/etc/docker/daemon.json"},
		"Docker's chains in iptables":         {false, true, nil, ipt, ipt, ""},
		"those, and it is told to use others": {false, true, settings("nftables"), ipt, nft, "/etc/docker/daemon.json"},
		"nothing loaded, its settings":        {false, false, settings("nftables"), nft, nft, "/etc/docker/daemon.json"},
		"nothing but Darkpanel's file":        {false, false, map[string]string{gatePath: "text"}, nft, nft, ""},
		"nothing at all":                      {false, false, nil, ipt, ipt, ""},
	} {
		h := newFakeHost(t)
		d := newFakeDocker()
		d.err = fmt.Errorf("dockerapi: %w", dockerapi.ErrUnavailable)
		if tt.chains {
			h.loaded.V4.Tables = append(h.loaded.V4.Tables, fhParse(t, docker).Tables...)
		}
		if tt.tables {
			h.loaded.NFT = &fwstate.DockerNFT{}
			loaded.SetDocker(h.loaded.NFT, fwstate.V4, []byte(nbRecorded(t, "nft/ip-docker-bridges.txt")), nil)
		}
		for path, content := range tt.files {
			h.writeFile(path, []byte(content))
		}
		h.sysctl["net/ipv4/ip_forward"] = "1"
		h.writeFile("/etc/ufw/sysctl.conf", []byte("net/ipv4/ip_forward=1\n"))
		ds, err := fw{d: dstDeps(h, d)}.dockerStatus(t.Context(), h.env())
		if err != nil {
			t.Fatal(err)
		}
		b := ds.Backend
		if ds.Available || b.Strategy != tt.use || b.Next != tt.next || b.SetIn != tt.setIn || !reflect.DeepEqual(b.Forwarding, dockerfw.Forwarding{IPv4: dockerfw.Forwards{Now: true, AtBoot: true}}) {
			t.Errorf("%s: %+v, want %s now, %s next, set in %q, and forwarding on", name, b, tt.use, tt.next, tt.setIn)
		}
	}
}

// TestNFTUnsupported: what makes a host with Docker's nftables backend
// unsupported stands against the move on a host with iptables.
func TestNFTUnsupported(t *testing.T) {
	const swarm = "Docker Swarm is on, which Darkpanel does not support with Docker's nftables backend"
	const off = `Docker's firewall rules are switched off ("iptables": false in /etc/docker/daemon.json)`
	const bridge = `interface "br-lan+1" is not Docker's, and Darkpanel's table would take it for Docker's: its name has other characters than letters, digits, '_', '-' and '.'`
	for name, tt := range map[string]struct {
		cause         func(h *nbHost)
		here, against string
	}{
		"an older Docker": {func(h *nbHost) { h.docker.info.ServerVersion = "29.9.3" },
			`Docker 29.9.3 uses its nftables backend, which Darkpanel supports from Docker 29.10.0: update Docker, or set "firewall-backend" to "iptables" in /etc/docker/daemon.json and restart Docker`,
			"Docker 29.10.0 or later is needed, and this host has 29.9.3"},
		"a swarm":                             {func(h *nbHost) { h.docker.info.Swarm.LocalNodeState = "active" }, swarm, swarm},
		"no rules of Docker's":                {func(h *nbHost) { h.write("/etc/docker/daemon.json", []byte(`{"iptables": false}`)); h.loaded.NFT = nil }, off, off},
		"a bridge that the table cannot name": {func(h *nbHost) { h.ifaces = append(h.ifaces, "br-lan", "br-lan+1") }, bridge, bridge},
		"a table of another program": {func(h *nbHost) {
			h.loaded.Unsupported, h.loaded.Foreign = []string{`nft table inet mine: base chain "in" on hook "input" has 1 rule(s) and policy accept`}, []string{"inet mine"}
		}, "", "Another program's nftables table is loaded (inet mine). Darkpanel would close every published port, and containers would have no connections."},
	} {
		h := nbNewHost(t)
		tt.cause(h)
		if ds := h.status(t); strings.Join(ds.Unsupported, "; ") != tt.here || ds.Supported != (tt.here == "") || ds.Backend.Against != nil {
			t.Errorf("%s, on nftables: %q, against %q; want %q", name, ds.Unsupported, ds.Backend.Against, tt.here)
		}
		if st := deeRead[Status](t, h.deeHost, "firewall.status"); st.Supported != (tt.here != "") {
			t.Errorf("%s: the host is supported: %t (%q)", name, st.Supported, st.Unsupported)
		}
		gn := gnNewHost(t)
		tt.cause(gn.nbHost)
		if _, err := gn.plan(t, pkOn, `{}`); tt.here != "" && (errcode.From(err).Code != errcode.FirewallUnsupportedIntegration || !strings.Contains(err.Error(), tt.here)) {
			t.Errorf("%s: enabling the integration: %v, want it refused", name, err)
		}

		old := &nbHost{deeHost: deeNewHost(t)}
		old.write("/usr/sbin/nft", nil)
		old.docker.info.ServerVersion = "29.10.2"
		if ds := old.status(t); ds.Backend.Against != nil {
			t.Fatalf("a host with iptables: against %q", ds.Backend.Against)
		}
		tt.cause(old)
		if ds := old.status(t); !slices.Equal(ds.Backend.Against, []string{tt.against}) || !ds.Supported {
			t.Errorf("%s, on iptables: %q, against %q; want only %q against it", name, ds.Unsupported, ds.Backend.Against, tt.against)
		}
	}
}

// TestDockerStartsMeanwhile: the tables are listed before Docker tells its containers.
// One that starts in between is no fault of Docker's rules, unless a second listing
// lacks its rules as well.
func TestDockerStartsMeanwhile(t *testing.T) {
	for _, late := range []bool{true, false} {
		h := nbNewHost(t)
		whole := h.loaded
		h.load(t, strings.Replace(h.ip, "chain filter-forward-out__docker0 {", "chain other {", 1), h.ip6, h.gate(t))
		f, reads := h.fw(), 0
		older := h.loaded
		f.d.readLoaded = func(context.Context, core.Env) (fwstate.Loaded, error) {
			if reads++; reads > 1 && late {
				return whole, nil
			}
			return older, nil
		}
		ds, err := f.dockerStatus(t.Context(), h.env())
		if err != nil {
			t.Fatal(err)
		}
		if broken := slices.ContainsFunc(ds.Issues, func(is dockerfw.Issue) bool { return is.Reason == "Docker's nftables rules are incomplete." }); broken == late || reads != 2 {
			t.Errorf("a rule that comes late: %t, but called incomplete: %t, after %d listings", late, broken, reads)
		}
	}
}

// TestDockerStatusIPTables: the status of a host whose Docker uses iptables is
// what it was, beside the part about the backend, a row while UFW is off, and
// networks that are called protected only while something protects them.
func TestDockerStatusIPTables(t *testing.T) {
	h := &nbHost{deeHost: deeNewHost(t)}
	keys := func(ds DockerStatus) string {
		raw, err := json.Marshal(ds)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	reasons := func(ds DockerStatus) []string {
		var out []string
		for _, n := range ds.Networks {
			if n.Protected != (n.Reason == "") {
				t.Errorf("network %+v", n)
			}
			out = append(out, n.Reason)
		}
		return slices.Compact(out)
	}
	off := h.status(t)
	if got, want := keys(off), "available backend bindings dockerVariant driver enabled health networks rawProtection rules settings supported ufwVariant version"; got != want {
		t.Errorf("the status has %s, want %s", got, want)
	}
	if off.Driver != "iptables" || off.DockerVariant != "nft" || !off.RawProtection || !off.Supported || off.Health != "off" || len(off.Issues) > 0 {
		t.Errorf("the integration is off: %+v", off)
	}
	if b := off.Backend; b.Strategy != dockerfw.BackendIPTables || b.Next != dockerfw.BackendIPTables || b.Table != "" || b.Published != "" || b.WhenOff != portsOpen || b.SetIn != "" {
		t.Errorf("the backend: %+v", b)
	}
	if got := reasons(off); !slices.Equal(got, []string{"the Docker integration is off"}) {
		t.Errorf("the integration is off: networks %q", got)
	}

	deeConfirm(t, deeEngine(t, h.deeHost), "firewall.docker.enable", `{}`)
	if on := h.status(t); on.Health != "ok" || !slices.Equal(reasons(on), []string{""}) {
		t.Errorf("the integration is on: health %s, issues %+v, networks %q", on.Health, on.Issues, reasons(on))
	}
	kernel := h.loaded
	h.loaded.V4 = deeSave(t, "v4")
	if ds := h.status(t); ds.Health != "broken" || !ds.Issues[0].Repairable || ds.Issues[0].Detail != "" || !slices.Contains(reasons(ds), "the Docker block is not loaded") {
		t.Errorf("without the block: issues %+v, networks %q", ds.Issues, reasons(ds))
	}
	h.loaded = kernel
	h.write("/etc/ufw/ufw.conf", []byte("ENABLED=no\nLOGLEVEL=low\n"))
	for detail, loaded := range map[string]*netfilter.Ruleset{
		"Darkpanel's rules still filter published ports until the next start of the host, but for those that docker-proxy serves: they are open to everyone.": kernel.V4,
		"Published ports are open to everyone.": deeSave(t, "v4"),
	} {
		h.loaded.V4 = loaded
		want := []dockerfw.Issue{{Level: dockerfw.Degraded, Reason: "UFW is off.", Detail: detail}}
		if ds := h.status(t); ds.Health != "degraded" || !slices.Equal(ds.Issues, want) || !slices.Equal(reasons(ds), []string{"UFW is off"}) {
			t.Errorf("UFW is off: health %s, issues %+v, networks %q", ds.Health, ds.Issues, reasons(ds))
		}
	}
}
