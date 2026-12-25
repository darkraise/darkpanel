//go:build harness

package harness

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/monitors"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	monitorsctl "github.com/darkraise/darkpanel/internal/modules/monitors/controller"
	"github.com/darkraise/darkpanel/internal/paths"
	"github.com/darkraise/darkpanel/internal/update"
	"github.com/darkraise/darkpanel/test/harness/vm"
)

var monitorsFlag = flag.Bool("monitors", false, "run TestMonitors; needs -os and -m2, and is a go test run of its own")

const (
	// monitorsDeadline bounds TestMonitors. The workflow step's -timeout keeps 10 minutes more for the cleanups that
	// stop the VMs.
	monitorsDeadline = 50 * time.Minute

	monitorsFirstUp = 30 * time.Second // from a creation to the first check that passed
	monitorsToldIn  = 2 * time.Minute  // from a change to its message
	monitorsStopped = 5 * time.Minute  // how long step restart stops the controller

	// What checks may cost a host in resident memory, in bytes, and how late one may begin.
	monitorsFewMax  = 8_000_000  // on top of what the agent uses without a monitor, for 20 each minute
	monitorsManyMax = 15_000_000 // likewise, for 200 each 30 s
	monitorsOwnMax  = 70_000_000 // in all, for 20 each minute
	monitorsLateMax = 20         // seconds after its turn
	monitorsLook    = 20         // seconds from a check to the next one while the monitor is undecided

	monitorsToken = "t0ken" // in an address, which only an admin may see whole
)

// monitorsPeers are the addresses the agent checks beside the runner's website. Step cut-off takes the routes to them.
var monitorsPeers = []struct{ name, address string }{
	{"controller-ipv4", targetIPv4}, {"controller-ipv6", targetIPv6},
	{"scanner-ipv4", scannerIPv4}, {"scanner-ipv6", scannerIPv6},
}

// monitorsRun is what the steps of TestMonitors share. The m11Run gives its waitUsable.
type monitorsRun struct {
	m11Run
	hook *m10Hook
	mark int // how many messages had come when the step began
	// shop and vault are websites on the runner. fresh is a certificate that has just begun its 90 days, and ending one
	// with 10 of them left.
	shop, vault   *monitorsSite
	fresh, ending *tls.Certificate
}

// TestMonitors is the harness job of the monitors module: two hosts check websites, ports, certificates and machines
// over IPv4 and IPv6, and a webhook on the runner is told what it should be, and nothing else, when a website stops, a
// certificate is about to end, the agent stops, the agent's host loses its routes and the controller stops. Then a
// viewer looks at the monitors, and 200 of them show what the checks cost a host. The workflow selects it with -run,
// -os, -m2 and -monitors.
func TestMonitors(t *testing.T) {
	if *osFlag == "" || *m2Flag == "" || !*monitorsFlag {
		t.Skip("no -os, -m2 or -monitors given: the VM tests run in .github/workflows/harness.yml")
	}
	ctx, cancel := context.WithTimeout(context.Background(), monitorsDeadline)
	t.Cleanup(cancel)
	r := &monitorsRun{m11Run: m11Run{ctx: ctx, f: m5dLab(ctx, t)}, hook: m10StartHook(t, rand.Text()),
		shop: monitorsStartSite(ctx, t), vault: monitorsStartSite(ctx, t)}
	for _, s := range []struct {
		name string
		gate bool // later steps need this one
		run  func(t *testing.T)
	}{
		{"prepare", true, r.prepare},
		{"kinds", false, r.kinds},
		{"down-up", false, r.downUp},
		{"certificate", false, r.certificate},
		{"offline", false, r.offline},
		{"cut-off", false, r.cutOff},
		{"restart", false, r.restart},
		{"member", false, r.member},
		// Last: it deletes the monitors of the steps before.
		{"load", false, r.load},
	} {
		began := time.Now()
		if t.Run(s.name, s.run) {
			continue
		}
		r.explain(t, s.name, began)
		if s.gate || ctx.Err() != nil { // after the deadline every step fails, whatever the monitors do
			return
		}
	}
}

