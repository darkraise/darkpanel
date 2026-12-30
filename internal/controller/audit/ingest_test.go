package audit

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// memJournal is an agent journal in memory behind a coretest.FakeAgent.
type memJournal struct {
	mu      sync.Mutex
	entries []core.JournalEntry
	acks    []int64
	reads   []int64 // the afterSeq of every Journal call
	// entered, when set, receives a value as Journal starts; Journal then
	// waits for release.
	entered chan struct{}
	release chan struct{}
}

func (m *memJournal) add(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	next := int64(1)
	if len(m.entries) > 0 {
		next = m.entries[len(m.entries)-1].Seq + 1
	}
	if len(m.acks) > 0 {
		next = max(next, m.acks[len(m.acks)-1]+1)
	}
	for i := range n {
		m.entries = append(m.entries, journalEntry(next+int64(i), t0.Add(time.Duration(next+int64(i))*time.Second)))
	}
}

func (m *memJournal) agent() *coretest.FakeAgent {
	return &coretest.FakeAgent{
		JournalFunc: func(_ context.Context, afterSeq int64, limit int) ([]core.JournalEntry, error) {
			if m.entered != nil {
				m.entered <- struct{}{}
				<-m.release
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			m.reads = append(m.reads, afterSeq)
			var out []core.JournalEntry
			for _, e := range m.entries {
				if e.Seq > afterSeq && len(out) < limit {
					out = append(out, e)
				}
			}
			return out, nil
		},
		AckFunc: func(_ context.Context, seq int64) error {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.acks = append(m.acks, seq)
			var kept []core.JournalEntry
			for _, e := range m.entries {
				if e.Seq > seq {
					kept = append(kept, e)
				}
			}
			m.entries = kept
			return nil
		},
	}
}

func (m *memJournal) state() (acks, reads []int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]int64(nil), m.acks...), append([]int64(nil), m.reads...)
}

func addHost(t *testing.T, db *store.DB, id string) {
	t.Helper()
	if _, err := db.Writer().Exec(
		"INSERT INTO core_hosts (id, name, is_local, created_at) VALUES (?, ?, 0, '2026-10-17T00:00:00Z')", id, id); err != nil {
		t.Fatal(err)
	}
}

type ingestEnv struct {
	store    *Store
	db       *store.DB
	clock    *coretest.FakeClock
	hosts    coretest.MapHosts
	ingester *Ingester
}

func newIngestEnv(t *testing.T) *ingestEnv {
	t.Helper()
	s, db, clock := newTestStore(t)
	e := &ingestEnv{store: s, db: db, clock: clock, hosts: coretest.MapHosts{}}
	e.ingester = e.newIngester()
	return e
}

func (e *ingestEnv) newIngester() *Ingester {
	return NewIngester(IngesterConfig{Store: e.store, Agents: e.hosts, Clock: e.clock, Log: slog.New(slog.DiscardHandler)})
}

func (e *ingestEnv) host(t *testing.T, id string) *memJournal {
	t.Helper()
	addHost(t, e.db, id)
	m := &memJournal{}
	e.hosts[id] = m.agent()
	return m
}

func cursorOf(t *testing.T, db *store.DB, hostID string) int64 {
	t.Helper()
	var seq int64
	if err := db.Read().QueryRow("SELECT acked_seq FROM core_journal_cursor WHERE host_id = ?", hostID).Scan(&seq); err != nil {
		t.Fatalf("cursor of %s: %v", hostID, err)
	}
	return seq
}

// ingestionOf is the failure of hostID's ingestion that is on record, or "".
func ingestionOf(t *testing.T, e *ingestEnv, hostID string) string {
	t.Helper()
	var msg *string
	if err := e.db.Read().QueryRow("SELECT error FROM core_ingest_status WHERE host_id = ?", hostID).Scan(&msg); err != nil {
		t.Fatal(err)
	}
	if msg == nil {
		return ""
	}
	return *msg
}

