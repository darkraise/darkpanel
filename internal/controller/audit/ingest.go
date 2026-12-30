package audit

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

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

// errNoRoom ends the ingestion of a host whose journal used up its room in the
// log; see roomFull.
var errNoRoom = &ingestFailure{fmt.Sprintf("audit: the host has written more than the audit log takes from one host at once. "+
	"The log goes on with %d MiB of its journal an hour, and the host keeps the rest. "+
	"Look at the host's newest entries: one that was broken into can write any number of them.", roomHourly>>20)}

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
		return coded.ForEveryone()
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
	// Registry tells which actions keep what they are about from callers below
	// admin; without it no notification names that.
	Registry *core.Registry
}

// Ingester copies agent journals into core_audit (ADR 0003, spec section
// 11): it reads all that a host's journal holds, stores the entries that the
// log does not have, with the host's core_journal_cursor in one transaction,
// and then acknowledges what it read so the agent deletes it. The cursor starts
// again when the agent reports another journal epoch than the cursor's, and, in
// an epoch of the controller's own making, when the host was put back to an
// older image of its disk. A host that answers host.offline is skipped, and
// each host's ingestion ends after IngestTimeout on the configured clock. Each
// host's result is reported, in core_ingest_status and the log, whichever
// method ran it. Its methods are safe for concurrent use; the ingestions of one
// host run one at a time, and no host waits for another.
type Ingester struct {
	cfg  IngesterConfig
	room roomLimit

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
	state *ingestState // the last result stored; nil before the first
	sent  hostNotices  // what the journal sent
	room  hostRoom     // what it may still add to the log
}

// NewIngester returns an ingester for cfg. Call Start to ingest every
// IngestInterval.
func NewIngester(cfg IngesterConfig) *Ingester {
	return &Ingester{cfg: cfg, room: roomLimit{full: roomFull, hourly: roomHourly}, hosts: map[string]*hostJournal{}}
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
		j = &hostJournal{}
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
	reported := ""
	if e, ok := in.cfg.Agents.(Epochs); ok {
		reported = e.JournalEpoch(hostID)
	}
	epoch, cursor, err := in.cfg.Store.cursor(ctx, hostID)
	if err != nil {
		return err
	}
	if epoch != reported && !strings.HasPrefix(epoch, reported+epochSep) {
		epoch = reported
		if cursor, err = in.cfg.Store.restart(ctx, hostID, epoch, nil); err != nil {
			return err
		}
	}
	// read is the last entry read that the log has. The agent deletes what is
	// acknowledged, so what it holds up to the cursor is an entry whose
	// acknowledgement got lost, or not the one that the log has: see putBack.
	var read int64
	ack := func() error {
		if read == 0 {
			return nil
		}
		if err := agent.Ack(ctx, read); err != nil {
			return fmt.Errorf("audit: acknowledge the journal of %s: %w", hostID, err)
		}
		return nil
	}
	page := journalPage
	for more := true; more; {
		if j.room = j.room.now(in.room, in.cfg.Clock.Now()); j.room.left <= 0 {
			return cmp.Or(ack(), error(errNoRoom))
		}
		entries, err := agent.Journal(ctx, read, page)
		if errors.Is(err, core.ErrAnswerTooLarge) && page > 1 {
			page /= 2
			continue
		}
		if err != nil {
			return fmt.Errorf("audit: read the journal of %s: %w", hostID, err)
		}
		more = len(entries) >= page
		prev := read
		for _, e := range entries {
			if e.Seq <= prev {
				return &ingestFailure{fmt.Sprintf("audit: the journal of %s returned sequence %d after %d", hostID, e.Seq, prev)}
			}
			prev = e.Seq
		}
		known, err := in.cfg.Store.known(ctx, hostID, epoch, cursor, entries)
		if err != nil {
			return err
		}
		if known > 0 {
			read, entries = entries[known-1].Seq, entries[known:]
		}
		if len(entries) == 0 {
			continue
		}
		if entries[0].Seq <= cursor {
			// The entries that the log has go first: in the new epoch they
			// would be unknown if they were read again.
			if err := ack(); err != nil {
				return err
			}
			if epoch, err = in.putBack(ctx, hostID, reported, cursor, entries[0].Seq); err != nil {
				return err
			}
			j.room.left -= entryRoom
		}
		n := in.notices(j)
		if err := in.cfg.Store.advance(ctx, hostID, epoch, entries, prev, n, in.cfg.Registry); err != nil {
			return err
		}
		j.room.left -= sizeOf(entries)
		in.keep(hostID, j, n)
		if in.cfg.OnEntries != nil {
			in.cfg.OnEntries(hostID, entries)
		}
		read, cursor = prev, prev
	}
	return ack()
}

// epochSep parts the journal epoch that an agent reports from what putBack
// adds to it.
const epochSep = "/"

