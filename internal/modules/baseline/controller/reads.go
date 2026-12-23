package controller

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
)

// host is a host with its last check, as the service and the reads see it.
type host struct {
	id, name, enrollment, lastSeenAt string
	joined                           string // when it was enrolled, else added
	on                               bool   // nobody turned the module off there
	oldAgent                         bool   // its agent reports modules, but not this one
	ruleSet                          int
	checkedAt                        string
	failed                           *report.Attempt // the last check when it failed as a whole
}

// hostQuery reads hosts; the stored time of the last contact has a fixed
// width, so its first 19 characters are the whole seconds. A module that the
// host's agent does not report has a row all the same when somebody turned it
// off, or when an earlier agent reported it; the row's reason tells.
const hostQuery = `WITH reported AS (SELECT host_id, module_id FROM core_module_state WHERE reason IS NOT '` + coreactions.ReasonNotReported + `')
	SELECT h.id, h.name, h.state, coalesce(substr(h.last_seen_at, 1, 19) || 'Z', ''), coalesce(h.enrolled_at, h.created_at), coalesce(s.enabled, 1),
	EXISTS (SELECT 1 FROM reported WHERE host_id = h.id)
		AND NOT EXISTS (SELECT 1 FROM reported WHERE host_id = h.id AND module_id = '` + moduleID + `'),
	coalesce(r.rule_set, 0), coalesce(r.checked_at, ''), coalesce(r.attempt_at, ''), coalesce(r.attempt_code, ''), coalesce(r.attempt_text, '')
	FROM core_hosts h LEFT JOIN core_module_state s ON s.host_id = h.id AND s.module_id = '` + moduleID + `'
	LEFT JOIN baseline_reports r ON r.host_id = h.id`

// scanHost reads one row of hostQuery as it stands now. A check that failed
// is made again after a while, or as soon as the host is connected: once that
// time has passed, when the host was offline, and when the check is dated
// ahead of the clock. None is made on a host that is not checked any more.
func scanHost(row interface{ Scan(...any) error }, now time.Time) (host, error) {
	var h host
	var at, code, text string
	if err := row.Scan(&h.id, &h.name, &h.enrollment, &h.lastSeenAt, &h.joined, &h.on, &h.oldAgent, &h.ruleSet, &h.checkedAt, &at, &code, &text); err != nil {
		return host{}, err
	}
	if at == "" {
		return h, nil
	}
	h.failed = &report.Attempt{At: at, Reason: text}
	next := moment(at).Add(retryAfter)
	if _, no := notChecked[h.state()]; !no && code != string(errcode.HostOffline) && next.After(now) && !ahead(at, now) {
		h.failed.NextAt = stamp(next)
	}
	return h, nil
}

func loadHost(ctx context.Context, q querier, id string, now time.Time) (host, error) {
	h, err := scanHost(q.QueryRowContext(ctx, hostQuery+` WHERE h.id = ?`, id), now)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return host{}, errcode.New(errcode.NotFound, "no host "+id)
	case err != nil:
		return host{}, fmt.Errorf("baseline: read host %s: %w", id, err)
	}
	return h, nil
}

func loadHosts(ctx context.Context, q querier, now time.Time, order string) (out []host, err error) {
	if err = each(ctx, q, func(rows *sql.Rows) error {
		h, err := scanHost(rows, now)
		out = append(out, h)
		return err
	}, hostQuery+order); err != nil {
		return nil, fmt.Errorf("baseline: read the hosts: %w", err)
	}
	return out, nil
}

// state is the state of h's report. A host that is not checked any more, or
// not yet, says so whatever report it has.
func (h host) state() string {
	switch {
	case h.enrollment == core.HostRevoked:
		return report.StateRevoked
	case h.enrollment == core.HostPending:
		return report.StatePending
	case !h.on:
		return report.StateOff
	case h.oldAgent:
		return report.StateOldAgent
	case h.checkedAt != "":
		return report.StateChecked
	case h.failed != nil:
		return report.StateFailed
	}
	return report.StateNever
}

// nextAt is when the next daily check of h is due, "" for none.
func (h host) nextAt(now time.Time) string {
	if _, no := notChecked[h.state()]; no {
		return ""
	}
	return stamp(slot(h.id, now).AddDate(0, 0, 1))
}

// show is what the last check came to, as on's reader sees it. checkedAt is
// when it was made: what it did not see again is unconfirmed.
func (h *history) show(on rules.Host, checkedAt string) []report.Check {
	found := map[string][]finding{}
	for _, f := range h.findings {
		if f.goneAt == "" {
			found[f.check] = append(found[f.check], f)
		}
	}
	out := []report.Check{}
	for _, o := range h.outcomes {
		c, ok := o.Show(on)
		if !ok {
			continue
		}
		c.More = o.More
		slices.SortFunc(found[o.ID], worstFirst)
		for _, f := range found[o.ID] {
			g := rules.Finding{Object: f.object, Severity: f.severity, Fingerprint: f.fingerprint, Data: f.data}.Show(f.check, on)
			g.FirstSeen, g.SeenAt, g.Unconfirmed = f.firstSeen, f.seenAt, f.seenAt != checkedAt
			if a := h.acceptance(f.key); a != nil {
				shown := a.show()
				g.Acceptance = &shown
			}
			c.Findings = append(c.Findings, g)
		}
		out = append(out, c)
	}
	return out
}

