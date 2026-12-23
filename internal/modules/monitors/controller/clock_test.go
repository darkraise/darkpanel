package controller_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
)

// history120 gives monitor id a history of 120 days that ends now, with a result for each minute of the last day.
func (f *fleet) history120(id string) {
	f.Helper()
	now, n := f.wall.Now().Unix(), f.number(`SELECT n FROM monitors_monitors WHERE id = ?`, id)
	every := func(count int, insert string, args ...any) {
		f.sql(`WITH RECURSIVE i(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM i WHERE x < `+fmt.Sprint(count)+`) `+insert, args...)
	}
	f.sql(`UPDATE monitors_monitors SET created_at = ? WHERE n = ?`, now-120*86400, n)
	every(1439, `INSERT OR IGNORE INTO monitors_results (at, monitor, code, ms) SELECT ? - x * 60, ?, 0, 100 FROM i`, now, n)
	every(89*24, `INSERT INTO monitors_hours (monitor, hour, checks, failed) SELECT ?, ? - x, 60, 0 FROM i`, n, now/3600)
	every(119, `INSERT INTO monitors_days (monitor, day, up_s, down_s, unmeasured_s, paused_s) SELECT ?, ? - x, 86400, 0, 0, 0 FROM i`, n, now/86400)
	every(500, `INSERT OR IGNORE INTO monitors_changes (monitor, at, state) SELECT ?, ? - x * 20000, iif(x % 2, 'up', 'down') FROM i`, n, now-60)
}

// rows are the rows of the history, each with its table and its time.
func (f *fleet) rows() map[string]int64 {
	f.Helper()
	out := map[string]int64{}
	rows, err := f.db.Read().Query(`SELECT 'result ' || monitor, at FROM monitors_results UNION ALL SELECT 'change ' || monitor || state, at FROM monitors_changes
		UNION ALL SELECT 'hour ' || monitor, hour * 3600 FROM monitors_hours UNION ALL SELECT 'day ' || monitor, day * 86400 FROM monitors_days`)
	if err != nil {
		f.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var what string
		var at int64
		if err := rows.Scan(&what, &at); err != nil {
			f.Fatal(err)
		}
		out[fmt.Sprint(what, " ", at)] = at
	}
	return out
}

// keep is how long the rows of each table stay.
func keep(row string) int64 {
	switch row[:3] {
	case "res":
		return 86400
	case "hou":
		return 90 * 86400
	}
	return 400 * 86400
}

// wantKept wants every row of before that is not too old, and none that lies ahead.
func (f *fleet) wantKept(before map[string]int64) {
	f.Helper()
	after, now := f.rows(), f.wall.Now().Unix()
	lost, ahead := 0, 0
	for row, at := range before {
		if _, ok := after[row]; !ok && at >= now-keep(row) && !strings.HasPrefix(row, "day") || !ok && strings.HasPrefix(row, "day") {
			lost++
		}
	}
	for _, at := range after {
		if at > now {
			ahead++
		}
	}
	if lost > 0 || ahead > 0 {
		f.Errorf("of %d rows %d are lost, and %d lie ahead", len(before), lost, ahead)
	}
}