// putBack starts a new epoch for hostID, records in the log why, and returns
// it. The log has the host's entries up to cursor, and its journal holds
// another one at sequence next: the host runs from an older image of its disk,
// which holds the sequence and the epoch of its time. Under that epoch, its new
// entries would pass for the ones that the log has.
func (in *Ingester) putBack(ctx context.Context, hostID, reported string, cursor, next int64) (string, error) {
	now := in.cfg.Clock.Now()
	epoch := reported + epochSep + ulid.MustNew(ulid.Timestamp(now), rand.Reader).String()
	_, err := in.cfg.Store.restart(ctx, hostID, epoch, &core.AuditEntry{
		At: now, Actor: "system:journal", HostID: hostID, Action: "core.journal.put-back", Version: 1, Phase: "interrupt",
		Input:  fmt.Appendf(nil, `{"loggedUpTo":%d,"continuesAt":%d}`, cursor, next),
		Result: "error", ErrorCode: string(errcode.JournalPutBack),
	})
	if err != nil {
		return "", err
	}
	in.cfg.Log.Warn("audit: a host's journal went back; the host runs from an older image of its disk",
		"host", hostID, "loggedUpTo", cursor, "continuesAt", next)
	return epoch, nil
}

// known counts the first of entries that the log has: those up to cursor whose
// row under hostID's epoch has their time.
func (s *Store) known(ctx context.Context, hostID, epoch string, cursor int64, entries []core.JournalEntry) (int, error) {
	for i, e := range entries {
		if e.Seq > cursor {
			return i, nil
		}
		var same bool
		if err := s.db.Read().QueryRowContext(ctx,
			"SELECT EXISTS (SELECT 1 FROM core_audit WHERE host_id = ? AND epoch = ? AND seq = ? AND at = ?)",
			hostID, epoch, e.Seq, e.At.UTC().Format(timeFormat)).Scan(&same); err != nil {
			return 0, fmt.Errorf("audit: look for an entry of %s: %w", hostID, err)
		}
		if !same {
			return i, nil
		}
	}
	return len(entries), nil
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

// restart moves hostID's cursor to the journal epoch epoch and answers the
// highest sequence that core_audit has of it: 0, unless the host is back at an
// epoch it had before. With why, it stores that entry too.
func (s *Store) restart(ctx context.Context, hostID, epoch string, why *core.AuditEntry) (int64, error) {
	var seq int64
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		if why != nil {
			if err := s.insert(ctx, tx, *why, "", false); err != nil {
				return err
			}
		}
		return tx.QueryRowContext(ctx,
			`INSERT INTO core_journal_cursor (host_id, epoch, acked_seq)
			 VALUES (?, ?, (SELECT coalesce(max(seq), 0) FROM core_audit WHERE host_id = ? AND epoch = ?))
			 ON CONFLICT (host_id) DO UPDATE SET epoch = excluded.epoch, acked_seq = excluded.acked_seq
			 RETURNING acked_seq`, hostID, epoch, hostID, epoch).Scan(&seq)
	})
	if err != nil {
		return 0, fmt.Errorf("audit: restart the journal cursor of %s: %w", hostID, err)
	}
	return seq, nil
}

// advance stores entries of hostID's journal epoch epoch and moves its
// cursor to (epoch, seq) in one transaction, so a crash between the two can
// neither lose nor repeat rows.
func (s *Store) advance(ctx context.Context, hostID, epoch string, entries []core.JournalEntry, seq int64, n core.Notifier, reg *core.Registry) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error {
		if err := s.ingest(ctx, tx, hostID, epoch, entries); err != nil {
			return err
		}
		if err := notifyEntries(ctx, tx, core.NotifierOrNop(n), reg, hostID, entries); err != nil {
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
// ingested again emit nothing. They name what the change was about, except for
// an action whose records are for admins.
func notifyEntries(ctx context.Context, tx *sql.Tx, n core.Notifier, reg *core.Registry, hostID string, entries []core.JournalEntry) error {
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
		subject := ""
		if reg != nil {
			def, ok := reg.Action(core.ActionRef{Name: e.Action, Version: e.Version})
			if ok && !def.Spec.AdminRecord && !def.Spec.BreakGlass {
				subject = cmp.Or(e.Object, lifecycle.ObjectOf(e.Input))
			}
			// Only the effects of a compensable action say all that it did.
			if ok && state == core.StateFailed && e.NothingLeft && def.Spec.Class == core.ClassCompensable && def.Handler.Inverse != nil {
				state = core.StateReverted
			}
		}
		err := n.Emit(ctx, tx, core.NotifyEvent{Kind: kind, HostID: hostID, DedupeKey: kind + ":" + hostID + ":" + e.ChangeID,
			Facts: &core.NotifyFacts{Subject: subject, ChangeID: e.ChangeID, Action: e.Action, State: state, ErrorCode: e.ErrorCode}})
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
	state := core.StateFailed
	switch {
	case e.ErrorCode == string(errcode.NeedsRepair):
		state = core.StateNeedsRepair
	case e.NothingLeft:
		state = core.StateReverted
	}
	return subject != "" && n.Emit(ctx, tx, core.NotifyEvent{Kind: kind, HostID: hostID, DedupeKey: kind + ":" + hostID + ":" + e.ChangeID,
		Facts: &core.NotifyFacts{Subject: subject, ChangeID: e.ChangeID, State: state, ErrorCode: e.ErrorCode}}) == nil
}
