package controller_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/backup"
	"github.com/darkraise/darkpanel/internal/controller/quarantine"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
)

// hostReads answers a watcher's reads for the rig's agents: a run list with
// nothing in it, and the repository list of the agent itself.
type hostReads struct {
	*hostDispatch
	module string // the module flag of the run list; "" is on
	// read runs once a host answered its repository list and before the
	// watcher has the answer.
	read func()
	// answer replaces the repository list a host answered.
	answer func() (json.RawMessage, error)
}

func (d *hostReads) Read(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
	e, err := d.agent(host)
	if err != nil {
		return nil, err
	}
	if a.Name == "backups.run.list" {
		module := d.module
		if module == "" {
			module = "on"
		}
		return json.Marshal(backups.RunList{Runs: []backups.RunRecord{}, Plans: []backups.RunPlanInfo{}, Module: module})
	}
	if d.answer != nil {
		return d.answer()
	}
	raw, err := e.Read(ctx, p, a, in)
	if d.read != nil {
		d.read()
	}
	return raw, err
}

// watcher is a new backups.watch service that reads the hosts through d and
// logs to log; each call of it is one tick.
func (r *repoRig) watcher(d *hostReads, log io.Writer) func() error {
	d.hostDispatch = r.disp
	tick := controller.NewWatchTick(ext.Deps{DB: r.env.db, Sealer: coretest.Sealer{}, Clock: r.clock,
		Log: slog.New(slog.NewTextHandler(log, nil)), Dispatch: d})
	return func() error { return tick(context.Background()) }
}

// tick ticks a new watcher once.
func (r *repoRig) tick(d *hostReads) error { return r.watcher(d, io.Discard)() }

func (r *repoRig) watch(d *hostReads) {
	r.t.Helper()
	if err := r.tick(d); err != nil {
		r.t.Fatal(err)
	}
}

// lists is a host's repository list that names repos.
func lists(t *testing.T, repos ...backups.RepoListEntry) *hostReads {
	t.Helper()
	raw, err := json.Marshal(backups.RepoList{Repos: append([]backups.RepoListEntry{}, repos...)})
	if err != nil {
		t.Fatal(err)
	}
	return &hostReads{answer: func() (json.RawMessage, error) { return raw, nil }}
}

// image is a copy of host's agent database as it is now.
func (r *repoRig) image(host string) string {
	r.t.Helper()
	path := filepath.Join(r.t.TempDir(), "image.db")
	if _, err := r.agentDBs[host].Writer().Exec(`VACUUM INTO ?`, path); err != nil {
		r.t.Fatal(err)
	}
	return path
}

// putBack starts host's agent on image, as on a disk that was put back to it.
// An image serves once.
func (r *repoRig) putBack(host, image string) {
	r.t.Helper()
	r.startAgent(host, &coretest.MemJournal{}, image)
}

// setUp makes host's repository, or uses the one that exists.
func (r *repoRig) setUp(host string, existing bool) {
	r.t.Helper()
	answer := noRepo
	if existing {
		answer = opened
	}
	r.run.set(map[string]core.CmdResult{"cat config": answer})
	_, cv, err := r.apply(admin, "init", controller.InitInput{HostID: host, Destination: r.destination, Existing: existing})
	if err != nil || cv.State != core.StateCompleted {
		r.t.Errorf("init on %s: %v, state %s, error %+v", host, err, cv.State, cv.Error)
	}
}

// The uninstall of a host deletes the passwords in its databases. What its plan
// says of them names each repository, so its reader knows which recovery kits to
// look for.
func TestUninstallNamesTheRepositories(t *testing.T) {
	r := newRepoRig(t)
	r.run.repos = map[string]string{}
	loss, ok := backups.Module().(core.UninstallLoss)
	if !ok {
		t.Fatal("the backups module does not say what an uninstall loses")
	}
	want := func(what string, agent, controllerDB *sql.DB, lines ...string) {
		t.Helper()
		got, err := loss.LostWithData(context.Background(), agent, controllerDB)
		if err != nil || !slices.Equal(got, lines) {
			t.Errorf("%s: %v,\n%s\nwant\n%s", what, err, strings.Join(got, "\n"), strings.Join(lines, "\n"))
		}
	}
	want("without a repository", r.agentDB.Read(), r.env.db.Read())
	want("without a database", nil, nil)

	r.addHost("h2", "web-2")
	r.setUp(repoHost, false)
	r.setUp("h2", false)
	const (
		own  = "delete this host's password of the backup repository s3:https://minio:9000/b/p/web-1"
		held = "delete the controller's passwords of the backup repositories of web-1, web-2"
		then = "without its recovery kit or another copy of its password nobody can open a backup repository again: save the kits first, or use --keep-data"
	)
	want("the controller's host", r.agentDB.Read(), r.env.db.Read(), own, held, then)
	want("another host", r.agentDB.Read(), nil, own, then)

	// The controller keeps the password of a repository that was given up, and
	// of a host whose record is gone.
	r.forget(repoHost)
	r.forget("h2")
	r.watch(&hostReads{})
	r.hostAction("revoke", "h2")
	r.hostAction("delete", "h2")
	want("after the forgets", r.agentDB.Read(), r.env.db.Read(), held, then)
}

// planForget plans backups.repo.forget on host.
func (r *repoRig) planForget(host string) core.PlanView {
	r.t.Helper()
	pv, err := r.agents[host].Plan(context.Background(), admin, repoRef("forget"), json.RawMessage(`{"destination":"`+r.destination+`"}`), core.PlanOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	return pv
}

// index records pv on the controller as the dispatcher does.
func (r *repoRig) index(host string, pv core.PlanView) {
	r.t.Helper()
	ctx := context.Background()
	def, _ := r.reg.Action(repoRef("forget"))
	if err := r.env.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO core_plan_index (plan_id, host_id, action, version, expires_at) VALUES (?, ?, ?, ?, '')`,
			pv.PlanID, host, pv.Action, pv.Version); err != nil {
			return err
		}
		return def.Spec.Planned(ctx, tx, host, pv.PlanID, json.RawMessage(`{"destination":"`+r.destination+`"}`))
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repoRig) applyForget(host string, pv core.PlanView) {
	r.t.Helper()
	cv, err := r.agents[host].Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
	if err != nil || cv.State != core.StateCompleted {
		r.t.Fatalf("forget on %s: %v, state %s", host, err, cv.State)
	}
}

// sent records that the forget pv was sent to its host, or that the host did
// nothing, as the dispatcher does.
func (r *repoRig) sent(pv core.PlanView, sent bool) {
	r.t.Helper()
	ctx := context.Background()
	def, _ := r.reg.Action(repoRef("forget"))
	if err := r.env.db.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE core_plan_index SET applied = ? WHERE plan_id = ?`, sent, pv.PlanID); err != nil {
			return err
		}
		return def.Spec.Sent(ctx, tx, pv.HostID, pv.PlanID, sent)
	}); err != nil {
		r.t.Fatal(err)
	}
}

// forget applies backups.repo.forget on host through the controller.
func (r *repoRig) forget(host string) {
	r.t.Helper()
	pv := r.planForget(host)
	r.index(host, pv)
	r.sent(pv, true)
	r.applyForget(host, pv)
}

// forgetLocally applies backups.repo.forget on the host itself, of which only
// its list tells the controller.
func (r *repoRig) forgetLocally(host string) {
	r.t.Helper()
	r.applyForget(host, r.planForget(host))
}

// undoSetup undoes the last setup, which had completed.
func (r *repoRig) undoSetup() {
	r.t.Helper()
	var id string
	if err := r.env.db.Read().QueryRow(`SELECT max(id) FROM core_changes WHERE action = 'backups.repo.init' AND state = 'completed'`).Scan(&id); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.ctrl.Undo(context.Background(), admin, id, nil); err != nil {
		r.t.Fatal(err)
	}
	if v := r.await(id); v.State != core.StateReverted {
		r.t.Fatalf("undo of the setup: %s, error %+v", v.State, v.Error)
	}
}

// addHost enrolls another host with an agent of its own.
func (r *repoRig) addHost(id, name string) {
	r.t.Helper()
	ctx := context.Background()
	if err := r.env.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO core_hosts (id, name, state, created_at) VALUES (?, ?, 'enrolled', ?)`, id, name, t0.Format(time.RFC3339))
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	r.addAgent(id, &coretest.MemJournal{})
}

// hostAction applies core.host.<name> to host.
func (r *repoRig) hostAction(name, host string) {
	r.t.Helper()
	ctx := context.Background()
	pv, err := r.env.engine.Plan(ctx, admin, core.ActionRef{Name: "core.host." + name, Version: 1},
		json.RawMessage(`{"hostId":"`+host+`"}`), core.PlanOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	cv, err := r.env.engine.Apply(ctx, admin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
	if err != nil || cv.State != core.StateCompleted {
		r.t.Fatalf("core.host.%s of %s: %v, %+v", name, host, err, cv)
	}
}

// sql runs query against the controller's database.
func (r *repoRig) sql(query string, args ...any) {
	r.t.Helper()
	ctx := context.Background()
	if err := r.env.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, query, args...)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repoRig) planDelete(giveUp ...string) (core.PlanView, error) {
	r.t.Helper()
	return r.env.plan("delete", controller.IDInput{ID: r.destination, GiveUp: giveUp})
}

// applyLater applies pv a minute after it was made.
func (e *env) applyLater(pv core.PlanView) (core.ChangeView, error) {
	e.t.Helper()
	e.clock.Advance(time.Minute)
	return e.engine.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
}

// listed is the rig's destination in the destination list.
func (r *repoRig) listed() controller.Destination {
	r.t.Helper()
	list, _ := r.env.list()
	for _, d := range list.Destinations {
		if d.ID == r.destination {
			return d
		}
	}
	r.t.Fatalf("the list %+v lacks the destination", list.Destinations)
	return controller.Destination{}
}

// usedBy are the hosts the destination list says use the rig's destination.
func (r *repoRig) usedBy() []string {
	r.t.Helper()
	return r.listed().Hosts
}

// wantUsed wants the destination in use by hosts, and so its delete refused
// with their names.
func (r *repoRig) wantUsed(label string, hosts ...string) {
	r.t.Helper()
	if got := r.usedBy(); !slices.Equal(got, hosts) {
		r.t.Errorf("%s: the destination is used by %v, want %v", label, got, hosts)
	}
	_, err := r.planDelete()
	wantCode(r.t, label+": delete", err, errcode.BackupsDestinationInUse)
	for _, h := range hosts {
		if err == nil || !strings.Contains(err.Error(), h) {
			r.t.Errorf("%s: delete: %v; want %s named", label, err, h)
		}
	}
}

func diffText(pv core.PlanView) string {
	var b strings.Builder
	for _, l := range pv.Diff {
		b.WriteString(l.Op + " " + l.Text + "\n")
	}
	return b.String()
}

// Once each host forgot its repository, the destination can be deleted and
// the passwords the controller kept go with it.
func TestDeleteTakesForgottenPasswords(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.watch(&hostReads{})
	r.wantUsed("with the repository attached", "web-1")
	if _, err := r.planDelete(); err == nil || strings.Contains(err.Error(), "recovery kit") {
		t.Errorf("delete: %v; want no recovery kit asked for, since the controller holds the password", err)
	}

	r.forget(repoHost)
	if _, err := r.planDelete(); err == nil || !strings.Contains(err.Error(), "yet to confirm that it forgot") {
		t.Errorf("delete before the host said that it forgot the repository: %v", err)
	}
	if pv, err := r.planDelete(repoHost); err != nil || !strings.Contains(diffText(pv), "so they may need the password again: web-1") {
		t.Errorf("delete that gives the host up by its id: %v\n%s", err, diffText(pv))
	}
	r.watch(&hostReads{})
	if got := r.usedBy(); len(got) != 0 {
		t.Errorf("after the forget the destination is used by %v", got)
	}
	pw, ok := r.held()
	if !ok {
		t.Fatal("the forget did not keep the password")
	}
	pv, err := r.planDelete()
	if err != nil {
		t.Fatalf("delete after the forget: %v", err)
	}
	text := diffText(pv)
	for _, want := range []string{"\n- the repository passwords the controller still holds for web-1\n", "only the recovery kits of these hosts open"} {
		if !strings.Contains(text, want) {
			t.Errorf("the delete's plan lacks %q:\n%s", want, text)
		}
	}
	if pv.Confirmation != "offsite" {
		t.Errorf("the delete asks for the phrase %q, want offsite", pv.Confirmation)
	}
	cv, err := r.env.applyLater(pv)
	if err != nil || cv.State != core.StateCompleted {
		t.Fatalf("delete: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	if _, ok := r.held(); ok {
		t.Error("the delete left the password")
	}
	if list, _ := r.env.list(); len(list.Destinations) != 0 {
		t.Errorf("the delete left %+v", list.Destinations)
	}
	if _, err := r.env.engine.Undo(context.Background(), admin, cv.ID, nil); err == nil {
		t.Error("the delete can be undone, though nothing brings a password back")
	}
	r.leaks(pw, secret)
}

// A revoked host can be enrolled again under its record, which its password
// is held under; only a host whose record is gone needs it no more.
func TestDeleteTakesThePasswordOfADeletedHost(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.hostAction("revoke", repoHost)
	r.watch(&hostReads{})
	r.wantUsed("with the host revoked", "web-1")

	r.hostAction("delete", repoHost)
	if got := r.usedBy(); len(got) != 0 {
		t.Errorf("after the host was deleted the destination is used by %v", got)
	}
	pv, err := r.planDelete()
	if err != nil {
		t.Fatalf("delete after the host was deleted: %v", err)
	}
	if text := diffText(pv); !strings.Contains(text, "web-1") {
		t.Errorf("the plan does not name the deleted host:\n%s", text)
	}
	if cv, err := r.env.applyLater(pv); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("delete: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	if _, ok := r.held(); ok {
		t.Error("the delete left the password")
	}
}

// A host whose list cannot be had stays as it was; its forget counts as
// soon as the list can be read.
func TestForgottenNeedsTheHostsList(t *testing.T) {
	r := newRepoRig(t)
	module := func(on int) {
		ctx := context.Background()
		if err := r.env.db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO core_module_state (host_id, module_id, enabled, available, checked_at)
				VALUES (?, 'backups', ?, 1, '') ON CONFLICT (host_id, module_id) DO UPDATE SET enabled = excluded.enabled`, repoHost, on)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	answer := func(raw string, err error) *hostReads {
		return &hostReads{answer: func() (json.RawMessage, error) { return json.RawMessage(raw), err }}
	}
	existing := false
	for _, c := range []struct {
		name        string
		reads       *hostReads
		before, end func()
	}{
		{name: "offline", reads: &hostReads{},
			before: func() { r.disp.setOffline(repoHost, true) }, end: func() { r.disp.setOffline(repoHost, false) }},
		{name: "module off", reads: &hostReads{}, before: func() { module(0) }, end: func() { module(1) }},
		{name: "module off on the host", reads: &hostReads{module: "off"}},
		{name: "an error", reads: answer("", errors.New("disk I/O error"))},
		{name: "no list", reads: answer(`{}`, nil)},
		{name: "a null list", reads: answer(`{"repos":null}`, nil)},
		{name: "a repository without its destination", reads: answer(`{"repos":[{}]}`, nil)},
		{name: "no JSON", reads: answer(`<html>`, nil)},
	} {
		r.setUp(repoHost, existing)
		existing = true
		r.forget(repoHost)
		if c.before != nil {
			c.before()
		}
		r.watch(c.reads)
		r.wantUsed(c.name, "web-1")
		if _, err := r.planDelete(); err == nil || !strings.Contains(err.Error(), "try again then") || strings.Contains(err.Error(), "cannot be forgotten") {
			t.Errorf("%s: delete: %v; want only that the controller has yet to learn of the forget", c.name, err)
		}
		if c.end != nil {
			c.end()
		}
		r.watch(&hostReads{})
		if got := r.usedBy(); len(got) != 0 {
			t.Errorf("%s: once the list was read the destination is used by %v", c.name, got)
		}
	}
}

