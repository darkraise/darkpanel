package backups

import (
	"context"
	"encoding/json"
	"fmt"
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
		at, ok, err := LastCovering(ctx, r.db, paths, volumes)
		if err != nil {
			t.Fatal(err)
		}
		return at, ok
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
