package controller_test

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
	"github.com/darkraise/darkpanel/internal/netguard"
)

// scripts say how the checks of each monitor end.
type scripts struct {
	mu   sync.Mutex
	left map[string]string // by id
}

// set gives monitor id a script, a letter for each check: p passes, t gets no answer in time, s an answer with the
// status 503, r is refused, b cannot be taken because the host is busy and i because it may not send pings. The last
// letter goes on, and without a script every check passes.
func (s *scripts) set(id, script string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.left[id] = script
}

func (s *scripts) next(id string) (letter string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if letter = s.left[id]; len(letter) > 1 {
		letter, s.left[id] = letter[:1], letter[1:]
	}
	return letter
}

// plays lets the checks end as the scripts say.
func (f *fleet) plays() *scripts {
	s := &scripts{left: map[string]string{}}
	f.answers(func(_ string, c check.Check, _ time.Time) (check.Result, time.Duration) {
		switch s.next(c.ID) {
		case "t":
			return ended(check.Timeout), time.Duration(c.TimeoutSeconds) * time.Second
		case "s":
			r := ended(check.WrongStatus)
			r.Status = 503
			return r, 50 * time.Millisecond
		case "r":
			return ended(check.ConnectionRefused), time.Millisecond
		case "b":
			return ended(check.PlaceBusy), 0
		case "i":
			return ended(check.CannotPing), 0
		}
		return passed(), 120 * time.Millisecond
	})
	return s
}

func TestStates(t *testing.T) {
	inFleet(t, func(f *fleet) {
		script := f.plays()
		f.pass(3 * time.Second)
		shop := f.add(website("shop"))
		f.pass(time.Second)
		script.set(shop, "ptttttppp")
		run := func() string { return short(f.details(admin, shop).Monitor.Run) }
		up := f.nth(shop, 2) // the first passed when it was added
		f.wantState(shop, "up since 14:00:04: ")
		first := f.nth(shop, 3)
		if got := run(); got != `{"failed":true,"count":1,"needs":3}` {
			t.Errorf("after one failed check the run is %s", got)
		}
		f.wantState(shop, "up since 14:00:04: ")
		second := f.nth(shop, 4)
		if got := run(); got != `{"failed":true,"count":2,"needs":3}` {
			t.Errorf("after two failed checks the run is %s", got)
		}
		third := f.nth(shop, 5)
		f.wantState(shop, "down since "+clock(first)+": no answer within 10 s")
		if first.Sub(up) != time.Minute || second.Sub(first) != 20*time.Second || third.Sub(second) != 20*time.Second {
			t.Errorf("the checks began at %v, %v, %v and %v", up, first, second, third)
		}
		if got := run(); got != "null" {
			t.Errorf("once it is down the run is %s", got)
		}
		// Down, it is checked at its turns, and further failures are no news.
		fifth := f.nth(shop, 7)
		if gap := fifth.Sub(f.nth(shop, 6)); gap != time.Minute {
			t.Errorf("a monitor that is down is checked again after %v", gap)
		}
		passes := f.nth(shop, 8)
		if got := run(); got != `{"failed":false,"count":1,"needs":2}` {
			t.Errorf("after one passed check the run is %s", got)
		}
		f.wantState(shop, "down since "+clock(first)+": no answer within 10 s")
		if again := f.nth(shop, 9); again.Sub(passes) != 20*time.Second {
			t.Errorf("after the first passed check the next one begins %v later", again.Sub(passes))
		}
		f.wantState(shop, "up since "+clock(passes)+": ")
		f.wantHistory(shop, "14:00:03 waiting: ", "14:00:04 up: ", clock(first)+" down: no answer within 10 s", clock(passes)+" up: ")
		if m := f.details(admin, shop).Monitor; m.Run != nil || !m.Last.Passed || m.Last.Ms != 120 || m.Last.Status != 200 {
			t.Errorf("once it is up again the monitor is %s", short(m))
		}
	})
}

// TestCounts shows other counts, and that only checks in a row count.
func TestCounts(t *testing.T) {
	inFleet(t, func(f *fleet) {
		script := f.plays()
		f.pass(5*time.Minute + 500*time.Millisecond) // the time after a start in which nothing goes down; no tick falls on what follows
		type player struct {
			id string
			n  int // of the checks before its script
		}
		add := func(name string, down, up int, then string) player {
			d := website(name)
			d.DownAfter, d.UpAfter = down, up
			id := f.add(d)
			f.pass(5 * time.Second)
			script.set(id, then)
			return player{id, len(f.checks(id))}
		}
		quick, patient := add("quick", 1, 1, "ssspssp"), add("patient", 10, 5, strings.Repeat("r", 10)+"pppprpppppp")
		flaky, silent := add("flaky", 3, 2, "srpttpsrpp"), add("silent", 3, 2, "p")
		f.pass(time.Hour)
		at := func(p player, n int) string { return clock(f.nth(p.id, p.n+n)) }
		want := func(p player, changes ...string) {
			t.Helper()
			f.wantHistory(p.id, append(f.history(p.id)[:2], changes...)...) // after the two of its addition
		}
		want(quick, at(quick, 1)+" down: the server answered 503", at(quick, 4)+" up: ", at(quick, 5)+" down: the server answered 503", at(quick, 7)+" up: ")
		// One that fails between the passed checks starts their count over.
		want(patient, at(patient, 1)+" down: the connection was refused", at(patient, 16)+" up: ")
		want(flaky)
		want(silent)
	})
}

// TestFirstCheckFails shows a monitor that never passed.
func TestFirstCheckFails(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.pass(5 * time.Minute) // the time after a start in which nothing goes down
		f.answers(func(string, check.Check, time.Time) (check.Result, time.Duration) {
			r := ended(check.BadCertificate)
			r.Faults = []string{check.WrongName, check.UnknownAuthority}
			return r, time.Millisecond
		})
		id := f.add(website("shop"))
		f.pass(time.Second)
		f.wantState(id, "waiting since 14:05:00: the certificate is for another name")
		f.nth(id, 3)
		f.wantState(id, "down since 14:05:01: the certificate is for another name")
	})
}

