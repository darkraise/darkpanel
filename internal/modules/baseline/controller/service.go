package controller

import (
	"context"
	"hash/fnv"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

const (
	// serviceName is the name of the service that checks the hosts, which know
	// it as system:baseline.check.
	serviceName = moduleID + ".check"

	tick = time.Minute
	// places is how many hosts are checked at a time, and maxAsked how many of
	// them because somebody asked: the daily checks go on whatever people do.
	places   = 4
	maxAsked = 3
	// fresh is how long a good check answers whoever asks for one.
	fresh = 10 * time.Second
	// retryAfter is how long a host is left alone after a check that failed
	// as a whole while the host was connected.
	retryAfter = time.Hour
)

// current is the service that runs. The actions belong to another module
// value than the contribution, so they reach it through this.
var current atomic.Pointer[service]

// Services returns the service that checks the hosts.
func Services(deps ext.Deps) []ext.Service {
	return []ext.Service{{Name: serviceName, Run: func(ctx context.Context) error { return newService(deps).run(ctx) }}}
}

// service is one run of baseline.check. The database says which hosts are
// due; what is held here can be lost.
type service struct {
	db        *store.DB
	dispatch  ext.Dispatcher
	resources ext.Resources
	notifier  core.Notifier
	clock     core.Clock
	log       *slog.Logger

	changed chan struct{} // a place may be free, or somebody asks for a check
	checks  sync.WaitGroup

	mu      sync.Mutex
	asked   []string             // the hosts that wait for a check that somebody asked for
	running map[string]*flight   // by host
	tried   map[string]bool      // the hosts of the checks that ended since the last tick
	ended   map[string]time.Time // when the last good check of a host ended, for a while
}

// flight is a check that runs.
type flight struct {
	asked  bool // it has one of the places for those who ask
	wanted bool // somebody waits to see how it ends
}

func newService(deps ext.Deps) *service {
	return &service{db: deps.DB, dispatch: deps.Dispatch, resources: deps.Resources, notifier: core.NotifierOrNop(deps.Notifier), clock: deps.Clock,
		log: deps.Log, changed: make(chan struct{}, 1), running: map[string]*flight{}, tried: map[string]bool{}, ended: map[string]time.Time{}}
}

func (s *service) run(ctx context.Context) error {
	defer s.checks.Wait()
	current.Store(s)
	defer current.CompareAndSwap(s, nil)
	for {
		ticked := make(chan struct{})
		timer := s.clock.AfterFunc(tick, func() { close(ticked) })
		s.begin()
		for waiting := true; waiting; {
			if err := s.fill(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("baseline: look for the hosts to check", "error", err)
			}
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-s.changed:
			case <-ticked:
				waiting = false
			}
		}
	}
}

// begin starts a tick: a host that could not be checked in the last one may
// be tried again.
func (s *service) begin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.tried)
	maps.DeleteFunc(s.ended, func(host string, _ time.Time) bool { return !s.recent(host) })
}

// nudge lets the service look for a host to check.
func (s *service) nudge() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

// fill starts checks while there are places: first those that somebody asked
// for, then the daily ones, the host that was not checked for the longest
// time first. A host that is offline answers so at once, and the next one gets
// its place.
func (s *service) fill(ctx context.Context) error {
	now := s.clock.Now()
	hosts, err := loadHosts(ctx, s.db.Read(), now, ` ORDER BY coalesce(r.checked_at, ''), h.id`)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := 0
	for _, f := range s.running {
		if f.asked {
			taken++
		}
	}
	for ; len(s.asked) > 0 && taken < maxAsked && len(s.running) < places; taken++ {
		s.start(ctx, s.asked[0], true)
	}
	for _, h := range hosts {
		if len(s.running) < places && s.running[h.id] == nil && !s.tried[h.id] && h.due(now) {
			s.start(ctx, h.id, false)
		}
	}
	return nil
}

// start checks a host. The caller holds s.mu.
func (s *service) start(ctx context.Context, host string, asked bool) {
	f := &flight{asked: asked, wanted: slices.Contains(s.asked, host)}
	s.asked = slices.DeleteFunc(s.asked, func(h string) bool { return h == host })
	s.running[host] = f
	s.checks.Go(func() {
		why, err := s.check(ctx, host)
		s.mu.Lock()
		switch {
		case err == nil:
			s.ended[host] = s.clock.Now()
		// That a daily check finds the host offline is nothing to keep.
		case f.wanted || errcode.From(err).Code != errcode.HostOffline:
			s.mu.Unlock()
			s.fail(ctx, host, why, err)
			s.mu.Lock()
		}
		delete(s.running, host)
		s.tried[host] = true
		s.mu.Unlock()
		s.nudge()
	})
}

// recent reports whether a good check of a host has just ended. One that failed
// has looked at nothing. The caller holds s.mu.
func (s *service) recent(host string) bool {
	at, ok := s.ended[host]
	ago := s.clock.Now().Sub(at)
	return ok && ago >= 0 && ago < fresh
}

// ask puts a host in line for a check, unless one runs or has just ended well.
func (s *service) ask(host string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch f := s.running[host]; {
	case f != nil:
		f.wanted = true
		return resultRunning
	case s.recent(host):
		return resultRecent
	case !slices.Contains(s.asked, host):
		s.asked = append(s.asked, host)
		s.nudge()
	}
	return resultStarted
}

// checking is what the checks that run or wait do now, by host. A read asks for
// it before it looks at the reports: a check stores its report before it ends,
// so whoever finds none running also finds what the last one stored.
func checking() map[string]string {
	out := map[string]string{}
	s := current.Load()
	if s == nil {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, host := range s.asked {
		out[host] = report.CheckingWaiting
	}
	for host := range s.running {
		out[host] = report.CheckingRunning
	}
	return out
}

// slot is the last moment up to now at which a host was due: the same minute
// of every day, spread over the day by its id.
func slot(host string, now time.Time) time.Time {
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(moduleID + ":" + host))
	now = now.UTC()
	at := time.Date(now.Year(), now.Month(), now.Day(), 0, int(sum.Sum32()%(24*60)), 0, 0, time.UTC)
	if at.After(now) {
		at = at.AddDate(0, 0, -1)
	}
	return at
}

// ahead reports whether the time of a check lies ahead of the clock, which
// was set back since then.
func ahead(at string, now time.Time) bool { return at > stamp(now.Add(time.Minute)) }

// due reports whether h, as it was read at now, is to be checked. A check that
// failed is made again at the time that the report names.
func (h host) due(now time.Time) bool {
	if _, no := notChecked[h.state()]; no {
		return false
	}
	if h.failed != nil {
		return h.failed.NextAt == ""
	}
	return h.checkedAt < stamp(slot(h.id, now)) || ahead(h.checkedAt, now)
}
