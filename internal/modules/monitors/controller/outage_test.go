package controller

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

// These tests play one place with the network around it for hours, against the functions that the service itself uses
// between its reads and its writes. Times are seconds since the start of the play.

// target is a monitor of a play. network is where a check that passes finds it.
type target struct {
	name, address, network string
	other                  string // its address of the other family, which a check tries too
	literal                bool   // the monitor names the address, so nothing is looked up
	interval, timeout      int
	downAfter, upAfter     int
	pauses                 [][2]int // from, until
	severity               string
	key                    int64
	log                    []change
	checks                 []float64 // when they began
}

// world says how a check of a target that begins at at ends: with "ok", with a reason, or with "foreign" for the
// certificate of somebody else. "status@private" is an answer from another network than its own, "ok@other" one from the
// other address, and "timeout@both" none from either. took is how long that takes; 0 stands for the usual time.
type world func(t *target, at float64) (how string, took float64)

// steady is a world in which a check takes the usual time.
func steady(how func(t *target, at float64) string) world {
	return func(t *target, at float64) (string, float64) { return how(t, at), 0 }
}

// play is one place, what the service knows of it and what was told.
type play struct {
	t       testing.TB
	s       *service
	targets []*target
	list    []known
	cuts    map[string]cut
	board   *board
	problem string // what keeps the place from checking
	world   world
	online  func(at int) bool // the place, for the controller
	running func(at int) bool // the controller
	flying  []flight
	next    float64   // the earliest start of the next check: the agent starts one each 100 ms
	open    []float64 // the ends of the checks that hold one of the agent's places
	told    []string  // in short, without the times
	times   []float64
	unsaid  []int // how many messages there were when a cut-off ended without one, as all behind it were paused
}

type flight struct {
	batch   *batch
	end     float64
	results map[string]check.Result
}

func moment(at float64) time.Time {
	return time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC).Add(time.Duration(at * float64(time.Second)))
}

// newPlay is a play of targets; what they leave out is that of the default monitor.
func newPlay(t testing.TB, w world, targets ...[]*target) *play {
	p := &play{t: t, s: &service{}, cuts: map[string]cut{}, board: &board{alerts: map[alertKey]*alert{}}, world: w,
		online: func(int) bool { return true }, running: func(int) bool { return true }}
	p.targets = slices.Concat(targets...)
	for i, g := range p.targets {
		g.interval, g.timeout = cmp.Or(g.interval, defaultInterval), cmp.Or(g.timeout, defaultTimeout)
		g.downAfter, g.upAfter, g.severity = cmp.Or(g.downAfter, defaultDownAfter), cmp.Or(g.upAfter, defaultUpAfter), cmp.Or(g.severity, core.SeverityCritical)
		g.key = int64(i + 1)
		host := g.name + ".example.com"
		if g.literal {
			host = g.address
		}
		p.list = append(p.list, known{place: "web-1", monitor: monitor{n: g.key, id: g.name, rev: 1, createdAt: moment(0).Unix(),
			Definition: Definition{Name: g.name, Kind: check.KindTCP, Target: host + ":443", IntervalSeconds: g.interval, TimeoutSeconds: g.timeout,
				DownAfter: g.downAfter, UpAfter: g.upAfter, Severity: g.severity, PlaceID: "web-1"}}})
		p.start(&p.list[i], 0)
	}
	return p
}

// start makes k a monitor that was never checked.
func (p *play) start(k *known, at float64) {
	k.standing = standing{countsUntil: lasting(moment(at).Unix(), k.IntervalSeconds)}
	k.enter(change{at: moment(at).Unix(), state: stateWaiting})
}

func (p *play) of(k *known) *target { return p.targets[k.n-1] }

// step is a pass of the service at at, which takes the answers of f if there is one.
func (p *play) step(at float64, f *flight) map[string]*peers {
	now := moment(at)
	if f != nil {
		p.problem = ""
	}
	for i := range p.list {
		p.list[i].problem = p.problem
	}
	groups := p.s.gather(p.list, map[string]map[string]cut{"web-1": p.cuts})
	if f != nil {
		p.s.land(f.batch)
		for i := range p.list {
			k := &p.list[i]
			r, ok := f.results[k.id]
			switch {
			case !ok || k.pausedAt != 0 || f.batch.revs[k.id] != k.rev:
			case r.Outcome == check.Skipped:
				k.miss = check.Number(r.Reason)
			default:
				k.hear(r, f.batch.sent.Add(time.Duration(r.StartedMs)*time.Millisecond), now)
			}
		}
	}
	p.s.decide(groups, now)
	for i := range p.list {
		k := &p.list[i]
		g := p.of(k)
		for _, c := range k.changes { // as note dates them
			if c.at = min(c.at, now.Unix()); len(g.log) > 0 {
				c.at = max(c.at, g.log[len(g.log)-1].at+1)
			}
			k.since, g.log = c.at, append(g.log, c)
		}
		k.changes = nil
	}
	p.tell(at, groups)
	return groups
}

func (p *play) say(at float64, what string) {
	p.told, p.times = append(p.told, what), append(p.times, at)
}

// tell notes the messages of a pass, each by itself. A rule of the metrics module tells that the place is offline.
func (p *play) tell(at float64, groups map[string]*peers) {
	now := moment(at).Unix()
	covered := func() (map[string]bool, error) { return map[string]bool{"web-1": true}, nil }
	if err := p.s.follow(p.board, p.list, groups, covered, now); err != nil {
		p.t.Fatal(err)
	}
	for _, m := range p.board.due {
		tell([]message{m}, now)
		p.say(at, m.short())
	}
	p.board.due = nil
	for k, a := range p.board.alerts {
		if a.gone {
			delete(p.board.alerts, k)
			if k.kind == alertCutOff {
				p.unsaid = append(p.unsaid, len(p.told))
			}
		}
	}
}

// short is what m tells.
func (m message) short() string {
	what := map[string]string{"down true": " is down", "down false": " is up again", "cut_off true": " is cut off: ", "cut_off false": " is back",
		"no_result true": " brings no result", "no_result false": " brings results again"}[fmt.Sprint(m.kind, " ", m.to.firing)]
	if strings.Contains(m.body, "no other monitor there can tell") {
		what += ", alone"
	}
	if m.kind == alertCutOff && m.step != "" {
		what = " is cut off from more: "
	}
	for _, scope := range cutOrder {
		if m.kind == alertCutOff && m.title == check.Sentence(scope, check.Words{Place: m.name}) {
			what += scope
		}
	}
	return m.name + what
}

// pause begins and ends the pauses of the targets as the changes of a person do.
func (p *play) pause(at int) {
	for i := range p.list {
		k := &p.list[i]
		g := p.of(k)
		paused := slices.ContainsFunc(g.pauses, func(b [2]int) bool { return b[0] <= at && at < b[1] })
		switch {
		case paused && k.pausedAt == 0:
			k.pausedAt = moment(float64(at)).Unix()
			k.failures, k.successes, k.firstAt = 0, 0, 0
			k.enter(change{at: k.pausedAt, state: statePaused})
			delete(p.board.alerts, alertKey{alertDown, k.id})
			p.say(float64(at), g.name+" is paused")
		case !paused && k.pausedAt != 0:
			k.pausedAt = 0
			k.rev++
			p.start(k, float64(at))
		}
	}
}

// result is what the agent answers about a check of g that ends as how says.
func (g *target) result(how string, took float64) (check.Result, float64) {
	how, where, _ := strings.Cut(how, "@")
	r := check.Result{ID: g.name, Outcome: check.OK, Address: g.address, Network: g.network, Faults: []string{}}
	switch where {
	case "private":
		r.Address, r.Network = "192.168.1.1", netPrivate
	case "public":
		r.Network = netPublic
	case "other":
		r.Address = g.other
	case "both":
		r.BothTried = true
	}
	usual := 0.3
	switch how {
	case "ok":
	case "dns":
		r.Reason, r.Address, r.Network, usual = check.DNSFailed, "", "", min(5, float64(g.timeout)/2)
	case "timeout":
		r.Reason, usual = check.Timeout, float64(g.timeout)
	case "foreign":
		r.Reason, r.Faults = check.BadCertificate, []string{check.Expired, check.WrongName}
	case "skipped":
		r = check.Result{ID: g.name, Reason: check.PlaceBusy, Faults: []string{}}
	default:
		r.Reason = map[string]string{"refused": check.ConnectionRefused, "unreachable": check.Unreachable, "status": check.WrongStatus}[how]
	}
	r.Outcome = check.Outcome(r.Reason)
	took = cmp.Or(took, usual)
	r.Ms = int(took * 1000)
	return r, took
}

// depart plays the agent for the batches that were sent at at: they take turns in starting a check each 100 ms, at most
// 64 are open, and one that could not end within 45 s is skipped.
func (p *play) depart(at float64, batches []*batch, lists [][]*known) {
	ends := make([]float64, len(batches))
	results := make([]map[string]check.Result, len(batches))
	p.next = max(p.next, at)
	for i := 0; ; i++ {
		some := false
		for n, list := range lists {
			if i >= len(list) {
				continue
			}
			if some = true; results[n] == nil {
				results[n], ends[n] = map[string]check.Result{}, at
			}
			g := p.of(list[i])
			start := p.next
			p.open = slices.DeleteFunc(p.open, func(end float64) bool { return end <= start })
			if len(p.open) >= 64 {
				slices.Sort(p.open)
				start = p.open[len(p.open)-64]
			}
			g.checks = append(g.checks, start)
			if start+float64(g.timeout) > at+45 {
				results[n][g.name], _ = g.result("skipped", 0)
				continue
			}
			p.next = start + 0.1
			r, took := g.result(p.world(g, start))
			r.StartedMs = int((start - at) * 1000)
			if !r.Valid(check.KindTCP) {
				p.t.Fatalf("no agent answers %+v", r)
			}
			results[n][g.name], ends[n] = r, max(ends[n], start+took)
			p.open = append(p.open, start+took)
		}
		if !some {
			break
		}
	}
	for n, b := range batches {
		p.flying = append(p.flying, flight{batch: b, end: ends[n], results: results[n]})
	}
}