func TestWrongClock(t *testing.T) {
	const day = 24 * time.Hour
	for _, tt := range []struct {
		name     string
		wrong    time.Duration // how far the clock is ahead after the start
		possible bool          // whether a controller can have been off until then
	}{
		{"200 days behind", -200 * day, false}, {"two years ahead", 730 * day, false}, {"5 hours behind", -5 * time.Hour, false}, {"7 hours ahead", 7 * time.Hour, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// old is a fleet with a history whose controller was off for 5 minutes and is back with a wrong clock.
			old := func(t *testing.T, then func(f *fleet, id string, before map[string]int64)) {
				inFleet(t, func(f *fleet) {
					d := website("shop")
					d.AcceptUntrusted = true
					id := f.add(d)
					// By a clock that is ahead its certificate has ended.
					f.shows().set(id, 90*day, nil, f.wall.Now().UTC().Truncate(time.Second).Add(80*day))
					f.history120(id)
					f.pass(10 * time.Minute)
					f.stop()
					before := f.rows()
					f.pass(5 * time.Minute)
					f.wall.set(tt.wrong)
					f.synced.Store(false)
					f.more()
					f.begin()
					then(f, id, before)
				})
			}
			t.Run("right after 40 seconds", func(t *testing.T) {
				old(t, func(f *fleet, id string, before map[string]int64) {
					f.pass(40 * time.Second)
					if f.list(admin).Running != tt.possible || (len(f.more()) != 0) != tt.possible {
						t.Errorf("with such a clock the list says %t about the checks", f.list(admin).Running)
					}
					f.wall.set(-tt.wrong)
					f.synced.Store(true)
					f.pass(11 * time.Second)
					if s := f.state(id); !f.list(admin).Running || !strings.HasPrefix(s, "up since ") {
						t.Errorf("once the clock is right the monitor is %s", s)
					}
					f.wantKept(before)
					f.pass(3 * time.Hour)
					f.wantKept(before)
					if n := f.number(`SELECT count(*) FROM notify_events`); n != 0 {
						t.Errorf("%d messages were sent", n)
					}
				})
			})
			t.Run("never set", func(t *testing.T) {
				old(t, func(f *fleet, id string, before map[string]int64) {
					f.pass(9 * time.Minute)
					if f.list(admin).Running != tt.possible {
						t.Errorf("after 9 minutes the list says %t about the checks", !tt.possible)
					}
					if !tt.possible {
						a := <-f.ask(admin, id)
						f.wantErr(a.err, errcode.MonitorsNotRunning, "the controller runs no checks now, for instance while a restored backup waits for its release")
					}
					f.pass(2*time.Minute + 5*time.Second)
					f.more()
					f.pass(2 * time.Minute)
					// The time that is stored for its last check can lie far ahead, which must not hold up the next one.
					if s := f.state(id); !f.list(admin).Running || !strings.HasPrefix(s, "up since ") || len(f.more()) < 2 {
						t.Errorf("after 13 minutes the monitor is %s", s)
					}
					f.pass(3 * time.Hour)
					after := f.rows()
					lost := 0
					for row, at := range before {
						aged := at <= f.wall.Now().Unix()-keep(row)
						if _, ok := after[row]; !ok && (!aged || !tt.possible) {
							lost++
						}
					}
					if lost > 0 {
						t.Errorf("%d of %d rows are lost", lost, len(before))
					}
				})
			})
		})
	}
}

