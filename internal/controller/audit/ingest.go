package audit

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
)

// IngestInterval is how often a started Ingester reads every host's journal
// (spec section 20).
const IngestInterval = 5 * time.Second

// IngestTimeout bounds one host's ingestion, so an agent that stops
// answering holds up neither the other hosts nor the loop.
const IngestTimeout = 30 * time.Second

// journalPage is how many journal entries one Journal call asks for.
const journalPage = 500

// ingestFailure is a failure whose text is safe for any read-scope client.
type ingestFailure struct{ msg string }

func (f *ingestFailure) Error() string { return f.msg }

// errIngestTimeout ends a host's ingestion that IngestTimeout cut short.
var errIngestTimeout = &ingestFailure{"audit: ingestion exceeded " + IngestTimeout.String()}

// errOffline ends the ingestion of a host that answered host.offline: it is
// skipped, and its ingestion state stays as it was.
var errOffline = errors.New("audit: host offline")

// Epochs reports the journal epoch each host's agent said its last Hello
// with; *dispatch.Hosts implements it. With a directory that does not, every
// journal is in the empty epoch.
type Epochs interface {
	JournalEpoch(hostID string) string
}

// ingestState is the result of a host's last ingestion: failing with
// message, or succeeding. cause is the full error text, which the log shows
// and core_ingest_status does not.
type ingestState struct {
	failing bool
	cause   string
	message string
}

// clientMessage is the text of err that core_ingest_status shows to any
// read-scope client: an ingestFailure's text, the detail of a client error,
// or a pointer to the log, since the cause of an internal error can name
// paths and queries.
func clientMessage(err error) string {
	var f *ingestFailure
	if errors.As(err, &f) {
		return f.msg
	}
	var coded *errcode.Error
	if errors.As(err, &coded) && coded.Code.Status() < 500 && coded.Detail != "" {
		return coded.Detail
	}
	return "internal error; see the controller log"
}

// IngesterConfig wires an Ingester.
type IngesterConfig struct {
	Store  *Store             // the controller's audit log, whose database lists the hosts
	Agents core.HostDirectory // the agents whose journals are read; see Epochs
	Clock  core.Clock
	Log    *slog.Logger
	// OnEntries, when set, receives each page of a host's journal entries
	// once they are stored. It runs under the host's ingestion lock, so it must
	// return quickly, and for several hosts at once.
	OnEntries func(hostID string, entries []core.JournalEntry)
	// Notifier records the notifications of the stored entries in their
	// write transaction (M10 spec section 4); nil records nothing.
	Notifier core.Notifier
}

// Ingester copies agent journals into core_audit (ADR 0003, spec section
// 11): it reads the entries after the host's core_journal_cursor, stores them
// with the cursor in one transaction, and then acknowledges the cursor so the
// agent deletes them. When the agent reports a journal epoch other than the
// cursor's, the cursor starts again at (epoch, 0). A host that answers
// host.offline is skipped, and each host's ingestion ends after
// IngestTimeout on the configured clock. Each host's result is reported, in
// core_ingest_status and the log, whichever method ran it. Its methods are
// safe for concurrent use; the ingestions of one host run one at a time, and
// no host waits for another.
type Ingester struct {
	cfg IngesterConfig

	mu      sync.Mutex // guards the fields below; never held while a host is asked
	hosts   map[string]*hostJournal
	timer   core.Timer
	started bool
	stopped bool
	runs    sync.WaitGroup // the ingestions Stop waits for
}

// hostJournal is what this process knows of one host's journal. mu is held for
// a whole ingestion.
type hostJournal struct {
	mu    sync.Mutex
	acked map[string]int64 // the last sequence acknowledged, by epoch: a sequence starts again in a new one
	state *ingestState     // the last result stored; nil before the first
	sent  hostNotices      // what the journal sent
}

// NewIngester returns an ingester for cfg. Call Start to ingest every
// IngestInterval.
func NewIngester(cfg IngesterConfig) *Ingester {
	return &Ingester{cfg: cfg, hosts: map[string]*hostJournal{}}
}

// Notifier is the notifier the ingester records change notifications with.
func (in *Ingester) Notifier() core.Notifier { return in.cfg.Notifier }

