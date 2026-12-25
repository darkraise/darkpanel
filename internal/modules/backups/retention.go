package backups

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform"
)

// How often a repository is pruned and checked, by whichever of its plans
// runs, and how long a pre-restore snapshot is kept (spec 2.4 step 6).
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

// keepRule is how many snapshots of a period, by restic's name for it, stay.
type keepRule struct {
	period string
	n      int
}

func (k Retention) rules() []keepRule {
	return []keepRule{{"last", k.Last}, {"hourly", k.Hourly}, {"daily", k.Daily}, {"weekly", k.Weekly}, {"monthly", k.Monthly}, {"yearly", k.Yearly}}
}

// keepArgs are restic forget's keep options for k.
func keepArgs(k Retention) []string {
	var out []string
	for _, r := range k.rules() {
		if r.n > 0 {
			out = append(out, "--keep-"+r.period, strconv.Itoa(r.n))
		}
	}
	return out
}

// series is the tag of the snapshots that count together in the plan's keep
// rules: those that this very plan stored of the same sources, which kind and
// holds, the names of what the snapshot has, tell. The names are the plan's
// own, so a source that a link leads elsewhere by now stays the same one.
func (p *planRecord) series(kind string, holds ...string) string {
	return "series:" + digest(slices.Concat([]string{p.ID, kind}, slices.Sorted(slices.Values(holds)))...)[:16]
}

// retain applies the plan's retention to its repository once the run's
// snapshots are taken, under the same host lock (spec 2.4 step 6): first it
// settles what would take the place of a good snapshot in the keep rules; then
// come the keep rules, for the series that the run added to; the pre-restore
// snapshots older than 30 days; and a prune and a check, each when the
// repository's last one is a week old. It stops at the first step that fails,
// and the next run starts over.
func (r *runner) retain(ctx context.Context) error {
	var lastPrune, lastCheck string
	if err := r.d.DB.Read().QueryRowContext(ctx, `SELECT last_prune, last_check FROM backups_repos WHERE destination_id = ?`, r.plan.Repo).
		Scan(&lastPrune, &lastCheck); err != nil {
		return fmt.Errorf("backups: read when repository %s was last pruned: %w", r.plan.Repo, err)
	}
	r.unlockFailed(ctx)
	if err := r.settle(ctx); err != nil {
		return err
	}
	now := r.d.Clock.Now()
	// Without a --tag restic would thin out the whole repository.
	if len(r.series) > 0 {
		// The host tells apart a machine that was cloned with its plans.
		args := []string{"forget", "--host", r.d.HostID}
		for _, tag := range r.series {
			args = append(args, "--tag", tag)
		}
		args = slices.Concat(args, []string{"--group-by", "tags"}, keepArgs(r.plan.Retention), []string{"--retry-lock", lockWait})
		if _, err := resticRun(ctx, r.rc, args...); err != nil {
			return err
		}
	}
	if err := r.forgetPreRestore(ctx, now); err != nil {
		return err
	}
	// Not by forget's --prune, which restic passes over when that very call
	// removed no snapshot: a plan with none to remove would then take the
	// week's prune from those that forgot some.
	if due(lastPrune, now, pruneEvery) {
		if _, err := resticRun(ctx, r.rc, "prune", "--retry-lock", lockWait); err != nil {
			return err
		}
		if err := r.mark(ctx, now, `UPDATE backups_repos SET last_prune = ? WHERE destination_id = ?`); err != nil {
			return err
		}
	}
	if !due(lastCheck, now, checkEvery) {
		return nil
	}
	if _, err := resticRun(ctx, r.rc, "check", "--retry-lock", lockWait); err != nil {
		return err
	}
	return r.mark(ctx, now, `UPDATE backups_repos SET last_check = ? WHERE destination_id = ?`)
}

// mark writes at to the plan's repository through statement.
func (r *runner) mark(ctx context.Context, at time.Time, statement string) error {
	err := r.d.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, statement, at.UTC().Format(timeFormat), r.plan.Repo)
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
	_, err := resticRun(ctx, r.rc, append([]string{"forget", "--retry-lock", lockWait}, ids...)...)
	return err
}

