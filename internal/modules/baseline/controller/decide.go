package controller

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

// maxYears is how far ahead the last day of an acceptance may lie.
const maxYears = 5

// FindingInput names a finding.
type FindingInput struct {
	HostID string `json:"hostId" jsonschema:"minLength=1" jsonschema_description:"Id of the host."`
	Check  string `json:"check" jsonschema:"minLength=1" jsonschema_description:"The id of its check, such as ssh.password."`
	Object string `json:"object,omitempty" jsonschema_description:"What it is about, as the report names it, such as port:tcp/6379; left out for the host as a whole."`
}

// AcceptInput is the input of baseline.finding.accept. It repeats what the
// report shows of the finding, so that nobody accepts what they have not seen.
type AcceptInput struct {
	FindingInput
	Reason      string `json:"reason" jsonschema:"minLength=1,maxLength=500" jsonschema_description:"Why it is fine there. Everybody who may read the host can read it."`
	Until       string `json:"until,omitempty" jsonschema_description:"The last day it is accepted, such as 2027-01-31, in UTC: from tomorrow to five years ahead. Left out for no end."`
	Fingerprint string `json:"fingerprint" jsonschema:"minLength=1" jsonschema_description:"The finding's fingerprint in the report."`
	Severity    string `json:"severity" jsonschema:"enum=critical,enum=high,enum=medium,enum=low" jsonschema_description:"The finding's severity in the report."`
}

// Decision is the output of baseline.finding.accept and
// baseline.finding.reopen: the acceptance after the change, with all that
// accepting the finding again takes.
type Decision struct {
	HostID      string            `json:"hostId"`
	Check       string            `json:"check"`
	Object      string            `json:"object"`
	Fingerprint string            `json:"fingerprint"`
	Severity    string            `json:"severity" jsonschema:"enum=critical,enum=high,enum=medium,enum=low"`
	Acceptance  report.Acceptance `json:"acceptance"`
}

func (a *acceptance) decision(hostID string) Decision {
	return Decision{HostID: hostID, Check: a.check, Object: a.object, Fingerprint: a.fingerprint, Severity: a.severity, Acceptance: a.show()}
}

func invalid(path, message string) error {
	return &errcode.Error{Code: errcode.InvalidInput, Detail: message, Fields: []errcode.FieldError{{Path: path, Message: message}}}
}

// reasonOf is the reason as it is stored, on one line.
func reasonOf(typed string) (string, error) {
	text := strings.TrimSpace(strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(typed))
	switch {
	case text == "":
		return "", invalid("/reason", "the reason must not be empty")
	case strings.ContainsFunc(text, unicode.IsControl):
		return "", invalid("/reason", "the reason must not hold control characters")
	}
	return text, nil
}

func checkUntil(until string, now time.Time) error {
	if until == "" {
		return nil
	}
	if _, err := time.Parse(time.DateOnly, until); err != nil {
		return invalid("/until", "the last day must be a date such as 2027-01-31")
	}
	first, last := now.UTC().AddDate(0, 0, 1).Format(time.DateOnly), now.UTC().AddDate(maxYears, 0, 0).Format(time.DateOnly)
	if until < first || until > last {
		return invalid("/until", "the last day must be from "+first+" to "+last)
	}
	return nil
}

// subject is what a decision is about.
type subject struct {
	hostName string
	finding  *finding    // nil when the last report has none
	accepted *acceptance // the last one, nil for none
}

func loadSubject(ctx context.Context, q querier, in FindingInput, now time.Time) (subject, error) {
	h, err := loadHost(ctx, q, in.HostID, now)
	if err != nil {
		return subject{}, err
	}
	past, err := loadHistory(ctx, q, h.id, now)
	if err != nil {
		return subject{}, err
	}
	of := key{in.Check, in.Object}
	out := subject{hostName: h.name, accepted: past.acceptance(of)}
	if i := slices.IndexFunc(past.findings, func(f finding) bool { return f.key == of && f.goneAt == "" }); i >= 0 {
		out.finding = &past.findings[i]
	}
	return out, nil
}