// TestClockJump sets the clock ahead while the service runs, and back.
func TestClockJump(t *testing.T) {
	inFleet(t, func(f *fleet) {
		up, paused := f.add(website("up")), f.add(website("paused"))
		// In two days the warning about its certificate is due.
		f.shows().set(up, 90*24*time.Hour, nil, f.wall.Now().UTC().Truncate(time.Second).Add(14*24*time.Hour))
		f.pass(10 * time.Minute)
		dates := func() (out []time.Time) {
			for _, e := range slices.Backward(get[controller.EventList](f.env, admin, "monitor.events", controller.EventsInput{ID: up}).Events) {
				out = append(out, e.At)
			}
			return out
		}
		rising := func(when string) {
			t.Helper()
			d := dates()
			for i, at := range d {
				if i > 0 && !at.After(d[i-1]) || at.After(f.wall.Now()) {
					t.Errorf("%s, at %v, the changes are dated %v", when, f.wall.Now(), d)
				}
			}
			for _, m := range f.list(admin).Monitors {
				if m.Since.After(f.wall.Now()) || m.CreatedAt.After(f.wall.Now()) || m.Last != nil && m.Last.At.After(f.wall.Now()) {
					t.Errorf("%s, at %v, a monitor is %s", when, f.wall.Now(), short(m))
				}
			}
		}
		f.sql(`INSERT INTO monitors_places (host_id) VALUES ('web-1'), ('web-2')`)
		// others adds a row, dated by the clock, to each table that the checks do not fill.
		others := func(host string) {
			at := f.wall.Now().Unix()
			f.sql(`INSERT INTO monitors_hours (monitor, hour, checks, failed) VALUES (1, ?, 1, 0)`, at/3600)
			f.sql(`INSERT INTO monitors_days (monitor, day, up_s, down_s, unmeasured_s, paused_s) VALUES (1, ?, 1, 0, 0, 0)`, at/86400)
			f.sql(`INSERT INTO monitors_alerts (kind, ref, place_id, state, told, severity, level, detail, since, fired_at) VALUES ('cut_off', ?1, ?1, 'resolved', 'resolved', 'critical', '', '', ?2, ?2)`, host, at)
			f.sql(`UPDATE monitors_places SET problem_since = ? WHERE host_id = ?`, at, host)
		}
		others("web-1")
		before := f.wall.Now().Unix()
		// Whoever sets the clock by hand takes the kernel's word away.
		f.synced.Store(false)
		f.wall.set(48 * time.Hour)
		f.pass(time.Second)
		others("web-2")
		f.wall.set(-47 * time.Hour)
		f.pass(5 * time.Minute)
		rising("an hour ahead")
		if s := f.state(up); !strings.HasPrefix(s, "up since ") {
			t.Errorf("an hour ahead the monitor is %s", s)
		}
		f.run("monitor.pause", controller.PauseInput{IDs: []string{paused}, Minutes: 60})
		young := f.add(website("young"))
		f.pass(time.Minute)

		f.wall.set(-time.Hour)
		f.pass(time.Minute)
		rising("back again")
		if f.list(admin).Running {
			t.Error("a clock that went back is trusted at once")
		}
		f.synced.Store(true)
		f.pass(10 * time.Second)
		rising("once the clock is synchronised")
		now := f.wall.Now().Unix()
		for what, query := range map[string]string{
			"results": `SELECT count(*) FROM monitors_results WHERE at > ?`, "changes": `SELECT count(*) FROM monitors_changes WHERE at > ?`,
			"hours": `SELECT count(*) FROM monitors_hours WHERE hour > ? / 3600`, "days": `SELECT count(*) FROM monitors_days WHERE day > ? / 86400`,
			"alerts": `SELECT count(*) FROM monitors_alerts WHERE max(since, fired_at) > ?`, "hosts": `SELECT count(*) FROM monitors_places WHERE problem_since > ?`,
			"states":    `SELECT count(*) FROM monitors_state WHERE max(since, checked_at, passed_at, first_at) > ?`,
			"creations": `SELECT count(*) FROM monitors_monitors WHERE created_at > ?`,
		} {
			if n := f.number(query, now); n != 0 {
				t.Errorf("%d %s lie ahead", n, what)
			}
		}
		if n := f.number(`SELECT (SELECT count(*) FROM monitors_hours WHERE hour = ?1 / 3600 AND monitor = 1) + (SELECT count(*) FROM monitors_days WHERE day = ?1 / 86400) +
			(SELECT count(*) FROM monitors_alerts WHERE since = ?1) + (SELECT count(*) FROM monitors_places WHERE problem_since = ?1) + (SELECT count(*) FROM monitors_alerts)`, before); n != 6 {
			t.Errorf("of what does not lie ahead, and of the two alerts, %d are left, want 6", n)
		}
		if m := f.details(admin, paused).Monitor; m.State != "paused" || m.PausedUntil == nil || m.PausedUntil.Sub(f.wall.Now()) > time.Hour || m.PausedUntil.Sub(f.wall.Now()) < 58*time.Minute {
			t.Errorf("a pause of an hour that began ahead is %s", short(m))
		}
		f.agrees("once the clock is synchronised", up, paused, young)
		f.pass(10 * time.Minute)
		rising("later")
		if m := f.details(admin, up).Monitor; m.State != "up" || f.wall.Now().Sub(m.Last.At) > 80*time.Second {
			t.Errorf("later the monitor is %s", short(m))
		}
		if n := f.number(`SELECT count(*) FROM notify_events`); n != 0 {
			t.Errorf("%d messages were sent", n)
		}

		// A result from ahead counts no longer than one of now.
		f.wall.set(time.Hour)
		f.pass(5 * time.Minute)
		f.wall.set(-time.Hour)
		f.fail("ctl", offline)
		right := f.wall.Now()
		f.pass(3*time.Minute + 20*time.Second)
		if m := f.details(admin, up).Monitor; m.State != "unmeasured" || m.Since.Before(right) {
			t.Errorf("without a check since the clock was set right at %v the monitor is %s", right, short(m))
		}
	})
}

