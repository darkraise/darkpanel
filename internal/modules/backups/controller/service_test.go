package controller_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/oklog/ulid/v2"
)

// runsDispatch answers backups.run.list per host as the agent does, from
// the runs and plans a test set, and hands plans and applies to inner.
type runsDispatch struct {
	inner   ext.Dispatcher
	mu      sync.Mutex
	answers map[string]backups.RunList
	forged  map[string]backups.RunList // answered as they are, whatever was asked
	offline map[string]bool
	since   map[string][]string
}

func newRunsDispatch(inner ext.Dispatcher) *runsDispatch {
	return &runsDispatch{inner: inner, answers: map[string]backups.RunList{}, forged: map[string]backups.RunList{}, offline: map[string]bool{},
		since: map[string][]string{}}
}

func (d *runsDispatch) set(host string, l backups.RunList) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answers[host] = l
}

func (d *runsDispatch) setOffline(host string, off bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.offline[host] = off
}

func (d *runsDispatch) Read(_ context.Context, _ core.Principal, host string, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
	if a.Name != "backups.run.list" {
		return nil, errors.New("runsDispatch: read " + a.Name)
	}
	var q backups.RunListInput
	if err := json.Unmarshal(in, &q); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.offline[host] {
		return nil, errcode.New(errcode.HostOffline, "host "+host+" is offline")
	}
	d.since[host] = append(d.since[host], q.Since)
	if l, ok := d.forged[host]; ok {
		return json.Marshal(l)
	}
	l := d.answers[host]
	out := backups.RunList{Runs: []backups.RunRecord{}, Cursor: q.Since, Module: l.Module, Plans: l.Plans}
	for _, r := range l.Runs {
		if r.ID > q.Since {
			out.Runs = append(out.Runs, r)
			out.Cursor = r.ID
		}
	}
	return json.Marshal(out)
}

func (d *runsDispatch) ReadInternal(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
	return d.inner.ReadInternal(ctx, p, host, a, in)
}

func (d *runsDispatch) Plan(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
	if d.inner == nil {
		return core.PlanView{}, errors.New("runsDispatch: plan")
	}
	return d.inner.Plan(ctx, p, host, a, in, o)
}

func (d *runsDispatch) Apply(ctx context.Context, p core.Principal, host string, a core.ActionRef, planID string, o core.ApplyOptions) (core.ChangeView, error) {
	if d.inner == nil {
		return core.ChangeView{}, errors.New("runsDispatch: apply")
	}
	return d.inner.Apply(ctx, p, host, a, planID, o)
}

// notes records the events the service emits and, as the notify module
// does, refuses a subject that is no plan slug.
type notes struct {
	mu     sync.Mutex
	events []core.NotifyEvent
}

var slugLike = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

func (n *notes) Emit(_ context.Context, _ *sql.Tx, e core.NotifyEvent) error {
	if e.Facts == nil || !slugLike.MatchString(e.Facts.Subject) {
		return errors.New("notes: the subject is refused")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.events = append(n.events, e)
	return nil
}

// take returns the events since the last take as "kind key subject host".
func (n *notes) take() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []string
	for _, e := range n.events {
		subject := ""
		if e.Facts != nil {
			subject = e.Facts.Subject
		}
		out = append(out, e.Kind+" "+e.DedupeKey+" "+subject+" "+e.HostID)
	}
	n.events = nil
	slices.Sort(out)
	return out
}

type watchRig struct {
	t     *testing.T
	env   *env
	disp  *runsDispatch
	notes *notes
	clock *coretest.FakeClock
}