// A password held for a repository the host has not attached is the one that
// opens it: an adopted one, and one whose host was enrolled again on a new
// machine. The lists of such a host lack the repository without a forget.
func TestHeldForAHostThatHasYetToAttach(t *testing.T) {
	for _, c := range []struct {
		name string
		hold func(r *repoRig)
	}{
		{"adopted", func(r *repoRig) {
			r.run.set(map[string]core.CmdResult{"cat config": opened})
			_, cv, err := r.apply(admin, "adopt", controller.AdoptInput{HostID: repoHost, Destination: r.destination, Password: "pasted-kit-password"})
			if err != nil || cv.State != core.StateCompleted {
				r.t.Fatalf("adopt: %v, %+v", err, cv)
			}
		}},
		{"enrolled again on a new machine", func(r *repoRig) {
			r.setUp(repoHost, false)
			r.watch(&hostReads{})
			r.addAgent(repoHost, &coretest.MemJournal{})
		}},
		{"enrolled again before its list was ever read", func(r *repoRig) {
			r.setUp(repoHost, false)
			r.addAgent(repoHost, &coretest.MemJournal{})
		}},
		{"gone from the host's database", func(r *repoRig) {
			r.setUp(repoHost, false)
			r.watch(&hostReads{})
			if _, err := r.agentDB.Writer().Exec(`DELETE FROM backups_repos`); err != nil {
				r.t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepoRig(t)
			c.hold(r)
			pw, _ := r.held()
			for range 3 {
				r.watch(&hostReads{})
				r.wantUsed("before the repository is attached", "web-1")
			}
			r.setUp(repoHost, true)
			r.watch(&hostReads{})
			r.wantUsed("once it is attached", "web-1")
			if got, ok := r.held(); !ok || got != pw {
				t.Error("the held password changed")
			}
			r.forget(repoHost)
			r.watch(&hostReads{})
			if got := r.usedBy(); len(got) != 0 {
				t.Errorf("after the forget the destination is used by %v", got)
			}
		})
	}
}

// A list says how a host was when it answered, so one read just before a
// change does not undo what the change recorded.
func TestRepoListReadBeforeAChange(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.forget(repoHost)
	r.watch(&hostReads{read: func() { r.setUp(repoHost, true) }})
	r.wantUsed("attached again since the list", "web-1")
}

// A disk put back to an older image knows nothing of what came after, the
// setup and the forget included. A forget counts once the host has said it,
// for the attachment it was said of, and as long as the host is not back at a
// time before it.
func TestHostPutBackToAnOlderImage(t *testing.T) {
	setUp := func(r *repoRig) {
		_, held := r.held()
		r.setUp(repoHost, held)
		r.watch(&hostReads{})
	}
	forget := func(r *repoRig) {
		r.forget(repoHost)
		r.watch(&hostReads{})
	}
	for _, c := range []struct {
		image         string // when it was taken
		before, after []func(r *repoRig)
		used          bool
	}{
		{"before the setup", nil, []func(*repoRig){setUp}, true},
		{"between the setup and the forget", []func(*repoRig){setUp}, []func(*repoRig){forget}, true},
		{"after the forget", []func(*repoRig){setUp, forget}, nil, false},
		{"after the forget, before a second setup", []func(*repoRig){setUp, forget}, []func(*repoRig){setUp}, true},
		{"after two forgets, before a third setup", []func(*repoRig){setUp, forget, setUp, forget}, []func(*repoRig){setUp}, true},
		{"before the setup, put back after the forget", nil, []func(*repoRig){setUp, forget}, false},
	} {
		t.Run(c.image, func(t *testing.T) {
			r := newRepoRig(t)
			for _, do := range c.before {
				do(r)
			}
			image := r.image(repoHost)
			for _, do := range c.after {
				do(r)
			}
			pw, _ := r.held()
			r.putBack(repoHost, image)
			for range 3 {
				r.watch(&hostReads{})
				if got := r.usedBy(); len(got) != 0 && !c.used {
					t.Errorf("the destination is used by %v", got)
				}
				if c.used {
					r.wantUsed("put back", "web-1")
				}
			}
			if got, ok := r.held(); !ok || got != pw {
				t.Error("the held password is gone or changed")
			}
			if !c.used {
				return
			}
			if r.agentRows() == 0 {
				setUp(r)
				r.wantUsed("attached again", "web-1")
			}
			forget(r)
			if got := r.usedBy(); len(got) != 0 {
				t.Errorf("after a forget the destination is used by %v", got)
			}
		})
	}
}

// A host that cannot forget its repository would hold the destination for
// good. Whether it will need its password again only the admin can say: the
// refusal names the way, and the plan the host.
func TestDeleteGivesUpWhoCannotForget(t *testing.T) {
	for _, c := range []struct {
		name string
		lose func(r *repoRig)
	}{
		{"rebuilt", func(r *repoRig) {
			r.setUp(repoHost, false)
			r.addAgent(repoHost, &coretest.MemJournal{})
		}},
		{"put back to an image from before the setup", func(r *repoRig) {
			image := r.image(repoHost)
			r.setUp(repoHost, false)
			r.putBack(repoHost, image)
		}},
		{"withheld, then rebuilt", func(r *repoRig) {
			r.setUp(repoHost, false)
			r.env.run("update", r.withholding("S3CRET-new"))
			r.addAgent(repoHost, &coretest.MemJournal{})
		}},
		{"gone for good", func(r *repoRig) {
			r.setUp(repoHost, false)
			r.disp.setOffline(repoHost, true)
			r.hostAction("revoke", repoHost)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepoRig(t)
			r.addHost("h2", "web-2")
			r.setUp("h2", false)
			c.lose(r)
			r.watch(&hostReads{})
			r.wantUsed("with a host that cannot forget", "web-1", "web-2")
			if _, err := r.planDelete(); err == nil || strings.Contains(err.Error(), "try again then") || !strings.Contains(err.Error(), "on web-1 the repository cannot be forgotten") {
				t.Errorf("delete: %v; want web-1 named as one that cannot forget, now or later", err)
			}
			if got := r.listed().CannotForget; !slices.Equal(got, []string{"web-1"}) {
				t.Errorf("the list says that %v cannot forget their repositories, want web-1 alone", got)
			}

			_, err := r.planDelete("web-1", "web-2")
			wantCode(t, "a delete that gives up a host with its repository", err, errcode.BackupsDestinationInUse)
			if err == nil || strings.Contains(err.Error(), "web-1") || strings.Contains(err.Error(), "giveUp") {
				t.Errorf("a delete that gives up a host with its repository: %v; want web-2 alone named, and its forget", err)
			}
			r.forget("h2")
			r.watch(&hostReads{})
			_, err = r.planDelete("web-2")
			wantCode(t, "a delete that gives up another host", err, errcode.BackupsDestinationInUse)
			for _, want := range []string{"web-1", "giveUp"} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("a delete that gives up another host: %v; want %q in it", err, want)
				}
			}

			pv, err := r.planDelete("web-1")
			if err != nil {
				t.Fatalf("a delete that gives up the host: %v", err)
			}
			text := diffText(pv)
			for _, want := range []string{"\n- the repository passwords the controller still holds for web-1, web-2\n",
				"given up without word from them that they forgot their repository, so they may need the password again: web-1\n"} {
				if !strings.Contains(text, want) {
					t.Errorf("the delete's plan lacks %q:\n%s", want, text)
				}
			}
			if cv, err := r.env.applyLater(pv); err != nil || cv.State != core.StateCompleted {
				t.Fatalf("delete: %v, state %s, error %+v", err, cv.State, cv.Error)
			}
			if _, ok := r.held(); ok {
				t.Error("the delete left the password")
			}
		})
	}
}

// rotated is the rig's destination with another access key.
func rotated(keyID, key string) controller.DestinationInput {
	return controller.DestinationInput{Name: "offsite", Kind: controller.KindS3, S3: &controller.S3Input{
		Endpoint: "https://minio:9000", Bucket: "b", Prefix: "p", AccessKeyID: keyID, SecretKey: key}}
}

// push sends the credentials host is behind on.
func (r *repoRig) push(host string) error {
	return controller.PushCredentials(context.Background(), ext.Deps{DB: r.env.db, Sealer: coretest.Sealer{}, Dispatch: r.disp}, host)
}

// hostSecret is the destination's secret as host holds it.
func (r *repoRig) hostSecret(host string) string {
	r.t.Helper()
	var ct []byte
	if err := r.agentDBs[host].Read().QueryRow(`SELECT secret_ct FROM backups_repos WHERE destination_id = ?`, r.destination).Scan(&ct); err != nil {
		r.t.Fatal(err)
	}
	s, err := (coretest.Sealer{}).Open("backups_repos.secret_ct."+r.destination, ct)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(s)
}

// holdStore keeps the store step of web-1's setup from its lock, and freeStore
// ends that.
func (r *repoRig) holdStore() {
	r.sql(`INSERT INTO core_locks (key, owner) VALUES (?, 'another change')`, "backups.repo:"+repoHost+"."+r.destination)
}

func (r *repoRig) freeStore() { r.sql(`DELETE FROM core_locks WHERE owner = 'another change'`) }

// abandonSetup sets web-1's repository up until its store step fails and the
// setup cannot be undone, runs stuck, and gives the setup up. The host keeps
// the repository.
func (r *repoRig) abandonSetup(existing bool, stuck func()) {
	r.t.Helper()
	plain := kids{reg: r.reg, ctrl: r.ctrl, agents: r.agents}
	r.ctrl.SetChildren(childHook{kids: plain, step: "store", undo: errcode.UndoConflict,
		before: r.holdStore})
	defer r.ctrl.SetChildren(plain)
	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	if existing {
		r.run.set(map[string]core.CmdResult{"cat config": opened})
	}
	_, cv, err := r.apply(admin, "init", controller.InitInput{HostID: repoHost, Destination: r.destination, Existing: existing})
	if err != nil || cv.State != core.StateNeedsRepair {
		r.t.Fatalf("init: %v, state %s, error %+v; want it stuck", err, cv.State, cv.Error)
	}
	r.freeStore()
	stuck()
	if _, err := r.ctrl.Release(context.Background(), admin, cv.ID, "not worth a repair", nil); err != nil {
		r.t.Fatal(err)
	}
	if v := r.await(cv.ID); v.State != core.StateAbandoned {
		r.t.Fatalf("the released setup is %s, error %+v", v.State, v.Error)
	}
}

// A setup that was given up on may have left the repository on its host, which
// then needs the password. What the host forgot before that setup frees
// nothing until the host is heard of again.
func TestAbandonedSetupNeedsItsPassword(t *testing.T) {
	r := newRepoRig(t)
	free := func(label string) {
		t.Helper()
		r.forget(repoHost)
		r.watch(&hostReads{})
		if got := r.usedBy(); len(got) != 0 {
			t.Errorf("%s: after the forget the destination is used by %v", label, got)
		}
	}
	r.setUp(repoHost, false)
	free("set up")
	r.run.set(map[string]core.CmdResult{"cat config": wrongPwd})
	if _, cv := r.init(true); cv.State != core.StateReverted || len(r.usedBy()) != 0 {
		t.Errorf("a setup that left nothing on the host is %s, and the destination used by %v; want it undone, and none", cv.State, r.usedBy())
	}
	r.abandonSetup(true, func() {
		if _, err := r.planDelete(); err == nil || !strings.Contains(err.Error(), "still setting up") {
			t.Errorf("a delete while the setup is stuck: %v; want the setup named", err)
		}
	})
	r.disp.setOffline(repoHost, true)
	r.watch(&hostReads{})
	r.wantUsed("abandoned, with the host offline", "web-1")
	if got := r.listed().CannotForget; !slices.Equal(got, []string{"web-1"}) {
		t.Errorf("the list says that %v cannot forget their repositories, want web-1", got)
	}
	r.disp.setOffline(repoHost, false)
	r.watch(&hostReads{})
	r.wantUsed("abandoned, once the host answered", "web-1")
	free("abandoned")
	r.setUp(repoHost, true)
	free("set up again since")
}

// interruptSetup sets the repository of web-1 up again. The controller stops
// between the commit of the store step and the end of the setup, and so undoes
// it.
func (r *repoRig) interruptSetup() {
	r.t.Helper()
	plain := kids{reg: r.reg, ctrl: r.ctrl, agents: r.agents}
	r.ctrl.SetChildren(childHook{kids: plain, step: "store", after: func() {
		r.sql(`UPDATE core_changes SET state = 'interrupted', output_json = NULL WHERE id = (SELECT max(id) FROM core_changes WHERE action = 'backups.repo.store')`)
	}})
	defer r.ctrl.SetChildren(plain)
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	if _, cv := r.init(true); cv.State != core.StateReverted || r.agentRows() != 0 {
		r.t.Fatalf("the interrupted setup is %s, %d host rows, error %+v; want it undone", cv.State, r.agentRows(), cv.Error)
	}
}

// After an interrupted setup the host says that it gave that attachment up,
// which is no word on a password that a rebuilt host needs.
func TestInterruptedSetupIsNoForget(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.addAgent(repoHost, &coretest.MemJournal{})
	r.watch(&hostReads{})
	r.interruptSetup()
	for range 2 {
		r.watch(&hostReads{})
		r.wantUsed("after the interrupted setup", "web-1")
	}

	// An admin who undoes a setup that had completed gives the repository up.
	_, cv := r.init(true)
	if _, err := r.ctrl.Undo(context.Background(), admin, cv.ID, nil); err != nil {
		t.Fatal(err)
	}
	if v := r.await(cv.ID); v.State != core.StateReverted {
		t.Fatalf("undo: %s, error %+v", v.State, v.Error)
	}
	r.watch(&hostReads{})
	if got := r.usedBy(); len(got) != 0 {
		t.Errorf("after the undo of a setup the destination is used by %v", got)
	}
}

// claim makes web-1 say that it has a repository at destination dest, as
// whoever controls a host can.
func (r *repoRig) claim(dest string, at controller.Target) {
	r.t.Helper()
	target, err := json.Marshal(at)
	if err != nil {
		r.t.Fatal(err)
	}
	sealed := func(column, v string) []byte {
		ct, err := (coretest.Sealer{}).Seal("backups_repos."+column+"."+dest, []byte(v))
		if err != nil {
			r.t.Fatal(err)
		}
		return ct
	}
	if _, err := r.agentDB.Writer().Exec(`INSERT INTO backups_repos (destination_id, destination_name, location, attachment, target_json,
		credentials_version, password_ct, secret_ct, created_at) VALUES (?, 'claimed', ?, 'A1', ?, 1, ?, ?, ?)`, dest, at.Location("web-1"),
		string(target), sealed("password_ct", "made-up-password"), sealed("secret_ct", "made-up-secret"), t0.Format("2006-01-02T15:04:05.000000000Z")); err != nil {
		r.t.Fatal(err)
	}
}

// Whoever controls a host can claim a repository at any destination, and name
// the right place for it. The claim shows, and brings the host nothing until
// an admin adopts its password.
func TestClaimedRepositoryGetsNoCredentials(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	in := rotated("AKIA2", "TEAM-B-S3CRET")
	in.Name, in.S3.Prefix = "team-b", "team-b"
	team, _ := r.env.run("create", in)
	r.destination = team.ID
	r.claim(team.ID, controller.Target{Kind: controller.KindS3, Endpoint: in.S3.Endpoint, Bucket: in.S3.Bucket, Prefix: in.S3.Prefix,
		AccessKeyID: in.S3.AccessKeyID})
	wantNothingSent := func(label string) {
		t.Helper()
		r.disp.plans = nil
		r.watch(&hostReads{})
		if err := r.push(repoHost); err != nil {
			t.Errorf("%s: push: %v", label, err)
		}
		if got := r.hostSecret(repoHost); got != "made-up-secret" || len(r.disp.plans) != 0 {
			t.Errorf("%s: the host holds %q after %v; want nothing sent to it", label, got, r.disp.plans)
		}
		r.wantUsed(label, "web-1")
		if got := r.listed().WithoutPassword; !slices.Equal(got, []string{"web-1"}) {
			t.Errorf("%s: without a password %v, want web-1", label, got)
		}
	}
	wantNothingSent("claimed")
	in.S3.SecretKey = "TEAM-B-rotated"
	r.env.run("update", updateOf(team.ID, in))
	wantNothingSent("claimed, after new credentials")

	r.run.set(map[string]core.CmdResult{"cat config": opened})
	if _, cv, err := r.adopt(repoHost, "made-up-password"); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	r.watch(&hostReads{})
	if got := r.hostSecret(repoHost); got != "TEAM-B-rotated" {
		t.Errorf("once an admin adopted its password the host holds %q, want the destination's credentials", got)
	}
}

// here is the rig's destination as its repositories are claimed there.
func (r *repoRig) here() controller.Target {
	return controller.Target{Kind: controller.KindS3, Endpoint: "https://minio:9000", Bucket: "b", Prefix: "p", AccessKeyID: "AKIA1"}
}

// wantWithheld changes the destination's key and wants none of it sent to
// web-1, which counts as using the destination all the same.
func (r *repoRig) wantWithheld(label, key string) {
	r.t.Helper()
	r.env.run("update", updateOf(r.destination, rotated("AKIA2", key)))
	r.disp.plans = nil
	for range 2 {
		if err := r.push(repoHost); err != nil {
			r.t.Errorf("%s: push: %v", label, err)
		}
		r.watch(&hostReads{})
	}
	if got := r.hostSecret(repoHost); got == key || len(r.disp.plans) != 0 {
		r.t.Errorf("%s: the host holds %q after %v; want nothing sent to it", label, got, r.disp.plans)
	}
	r.wantUsed(label, "web-1")
	if got := r.listed().CredentialsWithheld; !slices.Equal(got, []string{"web-1"}) {
		r.t.Errorf("%s: the credentials are withheld from %v, want web-1", label, got)
	}
}

