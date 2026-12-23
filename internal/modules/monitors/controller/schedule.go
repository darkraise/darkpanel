package controller

import (
	"cmp"
	"context"
	"encoding/json"
	"hash/fnv"
	"slices"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

const (
	maxBatch     = 100 // checks
	maxScheduled = 3   // batches of the schedule in flight at one place
	maxFlying    = 64  // and at all places
	slowFrom     = 10  // seconds of timeout above which a check goes into a batch of its own kind

	lookAfter = 20 // seconds from a check to the next one while its monitor is undecided
	askAgain  = 60 // seconds from a host that could not check to the next attempt
)

// Turn is the second of each interval at which the monitor with this id is checked. It spreads the monitors, and it is
// the same after a restart.
func Turn(id string, interval int) int {
	h := fnv.New32()
	_, _ = h.Write([]byte(id))
	return int(h.Sum32() % uint32(interval)) //nolint:gosec // G115: an interval has at most 3,600 seconds
}

// idle is for how many seconds k has not been sent to its host, as far as that is known. A clock that was ahead can have
// dated the last time, which says nothing.
func (k *known) idle(now int64) int64 {
	sent := cmp.Or(k.trace.sentAt, k.checkedAt)
	if sent > now {
		sent = 0
	}
	return now - sent
}

// isFree reports whether k can be sent: it is not on its way, and its host is not unable to check it, which lasts.
func (s *service) isFree(k *known, now int64) bool {
	unable := k.miss != 0 && k.miss != check.Number(check.PlaceBusy)
	return k.PlaceID != "" && !s.isFlying(k) && (!unable || k.idle(now) >= askAgain)
}

// isDue reports whether k is to be checked: when its turn has come since its last check, so one that was missed stays
// due and a monitor that was never checked is due at once. While k is undecided a check soon after the last one stands in
// for its turns, which come less often. While something keeps its results away it is due at any time, because only a check
// shows that this is over.
func (s *service) isDue(k *known, now int64) bool {
	interval := int64(k.IntervalSeconds)
	switch {
	case !s.isFree(k, now):
		return false
	case k.checkedAt > now: // by a clock that was ahead
		return true
	case k.undecided():
		return k.idle(now) >= lookAfter
	case k.state == stateUnmeasured || k.problem != "":
		return true
	}
	return now-(now-int64(Turn(k.id, k.IntervalSeconds)))%interval > k.checkedAt
}

// due are the monitors of p that are to be checked now. Of those that a cut-off hides only a few are.
func (s *service) due(p *peers, now int64) []*known {
	var out []*known
	hidden := map[string][]*known{} // by scope
	for _, k := range p.list {
		if scope := p.cutFrom(k); scope != "" {
			hidden[scope] = append(hidden[scope], k)
		} else if s.isDue(k, now) {
			out = append(out, k)
		}
	}
	for _, list := range hidden {
		out = append(out, s.retried(list, now)...)
	}
	return out
}

// lane is what goes into batches of its own.
type lane struct {
	place string
	slow  bool
}

// send gives the checks that are due to post, in batches. What finds no room in the limits stays due, and those that were
// checked longest ago go first, so that nothing waits for ever.
func (s *service) send(groups map[string]*peers, hosts map[string]place, at time.Time, post func(place string, list []*known)) {
	now := at.Unix()
	var due []*known
	taken := map[*known]bool{} // those that go anyway
	for id, p := range groups {
		for _, k := range s.due(p, now) {
			if !s.isHeld(k, hosts[id], now) {
				due, taken[k] = append(due, k), true
			}
		}
	}
	slices.SortFunc(due, func(a, b *known) int { return cmp.Or(cmp.Compare(a.checkedAt, b.checkedAt), cmp.Compare(a.n, b.n)) })
	var order []lane
	lanes := map[lane][]*known{}
	for _, k := range due {
		l := lane{place: k.PlaceID, slow: k.TimeoutSeconds > slowFrom}
		if lanes[l] == nil {
			order = append(order, l)
		}
		lanes[l] = append(lanes[l], k)
	}
	for _, l := range order {
		for part := range slices.Chunk(s.arrange(groups[l.place], lanes[l], taken, at), maxBatch) {
			if here, all := s.flying(l.place, false); here < maxScheduled && all < maxFlying {
				post(l.place, part)
			}
		}
	}
}

// arrange orders the checks of a lane, whose first ones begin first: those of a turn, those that decide, and at the end
// the ones that have to prove something, right behind their controls.
func (s *service) arrange(p *peers, due []*known, taken map[*known]bool, at time.Time) []*known {
	var turns, runs, looks []*known
	for _, k := range due {
		switch {
		case k.isLook():
			looks = append(looks, k)
		case k.undecided():
			runs = append(runs, k)
		default:
			turns = append(turns, k)
		}
	}
	return slices.Concat(turns, runs, s.controls(p, looks, taken, at), looks)
}

// batch is the checks that one read carries to a place.
type batch struct {
	place   string
	hurried bool           // for "Check now"
	revs    map[string]int // the version of each monitor in it, by id
	keys    []int64        // of these monitors
	sent    time.Time
	cancel  context.CancelFunc
}

// flying counts the batches in flight at place, and those at all places, either of the schedule or of "Check now".
func (s *service) flying(place string, hurried bool) (here, all int) {
	for b := range s.open {
		if b.hurried == hurried {
			all++
			if b.place == place {
				here++
			}
		}
	}
	return here, all
}

// isFlying reports whether a check of k, as it is defined now, is on its way.
func (s *service) isFlying(k *known) bool {
	b := s.flights[k.n]
	return b != nil && b.revs[k.id] == k.rev
}

// land takes b out of what is in flight.
func (s *service) land(b *batch) {
	delete(s.open, b)
	for _, n := range b.keys {
		if s.flights[n] == b {
			delete(s.flights, n)
		}
	}
}

// launch notes that the checks of list are on their way to place, as one batch.
func (s *service) launch(place string, list []*known, hurried bool, now int64, sent time.Time) *batch {
	b := &batch{place: place, hurried: hurried, revs: map[string]int{}, sent: sent}
	for _, k := range list {
		b.revs[k.id], b.keys = k.rev, append(b.keys, k.n)
		s.flights[k.n], k.trace.sentAt, k.trace.rev = b, now, k.rev
		if k.trace.waits.IsZero() {
			k.trace.waits = sent
		}
	}
	s.open[b] = true
	return b
}

// post sends the checks of list, which place takes, as one batch. Its goroutine only reads and hands the answer back.
func (s *service) post(ctx context.Context, place string, list []*known, hurried bool, now int64) {
	b := s.launch(place, list, hurried, now, s.clock.Now().Round(0))
	in := check.RunInput{At: b.sent, Now: hurried}
	kinds := map[string]string{}
	for _, k := range list {
		c := k.measured()
		c.ID = k.id
		in.Checks = append(in.Checks, c)
		kinds[k.id] = k.Kind
	}
	raw, _ := json.Marshal(in) // checks always marshal
	run := ctx
	ctx, b.cancel = context.WithCancel(ctx)
	timer := s.clock.AfterFunc(batchTime, b.cancel)
	s.batches.Go(func() {
		defer b.cancel()
		defer timer.Stop()
		a := answer{batch: b}
		out, err := s.dispatch.Read(ctx, checker, place, refRun, raw)
		if err == nil {
			a.results, err = accepted(out, kinds)
		}
		a.err, a.at = err, s.clock.Now().Round(0)
		select {
		case s.answers <- a:
		case <-run.Done():
		}
	})
}