// TestNothingFallsAfterAStart shows that failures count in the two minutes after a start, but make nothing go down: the
// controller's own network may not be back yet.
func TestNothingFallsAfterAStart(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.plays()
		shop := f.add(website("shop"))
		f.pass(10 * time.Minute)
		f.stop()
		f.pass(20 * time.Second)
		f.answers(func(string, check.Check, time.Time) (check.Result, time.Duration) {
			return ended(check.Unreachable), time.Millisecond
		})
		n := len(f.checks(shop))
		f.begin()
		began := f.wall.Now()
		first := f.nth(shop, n+1)
		f.pass(began.Add(119 * time.Second).Sub(f.wall.Now()))
		if m := f.details(admin, shop).Monitor; m.State != "up" || m.Run == nil || m.Run.Count != 3 {
			t.Errorf("119 s after a start the monitor is %s", short(m))
		}
		f.pass(2 * time.Second)
		f.wantState(shop, "down since "+clock(first)+": the address cannot be reached")
	})
}

func TestPlaceProblems(t *testing.T) {
	version(t, "1.4.0")
	says := func(text string) func(check.RunOutput) json.RawMessage {
		return func(check.RunOutput) json.RawMessage { return json.RawMessage(text) }
	}
	for _, tt := range []struct {
		name    string
		cause   func(f *fleet)
		cure    func(f *fleet)
		problem string
		detail  string
		back    time.Duration // from the cure to the next check
	}{
		{"offline", func(f *fleet) { f.fail("web-1", offline) }, nil, "place_offline", "web-1 is offline", 10 * time.Second},
		{"revoked", func(f *fleet) {
			f.fail("web-1", offline)
			f.sql(`UPDATE core_hosts SET state = 'revoked' WHERE id = 'web-1'`)
		},
			func(f *fleet) { f.sql(`UPDATE core_hosts SET state = 'enrolled' WHERE id = 'web-1'`) }, "place_revoked", "web-1 was revoked", 10 * time.Second},
		{"module off", func(f *fleet) {
			f.fail("web-1", unavailable)
			f.sql(`UPDATE core_module_state SET enabled = 0 WHERE host_id = 'web-1'`)
		},
			func(f *fleet) { f.sql(`UPDATE core_module_state SET enabled = 1 WHERE host_id = 'web-1'`) }, "module_off", "the monitors module is off on web-1", 10 * time.Second},
		{"an agent that does not know the module", func(f *fleet) {
			f.fail("web-1", unavailable)
			f.sql(`UPDATE core_hosts SET agent_version = '1.3.9' WHERE id = 'web-1'`)
		},
			func(f *fleet) { f.sql(`UPDATE core_hosts SET agent_version = '1.4.0' WHERE id = 'web-1'`) }, "agent_old", "the agent of web-1 is too old to check", 10 * time.Second},
		{"an agent outside the window", func(f *fleet) {
			f.fail("web-1", unsupported)
			f.sql(`UPDATE core_hosts SET agent_version = '2.0.0' WHERE id = 'web-1'`)
		},
			func(f *fleet) { f.sql(`UPDATE core_hosts SET agent_version = '1.4.0' WHERE id = 'web-1'`) }, "agent_new", "the agent of web-1 is newer than the controller", 10 * time.Second},
		{"an agent of the same version that refuses", func(f *fleet) {
			f.fail("web-1", unavailable)
			f.sql(`UPDATE core_hosts SET agent_version = '1.4.0' WHERE id = 'web-1'`)
		}, nil,
			"place_failed", "web-1 did not answer", 70 * time.Second},
		{"an error of any other kind", func(f *fleet) { f.fail("web-1", fmt.Errorf("EOF")) }, nil, "place_failed", "web-1 did not answer", 70 * time.Second},
		{"an answer that is none", func(f *fleet) { f.garbles("web-1", says(`[1, 2`)) }, func(f *fleet) { f.garbles("web-1", nil) }, "place_failed", "web-1 did not answer", 70 * time.Second},
		{"an answer without results", func(f *fleet) { f.garbles("web-1", says(`{"results": null}`)) }, func(f *fleet) { f.garbles("web-1", nil) }, "place_failed", "web-1 did not answer", 70 * time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inFleet(t, func(f *fleet) {
				d := website("away")
				d.PlaceID = "web-1"
				away, near := f.add(d), f.add(website("near"))
				late := f.add(controller.Definition{Name: "late", Kind: "tcp", Target: "db.lan:5432", PlaceID: "web-1"})
				f.run("monitor.pause", controller.PauseInput{IDs: []string{late}})
				script, dead := f.plays(), f.at("dead", "", "web-1")
				script.set(dead, "s")
				f.pass(10 * time.Minute)
				if got := f.heard(); len(got) != 1 || !strings.HasPrefix(got[0], "firing critical - | dead is down | ") {
					t.Errorf("before that the messages are %q", got)
				}
				tt.cause(f)
				begin := f.wall.Now()
				last := f.checks(away)[len(f.checks(away))-1]
				f.pass(2 * time.Minute)
				list := f.list(admin)
				if m := list.Monitors[0]; m.Name != "away" || m.State != "up" || m.Last == nil {
					t.Errorf("after 2 minutes the monitor is %s", short(m))
				}
				place := list.Places[slices.IndexFunc(list.Places, func(p controller.Place) bool { return p.ID == "web-1" })]
				if place.Problem != tt.problem || place.Detail != tt.detail || place.Since == nil || place.Since.Before(begin.Truncate(time.Second)) ||
					place.Since.Sub(begin) > 70*time.Second || place.Unmeasured != 0 {
					t.Errorf("its host is %s", short(place))
				}
				if p := f.list(admin).Places[0]; p.Problem != "" {
					t.Errorf("the other host is %s", short(p))
				}

				f.pass(2 * time.Minute)
				lapsed := clock(last.Add(3 * time.Minute))
				f.wantState(away, "unmeasured since "+lapsed+": "+tt.detail)
				f.wantState(near, "up since 14:00:01: ")
				f.run("monitor.resume", controller.ResumeInput{IDs: []string{late}})
				f.pass(time.Second)
				if m := f.details(admin, late).Monitor; m.State != "waiting" || m.Detail != tt.detail+": the first check runs when it is back" {
					t.Errorf("a monitor that begins to wait is %s", short(m))
				}
				f.pass(5 * time.Minute)
				f.wantHistory(away, "14:00:00 waiting: ", "14:00:01 up: ", lapsed+" unmeasured: "+strings.Replace(tt.detail, "web-1", "the host it is checked from", 1))
				f.wantAlerts("while nothing is measured", "firing critical - (1): dead is down | The server answered 503")

				cured := f.wall.Now()
				f.fail("web-1", nil)
				if tt.cure != nil {
					tt.cure(f)
				}
				f.pass(tt.back + time.Second)
				if m := f.details(admin, away).Monitor; m.State != "up" || m.Last.At.Before(cured.Truncate(time.Second)) || m.Detail != "" {
					t.Errorf("%v after its host was back the monitor is %s", tt.back, short(m))
				}
				if p := f.list(admin).Places[1]; p.Problem != "" || p.Since != nil {
					t.Errorf("once it answers again the host is %s", short(p))
				}
				// What was down before goes on without a second message, and ends with one.
				if s := f.state(dead); !strings.HasPrefix(s, "down since ") {
					t.Errorf("a monitor that was down before is %s", s)
				}
				f.wantHeard("meanwhile")
				script.set(dead, "p")
				f.pass(2 * time.Minute)
				if got := f.heard(); len(got) != 1 || !strings.HasPrefix(got[0], "resolved critical - | dead is up again | ") {
					t.Errorf("once that one passes the messages are %q", got)
				}
			})
		})
	}
}