// settle makes good on what the plan's runs, this one included, left undone in
// its repository: it marks the snapshots that lack files and could not be
// marked, and forgets what dumps that were cut short left and takes them off
// the record. With neither on record there is nothing to list.
func (r *runner) settle(ctx context.Context) error {
	recs, err := recorded(ctx, r.d.DB.Read())
	if err != nil {
		return err
	}
	recs.begun = slices.DeleteFunc(recs.begun, func(d begunDump) bool { return d.plan != r.plan.Slug || d.repo != r.plan.Repo })
	lacking := map[string]bool{}
	for _, s := range slices.AppendSeq(slices.Clone(r.snaps), maps.Values(recs.runs)) {
		if s.Incomplete {
			lacking[s.ID] = true
		}
	}
	if len(recs.begun) == 0 && len(lacking) == 0 {
		return nil
	}
	all, err := listSnapshots(ctx, r.rc, "plan:"+r.plan.Slug)
	if err != nil {
		return err
	}
	for _, s := range all {
		if !lacking[s.ID] || slices.Contains(s.Tags, tagIncomplete) {
			continue
		}
		id, err := markIncomplete(ctx, r.rc, s.ID)
		if err != nil {
			return fmt.Errorf("mark the incomplete snapshot %s: %w", shortID(s.ID), err)
		}
		for i := range r.snaps {
			if r.snaps[i].ID == s.ID {
				r.snaps[i].ID = id
			}
		}
	}
	if len(recs.begun) == 0 {
		return nil
	}
	// A dump that this run finished is not a cut one, though its end could
	// not be recorded.
	for _, own := range r.snaps {
		recs.complete[own.ID] = true
	}
	if err := r.forgetIDs(ctx, slices.Collect(maps.Keys(recs.cut(r.plan.Repo, r.d.HostID, all)))); err != nil {
		return err
	}
	ids := make([]int64, len(recs.begun))
	for i, d := range recs.begun {
		ids[i] = d.id
	}
	return r.endDumps(ctx, r.snaps, ids...)
}

// forgetPreRestore forgets the pre-restore snapshots that this host took more
// than 30 days ago on its clock, whatever the keep rules say of them.
func (r *runner) forgetPreRestore(ctx context.Context, now time.Time) error {
	all, err := listSnapshots(ctx, r.rc, "darkpanel,pre-restore")
	if err != nil {
		return err
	}
	var ids []string
	for _, s := range all {
		if s.Host == r.d.HostID && slices.Contains(s.Tags, "darkpanel") && slices.Contains(s.Tags, "pre-restore") && now.Sub(s.Time) > preRestoreKept {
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
// succeeded, or from when its timer was last turned on or its schedule last
// changed when that is later or it never succeeded. A success later than
// now, stamped while the clock was ahead, does not count.
func (d RunDeps) nextDueAfter(ctx context.Context, p *planRecord, start time.Time, succeeded bool) (string, error) {
	base, err := func() (time.Time, error) {
		var last string
		if err := d.DB.Read().QueryRowContext(ctx, `SELECT COALESCE(MAX(started_at), '') FROM backups_runs
			WHERE plan = ? AND started_at >= ? AND started_at <= ? AND state = 'succeeded'`, p.Slug, p.CreatedAt,
			d.Clock.Now().UTC().Format(timeFormat)).Scan(&last); err != nil {
			return time.Time{}, err
		}
		base, err := time.Parse(timeFormat, max(last, p.countsFrom()))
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
// timer was last turned on and its schedule last changed, "" when it has
// none.
func (d RunDeps) lastNextDue(ctx context.Context, p *planRecord) string {
	var due string
	err := d.DB.Read().QueryRowContext(ctx, `SELECT next_due FROM backups_runs WHERE plan = ? AND started_at >= ? AND started_at <= ?
		ORDER BY id DESC LIMIT 1`, p.Slug, p.countsFrom(), d.Clock.Now().UTC().Format(timeFormat)).Scan(&due)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		slog.Warn("backups: read the plan's last next due time", "plan", p.Slug, "error", err)
	}
	return due
}
