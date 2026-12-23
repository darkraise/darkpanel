package controller_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/buildinfo"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
	"github.com/darkraise/darkpanel/internal/modules/notify"
)

// wall is the clock of a controller in a bubble of testing/synctest. A test can set it, as an admin or a time server
// does; timers do not notice.
type wall struct{ ahead atomic.Int64 }

func (w *wall) Now() time.Time { return time.Now().Add(time.Duration(w.ahead.Load())).Round(0) }

func (w *wall) AfterFunc(d time.Duration, f func()) core.Timer { return time.AfterFunc(d, f) }

func (w *wall) set(by time.Duration) { w.ahead.Add(int64(by)) }

// fleet is an env whose service runs and whose hosts answer as the test says. Time passes when the test sleeps, and what
// falls due meanwhile has happened then.
type fleet struct {
	*env
	wall   *wall
	synced atomic.Bool // what the kernel says about the clock
	log    *slog.Logger
	sends  bool   // whether the outbox sends what it holds
	stop   func() // ends the service; begin starts it again
	seen   int    // how many messages the test has seen

	mu     sync.Mutex
	answer func(host string, c check.Check, at time.Time) (check.Result, time.Duration)
	fails  map[string]error                                     // of the hosts that answer no read
	garble map[string]func(out check.RunOutput) json.RawMessage // of the hosts whose answer is not honest
	sent   []sent
	read   int // how many of them the test has seen
}

// sent is a batch that reached a host.
type sent struct {
	host    string
	at, end time.Time // end is zero while it is in flight
	hurried bool
	ids     []string
}

// inFleet runs test in a bubble, with a fleet whose monitors all pass and whose service runs. It begins at t0.
func inFleet(t *testing.T, test func(f *fleet)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		w := &wall{}
		w.set(time.Until(t0))
		f := &fleet{env: newEnvAt(t, w), wall: w, log: slog.New(slog.DiscardHandler), fails: map[string]error{},
			garble: map[string]func(check.RunOutput) json.RawMessage{}}
		f.synced.Store(true)
		f.answers(func(string, check.Check, time.Time) (check.Result, time.Duration) {
			return passed(), 120 * time.Millisecond
		})
		f.begin()
		t.Cleanup(func() { f.stop() })
		test(f)
	})
}

// begin starts the service, and the outbox when it sends.
func (f *fleet) begin() {
	f.Helper()
	ctx, cancel := context.WithCancel(f.Context())
	deps := ext.Deps{DB: f.db, Sealer: coretest.Sealer{}, Clock: f.wall, Log: f.log, Dispatch: &coretest.FakeDispatcher{ReadFunc: f.host}}
	deps.Notifier = notify.Module().(ext.NotifierProvider).Notifier(deps)
	services := []func(context.Context) error{func(ctx context.Context) error { return controller.RunService(ctx, deps, f.synced.Load) }}
	if f.sends {
		_, more, err := notify.Module().(ext.Controller).Controller(deps)
		if err != nil {
			f.Fatal(err)
		}
		for _, s := range more {
			services = append(services, s.Run)
		}
	}
	done := make(chan error, len(services))
	for _, run := range services {
		go func() { done <- run(ctx) }()
	}
	f.stop = sync.OnceFunc(func() {
		cancel()
		for range services {
			if err := <-done; err != nil {
				f.Errorf("a service ended with %v", err)
			}
		}
	})
	synctest.Wait()
}

// pass lets d go by, and what falls due by then happen.
func (f *fleet) pass(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func (f *fleet) answers(answer func(host string, c check.Check, at time.Time) (check.Result, time.Duration)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answer = answer
}

// fail lets every read of host end with err, or answer again for nil.
func (f *fleet) fail(host string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fails[host] = err
}

// host is a host's side of a batch: it starts one check each 100 ms, unless a person waits, and answers after the last.
func (f *fleet) host(ctx context.Context, p core.Principal, host string, a core.ActionRef, input json.RawMessage) (json.RawMessage, error) {
	var in check.RunInput
	if err := json.Unmarshal(input, &in); err != nil {
		f.Error(err)
	}
	b := sent{host: host, at: f.wall.Now(), hurried: in.Now}
	for _, c := range in.Checks {
		b.ids = append(b.ids, c.ID)
		if errs := c.Errors(); len(errs) > 0 || slices.Index(b.ids, c.ID) < len(b.ids)-1 {
			f.Errorf("the check %+v was sent, %v", c, errs)
		}
	}
	if p.Actor != "system:monitors.run" || a != ref("check.run") || len(b.ids) == 0 || len(b.ids) > 100 || !in.At.Equal(b.at) {
		f.Errorf("%s sent %s with %d checks at %v", p.Actor, a, len(b.ids), in.At)
	}
	f.mu.Lock()
	f.sent = append(f.sent, b)
	n, failed, answer, garble := len(f.sent)-1, f.fails[host], f.answer, f.garble[host]
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.sent[n].end = f.wall.Now()
	}()
	if failed != nil {
		return nil, failed
	}
	var out check.RunOutput
	var longest time.Duration
	for i, c := range in.Checks {
		start := time.Duration(i) * 100 * time.Millisecond
		if in.Now {
			start = 0
		}
		r, took := answer(host, c, b.at.Add(start))
		r.ID, r.StartedMs = c.ID, int(start.Milliseconds())
		out.Results = append(out.Results, r)
		longest = max(longest, start+took)
	}
	select {
	case <-time.After(longest):
	case <-ctx.Done():
		return nil, fmt.Errorf("api: POST actions/%s: %w", a.Name, ctx.Err())
	}
	if garble != nil {
		return garble(out), nil
	}
	return json.Marshal(out)
}

