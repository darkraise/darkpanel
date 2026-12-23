package controller_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
)

const (
	hour = 3600
	day  = 24 * hour
)

// begins is a state and for how long it has begun, in seconds.
type begins struct {
	ago   int64
	state string
}

// went gives the one monitor there is these changes, the first of them with its creation.
func (e *env) went(changes ...begins) {
	e.Helper()
	now := e.clock.Now().Unix()
	e.sql(`DELETE FROM monitors_changes`)
	for _, c := range changes {
		e.sql(`INSERT INTO monitors_changes (monitor, at, state) SELECT n, ?, ? FROM monitors_monitors`, now-c.ago, c.state)
	}
	last := changes[len(changes)-1]
	e.sql(`UPDATE monitors_monitors SET created_at = ?`, now-changes[0].ago)
	e.sql(`UPDATE monitors_state SET state = ?, since = ?`, last.state, now-last.ago)
}

func TestUptime(t *testing.T) {
	e := newEnv(t)
	controller.SetRunning(t, true)
	d := website("shop")
	d.HostID = "web-1"
	id := e.add(d)
	// figures are those of one range: the uptime, the measured share and the seconds down.
	figures := func(u controller.Uptime) string {
		return fmt.Sprintf("%s %s %d", short(u.Percent), short(u.MeasuredPercent), u.DownSeconds)
	}
	want := func(name string, ranges ...string) {
		t.Helper()
		got := e.details(viewer, id)
		for i, span := range []string{"24h", "7d", "30d", "90d"} {
			if u := got.Uptime[i]; u.Range != span || figures(u) != ranges[min(i, len(ranges)-1)] {
				t.Errorf("%s: over %s it is %s, want %s", name, u.Range, figures(u), ranges[min(i, len(ranges)-1)])
			}
		}
		month := got.Uptime[2]
		if month.Percent == nil {
			month.MeasuredPercent = nil
		}
		for _, m := range []controller.Monitor{got.Monitor, e.list(viewer).Monitors[0]} {
			if short(m.Uptime30) != short(month.Percent) || short(m.Measured30) != short(month.MeasuredPercent) {
				t.Errorf("%s: the monitor is shown with %s and %s, want %s and %s", name, short(m.Uptime30), short(m.Measured30), short(month.Percent), short(month.MeasuredPercent))
			}
		}
	}

	e.went(begins{day, "up"}, begins{5 * hour, "down"}, begins{5*hour - 420, "up"})
	want("seven minutes down in a measured day", "99.51 100 420")
	e.went(begins{day, "up"}, begins{5 * hour, "down"}, begins{5*hour - 3, "up"})
	want("up for 99.996 % of a day", "99.99 100 3")
	e.went(begins{day, "waiting"}, begins{20 * hour, "unmeasured"}, begins{10 * hour, "paused"})
	want("never measured", "null 0 0")
	e.went(begins{day, "paused"})
	want("always paused", "null null 0")
	e.went(begins{day, "up"}, begins{12 * hour, "paused"}, begins{6 * hour, "unmeasured"})
	want("with a pause and a gap", "100 66.66 0")
	e.went(begins{hour, "waiting"}, begins{hour - 36, "down"})
	want("an hour old", "0 99 3564")

	// Of 100 days it was down on one, and half of another. What the table says of the days that are still open is wrong.
	e.went(begins{100 * day, "up"})
	today := t0.Unix() / day
	for ago := range int64(100) {
		down := map[int64]int64{0: day, 1: day, 2: day, 20: day / 2, 60: day}[ago]
		e.sql(`INSERT INTO monitors_days (monitor, day, up_s, down_s, unmeasured_s, paused_s) VALUES (1, ?, ?, ?, 0, 0)`, today-ago, day-down, down)
	}
	e.sql(`INSERT INTO monitors_days (monitor, day, up_s, down_s, unmeasured_s, paused_s) VALUES (1, ?, 0, ?, 0, 0)`, today+1, day)
	want("100 days old", "100 100 0", "100 100 0", "98.3 100 43200", "98.32 100 129600")
	days := e.details(viewer, id).Days
	if n := len(days); n != 90 || days[0].Day != "2026-09-24" || days[69].Down != day/2 || days[69].Up != day/2 || short(days[89]) != `{"day":"2026-12-22","up":50400,"down":0,"unmeasured":0,"paused":0}` {
		t.Errorf("there are %d days, from %s to %s", n, short(days[0]), short(days[n-1]))
	}

	// While nobody checks, what follows the last result is not measured.
	controller.SetRunning(t, false)
	e.sql(`DELETE FROM monitors_days`)
	e.went(begins{2 * day, "up"})
	e.sql(`UPDATE monitors_state SET checked_at = ?1, counts_until = ?1`, t0.Unix()-6*hour)
	want("without a check for 6 hours", "100 75 0", "100 87.5 0")
	e.run("monitor.pause", controller.PauseInput{IDs: []string{id}})
	want("paused after that", "100 75 0", "100 87.5 0")
}

