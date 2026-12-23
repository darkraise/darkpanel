package controller

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
)

// timeFormat is how the module stores and answers times. They compare as
// text.
const timeFormat = "2006-01-02T15:04:05Z"

func stamp(t time.Time) string { return t.UTC().Format(timeFormat) }

// moment is a stored time, also one of the core with a fraction of a second,
// and zero for an unset one.
func moment(text string) time.Time {
	t, _ := time.Parse(timeFormat, text)
	return t
}

// querier is the reader pool or a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// each hands every row of a query to scan.
func each(ctx context.Context, q querier, scan func(rows *sql.Rows) error, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// key names a finding of a host.
type key struct{ check, object string }

// finding is a row of baseline_findings.
type finding struct {
	key
	severity, fingerprint string
	data                  rules.Data
	firstSeen, seenAt     string
	highAt, criticalAt    string // the last checks at which it was at least that severe
	goneAt                string // since when it is gone and only remembered, "" while it stands
}

// worstFirst is the order in which a report lists the findings of a check.
func worstFirst(a, b finding) int {
	return cmp.Or(report.Rank(b.severity)-report.Rank(a.severity), cmp.Compare(a.object, b.object))
}

// outcome is what a check came to, as it is stored: without its findings, and
// with what the next check has to know.
type outcome struct {
	rules.Outcome
	More    *report.Severities `json:"more,omitempty"`    // the findings beyond those stored
	Counted string             `json:"counted,omitempty"` // the last check that counted them
	Rules   int                `json:"rules"`             // the rule set by which it was last made
}

// acceptance is a row of baseline_acceptances.
type acceptance struct {
	key
	fingerprint, severity, value string // of the finding when it was accepted
	reason, until                string
	by, actor, at                string
	seenAt                       string // when a check last saw the finding, up to the one that told the end
	ended, endedAt               string
	told                         bool // the end was
}

// holds reports whether there is an acceptance and it has not ended.
func (a *acceptance) holds() bool { return a != nil && a.ended == "" }

func (a *acceptance) end(why, at string) { a.ended, a.endedAt = why, at }

// expire ends an acceptance whose last day has passed.
func (a *acceptance) expire(now time.Time) {
	day, err := time.Parse(time.DateOnly, a.until)
	if over := day.AddDate(0, 0, 1); a.holds() && err == nil && !now.Before(over) {
		a.end(report.EndedExpired, stamp(over))
	}
}

func (a *acceptance) show() report.Acceptance {
	return report.Acceptance{Reason: a.reason, Value: a.value, Until: a.until, By: a.by, At: a.at, Ended: a.ended, EndedAt: a.endedAt}
}

// history is what the checks of a host left.
type history struct {
	outcomes  []outcome     // of the last one
	updatesAt string        // when the waiting updates were last read
	findings  []finding     // also those that are gone and remembered
	accepted  []*acceptance // also those that ended
}

// acceptance is the one of a finding, nil without one.
func (h *history) acceptance(of key) *acceptance {
	for _, a := range h.accepted {
		if a.key == of {
			return a
		}
	}
	return nil
}

// loadHistory reads what the checks of a host left, as it stands now.
func loadHistory(ctx context.Context, q querier, hostID string, now time.Time) (*history, error) {
	all, err := loadHistories(ctx, q, now, ` WHERE host_id = ?`, hostID)
	return cmp.Or(all[hostID], &history{}), err
}

// loadHistories is loadHistory for the hosts that where selects.
func loadHistories(ctx context.Context, q querier, now time.Time, where string, args ...any) (map[string]*history, error) {
	out := map[string]*history{}
	of := func(hostID string) *history {
		if out[hostID] == nil {
			out[hostID] = &history{}
		}
		return out[hostID]
	}
	err := each(ctx, q, func(rows *sql.Rows) error {
		var id, outcomes, updatesAt string
		if err := rows.Scan(&id, &outcomes, &updatesAt); err != nil {
			return err
		}
		h := of(id)
		h.updatesAt = updatesAt
		return json.Unmarshal([]byte(outcomes), &h.outcomes)
	}, `SELECT host_id, outcomes_json, updates_at FROM baseline_reports`+where, args...)
	if err == nil {
		err = each(ctx, q, func(rows *sql.Rows) error {
			var id, data string
			var f finding
			if err := rows.Scan(&id, &f.check, &f.object, &f.severity, &f.fingerprint, &data, &f.firstSeen, &f.seenAt, &f.highAt, &f.criticalAt, &f.goneAt); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(data), &f.data); err != nil {
				return err
			}
			h := of(id)
			h.findings = append(h.findings, f)
			return nil
		}, `SELECT host_id, check_id, object, severity, fingerprint, data_json, first_seen, seen_at, high_at, critical_at, gone_at
			FROM baseline_findings`+where, args...)
	}
	if err == nil {
		err = each(ctx, q, func(rows *sql.Rows) error {
			var id string
			var a acceptance
			if err := rows.Scan(&id, &a.check, &a.object, &a.fingerprint, &a.severity, &a.value, &a.reason, &a.until, &a.by, &a.actor, &a.at,
				&a.seenAt, &a.endedAt, &a.ended, &a.told); err != nil {
				return err
			}
			a.expire(now)
			h := of(id)
			h.accepted = append(h.accepted, &a)
			return nil
		}, `SELECT host_id, check_id, object, fingerprint, severity, value, reason, until, by_user, by_actor, at, seen_at, ended_at, ended_reason, end_told
			FROM baseline_acceptances`+where, args...)
	}
	if err != nil {
		return nil, fmt.Errorf("baseline: read what the checks left: %w", err)
	}
	return out, nil
}

