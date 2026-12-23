package audit

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// diskHost is host h1 with a real agent.db, which can be put back to an image
// of it: the journal, its sequence and the epoch are all in that file.
type diskHost struct {
	t       *testing.T
	dir     string
	files   int
	db      *store.DB
	journal *lifecycle.AgentJournal
	epoch   string
	hosts   *epochHosts
	noAck   bool // the acknowledgements of the controller do not arrive
}

func newDiskHost(t *testing.T, hosts *epochHosts) *diskHost {
	h := &diskHost{t: t, dir: t.TempDir(), hosts: hosts}
	h.boot(h.file(), "E1")
	return h
}

func (h *diskHost) file() string {
	h.files++
	return filepath.Join(h.dir, "agent"+strconv.Itoa(h.files)+".db")
}

// boot starts the agent on the disk that holds path, whose journal has epoch.
func (h *diskHost) boot(path, epoch string) {
	h.t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, path)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = db.Close() })
	set, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := store.Migrate(ctx, db, store.MigrateOptions{Side: store.SideAgent, BinaryVersion: "test",
		BackupRoot: path + "-backups", Keep: 5, Now: t0}, set, nil); err != nil {
		h.t.Fatal(err)
	}
	h.db, h.journal, h.epoch = db, lifecycle.NewAgentJournal(db), epoch
	h.hosts.mu.Lock()
	defer h.hosts.mu.Unlock()
	h.hosts.epochs["h1"] = epoch
	h.hosts.clients["h1"] = &coretest.FakeAgent{JournalFunc: h.journal.Entries, AckFunc: func(ctx context.Context, seq int64) error {
		if h.noAck {
			return errors.New("transport: stream reset")
		}
		return h.journal.Ack(ctx, seq)
	}}
}

// image copies the disk as it is and returns what puts the host back to it.
func (h *diskHost) image() (putBack func()) {
	h.t.Helper()
	path, epoch := h.file(), h.epoch
	if _, err := h.db.Writer().Exec("VACUUM INTO ?", path); err != nil {
		h.t.Fatal(err)
	}
	return func() {
		h.t.Helper()
		next := h.file()
		old, err := store.Open(context.Background(), path)
		if err != nil {
			h.t.Fatal(err)
		}
		if _, err := old.Writer().Exec("VACUUM INTO ?", next); err != nil {
			h.t.Fatal(err)
		}
		_ = old.Close()
		h.boot(next, epoch)
	}
}

