package events

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	agentruntime "github.com/darkraise/darkpanel/internal/agent/runtime"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/store"
)

// PollInterval is how often StartWatchers reads core_changes and
// core_module_state.
const PollInterval = time.Second

// pollOverlap is how far before the previous poll a poll reads
// core_changes again: a writer stamps updated_at before its transaction
// commits, so a row can become visible with a time a poll has already
// passed. Rows seen in the overlap are recognised by their time and state.
const pollOverlap = 5 * time.Second

// agentReadTimeout bounds AgentChanges' reads of one page's changes.
const agentReadTimeout = 30 * time.Second

// timeFormat is the stored time format of internal/core/lifecycle.
const timeFormat = "2006-01-02T15:04:05.000000000Z"

type changeSeen struct{ at, state string }

type moduleKey struct{ host, module string }

type moduleSeen struct{ enabled, available bool }

// Rechecker rechecks the availability of modules on a host; it is
// satisfied by *dispatch.Dispatcher.
type Rechecker interface {
	RecheckModules(ctx context.Context, hostID string, modules []string) error
}

// Option configures StartWatchers and AgentChanges.
type Option func(*options)

type options struct {
	reg       *core.Registry
	rechecker Rechecker
}

// WithRegistry gives the watchers the actions' specs, whose Rechecks name
// the modules to recheck when a change ends.
func WithRegistry(reg *core.Registry) Option { return func(o *options) { o.reg = reg } }

// WithRechecker rechecks a change's Rechecks modules when it ends.
func WithRechecker(r Rechecker) Option { return func(o *options) { o.rechecker = r } }

func newOptions(opts []Option, log *slog.Logger) options {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if o.rechecker != nil {
		o.rechecker = retryingRechecker{next: o.rechecker, after: afterFunc, log: log}
	}
	return o
}

// A failed recheck (an agent that did not answer) is tried again every
// recheckRetryEvery, recheckRetries times: the change that asked has ended
// and its event does not come again. A host away longer is rechecked by its
// next Hello.
const (
	recheckRetryEvery = 30 * time.Second
	recheckRetries    = 10
)

func afterFunc(d time.Duration, f func()) { time.AfterFunc(d, f) }

// retryingRechecker retries a failed recheck in the background.
type retryingRechecker struct {
	next  Rechecker
	after func(time.Duration, func())
	log   *slog.Logger
}

func (r retryingRechecker) RecheckModules(ctx context.Context, host string, modules []string) error {
	err := r.next.RecheckModules(ctx, host, modules)
	if err != nil {
		r.retry(host, modules, 1)
	}
	return err
}

func (r retryingRechecker) retry(host string, modules []string, attempt int) {
	if attempt > recheckRetries {
		r.log.Warn("events: recheck modules: retries spent; the host's next hello rechecks them", "host", host, "modules", modules)
		return
	}
	r.after(recheckRetryEvery, func() {
		ctx, cancel := context.WithTimeout(context.Background(), agentReadTimeout)
		defer cancel()
		if err := r.next.RecheckModules(ctx, host, modules); err != nil {
			r.log.Warn("events: recheck modules: retry failed", "host", host, "modules", modules, "attempt", attempt, "err", err)
			r.retry(host, modules, attempt+1)
		}
	})
}

// PolicyReloads is an audit OnEntries piece: it rechecks, on the host of
// each agent.policy.reload entry, the modules the entry names, off the
// ingestion lock, retrying as a change's recheck does until ctx ends. A
// host has at most one recheck running or waiting to retry; entries that
// arrive meanwhile add their modules to its next attempt. When the retries
// are spent it calls repush(host), so the host's next reach says Hello and
// rewrites every module row. With a WithRegistry option, names the registry
// does not know are logged and not rechecked. Without a WithRechecker
// option it does nothing.
func PolicyReloads(ctx context.Context, repush func(hostID string), log *slog.Logger, opts ...Option) func(hostID string, entries []core.JournalEntry) {
	return policyReloads(ctx, repush, afterFunc, log, opts)
}

// Limits of the unknown-module warning, which names what an agent sent.
const (
	unknownModulesLogged  = 8
	unknownModuleNameSize = 64
)

