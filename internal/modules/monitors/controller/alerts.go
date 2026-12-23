package controller

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	metrics "github.com/darkraise/darkpanel/internal/modules/metrics/controller"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

// The kinds of an alert. The first two are about a monitor, the others about a host that checks.
const (
	alertDown        = "down"
	alertCertificate = "certificate"
	alertCutOff      = "cut_off"
	alertNoResult    = "no_result"
)

// The states of an alert.
const (
	alertFiring   = "firing"
	alertResolved = "resolved"
)

// noResultAfter is for how many seconds beside its interval a monitor has no result before that is told.
const noResultAfter = 600

// alertKey names an alert. ref is the id of the monitor or of the host that checks which it is about, and "" for the
// monitors that no host checks.
type alertKey struct{ kind, ref string }

// alertRow is what monitors_alerts keeps of an alert.
type alertRow struct {
	state, told    string
	severity, host string // of the last message, or of the first one while that is still to come
	level, detail  string
	since, fired   int64
}

// alert is a row that follows what the checks say, so a restart loses and repeats nothing. What it says and what was told
// of it are kept apart, because a message can have to wait.
type alert struct {
	alertKey
	alertRow
	was     alertRow // as it is in the database
	monitor int64    // the key of its monitor, 0 for one about a host
	name    string   // of the monitor or the host
	gone    bool     // it ends without a message
}

// fire lets a fire, since since, unless it does already. severity and host are for its first message: the end has to
// reach those who got that, whatever was edited in between.
func (a *alert) fire(since int64, severity, host string) {
	if a.told != alertFiring {
		a.severity, a.host = severity, host
	}
	if a.state != alertFiring {
		a.state, a.since, a.fired = alertFiring, since, since
	}
}

// resolve ends a at at, if it fires. Why it did says nothing about now, so its detail becomes how long it lasted.
func (a *alert) resolve(at int64) {
	if a.state == alertFiring {
		a.state, a.since, a.detail = alertResolved, at, "Lasted "+span(at-a.fired)
	}
}

// isOver reports whether those who were told that a fires have to be told that it does no more.
func (a *alert) isOver() bool { return a.state == alertResolved && a.told == alertFiring }

// message is something to tell: that an alert fires, that it has come a step further, as when a certificate is closer to
// its end or a host is cut off from more, or that it is over.
type message struct {
	*alert
	to          receivers
	step        string // the level that the alert has once this is told
	title, body string
}

// board holds the alerts as a pass finds and leaves them, and what is to be told about them.
type board struct {
	alerts map[alertKey]*alert
	due    []message
}

// of answers an alert about name, or nil when there is none and it need not begin.
func (b *board) of(kind, ref, name string, fires bool) *alert {
	k := alertKey{kind, ref}
	if b.alerts[k] == nil && fires {
		b.alerts[k] = &alert{alertKey: k}
	}
	if b.alerts[k] != nil && name != "" {
		b.alerts[k].name = name
	}
	return b.alerts[k]
}

// begins has to tell that a fires. level is what the title names, and left are the seconds until the certificate ends.
func (b *board) begins(a *alert, to receivers, level string, left int64, body string) {
	m := message{alert: a, to: to, title: title(a.kind, level, a.name, true, left), body: body}
	if a.kind == alertCertificate || a.told == alertFiring {
		m.step = level
	}
	b.due = append(b.due, m)
}

// ends has to tell that a, about something that place checks, is over.
func (b *board) ends(a *alert, place, body string) {
	b.due = append(b.due, message{alert: a, to: receivers{place, a.kind, a.host, a.severity, false},
		title: title(a.kind, "", a.name, false, 0), body: body})
}