func accepted(f report.Finding) bool { return f.Acceptance != nil && f.Acceptance.Ended == "" }

// total counts what checks came to, and picks the most severe open finding,
// the first of them. Of findings that are not listed only the number is known,
// so the title of their check stands for them.
func total(checks []report.Check) (counts report.Counts, worst *report.Worst) {
	open := map[string]int{}
	add := func(n int, w report.Worst) {
		if open[w.Severity] += n; n > 0 && (worst == nil || report.Rank(w.Severity) > report.Rank(worst.Severity)) {
			worst = &w
		}
	}
	for _, c := range checks {
		for _, f := range c.Findings {
			if accepted(f) {
				counts.Accepted++
			} else {
				add(1, report.Worst{Title: f.Title, Severity: f.Severity, Unconfirmed: f.Unconfirmed})
			}
		}
		more := cmp.Or(c.More, &report.Severities{})
		for _, severity := range []string{report.SeverityCritical, report.SeverityHigh, report.SeverityMedium, report.SeverityLow} {
			add(*more.Of(severity), report.Worst{Title: c.Title, Severity: severity, Unconfirmed: c.Outcome == report.OutcomeUnknown})
		}
		switch {
		case unsure(c.Outcome, c.Reason):
			counts.Unknown++
		case c.Outcome == report.OutcomePassed:
			counts.Passed++
		case c.Outcome == report.OutcomeNotApplicable:
			counts.NotApplicable++
		}
	}
	counts.Critical, counts.High = open[report.SeverityCritical], open[report.SeverityHigh]
	counts.Medium, counts.Low = open[report.SeverityMedium], open[report.SeverityLow]
	return counts, worst
}

// snapshot reads in one transaction, so that a check which ends meanwhile is
// seen as a whole or not at all.
func snapshot(ctx context.Context, env core.Env, read func(q querier) error) error {
	tx, err := env.DB.Read().BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("baseline: begin to read: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	return read(tx)
}

type reportList struct{}

// Read lists the hosts the caller may read, by name. Only the report of a
// host that is checked counts.
func (reportList) Read(ctx context.Context, env core.Env, _ NoInput) (report.List, error) {
	out := report.List{Hosts: []report.Row{}}
	access, now, checking := env.Principal.HostAccess(), env.Clock.Now(), checking()
	err := snapshot(ctx, env, func(q querier) error {
		hosts, err := loadHosts(ctx, q, now, ` ORDER BY h.name, h.id`)
		if err != nil {
			return err
		}
		histories, err := loadHistories(ctx, q, now, "")
		if err != nil {
			return err
		}
		for _, h := range hosts {
			if !access.Sees(h.id) {
				continue
			}
			row := report.Row{HostID: h.id, HostName: h.name, State: h.state(), Checking: checking[h.id], CheckedAt: h.checkedAt, LastSeenAt: h.lastSeenAt, Failed: h.failed}
			if row.State == report.StateChecked {
				row.Counts, row.Worst = total(histories[h.id].show(rules.Host{ID: h.id}, h.checkedAt))
			}
			out.Hosts = append(out.Hosts, row)
		}
		return nil
	})
	return out, err
}

type reportGet struct{}

// Read answers the report of one host.
func (reportGet) Read(ctx context.Context, env core.Env, in HostInput) (out report.Report, err error) {
	now, checking := env.Clock.Now(), checking()
	err = snapshot(ctx, env, func(q querier) error {
		h, err := loadHost(ctx, q, in.HostID, now)
		if err != nil {
			return err
		}
		history, err := loadHistory(ctx, q, h.id, now)
		if err != nil {
			return err
		}
		on := rules.Host{ID: h.id, Admin: env.Principal.HostAccess().On(h.id).Allows(core.ScopeAdmin)}
		if err := each(ctx, q, func(rows *sql.Rows) error {
			var id string
			err := rows.Scan(&id)
			on.Off = append(on.Off, id)
			return err
		}, `SELECT module_id FROM core_module_state WHERE host_id = ? AND enabled = 0`, h.id); err != nil {
			return fmt.Errorf("baseline: read which modules are off: %w", err)
		}
		out = report.Report{HostID: h.id, State: h.state(), Checking: checking[h.id], CheckedAt: h.checkedAt, NextAt: h.nextAt(now),
			RuleSet: h.ruleSet, Failed: h.failed, Checks: history.show(on, h.checkedAt)}
		out.Counts, _ = total(out.Checks)
		return nil
	})
	return out, err
}
