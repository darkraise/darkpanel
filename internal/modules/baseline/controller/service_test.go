package controller_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/baseline"
	"github.com/darkraise/darkpanel/internal/modules/baseline/controller"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

// t0 is when a fleet begins.
var t0 = time.Date(2026, 12, 23, 8, 0, 20, 0, time.UTC)

// wall is the clock of a controller in a bubble of testing/synctest. A test
// can set it, as an admin or a time server does; timers do not notice.
type wall struct{ ahead atomic.Int64 }

func (w *wall) Now() time.Time { return time.Now().Add(time.Duration(w.ahead.Load())).Round(0) }

func (w *wall) AfterFunc(d time.Duration, f func()) core.Timer { return time.AfterFunc(d, f) }

func (w *wall) set(by time.Duration) { w.ahead.Add(int64(by)) }

// fleet is a rig whose service runs. Time passes when the test sleeps, and
// what falls due meanwhile has happened then.
type fleet struct {
	*rig
	wall *wall
	stop func() // ends the service; begin starts it again
}

// inFleet runs test in a bubble, at t0 and before the service has begun.
func inFleet(t *testing.T, test func(f *fleet)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		w := &wall{}
		w.set(time.Until(t0))
		f := &fleet{rig: newRigAt(t, w), wall: w, stop: func() {}}
		t.Cleanup(func() { f.stop() })
		test(f)
	})
}

// begin starts the service, by the module's own contribution.
func (f *fleet) begin() {
	f.t.Helper()
	_, services, err := baseline.Module().(ext.Controller).Controller(f.deps())
	if err != nil || len(services) != 1 || services[0].Name != "baseline.check" {
		f.t.Fatalf("the module contributes %+v, %v; want the service baseline.check", services, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- services[0].Run(ctx) }()
	f.stop = sync.OnceFunc(func() {
		cancel()
		if err := <-done; err != nil {
			f.t.Errorf("the service ended with %v", err)
		}
	})
	synctest.Wait()
}

// pass lets d go by, and what falls due by then happen.
func (f *fleet) pass(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

// until lets time pass up to a moment.
func (f *fleet) until(at time.Time) { f.pass(at.Sub(f.wall.Now())) }

// checks are when the checks of a host began and ended: the first read of each
// begins it, and the last one ends it.
func (f *fleet) checks(host string) (out []call) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		switch {
		case c.host != host:
		case c.read == "firewall.exposure":
			out = append(out, *c)
		default:
			out[len(out)-1].end = c.end
		}
	}
	return out
}

// ask presses Check now as somebody who may operate the host.
func (f *fleet) ask(host string) string {
	f.t.Helper()
	var out controller.CheckResult
	if err := f.read(member(core.ScopeOperate, host), "baseline.report.check", map[string]any{"hostId": host}, &out); err != nil {
		f.t.Fatalf("Check now on %s: %v", host, err)
	}
	return out.State
}

func hosts(prefix string, n int) (out []string) {
	for i := range n {
		out = append(out, fmt.Sprintf("%s%02d", prefix, i))
	}
	return out
}

// The minute of a host is the same on every controller and every day. The
// expected ones were worked out apart from this code.
func TestSlot(t *testing.T) {
	now := time.Date(2026, 12, 23, 19, 10, 0, 0, time.FixedZone("", 7*3600)) // 12:10 in UTC
	for host, want := range map[string]string{
		"h1": "2026-12-22T19:15:00Z", "h2": "2026-12-22T22:14:00Z", "web-1": "2026-12-22T19:04:00Z", "01JFR7E0Z5M7Q0Y3C2V4T6A8BN": "2026-12-23T09:41:00Z",
	} {
		if got := controller.Slot(host, now).Format(time.RFC3339); got != want {
			t.Errorf("%s was due at %s, want %s", host, got, want)
		}
	}
	at := time.Date(2026, 12, 23, 19, 15, 0, 0, time.UTC)
	if got := controller.Slot("h1", at); !got.Equal(at) {
		t.Errorf("at its minute h1 was due at %v", got)
	}
}

