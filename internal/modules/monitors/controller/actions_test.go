package controller_test

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/monitors"
	"github.com/darkraise/darkpanel/internal/modules/monitors/controller"
)

func TestCreate(t *testing.T) {
	e := newEnv(t)
	if p, err := e.plan("monitor.create", website("shop")); err != nil || lines(p)[1] != "  its first check runs when the controller checks again" {
		t.Errorf("while no checks run the plan says %q, %v", lines(p), err)
	}
	controller.SetRunning(t, true)
	p, err := e.plan("monitor.create", website("shop"))
	if err != nil {
		t.Fatal(err)
	}
	e.wantLines(p,
		"+ monitor shop: website https://shop.example.com/health?key=t0ken every 60 s from ctl, timeout 10 s, expects the status 200-299; "+
			"down after 3 failed, up after 2 passed checks; critical; belongs to no host",
		"  its first check runs at once",
		"  no notification channel takes its alerts",
		"  undone by deleting it, unless it is older than a day or was changed")
	v, err := e.apply(p)
	if err != nil || v.State != core.StateCompleted {
		t.Fatalf("apply: %v, %s, %+v", err, v.State, v.Error)
	}
	list := e.list(admin).Monitors
	if len(list) != 1 || list[0].Name != "shop" || list[0].State != "waiting" || list[0].Detail != "the first check runs now" ||
		!list[0].Since.Equal(t0) || !list[0].CreatedAt.Equal(t0) {
		t.Fatalf("the list holds %s", short(list))
	}
	want := controller.Definition{Name: "shop", Kind: "http", Target: "https://shop.example.com/health?key=t0ken", ExpectStatus: "200-299",
		IntervalSeconds: 60, TimeoutSeconds: 10, DownAfter: 3, UpAfter: 2, Severity: "critical", PlaceID: "ctl"}
	if got := e.details(admin, list[0].ID).Definition; got != want {
		t.Errorf("the settings are %+v, want %+v", got, want)
	}

	// A second one of that name, whatever its case.
	second := website("shop")
	second.Name = "SHOP"
	_, err = e.plan("monitor.create", second)
	e.wantFields(err, "/name: another monitor has this name")

	if v := e.undo(v.ID); v.State != core.StateReverted {
		t.Errorf("the undo ended %s, %+v", v.State, v.Error)
	}
	for _, table := range []string{"monitors", "state", "changes"} {
		if n := e.number(`SELECT count(*) FROM monitors_` + table); n != 0 {
			t.Errorf("after the undo monitors_%s holds %d rows", table, n)
		}
	}
}

// TestCreateKeepsEverySetting gives each setting a kind has another value than its default.
func TestCreateKeepsEverySetting(t *testing.T) {
	e := newEnv(t)
	for _, d := range []controller.Definition{
		{Kind: "http", Target: "https://shop.example.com/health", ExpectStatus: "200-204,401", ExpectText: "ok", NoRedirects: true, AcceptUntrusted: true, CertDays: 30},
		{Kind: "tcp", Target: "db.lan:5432"},
		{Kind: "tls", Target: "192.0.2.1:993", ServerName: "imap.example.com", AcceptUntrusted: true, CertDays: 30},
		{Kind: "ping", Target: "192.0.2.1"},
	} {
		d.Name, d.IntervalSeconds, d.TimeoutSeconds, d.DownAfter, d.UpAfter = d.Kind+" monitor", 300, 25, 7, 4
		d.Severity, d.HostID, d.PlaceID = "warning", "web-1", "web-2"
		if got := e.details(admin, e.add(d)).Definition; got != d {
			t.Errorf("a monitor was made as\n%+v\nand is\n%+v", d, got)
		}
	}
}

func TestCreateSaysWhoIsToldAndWhatWaits(t *testing.T) {
	e := newEnv(t)
	e.sql(`INSERT INTO core_host_groups (id, name, created_at) VALUES ('g', 'web', '2026-12-22T14:00:00Z')`)
	e.sql(`INSERT INTO core_host_group_members (group_id, host_id) VALUES ('g', 'web-1')`)
	e.channel("ops-phone", "")
	e.channel("web-team", "g")
	delete(e.agents, "web-2")
	in := controller.Definition{Name: "mail", Kind: "tls", Target: "mail.example.com:993", ServerName: "imap.example.com", AcceptUntrusted: true,
		IntervalSeconds: 3600, TimeoutSeconds: 30, DownAfter: 1, UpAfter: 5, CertDays: 1, Severity: "warning", HostID: "web-1", PlaceID: "web-2"}
	p, err := e.plan("monitor.create", in)
	if err != nil {
		t.Fatal(err)
	}
	e.wantLines(p,
		"+ monitor mail: certificate mail.example.com:993 every 3600 s from web-2, timeout 30 s, asks for the name imap.example.com, "+
			"accepts a certificate that is not trusted; down after 1 failed, up after 5 passed checks; warns 1 day before its certificate ends; "+
			"warning; belongs to web-1",
		"  web-2 is offline: nothing is measured until it is back",
		"  its alerts go to ops-phone and web-team",
		"  undone by deleting it, unless it is older than a day or was changed")
	in.HostID, in.Kind, in.Target, in.ServerName, in.AcceptUntrusted, in.CertDays = "", "tcp", "mail.example.com:993", "", false, 0
	if p, err = e.plan("monitor.create", in); err != nil {
		t.Fatal(err)
	}
	if got := lines(p); got[2] != "  its alerts go to ops-phone" {
		t.Errorf("a monitor of no host: %q", got[2])
	}
}

// TestWhoTakesCertificateWarnings shows that a critical monitor with a certificate sends warnings too, and that a plan
// and the list tell when nobody gets them.
func TestWhoTakesCertificateWarnings(t *testing.T) {
	e := newEnv(t)
	controller.SetRunning(t, true)
	e.channel("ops", "")
	e.sql(`UPDATE notify_channels SET min_severity = 'critical'`)
	of := func(kind, target, severity string) controller.Definition {
		return controller.Definition{Name: kind + " monitor", Kind: kind, Target: target, Severity: severity}
	}
	said := func(name string, in any) string {
		t.Helper()
		p, err := e.plan(name, in)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, l := range lines(p) {
			if strings.Contains(l, " go to ") || strings.Contains(l, "no notification channel") {
				out = append(out, strings.TrimSpace(l))
			}
		}
		return strings.Join(out, "; ")
	}
	// counts are the monitors whose alerts reach nobody, and those of which only the certificate warnings do not.
	counts := func() string {
		t.Helper()
		l := e.list(admin)
		return short([]*int{l.Untold, l.Unwarned})
	}
	const critical = "its alerts go to ops"
	for _, tt := range []struct {
		in     controller.Definition
		want   string
		counts string
	}{
		{of("http", "https://shop.example.com", ""), critical + "; no notification channel takes its certificate warnings", "[0,1]"},
		{of("http", "HTTPS://shop.example.com", ""), critical + "; no notification channel takes its certificate warnings", "[0,1]"},
		{of("tls", "mail.example.com:993", ""), critical + "; no notification channel takes its certificate warnings", "[0,1]"},
		{of("tls", "mail.example.com:993", "warning"), "no notification channel takes its alerts", "[1,0]"},
		{of("http", "http://nas.lan", ""), critical, "[0,0]"},
		{of("tcp", "db.lan:5432", ""), critical, "[0,0]"},
		{of("ping", "192.0.2.1", ""), critical, "[0,0]"},
	} {
		if got := said("monitor.create", tt.in); got != tt.want {
			t.Errorf("the plan of %+v says %q, want %q", tt.in, got, tt.want)
		}
		v, _ := e.run("monitor.create", tt.in)
		if got := counts(); got != tt.counts {
			t.Errorf("of %+v the list counts %s, want %s", tt.in, got, tt.counts)
		}
		e.undo(v.ID)
	}

	// A redirect can lead to a certificate as well, which is known once a check has seen it.
	e.add(of("http", "http://shop.example.com", ""))
	e.sql(`UPDATE monitors_state SET cert_until = 1`)
	if got := counts(); got != "[0,1]" {
		t.Errorf("of a monitor that is redirected to a certificate the list counts %s", got)
	}

	two := controller.AddInput{Monitors: []controller.Added{{Name: "a", Target: "https://a.example.com"}, {Name: "b", Target: "http://b.example.com"}}}
	if got := said("suggestion.add", two); got != "their alerts go to ops; no notification channel takes the certificate warnings of a" {
		t.Errorf("the plan of two says %q", got)
	}
	e.channel("mail", "")
	if got := said("suggestion.add", two); got != "their alerts go to mail and ops; the certificate warnings of a go to mail" {
		t.Errorf("with a channel that takes warnings the plan of two says %q", got)
	}
	if got := counts(); got != "[0,0]" {
		t.Errorf("with a channel that takes warnings the list counts %s", got)
	}
}