// until plays until end.
func (p *play) until(end int) *play {
	up := false
	hosts := map[string]place{"web-1": {id: "web-1", name: "web-1", state: core.HostEnrolled}}
	for at := 0; at < end; at += 10 {
		if !p.running(at) {
			up, p.flying = false, nil
			continue
		}
		if !up {
			up = true
			p.s.begin(moment(float64(at)).Unix())
		}
		slices.SortStableFunc(p.flying, func(a, b flight) int { return cmp.Compare(a.end, b.end) })
		for len(p.flying) > 0 && p.flying[0].end <= float64(at) {
			f := p.flying[0]
			p.flying = p.flying[1:]
			p.step(f.end, &f)
		}
		p.pause(at)
		groups := p.step(float64(at), nil)
		if !p.online(at) {
			p.problem = check.PlaceOffline
			continue
		}
		var batches []*batch
		var lists [][]*known
		p.s.send(groups, hosts, moment(float64(at)), func(place string, list []*known) {
			b := p.s.launch(place, list, false, moment(float64(at)).Unix(), moment(float64(at)))
			b.cancel = func() {}
			batches, lists = append(batches, b), append(lists, list)
		})
		p.depart(float64(at), batches, lists)
	}
	return p
}

// states is the history of g, one word for each change.
func (g *target) states() string {
	out := make([]string, len(g.log))
	for i, c := range g.log {
		out[i] = c.state
	}
	return strings.Join(out, " ")
}

// some makes n targets of a kind, the i-th by make.
func some(n int, one func(i int) *target) []*target {
	out := make([]*target, n)
	for i := range out {
		out[i] = one(i)
	}
	return out
}

func one(name, address, network string) *target {
	return &target{name: name, address: address, network: network}
}

// often are the intervals of the public sites of most plays, in turn.
var often = [...]int{60, 60, 60, 300, 3600}

func public(n int) []*target {
	return some(n, func(i int) *target {
		return &target{name: fmt.Sprintf("p%d", i), address: fmt.Sprintf("203.0.113.%d", i), network: "public", interval: often[i%5]}
	})
}

func lan(n int) []*target {
	return some(n, func(i int) *target {
		return &target{name: fmt.Sprintf("l%d", i), address: fmt.Sprintf("192.168.0.%d", i), network: "private", literal: true}
	})
}

func lanNames(n int) []*target {
	return some(n, func(i int) *target {
		return one(fmt.Sprintf("n%d", i), fmt.Sprintf("192.168.0.%d", i), "private")
	})
}

// own are sites that the place serves itself, under names of the internet.
func own(n int) []*target {
	return some(n, func(i int) *target {
		return &target{name: fmt.Sprintf("o%d", i), address: "198.51.100.7", network: "local", interval: [...]int{60, 60, 300, 60, 3600}[i%5]}
	})
}

// ledBack are sites of one's own that the router leads back inside.
func ledBack(n int) []*target {
	return some(n, func(i int) *target { return one(fmt.Sprintf("r%d", i), "198.51.100.7", "nearby") })
}

func tailnet(n int) []*target {
	return some(n, func(i int) *target {
		return &target{name: fmt.Sprintf("t%d", i), address: fmt.Sprintf("100.64.0.%d", i), network: "tailnet", literal: true}
	})
}

func tailnetNames(n int) []*target {
	return some(n, func(i int) *target { return one(fmt.Sprintf("m%d", i), fmt.Sprintf("100.64.0.%d", i), "tailnet") })
}

// sixes are targets on the internet that have IPv6 only, and doubles those that a check reaches over IPv6 first.
func sixes(n int) []*target {
	return some(n, func(i int) *target {
		return &target{name: fmt.Sprintf("v%d", i), address: fmt.Sprintf("2001:db8:1::%d", i+1), network: "public", interval: often[i%5]}
	})
}

func doubles(n int) []*target {
	return some(n, func(i int) *target {
		return &target{name: fmt.Sprintf("b%d", i), address: fmt.Sprintf("2001:db8:2::%d", i+1), other: fmt.Sprintf("203.0.113.%d", 100+i), network: "public"}
	})
}

// wayOf is the family of an address.
func wayOf(address string) string {
	if strings.Contains(address, ":") {
		return "6"
	}
	return "4"
}

// without is how a check of g ends while the address families in lost lead nowhere.
func (g *target) without(lost string) string {
	switch {
	case !strings.Contains(lost, wayOf(g.address)):
		return "ok"
	case g.other == "":
		return "unreachable"
	case !strings.Contains(lost, wayOf(g.other)):
		return "ok@other"
	}
	return "unreachable@both"
}

// each lets change every one of targets.
func each(targets []*target, change func(g *target)) []*target {
	for _, g := range targets {
		change(g)
	}
	return targets
}

func alone(targets ...*target) []*target { return targets }

const (
	goes, comes = 4000, 4600 // an outage of ten minutes
	forever     = 1 << 30

	always   = "waiting up"
	falls    = "waiting up down"
	returns  = "waiting up down up"
	hidden   = "waiting up unmeasured"
	gap      = "waiting up unmeasured up"
	cutOff   = "web-1 is cut off: "
	cutMore  = "web-1 is cut off from more: "
	backLine = "web-1 is back"
)

func during(at float64) bool { return goes <= at && at < comes }

// news is what is told about each of names.
func news(names []*target, what ...string) (out []string) {
	for _, g := range names {
		for _, w := range what {
			out = append(out, g.name+" "+w)
		}
	}
	return out
}

func TestOutageRules(t *testing.T) {
	t.Run("table", testOutageTable)
	t.Run("dates", testOutageDates)
	t.Run("cost", testOutageCost)
	t.Run("uplink", testUplink)
	t.Run("partial", testPartial)
	t.Run("mixed", testMixed)
	t.Run("many", testManyTargets)
}

// outage is one row of the table: what goes wrong, and what is told and booked for it.
type outage struct {
	name    string
	targets [][]*target
	world   func(g *target, at float64) string
	end     int // 9000 when left out
	online  func(at int) bool
	running func(at int) bool
	told    []string
	states  map[string]string // of some of the targets

	backAfter float64           // when the place is told to be back at the earliest
	why       map[string]string // some were not measured
}

