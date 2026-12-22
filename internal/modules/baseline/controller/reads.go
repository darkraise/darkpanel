package controller

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

const (
	// timeFormat is how the module stores and answers times.
	timeFormat = "2006-01-02T15:04:05Z"
	// retryAfter is how long a host is left alone after a check that failed
	// as a whole while the host was connected.
	retryAfter = time.Hour
)

// host is a host with its last check, as the reads see it.
type host struct {
	id, name, enrollment, lastSeenAt string
	on                               bool // nobody turned the module off there
	oldAgent                         bool // its agent reports modules, but not this one
	ruleSet                          int
	checkedAt                        string
	failed                           *report.Attempt // the last check when it failed as a whole
}

// hostQuery reads hosts; the stored time of the last contact has a fixed
// width, so its first 19 characters are the whole seconds. A module that the
// host's agent does not report has a row all the same when somebody turned it
// off, or when an earlier agent reported it; the row's reason tells.
const hostQuery = `WITH reported AS (SELECT host_id, module_id FROM core_module_state WHERE reason IS NOT '` + coreactions.ReasonNotReported + `')
	SELECT h.id, h.name, h.state, coalesce(substr(h.last_seen_at, 1, 19) || 'Z', ''), coalesce(s.enabled, 1),
	EXISTS (SELECT 1 FROM reported WHERE host_id = h.id)
		AND NOT EXISTS (SELECT 1 FROM reported WHERE host_id = h.id AND module_id = '` + moduleID + `'),
	coalesce(r.rule_set, 0), coalesce(r.checked_at, ''), coalesce(r.attempt_at, ''), coalesce(r.attempt_code, ''), coalesce(r.attempt_text, '')
	FROM core_hosts h LEFT JOIN core_module_state s ON s.host_id = h.id AND s.module_id = '` + moduleID + `'
	LEFT JOIN baseline_reports r ON r.host_id = h.id`

// scanHost reads one row of hostQuery. A check that found the host offline
// is made again as soon as the host is connected, any other after a while,
// and none on a host that is not checked any more.
func scanHost(row interface{ Scan(...any) error }) (host, error) {
	var h host
	var at, code, text string
	if err := row.Scan(&h.id, &h.name, &h.enrollment, &h.lastSeenAt, &h.on, &h.oldAgent, &h.ruleSet, &h.checkedAt, &at, &code, &text); err != nil {
		return host{}, err
	}
	if at == "" {
		return h, nil
	}
	h.failed = &report.Attempt{At: at, Reason: text}
	if _, ok := notChecked[h.state()]; ok || code == string(errcode.HostOffline) {
		return h, nil
	}
	t, err := time.Parse(timeFormat, at)
	if err != nil {
		return host{}, fmt.Errorf("the time of a check: %w", err)
	}
	h.failed.NextAt = t.Add(retryAfter).Format(timeFormat)
	return h, nil
}

func loadHost(ctx context.Context, db *sql.DB, id string) (host, error) {
	h, err := scanHost(db.QueryRowContext(ctx, hostQuery+` WHERE h.id = ?`, id))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return host{}, errcode.New(errcode.NotFound, "no host "+id)
	case err != nil:
		return host{}, fmt.Errorf("baseline: read host %s: %w", id, err)
	}
	return h, nil
}

// state is the state of h's report. A host that is not checked any more, or
// not yet, says so whatever report it has.
func (h host) state() string {
	switch {
	case h.enrollment == "revoked":
		return report.StateRevoked
	case h.enrollment == "pending":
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

type reportList struct{}

// Read lists the hosts the caller may read, by name.
func (reportList) Read(ctx context.Context, env core.Env, _ NoInput) (report.List, error) {
	rows, err := env.DB.Read().QueryContext(ctx, hostQuery+` ORDER BY h.name, h.id`)
	if err != nil {
		return report.List{}, fmt.Errorf("baseline: read the hosts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	access := env.Principal.HostAccess()
	out := report.List{Hosts: []report.Row{}}
	for rows.Next() {
		h, err := scanHost(rows)
		if err != nil {
			return report.List{}, fmt.Errorf("baseline: read the hosts: %w", err)
		}
		if access.Sees(h.id) {
			out.Hosts = append(out.Hosts, report.Row{HostID: h.id, HostName: h.name, State: h.state(), CheckedAt: h.checkedAt,
				LastSeenAt: h.lastSeenAt, Failed: h.failed})
		}
	}
	if err := rows.Err(); err != nil {
		return report.List{}, fmt.Errorf("baseline: read the hosts: %w", err)
	}
	return out, nil
}

type reportGet struct{}

// Read answers the report of one host.
func (reportGet) Read(ctx context.Context, env core.Env, in HostInput) (report.Report, error) {
	h, err := loadHost(ctx, env.DB.Read(), in.HostID)
	if err != nil {
		return report.Report{}, err
	}
	return report.Report{HostID: h.id, State: h.state(), CheckedAt: h.checkedAt, RuleSet: h.ruleSet, Failed: h.failed,
		Checks: []report.Check{}}, nil
}
