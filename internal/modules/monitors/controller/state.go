package controller

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

// The states of a monitor.
const (
	stateWaiting    = "waiting"
	stateUp         = "up"
	stateDown       = "down"
	stateUnmeasured = "unmeasured"
	statePaused     = "paused"
)

const (
	hour = 3600 // seconds
	day  = 24 * hour

	// resultSlack is how much longer than its interval a result counts: a restart of the controller fits in it.
	resultSlack = 120 // seconds

	unseenFor = hour // after which a certificate that ends first no longer counts
)

// standing is where a monitor stands, a row of monitors_state.
type standing struct {
	state          string
	reason         int
	detailStatus   int
	detailFault    string
	since          int64
	settled        string
	alone          bool
	checkedAt      int64
	countsUntil    int64
	code           int
	ms             int
	status         int
	fault          string
	answered       string
	address        string
	network        string
	finalHost      string
	passedAt       int64
	miss           int
	failures       int
	successes      int
	firstAt        int64
	certFrom       int64
	certUntil      int64
	certIssuer     string
	certFaults     string
	certLevel      string
	certAddress    string
	certSeenAt     int64
	certNewer      int64
	certNewerCount int
}

const standingColumns = `s.state, s.reason, s.detail_status, s.detail_fault, s.since, s.settled, s.alone, s.checked_at, s.counts_until,
	s.code, s.ms, s.status, s.fault, s.answered, s.address, s.network, s.final_host, s.passed_at, s.miss, s.failures, s.successes, s.first_at,
	s.cert_from, s.cert_until, s.cert_issuer, s.cert_faults, s.cert_level, s.cert_address, s.cert_seen_at, s.cert_newer,
	s.cert_newer_count`

// fields are where a row of standingColumns goes, and what is written to one.
func (s *standing) fields() []any {
	return []any{&s.state, &s.reason, &s.detailStatus, &s.detailFault, &s.since, &s.settled, &s.alone, &s.checkedAt, &s.countsUntil,
		&s.code, &s.ms, &s.status, &s.fault, &s.answered, &s.address, &s.network, &s.finalHost, &s.passedAt, &s.miss, &s.failures, &s.successes, &s.firstAt,
		&s.certFrom, &s.certUntil, &s.certIssuer, &s.certFaults, &s.certLevel, &s.certAddress, &s.certSeenAt, &s.certNewer,
		&s.certNewerCount}
}

// change is a state that a monitor came into, and why.
type change struct {
	at     int64
	state  string
	reason int    // of down and unmeasured
	status int    // which the words of the reason name: of the answer, or for check.Timeout the seconds waited
	fault  string // likewise, the first one of the certificate
}

// enter puts k into the state of c. Its date is final once save has written it.
func (k *known) enter(c change) {
	k.state, k.reason, k.detailStatus, k.detailFault, k.since = c.state, c.reason, c.status, c.fault, c.at
	k.changes = append(k.changes, c)
}

// hear takes the result r of a check that began at began and came at at, and notes in the trace of k what is not stored.
func (k *known) hear(r check.Result, began, at time.Time) {
	k.take(r, began.Unix())
	t := k.trace
	t.began, t.ended, t.waits = began, began.Add(time.Duration(r.Ms)*time.Millisecond), time.Time{}
	if k.failures == 1 {
		t.learnt, t.ripe, t.asked = at, time.Time{}, false
	}
}

// take notes the result of a check that began at at. What it makes of the state says judge.
func (k *known) take(r check.Result, at int64) {
	passed := r.Outcome == check.OK
	k.checkedAt, k.countsUntil = at, lasting(at, k.IntervalSeconds)
	k.code, k.ms, k.status, k.finalHost, k.miss = check.Number(r.Reason), r.Ms, r.Status, r.FinalHost, 0
	k.answered = k.answerFrom(r)
	k.fault = ""
	if len(r.Faults) > 0 {
		k.fault = r.Faults[0]
	}
	if r.Address != "" && (passed || k.passedAt == 0) {
		k.address, k.network = r.Address, r.Network
	}
	if passed && k.successes == 0 || !passed && k.failures == 0 {
		k.firstAt = at
	}
	if passed {
		k.passedAt, k.failures, k.successes = at, 0, k.successes+1
	} else {
		k.failures, k.successes = k.failures+1, 0
	}
	if r.Certificate != nil {
		k.show(*r.Certificate, at)
	}
}