// differs says how the history of a monitor ends with another state than the one it is in, or that a time lies ahead for
// whoever looks, "" when neither is so.
func (f *fleet) differs(id string) string {
	f.Helper()
	synctest.Wait()
	now, m := f.wall.Now(), f.details(admin, id).Monitor
	events := get[controller.EventList](f.env, admin, "monitor.events", controller.EventsInput{ID: id}).Events
	if len(events) > 0 && events[0].State == m.State && !m.Since.After(now) && !events[0].At.After(now) && (m.Last == nil || !m.Last.At.After(now)) {
		return ""
	}
	return fmt.Sprintf("at %s the monitor is %s, and its history says\n%s", clock(now), f.state(id), strings.Join(f.history(id), "\n"))
}

func (f *fleet) agrees(when string, ids ...string) {
	f.Helper()
	for _, id := range ids {
		if why := f.differs(id); why != "" {
			f.Errorf("%s, %s", when, why)
		}
	}
}

// TestStepBack sets the clock back between two changes of a monitor, so that the first is dated later than the second.
func TestStepBack(t *testing.T) {
	for _, step := range []time.Duration{4 * time.Second, 45 * time.Second, 20 * time.Minute} {
		for _, synced := range []bool{true, false} {
			t.Run(fmt.Sprintf("%v, synchronised %t", step, synced), func(t *testing.T) {
				inFleet(t, func(f *fleet) {
					script := f.plays()
					f.pass(3 * time.Second) // so that no tick falls on what a person does
					quick := func(name string) string {
						d := website(name)
						d.DownAfter, d.UpAfter, d.IntervalSeconds = 1, 1, 30
						return f.add(d)
					}
					// The first two change on either side of the step, the others only before it.
					paused, flaky, ends, brief := f.add(website("paused")), quick("flaky"), quick("ends"), quick("brief")
					f.pass(10 * time.Minute)
					script.set(brief, "rp")
					script.set(ends, "r")
					f.pass(65 * time.Second)
					script.set(flaky, "r")
					f.next(flaky)
					f.pass(time.Second)
					f.run("monitor.pause", controller.PauseInput{IDs: []string{paused}})
					f.synced.Store(synced)
					f.wall.set(-step)
					stepped := f.wall.Now()
					f.run("monitor.resume", controller.ResumeInput{IDs: []string{paused}})
					script.set(flaky, "p")
					noticed := synced && step > 10*time.Second
					if noticed {
						f.agrees("right after the step", paused, flaky, ends, brief)
						// Two changes in a second are dated a second apart.
						if n := f.number(`SELECT count(*) FROM monitors_changes WHERE at > ?`, stepped.Unix()+1); n != 0 {
							t.Errorf("%d changes lie ahead", n)
						}
					}
					synctest.Wait() // until the service has seen the step
					f.until(func() bool { return f.list(admin).Running })
					f.pass(35 * time.Second) // for the next checks
					// What nobody took back comes up when its time has come, and the next pass sees to that.
					f.pass(stepped.Add(step - 2*time.Minute).Sub(f.wall.Now()))
					wrong := time.Duration(0)
					for f.wall.Now().Sub(stepped) < step+time.Minute {
						f.pass(time.Second)
						why := f.differs(paused) + f.differs(flaky)
						if wrong += time.Second; why == "" {
							wrong = 0
						}
						if wrong > 11*time.Second || noticed && wrong > 0 {
							t.Fatalf("for %v, %s", wrong, why)
						}
					}
					f.agrees("later", paused, flaky, ends, brief)
					for id, want := range map[string]string{paused: "up", flaky: "up", ends: "down", brief: "up"} {
						if s := f.state(id); !strings.HasPrefix(s, want+" since ") {
							t.Errorf("a monitor that has to be %s is %s", want, s)
						}
					}
				})
			})
		}
	}
}

