package notify

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// A controller that stored the same automatic failure twice, before its key
// was unique, still migrates: the first event stays, with its deliveries.
func TestAutomaticKeyMigrationDropsRepeats(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := store.Open(ctx, filepath.Join(dir, "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	coreSet, err := store.CoreMigrations(store.SideController)
	if err != nil {
		t.Fatal(err)
	}
	full := Module().Manifest().Migrations[core.SideController]
	const first = "0001_notify.sql"
	body, err := fs.ReadFile(full, first)
	if err != nil {
		t.Fatal(err)
	}
	migrate := func(files fs.FS) {
		t.Helper()
		res, err := store.Migrate(ctx, db, store.MigrateOptions{Side: store.SideController, BinaryVersion: "test",
			BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: t0}, coreSet, []store.MigrationSet{{Module: ID, FS: files}})
		if err != nil || len(res.Failed) > 0 {
			t.Fatalf("migrate: %v, failed modules %v", err, res.Failed)
		}
	}
	migrate(fstest.MapFS{first: {Data: body}})
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		for _, e := range [][3]string{
			{"e1", core.NotifyStackDeployFailed, "stack.deploy_failed:h1:c1"},
			{"e2", core.NotifyStackDeployFailed, "stack.deploy_failed:h1:c1"},
			{"e3", core.NotifyImageAutoUpdateFailed, "image.auto_update_failed:h1:c2"},
			{"e4", core.NotifyImageAutoUpdateFailed, "image.auto_update_failed:h1:c2"},
			{"e5", core.NotifyRolloutFailed, "rollout.failed:r1"},
			{"e6", core.NotifyRolloutFailed, "rollout.failed:r1"},
		} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO notify_events (id, kind, severity, title, body, dedupe_key, created_at)
				VALUES (?, ?, 'critical', 't', 'b', ?, ?)`, e[0], e[1], e[2], t0.Format(timeFormat)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	migrate(full)
	var kept string
	if err := db.Read().QueryRowContext(ctx, "SELECT group_concat(id, ' ') FROM (SELECT id FROM notify_events ORDER BY id)").Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if want := "e1 e3 e5 e6"; kept != want {
		t.Errorf("events after the migration: %q, want %q", kept, want)
	}
}
