package controller_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/monitors/check"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
)

// at makes a monitor that belongs to host and is checked from place.
func (e *env) at(name, host, place string) string {
	e.Helper()
	d := website(name)
	d.HostID, d.PlaceID, d.ExpectText = host, place, "w0rd"
	return e.add(d)
}

// placeAlert stores a firing alert about a host that checks, "" for the monitors that none checks.
func (e *env) placeAlert(kind, host, level string) {
	e.Helper()
	e.sql(`INSERT INTO monitors_alerts (kind, ref, place_id, host_id, state, told, severity, level, detail, since, fired_at)
		VALUES (?1, ?2, nullif(?2, ''), nullif(?2, ''), 'firing', 'firing', 'critical', ?3, 'why', ?4, ?4)`, kind, host, level, t0.Unix())
}

func TestMembersSeeTheirMonitors(t *testing.T) {
	e := newEnv(t)
	mine, elsewhere := e.at("mine", "web-1", "web-1"), e.at("elsewhere", "web-1", "web-2")
	theirs, nobodys := e.at("theirs", "web-2", "web-1"), e.at("nobodys", "", "web-1")
	for _, id := range []string{mine, elsewhere, theirs, nobodys} {
		e.stand(id, "down")
	}
	e.placeAlert("no_result", "web-1", "")
	e.placeAlert("no_result", "web-2", "")
	e.placeAlert("no_result", "", "")
	e.sql(`INSERT INTO monitors_places (host_id, problem, problem_since) VALUES ('web-2', ?, ?)`, check.Number(check.PlaceOffline), t0.Unix())
	e.sql(`UPDATE monitors_state SET state = 'unmeasured', reason = ? WHERE monitor = 2`, check.Number(check.PlaceOffline))

	for _, p := range []core.Principal{viewer, operator} {
		list := e.list(p)
		if len(list.Monitors) != 2 || list.Monitors[0].ID != elsewhere || list.Monitors[1].ID != mine || list.Untold != nil {
			t.Fatalf("%s sees %s", p.Actor, short(list))
		}
		if m := list.Monitors[0]; m.PlaceID != "" || m.PlaceName != "" || m.PlaceGone || m.Detail != "the host it is checked from is offline" ||
			m.MayCheck != (p.Actor == operator.Actor) {
			t.Errorf("%s sees of a monitor with another place %s", p.Actor, short(m))
		}
		if m := list.Monitors[1]; m.PlaceID != "web-1" || m.PlaceName != "web-1" || m.MayCheck != (p.Actor == operator.Actor) {
			t.Errorf("%s sees of their monitor %s", p.Actor, short(m))
		}
		if len(list.Places) != 1 || list.Places[0].ID != "web-1" || list.Places[0].Monitors != 1 || list.Places[0].Unmeasured != 0 {
			t.Errorf("%s sees the places %s", p.Actor, short(list.Places))
		}
		alerts := get[controller.AlertList](e, p, "alert.list", controller.NoInput{}).Alerts
		var titles []string
		for _, a := range alerts {
			titles = append(titles, fmt.Sprintf("%s (%d)", a.Title, a.Monitors))
		}
		slices.Sort(titles)
		if want := []string{"Monitors checked from web-1 get no result (1)", "elsewhere is down (1)", "mine is down (1)"}; !slices.Equal(titles, want) {
			t.Errorf("%s sees the alerts %q, want %q", p.Actor, titles, want)
		}
		for _, id := range []string{mine, elsewhere} {
			var all strings.Builder
			for name, in := range e.about(id) {
				raw, err := e.read(p, name, in)
				if err != nil {
					t.Errorf("%s may not read %s of their monitor: %v", p.Actor, name, err)
				}
				all.Write(raw)
			}
			if strings.Contains(all.String(), "web-2") {
				t.Errorf("%s learns where a monitor is checked from: %s", p.Actor, all.String())
			}
		}
		// Another's monitor answers as one that does not exist.
		for _, id := range []string{theirs, nobodys, "nope"} {
			for name, in := range e.about(id) {
				_, err := e.read(p, name, in)
				e.wantErr(err, errcode.NotFound, "no monitor "+id)
			}
		}
		raw := short(list) + short(alerts)
		for _, leak := range []string{"web-2", "theirs", "nobodys", theirs, nobodys} {
			if strings.Contains(raw, leak) {
				t.Errorf("%s learns of %q: %s", p.Actor, leak, raw)
			}
		}
	}

	for _, p := range []core.Principal{admin, reading} {
		list := e.list(p)
		if (list.Untold == nil) != (p.Actor == reading.Actor) {
			t.Errorf("%s sees that %s monitors have alerts nobody gets", p.Actor, short(list.Untold))
		}
		places := map[string]int{}
		for _, place := range list.Places {
			places[place.Name] = place.Monitors
		}
		if len(list.Monitors) != 4 || places["web-1"] != 3 || places["web-2"] != 1 {
			t.Errorf("%s sees %s", p.Actor, short(list))
		}
		if n := len(get[controller.AlertList](e, p, "alert.list", controller.NoInput{}).Alerts); n != 7 {
			t.Errorf("%s sees %d alerts, want 7", p.Actor, n)
		}
	}
	if m := e.details(admin, nobodys).Monitor; !m.MayCheck {
		t.Error("an admin may not check a monitor of no host")
	}
	if m := e.details(reading, nobodys).Monitor; m.MayCheck {
		t.Error("a token that only reads may check a monitor of no host")
	}
}

