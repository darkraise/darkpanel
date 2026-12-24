package autoupdate

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/store"
)

func testDB(t *testing.T) *store.DB {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	set, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	// The docker module's agent migrations hold this package's tables.
	res, err := store.Migrate(ctx, db, store.MigrateOptions{Side: store.SideAgent, BinaryVersion: "test",
		BackupRoot: filepath.Join(t.TempDir(), "backups"), Keep: 5, Now: time.Now()}, set, []store.MigrationSet{{Module: "docker", FS: os.DirFS("../migrations/agent")}})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Failed) > 0 {
		t.Fatalf("migrations failed: %v", res.Failed[0].Err)
	}
	return db
}

func TestWindowOpen(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skipf("no time zone data: %v", err)
	}
	at := func(hm string) time.Time {
		t0, _ := time.Parse("15:04", hm)
		return time.Date(2026, 12, 12, t0.Hour(), t0.Minute(), 0, 0, berlin)
	}
	night := Window{Start: "02:00", End: "04:00"}
	cross := Window{Start: "23:00", End: "01:00"}
	cases := []struct {
		w    Window
		at   string
		open bool
	}{
		{night, "02:00", true}, {night, "03:59", true}, {night, "04:00", false}, {night, "01:59", false},
		{cross, "00:30", true}, {cross, "23:00", true}, {cross, "01:00", false}, {cross, "22:59", false},
		{Window{}, "02:00", false}, {Window{}, "00:00", false},
	}
	for _, c := range cases {
		if got := Open(c.w, at(c.at)); got != c.open {
			t.Errorf("Open(%v, %s Berlin) = %t, want %t", c.w, c.at, got, c.open)
		}
	}
	// The window is read on the clock's own zone: 02:30 in Berlin is 01:30 UTC.
	if !Open(night, at("02:30")) || Open(night, at("02:30").UTC()) {
		t.Error("the window is not read in the clock's zone")
	}
}

func TestCheck(t *testing.T) {
	for _, w := range []Window{{}, {"02:00", "03:00"}, {"23:30", "00:30"}} {
		if err := Check(w); err != nil {
			t.Errorf("Check(%v) = %v", w, err)
		}
	}
	for w, field := range map[Window]string{
		{"02:00", ""}: "end", {"", "03:00"}: "start", {"2:00", "04:00"}: "start", {"02:00", "24:00"}: "end",
		{"02:00", "02:59"}: "end", {"23:30", "00:29"}: "end", {"02:00", "02:00"}: "end",
	} {
		var fe *FieldError
		if !errors.As(Check(w), &fe) || fe.Field != field {
			t.Errorf("Check(%v) = %v, want a refusal of %s", w, Check(w), field)
		}
	}
}

func TestAttempts(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	if err := RecordAttempt(ctx, db, Attempt{Project: "shop", Digest: "sha256:a,sha256:b", ChangeID: "c1", Result: Failed, Code: "x"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := Attempted(ctx, db, "shop", "sha256:a,sha256:b"); err != nil || !ok {
		t.Errorf("Attempted(the recorded digest) = %t, %v", ok, err)
	}
	if ok, err := Attempted(ctx, db, "shop", "sha256:c"); err != nil || ok {
		t.Errorf("Attempted(another digest) = %t, %v", ok, err)
	}
	if err := RecordAttempt(ctx, db, Attempt{Project: "shop", Digest: "sha256:c", ChangeID: "c2", Result: Succeeded, At: "2026-12-12T02:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	a, ok, err := LastAttempt(ctx, db, "shop")
	want := Attempt{Project: "shop", Digest: "sha256:c", ChangeID: "c2", Result: Succeeded, At: "2026-12-12T02:00:00Z"}
	if err != nil || !ok || a != want {
		t.Errorf("LastAttempt = %+v, %t, %v; want the second record, which replaced the first", a, ok, err)
	}
	if ok, _ := Attempted(ctx, db, "shop", "sha256:a,sha256:b"); ok {
		t.Error("the replaced attempt still counts")
	}
}

func TestAttemptCovers(t *testing.T) {
	a := Attempt{Digest: "sha256:a,sha256:b"}
	for digests, want := range map[string]bool{
		"sha256:a,sha256:b": true, "sha256:a": true, "sha256:b": true, "": true,
		"sha256:a,sha256:c": false, "sha256:c": false, "sha256:": false,
	} {
		if got := a.Covers(digests); got != want {
			t.Errorf("an attempt for %q covers %q: %t, want %t", a.Digest, digests, got, want)
		}
	}
	if (Attempt{}).Covers("sha256:a") {
		t.Error("an attempt without a digest covers one")
	}
}

func TestFailAttempt(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	started := Attempt{Project: "shop", Digest: "sha256:a", ChangeID: "c1", Result: Started, At: "2026-12-12T02:00:00Z"}
	if err := RecordAttempt(ctx, db, started); err != nil {
		t.Fatal(err)
	}
	last := func() Attempt {
		t.Helper()
		a, _, err := LastAttempt(ctx, db, "shop")
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	// A change that recorded no attempt was no automatic update.
	for _, change := range []string{"c0", ""} {
		if err := FailAttempt(ctx, db, "shop", change, "unavailable", "2026-12-12T02:05:00Z"); err != nil {
			t.Fatal(err)
		}
		if a := last(); a != started {
			t.Errorf("after change %q failed the attempt is %+v, want c1's untouched", change, a)
		}
	}
	if err := FailAttempt(ctx, db, "shop", "c1", "unavailable", "2026-12-12T02:05:00Z"); err != nil {
		t.Fatal(err)
	}
	want := Attempt{Project: "shop", Digest: "sha256:a", ChangeID: "c1", Result: Failed, Code: "unavailable", At: "2026-12-12T02:05:00Z"}
	if a := last(); a != want {
		t.Errorf("after c1 failed the attempt is %+v, want %+v", a, want)
	}
}

func TestForgetProject(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	for _, p := range []string{"shop", "blog"} {
		if err := SetWindow(ctx, db, p, Window{Start: "02:00", End: "04:00"}); err != nil {
			t.Fatal(err)
		}
		if err := RecordAttempt(ctx, db, Attempt{Project: p, Digest: "sha256:" + p, Result: Succeeded}); err != nil {
			t.Fatal(err)
		}
	}
	forget := func() error {
		return db.Write(ctx, func(tx *sql.Tx) error { return Forget(ctx, tx, "shop") })
	}
	if err := forget(); err != nil {
		t.Fatal(err)
	}
	if w, err := GetWindow(ctx, db, "shop"); err != nil || !w.Off() {
		t.Errorf("shop's window after Forget = %v, %v", w, err)
	}
	if ok, err := Attempted(ctx, db, "shop", "sha256:shop"); err != nil || ok {
		t.Errorf("shop's attempt after Forget = %t, %v", ok, err)
	}
	if w, _ := GetWindow(ctx, db, "blog"); w != (Window{Start: "02:00", End: "04:00"}) {
		t.Errorf("blog's window = %v", w)
	}
	if ok, _ := Attempted(ctx, db, "blog", "sha256:blog"); !ok {
		t.Error("blog's attempt is gone")
	}
	if err := forget(); err != nil {
		t.Errorf("a second Forget = %v", err)
	}
	if err := SetWindow(ctx, db, "blog", Window{}); err != nil {
		t.Fatal(err)
	}
	if ws, err := Windows(ctx, db); err != nil || len(ws) != 0 {
		t.Errorf("windows after turning blog off = %v, %v", ws, err)
	}
}