// An admin who takes a repository from a host takes the destination's
// credentials from it too. The host can have the repository again by itself,
// from an older image of its disk, or say so without having it, and it may
// never have said that it forgot. It then counts as using the destination, but
// only a setup by an admin brings the credentials back.
func TestNoCredentialsForARepositoryGivenUp(t *testing.T) {
	forget := func(r *repoRig) { r.forget(repoHost) }
	heard := func(r *repoRig) { r.forget(repoHost); r.watch(&hostReads{}) }
	for _, c := range []struct {
		name    string
		giveUp  func(r *repoRig)
		claimed bool // the host claims another repository in place of an older image
	}{
		{"back from an image", heard, false},
		{"claimed anew", heard, true},
		{"claimed anew before the forget was heard of", forget, true},
		{"back from an image, forgotten on the host itself", func(r *repoRig) { r.forgetLocally(repoHost); r.watch(&hostReads{}) }, false},
		{"a forget the host never told", forget, false},
		{"an undone setup the host never told", (*repoRig).undoSetup, false},
		{"set up again, but never completed", func(r *repoRig) { heard(r); r.interruptSetup() }, true},
		{"forgotten when the controller's backup was taken", func(r *repoRig) { heard(r); r.restored(func() {}) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepoRig(t)
			r.setUp(repoHost, false)
			r.watch(&hostReads{})
			pw, _ := r.held()
			image := r.image(repoHost)
			c.giveUp(r)
			if c.claimed {
				r.claim(r.destination, r.here())
			} else {
				r.putBack(repoHost, image)
			}
			r.wantWithheld("back by itself", "S3CRET-second")
			r.wantWithheld("back by itself, at the next change", "S3CRET-third")
			if got, ok := r.held(); !ok || got != pw || len(r.listed().WithoutPassword) != 0 {
				t.Errorf("held %q, %v, without a password %v; want the password kept", got, ok, r.listed().WithoutPassword)
			}

			r.forget(repoHost)
			r.setUp(repoHost, true)
			r.watch(&hostReads{})
			if d := r.listed(); r.hostSecret(repoHost) != "S3CRET-third" || len(d.CredentialsWithheld) != 0 {
				t.Errorf("set up again the host holds %q, withheld from %v; want the credentials of now", r.hostSecret(repoHost), d.CredentialsWithheld)
			}
			r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-fourth")))
			r.watch(&hostReads{})
			if got := r.hostSecret(repoHost); got != "S3CRET-fourth" {
				t.Errorf("after the next change the host holds %q, want the new credentials", got)
			}
		})
	}
}

// A repository that no admin set up is logged when the host first says that it
// has it, and not at every list. Its location is for admins only.
func TestWithheldCredentialsAreLogged(t *testing.T) {
	for name, begin := range map[string]func(r *repoRig){
		"never set up": func(r *repoRig) { r.claim(r.destination, r.here()) },
		"a forget the host never told": func(r *repoRig) {
			r.setUp(repoHost, false)
			r.watch(&hostReads{})
			image := r.image(repoHost)
			r.forget(repoHost)
			r.putBack(repoHost, image)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepoRig(t)
			begin(r)
			var log bytes.Buffer
			tick := r.watcher(&hostReads{}, &log)
			for range 3 {
				if err := tick(); err != nil {
					t.Fatal(err)
				}
			}
			if text := log.String(); strings.Count(text, "sent no credentials") != 1 || !strings.Contains(text, "host="+repoHost) || strings.Contains(text, "minio") {
				t.Errorf("the log says\n%s\nwant the host named once, without its location", text)
			}
		})
	}
}

// The key of a destination is changed as soon as a host gave its repository
// up, before any list of the host says so. The host is not even asked to take
// the new one, since the question carries it.
func TestGivingUpTakesTheCredentialsAtOnce(t *testing.T) {
	for name, giveUp := range map[string]func(r *repoRig){
		"a forget":        func(r *repoRig) { r.forget(repoHost) },
		"an undone setup": (*repoRig).undoSetup,
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepoRig(t)
			r.setUp(repoHost, false)
			r.watch(&hostReads{})
			giveUp(r)
			r.disp.plans = nil
			r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-new")))
			if err := r.push(repoHost); err != nil || len(r.disp.plans) != 0 {
				t.Errorf("before the next list the host was asked for %v, %v; want nothing", r.disp.plans, err)
			}
			// What the host said before counts no more: it is not known to have
			// a repository without a setup, nor older credentials.
			r.wantUsed("before the next list", "web-1")
			if d := r.listed(); len(d.CredentialsWithheld) != 0 || len(d.OutOfDate) != 0 || !slices.Equal(d.CannotForget, []string{"web-1"}) {
				t.Errorf("before the next list: withheld from %v, out of date on %v, cannot forget %v; want web-1 in the last alone", d.CredentialsWithheld, d.OutOfDate, d.CannotForget)
			}
			pv, err := r.env.plan("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-newer")))
			if err != nil || !strings.Contains(diffText(pv), "not sent to web-1") {
				t.Errorf("another change: %v, plan\n%s\nwant it to say that web-1 is sent nothing", err, diffText(pv))
			}
			r.watch(&hostReads{})
			if d := r.listed(); len(d.Hosts) != 0 || len(d.CannotForget) != 0 {
				t.Errorf("once the host said that it forgot: used by %v, cannot forget %v; want none", d.Hosts, d.CannotForget)
			}
		})
	}
	t.Run("a forget that was only planned", func(t *testing.T) {
		r := newRepoRig(t)
		r.setUp(repoHost, false)
		r.index(repoHost, r.planForget(repoHost))
		r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-new")))
		r.watch(&hostReads{})
		if got := r.hostSecret(repoHost); got != "S3CRET-new" {
			t.Errorf("the host holds %q, want the new credentials", got)
		}
	})
}

// A forget ends the setup of its host at its destination alone.
func TestForgetEndsOneSetup(t *testing.T) {
	r := newRepoRig(t)
	r.addHost("h2", "web-2")
	r.setUp(repoHost, false)
	r.setUp("h2", false)
	first := r.destination
	in := rotated("AKIA1", secret)
	in.Name, in.S3.Prefix = "second", "second"
	second, _ := r.env.run("create", in)
	r.destination = second.ID
	r.setUp(repoHost, false)
	r.destination = first
	r.forget(repoHost)

	r.env.run("update", updateOf(first, rotated("AKIA1", "S3CRET-new")))
	in = rotated("AKIA1", "S3CRET-new")
	in.Name, in.S3.Prefix = "second", "second"
	r.env.run("update", updateOf(second.ID, in))
	for _, at := range []struct{ host, destination string }{{"h2", first}, {repoHost, second.ID}} {
		if err := r.push(at.host); err != nil {
			t.Errorf("push to %s: %v", at.host, err)
		}
		r.destination = at.destination
		if got := r.hostSecret(at.host); got != "S3CRET-new" {
			t.Errorf("%s holds %q at %s, where nobody gave its repository up; want the new credentials", at.host, got, at.destination)
		}
	}
}

// The record of a planned forget goes with its plan, which leaves the index
// when it is not applied.
func TestForgetPlansDoNotPileUp(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.index(repoHost, r.planForget(repoHost))
	r.sql(`DELETE FROM core_plan_index`)
	next := r.planForget(repoHost)
	r.index(repoHost, next)
	var recorded string
	if err := r.env.db.Read().QueryRow(`SELECT group_concat(origin) FROM backups_given_up`).Scan(&recorded); err != nil || recorded != next.PlanID {
		t.Errorf("recorded: %q, %v; want %s alone", recorded, err, next.PlanID)
	}
}

// A forget can be planned before an admin gives the controller the password and
// be applied after that. It ends what the adoption began, also when the host
// only says that it forgot.
func TestForgetPlannedBeforeAnAdoption(t *testing.T) {
	r := newRepoRig(t)
	r.claim(r.destination, r.here())
	r.watch(&hostReads{})
	pv := r.planForget(repoHost)
	r.index(repoHost, pv)
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	if _, cv, err := r.adopt(repoHost, "made-up-password"); err != nil || cv.State != core.StateCompleted || len(r.listed().CredentialsWithheld) != 0 {
		t.Fatalf("adopt: %v, state %s, error %+v, withheld from %v", err, cv.State, cv.Error, r.listed().CredentialsWithheld)
	}
	r.sent(pv, true)
	r.wantWithheld("forgotten by its word alone", "S3CRET-new")
}

// settingUp are the ways to set web-1's repository up. Each runs during while
// it still waits for the host's last answer.
var settingUp = map[string]func(r *repoRig, during func()){
	"a setup": func(r *repoRig, during func()) {
		plain := kids{reg: r.reg, ctrl: r.ctrl, agents: r.agents}
		r.ctrl.SetChildren(childHook{kids: plain, step: "store", before: during})
		defer r.ctrl.SetChildren(plain)
		r.setUp(repoHost, false)
	},
	"an adoption": func(r *repoRig, during func()) {
		r.claim(r.destination, r.here())
		r.watch(&hostReads{})
		r.run.set(map[string]core.CmdResult{"cat config": opened})
		controller.UseDispatcher(checkHook{r.disp, func(string) { during() }})
		defer controller.UseDispatcher(r.disp)
		if _, cv, err := r.adopt(repoHost, "made-up-password"); err != nil || cv.State != core.StateCompleted {
			r.t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
		}
	},
}

// A repository can be forgotten while a setup or an adoption of it still runs,
// however the host answers either. The admin took it away after that began, so
// it does not count when it ends.
func TestForgottenWhileItIsSetUp(t *testing.T) {
	for name, begin := range settingUp {
		t.Run(name, func(t *testing.T) {
			r := newRepoRig(t)
			var image string
			begin(r, func() {
				image = r.image(repoHost)
				r.forget(repoHost)
			})
			r.putBack(repoHost, image)
			r.watch(&hostReads{})
			r.wantWithheld("forgotten meanwhile", "S3CRET-new")

			r.forget(repoHost)
			r.setUp(repoHost, true)
			if d := r.listed(); r.hostSecret(repoHost) != "S3CRET-new" || len(d.CredentialsWithheld) != 0 {
				t.Errorf("set up again the host holds %q, withheld from %v; want the credentials of now", r.hostSecret(repoHost), d.CredentialsWithheld)
			}
		})
	}
}

// updateMeanwhile updates the rig's destination while another change runs:
// whoever awaits that one advances the clock, so the update may be answered
// before it is done.
func (r *repoRig) updateMeanwhile(in controller.DestinationUpdateInput) core.PlanView {
	r.t.Helper()
	pv, err := r.env.plan("update", in)
	if err != nil {
		r.t.Fatal(err)
	}
	cv, err := r.env.engine.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	if cv = r.await(cv.ID); cv.State != core.StateCompleted {
		r.t.Errorf("update: state %s, error %+v", cv.State, cv.Error)
	}
	return pv
}

// A host can leave its setup unfinished until the credentials were changed. The
// plan of that change names it, and can leave it out.
func TestUpdateDuringASetup(t *testing.T) {
	for name, begin := range settingUp {
		for _, withhold := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, withheld %t", name, withhold), func(t *testing.T) {
				r := newRepoRig(t)
				begin(r, func() {
					in, says := updateOf(r.destination, rotated("AKIA2", "S3CRET-new")), "sent to web-1 too once change "
					var after []string
					if withhold {
						in, says = r.withholding("S3CRET-new"), "- sent to web-1 no more"
					} else {
						after = []string{"web-1"}
					}
					if got := r.listed().SettingUp; !slices.Equal(got, []string{"web-1"}) {
						t.Errorf("setting up %v, want web-1, which the plan names", got)
					}
					if pv := r.updateMeanwhile(in); !strings.Contains(diffText(pv), says) || strings.Count(diffText(pv), "sent to web-1") != 1 {
						t.Errorf("update: plan\n%s\nwant only %q", diffText(pv), says)
					}
					if got := r.listed().SettingUp; !slices.Equal(got, after) {
						t.Errorf("after the update setting up %v, want %v", got, after)
					}
				})
				if got := r.listed().SettingUp; len(got) != 0 {
					t.Errorf("setting up %v once the setup has ended, want none", got)
				}
				r.watch(&hostReads{})
				if withhold {
					r.wantWithheld("withheld meanwhile", "S3CRET-third")
				} else if d := r.listed(); r.hostSecret(repoHost) != "S3CRET-new" || len(d.CredentialsWithheld) != 0 {
					t.Errorf("the host holds %q, withheld from %v; want the new credentials", r.hostSecret(repoHost), d.CredentialsWithheld)
				}
			})
		}
	}
}

// checkHook runs after a host checked a password, before the answer arrives.
type checkHook struct {
	*hostDispatch
	during func(host string)
}

func (d checkHook) ReadInternal(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
	raw, err := d.hostDispatch.ReadInternal(ctx, p, host, a, in)
	if a == repoRef("check") {
		d.during(host)
	}
	return raw, err
}

// A forget that its host refused took nothing: the host is sent the next
// credentials like any other, also when a list of it came in between.
func TestForgetThatDidNothing(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.watch(&hostReads{})
	pv := r.planForget(repoHost)
	r.index(repoHost, pv)
	for _, heard := range []bool{false, true} {
		r.sent(pv, true)
		if heard {
			r.watch(&hostReads{})
			if got := r.listed().CredentialsWithheld; !slices.Equal(got, []string{"web-1"}) {
				t.Errorf("asked to forget it: withheld from %v, want web-1", got)
			}
		}
		r.sent(pv, false)
		key := fmt.Sprintf("S3CRET-%v", heard)
		r.env.run("update", updateOf(r.destination, rotated("AKIA2", key)))
		r.watch(&hostReads{})
		if d := r.listed(); r.hostSecret(repoHost) != key || len(d.CredentialsWithheld) != 0 || len(d.CannotForget) != 0 {
			t.Errorf("heard of in between %v: the host holds %q, withheld from %v, cannot forget %v; want the new credentials and none",
				heard, r.hostSecret(repoHost), d.CredentialsWithheld, d.CannotForget)
		}
	}
	// A plan the controller has no record of, as one from before an update of
	// the controller, is not sent.
	r.sql(`DELETE FROM backups_given_up`)
	def, _ := r.reg.Action(repoRef("forget"))
	err := r.env.db.Write(context.Background(), func(tx *sql.Tx) error { return def.Spec.Sent(context.Background(), tx, repoHost, pv.PlanID, true) })
	wantCode(t, "a forget without a record", err, errcode.PlanNotFound)
}

// A host decides when it refuses to forget its repository. Once the
// credentials changed without it, that comes too late to be sent them.
func TestForgetRefusedAfterAnUpdate(t *testing.T) {
	update := func(r *repoRig) core.ChangeView {
		_, cv := r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-new")))
		return cv
	}
	for name, prepare := range map[string]func(r *repoRig) (change func()){
		"which left it out by name": func(r *repoRig) func() {
			return func() { r.env.run("update", r.withholding("S3CRET-new")) }
		},
		"whose plan left it out": func(r *repoRig) func() { return func() { update(r) } },
		"which was undone":       func(r *repoRig) func() { cv := update(r); return func() { r.env.undo(cv.ID) } },
	} {
		for _, times := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s, sent %d times", name, times), func(t *testing.T) {
				r := newRepoRig(t)
				change := prepare(r)
				r.setUp(repoHost, false)
				r.watch(&hostReads{})
				pv := r.planForget(repoHost)
				r.index(repoHost, pv)
				for again := range times {
					r.sent(pv, true)
					if again == 0 {
						change()
					}
					r.sent(pv, false)
				}
				r.watch(&hostReads{})
				r.wantWithheld("refused after the update", "S3CRET-third")
			})
		}
	}
}

// A setup brings its host the credentials once it completes, which it still can
// while it runs and while it waits for its host, but not once it is being undone.
func TestUpdateWhileASetupHasNotEnded(t *testing.T) {
	ended := []string{core.StateFailed, core.StateReverted, core.StateInterrupted, core.StateRepaired, core.StateKept, core.StateAbandoned}
	for _, state := range slices.Concat(backup.NonTerminal, []string{core.StateQuarantined}, ended) {
		for _, direction := range []string{"forward", "unwind"} {
			t.Run(state+", "+direction, func(t *testing.T) {
				r := newRepoRig(t)
				r.setUp(repoHost, false)
				r.sql(`UPDATE core_changes SET state = ? WHERE action = 'backups.repo.init'`, state)
				r.sql(`UPDATE core_composites SET direction = ?`, direction)
				says := "not sent to web-1: "
				if direction == "forward" && (state == core.StateApplying || state == core.StateRecovering) {
					says = "sent to web-1 too once change "
				}
				pv, err := r.env.plan("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-new")))
				if err != nil || !strings.Contains(diffText(pv), says) || strings.Count(diffText(pv), "sent to web-1") != 1 {
					t.Errorf("update: %v, plan\n%s\nwant only %q", err, diffText(pv), says)
				}
			})
		}
	}
}