// wrapped is the module with something else around it: in place of an apply, after the check of an undo, and before the
// undo writes. What is nil leaves the module as it is.
type wrapped struct {
	core.Module
	apply   func(ctx context.Context, env core.Env, in json.RawMessage, apply func(core.Env) (json.RawMessage, error)) (json.RawMessage, error)
	checked func()
	inverse func()
}

func (w wrapped) Manifest() core.Manifest {
	man := w.Module.Manifest()
	for i, a := range man.Actions {
		h := &man.Actions[i].Handler
		if a.Handler.Apply != nil && w.apply != nil {
			h.Apply = func(ctx context.Context, env core.Env, in json.RawMessage) (json.RawMessage, error) {
				return w.apply(ctx, env, in, func(env core.Env) (json.RawMessage, error) { return a.Handler.Apply(ctx, env, in) })
			}
		}
		if a.Handler.UndoCheck != nil && w.checked != nil {
			h.UndoCheck = func(ctx context.Context, env core.Env, effects []core.Effect) error {
				err := a.Handler.UndoCheck(ctx, env, effects)
				w.checked()
				return err
			}
		}
		if a.Handler.Inverse != nil && w.inverse != nil {
			h.Inverse = func(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
				w.inverse()
				return a.Handler.Inverse(ctx, env, e)
			}
		}
	}
	return man
}

// journal does something of its own before or after what an effects journal does.
type journal struct {
	core.EffectJournal
	intended, making func()
}

func (j journal) Intend(ctx context.Context, e core.Effect, secret []byte) (int, error) {
	seq, err := j.EffectJournal.Intend(ctx, e, secret)
	j.intended()
	return seq, err
}

func (j journal) Made(ctx context.Context, seq int, resource string, post core.StateDoc) error {
	j.making()
	return j.EffectJournal.Made(ctx, seq, resource, post)
}

// cutOff runs a change that stops for good, as in a controller that is killed, before its commit or right after it. It
// wants the next start to say which, and answers the change then. meanwhile runs before that start.
func (e *env) cutOff(name string, in any, committed bool, meanwhile func()) core.ChangeView {
	e.Helper()
	working := e.engine
	defer func() { e.engine = working }()
	e.engine = e.start(wrapped{Module: monitors.Module(), apply: func(_ context.Context, env core.Env, _ json.RawMessage, apply func(core.Env) (json.RawMessage, error)) (json.RawMessage, error) {
		env.Effects = journal{env.Effects, func() {}, runtime.Goexit}
		_, _ = apply(env)
		runtime.Goexit()
		return nil, nil
	}})
	p, err := e.plan(name, in)
	if err != nil {
		e.Fatal(err)
	}
	found, writes := "verify passed", []string{}
	if !committed {
		found, writes = "verify failed: Internal error", []string{"INSERT", "UPDATE", "DELETE"}
	}
	for _, write := range writes {
		e.sql(`CREATE TRIGGER no_` + write + ` BEFORE ` + write + ` ON monitors_monitors BEGIN SELECT raise(ABORT, 'cut off'); END`)
	}
	v, err := e.apply(p)
	if err != nil || v.State != core.StateApplying {
		e.Fatalf("the change that was cut off: %v, %s, %+v", err, v.State, v.Error)
	}
	for _, write := range writes {
		e.sql(`DROP TRIGGER no_` + write)
	}
	meanwhile()
	if err := working.Recover(e.Context()); err != nil {
		e.Fatal(err)
	}
	v = e.settled(working, v.ID)
	if v.State != core.StateInterrupted || v.Error == nil || v.Error.Message != "interrupted by a restart during apply; "+found {
		e.Errorf("after the start %s of %s is %s, %+v, want %s", name, short(in), v.State, v.Error, found)
	}
	return v
}

func TestCutOffAfterTheCommit(t *testing.T) {
	e := newEnv(t)
	created := e.cutOff("monitor.create", website("shop"), true, func() {})
	list := e.list(admin).Monitors
	if len(list) != 1 {
		t.Fatalf("after the start there are the monitors %s", short(list))
	}
	id := list[0].ID
	edit := website("shop")
	edit.Target = "https://shop.example.org"
	updated := e.cutOff("monitor.update", controller.UpdateInput{ID: id, Definition: edit}, true, func() {})
	e.cutOff("monitor.pause", controller.PauseInput{IDs: []string{id}, Minutes: 5}, true, func() {})
	e.cutOff("monitor.pause", controller.PauseInput{IDs: []string{id}}, true, func() {})
	// A pause with an end can be over before the controller is back, and the service can have ended it already: one that
	// moved the end of another, and then one of its own.
	for range 2 {
		end := e.clock.Now().Add(5 * time.Minute).Unix()
		e.cutOff("monitor.pause", controller.PauseInput{IDs: []string{id}, Minutes: 5}, true, func() {
			e.clock.Advance(time.Hour)
			e.sql(`UPDATE monitors_monitors SET paused_at = NULL, paused_until = NULL`)
			e.sql(`UPDATE monitors_state SET state = 'waiting', since = ?`, end)
			e.sql(`INSERT INTO monitors_changes (monitor, at, state) SELECT n, ?, 'waiting' FROM monitors_monitors`, end)
		})
	}
	e.cutOff("monitor.pause", controller.PauseInput{IDs: []string{id}}, true, func() {})
	e.cutOff("monitor.resume", controller.ResumeInput{IDs: []string{id}}, true, func() {})
	// The undo of what was cut off works like any other.
	for _, change := range []core.ChangeView{updated, created} {
		if v := e.undo(change.ID); v.State != core.StateReverted {
			t.Errorf("the undo of %s ended %s, %+v", change.Action, v.State, v.Error)
		}
	}
	if n := len(e.list(admin).Monitors); n != 0 {
		t.Errorf("after the undo there are %d monitors", n)
	}
	e.cutOff("suggestion.add", controller.AddInput{Monitors: []controller.Added{{Name: "a", Target: "https://a.example.com"}, {Name: "b", Target: "https://b.example.com"}}}, true, func() {})
	e.cutOff("monitor.delete", controller.IDInput{ID: e.list(admin).Monitors[0].ID}, true, func() {})
}

// TestCutOffBeforeTheCommit shows that a change is not said to have happened when it did not: an admin would believe
// that the monitors are silent, or watched.
func TestCutOffBeforeTheCommit(t *testing.T) {
	e := newEnv(t)
	shop, silent, away := e.add(website("shop")), e.add(website("silent")), e.add(website("away"))
	e.run("monitor.pause", controller.PauseInput{IDs: []string{shop, silent}})
	e.run("monitor.resume", controller.ResumeInput{IDs: []string{shop}}) // so its history holds a pause, dated after now
	e.run("monitor.pause", controller.PauseInput{IDs: []string{away}, Minutes: 10080})
	edit := website("shop")
	edit.IntervalSeconds = 90
	before := short(e.list(admin))
	for _, tt := range []struct {
		name string
		in   any
	}{
		{"monitor.create", website("blog")},
		{"monitor.update", controller.UpdateInput{ID: shop, Definition: edit}},
		{"monitor.pause", controller.PauseInput{IDs: []string{shop}}},
		{"monitor.pause", controller.PauseInput{IDs: []string{shop}, Minutes: 60}},
		// Of a monitor that is paused already only the end would have moved.
		{"monitor.pause", controller.PauseInput{IDs: []string{silent}, Minutes: 60}},
		{"monitor.pause", controller.PauseInput{IDs: []string{away}, Minutes: 60}},
		{"monitor.pause", controller.PauseInput{IDs: []string{away}}},
		{"monitor.resume", controller.ResumeInput{IDs: []string{silent}}},
		{"monitor.delete", controller.IDInput{ID: shop}},
		{"suggestion.add", controller.AddInput{Monitors: []controller.Added{{Name: "a", Target: "https://a.example.com"}, {Name: "b", Target: "https://b.example.com"}}}},
	} {
		e.cutOff(tt.name, tt.in, false, func() {})
		if after := short(e.list(admin)); after != before {
			t.Fatalf("after %s was cut off the monitors are\n%s\nand were\n%s", tt.name, after, before)
		}
	}
	// Nor did it happen when the pause would be over by now.
	e.cutOff("monitor.pause", controller.PauseInput{IDs: []string{shop}, Minutes: 60}, false, func() { e.clock.Advance(2 * time.Hour) })
	e.cutOff("monitor.pause", controller.PauseInput{IDs: []string{away}, Minutes: 60}, false, func() { e.clock.Advance(2 * time.Hour) })
	// Another monitor of that name is not the one the change would have made.
	e.cutOff("monitor.create", website("ctl-1"), false, func() { e.fill("ctl", 1) })
}

