package controller

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

// A failure can have its cause between the host that checks and the target. A host that lost its connection must not
// report its targets as dead, so such a failure counts only when another target answered the same host at the same
// moment. When none answers any more, the host is cut off, and its targets are not measured.
//
// A scope is the targets that a host reaches in the same way: those of the internet, of its tailnet or all, and the names
// of each. It is named by the reason of a cut-off from it. IPv4 and IPv6 are two ways, each of which can be lost alone, so
// the addresses of the internet and all addresses have a scope for each of them too. On a tailnet both go through one
// tunnel, and a lookup goes to the resolver for either.

// The networks of an address, as package check names them.
const (
	netPublic  = "public"
	netNearby  = "nearby" // a public address behind two routers at most, which answers without the internet
	netTailnet = "tailnet"
	netPrivate = "private"
	netLocal   = "local" // the host itself
)

const (
	// A look proves that its target is dead when another target answered a check that began at most sameMoment before it
	// and was complete within maxMargin after that. The way was then open while the look failed, because a lookup still
	// has its second try, and a connection its next packet.
	sameMoment = 5 * time.Second
	maxMargin  = 2500 * time.Millisecond

	othersTime = 2 * time.Minute // that a verdict waits for a proof, or for another monitor that brings no result
	firstAsked = 5               // others that are checked at first for one that fails
	maxRetried = 5               // monitors behind a cut-off that are checked in the time between two looks
)

// cut is one of the things a host is cut off from.
type cut struct {
	Since    int64 `json:"since"`              // when it began
	Found    int64 `json:"found"`              // when it was noticed
	Answered bool  `json:"answered,omitempty"` // whether one of the monitors behind it has answered again
}

// peers are the monitors that one host checks and that are not paused. What happens to one can tell why another fails.
type peers struct {
	list   []*known
	cuts   map[string]cut // what the host is cut off from, by scope
	stored string         // the cuts as they are in the database
	back   bool           // whether the host reaches again, since this pass, what it was cut off from
}

// gather groups the monitors that run by the host that checks them, "" for those without one, with what each host is cut
// off from.
func (s *service) gather(list []known, cuts map[string]map[string]cut) map[string]*peers {
	groups := map[string]*peers{}
	for place, c := range cuts {
		stored, _ := json.Marshal(c) // cuts always marshal
		groups[place] = &peers{cuts: c, stored: string(stored)}
	}
	for i := range list {
		k := &list[i]
		if k.trace = s.traces[k.n]; k.trace == nil {
			k.trace = &trace{}
			s.traces[k.n] = k.trace
		}
		if k.pausedAt != 0 {
			continue
		}
		p := groups[k.PlaceID]
		if p == nil {
			p = &peers{cuts: map[string]cut{}, stored: "{}"}
			groups[k.PlaceID] = p
		}
		p.list = append(p.list, k)
		k.looksUp = k.lookupName()
		k.behind = p.cutFrom(k)
	}
	return groups
}

// decide gives each monitor the state that its results make now, together with what the others at its host show. After a
// start nothing goes down for a while: agents and networks come back first.
func (s *service) decide(groups map[string]*peers, at time.Time) {
	now := at.Unix()
	mayFall := now-s.began >= settling
	for place, p := range groups {
		p.reopen(now)
		for _, k := range p.list {
			p.hide(k, now)
			k.lapse(now, s.cause(k, p.cutFrom(k)))
		}
		for _, k := range p.list {
			k.rise()
			if k.failures >= k.DownAfter && k.trace.ripe.IsZero() {
				k.trace.ripe = at
			}
			if mayFall && place != "" && k.isFailing() && (k.settled == stateDown || k.failures >= k.DownAfter) {
				p.judge(k, at)
			}
		}
	}
}

// lookupName is the name that a check of m looks up, "" when the target is an address.
func (m monitor) lookupName() string {
	t, err := check.ParseTarget(m.Kind, m.Target)
	if err != nil {
		return "" // it is of another version, and no check of it brings a result
	}
	if _, err := netip.ParseAddr(t.Host); err == nil {
		return ""
	}
	return strings.ToLower(t.Host)
}