// A setup that an update left out completes without bringing its host anything.
func TestUpdateAfterARunningSetupWasWithheld(t *testing.T) {
	for name, begin := range settingUp {
		t.Run(name, func(t *testing.T) {
			r := newRepoRig(t)
			begin(r, func() {
				r.updateMeanwhile(r.withholding("S3CRET-new"))
				pv, err := r.env.plan("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-third")))
				if err != nil || strings.Contains(diffText(pv), "sent to web-1 too") {
					t.Errorf("the next update: %v, plan\n%s\nwant web-1 not among those it is sent to", err, diffText(pv))
				}
			})
		})
	}
}

func TestUpdatePlannedBeforeASetup(t *testing.T) {
	for name, begin := range settingUp {
		t.Run(name, func(t *testing.T) {
			r := newRepoRig(t)
			pv, err := r.env.plan("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-new")))
			if err != nil {
				t.Fatal(err)
			}
			begin(r, func() {
				_, err := r.env.engine.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{})
				wantCode(t, "an update planned before the setup began", err, errcode.PlanStateChanged)
			})
		})
	}
}

// An update's plan says which hosts are sent the credentials, and it holds for
// these only.
func TestUpdatePlanIsForItsHosts(t *testing.T) {
	for name, refuse := range map[string]func(r *repoRig, forget core.PlanView){
		"before the apply": func(r *repoRig, forget core.PlanView) { r.sent(forget, false) },
		"as the change begins": func(r *repoRig, _ core.PlanView) {
			r.sql(`CREATE TRIGGER refused AFTER INSERT ON core_changes BEGIN UPDATE backups_given_up SET at = ''; END`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepoRig(t)
			r.setUp(repoHost, false)
			r.watch(&hostReads{})
			forget := r.planForget(repoHost)
			r.index(repoHost, forget)
			r.sent(forget, true)
			pv, err := r.env.plan("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-new")))
			if err != nil || !strings.Contains(diffText(pv), "not sent to web-1") {
				t.Fatalf("update: %v, plan\n%s\nwant web-1 left out", err, diffText(pv))
			}
			refuse(r, forget)
			cv, err := r.env.engine.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{})
			code := errcode.From(err).Code
			if err == nil && cv.Error != nil {
				code = errcode.Code(cv.Error.Code)
			}
			r.watch(&hostReads{})
			if d := r.listed(); code != errcode.PlanStateChanged || d.CredentialsVersion != 1 || r.hostSecret(repoHost) != secret {
				t.Errorf("the update: %v, state %s, error %+v, version %d, the host holds %q; want %s, and nothing changed",
					err, cv.State, cv.Error, d.CredentialsVersion, r.hostSecret(repoHost), errcode.PlanStateChanged)
			}
		})
	}
}

// The version that a host claims decides the next one only. A host that raises
// it all the time makes no plan stale.
func TestUpdateWhileAHostRaisesItsVersion(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.watch(lists(t, r.entry(2)))
	pv, err := r.env.plan("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-new")))
	if err != nil {
		t.Fatal(err)
	}
	r.watch(lists(t, r.entry(3)))
	cv, err := r.env.engine.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{})
	if d := r.listed(); err != nil || cv.State != core.StateCompleted || d.CredentialsVersion != 4 {
		t.Errorf("the update: %v, state %s, error %+v, version %d; want it done as version 4", err, cv.State, cv.Error, d.CredentialsVersion)
	}
}

// Undoing a setup is refused, and changes nothing, once the host's backups
// changed since. What happened on another host is none of its business.
func TestUndoOfASetupAfterALaterChange(t *testing.T) {
	setup := func(r *repoRig) string {
		var id string
		if err := r.env.db.Read().QueryRow(`SELECT set_up_by FROM backups_repo_passwords WHERE host_id = ?`, repoHost).Scan(&id); err != nil {
			r.t.Fatal(err)
		}
		return id
	}
	t.Run("another host was set up", func(t *testing.T) {
		r := newRepoRig(t)
		r.addHost("h2", "web-2")
		r.setUp(repoHost, false)
		id := setup(r)
		r.setUp("h2", false)
		if _, err := r.ctrl.Undo(context.Background(), admin, id, nil); err != nil {
			t.Fatal(err)
		}
		if v := r.await(id); v.State != core.StateReverted || r.agentRows() != 0 {
			t.Errorf("the setup is %s, error %+v, %d host rows; want it undone", v.State, v.Error, r.agentRows())
		}
	})
	t.Run("new credentials were sent", func(t *testing.T) {
		r := newRepoRig(t)
		r.setUp(repoHost, false)
		r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-2")))
		r.watch(&hostReads{})
		_, err := r.ctrl.Undo(context.Background(), admin, setup(r), nil)
		wantCode(t, "undo", err, errcode.UndoConflict)
		r.env.run("update", updateOf(r.destination, rotated("AKIA3", "S3CRET-3")))
		r.watch(&hostReads{})
		if d := r.listed(); r.hostSecret(repoHost) != "S3CRET-3" || len(d.CredentialsWithheld) != 0 {
			t.Errorf("after the refused undo the host holds %q, withheld from %v; want it sent the credentials as before", r.hostSecret(repoHost), d.CredentialsWithheld)
		}
	})
}

// withholding is a change of the rig's destination that leaves web-1 out.
func (r *repoRig) withholding(key string) controller.DestinationUpdateInput {
	in := updateOf(r.destination, rotated("AKIA2", key))
	in.Withhold = []string{"web-1"}
	return in
}

// An admin can end what a host is entitled to without asking the host: one that
// says it has no repository cannot be asked to forget it, and may say later
// that it has it again.
func TestWithheldByAnUpdate(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.watch(&hostReads{})
	image := r.image(repoHost)
	r.addAgent(repoHost, &coretest.MemJournal{})
	r.watch(&hostReads{})
	_, err := r.agents[repoHost].Plan(context.Background(), admin, repoRef("forget"), json.RawMessage(`{"destination":"`+r.destination+`"}`), core.PlanOptions{})
	wantCode(t, "a forget on a host without the repository", err, errcode.NotFound)
	if err == nil || !strings.Contains(err.Error(), "withhold of backups.destination.update") {
		t.Errorf("a forget on a host without the repository: %v; want the other way named", err)
	}

	unknown := r.withholding("S3CRET-new")
	unknown.Withhold = append(unknown.Withhold, "web-7")
	_, err = r.env.plan("update", unknown)
	wantField(t, "an unknown host", err, "/withhold/1")
	pv, err := r.env.plan("update", r.withholding("S3CRET-new"))
	if err != nil || !strings.Contains(diffText(pv), "- sent to web-1 no more") {
		t.Errorf("update: %v, plan\n%s\nwant web-1 named", err, diffText(pv))
	}
	_, cv := r.env.run("update", r.withholding("S3CRET-new"))
	r.putBack(repoHost, image)
	r.watch(&hostReads{})
	if d := r.listed(); r.hostSecret(repoHost) != secret || !slices.Equal(d.CredentialsWithheld, []string{"web-1"}) {
		t.Errorf("once it has the repository again the host holds %q, withheld from %v; want nothing sent to it", r.hostSecret(repoHost), d.CredentialsWithheld)
	}
	r.env.undo(cv.ID)
	r.wantWithheld("after the update was undone", "S3CRET-third")

	r.forget(repoHost)
	r.setUp(repoHost, true)
	r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-fourth")))
	r.watch(&hostReads{})
	if got := r.hostSecret(repoHost); got != "S3CRET-fourth" {
		t.Errorf("set up again the host holds %q, want the new credentials", got)
	}
}

// An update can leave a host out while a setup of its repository has yet to
// reach it. The setup then hands the host no secret, least of all the new one.
func TestWithheldBeforeASetupReachesItsHost(t *testing.T) {
	for name, begin := range map[string]func(r *repoRig, withhold func()) core.ChangeView{
		"while its secret step waits for the host": func(r *repoRig, withhold func()) core.ChangeView {
			// The controller keeps two passwords, so it asks the host first which
			// one opens the repository, and with that hands it the secret.
			if _, cv, err := r.adopt(repoHost, "of-another-kit"); err != nil || cv.State != core.StateCompleted {
				r.t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
			}
			r.disp.setOffline(repoHost, true)
			_, cv, err := r.apply(admin, "init", controller.InitInput{HostID: repoHost, Destination: r.destination, Existing: true})
			if err != nil || cv.State != core.StateRecovering {
				r.t.Fatalf("a setup without its host: %v, state %s, error %+v; want it waiting", err, cv.State, cv.Error)
			}
			withhold()
			r.disp.setOffline(repoHost, false)
			return r.awaitWhile(cv.ID, core.StateRecovering, core.StateApplying)
		},
		"once its secret step has read the old one": func(r *repoRig, withhold func()) core.ChangeView {
			plain := kids{reg: r.reg, ctrl: r.ctrl, agents: r.agents}
			r.ctrl.SetChildren(childHook{kids: plain, step: "keep", before: withhold})
			defer r.ctrl.SetChildren(plain)
			_, cv := r.init(true)
			return cv
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepoRig(t)
			r.setUp(repoHost, false)
			r.forget(repoHost)
			r.run.set(map[string]core.CmdResult{"cat config": opened})
			cv := begin(r, func() {
				r.updateMeanwhile(r.withholding("S3CRET-new"))
				r.run.set(map[string]core.CmdResult{"cat config": opened})
			})
			if cv.State != core.StateFailed || cv.Error == nil || !strings.Contains(cv.Error.Message, string(errcode.PlanStateChanged)) {
				t.Errorf("the setup ends %s, error %+v; want it refused", cv.State, cv.Error)
			}
			if len(r.run.envs) != 0 || r.agentRows() != 0 {
				t.Errorf("after the update the host opened the repository with %v, and has %d; want it asked for nothing", r.run.envs, r.agentRows())
			}
			// The next setup is an admin's word again.
			r.setUp(repoHost, true)
			if got := r.hostSecret(repoHost); got != "S3CRET-new" || len(r.listed().CredentialsWithheld) != 0 {
				t.Errorf("set up again the host holds %q, withheld from %v; want the credentials of now", got, r.listed().CredentialsWithheld)
			}
		})
	}
}

// An adoption is planned for a host as it was then. An update that leaves the
// host out is a later word of an admin.
func TestAdoptionPlannedBeforeItsHostIsWithheld(t *testing.T) {
	r := newRepoRig(t)
	r.claim(r.destination, r.here())
	r.watch(&hostReads{})
	pv, err := r.plan(admin, "adopt", controller.AdoptInput{HostID: repoHost, Destination: r.destination, Password: "made-up-password"})
	if err != nil {
		t.Fatal(err)
	}
	r.env.run("update", r.withholding("S3CRET-new"))
	_, err = r.ctrl.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{})
	wantCode(t, "an adoption planned before the update", err, errcode.PlanStateChanged)
}

// An adoption records the repository before its change ends. A tick that reads
// the record in between does not take the change for one that failed.
func TestTickWhileAnAdoptionEnds(t *testing.T) {
	r := newRepoRig(t)
	r.claim(r.destination, r.here())
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	_, cv, err := r.adopt(repoHost, "made-up-password")
	if err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	r.sql(`UPDATE core_changes SET state = 'applying' WHERE id = ?`, cv.ID)
	r.watch(&hostReads{read: func() { r.sql(`UPDATE core_changes SET state = 'completed' WHERE id = ?`, cv.ID) }})
	if withheld := r.listed().CredentialsWithheld; len(withheld) != 0 {
		t.Errorf("the adoption completed, yet the credentials are withheld from %v", withheld)
	}
}

func TestOnlyTheNamedHostIsWithheld(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.addHost("h2", "web-2")
	r.setUp("h2", false)
	r.env.run("update", r.withholding("S3CRET-new"))
	for host, want := range map[string]string{repoHost: secret, "h2": "S3CRET-new"} {
		if err := r.push(host); err != nil || r.hostSecret(host) != want {
			t.Errorf("host %s holds %q, push: %v; want %q", host, r.hostSecret(host), err, want)
		}
	}
}

// A host chooses the ids of its plans. One it names like the update that
// withheld the credentials from another host is still a plan of its own.
func TestForgetNamedLikeAnUpdate(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.watch(&hostReads{})
	r.addHost("h2", "web-2")
	r.setUp("h2", false)
	_, cv := r.env.run("update", r.withholding("S3CRET-new"))
	forget := r.planForget("h2")
	forget.PlanID = cv.ID
	r.index("h2", forget)
	r.sent(forget, true)
	r.sent(forget, false)
	for host, want := range map[string]string{repoHost: secret, "h2": "S3CRET-new"} {
		r.sql(`UPDATE backups_repo_passwords SET state = 'attached'`)
		if err := r.push(host); err != nil || r.hostSecret(host) != want {
			t.Errorf("host %s holds %q, push: %v; want %q", host, r.hostSecret(host), err, want)
		}
	}
}

// What a withheld host claims to hold does not hold up the update that leaves
// it out.
func TestWithheldHostHoldsNothingUp(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.watch(lists(t, r.entry(900)))
	in := r.withholding("")
	d, _ := r.env.run("update", in)
	if d.CredentialsVersion != 2 || r.hostSecret(repoHost) != secret {
		t.Errorf("the update made version %d, the host holds %q; want version 2, and nothing sent", d.CredentialsVersion, r.hostSecret(repoHost))
	}
}

// entry is web-1's repository as an honest list has it, but for the
// credentials version.
func (r *repoRig) entry(version int) backups.RepoListEntry {
	r.t.Helper()
	var attachment string
	if err := r.env.db.Read().QueryRow(`SELECT attachment FROM backups_repo_passwords WHERE host_id = ?`, repoHost).Scan(&attachment); err != nil {
		r.t.Fatal(err)
	}
	return backups.RepoListEntry{Destination: r.destination, Location: "s3:https://minio:9000/b/p/web-1", Attachment: attachment, CredentialsVersion: version}
}

// A list can tell of the forget and of another repository at once. The setup
// was of the one that was given up.
func TestForgottenAndClaimedInOneList(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.watch(&hostReads{})
	r.forgetLocally(repoHost)
	r.claim(r.destination, r.here())
	r.watch(&hostReads{})
	r.wantWithheld("forgotten and claimed", "S3CRET-new")
}

// planHook runs before a plan is made on a host.
type planHook struct {
	*hostDispatch
	before func(input json.RawMessage)
}

func (d planHook) Plan(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
	d.before(in)
	return d.hostDispatch.Plan(ctx, p, host, a, in, o)
}

// The credentials of several destinations are sent one after the other, which
// takes as long as the host does. What is given up meanwhile is sent nothing.
func TestGivenUpWhileOthersAreSent(t *testing.T) {
	r := newRepoRig(t)
	first := r.destination
	r.setUp(repoHost, false)
	in := rotated("AKIA1", secret)
	in.Name, in.S3.Prefix = "second", "second"
	second, _ := r.env.run("create", in)
	r.destination = second.ID
	r.setUp(repoHost, false)
	changed := func(key string) map[string]controller.DestinationUpdateInput {
		other := rotated("AKIA1", key)
		other.Name, other.S3.Prefix = "second", "second"
		return map[string]controller.DestinationUpdateInput{first: updateOf(first, rotated("AKIA1", key)), second.ID: updateOf(second.ID, other)}
	}
	for _, u := range changed("S3CRET-2") {
		r.env.run("update", u)
	}

	var sent []string
	d := planHook{hostDispatch: r.disp, before: func(raw json.RawMessage) {
		if sent = append(sent, string(raw)); len(sent) > 1 {
			return
		}
		r.destination = first
		if strings.Contains(string(raw), first) {
			r.destination = second.ID
		}
		r.forget(repoHost)
		r.env.run("update", changed("S3CRET-3")[r.destination])
	}}
	if err := controller.PushCredentials(context.Background(), ext.Deps{DB: r.env.db, Sealer: coretest.Sealer{}, Dispatch: d}, repoHost); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 || !strings.Contains(sent[0], "S3CRET-2") {
		t.Errorf("the host was sent %q; want the credentials of the destination it still uses alone", sent)
	}
}

// A host has one repository at a destination, so an answer that names one
// twice is no list.
func TestRepoListNamesADestinationOnce(t *testing.T) {
	r := newRepoRig(t)
	entry := func(prefix string) backups.RepoListEntry {
		return backups.RepoListEntry{Destination: r.destination, Location: "s3:https://minio:9000/b/" + prefix + "/web-1", Attachment: "A1"}
	}
	r.watch(lists(t, entry("guess"), entry("p")))
	if got := r.usedBy(); len(got) != 0 {
		t.Errorf("the destination is used by %v", got)
	}
}

// A host that gave its repository up needs no credentials any more, and gets
// those of the day when it attaches the repository again.
func TestNoCredentialsAfterAForget(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.forget(repoHost)
	r.watch(&hostReads{})
	r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-rotated")))
	r.watch(&hostReads{})
	if err := r.push(repoHost); err != nil || len(r.disp.plans) != 0 {
		t.Errorf("a host without its repository was sent %v, %v; want nothing", r.disp.plans, err)
	}
	r.setUp(repoHost, true)
	if got := r.hostSecret(repoHost); got != "S3CRET-rotated" || len(r.listed().OutOfDate) != 0 {
		t.Errorf("attached again the host holds %q, out of date: %v; want the new credentials", got, r.listed().OutOfDate)
	}
}