// overtaken runs a change while something else happens between its last look at the monitors and its write, and wants
// it to fail with code and text and to hold no lock.
func (e *env) overtaken(name string, in any, meanwhile string, code errcode.Code, text string) {
	e.Helper()
	working := e.engine
	defer func() { e.engine = working }()
	e.engine = e.start(wrapped{Module: monitors.Module(), apply: func(_ context.Context, env core.Env, _ json.RawMessage, apply func(core.Env) (json.RawMessage, error)) (json.RawMessage, error) {
		env.Effects = journal{env.Effects, func() { e.sql(meanwhile) }, func() {}}
		return apply(env)
	}})
	p, err := e.plan(name, in)
	if err != nil {
		e.Fatal(err)
	}
	v, err := e.apply(p)
	if err != nil || v.State != core.StateFailed || v.Error.Code != string(code) || v.Error.Message != text {
		e.Errorf("%s ended %s, %+v, %v; want failed, %s: %s", name, v.State, v.Error, err, code, text)
	}
	if n := e.number(`SELECT count(*) FROM core_locks`); n != 0 {
		e.Errorf("%s holds %d locks", name, n)
	}
}

func TestOvertaken(t *testing.T) {
	e := newEnv(t)
	id := e.at("shop", "", "web-2")
	in := e.details(admin, id).Definition
	in.Name, in.PlaceID = "store", "web-1"
	e.overtaken("monitor.update", controller.UpdateInput{ID: id, Definition: in}, `DELETE FROM core_hosts WHERE id = 'web-2'`,
		errcode.PlanStateChanged, "shop changed since it was read")
	e.overtaken("monitor.create", website("blog"), `UPDATE monitors_monitors SET name = 'blog'`, errcode.InvalidInput, "the input is invalid")
	if list := e.list(admin).Monitors; len(list) != 1 || list[0].Name != "blog" {
		t.Errorf("afterwards there are the monitors %s", short(list))
	}
}

// TestNothingOvertakesAnUndo lets another admin change something between the check of an undo and what it writes. An undo
// that finds another state than it checked ends in needs_repair and keeps its locks, so one of the two has to wait.
func TestNothingOvertakesAnUndo(t *testing.T) {
	e := newEnv(t)
	created, ids := e.run("monitor.create", website("shop"))
	other, more := e.run("monitor.create", website("blog"))
	several, added := e.run("suggestion.add", controller.AddInput{Monitors: []controller.Added{{Name: "a", Target: "https://a.example.com"}, {Name: "b", Target: "https://b.example.com"}}})
	edit := func(id string, change func(*controller.Definition)) controller.UpdateInput {
		in := e.details(admin, id).Definition
		change(&in)
		return controller.UpdateInput{ID: id, Definition: in}
	}
	rename := func(id, name string) controller.UpdateInput {
		return edit(id, func(d *controller.Definition) { d.Name = name })
	}
	renamed := func() string {
		v, _ := e.run("monitor.update", rename(ids["shop"], "store"))
		return v.ID
	}
	slower := func(d *controller.Definition) { d.IntervalSeconds = 90 }
	for _, tt := range []struct {
		undone string
		change func() string
		name   string
		in     any
	}{
		{"a new name", renamed, "monitor.create", website("shop")},
		{"a new name", renamed, "monitor.update", rename(more["blog"], "shop")},
		{"a creation", func() string { return created.ID }, "monitor.update", edit(ids["shop"], slower)},
		{"a creation", func() string { return other.ID }, "monitor.delete", controller.IDInput{ID: more["blog"]}},
		{"several creations", func() string { return several.ID }, "monitor.update", edit(added["b"], slower)},
	} {
		id, working := tt.change(), *e
		overtake := func() {
			p, err := working.plan(tt.name, tt.in)
			if err == nil {
				_, err = working.apply(p)
			}
			if errcode.From(err).Code != errcode.LockHeld {
				t.Errorf("%s during the undo of %s: %v, want it to wait", tt.name, tt.undone, err)
			}
		}
		e.engine = e.start(wrapped{Module: monitors.Module(), inverse: overtake})
		if v := e.undo(id); v.State != core.StateReverted {
			t.Errorf("the undo of %s with a %s meanwhile ended %s, %+v", tt.undone, tt.name, v.State, v.Error)
		}
		e.engine = working.engine
	}

	// One that comes before the undo holds its locks closes the window of the undo.
	id := e.add(website("shop"))
	v, _ := e.run("monitor.update", rename(id, "store"))
	working := *e
	e.engine = e.start(wrapped{Module: monitors.Module(), checked: func() { working.run("monitor.create", website("shop")) }})
	_, err := e.engine.Undo(t.Context(), admin, v.ID, nil)
	if errcode.From(err).Code != errcode.UndoConflict {
		t.Errorf("the undo of a new name after another monitor took the former one: %v", err)
	}
	if v, err := e.engine.Change(t.Context(), v.ID); err != nil || v.State != core.StateCompleted || e.number(`SELECT count(*) FROM core_locks`) != 0 {
		t.Errorf("after the refused undo the change is %s, %v, and holds %d locks", v.State, err, e.number(`SELECT count(*) FROM core_locks`))
	}
	// It stays closed when that monitor is gone again.
	working.run("monitor.delete", controller.IDInput{ID: working.list(admin).Monitors[0].ID})
	if _, err := working.engine.Undo(t.Context(), admin, v.ID, nil); errcode.From(err).Code != errcode.UndoConflict {
		t.Errorf("the undo of a new name after the monitor that took the former one is gone: %v", err)
	}
}

func TestUndoCreate(t *testing.T) {
	e := newEnv(t)
	old, _ := e.run("monitor.create", website("old"))
	changed, ids := e.run("monitor.create", website("changed"))
	gone, _ := e.run("monitor.create", website("gone"))
	paused, more := e.run("monitor.create", website("paused"))
	for name, id := range more {
		ids[name] = id
	}

	edit := website("changed")
	edit.IntervalSeconds = 90
	e.run("monitor.update", controller.UpdateInput{ID: ids["changed"], Definition: edit})
	e.refusedUndo(changed.ID, "changed was changed since; edit or delete it instead")
	for _, m := range e.list(admin).Monitors {
		if m.Name == "gone" {
			e.run("monitor.delete", controller.IDInput{ID: m.ID})
		}
	}
	e.refusedUndo(gone.ID, "gone was deleted since")

	// A pause is no change of the settings.
	e.run("monitor.pause", controller.PauseInput{IDs: []string{ids["paused"]}})
	if v := e.undo(paused.ID); v.State != core.StateReverted {
		t.Errorf("the undo of a paused monitor ended %s, %+v", v.State, v.Error)
	}

	e.clock.Advance(24 * time.Hour)
	last, _ := e.run("monitor.create", website("last"))
	e.clock.Advance(time.Second)
	e.refusedUndo(old.ID, "old is older than a day and has a history; delete it instead")
	if v := e.undo(last.ID); v.State != core.StateReverted {
		t.Errorf("the undo of a young monitor ended %s, %+v", v.State, v.Error)
	}

	// An undo that began in time goes on after a restart, however long that took.
	cut, _ := e.run("monitor.create", website("cut"))
	dying := e.start(wrapped{Module: monitors.Module(), inverse: runtime.Goexit})
	if _, err := dying.Undo(t.Context(), admin, cut.ID, nil); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(20 * time.Second); e.number(`SELECT count(*) FROM core_effects WHERE state = 'undoing'`) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the undo that is to be cut off never began")
		}
	}
	e.clock.Advance(25 * time.Hour)
	if err := e.engine.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if v := e.settled(e.engine, cut.ID); v.State != core.StateReverted {
		t.Errorf("the undo that a restart cut off ended %s, %+v", v.State, v.Error)
	}
}

