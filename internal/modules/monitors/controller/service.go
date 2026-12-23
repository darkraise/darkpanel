package controller

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/coreactions"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

const (
	// ServiceName is the name of the service that takes the checks; its hosts know it as system:monitors.run.
	ServiceName = moduleID + ".run"

	tick      = 10 * time.Second
	batchTime = 50 * time.Second // a host ends a batch within 45
	settling  = 120              // seconds after a start in which nothing goes down: agents and networks come back first
)

var (
	refRun = core.ActionRef{Name: moduleID + ".check.run", Version: 1}
	refTry = core.ActionRef{Name: moduleID + ".check.try", Version: 1}

	checker = core.Principal{Actor: "system:" + ServiceName, Scope: core.ScopeRead, Source: "service"}
)

// The handlers of the actions belong to another module value than the contribution, so they reach what it was given, and
// the service, through these.
var (
	dispatcher atomic.Pointer[ext.Dispatcher]
	current    atomic.Pointer[service] // the one that runs
	running    atomic.Bool             // whether it takes checks: it waits for a clock it can trust first
)

// Services returns the service that takes the checks. It also registers what the plans of the hosts' actions say about
// monitors.
func Services(deps ext.Deps) []ext.Service {
	dispatcher.Store(&deps.Dispatch)
	coreactions.RegisterHostReferrer(moduleID+".monitors", referrer)
	return []ext.Service{{Name: ServiceName, Run: func(ctx context.Context) error { return newService(deps, kernelSynced).run(ctx) }}}
}

// wake lets the checks that a change made due begin now.
func wake() {
	if s := current.Load(); s != nil {
		select {
		case s.changed <- struct{}{}:
		default:
		}
	}
}

// service is one run of monitors.run. Its goroutine owns every decision: it asks the hosts for the checks that are due,
// judges their results, keeps the states and sends the messages. The database is the truth; what is held here can be lost.
type service struct {
	db       *store.DB
	dispatch ext.Dispatcher
	notifier core.Notifier
	clock    core.Clock
	log      *slog.Logger
	synced   func() bool // whether the kernel calls the clock synchronised

	changed chan struct{} // a change made checks due
	wants   chan []want   // people who wait for a check
	answers chan answer
	gone    chan struct{}  // closed at the end
	batches sync.WaitGroup // their goroutines

	seen    time.Time               // the clock, when it was last looked at
	waiting map[int64][]chan string // who waits for a check, by the key of the monitor
	told    map[int64]string        // what this pass has to tell them
	start
}

// start is what the service knows since its last start, which is also when the machine slept or its clock was set: then
// nothing from before can be compared with now.
type start struct {
	began     int64
	trusted   bool             // the clock, so checks are taken
	plausible bool             // the clock was near the newest stored check when the service began to trust it
	straight  bool             // nothing that is stored lies ahead of the clock
	booked    int64            // the hour in which the history was booked for the last time
	open      map[*batch]bool  // the batches in flight
	flights   map[int64]*batch // the newest one with each monitor
	traces    map[int64]*trace // of each monitor
	held      map[string]hold  // the hosts that are left alone
	past      map[string]past  // the last problem of each host that is over
	sent      sent             // the messages that went out
}

// trace is what the service knows of the checks of a monitor since its start, beside what is stored.
type trace struct {
	sentAt  int64 // when it was sent to its host for the last time, and in which version
	rev     int
	excused int64 // until when an alert about something else told why it has no result

	began, ended time.Time // of the last check that brought a result
	waits        time.Time // the first time it was sent since then
	learnt       time.Time // when the first failure in a row was known, zero when that was before the start
	ripe         time.Time // when there were enough of them for a verdict
	asked        bool      // whether others were asked since then for its sake
}

// hold is until when a host that could not check is left alone, unless something about it changes.
type hold struct {
	until int64
	as    place
}

// past is a problem that is over, and since when.
type past struct {
	problem string
	until   int64
}

func newService(deps ext.Deps, synced func() bool) *service {
	return &service{db: deps.DB, dispatch: deps.Dispatch, notifier: core.NotifierOrNop(deps.Notifier), clock: deps.Clock, log: deps.Log,
		synced: synced, changed: make(chan struct{}, 1), wants: make(chan []want), answers: make(chan answer), gone: make(chan struct{}),
		waiting: map[int64][]chan string{}}
}

// begin is a start: it forgets the batches in flight.
func (s *service) begin(now int64) {
	running.Store(false)
	for b := range s.open {
		b.cancel()
	}
	s.start = start{began: now, open: map[*batch]bool{}, flights: map[int64]*batch{}, traces: map[int64]*trace{},
		held: map[string]hold{}, past: map[string]past{}, sent: sent{}}
}

