package controller_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
)

// websites adds n monitors that place checks, in one change, and answers their ids in the order of a batch.
func (f *fleet) websites(prefix, place string, n int) []string {
	f.Helper()
	in := controller.AddInput{PlaceID: place}
	for i := range n {
		in.Monitors = append(in.Monitors, controller.Added{Name: fmt.Sprintf("%s-%03d", prefix, i), Target: fmt.Sprintf("https://%s%d.example.com", prefix, i)})
	}
	_, ids := f.run("suggestion.add", in)
	out := make([]string, n)
	for i, m := range in.Monitors {
		out[i] = ids[m.Name]
	}
	return out
}

// late is how many seconds after the turn before it a check of monitor id began.
func late(id string, interval int, at time.Time) float64 {
	turn := int64(controller.Turn(id, interval))
	return float64((at.Unix()-turn)%int64(interval)) + float64(at.Nanosecond())/1e9
}

func TestSchedule(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.pass(3 * time.Second) // so that no tick falls on what a person does
		shop := f.add(website("shop"))
		if c := f.checks(shop); len(c) != 1 || !c[0].Equal(f.wall.Now()) {
			t.Errorf("a monitor that was added at %v is checked at %v", f.wall.Now(), c)
		}
		f.run("monitor.pause", controller.PauseInput{IDs: []string{shop}})
		f.pass(5 * time.Minute)
		f.run("monitor.resume", controller.ResumeInput{IDs: []string{shop}})
		if c := f.checks(shop); len(c) != 2 || !c[1].Equal(f.wall.Now()) {
			t.Errorf("a monitor that was resumed at %v is checked at %v", f.wall.Now(), c)
		}
		// A pause that runs out needs nobody. The next tick finds it over.
		f.run("monitor.pause", controller.PauseInput{IDs: []string{shop}, Minutes: 5})
		end, changes := f.wall.Now().Add(5*time.Minute), f.number(`SELECT count(*) FROM core_changes`)
		f.pass(5*time.Minute + 10*time.Second)
		if c := f.checks(shop); len(c) != 3 || c[2].Before(end) || f.number(`SELECT count(*) FROM core_changes`) != changes {
			t.Errorf("a monitor whose pause ends at %v is checked at %v", end, c)
		}
		if h := f.history(shop); !slices.Contains(h, clock(end)+" waiting: ") {
			t.Errorf("after a pause that ended at %v the history is %q", end, h)
		}
		// So does the undo of an edit.
		in := f.details(admin, shop).Definition
		in.Target = "https://shop.example.org"
		v, _ := f.run("monitor.update", controller.UpdateInput{ID: shop, Definition: in})
		f.pass(time.Second)
		n := len(f.checks(shop))
		f.undo(v.ID)
		if c := f.checks(shop); len(c) != n+1 || f.wall.Now().Sub(c[n]) > time.Second {
			t.Errorf("after the undo of an edit at %v the monitor is checked at %v", f.wall.Now(), c[n:])
		}
		f.run("monitor.delete", controller.IDInput{ID: shop})

		ids := f.websites("w", "web-1", 60)
		f.pass(10 * time.Minute)
		before := f.wall.Now()
		f.stop()
		f.pass(25 * time.Second)
		f.begin()
		began := f.wall.Now()
		f.pass(10 * time.Minute)
		ticks := map[int64]int{} // of the last minute, with the checks of each
		for _, id := range ids {
			all := f.checks(id)
			if len(all) < 20 || len(all) > 22 {
				t.Errorf("in 20 minutes and 25 seconds a monitor was checked %d times", len(all))
			}
			for i, at := range all[1:] {
				// A turn waits for the next tick, and then for the 59 checks before it at most.
				if l := late(id, 60, at); l >= 16 && at.Sub(began) > 10*time.Second {
					t.Errorf("a check began %.1f s after its second, at %v", l, at)
				}
				if gap := at.Sub(all[i]); gap < 44*time.Second && i > 0 && at.Before(before) {
					t.Errorf("two checks of one monitor began within %v", gap)
				}
				if f.wall.Now().Sub(at) < time.Minute {
					ticks[(at.Unix()-began.Unix())/10]++
				}
			}
		}
		for tick, n := range ticks {
			if n > 25 {
				t.Errorf("tick %d of 60 checks has %d", tick, n)
			}
		}
		if len(ticks) < 6 {
			t.Errorf("the checks of a minute begin in %d ticks: %v", len(ticks), ticks)
		}
	})
}