// answerFrom is the network from which the target of k itself gave the result r, "" when r is a failure that what lies
// between can explain: no answer, a refusal, which a firewall sends as well, or a router that answers in place of the
// target while its line is down.
func (k *known) answerFrom(r check.Result) string {
	switch r.Reason {
	case check.NameUnknown, check.DNSFailed, check.Unreachable, check.Timeout, check.ConnectionRefused:
		return ""
	case check.BadCertificate:
		if slices.ContainsFunc(r.Faults, check.IsStrange) {
			return ""
		}
	}
	switch {
	case r.Outcome == check.OK:
	case k.isRouter(r):
		return ""
	case r.Network == netPublic && k.network == netNearby && r.Address == k.address:
		return netNearby // only a passed check finds out how near an address is
	}
	return r.Network
}

// isRouter reports whether an address inside gave the failure r, while the target of k is on the internet.
func (k *known) isRouter(r check.Result) bool {
	return r.Outcome != check.OK && r.Network == netPrivate && k.passedAt != 0 && (k.network == netPublic || k.network == netNearby)
}

// waysOf is over which address families the check with the result r went: "4", "6", or "46" when neither got through.
func waysOf(r check.Result) string {
	a, err := netip.ParseAddr(r.Address)
	switch {
	case r.BothTried:
		return "46"
	case err == nil && a.Is4():
		return "4"
	}
	return "6"
}

// goesWith reports whether the last check of k went the same way as that of failing, as far as scope has two.
func (k *known) goesWith(failing *known, scope string) bool {
	return scope != check.CutAll && scope != check.CutPublic || strings.ContainsAny(k.ways, failing.ways)
}

// isDoubtful reports whether the last check of k failed in a way that what lies between can explain.
func (k *known) isDoubtful() bool { return k.code != 0 && k.answered == "" }

// lacksName reports whether the last check of k failed to look up its name.
func (k *known) lacksName() bool {
	reason := check.Reason(k.code)
	return reason == check.NameUnknown || reason == check.DNSFailed
}

// isCertain reports whether the last failure of k needs no proof: its target gave it, it goes on where the last verdict
// was down, or the target is the host itself, which its name led to.
func (k *known) isCertain() bool {
	return !k.isDoubtful() || k.settled == stateDown || k.network == netLocal && !k.lacksName()
}

// isLook reports whether the next check of k has to prove that its target is dead, and not the way to it.
func (k *known) isLook() bool { return k.isFailing() && !k.isCertain() }

// scope is the one that a doubtful failure of k may be a cut-off from.
func (k *known) scope() string {
	switch {
	case k.network == netPrivate && k.lacksName():
		return check.CutNames
	case k.network == netPrivate:
		return check.CutAll
	case k.network == netTailnet && k.lacksName():
		return check.CutTailnetNames
	case k.network == netTailnet:
		return check.CutTailnet
	case k.lacksName():
		return check.CutPublicNames
	}
	return check.CutPublic
}

// oneWay splits a scope of one address family into that of both and the family.
func oneWay(scope string) (both, way string, ok bool) {
	if both, ok = strings.CutSuffix(scope, check.OfIPv4); ok {
		return both, "4", true
	}
	both, ok = strings.CutSuffix(scope, check.OfIPv6)
	return both, "6", ok
}

func isOfNames(scope string) bool {
	return scope == check.CutNames || scope == check.CutPublicNames || scope == check.CutTailnetNames
}

// isIn reports whether scope holds k. A target that no check has reached yet counts as one of the internet.
func (k *known) isIn(scope string) bool {
	if isOfNames(scope) && k.looksUp == "" {
		return false
	}
	if both, way, ok := oneWay(scope); ok {
		return k.ways == way && k.isIn(both)
	}
	switch scope {
	case check.CutAll:
		return k.network != netLocal
	case check.CutPublic:
		return k.network == netPublic || k.network == netNearby || k.network == ""
	case check.CutPublicNames:
		return k.network != netPrivate && k.network != netTailnet
	case check.CutTailnet, check.CutTailnetNames:
		return k.network == netTailnet
	}
	return true
}