// follow brings the alerts to what the checks say now. covered answers the hosts of which a rule of the metrics module
// tells that they are offline.
func (s *service) follow(b *board, list []known, groups map[string]*peers, covered func() (map[string]bool, error), now int64) error {
	places := map[string]*peers{}
	for k := range b.alerts {
		if k.kind == alertCutOff || k.kind == alertNoResult {
			places[k.ref] = &peers{}
		}
	}
	for place, p := range groups {
		places[place] = p
	}
	homeless := false
	for i := range list {
		k := &list[i]
		homeless = homeless || k.PlaceID == ""
		if k.pausedAt == 0 {
			b.down(k, b.certificate(k, now))
		}
	}
	for place, p := range places {
		b.cutOff(place, p, now)
		back := !homeless
		if place != "" {
			back = slices.ContainsFunc(p.list, func(k *known) bool { return k.checkedAt != 0 && now <= k.countsUntil })
		}
		if err := s.noResult(b, place, p, back, covered, now); err != nil {
			return err
		}
	}
	return nil
}

// down follows whether k is down. While nothing is known the last verdict stands. When it is told already that the
// certificate has ended, that k is down because of it is no news: with several servers behind the name it is so again
// and again.
func (b *board) down(k *known, ended bool) {
	fires := k.settled == stateDown
	a := b.of(alertDown, k.id, k.Name, fires)
	switch {
	case a == nil:
	case !fires:
		if a.resolve(k.since); a.isOver() {
			b.ends(a, k.PlaceID, a.upBody())
		}
	default:
		a.monitor = k.n
		if k.state == stateDown {
			a.level, a.detail = k.detailFault, k.failure()
		}
		to := receivers{k.PlaceID, a.kind, k.HostID, k.Severity, true}
		if a.level == check.IncompleteChain { // then most visitors notice nothing
			to.severity = core.SeverityWarning
		}
		if a.fire(k.since, to.severity, to.host); a.told != alertFiring && (!ended || !check.IsEnd(a.level)) {
			b.begins(a, to, a.level, 0, a.downBody(k))
		}
	}
}

// certificateSteps are the levels of a certificate as its end comes closer.
var certificateSteps = [...]string{levelFine, levelWarning, levelCritical, levelEnded}

// certificate follows how close the certificate of k is to its end, and answers whether it is told that it has ended. A
// stranger's says nothing about k.
func (b *board) certificate(k *known, now int64) (ended bool) {
	step := slices.Index(certificateSteps[:], k.certLevel)
	fires := step > 0 && !k.isStrange(k.certFaults)
	a := b.of(alertCertificate, k.id, k.Name, fires)
	if a == nil || !fires && a.state == alertResolved && !a.isOver() {
		return false
	}
	end := utc(k.certUntil)
	until := "Valid until " + end
	switch {
	case !fires && a.state == alertFiring && a.detail == until: // it was not renewed: an edit moved the warning
		a.gone = true
	case !fires:
		a.resolve(now)
		if a.detail = until; a.isOver() {
			b.ends(a, k.PlaceID, "It is valid until "+end+".")
		}
	default:
		a.monitor = k.n
		if a.state != alertFiring && a.told != alertFiring {
			a.level = ""
		}
		to, body := receivers{k.PlaceID, a.kind, k.HostID, k.Severity, true}, "It is valid until "+end+"."
		switch k.certLevel {
		case levelWarning:
			to.severity = core.SeverityWarning
		case levelEnded:
			body = "It was valid until " + end + "."
		}
		a.fire(now, to.severity, to.host)
		a.detail = until
		// The server that showed it can be gone, or renewed, once the last check has shown a later one. That it has ended
		// takes a check that has seen it since.
		inUse := k.certNewer == 0
		if k.certLevel == levelEnded {
			inUse = slices.ContainsFunc(strings.Split(k.certFaults, ","), check.IsEnd)
		}
		told := slices.Index(certificateSteps[:], a.level)
		switch {
		case step < told:
			a.level = k.certLevel
		case step > told && inUse:
			b.begins(a, to, k.certLevel, k.certUntil-now, body)
		}
		return k.certLevel == levelEnded && (step == told || inUse)
	}
	return false
}

// worst is the severity of an alert about all of list.
func worst(list []*known) string {
	if slices.ContainsFunc(list, func(k *known) bool { return k.Severity == core.SeverityCritical }) {
		return core.SeverityCritical
	}
	return core.SeverityWarning
}