// save puts the findings and the acceptances of h in place of those stored.
func (h *history) save(ctx context.Context, tx *sql.Tx, hostID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM baseline_findings WHERE host_id = ?`, hostID); err != nil {
		return fmt.Errorf("baseline: delete the findings: %w", err)
	}
	for _, f := range h.findings {
		data, err := json.Marshal(f.data)
		if err != nil {
			return fmt.Errorf("baseline: encode a finding: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO baseline_findings
			(host_id, check_id, object, severity, fingerprint, data_json, first_seen, seen_at, high_at, critical_at, gone_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			hostID, f.check, f.object, f.severity, f.fingerprint, string(data), f.firstSeen, f.seenAt, f.highAt, f.criticalAt, f.goneAt); err != nil {
			return fmt.Errorf("baseline: store a finding: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM baseline_acceptances WHERE host_id = ?`, hostID); err != nil {
		return fmt.Errorf("baseline: delete the acceptances: %w", err)
	}
	for _, a := range h.accepted {
		if err := a.save(ctx, tx, hostID); err != nil {
			return err
		}
	}
	return nil
}

// save stores a, in place of an earlier acceptance of the finding.
func (a *acceptance) save(ctx context.Context, tx *sql.Tx, hostID string) error {
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO baseline_acceptances
		(host_id, check_id, object, fingerprint, severity, value, reason, until, by_user, by_actor, at, seen_at, ended_at, ended_reason, end_told)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		hostID, a.check, a.object, a.fingerprint, a.severity, a.value, a.reason, a.until, a.by, a.actor, a.at, a.seenAt, a.endedAt, a.ended, a.told); err != nil {
		return fmt.Errorf("baseline: store an acceptance: %w", err)
	}
	return nil
}

// loadUpdates reads since when the updates of a host wait.
func loadUpdates(ctx context.Context, q querier, hostID string) (out []rules.Update, err error) {
	if err = each(ctx, q, func(rows *sql.Rows) error {
		var u rules.Update
		var since string
		if err := rows.Scan(&u.Package, &u.Installed, &since, &u.Assumed); err != nil {
			return err
		}
		u.FirstSeen = moment(since)
		out = append(out, u)
		return nil
	}, `SELECT package, installed, first_seen, assumed FROM baseline_updates WHERE host_id = ?`, hostID); err != nil {
		return nil, fmt.Errorf("baseline: read the waiting updates: %w", err)
	}
	return out, nil
}

// saveUpdates puts the updates that wait on a host in place of those stored.
func saveUpdates(ctx context.Context, tx *sql.Tx, hostID string, updates []rules.Update) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM baseline_updates WHERE host_id = ?`, hostID); err != nil {
		return fmt.Errorf("baseline: delete the waiting updates: %w", err)
	}
	for _, u := range updates {
		if _, err := tx.ExecContext(ctx, `INSERT INTO baseline_updates (host_id, package, installed, first_seen, assumed) VALUES (?, ?, ?, ?, ?)`,
			hostID, u.Package, u.Installed, stamp(u.FirstSeen), u.Assumed); err != nil {
			return fmt.Errorf("baseline: store a waiting update: %w", err)
		}
	}
	return nil
}
