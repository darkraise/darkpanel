package controller_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
)

// now is one "Check now" that a person waits for.
type now struct {
	out  controller.CheckOutput
	err  error
	took time.Duration
}

// ask starts a "Check now" of monitors as p, which ends in the channel.
func (f *fleet) ask(p core.Principal, ids ...string) <-chan now {
	done, began := make(chan now, 1), time.Now()
	go func() {
		raw, err := f.env.read(p, "monitor.check", controller.CheckInput{IDs: append([]string{}, ids...)})
		n := now{err: err, took: time.Since(began)}
		if err == nil {
			n.err = json.Unmarshal(raw, &n.out)
		}
		done <- n
	}()
	synctest.Wait()
	return done
}

// refuse lets every check end after a while with a refused connection.
func (f *fleet) refuse(after time.Duration) {
	f.answers(func(string, check.Check, time.Time) (check.Result, time.Duration) {
		return ended(check.ConnectionRefused), after
	})
}

// hourly adds two monitors that are checked once an hour and are down, and lets time pass until the schedule leaves them
// alone for a quarter of an hour.
func (f *fleet) hourly(names ...string) (ids []string) {
	f.Helper()
	f.pass(5 * time.Minute)
	f.refuse(time.Millisecond)
	for _, name := range names {
		d := website(name)
		d.IntervalSeconds, d.DownAfter = 3600, 1
		ids = append(ids, f.add(d))
	}
	f.pass(10 * time.Second)
	busy := func(id string) bool { return late(id, 3600, f.wall.Now()) < 60 || late(id, 3600, f.wall.Now()) > 2700 }
	for range 120 {
		if slices.ContainsFunc(ids, busy) {
			f.pass(time.Minute)
		}
	}
	f.more()
	return ids
}