// TestNoResult shows what a monitor says whose checks run without telling anything about its target, and how often a
// host that is unable is asked again.
func TestNoResult(t *testing.T) {
	inFleet(t, func(f *fleet) {
		script := f.plays()
		busy, unable := f.add(website("busy")), f.add(website("unable"))
		f.pass(5 * time.Minute)
		script.set(busy, "b")
		script.set(unable, "i")
		n, k := len(f.checks(busy)), len(f.checks(unable))
		lastBusy, lastUnable := f.checks(busy)[n-1], f.checks(unable)[k-1]
		f.pass(10 * time.Minute)
		f.wantState(busy, "unmeasured since "+clock(lastBusy.Add(3*time.Minute))+": ctl was too busy for the check, or its clock jumped")
		f.wantState(unable, "unmeasured since "+clock(lastUnable.Add(3*time.Minute))+": ctl may not send pings")
		if c := f.checks(busy); len(c)-n < 50 || c[n+1].Sub(c[n]).Round(time.Second) != 10*time.Second {
			t.Errorf("a check that found no room was repeated %d times in 10 minutes", len(c)-n)
		}
		if c := f.checks(unable); len(c)-k > 11 || c[k+1].Sub(c[k]).Round(time.Second) != time.Minute {
			t.Errorf("a check that its host is unable to take was repeated %d times in 10 minutes", len(c)-k)
		}
		if p := f.list(admin).Places[0]; p.Problem != "" || p.Unmeasured != 2 {
			t.Errorf("the host is %s", short(p))
		}

		// What keeps the results away can change: the reason follows, the history keeps the first one.
		script.set(busy, "i")
		f.pass(time.Minute)
		f.wantState(busy, "unmeasured since "+clock(lastBusy.Add(3*time.Minute))+": ctl may not send pings")
		f.fail("ctl", offline)
		f.pass(time.Minute)
		f.wantState(busy, "unmeasured since "+clock(lastBusy.Add(3*time.Minute))+": ctl is offline")
		f.wantHistory(busy, "14:00:00 waiting: ", "14:00:01 up: ",
			clock(lastBusy.Add(3*time.Minute))+" unmeasured: the host it is checked from was too busy for the check, or its clock jumped")

		// The verdict from before the gap goes on: one passed check confirms it, and one that fails starts a row.
		f.fail("ctl", nil)
		script.set(busy, "p")
		script.set(unable, "rrr")
		f.pass(2 * time.Minute)
		if h := f.history(busy); len(h) != 4 || !strings.HasSuffix(h[3], " up: ") {
			t.Errorf("after the gap the history is %q", h)
		}
		if h := f.history(unable); len(h) != 4 || !strings.HasSuffix(h[3], " down: the connection was refused") {
			t.Errorf("after the gap the history is %q", h)
		}
	})
}

// TestFirstCheckBringsNothing shows a new monitor whose host is unable.
func TestFirstCheckBringsNothing(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.answers(func(string, check.Check, time.Time) (check.Result, time.Duration) {
			return ended(check.NoTrustStore), 0
		})
		id := f.add(website("shop"))
		f.pass(time.Second)
		f.wantState(id, "waiting since 14:00:00: ctl has no list of trusted authorities")
		f.pass(5 * time.Minute)
		f.wantState(id, "unmeasured since 14:03:00: ctl has no list of trusted authorities")
		if n := len(f.checks(id)); n != 6 {
			t.Errorf("in 5 minutes it was checked %d times, want once a minute", n)
		}
	})
}

