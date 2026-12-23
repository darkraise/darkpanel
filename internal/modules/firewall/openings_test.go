package firewall

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// TestManualRouteAllowance: where Docker uses nftables and the integration is off, a
// routed rule of the admin's opens a container's port, in whichever form it names it.
// The card, the notes of the exposure page and the plans of turning the integration on
// and off say so, and what becomes of the port. With the integration on, and with
// Docker on iptables, the rule has no effect.
func TestManualRouteAllowance(t *testing.T) {
	const opens = ": opens a container's port while Darkpanel's table for Docker is not loaded"
	reach := func(h *gnHost, port uint16) string {
		verdict, _, _ := strings.Cut(gnDecidedBy(t, h, port), " ")
		return verdict
	}
	lines := func(diff []core.DiffLine, about string) []string {
		var out []string
		for _, l := range diff {
			if l.Op == " " && strings.Contains(l.Text, about) {
				out = append(out, l.Text)
			}
		}
		return out
	}
	const closes = " closes: a rule of UFW opens it now, and no container rule allows it"
	const narrows = " stays open only to those whom container rules allow: a rule of UFW opens it to more now"
	const stays = " is open then: a rule of UFW lets it in"
	for name, tt := range map[string]struct {
		rule          string
		says          string   // of the rule
		port, other   uint16   // one that it opens, and one that it does not
		before, after string   // what the internet gets there without the integration, and with it
		on, off       []string // what the plans of turning it on and off say of ports
		idle          bool     // the card lists the rule also with the integration on, because it names an address
	}{
		"by interfaces": {"route allow in on eth0 out on dpcustom", ": opens a container's port for everybody on eth0 while Darkpanel's table for Docker is not loaded", 9090, 8080, "open", "filtered",
			[]string{"port 5055/udp of app" + closes, "port 9090/tcp of app" + closes}, []string{"but port 5055/udp of 172.30.0.2" + stays, "but port 9090/tcp of 172.30.0.2" + stays}, false},
		"by address": {"route allow proto tcp from any to 172.30.0.2 port 80", opens, 9090, 8080, "open", "filtered",
			[]string{"port 9090/tcp of app" + closes}, []string{"but port 9090/tcp of 172.30.0.2" + stays}, true},
		"for one network": {"route allow proto tcp from 198.51.100.0/24 to 172.30.0.2 port 80", ": opens a container's port for 198.51.100.0/24 while Darkpanel's table for Docker is not loaded", 9090, 8080, "partial", "filtered",
			[]string{"port 9090/tcp of app" + closes}, []string{"but port 9090/tcp of 172.30.0.2" + stays}, true},
		"for a private network, which gets in anyway": {"route allow proto tcp from 10.1.0.0/16 to 172.30.0.2 port 80", ": opens a container's port for 10.1.0.0/16 while Darkpanel's table for Docker is not loaded", 9090, 8080, "filtered", "filtered",
			nil, []string{"but port 9090/tcp of 172.30.0.2" + stays}, true},
		"for a port with container rules, and one without": {"route allow proto tcp from any to 172.17.0.2 port 80", opens, 8080, 9090, "open", "partial",
			[]string{"port 8080/tcp of web" + narrows, "port 203.0.113.1:8082/tcp of web" + closes},
			[]string{"but port 8080/tcp of 172.17.0.2" + stays, "but port 203.0.113.1:8082/tcp of 172.17.0.2" + stays}, true},
	} {
		t.Run(name, func(t *testing.T) {
			h := gnNewHost(t)
			if b := h.status(t).Backend; b.Published != portsClosed || b.WhenOff != portsClosed {
				t.Fatalf("without the rule: published %s, %s once the integration is off", b.Published, b.WhenOff)
			}
			h.byHand(t, tt.rule)
			h.reload(t)
			if reach(h, tt.port) != tt.before || reach(h, tt.other) != "filtered" {
				t.Fatalf("the rule makes the ports %s and %s", reach(h, tt.port), reach(h, tt.other))
			}
			ds := h.status(t)
			if ds.Backend.Published != portsSome || ds.Backend.WhenOff != portsSome || len(ds.ManualAllowances) != 1 || len(ds.ManualRoutes)+len(ds.ManualDenials) > 0 {
				t.Fatalf("the card: published %s, %s once the integration is off, opens %q, no effect %q", ds.Backend.Published, ds.Backend.WhenOff, ds.ManualAllowances, ds.ManualRoutes)
			}
			note := ds.ManualAllowances[0] + tt.says
			if view, err := h.fw().exposureView(t.Context(), h.env()); err != nil || !slices.Contains(view.Notes, note) {
				t.Errorf("the exposure page: notes %q, %v; want %q", view.Notes, err, note)
			}

			pv, err := h.plan(t, pkOn, `{}`)
			if err != nil {
				t.Fatal(err)
			}
			if got := lines(pv.Diff, "manual route rule"); !slices.Equal(got, []string{"manual route rule " + note}) {
				t.Errorf("the plan of turning it on says of the rule %q", got)
			}
			if got := lines(pv.Diff, "p of "); !slices.Equal(got, tt.on) {
				t.Errorf("the plan of turning it on says of ports %q, want %q", got, tt.on)
			}
			deeConfirm(t, h.engine(t), pkOn, `{}`)
			h.clock.Advance(time.Minute)
			if got := reach(h, tt.port); got != tt.after {
				t.Errorf("with the integration on the port is %s, want %s", got, tt.after)
			}
			ds = h.status(t)
			if ds.Backend.Published != portsDarkpanel || ds.Backend.WhenOff != portsSome || len(ds.ManualAllowances) > 0 || (len(ds.ManualRoutes) == 1) != tt.idle {
				t.Errorf("the card with the integration on: published %s, %s once it is off, opens %q, no effect %q", ds.Backend.Published, ds.Backend.WhenOff, ds.ManualAllowances, ds.ManualRoutes)
			}
			if pv, err = h.plan(t, "firewall.docker.disable", `{}`); err != nil {
				t.Fatal(err)
			}
			if got := lines(pv.Diff, "p of "); !slices.Equal(got, tt.off) {
				t.Errorf("the plan of turning it off says of ports %q, want %q", got, tt.off)
			}
			deeConfirm(t, h.engine(t), "firewall.docker.disable", `{}`)
			if got := reach(h, tt.port); got != tt.before {
				t.Errorf("with the integration off again the port is %s, want %s", got, tt.before)
			}
		})
	}

	old := gnOnIPTables(t)
	old.byHand(t, "route allow proto tcp from any to "+old.deeAddr(t, "web").String()+" port 80")
	if ds := old.status(t); len(ds.ManualRoutes) != 1 || len(ds.ManualAllowances) > 0 || ds.Backend.WhenOff != portsOpen {
		t.Errorf("the card on iptables: opens %q, no effect %q, %s once the integration is off", ds.ManualAllowances, ds.ManualRoutes, ds.Backend.WhenOff)
	}
}