// A host backs up to a repository whose password the controller lacks: after
// the controller was restored from an older backup, after a setup that was
// abandoned half way, or once a machine was added again under a new record.
// It uses the destination like any other host.
func TestRepositoryWithoutAHeldPassword(t *testing.T) {
	for _, c := range []struct {
		name     string
		pinnedBy string // whose held password keeps the destination in its place
		lose     func(r *repoRig) (host, hostName string)
	}{
		{"the controller restored from before the setup", "", func(r *repoRig) (string, string) {
			r.setUp(repoHost, false)
			r.sql(`DELETE FROM backups_repo_passwords`)
			return repoHost, "web-1"
		}},
		{"a first setup abandoned after the host attached it", "", func(r *repoRig) (string, string) {
			r.abandonSetup(false, func() {
				r.watch(&hostReads{})
				if _, err := r.planDelete(); errcode.From(err).Code != errcode.BackupsDestinationInUse || len(r.usedBy()) != 0 {
					r.t.Errorf("while the setup is stuck: delete %v, used by %v; want the setup alone to hold it", err, r.usedBy())
				}
			})
			return repoHost, "web-1"
		}},
		{"the machine added again under a new record", "web-1", func(r *repoRig) (string, string) {
			r.setUp(repoHost, false)
			image := r.image(repoHost)
			r.hostAction("revoke", repoHost)
			r.hostAction("delete", repoHost)
			r.addHost("h9", "web-9")
			r.putBack("h9", image)
			return "h9", "web-9"
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepoRig(t)
			host, name := c.lose(r)
			r.watch(&hostReads{})
			r.wantUsed("listed by the host, no password held", name)
			if got := r.listed(); !slices.Equal(got.WithoutPassword, []string{name}) || len(got.CannotForget) != 0 {
				t.Errorf("without a password %v, cannot forget %v; want %s and none", got.WithoutPassword, got.CannotForget, name)
			}
			// A forget deletes the only copy of the password besides the kit.
			if _, err := r.planDelete(); err == nil || !strings.Contains(err.Error(), "save the recovery kit of "+name) {
				t.Errorf("delete: %v; want the recovery kit of %s saved before the forget", err, name)
			}

			// The host's word does not keep the destination where it is, as a held
			// password does, also that of a record that is gone. The plan says
			// that the host is sent nothing.
			moved := rotated("AKIA2", "S3CRET-rotated")
			moved.S3.Bucket = "other"
			pv, err := r.env.plan("update", updateOf(r.destination, moved))
			switch {
			case c.pinnedBy == "":
				if err != nil || !strings.Contains(diffText(pv), "not sent to "+name) {
					t.Errorf("a new bucket: %v, plan\n%s\nwant %s named as sent nothing", err, diffText(pv), name)
				}
			case errcode.From(err).Code != errcode.BackupsDestinationInUse, !strings.Contains(err.Error(), c.pinnedBy), strings.Contains(err.Error(), name):
				t.Errorf("a new bucket: %v; want it refused for %s alone", err, c.pinnedBy)
			}
			if got := r.listed().OutOfDate; len(got) != 0 {
				t.Errorf("out of date before the update: %v", got)
			}
			r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-rotated")))
			r.watch(&hostReads{})
			if got := r.listed().OutOfDate; !slices.Equal(got, []string{name}) || r.hostSecret(host) != secret {
				t.Errorf("after the update %v is out of date and the host holds %q; want %s, and its old credentials", got, r.hostSecret(host), name)
			}

			r.forget(host)
			r.watch(&hostReads{})
			if got := r.usedBy(); len(got) != 0 {
				t.Errorf("after the forget the destination is used by %v", got)
			}
			var rows int
			if err := r.env.db.Read().QueryRow(`SELECT count(*) FROM backups_repo_passwords WHERE host_id = ?`, host).Scan(&rows); err != nil || rows != 0 {
				t.Errorf("%d rows are left of a host without a password, %v", rows, err)
			}
			if cv, err := r.env.apply("delete", controller.IDInput{ID: r.destination}); err != nil || cv.State != core.StateCompleted {
				t.Errorf("delete after the forget: %v, state %s, error %+v", err, cv.State, cv.Error)
			}
		})
	}
}

// The controller cannot tell which credentials a host holds that it did not
// set up: an equal version number says nothing once the controller went back
// to an older backup and numbered its own changes again. So it sends the
// credentials whatever the number, as soon as it may.
func TestCredentialsForAHostTheControllerDidNotKnow(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-from-before")))
	if err := r.push(repoHost); err != nil {
		t.Fatal(err)
	}
	r.sql(`DELETE FROM backups_repo_passwords`)
	r.sql(`UPDATE backups_destinations SET credentials_version = 1`)
	r.disp.setOffline(repoHost, true)
	r.watch(&hostReads{})
	if d, _ := r.env.run("update", updateOf(r.destination, rotated("AKIA3", "S3CRET-since"))); d.CredentialsVersion != 2 {
		t.Fatalf("credentials version %d, want the number the host has already", d.CredentialsVersion)
	}
	r.disp.setOffline(repoHost, false)
	r.watch(&hostReads{})
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	if _, cv, err := r.adopt(repoHost, r.kit(repoHost).Password); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	if got := r.listed(); !slices.Equal(got.OutOfDate, []string{"web-1"}) || len(got.WithoutPassword) != 0 {
		t.Errorf("once adopted, out of date %v and without a password %v; want web-1 and none", got.OutOfDate, got.WithoutPassword)
	}
	r.watch(&hostReads{})
	if got := r.hostSecret(repoHost); got != "S3CRET-since" || len(r.listed().OutOfDate) != 0 {
		t.Errorf("the host holds %q, out of date: %v; want the credentials of now", got, r.listed().OutOfDate)
	}
}

// restored puts the controller's record of the rig's repository back to what
// it was when f was called, as a restore from a backup taken then does.
func (r *repoRig) restored(since func()) {
	r.t.Helper()
	var state, attachment, setUpBy string
	if err := r.env.db.Read().QueryRow(`SELECT state, attachment, set_up_by FROM backups_repo_passwords WHERE host_id = ?`, repoHost).
		Scan(&state, &attachment, &setUpBy); err != nil {
		r.t.Fatal(err)
	}
	r.sql(`CREATE TABLE given_up AS SELECT origin FROM backups_given_up`)
	since()
	r.sql(`UPDATE backups_repo_passwords SET state = ?, attachment = ?, set_up_by = ? WHERE host_id = ?`, state, attachment, setUpBy, repoHost)
	r.sql(`DELETE FROM backups_given_up WHERE origin NOT IN (SELECT origin FROM given_up)`)
	r.mark()
}

// backUp keeps the destinations as they are for restoreDestinations.
func (r *repoRig) backUp() {
	r.t.Helper()
	r.sql(`CREATE TABLE backup AS SELECT * FROM backups_destinations`)
}

// restoreDestinations puts the destinations back to the last backUp and marks
// the database, as a restore of the controller does. What the backup said of
// the repositories is for the caller to put back before.
func (r *repoRig) restoreDestinations() {
	r.t.Helper()
	r.sql(`UPDATE backups_destinations SET fields_json = b.fields_json, secret_ct = b.secret_ct, secrets_tag = b.secrets_tag,
		credentials_version = b.credentials_version, public_key = b.public_key FROM backup b WHERE b.id = backups_destinations.id`)
	r.mark()
}

// mark is what a restore of the controller does to the restored database.
func (r *repoRig) mark() {
	r.t.Helper()
	if err := backup.Mark(context.Background(), r.env.db, quarantine.Marker{Tx: "01JTXMARKER000000000000000"}); err != nil {
		r.t.Fatal(err)
	}
}

// A backup of the controller says what a host had forgotten when it was taken.
// After a restore only the host can say what still holds.
func TestForgottenBeforeAControllerRestore(t *testing.T) {
	for _, c := range []struct {
		name  string
		since func(r *repoRig)
		used  bool // once the host has answered
	}{
		{"attached again since", func(r *repoRig) { r.setUp(repoHost, true) }, true},
		{"attached and forgotten again since", func(r *repoRig) { r.setUp(repoHost, true); r.forget(repoHost) }, false},
		{"nothing since", func(*repoRig) {}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepoRig(t)
			r.setUp(repoHost, false)
			r.forget(repoHost)
			r.watch(&hostReads{})
			if got := r.usedBy(); len(got) != 0 {
				t.Fatalf("before the backup the destination is used by %v", got)
			}
			r.restored(func() { c.since(r) })
			r.disp.setOffline(repoHost, true)
			r.watch(&hostReads{})
			r.wantUsed("restored, with the host offline", "web-1")
			r.disp.setOffline(repoHost, false)
			r.watch(&hostReads{})
			if c.used {
				r.wantUsed("restored, once the host answered", "web-1")
				r.forget(repoHost)
				r.watch(&hostReads{})
			}
			if got := r.usedBy(); len(got) != 0 {
				t.Errorf("restored, once the host said it forgot: the destination is used by %v", got)
			}
		})
	}
}

// A backup knows the setups of its time, not what was given up after it. A
// controller restored from it sends nobody anything until an admin changes the
// destination, whose plan names the hosts, or sets one up again.
func TestNothingIsSentOnABackupsWord(t *testing.T) {
	restored := func(t *testing.T) *repoRig {
		r := newRepoRig(t)
		r.setUp(repoHost, false)
		r.watch(&hostReads{})
		r.disp.setOffline(repoHost, true)
		r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-of-now")))
		image := r.image(repoHost)
		r.disp.setOffline(repoHost, false)
		r.restored(func() { r.forget(repoHost) })
		r.putBack(repoHost, image)
		r.disp.plans = nil
		for range 2 {
			r.watch(&hostReads{})
			if err := r.push(repoHost); err != nil {
				t.Error(err)
			}
		}
		if got := r.hostSecret(repoHost); got != secret || len(r.disp.plans) != 0 {
			t.Fatalf("restored, the host holds %q after %v; want nothing sent to it", got, r.disp.plans)
		}
		return r
	}
	wantSent := func(t *testing.T, r *repoRig, want string) {
		t.Helper()
		r.watch(&hostReads{})
		if got := r.hostSecret(repoHost); got != want {
			t.Errorf("the host holds %q, want %q", got, want)
		}
	}
	t.Run("an update that names it", func(t *testing.T) {
		r := restored(t)
		in := updateOf(r.destination, rotated("AKIA2", "S3CRET-next"))
		if pv, err := r.env.plan("update", in); err != nil || !strings.Contains(diffText(pv), "+ sent to web-1 from now on") {
			t.Errorf("update: %v, plan\n%s\nwant web-1 named", err, diffText(pv))
		}
		r.env.run("update", in)
		wantSent(t, r, "S3CRET-next")
		if pv, err := r.env.plan("update", in); err != nil || strings.Contains(diffText(pv), "from now on") {
			t.Errorf("the next update: %v, plan\n%s\nwant no more said of the backup", err, diffText(pv))
		}
	})
	t.Run("an update that leaves it out", func(t *testing.T) {
		r := restored(t)
		if pv, err := r.env.plan("update", r.withholding("S3CRET-next")); err != nil || strings.Contains(diffText(pv), "from now on") {
			t.Errorf("update: %v, plan\n%s\nwant web-1 not promised anything", err, diffText(pv))
		}
		r.env.run("update", r.withholding("S3CRET-next"))
		wantSent(t, r, secret)
		r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-third")))
		wantSent(t, r, secret)
	})
	t.Run("an undo", func(t *testing.T) {
		r := restored(t)
		var update string
		if err := r.env.db.Read().QueryRow(`SELECT max(id) FROM core_changes WHERE action = 'backups.destination.update'`).Scan(&update); err != nil {
			t.Fatal(err)
		}
		r.env.undo(update)
		wantSent(t, r, secret)
	})
	t.Run("a setup", func(t *testing.T) {
		r := restored(t)
		r.forget(repoHost)
		r.setUp(repoHost, true)
		wantSent(t, r, "S3CRET-of-now")
		in := updateOf(r.destination, rotated("AKIA2", "S3CRET-next"))
		if pv, err := r.env.plan("update", in); err != nil || strings.Contains(diffText(pv), "from now on") {
			t.Errorf("the next update: %v, plan\n%s\nwant nothing said of the backup", err, diffText(pv))
		}
		r.env.run("update", in)
		wantSent(t, r, "S3CRET-next")
	})
}

// lostAnswer applies on the host and loses the answer.
type lostAnswer struct{ *hostDispatch }

func (d lostAnswer) Apply(ctx context.Context, p core.Principal, host string, a core.ActionRef, planID string, o core.ApplyOptions) (core.ChangeView, error) {
	if _, err := d.hostDispatch.Apply(ctx, p, host, a, planID, o); err != nil {
		return core.ChangeView{}, err
	}
	return core.ChangeView{}, errors.New("the connection broke")
}

// After a restore a version this controller did not send is somebody else's
// newer secret. One that it sent is its own, whether or not it heard so.
func TestPushWithALostAnswerAfterARestore(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.watch(&hostReads{})
	r.mark()
	r.watch(&hostReads{})
	in := rotated("AKIA1", "")
	in.Name = "renamed"
	r.env.run("update", updateOf(r.destination, in))
	if err := controller.PushCredentials(context.Background(), ext.Deps{DB: r.env.db, Sealer: coretest.Sealer{}, Dispatch: lostAnswer{r.disp}}, repoHost); err == nil {
		t.Fatal("the push heard its answer")
	}
	r.watch(&hostReads{})
	if d := r.listed(); len(d.NewerCredentials) != 0 || len(d.OutOfDate) != 0 {
		t.Errorf("newer credentials on %v, out of date on %v; want none", d.NewerCredentials, d.OutOfDate)
	}
	in.Name = "renamed-again"
	r.env.run("update", updateOf(r.destination, in))
	r.watch(&hostReads{})
	if got := r.pushedVersion(repoHost); got != 3 {
		t.Errorf("the host was sent version %d of the next change, want 3", got)
	}
}

// A revoked host is sent nothing, so what it said last of its credentials holds
// nothing up. It is shown all the same: it can be enrolled again.
func TestRevokedHostHoldsNothingUp(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.watch(&hostReads{})
	_, cv := r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-2")))
	r.watch(lists(t, r.entry(900)))
	renamed := rotated("AKIA2", "")
	renamed.Name = "renamed"
	_, err := r.env.plan("update", updateOf(r.destination, renamed))
	wantField(t, "a rename while the host is enrolled", err, "/s3/secretKey")
	r.hostAction("revoke", repoHost)
	if got := r.listed().NewerCredentials; !slices.Equal(got, []string{"web-1"}) {
		t.Errorf("newer credentials on %v, want web-1", got)
	}
	if _, err := r.env.plan("update", updateOf(r.destination, renamed)); err != nil {
		t.Errorf("a rename once the host is revoked: %v", err)
	}
	r.env.undo(cv.ID)
}

// A host that says it has a repository at a destination uses it, wherever that
// lies. When it lies elsewhere than the destination, or than where an admin set
// it up, the list and the log say so. Only the password of one that was set up
// keeps the destination from being moved.
func TestWhereARepositoryLies(t *testing.T) {
	r := newRepoRig(t)
	s3 := rotated("AKIA2", "S3CRET-rotated")
	s3.S3.Bucket = "moved"
	box := sftpInput(t, "box")
	first, _ := r.env.run("create", box)
	box.SFTP.User = "newuser"
	r.env.run("update", updateOf(first.ID, box))
	box.SFTP.BasePath = "/srv/moved"
	six := sftpInput(t, "box at an address")
	six.SFTP.Host, six.SFTP.KnownHosts = "2001:db8::1", knownHosts(t, "2001:db8::1")
	second, _ := r.env.run("create", six)
	six.SFTP.BasePath = "/srv/moved"
	moves := map[string]controller.DestinationUpdateInput{r.destination: updateOf(r.destination, s3), first.ID: updateOf(first.ID, box),
		second.ID: updateOf(second.ID, six)}
	for _, c := range []struct {
		name, destination, location string
		there, own                  bool // at the destination, and where web-1 was set up
	}{
		{"no location", r.destination, "", true, true},
		{"another bucket", r.destination, "s3:https://minio:9000/other/p/web-1", false, false},
		{"a folder below", r.destination, "s3:https://minio:9000/b/p/deeper/web-1", false, false},
		{"a longer prefix", r.destination, "s3:https://minio:9000/b/p2/web-1", false, false},
		{"no host's name", r.destination, "s3:https://minio:9000/b/p/", false, false},
		{"the destination's own", r.destination, "s3:https://minio:9000/b/p/web-1", true, true},
		{"another host name at the destination", r.destination, "s3:https://minio:9000/b/p/old-name", true, false},
		{"another server", first.ID, "sftp:newuser@other.example.com:/srv/restic/web-1", false, false},
		{"no user", first.ID, "sftp:backup.example.com:/srv/restic/web-1", false, false},
		{"the user the destination had before", first.ID, "sftp:backup@backup.example.com:/srv/restic/web-1", true, true},
		{"another path at an address", second.ID, "sftp://backup@[2001:db8::1]//srv/web-1", false, false},
		{"an address", second.ID, "sftp://backup@[2001:db8::1]//srv/restic/web-1", true, true},
	} {
		for _, setUp := range []bool{false, true} {
			label, want := c.name, c.there
			r.sql(`DELETE FROM backups_repo_passwords`)
			r.destination = c.destination
			if setUp {
				label, want = c.name+", set up", c.own
				r.sql(`INSERT INTO backups_repo_passwords (host_id, destination_id, password_ct, location, attachment, set_up_by) VALUES (?, ?, x'00', ?, 'A1', 'C1')`,
					repoHost, c.destination, r.listed().Location+"/web-1")
			}
			var log bytes.Buffer
			tick := r.watcher(lists(t, backups.RepoListEntry{Destination: c.destination, Location: c.location, Attachment: "A1", CredentialsVersion: 1}), &log)
			for range 2 {
				if err := tick(); err != nil {
					t.Fatal(err)
				}
			}
			r.wantUsed(label, "web-1")
			said, listed := strings.Count(log.String(), "not where its destination is"), r.listed().Elsewhere
			if want && (said != 0 || len(listed) != 0) || !want && (said != 1 || !slices.Equal(listed, []string{"web-1"})) || strings.Contains(log.String(), "/web-1") {
				t.Errorf("%s: elsewhere %v, and the log says\n%s\nwant it in its place: %v, else told once, and no location", label, listed, log.String(), want)
			}
			if _, err := r.env.plan("update", moves[c.destination]); (errcode.From(err).Code == errcode.BackupsDestinationInUse) != setUp || err != nil && !setUp {
				t.Errorf("%s: a move of the destination: %v; want it refused: %v", label, err, setUp)
			}
		}
	}
	r.sql(`DELETE FROM backups_repo_passwords`)
	r.watch(lists(t, backups.RepoListEntry{Destination: r.destination, Location: strings.Repeat("a", 3000), Attachment: "A1"}))
	if got := r.usedBy(); len(got) != 0 {
		t.Errorf("a location of 3000 bytes was stored for %v", got)
	}
}