func testOutageTable(t *testing.T) {
	is := func(g *target, prefix string) bool { return strings.HasPrefix(g.name, prefix) }
	// fails lets the targets that which names end their checks as how says while when holds.
	fails := func(how string, when func(at float64) bool, which func(g *target) bool) func(*target, float64) string {
		return func(g *target, at float64) string {
			if when(at) && which(g) {
				return how
			}
			return "ok"
		}
	}
	from := func(begin float64) func(float64) bool { return func(at float64) bool { return at >= begin } }
	named := func(names ...string) func(*target) bool {
		return func(g *target) bool { return slices.Contains(names, g.name) }
	}
	kind := func(prefix string) func(*target) bool { return func(g *target) bool { return is(g, prefix) } }
	in := func(networks ...string) func(*target) bool {
		return func(g *target) bool { return slices.Contains(networks, g.network) }
	}
	anything := func(*target) bool { return true }
	const down, up, isAlone = "is down", "is up again", "is down, alone"
	uplink := []string{cutOff + check.CutPublic, backLine}
	names := []string{cutOff + check.CutPublicNames, backLine}
	paused := func(targets []*target, names ...string) []*target {
		return each(targets, func(g *target) {
			if slices.Contains(names, g.name) {
				g.pauses = [][2]int{{3000, forever}}
			}
		})
	}
	hosts := func() []*target { return alone(one("h", "127.0.1.1", "local")) } // a name in /etc/hosts
	two := func() []*target {
		return alone(one("a", "203.0.113.1", "public"), &target{name: "b", address: "203.0.113.2", network: "public", interval: 300})
	}
	dying := func(n int) []*target {
		return some(n, func(i int) *target { return one(fmt.Sprintf("d%d", i), fmt.Sprintf("203.0.113.%d", i), "public") })
	}
	living := func(n, interval int) []*target {
		return some(n, func(i int) *target {
			return &target{name: fmt.Sprintf("a%d", i), address: fmt.Sprintf("203.0.114.%d", i), network: "public", interval: interval}
		})
	}
	domain := func(n int) []*target {
		return some(n, func(i int) *target { return one(fmt.Sprintf("s%d", i), fmt.Sprintf("203.0.113.%d", i), "public") })
	}
	hourly := func(name, address string) *target {
		return &target{name: name, address: address, network: "public", interval: 3600}
	}
	half := func(g *target, at float64) string {
		switch {
		case !is(g, "p") || !during(at):
			return "ok"
		case g.key%2 == 0:
			return "dns"
		}
		return "timeout"
	}
	router := func(plain string) func(*target, float64) string {
		return func(g *target, at float64) string {
			switch {
			case !is(g, "p") || !during(at):
				return "ok"
			case g.name == "p1" || g.name == "p5":
				return plain
			}
			return "foreign@private"
		}
	}
	busy := func(name string) func(*target, float64) string {
		return func(g *target, at float64) string {
			switch {
			case at < goes:
				return "ok"
			case g.name == name:
				return "skipped"
			}
			return "timeout"
		}
	}

	// loses takes the address families in lost from the targets on the internet while when holds.
	loses := func(lost string, when func(at float64) bool) func(*target, float64) string {
		return func(g *target, at float64) string {
			if when(at) && g.network == netPublic {
				return g.without(lost)
			}
			return "ok"
		}
	}
	// here are targets inside with an address each.
	here := func(network string, addresses ...string) []*target {
		return some(len(addresses), func(i int) *target {
			return &target{name: fmt.Sprintf("u%d", i), address: addresses[i], network: network, literal: true}
		})
	}

	table := []outage{
		// One of the two address families goes.
		{name: "the place loses its IPv6", targets: [][]*target{sixes(3), public(5), lan(2)}, world: loses("6", during), told: []string{cutOff + check.CutPublicIPv6, backLine},
			states: map[string]string{"v0": gap, "v2": gap, "p0": always, "l0": always}, why: map[string]string{"v0": check.CutPublicIPv6}},
		{name: "the place loses its IPv4", targets: [][]*target{public(10), sixes(2), doubles(2)}, world: loses("4", during), told: []string{cutOff + check.CutPublicIPv4, backLine},
			states: map[string]string{"p0": gap, "p4": gap, "v0": always, "b0": always}, why: map[string]string{"p0": check.CutPublicIPv4}},
		{name: "the place loses its IPv6, which some targets do without", targets: [][]*target{sixes(2), doubles(3)}, world: loses("6", during),
			told: []string{cutOff + check.CutPublicIPv6, backLine}, states: map[string]string{"v0": gap, "b0": always}},
		{name: "the place loses both", targets: [][]*target{sixes(3), public(5), doubles(2)}, world: loses("46", during), told: uplink,
			states: map[string]string{"v0": gap, "p0": gap, "b0": gap}, why: map[string]string{"v0": check.CutPublic, "p0": check.CutPublic, "b0": check.CutPublic}},
		{name: "the place loses both, and one target has IPv6", targets: [][]*target{sixes(1), public(5)}, world: loses("46", during), told: uplink,
			states: map[string]string{"v0": gap, "p0": gap}},
		{name: "the place loses both, and one target each has them", targets: [][]*target{sixes(1), public(1)}, world: loses("46", during), told: uplink,
			states: map[string]string{"v0": gap, "p0": gap}},
		{name: "the place loses both, and IPv6 comes back later", targets: [][]*target{sixes(3), public(5)}, world: func(g *target, at float64) string {
			if during(at) {
				return g.without("46")
			}
			return loses("6", func(at float64) bool { return at >= comes && at < 5400 })(g, at)
		}, told: append(slices.Clone(uplink), cutOff+check.CutPublicIPv6, backLine), states: map[string]string{"p0": gap, "v0": "waiting up unmeasured up"}, backAfter: comes},
		{name: "the place lacks IPv6 for long, and then loses IPv4", targets: [][]*target{sixes(2), public(5)}, world: func(g *target, at float64) string {
			switch {
			case during(at):
				return g.without("46")
			case at >= 1000:
				return g.without("6")
			}
			return "ok"
		}, told: []string{cutOff + check.CutPublicIPv6, cutMore + check.CutPublic, backLine, cutOff + check.CutPublicIPv6}, states: map[string]string{"p0": gap, "v0": hidden}},
		{name: "a router answers in place of all for a moment, while the place lacks IPv6", targets: [][]*target{sixes(2), public(5)}, world: func(g *target, at float64) string {
			switch {
			case at >= goes && at < goes+30:
				return "foreign@private"
			case at >= 3000 && at < 6000:
				return g.without("6")
			}
			return "ok"
		}, told: []string{cutOff + check.CutPublicIPv6, backLine}, states: map[string]string{"v0": gap, "p0": always}},
		{name: "the place lacks IPv6 for long, and the only one with IPv4 dies", targets: [][]*target{sixes(2), public(1)}, world: func(g *target, at float64) string {
			if at >= 1000 && is(g, "v") || at >= goes {
				return "timeout"
			}
			return "ok"
		}, told: []string{cutOff + check.CutPublicIPv6, "p0 is down, alone"}, states: map[string]string{"v0": hidden}},
		{name: "the place lacks its tailnet for long, and the only inner machine dies", targets: [][]*target{tailnet(2), lan(1)}, world: func(g *target, at float64) string {
			if at >= 1000 && is(g, "t") || at >= goes {
				return "timeout"
			}
			return "ok"
		}, told: []string{cutOff + check.CutTailnet, "l0 is down, alone"}, states: map[string]string{"t0": hidden}},
		{name: "the place loses its tailnet and the only inner machine at once", targets: [][]*target{tailnet(2), lan(1)}, world: fails("timeout", during, anything),
			told: []string{cutOff + check.CutTailnet, backLine}, states: map[string]string{"t0": gap, "l0": gap}},
		{name: "the place loses the IPv4 of its LAN", targets: [][]*target{lan(3), here("private", "fd12::1", "fd12::2")}, world: fails("timeout", during, kind("l")),
			told: []string{cutOff + check.CutAllIPv4, backLine}, states: map[string]string{"l0": gap, "u0": always}},
		{name: "one of three with IPv6 dies", targets: [][]*target{sixes(3), public(5)}, world: fails("timeout", from(goes), named("v0")), told: []string{"v0 is down"},
			states: map[string]string{"v1": always}},
		{name: "a target with both dies, and the others have IPv4", targets: [][]*target{doubles(1), public(5)}, world: fails("timeout@both", from(goes), named("b0")),
			told: []string{"b0 is down"}, states: map[string]string{"p0": always}},
		{name: "a target with both dies together with the only one of IPv6", targets: [][]*target{doubles(1), sixes(1), public(5)}, world: func(g *target, at float64) string {
			switch {
			case at < goes || is(g, "p"):
				return "ok"
			case g.name == "b0":
				return "timeout@both"
			}
			return "timeout"
		}, told: []string{"b0 is down", "v0 is down, alone"}, states: map[string]string{"p0": always}},
		{name: "the place loses both, with one target of IPv6 and one of both", targets: [][]*target{sixes(1), doubles(1)}, world: loses("46", during), told: uplink,
			states: map[string]string{"v0": gap, "b0": gap}},
		{name: "one of two on the tailnet dies, and the other has IPv6", targets: [][]*target{here("tailnet", "100.64.0.1", "fd7a:115c:a1e0::1")},
			world: fails("timeout", from(goes), named("u0")), told: []string{"u0 is down"}, states: map[string]string{"u1": always}},
		{name: "the only one with IPv6 dies", targets: [][]*target{sixes(1), public(5)}, world: fails("timeout", during, named("v0")), told: []string{"v0 is down, alone", "v0 is up again"},
			states: map[string]string{"p0": always}},
		{name: "two with IPv6 die together", targets: [][]*target{sixes(2), public(5)}, world: fails("timeout", from(goes), kind("v")), told: []string{cutOff + check.CutPublicIPv6},
			states: map[string]string{"v0": hidden, "p0": always}},

		// Some fail while others answer.
		{name: "one of many dies", targets: [][]*target{public(10), lan(3)}, world: fails("timeout", func(at float64) bool { return at >= 1000 && at < 1600 }, named("p1")),
			end: 4000, told: []string{"p1 is down", "p1 is up again"}, states: map[string]string{"p1": returns, "p0": always}},
		{name: "three inner machines die, a public target of an hour answers", targets: [][]*target{lan(3), alone(hourly("p", "203.0.113.2"))},
			world: fails("timeout", from(5000), in("private")), end: 6000, told: news(lan(3), down), states: map[string]string{"p": always}},
		{name: "one of the inner machines refuses", targets: [][]*target{lan(3)}, world: fails("refused", from(goes), named("l1")),
			told: []string{"l1 is down"}, states: map[string]string{"l0": always}},
		{name: "one server shows a foreign certificate", targets: [][]*target{public(10), lan(3)}, world: fails("foreign", from(goes), named("p1")),
			told: []string{"p1 is down"}, states: map[string]string{"p0": always}},
		{name: "a name moves to a private address and fails there", targets: [][]*target{public(10), lan(3)}, world: fails("status@private", from(goes), named("p1")),
			told: []string{"p1 is down"}, states: map[string]string{"p0": always}},
		{name: "a target answers 500", targets: [][]*target{alone(one("a", "203.0.113.1", "public"))}, world: fails("status", func(at float64) bool { return at >= 1000 && at < 1300 }, anything),
			end: 3000, told: []string{"a is down", "a is up again"}, states: map[string]string{"a": returns}},
		{name: "the place's own web server dies", targets: [][]*target{own(5)}, world: fails("refused", from(goes), kind("o")), told: news(own(5), down)},
		{name: "ten of twelve die, the others are checked each minute", targets: [][]*target{dying(10), living(2, 60)},
			world: fails("timeout", func(at float64) bool { return at >= 5000 && at < 6800 }, kind("d")), told: news(dying(10), down, up), states: map[string]string{"a0": always}},
		{name: "ten of twelve die, the others are checked each hour", targets: [][]*target{dying(10), living(2, 3600)},
			world: fails("timeout", func(at float64) bool { return at >= 5000 && at < 6800 }, kind("d")), told: news(dying(10), down, up), states: map[string]string{"a0": always}},
		{name: "ten of eleven die, the last one is checked each five minutes", targets: [][]*target{dying(10), living(1, 300)},
			world: fails("timeout", func(at float64) bool { return at >= 5000 && at < 6800 }, kind("d")), told: news(dying(10), down, up), states: map[string]string{"a0": always}},

		// Names go.
		{name: "one name goes, its neighbour at the same address answers", targets: [][]*target{alone(one("a", "203.0.113.1", "public"), one("b", "203.0.113.1", "public"))},
			world: fails("dns", from(5000), named("a")), end: 6000, told: []string{"a is down"}, states: map[string]string{"b": always}},
		{name: "one domain with 5 names goes, another answers", targets: [][]*target{domain(5), alone(hourly("o", "203.0.113.99"))}, world: fails("dns", from(5000), kind("s")),
			end: 6000, told: news(domain(5), down), states: map[string]string{"o": always}},
		{name: "one domain with 12 names goes, another answers", targets: [][]*target{domain(12), alone(hourly("o", "203.0.113.99"))}, world: fails("dns", from(5000), kind("s")),
			end: 6000, told: news(domain(12), down), states: map[string]string{"o": always}},
		{name: "only the names of the LAN go", targets: [][]*target{public(10), lanNames(3)}, world: fails("dns", during, kind("n")),
			told: news(lanNames(3), down, up), states: map[string]string{"p0": always}},
		{name: "one of the place's own names goes, an outside site answers", targets: [][]*target{own(5), public(1)}, world: fails("dns", from(goes), named("o1")),
			told: []string{"o1 is down"}, states: map[string]string{"o0": always}},
		{name: "one of ten on the tailnet dies", targets: [][]*target{tailnet(10), public(5)}, world: fails("timeout", during, named("t3")),
			told: []string{"t3 is down", "t3 is up again"}, states: map[string]string{"t0": always}},

		// Nothing else can tell.
		{name: "two monitors of the only address", targets: [][]*target{alone(one("a", "203.0.113.1", "public"), one("b", "203.0.113.1", "public"))},
			world: fails("timeout", from(1000), anything), end: 2000, told: []string{"a is down, alone", "b is down, alone"}},
		{name: "the only site shows a foreign certificate", targets: [][]*target{alone(one("a", "203.0.113.1", "public"))}, world: fails("foreign", from(goes), anything),
			told: []string{"a is down, alone"}},
		{name: "the only site refuses", targets: [][]*target{alone(one("a", "203.0.113.1", "public"))}, world: fails("refused", from(goes), anything),
			told: []string{"a is down, alone"}},
		{name: "the only other address is down since long", targets: [][]*target{alone(one("a", "203.0.113.1", "public"), one("old", "203.0.113.2", "public")), lan(1)},
			world: func(g *target, at float64) string {
				if g.name == "old" && at >= 200 || g.name == "a" && at >= 5000 {
					return "timeout"
				}
				return "ok"
			}, end: 6000, told: []string{"old is down", "a is down, alone"}, states: map[string]string{"a": falls}},
		{name: "one public target beside five private ones", targets: [][]*target{alone(one("p", "203.0.113.1", "public")), lan(5)}, world: fails("timeout", from(1000), named("p")),
			end: 2000, told: []string{"p is down, alone"}},
		{name: "one of the place's own names goes, the others pass", targets: [][]*target{own(5)}, world: fails("dns", from(goes), named("o1")),
			told: []string{"o1 is down, alone"}, states: map[string]string{"o0": always}},
		{name: "the uplink goes, and the only other name is in /etc/hosts", targets: [][]*target{own(1), hosts()}, world: fails("dns", during, kind("o")),
			told: []string{"o0 is down, alone", "o0 is up again"}, states: map[string]string{"h": always}},
		{name: "the only target on the tailnet dies", targets: [][]*target{public(10), alone(&target{name: "t", address: "100.64.0.1", network: "tailnet", literal: true})},
			world: fails("timeout", from(goes), named("t")), told: []string{"t is down, alone"}, states: map[string]string{"p0": always}},
		{name: "one outside target, and own sites that the router leads back", targets: [][]*target{alone(one("p", "203.0.113.1", "public")), ledBack(3)},
			world: fails("timeout", during, named("p")), told: []string{"p is down, alone", "p is up again"}, states: map[string]string{"r0": always}},
		{name: "the only other target is paused", targets: [][]*target{paused(two(), "b")}, world: fails("timeout", from(goes), anything),
			told: []string{"b is paused", "a is down, alone"}},
		{name: "the only other target is skipped every time", targets: [][]*target{alone(one("a", "203.0.113.1", "public"), hourly("b", "203.0.113.2"))}, world: busy("b"),
			end: 6500, told: []string{"a is down, alone"}},
		{name: "the same at every turn of its own", targets: [][]*target{alone(one("a", "203.0.113.1", "public"), one("b", "203.0.113.2", "public"))}, world: busy("b"),
			end: 6500, told: []string{"a is down, alone", "web-1 brings no result"}},
		{name: "one of the place's own names goes while its server refuses", targets: [][]*target{own(1), alone(&target{name: "o1", address: "198.51.100.7", network: "local", downAfter: 10})}, world: func(g *target, at float64) string {
			switch {
			case g.name == "o0" && at >= goes:
				return "dns"
			case at >= goes:
				return "refused"
			}
			return "ok"
		}, told: []string{"o0 is down, alone", "o1 is down"}},

		// Something else can tell, once it is asked.
		{name: "the only other target was skipped in an earlier outage", targets: [][]*target{alone(one("a", "203.0.113.1", "public"), hourly("b", "203.0.113.2"))},
			world: func(g *target, at float64) string {
				switch {
				case g.name == "b" && at >= 3990 && at < 4400:
					return "skipped"
				case g.name == "a" && (at >= goes && at < goes+90 || at >= 5000):
					return "timeout"
				}
				return "ok"
			}, end: 6500, told: []string{"a is down"}},

		// The uplink goes.
		{name: "the uplink goes, the LAN answers", targets: [][]*target{public(10), lan(3)}, world: fails("timeout", during, in("public")), told: uplink,
			states: map[string]string{"p0": gap, "p4": gap, "l0": always}},
		{name: "the uplink goes, downAfter is 1", targets: [][]*target{each(dying(4), func(g *target) { g.downAfter = 1 })}, world: fails("timeout", from(1000), anything),
			end: 2000, told: uplink[:1]},
		{name: "the uplink goes, half of the names are still known", targets: [][]*target{public(10), lan(3)}, world: half, told: []string{"", backLine},
			states: map[string]string{"p0": gap, "p1": gap, "l0": always}},
		{name: "the uplink goes, the names of the LAN are still found", targets: [][]*target{public(10), lanNames(3)}, world: fails("dns", during, kind("p")), told: names,
			states: map[string]string{"p0": gap, "n0": always}},
		{name: "the uplink goes, a router answers with its certificate", targets: [][]*target{public(10), lan(3)}, world: fails("foreign", during, in("public")), told: uplink,
			states: map[string]string{"p0": gap, "l0": always}},
		{name: "the uplink goes, a router answers http with its page", targets: [][]*target{public(10), lan(3)}, world: router("ok@private"), told: uplink,
			states: map[string]string{"p0": gap, "p1": always, "l0": always}},
		{name: "the uplink goes, a router answers http with an error", targets: [][]*target{public(10), lan(3)}, world: router("status@private"), told: uplink,
			states: map[string]string{"p0": gap, "p1": gap, "l0": always}},
		{name: "the uplink goes, only the place's own sites are watched", targets: [][]*target{own(5)}, world: fails("dns", during, kind("o")), told: names,
			states: map[string]string{"o0": gap, "o4": gap}},
		{name: "the same with one name in /etc/hosts", targets: [][]*target{own(5), hosts()}, world: fails("dns", during, kind("o")), told: names,
			states: map[string]string{"o0": gap, "h": always}},
		{name: "the uplink goes, own and outside sites", targets: [][]*target{own(5), public(10)}, world: fails("dns", during, anything), told: names,
			states: map[string]string{"o0": gap, "p0": gap}},
		{name: "the same while names stay known for five minutes", targets: [][]*target{own(5), public(10)}, world: func(g *target, at float64) string {
			switch {
			case at < goes || at >= 5200:
				return "ok"
			case is(g, "p"):
				return "timeout"
			case at >= 4300:
				return "dns"
			}
			return "ok"
		}, told: uplink, states: map[string]string{"o0": gap, "p0": gap}},
		{name: "the uplink goes, the router leads own sites back", targets: [][]*target{public(20), ledBack(3)}, world: fails("timeout", during, in("public")), told: uplink,
			states: map[string]string{"p0": gap, "r0": always}},
		{name: "the same, and the router drops them too", targets: [][]*target{public(20), ledBack(3), lan(3)}, world: fails("timeout", during, in("public", "nearby")), told: uplink,
			states: map[string]string{"p0": gap, "r0": gap, "l0": always}},
		{name: "a site of one's own that answers 500 reads as a public one", targets: [][]*target{public(5), ledBack(1)}, world: func(g *target, at float64) string {
			switch {
			case g.network == "nearby" && at >= 2000: // the agent was restarted, and nearness is found out by a passed check
				return "status@public"
			case g.network == "public" && during(at):
				return "timeout"
			}
			return "ok"
		}, told: append([]string{"r0 is down"}, uplink...), states: map[string]string{"p0": gap}},
		{name: "only sites that the router leads back are watched, and it restarts", targets: [][]*target{ledBack(1), alone(one("s", "198.51.100.8", "nearby"))},
			world: fails("timeout", during, anything), told: uplink, states: map[string]string{"r0": gap, "s": gap}},
		{name: "one of five is paused", targets: [][]*target{paused(public(5), "p2")}, world: fails("timeout", during, anything), told: append([]string{"p2 is paused"}, uplink...),
			states: map[string]string{"p0": gap, "p2": "waiting up paused"}},

		// The place itself.
		{name: "the place refuses its own packets to addresses", targets: [][]*target{public(10), lan(3)}, world: fails("refused", during, anything), told: uplink,
			states: map[string]string{"p0": gap, "l0": gap}, why: map[string]string{"p0": check.CutPublic, "l0": check.CutAll}},
		{name: "the place refuses its own packets to names and addresses", targets: [][]*target{public(10), lan(3)}, world: func(g *target, at float64) string {
			switch {
			case !during(at):
				return "ok"
			case g.literal:
				return "refused"
			}
			return "dns"
		}, told: names, states: map[string]string{"p0": gap, "l0": gap}},
		{name: "the network cable is pulled", targets: [][]*target{public(10), lan(3)}, world: fails("unreachable", during, anything), told: uplink,
			states: map[string]string{"p0": gap, "l0": gap}},
		{name: "the resolver goes, addresses answer", targets: [][]*target{public(4), alone(
			&target{name: "ip1", address: "203.0.113.50", network: "public", literal: true}, &target{name: "ip2", address: "203.0.113.51", network: "public", literal: true})},
			world: fails("dns", during, kind("p")), told: names, states: map[string]string{"p0": gap, "ip1": always}},
		{name: "the resolver goes for all names", targets: [][]*target{public(10), lanNames(3), lan(2)}, world: func(g *target, at float64) string {
			if during(at) && !g.literal {
				return "dns"
			}
			return "ok"
		}, told: []string{"", backLine}, states: map[string]string{"p0": gap, "n0": gap, "l0": always}},
		{name: "the resolver goes, two sites are watched", targets: [][]*target{alone(one("a", "203.0.113.1", "public"), one("b", "203.0.113.2", "public"))},
			world: fails("dns", during, anything), told: names, states: map[string]string{"a": gap, "b": gap}},
		{name: "the place loses its tailnet", targets: [][]*target{tailnet(10), public(5)}, world: fails("timeout", during, in("tailnet")),
			told: []string{cutOff + check.CutTailnet, backLine}, states: map[string]string{"t0": gap, "p0": always}},
		{name: "the place loses its tailnet for longer than its uplink", targets: [][]*target{tailnet(3), public(5)}, world: func(g *target, at float64) string {
			if during(at) || g.network == "tailnet" && at >= goes && at < 5000 {
				return "timeout"
			}
			return "ok"
		}, told: []string{"", backLine}, states: map[string]string{"t0": gap, "p0": gap}, backAfter: 5000},
		{name: "the uplink comes back, and what is on the tailnet is paused", targets: [][]*target{each(tailnet(3), func(g *target) { g.pauses = [][2]int{{4800, forever}} }), public(5)},
			world: func(g *target, at float64) string {
				if during(at) || g.network == "tailnet" && at >= goes {
					return "timeout"
				}
				return "ok"
			}, told: append(news(tailnet(3), "is paused"), "", backLine), states: map[string]string{"t0": hidden + " paused", "p0": gap}, backAfter: 4800},
		{name: "the place loses its tailnet, watched by name", targets: [][]*target{tailnetNames(4), public(5)}, world: fails("dns", during, in("tailnet")),
			told: []string{cutOff + check.CutTailnetNames, backLine}, states: map[string]string{"m0": gap, "p0": always}},

		// The limit of the rule.
		{name: "two addresses are watched and both die", targets: [][]*target{alone(one("a", "203.0.113.1", "public"), one("b", "203.0.113.2", "public"))},
			world: fails("timeout", from(1000), anything), end: 2000, told: uplink[:1], states: map[string]string{"a": hidden, "b": hidden}},
		{name: "the only domain watched goes", targets: [][]*target{domain(4)}, world: fails("dns", from(5000), anything), end: 6000, told: names[:1], states: map[string]string{"s0": hidden}},

		// A cut-off ends with an answer to a check that was sent since, and hides new monitors too.
		{name: "the uplink goes, one that answers 500 is checked each hour", targets: [][]*target{public(3), alone(hourly("x", "203.0.114.1"))}, world: func(g *target, at float64) string {
			switch {
			case during(at):
				return "timeout"
			case g.name == "x" && at >= 100:
				return "status"
			}
			return "ok"
		}, told: append([]string{"x is down"}, uplink...), states: map[string]string{"p0": gap}},
		{name: "a monitor is added while the place is cut off", targets: [][]*target{public(3), alone(&target{name: "new", address: "203.0.114.1", network: "public", pauses: [][2]int{{0, 4300}}})},
			world: func(g *target, at float64) string {
				switch {
				case !during(at):
					return "ok"
				case g.name == "new":
					return "dns"
				}
				return "timeout"
			}, told: append([]string{"new is paused"}, uplink...), states: map[string]string{"new": "waiting paused waiting unmeasured up"}},

		// Targets die while the place is cut off.
		{name: "one dies while the place is cut off", targets: [][]*target{public(10), lan(3)}, world: func(g *target, at float64) string {
			if g.network == "public" && during(at) || g.name == "p1" && at >= 4300 {
				return "timeout"
			}
			return "ok"
		}, told: append(slices.Clone(uplink), "p1 is down"), states: map[string]string{"p1": hidden + " down"}},
		{name: "the five that are asked first die meanwhile", targets: [][]*target{some(10, func(i int) *target {
			g := one(fmt.Sprintf("p%d", i), fmt.Sprintf("203.0.113.%d", i), "public")
			if g.interval = 3600; i < 5 {
				g.interval = 30
			}
			return g
		})}, world: func(g *target, at float64) string {
			if during(at) || at >= 4300 && g.interval == 30 {
				return "timeout"
			}
			return "ok"
		}, told: append(slices.Clone(uplink), news(public(5), down)...), states: map[string]string{"p5": gap}},
		{name: "names come back, the place's own web server does not", targets: [][]*target{own(5)}, world: func(_ *target, at float64) string {
			switch {
			case during(at):
				return "dns"
			case at >= comes:
				return "refused"
			}
			return "ok"
		}, told: append(slices.Clone(names), news(own(5), down)...)},
		{name: "a target dies, one of the others is paused", targets: [][]*target{paused(public(5), "p2")}, world: fails("timeout", from(goes), named("p0", "p2")),
			told: []string{"p2 is paused", "p0 is down"}},
		{name: "all that are cut off are paused", targets: [][]*target{each(public(5), func(g *target) { g.pauses = [][2]int{{4300, forever}} }), lan(3)},
			world: fails("timeout", during, in("public")), told: append(news(public(5), "is paused"), uplink[0]), states: map[string]string{"p0": hidden + " paused"}},

		// The place is away, or the controller is.
		{name: "one check fails", targets: [][]*target{public(10)}, world: fails("timeout", func(at float64) bool { return at >= 1000 && at < 1015 }, named("p0")), end: 3000,
			states: map[string]string{"p0": always}},
		{name: "the controller stops for 30 s and agents are back after 70 s", targets: [][]*target{two()}, end: 3000,
			online: func(at int) bool { return at < 1000 || at >= 1070 }, running: func(at int) bool { return at < 1000 || at >= 1030 }, states: map[string]string{"a": always, "b": always}},
		{name: "the controller stops for 4000 s", targets: [][]*target{two()}, online: func(at int) bool { return at < 3000 || at >= 7040 },
			running: func(at int) bool { return at < 3000 || at >= 7000 }, states: map[string]string{"a": gap, "b": gap}},
		{name: "the network comes 100 s after a start", targets: [][]*target{two()}, world: fails("timeout", func(at float64) bool { return at >= 5000 && at < 5100 }, anything), end: 7000,
			running: func(at int) bool { return at < 3000 || at >= 5000 }, states: map[string]string{"a": gap}},
		{name: "a target is down before, during and after the place is offline", targets: [][]*target{two()}, world: fails("timeout", func(at float64) bool { return at >= 1000 && at < 4000 }, named("a")),
			end: 5000, online: func(at int) bool { return at < 2000 || at >= 3000 }, told: []string{"a is down", "a is up again"},
			states: map[string]string{"a": "waiting up down unmeasured down up"}},
		{name: "a target is down before, during and after the controller stops", targets: [][]*target{two()}, world: fails("timeout", from(1000), named("a")),
			end: 5000, online: func(at int) bool { return at < 2000 || at >= 3040 }, running: func(at int) bool { return at < 2000 || at >= 3000 }, told: []string{"a is down"},
			states: map[string]string{"a": "waiting up down unmeasured down"}},
	}
	for _, tt := range table {
		t.Run(tt.name, func(t *testing.T) {
			how := tt.world
			if how == nil {
				how = func(*target, float64) string { return "ok" }
			}
			p := newPlay(t, steady(how), tt.targets...)
			if tt.online != nil {
				p.online = tt.online
			}
			if tt.running != nil {
				p.running = tt.running
			}
			p.until(cmp.Or(tt.end, 9000))
			got, want := slices.Clone(p.told), slices.Clone(tt.told)
			cut := slices.IndexFunc(got, func(told string) bool { return strings.HasPrefix(told, cutOff) })
			if i := slices.Index(want, ""); i >= 0 && cut >= 0 { // whichever fails first
				want[i] = got[cut]
			}
			if i := slices.Index(got, backLine); i >= 0 && p.times[i] < tt.backAfter {
				t.Errorf("the place is back after %.0f s, want %.0f at the earliest", p.times[i], tt.backAfter)
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("told\n%q\nwant\n%q", p.told, tt.told)
			}
			for _, g := range p.targets {
				if want, ok := tt.states[g.name]; ok && g.states() != want {
					t.Errorf("%s was %s, want %s", g.name, g.states(), want)
				}
				hidden := slices.IndexFunc(g.log, func(c change) bool { return c.state == stateUnmeasured })
				if want := tt.why[g.name]; want != "" && (hidden < 0 || check.Reason(g.log[hidden].reason) != want) {
					t.Errorf("%s was not measured because of %+v, want %s", g.name, g.log, want)
				}
			}
		})
	}
}