// passed is the result of a check that passed.
func passed() check.Result {
	return check.Result{Outcome: check.OK, Ms: 120, Status: 200, Address: "192.0.2.1", Network: "public", Faults: []string{}}
}

// ended is the result of a check that ended with reason.
func ended(reason string) check.Result {
	return check.Result{Outcome: check.Outcome(reason), Reason: reason, Ms: 40, Address: "192.0.2.1", Network: "public", Faults: []string{}}
}

// batches are all that reached the hosts so far.
func (f *fleet) batches() []sent {
	synctest.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.read = len(f.sent)
	return slices.Clone(f.sent)
}

// more are those since the last call of more or batches.
func (f *fleet) more() []sent {
	seen := f.read
	return f.batches()[seen:]
}

// checks are when the checks of monitor id began.
func (f *fleet) checks(id string) (at []time.Time) {
	for _, b := range f.batches() {
		if i := slices.Index(b.ids, id); i >= 0 {
			if b.hurried {
				i = 0
			}
			at = append(at, b.at.Add(time.Duration(i)*100*time.Millisecond))
		}
	}
	return at
}

// until lets time pass until done says so.
func (f *fleet) until(done func() bool) {
	f.Helper()
	for range 24 * 3600 {
		if done() {
			return
		}
		f.pass(time.Second)
	}
	f.Fatal("a day went by in vain")
}

// next lets time pass until another check of monitor id begins.
func (f *fleet) next(id string) {
	f.Helper()
	n := len(f.checks(id))
	f.until(func() bool { return len(f.checks(id)) > n })
}

// nth lets time pass until n checks of monitor id have ended, and answers when the last of these began.
func (f *fleet) nth(id string, n int) time.Time {
	f.Helper()
	f.until(func() bool {
		ended := 0
		for _, b := range f.batches() {
			if slices.Contains(b.ids, id) && !b.end.IsZero() {
				ended++
			}
		}
		return ended >= n
	})
	return f.checks(id)[n-1]
}

func clock(t time.Time) string { return t.UTC().Format("15:04:05") }

// state is where a monitor stands, in short: "up since 14:00:05: ".
func (f *fleet) state(id string) string {
	f.Helper()
	m := f.details(admin, id).Monitor
	return fmt.Sprintf("%s since %s: %s", m.State, clock(m.Since), m.Detail)
}

func (f *fleet) wantState(id, want string) {
	f.Helper()
	synctest.Wait()
	if got := f.state(id); got != want {
		f.Errorf("at %s the monitor is %s, want %s", clock(f.wall.Now()), got, want)
	}
}

// history is every change of a monitor, the oldest first.
func (f *fleet) history(id string) (out []string) {
	f.Helper()
	synctest.Wait()
	for _, e := range slices.Backward(get[controller.EventList](f.env, admin, "monitor.events", controller.EventsInput{ID: id}).Events) {
		out = append(out, fmt.Sprintf("%s %s: %s", clock(e.At), e.State, e.Detail))
	}
	return out
}

func (f *fleet) wantHistory(id string, want ...string) {
	f.Helper()
	if got := f.history(id); !slices.Equal(got, want) {
		f.Errorf("the history of the monitor is\n%q\nwant\n%q", got, want)
	}
}

// What the dispatcher answers for a host that cannot check.
var (
	offline     = errcode.New(errcode.HostOffline, "host is offline")
	unavailable = errcode.New(errcode.ModuleUnavailable, "module monitors is unavailable")
	unsupported = errcode.New(errcode.HostVersionUnsupported, "the agent is outside the support window")
)

// garbles lets host answer every batch with what a test makes of an honest answer, or honestly again for nil.
func (f *fleet) garbles(host string, answer func(out check.RunOutput) json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.garble[host] = answer
}

// version makes the controller one of that version for the rest of the test.
func version(t *testing.T, v string) {
	was := buildinfo.Version
	buildinfo.Version = v
	t.Cleanup(func() { buildinfo.Version = was })
}
