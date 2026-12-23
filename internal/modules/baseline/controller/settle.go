package controller

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
)

const (
	day = 24 * time.Hour
	// remembered is how long a finding that comes and goes is no news when it
	// returns, and how long one stands that nobody could look at again.
	remembered = 7 * day
	// kept is how long an acceptance outlives its end, or its finding.
	kept = 90 * day
	// maxCounted is the highest number a message can name.
	maxCounted = 9999
)

// comesAndGoes reports whether a check is about containers or open ports. A
// container that starts anew at the wrong minute is missed by one check, and
// is no news to the next.
func comesAndGoes(check string) bool {
	return strings.HasPrefix(check, "docker.") || strings.HasPrefix(check, "ports.") || check == "firewall.off"
}

// unsure reports whether a check could not be made, or only in part.
func unsure(outcome, reason string) bool {
	return outcome == report.OutcomeUnknown || outcome == report.OutcomeFinding && reason != ""
}

// news is what a check has to tell: how many findings are critical and high,
// and how many of all are new or were accepted until now.
type news struct{ critical, high, fresh, reopened int }

func (n *news) add(severity string, count int) {
	if severity == report.SeverityCritical {
		n.critical += count
	} else {
		n.high += count
	}
}

// facts are those of the message, whose numbers leave the controller and
// whose findings do not.
func (n news) facts(first bool) *core.NotifyFacts {
	state := core.FindingsMixed
	switch {
	case first:
		state = core.FindingsFirst
	case n.reopened == 0:
		state = core.FindingsNew
	case n.fresh == 0:
		state = core.FindingsReopened
	}
	var counts []string
	if n.critical > 0 {
		counts = append(counts, fmt.Sprintf("%d critical", min(n.critical, maxCounted)))
	}
	if n.high > 0 {
		counts = append(counts, fmt.Sprintf("%d high", min(n.high, maxCounted)))
	}
	return &core.NotifyFacts{State: state, Subject: strings.Join(counts, ", ")}
}

// settle brings h up to a check made now, and returns what of it is news.
// before is when the check before was made, "" for the first one, and by
// which rules.
func (h *history) settle(j rules.Judgement, before string, ruleSet int, now time.Time) news {
	at, lately, long := stamp(now), stamp(now.Add(-remembered)), stamp(now.Add(-kept))
	first := before == ""
	var out news
	was := map[key]finding{}
	for _, f := range h.findings {
		was[f.key] = f
	}
	crowded := map[string]bool{} // the checks that had more findings than are stored
	for _, o := range h.outcomes {
		crowded[o.ID] = o.More != nil
	}
	blurred := map[string]bool{} // the checks that could not see everything now
	h.findings = nil
	for _, o := range j.Outcomes {
		blurred[o.ID] = unsure(o.Outcome, o.Reason)
		otherRules := !first && o.Since > ruleSet
		for _, g := range o.Findings {
			id := key{o.ID, g.Object}
			f, known := was[id]
			delete(was, id)
			if !known {
				f = finding{key: id, firstSeen: at}
			}
			f.severity, f.fingerprint, f.data, f.seenAt, f.goneAt = g.Severity, g.Fingerprint, g.Data, at, ""
			worse := f.rate(g.Sure, g.Severity, before, at, lately)
			h.findings = append(h.findings, f)

			a := h.acceptance(id)
			ended := a != nil && a.review(g, at)
			severe := report.Rank(g.Sure) >= report.Rank(report.SeverityHigh)
			switch {
			case otherRules:
				if ended {
					a.told = true // the rules changed, and not the host
				}
			case a.holds():
			case a != nil && !a.told:
				// While the severity is only feared, the end is still to be told.
				if a.told = severe || g.Sure == g.Severity; severe {
					out.add(g.Sure, 1)
					out.reopened++
				}
			case worse && (known || !crowded[o.ID]):
				out.add(g.Sure, 1)
				out.fresh++
			}
		}
		if n := len(o.Findings); first && o.More != nil && o.Findings[n-1].Sure == o.Findings[n-1].Severity {
			out.critical, out.high = out.critical+o.More.Critical, out.high+o.More.High
		}
		for _, object := range o.Unconfirmed {
			id := key{o.ID, object}
			f := was[id]
			delete(was, id)
			if f.seenAt > lately {
				f.rate("", report.SeverityCritical, before, at, lately)
				h.findings = append(h.findings, f)
			}
		}
		if comesAndGoes(o.ID) {
			h.findings = append(h.findings, gone(was, o.ID, at, lately)...)
		}
	}
	h.accepted = slices.DeleteFunc(h.accepted, func(a *acceptance) bool {
		if a.holds() {
			return a.seenAt < long && !blurred[a.check]
		}
		return a.endedAt < long
	})
	h.outcomes = j.Outcomes
	return out
}

// review holds an acceptance against what a check found at a moment, and
// reports whether that ends it. A severity that is only feared does not.
func (a *acceptance) review(g rules.Finding, at string) (ended bool) {
	a.seenAt = at
	switch {
	case !a.holds():
		return false
	case a.fingerprint != g.Fingerprint:
		a.end(report.EndedChanged, at)
	case report.Rank(g.Sure) > report.Rank(a.severity):
		a.end(report.EndedWorse, at)
	}
	return !a.holds()
}

// rate notes how severe f is at a check, and reports whether that is news: it
// was less severe at the check before, and, when it comes and goes, at every
// one since lately. What is only feared, because a read failed, is no news. It
// keeps up what the check before found, so that a sure answer after it is no
// news either.
func (f *finding) rate(sure, feared, before, at, lately string) (worse bool) {
	for _, level := range []struct {
		severity string
		at       *string // the last check at which f was at least that severe
	}{{report.SeverityCritical, &f.criticalAt}, {report.SeverityHigh, &f.highAt}} {
		last := *level.at
		switch {
		case report.Rank(sure) >= report.Rank(level.severity):
			worse = worse || last == "" || last < before && (last < lately || !comesAndGoes(f.check))
			*level.at = at
		case report.Rank(feared) >= report.Rank(level.severity) && last != "" && last == before:
			*level.at = at
		}
	}
	return worse
}

// gone are the findings of a check that were not found again and are
// remembered, the last to go first.
func gone(was map[key]finding, check, at, lately string) []finding {
	var out []finding
	for id, f := range was {
		if id.check != check {
			continue
		}
		if f.goneAt == "" {
			f.goneAt = at
		}
		if f.goneAt > lately {
			out = append(out, f)
		}
	}
	slices.SortFunc(out, func(a, b finding) int { return strings.Compare(b.goneAt, a.goneAt) })
	return out[:min(len(out), report.MaxFindings)]
}