// TestAddressThatCounts shows which address of a target is kept: that of the last passed check, because a router whose
// line is down can answer for any other; until there is one, the last one tried.
func TestAddressThatCounts(t *testing.T) {
	inFleet(t, func(f *fleet) {
		from := func(r check.Result, address, network string) {
			r.Address, r.Network = address, network
			f.answers(func(string, check.Check, time.Time) (check.Result, time.Duration) { return r, time.Millisecond })
		}
		from(ended(check.Timeout), "192.0.2.1", "public")
		id := f.add(website("shop"))
		for _, step := range []struct {
			result           check.Result
			address, network string
			kept             string
		}{
			{ended(check.Timeout), "192.0.2.2", "public", "192.0.2.2 public"},
			{ended(check.DNSFailed), "", "", "192.0.2.2 public"},
			{passed(), "192.0.2.3", "nearby", "192.0.2.3 nearby"},
			{ended(check.WrongStatus), "10.0.0.1", "private", "192.0.2.3 nearby"},
			{passed(), "10.0.0.1", "private", "10.0.0.1 private"},
		} {
			from(step.result, step.address, step.network)
			f.nth(id, len(f.checks(id))+1)
			var kept string
			if err := f.db.Read().QueryRow(`SELECT address || ' ' || network FROM monitors_state`).Scan(&kept); err != nil || kept != step.kept {
				t.Errorf("after a check of %s that ended %s the address is %s, %v; want %s", step.address, step.result.Outcome, kept, err, step.kept)
			}
		}
	})
}

// TestDownOverAGap shows that an outage goes on after a gap: one failed check confirms it, a single passed one does not
// end it.
func TestDownOverAGap(t *testing.T) {
	inFleet(t, func(f *fleet) {
		script := f.plays()
		f.pass(5 * time.Minute)
		down, back := f.add(website("down")), f.add(website("back"))
		f.pass(time.Second)
		script.set(down, "r")
		script.set(back, "r")
		f.pass(5 * time.Minute)
		f.fail("ctl", offline)
		f.pass(10 * time.Minute)
		for _, id := range []string{down, back} {
			if s := f.state(id); !strings.HasPrefix(s, "unmeasured since ") {
				t.Fatalf("while its host is offline the monitor is %s", s)
			}
		}
		gap := len(f.history(down))
		script.set(back, "prpp")
		f.fail("ctl", nil)
		n, k := len(f.checks(down)), len(f.checks(back))
		first := f.nth(down, n+1)
		f.wantState(down, "down since "+clock(first)+": the connection was refused")
		f.nth(back, k+1)
		if m := f.details(admin, back).Monitor; m.State != "unmeasured" || short(m.Run) != `{"failed":false,"count":1,"needs":2}` {
			t.Errorf("after one passed check the monitor is %s", short(m))
		}
		again := f.nth(back, k+2)
		f.wantState(back, "down since "+clock(again)+": the connection was refused")
		passes := f.nth(back, k+3)
		f.nth(back, k+4)
		f.wantState(back, "up since "+clock(passes)+": ")
		if n := len(f.history(down)); n != gap+1 {
			t.Errorf("the gap left %d changes, want one more than before", n-gap)
		}
	})
}

// every gives monitor id another interval and answers the change.
func (f *fleet) every(id string, seconds int) string {
	f.Helper()
	d := f.details(admin, id).Definition
	d.IntervalSeconds = seconds
	v, _ := f.run("monitor.update", controller.UpdateInput{ID: id, Definition: d})
	return v.ID
}

// TestNewInterval shows that another interval says nothing about the checks before it: the state goes on, and what is
// checked more often now has two minutes from the edit on, as after any turn.
func TestNewInterval(t *testing.T) {
	inFleet(t, func(f *fleet) {
		id := f.hourly("shop")[0]
		f.pass(5 * time.Minute)
		state, history, n := f.state(id), f.history(id), len(f.checks(id))
		if !strings.HasPrefix(state, "down since ") {
			t.Fatalf("the monitor is %s", state)
		}
		same := func(when string) {
			t.Helper()
			f.wantState(id, state)
			if h := f.history(id); !slices.Equal(h, history) {
				t.Errorf("%s the history is %q, which was %q", when, h, history)
			}
		}
		// lapse is when the last result is too old for a monitor that is checked each minute from now on.
		lapse := func() time.Time {
			due := f.details(admin, id).Monitor.Last.At.Add(time.Minute)
			if now := f.wall.Now().Truncate(time.Second); now.After(due) {
				due = now
			}
			return due.Add(2 * time.Minute)
		}
		f.every(id, 60)
		if c := f.checks(id); len(c) != n+1 || !c[n].Equal(f.wall.Now()) {
			t.Errorf("a monitor that is to be checked each minute from %v on is checked at %v", f.wall.Now(), c[n:])
		}
		same("after a shorter interval")
		f.pass(10 * time.Minute)
		same("10 minutes after a shorter interval")
		longer := f.every(id, 3600)
		f.pass(10 * time.Minute)
		same("10 minutes after a longer interval")
		f.undo(longer)
		same("after the undo of a longer interval")
		f.pass(10 * time.Minute)
		same("10 minutes after the undo of a longer interval")

		// away has the host go away when a check is due, and wants the monitor to be not measured from lapsed on.
		away := func(when string, lapsed time.Time) {
			t.Helper()
			f.pass(lapsed.Sub(f.wall.Now()))
			same("until " + when)
			f.pass(11 * time.Second)
			f.wantState(id, "unmeasured since "+clock(lapsed)+": ctl is offline")
			f.fail("ctl", nil)
			f.pass(time.Minute)
			state, history = f.state(id), f.history(id)
		}
		f.every(id, 3600)
		f.pass(10 * time.Minute)
		f.fail("ctl", offline)
		f.pass(15 * time.Second)
		f.every(id, 60)
		away("two minutes after a shorter interval", lapse())
		// Another name does not let the last result count for longer.
		f.next(id)
		f.pass(time.Second)
		f.fail("ctl", offline)
		last := f.details(admin, id).Monitor.Last.At
		f.pass(2 * time.Minute)
		d := f.details(admin, id).Definition
		d.Name = "store"
		f.run("monitor.update", controller.UpdateInput{ID: id, Definition: d})
		away("three minutes after the last check of a monitor with another name", last.Add(3*time.Minute))

		// While nobody checks, whoever looks sees the same.
		f.every(id, 3600)
		f.pass(10 * time.Minute)
		f.stop()
		f.every(id, 60)
		lapsed := lapse()
		f.pass(lapsed.Sub(f.wall.Now()))
		same("until two minutes after a shorter interval")
		f.pass(time.Second)
		silent := "unmeasured since " + clock(lapsed) + ": the controller was not checking"
		f.wantState(id, silent)
		f.pass(5 * time.Minute)
		f.every(id, 3600)
		f.wantState(id, silent)
		f.begin()
		f.pass(3 * time.Minute)
		if h := f.history(id); h[len(h)-2] != clock(lapsed)+" unmeasured: the controller was not checking" || !strings.HasSuffix(h[len(h)-1], " down: the connection was refused") {
			t.Errorf("once the checks run again the history is %q", h)
		}

		// One that still waits for its first check waits from its beginning on.
		f.fail("web-1", offline)
		young := f.at("young", "", "web-1")
		began := f.wall.Now()
		f.pass(time.Minute)
		f.every(young, 600)
		f.pass(11 * time.Minute)
		if s := f.state(young); !strings.HasPrefix(s, "waiting since ") {
			t.Errorf("12 minutes after its creation the monitor is %s", s)
		}
		f.pass(11 * time.Second)
		f.wantState(young, "unmeasured since "+clock(began.Add(12*time.Minute))+": web-1 is offline")
	})
}

