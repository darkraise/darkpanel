package controller_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/darkraise/darkpanel/internal/controller/dispatch"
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

// watch ticks a new backups.watch service that reads the hosts through d
// once.
func (r *repoRig) watch(d *hostReads) {
	r.t.Helper()
	d.hostDispatch = r.disp
	tick := controller.NewWatchTick(ext.Deps{DB: r.env.db, Sealer: coretest.Sealer{}, Clock: r.clock,
		Log: slog.New(slog.DiscardHandler), Dispatch: d, Hosts: r.hosts})
	if err := tick(context.Background()); err != nil {
		r.t.Fatal(err)
	}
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

// forget applies backups.repo.forget on host.
func (r *repoRig) forget(host string) {
	r.t.Helper()
	ctx, in := context.Background(), json.RawMessage(`{"destination":"`+r.destination+`"}`)
	pv, err := r.agents[host].Plan(ctx, admin, repoRef("forget"), in, core.PlanOptions{})
	if err != nil {
		r.t.Fatal(err)
	}
	cv, err := r.agents[host].Apply(ctx, admin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
	if err != nil || cv.State != core.StateCompleted {
		r.t.Fatalf("forget on %s: %v, state %s", host, err, cv.State)
	}
}

// addHost enrolls another host with an agent of its own.
func (r *repoRig) addHost(id, name string) {
	r.t.Helper()
	ctx := context.Background()
	if err := r.env.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO core_hosts (id, name, created_at) VALUES (?, ?, ?)`, id, name, t0.Format(time.RFC3339))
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

func (r *repoRig) planDelete() (core.PlanView, error) {
	r.t.Helper()
	return r.env.plan("delete", controller.IDInput{ID: r.destination})
}

// applyLater applies pv a minute after it was made.
func (e *env) applyLater(pv core.PlanView) (core.ChangeView, error) {
	e.t.Helper()
	e.clock.Advance(time.Minute)
	return e.engine.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
}

// usedBy are the hosts the destination list says use the rig's destination.
func (r *repoRig) usedBy() []string {
	r.t.Helper()
	list, _ := r.env.list()
	for _, d := range list.Destinations {
		if d.ID == r.destination {
			return d.Hosts
		}
	}
	r.t.Fatalf("the list %+v lacks the destination", list.Destinations)
	return nil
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

	r.forget(repoHost)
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

	r.forget(repoHost)
	r.watch(&hostReads{read: func() { r.hosts.newDatabase(repoHost) }})
	r.wantUsed("on another agent database since the list", "web-1")
}

// childHook runs before the composite plans its step action.
type childHook struct {
	kids
	action string
	before func()
}

func (h childHook) Plan(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
	if a.Name == h.action {
		h.before()
	}
	return h.kids.Plan(ctx, p, host, a, in, o)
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
	r.ctrl.SetChildren(childHook{kids: kids{reg: r.reg, ctrl: r.ctrl, agents: r.agents}, action: "backups.repo.store", before: func() {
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

// A setup that fails after the host attached the repository leaves an
// adopted password as it was, whatever a list said in between.
func TestFailedSetupLeavesAnAdoptedPassword(t *testing.T) {
	r := newRepoRig(t)
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	if _, cv, err := r.apply(admin, "adopt", controller.AdoptInput{HostID: repoHost, Destination: r.destination, Password: "pasted-kit-password"}); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt: %v, %+v", err, cv)
	}
	// The credentials push that follows an adoption, so none meets the setup.
	r.watch(&hostReads{})
	ctx := context.Background()
	lock := func(q string) {
		if err := r.env.db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, q)
			return err
		}); err != nil {
			t.Error(err)
		}
	}
	r.ctrl.SetChildren(childHook{kids: kids{reg: r.reg, ctrl: r.ctrl, agents: r.agents}, action: "backups.repo.store", before: func() {
		r.watch(&hostReads{})
		lock(`INSERT INTO core_locks (key, owner) VALUES ('backups', 'another change')`)
	}})
	_, cv, err := r.apply(admin, "init", controller.InitInput{HostID: repoHost, Destination: r.destination, Existing: true})
	if err != nil || cv.State != core.StateReverted || r.agentRows() != 0 {
		t.Fatalf("init beside a held lock: %v, state %s, %d host rows, error %+v; want it unwound", err, cv.State, r.agentRows(), cv.Error)
	}
	lock(`DELETE FROM core_locks WHERE key = 'backups'`)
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
		INSERT INTO backups_repo_passwords (host_id, destination_id, password_ct, host_name, forgotten)
		SELECT 'h2', id, x'00', 'web-2', 1 FROM backups_destinations; END`)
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
	forgotten(repoHost, true)
	_, err = r.env.applyLater(both)
	wantCode(t, "a plan from before a host came back and forgot again", err, errcode.PlanStateChanged)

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

// An agent whose journal was made anew still has its repository, so it can
// still forget it.
func TestForgottenAfterANewJournal(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.hosts.newDatabase(repoHost)
	r.watch(&hostReads{})
	r.wantUsed("with a new journal", "web-1")
	r.forget(repoHost)
	r.watch(&hostReads{})
	if got := r.usedBy(); len(got) != 0 {
		t.Errorf("after the forget the destination is used by %v", got)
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
			`INSERT INTO core_hosts (id, name, created_at) VALUES ('h1', 'web-1', '')`,
			`INSERT INTO backups_destinations (id, name, kind, fields_json, secret_ct, secrets_tag, credentials_version, created_at)
				VALUES ('D1', 'offsite', 's3', '{}', x'00', 'tag', 1, '')`,
			`INSERT INTO backups_repo_passwords (host_id, destination_id, password_ct, pushed_version) VALUES ('h1', 'D1', x'01', 1), ('gone', 'D1', x'02', 1)`,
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
	if err := db.Read().QueryRow(`SELECT count(*), count(*) FILTER (WHERE forgotten = 0 AND agent_epoch = '') FROM backups_repo_passwords
		WHERE length(password_ct) = 1`).Scan(&rows, &inUse); err != nil || rows != 2 || inUse != 2 {
		t.Errorf("after the migration %d passwords, %d of them in use, %v; want both", rows, inUse, err)
	}
	// A host deleted later is still named by the plan that takes its password;
	// nothing knows the name of one deleted before.
	var h1, gone string
	if err := db.Read().QueryRow(`SELECT max(host_name) FILTER (WHERE host_id = 'h1'), max(host_name) FILTER (WHERE host_id = 'gone')
		FROM backups_repo_passwords`).Scan(&h1, &gone); err != nil || h1 != "web-1" || gone != "" {
		t.Errorf("after the migration the hosts are named %q and %q, %v; want web-1 and none", h1, gone, err)
	}
}

// Without the epochs of the controller's own host directory no forget would
// ever count, silently.
var _ controller.Epochs = (*dispatch.Hosts)(nil)

var _ lifecycle.Children = childHook{}
