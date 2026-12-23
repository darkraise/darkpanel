package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
)

// checkTime is how long the reads of a check may take together.
const checkTime = 4 * time.Minute

var fail2banStatus = core.ActionRef{Name: "fail2ban.status.get", Version: 1}

// check makes one check of a host. When it fails as a whole, why says so in
// words for the report.
func (s *service) check(ctx context.Context, host string) (why string, err error) {
	why = "Darkpanel could not judge what the host answered. The controller's log says why."
	err = lifecycle.Protect(s.log, serviceName, "Check", func() error {
		began := s.clock.Now()
		a, err := s.look(ctx, host)
		if err != nil {
			why = rules.Reason(moduleID, err)
			return err
		}
		return s.record(ctx, host, a, began)
	})
	return why, err
}

// look makes the reads of a check, one after the other. Without the facts
// there is nothing to judge; any other read that fails costs the checks that
// need it.
func (s *service) look(ctx context.Context, host string) (rules.Answers, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTime)
	defer cancel()
	reader := core.Principal{Actor: "system:" + serviceName, Scope: core.ScopeRead, Source: "service"}
	admin := reader
	admin.Scope = core.ScopeAdmin
	resource := func(name string, limit time.Duration) (json.RawMessage, error) {
		ctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		return s.resources.Resource(ctx, reader, host, name)
	}
	read := func(p core.Principal, a core.ActionRef, input any, limit time.Duration) (json.RawMessage, error) {
		raw, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		return s.dispatch.Read(ctx, p, host, a, raw)
	}

	var a rules.Answers
	a.Exposure = rules.Answer[firewall.ExposureView](resource("firewall.exposure", 30*time.Second))
	bare := errcode.From(a.Exposure.Err).Code == errcode.ModuleUnavailable
	// Longer than the dispatcher waits for this read, which knows its budget.
	raw, err := read(admin, facts.Ref(), rules.Input(bare), 2*time.Minute)
	if err != nil {
		return a, err
	}
	if a.Facts, err = rules.DecodeFacts(raw); err != nil {
		return a, err
	}
	a.Updates = rules.Answer[rules.Updates](resource("system.updates", time.Minute))
	a.AutoUpdates = rules.Answer[rules.AutoUpdates](resource("system.autoupdates", 20*time.Second))
	a.Reboot = rules.Answer[rules.Reboot](resource("system.reboot", 30*time.Second))
	a.Fail2ban = rules.Answer[rules.Fail2ban](read(reader, fail2banStatus, struct{}{}, 20*time.Second))
	rules.Clean(&a)
	return a, nil
}

// record judges what a host answered, and stores the report with the message
// about what is new in it. A host that was deleted, revoked or turned off
// meanwhile gets neither.
func (s *service) record(ctx context.Context, hostID string, a rules.Answers, began time.Time) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		now := s.clock.Now().UTC().Truncate(time.Second)
		h, checked, err := stillChecked(ctx, tx, hostID, now)
		if err != nil || !checked {
			return err
		}
		past, err := loadHistory(ctx, tx, hostID, now)
		if err != nil {
			return err
		}
		rows := rules.Rows{UpdatesAt: moment(past.updatesAt)}
		if rows.Updates, err = loadUpdates(ctx, tx, hostID); err != nil {
			return err
		}
		for _, f := range past.findings {
			if f.goneAt == "" {
				rows.Findings = append(rows.Findings, rules.Known{Check: f.check, Object: f.object, Severity: f.severity, Value: f.data.Value, FirstSeen: moment(f.firstSeen)})
			}
		}
		j := rules.Judge(a, rows, moment(h.joined), now)
		tell := past.settle(j, h.checkedAt, now)
		if j.UpdatesRead {
			past.updatesAt = stamp(now)
			if err := saveUpdates(ctx, tx, hostID, j.Updates); err != nil {
				return err
			}
		}
		if err := past.save(ctx, tx, hostID); err != nil {
			return err
		}
		outcomes, err := json.Marshal(past.outcomes)
		if err != nil {
			return fmt.Errorf("baseline: encode the outcomes: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO baseline_reports (host_id, rule_set, checked_at, took_ms, outcomes_json, updates_at) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (host_id) DO UPDATE SET rule_set = excluded.rule_set, checked_at = excluded.checked_at, took_ms = excluded.took_ms,
			outcomes_json = excluded.outcomes_json, updates_at = excluded.updates_at, attempt_at = '', attempt_code = '', attempt_text = ''`,
			hostID, rules.RuleSet, stamp(now), s.clock.Now().Sub(began).Milliseconds(), string(outcomes), past.updatesAt); err != nil {
			return fmt.Errorf("baseline: store the report: %w", err)
		}
		if tell == (news{}) {
			return nil
		}
		e := core.NotifyEvent{Kind: core.NotifyBaselineFindings, HostID: hostID, DedupeKey: moduleID + ":" + hostID + ":" + stamp(now), Facts: tell.facts(h.checkedAt == "")}
		if tell.critical > 0 {
			e.Severity = core.SeverityCritical
		}
		return s.notifier.Emit(ctx, tx, e)
	})
}

// stillChecked reads a host, and reports whether it is one that is checked.
func stillChecked(ctx context.Context, tx *sql.Tx, hostID string, now time.Time) (h host, checked bool, err error) {
	h, err = loadHost(ctx, tx, hostID, now)
	if errcode.From(err).Code == errcode.NotFound {
		return h, false, nil
	}
	_, no := notChecked[h.state()]
	return h, err == nil && !no, err
}

// fail stores why a check failed as a whole. The report stays that of the
// check before.
func (s *service) fail(ctx context.Context, hostID, why string, cause error) {
	code := errcode.From(cause).Code
	if err := s.db.Write(ctx, func(tx *sql.Tx) error {
		now := s.clock.Now()
		if _, checked, err := stillChecked(ctx, tx, hostID, now); err != nil || !checked {
			return err
		}
		if code != errcode.HostOffline {
			s.log.Warn("baseline: check a host", "host", hostID, "error", cause)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO baseline_reports (host_id, attempt_at, attempt_code, attempt_text) VALUES (?, ?, ?, ?)
			ON CONFLICT (host_id) DO UPDATE SET attempt_at = excluded.attempt_at, attempt_code = excluded.attempt_code, attempt_text = excluded.attempt_text`,
			hostID, stamp(now), string(code), why)
		return err
	}); err != nil && ctx.Err() == nil {
		s.log.Warn("baseline: store that a check failed", "host", hostID, "error", err)
	}
}