// testOutageDates shows when what is not measured began: with the first failure of the cut-off, which leaves the time
// for which a target was down before, or with a passed check when that came later.
func testOutageDates(t *testing.T) {
	sites := public(5)
	late := one("late", "203.0.114.1", "public") // what fails last
	late.interval, sites = 30, append(sites, late)
	old, away := sites[0], sites[1]
	p := newPlay(t, steady(func(g *target, at float64) string {
		if g == old && at >= 1000 || during(at) && (g != late || at >= goes+30) {
			return "timeout"
		}
		return "ok"
	}), sites).until(5000)
	at := func(g *target, change int) float64 { return float64(g.log[change].at - moment(0).Unix()) }
	if want := "waiting up down unmeasured down"; old.states() != want {
		t.Fatalf("a target that was down before is %s, want %s", old.states(), want)
	}
	if down, hidden := at(old, 2), at(old, 3); down < 1000 || down >= 1070 || hidden < goes || hidden >= goes+70 {
		t.Errorf("it is down from %.0f s on, and not measured from %.0f s on", down, hidden)
	}
	if away.states() != gap {
		t.Fatalf("another is %s", away.states())
	}
	since := at(away, 2)
	if since < goes || since >= goes+30 {
		t.Errorf("another is not measured from %.0f s on, want since the first failure", since)
	}
	if hidden := at(late, 2); hidden <= since || hidden > goes+30 {
		t.Errorf("the one that failed last is not measured from %.0f s on, want since its last passed check", hidden)
	}
	if back := at(away, 3); back < comes || back > comes+30 {
		t.Errorf("another is up again after %.0f s", back)
	}
	if want := []string{"p0 is down", cutOff + check.CutPublic, backLine}; !slices.Equal(p.told, want) {
		t.Errorf("told %q, want %q", p.told, want)
	}
	// What was down before needs one check to be down again.
	again := public(1)
	newPlay(t, steady(func(g *target, at float64) string {
		if g == again[0] && at >= 1000 || during(at) {
			return "refused"
		}
		return "ok"
	}), again, public(5)[1:]).until(comes + 30)
	if want := "waiting up down unmeasured down"; again[0].states() != want {
		t.Errorf("30 s after the cut-off it is %s, want %s", again[0].states(), want)
	}
	// Whether another could tell when it went down stays as it was then.
	p = newPlay(t, steady(func(_ *target, at float64) string {
		if at >= 1000 {
			return "timeout"
		}
		return "ok"
	}), public(1))
	p.online = func(at int) bool { return at < 2000 || at >= 3000 }
	if p.until(4000); p.targets[0].states() != "waiting up down unmeasured down" || !p.list[0].alone {
		t.Errorf("the only target is %s, and nothing could tell: %t", p.targets[0].states(), p.list[0].alone)
	}
	// Two failures count no longer when nothing is known for a while after them.
	p = newPlay(t, steady(func(_ *target, at float64) string {
		if at >= 1500 {
			return "timeout"
		}
		return "ok"
	}), public(1))
	p.online = func(at int) bool { return at < 1000 || at >= 2000 && at < 2030 || at >= 4000 }
	if p.until(5000); p.targets[0].states() != falls[:len("waiting up")]+" unmeasured down" || at(p.targets[0], 3) < 4000 {
		t.Errorf("a target that fails before and after a gap is %s, the last since %.0f s", p.targets[0].states(), at(p.targets[0], 3))
	}
}

