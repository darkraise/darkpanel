// Package controller is the controller's half of the monitors module: what an admin defines, what is known of each
// monitor, and the actions and reads over both.
package controller

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

const moduleID = "monitors"

const (
	defaultInterval  = 60 // seconds
	defaultTimeout   = 10 // seconds
	defaultDownAfter = 3
	defaultUpAfter   = 2

	minInterval  = 30   // seconds, which is also the longest timeout
	maxInterval  = 3600 // seconds
	maxDownAfter = 10
	maxUpAfter   = 5
	maxCertDays  = 90

	maxMonitors = 500
	maxAtPlace  = 200
)

var namePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9 ._-]{0,63}$`)

// Definition is what an admin sets of a monitor. A setting that is left out has its default.
type Definition struct {
	Name            string `json:"name" jsonschema_description:"1 to 64 letters, digits, spaces, dots, underscores or hyphens, starting with a letter or digit; unique without regard to case."`
	Kind            string `json:"kind" jsonschema:"enum=http,enum=tcp,enum=tls,enum=ping" jsonschema_description:"http watches a website, tcp a port, tls a certificate, ping a machine. A monitor keeps its kind."`
	Target          string `json:"target" jsonschema_description:"http: an http or https URL without a user name and without a fragment. tcp and tls: host:port. ping: a host. A host is a name or an IP address; link-local, multicast and cloud metadata addresses are refused. At most 2048 printable ASCII characters. The change record keeps it, so name no address that holds a token."`
	ServerName      string `json:"serverName,omitempty" jsonschema_description:"tls: the name to ask for and to verify, when it is not the target's host."`
	ExpectStatus    string `json:"expectStatus,omitempty" jsonschema_description:"http: the accepted codes and ranges, at most 10, such as 200-299,401; 200-299 when left out."`
	ExpectText      string `json:"expectText,omitempty" jsonschema_description:"http: a text of at most 200 bytes that the first 1 MiB of the answer must hold."`
	NoRedirects     bool   `json:"noRedirects,omitempty" jsonschema_description:"http: take a redirect as the answer instead of following it."`
	AcceptUntrusted bool   `json:"acceptUntrusted,omitempty" jsonschema_description:"http and tls: accept a certificate that is not valid, such as a self-signed one. Anybody in between could then answer for the target; the end of the certificate is still watched."`
	IntervalSeconds int    `json:"intervalSeconds,omitempty" jsonschema_description:"How often it is checked: 30 to 3600; 60 when left out."`
	TimeoutSeconds  int    `json:"timeoutSeconds,omitempty" jsonschema_description:"1 to 30, and shorter than the interval; 10 when left out."`
	DownAfter       int    `json:"downAfter,omitempty" jsonschema_description:"How many failed checks in a row make it down: 1 to 10; 3 when left out."`
	UpAfter         int    `json:"upAfter,omitempty" jsonschema_description:"How many passed checks in a row make it up again: 1 to 5; 2 when left out."`
	CertDays        int    `json:"certDays,omitempty" jsonschema_description:"http and tls: how many days before the end of the certificate the warning comes: 1 to 90; when left out, 15 % of the certificate's lifetime, but 21 days at most."`
	Severity        string `json:"severity,omitempty" jsonschema:"enum=warning,enum=critical" jsonschema_description:"Of its alerts; critical when left out."`
	HostID          string `json:"hostId,omitempty" jsonschema_description:"The host it belongs to, whose members see it and whose groups' channels get its alerts; none when left out."`
	PlaceID         string `json:"placeId,omitempty" jsonschema_description:"The host that checks it: an enrolled one with the monitors module on; the controller's own when left out."`
}

// measured is the part of d that the host which checks gets to see.
func (d Definition) measured() check.Check {
	return check.Check{Kind: d.Kind, Target: d.Target, ServerName: d.ServerName, ExpectStatus: d.ExpectStatus, ExpectText: d.ExpectText,
		NoRedirects: d.NoRedirects, AcceptUntrusted: d.AcceptUntrusted, TimeoutSeconds: d.TimeoutSeconds}
}

// leastSeverity is the severity of the mildest alert about d. The first one about the end of a certificate is always a
// warning, and so is the one about a certificate that came without its intermediate.
func (d Definition) leastSeverity() string {
	scheme, _, _ := strings.Cut(d.Target, "://")
	if d.Kind == check.KindTLS || d.Kind == check.KindHTTP && strings.EqualFold(scheme, "https") {
		return core.SeverityWarning
	}
	return d.Severity
}

// withDefaults is d with the default of each setting it leaves out, except the days of the certificate warning, which
// depend on the certificate, and the host that checks.
func (d Definition) withDefaults() Definition {
	d.IntervalSeconds = cmp.Or(d.IntervalSeconds, defaultInterval)
	d.TimeoutSeconds = cmp.Or(d.TimeoutSeconds, defaultTimeout)
	d.DownAfter = cmp.Or(d.DownAfter, defaultDownAfter)
	d.UpAfter = cmp.Or(d.UpAfter, defaultUpAfter)
	d.Severity = cmp.Or(d.Severity, core.SeverityCritical)
	if s, err := check.ParseStatus(d.ExpectStatus); err == nil && d.Kind == check.KindHTTP {
		d.ExpectStatus = s.String()
	}
	return d
}

// invalid names each setting of d that no monitor can have.
func (d Definition) invalid() []errcode.FieldError {
	errs := d.measured().Errors()
	require := func(ok bool, path, rule string) {
		if !ok {
			errs = append(errs, errcode.FieldError{Path: path, Message: rule})
		}
	}
	require(namePattern.MatchString(d.Name), "/name",
		"1 to 64 letters from A to Z, digits, spaces, dots, underscores or hyphens, starting with a letter or digit")
	require(d.IntervalSeconds >= minInterval && d.IntervalSeconds <= maxInterval, "/intervalSeconds",
		fmt.Sprintf("%d to %d", minInterval, maxInterval))
	// A timeout above the shortest interval is refused above, so the two can only be equal.
	require(d.TimeoutSeconds != minInterval || d.IntervalSeconds != minInterval, "/timeoutSeconds",
		fmt.Sprintf("1 to %d, and shorter than the interval", minInterval))
	require(d.DownAfter >= 1 && d.DownAfter <= maxDownAfter, "/downAfter", fmt.Sprintf("1 to %d", maxDownAfter))
	require(d.UpAfter >= 1 && d.UpAfter <= maxUpAfter, "/upAfter", fmt.Sprintf("1 to %d", maxUpAfter))
	if d.CertDays != 0 && (d.Kind == check.KindTCP || d.Kind == check.KindPing) {
		require(false, "/certDays", "is only for websites and certificates")
	} else {
		require(d.CertDays >= 0 && d.CertDays <= maxCertDays, "/certDays", fmt.Sprintf("1 to %d", maxCertDays))
	}
	return errs
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func refusal(errs []errcode.FieldError) error {
	return &errcode.Error{Code: errcode.InvalidInput, Detail: "the input is invalid", Fields: errs}
}

// terms are a definition that a monitor can have, with the names of its hosts.
type terms struct {
	Definition
	host, place string
}

const noHost = "there is no such host"

// resolve fills in what d leaves out and checks it as the new definition of m, which has no id when it is a new monitor.
func resolve(ctx context.Context, q querier, m monitor, d Definition) (terms, []errcode.FieldError, error) {
	t := terms{Definition: d.withDefaults()}
	errs := t.invalid()
	refuse := func(path, message string) { errs = append(errs, errcode.FieldError{Path: path, Message: message}) }
	if m.id != "" && m.Kind != d.Kind {
		refuse("/kind", "a monitor keeps its kind; add a new one")
	}
	taken, err := nameTaken(ctx, q, m.id, d.Name)
	if err != nil {
		return t, nil, err
	}
	if taken {
		refuse("/name", "another monitor has this name")
	}
	if d.HostID != "" {
		if t.host, err = hostName(ctx, q, d.HostID); err != nil {
			return t, nil, err
		}
		if t.host == "" {
			refuse("/hostId", noHost)
		}
	}
	p, err := findPlace(ctx, q, d.PlaceID)
	if err != nil {
		return t, nil, err
	}
	if why := p.refusal(); why != "" {
		refuse("/placeId", why)
	}
	t.PlaceID, t.place = p.id, p.name
	return t, errs, nil
}

// admit is resolve with the refusals as its error, that of a limit among them.
func admit(ctx context.Context, q querier, m monitor, d Definition) (terms, error) {
	t, errs, err := resolve(ctx, q, m, d)
	if err != nil {
		return t, err
	}
	if len(errs) > 0 {
		return t, refusal(errs)
	}
	return t, room(ctx, q, m.id, t.PlaceID, t.place, 1)
}

func nameTaken(ctx context.Context, q querier, id, name string) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM monitors_monitors WHERE name = ? AND id <> ?`, name, id).Scan(&n); err != nil {
		return false, fmt.Errorf("monitors: look for the name: %w", err)
	}
	return n > 0, nil
}