// prepare adds the runner's webhook as a channel, lets both hosts trust the certificates of the runner's websites and
// adds the monitors of monitorsKinds. Until then the agent refuses such a certificate, so that the monitor shop shows
// that an authority which is added to a host counts without a restart of its agent.
func (r *monitorsRun) prepare(t *testing.T) {
	r.waitUsable(t, monitors.ID)
	m10Connect(r.ctx, t, r.f, r.hook, "runner")
	const day = 24 * time.Hour
	now := time.Now()
	authorities := map[string][]byte{}
	r.fresh, authorities["runner-fresh"] = monitorsCertificate(t, now.Add(-time.Hour), now.Add(90*day-time.Hour))
	r.ending, authorities["runner-ending"] = monitorsCertificate(t, now.Add(-80*day), now.Add(10*day))
	r.shop.cert.Store(r.fresh)
	r.vault.cert.Store(r.fresh)

	var tested monitorsctl.TestOutput
	in := monitorsctl.TestInput{PlaceID: r.f.agentID, Checks: []check.Check{
		{ID: "shop", Kind: check.KindHTTP, Target: r.shop.url(), TimeoutSeconds: 10}}}
	if err := r.f.api.Read(r.ctx, "", "monitors.monitor.test/v1", in, &tested); err != nil {
		t.Fatal(err)
	}
	stranger := check.Sentence(check.BadCertificate, check.Words{Fault: check.UnknownAuthority})
	if len(tested.Results) != 1 || tested.Results[0].Detail != stranger {
		t.Errorf("a test of %s from the agent, whose host does not know its authority yet, answers %s, want %q",
			r.shop.url(), m3JSON(tested), stranger)
	}

	for _, v := range []*vm.VM{r.f.agent, r.f.controller} {
		for name, pem := range authorities {
			if _, err := v.RunInput(r.ctx, "sudo tee /usr/local/share/ca-certificates/"+name+".crt >/dev/null", bytes.NewReader(pem)); err != nil {
				t.Fatal(err)
			}
		}
		m3Run(r.ctx, t, v, "sudo update-ca-certificates 2>&1")
	}
	for _, d := range monitorsKinds(r.f.agentID, r.shop, r.vault) {
		r.change(t, "monitor.create", d)
	}
}

// monitorsKinds are monitors of the four kinds, over IPv4 and IPv6: the agent checks those that belong to its host, and
// the controller's own host those that belong to none. None of them is about the agent's host, whose answers get lost in
// step cut-off.
func monitorsKinds(agentID string, shop, vault *monitorsSite) []monitorsctl.Definition {
	list := []monitorsctl.Definition{
		{Name: "shop", Kind: check.KindHTTP, Target: shop.url()},
		{Name: "releases", Kind: check.KindHTTP, Target: releaseURL + "/index/releases.json?token=" + monitorsToken},
	}
	for _, p := range monitorsPeers {
		list = append(list, monitorsctl.Definition{Name: "ping-" + p.name, Kind: check.KindPing, Target: p.address},
			monitorsctl.Definition{Name: "ssh-" + p.name, Kind: check.KindTCP, Target: net.JoinHostPort(p.address, "22")})
	}
	for i := range list {
		list[i].IntervalSeconds, list[i].HostID, list[i].PlaceID = 30, agentID, agentID
	}
	return append(list,
		monitorsctl.Definition{Name: "own-panel", Kind: check.KindHTTP, Target: apiURL + "/healthz", ExpectText: "ok"},
		monitorsctl.Definition{Name: "own-ping-ipv4", Kind: check.KindPing, Target: scannerIPv4},
		monitorsctl.Definition{Name: "own-ping-ipv6", Kind: check.KindPing, Target: scannerIPv6},
		// Once an hour, so that step certificate can count its checks.
		monitorsctl.Definition{Name: "vault", Kind: check.KindTLS, Target: vault.address(), IntervalSeconds: 3600})
}

// kinds requires each monitor up within monitorsFirstUp of its creation. One that is not up then is deleted, so that the
// steps that follow tell about themselves.
func (r *monitorsRun) kinds(t *testing.T) {
	_, _ = r.until(monitorsFirstUp, monitorsAll("", "up"))
	for _, m := range r.list(t) {
		took := m.Since.Sub(m.CreatedAt)
		if m.State != "up" || took > monitorsFirstUp {
			t.Errorf("not up within %s of its creation at %s: %s", monitorsFirstUp, m.CreatedAt.Format(time.TimeOnly), monitorsLine(m))
		} else {
			t.Logf("after %s %s", took, monitorsLine(m))
		}
		if m.State != "up" {
			r.change(t, "monitor.delete", monitorsctl.IDInput{ID: m.ID})
		}
	}
}

// downUp stops the runner's website and starts it again. Each is told once, and not with the doubt that the agent's own
// connection can be the cause: the other monitors there still get answers.
func (r *monitorsRun) downUp(t *testing.T) {
	r.ready(t)
	const down = "alert.firing critical agent: shop is down"
	r.shop.stop()
	t.Cleanup(func() { r.shop.start(r.ctx, t) })
	r.told(t, monitorsToldIn, down)
	r.shop.start(r.ctx, t)
	r.told(t, monitorsToldIn, down, "alert.resolved critical agent: shop is up again")
}