// began counts the checks of targets that began from from on and before to.
func began(targets []*target, from, to float64) (n int) {
	for _, g := range targets {
		for _, at := range g.checks {
			if at >= from && at < to {
				n++
			}
		}
	}
	return n
}

// testOutageCost counts the checks that an outage takes beside those of the turns.
func testOutageCost(t *testing.T) {
	sites := some(40, func(i int) *target {
		return &target{name: fmt.Sprintf("p%d", i), address: fmt.Sprintf("203.0.113.%d", i), network: "public", interval: 60}
	})
	p := newPlay(t, steady(func(_ *target, at float64) string {
		if during(at) {
			return "refused"
		}
		return "ok"
	}), sites).until(comes + 100)
	for at := p.times[0] + 20; at < comes; at++ {
		if n := began(sites, at, at+20); n > 5 && at+20 < comes {
			t.Fatalf("while the place is cut off %d checks begin in the 20 s after %.0f s, want 5", n, at)
		}
	}
	if n := began(sites, p.times[0]+20, comes); n < 5*(comes-int(p.times[0])-60)/20 {
		t.Errorf("while the place is cut off only %d checks begin", n)
	}

	// One dies twice for an hour, beside 40 that are checked each hour: five of them are asked, and one of these again.
	dies := one("dies", "203.0.114.1", "public")
	rare := some(40, func(i int) *target {
		return &target{name: fmt.Sprintf("a%d", i), address: fmt.Sprintf("203.0.113.%d", i), network: "public", interval: 3600}
	})
	away := func(at float64) bool { return at >= 4000 && at < 7600 || at >= 12000 && at < 15600 }
	newPlay(t, steady(func(g *target, at float64) string {
		if g == dies && away(at) {
			return "timeout"
		}
		return "ok"
	}), alone(dies), rare).until(17000)
	if want := "waiting up down up down up"; dies.states() != want {
		t.Fatalf("it is %s, want %s", dies.states(), want)
	}
	for _, begins := range []float64{4000, 12000} {
		turns := 0
		for _, g := range rare {
			for _, at := range g.checks {
				if turn := float64(moment(at).Unix()-int64(Turn(g.name, 3600))) / 3600; at >= begins && at < begins+3600 && turn-float64(int(turn)) < 20.0/3600 {
					turns++
				}
			}
		}
		if n := began(rare, begins, begins+3600) - turns; n < 2 || n > 6 {
			t.Errorf("an outage that begins after %.0f s takes %d checks of others, want 6 at most", begins, n)
		}
	}
}

