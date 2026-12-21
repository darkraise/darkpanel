package backups

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform"
)

// How often a plan's run prunes and checks its repository, and how long a
// pre-restore snapshot is kept (spec 2.4 step 6).
const (
	pruneEvery     = 7 * 24 * time.Hour
	checkEvery     = 7 * 24 * time.Hour
	preRestoreKept = 30 * 24 * time.Hour
)

// due reports whether what was last done at last, "" for never, is due
// again at now. A time after now, left by a clock that was set back, counts
// as never, so it cannot put the work off for as long as the clock was
// wrong.
func due(last string, now time.Time, every time.Duration) bool {
	at, err := time.Parse(timeFormat, last)
	return err != nil || at.After(now) || !now.Before(at.Add(every))
}

// keepArgs are restic forget's keep options for k.
func keepArgs(k Retention) []string {
	var out []string
	for _, f := range []struct {
		flag string
		n    int
	}{
		{"--keep-last", k.Last}, {"--keep-hourly", k.Hourly}, {"--keep-daily", k.Daily},
		{"--keep-weekly", k.Weekly}, {"--keep-monthly", k.Monthly}, {"--keep-yearly", k.Yearly},
	} {
		if f.n > 0 {
			out = append(out, f.flag, strconv.Itoa(f.n))
		}
	}
	return out
}

// retain applies the plan's retention to its repository once the run's
// snapshots are taken, under the same host lock (spec 2.4 step 6): first it
// forgets the plan's database snapshots that no record names, since a dump
// cut short would take the place of a good one in the keep rules; then come
// the keep rules, with a prune when the last one is a week old; the
// pre-restore snapshots older than 30 days; and a check when the last one
// is a week old. It stops at the first step that fails, and the next run
// starts over.
func (r *runner) retain(ctx context.Context) error {
	var lastPrune, lastCheck string
	if err := r.d.DB.Read().QueryRowContext(ctx, `SELECT last_prune, last_check FROM backups_plans WHERE slug = ?`, r.plan.Slug).
		Scan(&lastPrune, &lastCheck); err != nil {
		return fmt.Errorf("backups: read when plan %s last pruned: %w", r.plan.Slug, err)
	}
	if err := r.forgetUnnamed(ctx); err != nil {
		return err
	}
	now := r.d.Clock.Now()
	args := append([]string{"forget", "--tag", "plan:" + r.plan.Slug, "--group-by", "tags"}, keepArgs(r.plan.Retention)...)
	args = append(args, "--retry-lock", "30m")
	prune := due(lastPrune, now, pruneEvery)
	if prune {
		args = append(args, "--prune")
	}
	if _, err := resticRun(ctx, r.rc, args...); err != nil {
		return err
	}
	if prune {
		if err := r.mark(ctx, now, `UPDATE backups_plans SET last_prune = ? WHERE slug = ?`, r.plan.Slug); err != nil {
			return err
		}
	}
	if err := r.forgetPreRestore(ctx, now); err != nil {
		return err
	}
	if !due(lastCheck, now, checkEvery) {
		return nil
	}
	if _, err := resticRun(ctx, r.rc, "check", "--retry-lock", "30m"); err != nil {
		return err
	}
	if err := r.mark(ctx, now, `UPDATE backups_plans SET last_check = ? WHERE slug = ?`, r.plan.Slug); err != nil {
		return err
	}
	return r.mark(ctx, now, `UPDATE backups_repos SET last_check = ? WHERE destination_id = ?`, r.plan.Repo)
}

// mark writes at through statement, whose second parameter is key.
func (r *runner) mark(ctx context.Context, at time.Time, statement, key string) error {
	err := r.d.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, statement, at.UTC().Format(timeFormat), key)
		return err
	})
	if err != nil {
		return fmt.Errorf("backups: record the retention of plan %s: %w", r.plan.Slug, err)
	}
	return nil
}

func (r *runner) forgetIDs(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	_, err := resticRun(ctx, r.rc, append([]string{"forget", "--retry-lock", "30m"}, ids...)...)
	return err
}

// forgetUnnamed forgets the plan's database snapshots that nothing names:
// what a dump cut short left behind when its run was killed, or could not
// forget it, before the record was written. A snapshot is named by a run
// record, as a finished dump, by a restore as its pre-restore snapshot, or
// by this run, whose record is not written yet. Records go back only so
// far: a snapshot from before recordsSince is left to the keep rules.
func (r *runner) forgetUnnamed(ctx context.Context) error {
	all, err := listSnapshots(ctx, r.rc, "plan:"+r.plan.Slug)
	if err != nil {
		return err
	}
	recs, err := recorded(ctx, r.d.DB.Read())
	if err != nil {
		return err
	}
	bound, err := r.recordsSince(ctx)
	if err != nil {
		return err
	}
	var ids []string
	for _, s := range all {
		switch {
		case !slices.Contains(s.Tags, "plan:"+r.plan.Slug), !slices.Contains(s.Tags, "kind:db"), slices.Contains(s.Tags, "pre-restore"):
		case recs.named(s.ID), slices.ContainsFunc(r.snaps, func(own SnapshotRun) bool { return own.ID == s.ID }):
		case s.Time.Before(bound):
		default:
			ids = append(ids, s.ID)
		}
	}
	return r.forgetIDs(ctx, ids)
}