// certificate gives a website a certificate that ends in 10 days, which is told as a warning, and then one that has just
// begun: the warning ends with the second check that sees it, since another server behind the name could still show the
// old one.
func (r *monitorsRun) certificate(t *testing.T) {
	r.ready(t)
	const warning = "alert.firing warning no host: The certificate of vault ends in 10 days"
	r.vault.cert.Store(r.ending)
	t.Cleanup(func() { r.vault.cert.Store(r.fresh) })
	r.seen(t, "vault", "warning", r.ending, false)
	r.told(t, monitorsToldIn, warning)
	r.vault.cert.Store(r.fresh)
	r.seen(t, "vault", "warning", r.ending, true)
	r.told(t, 0, warning)
	r.seen(t, "vault", "fine", r.fresh, false)
	r.told(t, monitorsToldIn, warning, "alert.resolved warning no host: The certificate of vault was renewed")
}

// seen checks the monitor name now and requires which certificate counts for it then, at which level, and whether the
// check saw one that ends later.
func (r *monitorsRun) seen(t *testing.T, name, level string, counts *tls.Certificate, later bool) {
	t.Helper()
	id := ""
	for _, m := range r.list(t) {
		if m.Name == name {
			id = m.ID
		}
	}
	if id == "" {
		t.Fatalf("there is no monitor %s", name)
	}
	r.sleep(t, 6*time.Second) // a check younger than 5 s would be answered again
	var out monitorsctl.CheckOutput
	if err := r.f.api.Read(r.ctx, "", "monitors.monitor.check/v1", monitorsctl.CheckInput{IDs: []string{id}}, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Results) != 1 || out.Results[0].Problem != "" || out.Results[0].Monitor.Certificate == nil {
		t.Fatalf("a check of %s now answers %s", name, m3JSON(out))
	}
	c := out.Results[0].Monitor.Certificate
	if c.Level != level || !c.NotAfter.Equal(counts.Leaf.NotAfter) || (c.Newer != nil) != later {
		t.Fatalf("after a check of %s its certificate is %s, want level %s, the end %s and a later one seen: %t", name, m3JSON(c),
			level, counts.Leaf.NotAfter.Format(time.RFC3339), later)
	}
}

// offline stops the agent: its monitors are not measured any more, and nobody is told anything about them.
func (r *monitorsRun) offline(t *testing.T) {
	r.ready(t)
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo systemctl start "+update.AgentUnit) })
	m3Run(r.ctx, t, r.f.agent, "sudo systemctl stop "+update.AgentUnit)
	r.await(t, 4*time.Minute, monitorsAll(r.f.agentID, "unmeasured", check.Sentence(check.PlaceOffline, check.Words{Place: "agent"})))
	r.quiet(t)
	m3Run(r.ctx, t, r.f.agent, "sudo systemctl start "+update.AgentUnit)
	r.await(t, 3*time.Minute, monitorsAll("", "up"))
	r.quiet(t)
}

// cutOff takes the routes to the controller and the scanner from the agent's host, whose session runs over the private
// link. One message names the host, none a monitor, and one follows when the routes are back. The title depends on
// which address fails first, because the lab's IPv6 addresses count as public ones and its IPv4 addresses do not.
func (r *monitorsRun) cutOff(t *testing.T) {
	r.ready(t)
	for _, m := range r.list(t) {
		if m.Name == "shop" { // it answers, which would prove that the others are down
			r.change(t, "monitor.pause", monitorsctl.PauseInput{IDs: []string{m.ID}})
		}
	}
	agent := check.Words{Place: "agent"}
	cuts := []string{check.Sentence(check.CutAll, agent), check.Sentence(check.CutPublic, agent)}
	told := "alert.firing critical agent: (" + strings.Join(cuts, "|") + ")"
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, monitorsRoutes("del", "; ")) })
	m3Run(r.ctx, t, r.f.agent, monitorsRoutes("add", " && "))
	r.told(t, 3*time.Minute, told)
	r.await(t, 3*time.Minute, monitorsAll(r.f.agentID, "unmeasured", cuts...))
	waitHosts(r.ctx, t, r.f, 10*time.Second, hostsAt(versionN, r.f.agentID))
	r.told(t, 0, told)
	m3Run(r.ctx, t, r.f.agent, monitorsRoutes("del", " && "))
	r.told(t, monitorsToldIn, told, "alert.resolved critical agent: agent reaches its monitors again")
}

// monitorsRoutes is the command that adds or deletes, for each of monitorsPeers, a route that leads nowhere.
func monitorsRoutes(op, join string) string {
	cmds := make([]string, len(monitorsPeers))
	for i, p := range monitorsPeers {
		a := netip.MustParseAddr(p.address)
		cmds[i] = "sudo ip route " + op + " unreachable " + netip.PrefixFrom(a, a.BitLen()).String()
	}
	return strings.Join(cmds, join)
}