// hostName is the name of host id, or "" when there is none.
func hostName(ctx context.Context, q querier, id string) (name string, err error) {
	err = q.QueryRowContext(ctx, `SELECT name FROM core_hosts WHERE id = ?`, id).Scan(&name)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("monitors: read host %s: %w", id, err)
	}
	return name, nil
}

// place is a host that checks, or is to: what tells whether it can.
type place struct {
	id, name string
	state    string
	version  string       // of its agent, "" before that connected for the first time
	enabled  sql.NullBool // whether the module is on; NULL when its agent never reported the module
}

// places reads the hosts that a condition on h selects.
func places(ctx context.Context, q querier, condition string, args ...any) ([]place, error) {
	rows, err := q.QueryContext(ctx, `SELECT h.id, h.name, h.state, coalesce(h.agent_version, ''), s.enabled FROM core_hosts h
		LEFT JOIN core_module_state s ON s.host_id = h.id AND s.module_id = ? WHERE `+condition, append([]any{moduleID}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("monitors: read the hosts that check: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []place
	for rows.Next() {
		var p place
		if err := rows.Scan(&p.id, &p.name, &p.state, &p.version, &p.enabled); err != nil {
			return nil, fmt.Errorf("monitors: read the hosts that check: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// findPlace looks up host id, "" for the controller's own. It answers an empty place when there is none.
func findPlace(ctx context.Context, q querier, id string) (place, error) {
	list, err := places(ctx, q, "h.id = ? OR ? = '' AND h.is_local = 1", id, id)
	if err != nil || len(list) == 0 {
		return place{}, err
	}
	return list[0], nil
}

// refusal is why p cannot be chosen, "" when it can. A host that is offline can.
func (p place) refusal() string {
	words := check.Words{Place: p.name}
	switch {
	case p.id == "":
		return noHost
	case p.state == core.HostRevoked:
		return check.Sentence(check.PlaceRevoked, words)
	case p.state != core.HostEnrolled:
		return p.name + " is not enrolled yet"
	case !p.enabled.Valid && p.version == "": // the first connection brings a row of each module the agent knows
		return p.name + " has not connected yet"
	case !p.enabled.Valid:
		return "the agent of " + p.name + " does not know the monitors module; update it"
	case !p.enabled.Bool:
		return check.Sentence(check.ModuleOff, words)
	}
	return ""
}

// room refuses n more monitors at a place when the limits do not leave that many. Monitor id, "" for none, does not
// count, so an edit that moves a monitor asks for one.
func room(ctx context.Context, q querier, id, placeID, placeName string, n int) error {
	var fleet, here int
	if err := q.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(place_id = ?), 0) FROM monitors_monitors WHERE id <> ?`,
		placeID, id).Scan(&fleet, &here); err != nil {
		return fmt.Errorf("monitors: count the monitors: %w", err)
	}
	limit := func(detail string, args ...any) error {
		return errcode.New(errcode.MonitorsLimit, fmt.Sprintf(detail, args...))
	}
	switch {
	case fleet >= maxMonitors:
		return limit("the fleet has %d monitors, the most Darkpanel keeps", fleet)
	case fleet+n > maxMonitors:
		return limit("the fleet has %d monitors, and Darkpanel keeps %d at most; add up to %d", fleet, maxMonitors, maxMonitors-fleet)
	case here >= maxAtPlace:
		return limit("%s checks %d monitors already, the most for one host; choose another host to check from", placeName, here)
	case here+n > maxAtPlace:
		return limit("%s checks %d monitors already, and one host checks %d at most; add up to %d, or choose another host to check from",
			placeName, here, maxAtPlace, maxAtPlace-here)
	}
	return nil
}

// describe says all of t in one line of a plan.
func (t terms) describe() string {
	var b strings.Builder
	add := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }
	what := map[string]string{check.KindHTTP: "website", check.KindTCP: "port", check.KindTLS: "certificate", check.KindPing: "ping"}
	add("monitor %s: %s %s every %d s from %s, timeout %d s", t.Name, what[t.Kind], t.Target, t.IntervalSeconds,
		cmp.Or(t.place, "no host"), t.TimeoutSeconds)
	if t.ServerName != "" {
		add(", asks for the name %s", t.ServerName)
	}
	if t.Kind == check.KindHTTP {
		add(", expects the status %s", t.ExpectStatus)
	}
	if t.ExpectText != "" {
		add(", expects the text %q", t.ExpectText)
	}
	if t.NoRedirects {
		add(", follows no redirects")
	}
	if t.AcceptUntrusted {
		add(", accepts a certificate that is not trusted")
	}
	add("; down after %d failed, up after %d passed checks", t.DownAfter, t.UpAfter)
	if t.CertDays > 0 {
		add("; warns %s before its certificate ends", count(t.CertDays, "day"))
	}
	add("; %s; belongs to %s", t.Severity, cmp.Or(t.host, "no host"))
	return b.String()
}

// count is "1 day" or "2 days".
func count(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return fmt.Sprintf("%d %s", n, noun)
}

// monitor is a stored monitor.
type monitor struct {
	n  int64
	id string
	Definition
	rev                   int
	pausedAt, pausedUntil int64 // 0: not paused; paused until somebody resumes it
	createdAt             int64
}

const monitorColumns = `m.n, m.id, m.name, m.kind, m.target, m.server_name, m.expect_status, m.expect_text, m.no_redirects,
	m.accept_untrusted, m.interval_s, m.timeout_s, m.down_after, m.up_after, m.cert_days, m.severity, coalesce(m.host_id, ''),
	coalesce(m.place_id, ''), m.rev, coalesce(m.paused_at, 0), coalesce(m.paused_until, 0), m.created_at`

// fields are where a row of monitorColumns goes.
func (m *monitor) fields() []any {
	return []any{&m.n, &m.id, &m.Name, &m.Kind, &m.Target, &m.ServerName, &m.ExpectStatus, &m.ExpectText, &m.NoRedirects,
		&m.AcceptUntrusted, &m.IntervalSeconds, &m.TimeoutSeconds, &m.DownAfter, &m.UpAfter, &m.CertDays, &m.Severity, &m.HostID,
		&m.PlaceID, &m.rev, &m.pausedAt, &m.pausedUntil, &m.createdAt}
}

// terms are m's definition with the names its hosts have now.
func (m monitor) terms(ctx context.Context, q querier) (t terms, err error) {
	t.Definition = m.Definition
	if t.host, err = hostName(ctx, q, m.HostID); err != nil {
		return t, err
	}
	t.place, err = hostName(ctx, q, m.PlaceID)
	return t, err
}

func notFound(id string) error { return errcode.New(errcode.NotFound, "no monitor "+id) }

func load(ctx context.Context, q querier, id string) (monitor, error) {
	var m monitor
	err := q.QueryRowContext(ctx, `SELECT `+monitorColumns+` FROM monitors_monitors m WHERE m.id = ?`, id).Scan(m.fields()...)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return m, notFound(id)
	case err != nil:
		return m, fmt.Errorf("monitors: read monitor %s: %w", id, err)
	}
	return m, nil
}

// insert stores a new monitor, which waits for its first check.
func insert(ctx context.Context, tx *sql.Tx, id string, d Definition, now int64) error {
	var n int64
	err := tx.QueryRowContext(ctx, `INSERT INTO monitors_monitors (id, name, kind, target, server_name, expect_status, expect_text,
		no_redirects, accept_untrusted, interval_s, timeout_s, down_after, up_after, cert_days, severity, host_id, place_id, created_at,
		updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, nullif(?, ''), ?, ?, ?) RETURNING n`,
		id, d.Name, d.Kind, d.Target, d.ServerName, d.ExpectStatus, d.ExpectText, d.NoRedirects, d.AcceptUntrusted, d.IntervalSeconds,
		d.TimeoutSeconds, d.DownAfter, d.UpAfter, d.CertDays, d.Severity, d.HostID, d.PlaceID, now, now).Scan(&n)
	if err != nil {
		return fmt.Errorf("monitors: store a monitor: %w", err)
	}
	return wait(ctx, tx, n, d.IntervalSeconds, now)
}

// rewrite gives m the definition d. An edit of what is checked starts it over: the old verdict says nothing about the
// new target. After any other the last result counts on. A new interval begins at once, so the next result is not due
// before now.
func rewrite(ctx context.Context, tx *sql.Tx, m monitor, d Definition, now int64) error {
	over := m.startsOver(d)
	if _, err := tx.ExecContext(ctx, `UPDATE monitors_monitors SET name = ?, target = ?, server_name = ?, expect_status = ?,
		expect_text = ?, no_redirects = ?, accept_untrusted = ?, interval_s = ?, timeout_s = ?, down_after = ?, up_after = ?, cert_days = ?,
		severity = ?, host_id = nullif(?, ''), place_id = ?, rev = rev + ?, updated_at = ? WHERE n = ?`,
		d.Name, d.Target, d.ServerName, d.ExpectStatus, d.ExpectText, d.NoRedirects, d.AcceptUntrusted, d.IntervalSeconds, d.TimeoutSeconds,
		d.DownAfter, d.UpAfter, d.CertDays, d.Severity, d.HostID, d.PlaceID, over, now, m.n); err != nil {
		return fmt.Errorf("monitors: store monitor %s: %w", m.id, err)
	}
	switch {
	case !over && d.IntervalSeconds == m.IntervalSeconds:
		return nil
	case !over:
		if _, err := tx.ExecContext(ctx, `UPDATE monitors_state SET counts_until = max(iif(checked_at = 0, since, checked_at) + ?1, ?2) + ?3
			WHERE monitor = ?4 AND counts_until >= ?2`, d.IntervalSeconds, now, resultSlack, m.n); err != nil {
			return fmt.Errorf("monitors: store how long the last result of monitor %s counts: %w", m.id, err)
		}
		return nil
	case m.pausedAt != 0:
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO monitors_state (monitor, state, since)
			SELECT monitor, state, since FROM monitors_state WHERE monitor = ?`, m.n); err != nil {
			return fmt.Errorf("monitors: clear the state of monitor %s: %w", m.id, err)
		}
		return nil
	}
	if err := dropAlerts(ctx, tx, m.n); err != nil {
		return err
	}
	return wait(ctx, tx, m.n, d.IntervalSeconds, now)
}

// startsOver reports whether an edit of m to d changes what is checked.
func (m monitor) startsOver(d Definition) bool {
	return m.measured() != d.measured() || m.PlaceID != d.PlaceID
}

// wait makes monitor n, which has that interval, one that was never checked.
func wait(ctx context.Context, tx *sql.Tx, n int64, interval int, now int64) error {
	if err := noteLapse(ctx, tx, n, now); err != nil {
		return err
	}
	at, err := note(ctx, tx, n, now, change{at: now, state: stateWaiting})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO monitors_state (monitor, state, since, counts_until) VALUES (?, ?, ?, ?)`,
		n, stateWaiting, at, lasting(at, interval)); err != nil {
		return fmt.Errorf("monitors: store the state of a monitor: %w", err)
	}
	return nil
}

// noteLapse writes into the history of monitor n that it was not measured any more once its last result was too old. While
// the service runs it does so itself; before its first pass a change by a person would hide the gap.
func noteLapse(ctx context.Context, tx *sql.Tx, n, now int64) error {
	if running.Load() {
		return nil
	}
	c := change{state: stateUnmeasured, reason: check.Number(check.Stopped)}
	err := tx.QueryRowContext(ctx, `SELECT counts_until FROM monitors_state WHERE monitor = ? AND counts_until < ? AND state NOT IN (?, ?)`,
		n, now, statePaused, stateUnmeasured).Scan(&c.at)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("monitors: read until when the last result counts: %w", err)
	}
	_, err = note(ctx, tx, n, now, c)
	return err
}

// note writes a change of monitor n into the history and answers the time it wrote. That is not later than now, whatever
// clock dated c, and a second after the change before it at the earliest, of those that do not lie after now, because a
// change dated like another would hide it.
func note(ctx context.Context, tx *sql.Tx, n, now int64, c change) (at int64, err error) {
	err = tx.QueryRowContext(ctx, `INSERT INTO monitors_changes (monitor, at, state, reason, status, fault)
		SELECT ?, max(min(?, ?), coalesce(max(at) + 1, 0)), ?, ?, ?, ? FROM monitors_changes WHERE monitor = ? AND at <= ?
		ON CONFLICT DO UPDATE SET state = excluded.state, reason = excluded.reason, status = excluded.status, fault = excluded.fault
		RETURNING at`, n, c.at, now, c.state, c.reason, c.status, c.fault, n, now).Scan(&at)
	if err != nil {
		return 0, fmt.Errorf("monitors: note a change of state: %w", err)
	}
	return at, nil
}

// dropAlerts ends the alerts of monitor n without a message.
func dropAlerts(ctx context.Context, tx *sql.Tx, n int64) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM monitors_alerts WHERE monitor = ?`, n); err != nil {
		return fmt.Errorf("monitors: delete the alerts of a monitor: %w", err)
	}
	return nil
}