// The ways the guide gives an admin for a host that is asked nothing: neither
// takes the repository from it, so the plans that use it stay.
func TestAdoptionOfARepositoryInUse(t *testing.T) {
	for name, prepare := range map[string]func(r *repoRig) (location string){
		"after a forget whose answer was lost": func(r *repoRig) string {
			pv := core.PlanView{PlanID: "01M9599QM0AAAAAAAAAAAAAAAA", HostID: repoHost, Action: "backups.repo.forget", Version: 1}
			r.index(repoHost, pv)
			r.sent(pv, true)
			return ""
		},
		"at another place than an admin set it up": func(r *repoRig) string {
			if _, err := r.agentDB.Writer().Exec(`UPDATE backups_repos SET location = replace(location, 'web-1', 'old-name')`); err != nil {
				r.t.Fatal(err)
			}
			r.watch(&hostReads{})
			if got := r.listed().Elsewhere; !slices.Equal(got, []string{"web-1"}) {
				r.t.Errorf("elsewhere %v, want web-1", got)
			}
			r.env.run("update", r.withholding(""))
			return r.here().Location("old-name")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepoRig(t)
			r.setUp(repoHost, false)
			if _, err := r.agentDB.Writer().Exec(`INSERT INTO backups_plans (slug, repo, sources_json, schedule, retention_json, timeout_s, created_at)
				SELECT 'daily', destination_id, '[]', 'daily', '{}', 60, '' FROM backups_repos`); err != nil {
				t.Fatal(err)
			}
			location := prepare(r)
			r.watch(&hostReads{})
			if got := r.listed().CredentialsWithheld; !slices.Equal(got, []string{"web-1"}) {
				t.Errorf("the credentials are withheld from %v, want web-1", got)
			}
			r.run.set(map[string]core.CmdResult{"cat config": opened})
			_, cv, err := r.apply(admin, "adopt", controller.AdoptInput{HostID: repoHost, Destination: r.destination, Password: r.kit(repoHost).Password, Location: location})
			if err != nil || cv.State != core.StateCompleted {
				t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
			}
			r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-new")))
			r.watch(&hostReads{})
			if d := r.listed(); r.hostSecret(repoHost) != "S3CRET-new" || len(d.CredentialsWithheld)+len(d.Elsewhere) != 0 {
				t.Errorf("the host holds %q, withheld from %v, elsewhere %v; want the new credentials and none", r.hostSecret(repoHost), d.CredentialsWithheld, d.Elsewhere)
			}
		})
	}
}

// After a restore of the controller from an older backup the recovery kit
// brings a repository's password back, for as long as its host still shows it:
// at the destination the controller has, and at one that has to be added again.
func TestPasswordFromTheKitAfterAControllerRestore(t *testing.T) {
	for _, gone := range []bool{false, true} {
		t.Run(fmt.Sprintf("destination gone %v", gone), func(t *testing.T) {
			r := newRepoRig(t)
			r.run.repos = map[string]string{}
			r.setUp(repoHost, false)
			before, kit := r.destination, r.kit(repoHost)
			r.sql(`DELETE FROM backups_repo_passwords`)
			if gone {
				r.sql(`DELETE FROM backups_destinations`)
				d, _ := r.env.run("create", controller.DestinationInput{Name: "offsite", Kind: controller.KindS3, S3: &controller.S3Input{
					Endpoint: "https://minio:9000", Bucket: "b", Prefix: "p", AccessKeyID: "AKIA1", SecretKey: secret}})
				r.destination = d.ID
			}
			r.watch(&hostReads{})
			if !gone {
				r.forget(repoHost)
				r.watch(&hostReads{})
			}
			for _, c := range []struct {
				existing bool
				code     errcode.Code
			}{{false, errcode.BackupsRepoExists}, {true, errcode.BackupsWrongPassword}} {
				if _, cv := r.init(c.existing); cv.State == core.StateCompleted || cv.Error == nil || !strings.Contains(cv.Error.Message, string(c.code)) {
					t.Fatalf("a setup with existing %v: %s, error %+v; want %s", c.existing, cv.State, cv.Error, c.code)
				}
			}
			if _, cv, err := r.adopt(repoHost, kit.Password); err != nil || cv.State != core.StateCompleted {
				t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
			}
			if _, cv := r.init(true); cv.State != core.StateCompleted || r.kit(repoHost) != kit || len(r.run.repos) != 1 {
				t.Errorf("a setup with the kit's password: %s, error %+v, kit %+v; want the repository from before", cv.State, cv.Error, r.kit(repoHost))
			}
			if gone {
				now := r.destination
				r.destination = before
				r.forget(repoHost)
				r.destination = now
			}
			r.watch(&hostReads{})
			r.wantUsed("with the kit's password", "web-1")
			if got := r.listed().WithoutPassword; len(got) != 0 {
				t.Errorf("without a password: %v, want none", got)
			}
		})
	}
}

// A destination that was moved after the backup the controller was restored
// from is back at its old place, while its hosts have their repositories at
// the new one. They count as they are, and it can be moved after them.
func TestDestinationMovedSinceTheBackup(t *testing.T) {
	r := newRepoRig(t)
	r.backUp()
	moved := rotated("AKIA2", "S3CRET-moved")
	moved.S3.Prefix = "new"
	r.env.run("update", updateOf(r.destination, moved))
	r.setUp(repoHost, false)
	r.restoreDestinations()
	r.sql(`DELETE FROM backups_repo_passwords`)

	var log bytes.Buffer
	tick := r.watcher(&hostReads{}, &log)
	for range 3 {
		if err := tick(); err != nil {
			t.Fatal(err)
		}
		r.wantUsed("at the place it was moved to", "web-1")
	}
	if got := r.listed().WithoutPassword; !slices.Equal(got, []string{"web-1"}) || slices.Contains(r.disp.plans, repoHost+" backups.repo.credentials") {
		t.Errorf("without a password %v, sent %v; want web-1 and nothing", got, r.disp.plans)
	}
	if text := log.String(); strings.Count(text, "not where its destination is") != 1 || strings.Contains(text, "minio") {
		t.Errorf("the log says\n%s\nwant the host's repository named once, without its location", text)
	}
	pw := r.kit(repoHost).Password
	_, _, err := r.adopt(repoHost, pw)
	wantCode(t, "adopt of a repository at the new place", err, errcode.PlanStateChanged)
	if err == nil || !strings.Contains(err.Error(), "moved") {
		t.Errorf("adopt of a repository at the new place: %v; want the way out", err)
	}

	r.env.run("update", updateOf(r.destination, moved))
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	if _, cv, err := r.adopt(repoHost, pw); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt once the destination is at the new place again: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	r.watch(&hostReads{})
	if d := r.listed(); r.hostSecret(repoHost) != "S3CRET-moved" || len(d.WithoutPassword) != 0 || len(d.OutOfDate) != 0 {
		t.Errorf("the host holds %q, without a password %v, out of date %v; want the credentials of now", r.hostSecret(repoHost), d.WithoutPassword, d.OutOfDate)
	}
	_, err = r.env.plan("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-moved")))
	wantCode(t, "a move back", err, errcode.BackupsDestinationInUse)
}

// A destination that was added after that backup is gone from the controller,
// which can only say that a host has a repository at one it does not have.
func TestRepositoryAtAnUnknownDestination(t *testing.T) {
	r := newRepoRig(t)
	stranger := lists(t, backups.RepoListEntry{Destination: "D-unknown", Location: "s3:https://minio:9000/b/q/web-1", Attachment: "A1"})
	var log bytes.Buffer
	d := &hostReads{}
	tick := r.watcher(d, &log)
	for i, c := range []struct {
		answer func() (json.RawMessage, error)
		said   int
	}{{stranger.answer, 1}, {stranger.answer, 1}, {nil, 1}, {stranger.answer, 2}} {
		d.answer = c.answer
		if err := tick(); err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(log.String(), "destinations the controller does not have"); got != c.said {
			t.Errorf("after %d answers the log says it %d times, want %d:\n%s", i+1, got, c.said, log.String())
		}
	}
	if strings.Contains(log.String(), "minio") {
		t.Errorf("the log says where the repository is:\n%s", log.String())
	}
}

// What a host says of a destination the controller does not have is no use of
// any, and a host that is gone holds nothing.
func TestRepositoriesTheControllerHasNoUseFor(t *testing.T) {
	r := newRepoRig(t)
	r.watch(&hostReads{answer: func() (json.RawMessage, error) {
		return json.RawMessage(`{"repos":[{"destination":"D-unknown","attachment":"A1"}]}`), nil
	}})
	count := func(want int) {
		t.Helper()
		var rows int
		if err := r.env.db.Read().QueryRow(`SELECT count(*) FROM backups_repo_passwords`).Scan(&rows); err != nil || rows != want {
			t.Errorf("%d rows, %v; want %d", rows, err, want)
		}
	}
	count(0)

	r.setUp(repoHost, false)
	r.sql(`DELETE FROM backups_repo_passwords`)
	r.watch(&hostReads{})
	count(1)
	r.hostAction("revoke", repoHost)
	r.hostAction("delete", repoHost)
	if got := r.usedBy(); len(got) != 0 {
		t.Errorf("the destination is used by %v, whose record is gone", got)
	}
	if v := r.env.undo(r.created); v.State != core.StateReverted {
		t.Errorf("undo of the creation once nothing uses the destination: %s, error %+v", v.State, v.Error)
	}
	count(0)
}

// A controller restored from a backup knows a destination's credentials of
// then under a number the hosts have passed, and a host takes none that are
// older than its own. The next change has to reach them, and it must not
// replace what they hold with the secret of the backup.
func TestCredentialsAfterAControllerRestore(t *testing.T) {
	for _, held := range []bool{true, false} {
		t.Run(fmt.Sprintf("password held %v", held), func(t *testing.T) {
			r := newRepoRig(t)
			r.setUp(repoHost, false)
			r.backUp()
			var last string
			for i := range 3 {
				_, cv := r.env.run("update", updateOf(r.destination, rotated("AKIA2", fmt.Sprintf("S3CRET-%d", i))))
				last = cv.ID
				r.watch(&hostReads{})
			}
			r.sql(`UPDATE backups_repo_passwords SET offered_version = 1, pushed_version = 1, host_version = 1`)
			if !held {
				r.sql(`DELETE FROM backups_repo_passwords`)
			}
			r.restoreDestinations()
			r.watch(&hostReads{})
			d := r.listed()
			if d.CredentialsVersion != 1 || !slices.Equal(d.NewerCredentials, []string{"web-1"}) || len(d.OutOfDate) != 0 {
				t.Errorf("after the restore version %d, newer on %v, out of date on %v; want the controller behind web-1", d.CredentialsVersion, d.NewerCredentials, d.OutOfDate)
			}

			if !held {
				r.run.set(map[string]core.CmdResult{"cat config": opened})
				if _, cv, err := r.adopt(repoHost, r.kit(repoHost).Password); err != nil || cv.State != core.StateCompleted {
					t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
				}
			}
			renamed := rotated("AKIA1", "")
			renamed.Name = "renamed"
			_, err := r.env.plan("update", updateOf(r.destination, renamed))
			wantField(t, "an update that keeps the secret of the backup", err, "/s3/secretKey")
			if fs := errcode.From(err).Fields; len(fs) != 1 || !strings.Contains(fs[0].Message, "web-1") {
				t.Errorf("an update that keeps the secret of the backup: %+v; want web-1 named", fs)
			}
			_, err = r.env.engine.Undo(context.Background(), admin, last, nil)
			wantCode(t, "an undo to an older secret", err, errcode.BackupsDestinationInUse)
			if err == nil || !strings.Contains(err.Error(), "web-1") {
				t.Errorf("an undo to an older secret: %v; want web-1 named", err)
			}
			r.disp.plans = nil
			r.watch(&hostReads{})
			if got := r.hostSecret(repoHost); got != "S3CRET-2" || len(r.disp.plans) != 0 {
				t.Errorf("after the restore the host holds %q and was asked for %v; want its newer credentials left alone", got, r.disp.plans)
			}

			r.env.run("update", updateOf(r.destination, rotated("AKIA3", "S3CRET-now")))
			if err := r.push(repoHost); err != nil {
				t.Errorf("a push of the change after the restore: %v", err)
			}
			r.watch(&hostReads{})
			d = r.listed()
			if got := r.hostSecret(repoHost); got != "S3CRET-now" || len(d.OutOfDate) != 0 || len(d.NewerCredentials) != 0 {
				t.Errorf("after the change the host holds %q, out of date %v, newer %v; want the credentials of now", got, d.OutOfDate, d.NewerCredentials)
			}
			renamed.S3.AccessKeyID = "AKIA3"
			if d, _ := r.env.run("update", updateOf(r.destination, renamed)); d.Name != "renamed" {
				t.Errorf("the destination is named %s, want it renamed without its secret again", d.Name)
			}
		})
	}
}

// A restored controller gives its numbers a second time, so its next one may be
// the one a host has already, with a newer secret than that of the backup. The
// host can have been offline when the number was given.
func TestBackupSecretUnderANumberTheHostHas(t *testing.T) {
	for _, held := range []bool{true, false} {
		t.Run(fmt.Sprintf("password held %v", held), func(t *testing.T) {
			r := newRepoRig(t)
			r.setUp(repoHost, false)
			r.backUp()
			r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-new")))
			r.watch(&hostReads{})
			r.sql(`UPDATE backups_repo_passwords SET offered_version = 1, pushed_version = 1, host_version = 1`)
			if !held {
				r.sql(`DELETE FROM backups_repo_passwords`)
			}
			r.restoreDestinations()
			renamed := rotated("AKIA1", "")
			renamed.Name = "renamed"
			if d, _ := r.env.run("update", updateOf(r.destination, renamed)); d.CredentialsVersion != 2 {
				t.Fatalf("credentials version %d, want the number the host has already", d.CredentialsVersion)
			}
			// The change wakes the pusher, which may come before the first list.
			if err := r.push(repoHost); err != nil {
				t.Error(err)
			}
			r.watch(&hostReads{})
			if !held {
				r.run.set(map[string]core.CmdResult{"cat config": opened})
				if _, cv, err := r.adopt(repoHost, r.kit(repoHost).Password); err != nil || cv.State != core.StateCompleted {
					t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
				}
			}
			r.watch(&hostReads{})
			if d := r.listed(); r.hostSecret(repoHost) != "S3CRET-new" || !slices.Equal(d.NewerCredentials, []string{"web-1"}) || len(d.OutOfDate) != 0 {
				t.Errorf("the host holds %q, newer on %v, out of date on %v; want its newer secret kept and shown", r.hostSecret(repoHost), d.NewerCredentials, d.OutOfDate)
			}
			_, err := r.env.plan("update", updateOf(r.destination, renamed))
			wantField(t, "another update without the secret", err, "/s3/secretKey")
			r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-new")))
			r.watch(&hostReads{})
			if d := r.listed(); r.pushedVersion(repoHost) != 3 || len(d.NewerCredentials) != 0 || len(d.OutOfDate) != 0 {
				t.Errorf("once the secret was entered the host was sent version %d, newer on %v, out of date on %v; want 3 and none", r.pushedVersion(repoHost), d.NewerCredentials, d.OutOfDate)
			}
		})
	}
}