func newWatchRig(t *testing.T, hosts ...string) *watchRig {
	t.Helper()
	w := &watchRig{t: t, env: newEnv(t), disp: newRunsDispatch(nil), notes: &notes{}, clock: coretest.NewFakeClock(t0)}
	ctx := context.Background()
	for _, h := range hosts {
		if err := w.env.db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO core_hosts (id, name, created_at, state) VALUES (?, ?, ?, 'enrolled')`,
				h, "name-"+h, t0.Format(time.RFC3339))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// service builds a fresh backups.watch tick, as a controller start does.
func (w *watchRig) service() func(context.Context) error {
	return controller.NewWatchTick(ext.Deps{DB: w.env.db, Clock: w.clock, Log: slog.New(slog.DiscardHandler),
		Dispatch: w.disp, Notifier: w.notes})
}

// tickAt moves the clock to at and ticks once.
func (w *watchRig) tickAt(tick func(context.Context) error, at time.Time) {
	w.t.Helper()
	if d := at.Sub(w.clock.Now()); d > 0 {
		w.clock.Advance(d)
	}
	if err := tick(context.Background()); err != nil {
		w.t.Fatal(err)
	}
}

func (w *watchRig) cursor(host string) string {
	w.t.Helper()
	var c string
	if err := w.env.db.Read().QueryRow(`SELECT cursor FROM backups_run_cursor WHERE host_id = ?`, host).Scan(&c); err != nil {
		w.t.Fatal(err)
	}
	return c
}

func runRec(id, state string) backups.RunRecord {
	return backups.RunRecord{ID: id, Plan: "nightly", State: state, Snapshots: []backups.SnapshotRun{}}
}

func TestBackupFailedOnce(t *testing.T) {
	w := newWatchRig(t, "h1")
	ctx := context.Background()
	if err := w.env.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO backups_run_cursor (host_id, cursor) VALUES ('h1', '01JE0000000000000000000A00')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w.disp.set("h1", backups.RunList{Module: "on", Runs: []backups.RunRecord{
		runRec("01JE0000000000000000000A00", "failed"), runRec("01JE0000000000000000000B00", "failed"), runRec("01JE0000000000000000000C00", "partial"), runRec("01JE0000000000000000000D00", "succeeded"), runRec("01JE0000000000000000000E00", "skipped")}})
	tick := w.service()
	w.tickAt(tick, t0)
	want := []string{
		"backup.failed backup.failed:h1:01JE0000000000000000000B00 nightly h1",
		"backup.failed backup.failed:h1:01JE0000000000000000000C00 nightly h1",
	}
	if got := w.notes.take(); !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
	if c := w.cursor("h1"); c != "01JE0000000000000000000E00" {
		t.Errorf("cursor %q, want 01JE0000000000000000000E00", c)
	}
	w.tickAt(tick, t0.Add(time.Minute))
	if got := w.notes.take(); len(got) != 0 {
		t.Errorf("a second tick emitted %q", got)
	}
	if got := w.disp.since["h1"]; !slices.Equal(got, []string{"01JE0000000000000000000A00", "01JE0000000000000000000E00"}) {
		t.Errorf("reads since %q, want 01JE0000000000000000000A00 then 01JE0000000000000000000E00", got)
	}
}

// day is 2026-12-07, a Monday.
func day(hour, minute int) time.Time { return time.Date(2026, 12, 7, hour, minute, 0, 0, time.UTC) }

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func TestOverdue(t *testing.T) {
	w := newWatchRig(t, "h1", "h2", "h3")
	created := stamp(day(-22, 0)) // 2026-12-06 02:00
	lastSuccess := stamp(day(-21, 0))
	nightly := backups.RunPlanInfo{Slug: "nightly", Created: created, Enabled: true, TimeoutSeconds: 6 * 3600,
		LastSuccess: lastSuccess, NextDue: stamp(day(3, 0))}
	fresh := backups.RunPlanInfo{Slug: "fresh", Created: created, Enabled: true, TimeoutSeconds: 6 * 3600, NextDue: stamp(day(3, 0))}
	paused := backups.RunPlanInfo{Slug: "paused", Created: created, Enabled: false, TimeoutSeconds: 3600, NextDue: stamp(day(3, 0))}
	w.disp.set("h1", backups.RunList{Module: "on", Plans: []backups.RunPlanInfo{fresh, nightly, paused}})
	w.disp.set("h2", backups.RunList{Module: "off", Plans: []backups.RunPlanInfo{nightly}})
	w.disp.set("h3", backups.RunList{Module: "on", Plans: []backups.RunPlanInfo{nightly}})

	w.tickAt(w.service(), day(9, 59))
	if got := w.notes.take(); len(got) != 0 {
		t.Errorf("events at 09:59, inside the 7 h grace: %q", got)
	}

	// The controller restarts while h3 is offline: its last answer still counts.
	w.disp.setOffline("h3", true)
	tick := w.service()
	w.tickAt(tick, day(10, 1))
	want := []string{
		"backup.overdue backup.overdue:h1:fresh:" + created + " fresh h1",
		"backup.overdue backup.overdue:h1:nightly:" + lastSuccess + " nightly h1",
		"backup.overdue backup.overdue:h3:nightly:" + lastSuccess + " nightly h3",
	}
	if got := w.notes.take(); !slices.Equal(got, want) {
		t.Errorf("events at 10:01 %q, want %q", got, want)
	}
	w.tickAt(tick, day(10, 30))
	if got := w.notes.take(); len(got) != 0 {
		t.Errorf("events on a later tick: %q", got)
	}
	w.tickAt(w.service(), day(10, 31))
	if got := w.notes.take(); len(got) != 0 {
		t.Errorf("events on a later tick after a restart: %q", got)
	}

	newer := nightly
	newer.LastSuccess, newer.NextDue = stamp(day(10, 40)), stamp(day(27, 0))
	w.disp.set("h1", backups.RunList{Module: "on", Plans: []backups.RunPlanInfo{fresh, newer, paused}})
	w.tickAt(tick, day(11, 0))
	if got := w.notes.take(); len(got) != 0 {
		t.Errorf("events after a newer success: %q", got)
	}
}

// TestOverdueAfterBeingTurnedOn: a plan turned on again opens a new gap
// that counts from then, also when its last gap was notified already.
func TestOverdueAfterBeingTurnedOn(t *testing.T) {
	w := newWatchRig(t, "h1")
	plan := backups.RunPlanInfo{Slug: "nightly", Created: stamp(day(-48, 0)), EnabledAt: stamp(day(-48, 0)), Enabled: true,
		TimeoutSeconds: 3600, LastSuccess: stamp(day(-21, 0)), NextDue: stamp(day(3, 0))}
	set := func() { w.disp.set("h1", backups.RunList{Module: "on", Plans: []backups.RunPlanInfo{plan}}) }
	set()
	tick := w.service()
	w.tickAt(tick, day(9, 1))
	want := []string{"backup.overdue backup.overdue:h1:nightly:" + plan.LastSuccess + " nightly h1"}
	if got := w.notes.take(); !slices.Equal(got, want) {
		t.Fatalf("events before the pause %q, want %q", got, want)
	}

	plan.EnabledAt, plan.NextDue = stamp(day(72+12, 0)), stamp(day(72+27, 0))
	set()
	w.tickAt(tick, day(72+12, 1))
	if got := w.notes.take(); len(got) != 0 {
		t.Errorf("events a minute after the plan was turned on: %q", got)
	}
	w.tickAt(tick, day(72+33, 1)) // past 03:00 and the 6 h grace
	want = []string{"backup.overdue backup.overdue:h1:nightly:" + plan.EnabledAt + " nightly h1"}
	if got := w.notes.take(); !slices.Equal(got, want) {
		t.Errorf("events once the new gap is overdue %q, want %q", got, want)
	}

	// A host whose agent does not say when counts from the last success.
	plan.EnabledAt, plan.LastSuccess, plan.NextDue = "", stamp(day(72+40, 0)), stamp(day(72+51, 0))
	set()
	w.tickAt(tick, day(72+57, 1))
	want = []string{"backup.overdue backup.overdue:h1:nightly:" + plan.LastSuccess + " nightly h1"}
	if got := w.notes.take(); !slices.Equal(got, want) {
		t.Errorf("events without the time it was turned on %q, want %q", got, want)
	}
}

func TestOverdueIrregularCalendar(t *testing.T) {
	w := newWatchRig(t, "h1")
	// Mon,Thu 03:00: the success on Monday makes Thursday 03:00 next.
	plan := backups.RunPlanInfo{Slug: "mon-thu", Created: stamp(day(-48, 0)), Enabled: true, TimeoutSeconds: 3600,
		LastSuccess: stamp(day(3, 5)), NextDue: stamp(day(3+72, 0))}
	w.disp.set("h1", backups.RunList{Module: "on", Plans: []backups.RunPlanInfo{plan}})
	tick := w.service()
	w.tickAt(tick, day(48+12, 0)) // Wednesday 12:00
	if got := w.notes.take(); len(got) != 0 {
		t.Errorf("events on Wednesday: %q", got)
	}
	// The timeout plus 1 h ended at 05:00: the grace is 6 h at the least.
	w.tickAt(tick, day(72+8, 59))
	if got := w.notes.take(); len(got) != 0 {
		t.Errorf("events on Thursday at 08:59, inside the 6 h grace: %q", got)
	}
	w.tickAt(tick, day(72+9, 1)) // Thursday 09:01, past 03:00 and the 6 h grace
	want := []string{"backup.overdue backup.overdue:h1:mon-thu:" + plan.LastSuccess + " mon-thu h1"}
	if got := w.notes.take(); !slices.Equal(got, want) {
		t.Errorf("events on Thursday %q, want %q", got, want)
	}
}

func TestPushOnReturn(t *testing.T) {
	r := newRepoRig(t)
	ctx := context.Background()
	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	if _, cv := r.init(false); cv.State != core.StateCompleted {
		t.Fatalf("init: %+v", cv)
	}
	if err := r.env.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE backups_destinations SET credentials_version = 2 WHERE id = ?`, r.destination)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	disp := newRunsDispatch(r.disp)
	disp.set(repoHost, backups.RunList{Module: "on"})
	disp.setOffline(repoHost, true)
	r.disp.setOffline(repoHost, true)
	tick := controller.NewWatchTick(ext.Deps{DB: r.env.db, Sealer: coretest.Sealer{}, Clock: r.clock,
		Log: slog.New(slog.DiscardHandler), Dispatch: disp})
	if err := tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.credentialsChanges(repoHost); len(got) != 0 {
		t.Fatalf("an offline host got credentials changes by %v", got)
	}
	disp.setOffline(repoHost, false)
	r.disp.setOffline(repoHost, false)
	if err := tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.credentialsChanges(repoHost); !slices.Equal(got, []string{core.ActorBackupCredentials}) {
		t.Errorf("credentials changes by %v, want one by %s", got, core.ActorBackupCredentials)
	}
	if v := r.pushedVersion(repoHost); v != 2 || agentVersion(t, r.agentDBs[repoHost], r.destination) != 2 {
		t.Errorf("pushed version %d, want 2", v)
	}
	if err := tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := r.credentialsChanges(repoHost); len(got) != 1 {
		t.Errorf("a host no longer behind got %d more credentials changes", len(got)-1)
	}
}

