package firewall

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

const (
	rdOff      = "firewall.docker.disable"
	rdDefaults = "firewall.defaults.set"

	rdOpen   = "Docker's published ports are open again to every address UFW does not deny"
	rdCutOff = "UFW does not let routed traffic pass: published ports close, and containers lose their connections until the integration is on again"
)

// rdAllow is gnNewHost with UFW's default for routed traffic at allow.
func rdAllow(t *testing.T) *gnHost {
	t.Helper()
	h := gnNewHost(t)
	h.byHand(t, "default allow routed")
	h.ran = nil
	return h
}

// routedIs checks UFW's default for routed traffic, in the files and in the kernel,
// and what is noted about the one before.
func (h *gnHost) routedIs(t *testing.T, when, policy, note string) {
	t.Helper()
	row, err := readDockerHost(t.Context(), h.db)
	if err != nil {
		t.Fatal(err)
	}
	if got, passes := h.config().DefaultForward, routedPasses(h.loaded); got != policy || passes != (policy == "ACCEPT") || row.RoutedBefore != note {
		t.Errorf("%s: the default for routed traffic is %s, it passes the kernel: %t, and the note is %q; want %s and %q", when, got, passes, row.RoutedBefore, policy, note)
	}
}

// rdSays checks that a plan has these notes and changes the default for routed
// traffic from one policy to the other, or not at all.
func rdSays(t *testing.T, when string, diff []core.DiffLine, from, to string, notes ...string) {
	t.Helper()
	var want []core.DiffLine
	if from != to {
		want = []core.DiffLine{{Op: "-", Text: "default routed " + from}, {Op: "+", Text: "default routed " + to}}
	}
	got := slices.DeleteFunc(slices.Clone(diff), func(l core.DiffLine) bool { return !strings.HasPrefix(l.Text, "default routed ") })
	for _, n := range notes {
		if !slices.Contains(diff, core.DiffLine{Op: " ", Text: n}) {
			t.Errorf("%s: plan %+v, want %q in it", when, diff, n)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: plan %+v, want %+v about the default for routed traffic", when, diff, want)
	}
}

// TestRoutedDefault: enabling turns a routed default of allow into deny, disabling
// turns it back, each undo as well, and a value that the admin has set since stays.
func TestRoutedDefault(t *testing.T) {
	h := rdAllow(t)
	before := h.loaded
	pv := h.expire(t, pkOn, `{}`, func() {
		h.routedIs(t, "enabled", "DROP", "allow")
		h.hasGate(t, "enabled", true)
		h.hasLine(t, "enabled", true)
	})
	rdSays(t, "enable", pv.Diff, "ACCEPT", "DROP")
	h.routedIs(t, "enabling undone", "ACCEPT", "")
	h.hasGate(t, "enabling undone", false)
	if diffs := deeKernelDiffs(before, h.loaded); len(diffs) > 0 {
		t.Errorf("enabling undone: the kernel's chains differ: %+v", diffs)
	}

	h.ran = nil
	deeConfirm(t, h.engine(t), pkOn, `{}`)
	h.routedIs(t, "enabled", "DROP", "allow")
	if slices.Contains(h.ran, "reload") {
		t.Errorf("ufw ran %q, want no restart but that of the new default", h.ran)
	}
	if b := h.status(t).Backend; b.WhenOff != portsOpen {
		t.Errorf("the card says that published ports are %s once the integration is off", b.WhenOff)
	}
	h.clock.Advance(time.Minute)
	before = h.loaded
	pv = h.expire(t, rdOff, `{}`, func() {
		h.routedIs(t, "disabled", "ACCEPT", "")
		h.hasGate(t, "disabled", false)
	})
	rdSays(t, "disable", pv.Diff, "DROP", "ACCEPT", rdOpen)
	h.routedIs(t, "disabling undone", "DROP", "allow")
	h.hasGate(t, "disabling undone", true)
	if diffs := deeKernelDiffs(before, h.loaded); len(diffs) > 0 {
		t.Errorf("disabling undone: the kernel's chains differ: %+v", diffs)
	}
	deeConfirm(t, h.engine(t), rdOff, `{}`)
	h.routedIs(t, "disabled for good", "ACCEPT", "")

	h = gnOn(t)
	pv, _, err := deePlanApply(t, h.engine(t), rdOff, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	rdSays(t, "disable with deny before", pv.Diff, "", "", rdCutOff)
	h.routedIs(t, "disabled with deny before", "DROP", "")

	for name, tt := range map[string]struct {
		sets   func(h *gnHost)
		policy string
	}{
		"the same value": {func(h *gnHost) {
			h.expire(t, rdDefaults, `{"routed":"DROP"}`, func() { h.routedIs(t, "the same value set", "DROP", "") })
			h.routedIs(t, "the same value undone", "DROP", "allow")
			deeConfirm(t, h.engine(t), rdDefaults, `{"routed":"DROP"}`)
		}, "DROP"},
		"another value": {func(h *gnHost) { deeConfirm(t, h.engine(t), rdDefaults, `{"routed":"REJECT"}`) }, "REJECT"},
		"by hand":       {func(h *gnHost) { h.byHand(t, "default reject routed") }, "REJECT"},
	} {
		h := rdAllow(t)
		deeConfirm(t, h.engine(t), pkOn, `{}`)
		tt.sets(h)
		pv, _, err := deePlanApply(t, h.engine(t), rdOff, `{}`)
		if err != nil {
			t.Fatal(err)
		}
		rdSays(t, name+": disable", pv.Diff, "", "", rdCutOff)
		h.routedIs(t, name+": disabled", tt.policy, "")
	}
}

// TestRoutedAllowRefused: UFW's default for routed traffic cannot go to allow while
// the integration is on and Docker uses nftables.
func TestRoutedAllowRefused(t *testing.T) {
	const allow = `{"routed":"ACCEPT"}`
	h := gnOn(t)
	_, err := h.plan(t, rdDefaults, allow)
	want := "the Docker integration needs UFW's default for routed traffic to be deny or reject while Docker uses its nftables backend"
	if e := errcode.From(err); e.Code != errcode.FirewallUnsupportedIntegration || e.Detail != want {
		t.Errorf("on nftables: %v, want it refused with %q", err, want)
	}
	if _, err := h.plan(t, rdDefaults, `{"routed":"REJECT"}`); err != nil {
		t.Errorf("reject on nftables: %v, want it planned", err)
	}
	for name, h := range map[string]*gnHost{"with the integration off": gnNewHost(t), "on iptables": gnOnIPTables(t)} {
		if _, err := h.plan(t, rdDefaults, allow); err != nil {
			t.Errorf("%s: %v, want it planned", name, err)
		}
	}
}

// TestForwardedTrafficStops: a change that turns UFW's default for routed traffic
// to deny names the other traffic that stops with it and goes on only when somebody
// has confirmed that.
func TestForwardedTrafficStops(t *testing.T) {
	iface := func(name string, addrs ...string) netstat.Interface {
		i := netstat.Interface{Name: name, Up: true, Running: true}
		for _, a := range addrs {
			i.Addrs = append(i.Addrs, netip.MustParsePrefix(a))
		}
		return i
	}
	routes := []netstat.Route{{Dst: netip.MustParsePrefix("0.0.0.0/0"), OutIface: "eth0"}, {Dst: netip.MustParsePrefix("::/0"), OutIface: "eth0"}}
	wg0 := iface("wg0", "10.8.0.1/24", "fd00:8::1/64")
	var tunnels []netstat.Interface
	for i := range 18 {
		tunnels = append(tunnels, iface(fmt.Sprintf("tun%02d", i), fmt.Sprintf("10.9.%d.1/32", i)))
	}
	const wgStops = "eth0 to wg0, wg0 to eth0"
	for name, tt := range map[string]struct {
		ifaces []netstat.Interface
		unit   string
		rules  []string
		stops  string
		lines  []string
	}{
		"a VPN": {ifaces: []netstat.Interface{wg0}, stops: wgStops, lines: []string{
			"traffic forwarded from wg0 to eth0 stops; ufw route allow in on wg0 out on eth0 keeps it",
			// Darkpanel's table lets nothing in to a private address, whatever UFW says.
			"traffic forwarded from eth0 to wg0 stops",
		}},
		"a VPN with rules":    {ifaces: []netstat.Interface{wg0}, rules: []string{"route allow in on wg0 out on eth0", "route allow in on eth0 out on wg0"}},
		"a VPN with one rule": {ifaces: []netstat.Interface{wg0}, rules: []string{"route allow in on wg0 out on eth0"}, stops: "eth0 to wg0"},
		"Docker's bridges alone": {ifaces: []netstat.Interface{iface("docker0", "172.17.0.1/16"), iface("br-550ca9cc2811", "172.18.0.1/16"), iface("dpcustom", "172.19.0.1/16"),
			{Name: "veth4309af7", Up: true, BridgePort: true, Addrs: []netip.Prefix{netip.MustParsePrefix("10.7.0.1/24")}}, {Name: "wg1", Addrs: wg0.Addrs}, iface("wg2", "fe80::1/64")}},
		"a network of Darkpanel's":  {ifaces: []netstat.Interface{iface("wg-office", "10.9.0.1/24")}, unit: "/etc/systemd/system/darkpanel-wg-office.service"},
		"one that is only named so": {ifaces: []netstat.Interface{iface("wg-office", "10.9.0.1/24")}, stops: "eth0 to wg-office, wg-office to eth0"},
		"virtual machines on a VPN": {ifaces: []netstat.Interface{wg0, iface("virbr0", "192.168.122.1/24")},
			stops: "eth0 to wg0, eth0 to virbr0, wg0 to eth0, wg0 to virbr0, virbr0 to eth0, virbr0 to wg0",
			lines: []string{"traffic forwarded from wg0 to virbr0 stops; ufw route allow in on wg0 out on virbr0 keeps it"}},
		"more than are checked": {ifaces: tunnels, lines: []string{"not checked whether traffic forwarded through tun16, tun17 stops"}, stops: "-"},
	} {
		h := rdAllow(t)
		h.routes, h.more = routes, tt.ifaces
		if tt.unit != "" {
			h.write(tt.unit, nil)
		}
		for _, r := range tt.rules {
			h.byHand(t, r)
		}
		_, err := h.plan(t, pkOn, `{}`)
		want := "UFW's default for routed traffic changes to deny, and this traffic stops: " + tt.stops + "; set manual: true to go on"
		switch e := errcode.From(err); {
		case tt.stops == "" && err != nil:
			t.Errorf("%s: %v, want nothing asked", name, err)
		case tt.stops != "" && e.Code != errcode.FirewallManualRequired, tt.stops != "" && tt.stops != "-" && e.Detail != want:
			t.Errorf("%s: %v, want it refused with %q", name, err, want)
		}
		pv, err := h.plan(t, pkOn, `{"manual":true}`)
		if err != nil {
			t.Fatalf("%s: confirmed: %v", name, err)
		}
		rdSays(t, name, pv.Diff, "ACCEPT", "DROP", tt.lines...)
	}

	// With UFW off nothing stops yet, and it is asked for all the same: when the
	// default changes, and again when UFW is turned on, which is when it stops.
	h := rdAllow(t)
	h.routes, h.more = routes, []netstat.Interface{wg0}
	h.byHand(t, "disable")
	asks := func(when, action, detail string, lines ...string) {
		t.Helper()
		if _, err := h.plan(t, action, `{}`); errcode.From(err).Code != errcode.FirewallManualRequired || errcode.From(err).Detail != detail+": "+wgStops+"; set manual: true to go on" {
			t.Errorf("%s: %v, want it refused with %q", when, err, detail)
		}
		pv, err := h.plan(t, action, `{"manual":true}`)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range lines {
			if !slices.Contains(pv.Diff, core.DiffLine{Op: " ", Text: l}) {
				t.Errorf("%s: plan %+v, want %q in it", when, pv.Diff, l)
			}
		}
		deeConfirm(t, h.engine(t), action, `{"manual":true}`)
		h.clock.Advance(time.Minute)
	}
	asks("enable with UFW off", pkOn, "UFW's default for routed traffic changes to deny, and this traffic stops once UFW is on",
		"traffic forwarded from wg0 to eth0 stops once UFW is on; ufw route allow in on wg0 out on eth0 keeps it")
	asks("UFW turned on", gsOn, "the Docker integration has set UFW's default for routed traffic to deny, and this traffic stops",
		"traffic forwarded from wg0 to eth0 stops; ufw route allow in on wg0 out on eth0 keeps it")
	h.routedIs(t, "UFW turned on", "DROP", "allow")
	deeConfirm(t, h.engine(t), gsOff, `{}`)
	restore := fmt.Sprintf(`{"id":"%s"}`, h.newest(t))
	want := "the Docker integration has set UFW's default for routed traffic to deny, and this traffic stops: " + wgStops + "; set manual: true to go on"
	if _, err := h.plan(t, gsRestore, restore); errcode.From(err).Code != errcode.FirewallManualRequired || !strings.HasSuffix(errcode.From(err).Detail, want) {
		t.Errorf("a snapshot restored that turns UFW on: %v, want it refused with %q", err, want)
	}
	h.clock.Advance(time.Minute)
	h = gnOn(t)
	h.routes, h.more = routes, []netstat.Interface{wg0}
	deeConfirm(t, h.engine(t), gsOff, `{}`)
	if _, err := h.plan(t, gsOn, `{}`); err != nil {
		t.Errorf("UFW turned on with a default of the admin's own: %v, want nothing asked", err)
	}

	// The repair that a person asks for closes the default as well, and asks.
	h = gnOn(t)
	h.byHand(t, "default allow routed")
	h.routes, h.more = routes, []netstat.Interface{wg0}
	if _, err := h.plan(t, pkRepair, `{}`); errcode.From(err).Code != errcode.FirewallManualRequired || !strings.Contains(err.Error(), wgStops) {
		t.Errorf("repair: %v, want it refused for the traffic that stops", err)
	}
	deeConfirm(t, h.engine(t), pkRepair, `{"manual":true}`)
	h.routedIs(t, "repaired", "DROP", "allow")

	// So does a restored snapshot with a default of allow. The block for iptables,
	// which is still loaded, lets nothing in to a private address before either.
	h = gnOnIPTables(t)
	h.byHand(t, "default allow routed")
	deeConfirm(t, h.engine(t), "firewall.logging.set", `{"level":"high"}`)
	id := h.newest(t)
	h.toNFT(t)
	h.routes, h.more = routes, []netstat.Interface{wg0}
	if _, err := h.plan(t, gsRestore, `{"id":"`+id+`"}`); errcode.From(err).Code != errcode.FirewallManualRequired || !strings.Contains(err.Error(), "stops: wg0 to eth0;") {
		t.Errorf("restore: %v, want it refused for the traffic that stops", err)
	}
}