// The journal of a host that was put back to an older image of its disk goes
// on from there, with the sequence numbers and the epoch it had before. None
// of its entries may be taken for one the log has, and the log says once that
// it happened.
func TestJournalOfAHostPutBackToAnOlderImage(t *testing.T) {
	type world struct {
		*diskHost
		e      *ingestEnv
		sent   *recordingNotifier
		log    *bytes.Buffer
		in     *Ingester
		change int
	}
	restart := func(w *world) {
		w.in = NewIngester(IngesterConfig{Store: w.e.store, Agents: w.hosts, Clock: w.e.clock, Notifier: w.sent,
			Log: slog.New(slog.NewTextHandler(w.log, &slog.HandlerOptions{Level: slog.LevelWarn}))})
	}
	fail := func(w *world, n int) { // n deploys that failed
		w.t.Helper()
		for range n {
			w.change++
			w.e.clock.Advance(1)
			err := w.db.Write(context.Background(), func(tx *sql.Tx) error {
				return w.journal.Append(context.Background(), tx, core.JournalEntry{At: w.e.clock.Now(), Actor: "user:u1",
					Action: "stacks.stack.deploy", Version: 1, Phase: "apply", ChangeID: "c" + strconv.Itoa(w.change),
					Result: "error", ErrorCode: "stacks.restricted"})
			})
			if err != nil {
				w.t.Fatal(err)
			}
		}
	}
	read := func(w *world) {
		w.t.Helper()
		if err := w.in.IngestHost(context.Background(), "h1"); err != nil {
			w.t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		run     func(w *world)
		notices int
	}{
		"fewer entries than it lost": {func(w *world) {
			fail(w, 1)
			read(w)
			putBack := w.image()
			fail(w, 5)
			read(w)
			putBack()
			read(w)
			fail(w, 3)
			read(w)
			fail(w, 1)
		}, 1},
		"more entries than it lost before it is read": {func(w *world) {
			read(w)
			putBack := w.image()
			fail(w, 2)
			read(w)
			putBack()
			fail(w, 4)
		}, 1},
		"a controller that restarts meanwhile": {func(w *world) {
			putBack := w.image()
			fail(w, 3)
			read(w)
			putBack()
			fail(w, 1)
			restart(w)
			read(w)
			restart(w)
		}, 1},
		"an entry of the image that the log has": {func(w *world) {
			fail(w, 1)
			putBack := w.image()
			read(w)
			fail(w, 2)
			read(w)
			putBack()
			fail(w, 1)
		}, 1},
		"more than a page of such entries": {func(w *world) {
			fail(w, journalPage+3)
			putBack := w.image()
			fail(w, 4)
			read(w)
			putBack()
			fail(w, 2)
		}, 1},
		"an acknowledgement that got lost": {func(w *world) {
			fail(w, 2)
			putBack := w.image()
			fail(w, 2)
			read(w)
			putBack()
			fail(w, 1)
			w.noAck = true
			read(w)
			w.noAck = false
			read(w)
			w.noAck = true
			fail(w, 1)
			read(w)
			w.noAck = false
			restart(w)
		}, 1},
		"twice to the same image": {func(w *world) {
			putBack := w.image()
			for range 2 {
				fail(w, 2)
				read(w)
				putBack()
			}
			fail(w, 1)
		}, 2},
		"to one from before it was rebuilt": {func(w *world) {
			putBack := w.image()
			fail(w, 3)
			read(w)
			w.boot(w.file(), "E2")
			fail(w, 5)
			read(w)
			putBack()
			fail(w, 1)
		}, 1},
		"to one that lacks no entry": {func(w *world) {
			fail(w, 2)
			read(w)
			putBack := w.image()
			putBack()
			fail(w, 2)
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			e, hosts := newIngestEnv(t), newEpochHosts()
			addHost(t, e.db, "h1")
			w := &world{diskHost: newDiskHost(t, hosts), e: e, sent: &recordingNotifier{}, log: &bytes.Buffer{}}
			restart(w)
			c.run(w)
			read(w)

			var want, stored, sent []string
			for i := range w.change {
				want = append(want, "c"+strconv.Itoa(i+1))
			}
			notices := 0
			for before := ""; ; {
				page, next := list(t, e.store, core.AuditQuery{HostID: "h1", Limit: MaxListLimit, Before: before})
				for _, a := range page {
					if a.ErrorCode == "journal.put_back" {
						notices++
						continue
					}
					stored = append(stored, a.ChangeID)
				}
				if before = next; next == "" {
					break
				}
			}
			slices.Reverse(stored)
			for _, ev := range w.sent.events {
				sent = append(sent, ev.Facts.ChangeID)
			}
			if !slices.Equal(stored, want) {
				t.Errorf("the log has %v, want each of %v once", stored, want)
			}
			if len(want) <= maxNotices && !slices.Equal(sent, want) {
				t.Errorf("notified of %v, want each of %v once", sent, want)
			}
			if got := strings.Count(w.log.String(), "older image"); notices != c.notices || got != c.notices {
				t.Errorf("%d audit entries and %d warnings say that the host was put back, want %d:\n%s", notices, got, c.notices, w.log)
			}
			if left, err := w.journal.Entries(context.Background(), 0, 0); err != nil || len(left) != 0 {
				t.Errorf("%d entries left in the host's journal, %v; want all acknowledged", len(left), err)
			}
			if got := ingestStatus(t, e.db, "h1"); !strings.HasSuffix(got, "<null>") {
				t.Errorf("ingestion status = %q, want no error", got)
			}
		})
	}
}