func TestDailyCheck(t *testing.T) {
	inFleet(t, func(f *fleet) {
		all := hosts("h", 14)
		for _, h := range all {
			f.world(h)
			f.change(h, func(w *world) { w.takes = 25 * time.Second })
		}
		f.begin()
		f.pass(10 * time.Second)
		if now := f.report(admin, all[0]); now.Checking != report.CheckingRunning || now.State != report.StateNever {
			t.Errorf("while its first check runs, %s is %s, checking %q", all[0], now.State, now.Checking)
		}
		// Those without a report are checked at once, four at a time.
		f.pass(4*25*time.Second + time.Second)
		for i, h := range all {
			c := f.checks(h)
			if want := t0.Add(time.Duration(i/4) * 25 * time.Second); len(c) != 1 || !c[0].at.Equal(want) {
				t.Errorf("the first check of %s: %+v, want it at %v", h, c, want)
			}
		}
		// From then on once a day, each at its own minute.
		f.until(t0.Add(3*day + time.Minute))
		for _, h := range all {
			c := f.checks(h)
			due := controller.Slot(h, t0).Add(day)
			if len(c) != 4 {
				t.Errorf("in three days %s was checked %d times: %+v", h, len(c), c)
				continue
			}
			for i, one := range c[1:] {
				// At the next tick, and when many are due then, after those before it.
				if late := one.at.Sub(due.AddDate(0, 0, i)); late < 0 || late > 2*time.Minute {
					t.Errorf("on day %d %s was checked %v after its minute, %v", i+1, h, late, due)
				}
			}
			if r := f.report(admin, h); r.CheckedAt != stamped(c[3].end) || r.NextAt != stamped(due.AddDate(0, 0, 3)) || r.State != report.StateChecked || r.Checking != "" || r.Failed != nil {
				t.Errorf("the report of %s is %s, made at %s, the next is due at %s; want one of %v and %v", h, r.State, r.CheckedAt, r.NextAt, c[3].end, due.AddDate(0, 0, 3))
			}
		}
		for at := range together(f.rig) {
			if at > 4 {
				t.Errorf("%d hosts were checked at the same time", at)
			}
		}

		// A minute that passes while the controller is down is made up at the
		// next start, once. The other hosts wait for theirs.
		missed, day4 := all[5], f.wall.Now()
		due := controller.Slot(missed, day4).Add(day)
		f.until(due.Add(-time.Minute))
		f.stop()
		f.until(due.Add(90 * time.Minute))
		if n := len(f.checks(missed)); n != 4 {
			t.Fatalf("%d checks of %s without the service", n, missed)
		}
		began := f.wall.Now()
		f.begin()
		f.pass(5 * time.Minute)
		if c := f.checks(missed); len(c) != 5 || c[4].at.Sub(began) > time.Minute {
			t.Errorf("after the start at %v the checks of %s are %+v", began, missed, c)
		}
		for _, h := range all {
			last := f.checks(h)
			at := last[len(last)-1].at
			if passed := controller.Slot(h, began); at.Before(passed) || !at.Before(began) && passed.Before(due.Add(-time.Minute)) {
				t.Errorf("after the start at %v %s was checked at %v; its minute was %v", began, h, at, passed)
			}
		}
	})
}

// When many hosts are due at once, the one without a report comes first, and
// then the one whose report is the oldest.
func TestWhoComesFirst(t *testing.T) {
	inFleet(t, func(f *fleet) {
		all := hosts("h", 9)
		for i, h := range all {
			f.world(h)
			f.change(h, func(w *world) { w.takes = 25 * time.Second })
			if i < 8 {
				f.exec(`INSERT INTO baseline_reports (host_id, rule_set, checked_at) VALUES (?, 1, ?)`, h, stamped(t0.AddDate(0, 0, -2-i)))
			}
		}
		f.begin()
		f.pass(2 * time.Minute)
		slices.Reverse(all)
		for i, h := range all {
			if c, want := f.checks(h), t0.Add(time.Duration(i/4)*25*time.Second); len(c) != 1 || !c[0].at.Equal(want) {
				t.Errorf("the checks of %s: %+v, want one at %v", h, c, want)
			}
		}
	})
}