// about are the reads of one monitor with their inputs.
func (e *env) about(id string) map[string]any {
	return map[string]any{
		"monitor.get":     controller.IDInput{ID: id},
		"monitor.history": controller.HistoryInput{ID: id, Range: "24h"},
		"monitor.events":  controller.EventsInput{ID: id},
	}
}

func TestAddressIsCutBelowAdmin(t *testing.T) {
	e := newEnv(t)
	targets := map[string]string{ // to what is shown
		"https://shop.example.com/health?key=t0ken":  "https://shop.example.com",
		"http://shop.example.com:8080?key=t0ken":     "http://shop.example.com:8080",
		"https://[2001:db8::1]:8443/t0ken":           "https://[2001:db8::1]:8443",
		"HTTPS://shop.example.com/a://b/?x=t0ken//y": "HTTPS://shop.example.com",
	}
	cut := map[string]string{} // by name
	for target, shown := range targets {
		d := website(fmt.Sprintf("m%d", len(cut)))
		d.Target, d.ExpectText, d.HostID = target, "w0rd", "web-1"
		cut[d.Name] = shown
		e.stand(e.add(d), "down")
	}
	for _, p := range []core.Principal{viewer, operator, reading} {
		var all strings.Builder
		for _, m := range e.list(p).Monitors {
			if m.Address != cut[m.Name] {
				t.Errorf("%s sees the address %s, want %s", p.Actor, m.Address, cut[m.Name])
			}
			d := e.details(p, m.ID)
			if d.Definition.Target != cut[m.Name] || d.Definition.ExpectText != "" {
				t.Errorf("%s sees the settings %+v", p.Actor, d.Definition)
			}
			for name, in := range e.about(m.ID) {
				all.WriteString(short(get[json.RawMessage](e, p, name, in)))
			}
		}
		for _, name := range []string{"monitor.list", "alert.list"} {
			all.WriteString(short(get[json.RawMessage](e, p, name, controller.NoInput{})))
		}
		if strings.Contains(all.String(), "t0ken") || strings.Contains(all.String(), "w0rd") {
			t.Errorf("%s reads a token: %s", p.Actor, all.String())
		}
	}
	for _, m := range e.list(admin).Monitors {
		if _, ok := targets[m.Address]; !ok {
			t.Errorf("an admin sees the address %s", m.Address)
		}
		if d := e.details(admin, m.ID).Definition; d.Target != m.Address || d.ExpectText != "w0rd" {
			t.Errorf("an admin sees the settings %+v", d)
		}
	}
}