// TestFailingAcrossAStep sets a clock right that was hours ahead, while the checks of a monitor fail. No time server
// vouches for either time.
func TestFailingAcrossAStep(t *testing.T) {
	inFleet(t, func(f *fleet) {
		script := f.plays()
		id := f.add(website("shop"))
		f.pass(5 * time.Minute)
		f.synced.Store(false)
		f.wall.set(5 * time.Hour)
		f.pass(10 * time.Minute)
		script.set(id, "r")
		f.next(id)
		f.next(id)
		f.wall.set(-5 * time.Hour)
		right := f.wall.Now()
		f.pass(15 * time.Minute)
		s := f.state(id)
		if since := f.details(admin, id).Monitor.Since; !strings.HasPrefix(s, "down since ") || since.Before(right.Add(-time.Second)) || since.After(right.Add(13*time.Minute)) {
			t.Errorf("a monitor that failed since %s is %s", clock(right), s)
		}
		f.agrees("once the clock is right", id)
		// The results from ahead do not keep a monitor from being not measured, also after another start.
		f.stop()
		f.fail("ctl", offline)
		f.begin()
		f.pass(11 * time.Minute) // which is as long as the service waits for a clock it can trust
		if s := f.state(id); !f.list(admin).Running || !strings.HasPrefix(s, "unmeasured since ") {
			t.Errorf("after 11 minutes without a check the monitor is %s", s)
		}
		f.fail("ctl", nil)
		script.set(id, "p")
		for range 7 * 6 {
			f.pass(10 * time.Minute)
			f.agrees("later", id)
		}
		if s := f.state(id); !strings.HasPrefix(s, "up since ") {
			t.Errorf("hours later the monitor is %s", s)
		}
	})
}

// TestClockBehindForLong has a time server answer only when the service has given up waiting for one.
func TestClockBehindForLong(t *testing.T) {
	const behind = 200 * 24 * time.Hour
	inFleet(t, func(f *fleet) {
		script := f.plays()
		steady, falls := f.add(website("steady")), f.add(website("falls"))
		f.pass(5 * time.Hour)
		f.stop()
		stopped, was := f.wall.Now(), f.history(steady)
		f.synced.Store(false)
		f.pass(5 * time.Minute)
		f.wall.set(-behind)
		f.begin()
		f.pass(11 * time.Minute)
		script.set(falls, "r")
		f.pass(10 * time.Minute)
		f.wall.set(behind)
		f.synced.Store(true)
		right := f.wall.Now()
		f.pass(5 * time.Minute)
		f.agrees("once the clock is right", steady, falls)
		h := f.history(steady)
		if len(h) != len(was)+2 || !slices.Equal(h[:len(was)], was) || !strings.HasSuffix(h[len(h)-1], " up: ") || !strings.HasSuffix(h[len(h)-2], " unmeasured: the controller was not checking") {
			t.Fatalf("the history is %q, which was %q", h, was)
		}
		events := get[controller.EventList](f.env, admin, "monitor.events", controller.EventsInput{ID: steady}).Events
		if gap, up := events[1].At, events[0].At; gap.Before(stopped) || gap.After(stopped.Add(4*time.Minute)) || up.Before(right) {
			t.Errorf("after a stop at %v and a clock that was right again at %v it was not measured from %v until %v", stopped, right, gap, up)
		}
		if m := f.details(admin, falls).Monitor; m.State != "down" || m.Since.Before(stopped) {
			t.Errorf("a monitor that fell meanwhile is %s", short(m))
		}
	})
}