func stamped(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// together counts at every moment how many hosts are being checked.
func together(r *rig) map[int]bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[int]bool{}
	for _, c := range r.calls {
		n := map[string]bool{}
		for _, o := range r.calls {
			if !o.at.After(c.at) && (o.end.IsZero() || o.end.After(c.at)) {
				n[o.host] = true
			}
		}
		out[len(n)] = true
	}
	return out
}

func TestTroubledHostsDelayNobody(t *testing.T) {
	inFleet(t, func(f *fleet) {
		offline, hangs, healthy := hosts("a-offline", 5), hosts("b-hangs", 2), hosts("c-ok", 6)
		for _, h := range slices.Concat(offline, hangs, healthy, []string{"d-fails", "e-panics", "f-off", "g-gone", "h-old", "i-large"}) {
			f.world(h)
		}
		for _, h := range hosts("j-pending", 5) {
			f.host(h, "pending")
		}
		for _, h := range offline {
			f.change(h, func(w *world) { w.offline = true })
		}
		for _, h := range hangs {
			f.change(h, func(w *world) { w.takes = time.Hour })
		}
		f.change("d-fails", fails("baseline.host.facts", errcode.New(errcode.Internal, "disk full")))
		f.change("e-panics", fails("system.updates", panics{}))
		f.change("i-large", func(w *world) { w.facts.Files = make([]facts.File, 20000) })
		f.turnOff("f-off", "baseline")
		f.exec(`UPDATE core_hosts SET state = 'revoked' WHERE id = 'g-gone'`)
		f.hello("h-old", "hostinfo", "docker")
		f.begin()

		// The offline ones come first in the line, and take no place. Those that
		// never answer hold one each, up to the limit of the read.
		for _, h := range healthy {
			if c := f.checks(h); len(c) != 1 || !c[0].at.Equal(t0) {
				t.Errorf("%s was checked %+v, want at once", h, c)
			}
		}
		f.pass(121 * time.Second)
		attempts := map[string]string{
			"b-hangs00": "The host did not answer in time.",
			"b-hangs01": "The host did not answer in time.",
			"d-fails":   "The host could not read this: disk full.",
			"e-panics":  "Darkpanel could not judge what the host answered. The controller's log says why.",
			"i-large":   "The host answered with more than a check takes.",
		}
		for h, why := range attempts {
			r := f.report(admin, h)
			end := f.checks(h)[0].end
			if h == "b-hangs00" && end.Sub(t0) != 2*time.Minute {
				t.Errorf("the facts of a host that hangs were waited for %v", end.Sub(t0))
			}
			if want := (&report.Attempt{At: stamped(end), Reason: why, NextAt: stamped(end.Add(time.Hour))}); r.State != report.StateFailed || mustJSON(t, r.Failed) != mustJSON(t, want) {
				t.Errorf("%s is %s, %s; want failed, %s", h, r.State, mustJSON(t, r.Failed), mustJSON(t, want))
			}
		}
		for _, h := range offline {
			if r := f.report(admin, h); r.State != report.StateNever || r.Failed != nil {
				t.Errorf("a daily check of an offline host left %s, %+v", r.State, r.Failed)
			}
		}
		if log := f.log.String(); !strings.Contains(log, "disk full") || !strings.Contains(log, "rules.Judge") || !strings.Contains(log, "host=e-panics") || strings.Contains(log, "a-offline") {
			t.Errorf("the log says %s", log)
		}

		// The next try of one that failed is an hour later, and an offline one is
		// checked as soon as it is back.
		f.change(offline[2], func(w *world) { w.offline = false })
		f.change("d-fails", fails("baseline.host.facts", nil))
		f.pass(time.Minute)
		if r := f.report(admin, offline[2]); r.State != report.StateChecked {
			t.Errorf("a minute after it is back, a host is %s", r.State)
		}
		if n := len(f.checks("d-fails")); n != 1 {
			t.Errorf("a check that failed was made %d times in two minutes", n)
		}
		f.pass(time.Hour)
		if c := f.checks("d-fails"); len(c) != 2 || c[1].at.Sub(c[0].end) < time.Hour || c[1].at.Sub(c[0].end) > 61*time.Minute {
			t.Errorf("a check that failed is made again at %+v", c)
		}
		if r := f.report(admin, "d-fails"); r.State != report.StateChecked || r.Failed != nil {
			t.Errorf("after a good check the report is %s, %+v", r.State, r.Failed)
		}
		// One that fails later keeps its report.
		before := f.report(admin, healthy[0])
		f.change(healthy[0], fails("baseline.host.facts", errcode.New(errcode.DeadlineExceeded, "x")))
		f.pass(day)
		after := f.report(admin, healthy[0])
		if after.State != report.StateChecked || after.Failed == nil || after.CheckedAt != before.CheckedAt || mustJSON(t, after.Checks) != mustJSON(t, before.Checks) {
			t.Errorf("after a check that failed the report is of %s, %+v; want that of %s", after.CheckedAt, after.Failed, before.CheckedAt)
		}
		for _, h := range slices.Concat([]string{"f-off", "g-gone", "h-old"}, hosts("j-pending", 5)) {
			if c := f.checks(h); c != nil {
				t.Errorf("%s was asked %+v", h, c)
			}
		}
	})
}