// shows reports whether the last check of k shows that its host reaches scope. For the internet only an answer from there
// does: a name in /etc/hosts, or a site that the router leads back inside, answers without it.
func (k *known) shows(scope string) bool {
	if !k.isIn(scope) {
		return false
	}
	if both, _, ok := oneWay(scope); ok {
		scope = both
	}
	if scope == check.CutPublic || scope == check.CutPublicNames {
		return k.answered == netPublic
	}
	return k.answered != "" && k.answered != netLocal
}

// isHidden reports whether a cut-off from scope is why the last check of k failed. A target on the host itself whose name
// was found is not behind any.
func (k *known) isHidden(scope string) bool {
	return k.isDoubtful() && k.isIn(scope) && (k.network != netLocal || k.lacksName())
}

// cutFrom is the scope of the cut-off that hides k, "" for none: its own, or else the first of the others.
func (p *peers) cutFrom(k *known) string {
	if len(p.cuts) == 0 {
		return ""
	}
	if own := k.scope(); p.isCut(own) && k.isHidden(own) {
		return own
	}
	for _, scope := range cutOrder {
		if p.isCut(scope) && k.isHidden(scope) {
			return scope
		}
	}
	return ""
}

// firstCut is the scope the host was found to be cut off from first, "" for none. Of several that were found at the same
// moment the widest says most.
func (p *peers) firstCut() (first string) {
	for _, scope := range cutOrder {
		if c, ok := p.cuts[scope]; ok && (first == "" || c.Found < p.cuts[first].Found) {
			first = scope
		}
	}
	return first
}

// name is that of the host, "" when it is not known.
func (p *peers) name() string {
	if len(p.list) == 0 {
		return ""
	}
	return plain(p.list[0].place)
}

func (p *peers) isCut(scope string) bool {
	_, ok := p.cuts[scope]
	return ok
}

// reopen ends each cut-off that is over: a target of its scope has answered a check that was sent since, or one on the
// host itself has found its name again. One that hides no monitor any more ends too. That is no news unless one of them
// has answered: they were paused, changed or deleted.
func (p *peers) reopen(now int64) {
	for scope, c := range p.cuts {
		over, hides := false, false
		for _, k := range p.list {
			hides = hides || k.isHidden(scope)
			if c.Found <= now && k.checkedAt < c.Found { // a clock that was ahead may have dated it
				continue
			}
			foundName := k.behind != "" && k.network == netLocal && !k.lacksName()
			over = over || k.shows(scope) || foundName && isOfNames(scope) && k.isIn(scope)
			c.Answered = c.Answered || k.behind == scope && k.answered != ""
		}
		if p.cuts[scope] = c; over || !hides {
			delete(p.cuts, scope)
			p.back = p.back || over || c.Answered
		}
	}
	if p.back {
		for scope, c := range p.cuts { // when these end, that is news
			c.Answered = true
			p.cuts[scope] = c
		}
	}
}

// hide keeps k from being measured while its host is cut off from it: from its last passed check on, or since the host was
// cut off when that was later.
func (p *peers) hide(k *known, now int64) {
	scope := p.cutFrom(k)
	if scope == "" {
		return
	}
	k.trace.excused = now
	k.failures, k.successes, k.firstAt = 0, 0, 0
	if k.state != stateUnmeasured {
		k.enter(change{at: max(k.passedAt, p.cuts[scope].Since), state: stateUnmeasured, reason: check.Number(scope)})
	}
}

// evidence is what the last checks of some monitors tell about the failure of another one.
type evidence struct {
	proven   bool // one was answered at the moment when the other failed, so the way was open
	answered bool // one was answered since the other fails, which the next look can prove
	awaited  bool // one has brought no result since then
	fails    bool // one fails as well, in a way that a cut-off explains
	alike    bool // and one over the same address family alone
}

func (e *evidence) add(x, failing *known, scope string, at time.Time) {
	switch {
	case x.isHeard(failing) && x.shows(scope):
		e.answered = true
		e.proven = e.proven || x.proves(failing)
	case x.settled != stateUp:
	case x.isHeard(failing) && x.isHidden(scope):
		e.fails = true
		e.alike = e.alike || x.ways == failing.ways
	case x.isHeard(failing):
	default:
		e.awaited = e.awaited || !x.isSilent(failing, at)
	}
}

