package backups

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core/store"
)

// LastCovering answers when a backup run last took a successful snapshot
// of every one of paths and volumes: for each, the start of the newest run
// with a succeeded snapshot that covers it, and of those times the oldest,
// since that is how old the least recent copy is. ok is false when one of
// them was never covered, or when both lists are empty.
//
// A files snapshot covers a path when its sources name the path or a
// directory above it, and a volume when they name the volume; a stop-marked
// volume's own snapshot covers that volume. A plan's excludes are not
// looked at, and a snapshot retention has since forgotten still counts: the
// answer says what a run copied, not what a restore would find today.
func LastCovering(ctx context.Context, db *store.DB, paths, volumes []string) (at time.Time, ok bool, err error) {
	want := map[string][]string{}
	for _, p := range paths {
		for dir := path.Clean(p); dir != "/" && dir != "."; dir = path.Dir(dir) {
			want[p] = append(want[p], dir)
		}
	}
	for _, v := range volumes {
		want["volume "+v] = []string{"volume " + v}
	}
	if len(want) == 0 {
		return time.Time{}, false, nil
	}
	rows, err := db.Read().QueryContext(ctx, "SELECT started_at, snapshots_json FROM backups_runs ORDER BY started_at DESC, id DESC")
	if err != nil {
		return time.Time{}, false, fmt.Errorf("backups: read the runs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() && len(want) > 0 {
		var started, record string
		if err := rows.Scan(&started, &record); err != nil {
			return time.Time{}, false, fmt.Errorf("backups: read a run: %w", err)
		}
		var snaps []SnapshotRun
		if err := json.Unmarshal([]byte(record), &snaps); err != nil {
			return time.Time{}, false, fmt.Errorf("backups: read the snapshots of the run of %s: %w", started, err)
		}
		var sources []string
		for _, s := range snaps {
			if s.State == RunSucceeded && (s.Kind == "files" || s.Kind == "volume") {
				// A files snapshot's source is its sources joined by ", ".
				sources = append(sources, strings.Split(s.Source, ", ")...)
			}
		}
		for item, names := range want {
			if !slices.ContainsFunc(names, func(n string) bool { return slices.Contains(sources, n) }) {
				continue
			}
			// Runs come newest first, so the first that covers an item is its
			// last, and the last item found has the oldest copy.
			if at, err = time.Parse(timeFormat, started); err != nil {
				return time.Time{}, false, fmt.Errorf("backups: the start of a run: %w", err)
			}
			delete(want, item)
		}
	}
	if err := rows.Err(); err != nil {
		return time.Time{}, false, fmt.Errorf("backups: read the runs: %w", err)
	}
	if len(want) > 0 {
		return time.Time{}, false, nil
	}
	return at, true, nil
}