// TestHostIsBack shows that somebody notices when a host can check again, however seldom its monitors are checked.
func TestHostIsBack(t *testing.T) {
	inFleet(t, func(f *fleet) {
		ids := f.hourly("shop", "blog")
		problem := func() string { return f.list(admin).Places[0].Problem }
		f.every(ids[0], 60)
		f.pass(time.Minute)
		f.fail("ctl", offline)
		f.pass(5 * time.Minute)
		if s := f.state(ids[0]); !strings.HasSuffix(s, ": ctl is offline") {
			t.Fatalf("while its host is offline the monitor is %s", s)
		}
		f.every(ids[0], 3600)
		f.pass(time.Minute)
		f.fail("ctl", nil)
		f.pass(11 * time.Second)
		if s := f.state(ids[0]); !strings.HasPrefix(s, "down since ") || problem() != "" {
			t.Errorf("once its host is back the monitor is %s, and the host has the problem %q", s, problem())
		}

		// Somebody asks for a check while the host is away, and no turn comes for a while.
		f.pass(time.Minute)
		f.fail("ctl", offline)
		if a := <-f.ask(admin, ids[1]); a.err != nil || a.out.Results[0].Problem != "ctl is offline" || problem() != "place_offline" {
			t.Fatalf("while its host is offline a check answers %s, %v", short(a.out), a.err)
		}
		f.pass(time.Minute)
		f.fail("ctl", nil)
		f.pass(11 * time.Second)
		if problem() != "" {
			t.Errorf("once it is back the host has the problem %q", problem())
		}
	})
}

// TestReasonOfAGap has a host go away until just before a result becomes too old. When that happens the next check is on
// its way, and the host has answered about another monitor. It was the host that kept the result away, not the controller.
func TestReasonOfAGap(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.at("quick", "", "web-1")
		d := website("slow")
		d.PlaceID, d.TimeoutSeconds = "web-1", 30
		slow := f.add(d)
		f.answers(func(_ string, c check.Check, _ time.Time) (check.Result, time.Duration) {
			if c.ID == slow {
				return passed(), 25 * time.Second
			}
			return passed(), time.Millisecond
		})
		f.pass(5 * time.Minute)
		last := f.nth(slow, len(f.checks(slow))+1)
		f.fail("web-1", offline)
		f.pass(last.Add(165 * time.Second).Sub(f.wall.Now()))
		f.fail("web-1", nil)
		f.pass(last.Add(192 * time.Second).Sub(f.wall.Now()))
		if p := f.list(admin).Places[0]; p.Problem != "" {
			t.Errorf("once it has answered the host is %s", short(p))
		}
		lapsed := clock(last.Add(3 * time.Minute))
		f.wantState(slow, "unmeasured since "+lapsed+": web-1 is offline")
		f.pass(time.Minute)
		if h := f.history(slow); len(h) != 4 || h[2] != lapsed+" unmeasured: the host it is checked from is offline" || !strings.HasSuffix(h[3], " up: ") {
			t.Errorf("after the gap the history is %q", h)
		}
	})
}

// TestPlaceIsDeleted shows that monitors whose host goes stay, without results.
func TestPlaceIsDeleted(t *testing.T) {
	inFleet(t, func(f *fleet) {
		up, young := f.at("up", "", "web-2"), f.at("young", "", "web-2")
		f.pass(5 * time.Minute)
		f.fail("web-2", offline)
		f.sql(`UPDATE core_hosts SET state = 'revoked' WHERE id = 'web-2'`)
		f.pass(5 * time.Minute)
		if s := f.state(up); !strings.HasSuffix(s, ": web-2 was revoked") {
			t.Errorf("once its host was revoked the monitor is %s", s)
		}
		f.run("monitor.pause", controller.PauseInput{IDs: []string{young}})
		f.sql(`DELETE FROM core_hosts WHERE id = 'web-2'`)
		f.pass(10 * time.Second)
		if s := f.state(up); !strings.HasSuffix(s, ": the host it was checked from was deleted") {
			t.Errorf("once its host was deleted the monitor is %s", s)
		}
		f.run("monitor.resume", controller.ResumeInput{IDs: []string{young}})
		resumed := clock(f.wall.Now().Add(3 * time.Minute))
		f.pass(5 * time.Minute)
		f.wantState(young, "unmeasured since "+resumed+": the host it was checked from was deleted")
		if n := f.number(`SELECT count(*) FROM monitors_places WHERE host_id = 'web-2'`); n != 0 {
			t.Errorf("%d rows are left of the host", n)
		}
		d := f.details(admin, up).Definition
		d.PlaceID = "web-1"
		f.run("monitor.update", controller.UpdateInput{ID: up, Definition: d})
		f.pass(time.Second)
		if m := f.details(admin, up).Monitor; m.State != "up" {
			t.Errorf("checked from another host the monitor is %s", short(m))
		}
	})
}