// judge decides about k, whose checks failed often enough: its target is dead, or its host is cut off, or it is too early
// to tell. The others of the other address family cannot tell whether the target is dead, but whether only one of the two
// ways is lost.
func (p *peers) judge(k *known, at time.Time) {
	if k.isCertain() {
		k.fall(k.alone)
		return
	}
	scope := k.scope()
	var same, other evidence
	for _, x := range p.list {
		switch {
		case !x.canTell(k, scope) || p.isAside(x, k):
		case x.goesWith(k, scope):
			same.add(x, k, scope, at)
		default:
			other.add(x, k, scope, at)
		}
	}
	late := at.Sub(k.trace.ripe) >= othersTime
	switch {
	case same.proven || same.answered && late:
		k.fall(false)
	case same.answered || same.awaited:
	case other.proven || other.answered && late:
		if same.alike {
			p.cutOff(scope+map[string]string{"4": check.OfIPv4, "6": check.OfIPv6}[k.ways], at.Unix())
		} else {
			k.fall(true)
		}
	case other.answered || other.awaited:
	case same.fails || other.fails:
		p.cutOff(scope, at.Unix())
	default:
		k.fall(true)
	}
}

// cutOff notes that the host is cut off from scope, since the first of the failures there that are not settled yet. A
// cut-off of one address family becomes part of it, and is found again when it outlasts it.
func (p *peers) cutOff(scope string, now int64) {
	for part := range p.cuts {
		if both, _, ok := oneWay(part); ok && (scope == both || scope == check.CutAll) {
			delete(p.cuts, part)
		}
	}
	c := cut{Since: now, Found: now}
	for _, k := range p.list {
		if k.isFailing() && k.isHidden(scope) {
			c.Since = min(c.Since, k.firstAt)
		}
	}
	p.cuts[scope] = c
	for _, k := range p.list {
		p.hide(k, now)
	}
}

// canTell reports whether a check of k can tell why failing fails: it goes to another address of scope, or for a lookup
// to another name.
func (k *known) canTell(failing *known, scope string) bool {
	if k == failing || !k.isIn(scope) {
		return false
	}
	if isOfNames(scope) {
		return k.looksUp != failing.looksUp
	}
	return k.address != failing.address
}

// isAside reports whether k has fallen behind a cut-off before failing passed a check, so that its failures tell nothing
// about the way to that one.
func (p *peers) isAside(k, failing *known) bool {
	scope := p.cutFrom(k)
	return scope != "" && p.cuts[scope].Found <= failing.passedAt
}

// isHeard reports whether the last check of k began when it was known already that failing fails.
func (k *known) isHeard(failing *known) bool {
	return !k.trace.began.IsZero() && !k.trace.began.Before(failing.trace.learnt)
}

// proves reports whether the last check of k was answered at the moment when that of failing failed.
func (k *known) proves(failing *known) bool {
	began := failing.trace.began
	margin := min(maxMargin, time.Duration(failing.TimeoutSeconds)*time.Second/4)
	return !k.trace.began.After(began) && began.Sub(k.trace.began) <= sameMoment && !k.trace.ended.After(began.Add(margin))
}

// isSilent reports whether k has brought no result for so long since failing fails, although it was asked, that failing
// waits for it no longer.
func (k *known) isSilent(failing *known, at time.Time) bool {
	since := k.trace.waits
	if since.IsZero() {
		return false
	}
	if since.Before(failing.trace.learnt) {
		since = failing.trace.learnt
	}
	return at.Sub(since) >= othersTime
}

// helpers are the others that can tell why one monitor fails, of those that go the same way.
type helpers struct {
	told   bool     // whether one has answered since then
	served bool     // whether such a one is on its way for another look
	best   *known   // of those that can be sent the one that answered last
	left   []*known // those that can be sent and have not been asked since
}

// next are the ones to ask: one that has answered, or else those that have not been asked, the longest silent first.
func (h helpers) next() []*known {
	switch {
	case h.best != nil && !h.served:
		return []*known{h.best}
	case h.told:
		return nil
	}
	slices.SortStableFunc(h.left, func(a, b *known) int { return cmp.Compare(a.checkedAt, b.checkedAt) })
	return h.left
}