// IngestHost ingests hostID's journal now; the dispatcher calls it after each
// agent apply, confirm and revert. It returns nil: a failure is reported as
// the loop reports it, and the loop retries it. After Stop it does nothing.
func (in *Ingester) IngestHost(ctx context.Context, hostID string) error {
	j := in.journal(hostID)
	j.mu.Lock()
	defer j.mu.Unlock()
	in.ingestHost(ctx, hostID, j)
	return nil
}

// IngestAll ingests the journal of every host in core_hosts, all at once, but
// for those whose last ingestion is still running. A host that fails does not
// stop the others, and its failure is reported, not returned; the error is a
// failure to list the hosts. After Stop it does nothing.
func (in *Ingester) IngestAll(ctx context.Context) error {
	hosts, err := in.hostIDs(ctx)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	for _, id := range hosts {
		wg.Go(func() {
			if j := in.journal(id); j.mu.TryLock() {
				defer j.mu.Unlock()
				in.ingestHost(ctx, id, j)
			}
		})
	}
	wg.Wait()
	return nil
}

// Start ingests every host each IngestInterval until Stop. A second Start
// does nothing.
func (in *Ingester) Start() {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.started || in.stopped {
		return
	}
	in.started = true
	in.timer = in.cfg.Clock.AfterFunc(IngestInterval, in.tick)
}

// Stop ends the loop and waits for the running ingestions to finish. Later
// calls ingest nothing.
func (in *Ingester) Stop() {
	in.mu.Lock()
	in.stopped = true
	if in.timer != nil {
		in.timer.Stop()
	}
	in.mu.Unlock()
	in.runs.Wait()
}

// tick arms the next one first: a host that does not answer must not hold it up.
func (in *Ingester) tick() {
	in.mu.Lock()
	if in.stopped {
		in.mu.Unlock()
		return
	}
	in.timer = in.cfg.Clock.AfterFunc(IngestInterval, in.tick)
	in.mu.Unlock()
	if err := in.IngestAll(context.Background()); err != nil {
		in.cfg.Log.Warn("audit: journal ingestion", "error", err)
	}
}

func (in *Ingester) journal(hostID string) *hostJournal {
	in.mu.Lock()
	defer in.mu.Unlock()
	j := in.hosts[hostID]
	if j == nil {
		j = &hostJournal{acked: map[string]int64{}}
		in.hosts[hostID] = j
	}
	return j
}

// begin reports whether an ingestion may still run, and has Stop wait for it
// until runs.Done.
func (in *Ingester) begin() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	if !in.stopped {
		in.runs.Add(1)
	}
	return !in.stopped
}

func (in *Ingester) hostIDs(ctx context.Context) ([]string, error) {
	rows, err := in.cfg.Store.db.Read().QueryContext(ctx, "SELECT id FROM core_hosts ORDER BY id")
	if err != nil {
		return nil, fmt.Errorf("audit: list hosts: %w", err)
	}
	var hosts []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("audit: list hosts: %w", err)
		}
		hosts = append(hosts, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, fmt.Errorf("audit: list hosts: %w", err)
	}
	return hosts, nil
}

// ingestHost runs under j's lock and reports the result. The deadline runs on
// the configured clock, so tests reach it without waiting.
func (in *Ingester) ingestHost(ctx context.Context, hostID string, j *hostJournal) {
	if !in.begin() {
		return
	}
	defer in.runs.Done()
	run, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := in.cfg.Clock.AfterFunc(IngestTimeout, func() { cancel(errIngestTimeout) })
	defer timer.Stop()
	err := in.ingest(run, hostID, j)
	if errors.Is(err, errOffline) {
		return
	}
	if err != nil {
		if cause := context.Cause(run); errors.Is(cause, errIngestTimeout) {
			err = cause
		}
		err = fmt.Errorf("audit: ingest host %s: %w", hostID, err)
	}
	in.report(context.WithoutCancel(ctx), hostID, j, err)
}

// report records hostID's ingestion result, err nil for a success. The log
// says when a host starts failing, fails differently or recovers; a repeated
// failure is logged at debug only, since the loop repeats it every
// IngestInterval. core_ingest_status is written only when the result differs
// from the last one this process stored; a write that fails is tried again
// with the next result.
func (in *Ingester) report(ctx context.Context, hostID string, j *hostJournal, err error) {
	next := ingestState{}
	if err != nil {
		next = ingestState{failing: true, cause: err.Error(), message: clientMessage(err)}
	}
	switch {
	case j.state != nil && next == *j.state:
		if next.failing {
			in.cfg.Log.Debug("audit: journal ingestion still failing", "host", hostID, "error", err)
		}
		return
	case next.failing:
		in.cfg.Log.Warn("audit: journal ingestion failing", "host", hostID, "error", err)
	case j.state != nil:
		in.cfg.Log.Info("audit: journal ingestion recovered", "host", hostID)
	}
	if werr := in.cfg.Store.recordIngestion(ctx, hostID, next, in.cfg.Clock.Now()); werr != nil {
		in.cfg.Log.Error("audit: record the journal ingestion state", "host", hostID, "error", werr)
		return
	}
	j.state = &next
}