func TestMonitorInWords(t *testing.T) {
	e := newEnv(t)
	id := e.add(website("shop"))
	now := t0.Unix()
	set := func(columns string, args ...any) { e.sql(`UPDATE monitors_state SET `+columns, args...) }
	tests := []struct {
		name   string
		set    func()
		detail string
		last   string // as JSON, null without one
		run    string
	}{
		{"never checked, while no checks run", func() { controller.SetRunning(t, false) }, "the first check runs when the controller checks again", "null", "null"},
		{"never checked", func() { controller.SetRunning(t, true) }, "the first check runs now", "null", "null"},
		{"never checked, and its host is away", func() {
			e.sql(`INSERT INTO monitors_places (host_id, problem, problem_since) VALUES ('ctl', ?, ?)`, check.Number(check.PlaceOffline), now)
		}, "ctl is offline: the first check runs when it is back", "null", "null"},
		{"never checked, and its host is cut off, which does not keep it from checking", func() {
			e.sql(`UPDATE monitors_places SET problem = 0, cuts = '{"cut_public":{"since":1,"found":1}}'`)
		}, "the first check runs now", "null", "null"},
		{"up", func() {
			set(`state = 'up', settled = 'up', checked_at = ?, ms = 120, status = 200, successes = 1`, now)
		},
			"", `{"at":"2026-12-22T14:00:00Z","passed":true,"detail":"","ms":120,"status":200}`, "null"},
		{"failing, but still up", func() {
			set(`failures = 1, successes = 0, code = ?, ms = 10000, status = 0`, check.Number(check.Timeout))
		},
			"", `{"at":"2026-12-22T14:00:00Z","passed":false,"detail":"no answer within 10 s","ms":10000,"status":0}`, `{"failed":true,"count":1,"needs":3}`},
		{"waiting for another monitor to tell", func() { set(`failures = 5`) }, "",
			`{"at":"2026-12-22T14:00:00Z","passed":false,"detail":"no answer within 10 s","ms":10000,"status":0}`, `{"failed":true,"count":3,"needs":3}`},
		{"down", func() {
			set(`state = 'down', settled = 'down', reason = ?, detail_status = 503, code = ?, status = 500`, check.Number(check.WrongStatus), check.Number(check.WrongStatus))
		}, "the server answered 503", `{"at":"2026-12-22T14:00:00Z","passed":false,"detail":"the server answered 500","ms":10000,"status":500}`, "null"},
		{"down for its certificate", func() {
			set(`reason = ?, detail_fault = 'expired', code = ?, status = 0, fault = 'self_signed'`, check.Number(check.BadCertificate), check.Number(check.BadCertificate))
		}, "the certificate has expired", `{"at":"2026-12-22T14:00:00Z","passed":false,"detail":"the certificate is self-signed","ms":10000,"status":0}`, "null"},
		{"passed, but still down", func() { set(`failures = 0, successes = 1, code = 0, ms = 80, status = 200`) },
			"the certificate has expired", `{"at":"2026-12-22T14:00:00Z","passed":true,"detail":"","ms":80,"status":200}`, `{"failed":false,"count":1,"needs":2}`},
		{"not measured", func() { set(`state = 'unmeasured', successes = 0, reason = ?`, check.Number(check.ModuleOff)) },
			"the monitors module is off on ctl", `{"at":"2026-12-22T14:00:00Z","passed":true,"detail":"","ms":80,"status":200}`, "null"},
		{"its host is gone", func() {
			e.sql(`UPDATE monitors_monitors SET place_id = NULL`)
			set(`state = 'waiting', settled = '', checked_at = 0`)
		}, "the host it was checked from was deleted", "null", "null"},
	}
	for _, tt := range tests {
		tt.set()
		m := e.details(admin, id).Monitor
		if m.Detail != tt.detail || short(m.Last) != tt.last || short(m.Run) != tt.run {
			t.Errorf("%s: %q, last %s, run %s; want %q, %s, %s", tt.name, m.Detail, short(m.Last), short(m.Run), tt.detail, tt.last, tt.run)
		}
		if m.PlaceGone != (tt.name == "its host is gone") {
			t.Errorf("%s: placeGone is %t", tt.name, m.PlaceGone)
		}
	}
}

