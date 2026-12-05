package console_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/console"
	"github.com/darkraise/darkpanel/internal/platform"
)

// arJournal records every entry; hook runs first and may fail the record.
type arJournal struct {
	mu      sync.Mutex
	entries []core.JournalEntry
	hook    func(core.JournalEntry) error
}

func (j *arJournal) Record(_ context.Context, e core.JournalEntry) error {
	if j.hook != nil {
		if err := j.hook(e); err != nil {
			return err
		}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.entries = append(j.entries, e)
	return nil
}

func (j *arJournal) all() []core.JournalEntry {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]core.JournalEntry(nil), j.entries...)
}

type arRig struct {
	files core.ConsoleFiles
	db    *store.DB
	j     *arJournal
	root  string
}

func newArRig(t *testing.T) *arRig {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	m := console.Module()
	set, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(ctx, db, store.MigrateOptions{Side: store.SideAgent, BinaryVersion: "test",
		BackupRoot: filepath.Join(t.TempDir(), "backups"), Keep: 5, Now: time.Now()}, set,
		[]store.MigrationSet{{Module: "console", FS: m.Manifest().Migrations[core.SideAgent]}}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "srv"), 0o750); err != nil {
		t.Fatal(err)
	}
	j := &arJournal{}
	fsys := platform.NewConsoleFiles(platform.ConsoleFilesConfig{Root: root, Binary: "/usr/local/bin/darkpanel", FreeSpace: func(int) (int64, error) { return 1 << 40, nil }})
	env := core.Env{HostID: "h1", DB: db, Clock: coretest.NewFakeClock(time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)), Journal: j, ConsoleFS: fsys,
		Log:       slog.New(slog.DiscardHandler),
		Principal: core.Principal{Actor: "user:ada", UserID: "ada", Scope: core.ScopeAdmin, Source: "198.51.100.7"}}
	fm, ok := m.(core.FileManager)
	if !ok {
		t.Fatal("the console module is no FileManager")
	}
	return &arRig{files: fm.Files(env), db: db, j: j, root: root}
}

func (r *arRig) ops(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.db.Read().QueryRow("SELECT count(*) FROM console_file_ops").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestA12_AFailedIntentJournalUnderACancelledRequestLeavesNoOperationRow(t *testing.T) {
	r := newArRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.j.hook = func(e core.JournalEntry) error {
		if e.Phase == console.PhaseIntent {
			cancel()
			return errors.New("the journal is full")
		}
		return nil
	}
	if err := r.files.Mkdir(ctx, "/srv/newdir"); err == nil {
		t.Fatal("the operation went on after its intent could not be journaled")
	}
	if n := r.ops(t); n != 0 {
		t.Errorf("console_file_ops holds %d rows after the failed intent, want 0", n)
	}
	if _, err := os.Stat(filepath.Join(r.root, "srv", "newdir")); err == nil {
		t.Error("the directory was made although its intent was not journaled")
	}
}

// arCancelReader hands out data and cancels the request after its first read.
type arCancelReader struct {
	cancel context.CancelFunc
	reads  int
}

func (r *arCancelReader) Read(p []byte) (int, error) {
	r.reads++
	if r.reads == 2 {
		r.cancel()
	}
	if r.reads > 200 {
		return 0, io.EOF
	}
	n := min(len(p), 64<<10)
	for i := range n {
		p[i] = 'x'
	}
	return n, nil
}

func TestA24_AnUploadCancelledMidBodyLeavesNoFileAndJournalsAnError(t *testing.T) {
	r := newArRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const size = 8 << 20
	_, err := r.files.Upload(ctx, "/srv/up.bin", &arCancelReader{cancel: cancel}, size)
	if err == nil {
		t.Fatal("an upload whose request was cancelled mid-body succeeded")
	}
	entries, err := os.ReadDir(filepath.Join(r.root, "srv"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("the destination directory holds %q after the cancelled upload", e.Name())
	}
	var results []core.JournalEntry
	for _, e := range r.j.all() {
		if e.Action == "console.file.upload" && e.Phase == console.PhaseResult {
			results = append(results, e)
		}
	}
	if len(results) != 1 || results[0].Result != "error" {
		t.Errorf("result entries %+v; want exactly one with result error", results)
	}
}
