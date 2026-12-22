package controller

import (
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
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/oklog/ulid/v2"
)

const (
	// watchInterval is how often backups.watch reads every host.
	watchInterval = time.Minute
	// watchTimeout bounds one host's read, as the metrics poller's does.
	watchTimeout = 20 * time.Second
	// minGrace is the least time past a plan's next due time before it is
	// overdue (spec 2.4 step 8).
	minGrace = 6 * time.Hour
	// A host's answer is another machine's word: these bound what one
	// answer makes the controller store and send.
	maxPlans   = 500
	maxRuns    = 1000
	maxTimeout = 30 * 24 * time.Hour
	// overdueKept is how long a sent backup.overdue row is kept.
	overdueKept = 400 * 24 * time.Hour
	// pushHold is how long a host is not pushed credentials again after a
	// push that failed, other than on a held lock.
	pushHold = time.Hour
	// maxEvents is how many notifications one host's answers may cause in
	// eventWindow; the rest wait for the next window.
	maxEvents   = 200
	eventWindow = time.Hour
	// unknownPlan is the subject of a failed run whose plan is no slug.
	unknownPlan = "unknown"
)

var (
	planSlug = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,39}$`)
	runID    = lazyregexp.New(`^[0-9A-HJKMNP-TV-Z]{26}$`)
)

var refRunList = core.ActionRef{Name: moduleID + ".run.list", Version: 1}

var watchPrincipal = core.Principal{Actor: "system:" + moduleID + ".watch", Scope: core.ScopeRead}

// runInfo is the part of a run record the service reads.
type runInfo struct {
	ID    string `json:"id"`
	Plan  string `json:"plan"`
	State string `json:"state"`
}

// runList is the part of backups.run.list's answer the service reads.
type runList struct {
	Runs   []runInfo  `json:"runs"`
	Cursor string     `json:"cursor"`
	Module string     `json:"module"`
	Plans  []planInfo `json:"plans"`
}

// planInfo is what a host reported of a plan to tell when it is overdue;
// times are RFC 3339 in UTC, "" when there is none.
type planInfo struct {
	Slug        string `json:"slug"`
	Created     string `json:"created"`
	EnabledAt   string `json:"enabledAt"`
	Enabled     bool   `json:"enabled"`
	Timeout     int    `json:"timeout"`
	LastSuccess string `json:"lastSuccess"`
	NextDue     string `json:"nextDue"`
}

// hostView is a host's last answer.
type hostView struct {
	module string
	plans  []planInfo
}

// watcher is the service backups.watch (spec 1.8): once a minute it reads
// each online host's new run records and sends backup.failed for a failed
// or partial one, sends backup.overdue from every host's last answer,
// online or not, pushes pending credentials to a host that is online and
// records which of the held repository passwords it may still need.
type watcher struct {
	deps     ext.Deps
	clock    core.Clock
	notifier core.Notifier
	log      *slog.Logger
	loaded   bool
	hosts    map[string]hostView
	// pushHeld is until when a host whose push failed is not pushed to
	// again, so a failing push is not repeated every minute; it ends early
	// once the host has been seen offline.
	pushHeld map[string]time.Time
	events   map[string]*eventBudget
	// unknown is how many repositories each host has at destinations the
	// controller does not have, as last logged. Hosts are read side by side.
	unknown sync.Map
}

// eventBudget counts the notifications a host caused since start.
type eventBudget struct {
	start time.Time
	n     int
}

// allow takes one notification from hostID's budget and reports whether
// there was one left.
func (w *watcher) allow(hostID string) bool {
	now := w.clock.Now()
	b := w.events[hostID]
	if b == nil || now.Sub(b.start) >= eventWindow {
		b = &eventBudget{start: now}
		w.events[hostID] = b
	}
	if b.n >= maxEvents {
		return false
	}
	b.n++
	return true
}

func newWatcher(deps ext.Deps) *watcher {
	clock := deps.Clock
	if clock == nil {
		clock = core.SystemClock{}
	}
	log := deps.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &watcher{deps: deps, clock: clock, notifier: core.NotifierOrNop(deps.Notifier), log: log,
		hosts: map[string]hostView{}, pushHeld: map[string]time.Time{}, events: map[string]*eventBudget{}}
}

// run ticks every watchInterval until ctx ends; a failed tick is logged and
// the next one starts on time.
func (w *watcher) run(ctx context.Context) error {
	for {
		if err := w.tick(ctx); err != nil && ctx.Err() == nil {
			w.log.Warn("backups: watch the hosts' backups", "error", err)
		}
		fired := make(chan struct{})
		t := w.clock.AfterFunc(watchInterval, func() { close(fired) })
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-fired:
		}
	}
}

// watchedHost is a host that is not revoked.
type watchedHost struct {
	id      string
	enabled bool // its backups module flag; no row is the default, on
	cursor  string
}

type readResult struct {
	raw   json.RawMessage
	err   error
	repos error // of checkRepos
}

func (w *watcher) tick(ctx context.Context) error {
	if !w.loaded {
		if err := w.load(ctx); err != nil {
			return err
		}
		w.loaded = true
	}
	hosts, err := w.watched(ctx)
	if err != nil {
		return err
	}
	if err := w.sweep(ctx, hosts); err != nil {
		w.log.Warn("backups: delete the rows of hosts that are gone", "error", err)
	}
	// The reads run side by side, so a slow host delays no other.
	results := make([]readResult, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		if !h.enabled {
			continue
		}
		wg.Go(func() {
			in, _ := json.Marshal(map[string]string{"since": h.cursor})
			rctx, cancel := context.WithTimeout(ctx, watchTimeout)
			defer cancel()
			res := &results[i]
			res.raw, res.err = w.deps.Dispatch.Read(rctx, watchPrincipal, h.id, refRunList, in)
			var on struct{ Module string }
			if res.err == nil && json.Unmarshal(res.raw, &on) == nil && on.Module == "on" {
				res.repos = w.checkRepos(rctx, h.id)
			}
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil
	}
	var behind map[string]bool
	for i, h := range hosts {
		if !h.enabled {
			if v, ok := w.hosts[h.id]; ok && v.module == "off" {
				continue
			}
			if err := w.record(ctx, h, runList{Cursor: h.cursor, Module: "off", Plans: w.hosts[h.id].plans}); err != nil {
				w.log.Warn("backups: record a host's answer", "host", h.id, "error", err)
			}
			continue
		}
		res := results[i]
		if res.err != nil {
			if errcode.From(res.err).Code == errcode.HostOffline {
				delete(w.pushHeld, h.id)
			} else {
				w.log.Warn("backups: read a host's backup runs", "host", h.id, "error", res.err)
			}
			continue
		}
		if res.repos != nil && errcode.From(res.repos).Code != errcode.HostOffline {
			w.log.Warn("backups: check which repositories a host has", "host", h.id, "error", res.repos)
		}
		var ans runList
		if err := json.Unmarshal(res.raw, &ans); err != nil {
			w.log.Warn("backups: a host's backup runs answer is not understood", "host", h.id)
			continue
		}
		ans, dropped, err := accepted(ans, h.cursor)
		if err != nil {
			w.log.Warn("backups: a host's backup runs answer is refused", "host", h.id, "error", err)
			continue
		}
		if dropped > 0 {
			w.log.Warn("backups: parts of a host's backup runs answer were left out", "host", h.id, "entries", dropped)
		}
		if err := w.record(ctx, h, ans); err != nil {
			w.log.Warn("backups: record a host's backup runs", "host", h.id, "error", err)
		}
		if behind == nil {
			list, err := hostsBehind(ctx, w.deps.DB)
			if err != nil {
				w.log.Warn("backups: read the hosts behind on credentials", "error", err)
			}
			behind = map[string]bool{}
			for _, id := range list {
				behind[id] = true
			}
		}
		if behind[h.id] && !w.clock.Now().Before(w.pushHeld[h.id]) {
			err := PushCredentials(ctx, w.deps, h.id)
			switch code := errcode.From(err).Code; {
			case err == nil, code == errcode.HostOffline:
			case code == errcode.LockHeld, code == errcode.ChangeBusy:
				w.log.Debug("backups: a credentials push is busy; it is tried again at the next tick", "host", h.id, "error", err)
			default:
				w.pushHeld[h.id] = w.clock.Now().Add(pushHold)
				w.log.Warn("backups: push credentials; it is tried again in an hour", "host", h.id, "error", err)
			}
		}
	}
	return w.overdue(ctx, hosts)
}

// accepted is ans with what the controller will store and act on. Its
// runs must come in id order after since, or the answer is refused; the
// first maxRuns are taken, and the cursor is the last one taken, never the
// host's own figure. An id's time is not looked at: a host whose clock was
// ahead once gives every later run an id after that one's. A run whose
// plan is no slug is kept under unknownPlan, so its failure is still
// notified. Of the plans, the first maxPlans with a well-formed slug and
// times are taken, the times rewritten in one form; dropped counts the
// others.
func accepted(ans runList, since string) (out runList, dropped int, err error) {
	if ans.Module != "on" && ans.Module != "off" {
		return runList{}, 0, fmt.Errorf("module %q", ans.Module)
	}
	out = runList{Cursor: since, Module: ans.Module, Plans: []planInfo{}}
	for _, r := range ans.Runs {
		if len(out.Runs) == maxRuns {
			break
		}
		switch _, err := ulid.ParseStrict(r.ID); {
		case err != nil || !runID.MatchString(r.ID):
			return runList{}, 0, errors.New("a run id that is none")
		case r.ID <= out.Cursor:
			return runList{}, 0, errors.New("runs that are not in order after the cursor")
		}
		if !planSlug.MatchString(r.Plan) {
			r.Plan = unknownPlan
		}
		out.Runs = append(out.Runs, r)
		out.Cursor = r.ID
	}
	for _, p := range ans.Plans {
		if len(out.Plans) == maxPlans {
			dropped++
			continue
		}
		ok := planSlug.MatchString(p.Slug)
		for _, t := range []*string{&p.Created, &p.EnabledAt, &p.LastSuccess, &p.NextDue} {
			if *t == "" {
				continue
			}
			at, err := time.Parse(time.RFC3339, *t)
			if err != nil {
				ok = false
				break
			}
			*t = at.UTC().Format(time.RFC3339)
		}
		if !ok {
			dropped++
			continue
		}
		p.Timeout = min(max(p.Timeout, 0), int(maxTimeout/time.Second))
		out.Plans = append(out.Plans, p)
	}
	return out, dropped, nil
}

// sweep forgets every host that is not among hosts: one revoked or
// removed, so a host enrolled again under its id starts with no cursor.
// It runs each tick and writes only when such a host has rows.
func (w *watcher) sweep(ctx context.Context, hosts []watchedHost) error {
	keep := map[string]bool{}
	for _, h := range hosts {
		keep[h.id] = true
	}
	for id := range w.hosts {
		if !keep[id] {
			delete(w.hosts, id)
		}
	}
	for id := range w.events {
		if !keep[id] {
			delete(w.events, id)
		}
	}
	for id := range w.pushHeld {
		if !keep[id] {
			delete(w.pushHeld, id)
		}
	}
	const gone = ` WHERE host_id NOT IN (SELECT id FROM core_hosts WHERE state != 'revoked')`
	var stale int
	if err := w.deps.DB.Read().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM backups_run_cursor`+gone+`) +
		(SELECT count(*) FROM backups_overdue_sent`+gone+`)`).Scan(&stale); err != nil || stale == 0 {
		return err
	}
	return w.deps.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM backups_run_cursor`+gone); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM backups_overdue_sent`+gone)
		return err
	})
}