// A host that was offline while the admin entered the current secret can be
// ahead of that change too. It takes nothing until the next one passes it.
func TestNewerCredentialsSeenAfterTheUpdate(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.backUp()
	now := updateOf(r.destination, rotated("AKIA2", "S3CRET-now"))
	for range 3 {
		r.env.run("update", now)
		r.watch(&hostReads{})
	}
	r.sql(`UPDATE backups_repo_passwords SET pushed_version = 1, host_version = 1`)
	r.restoreDestinations()
	r.disp.setOffline(repoHost, true)
	r.env.run("update", now)
	r.disp.setOffline(repoHost, false)
	r.disp.plans = nil
	r.watch(&hostReads{})
	if d := r.listed(); d.CredentialsVersion != 2 || !slices.Equal(d.NewerCredentials, []string{"web-1"}) || len(d.OutOfDate) != 0 || len(r.disp.plans) != 0 {
		t.Errorf("version %d, newer on %v, out of date on %v, asked for %v; want web-1 ahead of version 2 and left alone", d.CredentialsVersion, d.NewerCredentials, d.OutOfDate, r.disp.plans)
	}
	r.env.run("update", now)
	r.watch(&hostReads{})
	if d := r.listed(); d.CredentialsVersion != 5 || r.pushedVersion(repoHost) != 5 || len(d.NewerCredentials) != 0 || len(d.OutOfDate) != 0 {
		t.Errorf("version %d, sent %d, newer on %v, out of date on %v; want 5 and none", d.CredentialsVersion, r.pushedVersion(repoHost), d.NewerCredentials, d.OutOfDate)
	}
}

// Nothing is asked of an admin when the credentials did not change after the
// backup, and the changes since reach the hosts.
func TestUpdateAfterARestoreThatLostNothing(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.watch(&hostReads{})
	r.mark()
	in := rotated("AKIA1", "")
	for version := 2; version < 4; version++ {
		in.Name = fmt.Sprintf("renamed-%d", version)
		r.env.run("update", updateOf(r.destination, in))
		r.watch(&hostReads{})
		if d := r.listed(); d.CredentialsVersion != version || r.pushedVersion(repoHost) != version || len(d.NewerCredentials) != 0 || len(d.OutOfDate) != 0 {
			t.Errorf("version %d, sent %d, newer on %v, out of date on %v; want %d and none", d.CredentialsVersion, r.pushedVersion(repoHost), d.NewerCredentials, d.OutOfDate, version)
		}
	}
}

// What a first setup hands its host is this controller's, although it has no
// record of the repository when the setup is given up.
func TestVersionOfAnAbandonedFirstSetup(t *testing.T) {
	for _, listed := range []bool{true, false} {
		t.Run(fmt.Sprintf("listed before the adoption %v", listed), func(t *testing.T) {
			r := newRepoRig(t)
			r.mark()
			in := rotated("AKIA1", "")
			for version := 2; version < 4; version++ {
				in.Name = fmt.Sprintf("renamed-%d", version)
				r.env.run("update", updateOf(r.destination, in))
			}
			r.abandonSetup(false, func() {})
			if listed {
				r.watch(&hostReads{})
			}
			r.run.set(map[string]core.CmdResult{"cat config": opened})
			if _, cv, err := r.adopt(repoHost, r.kit(repoHost).Password); err != nil || cv.State != core.StateCompleted {
				t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
			}
			r.watch(&hostReads{})
			if newer := r.listed().NewerCredentials; len(newer) != 0 {
				t.Errorf("newer credentials than the controller's on %v, want none", newer)
			}
			in.Name = "renamed-4"
			pv, err := r.env.plan("update", updateOf(r.destination, in))
			if err != nil {
				t.Fatalf("an update that keeps the secret: %v", err)
			}
			if cv, err := r.env.applyLater(pv); err != nil || cv.State != core.StateCompleted {
				t.Fatalf("update: %v, state %s, error %+v", err, cv.State, cv.Error)
			}
			r.watch(&hostReads{})
			if got := r.pushedVersion(repoHost); got != 4 {
				t.Errorf("the host was sent version %d, want 4", got)
			}
		})
	}
}

// The credentials an admin enters after a restore take the place of those of the
// backup. An undo would bring these back and send them to every host, none of
// which says any more that it holds newer ones.
func TestUndoOfTheUpdateAfterARestore(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.watch(&hostReads{})
	r.mark()
	in := rotated("AKIA1", "")
	in.Name = "renamed"
	_, kept := r.env.run("update", updateOf(r.destination, in))
	if v := r.env.undo(kept.ID); v.State != core.StateReverted {
		t.Errorf("undo of an update that kept the secret: %s, error %+v", v.State, v.Error)
	}
	_, entered := r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-now")))
	r.watch(&hostReads{})
	_, err := r.env.engine.Undo(context.Background(), admin, entered.ID, nil)
	wantCode(t, "undo of the update that brought the secret", err, errcode.BackupsDestinationInUse)
	if err == nil || !strings.Contains(err.Error(), "the backup") || strings.Contains(err.Error(), "S3CRET") {
		t.Errorf("undo of the update that brought the secret: %v; want the backup named", err)
	}
	_, next := r.env.run("update", updateOf(r.destination, rotated("AKIA3", "S3CRET-next")))
	if v := r.env.undo(next.ID); v.State != core.StateReverted {
		t.Errorf("undo of the update after that: %s, error %+v", v.State, v.Error)
	}
}

// Darkpanel makes the key of an sftp server itself, so there is none to enter
// after a restore: a new pair takes the place of the one only the hosts have.
func TestKeyPairAfterAControllerRestore(t *testing.T) {
	r := newRepoRig(t)
	in := sftpInput(t, "box")
	box, _ := r.env.run("create", in)
	r.destination = box.ID
	r.watch(lists(t, backups.RepoListEntry{Destination: box.ID, Location: "sftp:backup@backup.example.com:/srv/restic/web-1", Attachment: "A1", CredentialsVersion: 3}))
	r.sql(`UPDATE backups_repo_passwords SET password_ct = x'00', set_up_by = 'C1'`)
	same := updateOf(box.ID, in)
	_, err := r.env.plan("update", same)
	wantField(t, "an update that keeps the key pair of the backup", err, "/newKeyPair")
	same.NewKeyPair = true
	if d, _ := r.env.run("update", same); d.CredentialsVersion != 4 || d.SFTP.PublicKey == box.SFTP.PublicKey || len(d.NewerCredentials) != 0 {
		t.Errorf("credentials version %d, newer on %v, public key %s; want version 4 with a new pair", d.CredentialsVersion, d.NewerCredentials, d.SFTP.PublicKey)
	}
}

// The version is the host's word, which must not run up the number every other
// host has to follow. A list with one that cannot be true is no list.
func TestCredentialsVersionAHostMadeUp(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	claims := func(version int) string {
		var log bytes.Buffer
		if err := r.watcher(lists(t, backups.RepoListEntry{Destination: r.destination, Attachment: "A1", CredentialsVersion: version}), &log)(); err != nil {
			t.Fatal(err)
		}
		return log.String()
	}
	in := rotated("AKIA2", "S3CRET-rotated")
	version := 1
	for _, c := range []struct {
		claimed, next int
		refused       bool
	}{{-1, 2, true}, {9000000000000000000, 3, true}, {3 + 1001, 4, true}, {4 + 1000, 1005, false}} {
		if log := claims(c.claimed); strings.Contains(log, "check which repositories a host has") != c.refused {
			t.Errorf("version %d claimed at version %d: the log says\n%s\nwant the list refused: %v", c.claimed, version, log, c.refused)
		}
		d, _ := r.env.run("update", updateOf(r.destination, in))
		if version = d.CredentialsVersion; version != c.next {
			t.Fatalf("version %d claimed: the next change has version %d, want %d", c.claimed, version, c.next)
		}
	}
}

// Whoever controls a host can make it say anything of a repository at a
// destination: where it lies, and which credentials it has. All of it shows,
// and a delete asks about the host, but no other change waits for it.
func TestClaimsHoldNothingUp(t *testing.T) {
	for name, location := range map[string]string{
		"at no place":                  "",
		"at the destination":           "s3:https://minio:9000/b/p/web-1",
		"at another host's repository": "s3:https://minio:9000/b/p/web-2",
		"elsewhere":                    "s3:https://minio:9000/other/web-1",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepoRig(t)
			r.watch(lists(t, backups.RepoListEntry{Destination: r.destination, Location: location, Attachment: "A1", CredentialsVersion: 900}))
			shown := func(label string) {
				t.Helper()
				if d := r.listed(); !slices.Equal(d.Hosts, []string{"web-1"}) || !slices.Equal(d.CredentialsWithheld, d.Hosts) || !slices.Equal(d.NewerCredentials, d.Hosts) {
					t.Errorf("%s: used by %v, withheld from %v, newer on %v; want web-1 in each", label, d.Hosts, d.CredentialsWithheld, d.NewerCredentials)
				}
			}
			shown("claimed")

			renamed := rotated("AKIA1", "")
			renamed.Name = "renamed"
			pv, err := r.env.plan("update", updateOf(r.destination, renamed))
			if err != nil {
				t.Fatalf("an update without the secret: %v", err)
			}
			for _, want := range []string{"not sent to web-1", "web-1 says that it holds newer credentials"} {
				if text := diffText(pv); !strings.Contains(text, want) {
					t.Errorf("the update's plan lacks %q:\n%s", want, text)
				}
			}
			if d, _ := r.env.run("update", updateOf(r.destination, renamed)); d.CredentialsVersion != 2 {
				t.Errorf("credentials version %d after the first change, want 2 whatever the host claims", d.CredentialsVersion)
			}
			moved := rotated("AKIA2", "S3CRET-new")
			moved.S3.Bucket = "moved"
			d, cv := r.env.run("update", updateOf(r.destination, moved))
			if d.CredentialsVersion != 3 || d.S3.Bucket != "moved" {
				t.Errorf("moved to bucket %s as version %d, want moved as 3", d.S3.Bucket, d.CredentialsVersion)
			}
			if v := r.env.undo(cv.ID); v.State != core.StateReverted {
				t.Errorf("undo of the move: %s, error %+v", v.State, v.Error)
			}
			shown("after the changes")

			r.wantUsed("claimed", "web-1")
			if _, err := r.planDelete(); err == nil || !strings.Contains(err.Error(), "giveUp") {
				t.Errorf("delete: %v; want the way past the host named", err)
			}
			pv, err = r.planDelete("web-1")
			if err != nil {
				t.Fatalf("a delete that gives the host up: %v", err)
			}
			if text := diffText(pv); !strings.Contains(text, "web-1") || strings.Contains(text, "passwords the controller still holds") {
				t.Errorf("the delete's plan\n%s\nwant web-1 named as given up, and no password", text)
			}
			if cv, err := r.env.applyLater(pv); err != nil || cv.State != core.StateCompleted {
				t.Errorf("delete: %v, state %s, error %+v", err, cv.State, cv.Error)
			}
		})
	}
	t.Run("undo of the creation", func(t *testing.T) {
		r := newRepoRig(t)
		r.claim(r.destination, r.here())
		r.watch(&hostReads{})
		r.wantUsed("claimed", "web-1")
		if v := r.env.undo(r.created); v.State != core.StateReverted {
			t.Errorf("undo of the creation: %s, error %+v", v.State, v.Error)
		}
		var rows int
		if err := r.env.db.Read().QueryRow(`SELECT count(*) FROM backups_repo_passwords`).Scan(&rows); err != nil || rows != 0 {
			t.Errorf("%d rows are left of the deleted destination, %v", rows, err)
		}
	})
}

// A repository is where an admin set it up. A host that names another place,
// such as another host's, does not send a later setup there.
func TestSetupLooksWhereTheAdminPutIt(t *testing.T) {
	const own, other = "s3:https://minio:9000/b/p/web-1", "s3:https://minio:9000/b/p/web-2"
	r := newRepoRig(t)
	r.run.repos = map[string]string{other: "of-another-host"}
	r.setUp(repoHost, false)
	r.watch(lists(t, backups.RepoListEntry{Destination: r.destination, Location: other, Attachment: "A1", CredentialsVersion: 1}))
	r.addAgent(repoHost, &coretest.MemJournal{})
	r.watch(&hostReads{})
	if _, cv := r.init(true); cv.State != core.StateCompleted {
		t.Fatalf("a setup with the existing repository: %s, error %+v", cv.State, cv.Error)
	}
	if k := r.kit(repoHost); k.Location != own {
		t.Errorf("the setup used the repository at %s, want %s", k.Location, own)
	}

	// The word of a host that no admin set up counts no more than that. A new
	// repository is made under the host's own name.
	r = newRepoRig(t)
	r.run.repos = map[string]string{other: "of-another-host"}
	r.watch(lists(t, backups.RepoListEntry{Destination: r.destination, Location: other, Attachment: "A1", CredentialsVersion: 1}))
	if _, cv := r.init(false); cv.State != core.StateCompleted || r.kit(repoHost).Location != own {
		t.Errorf("a first setup: %s, error %+v, repositories %v; want one at %s", cv.State, cv.Error, r.run.repos, own)
	}
}

// A repository that came back by itself keeps its password, which a delete
// would take: giving the host up says so.
func TestDeleteGivesUpARepositoryThatCameBack(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.watch(&hostReads{})
	image := r.image(repoHost)
	r.forget(repoHost)
	r.watch(&hostReads{})
	r.putBack(repoHost, image)
	r.watch(&hostReads{})
	r.wantUsed("back from an image", "web-1")
	pv, err := r.planDelete("web-1")
	if err != nil {
		t.Fatalf("a delete that gives the host up: %v", err)
	}
	for _, want := range []string{"\n- the repository passwords the controller still holds for web-1\n", "they may need the password again: web-1\n"} {
		if text := diffText(pv); !strings.Contains(text, want) {
			t.Errorf("the delete's plan lacks %q:\n%s", want, text)
		}
	}
}

// An image holds the credentials of its time, whatever was sent to the host
// since, or offered to it while it lacked the repository.
func TestCredentialsOfAnOlderImage(t *testing.T) {
	r := newRepoRig(t)
	bare := r.image(repoHost)
	r.setUp(repoHost, false)
	first, second := r.image(repoHost), r.image(repoHost)
	r.env.run("update", updateOf(r.destination, rotated("AKIA2", "S3CRET-rotated")))
	r.watch(&hostReads{})
	if got := r.hostSecret(repoHost); got != "S3CRET-rotated" {
		t.Fatalf("the host holds %q before it is put back, want the new credentials", got)
	}
	r.putBack(repoHost, first)
	r.watch(&hostReads{})
	if got := r.hostSecret(repoHost); got != "S3CRET-rotated" {
		t.Errorf("put back to before the update the host holds %q, want the new credentials sent again", got)
	}

	r.putBack(repoHost, bare)
	r.env.run("update", updateOf(r.destination, rotated("AKIA3", "S3CRET-third")))
	if err := r.push(repoHost); err != nil {
		t.Errorf("a push to a host without the repository: %v", err)
	}
	r.watch(&hostReads{})
	if d := r.listed(); len(d.OutOfDate) != 0 {
		t.Errorf("a host without the repository is out of date: %v", d.OutOfDate)
	}
	r.putBack(repoHost, second)
	r.watch(&hostReads{})
	if got := r.hostSecret(repoHost); got != "S3CRET-third" {
		t.Errorf("once it has the repository again the host holds %q, want the new credentials", got)
	}
}

// childHook runs before the composite plans its step, and after once that step
// was applied; undo, when set, refuses the undo of every step.
type childHook struct {
	kids
	step          string
	before, after func()
	undo          errcode.Code
}

func (h childHook) Undo(ctx context.Context, p core.Principal, host, id string, call *core.CallContext) (core.ChangeView, error) {
	if h.undo != "" {
		return core.ChangeView{}, errcode.New(h.undo, "childHook: undo")
	}
	return h.kids.Undo(ctx, p, host, id, call)
}

func (h childHook) Plan(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
	if o.Call != nil && o.Call.StepID == h.step && h.before != nil {
		h.before()
	}
	return h.kids.Plan(ctx, p, host, a, in, o)
}

func (h childHook) Apply(ctx context.Context, p core.Principal, host string, a core.ActionRef, planID string, o core.ApplyOptions) (core.ChangeView, error) {
	v, err := h.kids.Apply(ctx, p, host, a, planID, o)
	if o.Call != nil && o.Call.StepID == h.step && h.after != nil {
		h.after()
	}
	return v, err
}

// deleteNow runs the delete's own transaction, past the engine's checks.
func (r *repoRig) deleteNow() error {
	def, _ := r.reg.Action(ref("delete"))
	_, err := def.Handler.Apply(context.Background(), core.Env{DB: r.env.db, Principal: admin, Clock: r.clock},
		json.RawMessage(`{"id":"`+r.destination+`"}`))
	return err
}