// show notes the certificate that a check which began at at saw. The one that ends first counts, because several servers
// can stand behind one name and one of them may not have been renewed. A later end replaces it when the address that
// showed it shows the later one twice in a row, or when nobody has shown it for an hour. A stranger's counts only until
// another is seen.
func (k *known) show(c check.Certificate, at int64) {
	until, faults := c.NotAfter.Unix(), strings.Join(c.Faults, ",")
	strange, wasStrange := k.isStrange(faults), k.isStrange(k.certFaults)
	switch {
	case k.certUntil == 0 || wasStrange && !strange:
	case strange && !wasStrange:
		return
	case until > k.certUntil && at-k.certSeenAt < unseenFor:
		k.certNewer = until
		if c.Address == k.certAddress {
			k.certNewerCount++
		}
		if k.certNewerCount < 2 {
			return
		}
	}
	k.certFrom, k.certUntil, k.certIssuer, k.certFaults = c.NotBefore.Unix(), until, c.Issuer, faults
	k.certAddress, k.certSeenAt, k.certNewer, k.certNewerCount = c.Address, at, 0, 0
}

// isStrange reports whether a certificate with these faults may be a stranger's, such as that of a router which answers
// for every website while its line is down. For a monitor that accepts any certificate nothing tells the two apart.
func (k *known) isStrange(faults string) bool {
	return !k.AcceptUntrusted && slices.ContainsFunc(strings.Split(faults, ","), check.IsStrange)
}

// lasting is until when a result from at counts for a monitor with that interval, or its wait for the first one.
func lasting(at int64, interval int) int64 { return at + int64(interval) + resultSlack }

// cause is what kept k from getting results, "" when nothing is known to: what does so now, hidden being the scope that
// its host is cut off from, or else a problem of its host that was over only after the next result was due.
func (s *service) cause(k *known, hidden string) string {
	if k.PlaceID == "" {
		return check.PlaceGone
	}
	over := s.past[k.PlaceID]
	if over.until <= k.countsUntil-resultSlack {
		over.problem = ""
	}
	return cmp.Or(k.problem, hidden, check.Reason(k.miss), over.problem)
}

// lapse makes k a monitor that is not measured when its last result is too old, because of cause or, without one,
// because nobody checked. That says nothing about its target, so the last verdict stays, and only the row of equal
// checks ends. While it lasts the reason follows the cause; the history keeps the first one.
func (k *known) lapse(now int64, cause string) {
	old := now > k.countsUntil
	if old {
		k.failures, k.successes, k.firstAt = 0, 0, 0
	}
	switch {
	case k.state == stateUnmeasured && cause != "":
		k.reason = check.Number(cause)
	case k.state != stateUnmeasured && old:
		k.enter(change{at: k.countsUntil, state: stateUnmeasured, reason: check.Number(cmp.Or(cause, check.Stopped))})
	}
}

// rise puts k up when enough checks in a row have passed, dated back to the first of them: one confirms the last verdict,
// while the opposite needs several.
func (k *known) rise() {
	passes := 1
	if k.settled == stateDown {
		passes = k.UpAfter
	}
	if k.successes >= passes && k.state != stateUp {
		k.settled, k.alone = stateUp, false
		k.enter(change{at: k.firstAt, state: stateUp})
	}
}

// fall puts k down, dated back to the first failed check in a row. alone says that no other monitor could tell whether
// the host is cut off.
func (k *known) fall(alone bool) {
	c := change{at: k.firstAt, state: stateDown, reason: k.code, status: k.status, fault: k.fault}
	if check.Reason(k.code) == check.Timeout {
		c.status = k.TimeoutSeconds
	}
	k.settled, k.alone = stateDown, alone
	k.enter(c)
}

// isFailing reports whether the last checks of k failed and it is not down for that yet.
func (k *known) isFailing() bool { return k.failures > 0 && k.state != stateDown }

// undecided reports whether the last checks of k in a row speak for another state than the one it is in, so that the
// next ones decide.
func (k *known) undecided() bool {
	return k.isFailing() || k.successes > 0 && k.settled == stateDown
}

// age gives the certificate of k the level it has now, which takes no check.
func (k *known) age(now int64) {
	if k.certUntil != 0 {
		warns, critical := steps(k.certFrom, k.certUntil, k.CertDays)
		k.certLevel = level(k.certUntil, warns, critical, now)
	}
}

// save writes what became of k, which stood at was.
func (k *known) save(ctx context.Context, tx *sql.Tx, was standing, now int64) error {
	for _, c := range k.changes {
		at, err := note(ctx, tx, k.n, now, c)
		if err != nil {
			return err
		}
		k.since = at
	}
	k.changes = nil
	if k.standing == was {
		return nil
	}
	fields := k.standing.fields()
	set := `(` + strings.ReplaceAll(standingColumns, "s.", "") + `) = (?` + strings.Repeat(", ?", len(fields)-1) + `)`
	if _, err := tx.ExecContext(ctx, `UPDATE monitors_state SET `+set+` WHERE monitor = ?`, append(fields, k.n)...); err != nil { //nolint:gosec // G202: the names of columns, and placeholders
		return fmt.Errorf("monitors: store the state of monitor %s: %w", k.id, err)
	}
	return nil
}