// A host's answer is another machine's word: a malformed part of it is left
// out, stops nothing else, and cannot make the controller notify without end.
func TestWatchBoundsHostAnswers(t *testing.T) {
	w := newWatchRig(t, "h1", "h2")
	created, lastSuccess := stamp(day(-22, 0)), stamp(day(-21, 0))
	plan := func(slug string) backups.RunPlanInfo {
		return backups.RunPlanInfo{Slug: slug, Created: created, Enabled: true, TimeoutSeconds: 3600,
			LastSuccess: lastSuccess, NextDue: stamp(day(3, 0))}
	}
	badTime := plan("bad-time")
	badTime.NextDue = "soon"
	badOn := plan("bad-on")
	badOn.EnabledAt = "soon"
	bad := runRec("01JE0000000000000000000A00", "failed")
	bad.Plan = "Not A Slug"
	w.disp.set("h1", backups.RunList{Module: "on",
		Runs:  []backups.RunRecord{bad, runRec("01JE0000000000000000000B00", "failed")},
		Plans: []backups.RunPlanInfo{plan("Not A Slug"), badTime, badOn, plan("nightly")}})
	w.disp.set("h2", backups.RunList{Module: "on", Plans: []backups.RunPlanInfo{plan("nightly")}})
	tick := w.service()
	w.tickAt(tick, day(9, 1))
	want := []string{
		"backup.failed backup.failed:h1:01JE0000000000000000000A00 unknown h1",
		"backup.failed backup.failed:h1:01JE0000000000000000000B00 nightly h1",
		"backup.overdue backup.overdue:h1:nightly:" + lastSuccess + " nightly h1",
		"backup.overdue backup.overdue:h2:nightly:" + lastSuccess + " nightly h2",
	}
	if got := w.notes.take(); !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
	if c := w.cursor("h1"); c != "01JE0000000000000000000B00" {
		t.Errorf("cursor %q, want the last run's id", c)
	}

	// A host that reports a new success each minute, never one after the
	// due time, gets one event per plan in 6 hours.
	for m := 2; m <= 30; m++ {
		p := plan("nightly")
		p.LastSuccess = stamp(day(-21, m))
		w.disp.set("h1", backups.RunList{Module: "on", Plans: []backups.RunPlanInfo{p}})
		w.tickAt(tick, day(9, m))
	}
	if got := w.notes.take(); len(got) != 0 {
		t.Errorf("events for a host that changes its last success every minute: %q", got)
	}
	w.tickAt(tick, day(15, 2))
	want = []string{"backup.overdue backup.overdue:h1:nightly:" + stamp(day(-21, 30)) + " nightly h1"}
	if got := w.notes.take(); !slices.Equal(got, want) {
		t.Errorf("events 6 hours on %q, want %q", got, want)
	}

	// An answer is refused whole when a run id is none or does not follow the
	// cursor: the cursor comes from the runs, never from the host's own
	// figure.
	const cursor = "01JE0000000000000000000B00"
	for label, l := range map[string]backups.RunList{
		"no run id":         {Module: "on", Runs: []backups.RunRecord{runRec("zzzz", "failed")}},
		"an old run":        {Module: "on", Runs: []backups.RunRecord{runRec("01JE0000000000000000000A00", "failed")}},
		"runs out of order": {Module: "on", Runs: []backups.RunRecord{runRec("01JE0000000000000000000D00", "failed"), runRec("01JE0000000000000000000C00", "failed")}},
		"a cursor alone":    {Module: "on", Cursor: "7ZZZZZZZZZZZZZZZZZZZZZZZZZ"},
	} {
		w.disp.mu.Lock()
		w.disp.forged["h1"] = l
		w.disp.mu.Unlock()
		w.tickAt(tick, day(15, 3))
		if got := w.notes.take(); len(got) != 0 {
			t.Errorf("%s: events %q", label, got)
		}
		if c := w.cursor("h1"); c != cursor {
			t.Errorf("%s: cursor %q, want it unchanged", label, c)
		}
	}
}