// restart stops the controller for longer than a result counts. Nobody is told anything, and the history says that
// nothing was measured.
func (r *monitorsRun) restart(t *testing.T) {
	r.ready(t)
	v := r.f.controller
	stopped := time.Unix(vmNow(r.ctx, t, v), 0)
	t.Cleanup(func() { _, _ = v.Run(r.ctx, "sudo systemctl start "+update.ControllerUnit) })
	m3Run(r.ctx, t, v, "sudo systemctl stop "+update.ControllerUnit)
	r.sleep(t, monitorsStopped)
	m3Run(r.ctx, t, v, "sudo systemctl start "+update.ControllerUnit)
	r.await(t, 4*time.Minute, monitorsAll("", "up"))
	r.quiet(t)
	for _, m := range r.list(t) {
		if m.IntervalSeconds > 60 {
			continue // its last result still counts
		}
		events, err := r.events(r.ctx, m.ID)
		if err == nil {
			err = monitorsGap(events, stopped)
		}
		if err != nil {
			t.Errorf("%s: %v", m.Name, err)
		}
	}
}

// monitorsGap accepts the events of a monitor, the newest first, when from stopped on it was not measured, because the
// controller did not check, and then up.
func monitorsGap(events []monitorsctl.Event, stopped time.Time) error {
	var since []string
	for _, e := range events {
		if !e.At.Before(stopped) {
			since = append(since, strings.TrimSuffix(e.State+": "+e.Detail, ": "))
		}
	}
	if want := []string{"up", "unmeasured: " + check.Sentence(check.Stopped, check.Words{})}; !slices.Equal(since, want) {
		return fmt.Errorf("harness: since the controller stopped at %s it was, the latest first, %q, want %q",
			stopped.UTC().Format(time.TimeOnly), since, want)
	}
	return nil
}

// member signs in a viewer of the agent's host, who sees the monitors of that host, without what an address can hide,
// and may neither check nor change them.
func (r *monitorsRun) member(t *testing.T) {
	r.ready(t)
	viewer := m10Viewer(r.ctx, t, r.f, "monitors-agents", "monitors-viewer")
	var l monitorsctl.MonitorList
	if err := viewer.Read(r.ctx, "", "monitors.monitor.list/v1", monitorsctl.NoInput{}, &l); err != nil {
		t.Fatal(err)
	}
	var seen, want []string
	for _, m := range l.Monitors {
		seen = append(seen, m.Name)
		if m.MayCheck || strings.Contains(m.Address, monitorsToken) {
			t.Errorf("a viewer sees %s", m3JSON(m))
		}
	}
	var visible, hidden string
	for _, m := range r.list(t) {
		if m.HostID == r.f.agentID {
			visible, want = m.ID, append(want, m.Name)
		} else {
			hidden = m.ID
		}
	}
	if !slices.Equal(seen, want) {
		t.Errorf("a viewer of the agent's host lists the monitors %q, want %q", seen, want)
	}
	err := viewer.Read(r.ctx, "", "monitors.monitor.get/v1", monitorsctl.IDInput{ID: hidden}, nil)
	if err := m10xRefused(err, http.StatusNotFound, "not_found"); err != nil {
		t.Errorf("a viewer reads a monitor of no host: %v", err)
	}
	for _, a := range monitorsctl.Actions() {
		name := a.Spec.Name + "/v1"
		var err error
		switch {
		case a.Spec.Class != core.ClassRead:
			_, err = viewer.Apply(r.ctx, "", name, monitorsctl.IDInput{ID: visible}, nil)
		case a.Spec.Name == monitors.ID+".monitor.check":
			err = viewer.Read(r.ctx, "", name, monitorsctl.CheckInput{IDs: []string{visible}}, nil)
		default:
			continue
		}
		if err := m10xRefused(err, http.StatusForbidden, "auth.forbidden"); err != nil {
			t.Errorf("%s by a viewer: %v", name, err)
		}
	}
}

