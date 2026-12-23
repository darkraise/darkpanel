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

// Covering is what LastCovering finds: when the copy was made, and the exclude
// patterns that can have left parts out of it.
type Covering struct {
	At     time.Time
	Except []string
}

// LastCovering answers when a backup run last took a successful snapshot
// of every one of paths and volumes: for each, the start of the newest run
// with a succeeded snapshot that covers it, and of those times the oldest,
// since that is how old the least recent copy is. ok is false when one of
// them was never covered, or when both lists are empty.
//
// A files snapshot covers a path when its sources name the path or a
// directory above it and the run's excludes did not leave all of it out, and a
// volume when they name the volume; a stop-marked volume's own snapshot covers
// that volume. A snapshot retention has since forgotten still counts: the
// answer says what a run copied, not what a restore would find today.
func LastCovering(ctx context.Context, db *store.DB, paths, volumes []string) (last Covering, ok bool, err error) {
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
		return Covering{}, false, nil
	}
	rows, err := db.Read().QueryContext(ctx, "SELECT started_at, snapshots_json, excludes_json FROM backups_runs ORDER BY started_at DESC, id DESC")
	if err != nil {
		return Covering{}, false, fmt.Errorf("backups: read the runs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() && len(want) > 0 {
		var started, record, excluded string
		if err := rows.Scan(&started, &record, &excluded); err != nil {
			return Covering{}, false, fmt.Errorf("backups: read a run: %w", err)
		}
		var snaps []SnapshotRun
		if err := json.Unmarshal([]byte(record), &snaps); err != nil {
			return Covering{}, false, fmt.Errorf("backups: read the snapshots of the run of %s: %w", started, err)
		}
		var excludes []string
		if err := json.Unmarshal([]byte(excluded), &excludes); err != nil {
			return Covering{}, false, fmt.Errorf("backups: read the excludes of the run of %s: %w", started, err)
		}
		var sources []string
		for _, s := range snaps {
			if s.State == RunSucceeded && (s.Kind == "files" || s.Kind == "volume") {
				sources = append(sources, sourceNames(s.Source)...)
			}
		}
		for item, names := range want {
			i := slices.IndexFunc(names, func(n string) bool { return slices.Contains(sources, n) })
			if i < 0 || passedOver(excludes, names[:i], item) {
				continue
			}
			// Runs come newest first, so the first that covers an item is its
			// last, and the last item found has the oldest copy.
			if last.At, err = time.Parse(timeFormat, started); err != nil {
				return Covering{}, false, fmt.Errorf("backups: the start of a run: %w", err)
			}
			for _, x := range excludes {
				if !slices.Contains(last.Except, x) && concerns(x, item) {
					last.Except = append(last.Except, x)
				}
			}
			delete(want, item)
		}
	}
	if err := rows.Err(); err != nil {
		return Covering{}, false, fmt.Errorf("backups: read the runs: %w", err)
	}
	if len(want) > 0 {
		return Covering{}, false, nil
	}
	return last, true, nil
}

// placeNow is the directory dir with where it really is today; one that is gone
// is taken at its word.
func placeNow(dir string) place {
	target, err := evalSymlinks(dir)
	if err != nil {
		target = dir
	}
	return place{named: dir, real: target}
}

// passedOver reports whether patterns keep all of item out of a snapshot. below
// are the directories under its source down to item, none when item is the
// source: restic looks into no other directory that the patterns take. They
// never take a whole volume, since a plan is refused that leaves out a source.
func passedOver(patterns, below []string, item string) bool {
	return slices.ContainsFunc(below, func(dir string) bool { return takes(patterns, placeNow(dir)) }) ||
		path.IsAbs(item) && emptiedBy(patterns, placeNow(item)) >= 0
}

// concerns reports whether pattern x can match in item. Where a volume was is
// not on record, so every pattern may.
func concerns(x, item string) bool {
	return !path.IsAbs(item) || len(restsAt(strings.TrimPrefix(x, "!"), placeNow(item))) > 0
}
