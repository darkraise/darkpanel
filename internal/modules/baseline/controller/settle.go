package controller

import (
	"cmp"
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
	// kept is how long an acceptance outlives its finding, or its end and the
	// check that told it.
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

func (n *news) add(severity string) {
	if severity == report.SeverityCritical {
		n.critical++
	} else {
		n.high++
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
// before is when the check before was made, "" for the first one.
func (h *history) settle(j rules.Judgement, before string, now time.Time) news {
	at, lately, long := stamp(now), stamp(now.Add(-remembered)), stamp(now.Add(-kept))
	var out news
	was := map[key]finding{}
	for _, f := range h.findings {
		was[f.key] = f
	}
	outcomes := map[string]outcome{}
	for _, o := range h.outcomes {
		outcomes[o.ID] = o
	}
	blurred := map[string]bool{} // the checks that could not see everything now
	h.findings, h.outcomes = nil, nil
	for _, o := range j.Outcomes {
		last, next := outcomes[o.ID], outcome{Outcome: o, Rules: rules.RuleSet}
		blurred[o.ID] = unsure(o.Outcome, o.Reason)
		if before != "" && o.Outcome == report.OutcomeUnknown {
			next.Rules = last.Rules
		}
		otherRules := before != "" && o.Since > last.Rules

		var standing []finding       // open or accepted
		var beyond report.Severities // how many are open and not listed
		counted := at
		if blurred[o.ID] && last.Counted > lately {
			beyond, counted = *last.More, last.Counted // nobody may have looked at them since
		}
		for _, g := range o.Findings {
			id := key{o.ID, g.Object}
			f, known := was[id]
			delete(was, id)
			a := h.acceptance(id)
			ended := a != nil && a.review(g, at)
			if n := beyond.Of(g.Severity); *n > 0 && (!known || f.goneAt != "") && !a.holds() {
				*n-- // it can be one of those
			}
			if !known {
				f = finding{key: id, firstSeen: at}
			}
			f.severity, f.fingerprint, f.data, f.seenAt, f.goneAt = g.Severity, g.Fingerprint, g.Data, at, ""
			worse := f.rate(g.Sure, g.Severity, before, at, lately)
			standing = append(standing, f)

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
					out.add(g.Sure)
					out.reopened++
				}
			case worse && (known || last.More == nil):
				out.add(g.Sure)
				out.fresh++
			}
		}
		for _, object := range o.Unconfirmed {
			id := key{o.ID, object}
			f := was[id]
			delete(was, id)
			if f.seenAt > lately {
				f.rate("", report.SeverityCritical, before, at, lately)
				standing = append(standing, f)
			}
		}

		if len(standing) == 0 || beyond == (report.Severities{}) {
			beyond, counted = report.Severities{}, at
		}
		slices.SortFunc(standing, worstFirst)
		listed := 0
		for _, f := range standing {
			// One that is accepted takes no place of an open one, and is always
			// listed, since the report is where it is withdrawn.
			if !h.acceptance(f.key).holds() {
				if listed == report.MaxFindings {
					*beyond.Of(f.severity)++
					was[f.key] = f // remembered like one that is gone
					continue
				}
				listed++
			}
			h.findings = append(h.findings, f)
		}
		if comesAndGoes(o.ID) {
			h.findings = append(h.findings, gone(was, o.ID, at, lately)...)
		}
		if beyond != (report.Severities{}) {
			next.More, next.Counted = &beyond, counted
		}
		h.outcomes = append(h.outcomes, next)
	}
	h.accepted = slices.DeleteFunc(h.accepted, func(a *acceptance) bool {
		return max(a.seenAt, a.endedAt) < long && (a.told || !blurred[a.check])
	})
	return out
}

// review holds an acceptance against what a check found at a moment, and
// reports whether that ends it. A severity that is only feared does not.
func (a *acceptance) review(g rules.Finding, at string) (ended bool) {
	if !a.told {
		a.seenAt = at
	}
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

// gone are the findings of a check that were not found again, or are not
// listed any more, and are remembered: the last to go first, and of those the
// worst.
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
	slices.SortFunc(out, func(a, b finding) int { return cmp.Or(strings.Compare(b.goneAt, a.goneAt), worstFirst(a, b)) })
	return out[:min(len(out), report.MaxFindings)]
}