// load measures what the checks cost a host: first with 20 monitors each minute on both hosts, then with 200 each 30 s
// on the agent's, to 20 of which nothing answers.
func (r *monitorsRun) load(t *testing.T) {
	for _, m := range r.list(t) {
		r.change(t, "monitor.delete", monitorsctl.IDInput{ID: m.ID})
	}
	agent, own := r.agentOn(t, "agent", r.f.agent), r.agentOn(t, "controller", r.f.controller)
	r.sleep(t, 30*time.Second) // for the checks under way
	// The agent gives memory back every two minutes, so only a look that is longer
	// sees what it holds at most.
	idle := r.memory(t, "without a monitor", 150*time.Second, agent, own)
	within := func(what string, used, limit int64) {
		t.Helper()
		if used > limit {
			t.Errorf("%s the agent used %.1f MB, want %.1f MB at most", what, float64(used)/1e6, float64(limit)/1e6)
		}
	}

	few := r.change(t, "suggestion.add", monitorsctl.AddInput{PlaceID: r.f.agentID, Monitors: r.websites("few", 20, 0)})
	r.change(t, "suggestion.add", monitorsctl.AddInput{Monitors: r.websites("own", 20, 0)})
	used := r.memory(t, "with 20 monitors each minute", 150*time.Second, agent, own)
	within("with 20 monitors each minute", used[0], idle[0]+monitorsFewMax)
	within("with 20 monitors each minute on the controller's own host", used[1], monitorsOwnMax)
	if err := m4Undo(r.ctx, r.f.api, few.ID); err != nil {
		t.Fatal(err)
	}

	const many, silent = 200, 20
	for _, name := range []string{"many-a", "many-b"} {
		r.change(t, "suggestion.add", monitorsctl.AddInput{PlaceID: r.f.agentID, Monitors: r.websites(name, many/2, silent/2)})
	}
	if got := r.sql(t, monitorsHurry); got != strconv.Itoa(many) {
		t.Fatalf("the interval of %s monitors is 30 s now, want %d", got, many)
	}
	r.await(t, 5*time.Minute, func(l monitorsctl.MonitorList) error {
		states := map[string]int{}
		for _, m := range l.Monitors {
			if strings.HasPrefix(m.Name, "many-") {
				states[m.State]++
			}
		}
		if states["up"] != many-silent || states["down"] != silent {
			return fmt.Errorf("harness: of %d monitors, to %d of which nothing answers, the states are %v", many, silent, states)
		}
		return nil
	})
	// The checks that decided about the silent ones came out of turn, some right before the turn of their monitor, which
	// then waits for the end of their batch. That evens out within two minutes.
	settling := r.memory(t, "with 200 monitors each 30 s", 2*time.Minute, agent, own)
	from := vmNow(r.ctx, t, r.f.controller)
	used = r.memory(t, "with 200 monitors each 30 s", 3*time.Minute, agent, own)
	to := vmNow(r.ctx, t, r.f.controller)
	for i := range used {
		used[i] = max(used[i], settling[i])
	}
	within("with 200 monitors each 30 s", used[0], idle[0]+monitorsManyMax)
	within("with 20 monitors each minute on the controller's own host", used[1], monitorsOwnMax)
	r.sleep(t, 25*time.Second) // for the checks under way
	late, err := monitorsPace(r.sql(t, monitorsBegun(from, to)), many, 30, from, to)
	if err != nil {
		t.Error(err)
	}
	if n := len(late); n > 0 {
		t.Logf("%d checks began %d s after their turn in the median, 95 %% of them within %d s and the last after %d s",
			n, late[n/2], late[n*95/100], late[n-1])
	}
}

// websites are n addresses at the runner's website, but for silent of them at a port where the controller's firewall
// drops every packet.
func (r *monitorsRun) websites(name string, n, silent int) []monitorsctl.Added {
	list := make([]monitorsctl.Added, n)
	for i := range list {
		list[i] = monitorsctl.Added{Name: fmt.Sprintf("%s-%d", name, i), Target: r.shop.url() + strconv.Itoa(i)}
		if i < silent {
			list[i].Target = "http://" + targetIPv4 + ":81/" + strconv.Itoa(i)
		}
	}
	return list
}

// monitorsHurry gives the monitors of step load an interval of 30 s, which monitors.suggestion.add does not take, and
// answers how many there are.
const monitorsHurry = `UPDATE monitors_monitors SET interval_s = 30 WHERE name LIKE 'many-%'; SELECT changes();`

// monitorsBegun answers when the checks of each of these monitors began between two times, as
// "<id>|<number of outcomes>|<time>,<time>".
func monitorsBegun(from, to int64) string {
	return fmt.Sprintf(`SELECT m.id, count(DISTINCT r.code), group_concat(r.at) FROM monitors_results r JOIN monitors_monitors m ON m.n = r.monitor
		WHERE m.name LIKE 'many-%%' AND r.at BETWEEN %d AND %d GROUP BY m.id`, from, to)
}