// hash stands for what a decision rests on. A check that finds the same again
// changes nothing of it.
func (s subject) hash() string {
	var parts []string
	if f := s.finding; f != nil {
		parts = append(parts, f.fingerprint, f.severity)
	}
	if a := s.accepted; a != nil {
		parts = append(parts, a.at, a.reason, a.until, a.ended)
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%q", parts))
	return hex.EncodeToString(sum[:])
}

func (s subject) line(op, title, severity string) core.DiffLine {
	return core.DiffLine{Op: op, Text: `Accept "` + title + `" on ` + s.hostName + ` (` + severity + `)`}
}

func untilText(until string) string {
	day, err := time.Parse(time.DateOnly, until)
	if err != nil {
		return "without an end date"
	}
	return "until the end of " + longDay(day) + " (UTC)"
}

func longDay(t time.Time) string { return t.UTC().Format("2 January 2006") }

type accept struct{}

// weigh holds the input against the finding as it stands now, and returns it
// with the acceptance to store.
func (in AcceptInput) weigh(ctx context.Context, q querier, now time.Time) (subject, *acceptance, error) {
	reason, err := reasonOf(in.Reason)
	if err != nil {
		return subject{}, nil, err
	}
	if err := checkUntil(in.Until, now); err != nil {
		return subject{}, nil, err
	}
	s, err := loadSubject(ctx, q, in.FindingInput, now)
	switch f := s.finding; {
	case err != nil:
		return subject{}, nil, err
	case f == nil:
		return subject{}, nil, errcode.New(errcode.NotFound, "No open finding "+in.Check+" on "+s.hostName)
	case f.fingerprint != in.Fingerprint || report.Rank(f.severity) > report.Rank(in.Severity):
		return subject{}, nil, errcode.New(errcode.BaselineFindingChanged, "The finding has changed since you opened it. Look at it again before you accept it.")
	}
	return s, &acceptance{key: s.finding.key, fingerprint: in.Fingerprint, severity: s.finding.severity, value: s.finding.data.Value,
		reason: reason, until: in.Until, at: stamp(now), seenAt: s.finding.seenAt}, nil
}

func (accept) Plan(ctx context.Context, env core.Env, in AcceptInput) (core.PlanOutcome, error) {
	now := env.Clock.Now()
	s, next, err := in.weigh(ctx, env.DB.Read(), now)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{s.line("+", s.finding.data.Title, s.finding.severity), {Op: " ", Text: "value: " + next.value}}
	// Where the finding is accepted already, what changes shows both ways.
	change := func(text func(*acceptance) string) {
		op := " "
		if s.accepted.holds() && text(s.accepted) != text(next) {
			diff = append(diff, core.DiffLine{Op: "-", Text: text(s.accepted)})
			op = "+"
		}
		diff = append(diff, core.DiffLine{Op: op, Text: text(next)})
	}
	change(func(a *acceptance) string { return untilText(a.until) })
	diff = append(diff, core.DiffLine{Op: " ", Text: "ends earlier when this changes or becomes more severe"})
	if r := s.finding.data.Rises; r != nil {
		then := *next
		if then.expire(moment(r.At)); then.holds() {
			diff = append(diff, core.DiffLine{Op: " ", Text: "becomes " + r.Severity + " on " + longDay(moment(r.At)) + ", which ends it"})
		}
	}
	change(func(a *acceptance) string { return "reason: " + a.reason })
	return core.PlanOutcome{Diff: diff, Guards: []core.Guard{}, StateHash: s.hash()}, nil
}

// Apply looks at the finding again, because a check does not take the lock
// and may have stored another value since the plan.
func (accept) Apply(ctx context.Context, env core.Env, in AcceptInput) (Decision, error) {
	var out Decision
	err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, next, err := in.weigh(ctx, tx, env.Clock.Now())
		if err != nil {
			return core.Definite(err)
		}
		next.actor = env.Principal.Actor
		if err := tx.QueryRowContext(ctx, `SELECT username FROM core_users WHERE id = ?`, env.Principal.UserID).Scan(&next.by); err != nil {
			return fmt.Errorf("baseline: read who accepts a finding: %w", err)
		}
		out = next.decision(in.HostID)
		return next.save(ctx, tx, in.HostID)
	})
	return out, err
}

// Verify leaves out whether the acceptance holds: after a restart that cut
// the change off, a check may have ended it already. The severity is the one
// that the finding had, which the input only limits.
func (accept) Verify(ctx context.Context, env core.Env, in AcceptInput, _ Decision) error {
	s, err := loadSubject(ctx, env.DB.Read(), in.FindingInput, env.Clock.Now())
	if err != nil {
		return err
	}
	reason, err := reasonOf(in.Reason)
	if err != nil {
		return err
	}
	if a := s.accepted; a == nil || a.fingerprint != in.Fingerprint || report.Rank(a.severity) > report.Rank(in.Severity) || a.reason != reason || a.until != in.Until {
		return fmt.Errorf("baseline: the finding %s of host %s was not accepted as the change says", in.Check, in.HostID)
	}
	return nil
}

type reopen struct{}

func (in FindingInput) withdraw(ctx context.Context, q querier, now time.Time) (subject, error) {
	s, err := loadSubject(ctx, q, in, now)
	if err == nil && !s.accepted.holds() {
		err = errcode.New(errcode.NotFound, "No accepted finding "+in.Check+" on "+s.hostName)
	}
	return s, err
}

func (reopen) Plan(ctx context.Context, env core.Env, in FindingInput) (core.PlanOutcome, error) {
	s, err := in.withdraw(ctx, env.DB.Read(), env.Clock.Now())
	if err != nil {
		return core.PlanOutcome{}, err
	}
	a := s.accepted
	title := strings.TrimSuffix(a.check+", "+a.object, ", ")
	if s.finding != nil { // else it is gone, and would be accepted when it returns
		title = s.finding.data.Title
	}
	return core.PlanOutcome{Diff: []core.DiffLine{s.line("-", title, a.severity), {Op: " ", Text: "value: " + a.value},
		{Op: " ", Text: untilText(a.until)}, {Op: " ", Text: "reason: " + a.reason}}, Guards: []core.Guard{}, StateHash: s.hash()}, nil
}

func (reopen) Apply(ctx context.Context, env core.Env, in FindingInput) (Decision, error) {
	var out Decision
	err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		now := env.Clock.Now()
		s, err := in.withdraw(ctx, tx, now)
		if err != nil {
			return core.Definite(err)
		}
		s.accepted.end(report.EndedWithdrawn, stamp(now))
		out = s.accepted.decision(in.HostID)
		return s.accepted.save(ctx, tx, in.HostID)
	})
	return out, err
}

func (reopen) Verify(ctx context.Context, env core.Env, in FindingInput, _ Decision) error {
	s, err := loadSubject(ctx, env.DB.Read(), in, env.Clock.Now())
	if err == nil && s.accepted.holds() {
		err = fmt.Errorf("baseline: the finding %s of host %s is still accepted", in.Check, in.HostID)
	}
	return err
}