// TestIdleHost shows that a problem is forgotten once a host has nothing to check, so that nobody reads an old one.
func TestIdleHost(t *testing.T) {
	inFleet(t, func(f *fleet) {
		id := f.at("shop", "", "web-1")
		f.fail("web-1", offline)
		f.pass(2 * time.Minute)
		if p := f.list(admin).Places[0]; p.Problem != "place_offline" {
			t.Fatalf("the host is %s", short(p))
		}
		f.run("monitor.pause", controller.PauseInput{IDs: []string{id}})
		f.pass(10 * time.Second)
		if p := f.list(admin).Places[0]; p.Problem != "" || p.Since != nil {
			t.Errorf("a host with nothing to check is %s", short(p))
		}
	})
}

func TestStaleResult(t *testing.T) {
	inFleet(t, func(f *fleet) {
		f.pass(5 * time.Minute)
		slow := func(r check.Result) func(string, check.Check, time.Time) (check.Result, time.Duration) {
			return func(string, check.Check, time.Time) (check.Result, time.Duration) { return r, 8 * time.Second }
		}
		f.answers(slow(ended(check.ConnectionRefused)))
		results := func() int { return f.number(`SELECT count(*) FROM monitors_results`) }

		// An edit of what is checked, while a check of the old address is on its way.
		shop := f.add(website("shop"))
		f.pass(3 * time.Second)
		f.answers(slow(passed()))
		in := f.details(admin, shop).Definition
		in.Target = "https://shop.example.org"
		f.run("monitor.update", controller.UpdateInput{ID: shop, Definition: in})
		if c := f.checks(shop); len(c) != 2 || !c[1].Equal(f.wall.Now()) {
			t.Errorf("the new address is checked at %v, want now", c)
		}
		f.pass(6 * time.Second) // the first answer came
		if m := f.details(admin, shop).Monitor; m.State != "waiting" || m.Last != nil || m.Run != nil || results() != 0 {
			t.Errorf("after a result of the old address the monitor is %s", short(m))
		}
		f.pass(3 * time.Second)
		if m := f.details(admin, shop).Monitor; m.State != "up" || results() != 1 || len(f.checks(shop)) != 2 {
			t.Errorf("after a result of the new address and %d checks the monitor is %s", len(f.checks(shop)), short(m))
		}
		// The answer to the old check does not make the new one due again.
		f.answers(func(string, check.Check, time.Time) (check.Result, time.Duration) { return passed(), 40 * time.Second })
		for _, target := range []string{"https://a.example.com", "https://b.example.com"} {
			in.Target = target
			f.run("monitor.update", controller.UpdateInput{ID: shop, Definition: in})
			f.pass(15 * time.Second)
		}
		n := len(f.checks(shop))
		f.pass(24 * time.Second) // the old one ends after 10 seconds and the new one after 25
		if len(f.checks(shop)) != n {
			t.Errorf("while a check was on its way %d more were sent", len(f.checks(shop))-n)
		}
		f.pass(time.Minute)
		f.answers(slow(passed()))

		// An edit of something else does not lose the result.
		in.Name = "store"
		f.pass(time.Minute)
		f.next(shop)
		had := results()
		f.run("monitor.update", controller.UpdateInput{ID: shop, Definition: in})
		f.pass(9 * time.Second)
		if results() != had+1 {
			t.Errorf("a check during which the name changed left %d results", results()-had)
		}

		// A pause, and one that is over before the answer comes.
		f.answers(slow(ended(check.ConnectionRefused)))
		paused, brief := f.add(website("paused")), f.add(website("brief"))
		had = results()
		f.run("monitor.pause", controller.PauseInput{IDs: []string{paused, brief}})
		f.pass(3 * time.Second)
		f.answers(slow(passed()))
		f.run("monitor.resume", controller.ResumeInput{IDs: []string{brief}})
		f.pass(6 * time.Second)
		if m := f.details(admin, paused).Monitor; m.State != "paused" || m.Last != nil || m.Run != nil || results() != had {
			t.Errorf("after a result that came during its pause the monitor is %s", short(m))
		}
		if m := f.details(admin, brief).Monitor; m.State != "waiting" || m.Last != nil || m.Run != nil {
			t.Errorf("after a result from before its pause the monitor is %s", short(m))
		}
		f.pass(3 * time.Second)
		if s := f.state(brief); !strings.HasPrefix(s, "up since ") {
			t.Errorf("after a check of its own the resumed monitor is %s", s)
		}

		// A deletion.
		gone := f.add(website("gone"))
		f.run("monitor.delete", controller.IDInput{ID: gone})
		f.pass(9 * time.Second)
		if n := f.number(`SELECT count(*) FROM monitors_results WHERE monitor NOT IN (SELECT n FROM monitors_monitors)`); n != 0 {
			t.Errorf("%d results of a deleted monitor are stored", n)
		}

		// Pauses that are asked for at the moment when the last failed check comes in: whichever is first, none leaves an
		// alert behind.
		f.answers(slow(ended(check.WrongStatus)))
		var falling []string
		for i := range 12 {
			d := website(fmt.Sprintf("falling-%d", i))
			d.DownAfter = 1
			falling = append(falling, f.add(d))
			time.Sleep(8 * time.Second)
			f.run("monitor.pause", controller.PauseInput{IDs: falling[i:]})
		}
		f.pass(time.Minute)
		for _, id := range falling {
			if s := f.state(id); !strings.HasPrefix(s, "paused since ") {
				t.Errorf("a monitor that was paused in the middle of a pass is %s", s)
			}
		}
		if n := f.number(`SELECT count(*) FROM monitors_alerts JOIN monitors_monitors ON n = monitor WHERE paused_at IS NOT NULL`); n != 0 {
			t.Errorf("%d alerts of paused monitors are left", n)
		}

		// The deletion of the host that has it checked. A host that answers for a monitor it has no more changes nothing.
		homeless := f.at("homeless", "", "web-2")
		f.pass(time.Second)
		f.sql(`DELETE FROM core_hosts WHERE id = 'web-2'`)
		f.pass(9 * time.Second)
		if m := f.details(admin, homeless).Monitor; m.State != "waiting" || m.Last != nil {
			t.Errorf("after an answer of the host it was checked from the monitor is %s", short(m))
		}
	})
}