// controls are the checks of others that have to go right ahead of looks, so that these can prove something. For each
// look that is one which has answered since k fails, or else some that have not been asked since, those that were silent
// for longest first, and all of them once some have failed too. While none that goes the same way has answered, some of
// the other address family go with them. What is taken is checked anyway.
func (s *service) controls(p *peers, looks []*known, taken map[*known]bool, at time.Time) []*known {
	var out []*known
	chosen := map[*known]bool{} // those in out, and whether each has answered
	for _, k := range looks {
		scope := k.scope()
		var same, other helpers
		room := firstAsked
		for _, x := range p.list {
			answers, isChosen := chosen[x]
			free := !taken[x] && s.isFree(x, at.Unix())
			h := &same
			if !x.goesWith(k, scope) {
				h = &other
			}
			switch {
			case !x.canTell(k, scope) || p.isAside(x, k):
			case x.isHeard(k) && x.shows(scope):
				h.told, h.served = true, h.served || answers
				if free && (h.best == nil || x.trace.began.After(h.best.trace.began)) {
					h.best = x
				}
			case x.settled != stateUp || x.isHeard(k) || x.isSilent(k, at):
			case isChosen:
				if h == &same {
					room--
				}
			case free:
				h.left = append(h.left, x)
			}
		}
		ask := same.next()
		if !same.told {
			more := other.next()
			ask = append(ask, more[:min(len(more), firstAsked)]...)
			if !k.trace.asked {
				ask = ask[:min(len(ask), max(0, room))]
			}
		}
		k.trace.asked = true
		for _, x := range ask {
			taken[x], chosen[x] = true, x == same.best || x == other.best
		}
		out = append(out, ask...)
	}
	return out
}

// retried are those of the hidden monitors of one scope that are checked all the same, so that the end of the cut-off is
// noticed: a few in the time between two looks, those that were sent longest ago first.
func (s *service) retried(hidden []*known, now int64) []*known {
	var ready []*known
	room := maxRetried
	for _, k := range hidden {
		if s.isFlying(k) || k.idle(now) < lookAfter {
			room--
		} else if s.isFree(k, now) {
			ready = append(ready, k)
		}
	}
	slices.SortStableFunc(ready, func(a, b *known) int { return cmp.Compare(b.idle(now), a.idle(now)) })
	return ready[:min(len(ready), max(0, room))]
}

// loadCuts reads what each host is cut off from.
func loadCuts(ctx context.Context, q querier) (map[string]map[string]cut, error) {
	rows, err := q.QueryContext(ctx, `SELECT host_id, cuts FROM monitors_places WHERE cuts <> '{}'`)
	if err != nil {
		return nil, fmt.Errorf("monitors: read what hosts are cut off from: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]map[string]cut{}
	for rows.Next() {
		var place, text string
		if err := rows.Scan(&place, &text); err != nil {
			return nil, fmt.Errorf("monitors: read what hosts are cut off from: %w", err)
		}
		if out[place], err = cutsOf(text); err != nil {
			return nil, err
		}
	}
	return out, rows.Err()
}

// cutsOf reads what monitors_places keeps of the cut-offs of a host.
func cutsOf(text string) (map[string]cut, error) {
	cuts := map[string]cut{}
	if err := json.Unmarshal([]byte(text), &cuts); err != nil {
		return nil, fmt.Errorf("monitors: read what a host is cut off from: %w", err)
	}
	return cuts, nil
}

// saveCuts stores what each host is cut off from now.
func saveCuts(ctx context.Context, tx *sql.Tx, groups map[string]*peers) error {
	for place, p := range groups {
		text, _ := json.Marshal(p.cuts) // cuts always marshal
		if place == "" || string(text) == p.stored {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO monitors_places (host_id, cuts) VALUES (?, ?)
			ON CONFLICT DO UPDATE SET cuts = excluded.cuts`, place, string(text)); err != nil {
			return fmt.Errorf("monitors: store what host %s is cut off from: %w", place, err)
		}
	}
	return nil
}