func TestIngestHostStoresAdvancesAndAcks(t *testing.T) {
	e := newIngestEnv(t)
	ctx := context.Background()
	m := e.host(t, "h1")
	m.add(3)
	if err := e.ingester.IngestHost(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, e.db, "SELECT count(*) FROM core_audit WHERE host_id = 'h1'"); n != 3 {
		t.Errorf("audit rows = %d, want 3", n)
	}
	if c := cursorOf(t, e.db, "h1"); c != 3 {
		t.Errorf("cursor = %d, want 3", c)
	}
	if err := e.ingester.IngestHost(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	acks, reads := m.state()
	if !reflect.DeepEqual(acks, []int64{3}) || !reflect.DeepEqual(reads, []int64{0, 0}) {
		t.Errorf("acks %v reads %v, want acks [3] and all that the journal holds read twice", acks, reads)
	}
	got, _ := list(t, e.store, core.AuditQuery{HostID: "h1", Limit: 1})
	if len(got) != 1 || got[0].Seq != 3 || got[0].Source != "192.0.2.1" || got[0].HostID != "h1" {
		t.Errorf("newest entry = %+v, want seq 3 of h1 with its source", got)
	}
}

func TestIngestHostReadsEveryPage(t *testing.T) {
	e := newIngestEnv(t)
	m := e.host(t, "h1")
	m.add(2*journalPage + 1)
	if err := e.ingester.IngestHost(context.Background(), "h1"); err != nil {
		t.Fatal(err)
	}
	if n := count(t, e.db, "SELECT count(*) FROM core_audit"); n != 2*journalPage+1 {
		t.Errorf("audit rows = %d, want %d", n, 2*journalPage+1)
	}
	acks, reads := m.state()
	if !reflect.DeepEqual(acks, []int64{2*journalPage + 1}) || !reflect.DeepEqual(reads, []int64{0, journalPage, 2 * journalPage}) {
		t.Errorf("acks %v reads %v, want one ack of the last entry after three pages", acks, reads)
	}
}

func TestIngestReadsLargeEntriesInSmallerPages(t *testing.T) {
	e := newIngestEnv(t)
	m := e.host(t, "h1")
	m.add(journalPage + 60)
	agent := m.agent()
	read, largest := agent.JournalFunc, 100
	agent.JournalFunc = func(ctx context.Context, after int64, limit int) ([]core.JournalEntry, error) {
		if limit > largest {
			return nil, fmt.Errorf("api: GET journal: %w", core.ErrAnswerTooLarge)
		}
		return read(ctx, after, limit)
	}
	e.hosts["h1"] = agent
	if err := e.ingester.IngestHost(context.Background(), "h1"); err != nil {
		t.Fatal(err)
	}
	if got := count(t, e.db, "SELECT count(*) FROM core_audit"); got != journalPage+60 {
		t.Errorf("%d entries, want all %d", got, journalPage+60)
	}

	// One entry alone is too large: that is said and not tried for ever.
	m.add(1)
	largest = 0
	if err := e.ingester.IngestHost(context.Background(), "h1"); err != nil {
		t.Fatal(err)
	}
	if got := ingestionOf(t, e, "h1"); got == "" {
		t.Error("the state of h1 is fine, want the failure")
	}
}

func TestIngestAcksWhatTheLogHasAfterARestart(t *testing.T) {
	e := newIngestEnv(t)
	ctx := context.Background()
	m := e.host(t, "h1")
	m.add(5)
	// A run that stored the entries and stopped before its Ack.
	m.mu.Lock()
	entries := append([]core.JournalEntry(nil), m.entries...)
	m.mu.Unlock()
	if err := e.store.advance(ctx, "h1", "", entries, 5, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := e.newIngester().IngestHost(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	acks, reads := m.state()
	if !reflect.DeepEqual(acks, []int64{5}) || !reflect.DeepEqual(reads, []int64{0}) {
		t.Errorf("acks %v reads %v, want the stored entries read again and acknowledged", acks, reads)
	}
	if n := count(t, e.db, "SELECT count(*) FROM core_audit"); n != 5 {
		t.Errorf("audit rows = %d, want 5", n)
	}
}

func TestIngestRefusesASequenceThatDoesNotAdvance(t *testing.T) {
	e := newIngestEnv(t)
	m := e.host(t, "h1")
	m.add(journalPage)
	e.hosts["h1"] = &coretest.FakeAgent{
		JournalFunc: func(context.Context, int64, int) ([]core.JournalEntry, error) { return m.entries, nil },
	}
	if err := e.ingester.IngestHost(context.Background(), "h1"); err != nil {
		t.Fatalf("IngestHost = %v, want the failure reported, not returned", err)
	}
	if got := ingestStatus(t, e.db, "h1"); !strings.Contains(got, "sequence 1 after 500") {
		t.Errorf("ingestion status = %q, want a refused sequence", got)
	}
}

func TestIngestAllContinuesPastAFailingHost(t *testing.T) {
	e := newIngestEnv(t)
	addHost(t, e.db, "h1") // no agent: the directory answers not_found
	m := e.host(t, "h2")
	m.add(2)
	if err := e.ingester.IngestAll(context.Background()); err != nil {
		t.Fatalf("IngestAll = %v, want each host's failure reported, not returned", err)
	}
	if got, want := ingestStatus(t, e.db, "h1"), "2026-10-17T12:00:00.000000000Z host h1 not found"; got != want {
		t.Errorf("h1 status = %q, want %q", got, want)
	}
	if got, want := ingestStatus(t, e.db, "h2"), "2026-10-17T12:00:00.000000000Z <null>"; got != want {
		t.Errorf("h2 status = %q, want %q", got, want)
	}
	if n := count(t, e.db, "SELECT count(*) FROM core_audit WHERE host_id = 'h2'"); n != 2 {
		t.Errorf("h2 rows = %d, want 2", n)
	}
}

// ingestStatus is hostID's core_ingest_status row as "<since> <error>", with
// <null> for a NULL error, or "<none>" when the host has no row.
func ingestStatus(t *testing.T, db *store.DB, hostID string) string {
	t.Helper()
	var since string
	var msg sql.NullString
	err := db.Read().QueryRow("SELECT since, error FROM core_ingest_status WHERE host_id = ?", hostID).Scan(&since, &msg)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "<none>"
	case err != nil:
		t.Fatalf("ingestion status of %s: %v", hostID, err)
	}
	if !msg.Valid {
		return since + " <null>"
	}
	return since + " " + msg.String
}

// TestIngestReportsEachStateChange: a host's ingestion state is stored and
// logged when it changes, whether the loop or the dispatcher ran the
// ingestion; a repeated failure is logged at debug and keeps the row and its
// since. The row shows a client error's detail, and an internal error only as
// a pointer to the log, so two internal errors log twice but keep one since.
func TestIngestReportsEachStateChange(t *testing.T) {
	e := newIngestEnv(t)
	addHost(t, e.db, "h1")
	var fail error
	e.hosts["h1"] = &coretest.FakeAgent{JournalFunc: func(context.Context, int64, int) ([]core.JournalEntry, error) {
		return nil, fail
	}}
	logs := &logRecords{}
	in := NewIngester(IngesterConfig{Store: e.store, Agents: e.hosts, Clock: e.clock, Log: slog.New(logs)})
	scheduled := func(ctx context.Context) error { return in.IngestAll(ctx) }
	dispatched := func(ctx context.Context) error { return in.IngestHost(ctx, "h1") }
	unreachable, refused := errcode.New(errcode.NotFound, "agent unreachable"), errcode.New(errcode.NotFound, "agent refused")
	locked, noTable := errors.New("open /var/lib/darkpanel/controller.db: database is locked"), errors.New("sql: no such table")
	steps := []struct {
		name   string
		run    func(context.Context) error
		fail   error
		logs   []string
		status string
	}{
		{"first success", scheduled, nil, nil, "2026-10-17T12:00:01.000000000Z <null>"},
		{"first failure", dispatched, unreachable, []string{"WARN audit: journal ingestion failing host=h1"},
			"2026-10-17T12:00:02.000000000Z agent unreachable"},
		{"the same failure", scheduled, unreachable, []string{"DEBUG audit: journal ingestion still failing host=h1"},
			"2026-10-17T12:00:02.000000000Z agent unreachable"},
		{"another failure", dispatched, refused, []string{"WARN audit: journal ingestion failing host=h1"},
			"2026-10-17T12:00:04.000000000Z agent refused"},
		{"an internal failure", scheduled, locked, []string{"WARN audit: journal ingestion failing host=h1"},
			"2026-10-17T12:00:05.000000000Z internal error; see the controller log"},
		{"another internal failure", dispatched, noTable, []string{"WARN audit: journal ingestion failing host=h1"},
			"2026-10-17T12:00:05.000000000Z internal error; see the controller log"},
		{"recovery", scheduled, nil, []string{"INFO audit: journal ingestion recovered host=h1"},
			"2026-10-17T12:00:07.000000000Z <null>"},
		{"another success", dispatched, nil, nil, "2026-10-17T12:00:07.000000000Z <null>"},
	}
	for _, s := range steps {
		e.clock.Advance(time.Second)
		fail = s.fail
		before := len(logs.lines())
		if err := s.run(context.Background()); err != nil {
			t.Fatalf("%s: %v, want the result reported, not returned", s.name, err)
		}
		if got := logs.lines()[before:]; !slices.Equal(got, s.logs) {
			t.Errorf("%s: logs = %q, want %q", s.name, got, s.logs)
		}
		if got := ingestStatus(t, e.db, "h1"); got != s.status {
			t.Errorf("%s: status = %q, want %q", s.name, got, s.status)
		}
	}
}

func TestIngestRestartKeepsTheSinceOfAnUnchangedFailure(t *testing.T) {
	e := newIngestEnv(t)
	ctx := context.Background()
	addHost(t, e.db, "h1") // no agent: the directory answers not_found
	if err := e.ingester.IngestHost(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	const want = "2026-10-17T12:00:00.000000000Z host h1 not found"
	if got := ingestStatus(t, e.db, "h1"); got != want {
		t.Fatalf("status before the restart = %q, want %q", got, want)
	}
	e.clock.Advance(time.Minute)
	if err := e.newIngester().IngestHost(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	if got := ingestStatus(t, e.db, "h1"); got != want {
		t.Errorf("status after the restart = %q, want %q", got, want)
	}
}

func TestIngesterRunsEveryIntervalUntilStopped(t *testing.T) {
	e := newIngestEnv(t)
	m := e.host(t, "h1")
	e.ingester.Start()
	t.Cleanup(e.ingester.Stop)
	e.ingester.Start() // a second Start arms nothing more
	if p := e.clock.Pending(); p != 1 {
		t.Fatalf("armed timers = %d, want 1", p)
	}
	m.add(1)
	e.clock.Advance(IngestInterval)
	m.add(1)
	e.clock.Advance(IngestInterval)
	if n := count(t, e.db, "SELECT count(*) FROM core_audit"); n != 2 {
		t.Errorf("audit rows after two intervals = %d, want 2", n)
	}
	e.ingester.Stop()
	m.add(1)
	e.clock.Advance(IngestInterval)
	if n := count(t, e.db, "SELECT count(*) FROM core_audit"); n != 2 {
		t.Errorf("audit rows after Stop = %d, want 2", n)
	}
	if p := e.clock.Pending(); p != 0 {
		t.Errorf("armed timers after Stop = %d, want 0", p)
	}
	if err := e.ingester.IngestHost(context.Background(), "h1"); err != nil {
		t.Errorf("IngestHost after Stop = %v, want nil", err)
	}
	if _, reads := m.state(); len(reads) != 2 {
		t.Errorf("journal reads = %v, want none after Stop", reads)
	}
}

// A host decides when it answers for its journal. That is read at every tick
// for the other hosts, and at once after a change of theirs.
func TestAMuteHostHoldsUpNoOther(t *testing.T) {
	e := newIngestEnv(t)
	mute, other := e.host(t, "h1"), e.host(t, "h2")
	mute.entered, mute.release = make(chan struct{}), make(chan struct{})
	e.ingester.Start()
	t.Cleanup(e.ingester.Stop)
	release := sync.OnceFunc(func() { close(mute.release) })
	t.Cleanup(release)
	stored := func(want int, when string) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			n := count(t, e.db, "SELECT count(*) FROM core_audit WHERE host_id = 'h2'")
			if n == want {
				// A tick passes over a host whose last ingestion still runs.
				j := e.ingester.journal("h2")
				j.mu.Lock()
				defer j.mu.Unlock()
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s h2 has %d audit rows, want %d", when, n, want)
			}
		}
	}
	other.add(1)
	go e.clock.Advance(IngestInterval)
	select {
	case <-mute.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the journal of h1 was never asked for")
	}
	stored(1, "beside the mute host")
	other.add(1)
	go e.clock.Advance(IngestInterval)
	stored(2, "at the next tick")
	other.add(1)
	done := make(chan error, 1)
	go func() { done <- e.ingester.IngestHost(context.Background(), "h2") }()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the journal of h2 waits for h1")
	}
	stored(3, "after a change")
	release()
	e.ingester.Stop()
	if _, reads := mute.state(); len(reads) != 1 {
		t.Errorf("h1 was asked for its journal %d times at once, want once", len(reads))
	}
}

func TestStopWaitsForARunningIngestion(t *testing.T) {
	e := newIngestEnv(t)
	m := e.host(t, "h1")
	m.entered, m.release = make(chan struct{}), make(chan struct{})
	e.ingester.Start()
	go e.clock.Advance(IngestInterval)
	select {
	case <-m.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the ingestion never reached the journal")
	}
	stopped := make(chan struct{})
	go func() {
		e.ingester.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
		t.Error("Stop returned while an ingestion was running")
	case <-time.After(50 * time.Millisecond):
	}
	close(m.release)
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return after the ingestion finished")
	}
}