func TestDays(t *testing.T) {
	inFleet(t, func(f *fleet) {
		midnight := t0.Truncate(24 * time.Hour).Add(48 * time.Hour)
		f.wall.set(midnight.Add(-time.Hour).Sub(f.wall.Now()))
		f.pass(10 * time.Second)
		d := website("shop")
		d.DownAfter = 10
		id := f.add(d)
		// It fails for the first time before midnight, and is down for it after midnight.
		f.answers(func(_ string, _ check.Check, at time.Time) (check.Result, time.Duration) {
			if at.After(midnight.Add(-2 * time.Minute)) {
				return ended(check.ConnectionRefused), time.Millisecond
			}
			return passed(), 120 * time.Millisecond
		})
		// The monitor exists since three days before.
		f.sql(`UPDATE monitors_monitors SET created_at = created_at - 3 * 86400`)
		f.sql(`UPDATE monitors_changes SET at = at - 3 * 86400`)
		stored := func(ago int64) (out [4]int) {
			t.Helper()
			if err := f.db.Read().QueryRow(`SELECT up_s, down_s, unmeasured_s, paused_s FROM monitors_days WHERE day = ?`, midnight.Unix()/day-ago).
				Scan(&out[0], &out[1], &out[2], &out[3]); err != nil {
				t.Fatalf("the day %d days before %v: %v", ago, midnight, err)
			}
			return out
		}
		f.pass(midnight.Add(20 * time.Second).Sub(f.wall.Now()))
		if got := stored(1); got[0]+got[1]+got[2]+got[3] != day || got[1] != 0 {
			t.Errorf("right after midnight the day before is %v", got)
		}
		f.pass(4 * time.Minute)
		m := f.details(admin, id)
		down := int(midnight.Sub(m.Monitor.Since).Seconds())
		if m.Monitor.State != "down" || down < 45 || down > 120 {
			t.Fatalf("the monitor is %s", short(m.Monitor))
		}
		if got := m.Days[len(m.Days)-2]; got.Down != down || got.Up+got.Down+got.Unmeasured != day {
			t.Errorf("the day before midnight is %s, want %d s down", short(got), down)
		}
		f.pass(time.Hour)
		if got := stored(1); got[1] != down || got[0]+got[1]+got[2]+got[3] != day {
			t.Errorf("an hour later the day before midnight is stored as %v, want %d s down", got, down)
		}
		if n := f.number(`SELECT count(*) FROM monitors_days WHERE up_s + down_s + unmeasured_s + paused_s = 86400`); n != 3 || stored(4)[2] == 0 || stored(4)[0]+stored(4)[2] != hour-10 {
			t.Errorf("%d days are complete, and that of the creation is %v", n, stored(4))
		}

		// The days for which the controller was off are booked once it is back, as the reads had them all the time.
		f.stop()
		f.pass(5 * 24 * time.Hour)
		before := f.details(admin, id).Days
		f.begin()
		after := f.details(admin, id).Days
		if !slices.Equal(before, after) || len(after) != 10 {
			t.Errorf("before the start the days were\n%s\nand after it\n%s", short(before), short(after))
		}
		for i, d := range after[:9] {
			got := stored(int64(4 - i))
			if got != [4]int{d.Up, d.Down, d.Unmeasured, d.Paused} || i > 0 && got[0]+got[1]+got[2]+got[3] != day || i > 5 && d.Unmeasured != day {
				t.Errorf("%s is stored as %v, and is read as %s", d.Day, got, short(d))
			}
		}
	})
}

