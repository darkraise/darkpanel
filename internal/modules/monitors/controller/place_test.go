package controller_test

import (
	"cmp"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
)

// wires are what the monitors reach, each at an address of its own.
type wires struct {
	mu        sync.Mutex
	addresses map[string]string // by id
	reasons   map[string]string // of the monitors that fail
	networks  map[string]string // of the others than public
	next      string            // the network of those that are checked for the first time, "" for public
}

// apart gives each monitor of f an address of its own.
func (f *fleet) apart() *wires {
	l := &wires{addresses: map[string]string{}, reasons: map[string]string{}, networks: map[string]string{}}
	f.answers(func(_ string, c check.Check, _ time.Time) (check.Result, time.Duration) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.addresses[c.ID] == "" {
			net := map[string]string{"": "203.0.113", "nearby": "198.51.100", "private": "10.0.0", "tailnet": "100.64.0"}[l.next]
			l.addresses[c.ID], l.networks[c.ID] = fmt.Sprintf("%s.%d", net, len(l.addresses)+1), l.next
		}
		r, took := passed(), 120*time.Millisecond
		if reason := l.reasons[c.ID]; reason != "" {
			r = ended(reason)
			if reason == check.Timeout {
				took = time.Duration(c.TimeoutSeconds) * time.Second
			}
		}
		if r.Address, r.Network = l.addresses[c.ID], cmp.Or(l.networks[c.ID], "public"); r.Reason == check.DNSFailed {
			r.Address, r.Network = "", ""
		}
		return r, took
	})
	return l
}

// fail lets the checks of ids end with reason from now on, or pass for "".
func (l *wires) fail(reason string, ids ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, id := range ids {
		l.reasons[id] = reason
	}
}

// in puts the monitors that are added from now on into network.
func (l *wires) in(network string) {
	synctest.Wait() // until those that were added before are on their way
	l.mu.Lock()
	defer l.mu.Unlock()
	l.next = network
}

// soon lets time pass until done says so, for ten minutes at most.
func (f *fleet) soon(what string, done func() bool) {
	f.Helper()
	for range 600 {
		if done() {
			return
		}
		f.pass(time.Second)
	}
	f.Fatalf("within ten minutes it does not happen that %s", what)
}

// problem is what keeps the first host of the list from checking.
func (f *fleet) problem() string {
	f.Helper()
	p := f.list(admin).Places[0]
	if (p.Problem == "") != (p.Since == nil) || p.Since != nil && p.Since.After(f.wall.Now()) {
		f.Errorf("at %s the host is %s", clock(f.wall.Now()), short(p))
	}
	return p.Problem
}

// TestCutOff shows that what a place is cut off from outlives a restart, what people see of it, and that it can be asked
// all the same.
func TestCutOff(t *testing.T) {
	inFleet(t, func(f *fleet) {
		l := f.apart()
		f.pass(3 * time.Second) // so that no tick falls on what a person does
		ids := []string{f.add(website("a")), f.add(website("b")), f.add(website("c"))}
		f.pass(10 * time.Minute)
		l.fail(check.Timeout, ids...)
		f.soon("the host is cut off", func() bool { return f.problem() != "" })
		found := f.wall.Now()
		if p := f.list(admin).Places[0]; p.Problem != check.CutPublic || p.Detail != "ctl reaches no address on the internet" || p.Unmeasured != 3 ||
			found.Sub(*p.Since) > 90*time.Second {
			t.Errorf("at %s the host is %s", clock(found), short(p))
		}
		was := map[string]string{}
		for _, id := range ids {
			was[id] = f.state(id)
			if !strings.HasPrefix(was[id], "unmeasured since ") || !strings.HasSuffix(was[id], ": ctl reaches no address on the internet") {
				t.Errorf("a monitor of a place that is cut off is %s", was[id])
			}
		}

		// "Check now" asks, and its failure changes nothing.
		if a := <-f.ask(admin, ids[0]); a.err != nil || a.out.Results[0].Problem != "" || a.out.Results[0].Monitor.Last.Detail != "no answer within 10 s" ||
			a.out.Results[0].Monitor.State != "unmeasured" || a.out.Results[0].Monitor.Run != nil {
			t.Errorf("a check of a monitor behind a cut-off answers %s, %v", short(a.out), a.err)
		}

		// Nor does a check that brings no result.
		l.fail(check.PlaceBusy, ids...)
		f.pass(30 * time.Second)
		for _, id := range ids {
			if s := f.state(id); s != was[id] {
				t.Errorf("a monitor whose check was skipped is %s, which was %s", s, was[id])
			}
		}
		l.fail(check.Timeout, ids...)

		// The reason is that of the place while it is away, and the cut-off again after that.
		f.fail("ctl", offline)
		f.pass(30 * time.Second)
		if s := f.state(ids[1]); f.problem() != check.PlaceOffline || !strings.HasSuffix(s, ": ctl is offline") {
			t.Errorf("while its host is offline a monitor is %s", s)
		}
		f.fail("ctl", nil)
		f.pass(40 * time.Second)
		f.stop()
		f.pass(20 * time.Second)
		f.begin()
		f.pass(5 * time.Minute)
		if f.problem() != check.CutPublic {
			t.Errorf("after a restart the host has the problem %q", f.problem())
		}
		for _, id := range ids {
			if s := f.state(id); s != was[id] {
				t.Errorf("after a restart a monitor is %s, which was %s", s, was[id])
			}
		}

		l.fail("", ids[2])
		back := f.wall.Now()
		f.pass(45 * time.Second) // a few are asked every 20 seconds, and the others of that batch take ten to fail
		if s := f.state(ids[2]); f.problem() != "" || !strings.HasPrefix(s, "up since ") {
			t.Errorf("once one answers it is %s, and the host has the problem %q", s, f.problem())
		}
		l.fail("", ids...)
		f.pass(time.Minute)
		for _, id := range ids {
			if h := f.history(id); len(h) != 4 || !strings.HasSuffix(h[2], " unmeasured: the host it is checked from reaches no address on the internet") ||
				!strings.HasSuffix(h[3], " up: ") || h[3][:8] < clock(back) {
				t.Errorf("after %s the history is %q", clock(back), h)
			}
		}
	})
}