func TestIngestPassesStoredEntriesToOnEntries(t *testing.T) {
	e := newIngestEnv(t)
	ctx := context.Background()
	var seqs []int64
	var stored []int
	e.ingester = NewIngester(IngesterConfig{
		Store: e.store, Agents: e.hosts, Clock: e.clock, Log: slog.New(slog.DiscardHandler),
		OnEntries: func(hostID string, entries []core.JournalEntry) {
			if hostID != "h1" {
				t.Errorf("OnEntries for host %s, want h1", hostID)
			}
			stored = append(stored, count(t, e.db, "SELECT count(*) FROM core_audit WHERE host_id = 'h1'"))
			for _, en := range entries {
				seqs = append(seqs, en.Seq)
			}
		},
	})
	m := e.host(t, "h1")
	m.add(3)
	if err := e.ingester.IngestHost(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	if err := e.ingester.IngestHost(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seqs, []int64{1, 2, 3}) || !reflect.DeepEqual(stored, []int{3}) {
		t.Errorf("OnEntries saw seqs %v with %v audit rows stored, want [1 2 3] once, after all 3 were stored", seqs, stored)
	}
}

// The lifecycle core's journal values reach core_audit through the real
// Store: its CHECK lists were widened by controller/0010_audit_phases.sql.
func TestIngestStoresTheLifecyclePhasesAndResults(t *testing.T) {
	e := newIngestEnv(t)
	ctx := context.Background()
	m := e.host(t, "h1")
	undo := journalEntry(1, t0.Add(time.Second))
	undo.Phase = "undo"
	override := journalEntry(2, t0.Add(2*time.Second))
	override.Phase, override.Result = "revert", "override"
	watchdog := journalEntry(3, t0.Add(3*time.Second))
	watchdog.Phase, watchdog.Result, watchdog.ErrorCode = "revert-watchdog", "error", "core.deadline_exceeded"
	m.mu.Lock()
	m.entries = append(m.entries, undo, override, watchdog)
	m.mu.Unlock()
	if err := e.ingester.IngestHost(ctx, "h1"); err != nil {
		t.Fatal(err)
	}
	got, _, err := e.store.List(ctx, core.AuditQuery{HostID: "h1"})
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]string{}
	for _, en := range got {
		results[en.Phase] = en.Result
	}
	want := map[string]string{"undo": "ok", "revert": "override", "revert-watchdog": "error"}
	if !reflect.DeepEqual(results, want) {
		t.Errorf("stored phase results = %v, want %v", results, want)
	}
}