func policyReloads(ctx context.Context, repush func(hostID string), after func(time.Duration, func()), log *slog.Logger,
	opts []Option) func(hostID string, entries []core.JournalEntry) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if o.rechecker == nil {
		return func(string, []core.JournalEntry) {}
	}
	p := &reloads{ctx: ctx, next: o.rechecker, after: after, log: log, repush: repush, hosts: map[string]map[string]bool{}}
	return func(hostID string, entries []core.JournalEntry) {
		named := map[string]bool{}
		for _, e := range entries {
			if e.Action != agentruntime.PolicyReloadAction {
				continue
			}
			var in struct {
				Modules []string `json:"modules"`
			}
			if err := json.Unmarshal(e.Input, &in); err != nil || len(in.Modules) == 0 {
				log.Warn("events: an "+agentruntime.PolicyReloadAction+" entry names no modules; nothing is rechecked",
					"host", hostID, "seq", e.Seq, "input", string(e.Input), "err", err)
				continue
			}
			for _, m := range in.Modules {
				named[m] = true
			}
		}
		var known, unknown []string
		for _, m := range slices.Sorted(maps.Keys(named)) {
			if o.reg != nil {
				if _, ok := o.reg.Module(m); !ok {
					unknown = append(unknown, m)
					continue
				}
			}
			known = append(known, m)
		}
		if len(unknown) > 0 {
			shown := unknown[:min(len(unknown), unknownModulesLogged)]
			for i, m := range shown {
				if len(m) > unknownModuleNameSize {
					shown[i] = strings.ToValidUTF8(m[:unknownModuleNameSize], "")
				}
			}
			log.Warn("events: an agent.policy.reload entry names modules the controller does not know",
				"host", hostID, "modules", shown, "more", len(unknown)-len(shown))
		}
		if len(known) > 0 {
			p.add(hostID, known)
		}
	}
}

// reloads holds each host's policy-reload recheck. A host with no entry in
// hosts is idle; one with an entry has a recheck running or waiting to
// retry, and the entry holds the modules to add to its next attempt.
type reloads struct {
	ctx    context.Context
	next   Rechecker
	after  func(time.Duration, func())
	log    *slog.Logger
	repush func(hostID string)

	mu    sync.Mutex
	hosts map[string]map[string]bool
}

// add starts a recheck of modules on an idle host, or adds them to the next
// attempt of its running one.
func (p *reloads) add(host string, modules []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pending, ok := p.hosts[host]; ok {
		for _, m := range modules {
			pending[m] = true
		}
		return
	}
	p.hosts[host] = map[string]bool{}
	go p.attempt(host, modules, 0)
}

// take returns modules with the host's pending ones added, sorted, and
// empties the pending set.
func (p *reloads) take(host string, modules []string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	set := p.hosts[host]
	for _, m := range modules {
		set[m] = true
	}
	all := slices.Sorted(maps.Keys(set))
	p.hosts[host] = map[string]bool{}
	return all
}

// attempt rechecks modules on host; retry counts the retries made so far.
// A success with modules pending starts a fresh recheck of those; spent
// retries call repush and drop what is pending, which the Hello rechecks.
func (p *reloads) attempt(host string, modules []string, retry int) {
	if p.ctx.Err() != nil {
		p.idle(host)
		return
	}
	ctx, cancel := context.WithTimeout(p.ctx, agentReadTimeout)
	err := p.next.RecheckModules(ctx, host, modules)
	cancel()
	if err == nil {
		p.mu.Lock()
		pending := p.hosts[host]
		if len(pending) == 0 {
			delete(p.hosts, host)
			p.mu.Unlock()
			return
		}
		p.hosts[host] = map[string]bool{}
		p.mu.Unlock()
		p.attempt(host, slices.Sorted(maps.Keys(pending)), 0)
		return
	}
	if retry == 0 {
		p.log.Warn("events: recheck modules after a policy reload", "host", host, "modules", modules, "err", err)
	} else {
		p.log.Warn("events: recheck modules: retry failed", "host", host, "modules", modules, "attempt", retry, "err", err)
	}
	if retry >= recheckRetries {
		p.log.Warn("events: recheck modules: retries spent; the host's next hello rechecks them", "host", host, "modules", modules)
		p.idle(host)
		p.repush(host)
		return
	}
	p.after(recheckRetryEvery, func() { p.attempt(host, p.take(host, modules), retry+1) })
}

// idle drops host's recheck and what it had pending.
func (p *reloads) idle(host string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.hosts, host)
}

