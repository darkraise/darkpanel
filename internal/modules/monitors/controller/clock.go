package controller

import (
	"context"
	"database/sql"
	"fmt"
	"syscall"
	"time"
)

const (
	maxGap   = time.Minute // between two looks at the clock; more means that the machine slept or the clock was set
	patience = 600         // seconds that the service waits for a clock it can trust

	keepResults = day // also resolved alerts
	keepHours   = 90 * day
	keepDays    = 400 * day // also changes
	keepAll     = 3 * day   // of changes, however many there are; of older ones maxChanges for each monitor
	maxChanges  = 1000
)

// kernelSynced reports whether the kernel calls the clock synchronised, by the rule of timedatectl: it may be wrong by
// less than 16 seconds. ProtectClock=yes in the unit of the controller, or a system call filter without @clock, would
// forbid the question, which then reads as no.
func kernelSynced() bool {
	var t syscall.Timex
	_, err := syscall.Adjtimex(&t)
	return err == nil && t.Maxerror < 16_000_000
}

// look reads the clock and reports whether checks can be taken by it. A machine without a clock of its own starts months
// behind until a time server answers: by such a clock certificates would be judged wrong and pauses would end. So after
// a start the service waits until the kernel calls the clock synchronised, or until it is near the newest stored check;
// but not for ever, because some machines reach no time server.
func (s *service) look(ctx context.Context, at time.Time) (bool, error) {
	now := at.Unix()
	if gap := at.Sub(s.seen); s.seen.IsZero() || gap < 0 || gap > maxGap {
		s.begin(now)
	}
	s.seen = at
	if s.trusted {
		return true, nil
	}
	var newest int64
	if err := s.db.Read().QueryRowContext(ctx, `SELECT coalesce(max(at), 0) FROM monitors_results`).Scan(&newest); err != nil {
		return false, fmt.Errorf("monitors: read when the last check was: %w", err)
	}
	s.plausible = newest != 0 && now >= newest-60 && now <= newest+day
	s.trusted = s.plausible || newest == 0 || now-s.began >= patience || s.synced()
	return s.trusted, nil
}

// straighten takes back what a clock that was ahead has left: rows of later than now go, and later times become now. It
// is done once after each start, since a clock that goes back is one, and only when the kernel vouches for now.
func (s *service) straighten(ctx context.Context, tx *sql.Tx, now int64) error {
	if s.straight || !s.synced() {
		return nil
	}
	s.straight = true
	for _, q := range []string{
		`DELETE FROM monitors_results WHERE at > ?1`,
		`DELETE FROM monitors_changes WHERE at > ?1`,
		`DELETE FROM monitors_hours WHERE hour > ?1 / 3600`,
		`DELETE FROM monitors_days WHERE day > ?1 / 86400`,
		`UPDATE monitors_monitors SET created_at = ?1 WHERE created_at > ?1`,
		`UPDATE monitors_monitors SET paused_until = paused_until - paused_at + ?1, paused_at = ?1 WHERE paused_at > ?1`,
		`UPDATE monitors_alerts SET since = min(since, ?1), fired_at = min(fired_at, ?1)`,
		`UPDATE monitors_places SET problem_since = min(problem_since, ?1), cuts = (SELECT json_group_object(key, json_patch(value,
			json_object('since', min(value ->> 'since', ?1), 'found', min(value ->> 'found', ?1)))) FROM json_each(cuts))`,
		`UPDATE monitors_state SET since = min(since, ?1), checked_at = min(checked_at, ?1), passed_at = min(passed_at, ?1),
			first_at = min(first_at, ?1), cert_seen_at = min(cert_seen_at, ?1),
			counts_until = min(counts_until, ?1 + ?2 + (SELECT interval_s FROM monitors_monitors WHERE n = monitor))`,
	} {
		if _, err := tx.ExecContext(ctx, q, now, resultSlack); err != nil {
			return fmt.Errorf("monitors: take back what lies ahead: %w", err)
		}
	}
	return nil
}

// recall lets the newest stored check of each monitor count where the last one was dated before it, by a clock that was
// behind until this start. By that date everything since the last change of the monitor would be not measured.
func recall(ctx context.Context, tx *sql.Tx, now int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE monitors_state SET counts_until = r.at + r.interval_s + ? FROM
		(SELECT o.monitor, max(o.at) AS at, m.interval_s FROM monitors_results o JOIN monitors_monitors m ON m.n = o.monitor
			WHERE o.at <= ? GROUP BY o.monitor) r
		WHERE r.monitor = monitors_state.monitor AND r.at > checked_at AND checked_at > 0`, resultSlack, now); err != nil {
		return fmt.Errorf("monitors: read when each monitor was checked: %w", err)
	}
	return nil
}

// mend notes the state of a monitor once more where its history ends with another one: a change that a clock which was
// ahead has dated comes up after those that followed it. A state from ahead of now stands in the history already.
func mend(ctx context.Context, tx *sql.Tx, now int64) error {
	list, err := survey(ctx, tx, `s.since <= ?1 AND s.state IS NOT (SELECT c.state FROM monitors_changes c
		WHERE c.monitor = m.n AND c.at <= ?1 ORDER BY c.at DESC LIMIT 1)`, now)
	if err != nil {
		return err
	}
	for i := range list {
		k := &list[i]
		was := k.standing
		k.enter(change{at: now, state: k.state, reason: k.reason, status: k.detailStatus, fault: k.detailFault})
		if err := k.save(ctx, tx, was, now); err != nil {
			return err
		}
	}
	return nil
}

// purge deletes what is older than it is kept. What another clock dated goes only when now can be trusted, or when the
// service has run for longer than that itself: then everything from before is as old, whatever its date says.
func (s *service) purge(ctx context.Context, tx *sql.Tx, now int64) error {
	sure := s.plausible || s.synced()
	for _, old := range []struct {
		keep int64
		text string
	}{
		{keepResults, `DELETE FROM monitors_results WHERE at < ?`},
		{keepResults, `DELETE FROM monitors_alerts WHERE state = 'resolved' AND since < ?`},
		{keepHours, `DELETE FROM monitors_hours WHERE hour < ? / 3600`},
		{keepDays, `DELETE FROM monitors_days WHERE day < ? / 86400`},
		// The newest of the changes that are too old stays: it says in which state the kept time begins.
		{keepDays, purgeChanges(`max(c.at)`, ``)},
		{keepAll, purgeChanges(`c.at`, fmt.Sprintf(`ORDER BY c.at DESC LIMIT 1 OFFSET %d`, maxChanges-1))},
	} {
		if !sure && now-s.began < old.keep {
			continue
		}
		if _, err := tx.ExecContext(ctx, old.text, now-old.keep); err != nil {
			return fmt.Errorf("monitors: delete what is too old: %w", err)
		}
	}
	return nil
}

// purgeChanges deletes the changes of each monitor from before the one that first and rest select among those that are
// older than the parameter.
func purgeChanges(first, rest string) string {
	return `DELETE FROM monitors_changes WHERE (monitor, at) IN (SELECT o.monitor, o.at FROM (SELECT m.n, (SELECT ` + first + `
		FROM monitors_changes c WHERE c.monitor = m.n AND c.at < ? ` + rest + `) AS at FROM monitors_monitors m) oldest
		JOIN monitors_changes o ON o.monitor = oldest.n AND o.at < oldest.at)`
}