func TestHistoryReads(t *testing.T) {
	inFleet(t, func(f *fleet) {
		every := map[int]string{}
		for _, s := range []int{30, 300, 3600} {
			d := website(fmt.Sprintf("every-%d", s))
			d.IntervalSeconds = s
			every[s] = f.add(d)
		}
		fails := f.add(website("fails"))
		// From 15:00 on it fails for an hour, and then for the first half of the next one, faster than it passes.
		f.answers(func(_ string, c check.Check, at time.Time) (check.Result, time.Duration) {
			if since := at.Sub(t0); c.ID == fails && since >= time.Hour && since < 150*time.Minute {
				return ended(check.ConnectionRefused), 40 * time.Millisecond
			}
			return passed(), 120 * time.Millisecond
		})
		read := func(id, span string) controller.History {
			return get[controller.History](f.env, admin, "monitor.history", controller.HistoryInput{ID: id, Range: span})
		}
		steady := func(when string, hours int) {
			t.Helper()
			for s, id := range every {
				for _, span := range []string{"24h", "7d", "30d", "90d"} {
					h := read(id, span)
					checks := 0
					for i, p := range h.Points {
						checks += p.Checks
						isOver, isBefore := i < len(h.Points)-1, !p.At.Add(time.Duration(h.StepSeconds)*time.Second).After(t0)
						if (p.Checks == 0) != (p.AvgMs == nil) || p.AvgMs != nil && (*p.AvgMs != 120 || *p.MaxMs != 120) || p.Failed != 0 ||
							isOver && isBefore != (p.Checks == 0) {
							t.Fatalf("%s, checked every %d s, step %d of %s is %s", when, s, i, span, short(p))
						}
					}
					if want := hours * 3600 / s; checks < want || checks > want+2 {
						t.Errorf("%s, checked every %d s, %s holds %d checks, want %d", when, s, span, checks, want)
					}
				}
			}
		}
		f.pass(5 * time.Hour)
		steady("after 5 hours", 5)
		points := func() (out []string) {
			for _, p := range read(fails, "7d").Points {
				if at := int(p.At.Sub(t0).Hours()); p.Checks > 0 && at < 5 {
					out = append(out, fmt.Sprintf("%d: %s ms, %t", at, short(p.AvgMs), p.Failed == p.Checks))
				}
			}
			return out
		}
		want := []string{"0: 120 ms, false", "1: null ms, true", "2: 120 ms, false", "3: 120 ms, false", "4: 120 ms, false"}
		if got := points(); !slices.Equal(got, want) {
			t.Errorf("the hours of a monitor that failed are %q, want %q", got, want)
		}

		// Days later the results are gone, and the hours say the same, also the one in which the controller was stopped.
		f.pass(time.Minute)
		checks := f.number(`SELECT count(*) FROM monitors_results WHERE monitor = 4`)
		f.stop()
		f.pass(50 * time.Hour)
		f.begin()
		f.pass(2 * time.Hour)
		if n := f.number(`SELECT count(*) FROM monitors_results WHERE at < ?`, t0.Add(6*time.Hour).Unix()); n != 0 {
			t.Fatalf("%d results of the first hours are left", n)
		}
		if got := points(); !slices.Equal(got, want) {
			t.Errorf("once its results are gone the hours are %q, want %q", got, want)
		}
		if n := f.number(`SELECT sum(checks) FROM monitors_hours WHERE monitor = 4 AND hour < ?`, t0.Add(6*time.Hour).Unix()/hour); n != checks {
			t.Errorf("the hours before the stop hold %d checks, want %d", n, checks)
		}
	})
}

// TestResultSize holds the results of a day to the size that the design of their table was chosen for.
func TestResultSize(t *testing.T) {
	e := newEnv(t)
	size := func() int {
		return e.number(`SELECT (page_count - freelist_count) * page_size FROM pragma_page_count, pragma_freelist_count, pragma_page_size`)
	}
	before := size()
	e.sql(`WITH RECURSIVE i(x) AS (SELECT 0 UNION ALL SELECT x + 1 FROM i WHERE x < 1440 * 200 - 1)
		INSERT INTO monitors_results (at, monitor, code, ms) SELECT ? + x * 60 / 200, x % 200 + 1, 0, 80 + x % 300 FROM i`, t0.Unix())
	if n := e.number(`SELECT count(*) FROM monitors_results`); n != 288000 {
		t.Fatalf("there are %d results", n)
	}
	if grown := size() - before; grown >= 6e6 {
		t.Errorf("a day of 200 monitors takes %d bytes", grown)
	}
}