// TestScopes shows for what a failure speaks, whom it concerns, and which answers count there.
func TestScopes(t *testing.T) {
	scopes := map[string]string{ // by the network and whether the lookup failed
		"public": check.CutPublic, "nearby": check.CutPublic, "": check.CutPublic, "tailnet": check.CutTailnet, "private": check.CutAll,
		"public names": check.CutPublicNames, "nearby names": check.CutPublicNames, " names": check.CutPublicNames, "local names": check.CutPublicNames,
		"tailnet names": check.CutTailnetNames, "private names": check.CutNames,
	}
	concerned := map[string]string{ // the networks of the monitors in each, "-" for one that no check has reached yet
		check.CutPublic: "public nearby -", check.CutTailnet: "tailnet", check.CutAll: "public nearby tailnet private -",
		check.CutPublicNames: "public nearby local -", check.CutTailnetNames: "tailnet", check.CutNames: "public nearby local tailnet private -",
	}
	counts := map[string]string{
		check.CutPublic: "public", check.CutTailnet: "tailnet", check.CutAll: "public nearby tailnet private",
		check.CutPublicNames: "public", check.CutTailnetNames: "tailnet", check.CutNames: "public nearby tailnet private",
	}
	of := func(network, reason, name string) *known {
		return &known{looksUp: name, standing: standing{network: network, code: check.Number(reason), ways: "4"}}
	}
	holds := func(list, network string) bool { return slices.Contains(strings.Fields(list), cmp.Or(network, "-")) }
	for _, network := range []string{"public", "nearby", "local", "tailnet", "private", ""} {
		for _, lookup := range []bool{false, true} {
			k, what := of(network, check.Timeout, "a"), network
			if lookup {
				k, what = of(network, check.NameUnknown, "a"), network+" names"
			}
			if want, ok := scopes[what]; ok && (k.scope() != want || !k.isIn(want) || !k.isHidden(want)) {
				t.Errorf("a failure of %q speaks for %s, want %s, which it is in: %t", what, k.scope(), want, k.isIn(want))
			}
		}
		for scope := range concerned {
			named, literal, passes := of(network, check.DNSFailed, "a"), of(network, check.Timeout, ""), of(network, "", "a")
			passes.answered = network
			if got := named.isIn(scope); got != holds(concerned[scope], network) {
				t.Errorf("%s holds %q: %t", scope, network, got)
			}
			if got := literal.isIn(scope); got != (holds(concerned[scope], network) && !isOfNames(scope)) {
				t.Errorf("%s holds an address of %q: %t", scope, network, got)
			}
			if got := passes.shows(scope); got != holds(counts[scope], network) {
				t.Errorf("an answer from %q counts for %s: %t", network, scope, got)
			}
		}
	}

	// A scope of one address family holds those of the wider one whose last check went that way.
	for _, network := range []string{"public", "nearby", "local", "tailnet", "private", ""} {
		for _, ways := range []string{"4", "6", "46"} {
			for both, narrow := range map[string][2]string{check.CutPublic: {check.CutPublicIPv4, check.CutPublicIPv6}, check.CutAll: {check.CutAllIPv4, check.CutAllIPv6}} {
				k := of(network, "", "a")
				k.ways, k.answered = ways, network
				for i, way := range []string{"4", "6"} {
					if k.isIn(narrow[i]) != (k.isIn(both) && ways == way) || k.shows(narrow[i]) != (k.shows(both) && ways == way) {
						t.Errorf("%s holds %q over %s: %t, and an answer counts: %t", narrow[i], network, ways, k.isIn(narrow[i]), k.shows(narrow[i]))
					}
				}
			}
		}
	}

	// Several can be cut at once. A monitor is behind its own, or else behind the widest that holds it.
	p := &peers{cuts: map[string]cut{check.CutPublic: {Found: 10}, check.CutAll: {Found: 20}, check.CutTailnet: {Found: 10}}}
	for network, want := range map[string]string{"public": check.CutPublic, "private": check.CutAll, "local": ""} {
		if got := p.cutFrom(of(network, check.Timeout, "a")); got != want {
			t.Errorf("a monitor of %s is behind %q, want %q", network, got, want)
		}
	}
	if got := p.cutFrom(of("public", check.DNSFailed, "a")); got != check.CutAll {
		t.Errorf("a monitor whose name is not found is behind %q, want %q", got, check.CutAll)
	}
	if got := p.firstCut(); got != check.CutPublic {
		t.Errorf("what was cut first is %q", got)
	}
	if p.cuts[check.CutAll] = (cut{Found: 10}); p.firstCut() != check.CutAll {
		t.Errorf("of those that were found together %q stands for all", p.firstCut())
	}
}