func (in *Ingester) ingest(ctx context.Context, hostID string, j *hostJournal) error {
	agent, err := in.cfg.Agents.Agent(ctx, hostID)
	if errcode.From(err).Code == errcode.HostOffline {
		in.cfg.Log.Debug("audit: offline host skipped", "host", hostID)
		return errOffline
	}
	if err != nil {
		return err
	}
	epoch := ""
	if e, ok := in.cfg.Agents.(Epochs); ok {
		epoch = e.JournalEpoch(hostID)
	}
	stored, cursor, err := in.cfg.Store.cursor(ctx, hostID)
	if err != nil {
		return err
	}
	if stored != epoch {
		if err := in.cfg.Store.restart(ctx, hostID, epoch); err != nil {
			return err
		}
		cursor = 0
	}
	for {
		entries, err := agent.Journal(ctx, cursor, journalPage)
		if err != nil {
			return fmt.Errorf("audit: read the journal of %s: %w", hostID, err)
		}
		if len(entries) == 0 {
			break
		}
		prev := cursor
		for _, e := range entries {
			if e.Seq <= prev {
				return &ingestFailure{fmt.Sprintf("audit: the journal of %s returned sequence %d after %d", hostID, e.Seq, prev)}
			}
			prev = e.Seq
		}
		n := in.notices(j)
		if err := in.cfg.Store.advance(ctx, hostID, epoch, entries, prev, n); err != nil {
			return err
		}
		in.keep(hostID, j, n)
		if in.cfg.OnEntries != nil {
			in.cfg.OnEntries(hostID, entries)
		}
		cursor = prev
		if len(entries) < journalPage {
			break
		}
	}
	// A previous process may have stored entries and stopped before its Ack,
	// so the first run of this process acknowledges the stored cursor too.
	if cursor > j.acked[epoch] {
		if err := agent.Ack(ctx, cursor); err != nil {
			return fmt.Errorf("audit: acknowledge the journal of %s: %w", hostID, err)
		}
		j.acked[epoch] = cursor
	}
	return nil
}

// cursor is the journal epoch and highest sequence of hostID stored in
// core_audit, or the empty epoch and 0 before the first ingestion.
func (s *Store) cursor(ctx context.Context, hostID string) (string, int64, error) {
	var epoch string
	var seq int64
	err := s.db.Read().QueryRowContext(ctx,
		"SELECT epoch, acked_seq FROM core_journal_cursor WHERE host_id = ?", hostID).Scan(&epoch, &seq)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", 0, nil
	case err != nil:
		return "", 0, fmt.Errorf("audit: read the journal cursor of %s: %w", hostID, err)
	}
	return epoch, seq, nil
}

// recordIngestion stores hostID's ingestion state st as begun at since. A
// stored row with st's error already keeps its since, so a process that
// restarts during a failure does not move it.
func (s *Store) recordIngestion(ctx context.Context, hostID string, st ingestState, since time.Time) error {
	var msg any
	if st.failing {
		msg = st.message
	}
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO core_ingest_status (host_id, since, error) VALUES (?, ?, ?)
			 ON CONFLICT (host_id) DO UPDATE SET since = excluded.since, error = excluded.error
			 WHERE core_ingest_status.error IS NOT excluded.error`,
			hostID, since.UTC().Format(timeFormat), msg)
		return err
	})
	if err != nil {
		return fmt.Errorf("audit: record the ingestion state of %s: %w", hostID, err)
	}
	return nil
}

// restart moves hostID's cursor to the start of the journal epoch epoch.
func (s *Store) restart(ctx context.Context, hostID, epoch string) error {
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO core_journal_cursor (host_id, epoch, acked_seq) VALUES (?, ?, 0)
			 ON CONFLICT (host_id) DO UPDATE SET epoch = excluded.epoch, acked_seq = 0`, hostID, epoch)
		return err
	})
	if err != nil {
		return fmt.Errorf("audit: restart the journal cursor of %s: %w", hostID, err)
	}
	return nil
}