// TestJumpDropsWhatIsInFlight sets the clock ahead while a check is on its way. That is a start: the check says nothing any
// more, its host has done nothing wrong, and nothing goes down for a while.
func TestJumpDropsWhatIsInFlight(t *testing.T) {
	inFleet(t, func(f *fleet) {
		id := f.at("shop", "", "web-1")
		f.pass(5 * time.Minute)
		f.refuse(30 * time.Second)
		f.next(id)
		n := len(f.batches())
		f.synced.Store(false)
		f.wall.set(5 * time.Minute)
		f.pass(10 * time.Second)
		jumped := f.wall.Now()
		if b := f.batches()[n-1]; b.end.IsZero() || b.end.Before(jumped.Add(-10*time.Second)) {
			t.Errorf("the check that was on its way ended at %v, want with the jump before %v", b.end, jumped)
		}
		for range 100 {
			if p := f.list(admin).Places[0]; p.Problem != "" {
				t.Fatalf("after the jump the host is %s", short(p))
			}
			if s := f.state(id); strings.HasPrefix(s, "down") {
				t.Fatalf("%v after the jump the monitor is %s", f.wall.Now().Sub(jumped), s)
			}
			f.pass(time.Second)
		}
		f.pass(2 * time.Minute)
		if s := f.state(id); !strings.HasPrefix(s, "down") {
			t.Errorf("the monitor is %s", s)
		}
	})
}

// TestSmallSteps shows that a clock that is corrected by a second is no reason to lose anything.
func TestSmallSteps(t *testing.T) {
	inFleet(t, func(f *fleet) {
		id := f.add(website("shop"))
		f.pass(5 * time.Minute)
		f.wall.set(3 * time.Second)
		f.pass(time.Minute)
		f.wall.set(-3 * time.Second)
		f.pass(2 * time.Minute)
		if h := f.history(id); len(h) != 2 || !f.list(admin).Running {
			t.Errorf("the history is %q", h)
		}
	})
}