// The next try of a check that failed waits for a host that is offline by
// then, and the report does not name an hour that has passed.
func TestAFailedCheckWaitsForTheHost(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.world("h1")
		f.change("h1", fails("baseline.host.facts", errcode.New(errcode.DeadlineExceeded, "x")))
		f.begin()
		nextAt := func(want string) {
			t.Helper()
			if r := f.report(admin, "h1").Failed; r == nil || r.At != stamped(t0) || r.NextAt != want {
				t.Errorf("at %v the failed check is %+v, want the next try at %q", f.wall.Now(), r, want)
			}
		}
		again := stamped(t0.Add(time.Hour))
		nextAt(again)
		f.change("h1", func(w *world) { w.offline = true })
		f.until(t0.Add(59 * time.Minute))
		nextAt(again)
		f.until(t0.Add(5 * time.Hour))
		nextAt("")
		f.change("h1", func(w *world) { w.offline = false }, fails("baseline.host.facts", nil))
		f.pass(time.Minute)
		if r := f.report(admin, "h1"); r.State != report.StateChecked || r.Failed != nil {
			t.Errorf("a minute after it is back the host is %s, %+v", r.State, r.Failed)
		}
	})
}

// panics is an error that breaks whoever looks at it.
type panics struct{}

func (panics) Error() string { panic("no words") }

func (panics) As(any) bool { panic("no words") }

// A clock that was ahead when a host was checked holds nobody up when it is
// right again.
func TestTheClockIsSetBack(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.world("good")
		f.world("bad")
		f.change("bad", fails("baseline.host.facts", errcode.New(errcode.Internal, "x")))
		f.wall.set(30 * day)
		f.begin()
		f.wall.set(-30 * day)
		if r := f.report(admin, "bad").Failed; r == nil || r.NextAt != "" {
			t.Errorf("the next try of a check that failed in a month is said to be at %+v", r)
		}
		f.pass(time.Minute)
		for _, h := range []string{"good", "bad"} {
			if c := f.checks(h); len(c) != 2 {
				t.Errorf("%s was checked at %+v, want again once the clock is back", h, c)
			}
		}
		f.pass(10 * time.Minute)
		if c := f.checks("good"); len(c) != 2 {
			t.Errorf("a host whose report has the right date again was checked at %+v", c)
		}
		// Nor does it say for weeks that a check has just ended.
		if got := f.ask("good"); got != "started" {
			t.Errorf("Check now says %s", got)
		}
		f.pass(0)
		f.wall.set(-day)
		if got := f.ask("good"); got != "started" {
			t.Errorf("after the clock went back Check now says %s", got)
		}
	})
}