// cutOff follows whether place, which checks the monitors of p, is cut off from something. Of several scopes the first
// one that was found is told, and the widest is shown. A place can lack one address family for weeks, so that it loses
// the other one too is told as well.
func (b *board) cutOff(place string, p *peers, now int64) {
	fires := len(p.cuts) > 0
	a := b.of(alertCutOff, place, p.name(), fires)
	switch {
	case a == nil:
	case !fires && a.state == alertFiring && !p.back: // all that is behind it was paused, changed or deleted
		a.gone = true
	case !fires:
		if a.resolve(now); a.isOver() {
			b.ends(a, place, a.gapBody())
		}
	default:
		first, widest := p.firstCut(), cutOrder[slices.IndexFunc(cutOrder, p.isCut)]
		_, _, inPart := oneWay(a.level)
		grown := a.told == alertFiring && inPart && (widest == check.CutAll || widest == check.CutPublic)
		news := first
		if grown {
			news = widest
		} else {
			a.level = widest
		}
		var hidden []*known
		behind := 0
		for _, k := range p.list {
			if p.cutFrom(k) != "" {
				hidden = append(hidden, k)
			}
			if k.isHidden(news) {
				behind++
			}
		}
		a.detail = cutTexts[a.level].detail
		to := receivers{place, a.kind, place, worst(hidden), true}
		if a.fire(p.cuts[first].Since, to.severity, to.host); a.told != alertFiring || grown {
			b.begins(a, to, news, 0, cutBody(news, a.name, behind))
		}
	}
}

// noResult follows whether monitors of p, which place checks, are not measured: that is told once one of them has had no
// result for long, and lasts until there is none. What place is cut off from is told by itself. back says whether
// results come again when there is none: they can also have been paused, changed or deleted.
func (s *service) noResult(b *board, place string, p *peers, back bool, covered func() (map[string]bool, error), now int64) error {
	var silent []*known
	since, reasons := now, map[string]int{}
	for _, k := range p.list {
		if k.state == stateUnmeasured && p.cutFrom(k) == "" {
			silent = append(silent, k)
			since = min(since, k.since)
			reasons[check.Reason(k.reason)]++
		}
	}
	if len(silent) > 0 && silent[0].problem == check.PlaceOffline {
		hosts, err := covered()
		if err != nil {
			return err
		}
		if hosts[place] { // neither news nor over
			for _, k := range silent {
				k.trace.excused = now
			}
			return nil
		}
	}
	overdue := slices.ContainsFunc(silent, func(k *known) bool { return s.isOverdue(k, now) })
	a := b.of(alertNoResult, place, p.name(), overdue)
	switch {
	case a == nil:
	case overdue || len(silent) > 0 && a.state == alertFiring:
		most := ""
		for reason, n := range reasons {
			if n > reasons[most] || n == reasons[most] && reason < most {
				most = reason
			}
		}
		a.detail = cause(most, a.name)
		to := receivers{place, a.kind, place, worst(silent), true}
		if a.fire(since, to.severity, to.host); a.told != alertFiring {
			b.begins(a, to, "", 0, silentBody(a.name, a.detail, len(silent)))
		}
	case a.state == alertFiring && !back:
		a.gone = true
	default:
		if a.resolve(now); a.isOver() {
			b.ends(a, place, a.gapBody())
		}
	}
	return nil
}

// isOverdue reports whether k has had no result for noResultAfter beside its interval. That counts from the start at the
// earliest, and from when another alert told why for the last time: a host that is back does not check all at once.
func (s *service) isOverdue(k *known, now int64) bool {
	since := max(s.began, k.trace.excused)
	return now >= max(k.countsUntil, lasting(since, k.IntervalSeconds))-resultSlack+noResultAfter
}