func TestCheckNow(t *testing.T) {
	version(t, "1.4.0")
	inFleet(t, func(f *fleet) {
		ids := f.hourly("shop", "blog")
		shop, blog := ids[0], ids[1]

		// It is a check like any other, and does not wait for a turn.
		f.refuse(2 * time.Second)
		results, asked := f.number(`SELECT count(*) FROM monitors_results`), f.wall.Now().Truncate(time.Second)
		a := <-f.ask(admin, shop)
		if a.err != nil || a.took != 2*time.Second || len(a.out.Results) != 1 || a.out.Results[0].Problem != "" || a.out.Results[0].ID != shop ||
			!a.out.Results[0].Monitor.Last.At.Equal(asked) || a.out.Results[0].Monitor.Last.Detail != "the connection was refused" {
			t.Errorf("after %v the answer is %s, %v", a.took, short(a.out), a.err)
		}
		if n := f.number(`SELECT count(*) FROM monitors_results`); n != results+1 {
			t.Errorf("that added %d results", n-results)
		}
		if b := f.more(); len(b) != 1 || !b[0].hurried || !slices.Equal(b[0].ids, []string{shop}) {
			t.Errorf("that took the batches %+v", b)
		}
		// Within 5 seconds the same check does, for others too, and an id that stands there twice is answered twice.
		f.pass(2 * time.Second)
		a = <-f.ask(admin, shop, shop)
		if a.err != nil || a.took != 0 || len(a.out.Results) != 2 || a.out.Results[1].Problem != "" || a.out.Results[1].Monitor.Last == nil || len(f.more()) != 0 {
			t.Errorf("2 seconds later the answer took %v: %s, %v", a.took, short(a.out), a.err)
		}
		f.pass(time.Second)
		if a = <-f.ask(admin, shop); a.err != nil || a.took != 2*time.Second || len(f.more()) != 1 {
			t.Errorf("5 seconds after a check began the answer took %v: %s, %v", a.took, short(a.out), a.err)
		}

		// One that somebody else waits for does for both.
		f.pass(10 * time.Second)
		f.refuse(8 * time.Second)
		first := f.ask(admin, shop, blog)
		f.pass(3 * time.Second)
		second := f.ask(admin, blog)
		if a, b := <-first, <-second; a.err != nil || b.err != nil || a.took != 8*time.Second || b.took != 5*time.Second || b.out.Results[0].Problem != "" {
			t.Errorf("of two people one waited %v and one %v", a.took, b.took)
		}
		if b := f.more(); len(b) != 1 {
			t.Errorf("two people who ask for the same take %d batches", len(b))
		}
		// Of two who ask for something else the second waits for the first, and reads when its own check began.
		f.pass(10 * time.Second)
		first, asked = f.ask(admin, shop), f.wall.Now()
		second = f.ask(admin, blog)
		if a, b := <-first, <-second; a.err != nil || b.err != nil || a.took != 8*time.Second || b.took != 16*time.Second ||
			b.out.Results[0].Monitor.Last.At.Sub(asked) < 7*time.Second {
			t.Errorf("of two people one waited %v and one %v for %s", a.took, b.took, short(b.out))
		}

		// Nobody waits for longer than 45 seconds.
		f.pass(10 * time.Second)
		f.refuse(time.Hour)
		if a := <-f.ask(admin, shop); a.err != nil || a.took != 45*time.Second || a.out.Results[0].Problem != "the check has not ended yet" || a.out.Results[0].Monitor.ID != shop {
			t.Errorf("after %v the answer is %s, %v", a.took, short(a.out), a.err)
		}
		// 5 seconds later the host has not answered at all, which the next person hears at once, for a minute.
		f.pass(6 * time.Second)
		f.refuse(time.Second)
		if a := <-f.ask(admin, shop); a.err != nil || a.took != 0 || a.out.Results[0].Problem != "ctl did not answer" {
			t.Errorf("after %v the answer is %s, %v", a.took, short(a.out), a.err)
		}
		f.pass(time.Minute)
		// Nor does anybody when the service itself is held up.
		written := make(chan struct{})
		go func() {
			_ = f.db.Write(f.Context(), func(*sql.Tx) error {
				<-written
				return nil
			})
		}()
		f.pass(10 * time.Second) // so that a pass waits for the database
		if a := <-f.ask(admin, shop); a.err != nil || a.took != 45*time.Second || a.out.Results[0].Problem != "the check has not ended yet" {
			t.Errorf("of a service that is held up the answer took %v: %s, %v", a.took, short(a.out), a.err)
		}
		close(written)
		f.pass(time.Minute)

		// What nobody can check says so at once.
		for _, tt := range []struct {
			fail   error
			sql    string
			undo   string
			detail string
		}{
			{offline, ``, ``, "ctl is offline"},
			{unavailable, `UPDATE core_module_state SET enabled = 0 WHERE host_id = 'ctl'`, `UPDATE core_module_state SET enabled = 1`, "the monitors module is off on ctl"},
			{unsupported, `UPDATE core_hosts SET agent_version = '1.2.0' WHERE id = 'ctl'`, `UPDATE core_hosts SET agent_version = NULL`, "the agent of ctl is too old to check"},
		} {
			for range 2 { // since a host is left alone for a minute only as long as nothing about it changes
				f.fail("ctl", tt.fail)
				if tt.sql != "" {
					f.sql(tt.sql)
				}
				f.pass(6 * time.Second) // since the last check that ended
				for _, what := range []string{"finds out", "knows"} {
					a := <-f.ask(admin, shop)
					if a.err != nil || a.took != 0 || a.out.Results[0].Problem != tt.detail || a.out.Results[0].Monitor.ID != shop {
						t.Errorf("the one that %s waits %v for %s, %v; want %s", what, a.took, short(a.out), a.err, tt.detail)
					}
				}
				// Once that is over the next one works at once, whatever the last one found.
				f.fail("ctl", nil)
				if tt.undo != "" {
					f.sql(tt.undo)
				}
				if a := <-f.ask(admin, shop); a.err != nil || a.took != time.Second || a.out.Results[0].Problem != "" {
					t.Errorf("once that is over the answer takes %v: %s, %v", a.took, short(a.out), a.err)
				}
			}
		}
		f.answers(func(string, check.Check, time.Time) (check.Result, time.Duration) {
			return ended(check.CannotPing), time.Millisecond
		})
		f.pass(10 * time.Second)
		if a := <-f.ask(admin, shop); a.err != nil || a.out.Results[0].Problem != "ctl may not send pings" {
			t.Errorf("of a host that is unable the answer is %s, %v", short(a.out), a.err)
		}
	})
}

// TestCheckNowJoinsTheSchedule asks for a check that is on its way because its turn came.
func TestCheckNowJoinsTheSchedule(t *testing.T) {
	inFleet(t, func(f *fleet) {
		id := f.add(website("shop"))
		f.pass(5 * time.Minute)
		f.refuse(20 * time.Second)
		f.next(id)
		f.pass(3 * time.Second)
		if a := <-f.ask(admin, id); a.err != nil || a.took > 17*time.Second || a.took < 16*time.Second || a.out.Results[0].Problem != "" ||
			a.out.Results[0].Monitor.Last.Passed || len(batchesOf(f.more(), "ctl", true)) != 0 {
			t.Errorf("the answer took %v: %s, %v", a.took, short(a.out), a.err)
		}
	})
}