func TestCheckNow(t *testing.T) {
	inFleet(t, func(f *fleet) {
		all := hosts("h", 6)
		for _, h := range all {
			f.world(h)
		}
		f.begin()
		wantCheckable(t, f)
		for _, h := range all {
			f.change(h, func(w *world) { w.takes = 40 * time.Second })
		}
		f.pass(90 * time.Second) // the next ticks are 30 and 90 seconds ahead

		// Three of those that people ask for run at a time.
		for _, h := range all[:4] {
			if got := f.ask(h); got != "started" {
				t.Errorf("Check now on %s says %s", h, got)
			}
			synctest.Wait()
		}
		states := func() (out []string) {
			var list report.List
			if err := f.read(admin, "baseline.report.list", nil, &list); err != nil {
				t.Fatal(err)
			}
			for i, h := range list.Hosts {
				if one := f.report(admin, h.HostID).Checking; one != h.Checking || h.HostID != all[i] {
					t.Errorf("the list says %q of %s, its report %q", h.Checking, h.HostID, one)
				}
				out = append(out, h.Checking)
			}
			return out
		}
		if got := states(); !slices.Equal(got, []string{"running", "running", "running", "waiting", "", ""}) {
			t.Errorf("after four presses the hosts are %q", got)
		}
		// A second press joins, whether the check runs or waits.
		if a, b := f.ask(all[0]), f.ask(all[3]); a != "running" || b != "started" {
			t.Errorf("a second press on one that runs says %s, on one that waits %s", a, b)
		}
		// The fourth place is there for the daily checks.
		f.exec(`UPDATE baseline_reports SET checked_at = '2026-12-01T00:00:00Z' WHERE host_id = ?`, all[4])
		f.pass(25 * time.Second)
		if got := states(); got[3] != "waiting" || got[4] != "" {
			t.Errorf("before the tick the hosts are %q", got)
		}
		f.pass(10 * time.Second)
		if got := states(); !slices.Equal(got, []string{"running", "running", "running", "waiting", "running", ""}) {
			t.Errorf("once a daily check is due the hosts are %q", got)
		}
		// When one ends, the next begins at once.
		f.pass(6 * time.Second)
		if got := states(); !slices.Equal(got, []string{"", "", "", "running", "running", ""}) {
			t.Errorf("after the first three have ended the hosts are %q", got)
		}
		if c := f.checks(all[3]); len(c) != 2 || !c[1].at.Equal(f.checks(all[0])[1].end) {
			t.Errorf("the fourth check began at %+v", c)
		}
		// Its report answers for ten seconds whoever asks again, also when a tick
		// comes in between.
		f.change(all[0], func(w *world) { w.takes = 35 * time.Second })
		for _, press := range []struct {
			after time.Duration
			want  string
		}{{0, "recent"}, {8 * time.Second, "recent"}, {time.Second, "started"}, {41 * time.Second, "recent"}} {
			f.pass(press.after)
			if got := f.ask(all[0]); got != press.want {
				t.Errorf("%v later a press says %s, want %s", press.after, got, press.want)
			}
		}
		f.pass(2 * time.Minute)
		for h, want := range map[string]int{all[0]: 3, all[1]: 2, all[2]: 2, all[3]: 2, all[4]: 2, all[5]: 1} {
			if n := len(f.checks(h)); n != want {
				t.Errorf("%s was checked %d times, want %d", h, n, want)
			}
		}
	})
}