// stand puts a monitor into a state as the service that takes the checks leaves it, with a certificate and an alert.
func (e *env) stand(id, state string) {
	e.Helper()
	n := e.number(`SELECT n FROM monitors_monitors WHERE id = ?`, id)
	now := e.clock.Now().Unix()
	e.sql(`UPDATE monitors_state SET state = ?, settled = ?, since = ?, checked_at = ?, ms = 120, status = 200, failures = 0, successes = 4,
		cert_from = ?, cert_until = ?, cert_issuer = 'Test CA' WHERE monitor = ?`, state, state, now, now, now-86400, now+80*86400, n)
	e.sql(`INSERT INTO monitors_alerts (kind, ref, monitor, state, told, severity, level, detail, since, fired_at)
		VALUES ('down', ?1, ?2, 'firing', 'firing', 'critical', '', 'the connection was refused', ?3, ?3)`, id, n, now)
	e.sql(`INSERT INTO monitors_results (at, monitor, code, ms) VALUES (?, ?, 0, 120)`, now, n)
	e.sql(`INSERT OR REPLACE INTO monitors_changes (monitor, at, state) VALUES (?, ?, ?)`, n, now, state)
}

func TestUpdate(t *testing.T) {
	e := newEnv(t)
	controller.SetRunning(t, true)
	e.channel("ops-phone", "")
	id := e.add(website("shop"))
	e.stand(id, "down")
	rev := func() int { return e.number(`SELECT rev FROM monitors_monitors WHERE id = ?`, id) }

	// A new name, severity, host or pace is no news about the target.
	e.clock.Advance(time.Minute)
	kept := website("shop")
	kept.Name, kept.Severity, kept.HostID, kept.IntervalSeconds, kept.CertDays, kept.DownAfter, kept.UpAfter = "store", "warning", "web-1", 90, 30, 5, 1
	p, err := e.plan("monitor.update", controller.UpdateInput{ID: id, Definition: kept})
	if err != nil {
		t.Fatal(err)
	}
	e.wantLines(p,
		"- monitor shop: website https://shop.example.com/health?key=t0ken every 60 s from ctl, timeout 10 s, expects the status 200-299; "+
			"down after 3 failed, up after 2 passed checks; critical; belongs to no host",
		"+ monitor store: website https://shop.example.com/health?key=t0ken every 90 s from ctl, timeout 10 s, expects the status 200-299; "+
			"down after 5 failed, up after 1 passed checks; warns 30 days before its certificate ends; warning; belongs to web-1",
		"  its alerts go to ops-phone",
		"  undone by giving it the former settings back, unless it was changed again")
	first, err := e.apply(p)
	if err != nil || first.State != core.StateCompleted {
		t.Fatalf("%v, %+v", err, first.Error)
	}
	m := e.details(admin, id).Monitor
	if m.Name != "store" || m.State != "down" || m.Last == nil || m.Certificate == nil || rev() != 1 {
		t.Errorf("after an edit of the name the monitor is %s, rev %d", short(m), rev())
	}
	if n := e.number(`SELECT count(*) FROM monitors_alerts`); n != 1 {
		t.Errorf("after an edit of the name there are %d alerts, want 1", n)
	}

	// A new address starts it over.
	moved := kept
	moved.Target, moved.PlaceID = "https://shop.example.org", "web-2"
	if p, err = e.plan("monitor.update", controller.UpdateInput{ID: id, Definition: moved}); err != nil {
		t.Fatal(err)
	}
	if got := lines(p)[2:4]; !slices.Equal(got, []string{"  it starts over, and its alert ends without a message", "  its first check runs at once"}) {
		t.Errorf("the plan of a new address says %q", got)
	}
	second, err := e.apply(p)
	if err != nil || second.State != core.StateCompleted {
		t.Fatalf("%v, %+v", err, second.Error)
	}
	m = e.details(admin, id).Monitor
	if m.State != "waiting" || m.Last != nil || m.Run != nil || m.Certificate != nil || !m.Since.Equal(t0.Add(time.Minute)) || rev() != 2 {
		t.Errorf("after an edit of the address the monitor is %s, rev %d", short(m), rev())
	}
	if n := e.number(`SELECT count(*) FROM monitors_alerts`); n != 0 {
		t.Errorf("after an edit of the address there are %d alerts", n)
	}

	// The first edit cannot be undone any more, the second can.
	e.refusedUndo(first.ID, "store was changed since; edit or delete it instead")
	if v := e.undo(second.ID); v.State != core.StateReverted {
		t.Errorf("the undo ended %s, %+v", v.State, v.Error)
	}
	if d := e.details(admin, id).Definition; d.Target != kept.Target || d.PlaceID != "ctl" || rev() != 3 {
		t.Errorf("after the undo the settings are %+v, rev %d", d, rev())
	}
	if v := e.undo(first.ID); v.State != core.StateReverted {
		t.Errorf("the undo of the first edit ended %s, %+v", v.State, v.Error)
	}
	if d := e.details(admin, id).Definition; d.Name != "shop" || d.HostID != "" || d.IntervalSeconds != 60 || rev() != 3 {
		t.Errorf("after both undos the settings are %+v, rev %d", d, rev())
	}
}

// TestWhatStartsOver edits one setting after the other.
func TestWhatStartsOver(t *testing.T) {
	e := newEnv(t)
	ids := map[string]string{"http": e.add(website("shop")),
		"tls": e.add(controller.Definition{Name: "mail", Kind: "tls", Target: "mail.example.com:993"})}
	for _, tt := range []struct {
		kind, setting string
		set           func(*controller.Definition)
		over          bool
	}{
		{"http", "name", func(d *controller.Definition) { d.Name = "store" }, false},
		{"http", "interval", func(d *controller.Definition) { d.IntervalSeconds = 90 }, false},
		{"http", "down after", func(d *controller.Definition) { d.DownAfter = 4 }, false},
		{"http", "up after", func(d *controller.Definition) { d.UpAfter = 1 }, false},
		{"http", "certificate warning", func(d *controller.Definition) { d.CertDays = 30 }, false},
		{"http", "severity", func(d *controller.Definition) { d.Severity = "warning" }, false},
		{"http", "host", func(d *controller.Definition) { d.HostID = "web-1" }, false},
		{"http", "target", func(d *controller.Definition) { d.Target += "2" }, true},
		{"http", "status", func(d *controller.Definition) { d.ExpectStatus = "200" }, true},
		{"http", "text", func(d *controller.Definition) { d.ExpectText = "ok" }, true},
		{"http", "redirects", func(d *controller.Definition) { d.NoRedirects = true }, true},
		{"http", "accepted certificate", func(d *controller.Definition) { d.AcceptUntrusted = true }, true},
		{"http", "timeout", func(d *controller.Definition) { d.TimeoutSeconds = 11 }, true},
		{"http", "place", func(d *controller.Definition) { d.PlaceID = "web-2" }, true},
		{"tls", "server name", func(d *controller.Definition) { d.ServerName = "imap.example.com" }, true},
	} {
		id := ids[tt.kind]
		e.sql(`DELETE FROM monitors_alerts`)
		e.clock.Advance(time.Minute)
		e.stand(id, "up")
		rev := e.number(`SELECT rev FROM monitors_monitors WHERE id = ?`, id)
		in := e.details(admin, id).Definition
		tt.set(&in)
		e.run("monitor.update", controller.UpdateInput{ID: id, Definition: in})
		d := e.details(admin, id)
		if over := d.Monitor.State == "waiting"; over != tt.over || (d.Monitor.Last == nil) != tt.over || d.Definition != in ||
			(e.number(`SELECT rev FROM monitors_monitors WHERE id = ?`, id) > rev) != tt.over || (e.number(`SELECT count(*) FROM monitors_alerts`) == 0) != tt.over {
			t.Errorf("after an edit of the %s the monitor is %s", tt.setting, short(d))
		}
	}
}