// While a setup runs, the host may have the repository and its only
// password already: the store step tells the controller last.
func TestSetupInProgressKeepsTheDestination(t *testing.T) {
	r := newRepoRig(t)
	var during []error
	r.ctrl.SetChildren(childHook{kids: kids{reg: r.reg, ctrl: r.ctrl, agents: r.agents}, step: "store", before: func() {
		if r.agentRows() != 1 {
			r.t.Error("the host lacks the repository before the store step")
		}
		_, planned := r.planDelete()
		_, undone := r.env.engine.Undo(context.Background(), admin, r.created, nil)
		during = append(during, planned, r.deleteNow(), undone)
	}})
	r.setUp(repoHost, false)
	r.wantUsed("after the first setup", "web-1")
	pw, _ := r.held()

	r.forget(repoHost)
	r.watch(&hostReads{})
	before, err := r.planDelete()
	if err != nil {
		t.Fatal(err)
	}
	r.setUp(repoHost, true)
	// No list was read since: the setup itself says the host has it.
	r.wantUsed("as soon as it is attached again", "web-1")
	if _, err := r.env.applyLater(before); errcode.From(err).Code != errcode.BackupsDestinationInUse {
		t.Errorf("a delete planned before the host came back: %v, want %s", err, errcode.BackupsDestinationInUse)
	}
	if got, ok := r.held(); !ok || got != pw {
		t.Error("the password is gone or changed")
	}
	if len(during) != 6 {
		t.Fatalf("%d attempts during the setups, want 6", len(during))
	}
	for i, err := range during {
		if err == nil || errcode.From(err).Code != errcode.BackupsDestinationInUse || !strings.Contains(err.Error(), "web-1") {
			t.Errorf("attempt %d to delete the destination during a setup: %v, want %s naming the host", i, err, errcode.BackupsDestinationInUse)
		}
	}
}

// A setup that ran when the backup was taken is quarantined on the restored
// controller, which releases it only once an admin settled that.
func TestQuarantinedSetupInTheWay(t *testing.T) {
	r := newRepoRig(t)
	r.abandonSetup(false, func() {
		r.sql(`UPDATE core_changes SET state = 'quarantined', quarantined_from = 'applying' WHERE state = 'needs_repair'`)
		var id string
		if err := r.env.db.Read().QueryRow(`SELECT id FROM core_changes WHERE state = 'quarantined'`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		_, err := r.planDelete()
		wantCode(t, "a delete", err, errcode.BackupsDestinationInUse)
		settle, release := "darkpanel controller quarantine resolve "+id+" repair", "darkpanel change release "+id
		if err == nil || !strings.Contains(err.Error(), settle) || strings.Index(err.Error(), settle) > strings.Index(err.Error(), release) {
			t.Errorf("a delete beside a quarantined setup: %v; want %q before %q", err, settle, release)
		}
		r.sql(`UPDATE core_changes SET state = 'needs_repair', quarantined_from = NULL WHERE id = ?`, id)
	})
}

// A setup that fails after the host attached the repository leaves an
// adopted password as it was, whatever a list said in between, and however
// late the controller has that list.
func TestFailedSetupLeavesAnAdoptedPassword(t *testing.T) {
	r := newRepoRig(t)
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	if _, cv, err := r.apply(admin, "adopt", controller.AdoptInput{HostID: repoHost, Destination: r.destination, Password: "pasted-kit-password"}); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt: %v, %+v", err, cv)
	}
	// The credentials push that follows an adoption, so none meets the setup.
	r.watch(&hostReads{})
	answered, unwound, ticked := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	r.ctrl.SetChildren(childHook{kids: kids{reg: r.reg, ctrl: r.ctrl, agents: r.agents}, step: "store", before: func() {
		r.watch(&hostReads{})
		go func() { ticked <- r.tick(&hostReads{read: func() { close(answered); <-unwound }}) }()
		<-answered
		r.holdStore()
	}})
	_, cv, err := r.apply(admin, "init", controller.InitInput{HostID: repoHost, Destination: r.destination, Existing: true})
	if err != nil || cv.State != core.StateReverted || r.agentRows() != 0 {
		t.Fatalf("init beside a held lock: %v, state %s, %d host rows, error %+v; want it unwound", err, cv.State, r.agentRows(), cv.Error)
	}
	close(unwound)
	if err := <-ticked; err != nil {
		t.Fatal(err)
	}
	r.freeStore()
	r.watch(&hostReads{})
	r.wantUsed("after the failed setup", "web-1")
}

// What changes between the engine's check of the plan and the apply is for
// the delete's own transaction to see.
func TestDeleteDecidesInItsTransaction(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	err := r.deleteNow()
	wantCode(t, "delete of a destination in use", err, errcode.BackupsDestinationInUse)
	if !core.IsDefinite(err) {
		t.Errorf("delete of a destination in use: %v is not definite", err)
	}
	if _, ok := r.held(); !ok || len(r.usedBy()) != 1 {
		t.Error("a refused delete took the password or the destination")
	}
}

// A password that comes to count as forgotten after the engine's last look at
// the plan is one no plan named, and nothing brings a deleted one back.
func TestDeleteTakesOnlyWhatItsPlanNamed(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.forget(repoHost)
	r.watch(&hostReads{})
	pv, err := r.planDelete()
	if err != nil {
		t.Fatal(err)
	}
	r.sql(`CREATE TRIGGER meanwhile AFTER INSERT ON core_changes BEGIN
		INSERT INTO backups_repo_passwords (host_id, destination_id, password_ct, host_name, state)
		SELECT 'h2', id, x'00', 'web-2', 'forgotten' FROM backups_destinations; END`)
	cv, err := r.env.applyLater(pv)
	if err != nil || cv.State != core.StateFailed || cv.Error == nil || cv.Error.Code != string(errcode.PlanStateChanged) {
		t.Errorf("the delete ended %s with %+v, %v; want it refused with %s", cv.State, cv.Error, err, errcode.PlanStateChanged)
	}
	var left int
	if err := r.env.db.Read().QueryRow(`SELECT count(*) FROM backups_repo_passwords`).Scan(&left); err != nil || left != 2 {
		t.Errorf("%d passwords are left, %v; want both", left, err)
	}
	if len(r.usedBy()) != 0 {
		t.Error("the refused delete changed who uses the destination")
	}
}

// A withheld host has more to its name than its own word: an admin set it up, and
// the controller holds its password, which goes with the destination.
func TestRefusedDeleteOfAWithheldHost(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.env.run("update", r.withholding("S3CRET-new"))
	r.watch(&hostReads{})
	_, err := r.planDelete()
	wantCode(t, "a delete", err, errcode.BackupsDestinationInUse)
	if err == nil || strings.Contains(err.Error(), "only the word of") || !strings.Contains(err.Error(), "the password the controller holds for web-1") ||
		!strings.Contains(err.Error(), "giveUp") {
		t.Errorf("a delete: %v; want the password named and how to give the host up", err)
	}
}

// What a host that is given up says of its repository in the meantime does not
// make the plan of the delete stale, or it could hold the delete up for good.
func TestDeleteWhileAHostChangesItsWord(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.env.run("update", r.withholding("S3CRET-new"))
	r.watch(&hostReads{})
	pv, err := r.planDelete("web-1")
	if err != nil {
		t.Fatal(err)
	}
	r.watch(lists(t, r.entry(7)))
	if cv, err := r.env.applyLater(pv); err != nil || cv.State != core.StateCompleted {
		t.Errorf("delete: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
}

// The plan of a delete stands only while the passwords it names are the ones
// it would take, however late it is applied.
func TestDeletePlanCoversTheHeldPasswords(t *testing.T) {
	r := newRepoRig(t)
	r.addHost("h2", "web-2")
	forgotten := func(host string, existing bool) {
		t.Helper()
		r.setUp(host, existing)
		r.forget(host)
		r.watch(&hostReads{})
	}
	forgotten(repoHost, false)
	plan := func(hosts string) core.PlanView {
		t.Helper()
		pv, err := r.planDelete()
		if err != nil {
			t.Fatal(err)
		}
		if text := diffText(pv); !strings.Contains(text, "holds for "+hosts+"\n") {
			t.Errorf("the plan does not name %s:\n%s", hosts, text)
		}
		return pv
	}
	one := plan("web-1")
	forgotten("h2", false)
	_, err := r.env.applyLater(one)
	wantCode(t, "a plan from before another host's password", err, errcode.PlanStateChanged)

	both := plan("web-1, web-2")
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	if _, cv, err := r.adopt("h2", "of-another-kit"); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	forgotten("h2", true)
	_, err = r.env.applyLater(both)
	wantCode(t, "a plan from before another password of a host", err, errcode.PlanStateChanged)

	if cv, err := r.env.applyLater(plan("web-1, web-2")); err != nil || cv.State != core.StateCompleted {
		t.Errorf("a plan nothing overtook: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	var left int
	if err := r.env.db.Read().QueryRow(`SELECT count(*) FROM backups_repo_passwords`).Scan(&left); err != nil || left != 0 {
		t.Errorf("the delete left %d passwords, %v", left, err)
	}
}

// A held password opens a repository at the destination's location, so the
// location stays also when every host has forgotten its repository.
func TestHeldPasswordPinsTheLocation(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.forget(repoHost)
	r.watch(&hostReads{})
	in := controller.DestinationInput{Name: "offsite", Kind: controller.KindS3, S3: &controller.S3Input{
		Endpoint: "https://minio:9000", Bucket: "b", Prefix: "p", AccessKeyID: "AKIA1", SecretKey: secret}}
	in.S3.Bucket = "other"
	_, err := r.env.plan("update", updateOf(r.destination, in))
	wantCode(t, "a new bucket with a forgotten password held", err, errcode.BackupsDestinationInUse)
	for _, want := range []string{"web-1", "add another destination"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("a new bucket with a forgotten password held: %v; want %q in it", err, want)
		}
	}

	// Nor does an undo of the creation take the password: no plan names its
	// host. The refusal leaves the way it names open.
	_, err = r.env.engine.Undo(context.Background(), admin, r.created, nil)
	wantCode(t, "undo of the creation with a password held", err, errcode.BackupsDestinationInUse)
	if err == nil || !strings.Contains(err.Error(), "delete the destination instead") {
		t.Errorf("undo of the creation with a password held: %v; want what to do instead", err)
	}
	if _, ok := r.held(); !ok {
		t.Error("the undo of the creation took the password")
	}
	pv, err := r.planDelete()
	if err != nil {
		t.Fatal(err)
	}
	if cv, err := r.env.applyLater(pv); err != nil || cv.State != core.StateCompleted {
		t.Errorf("delete after the refused undo: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
}

// A host that forgot its repository holds no credentials of the destination
// that could be out of date.
func TestForgottenHostIsNotOutOfDate(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	in := controller.DestinationInput{Name: "offsite", Kind: controller.KindS3, S3: &controller.S3Input{
		Endpoint: "https://minio:9000", Bucket: "b", Prefix: "p", AccessKeyID: "AKIA2", SecretKey: "S3CRET-rotated"}}
	if d, _ := r.env.run("update", updateOf(r.destination, in)); !slices.Equal(d.OutOfDate, []string{"web-1"}) {
		t.Fatalf("out of date after the update: %v, want web-1", d.OutOfDate)
	}
	r.forget(repoHost)
	r.watch(&hostReads{})
	if d, _ := r.env.run("update", updateOf(r.destination, in)); len(d.Hosts) != 0 || len(d.OutOfDate) != 0 {
		t.Errorf("after the forget the destination is used by %v and out of date on %v", d.Hosts, d.OutOfDate)
	}
}

// A controller from before the forgotten mark keeps its passwords, all of
// them in use until a host's list says otherwise.
func TestHeldPasswordsMigrate(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	db, err := store.Open(ctx, filepath.Join(dir, "controller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	coreSet, err := store.CoreMigrations(store.SideController)
	if err != nil {
		t.Fatal(err)
	}
	all := backups.Module().Manifest().Migrations[core.SideController]
	first, err := fs.ReadFile(all, "0001_destinations.sql")
	if err != nil {
		t.Fatal(err)
	}
	migrate := func(version string, files fs.FS) {
		t.Helper()
		res, err := store.Migrate(ctx, db, store.MigrateOptions{Side: store.SideController, BinaryVersion: version,
			BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: t0}, coreSet, []store.MigrationSet{{Module: backups.ID, FS: files}})
		if err != nil || len(res.Failed) > 0 {
			t.Fatalf("migrate to %s: %v, %+v", version, err, res.Failed)
		}
	}
	migrate("before", fstest.MapFS{"0001_destinations.sql": {Data: first}})
	if err := db.Write(ctx, func(tx *sql.Tx) error {
		for _, q := range []string{
			`INSERT INTO core_hosts (id, name, created_at) VALUES ('h1', 'web-1', ''), ('h2', 'web-2', ''), ('h3', 'web-3', '')`,
			`INSERT INTO backups_destinations (id, name, kind, fields_json, secret_ct, secrets_tag, credentials_version, created_at)
				VALUES ('D1', 'offsite', 's3', '{}', x'00', 'tag', 1, '')`,
			`INSERT INTO backups_repo_passwords (host_id, destination_id, password_ct, pushed_version) VALUES ('h1', 'D1', x'01', 1), ('gone', 'D1', x'02', 1),
				('h2', 'D1', x'03', 1), ('h3', 'D1', x'04', 1)`,
			`CREATE TEMP TABLE done AS SELECT * FROM (SELECT '' AS id, '' AS action, '' AS state, '' AS input WHERE false UNION ALL VALUES
				('C1', 'backups.repo.init', 'completed', '{"hostId":"h1","destination":"D1"}'), ('C2', 'backups.repo.init', 'reverted', '{"hostId":"h1","destination":"D1"}'),
				('C3', 'backups.repo.init', 'completed', '{"hostId":"h1","destination":"D2"}'), ('C4', 'core.host.create', 'completed', '{}'),
				('C5', 'backups.repo.init', 'completed', '{"hostId":"h2","destination":"D1"}'), ('C6', 'backups.repo.init', 'completed', '{"hostId":"h3","destination":"D1"}'))`,
			`INSERT INTO core_plan_index (plan_id, host_id, action, version, expires_at, applied) VALUES ('F1', 'h2', 'backups.repo.forget', 1, '', 1),
				('F2', 'h3', 'backups.repo.forget', 1, '', 0), ('F3', 'h3', 'backups.repo.credentials', 1, '', 1)`,
			`INSERT INTO core_plans (id, host_id, action, version, actor, input_hash, state_hash, diff_json, guards_json, confirmation, created_at, expires_at)
				SELECT 'P' || id, '', action, 1, '', '', '', '', '', '', '', '' FROM done`,
			`INSERT INTO core_changes (id, plan_id, host_id, action, version, class, compensated_by, actor, state, input_json, created_at, updated_at)
				SELECT id, 'P' || id, '', action, 1, '', '', '', state, input, '', '' FROM done`,
		} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	migrate("after", all)
	var rows, inUse int
	if err := db.Read().QueryRow(`SELECT count(*), count(*) FILTER (WHERE state = 'attached') FROM backups_repo_passwords
		WHERE length(password_ct) = 1`).Scan(&rows, &inUse); err != nil || rows != 4 || inUse != 4 {
		t.Errorf("after the migration %d passwords, %d of them in use, %v; want all 4", rows, inUse, err)
	}
	// A host deleted later is still named by the plan that takes its password;
	// nothing knows the name of one deleted before.
	var h1, gone string
	if err := db.Read().QueryRow(`SELECT max(host_name) FILTER (WHERE host_id = 'h1'), max(host_name) FILTER (WHERE host_id = 'gone')
		FROM backups_repo_passwords`).Scan(&h1, &gone); err != nil || h1 != "web-1" || gone != "" {
		t.Errorf("after the migration the hosts are named %q and %q, %v; want web-1 and none", h1, gone, err)
	}
	// The setup that made a password is the one that stands, not one that was
	// undone or is of another destination.
	if err := db.Read().QueryRow(`SELECT max(set_up_by) FILTER (WHERE host_id = 'h1'), max(set_up_by) FILTER (WHERE host_id = 'gone')
		FROM backups_repo_passwords`).Scan(&h1, &gone); err != nil || h1 != "C1" || gone != "" {
		t.Errorf("after the migration the hosts were set up by %q and %q, %v; want C1 and none", h1, gone, err)
	}
	// Whoever was asked to forget its repository is sent nothing, and the plans
	// of before do not say which repository that was.
	var h2, h3 string
	if err := db.Read().QueryRow(`SELECT max(set_up_by) FILTER (WHERE host_id = 'h2'), max(set_up_by) FILTER (WHERE host_id = 'h3')
		FROM backups_repo_passwords`).Scan(&h2, &h3); err != nil || h2 != "" || h3 != "C6" {
		t.Errorf("after the migration a host that was asked to forget is set up by %q, one that was not by %q, %v; want none and C6", h2, h3, err)
	}
}

var _ lifecycle.Children = childHook{}