// tell notes that the messages of list go out as one, and answers the event that does it.
func tell(list []message, now int64) core.NotifyEvent {
	first := list[0]
	to := first.to
	e := core.NotifyEvent{Kind: core.NotifyAlertResolved, Severity: to.severity, HostID: to.host, Title: first.title, Body: first.body}
	if to.firing {
		e.Kind = core.NotifyAlertFiring
	}
	names, ended := make([]string, len(list)), 0
	for i, m := range list {
		m.told, m.severity, m.host, names[i] = m.state, to.severity, to.host, m.name
		if m.step != "" {
			m.level = m.step
		}
		if m.step == levelEnded {
			ended++
		}
	}
	subject := []string{e.Kind, "place", cmp.Or(first.ref, "-"), strings.ReplaceAll(to.kind, "_", "-")}
	switch {
	case len(list) > 1:
		e.Title, e.Body = manyTitle(to.kind, to.firing, len(list), ended), enumerate(names, maxListed)+"."
		subject = []string{e.Kind, "place", cmp.Or(to.place, "-"), "many", to.kind, cmp.Or(to.host, "-"), to.severity}
	case to.kind == alertDown || to.kind == alertCertificate:
		subject[1] = "monitor"
	}
	// The outbox keeps the order of events whose keys differ in the last part only, and drops one with a key it has seen.
	e.DedupeKey = fmt.Sprintf("%s:%d", strings.Join(subject, ":"), now)
	return e
}

// alarm brings the stored alerts to what the pass found and sends the messages that this takes.
func (s *service) alarm(ctx context.Context, tx *sql.Tx, list []known, groups map[string]*peers, at time.Time) error {
	b, err := loadAlerts(ctx, tx)
	if err != nil {
		return err
	}
	covered := sync.OnceValues(func() (map[string]bool, error) { return metrics.OfflineCovered(ctx, tx) })
	if err := s.follow(b, list, groups, covered, at.Unix()); err != nil {
		return err
	}
	for _, list := range s.sent.admit(b.due, at) {
		if err := s.notifier.Emit(ctx, tx, tell(list, at.Unix())); err != nil {
			return fmt.Errorf("monitors: send a message: %w", err)
		}
	}
	return b.save(ctx, tx)
}

func loadAlerts(ctx context.Context, tx *sql.Tx) (*board, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.kind, a.ref, a.state, a.told, a.severity, coalesce(a.host_id, ''), a.level, a.detail, a.since,
		a.fired_at, coalesce(h.name, '') FROM monitors_alerts a LEFT JOIN core_hosts h ON h.id = a.place_id`)
	if err != nil {
		return nil, fmt.Errorf("monitors: read the alerts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	b := &board{alerts: map[alertKey]*alert{}}
	for rows.Next() {
		var a alert
		if err := rows.Scan(&a.kind, &a.ref, &a.state, &a.told, &a.severity, &a.host, &a.level, &a.detail, &a.since, &a.fired, &a.name); err != nil {
			return nil, fmt.Errorf("monitors: read the alerts: %w", err)
		}
		a.was, a.name = a.alertRow, plain(a.name)
		b.alerts[a.alertKey] = &a
	}
	return b, rows.Err()
}

// save writes the alerts that have changed.
func (b *board) save(ctx context.Context, tx *sql.Tx) error {
	for _, a := range b.alerts {
		var err error
		switch {
		case a.gone:
			_, err = tx.ExecContext(ctx, `DELETE FROM monitors_alerts WHERE kind = ? AND ref = ?`, a.kind, a.ref)
		case a.was.state == "":
			place := a.ref
			if a.monitor != 0 {
				place = ""
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO monitors_alerts (state, told, severity, host_id, level, detail, since, fired_at, kind, ref,
				monitor, place_id) VALUES (?, ?, ?, nullif(?, ''), ?, ?, ?, ?, ?, ?, nullif(?, 0), nullif(?, ''))`,
				a.state, a.told, a.severity, a.host, a.level, a.detail, a.since, a.fired, a.kind, a.ref, a.monitor, place)
		case a.alertRow != a.was:
			_, err = tx.ExecContext(ctx, `UPDATE monitors_alerts SET (state, told, severity, host_id, level, detail, since, fired_at) =
				(?, ?, ?, nullif(?, ''), ?, ?, ?, ?) WHERE kind = ? AND ref = ?`,
				a.state, a.told, a.severity, a.host, a.level, a.detail, a.since, a.fired, a.kind, a.ref)
		}
		if err != nil {
			return fmt.Errorf("monitors: store an alert: %w", err)
		}
	}
	return nil
}