// TestFirstCheckAtAFailingHost shows that a monitor which begins to wait is checked at once, also at a host that is left
// alone for a minute because it did not answer.
func TestFirstCheckAtAFailingHost(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.pass(3 * time.Second) // so that no tick falls on what a person does
		ids := []string{f.at("a", "", "web-1"), f.at("b", "", "web-1"), f.at("c", "", "web-1")}
		eof := fmt.Errorf("EOF")
		// breaks lets the next read of the host fail, and no other.
		breaks := func() {
			f.Helper()
			f.fail("web-1", eof)
			f.next(ids[0])
			f.fail("web-1", nil)
		}
		atOnce := func(what, id string) {
			t.Helper()
			if c := f.checks(id); len(c) == 0 || f.wall.Now().Sub(c[len(c)-1]) > time.Second {
				t.Errorf("%s is checked at %v, want now, %v", what, c, f.wall.Now())
			}
			f.pass(time.Second)
			if m := f.details(admin, id).Monitor; m.State != "up" {
				t.Errorf("%s is %s", what, short(m))
			}
		}
		f.pass(time.Minute)
		breaks()
		n := len(f.checks(ids[0]))
		f.pass(20 * time.Second)
		if len(f.checks(ids[0])) != n {
			t.Error("a host that did not answer is asked again within 20 seconds")
		}
		ids = append(ids, f.at("new", "", "web-1"))
		atOnce("a new monitor", ids[3])
		breaks()
		f.run("monitor.pause", controller.PauseInput{IDs: ids[1:2]})
		f.run("monitor.resume", controller.ResumeInput{IDs: ids[1:2]})
		atOnce("a monitor that was resumed", ids[1])

		// Once is enough at a host that goes on like that.
		f.fail("web-1", eof)
		ids = append(ids, f.at("young", "", "web-1"))
		f.pass(55 * time.Second)
		if c := f.checks(ids[4]); len(c) != 1 {
			t.Errorf("at a host that does not answer a new monitor is checked at %v, want once in a minute", c)
		}
		f.fail("web-1", nil)
		f.pass(time.Minute)

		// A pause runs out by itself while the host is left alone.
		f.run("monitor.pause", controller.PauseInput{IDs: ids[2:3], Minutes: 5})
		n, until := len(f.checks(ids[2])), *f.details(admin, ids[2]).Monitor.PausedUntil
		f.pass(until.Add(-40 * time.Second).Sub(f.wall.Now()))
		f.fail("web-1", eof)
		f.pass(6 * time.Second) // since the last check that ended
		if a := <-f.ask(admin, ids[0]); a.err != nil || a.out.Results[0].Problem != "web-1 did not answer" {
			t.Fatalf("a check of a host that does not answer says %s, %v", short(a.out), a.err)
		}
		f.fail("web-1", nil)
		f.pass(until.Add(10 * time.Second).Sub(f.wall.Now()))
		if c := f.checks(ids[2]); len(c) != n+1 || c[n].Before(until) {
			t.Errorf("a monitor whose pause ends at %v is checked at %v", until, c)
		}

		// Nothing runs there for a while, so nobody remembers that the host did not answer.
		breaks()
		f.run("monitor.pause", controller.PauseInput{IDs: ids})
		f.pass(12 * time.Second)
		if p := f.list(admin).Places[0]; p.Problem != "" {
			t.Fatalf("a host with nothing to check is %s", short(p))
		}
		f.run("monitor.resume", controller.ResumeInput{IDs: ids})
		if a := <-f.ask(admin, ids...); a.err != nil || slices.ContainsFunc(a.out.Results, func(r controller.Checked) bool { return r.Problem != "" || r.Monitor.Last == nil }) {
			t.Errorf("after a pause of all monitors a check answers %s, %v", short(a.out), a.err)
		}
		atOnce("a monitor of a host whose monitors all were paused", ids[0])
	})
}

// TestTimeOfACheck shows that each check is dated by its own start, not by that of its batch or by its answer.
func TestTimeOfACheck(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.answers(func(string, check.Check, time.Time) (check.Result, time.Duration) { return passed(), 7 * time.Second })
		began := f.wall.Now()
		ids := f.websites("w", "ctl", 60)
		f.pass(20 * time.Second)
		for i, id := range ids {
			want := began.Add(time.Duration(i) * 100 * time.Millisecond).Truncate(time.Second)
			if got := f.details(admin, id).Monitor.Last; got == nil || !got.At.Equal(want) {
				t.Errorf("check %d began at %s, want %v", i, short(got), want)
			}
		}
	})
}