// TestManualRouteInside: a routed rule for an interface behind which there is no
// internet opens the port to whoever comes in there, and counts as well.
func TestManualRouteInside(t *testing.T) {
	h := gnNewHost(t)
	h.more = []netstat.Interface{{Index: 90, Name: "lan1", Up: true, Running: true, Addrs: []netip.Prefix{netip.MustParsePrefix("198.18.0.1/24")}}}
	h.byHand(t, "route allow in on lan1 out on dpcustom")
	h.reload(t)
	ds, err := h.fw().dockerStatus(t.Context(), h.env())
	if err != nil || ds.Backend.Published != portsSome || ds.Backend.WhenOff != portsSome || len(ds.ManualAllowances) != 1 {
		t.Errorf("published %s, %s once the integration is off, opens %q, %v", ds.Backend.Published, ds.Backend.WhenOff, ds.ManualAllowances, err)
	}
	pv, err := h.plan(t, pkOn, `{}`)
	if want := "port 9090/tcp of app closes: a rule of UFW opens it now, and no container rule allows it"; err != nil || !slices.Contains(pv.Diff, core.DiffLine{Op: " ", Text: want}) {
		t.Errorf("the plan of turning it on: %+v, %v; want %q", pv.Diff, err, want)
	}
}

// TestManualRouteDenialOfSome: a routed rule that denies a container's port to one
// address, or to what comes in by one interface, closes it for them alone, and the
// exposure page and the plan of an allowance say for whom.
func TestManualRouteDenialOfSome(t *testing.T) {
	for rule, whom := range map[string]string{
		"route deny proto tcp from any to 172.30.0.2 port 80":           "",
		"route deny proto tcp from 198.51.100.99 to 172.30.0.2 port 80": " for 198.51.100.99",
		"route reject in on eth0 out on dpcustom":                       " for everybody on eth0",
		"route deny in on wg0 from 198.51.100.0/24 to 172.30.0.0/16":    " for 198.51.100.0/24 on wg0",
	} {
		h := gnOn(t)
		h.byHand(t, rule)
		h.reload(t)
		ds := h.status(t)
		if len(ds.ManualDenials) != 1 || len(ds.ManualRoutes)+len(ds.ManualAllowances) > 0 {
			t.Errorf("%s: the card has denials %q, without effect %q, opens %q", rule, ds.ManualDenials, ds.ManualRoutes, ds.ManualAllowances)
			continue
		}
		note := ds.ManualDenials[0] + ": closes a container's port" + whom + ", whatever Darkpanel allows"
		if view, err := h.fw().exposureView(t.Context(), h.env()); err != nil || !slices.Contains(view.Notes, note) {
			t.Errorf("%s: notes %q, %v; want %q", rule, view.Notes, err, note)
		}
		pv, err := h.plan(t, "firewall.container.allow", `{"binding":{"selector":"app","hostPort":9090,"proto":"tcp"}}`)
		if err != nil || !slices.Contains(pv.Diff, core.DiffLine{Op: " ", Text: "manual route rule " + note}) {
			t.Errorf("%s: the plan of an allowance says %+v, %v", rule, pv.Diff, err)
		}
	}
}