// A host whose clock was ahead once records every later run after the id it
// dated then, so an id from the future is taken like any other.
func TestWatchFollowsAClockThatWasAhead(t *testing.T) {
	w := newWatchRig(t, "h1")
	ahead := ulid.MustNew(ulid.Timestamp(t0.Add(365*24*time.Hour)), bytes.NewReader(make([]byte, 10))).String()
	next := ahead[:25] + "1"
	w.disp.set("h1", backups.RunList{Module: "on", Runs: []backups.RunRecord{runRec(ahead, "succeeded")}})
	tick := w.service()
	w.tickAt(tick, t0)
	if c := w.cursor("h1"); c != ahead {
		t.Errorf("cursor %q, want the run of the wrong clock %q", c, ahead)
	}
	w.disp.set("h1", backups.RunList{Module: "on", Runs: []backups.RunRecord{runRec(ahead, "succeeded"), runRec(next, "failed")}})
	w.tickAt(tick, t0.Add(time.Minute))
	if got, want := w.notes.take(), []string{"backup.failed backup.failed:h1:" + next + " nightly h1"}; !slices.Equal(got, want) {
		t.Errorf("events after the clock was corrected %q, want %q", got, want)
	}
}

// pushDispatch is a rig's dispatcher whose plans, when plan is set, are
// answered by it; it counts them.
type pushDispatch struct {
	*runsDispatch
	plans int
	plan  func(ctx context.Context) error
}