// overlaps is the most of the batches that were in flight at once.
func overlaps(list []sent) (most int) {
	for _, a := range list {
		n := 0
		for _, b := range list {
			if !b.at.After(a.at) && (b.end.IsZero() || b.end.After(a.at)) {
				n++
			}
		}
		most = max(most, n)
	}
	return most
}

func batchesOf(list []sent, host string, hurried bool) (out []sent) {
	for _, b := range list {
		if b.host == host && b.hurried == hurried {
			out = append(out, b)
		}
	}
	return out
}

func TestBatchesInFlight(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.answers(func(host string, _ check.Check, _ time.Time) (check.Result, time.Duration) {
			if host == "web-1" {
				return passed(), time.Hour
			}
			return passed(), 3 * time.Second
		})
		var ids, waiting []string
		for i := range 4 {
			ids = append(ids, f.websites(fmt.Sprintf("a%d", i), "web-2", 50)...)
			waiting = append(waiting, f.websites(fmt.Sprintf("b%d", i), "web-1", 50)...)
			f.pass(time.Second)
		}
		if n := len(batchesOf(f.batches(), "web-1", false)); n != 3 {
			t.Errorf("a host that does not answer was sent %d batches, want 3", n)
		}
		f.pass(10 * time.Minute)

		// Ten people ask web-2 at once, each for 50 of its 200 monitors.
		type reply struct {
			out controller.CheckOutput
			err error
		}
		replies := make(chan reply, 10)
		asked := f.wall.Now()
		for i := range 10 {
			go func() {
				raw, err := f.env.read(admin, "monitor.check", controller.CheckInput{IDs: slices.Concat(ids, ids)[20*i : 20*i+50]})
				var r reply
				if r.err = err; err == nil {
					r.err = json.Unmarshal(raw, &r.out)
				}
				replies <- r
			}()
		}
		for range 10 {
			r := <-replies
			if r.err != nil || len(r.out.Results) != 50 {
				t.Fatalf("somebody got %d results, %v", len(r.out.Results), r.err)
			}
			for _, m := range r.out.Results {
				if m.Problem != "" || asked.Sub(m.Monitor.Last.At) >= 6*time.Second {
					t.Errorf("a monitor was not checked now: %s", short(m))
				}
			}
		}
		f.pass(2 * time.Minute)

		all := f.batches()
		for _, b := range all {
			if len(b.ids) > 100 {
				t.Errorf("a batch has %d checks", len(b.ids))
			}
		}
		if n := overlaps(batchesOf(all, "web-1", false)); n != 3 {
			t.Errorf("a host that does not answer had %d batches at once, want 3", n)
		}
		hurried := batchesOf(all, "web-2", true)
		if n := overlaps(hurried); n != 1 || len(hurried) < 2 || len(hurried) > 4 {
			t.Errorf("ten people got %d batches, %d of them at once, want one after the other", len(hurried), n)
		}
		for _, b := range hurried {
			if n := overlaps(append(batchesOf(all, "web-2", false), b)); n < 2 {
				t.Error("the schedule stood still while people waited")
			}
		}
		// Every monitor of the other host was checked in time all the while.
		for _, id := range ids {
			c := f.checks(id)
			for i := 2; i < len(c); i++ {
				if l := late(id, 60, c[i]); l > 20 && !slices.ContainsFunc(hurried, func(b sent) bool { return slices.Contains(b.ids, id) && b.at.Equal(c[i]) }) {
					t.Errorf("beside a host that does not answer a check began %.1f s after its second", l)
				}
			}
		}
		for _, id := range waiting {
			if m := f.details(admin, id).Monitor; m.State != "unmeasured" || m.Detail != "web-1 did not answer" {
				t.Fatalf("a monitor of a host that does not answer is %s", short(m))
			}
		}
	})
}