// TestCheckNowMeanwhile changes monitors while somebody waits for them.
func TestCheckNowMeanwhile(t *testing.T) {
	inFleet(t, func(f *fleet) {
		ids := f.websites("m", "web-1", 4)
		f.pass(time.Minute)
		f.answers(func(string, check.Check, time.Time) (check.Result, time.Duration) { return passed(), 9 * time.Second })
		f.pass(time.Minute)
		waiting := f.ask(admin, ids[0], ids[1])
		f.run("monitor.pause", controller.PauseInput{IDs: ids[:1]})
		d := f.details(admin, ids[1]).Definition
		d.Target = "https://moved.example.com"
		f.run("monitor.update", controller.UpdateInput{ID: ids[1], Definition: d})
		a := <-waiting
		if a.err != nil || a.out.Results[0].Problem != "it was paused meanwhile" || a.out.Results[1].Problem != "" ||
			a.out.Results[1].Monitor.Address != "https://moved.example.com" || a.out.Results[1].Monitor.State != "up" {
			t.Errorf("after a pause and an edit the answer is %s, %v", short(a.out), a.err)
		}
		waiting = f.ask(admin, ids[2])
		f.run("monitor.delete", controller.IDInput{ID: ids[2]})
		a = <-waiting
		f.wantErr(a.err, errcode.NotFound, "no monitor "+ids[2])
		if a.took > 10*time.Second {
			t.Errorf("a deletion was noticed after %v", a.took)
		}
		// Whoever asked for others too gets those.
		more := f.websites("n", "web-2", 10)
		f.pass(time.Minute)
		waiting = f.ask(admin, more...)
		f.run("monitor.delete", controller.IDInput{ID: more[4]})
		if a = <-waiting; a.err != nil || len(a.out.Results) != 9 || slices.ContainsFunc(a.out.Results, func(r controller.Checked) bool {
			return r.ID == more[4] || r.ID != r.Monitor.ID || r.Problem != "" || r.Monitor.Last == nil
		}) {
			t.Errorf("of ten monitors, one of which was deleted, the answer is %s, %v", short(a.out), a.err)
		}

		// The clock goes back, so nothing is checked until somebody vouches for it.
		waiting = f.ask(admin, ids[3])
		f.synced.Store(false)
		f.wall.set(-time.Hour)
		if a = <-waiting; a.err != nil || a.took > 10*time.Second || a.out.Results[0].Problem != "the controller was not checking" {
			t.Errorf("once the clock went back the answer took %v: %s, %v", a.took, short(a.out), a.err)
		}
		f.synced.Store(true)
		f.pass(time.Minute)

		// The person leaves while a check is on its way. The service, which answers nobody then, goes on.
		f.refuse(30 * time.Second)
		f.next(ids[3])
		raw, err := json.Marshal(controller.CheckInput{IDs: ids[3:]})
		if err != nil {
			t.Fatal(err)
		}
		ctx, leave := context.WithCancel(f.Context())
		left := make(chan error, 1)
		go func() {
			_, err := f.engine.Read(ctx, admin, ref("monitor.check"), raw)
			left <- err
		}()
		f.pass(time.Second)
		leave()
		synctest.Wait()
		select {
		case err := <-left:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("a person who left gets %v", err)
			}
		default:
			t.Error("a person who left is still served")
		}
		f.pass(40 * time.Second)
		if a := <-f.ask(admin, ids[3]); a.err != nil || a.out.Results[0].Problem != "" {
			t.Errorf("the next person gets %s, %v", short(a.out), a.err)
		}

		// The service ends.
		waiting = f.ask(admin, ids[3])
		f.stop()
		a = <-waiting
		f.wantErr(a.err, errcode.MonitorsNotRunning, "the controller runs no checks now, for instance while a restored backup waits for its release")
		if a.took > 10*time.Second {
			t.Errorf("the end of the service was noticed after %v", a.took)
		}
		a = <-f.ask(admin, ids[3])
		f.wantErr(a.err, errcode.MonitorsNotRunning, "the controller runs no checks now, for instance while a restored backup waits for its release")

		// The host it was checked from is gone.
		f.begin()
		f.sql(`DELETE FROM core_hosts WHERE id = 'web-1'`)
		if a := <-f.ask(admin, ids[3]); a.err != nil || a.took > 10*time.Second || a.out.Results[0].Problem != "the host it was checked from was deleted" {
			t.Errorf("without a host the answer is %s, %v", short(a.out), a.err)
		}
	})
}