// recordsSince is the time from which the records name every good database
// snapshot of the plan in its repository: the latest of the plan's creation,
// the repository's attachment, which an edit that moves the plan to another
// repository can make the later one, and, when the plan holds keepRuns
// records, the start of the oldest.
func (r *runner) recordsSince(ctx context.Context) (time.Time, error) {
	bound, err := time.Parse(timeFormat, r.plan.CreatedAt)
	if err != nil {
		return time.Time{}, fmt.Errorf("backups: plan %s was created at %q: %w", r.plan.Slug, r.plan.CreatedAt, err)
	}
	repo, err := loadRepo(ctx, r.d.DB.Read(), r.plan.Repo)
	if err != nil {
		return time.Time{}, err
	}
	if repo.CreatedAt.After(bound) {
		bound = repo.CreatedAt
	}
	var n int
	var oldest string
	if err := r.d.DB.Read().QueryRowContext(ctx, `SELECT count(*), COALESCE((SELECT started_at FROM backups_runs WHERE plan = ?
		ORDER BY id LIMIT 1), '') FROM backups_runs WHERE plan = ?`, r.plan.Slug, r.plan.Slug).Scan(&n, &oldest); err != nil {
		return time.Time{}, fmt.Errorf("backups: read the oldest run of plan %s: %w", r.plan.Slug, err)
	}
	if n < keepRuns {
		return bound, nil
	}
	start, err := time.Parse(timeFormat, oldest)
	if err != nil {
		return time.Time{}, fmt.Errorf("backups: the oldest run of plan %s started at %q: %w", r.plan.Slug, oldest, err)
	}
	if start.After(bound) {
		bound = start
	}
	return bound, nil
}

// forgetPreRestore forgets the pre-restore snapshots taken more than 30
// days ago on the host clock, whatever the keep rules say of them.
func (r *runner) forgetPreRestore(ctx context.Context, now time.Time) error {
	all, err := listSnapshots(ctx, r.rc, "darkpanel,pre-restore")
	if err != nil {
		return err
	}
	var ids []string
	for _, s := range all {
		if slices.Contains(s.Tags, "darkpanel") && slices.Contains(s.Tags, "pre-restore") && now.Sub(s.Time) > preRestoreKept {
			ids = append(ids, s.ID)
		}
	}
	return r.forgetIDs(ctx, ids)
}

// nextDue is when plan p is next due after base: the first elapse of its
// schedule after base plus its random delay (spec 2.4 step 8). The zero
// time is a schedule that never elapses again.
func nextDue(ctx context.Context, exec core.Runner, p *planRecord, base time.Time) (time.Time, error) {
	res, err := exec.Run(ctx, core.Cmd{Path: platform.SystemdAnalyzePath, Args: platform.NextElapseArgs(base, p.Schedule)})
	if err != nil {
		return time.Time{}, fmt.Errorf("backups: run systemd-analyze: %w", err)
	}
	if res.ExitCode != 0 {
		return time.Time{}, fmt.Errorf("backups: systemd-analyze exited %d: %s", res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	// systemd-analyze prints an "(in UTC)" line unless the host's zone has
	// no offset from UTC, where the "Next elapse" line is in UTC itself under
	// the zone's own name (UTC, GMT).
	var utc, local string
	for line := range strings.Lines(string(res.Stdout)) {
		switch k, v, _ := strings.Cut(strings.TrimSpace(line), ": "); k {
		case "(in UTC)":
			utc = strings.TrimSpace(v)
		case "Next elapse":
			local = strings.TrimSpace(v)
		}
	}
	if local == "never" {
		return time.Time{}, nil
	}
	elapse := cmp.Or(utc, local)
	at, err := time.Parse("Mon 2006-01-02 15:04:05", elapse[:max(strings.LastIndexByte(elapse, ' '), 0)])
	if err != nil {
		return time.Time{}, fmt.Errorf("backups: systemd-analyze printed the elapse %q: %w", elapse, err)
	}
	return at.Add(time.Duration(p.RandomDelaySeconds) * time.Second), nil
}

// nextDueAfter is the next due time a run record of plan p holds: counted
// from the plan's last success since its creation, which is this run when
// succeeded, or from when its timer was last turned on when that is later
// or it never succeeded.
func (d RunDeps) nextDueAfter(ctx context.Context, p *planRecord, start time.Time, succeeded bool) (string, error) {
	base, err := func() (time.Time, error) {
		var last string
		if err := d.DB.Read().QueryRowContext(ctx, `SELECT COALESCE(MAX(started_at), '') FROM backups_runs
			WHERE plan = ? AND started_at >= ? AND state = 'succeeded'`, p.Slug, p.CreatedAt).Scan(&last); err != nil {
			return time.Time{}, err
		}
		base, err := time.Parse(timeFormat, max(last, p.onSince()))
		if err == nil && succeeded && start.After(base) {
			base = start
		}
		return base, err
	}()
	if err != nil {
		return "", fmt.Errorf("backups: read the last success of plan %s: %w", p.Slug, err)
	}
	at, err := nextDue(ctx, d.Exec, p, base)
	return stamp(at), err
}

// lastNextDue is the next due time of plan p's newest run record since its
// timer was last turned on, "" when it has none.
func (d RunDeps) lastNextDue(ctx context.Context, p *planRecord) string {
	var due string
	err := d.DB.Read().QueryRowContext(ctx, `SELECT next_due FROM backups_runs WHERE plan = ? AND started_at >= ?
		ORDER BY id DESC LIMIT 1`, p.Slug, p.onSince()).Scan(&due)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		slog.Warn("backups: read the plan's last next due time", "plan", p.Slug, "error", err)
	}
	return due
}