// advance stores entries of hostID's journal epoch epoch and moves its
// cursor to (epoch, seq) in one transaction, so a crash between the two can
// neither lose nor repeat rows.
func (s *Store) advance(ctx context.Context, hostID, epoch string, entries []core.JournalEntry, seq int64, n core.Notifier) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		if err := s.ingest(ctx, tx, hostID, epoch, entries); err != nil {
			return err
		}
		if err := notifyEntries(ctx, tx, core.NotifierOrNop(n), hostID, entries); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO core_journal_cursor (host_id, epoch, acked_seq) VALUES (?, ?, ?)
			 ON CONFLICT (host_id) DO UPDATE SET
			   acked_seq = CASE WHEN epoch = excluded.epoch THEN max(acked_seq, excluded.acked_seq) ELSE excluded.acked_seq END,
			   epoch = excluded.epoch`, hostID, epoch, seq)
		if err != nil {
			return fmt.Errorf("audit: advance the journal cursor of %s: %w", hostID, err)
		}
		return nil
	})
}

// notifyEntries emits the notification each of hostID's journal entries is,
// from the entry alone: an apply that failed is change.failed; a revert
// that failed or overrode effects, which leaves the change needing repair
// (the failed revert of a failed apply is journaled as a revert), is
// change.failed too; a revert by the revert timer that succeeded, or a
// revert-watchdog entry, is change.auto_reverted. The failed apply of an
// automatic deploy or update is stack.deploy_failed or
// image.auto_update_failed instead, and change.failed as well when it left
// the change needing repair. Keys name the host, so an agent's change ids
// never meet another host's; a change's key is stored once, so entries
// ingested again emit nothing.
func notifyEntries(ctx context.Context, tx *sql.Tx, n core.Notifier, hostID string, entries []core.JournalEntry) error {
	for _, e := range entries {
		var kind, state string
		switch {
		case e.ChangeID == "":
			continue
		case e.Phase == "apply" && e.Result == "error":
			repair := e.ErrorCode == string(errcode.NeedsRepair)
			if notifyAutomatic(ctx, tx, n, hostID, e) && !repair {
				continue
			}
			kind, state = core.NotifyChangeFailed, core.StateFailed
			if repair {
				state = core.StateNeedsRepair
			}
		case e.Phase == "revert" && e.Result != "ok":
			kind, state = core.NotifyChangeFailed, core.StateNeedsRepair
		case e.Phase == "revert" && e.Actor == lifecycle.ActorRevertTimer, e.Phase == lifecycle.PhaseRevertWatchdog:
			kind, state = core.NotifyChangeAutoReverted, core.StateReverted
		default:
			continue
		}
		err := n.Emit(ctx, tx, core.NotifyEvent{Kind: kind, HostID: hostID, DedupeKey: kind + ":" + hostID + ":" + e.ChangeID,
			Facts: &core.NotifyFacts{ChangeID: e.ChangeID, Action: e.Action, State: state, ErrorCode: e.ErrorCode}})
		if err != nil {
			return fmt.Errorf("audit: notify change %s of %s: %w", e.ChangeID, hostID, err)
		}
	}
	return nil
}

// notifyAutomatic emits the own kind of a failed automatic deploy or
// update, naming the stack, project or instance its input names. It reports
// false for any other actor, and for a subject the kind refuses: the host
// wrote it, and an error here would keep the whole journal from being
// stored, so the caller sends change.failed.
func notifyAutomatic(ctx context.Context, tx *sql.Tx, n core.Notifier, hostID string, e core.JournalEntry) bool {
	var kind string
	switch e.Actor {
	case core.ActorAutoDeploy:
		kind = core.NotifyStackDeployFailed
	case core.ActorAutoUpdate:
		kind = core.NotifyImageAutoUpdateFailed
	default:
		return false
	}
	var in struct {
		Name    string `json:"name"`
		Project string `json:"project"`
	}
	if err := json.Unmarshal(e.Input, &in); err != nil {
		return false
	}
	subject := cmp.Or(in.Project, in.Name)
	return subject != "" && n.Emit(ctx, tx, core.NotifyEvent{Kind: kind, HostID: hostID, DedupeKey: kind + ":" + hostID + ":" + e.ChangeID,
		Facts: &core.NotifyFacts{Subject: subject}}) == nil
}