// TestRestart stops the controller for a time that leaves no trace, and for one that does.
func TestRestart(t *testing.T) {
	inFleet(t, func(f *fleet) {
		up, down := f.add(website("up")), f.add(website("down"))
		f.answers(func(_ string, c check.Check, _ time.Time) (check.Result, time.Duration) {
			if c.ID == down {
				return ended(check.ConnectionRefused), time.Millisecond
			}
			return passed(), time.Millisecond
		})
		f.pass(10 * time.Minute)
		before := append(f.history(up), f.history(down)...)
		if got := f.heard(); len(got) != 1 {
			t.Errorf("before a stop the messages are %q", got)
		}
		f.stop()
		f.pass(30 * time.Second)
		f.fail("ctl", offline) // until its agent is back
		f.begin()
		f.pass(40 * time.Second)
		f.fail("ctl", nil)
		f.pass(5 * time.Minute)
		if after := append(f.history(up), f.history(down)...); !slices.Equal(after, before) {
			t.Errorf("a stop of 30 seconds left the history\n%q\nwhich was\n%q", after, before)
		}

		// What was changed meanwhile begins at once, and the checks from before the change say nothing about it.
		f.stop()
		f.pass(10 * time.Minute)
		d := f.details(admin, up).Definition
		d.Target = "https://up.example.org"
		f.run("monitor.update", controller.UpdateInput{ID: up, Definition: d})
		n := len(f.checks(up))
		f.begin()
		if m, c := f.details(admin, up).Monitor, f.checks(up); len(c) != n+1 || m.State != "waiting" || m.Last != nil {
			t.Errorf("after a start with a new address there are %d checks more, and the monitor is %s", len(c)-n, short(m))
		}
		f.pass(5 * time.Minute)

		last := map[string]time.Time{}
		for _, id := range []string{up, down} {
			last[id] = f.details(admin, id).Monitor.Last.At
		}
		f.stop()
		if f.list(admin).Running {
			t.Error("after the service ended the list says that checks run")
		}
		f.pass(time.Hour)
		began := f.wall.Now()
		f.begin()
		f.pass(5 * time.Minute)
		if !f.list(admin).Running {
			t.Error("once the service runs the list does not say so")
		}
		for id, want := range map[string]string{up: "up: ", down: "down: the connection was refused"} {
			h := f.history(id)
			if n := len(h); h[n-2] != clock(last[id].Add(3*time.Minute))+" unmeasured: the controller was not checking" ||
				!strings.HasSuffix(h[n-1], want) || h[n-1][:8] < clock(began) || h[n-1][:8] > clock(began.Add(40*time.Second)) {
				t.Errorf("after a stop of an hour from %v to %v the history is %q", last[id], began, h)
			}
		}
		f.wantHeard("over all of that")
		f.wantAlerts("over all of that", "firing critical - (1): down is down | The connection was refused")
	})
}

// TestStrangersCertificate has a router answer for a website while its line is down.
func TestStrangersCertificate(t *testing.T) {
	inFleet(t, func(f *fleet) {
		var mu sync.Mutex
		var shown check.Certificate
		answer := func(ends time.Time, address string, faults ...string) {
			mu.Lock()
			defer mu.Unlock()
			shown = check.Certificate{NotBefore: ends.Add(-90 * 24 * time.Hour), NotAfter: ends, Issuer: "Test CA", Faults: faults, Address: address}
		}
		f.answers(func(_ string, c check.Check, _ time.Time) (check.Result, time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			cert, r := shown, passed()
			if len(cert.Faults) > 0 && !c.AcceptUntrusted {
				r = ended(check.BadCertificate)
				r.Faults = cert.Faults
			}
			r.Certificate, r.Address, r.Network = &cert, cert.Address, netguard.Network(netip.MustParseAddr(cert.Address))
			return r, time.Millisecond
		})
		day := func(n int) time.Time {
			return f.wall.Now().Add(time.Duration(n) * 24 * time.Hour).UTC().Truncate(time.Second)
		}
		own := day(80)
		is := func(id, when string, ends time.Time, level string) {
			t.Helper()
			f.nth(id, len(f.checks(id))+1)
			if c := f.details(admin, id).Monitor.Certificate; c == nil || !c.NotAfter.Equal(ends) || c.Level != level || c.Newer != nil {
				t.Fatalf("%s the certificate is %s, want the one until %v, which is %s", when, short(c), ends, level)
			}
		}
		// Until something better is seen, whoever answers shows the only one that is known.
		answer(day(1), "192.168.1.1", check.WrongName, check.SelfSigned)
		id := f.add(website("shop"))
		is(id, "with a stranger's only", day(1), "critical")
		answer(own, "192.0.2.1")
		is(id, "once the site answers", own, "fine")
		for _, stranger := range []struct {
			address string // a router can also answer at the address of the site
			days    int
			fault   string
		}{{"192.168.1.1", 1, check.WrongName}, {"192.0.2.1", 1, check.UnknownAuthority}, {"192.0.2.1", 3650, check.SelfSigned}} {
			answer(day(stranger.days), stranger.address, check.Expired, stranger.fault)
			for range 70 { // which takes longer than an hour
				is(id, "beside a stranger", own, "fine")
			}
			answer(own, "192.0.2.1")
			is(id, "after a stranger", own, "fine")
		}
		// The site's own can have other faults.
		answer(day(1), "192.0.2.1", check.IncompleteChain)
		is(id, "without its intermediate", day(1), "critical")

		// Whoever accepts every certificate has no other to compare with.
		answer(own, "192.0.2.1")
		d := website("home")
		d.AcceptUntrusted = true
		home := f.add(d)
		is(home, "at first", own, "fine")
		answer(day(1), "192.0.2.1", check.SelfSigned)
		is(home, "with a self-signed one that ends earlier", day(1), "critical")
	})
}