// recordingNotifier keeps every event it is given but those about refuse.
type recordingNotifier struct {
	events []core.NotifyEvent
	refuse string
}

func (r *recordingNotifier) Emit(_ context.Context, _ *sql.Tx, e core.NotifyEvent) error {
	if r.refuse != "" && e.Facts.Subject == r.refuse {
		return errors.New("refused")
	}
	r.events = append(r.events, e)
	return nil
}

// An automatic change's own kind says that it failed, whoever ended it, and
// change.failed is added only when the change was left needing repair.
func TestNoChangeFailedForAutoActors(t *testing.T) {
	_, db, _ := newTestStore(t)
	ctx := context.Background()
	failed := func(seq int64, change, actor, phase, code, input string) core.JournalEntry {
		e := journalEntry(seq, t0)
		e.ChangeID, e.Actor, e.Phase, e.Action, e.Result, e.ErrorCode = change, actor, phase, "stacks.stack.deploy", "error", code
		e.Input = json.RawMessage(input)
		return e
	}
	const composeFailed, repair = "docker.compose_failed", string(errcode.NeedsRepair)
	entries := []core.JournalEntry{
		failed(1, "c1", core.ActorAutoDeploy, "apply", composeFailed, `{"name":"shop","commit":"c0ffee"}`),
		failed(2, "c2", core.ActorAutoUpdate, "apply", composeFailed, `{"project":"blog","autoDigest":"sha256:1"}`),
		failed(3, "c3", "user:u1", "apply", composeFailed, `{"name":"shop"}`),
		failed(4, "c4", core.ActorAutoUpdate, "apply", repair, `{"name":"pg"}`),
		failed(5, "c5", core.ActorAutoDeploy, "apply", repair, `{"name":"shop"}`),
		failed(6, "c6", "user:u1", "apply", repair, `{"name":"shop"}`),
		// A subject the kind's template refuses may not hold the journal up.
		failed(7, "c7", core.ActorAutoDeploy, "apply", composeFailed, `{"name":"No Such/Name"}`),
		failed(8, "c8", core.ActorAutoDeploy, "apply", composeFailed, `{}`),
	}
	entries[0].NothingLeft = true
	n := &recordingNotifier{refuse: "No Such/Name"}
	if err := db.Write(ctx, func(tx *sql.Tx) error { return notifyEntries(ctx, tx, n, nil, "h1", entries) }); err != nil {
		t.Fatal(err)
	}
	type sent struct{ kind, key, state, subject string }
	var got []sent
	for _, e := range n.events {
		got = append(got, sent{e.Kind, e.DedupeKey, e.Facts.State, e.Facts.Subject})
	}
	want := []sent{
		{core.NotifyStackDeployFailed, "stack.deploy_failed:h1:c1", core.StateReverted, "shop"},
		{core.NotifyImageAutoUpdateFailed, "image.auto_update_failed:h1:c2", core.StateFailed, "blog"},
		{core.NotifyChangeFailed, "change.failed:h1:c3", core.StateFailed, ""},
		{core.NotifyImageAutoUpdateFailed, "image.auto_update_failed:h1:c4", core.StateNeedsRepair, "pg"},
		{core.NotifyChangeFailed, "change.failed:h1:c4", core.StateNeedsRepair, ""},
		{core.NotifyStackDeployFailed, "stack.deploy_failed:h1:c5", core.StateNeedsRepair, "shop"},
		{core.NotifyChangeFailed, "change.failed:h1:c5", core.StateNeedsRepair, ""},
		{core.NotifyChangeFailed, "change.failed:h1:c6", core.StateNeedsRepair, ""},
		{core.NotifyChangeFailed, "change.failed:h1:c7", core.StateFailed, ""},
		{core.NotifyChangeFailed, "change.failed:h1:c8", core.StateFailed, ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("emitted\n%+v\nwant\n%+v", got, want)
	}
}

// The message about a failed change names what it was about and says when nothing
// of it is left, but keeps to itself what only admins may read.
func TestAFailedChangeIsToldByName(t *testing.T) {
	_, db, _ := newTestStore(t)
	ctx := context.Background()
	reg := m12Registry(t)
	entry := func(action, input, object string, nothingLeft bool) core.JournalEntry {
		e := m12Entry(t, reg, 1, "user:u1", action, input, "error", string(errcode.Unavailable))
		e.Object, e.NothingLeft = object, nothingLeft
		return e
	}
	for _, c := range []struct {
		entry          core.JournalEntry
		subject, state string
	}{
		{entry("docker.compose.update", `{"project":"shop"}`, "", true), "shop", core.StateReverted},
		{entry("docker.container.stop", `{"id":"0123"}`, "web", false), "web", core.StateFailed},
		{entry("backups.repo.forget", `{"destination":"D1"}`, "offsite", true), "", core.StateFailed},
		{core.JournalEntry{Action: "of.tomorrow", Version: 1, Phase: "apply", ChangeID: "c1", Result: "error", Input: json.RawMessage(`{"name":"x"}`)}, "", core.StateFailed},
	} {
		n := &recordingNotifier{}
		if err := db.Write(ctx, func(tx *sql.Tx) error { return notifyEntries(ctx, tx, n, reg, "h1", []core.JournalEntry{c.entry}) }); err != nil {
			t.Fatal(err)
		}
		if len(n.events) != 1 || n.events[0].Facts.Subject != c.subject || n.events[0].Facts.State != c.state {
			t.Errorf("%s: emitted %+v, want one about %q that ended %s", c.entry.Action, n.events, c.subject, c.state)
		}
	}
}

// failNth fails the n-th event it is given, once.
type failNth struct {
	recordingNotifier
	n int
}

func (f *failNth) Emit(ctx context.Context, tx *sql.Tx, e core.NotifyEvent) error {
	if f.n--; f.n == 0 {
		return errors.New("the disk is full")
	}
	return f.recordingNotifier.Emit(ctx, tx, e)
}

// A host writes its own journal. Whatever that says, it sends at most
// maxNotices notifications of a kind in a noticeWindow, the last of which says
// so, and every entry is stored.
func TestNoticesOfAHostAreBounded(t *testing.T) {
	ctx := context.Background()
	e := newIngestEnv(t)
	n := &failNth{}
	var log bytes.Buffer
	e.ingester = NewIngester(IngesterConfig{Store: e.store, Agents: e.hosts, Clock: e.clock, Notifier: n,
		Log: slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelWarn}))})
	journals := map[string]*memJournal{"h1": e.host(t, "h1"), "h2": e.host(t, "h2")}
	// ingest gives host's journal count entries of a failed automatic update
	// each and one of a revert by the timer, and answers what was sent, by kind.
	seq := int64(0)
	ingest := func(host string, count int) map[string][]core.NotifyEvent {
		t.Helper()
		m := journals[host]
		m.mu.Lock()
		for i := range count + 1 {
			seq++
			en := journalEntry(seq, e.clock.Now())
			en.ChangeID, en.Actor, en.Phase, en.Result, en.ErrorCode = fmt.Sprintf("c%d", seq), core.ActorAutoUpdate, "apply", "error", "docker.compose_failed"
			en.Input = json.RawMessage(`{"project":"blog"}`)
			if i == count {
				en.Actor, en.Phase, en.Result, en.ErrorCode = lifecycle.ActorRevertTimer, "revert", "ok", ""
			}
			m.entries = append(m.entries, en)
		}
		m.mu.Unlock()
		n.events = nil
		if err := e.ingester.IngestHost(ctx, host); err != nil {
			t.Fatal(err)
		}
		sent := map[string][]core.NotifyEvent{}
		for _, ev := range n.events {
			sent[ev.Kind] = append(sent[ev.Kind], ev)
		}
		return sent
	}
	stored := func(host string) (rows int) {
		t.Helper()
		if err := e.db.Read().QueryRow("SELECT count(*) FROM core_audit WHERE host_id = ?", host).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}

	start := e.clock.Now()
	sent := ingest("h1", 2*journalPage+maxNotices)
	failed := sent[core.NotifyImageAutoUpdateFailed]
	if len(failed) != maxNotices || len(sent) != 2 || len(sent[core.NotifyChangeAutoReverted]) != 1 {
		t.Fatalf("%d notices of failed updates and %d kinds, want %d and the revert's one", len(failed), len(sent), maxNotices)
	}
	for i, ev := range failed {
		want := time.Time{}
		if i == maxNotices-1 {
			want = start.Add(noticeWindow)
		}
		if !ev.Facts.LastUntil.Equal(want) {
			t.Fatalf("notice %d is the last until %s, want %s", i+1, ev.Facts.LastUntil, want)
		}
	}
	if got := stored("h1"); got != 2*journalPage+maxNotices+1 {
		t.Errorf("%d rows of h1 in the audit log, want every entry", got)
	}
	e.clock.Advance(noticeWindow - time.Second)
	if got := ingest("h1", 3); len(got[core.NotifyImageAutoUpdateFailed]) != 0 || len(got[core.NotifyChangeAutoReverted]) != 1 {
		t.Errorf("sent %+v before the day was over, want the revert's alone", got)
	}
	if got := strings.Count(log.String(), "host=h1"); got != 1 {
		t.Errorf("%d warnings about h1, want one:\n%s", got, log.String())
	}
	if got := ingest("h2", 3); len(got[core.NotifyImageAutoUpdateFailed]) != 3 {
		t.Errorf("sent %+v of another host, want all three", got)
	}
	e.clock.Advance(time.Second)
	if got := ingest("h1", 3); len(got[core.NotifyImageAutoUpdateFailed]) != 3 {
		t.Errorf("sent %+v a day later, want all three", got)
	}

	// Entries whose page was not stored are read again, and count once.
	e.clock.Advance(noticeWindow)
	ingest("h2", 1)
	rows := stored("h2")
	n.n = maxNotices // the page's last entry, the revert
	if got := ingest("h2", maxNotices-1); len(got[core.NotifyImageAutoUpdateFailed]) != maxNotices-1 || stored("h2") != rows {
		t.Fatalf("%d notices and %d new rows, want a page that failed at its last entry", len(got[core.NotifyImageAutoUpdateFailed]), stored("h2")-rows)
	}
	if got := ingest("h2", 0); len(got[core.NotifyImageAutoUpdateFailed]) != maxNotices-1 || len(got[core.NotifyChangeAutoReverted]) != 2 {
		t.Errorf("sent %d failed updates and %d reverts when the page is read again, want %d and 2",
			len(got[core.NotifyImageAutoUpdateFailed]), len(got[core.NotifyChangeAutoReverted]), maxNotices-1)
	}
}