func (d *pushDispatch) Plan(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
	d.plans++
	if d.plan != nil {
		if err := d.plan(ctx); err != nil {
			return core.PlanView{}, err
		}
	}
	return d.runsDispatch.Plan(ctx, p, host, a, in, o)
}

// A credentials push that meets a held lock is tried again at the next
// tick, and one that fails otherwise an hour later; neither waits for the
// host to go offline.
func TestPushRetries(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name  string
		err   error
		again time.Duration // from the failed push to the next one
	}{
		{"a held lock", errcode.New(errcode.LockHeld, "lock backups is held"), time.Minute},
		{"a busy change", errcode.New(errcode.ChangeBusy, "busy"), time.Minute},
		{"another failure", errcode.New(errcode.Internal, "no"), time.Hour},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepoRig(t)
			r.run.set(map[string]core.CmdResult{"cat config": noRepo})
			if _, cv := r.init(false); cv.State != core.StateCompleted {
				t.Fatalf("init: %+v", cv)
			}
			if err := r.env.db.Write(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE backups_destinations SET credentials_version = 2 WHERE id = ?`, r.destination)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			disp := &pushDispatch{runsDispatch: newRunsDispatch(r.disp), plan: func(context.Context) error { return c.err }}
			disp.set(repoHost, backups.RunList{Module: "on"})
			tick := controller.NewWatchTick(ext.Deps{DB: r.env.db, Sealer: coretest.Sealer{}, Clock: r.clock,
				Log: slog.New(slog.DiscardHandler), Dispatch: disp})
			ticks := func(n int) {
				t.Helper()
				for range n {
					if err := tick(ctx); err != nil {
						t.Fatal(err)
					}
					r.clock.Advance(time.Minute)
				}
			}
			ticks(1)
			disp.plan = nil
			ticks(int(c.again/time.Minute) - 1)
			if disp.plans != 1 || r.pushedVersion(repoHost) != 1 {
				t.Errorf("%d pushes and version %d before %s have passed, want the failed one alone", disp.plans, r.pushedVersion(repoHost), c.again)
			}
			ticks(1)
			if v := r.pushedVersion(repoHost); v != 2 || disp.plans != 2 {
				t.Errorf("after %s the host holds version %d after %d pushes, want 2 after 2", c.again, v, disp.plans)
			}
		})
	}
}

// A host that does not answer a push holds the tick only until the push's
// time is up.
func TestPushTimesOut(t *testing.T) {
	r := newRepoRig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	if _, cv := r.init(false); cv.State != core.StateCompleted {
		t.Fatalf("init: %+v", cv)
	}
	if err := r.env.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE backups_destinations SET credentials_version = 2 WHERE id = ?`, r.destination)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(controller.SetPushTimeout(50 * time.Millisecond))
	disp := &pushDispatch{runsDispatch: newRunsDispatch(r.disp), plan: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	disp.set(repoHost, backups.RunList{Module: "on"})
	tick := controller.NewWatchTick(ext.Deps{DB: r.env.db, Sealer: coretest.Sealer{}, Clock: r.clock,
		Log: slog.New(slog.DiscardHandler), Dispatch: disp})
	if err := tick(ctx); err != nil || ctx.Err() != nil {
		t.Fatalf("the tick waited for a host that does not answer: %v, %v", err, ctx.Err())
	}
	if disp.plans != 1 {
		t.Errorf("%d pushes, want one", disp.plans)
	}
}

// One host's answers cause at most 200 notifications an hour; the runs left
// wait behind the cursor. The rows of a revoked host are deleted at once.
func TestWatchBudgetAndSweep(t *testing.T) {
	w := newWatchRig(t, "h1", "h2")
	var runs []backups.RunRecord
	for i := range 250 {
		id := ulid.MustNew(ulid.Timestamp(t0.Add(-time.Hour)), bytes.NewReader([]byte{0, 0, 0, 0, 0, 0, 0, 0, byte(i >> 8), byte(i)}))
		runs = append(runs, runRec(id.String(), "failed"))
	}
	w.disp.set("h1", backups.RunList{Module: "on", Runs: runs})
	overdue := backups.RunPlanInfo{Slug: "nightly", Created: stamp(t0.Add(-72 * time.Hour)), Enabled: true, TimeoutSeconds: 3600,
		NextDue: stamp(t0.Add(-48 * time.Hour))}
	w.disp.set("h2", backups.RunList{Module: "on", Plans: []backups.RunPlanInfo{overdue}})
	tick := w.service()
	w.tickAt(tick, t0)
	got := w.notes.take()
	if len(got) != 201 || got[200] != "backup.overdue backup.overdue:h2:nightly:"+overdue.Created+" nightly h2" {
		t.Fatalf("%d events, last %q: want 200 of h1's failed runs and h2's overdue plan", len(got), got[len(got)-1])
	}
	if c := w.cursor("h1"); c != runs[199].ID {
		t.Errorf("cursor %q, want the 200th run %q", c, runs[199].ID)
	}
	w.tickAt(tick, t0.Add(time.Minute))
	if got := w.notes.take(); len(got) != 0 {
		t.Errorf("%d events inside the hour, want none", len(got))
	}
	w.tickAt(tick, t0.Add(61*time.Minute))
	if got := w.notes.take(); len(got) != 50 {
		t.Errorf("%d events in the next hour, want the 50 runs left", len(got))
	}
	if c := w.cursor("h1"); c != runs[249].ID {
		t.Errorf("cursor %q, want the last run", c)
	}

	// A host with 500 sent rows on record is still notified of a new plan:
	// the oldest row makes room.
	ctx := context.Background()
	if err := w.env.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 500)
			INSERT INTO backups_overdue_sent (host_id, plan, dedupe_key, sent_at)
			SELECT 'h1', 'old-' || i, 'k' || i, printf('2026-01-01T00:%02d:%02dZ', i / 60, i % 60) FROM n`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w.disp.set("h1", backups.RunList{Module: "on", Runs: runs, Plans: []backups.RunPlanInfo{overdue}})
	w.tickAt(tick, t0.Add(62*time.Minute))
	if got, want := w.notes.take(), []string{"backup.overdue backup.overdue:h1:nightly:" + overdue.Created + " nightly h1"}; !slices.Equal(got, want) {
		t.Errorf("events with 500 rows on record %q, want %q", got, want)
	}
	var kept, oldest int
	if err := w.env.db.Read().QueryRow(`SELECT count(*), count(*) FILTER (WHERE plan = 'old-1') FROM backups_overdue_sent
		WHERE host_id = 'h1'`).Scan(&kept, &oldest); err != nil {
		t.Fatal(err)
	}
	if kept != 500 || oldest != 0 {
		t.Errorf("h1 has %d rows, %d of them the oldest: want 500 without it", kept, oldest)
	}

	if err := w.env.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE core_hosts SET state = 'revoked' WHERE id = 'h2'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// The very next tick forgets it, so no stale cursor waits for a host
	// enrolled again under the same id.
	w.tickAt(tick, t0.Add(63*time.Minute))
	var rows int
	if err := w.env.db.Read().QueryRow(`SELECT (SELECT count(*) FROM backups_run_cursor WHERE host_id = 'h2') +
		(SELECT count(*) FROM backups_overdue_sent WHERE host_id = 'h2')`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("a revoked host keeps %d rows", rows)
	}
	if c := w.cursor("h1"); c != runs[249].ID {
		t.Errorf("the sweep changed h1's cursor to %q", c)
	}
}