func TestCheckNowRefusals(t *testing.T) {
	inFleet(t, func(f *fleet) {
		ids := f.websites("m", "ctl", 60)
		refused := func(want string, ids ...string) {
			t.Helper()
			a := <-f.ask(admin, ids...)
			f.wantFields(a.err, want)
		}
		refused("/ids: 1 to 50 monitors")
		refused("/ids: 1 to 50 monitors", ids[:51]...)
		if a := <-f.ask(admin, ids[:50]...); a.err != nil || len(a.out.Results) != 50 {
			t.Errorf("50 monitors answer %d results, %v", len(a.out.Results), a.err)
		}
		f.run("monitor.pause", controller.PauseInput{IDs: ids[1:2], Minutes: 5})
		refused("/ids: m-001 is paused; resume it first", ids[0], ids[1])
		f.run("monitor.pause", controller.PauseInput{IDs: ids[2:3]})
		refused("/ids: m-001 and m-002 are paused; resume them first", ids[:3]...)
		f.pass(5 * time.Minute)
		if a := <-f.ask(admin, ids[1]); a.err != nil || a.out.Results[0].Problem != "" {
			t.Errorf("a monitor whose pause has just run out: %s, %v", short(a.out), a.err)
		}
		a := <-f.ask(admin, ids[0], "nope")
		f.wantErr(a.err, errcode.NotFound, "no monitor nope")
	})
}

func TestCheckNowScope(t *testing.T) {
	inFleet(t, func(f *fleet) {
		mine, away, theirs, nobodys := f.at("mine", "web-1", "web-1"), f.at("away", "web-1", "web-2"), f.at("theirs", "web-2", "web-1"), f.at("nobodys", "", "web-1")
		both := core.Principal{Actor: "user:u4", UserID: "u4", Access: core.Access{Hosts: map[string]core.Scope{"web-1": core.ScopeRead, "web-2": core.ScopeOperate}}}
		all := core.Principal{Actor: "user:u5", UserID: "u5", Access: core.Access{All: core.ScopeOperate}} // a member of every host
		f.pass(time.Minute)
		if a := <-f.ask(operator, mine, away); a.err != nil || a.out.Results[0].Problem != "" || a.out.Results[1].Problem != "" || strings.Contains(short(a.out), "t0ken") {
			t.Errorf("an operator gets %s, %v", short(a.out), a.err)
		}
		f.fail("web-2", offline)
		f.pass(10 * time.Second)
		if a := <-f.ask(operator, away); a.err != nil || a.out.Results[0].Problem != "the host it is checked from is offline" || strings.Contains(short(a.out), "web-2") {
			t.Errorf("an operator who may not see the host that checks gets %s, %v", short(a.out), a.err)
		}
		f.fail("web-2", nil)
		forbidden := func(name string) error {
			return errcode.New(errcode.Forbidden, "checking "+name+" needs the operate scope on web-1")
		}
		unknown := func(id string) error { return errcode.New(errcode.NotFound, "no monitor "+id) }
		for _, tt := range []struct {
			p    core.Principal
			id   string
			want error
		}{
			{viewer, mine, forbidden("mine")},
			{both, mine, forbidden("mine")}, {both, theirs, nil}, {both, nobodys, unknown(nobodys)},
			{operator, theirs, unknown(theirs)}, {operator, nobodys, unknown(nobodys)},
			{all, mine, nil}, {all, nobodys, unknown(nobodys)},
			{admin, nobodys, nil}, {reading, mine, forbidden("mine")},
		} {
			a := <-f.ask(tt.p, tt.id)
			if tt.want == nil {
				if a.err != nil {
					t.Errorf("%s asks for %s: %v", tt.p.Actor, tt.id, a.err)
				}
				continue
			}
			want := errcode.From(tt.want)
			f.wantErr(a.err, want.Code, want.Detail)
		}
		a := <-f.ask(reading, nobodys)
		f.wantErr(a.err, errcode.Forbidden, "checking nobodys needs the operate scope on every host")
	})
}
