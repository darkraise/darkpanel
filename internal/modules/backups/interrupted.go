package backups

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// errNotRunning is why a run that was cut off is not recorded: it has its
// record by now.
var errNotRunning = errors.New("backups: the run is recorded already")

// lostRun is the cause of a run whose unit is gone without a word.
const lostRun = "the run was cut off, as by a restart of the host or a power cut"

const cutOff = "; any snapshot it had finished is in the repository"

// begin notes that a run of plan slug began at start. Only what runs in the
// plan's unit is noted, since the end of any other cannot be told.
func (d RunDeps) begin(ctx context.Context, slug string, start time.Time) error {
	if _, err := core.TaskRuntimeDir(); err != nil {
		return nil //nolint:nilerr // the error says that this is not a unit
	}
	// The unit runs one run at a time, so one that is still noted has ended, and
	// the agent has not looked since. It would be lost with its note.
	began, err := d.running(ctx)
	if at, ok := began[slug]; ok {
		err = d.recordCutOff(ctx, slug, at, lostRun)
	}
	if err != nil {
		slog.Warn("backups: record a run that was cut off", "plan", slug, "error", err)
	}
	return d.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO backups_running (plan, started_at) VALUES (?, ?)
			ON CONFLICT (plan) DO UPDATE SET started_at = excluded.started_at`, slug, start.UTC().Format(timeFormat))
		return err
	})
}

// unbegin takes back begin for a run that ends without a record.
func (d RunDeps) unbegin(ctx context.Context, slug string) error {
	return d.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM backups_running WHERE plan = ?`, slug)
		return err
	})
}

// running is when the run of each plan that has no record yet began.
func (d RunDeps) running(ctx context.Context) (map[string]string, error) {
	rows, err := d.DB.Read().QueryContext(ctx, `SELECT plan, started_at FROM backups_running`)
	if err != nil {
		return nil, fmt.Errorf("backups: read the runs without a record: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var slug, at string
		if err := rows.Scan(&slug, &at); err != nil {
			return nil, fmt.Errorf("backups: read the runs without a record: %w", err)
		}
		out[slug] = at
	}
	return out, rows.Err()
}

// recordCutOff records the run of plan slug that began at and has ended
// without a record as failed for cause.
func (d RunDeps) recordCutOff(ctx context.Context, slug, at, cause string) error {
	p, err := loadPlan(ctx, d.DB.Read(), slug)
	if err != nil {
		return err
	}
	if p == nil {
		return d.unbegin(ctx, slug)
	}
	start, err := time.Parse(timeFormat, at)
	if err != nil {
		return fmt.Errorf("backups: read when the run of plan %s began: %w", slug, err)
	}
	rec := RunRecord{Plan: slug, Snapshots: []SnapshotRun{}, State: RunFailed, ErrorCode: string(errcode.BackupsInterrupted), Cause: cause + cutOff}
	_, err = d.recordRun(ctx, p, rec, start, nil, at)
	if errors.Is(err, errNotRunning) {
		return nil
	}
	return err
}

// finishRecord is recordCutOff for the plan's own unit, once its run is gone.
func finishRecord(ctx context.Context, d RunDeps, slug string) error {
	began, err := d.running(ctx)
	if err != nil {
		return err
	}
	at, ok := began[slug]
	if !ok {
		return nil
	}
	cause := "the run was ended before it finished"
	// systemd names why in the environment of an ExecStopPost.
	switch os.Getenv("SERVICE_RESULT") {
	case "oom-kill":
		cause = "the host ran out of memory and ended the run"
	case "timeout":
		cause = "systemd ended the run, which did not stop at its timeout"
	case "signal", "core-dump":
		cause = "the run was killed before it finished"
	}
	return d.recordCutOff(ctx, slug, at, cause)
}