// TestLapse shows that a monitor does not keep an old state while nobody checks: a pause ends when it is over, and 2
// minutes after its next turn a monitor is not measured. What happened to it says the same.
func TestLapse(t *testing.T) {
	e := newEnv(t)
	up, young, paused, brief, away := e.add(website("up")), e.add(website("young")), e.add(website("paused")), e.add(website("brief")), e.add(website("away"))
	e.stand(up, "up")
	e.stand(brief, "up")
	e.sql(`UPDATE monitors_state SET failures = 1, successes = 0 WHERE monitor = 1`)
	e.sql(`UPDATE monitors_state SET state = 'unmeasured', reason = ? WHERE monitor = 5`, check.Number(check.PlaceOffline))
	e.sql(`UPDATE monitors_changes SET state = 'unmeasured', reason = ? WHERE monitor = 5`, check.Number(check.PlaceOffline))
	e.clock.Advance(time.Second)
	e.run("monitor.pause", controller.PauseInput{IDs: []string{paused}})
	e.run("monitor.pause", controller.PauseInput{IDs: []string{brief}, Minutes: 5})
	events := func(id string, before *time.Time) (out []string) {
		for _, ev := range get[controller.EventList](e, admin, "monitor.events", controller.EventsInput{ID: id, Before: before}).Events {
			out = append(out, fmt.Sprintf("%s %s for %d s: %s", ev.At.Format("15:04:05"), ev.State, ev.Seconds, ev.Detail))
		}
		return out
	}

	const (
		first  = ": the first check runs when the controller checks again"
		lapsed = "unmeasured since 14:03:00: the controller was not checking"
		silent = "paused since 14:00:01: "
		gone   = "unmeasured since 14:00:00: ctl is offline"
	)
	for _, tt := range []struct {
		at                             string
		up, young, paused, brief, away string
	}{
		{"14:03:00", "up since 14:00:00: ", "waiting since 14:00:00" + first, silent, silent, gone},
		{"14:03:01", lapsed, lapsed, silent, silent, gone},
		{"14:05:00", lapsed, lapsed, silent, silent, gone},
		{"14:05:01", lapsed, lapsed, silent, "waiting since 14:05:01" + first, gone},
		{"14:08:01", lapsed, lapsed, silent, "waiting since 14:05:01" + first, gone},
		{"14:08:02", lapsed, lapsed, silent, "unmeasured since 14:08:01: the controller was not checking", gone},
		{"15:08:01", lapsed, lapsed, silent, "unmeasured since 14:08:01: the controller was not checking", gone},
	} {
		at, err := time.Parse("2006-01-02 15:04:05", "2026-12-22 "+tt.at)
		if err != nil {
			t.Fatal(err)
		}
		e.clock.Advance(at.Sub(e.clock.Now()))
		for id, want := range map[string]string{up: tt.up, young: tt.young, paused: tt.paused, brief: tt.brief, away: tt.away} {
			m := e.details(admin, id).Monitor
			if got := m.State + " since " + m.Since.Format("15:04:05") + ": " + m.Detail; got != want {
				t.Errorf("at %s %s is %s, want %s", tt.at, m.Name, got, want)
			}
			if open := id == up && m.State == "up"; (m.Run != nil) != open {
				t.Errorf("at %s %s has the open run %s", tt.at, m.Name, short(m.Run))
			}
			if newest, want := events(id, nil)[0], m.Since.Format("15:04:05 ")+m.State+fmt.Sprintf(" for %d s: ", int(at.Sub(m.Since).Seconds())); !strings.HasPrefix(newest, want) {
				t.Errorf("at %s the newest event of %s is %s, want %s", tt.at, m.Name, newest, want)
			}
		}
	}
	list := e.list(admin)
	if p := list.Places[0]; list.Running || p.Monitors != 5 || p.Unmeasured != 4 {
		t.Errorf("the checks run: %t, and the place is %s, want 4 of 5 monitors not measured", list.Running, short(p))
	}

	// After a pause a monitor is one that was never checked.
	if m := e.details(admin, brief).Monitor; m.PausedUntil != nil || m.Last != nil || m.Certificate != nil || m.Run != nil {
		t.Errorf("after its pause the monitor is %s", short(m))
	}
	want := []string{"14:08:01 unmeasured for 3600 s: the controller was not checking", "14:05:01 waiting for 180 s: ", "14:00:01 paused for 300 s: ", "14:00:00 up for 1 s: "}
	if got := events(brief, nil); !slices.Equal(got, want) {
		t.Errorf("the events of the monitor with a pause are %q, want %q", got, want)
	}
	for i, ago := range []time.Duration{8*time.Minute + time.Second, 5*time.Minute + time.Second, time.Second} {
		before := t0.Add(ago)
		if got := events(brief, &before); !slices.Equal(got, want[i+1:]) {
			t.Errorf("before %s they are %q, want %q", before.Format("15:04:05"), got, want[i+1:])
		}
	}

	// The service does all this itself when it runs.
	controller.SetRunning(t, true)
	if m := e.details(admin, brief).Monitor; !e.list(admin).Running || m.State != "paused" || m.PausedUntil == nil || m.Last == nil {
		t.Errorf("while the checks run the monitor is %s", short(m))
	}
	if got := events(up, nil); !slices.Equal(got, []string{"14:00:00 up for 4081 s: "}) {
		t.Errorf("while the checks run the events are %q", got)
	}
}

// TestNothingLiesAhead shows that times from a clock that was ahead are shown as now.
func TestNothingLiesAhead(t *testing.T) {
	e := newEnv(t)
	id := e.at("shop", "", "ctl")
	e.stand(id, "down")
	e.placeAlert("no_result", "ctl", "")
	ahead := t0.Unix() + 3600
	e.sql(`UPDATE monitors_monitors SET created_at = ?`, ahead)
	e.sql(`UPDATE monitors_state SET since = ?, checked_at = ?`, ahead, ahead)
	e.sql(`UPDATE monitors_alerts SET since = ?`, ahead)
	e.sql(`INSERT INTO monitors_places (host_id, problem, problem_since) VALUES ('ctl', ?, ?)`, check.Number(check.PlaceOffline), ahead)
	list := e.list(admin)
	m, p := list.Monitors[0], list.Places[0]
	times := []time.Time{m.CreatedAt, m.Since, m.Last.At, *p.Since}
	for _, a := range get[controller.AlertList](e, admin, "alert.list", controller.NoInput{}).Alerts {
		times = append(times, a.Since)
	}
	for i, at := range times {
		if len(times) != 6 || !at.Equal(t0) {
			t.Errorf("time %d of %d is %s", i, len(times), at)
		}
	}
}

