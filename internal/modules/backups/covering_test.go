package backups

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLastCovering(t *testing.T) {
	ctx := context.Background()
	r := newRunRig(t)
	const data = "/var/lib/darkpanel-data/stacks/shop/data"
	n := 0
	add := func(at time.Time, snaps ...SnapshotRun) {
		t.Helper()
		record, err := json.Marshal(snaps)
		if err != nil {
			t.Fatal(err)
		}
		n++
		r.exec(`INSERT INTO backups_runs (id, plan, started_at, ended_at, state, snapshots_json) VALUES (?, 'nightly', ?, ?, 'partial', ?)`,
			fmt.Sprintf("01JE00000000000000000000%02d", n), at.Format(timeFormat), at.Add(time.Minute).Format(timeFormat), string(record))
	}
	covering := func(paths, volumes []string) (time.Time, bool) {
		t.Helper()
		c, ok, err := LastCovering(ctx, r.db, paths, volumes)
		if err != nil {
			t.Fatal(err)
		}
		return c.At, ok
	}
	day := func(d int) time.Time { return agentT0.Add(time.Duration(d) * 24 * time.Hour) }

	if at, ok := covering([]string{data}, []string{"shop_db"}); ok {
		t.Fatalf("with no run the answer is %s, want never", at)
	}
	add(day(1), SnapshotRun{Kind: "files", Source: "/srv, " + data + ", volume shop_db", State: RunSucceeded})
	add(day(2), SnapshotRun{Kind: "files", Source: "/var/lib/darkpanel-data/stacks, volume other", State: RunSucceeded})
	add(day(3), SnapshotRun{Kind: "volume", Source: "volume shop_cache", State: RunSucceeded})
	// Later runs that must not count: a failed and a partial snapshot of the
	// same sources, a database dump, a sibling path and a longer volume name.
	add(day(4), SnapshotRun{Kind: "files", Source: data + ", volume shop_db", State: RunFailed},
		SnapshotRun{Kind: "volume", Source: "volume shop_cache", State: RunPartial})
	add(day(5), SnapshotRun{Kind: "db", Source: "volume shop_db", State: RunSucceeded},
		SnapshotRun{Kind: "files", Source: data + "-old, /var/lib/darkpanel-data/stacks/sho, volume shop_db2", State: RunSucceeded})

	for _, c := range []struct {
		name    string
		paths   []string
		volumes []string
		want    time.Time
		ok      bool
	}{
		{"a path under a later parent source", []string{data}, nil, day(2), true},
		{"a volume in a files snapshot", nil, []string{"shop_db"}, day(1), true},
		{"a stop-marked volume", nil, []string{"shop_cache"}, day(3), true},
		{"the oldest of several", []string{data}, []string{"shop_db", "shop_cache"}, day(1), true},
		{"one item never covered", []string{data}, []string{"shop_db", "shop_logs"}, time.Time{}, false},
		{"a path no source holds", []string{"/var/lib/darkpanel-data/other"}, nil, time.Time{}, false},
		{"nothing asked", nil, nil, time.Time{}, false},
	} {
		at, ok := covering(c.paths, c.volumes)
		if ok != c.ok || !at.Equal(c.want) {
			t.Errorf("%s: %s, %v; want %s, %v", c.name, at, ok, c.want, c.ok)
		}
	}
}

// The excludes a run had can keep what is asked for out of its snapshot: such a
// run is no copy of it. Of a copy that may lack parts the answer says which
// patterns can have left them out.
func TestLastCoveringLooksAtTheExcludes(t *testing.T) {
	r := newRunRig(t)
	oldEval := evalSymlinks
	evalSymlinks = func(p string) (string, error) {
		if rest, ok := strings.CutPrefix(p, "/srv"); ok {
			return "/mnt/big" + rest, nil
		}
		return p, nil
	}
	t.Cleanup(func() { evalSymlinks = oldEval })
	in := validPlan("a")
	in.Sources = Sources{Paths: []string{"/srv/stacks"}, Volumes: []VolumeSource{{Name: "appdata"}}}
	r.apply("create", in)
	last := r.mustRun("a")
	const data = "/srv/stacks/shop/data"
	whole := func(patterns ...string) []string { return patterns }
	for _, c := range []struct {
		excludes []string
		except   []string // nil when the run has nothing of data
	}{
		{whole("*.tmp", "/srv/stacks/other/data", "/srv/stacks/*/data/cache"), whole("*.tmp", "/srv/stacks/*/data/cache")},
		{whole("/srv/stacks/shop/*", "!/srv/stacks/shop/data"), whole("/srv/stacks/shop/*", "!/srv/stacks/shop/data")},
		{whole("/mnt/big/stacks/shop/data/cache"), whole("/mnt/big/stacks/shop/data/cache")},
		{whole("data"), nil},
		{whole("data/*"), nil},
		{whole("/srv/stacks/*/data"), nil},
		{whole("/mnt/big/stacks/shop/data"), nil},
		// restic does not look into a directory that is left out.
		{whole("shop", "!/srv/stacks/shop/data"), nil},
	} {
		in.Excludes = c.excludes
		r.apply("update", in)
		r.clock.Advance(time.Hour)
		rec := r.mustRun("a")
		if c.except != nil {
			last = rec
		}
		got, ok, err := LastCovering(context.Background(), r.db, []string{data}, nil)
		if err != nil || !ok || stamp(got.At) != last.Start || c.except != nil && !slices.Equal(got.Except, c.except) {
			t.Errorf("with excludes %q: %s, except %q, %v, %v; want the run of %s, except %q", c.excludes, stamp(got.At), got.Except, ok, err, last.Start, c.except)
		}
		got, ok, err = LastCovering(context.Background(), r.db, nil, []string{"appdata"})
		if err != nil || !ok || stamp(got.At) != rec.Start || !slices.Equal(got.Except, c.excludes) {
			t.Errorf("a volume, with excludes %q: %s, except %q, %v, %v; want the run of %s and all of them", c.excludes, stamp(got.At), got.Except, ok, err, rec.Start)
		}
	}
}