// The daily check of a host that waits for one of the three places serves
// whoever asked as well.
func TestCheckNowOnAHostThatIsDue(t *testing.T) {
	inFleet(t, func(f *fleet) {
		all := hosts("h", 4)
		for _, h := range all {
			f.world(h)
		}
		f.begin()
		wantCheckable(t, f)
		for _, h := range all {
			f.change(h, func(w *world) { w.takes = 50 * time.Second })
		}
		f.pass(30 * time.Second)
		for _, h := range all {
			f.ask(h)
			synctest.Wait()
		}
		due := all[3]
		f.exec(`UPDATE baseline_reports SET checked_at = '2026-12-01T00:00:00Z' WHERE host_id = ?`, due)
		f.pass(31 * time.Second)
		if got := f.report(admin, due).Checking; got != report.CheckingRunning {
			t.Errorf("once its daily check is due, %s is %q", due, got)
		}
		f.pass(5 * time.Minute)
		if c := f.checks(due); len(c) != 2 {
			t.Errorf("%s was checked at %+v, want one check besides the first", due, c)
		}
	})
}

// wantCheckable wants every host to have a report, which ends the first tick.
func wantCheckable(t *testing.T, f *fleet) {
	t.Helper()
	var list report.List
	if err := f.read(admin, "baseline.report.list", nil, &list); err != nil {
		t.Fatal(err)
	}
	for _, h := range list.Hosts {
		if h.State != report.StateChecked {
			t.Fatalf("%s is %s", h.HostID, h.State)
		}
	}
}

// A check that somebody asked for says why it did not come about, also of a
// host that is offline, which is then checked as soon as it is back.
func TestCheckNowOnAnOfflineHost(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.world("h1")
		f.begin()
		f.pass(time.Minute)
		f.change("h1", func(w *world) { w.offline = true })
		f.ask("h1")
		f.pass(time.Second)
		r := f.report(admin, "h1")
		if want := (&report.Attempt{At: stamped(t0.Add(time.Minute)), Reason: "The host is offline."}); r.State != report.StateChecked || r.Checking != "" || mustJSON(t, r.Failed) != mustJSON(t, want) {
			t.Errorf("the report is %s, %s; want checked, %s", r.State, mustJSON(t, r.Failed), mustJSON(t, want))
		}
		f.pass(3 * time.Minute)
		if got := f.report(admin, "h1").Failed; got == nil || got.At != r.Failed.At {
			t.Errorf("the daily tries of an offline host changed what is kept of the one by hand: %+v", got)
		}
		// Nor does the last of them answer for the next press.
		if got := f.ask("h1"); got != "started" {
			t.Errorf("a second after a daily try a press says %s", got)
		}
		f.pass(time.Second)
		if got := f.report(admin, "h1").Failed; got == nil || got.At != stamped(t0.Add(4*time.Minute+time.Second)) {
			t.Errorf("after the second press the host has %+v", got)
		}
		f.change("h1", func(w *world) { w.offline = false })
		f.pass(time.Minute)
		if r := f.report(admin, "h1"); r.Failed != nil || r.CheckedAt < stamped(t0.Add(4*time.Minute)) {
			t.Errorf("a minute after it is back the report is of %s, %+v", r.CheckedAt, r.Failed)
		}
	})
	// Whoever joins a daily check reads it too when that finds the host offline.
	inFleet(t, func(f *fleet) {
		f.world("h1")
		f.change("h1", func(w *world) { w.takes = 30 * time.Second })
		f.begin()
		f.pass(10 * time.Second)
		f.ask("h1")
		f.change("h1", func(w *world) { w.offline = true })
		f.pass(21 * time.Second)
		if r := f.report(admin, "h1"); r.State != report.StateFailed || r.Failed.Reason != "The host is offline." {
			t.Errorf("whoever joined reads that the host is %s, %+v", r.State, r.Failed)
		}
	})
}