func TestCertificate(t *testing.T) {
	e := newEnv(t)
	id := e.add(website("shop"))
	const days = 86400
	show := func(from, until int64, certDays int) controller.CertificateState {
		t.Helper()
		e.sql(`UPDATE monitors_monitors SET cert_days = ?`, certDays)
		e.sql(`UPDATE monitors_state SET cert_from = ?, cert_until = ?`, t0.Unix()+from, t0.Unix()+until)
		c := e.details(admin, id).Monitor.Certificate
		if c == nil {
			t.Fatal("there is no certificate")
		}
		return *c
	}
	tests := []struct {
		name        string
		from, until int64 // seconds from now
		certDays    int
		level       string
		warns, last int64 // seconds before the end
	}{
		{"of a year", 0, 398 * days, 0, "fine", 21 * days, 7 * days},
		{"of 90 days", -76 * days, 14 * days, 0, "fine", 90 * days * 15 / 100, 90 * days * 5 / 100},
		{"of 90 days, 13 left", -77 * days, 13 * days, 0, "warning", 90 * days * 15 / 100, 90 * days * 5 / 100},
		{"of 90 days, 4 left", -86 * days, 4 * days, 0, "critical", 90 * days * 15 / 100, 90 * days * 5 / 100},
		{"of 160 hours", 0, 160 * 3600, 0, "fine", 160 * 3600 * 15 / 100, 160 * 3600 * 5 / 100},
		{"ended", -90 * days, 0, 0, "ended", 90 * days * 15 / 100, 90 * days * 5 / 100},
		{"with 30 days of its own", -60 * days, 30 * days, 30, "warning", 30 * days, 90 * days * 5 / 100},
		{"with 2 days of its own", 0, 398 * days, 2, "fine", 2 * days, 2 * days},
		{"of 200 years", 0, 200 * 365 * days, 0, "fine", 21 * days, 7 * days},
	}
	for _, tt := range tests {
		c := show(tt.from, tt.until, tt.certDays)
		end := t0.Add(time.Duration(tt.until) * time.Second)
		if c.Level != tt.level || !c.NotAfter.Equal(end) || c.NotAfter.Unix()-c.WarnsAt.Unix() != tt.warns || c.NotAfter.Unix()-c.CriticalAt.Unix() != tt.last {
			t.Errorf("a certificate %s is %s", tt.name, short(c))
		}
	}
	// A certificate can name any year, and one that nobody could read would keep the whole list from being read.
	if c := show(firstYear(0).Unix()-t0.Unix(), firstYear(0).Unix()+14*days-t0.Unix(), 30); c.Level != "ended" || !c.WarnsAt.Equal(firstYear(0)) || !c.CriticalAt.After(c.WarnsAt) {
		t.Errorf("a certificate of the year 0 is %s", short(c))
	}
	if c := show(0, lastYear(0).Unix()-t0.Unix(), 0); c.Level != "fine" || !c.NotAfter.Equal(lastYear(0)) {
		t.Errorf("a certificate without an end is %s", short(c))
	}
	e.sql(`UPDATE monitors_state SET cert_issuer = 'Test CA', cert_faults = 'self_signed,wrong_name', cert_newer = ?`, t0.Add(80*24*time.Hour).Unix())
	c := show(0, 13*days, 0)
	if want := []string{"the certificate is self-signed", "the certificate is for another name"}; !slices.Equal(c.Faults, want) || c.Issuer != "Test CA" ||
		c.Newer == nil || !c.Newer.Equal(t0.Add(80*24*time.Hour)) {
		t.Errorf("the certificate is %s", short(c))
	}
}

func TestPlaces(t *testing.T) {
	e := newEnv(t)
	for i, place := range []string{"ctl", "web-1", "web-1", "web-2"} {
		e.at(fmt.Sprintf("m%d", i), "", place)
	}
	since := t0.Unix() - 60
	e.sql(`INSERT INTO monitors_places (host_id, problem, problem_since) VALUES ('web-1', ?, ?)`, check.Number(check.ModuleOff), since)
	e.sql(`INSERT INTO monitors_places (host_id, cuts) VALUES ('web-2', ?)`,
		fmt.Sprintf(`{"cut_public_names":{"since":%d,"found":1},"cut_public":{"since":%d,"found":1}}`, since-60, since))
	e.sql(`UPDATE monitors_state SET state = 'unmeasured' WHERE monitor = 3`)
	want := `[{"id":"ctl","name":"ctl","problem":"","detail":"","since":null,"monitors":1,"unmeasured":0},` +
		`{"id":"web-1","name":"web-1","problem":"module_off","detail":"the monitors module is off on web-1","since":"2026-12-22T13:59:00Z","monitors":2,"unmeasured":1},` +
		`{"id":"web-2","name":"web-2","problem":"cut_public","detail":"web-2 reaches no address on the internet","since":"2026-12-22T13:59:00Z","monitors":1,"unmeasured":0}]`
	if got := short(e.list(admin).Places); got != want {
		t.Errorf("the places are\n%s\nwant\n%s", got, want)
	}
}