// monitorsPace reads what monitorsBegun answers about n monitors with that interval, and answers how many seconds after
// its turn each check began, sorted. None may begin more than monitorsLateMax after its turn, or not at all. While a
// monitor is undecided, which only one with more than one outcome can be, a check is due monitorsLook after the last one.
func monitorsPace(out string, n, interval int, from, to int64) (late []int64, err error) {
	var wrong []string
	lines := strings.Fields(out)
	for _, line := range lines {
		id, rest, _ := strings.Cut(line, "|")
		outcomes, list, _ := strings.Cut(rest, "|")
		var began []int64
		for s := range strings.SplitSeq(list, ",") {
			at, err := strconv.ParseInt(s, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("harness: read when the checks of a monitor began, %q: %w", line, err)
			}
			began = append(began, at)
		}
		slices.Sort(began)
		last := from
		for i, at := range append(began, to) {
			if gap := at - last; gap > int64(interval)+monitorsLateMax {
				wrong = append(wrong, fmt.Sprintf("%s: none for %d s before %s", id, gap, time.Unix(at, 0).UTC().Format(time.TimeOnly)))
			}
			before := last
			if last = at; i == len(began) {
				break
			}
			after := (at - int64(monitorsctl.Turn(id, interval))) % int64(interval)
			if i > 0 && at-before <= after {
				continue // the check before was that of this turn
			}
			if i > 0 && outcomes != "1" {
				after = min(after, max(at-before-monitorsLook, 0))
			}
			if late = append(late, after); after > monitorsLateMax {
				wrong = append(wrong, fmt.Sprintf("%s: at %s, %d s late", id, time.Unix(at, 0).UTC().Format(time.TimeOnly), after))
			}
		}
	}
	slices.Sort(late)
	if missing := n - len(lines); missing > 0 {
		wrong = append(wrong, fmt.Sprintf("%d of %d monitors were not checked", missing, n))
	}
	if len(wrong) > 0 {
		return late, fmt.Errorf("harness: %d checks did not begin within %d s of their turn: %s", len(wrong), monitorsLateMax,
			strings.Join(wrong[:min(len(wrong), 20)], "; "))
	}
	return late, nil
}

// monitorsAgent is the process of the agent on a host.
type monitorsAgent struct {
	host string
	v    *vm.VM
	pid  int
}

func (r *monitorsRun) agentOn(t *testing.T, host string, v *vm.VM) monitorsAgent {
	t.Helper()
	pid, err := fpMainPID(r.ctx, v, update.AgentUnit)
	if err != nil {
		t.Fatal(err)
	}
	return monitorsAgent{host: host, v: v, pid: pid}
}

// memory samples the resident memory of the agents for d and answers the most that each used, in bytes. The process of
// one that ended meanwhile has none, which fails the test.
func (r *monitorsRun) memory(t *testing.T, with string, d time.Duration, agents ...monitorsAgent) []int64 {
	t.Helper()
	most := make([]int64, len(agents))
	for end := time.Now().Add(d); time.Now().Before(end); r.sleep(t, fpSampleEvery) {
		for i, a := range agents {
			rss, err := fpRSS(r.ctx, a.v, a.pid)
			if err != nil {
				t.Fatalf("%s: the memory of process %d, the agent on %s: %v", with, a.pid, a.host, err)
			}
			most[i] = max(most[i], rss)
			t.Logf("%s: the agent on %s uses %.1f MB", with, a.host, float64(rss)/1e6)
		}
	}
	return most
}

// sql runs statements on the controller's database and answers what they print.
func (r *monitorsRun) sql(t *testing.T, statements string) string {
	t.Helper()
	return strings.TrimSpace(m3Run(r.ctx, t, r.f.controller,
		"sudo sqlite3 -cmd '.timeout 10000' "+paths.Production().ControllerDB()+" "+m3Quote(statements)))
}

// ready begins a step: it resumes what the step before has paused, waits until every monitor is up and notes which
// messages were there before.
func (r *monitorsRun) ready(t *testing.T) {
	t.Helper()
	var in monitorsctl.ResumeInput
	for _, m := range r.list(t) {
		if m.State == "paused" {
			in.IDs = append(in.IDs, m.ID)
		}
	}
	if len(in.IDs) > 0 {
		r.change(t, "monitor.resume", in)
	}
	r.await(t, 4*time.Minute, monitorsAll("", "up"))
	r.mark = len(r.hook.deliveries())
}