// TestWhichCertificateCounts plays the certificates that the servers behind a name show. They live for 40 hours, so the
// warning comes 6 hours before their end and the last step 2 hours before it.
func TestWhichCertificateCounts(t *testing.T) {
	inFleet(t, func(f *fleet) {
		var mu sync.Mutex
		type shown struct {
			address string
			end     time.Time
			faults  []string
		}
		var servers []shown // asked in turn
		n := 0
		show := func(list ...shown) {
			mu.Lock()
			defer mu.Unlock()
			servers, n = list, 0
		}
		f.answers(func(string, check.Check, time.Time) (check.Result, time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			r := passed()
			if len(servers) > 0 {
				s := servers[n%len(servers)]
				n++
				r.Certificate = &check.Certificate{NotBefore: s.end.Add(-40 * time.Hour), NotAfter: s.end, Issuer: "Test CA " + s.address, Faults: s.faults, Address: s.address}
			}
			return r, time.Millisecond
		})
		d := website("shop")
		d.AcceptUntrusted = true
		id := f.add(d)
		f.pass(time.Second)
		if c := f.details(admin, id).Monitor.Certificate; c != nil {
			t.Errorf("without a certificate there is %s", short(c))
		}
		is := func(what string, end time.Time, newer *time.Time) {
			t.Helper()
			c := f.details(admin, id).Monitor.Certificate
			if c == nil || !c.NotAfter.Equal(end) || short(c.Newer) != short(newer) {
				t.Errorf("%s the certificate is %s, want one that ends at %v, newer %s", what, short(c), end, short(newer))
			}
		}
		stored := func() string { // the level that the alerts will follow
			var level string
			if err := f.db.Read().QueryRow(`SELECT cert_level FROM monitors_state`).Scan(&level); err != nil {
				t.Fatal(err)
			}
			return level
		}
		next := func() { f.nth(id, len(f.checks(id))+1) }
		old, renewed := f.wall.Now().Add(5*time.Hour).UTC().Truncate(time.Second), f.wall.Now().Add(20*time.Hour).UTC().Truncate(time.Second)

		show(shown{"192.0.2.1", old, []string{check.SelfSigned, check.WrongName}})
		next()
		is("once it was seen", old, nil)
		if c := f.details(admin, id).Monitor.Certificate; c.Issuer != "Test CA 192.0.2.1" || c.Level != "warning" || stored() != "warning" || len(c.Faults) != 2 {
			t.Errorf("the certificate is %s, and its level %q", short(c), stored())
		}
		// A single server that was renewed: the second check settles it.
		show(shown{"192.0.2.1", renewed, nil})
		next()
		is("after one check of a renewed server", old, &renewed)
		next()
		is("after two checks of a renewed server", renewed, nil)
		if c := f.details(admin, id).Monitor.Certificate; c.Level != "fine" || stored() != "fine" || len(c.Faults) != 0 {
			t.Errorf("the certificate is %s, and its level %q", short(c), stored())
		}
		// An earlier end counts at once, and one of two servers that is not renewed goes on counting.
		show(shown{"192.0.2.2", old, nil}, shown{"192.0.2.1", renewed, nil})
		next()
		is("after a check of a server that was not renewed", old, nil)
		for range 2 * 60 {
			next()
			if c := f.details(admin, id).Monitor.Certificate; !c.NotAfter.Equal(old) {
				t.Fatalf("beside a server that was not renewed the certificate is %s", short(c))
			}
		}
		// It leaves the name instead of being renewed: after an hour nobody waits for it.
		seen := f.nth(id, len(f.checks(id)))
		show(shown{"192.0.2.1", renewed, nil})
		f.pass(time.Hour - time.Minute)
		is("while the old one may still be in use", old, &renewed)
		f.pass(3 * time.Minute)
		is("an hour after the old one was seen", renewed, nil)
		if gap := f.wall.Now().Sub(seen); gap < time.Hour {
			t.Errorf("that took %v", gap)
		}
		// The level follows the time alone, while the host is away and no check runs.
		f.fail("ctl", offline)
		for _, step := range []struct {
			before time.Duration // its end
			level  string
		}{{6*time.Hour + time.Minute, "fine"}, {6 * time.Hour, "warning"}, {2 * time.Hour, "critical"}, {0, "ended"}} {
			f.pass(renewed.Add(10*time.Second - step.before).Sub(f.wall.Now())) // which the next tick has seen
			if c := f.details(admin, id).Monitor.Certificate; c.Level != step.level || stored() != step.level {
				t.Errorf("%v before its end the certificate is %s, and its level %q, want %s", step.before, short(c), stored(), step.level)
			}
		}
	})
}