// TestOrderOfABatch shows what goes together: checks that may take long are kept apart, and those of a turn come before
// those that decide.
func TestOrderOfABatch(t *testing.T) {
	inFleet(t, func(f *fleet) {
		var quick, slow []string
		in := controller.AddInput{}
		for i := range 30 {
			in.Monitors = append(in.Monitors, controller.Added{Name: fmt.Sprintf("m%02d", i), Target: "https://example.com"})
		}
		_, ids := f.run("suggestion.add", in)
		for i, m := range in.Monitors {
			d := f.details(admin, ids[m.Name]).Definition
			if d.IntervalSeconds, d.TimeoutSeconds = 30, 10; i%3 == 0 {
				d.TimeoutSeconds = 11
				slow = append(slow, ids[m.Name])
			} else {
				quick = append(quick, ids[m.Name])
			}
			f.run("monitor.update", controller.UpdateInput{ID: ids[m.Name], Definition: d})
		}
		f.pass(time.Minute)
		f.more()
		failing := map[string]bool{}
		for _, id := range quick[:10] {
			failing[id] = true
		}
		f.answers(func(_ string, c check.Check, _ time.Time) (check.Result, time.Duration) {
			if failing[c.ID] {
				return ended(check.ConnectionRefused), time.Millisecond
			}
			return passed(), time.Millisecond
		})
		f.pass(5 * time.Minute)
		failed := map[string]int{}
		mixed := 0
		for _, b := range f.more() {
			sorts := "" // of its checks: t of a turn, d for one that decides
			for _, id := range b.ids {
				if slices.Contains(slow, id) != slices.Contains(slow, b.ids[0]) {
					t.Fatal("a batch holds quick and slow checks")
				}
				if failed[id] == 1 || failed[id] == 2 {
					sorts += "d"
				} else {
					sorts += "t"
				}
				if failing[id] {
					failed[id]++
				}
			}
			if strings.Contains(sorts, "dt") {
				t.Errorf("the checks of a batch are in the order %s", sorts)
			}
			if strings.Contains(sorts, "td") {
				mixed++
			}
		}
		if mixed == 0 {
			t.Error("no batch held checks of both sorts, so this shows nothing")
		}
	})
}

// TestManyHosts has more hosts than there are batches at once, and they take long: each gets its turn before another gets
// its second.
func TestManyHosts(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.stop()
		f.answers(func(string, check.Check, time.Time) (check.Result, time.Duration) { return passed(), 44 * time.Second })
		for i := range 100 {
			f.env.host(fmt.Sprintf("h%02d", i))
			f.fill(fmt.Sprintf("h%02d", i), 1)
		}
		f.begin()
		if n := overlaps(f.batches()); n != 64 {
			t.Errorf("%d batches were sent at once, want 64", n)
		}
		f.pass(55 * time.Second)
		all := f.batches()
		asked := map[string]int{}
		for _, b := range all {
			asked[b.host]++
		}
		if n := overlaps(all); n != 64 || len(asked) != 100 {
			t.Errorf("in 55 seconds %d hosts were asked, %d at once at most", len(asked), n)
		}
		// It takes two rounds of 50 seconds to ask them all, so none waits for longer than that after its turn.
		f.pass(20 * time.Minute)
		last, longest := map[string]time.Time{}, time.Duration(0)
		for _, b := range f.batches() {
			if at, ok := last[b.host]; ok {
				longest = max(longest, b.at.Sub(at))
			}
			last[b.host] = b.at
		}
		for _, at := range last {
			longest = max(longest, f.wall.Now().Sub(at))
		}
		if longest > 160*time.Second {
			t.Errorf("a host waited for %v", longest)
		}

		// Twice as many are more than the controller can ask in time, and results become too old. A host has nothing to do
		// with that, even if it was away some time before.
		f.stop()
		for i := range 100 {
			f.env.host(fmt.Sprintf("i%02d", i))
			f.fill(fmt.Sprintf("i%02d", i), 1)
		}
		f.fail("h00", offline)
		f.begin()
		away := func() bool { return f.number(`SELECT count(*) FROM monitors_places WHERE problem <> 0`) != 0 }
		f.until(away)
		f.fail("h00", nil)
		f.until(func() bool { return !away() })
		f.pass(time.Minute)
		var id string
		if err := f.db.Read().QueryRow(`SELECT id FROM monitors_monitors WHERE place_id = 'h00'`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		n := len(f.history(id))
		f.pass(5 * time.Minute)
		if h := strings.Join(f.history(id)[n:], ", "); !strings.Contains(h, "unmeasured: the controller was not checking") || strings.Contains(h, "offline") {
			t.Errorf("beside too many others a monitor is %s", h)
		}
	})
}