// change applies the action monitors.<name>.
func (r *monitorsRun) change(t *testing.T, name string, in any) Change {
	t.Helper()
	ch, err := r.f.api.Apply(r.ctx, "", monitors.ID+"."+name+"/v1", in, nil)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// until reads the monitors until accept takes them. A controller that does not answer has not come to that yet.
func (r *monitorsRun) until(timeout time.Duration, accept func(monitorsctl.MonitorList) error) (l monitorsctl.MonitorList, err error) {
	err = eventually(r.ctx, timeout, func(ctx context.Context) error {
		l = monitorsctl.MonitorList{}
		if err := r.f.api.Read(ctx, "", "monitors.monitor.list/v1", monitorsctl.NoInput{}, &l); err != nil {
			return err
		}
		return accept(l)
	})
	return l, err
}

// await is until, and fails the test when timeout passes.
func (r *monitorsRun) await(t *testing.T, timeout time.Duration, accept func(monitorsctl.MonitorList) error) {
	t.Helper()
	if _, err := r.until(timeout, accept); err != nil {
		t.Fatal(err)
	}
}

func (r *monitorsRun) list(t *testing.T) []monitorsctl.Monitor {
	t.Helper()
	l, err := r.until(time.Minute, func(monitorsctl.MonitorList) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	return l.Monitors
}

func (r *monitorsRun) events(ctx context.Context, id string) ([]monitorsctl.Event, error) {
	var l monitorsctl.EventList
	err := r.f.api.Read(ctx, "", "monitors.monitor.events/v1", monitorsctl.EventsInput{ID: id}, &l)
	return l.Events, err
}

// monitorsAll accepts a list in which every monitor that place checks, "" for any place, is in state and says one of
// details why, or nothing when there are none. A paused one does not count.
func monitorsAll(place, state string, details ...string) func(monitorsctl.MonitorList) error {
	if len(details) == 0 {
		details = []string{""}
	}
	return func(l monitorsctl.MonitorList) error {
		counted, others := 0, []string{}
		for _, m := range l.Monitors {
			if m.State == "paused" || place != "" && m.PlaceID != place {
				continue
			}
			counted++
			if m.State != state || !slices.Contains(details, m.Detail) {
				others = append(others, monitorsLine(m))
			}
		}
		if counted == 0 {
			return errors.New("harness: there is no monitor")
		}
		if len(others) > 0 {
			return fmt.Errorf("harness: %d of %d monitors are not %s yet:\n%s", len(others), counted, state, strings.Join(others, "\n"))
		}
		return nil
	}
}

// monitorsLine says on one line what is known of m.
func monitorsLine(m monitorsctl.Monitor) string {
	text := fmt.Sprintf("%s, %s %s from %s: %s since %s", m.Name, m.Kind, m.Address, cmp.Or(m.PlaceName, "no host"), m.State,
		m.Since.Format(time.TimeOnly))
	if m.Detail != "" {
		text += ", " + m.Detail
	}
	if m.Last != nil {
		text += fmt.Sprintf("; last check at %s, passed %t in %d ms %s", m.Last.At.Format(time.TimeOnly), m.Last.Passed, m.Last.Ms, m.Last.Detail)
	}
	if m.Run != nil {
		text += "; run " + m3JSON(m.Run)
	}
	if m.Certificate != nil {
		text += "; certificate " + m3JSON(m.Certificate)
	}
	return text
}

// told waits until the messages since the step began are exactly want, regular expressions in their order, and requires
// that none follows. The controller sends within 5 s.
func (r *monitorsRun) told(t *testing.T, timeout time.Duration, want ...string) {
	t.Helper()
	began := time.Now()
	hosts := map[string]string{r.f.agentID: "agent", r.f.localID: "controller"}
	compare := func(context.Context) error {
		return monitorsTold(monitorsMessages(r.hook.deliveries()[r.mark:], hosts), want...)
	}
	if err := eventually(r.ctx, timeout, compare); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d messages, as wanted, after %s", len(want), time.Since(began).Round(time.Second))
	r.sleep(t, 8*time.Second)
	if err := compare(r.ctx); err != nil {
		t.Fatalf("another message came: %v", err)
	}
}

// quiet requires that the monitors have sent nothing since the step began.
func (r *monitorsRun) quiet(t *testing.T) {
	t.Helper()
	r.told(t, 0)
}

// monitorsMessages words the alerts in ds, each once, and with the names in hosts. It says what is not as usual: a
// signature that is not valid, and the doubt about a target when no other monitor could tell. It leaves out the alerts
// of the metrics module, whose titles hold the name of a rule.
func monitorsMessages(ds []m10Delivery, hosts map[string]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range ds {
		rule := strings.TrimPrefix(d.Title, "Resolved: ")
		if d.Kind != core.NotifyAlertFiring && d.Kind != core.NotifyAlertResolved || seen[d.ID] ||
			strings.HasPrefix(rule, "Host offline on ") || strings.HasPrefix(rule, "Disk almost full on ") {
			continue
		}
		seen[d.ID] = true
		text := fmt.Sprintf("%s %s %s: %s", d.Kind, d.Severity, cmp.Or(hosts[d.HostID], d.HostID, "no host"), d.Title)
		if !d.Signed {
			text += ", without a valid signature"
		}
		if strings.Contains(d.Body, "no other monitor there can tell") {
			text += ", in doubt"
		}
		out = append(out, text)
	}
	return out
}

// monitorsTold accepts messages that match want, regular expressions, one by one.
func monitorsTold(got []string, want ...string) error {
	if !slices.EqualFunc(got, want, func(g, w string) bool { return regexp.MustCompile("^(?:" + w + ")$").MatchString(g) }) {
		return fmt.Errorf("harness: the monitors told %q, want %q", got, want)
	}
	return nil
}

func (r *monitorsRun) sleep(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case <-r.ctx.Done():
		t.Fatal(r.ctx.Err())
	case <-time.After(d):
	}
}

// explain logs what can tell why step failed, which began at began: the monitors with their history, the hosts that
// check them, the alerts, every message, and what the services of both hosts logged.
func (r *monitorsRun) explain(t *testing.T, step string, began time.Time) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 2*time.Minute)
	defer cancel()
	t.Logf("step %s failed; it began at %s", step, began.UTC().Format(time.TimeOnly))
	var l monitorsctl.MonitorList
	if err := r.f.api.Read(ctx, "", "monitors.monitor.list/v1", monitorsctl.NoInput{}, &l); err != nil {
		t.Logf("the monitors: %v", err)
	}
	t.Logf("%d monitors; the controller checks: %t; hosts that check: %s", len(l.Monitors), l.Running, m3JSON(l.Places))
	for _, m := range l.Monitors[:min(len(l.Monitors), 30)] {
		events, err := r.events(ctx, m.ID)
		history := make([]string, len(events))
		for i, e := range events {
			history[i] = strings.TrimSpace(fmt.Sprintf("%s %s %s", e.At.Format(time.TimeOnly), e.State, e.Detail))
		}
		if err != nil {
			history = []string{err.Error()}
		}
		t.Logf("%s\n\tthe latest first: %s", monitorsLine(m), strings.Join(history, "; "))
	}
	var alerts monitorsctl.AlertList
	if err := r.f.api.Read(ctx, "", "monitors.alert.list/v1", monitorsctl.NoInput{}, &alerts); err != nil {
		t.Logf("the alerts: %v", err)
	}
	for _, a := range alerts.Alerts {
		t.Logf("alert %s", m3JSON(a))
	}
	for i, d := range r.hook.deliveries() {
		t.Logf("message %d, before the step: %t: %s", i, i < r.mark, m3JSON(d))
	}
	for name, v := range map[string]*vm.VM{"controller": r.f.controller, "agent": r.f.agent} {
		out, err := v.Run(ctx, fmt.Sprintf("systemctl is-active %[1]s %[2]s; ip route show table all type unreachable; "+
			"ip -6 route show table all type unreachable; sudo journalctl -u %[1]s -u %[2]s --since @%[3]d --no-pager -o short-iso | tail -n 60",
			update.ControllerUnit, update.AgentUnit, began.Unix()))
		if err != nil {
			t.Logf("%s: %v", name, err)
		}
		t.Logf("%s: state of both services, routes that lead nowhere, journal:\n%s", name, out)
	}
}