// recheckStates are the change states after which the modules an action
// rechecks may have changed availability; awaiting_confirmation is not one,
// since the change can still revert.
var recheckStates = map[string]bool{
	core.StateCompleted: true, core.StateConfirmed: true, core.StateReverted: true,
	core.StateFailed: true, core.StateNeedsRepair: true,
}

// rechecks returns the modules to recheck after a change of action/version
// reached state, or nil.
func (o options) rechecks(action string, version int, state string) []string {
	if o.reg == nil || o.rechecker == nil || !recheckStates[state] {
		return nil
	}
	def, ok := o.reg.Action(core.ActionRef{Name: action, Version: version})
	if !ok {
		return nil
	}
	return def.Spec.Rechecks
}

// recheck is one change that ended with modules to recheck on host.
type recheck struct {
	changeID, host string
	modules        []string
}

// watcher polls the controller database for change and module events.
type watcher struct {
	db      *store.DB
	clock   core.Clock
	bus     *Bus
	visible func(core.ChangeView) bool
	log     *slog.Logger
	opts    options

	mu      sync.Mutex
	stopped bool
	timer   core.Timer
	last    time.Time // the clock at the previous poll
	changes map[string]changeSeen
	modules map[moduleKey]moduleSeen
}

// StartWatchers publishes ChangeEvent for every core_changes row whose
// updated_at passed the last poll (rows older than the start publish
// nothing) and that visible accepts, and ModuleEvent for every
// core_module_state row whose enabled or available differs from the last
// poll (the first poll only records), every PollInterval on clock; stop
// waits for a running poll.
func StartWatchers(db *store.DB, clock core.Clock, bus *Bus, visible func(core.ChangeView) bool, log *slog.Logger, opts ...Option) (stop func()) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	w := &watcher{db: db, clock: clock, bus: bus, visible: visible, log: log, opts: newOptions(opts, log), last: clock.Now(),
		changes: map[string]changeSeen{}, modules: map[moduleKey]moduleSeen{}}
	w.mu.Lock()
	w.poll(false)
	w.timer = clock.AfterFunc(PollInterval, w.tick)
	w.mu.Unlock()
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.stopped = true
		w.timer.Stop()
	}
}

func (w *watcher) tick() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	w.poll(true)
	w.timer = w.clock.AfterFunc(PollInterval, w.tick)
}

// poll reads both tables, publishing what changed when publish is set. A
// failed read is logged; the next poll reads again.
func (w *watcher) poll(publish bool) {
	now := w.clock.Now()
	from := w.last
	if now.Before(from) {
		from = now
	}
	from = from.Add(-pollOverlap)
	if err := w.pollChanges(from, publish); err != nil {
		w.log.Warn("events: read the changes", "err", err)
	} else {
		w.last = now
	}
	if err := w.pollModules(publish); err != nil {
		w.log.Warn("events: read the module states", "err", err)
	}
}