// TestControls shows which others are checked for the sake of those that fail.
func TestControls(t *testing.T) {
	s := &service{}
	s.begin(moment(0).Unix())
	n := int64(0)
	// of is a monitor at an address of its own, whose last check began at at; answered from "", it failed.
	of := func(name string, at float64, answered string) *known {
		n++
		k := &known{monitor: monitor{n: n, id: name, Definition: Definition{TimeoutSeconds: 10, PlaceID: "web-1"}}, trace: &trace{},
			standing: standing{settled: stateUp, state: stateUp, network: "public", ways: "4", address: name, answered: answered, checkedAt: moment(at).Unix()}}
		if k.trace.began = moment(at); answered == "" {
			k.code, k.failures = check.Number(check.Timeout), 1
		}
		return k
	}
	// fails is a monitor that is known to fail since since.
	fails := func(name string, since float64) *known {
		k := of(name, since, "")
		k.trace.learnt = moment(since)
		return k
	}
	flying := func(k *known) *known {
		s.launch("web-1", []*known{k}, false, 0, moment(0))
		return k
	}
	const now = 1000
	chosen := func(taken map[*known]bool, looks []*known, others ...*known) string {
		names := []string{}
		for _, k := range looks {
			taken[k] = true
		}
		for _, k := range s.controls(&peers{list: slices.Concat(looks, others)}, looks, taken, moment(now)) {
			names = append(names, k.id)
		}
		return strings.Join(names, " ")
	}
	rare := func() []*known { // checked long ago
		return []*known{of("a", 7, "public"), of("b", 6, "public"), of("c", 5, "public"), of("d", 4, "public"), of("e", 3, "public"), of("f", 2, "public"), of("g", 1, "public")}
	}
	is := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}

	x, y := fails("x", 900), fails("y", 950)
	is("at first those that were silent for longest", chosen(map[*known]bool{}, []*known{x, y}, rare()...), "g f e d c")
	is("then all", chosen(map[*known]bool{}, []*known{x, y}, rare()...), "g f e d c b a")

	x, y = fails("x", 900), fails("y", 950)
	list := rare()
	is("beside those that go anyway", chosen(map[*known]bool{list[6]: true}, []*known{x}, append(list, flying(of("h", 0, "public")))...), "f e d c b")
	silent := of("i", 0, "public")
	silent.trace.waits = moment(now - 130)
	is("without what brings no result", chosen(map[*known]bool{}, []*known{fails("x", 860)}, silent, list[0]), "a")
	is("unless it was asked for another's sake", chosen(map[*known]bool{}, []*known{y}, silent, list[0]), "i a")
	is("without what was down before", chosen(map[*known]bool{}, []*known{fails("x", 900)}, func() *known { k := of("j", 0, ""); k.settled = stateDown; return k }()), "")

	heard, late := of("k", 960, "public"), of("l", 970, "public")
	is("one that has answered since", chosen(map[*known]bool{}, []*known{x, y}, append(rare(), late, heard)...), "l")
	is("another when that one is on its way", chosen(map[*known]bool{}, []*known{x, y}, append(rare(), heard, flying(late))...), "k")
	is("none beside one that goes anyway", chosen(map[*known]bool{heard: true}, []*known{x, y}, append(rare(), heard)...), "")
	is("not one that answers without the internet", chosen(map[*known]bool{}, []*known{fails("x", 900)}, func() *known { k := of("m", 960, "nearby"); k.network = "nearby"; return k }(), list[0]), "a")

	// Those of the other address family go last and never many, and none once one of its own has answered.
	six := func(list ...*known) []*known {
		for _, k := range list {
			k.ways = "6"
		}
		return list
	}
	v := six(fails("v", 900))[0]
	own := six(of("n", 9, "public"), of("o", 8, "public"))
	is("its own family first", chosen(map[*known]bool{}, []*known{v}, append(rare(), own...)...), "o n g f e")
	own[0].trace.began, own[1].trace.began = moment(950), moment(950)
	own[0].answered, own[1].answered = "", ""
	is("five of the other one", chosen(map[*known]bool{}, []*known{v}, append(rare(), own...)...), "g f e d c")
	is("one of them that has answered", chosen(map[*known]bool{}, []*known{v}, append(rare(), append(own, of("q", 960, "public"))...)...), "q")
	own[0].answered = "public"
	is("one of its own that has", chosen(map[*known]bool{}, []*known{v}, append(rare(), append(own, of("q", 960, "public"))...)...), "n")

	// The second fails since before z was heard, the first since after that. Nothing goes twice.
	z := of("z", 960, "public")
	is("each once", chosen(map[*known]bool{}, []*known{fails("x", 970), y}, z), "z")
}

// TestProof shows at which moment another target has to have answered, for a look whose lookup has its second try after
// a quarter of the timeout.
func TestProof(t *testing.T) {
	for _, tt := range []struct {
		timeout      int
		began, ended time.Duration // of the other, after the look began
		proves       bool
	}{
		{10, 0, 100 * time.Millisecond, true}, {10, -5 * time.Second, -4 * time.Second, true}, {10, -5*time.Second - 1, -4 * time.Second, false},
		{10, 1, 100 * time.Millisecond, false}, {10, -100 * time.Millisecond, 2500 * time.Millisecond, true}, {10, -100 * time.Millisecond, 2500*time.Millisecond + 1, false},
		{30, -100 * time.Millisecond, 2500*time.Millisecond + 1, false}, {4, -100 * time.Millisecond, time.Second, true}, {4, -100 * time.Millisecond, time.Second + 1, false},
	} {
		look := &known{monitor: monitor{Definition: Definition{TimeoutSeconds: tt.timeout}}, trace: &trace{began: moment(100)}}
		other := &known{trace: &trace{began: moment(100).Add(tt.began), ended: moment(100).Add(tt.ended)}}
		if other.proves(look) != tt.proves {
			t.Errorf("a check from %v to %v proves %t for a look with a timeout of %d s", tt.began, tt.ended, !tt.proves, tt.timeout)
		}
	}
}

// seeds runs one play for each of n seeds.
func seeds(t *testing.T, n int, one func(t *testing.T, r *rand.Rand)) {
	for seed := range n {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			one(t, rand.New(rand.NewPCG(uint64(seed), 1))) //nolint:gosec // G404, G115: a play that can be repeated
		})
	}
}

func pick[T any](r *rand.Rand, list ...T) T { return list[r.IntN(len(list))] }

func between(r *rand.Rand, low, high float64) float64 { return low + r.Float64()*(high-low) }

// lookUp ends a check whose lookup finds the way open at one of its two tries or not.
func lookUp(g *target, at float64, open func(at float64) bool) (string, float64) {
	wait := min(2.5, float64(g.timeout)/4)
	for _, after := range []float64{0, wait} {
		if open(at + after) {
			return "ok", after + 0.1
		}
	}
	return "dns", 2 * wait
}

// connect ends a check whose connection finds the way open for one of its packets or not.
func connect(g *target, at float64, open func(at float64) bool) (string, float64) {
	for _, after := range []float64{0, 1, 3, 7, 15} {
		if after < float64(g.timeout) && open(at+after) {
			return "ok", after + 0.1
		}
	}
	return "timeout", float64(g.timeout)
}

// testUplink takes the uplink away for any time, or that of one address family: no target is told as down, and the place
// once at most.
func testUplink(t *testing.T) {
	seeds(t, 600, func(t *testing.T, r *rand.Rand) {
		interval, gone := pick(r, 30, 60, 60, 300), between(r, 1000, 1600)
		length := pick(r, between(r, 1, 40), between(r, 20, 120), between(r, 100, 400), between(r, 400, 4000))
		how, lost, mixed := pick(r, "connect", "names", "mixed"), pick(r, "4", "6", "46", "46"), r.IntN(2) == 0
		if !mixed {
			lost = "4"
		}
		odd, alone := map[string]bool{}, map[string]int{} // by the family of those that have one only
		sites := some(pick(r, 2, 3, 5, 10, 20, 40), func(i int) *target {
			g := one(fmt.Sprintf("p%d", i), fmt.Sprintf("203.0.113.%d", i), "public")
			g.interval, g.downAfter, g.timeout = interval, pick(r, 1, 3, 3, 3), pick(r, 5, 10, 10, 30)
			if family := r.IntN(3); mixed && family > 0 {
				six := fmt.Sprintf("2001:db8:1::%d", i+1)
				if g.address = six; family == 2 {
					g.other = fmt.Sprintf("203.0.113.%d", i)
				}
			}
			if g.other == "" {
				alone[wayOf(g.address)]++
			}
			odd[g.name] = r.IntN(2) == 0
			return g
		})
		away := func(at float64) bool { return at >= gone && at < gone+length }
		open := func(address string) func(at float64) bool {
			return func(at float64) bool { return !away(at) || !strings.Contains(lost, wayOf(address)) }
		}
		// The name server is reached over either family. If it went with one of them, names that are still in a cache would
		// tell that the others are gone.
		resolver := func(at float64) bool { return !away(at) || mixed && len(lost) == 1 }
		p := newPlay(t, func(g *target, at float64) (string, float64) {
			if g.network != netPublic {
				return "ok", 0
			}
			if how == "names" || how == "mixed" && odd[g.name] {
				if said, took := lookUp(g, at, resolver); said != "ok" {
					return said, took
				}
			}
			said, took := connect(g, at, open(g.address))
			if said == "ok" || g.other == "" {
				return said, took
			}
			if said, took := connect(g, at+0.3, open(g.other)); said == "ok" {
				return "ok@other", took + 0.3
			}
			return said + "@both", took
		}, sites, lan(pick(r, 0, 2))).until(int(gone + length + 1200))
		told := strings.Join(p.told, ", ")
		// The only target of a family has no other that can tell, and the message says so.
		if len(lost) == 1 && alone[lost] == 1 {
			told = strings.ReplaceAll(told, " is down, alone", " may be down")
		}
		if strings.Contains(told, "is down") || len(p.told) != 0 && len(p.told) != 2 || len(p.cuts) > 0 {
			t.Errorf("%d sites at %d s, %v of one family, %s, without %s from %.1f on for %.1f s: told %s, cut off from %v", len(sites), interval, alone, how, lost, gone, length, told, p.cuts)
		}
	})
}