// monitorsCertificate is a certificate for the runner's address from from until until, and the authority it comes from.
func monitorsCertificate(t *testing.T, from, until time.Time) (*tls.Certificate, []byte) {
	t.Helper()
	ca, cert, key, err := m12Certs(from, until, net.ParseIP(m10HookHost))
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	return &pair, ca
}

// monitorsSite is a website on the runner, behind TLS, which the hosts reach at m10HookHost.
type monitorsSite struct {
	cert atomic.Pointer[tls.Certificate]
	port string
	srv  *http.Server // nil while it is stopped
}

// monitorsStartSite starts a website at a free port; the test's cleanup stops it.
func monitorsStartSite(ctx context.Context, t *testing.T) *monitorsSite {
	t.Helper()
	s := &monitorsSite{port: "0"}
	s.start(ctx, t)
	t.Cleanup(s.stop)
	return s
}

func (s *monitorsSite) address() string { return net.JoinHostPort(m10HookHost, s.port) }

func (s *monitorsSite) url() string { return "https://" + s.address() + "/" }

// start lets s serve at the port it had before, unless it does already. While it was stopped, a connection of another
// program can have got that port, for a minute after its end at most.
func (s *monitorsSite) start(ctx context.Context, t *testing.T) {
	t.Helper()
	if s.srv != nil {
		return
	}
	var ln net.Listener
	if err := eventually(ctx, 90*time.Second, func(context.Context) (err error) {
		ln, err = net.Listen("tcp", net.JoinHostPort("127.0.0.1", s.port))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, s.port, _ = net.SplitHostPort(ln.Addr().String())
	srv := &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }),
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          log.New(io.Discard, "", 0), // it would hold a line for each check of a certificate
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12,
			GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return s.cert.Load(), nil }},
	}
	go func() { _ = srv.ServeTLS(ln, "", "") }()
	s.srv = srv
}

func (s *monitorsSite) stop() {
	if s.srv != nil {
		_ = s.srv.Close()
		s.srv = nil
	}
}