// TestCutOffAcrossAStep has a place cut off under a clock that is hours ahead, and sets the clock right.
func TestCutOffAcrossAStep(t *testing.T) {
	for _, synced := range []bool{true, false} {
		t.Run(fmt.Sprintf("synchronised %t", synced), func(t *testing.T) {
			inFleet(t, func(f *fleet) {
				l := f.apart()
				ids := []string{f.add(website("a")), f.add(website("b"))}
				f.pass(5 * time.Minute)
				f.synced.Store(false)
				f.wall.set(5 * time.Hour)
				f.pass(5 * time.Minute)
				l.fail(check.Timeout, ids...)
				f.soon("the host is cut off", func() bool { return f.problem() != "" })
				f.wall.set(-5 * time.Hour)
				f.synced.Store(synced)
				right := f.wall.Now()
				f.pass(5 * time.Second)
				f.pass(11 * time.Minute) // which is as long as the service waits for a clock it can trust
				if f.problem() != check.CutPublic {
					t.Fatalf("after the step the host has the problem %q", f.problem())
				}
				if synced {
					if n := f.number(`SELECT count(*) FROM monitors_places, json_each(cuts) WHERE max(value ->> 'since', value ->> 'found') > ?`, f.wall.Now().Unix()); n != 0 {
						t.Errorf("%d of its cut-offs lie ahead", n)
					}
				}
				l.fail("", ids[0])
				f.pass(45 * time.Second)
				if f.problem() != "" {
					t.Errorf("45 s after one answers again the host has the problem %q", f.problem())
				}
				f.agrees("after the cut-off", ids...)
				if h := f.history(ids[0]); !strings.HasSuffix(h[len(h)-1], " up: ") || h[len(h)-1][:8] < clock(right) {
					t.Errorf("the clock was right from %s on, and the history is %q", clock(right), h)
				}
			})
		})
	}
}

// TestRunWithoutAHost deletes a host while one of its monitors fails and waits for what another one shows. Nobody can
// say then that its target is dead.
func TestRunWithoutAHost(t *testing.T) {
	inFleet(t, func(f *fleet) {
		l := f.apart()
		fails, silent := f.at("fails", "", "web-1"), f.at("silent", "", "web-1")
		f.pass(5 * time.Minute)
		l.fail(check.Timeout, fails)
		l.fail(check.PlaceBusy, silent)
		f.soon("three checks have failed", func() bool { r := f.details(admin, fails).Monitor.Run; return r != nil && r.Count == 3 })
		f.pass(time.Minute)
		if m := f.details(admin, fails).Monitor; m.State != "up" || m.Run == nil || m.Run.Count != 3 {
			t.Fatalf("while another brings no result the monitor is %s", short(m))
		}
		f.sql(`DELETE FROM core_hosts WHERE id = 'web-1'`)
		f.pass(5 * time.Minute)
		if h := f.history(fails); len(h) != 3 || !strings.HasSuffix(h[2], " unmeasured: the host it was checked from was deleted") {
			t.Errorf("once its host is gone the history is %q", h)
		}
	})
}