func TestRetention(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.stop()
		f.pass(10 * time.Minute)
		f.begin()
		id := f.add(website("shop"))
		other := f.add(website("other"))
		f.pass(time.Second)
		now := f.wall.Now().Unix()
		ago := func(table string, unit int64, times ...int64) {
			for _, at := range times {
				values := map[string]string{"results": `(at, monitor, code, ms) VALUES (?, 1, 0, 1)`, "hours": `(hour, monitor, checks, failed) VALUES (?, 1, 1, 0)`,
					"days": `(day, monitor, up_s, down_s, unmeasured_s, paused_s) VALUES (?, 1, 1, 0, 0, 0)`, "changes": `(at, monitor, state) VALUES (?, 1, 'up')`}[table]
				f.sql(`INSERT INTO monitors_`+table+` `+values, (now-at)/unit)
			}
		}
		const h, d = 3600, 86400
		ago("results", 1, 20*h, 23*h, 24*h, 25*h, 40*d)
		ago("hours", h, 2*h, 89*d, 91*d, 200*d)
		ago("days", d, d, 399*d, 401*d, 900*d)
		ago("changes", 1, d, 399*d, 401*d, 410*d, 700*d)
		f.sql(`INSERT INTO monitors_changes (at, monitor, state) SELECT at, 2, state FROM monitors_changes WHERE monitor = 1 AND at < ?`, now-600*d)
		f.sql(`INSERT INTO monitors_alerts (kind, ref, monitor, state, told, severity, level, detail, since, fired_at) VALUES
			('down', 'a', 1, 'resolved', 'resolved', 'critical', '', '', ?1, ?1), ('down', 'b', 1, 'resolved', 'resolved', 'critical', '', '', ?2, ?1),
			('down', 'c', 1, 'firing', 'firing', 'critical', '', '', ?1, ?1)`, now-25*h, now-20*h)
		left := func(table, column string, unit int64) (out []int64) {
			rows, err := f.db.Read().Query(`SELECT (? - `+column+` * ?) / ? FROM monitors_`+table+` WHERE monitor = 1 AND `+column+` * ? < ? ORDER BY 1`,
				now, unit, h, unit, now-h)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var hours int64
				if err := rows.Scan(&hours); err != nil {
					t.Fatal(err)
				}
				out = append(out, hours)
			}
			return out
		}
		f.pass(59 * time.Minute) // which holds the beginning of an hour
		if got := left("results", "at", 1); len(got) != 5 {
			t.Errorf("within an hour after a start results were deleted, leaving those from %v hours ago", got)
		}
		f.pass(2 * time.Hour)
		if got := left("results", "at", 1); !slices.Equal(got, []int64{20}) {
			t.Errorf("results are left from %v hours ago, want 20", got)
		}
		if got := left("hours", "hour", h); len(got) != 2 || got[1] > 89*24+1 {
			t.Errorf("hours are left from %v hours ago", got)
		}
		// The last two finished days are booked by the changes, which began long before.
		if got := left("days", "day", d); len(got) != 3 || got[2] > 400*24 {
			t.Errorf("days are left from %v hours ago", got)
		}
		// The newest change that is too old says how the kept time begins.
		if got := left("changes", "at", 1); !slices.Equal(got, []int64{24, 399 * 24, 401 * 24}) {
			t.Errorf("changes are left from %v hours ago", got)
		}
		if n := f.number(`SELECT count(*) FROM monitors_changes WHERE monitor = 2 AND at < ?`, now-600*d); n != 1 || len(f.history(other)) != 3 {
			t.Errorf("%d old changes are left of a monitor that had one, and its history is %q", n, f.history(other))
		}
		if a, b, c := f.number(`SELECT count(*) FROM monitors_alerts WHERE ref = 'a'`), f.number(`SELECT count(*) FROM monitors_alerts WHERE ref = 'b'`),
			f.number(`SELECT count(*) FROM monitors_alerts WHERE ref = 'c'`); a != 0 || b != 1 || c != 1 {
			t.Errorf("of an old alert, a young one and one that still fires %d, %d and %d are left", a, b, c)
		}

		// That is work for once an hour.
		f.pass(time.Minute)
		ago("results", 1, 30*h)
		f.pass(5 * time.Minute)
		if got := left("results", "at", 1); len(got) != 2 {
			t.Errorf("in the middle of an hour results are left from %v hours ago", got)
		}

		// Of the changes from before the last 3 days each monitor keeps 1,000.
		f.sql(`WITH RECURSIVE i(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM i WHERE x < 1500) INSERT INTO monitors_changes (monitor, at, state)
			SELECT 1, ? - x * 100, iif(x % 2, 'up', 'down') FROM i`, now-4*d)
		f.sql(`WITH RECURSIVE i(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM i WHERE x < 1500) INSERT INTO monitors_changes (monitor, at, state)
			SELECT 1, ? - x * 100, iif(x % 2, 'up', 'down') FROM i`, now-2*h-7)
		f.pass(time.Hour)
		if n := f.number(`SELECT count(*) FROM monitors_changes WHERE monitor = 1 AND at < ?`, now-3*d+4*h); n != 1000 {
			t.Errorf("%d changes from before the last 3 days are left, want 1000", n)
		}
		if n := f.number(`SELECT count(*) FROM monitors_changes WHERE monitor = 1 AND at >= ?`, now-3*d+4*h); n < 1500 {
			t.Errorf("%d changes of the last 3 days are left", n)
		}
		f.wantState(id, "up since 14:10:01: ")
	})
}

// TestPurgeWithoutATimeServer shows that results do not pile up for ever where nobody vouches for the clock.
func TestPurgeWithoutATimeServer(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.stop()
		f.synced.Store(false)
		f.begin()
		f.add(website("shop"))
		f.pass(23 * time.Hour)
		if n := f.number(`SELECT count(*) FROM monitors_results`); n < 1378 || n > 1382 {
			t.Errorf("after 23 hours there are %d results", n)
		}
		f.pass(7 * time.Hour)
		if n := f.number(`SELECT count(*) FROM monitors_results`); n > 1505 {
			t.Errorf("after 30 hours there are %d results, want those of 25 hours at most", n)
		}
		// A start near the newest check vouches for the clock as well.
		f.stop()
		f.sql(`INSERT INTO monitors_days (monitor, day, up_s, down_s, unmeasured_s, paused_s) VALUES (1, 1, 0, 0, 0, 0)`)
		f.pass(time.Minute)
		f.begin()
		f.pass(2 * time.Hour)
		if n := f.number(`SELECT count(*) FROM monitors_days WHERE day = 1`); n != 0 {
			t.Error("two hours after a start with a clock that can be right a day of 1970 is left")
		}
	})
}