// A check that failed has looked at nothing, so it answers nobody who asks
// again, however soon. Whoever starts the agent and presses once more gets a
// check.
func TestCheckNowAfterAFailure(t *testing.T) {
	inFleet(t, func(f *fleet) {
		broken := map[string]func(*world){"offline": func(w *world) { w.offline = true }, "fails": fails("baseline.host.facts", errcode.New(errcode.Internal, "disk full"))}
		for h := range broken {
			f.world(h)
		}
		f.begin()
		f.pass(time.Minute)
		for h, breaks := range broken {
			f.change(h, breaks)
			f.ask(h)
		}
		f.pass(2 * time.Second)
		for h := range broken {
			if r := f.report(admin, h); r.Failed == nil || r.CheckedAt != stamped(t0) {
				t.Errorf("%s: after a check that failed the report is of %s, %+v", h, r.CheckedAt, r.Failed)
			}
			f.change(h, func(w *world) { w.offline = false }, fails("baseline.host.facts", nil))
			if got := f.ask(h); got != "started" {
				t.Errorf("%s: 2 seconds after a check that failed a press says %s", h, got)
			}
		}
		f.pass(time.Second)
		for h := range broken {
			if r := f.report(admin, h); r.Failed != nil || r.CheckedAt != stamped(t0.Add(time.Minute+2*time.Second)) {
				t.Errorf("%s: the second press left the report of %s, %+v", h, r.CheckedAt, r.Failed)
			}
			if got := f.ask(h); got != "recent" {
				t.Errorf("%s: a second after a good check a press says %s", h, got)
			}
		}
	})
}

// A check that is cut off by the end of the controller leaves nothing, and the
// host is still due.
func TestTheControllerStopsInTheMiddle(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.world("h1")
		f.change("h1", func(w *world) { w.takes = 30 * time.Second })
		f.begin()
		f.pass(10 * time.Second)
		f.ask("h1") // somebody waits for it, which would keep any other failure
		f.stop()
		if n := f.number(`SELECT count(*) FROM baseline_reports`); n != 0 {
			t.Error("a check that was cut off left a report")
		}
		if err := f.read(admin, "baseline.report.check", map[string]any{"hostId": "h1"}, &controller.CheckResult{}); errcode.From(err).Code != errcode.BaselineNotRunning {
			t.Errorf("without the service Check now answers %v", err)
		}
		if got := f.report(admin, "h1").Checking; got != "" {
			t.Errorf("without the service the host is %s", got)
		}
		f.begin()
		f.pass(31 * time.Second)
		if r := f.report(admin, "h1"); r.State != report.StateChecked {
			t.Errorf("after the start the host is %s", r.State)
		}
	})
}

// What becomes of a host while it is checked decides whether the result
// counts.
func TestTheHostGoesInTheMiddle(t *testing.T) {
	for check, takes := range map[string]time.Duration{"that would end well": 30 * time.Second, "that fails": time.Hour} {
		t.Run(check, func(t *testing.T) {
			inFleet(t, func(f *fleet) {
				for _, h := range []string{"deleted", "revoked", "off"} {
					f.world(h)
					f.change(h, redis, func(w *world) { w.takes = takes })
				}
				f.begin()
				f.pass(10 * time.Second)
				f.exec(`DELETE FROM core_hosts WHERE id = 'deleted'`)
				f.exec(`UPDATE core_hosts SET state = 'revoked' WHERE id = 'revoked'`)
				f.turnOff("off", "baseline")
				f.pass(2 * time.Minute)
				if n := f.number(`SELECT count(*) FROM baseline_reports`) + f.number(`SELECT count(*) FROM baseline_findings`); n != 0 || len(f.messages("")) != 0 || f.log.Len() != 0 {
					t.Errorf("hosts that went in the middle left %d rows, %+v and the log %s", n, f.messages(""), &f.log)
				}
				f.turn("off", "baseline", "enable")
				f.change("off", func(w *world) { w.takes = 0 })
				f.pass(time.Minute)
				if r := f.report(admin, "off"); r.State != report.StateChecked {
					t.Errorf("a host that is turned on again is %s", r.State)
				}
			})
		})
	}
}

