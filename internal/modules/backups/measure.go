package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// How often a repository's size is worked out, since restic walks every
// snapshot's trees for it, and how long measuring may take in a run, which
// holds the host's backup lock, and in an attach.
const (
	sizeEvery            = 24 * time.Hour
	runMeasureTimeout    = 30 * time.Minute
	attachMeasureTimeout = 5 * time.Minute
)

// listSnapshots are the repository's snapshots that carry every tag of tags.
func listSnapshots(ctx context.Context, rc resticCtx, tags string) ([]resticSnapshot, error) {
	out := &cappedOutput{limit: maxSnapshotsOutput}
	if err := resticPipe(ctx, rc, nil, out, "snapshots", "--json", "--no-lock", "--tag", tags); err != nil {
		return nil, err
	}
	var all []resticSnapshot
	if err := json.Unmarshal(out.buf.Bytes(), &all); err != nil {
		return nil, errors.New("backups: restic's snapshot list is not understood")
	}
	for _, s := range all {
		if !snapshotIDPattern.MatchString(s.ID) || s.Time.IsZero() {
			return nil, errors.New("backups: restic's snapshot list holds a snapshot without an id or a time")
		}
	}
	return all, nil
}

// measure records what the whole repository at destination dest holds: the
// number of its Darkpanel snapshots, of every plan and restore, and, at most
// once a day, its size, which it does not ask for when it could not even list
// them. What cannot be read leaves the last one recorded. It answers the
// snapshots it counted, and false when they could not be listed.
func measure(ctx context.Context, db *store.DB, clock core.Clock, rc resticCtx, dest string, secrets []string, timeout time.Duration) (
	held []resticSnapshot, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	warn := func(what string, err error) {
		_, cause := failure(err, secrets)
		slog.Warn("backups: measure the repository", "destination", dest, "what", what, "cause", cause)
	}
	write := func(statement string, args ...any) error {
		return db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, statement, append(args, dest)...)
			return err
		})
	}
	held, err := listSnapshots(ctx, rc, "darkpanel")
	if err != nil {
		warn("snapshots", err)
		return nil, false
	}
	if err := write(`UPDATE backups_repos SET snapshot_count = ? WHERE destination_id = ?`, len(held)); err != nil {
		warn("snapshots", err)
	}
	var last string
	if err := db.Read().QueryRowContext(ctx, `SELECT size_read FROM backups_repos WHERE destination_id = ?`, dest).Scan(&last); err != nil {
		warn("size", err)
		return held, true
	}
	now := clock.Now()
	if !due(last, now, sizeEvery) {
		return held, true
	}
	// The try is recorded first: one that fails or runs out of time is not
	// made again by every run of the day.
	if err := write(`UPDATE backups_repos SET size_read = ? WHERE destination_id = ?`, now.UTC().Format(timeFormat)); err != nil {
		warn("size", err)
		return held, true
	}
	size, err := repositorySize(ctx, rc)
	if err == nil {
		err = write(`UPDATE backups_repos SET size_bytes = ? WHERE destination_id = ?`, size)
	}
	if err != nil {
		warn("size", err)
	}
	return held, true
}

// dropDumps drops the rows of the finished dumps of the repository at
// destination dest that held, its whole listing, lacks. The caller holds
// the host's backup lock, so no dump is recorded meanwhile.
func dropDumps(ctx context.Context, db *store.DB, dest string, held []resticSnapshot) error {
	ids := make([]string, len(held))
	for i, s := range held {
		ids[i] = s.ID
	}
	list, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	return db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM backups_dumps WHERE repo = ? AND snapshot NOT IN (SELECT value FROM json_each(?))`,
			dest, string(list))
		return err
	})
}

// repositorySize is the bytes the repository's snapshots take at the
// destination, after deduplication and compression.
func repositorySize(ctx context.Context, rc resticCtx) (int64, error) {
	raw, err := resticRun(ctx, rc, "stats", "--mode", "raw-data", "--json", "--no-lock")
	if err != nil {
		return 0, err
	}
	var stats struct {
		TotalSize *int64 `json:"total_size"`
	}
	if err := json.Unmarshal(raw, &stats); err != nil || stats.TotalSize == nil || *stats.TotalSize < 0 {
		return 0, fmt.Errorf("backups: restic's size of the repository is not understood")
	}
	return *stats.TotalSize, nil
}