func TestUntold(t *testing.T) {
	e := newEnv(t)
	e.sql(`INSERT INTO core_host_groups (id, name, created_at) VALUES ('g', 'web', '2026-12-22T14:00:00Z')`)
	e.sql(`INSERT INTO core_host_group_members (group_id, host_id) VALUES ('g', 'web-1')`)
	e.at("a", "", "ctl")
	e.at("b", "web-1", "ctl")
	e.at("c", "web-1", "ctl")
	e.at("d", "web-2", "ctl")
	e.sql(`UPDATE monitors_monitors SET severity = 'warning' WHERE name = 'c'`)
	untold := func(alerts, warnings int) {
		t.Helper()
		l := e.list(admin)
		if got := short([]*int{l.Untold, l.Unwarned}); got != fmt.Sprintf("[%d,%d]", alerts, warnings) {
			t.Errorf("the alerts and the certificate warnings that reach nobody are %s, want %d and %d", got, alerts, warnings)
		}
	}
	untold(4, 0)
	e.channel("web-team", "g")
	untold(2, 0) // a belongs to no host and d to another one
	e.sql(`UPDATE notify_channels SET min_severity = 'critical'`)
	untold(3, 1) // no alert of c is critical, and of b only those about its certificate are warnings
	e.channel("ops", "")
	untold(0, 0)
	if l := e.list(viewer); l.Untold != nil || l.Unwarned != nil {
		t.Errorf("a member reads %s and %s", short(l.Untold), short(l.Unwarned))
	}
}