// testPartial lets some targets die while others answer, one of them over the same address family: each of them is told,
// the place never.
func testPartial(t *testing.T) {
	seeds(t, 400, func(t *testing.T, r *rand.Rand) {
		n := pick(r, [2]int{1, 1}, [2]int{1, 39}, [2]int{3, 2}, [2]int{8, 2}, [2]int{10, 2}, [2]int{10, 1}, [2]int{20, 1}, [2]int{40, 3})
		interval, dies := pick(r, 60, 300, 3600), between(r, 1000, 4600)
		how, mixed := pick(r, "timeout", "refused", "foreign", "dns"), n[1] > 1 && r.IntN(2) == 0
		// with gives the i-th target that address, or one of IPv6, or both.
		with := func(name string, i int, address string) *target {
			g := one(fmt.Sprintf("%s%d", name, i), address, "public")
			if family := r.IntN(3); mixed && (family > 0 && i > 0 || i == 1) {
				if g.address = fmt.Sprintf("2001:db8:%s::%d", name, i+1); family == 2 && i != 1 {
					g.other = address
				}
			}
			return g
		}
		dead := some(n[0], func(i int) *target {
			g := with("d", i, fmt.Sprintf("203.0.113.%d", i))
			g.interval = pick(r, 30, 60, 60, 300)
			return g
		})
		p := newPlay(t, steady(func(g *target, at float64) string {
			switch {
			case !strings.HasPrefix(g.name, "d") || at < dies || at >= dies+1800:
				return "ok"
			case g.other != "" && (how == "timeout" || how == "refused"):
				return how + "@both"
			}
			return how
		}), dead, some(n[1], func(i int) *target {
			g := with("a", i, fmt.Sprintf("203.0.114.%d", i))
			g.interval = interval
			return g
		})).until(int(dies + 3000))
		got, want := slices.Clone(p.told), news(dead, "is down", "is up again")
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%d die, %s, at %.1f, while %d checked every %d s answer, of both families %t: told %q", n[0], how, dies, n[1], interval, mixed, p.told)
		}
	})
}

// testMixed plays all sorts of trouble at once. Afterwards every monitor is up, nothing is cut off, and each message has
// had its end.
func testMixed(t *testing.T) {
	seeds(t, 300, func(t *testing.T, r *rand.Rand) {
		kind := func(prefix, network string, most int, address func(i int) string, literal bool) []*target {
			return some(r.IntN(most), func(i int) *target {
				g := &target{name: fmt.Sprintf("%s%d", prefix, i), address: address(i), network: network, literal: literal,
					interval: pick(r, 30, 60, 300), downAfter: pick(r, 1, 3), upAfter: pick(r, 1, 2)}
				if r.Float64() < 0.15 {
					begin := 500 + r.IntN(8500)
					g.pauses = [][2]int{{begin, begin + pick(r, 300, 2000)}}
				}
				return g
			})
		}
		under := func(net string) func(int) string { return func(i int) string { return fmt.Sprintf("%s.%d", net, i) } }
		targets := slices.Concat(alone(one("p", "203.0.114.1", "public")), kind("p", "public", 6, under("203.0.113"), false), kind("r", "nearby", 3, under("198.51.100"), false),
			kind("v", "public", 3, func(i int) string { return fmt.Sprintf("2001:db8:1::%d", i+1) }, false),
			each(kind("b", "public", 3, func(i int) string { return fmt.Sprintf("2001:db8:2::%d", i+1) }, false), func(g *target) { g.other = "203.0.115." + g.name[1:] }),
			kind("o", "local", 4, func(int) string { return "198.51.100.77" }, false), kind("m", "tailnet", 4, under("100.64.0"), false),
			kind("n", "private", 4, under("192.168.0"), false), kind("l", "private", 3, under("192.168.1"), true))
		type trouble struct {
			from, to       int
			what, who, how string
		}
		troubles := make([]trouble, 8)
		for i := range troubles {
			from := 500 + r.IntN(8500)
			troubles[i] = trouble{from, from + pick(r, 10, 40, 90, 300, 900), pick(r, "uplink", "resolver", "lan", "tailnet", "one", "router", "refusal", "4", "6"),
				pick(r, targets...).name, pick(r, "timeout", "status", "dns", "foreign", "refused")}
		}
		odd := map[string]bool{}
		for _, g := range targets {
			odd[g.name] = r.Float64() < 0.3
		}
		stops := [2][2]int{{500 + r.IntN(8500), pick(r, 20, 200, 900)}, {500 + r.IntN(8500), pick(r, 20, 200, 900)}}
		stopped := func(at, more int) bool {
			return slices.ContainsFunc(stops[:], func(s [2]int) bool { return s[0] <= at && at < s[0]+s[1]+more })
		}
		p := newPlay(t, steady(func(g *target, at float64) string {
			for _, x := range troubles {
				if at < float64(x.from) || at >= float64(x.to) {
					continue
				}
				switch {
				case (x.what == "4" || x.what == "6") && g.network == "public" && g.without(x.what) != "ok":
					return g.without(x.what)
				case x.what == "uplink" && !g.literal && g.network != "private" && g.network != "tailnet", x.what == "resolver" && !g.literal:
					return "dns"
				case x.what == "lan" && g.network == "private", x.what == "tailnet" && g.network == "tailnet":
					return "timeout"
				case x.what == "router" && g.network == "public" && odd[g.name]:
					return pick(r, "foreign@private", "ok@private", "status@private")
				case x.what == "router" && g.network == "public":
					return "foreign@private"
				case x.what == "refusal":
					return "refused"
				case x.what == "one" && x.who == g.name && (x.how != "dns" || !g.literal):
					return x.how
				}
			}
			if r.Float64() < 0.01 {
				return "skipped"
			}
			return "ok"
		}), targets)
		p.online, p.running = func(at int) bool { return !stopped(at, 40) }, func(at int) bool { return !stopped(at, 0) }
		p.until(16000)
		firing := map[string]bool{}
		for i, what := range p.told {
			if slices.Contains(p.unsaid, i) {
				firing["web-1"] = false
			}
			who, said, _ := strings.Cut(what, " ")
			begins := strings.HasPrefix(said, "is down") || strings.HasPrefix(said, "is cut off")
			follows := begins != firing[who]
			if strings.HasPrefix(what, cutMore) {
				follows = firing[who]
			}
			if strings.HasPrefix(said, "brings") || said != "is paused" && !follows {
				t.Errorf("%q does not follow what was told before", what)
			}
			if firing[who] = begins; i > 0 && p.times[i] < p.times[i-1] {
				t.Errorf("%q was told before %q", what, p.told[i-1])
			}
		}
		for i := range p.list {
			if k := &p.list[i]; k.state != stateUp || firing[k.id] {
				t.Errorf("at the end %s is %s and was told as down: %t", k.id, k.state, firing[k.id])
			}
		}
		if len(p.cuts) > 0 || firing["web-1"] && !slices.Contains(p.unsaid, len(p.told)) {
			t.Errorf("at the end the place is cut off from %v, and was told so: %t", p.cuts, firing["web-1"])
		}
		for _, a := range p.board.alerts {
			if a.state == alertFiring {
				t.Errorf("at the end an alert fires: %+v", a)
			}
		}
		if t.Failed() {
			t.Logf("told %q\nof %+v, stops %v", p.told, troubles, stops)
		}
	})
}

// testManyTargets has 200 monitors at one place, whose agent does not take their checks all at once.
func testManyTargets(t *testing.T) {
	for _, tt := range []struct{ interval, dead, longest int }{{30, 0, 90}, {60, 0, 90}, {3600, 0, 200}, {30, 150, 180}, {60, 150, 180}, {60, 190, 240}, {30, 199, 300}} {
		t.Run(fmt.Sprintf("%d die at %d s", tt.dead, tt.interval), func(t *testing.T) {
			const gone, back = 1000, 2200
			sites := some(200, func(i int) *target {
				g := &target{name: fmt.Sprintf("p%d", i), address: fmt.Sprintf("203.0.113.%d", i), network: "public", interval: tt.interval}
				if i < tt.dead {
					g.address = "203.0.114.1"
				}
				return g
			})
			p := newPlay(t, func(g *target, at float64) (string, float64) {
				if tt.dead == 0 || int(g.key) <= tt.dead {
					return connect(g, at, func(at float64) bool { return at < gone || tt.dead == 0 && at >= back })
				}
				return "ok", 0
			}, sites).until(back + 800)
			want := news(sites[:tt.dead], "is down")
			if tt.dead == 0 {
				want = []string{cutOff + check.CutPublic, backLine}
			}
			got := slices.Clone(p.told)
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("told %q", p.told)
			}
			if last := p.times[max(1, tt.dead)-1] - gone; last > float64(tt.longest) {
				t.Errorf("the outage was told after %.0f s, want %d at most", last, tt.longest)
			} else {
				t.Logf("the first was told after %.0f s, the last after %.0f s", p.times[0]-gone, last)
			}
		})
	}
}