func (w *watcher) pollChanges(from time.Time, publish bool) error {
	cutoff := from.UTC().Format(timeFormat)
	rows, err := w.db.Read().QueryContext(context.Background(),
		"SELECT id, host_id, action, version, state, updated_at FROM core_changes WHERE updated_at >= ? ORDER BY updated_at, id", cutoff)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var out []ChangeEvent
	var rechecks []recheck
	lost := false
	read := map[string]changeSeen{}
	for rows.Next() {
		var ev ChangeEvent
		var version int
		var at string
		if err := rows.Scan(&ev.ChangeID, &ev.HostID, &ev.Action, &version, &ev.State, &at); err != nil {
			return err
		}
		seen := changeSeen{at: at, state: ev.State}
		if w.changes[ev.ChangeID] == seen {
			continue
		}
		read[ev.ChangeID] = seen
		// The recheck does not depend on the visible filter: a hidden change
		// still changes what the host has installed.
		if mods := w.opts.rechecks(ev.Action, version, ev.State); publish && len(mods) > 0 {
			rechecks = append(rechecks, recheck{changeID: ev.ChangeID, host: ev.HostID, modules: mods})
		}
		if !w.visible(core.ChangeView{ID: ev.ChangeID, HostID: ev.HostID, Action: ev.Action, Version: version, State: ev.State}) {
			continue
		}
		if ev.UpdatedAt, err = time.Parse(timeFormat, at); err != nil {
			w.log.Warn("events: a change's updated_at does not parse; its event is skipped", "change", ev.ChangeID, "updatedAt", at, "err", err)
			lost = true
			continue
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, seen := range read {
		w.changes[id] = seen
	}
	for id, seen := range w.changes {
		if seen.at < cutoff {
			delete(w.changes, id)
		}
	}
	if len(rechecks) > 0 {
		w.startRechecks(rechecks)
	}
	if publish {
		for _, ev := range out {
			w.bus.Publish(TypeChange, ev)
		}
		if lost {
			w.bus.Publish(TypeReset, resetData)
		}
	}
	return nil
}

// startRechecks rechecks each ended change's modules in the background, so
// an agent slow to answer never holds up the events. A controller-side
// composite has no host of its own; its steps' hosts are rechecked.
func (w *watcher) startRechecks(rechecks []recheck) {
	go func() {
		for _, r := range rechecks {
			hosts := []string{r.host}
			if r.host == "" {
				var err error
				if hosts, err = w.stepHosts(r.changeID); err != nil {
					w.log.Warn("events: read a composite's step hosts; its modules are not rechecked", "change", r.changeID, "err", err)
					continue
				}
			}
			for _, host := range hosts {
				ctx, cancel := context.WithTimeout(context.Background(), agentReadTimeout)
				if err := w.opts.rechecker.RecheckModules(ctx, host, r.modules); err != nil {
					w.log.Warn("events: recheck modules", "change", r.changeID, "host", host, "err", err)
				}
				cancel()
			}
		}
	}()
}

func (w *watcher) stepHosts(changeID string) ([]string, error) {
	rows, err := w.db.Read().QueryContext(context.Background(),
		"SELECT DISTINCT host_id FROM core_composite_steps WHERE change_id = ? AND host_id != '' ORDER BY host_id", changeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var hosts []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		hosts = append(hosts, h)
	}
	return hosts, rows.Err()
}

func (w *watcher) pollModules(publish bool) error {
	rows, err := w.db.Read().QueryContext(context.Background(),
		"SELECT host_id, module_id, enabled, available FROM core_module_state ORDER BY host_id, module_id")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	current := map[moduleKey]moduleSeen{}
	var out []ModuleEvent
	for rows.Next() {
		var ev ModuleEvent
		if err := rows.Scan(&ev.HostID, &ev.ModuleID, &ev.Enabled, &ev.Available); err != nil {
			return err
		}
		k, s := moduleKey{ev.HostID, ev.ModuleID}, moduleSeen{ev.Enabled, ev.Available}
		current[k] = s
		if prev, ok := w.modules[k]; !ok || prev != s {
			out = append(out, ev)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.modules = current
	if publish {
		for _, ev := range out {
			w.bus.Publish(TypeModule, ev)
		}
	}
	return nil
}

// AgentChanges is an audit OnEntries piece: for each distinct change id of a
// page it reads the change through change and publishes its ChangeEvent
// when visible accepts it; a failed read is logged and skipped, and one
// reset after the page's events tells the subscribers to refetch. OnEntries
// runs under the ingestion lock and a read is a request to the agent, so the
// reads run on their own goroutine.
func AgentChanges(bus *Bus, change func(ctx context.Context, hostID, changeID string) (core.ChangeView, error),
	visible func(core.ChangeView) bool, log *slog.Logger, opts ...Option) func(hostID string, entries []core.JournalEntry) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	o := newOptions(opts, log)
	return func(hostID string, entries []core.JournalEntry) {
		var ids []string
		seen := map[string]bool{}
		for _, e := range entries {
			if e.ChangeID != "" && !seen[e.ChangeID] {
				seen[e.ChangeID] = true
				ids = append(ids, e.ChangeID)
			}
		}
		if len(ids) == 0 {
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), agentReadTimeout)
			defer cancel()
			lost := false
			for _, id := range ids {
				v, err := change(ctx, hostID, id)
				if err != nil {
					log.Warn("events: read an ingested change; its event is skipped", "host", hostID, "change", id, "err", err)
					lost = true
					continue
				}
				if mods := o.rechecks(v.Action, v.Version, v.State); len(mods) > 0 {
					if err := o.rechecker.RecheckModules(ctx, hostID, mods); err != nil {
						log.Warn("events: recheck modules", "host", hostID, "change", id, "err", err)
					}
				}
				if !visible(v) {
					continue
				}
				bus.Publish(TypeChange, ChangeEvent{HostID: hostID, ChangeID: id, Action: v.Action, State: v.State, UpdatedAt: v.UpdatedAt})
			}
			if lost {
				bus.Publish(TypeReset, resetData)
			}
		}()
	}
}