func TestHistory(t *testing.T) {
	e := newEnv(t)
	e.clock.Advance(7 * time.Second)
	now := e.clock.Now().Unix()
	slow := website("slow")
	slow.IntervalSeconds = 1801
	shop, other, hourly := e.add(website("shop")), e.add(website("other")), e.add(slow)
	n := func(id string) int { return e.number(`SELECT n FROM monitors_monitors WHERE id = ?`, id) }
	read := func(id, span string) controller.History {
		t.Helper()
		return get[controller.History](e, admin, "monitor.history", controller.HistoryInput{ID: id, Range: span})
	}

	result := func(id string, ago int64, code, ms int) {
		e.sql(`INSERT INTO monitors_results (at, monitor, code, ms) VALUES (?, ?, ?, ?)`, now-ago, n(id), code, ms)
	}
	result(shop, 0, 0, 100)
	result(shop, 60, 6, 10000) // in the step before
	result(shop, 86400, 0, 5)  // before the first step
	result(shop, -60, 0, 7)    // from a clock that was ahead
	result(other, 1, 0, 9000)
	h := read(shop, "24h")
	if h.StepSeconds != 120 || len(h.Points) != 720 {
		t.Fatalf("the last day has %d steps of %d s", len(h.Points), h.StepSeconds)
	}
	last := h.Points[719]
	if !last.At.Equal(t0) || short(last) != `{"at":"2026-12-22T14:00:00Z","avgMs":100,"maxMs":100,"checks":1,"failed":0}` {
		t.Errorf("the last step is %s", short(last))
	}
	if p := h.Points[718]; short(p) != `{"at":"2026-12-22T13:58:00Z","avgMs":null,"maxMs":null,"checks":1,"failed":1}` {
		t.Errorf("a step without a passed check is %s", short(p))
	}
	for i, p := range h.Points {
		if i < 718 && p.Checks != 0 || i > 0 && p.At.Sub(h.Points[i-1].At) != 2*time.Minute {
			t.Fatalf("step %d is %s", i, short(p))
		}
	}
	if h := read(hourly, "24h"); h.StepSeconds != 3602 || len(h.Points) != 24 {
		t.Errorf("checked every 1801 s, the last day has %d steps of %d s", len(h.Points), h.StepSeconds)
	}

	hour := func(id string, ago int64, checks, failed int, ms ...any) {
		e.sql(`INSERT INTO monitors_hours (monitor, hour, checks, failed, ms_avg, ms_min, ms_max) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			append([]any{n(id), now/3600 - ago, checks, failed}, ms...)...)
	}
	// The last 3 finished hours and this one come from the results.
	hour(shop, 1, 60, 0, 9, 9, 9)
	hour(shop, 4, 60, 0, 100, 50, 300)
	hour(shop, 5, 60, 45, 200, 90, 900) // 15 passed
	hour(shop, 6, 10, 10, nil, nil, nil)
	hour(shop, 90*24, 1, 0, 1, 1, 1) // before the first step
	result(shop, 7200, 0, 101)
	for span, steps := range map[string]int{"7d": 168, "30d": 720} {
		h := read(shop, span)
		if h.StepSeconds != 3600 || len(h.Points) != steps {
			t.Fatalf("%s has %d steps of %d s", span, len(h.Points), h.StepSeconds)
		}
		want := `[{"at":"2026-12-22T08:00:00Z","avgMs":null,"maxMs":null,"checks":10,"failed":10},` +
			`{"at":"2026-12-22T09:00:00Z","avgMs":200,"maxMs":900,"checks":60,"failed":45},` +
			`{"at":"2026-12-22T10:00:00Z","avgMs":100,"maxMs":300,"checks":60,"failed":0},` +
			`{"at":"2026-12-22T11:00:00Z","avgMs":null,"maxMs":null,"checks":0,"failed":0},` +
			`{"at":"2026-12-22T12:00:00Z","avgMs":101,"maxMs":101,"checks":1,"failed":0},` +
			`{"at":"2026-12-22T13:00:00Z","avgMs":null,"maxMs":null,"checks":1,"failed":1},` +
			`{"at":"2026-12-22T14:00:00Z","avgMs":100,"maxMs":100,"checks":1,"failed":0}]`
		if got := short(h.Points[steps-7:]); got != want {
			t.Errorf("the last steps of %s are\n%s\nwant\n%s", span, got, want)
		}
	}
	// The hours from 9:00 to 12:00: 60 answers of 100 ms and 15 of 200 ms.
	h = read(shop, "90d")
	if got := short(h.Points[718]); h.StepSeconds != 10800 || len(h.Points) != 720 || got != `{"at":"2026-12-22T09:00:00Z","avgMs":120,"maxMs":900,"checks":120,"failed":45}` {
		t.Errorf("90d has %d steps of %d s, the last but one %s", len(h.Points), h.StepSeconds, got)
	}
	if h.Points[0].Checks != 0 {
		t.Errorf("the first step of 90d is %s", short(h.Points[0]))
	}
	if h := read(hourly, "7d"); h.StepSeconds != 7200 || len(h.Points) != 84 {
		t.Errorf("checked every 1801 s, 7d has %d steps of %d s", len(h.Points), h.StepSeconds)
	}
}

func TestEvents(t *testing.T) {
	e := newEnv(t)
	controller.SetRunning(t, true)
	id := e.at("shop", "web-1", "web-2")
	e.clock.Advance(200 * time.Minute)
	n := e.number(`SELECT n FROM monitors_monitors`)
	event := func(minute int, state, reason string, status int, fault string) {
		e.sql(`INSERT INTO monitors_changes (monitor, at, state, reason, status, fault) VALUES (?, ?, ?, ?, ?, ?)`,
			n, t0.Unix()+int64(minute)*60, state, check.Number(reason), status, fault)
	}
	for i := 1; i < 120; i++ {
		event(i, map[bool]string{true: "up", false: "down"}[i%2 == 0], map[bool]string{true: "", false: check.WrongStatus}[i%2 == 0], 503*(i%2), "")
	}
	event(120, "down", check.BadCertificate, 0, "wrong_name")
	event(140, "down", check.Timeout, 25, "") // the monitor waits for 10 s now
	event(150, "unmeasured", check.PlaceOffline, 0, "")
	event(190, "paused", "", 0, "")
	event(201, "up", "", 0, "") // from a clock that was ahead
	page := func(before *time.Time) controller.EventList {
		t.Helper()
		return get[controller.EventList](e, viewer, "monitor.events", controller.EventsInput{ID: id, Before: before})
	}
	first := page(nil)
	want := []string{
		`{"at":"2026-12-22T17:10:00Z","state":"paused","detail":"","seconds":600}`,
		`{"at":"2026-12-22T16:30:00Z","state":"unmeasured","detail":"the host it is checked from is offline","seconds":2400}`,
		`{"at":"2026-12-22T16:20:00Z","state":"down","detail":"no answer within 25 s","seconds":600}`,
		`{"at":"2026-12-22T16:00:00Z","state":"down","detail":"the certificate is for another name","seconds":1200}`,
		`{"at":"2026-12-22T15:59:00Z","state":"down","detail":"the server answered 503","seconds":60}`,
		`{"at":"2026-12-22T15:58:00Z","state":"up","detail":"","seconds":60}`,
	}
	for i, w := range want {
		if got := short(first.Events[i]); got != w {
			t.Errorf("event %d is %s, want %s", i, got, w)
		}
	}
	var all []controller.Event
	for list := first; ; list = page(list.Next) {
		all = append(all, list.Events...)
		if list.Next == nil {
			break
		}
		if len(list.Events) != 50 {
			t.Fatalf("a page has %d events", len(list.Events))
		}
	}
	if len(all) != 124 || all[123].State != "waiting" || !all[123].At.Equal(t0) {
		t.Errorf("the pages hold %d events, the last %s", len(all), short(all[len(all)-1]))
	}
	for i := 1; i < len(all); i++ {
		if gap := all[i-1].At.Sub(all[i].At); int(gap.Seconds()) != all[i].Seconds {
			t.Errorf("event %d lasted %d s, and the next one came %s later", i, all[i].Seconds, gap)
		}
	}
	between := first.Events[1].At.Add(time.Millisecond)
	if list := page(&between); !list.Events[0].At.Equal(first.Events[1].At) {
		t.Errorf("before %s the newest event is %s", between.Format(time.RFC3339Nano), short(list.Events[0]))
	}
	// A page that is just full is the last one.
	e.sql(`DELETE FROM monitors_changes WHERE at < ?`, all[49].At.Unix())
	if list := page(nil); len(list.Events) != 50 || list.Next != nil {
		t.Errorf("50 events answer %d and the next page %s", len(list.Events), short(list.Next))
	}
}

func TestAlerts(t *testing.T) {
	e := newEnv(t)
	now := t0.Unix()
	of := func(name, kind, state, level string, since, certificate int64) {
		id := e.at(name, "web-1", "web-2")
		e.sql(`UPDATE monitors_state SET cert_from = ?, cert_until = ? WHERE monitor = (SELECT n FROM monitors_monitors WHERE id = ?)`, now, certificate, id)
		e.sql(`INSERT INTO monitors_alerts (kind, ref, monitor, host_id, state, told, severity, level, detail, since, fired_at)
			SELECT ?1, id, n, host_id, ?2, ?2, severity, ?3, 'why', ?4, ?4 FROM monitors_monitors WHERE id = ?5`, kind, state, level, since, id)
	}
	const day = 86400
	of("a", "down", "firing", "", now-10, 0)
	of("b", "down", "firing", "certificate", now-11, 0)
	of("c", "certificate", "firing", "warning", now-12, now+13*day+3600)
	of("d", "certificate", "firing", "critical", now-13, now+day)
	of("e", "certificate", "firing", "critical", now-14, now+7201)
	of("f", "certificate", "firing", "ended", now-15, now-day)
	of("g", "down", "resolved", "", now-16, 0)
	of("h", "certificate", "resolved", "", now-day, now+90*day)
	of("i", "down", "resolved", "", now-day-1, 0)
	of("j", "certificate", "firing", "critical", now-17, now) // no pass has seen its end yet
	place := func(host, kind, state, level string, since int64) {
		e.sql(`INSERT INTO monitors_alerts (kind, ref, place_id, host_id, state, told, severity, level, detail, since, fired_at)
			VALUES (?1, ?2, nullif(?2, ''), nullif(?2, ''), ?3, ?3, 'critical', ?4, 'why', ?5, ?5)`, kind, host, state, level, since)
	}
	place("web-2", "cut_off", "firing", "cut_public", now-20)
	place("web-1", "no_result", "firing", "", now-21)
	place("", "no_result", "firing", "", now-22)
	place("ctl", "cut_off", "resolved", "cut_public", now-23)
	place("web-2", "no_result", "resolved", "", now-24)
	titles := func() (out []string) {
		for _, a := range get[controller.AlertList](e, admin, "alert.list", controller.NoInput{}).Alerts {
			out = append(out, fmt.Sprintf("%s %s %d: %s", a.State, a.HostName, a.Monitors, a.Title))
		}
		return out
	}
	want := []string{
		"firing web-1 1: a is down",
		"firing web-1 1: b has no valid certificate",
		"firing web-1 1: The certificate of c ends in 13 days",
		"firing web-1 1: The certificate of d ends in 1 day",
		"firing web-1 1: The certificate of e ends in 3 hours",
		"firing web-1 1: The certificate of f has ended",
		"firing web-1 1: The certificate of j has ended",
		"firing web-2 10: web-2 reaches no address on the internet",
		"firing web-1 0: Monitors checked from web-1 get no result",
		"firing  0: Monitors have no host that checks them",
		"resolved web-1 1: g is up again",
		"resolved ctl 0: ctl reaches its monitors again",
		"resolved web-2 10: The monitors checked from web-2 get results again",
		"resolved web-1 1: The certificate of h was renewed",
	}
	if got := titles(); !slices.Equal(got, want) {
		t.Errorf("the alerts are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	e.sql(`DELETE FROM monitors_alerts WHERE kind <> 'no_result'`)
	e.sql(`UPDATE monitors_alerts SET state = 'resolved'`)
	if got := titles(); !slices.Contains(got, "resolved  0: Every monitor has a host that checks it again") {
		t.Errorf("the resolved alerts are %q", got)
	}
}

func TestNotRunning(t *testing.T) {
	e := newEnv(t)
	id := e.at("shop", "web-1", "ctl")
	if e.list(admin).Running {
		t.Error("without the service the list says that checks run")
	}
	_, err := e.read(admin, "monitor.check", controller.CheckInput{IDs: []string{id}})
	e.wantErr(err, errcode.MonitorsNotRunning, "the controller runs no checks now, for instance while a restored backup waits for its release")
}