// load reads each host's last answer from controller.db.
func (w *watcher) load(ctx context.Context) error {
	rows, err := w.deps.DB.Read().QueryContext(ctx, `SELECT host_id, module, plans_json FROM backups_run_cursor`)
	if err != nil {
		return fmt.Errorf("backups: read the hosts' last answers: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, module, plans string
		if err := rows.Scan(&id, &module, &plans); err != nil {
			return fmt.Errorf("backups: read the hosts' last answers: %w", err)
		}
		v := hostView{module: module}
		if err := json.Unmarshal([]byte(plans), &v.plans); err != nil {
			return fmt.Errorf("backups: read host %s's last answer: %w", id, err)
		}
		w.hosts[id] = v
	}
	return rows.Err()
}

func (w *watcher) watched(ctx context.Context) ([]watchedHost, error) {
	rows, err := w.deps.DB.Read().QueryContext(ctx, `SELECT h.id, coalesce(s.enabled, 1), coalesce(c.cursor, '')
		FROM core_hosts h
		LEFT JOIN core_module_state s ON s.host_id = h.id AND s.module_id = ?
		LEFT JOIN backups_run_cursor c ON c.host_id = h.id
		WHERE h.state != 'revoked' ORDER BY h.id`, moduleID)
	if err != nil {
		return nil, fmt.Errorf("backups: read the hosts to watch: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []watchedHost
	for rows.Next() {
		var h watchedHost
		if err := rows.Scan(&h.id, &h.enabled, &h.cursor); err != nil {
			return nil, fmt.Errorf("backups: read the hosts to watch: %w", err)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// record sends backup.failed for each failed or partial run of ans and
// stores its cursor, module flag and plans in one transaction, so each
// run is notified once. When the host's notification budget runs out, the
// cursor stops before the first run left unsent, which the next read
// returns again.
func (w *watcher) record(ctx context.Context, h watchedHost, ans runList) error {
	plans := ans.Plans
	if plans == nil {
		plans = []planInfo{}
	}
	raw, err := json.Marshal(plans)
	if err != nil {
		return fmt.Errorf("backups: encode host %s's plans: %w", h.id, err)
	}
	cursor := h.cursor
	var failed []runInfo
	for _, r := range ans.Runs {
		if r.State == "failed" || r.State == "partial" {
			if !w.allow(h.id) {
				w.log.Warn("backups: a host's failed runs wait for its notification budget", "host", h.id)
				break
			}
			failed = append(failed, r)
		}
		cursor = r.ID
	}
	err = w.deps.DB.Write(ctx, func(tx *sql.Tx) error {
		for _, r := range failed {
			if err := w.notifier.Emit(ctx, tx, core.NotifyEvent{Kind: core.NotifyBackupFailed, HostID: h.id,
				DedupeKey: core.NotifyBackupFailed + ":" + h.id + ":" + r.ID, Facts: &core.NotifyFacts{Subject: r.Plan}}); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO backups_run_cursor (host_id, cursor, module, plans_json) VALUES (?, ?, ?, ?)
			ON CONFLICT (host_id) DO UPDATE SET cursor = excluded.cursor, module = excluded.module, plans_json = excluded.plans_json`,
			h.id, cursor, ans.Module, string(raw))
		return err
	})
	if err != nil {
		return fmt.Errorf("backups: record host %s's runs: %w", h.id, err)
	}
	w.hosts[h.id] = hostView{module: ans.Module, plans: plans}
	return nil
}

// overdue sends backup.overdue, once per gap, for each enabled plan on a
// host with the module on whose next due time plus the grace has passed
// with no newer success, from the host's last answer whether or not the
// host is online now (spec 2.4 step 8).
func (w *watcher) overdue(ctx context.Context, hosts []watchedHost) error {
	now := w.clock.Now()
	for _, h := range hosts {
		v := w.hosts[h.id]
		if !h.enabled || v.module != "on" {
			continue
		}
		for _, p := range v.plans {
			base, due, ok := overdueSince(p)
			if !ok || !now.After(due) {
				continue
			}
			key := core.NotifyBackupOverdue + ":" + h.id + ":" + p.Slug + ":" + base
			// One plan's failure leaves the other plans and hosts checked.
			if err := w.sendOverdue(ctx, h.id, p.Slug, key); err != nil && ctx.Err() == nil {
				w.log.Warn("backups: send an overdue notification", "host", h.id, "plan", p.Slug, "error", err)
			}
		}
	}
	return nil
}

// overdueSince is the success a plan's gap counts from (its creation when
// it never succeeded, and when it was turned on when that is later) and the
// time the gap becomes overdue; ok is false for a disabled plan and one with
// no next due time.
func overdueSince(p planInfo) (base string, overdueAt time.Time, ok bool) {
	if !p.Enabled || p.NextDue == "" {
		return "", time.Time{}, false
	}
	base = p.LastSuccess
	if base == "" {
		base = p.Created
	}
	if on, err := time.Parse(time.RFC3339, p.EnabledAt); err == nil {
		if at, err := time.Parse(time.RFC3339, base); err != nil || on.After(at) {
			base = p.EnabledAt
		}
	}
	due, err := time.Parse(time.RFC3339, p.NextDue)
	if err != nil || base == "" {
		return "", time.Time{}, false
	}
	if last, err := time.Parse(time.RFC3339, p.LastSuccess); err == nil && !last.Before(due) {
		return "", time.Time{}, false
	}
	grace := max(minGrace, time.Duration(p.Timeout)*time.Second+time.Hour)
	return base, due.Add(grace), true
}

// sendOverdue sends key's event unless it is the last one sent for the
// plan, or another was sent for the plan within minGrace: a new gap opens
// at least that long after the success that ended the last one, so only a
// host reporting a new success every minute is held back.
func (w *watcher) sendOverdue(ctx context.Context, hostID, slug, key string) error {
	now := w.clock.Now().UTC()
	var last, sentAt string
	err := w.deps.DB.Read().QueryRowContext(ctx, `SELECT dedupe_key, sent_at FROM backups_overdue_sent
		WHERE host_id = ? AND plan = ?`, hostID, slug).Scan(&last, &sentAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("backups: read the overdue event sent: %w", err)
	case last == key:
		return nil
	default:
		if at, err := time.Parse(time.RFC3339, sentAt); err == nil && now.Before(at.Add(minGrace)) {
			return nil
		}
	}
	if !w.allow(hostID) {
		// Not recorded as sent, so a later tick sends it.
		return nil
	}
	err = w.deps.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM backups_overdue_sent WHERE sent_at < ?`,
			now.Add(-overdueKept).Format(time.RFC3339)); err != nil {
			return err
		}
		var rows int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM backups_overdue_sent WHERE host_id = ? AND plan != ?`,
			hostID, slug).Scan(&rows); err != nil {
			return err
		}
		if rows >= maxPlans {
			// The oldest row makes room, so a host that once reported many
			// plans is still notified of the ones it has now.
			if _, err := tx.ExecContext(ctx, `DELETE FROM backups_overdue_sent WHERE rowid IN (
				SELECT rowid FROM backups_overdue_sent WHERE host_id = ? AND plan != ? ORDER BY sent_at, plan LIMIT ?)`,
				hostID, slug, rows-maxPlans+1); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO backups_overdue_sent (host_id, plan, dedupe_key, sent_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (host_id, plan) DO UPDATE SET dedupe_key = excluded.dedupe_key, sent_at = excluded.sent_at`,
			hostID, slug, key, now.Format(time.RFC3339)); err != nil {
			return err
		}
		return w.notifier.Emit(ctx, tx, core.NotifyEvent{Kind: core.NotifyBackupOverdue, HostID: hostID, DedupeKey: key,
			Facts: &core.NotifyFacts{Subject: slug}})
	})
	if err != nil {
		return fmt.Errorf("backups: send %s: %w", key, err)
	}
	return nil
}