// TestOpeningsUndecided: beside a rule that nobody can evaluate a port is neither open
// nor closed. The card and the plans of turning the integration on and off say so.
func TestOpeningsUndecided(t *testing.T) {
	h := gnNewHost(t)
	before := string(h.config().Files["/etc/ufw/before.rules"].Data)
	h.write("/etc/ufw/before.rules", []byte(strings.Replace(before, "\nCOMMIT", "\n-A ufw-before-forward -d 172.30.0.2/32 -p tcp -m tcp --dport 80 -m set --match-set office src -j ACCEPT\nCOMMIT", 1)))
	h.reload(t)
	const port = "port 9090/tcp of app"
	says := func(name, want string) {
		t.Helper()
		pv, err := h.plan(t, name, `{}`)
		if err != nil || !slices.Contains(pv.Diff, core.DiffLine{Op: " ", Text: want}) {
			t.Errorf("the plan of %s: %+v, %v; want %q", name, pv.Diff, err, want)
		}
	}
	if b := h.status(t).Backend; b.Published != portsUnknown || b.WhenOff != portsUnknown || !slices.Equal(b.Unsure, []string{port}) || b.OpenPorts != nil {
		t.Errorf("published %q, %q once the integration is off, open %q, unsure %q", b.Published, b.WhenOff, b.OpenPorts, b.Unsure)
	}
	says(pkOn, port+" closes, if it is open now: a rule there cannot be evaluated")
	deeConfirm(t, h.engine(t), pkOn, `{}`)
	if b := h.status(t).Backend; b.Published != portsDarkpanel || b.WhenOff != portsUnknown {
		t.Errorf("with the integration on: published %q, %q once it is off", b.Published, b.WhenOff)
	}
	says("firewall.docker.disable", "but port 9090/tcp of 172.30.0.2 may be open: a rule there cannot be evaluated")
}

// TestProxiedAfterwards: what docker-proxy serves follows UFW's incoming rules. A rule
// of the admin's keeps such a port open without the integration, and Darkpanel's own
// goes with it.
func TestProxiedAfterwards(t *testing.T) {
	h := gnNewHost(t)
	h.byHand(t, "allow proto tcp from ::/0 to any port 9090")
	h.reload(t)
	deeConfirm(t, h.engine(t), pkOn, `{}`)
	ds := h.status(t)
	if b := ds.Backend; b.Published != portsPast || b.WhenOff != portsSome || !slices.Equal(b.OpenPorts, []string{"port 9090/tcp of app over IPv6"}) {
		t.Errorf("published %q, %q once the integration is off, open %q", b.Published, b.WhenOff, b.OpenPorts)
	}
	pv, err := h.plan(t, "firewall.docker.disable", `{}`)
	var got []string
	for _, l := range pv.Diff {
		if strings.HasPrefix(l.Text, "but ") {
			got = append(got, l.Text)
		}
	}
	if want := []string{"but port 9090/tcp of docker-proxy over IPv6 is open then: a rule of UFW lets it in"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("the plan of turning it off says of ports %q, %v; want %q", got, err, want)
	}
}