// run makes a pass at every tick, after a change, for each person who waits for a check and for each batch that ends. An
// error of the database ends it, and it is started again.
func (s *service) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer s.batches.Wait()
	defer cancel()
	current.Store(s)
	defer func() {
		running.Store(false)
		current.Store(nil)
		close(s.gone)
	}()
	var ticked chan struct{}
	var timer core.Timer
	arm := func() {
		ticked = make(chan struct{})
		timer = s.clock.AfterFunc(tick, func() { close(ticked) })
	}
	arm()
	defer func() { timer.Stop() }()
	var came *answer
	for send := true; ; {
		if err := s.pass(ctx, came, send); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		came, send = nil, true
		select {
		case <-ctx.Done():
			return nil
		case <-ticked:
			arm()
		case <-s.changed:
		case list := <-s.wants:
			for _, w := range list {
				s.waiting[w.n] = append(s.waiting[w.n], w.reply)
			}
		case a := <-s.answers:
			came, send = &a, false
		}
	}
}

// pass goes over all monitors once: it takes the answer that came, ends the pauses that are over, gives each monitor the
// state that its results make now, and tells what became of the alerts. It reads and writes in one transaction, so a
// change by a person falls before it or after it. Then it sends the checks that people wait for and, if send says so,
// those that are due.
func (s *service) pass(ctx context.Context, came *answer, send bool) error {
	at := s.clock.Now().Round(0)
	now := at.Unix()
	if ok, err := s.look(ctx, at); err != nil || !ok {
		s.dismiss(check.Stopped)
		return err
	}
	var list []known
	var groups map[string]*peers
	hosts := map[string]place{}
	s.told = map[int64]string{}
	if err := s.db.Write(ctx, func(tx *sql.Tx) error {
		if !running.Load() {
			if err := recall(ctx, tx, now); err != nil {
				return err
			}
		}
		if err := s.straighten(ctx, tx, now); err != nil {
			return err
		}
		if err := tidy(ctx, tx, now); err != nil {
			return err
		}
		var err error
		if list, err = survey(ctx, tx, "TRUE"); err != nil {
			return err
		}
		asked, err := places(ctx, tx, "h.id IN (SELECT place_id FROM monitors_monitors WHERE paused_at IS NULL)")
		if err != nil {
			return err
		}
		for _, p := range asked {
			hosts[p.id] = p
		}
		was := make([]standing, len(list))
		for i := range list {
			was[i] = list[i].standing
		}
		cuts, err := loadCuts(ctx, tx)
		if err != nil {
			return err
		}
		groups = s.gather(list, cuts)
		if came != nil {
			if err := s.take(ctx, tx, *came, list, hosts, at); err != nil {
				return err
			}
		}
		s.decide(groups, at)
		for i := range list {
			k := &list[i]
			if k.pausedAt != 0 {
				continue
			}
			k.age(now)
			if err := k.save(ctx, tx, was[i], now); err != nil {
				return err
			}
		}
		if err := saveCuts(ctx, tx, groups); err != nil {
			return err
		}
		if err := mend(ctx, tx, now); err != nil {
			return err
		}
		if err := s.alarm(ctx, tx, list, groups, at); err != nil {
			return err
		}
		return s.hourly(ctx, tx, list, now)
	}); err != nil {
		return err
	}
	running.Store(true)
	for n, reason := range s.told {
		s.tell(n, reason)
	}
	s.hurry(ctx, list, hosts, now)
	if send {
		s.send(groups, hosts, at, func(place string, list []*known) { s.post(ctx, place, list, false, now) })
	}
	return nil
}

// hourly does the work of the first pass in each hour: it books what the hours and days before came to, which the first
// pass after a start does as well, and deletes what is too old, for which it waits an hour after a start.
func (s *service) hourly(ctx context.Context, tx *sql.Tx, list []known, now int64) error {
	if now/hour == s.booked {
		return nil
	}
	s.booked = now / hour
	if err := book(ctx, tx, list, now); err != nil {
		return err
	}
	if now-s.began < hour {
		return nil
	}
	return s.purge(ctx, tx, now)
}

// tidy ends the pauses that are over, dated by their end, and forgets the problem of each host that has nothing to check
// now, since nobody would notice when that is over.
func tidy(ctx context.Context, tx *sql.Tx, now int64) error {
	over, err := survey(ctx, tx, "m.paused_until <= ?", now)
	if err != nil {
		return err
	}
	for _, k := range over {
		if err := resume(ctx, tx, k.monitor, k.pausedUntil); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE monitors_places SET problem = 0, problem_since = 0 WHERE problem <> 0
		AND host_id NOT IN (SELECT place_id FROM monitors_monitors WHERE place_id IS NOT NULL AND paused_at IS NULL)`); err != nil {
		return fmt.Errorf("monitors: forget the problems of hosts: %w", err)
	}
	return nil
}

// isHeld reports whether p, the host that checks k, is left alone now. It is not for a monitor that it has not been sent
// yet as it is now, such as one that was just added or resumed.
func (s *service) isHeld(k *known, p place, now int64) bool {
	h, ok := s.held[p.id]
	return ok && now < h.until && h.as == p && k.trace.rev == k.rev
}