// A check makes six reads, each with its own limit and with no more rights than
// it needs.
func TestTheReadsOfACheck(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.world("h1")
		f.world("bare")
		f.change("bare", fails("firewall.exposure", errcode.New(errcode.ModuleUnavailable, "module firewall is unavailable on host bare: install UFW")),
			func(w *world) { view := w.exposure; w.facts.Exposure = &view })
		f.world("mute")
		f.change("mute", fails("firewall.exposure", errcode.New(errcode.DeadlineExceeded, "x")))
		f.begin()
		type want struct {
			read  string
			scope core.Scope
			limit time.Duration
		}
		reads := []want{{"firewall.exposure", core.ScopeRead, 30 * time.Second}, {"baseline.host.facts", core.ScopeAdmin, 2 * time.Minute},
			{"system.updates", core.ScopeRead, time.Minute}, {"system.autoupdates", core.ScopeRead, 20 * time.Second},
			{"system.reboot", core.ScopeRead, 30 * time.Second}, {"fail2ban.status.get", core.ScopeRead, 20 * time.Second}}
		got := map[string][]want{}
		for _, c := range f.calls {
			got[c.host] = append(got[c.host], want{c.read, c.by.Scope, c.limit})
			if c.by.Actor != "system:baseline.check" {
				t.Errorf("%s was read as %s", c.read, c.by.Actor)
			}
			if c.read != "baseline.host.facts" {
				continue
			}
			var in facts.Input
			if err := json.Unmarshal([]byte(c.input), &in); err != nil || in.Exposure != (c.host == "bare") || len(in.Packages) == 0 || len(in.Sysctls) == 0 {
				t.Errorf("the facts of %s were asked for with %s, %v", c.host, c.input, err)
			}
		}
		for _, h := range []string{"h1", "bare", "mute"} {
			if !slices.Equal(got[h], reads) {
				t.Errorf("%s was read %+v, want %+v", h, got[h], reads)
			}
		}
		if o := f.outcome("bare", "firewall.off"); o.Outcome != report.OutcomePassed {
			t.Errorf("where the firewall module does not answer, the facts' exposure gives %+v", o)
		}
		if o := f.outcome("mute", "firewall.off"); o.Outcome != report.OutcomeUnknown || o.Reason != facts.ReasonLate {
			t.Errorf("without any exposure the check of the firewall is %+v", o)
		}
		if o := f.outcome("mute", "accounts.uid0"); o.Outcome != report.OutcomePassed {
			t.Errorf("without the exposure the accounts are %+v", o)
		}
	})
}

// All reads of a check together may take four minutes. What did not come in
// that time is unknown, and the rest counts.
func TestACheckEnds(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.world("h1")
		slow := &coretest.FakeDispatcher{
			ReadFunc: func(ctx context.Context, p core.Principal, host string, a core.ActionRef, input json.RawMessage) (json.RawMessage, error) {
				if a.Name == "fail2ban.status.get" {
					<-ctx.Done()
					return nil, ctx.Err()
				}
				time.Sleep(89 * time.Second)
				return f.answer(ctx, p, host, a.Name, string(input))
			},
			ResourceFunc: func(ctx context.Context, _ core.Principal, _, name string) (json.RawMessage, error) {
				<-ctx.Done()
				return nil, fmt.Errorf("api: GET resources/%s: %w", name, ctx.Err())
			},
		}
		deps := f.deps()
		deps.Dispatch, deps.Resources = slow, slow
		began := time.Now()
		if why, err := controller.Check(context.Background(), deps, "h1"); err != nil {
			t.Fatal(why, err)
		}
		// 89 s for the facts and 30, 60, 20 and 30 for the reads that hang leave
		// 11 of its 20 s to the last one.
		if took := time.Since(began); took != 4*time.Minute {
			t.Errorf("the check took %v", took)
		}
		if ms := f.number(`SELECT took_ms FROM baseline_reports`); ms != 240000 {
			t.Errorf("the report says that it took %d ms", ms)
		}
		for check, want := range map[string]string{"firewall.off": report.OutcomeUnknown, "updates.security": report.OutcomeUnknown, "updates.automatic": report.OutcomeUnknown,
			"accounts.uid0": report.OutcomePassed} {
			if o := f.outcome("h1", check); o.Outcome != want || want == report.OutcomeUnknown && o.Reason != facts.ReasonLate {
				t.Errorf("%s is %s, %q; want %s", check, o.Outcome, o.Reason, want)
			}
		}
	})
}