func TestUpdateRefusals(t *testing.T) {
	e := newEnv(t)
	id := e.add(website("shop"))
	_, err := e.plan("monitor.update", controller.UpdateInput{ID: id, Definition: controller.Definition{Name: "shop", Kind: "ping", Target: "192.0.2.1"}})
	e.wantFields(err, "/kind: a monitor keeps its kind; add a new one")
	_, err = e.plan("monitor.update", controller.UpdateInput{ID: "nope", Definition: website("shop")})
	e.wantErr(err, errcode.NotFound, "no monitor nope")

	// Of two edits planned from one state the second has to be planned again.
	edit := func(seconds int) core.PlanView {
		in := website("shop")
		in.IntervalSeconds = seconds
		p, err := e.plan("monitor.update", controller.UpdateInput{ID: id, Definition: in})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	one, two := edit(90), edit(120)
	if _, err := e.apply(one); err != nil {
		t.Fatal(err)
	}
	if _, err := e.apply(two); errcode.From(err).Code != errcode.PlanStateChanged {
		t.Errorf("the second of two edits: %v", err)
	}
	// What is left out goes back to its default, and an edit that changes nothing says so.
	if got := lines(edit(90)); got[1] != "  nothing changes" {
		t.Errorf("the plan of the same settings says %q", got)
	}
}

func TestUndoUpdateWithoutItsHosts(t *testing.T) {
	e := newEnv(t)
	id := e.add(website("shop"))
	edit := func(change func(*controller.Definition)) string {
		in := e.details(admin, id).Definition
		change(&in)
		v, _ := e.run("monitor.update", controller.UpdateInput{ID: id, Definition: in})
		return v.ID
	}
	// The new place is gone, so the settings are not those of the edit.
	to := edit(func(d *controller.Definition) { d.PlaceID = "web-2" })
	e.sql(`DELETE FROM core_hosts WHERE id = 'web-2'`)
	e.refusedUndo(to, "shop was changed since; edit or delete it instead")

	// A host to go back to is gone.
	e.host("web-2")
	edit(func(d *controller.Definition) { d.PlaceID, d.HostID = "web-2", "web-1" })
	away := edit(func(d *controller.Definition) { d.PlaceID, d.HostID = "ctl", "" })
	e.sql(`DELETE FROM core_hosts WHERE id = 'web-1'`)
	e.refusedUndo(away, "a host of the former settings was deleted; edit shop instead")
	e.host("web-1")
	e.sql(`DELETE FROM core_hosts WHERE id = 'web-2'`)
	e.refusedUndo(away, "a host of the former settings was deleted; edit shop instead")
	e.host("web-2")
	if v := e.undo(away); v.State != core.StateReverted {
		t.Errorf("with both hosts back the undo ended %s, %+v", v.State, v.Error)
	}

	// Its name is taken.
	renamed := edit(func(d *controller.Definition) { d.Name = "store" })
	e.add(website("shop"))
	e.refusedUndo(renamed, "another monitor is named shop now; edit store instead")

	// The former place has no room left.
	full := edit(func(d *controller.Definition) { d.PlaceID = "ctl" })
	e.fill("web-2", 200)
	_, err := e.engine.Undo(t.Context(), admin, full, nil)
	e.wantErr(err, errcode.MonitorsLimit, "web-2 checks 200 monitors already, the most for one host; choose another host to check from")
}

// fill stores n monitors that place checks.
func (e *env) fill(place string, n int) {
	e.Helper()
	e.sql(`WITH RECURSIVE i(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM i WHERE x < ?)
		INSERT INTO monitors_monitors (id, name, kind, target, server_name, expect_status, expect_text, no_redirects, accept_untrusted, interval_s,
		timeout_s, down_after, up_after, cert_days, severity, place_id, created_at, updated_at)
		SELECT ? || '-' || x, ? || '-' || x, 'ping', '192.0.2.1', '', '', '', 0, 0, 60, 10, 3, 2, 0, 'critical', ?, 0, 0 FROM i`, n, place, place, place)
	e.sql(`INSERT INTO monitors_state (monitor, state, since) SELECT n, 'waiting', 0 FROM monitors_monitors WHERE created_at = 0
		AND n NOT IN (SELECT monitor FROM monitors_state)`)
}

func TestPause(t *testing.T) {
	e := newEnv(t)
	_, ids := e.run("suggestion.add", controller.AddInput{Monitors: []controller.Added{
		{Name: "a", Target: "https://a.example.com"}, {Name: "b", Target: "https://b.example.com"}, {Name: "c", Target: "https://c.example.com"}}})
	a, b, c := ids["a"], ids["b"], ids["c"]
	e.stand(a, "down")
	e.stand(b, "down")
	e.clock.Advance(time.Minute)

	p, err := e.plan("monitor.pause", controller.PauseInput{IDs: []string{a, b, c, a}, Minutes: 60})
	if err != nil {
		t.Fatal(err)
	}
	e.wantLines(p, "+ a: paused for 1 hour", "+ b: paused for 1 hour", "+ c: paused for 1 hour",
		"  2 firing alerts end without a message", "  undone by resuming what this pauses")
	if v, err := e.apply(p); err != nil || v.State != core.StateCompleted {
		t.Fatalf("%v, %+v", err, v.Error)
	}
	at := t0.Add(time.Minute)
	for _, m := range e.list(admin).Monitors {
		if m.State != "paused" || m.PausedUntil == nil || !m.PausedUntil.Equal(at.Add(time.Hour)) || !m.Since.Equal(at) || m.Detail != "" || m.Run != nil {
			t.Errorf("a paused monitor is %s", short(m))
		}
	}
	if m := e.details(admin, a).Monitor; m.Last == nil || m.Certificate == nil {
		t.Errorf("a paused monitor forgot what its last check found: %s", short(m))
	}
	if n, sent := e.number(`SELECT count(*) FROM monitors_alerts`), e.number(`SELECT count(*) FROM notify_events`); n != 0 || sent != 0 {
		t.Errorf("after the pause there are %d alerts and %d messages", n, sent)
	}

	// A second pause moves the end, and an edit of what is checked leaves a paused monitor paused.
	e.clock.Advance(time.Minute)
	if p, err = e.plan("monitor.pause", controller.PauseInput{IDs: []string{a}}); err != nil {
		t.Fatal(err)
	}
	e.wantLines(p, "+ a: paused already, now until somebody resumes it", "  undone by resuming what this pauses")
	if _, err := e.apply(p); err != nil {
		t.Fatal(err)
	}
	edit := e.details(admin, a).Definition
	edit.Target = "https://a.example.org"
	if p, err = e.plan("monitor.update", controller.UpdateInput{ID: a, Definition: edit}); err != nil {
		t.Fatal(err)
	}
	if got := lines(p)[2:4]; !slices.Equal(got, []string{"  it starts over once it is resumed", "  no notification channel takes its alerts"}) {
		t.Errorf("the plan of an edit of a paused monitor says %q", got)
	}
	if _, err := e.apply(p); err != nil {
		t.Fatal(err)
	}
	if m := e.details(admin, a).Monitor; m.State != "paused" || m.PausedUntil != nil || !m.Since.Equal(at) || m.Last != nil || m.Certificate != nil {
		t.Errorf("after an edit the paused monitor is %s", short(m))
	}
	if n := e.number(`SELECT paused_at FROM monitors_monitors WHERE id = ?`, a); int64(n) != at.Unix() {
		t.Errorf("the second pause moved the start of the pause by %d s", int64(n)-at.Unix())
	}

	e.run("monitor.resume", controller.ResumeInput{IDs: []string{a, b}})
	for _, id := range []string{a, b} {
		if m := e.details(admin, id).Monitor; m.State != "waiting" || m.PausedUntil != nil || m.Last != nil || m.Certificate != nil {
			t.Errorf("a resumed monitor is %s", short(m))
		}
	}
	// Resuming one that is not paused changes nothing.
	changes := e.number(`SELECT count(*) FROM monitors_changes`)
	if p, err = e.plan("monitor.resume", controller.ResumeInput{IDs: []string{b}}); err != nil {
		t.Fatal(err)
	}
	e.wantLines(p, "  b: is not paused and stays as it is", "  undone by pausing what this resumes")
	if _, err := e.apply(p); err != nil {
		t.Fatal(err)
	}
	if n := e.number(`SELECT count(*) FROM monitors_changes`); n != changes {
		t.Errorf("resuming a monitor that is not paused noted %d changes of state", n-changes)
	}

	_, err = e.plan("monitor.pause", controller.PauseInput{IDs: []string{c}, Minutes: 4})
	e.wantFields(err, "/minutes: 5 to 10080")
	_, err = e.plan("monitor.pause", controller.PauseInput{IDs: []string{c}, Minutes: 10081})
	e.wantFields(err, "/minutes: 5 to 10080")
	_, err = e.plan("monitor.pause", controller.PauseInput{IDs: []string{}})
	e.wantFields(err, "/ids: 1 to 200 monitors")
	_, err = e.plan("monitor.resume", controller.ResumeInput{IDs: slices.Repeat([]string{c}, 201)})
	e.wantFields(err, "/ids: 1 to 200 monitors")
	_, err = e.plan("monitor.pause", controller.PauseInput{IDs: []string{c, "nope"}})
	e.wantErr(err, errcode.NotFound, "no monitor nope")
}

// TestResumeSaysWhatHoldsTheChecksUp shows that a plan promises no check that will not come.
func TestResumeSaysWhatHoldsTheChecksUp(t *testing.T) {
	e := newEnv(t)
	a, b, gone, awake := e.add(website("a")), e.add(website("b")), e.at("gone", "", "web-2"), e.add(website("awake"))
	e.run("monitor.pause", controller.PauseInput{IDs: []string{a, b, gone}})
	e.sql(`DELETE FROM core_hosts WHERE id = 'web-2'`)
	const noHost = "+ gone: resumed; the host it was checked from was deleted, so nothing is measured until another one is chosen"
	const compensated = "  undone by pausing what this resumes"
	for _, tt := range []struct {
		ids  []string
		want []string
	}{
		{[]string{a, b, gone, awake}, []string{"+ a: checked again", "+ b: checked again", noHost, "  awake: is not paused and stays as it is",
			"  their first checks run when the controller checks again", compensated}},
		{[]string{a, gone}, []string{"+ a: checked again", noHost, "  its first check runs when the controller checks again", compensated}},
		{[]string{gone}, []string{noHost, compensated}},
	} {
		p, err := e.plan("monitor.resume", controller.ResumeInput{IDs: tt.ids})
		if err != nil {
			t.Fatal(err)
		}
		e.wantLines(p, tt.want...)
	}
	controller.SetRunning(t, true)
	p, err := e.plan("monitor.resume", controller.ResumeInput{IDs: []string{a, gone}})
	if err != nil {
		t.Fatal(err)
	}
	e.wantLines(p, "+ a: checked again", noHost, compensated)
}

// TestLengthOfAPause shows how a plan says for how long.
func TestLengthOfAPause(t *testing.T) {
	e := newEnv(t)
	id := e.add(website("shop"))
	for minutes, want := range map[int]string{0: "until somebody resumes it", 5: "for 5 minutes", 60: "for 1 hour", 90: "for 90 minutes",
		240: "for 4 hours", 1440: "for 1 day", 10080: "for 7 days"} {
		p, err := e.plan("monitor.pause", controller.PauseInput{IDs: []string{id}, Minutes: minutes})
		if err != nil || lines(p)[0] != "+ shop: paused "+want {
			t.Errorf("a pause of %d minutes is planned as %q, %v", minutes, lines(p), err)
		}
	}
}

// TestChangeAfterAClockThatWasAhead shows that a change is dated by the clock, however late one before it was dated.
func TestChangeAfterAClockThatWasAhead(t *testing.T) {
	e := newEnv(t)
	id := e.add(website("shop"))
	e.sql(`INSERT INTO monitors_changes (monitor, at, state) VALUES (1, ?, 'up')`, t0.Unix()+3600)
	e.clock.Advance(time.Minute)
	e.run("monitor.pause", controller.PauseInput{IDs: []string{id}})
	if n := e.number(`SELECT since FROM monitors_state`); int64(n) != t0.Unix()+60 {
		t.Errorf("the pause is dated %d s after the start, want 60", int64(n)-t0.Unix())
	}
}

// TestPauseKeepsTheUndoOfAnEdit shows that a pause and an edit do not stand in each other's way.
func TestPauseKeepsTheUndoOfAnEdit(t *testing.T) {
	e := newEnv(t)
	id := e.add(website("shop"))
	in := website("shop")
	in.Target = "https://shop.example.org"
	edit, _ := e.run("monitor.update", controller.UpdateInput{ID: id, Definition: in})
	e.run("monitor.pause", controller.PauseInput{IDs: []string{id}, Minutes: 60})
	if v := e.undo(edit.ID); v.State != core.StateReverted {
		t.Fatalf("the undo ended %s, %+v", v.State, v.Error)
	}
	if d := e.details(admin, id); d.Monitor.State != "paused" || d.Monitor.PausedUntil == nil || d.Definition.Target != website("shop").Target {
		t.Errorf("after the undo the monitor is %s", short(d))
	}
}

func TestDelete(t *testing.T) {
	e := newEnv(t)
	id := e.add(website("shop"))
	other := e.add(website("other"))
	e.stand(id, "down")
	e.stand(other, "down")
	n := e.number(`SELECT n FROM monitors_monitors WHERE id = ?`, id)
	for _, table := range []string{"hours (monitor, hour, checks, failed)", "days (monitor, day, up_s, down_s, unmeasured_s, paused_s)"} {
		e.sql(`INSERT INTO monitors_`+table+` VALUES (?, 1, 2, 0`+strings.Repeat(", 0", strings.Count(table, ",")-3)+`)`, n)
	}
	if p, err := e.plan("monitor.delete", controller.IDInput{ID: id}); err != nil || lines(p)[1] != "- with its history" {
		t.Errorf("the plan for a young monitor says %q, %v", lines(p), err)
	}
	e.sql(`INSERT INTO monitors_alerts (kind, ref, monitor, state, told, severity, level, detail, since, fired_at)
		SELECT 'certificate', ref, monitor, state, told, severity, 'warning', detail, since, fired_at FROM monitors_alerts WHERE monitor = ?`, n)
	if p, err := e.plan("monitor.delete", controller.IDInput{ID: id}); err != nil || lines(p)[2] != "  its 2 alerts end without a message" {
		t.Errorf("the plan for a monitor with two alerts says %q, %v", lines(p), err)
	}
	e.sql(`UPDATE monitors_alerts SET state = 'resolved' WHERE kind = 'certificate'`)
	e.clock.Advance(41*24*time.Hour + time.Hour)
	p, err := e.plan("monitor.delete", controller.IDInput{ID: id})
	if err != nil {
		t.Fatal(err)
	}
	e.wantLines(p,
		"- monitor shop: website https://shop.example.com/health?key=t0ken every 60 s from ctl, timeout 10 s, expects the status 200-299; "+
			"down after 3 failed, up after 2 passed checks; critical; belongs to no host",
		"- with its history of 41 days",
		"  its alert ends without a message")
	if p.Confirmation != "shop" {
		t.Errorf("the phrase to type is %q", p.Confirmation)
	}
	if _, err := e.engine.Apply(t.Context(), admin, p.PlanID, core.ApplyOptions{}); errcode.From(err).Code != errcode.PlanConfirmationNeeded {
		t.Errorf("without the phrase: %v", err)
	}
	if v, err := e.apply(p); err != nil || v.State != core.StateCompleted {
		t.Fatalf("%v, %+v", err, v.Error)
	}
	for table, left := range map[string]int{"monitors": 1, "state": 1, "results": 1, "alerts": 1, "changes": 1, "hours": 0, "days": 0} {
		if got := e.number(`SELECT count(*) FROM monitors_` + table); got != left {
			t.Errorf("monitors_%s holds %d rows, want %d", table, got, left)
		}
	}
	if sent := e.number(`SELECT count(*) FROM notify_events`); sent != 0 {
		t.Errorf("the deletion sent %d messages", sent)
	}
	_, err = e.plan("monitor.delete", controller.IDInput{ID: id})
	e.wantErr(err, errcode.NotFound, "no monitor "+id)
	// Its key is never used again.
	if e.add(website("next")); e.number(`SELECT max(n) FROM monitors_monitors`) != 3 {
		t.Error("a new monitor got the key of a deleted one")
	}
}

func TestAddSuggestions(t *testing.T) {
	e := newEnv(t)
	controller.SetRunning(t, true)
	e.sql(`INSERT INTO core_host_groups (id, name, created_at) VALUES ('g', 'web', '2026-12-22T14:00:00Z')`)
	e.sql(`INSERT INTO core_host_group_members (group_id, host_id) VALUES ('g', 'web-1')`)
	e.channel("web-team", "g")
	var in controller.AddInput
	in.PlaceID = "web-2"
	for i := range 5 {
		in.Monitors = append(in.Monitors, controller.Added{Name: fmt.Sprintf("s%d", i), Target: fmt.Sprintf("https://s%d.example.com/", i)})
	}
	in.Monitors[1].HostID, in.Monitors[1].ExpectStatus, in.Monitors[1].AcceptUntrusted = "web-1", "200-299, 401,403", true
	p, err := e.plan("suggestion.add", in)
	if err != nil {
		t.Fatal(err)
	}
	const rest = "every 60 s from web-2, timeout 10 s, expects the status "
	const end = "; down after 3 failed, up after 2 passed checks; critical; belongs to "
	e.wantLines(p,
		"+ monitor s0: website https://s0.example.com/ "+rest+"200-299"+end+"no host",
		"+ monitor s1: website https://s1.example.com/ "+rest+"200-299,401,403, accepts a certificate that is not trusted"+end+"web-1",
		"+ monitor s2: website https://s2.example.com/ "+rest+"200-299"+end+"no host",
		"+ monitor s3: website https://s3.example.com/ "+rest+"200-299"+end+"no host",
		"+ monitor s4: website https://s4.example.com/ "+rest+"200-299"+end+"no host",
		"  their first checks run at once",
		"  no notification channel takes the alerts of s0, s2, s3 and s4",
		"  the alerts of s1 go to web-team",
		"  undone by deleting them, unless they are older than a day or one was changed")
	v, err := e.apply(p)
	if err != nil || v.State != core.StateCompleted {
		t.Fatalf("%v, %+v", err, v.Error)
	}
	if n := e.number(`SELECT count(*) FROM core_effects WHERE resource = 'monitors.suggestion:' || change_id`); n != 1 {
		t.Errorf("the change has %d effects of its own, want one for all five", n)
	}
	list := e.list(admin)
	if len(list.Monitors) != 5 || len(list.Places) != 1 || list.Places[0].ID != "web-2" || list.Places[0].Monitors != 5 {
		t.Errorf("the list is %s", short(list))
	}

	// Of a long list only the first names are said.
	long := controller.AddInput{}
	for i := range 8 {
		long.Monitors = append(long.Monitors, controller.Added{Name: fmt.Sprintf("n%d", i), Target: "https://n.example.com"})
	}
	long.Monitors[0].HostID = "web-1"
	if p, err = e.plan("suggestion.add", long); err != nil {
		t.Fatal(err)
	}
	if got := lines(p)[10]; got != "  no notification channel takes the alerts of n1, n2, n3, n4, n5 and 2 more" {
		t.Errorf("the plan of eight says %q", got)
	}

	// One name that is taken refuses all.
	again := controller.AddInput{Monitors: []controller.Added{{Name: "new", Target: "https://new.example.com"}, {Name: "S1", Target: "https://x.example.com"}}}
	_, err = e.plan("suggestion.add", again)
	e.wantFields(err, "/monitors/1/name: another monitor has this name")
	again = controller.AddInput{PlaceID: "nope", Monitors: []controller.Added{{Name: "new", Target: "new.example.com"}, {Name: "New", Target: "https://x.example.com"}}}
	_, err = e.plan("suggestion.add", again)
	e.wantFields(err, "/placeId: there is no such host", "/monitors/0/target: must begin with http:// or https://",
		"/monitors/1/name: another of these monitors has this name")
	_, err = e.plan("suggestion.add", controller.AddInput{Monitors: []controller.Added{}})
	e.wantFields(err, "/monitors: 1 to 100 monitors")
	_, err = e.plan("suggestion.add", controller.AddInput{Monitors: slices.Repeat([]controller.Added{{Name: "x", Target: "https://x.example.com"}}, 101)})
	e.wantFields(err, "/monitors: 1 to 100 monitors")

	// The undo takes all five back, or none once one was changed.
	for _, m := range list.Monitors {
		e.stand(m.ID, "up")
	}
	first := list.Monitors[0]
	edit := e.details(admin, first.ID).Definition
	edit.DownAfter = 4
	changed, _ := e.run("monitor.update", controller.UpdateInput{ID: first.ID, Definition: edit})
	e.refusedUndo(v.ID, "s0 was changed since; edit or delete it instead")
	e.undo(changed.ID)
	if v := e.undo(v.ID); v.State != core.StateReverted || len(e.list(admin).Monitors) != 0 {
		t.Errorf("the undo ended %s, %+v", v.State, v.Error)
	}
	if n := e.number(`SELECT count(*) FROM monitors_results`); n != 0 {
		t.Errorf("the undo left %d results", n)
	}
}

func TestDefinitionRules(t *testing.T) {
	e := newEnv(t)
	e.host("pending")
	e.sql(`UPDATE core_hosts SET state = 'pending' WHERE id = 'pending'`)
	e.host("revoked")
	e.sql(`UPDATE core_hosts SET state = 'revoked' WHERE id = 'revoked'`)
	e.host("off")
	e.sql(`UPDATE core_module_state SET enabled = 0 WHERE host_id = 'off'`)
	e.host("older")
	e.sql(`UPDATE core_hosts SET agent_version = '1.0.0' WHERE id = 'older'`)
	e.host("new")
	e.sql(`DELETE FROM core_module_state WHERE host_id IN ('older', 'new')`)

	base := map[string]controller.Definition{
		"http": {Name: "m", Kind: "http", Target: "https://shop.example.com"},
		"tcp":  {Name: "m", Kind: "tcp", Target: "db.lan:5432"},
		"tls":  {Name: "m", Kind: "tls", Target: "mail.example.com:993"},
		"ping": {Name: "m", Kind: "ping", Target: "192.0.2.1"},
	}
	const name = "/name: 1 to 64 letters from A to Z, digits, spaces, dots, underscores or hyphens, starting with a letter or digit"
	const timeout = "/timeoutSeconds: 1 to 30, and shorter than the interval"
	tests := []struct {
		kind string
		set  func(*controller.Definition)
		want []string // none when it is accepted
	}{
		{"http", func(d *controller.Definition) { d.Name = strings.Repeat("a", 64) }, nil},
		{"http", func(d *controller.Definition) { d.Name = strings.Repeat("a", 65) }, []string{name}},
		{"http", func(d *controller.Definition) { d.Name = "" }, []string{name}},
		{"http", func(d *controller.Definition) { d.Name = ".hidden" }, []string{name}},
		{"http", func(d *controller.Definition) { d.Name = "a\nb" }, []string{name}},
		{"http", func(d *controller.Definition) {
			d.Target = "https://" + strings.Repeat("a", 60) + ".example.com/" + strings.Repeat("b", 2048)
		},
			[]string{"/target: at most 2048 characters"}},
		{"http", func(d *controller.Definition) { d.Target = "http://169.254.169.254/latest" },
			[]string{"/target: no monitor may check 169.254.169.254: link-local, multicast and cloud metadata addresses are refused"}},
		{"http", func(d *controller.Definition) { d.Target = "https://u:p@shop.example.com" },
			[]string{"/target: leave out the user name and the password"}},
		{"tcp", func(d *controller.Definition) { d.Target = "db.lan" }, []string{"/target: must be a host and a port, such as shop.example.com:443"}},
		{"ping", func(d *controller.Definition) { d.Target = "192.0.2.1:80" },
			[]string{"/target: the host must be a name of letters, digits, hyphens and underscores, or an IP address"}},
		{"http", func(d *controller.Definition) { d.ExpectStatus = "200-299,600" },
			[]string{"/expectStatus: codes or ranges from 100 to 599, such as 200-299,401"}},
		{"http", func(d *controller.Definition) { d.ExpectText = strings.Repeat("x", 201) }, []string{"/expectText: at most 200 bytes"}},
		{"http", func(d *controller.Definition) { d.IntervalSeconds = 29 }, []string{"/intervalSeconds: 30 to 3600"}},
		{"http", func(d *controller.Definition) { d.IntervalSeconds = 3601 }, []string{"/intervalSeconds: 30 to 3600"}},
		{"http", func(d *controller.Definition) { d.IntervalSeconds, d.TimeoutSeconds = 30, 29 }, nil},
		{"http", func(d *controller.Definition) { d.IntervalSeconds, d.TimeoutSeconds = 30, 30 }, []string{timeout}},
		{"http", func(d *controller.Definition) { d.TimeoutSeconds = 31 }, []string{timeout}},
		{"http", func(d *controller.Definition) { d.TimeoutSeconds = -1 }, []string{timeout}},
		{"http", func(d *controller.Definition) { d.DownAfter = 11 }, []string{"/downAfter: 1 to 10"}},
		{"http", func(d *controller.Definition) { d.DownAfter = -1 }, []string{"/downAfter: 1 to 10"}},
		{"http", func(d *controller.Definition) { d.UpAfter = 6 }, []string{"/upAfter: 1 to 5"}},
		{"http", func(d *controller.Definition) { d.CertDays = 90 }, nil},
		{"tls", func(d *controller.Definition) { d.CertDays = 91 }, []string{"/certDays: 1 to 90"}},
		{"tls", func(d *controller.Definition) { d.CertDays = -1 }, []string{"/certDays: 1 to 90"}},
		{"http", func(d *controller.Definition) { d.Severity = "warning" }, nil},
		{"http", func(d *controller.Definition) { d.Severity = "info" }, []string{"/severity: must be one of warning, critical"}},
		// A setting that the kind does not use.
		{"tcp", func(d *controller.Definition) { d.CertDays = 20 }, []string{"/certDays: is only for websites and certificates"}},
		{"ping", func(d *controller.Definition) { d.CertDays = 20 }, []string{"/certDays: is only for websites and certificates"}},
		{"ping", func(d *controller.Definition) { d.AcceptUntrusted = true }, []string{"/acceptUntrusted: is only for websites and certificates"}},
		{"tcp", func(d *controller.Definition) { d.ExpectStatus, d.ExpectText, d.NoRedirects = "200", "ok", true },
			[]string{"/expectStatus: is only for websites", "/expectText: is only for websites", "/noRedirects: is only for websites"}},
		{"http", func(d *controller.Definition) { d.ServerName = "x" }, []string{"/serverName: is only for certificates"}},
		{"tls", func(d *controller.Definition) { d.ServerName = "a b" },
			[]string{"/serverName: must be a name of letters, digits, hyphens and underscores, or an IP address"}},
		// The hosts.
		{"http", func(d *controller.Definition) { d.HostID = "off" }, nil},
		{"http", func(d *controller.Definition) { d.HostID = "nope" }, []string{"/hostId: there is no such host"}},
		{"http", func(d *controller.Definition) { d.PlaceID = "nope" }, []string{"/placeId: there is no such host"}},
		{"http", func(d *controller.Definition) { d.PlaceID = "pending" }, []string{"/placeId: pending is not enrolled yet"}},
		{"http", func(d *controller.Definition) { d.PlaceID = "revoked" }, []string{"/placeId: revoked was revoked"}},
		{"http", func(d *controller.Definition) { d.PlaceID = "off" }, []string{"/placeId: the monitors module is off on off"}},
		{"http", func(d *controller.Definition) { d.PlaceID = "older" },
			[]string{"/placeId: the agent of older does not know the monitors module; update it"}},
		{"http", func(d *controller.Definition) { d.PlaceID = "new" }, []string{"/placeId: new has not connected yet"}},
		// All at once.
		{"http", func(d *controller.Definition) {
			d.Name, d.Target, d.IntervalSeconds, d.UpAfter, d.HostID, d.PlaceID = "", "ftp://x", 1, 9, "nope", "off"
		}, []string{name, "/target: must begin with http:// or https://", "/intervalSeconds: 30 to 3600", "/upAfter: 1 to 5",
			"/hostId: there is no such host", "/placeId: the monitors module is off on off"}},
	}
	for _, tt := range tests {
		in := base[tt.kind]
		tt.set(&in)
		_, err := e.plan("monitor.create", in)
		if tt.want != nil {
			e.wantFields(err, tt.want...)
		} else if err != nil {
			t.Errorf("%+v is refused: %v %+v", in, err, errcode.From(err).Fields)
		}
	}

	limits := func(in any, name, want string) {
		t.Helper()
		_, err := e.plan(name, in)
		if want == "" && err == nil {
			return
		}
		e.wantErr(err, errcode.MonitorsLimit, want)
	}
	two := controller.AddInput{PlaceID: "web-1", Monitors: []controller.Added{{Name: "x", Target: "https://x.example.com"}, {Name: "y", Target: "https://y.example.com"}}}
	in := base["http"]
	in.PlaceID = "web-1"
	e.fill("web-1", 199)
	limits(in, "monitor.create", "")
	limits(two, "suggestion.add", "web-1 checks 199 monitors already, and one host checks 200 at most; add up to 1, or choose another host to check from")
	id := e.add(in)
	in.Name = "n"
	limits(in, "monitor.create", "web-1 checks 200 monitors already, the most for one host; choose another host to check from")
	in.Name = "m"
	limits(controller.UpdateInput{ID: id, Definition: in}, "monitor.update", "") // it is one of the 200 itself
	e.fill("web-2", 200)
	in.PlaceID = "web-2"
	limits(controller.UpdateInput{ID: id, Definition: in}, "monitor.update", "web-2 checks 200 monitors already, the most for one host; choose another host to check from")
	e.fill("ctl", 99)
	in.Name, in.PlaceID, two.PlaceID = "n", "", ""
	limits(two, "suggestion.add", "the fleet has 499 monitors, and Darkpanel keeps 500 at most; add up to 1")
	e.add(in)
	in.Name = "o"
	limits(in, "monitor.create", "the fleet has 500 monitors, the most Darkpanel keeps")
}

// TestChangesLeaveTheirTrace shows that a change keeps the address as it was typed, for admins, and that no error
// repeats it.
func TestChangesLeaveTheirTrace(t *testing.T) {
	e := newEnv(t)
	in := website("shop")
	in.ExpectText = "w0rd"
	e.run("monitor.create", in)
	entries, _, err := e.audit.List(t.Context(), core.AuditQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || !strings.Contains(string(entries[0].Input), "t0ken") || !strings.Contains(string(entries[0].Input), "w0rd") {
		t.Errorf("the creation left %s", short(entries))
	}
	for _, target := range []string{"https://shop.example.com:99999/t0ken", "https://a b/t0ken", "ftp://x/t0ken", "https://x/#t0ken", "https://u:t0ken@x/"} {
		bad := website("bad")
		bad.Target = target
		if _, err := e.plan("monitor.create", bad); err == nil || strings.Contains(short(errcode.From(err)), "t0ken") {
			t.Errorf("%s answers %v %s", target, err, short(errcode.From(err)))
		}
	}
}

var _ core.HostDirectory = coretest.MapHosts{}
