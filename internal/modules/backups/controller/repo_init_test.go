package controller_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/platform"
)

const repoHost = "h1"

// resticRunner answers restic calls by subcommand ("cat config", "init")
// and records each call's subcommand.
type resticRunner struct {
	mu    sync.Mutex
	delay time.Duration // how long each call takes
	// repos, when set, are the repositories there are, by location, each with
	// its password: they answer "cat config" and "init" in place of answers.
	repos   map[string]string
	answers map[string]core.CmdResult
	calls   []string
	envs    []map[string]string
	args    [][]string
}

func (r *resticRunner) Run(_ context.Context, cmd core.Cmd) (core.CmdResult, error) {
	time.Sleep(r.delay)
	r.mu.Lock()
	defer r.mu.Unlock()
	sub := cmd.Args[0]
	if sub == "cat" {
		sub += " " + cmd.Args[1]
	}
	r.calls = append(r.calls, sub)
	r.envs = append(r.envs, cmd.Env)
	r.args = append(r.args, cmd.Args)
	if r.repos == nil || sub != "cat config" && sub != "init" {
		return r.answers[sub], nil
	}
	at, password := cmd.Args[slices.Index(cmd.Args, "--repo")+1], cmd.Env["RESTIC_PASSWORD"]
	held, exists := r.repos[at]
	switch {
	case sub == "init":
		r.repos[at] = password
	case !exists:
		return noRepo, nil
	case held != password:
		return wrongPwd, nil
	}
	return opened, nil
}

func (r *resticRunner) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("resticRunner: Stream")
}

func (r *resticRunner) Pipe(context.Context, core.Cmd, io.Reader, io.Writer) error {
	return errors.New("resticRunner: Pipe")
}

func (r *resticRunner) set(answers map[string]core.CmdResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers, r.calls, r.envs, r.args = answers, nil, nil, nil
}

func (r *resticRunner) ran() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

type pinnedTools struct{}

func (pinnedTools) Ensure(context.Context, string) (string, error) {
	return "/var/lib/darkpanel/tools/restic-x", nil
}

var (
	noRepo   = core.CmdResult{ExitCode: 10, Stderr: []byte("Is there a repository at the following location?")}
	wrongPwd = core.CmdResult{ExitCode: 12, Stderr: []byte("Fatal: wrong password or no key found")}
	opened   = core.CmdResult{Stdout: []byte("{}")}
)

// kids are the controller engine's children: host "" is the controller
// engine, every other host its agent engine.
type kids struct {
	reg    *core.Registry
	ctrl   *lifecycle.Engine
	agents map[string]*lifecycle.Engine
}

func (k kids) on(host string) *lifecycle.Engine {
	if host == "" {
		return k.ctrl
	}
	return k.agents[host]
}

func (k kids) Plan(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
	return k.on(host).Plan(ctx, p, a, in, o)
}

func (k kids) Apply(ctx context.Context, p core.Principal, host string, _ core.ActionRef, planID string, o core.ApplyOptions) (core.ChangeView, error) {
	return k.on(host).Apply(ctx, p, planID, o)
}

func (k kids) Read(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
	if def, ok := k.reg.Action(a); ok && def.Spec.Internal {
		return k.on(host).ReadInternal(ctx, p, a, in)
	}
	return k.on(host).Read(ctx, p, a, in)
}

func (k kids) Confirm(ctx context.Context, p core.Principal, host, id string) (core.ChangeView, error) {
	return k.on(host).Confirm(ctx, p, id)
}

func (k kids) Revert(ctx context.Context, p core.Principal, host, id string) (core.ChangeView, error) {
	return k.on(host).Revert(ctx, p, id)
}

func (k kids) Undo(ctx context.Context, p core.Principal, host, id string, call *core.CallContext) (core.ChangeView, error) {
	return k.on(host).Undo(ctx, p, id, call)
}

func (k kids) Release(ctx context.Context, p core.Principal, host, id, reason string, call *core.CallContext) (core.ReleaseResult, error) {
	return k.on(host).Release(ctx, p, id, reason, call)
}

func (k kids) Lookup(ctx context.Context, host, planID string, private bool) (core.PlanLookup, error) {
	return k.on(host).Lookup(ctx, planID, private)
}

func (k kids) Retire(ctx context.Context, host, planID string) (core.PlanLookup, error) {
	return k.on(host).Retire(ctx, planID)
}

func (k kids) AckPrivate(ctx context.Context, host, id string, final bool) error {
	return k.on(host).AckPrivate(ctx, id, final)
}

// hostDispatch is the dispatcher the controller's backups code reaches
// hosts with: internal reads and plans, recorded, and applies on the
// agent engines; a host marked offline answers host.offline.
type hostDispatch struct {
	agents  map[string]*lifecycle.Engine
	mu      sync.Mutex
	reads   []string
	plans   []string
	offline map[string]bool
}

func (d *hostDispatch) agent(host string) (*lifecycle.Engine, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.offline[host] {
		return nil, errcode.New(errcode.HostOffline, "host "+host+" is offline")
	}
	a, ok := d.agents[host]
	if !ok {
		return nil, errcode.New(errcode.NotFound, "no host "+host)
	}
	return a, nil
}

func (d *hostDispatch) setOffline(host string, off bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.offline[host] = off
}

func (d *hostDispatch) ReadInternal(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
	d.mu.Lock()
	d.reads = append(d.reads, host+" "+a.Name)
	d.mu.Unlock()
	e, err := d.agent(host)
	if err != nil {
		return nil, err
	}
	return e.ReadInternal(ctx, p, a, in)
}

func (d *hostDispatch) Read(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
	if a != repoRef("list") {
		return nil, errors.New("hostDispatch: read " + a.Name)
	}
	// The engine plans an adopt again while every other change waits.
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("hostDispatch: a read without a deadline")
	}
	e, err := d.agent(host)
	if err != nil {
		return nil, err
	}
	return e.Read(ctx, p, a, in)
}

func (d *hostDispatch) Plan(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
	d.mu.Lock()
	d.plans = append(d.plans, host+" "+a.Name)
	d.mu.Unlock()
	e, err := d.agent(host)
	if err != nil {
		return core.PlanView{}, err
	}
	return e.Plan(ctx, p, a, in, o)
}

func (d *hostDispatch) Apply(ctx context.Context, p core.Principal, host string, _ core.ActionRef, planID string, o core.ApplyOptions) (core.ChangeView, error) {
	e, err := d.agent(host)
	if err != nil {
		return core.ChangeView{}, err
	}
	return e.Apply(ctx, p, planID, o)
}

// repoRig is a controller and an agent engine over the backups module,
// the agent's restic answered by run.
type repoRig struct {
	t            *testing.T
	env          *env
	agentDB      *store.DB
	agentJournal *coretest.MemJournal
	clock        *coretest.FakeClock
	ctrl, agent  *lifecycle.Engine
	run          *resticRunner
	disp         *hostDispatch
	reg          *core.Registry
	agents       map[string]*lifecycle.Engine
	agentDBs     map[string]*store.DB
	destination  string
	created      string // the change that created destination
}

func newRepoRig(t *testing.T) *repoRig {
	t.Helper()
	ctx := context.Background()
	e := newEnv(t)
	r := &repoRig{t: t, env: e, run: &resticRunner{}, agentJournal: &coretest.MemJournal{}, clock: e.clock}
	if err := e.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO core_hosts (id, name, state, created_at) VALUES (?, 'web-1', 'enrolled', ?)`, repoHost, t0.Format(time.RFC3339))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	in := controller.DestinationInput{Name: "offsite", Kind: controller.KindS3, S3: &controller.S3Input{
		Endpoint: "https://minio:9000", Bucket: "b", Prefix: "p", AccessKeyID: "AKIA1", SecretKey: secret}}
	d, cv := e.run("create", in)
	r.destination, r.created = d.ID, cv.ID

	var err error
	r.reg, err = core.NewRegistry(backups.Module())
	if err != nil {
		t.Fatal(err)
	}
	r.agents, r.agentDBs = map[string]*lifecycle.Engine{}, map[string]*store.DB{}
	r.addAgent(repoHost, r.agentJournal)
	r.ctrl, err = lifecycle.New(lifecycle.Config{
		Side: core.SideController, Registry: r.reg, Validator: schema.NewValidator(), Journal: e.audit, Redact: schema.Redact,
		Base: core.Env{DB: e.db, Sealer: coretest.Sealer{}, Clock: r.clock, Log: slog.New(slog.DiscardHandler), Agents: coretest.MapHosts{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.ctrl.Close)
	r.ctrl.SetChildren(kids{reg: r.reg, ctrl: r.ctrl, agents: r.agents})
	if err := r.ctrl.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	r.disp = &hostDispatch{agents: r.agents, offline: map[string]bool{}}
	controller.UseDispatcher(r.disp)
	t.Cleanup(func() { controller.UseDispatcher(nil) })
	return r
}

// addAgent starts the agent engine of host id on a new agent database, its
// restic answered by the rig's runner.
func (r *repoRig) addAgent(id string, journal *coretest.MemJournal) (*lifecycle.Engine, *store.DB) {
	r.t.Helper()
	return r.startAgent(id, journal, filepath.Join(r.t.TempDir(), "agent.db"))
}

// startAgent starts the agent engine of host id on the agent database at
// path, in place of the one it had.
func (r *repoRig) startAgent(id string, journal *coretest.MemJournal, path string) (*lifecycle.Engine, *store.DB) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	set, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(ctx, db, store.MigrateOptions{Side: store.SideAgent, BinaryVersion: "test",
		BackupRoot: filepath.Join(t.TempDir(), "backups"), Keep: 5, Now: t0},
		set, []store.MigrationSet{{Module: backups.ID, FS: backups.Module().Manifest().Migrations[core.SideAgent]}}); err != nil {
		t.Fatal(err)
	}
	a, err := lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: r.reg, Validator: schema.NewValidator(), Journal: journal, Redact: schema.Redact,
		Base: core.Env{HostID: id, DB: db, Exec: r.run, Tools: pinnedTools{}, Sealer: coretest.Sealer{},
			Clock: coretest.NewFakeClock(t0), Log: slog.New(slog.DiscardHandler)},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.Close)
	r.agents[id], r.agentDBs[id] = a, db
	if id == repoHost {
		r.agent, r.agentDB = a, db
	}
	return a, db
}

func repoRef(name string) core.ActionRef {
	return core.ActionRef{Name: "backups.repo." + name, Version: 1}
}

func (r *repoRig) plan(p core.Principal, name string, in any) (core.PlanView, error) {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.ctrl.Plan(context.Background(), p, repoRef(name), raw, core.PlanOptions{})
}

// apply plans and applies name as p and waits until the change is done.
func (r *repoRig) apply(p core.Principal, name string, in any) (core.PlanView, core.ChangeView, error) {
	r.t.Helper()
	pv, err := r.plan(p, name, in)
	if err != nil {
		return pv, core.ChangeView{}, err
	}
	cv, err := r.ctrl.Apply(context.Background(), p, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
	if err != nil {
		return pv, cv, err
	}
	return pv, r.await(cv.ID), nil
}

func (r *repoRig) await(id string) core.ChangeView {
	r.t.Helper()
	return r.awaitWhile(id, core.StateApplying, core.StateUndoing, core.StateReleasing)
}

// awaitWhile advances the controller clock while change id is in one of states,
// and puts it back: how often that takes depends on the machine, and no plan
// made before may expire by it. Each advance waits twice as long as the one
// before: a setup's steps deadline is some 80 polls away, which would pass
// within the time a busy machine needs for one step.
func (r *repoRig) awaitWhile(id string, states ...string) core.ChangeView {
	r.t.Helper()
	start, pause := r.clock.Now(), time.Millisecond
	defer func() { r.clock.StepBack(r.clock.Now().Sub(start)) }()
	for deadline := time.Now().Add(30 * time.Second); ; {
		v, err := r.ctrl.Change(context.Background(), id)
		if err != nil {
			r.t.Fatal(err)
		}
		if !slices.Contains(states, v.State) {
			return v
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("change %s is still %s", id, v.State)
		}
		if r.clock.Pending() > 0 {
			r.clock.Advance(lifecycle.ChildPoll)
			pause *= 2
		}
		time.Sleep(pause)
	}
}

func (r *repoRig) init(existing bool) (core.PlanView, core.ChangeView) {
	r.t.Helper()
	pv, cv, err := r.apply(admin, "init", controller.InitInput{HostID: repoHost, Destination: r.destination, Existing: existing})
	if err != nil {
		r.t.Fatalf("init: %v", err)
	}
	return pv, cv
}

// adopt gives the controller password for host's repository.
func (r *repoRig) adopt(host, password string) (core.PlanView, core.ChangeView, error) {
	r.t.Helper()
	return r.apply(admin, "adopt", controller.AdoptInput{HostID: host, Destination: r.destination, Password: password})
}

// kit is the recovery kit host shows of its repository.
func (r *repoRig) kit(host string) controller.Kit {
	r.t.Helper()
	raw, err := r.agents[host].Reveal(context.Background(), admin, repoRef("reveal"), json.RawMessage(`{"destination":"`+r.destination+`"}`))
	if err != nil {
		r.t.Fatal(err)
	}
	var k controller.Kit
	if err := json.Unmarshal(raw, &k); err != nil {
		r.t.Fatal(err)
	}
	return k
}

// held is the password the controller holds for the rig's repository.
func (r *repoRig) held() (string, bool) {
	r.t.Helper()
	var ct []byte
	err := r.env.db.Read().QueryRow(`SELECT password_ct FROM backups_repo_passwords WHERE host_id = ? AND destination_id = ?`,
		repoHost, r.destination).Scan(&ct)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false
	}
	if err != nil {
		r.t.Fatal(err)
	}
	pw, err := (coretest.Sealer{}).Open("backups_repo_passwords.password_ct."+repoHost+"."+r.destination, ct)
	if err != nil {
		r.t.Fatalf("the held password does not open: %v", err)
	}
	return string(pw), true
}

func (r *repoRig) agentRows() int {
	r.t.Helper()
	var n int
	if err := r.agentDB.Read().QueryRow(`SELECT count(*) FROM backups_repos`).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// leaks fails the test when any record the rig keeps holds one of values:
// the plans, changes and steps of both sides, the journals and audit rows.
func (r *repoRig) leaks(values ...string) {
	r.t.Helper()
	var records []string
	for _, db := range []*store.DB{r.env.db, r.agentDB} {
		for _, q := range []string{
			`SELECT diff_json || ' ' || guards_json FROM core_plans`,
			`SELECT coalesce(input_json, '') || ' ' || coalesce(output_json, '') || ' ' || coalesce(error_message, '') FROM core_changes`,
		} {
			rows, err := db.Read().Query(q)
			if err != nil {
				r.t.Fatalf("%s: %v", q, err)
			}
			for rows.Next() {
				var s string
				if err := rows.Scan(&s); err != nil {
					r.t.Fatal(err)
				}
				records = append(records, s)
			}
			_ = rows.Close()
		}
	}
	for _, e := range r.agentJournal.Entries() {
		b, _ := json.Marshal(e)
		records = append(records, string(b))
	}
	audit, _, err := r.env.audit.List(context.Background(), core.AuditQuery{Limit: 500})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, e := range audit {
		b, _ := json.Marshal(e)
		records = append(records, string(b))
	}
	for _, rec := range records {
		for _, v := range values {
			if v != "" && strings.Contains(rec, v) {
				r.t.Errorf("a record holds a secret: %s", rec)
			}
		}
	}
}

// A setup that takes long on the machine must not run out of the rig's time.
func TestSlowSetup(t *testing.T) {
	r := newRepoRig(t)
	r.run.delay = 200 * time.Millisecond
	r.setUp(repoHost, false)
}

var base64url43 = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

func TestRepoInitLocation(t *testing.T) {
	r := newRepoRig(t)
	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	const location = "s3:https://minio:9000/b/p/web-1"
	version := platform.ToolPins["restic"].Version
	pv, cv := r.init(false)
	diff, _ := json.Marshal(pv.Diff)
	if !strings.Contains(string(diff), location) || !strings.Contains(string(diff), "restic "+version) {
		t.Errorf("plan diff %s: want the location %s and restic %s", diff, location, version)
	}
	if cv.State != core.StateCompleted {
		t.Fatalf("init: %s, error %+v", cv.State, cv.Error)
	}
	pw, ok := r.held()
	if !ok || !base64url43.MatchString(pw) {
		t.Fatalf("held password %q, %v; want 43 base64url characters", pw, ok)
	}
	if strings.Contains(string(diff), pw) || strings.Contains(string(diff), secret) {
		t.Errorf("plan diff %s holds the password or the destination's secret", diff)
	}
	if got := r.run.ran(); !slices.Equal(got, []string{"cat config", "init"}) {
		t.Errorf("restic ran %v, want cat config then init", got)
	}
	var recorded controller.Kit
	if err := json.Unmarshal(cv.Output, &recorded); err != nil {
		t.Fatal(err)
	}
	if recorded.Password != "[redacted]" || recorded.Location != location {
		t.Errorf("recorded output %s: want the location and the password redacted", cv.Output)
	}

	other := core.Principal{Actor: "user:u2", UserID: "u2", Scope: core.ScopeAdmin, Source: "203.0.113.8",
		Access: core.Access{Admin: true, Fleet: true}}
	ctx := context.Background()
	if _, err := r.ctrl.TakeOutput(ctx, other, cv.ID); errcode.From(err).Code != errcode.ChangeNotFound {
		t.Errorf("take by another admin: %v, want %s", err, errcode.ChangeNotFound)
	}
	raw, err := r.ctrl.TakeOutput(ctx, admin, cv.ID)
	if err != nil {
		t.Fatal(err)
	}
	var kit controller.Kit
	if err := json.Unmarshal(raw, &kit); err != nil {
		t.Fatal(err)
	}
	want := controller.Kit{Location: location, Password: pw, ResticVersion: version,
		RestoreCommand: "RESTIC_PASSWORD='<password>' restic -r " + location + " restore latest --tag run,kind:files --target /restore",
		AlsoNeeded: "the access key AKIA1 and its secret key for https://minio:9000; the command restores one snapshot, the newest of files. " +
			"Each backup plan has files snapshots of its own, and volumes and database dumps have theirs: to list them, put snapshots --tag run " +
			"in place of restore and what follows it; to restore another, put its id in place of latest --tag run,kind:files"}
	if kit != want {
		t.Errorf("kit %+v\nwant %+v", kit, want)
	}
	if _, err := r.ctrl.TakeOutput(ctx, admin, cv.ID); errcode.From(err).Code != errcode.ChangeNotFound {
		t.Errorf("a second take: %v, want %s", err, errcode.ChangeNotFound)
	}
	r.leaks(pw, secret)
}

// A B2 destination reaches the host through its own fields: the application
// key as the secret and the location at Backblaze's S3 endpoint.
func TestRepoInitAtB2(t *testing.T) {
	r := newRepoRig(t)
	d, _ := r.env.run("create", b2Input("b2"))
	r.destination = d.ID
	const location = "s3:https://s3.us-west-004.backblazeb2.com/panel-backups/fleet/web-1"
	wantCalls := func(label string, repo func(string) bool, want ...string) {
		t.Helper()
		if got := r.run.ran(); !slices.Equal(got, want) {
			t.Errorf("%s ran %v, want %v", label, got, want)
		}
		for i, args := range r.run.args {
			at := slices.Index(args, "--repo") + 1
			if at == 0 || !repo(args[at]) {
				t.Errorf("%s ran restic with %q, want the B2 bucket's S3 location", label, args)
			}
			if env := r.run.envs[i]; env["AWS_ACCESS_KEY_ID"] != "0012ab" || env["AWS_SECRET_ACCESS_KEY"] != secret {
				t.Errorf("%s gave restic the key %q and secret %q, want the application key's id and value", label,
					env["AWS_ACCESS_KEY_ID"], env["AWS_SECRET_ACCESS_KEY"])
			}
			if strings.Contains(strings.Join(args, " "), secret) {
				t.Errorf("%s has the application key on the arguments %q", label, args)
			}
		}
	}

	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	raw, err := r.destinationTest(admin, repoHost)
	if err != nil || !strings.Contains(string(raw), controller.ProbeReachable) {
		t.Errorf("a test of the B2 destination: %s, %v; want %s", raw, err, controller.ProbeReachable)
	}
	wantCalls("the test", func(repo string) bool { return strings.HasPrefix(repo, strings.TrimSuffix(location, "web-1")) }, "cat config")

	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	if _, cv := r.init(false); cv.State != core.StateCompleted || r.agentRows() != 1 {
		t.Fatalf("init: %s, error %+v, %d host rows", cv.State, cv.Error, r.agentRows())
	}
	wantCalls("init", func(repo string) bool { return repo == location }, "cat config", "init")
	r.leaks(secret)
}

func TestRepoInitUndoKeepsThePassword(t *testing.T) {
	r := newRepoRig(t)
	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	_, cv := r.init(false)
	pw, _ := r.held()
	r.run.set(map[string]core.CmdResult{})
	if _, err := r.ctrl.Undo(context.Background(), admin, cv.ID, nil); err != nil {
		t.Fatal(err)
	}
	if v := r.await(cv.ID); v.State != core.StateReverted {
		t.Fatalf("undo: %s, error %+v", v.State, v.Error)
	}
	if r.agentRows() != 0 {
		t.Error("the undo left the host's repository record")
	}
	if got := r.run.ran(); len(got) != 0 {
		t.Errorf("the undo ran restic %v; remote data stays", got)
	}
	if got, ok := r.held(); !ok || got != pw {
		t.Error("the undo did not keep the controller's password")
	}

	r.run.set(map[string]core.CmdResult{"cat config": opened})
	_, cv = r.init(true)
	if cv.State != core.StateCompleted || r.agentRows() != 1 {
		t.Fatalf("re-attach: %s, error %+v, %d host rows", cv.State, cv.Error, r.agentRows())
	}
	if got := r.run.ran(); len(got) == 0 || got[0] != "cat config" || slices.Contains(got, "init") ||
		slices.ContainsFunc(r.run.envs, func(env map[string]string) bool { return env["RESTIC_PASSWORD"] != pw }) {
		t.Errorf("re-attach ran %v; want cat config first, no init, and the held password for each", got)
	}
	raw, err := r.ctrl.TakeOutput(context.Background(), admin, cv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), pw) {
		t.Errorf("the re-attach's kit %s carries the held password, which only backups.repo.reveal returns", raw)
	}
}

func TestRepoInitExistingFailsAndStoresNothing(t *testing.T) {
	r := newRepoRig(t)
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	_, cv := r.init(false)
	if cv.State == core.StateCompleted || cv.Error == nil || !strings.Contains(cv.Error.Message, string(errcode.BackupsRepoExists)) {
		t.Fatalf("init over a repository: %s, error %+v; want %s", cv.State, cv.Error, errcode.BackupsRepoExists)
	}
	if _, ok := r.held(); ok || r.agentRows() != 0 {
		t.Error("a failed init stored a password or a host row")
	}
}

// The step-up window itself is enforced by the API; TestBackupsRepoAdoptStepUp
// in internal/controller/api checks it for backups.repo.adopt.
func TestRepoAdoptStepUp(t *testing.T) {
	r := newRepoRig(t)
	def, ok := r.ctrlAction("adopt")
	if !ok || !def.Spec.StepUp || def.Spec.Class != core.ClassCompensable || !def.Spec.ForwardOnly || !def.Spec.Converges ||
		def.Spec.MinScope != core.ScopeAdmin || def.Spec.Side != core.SideController {
		t.Fatalf("backups.repo.adopt spec %+v: want a controller-side compensable, forward-only admin action with StepUp", def.Spec)
	}
	const pasted = "pasted-0123456789abcdefghijklmnopqrstuvwxyzAB"
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	_, cv, err := r.apply(admin, "adopt", controller.AdoptInput{HostID: repoHost, Destination: r.destination, Password: pasted})
	if err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt: %+v, %v", cv, err)
	}
	if got, ok := r.held(); !ok || got != pasted {
		t.Errorf("held %q, %v; want the pasted password", got, ok)
	}
	if r.agentRows() != 0 {
		t.Error("adopt wrote a host row")
	}
	if want := []string{repoHost + " backups.repo.check"}; !slices.Equal(r.disp.reads, want) {
		t.Errorf("adopt read %v on the host, want %v", r.disp.reads, want)
	}

	r.run.set(map[string]core.CmdResult{"cat config": opened})
	_, cv = r.init(true)
	if cv.State != core.StateCompleted || r.agentRows() != 1 {
		t.Fatalf("init with the existing repository: %s, error %+v", cv.State, cv.Error)
	}
	raw, err := r.ctrl.TakeOutput(context.Background(), admin, cv.ID)
	if err != nil {
		t.Fatal(err)
	}
	var kit controller.Kit
	if err := json.Unmarshal(raw, &kit); err != nil || kit.Password != "" || kit.Location == "" {
		t.Errorf("kit %s, %v; want the location without the password the controller already held", raw, err)
	}
	r.leaks(pasted, secret)
}

func (r *repoRig) ctrlAction(name string) (core.ActionDef, bool) {
	for _, d := range backups.Module().Manifest().Actions {
		if d.Spec.Name == "backups.repo."+name {
			return d, true
		}
	}
	return core.ActionDef{}, false
}

func TestRepoAdoptWrongPasswordStoresNothing(t *testing.T) {
	r := newRepoRig(t)
	in := controller.AdoptInput{HostID: repoHost, Destination: r.destination, Password: "wrong-password"}
	r.run.set(map[string]core.CmdResult{"cat config": wrongPwd})
	_, cv, err := r.apply(admin, "adopt", in)
	if err != nil {
		t.Fatal(err)
	}
	if cv.State == core.StateCompleted || cv.Error == nil || cv.Error.Code != string(errcode.BackupsWrongPassword) {
		t.Errorf("adopt with a wrong password: %s, error %+v; want %s", cv.State, cv.Error, errcode.BackupsWrongPassword)
	}
	if _, ok := r.held(); ok || r.agentRows() != 0 {
		t.Error("a wrong password was stored")
	}

	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	_, cv = r.init(false)
	pw, ok := r.held()
	if cv.State != core.StateCompleted || !ok {
		t.Fatalf("init: %s, %+v", cv.State, cv.Error)
	}
	r.disp.reads = nil
	_, err = r.plan(admin, "adopt", controller.AdoptInput{HostID: repoHost, Destination: r.destination, Password: "another"})
	wantField(t, "adopt while a password is held", err, "/password")
	if got, _ := r.held(); got != pw || len(r.disp.reads) != 0 {
		t.Errorf("the held password changed to %q or the host was asked %v", got, r.disp.reads)
	}

	// A right paste is held only after the host's check: the check runs
	// first and a failing one leaves no row (above); here the host row of
	// the init is forgotten and the controller's row removed to start over.
	if err := r.env.db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM backups_repo_passwords`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	if _, cv, err := r.apply(admin, "adopt", controller.AdoptInput{HostID: repoHost, Destination: r.destination, Password: pw}); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt with the right password: %+v, %v", cv, err)
	}
	if got := r.run.ran(); !slices.Equal(got, []string{"cat config"}) || r.run.envs[0]["RESTIC_PASSWORD"] != pw ||
		strings.Contains(strings.Join(r.run.args[0], " "), pw) {
		t.Errorf("adopt's check ran %v: want cat config with the password only in the environment", got)
	}
	if got, ok := r.held(); !ok || got != pw {
		t.Error("the right paste was not held")
	}
}

// The held password no longer opens the repository, which was made anew at its
// place or had its password changed with restic. The setup then asks for a
// paste, and a paste that opens the repository takes the held one's place, as
// long as the host does not have the repository.
func TestRepoAdoptReplacesAPasswordThatFails(t *testing.T) {
	const right = "right-0123456789abcdefghijklmnopqrstuvwxyzABC"
	for _, c := range []struct {
		name string
		lose func(r *repoRig)
	}{
		{"forgotten", func(r *repoRig) { r.forget(repoHost); r.watch(&hostReads{}) }},
		{"forgotten just now", func(r *repoRig) { r.forget(repoHost) }},
		{"rebuilt", func(r *repoRig) { r.addAgent(repoHost, &coretest.MemJournal{}); r.watch(&hostReads{}) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRepoRig(t)
			r.setUp(repoHost, false)
			held, _ := r.held()
			c.lose(r)
			r.run.repos = map[string]string{"s3:https://minio:9000/b/p/web-1": right}
			if _, cv := r.init(true); cv.State == core.StateCompleted || cv.Error == nil || !strings.Contains(cv.Error.Message, string(errcode.BackupsWrongPassword)) {
				t.Fatalf("init with the held password: %s, error %+v; want %s", cv.State, cv.Error, errcode.BackupsWrongPassword)
			}
			adopt := func(password string) (core.PlanView, core.ChangeView, error) {
				return r.apply(admin, "adopt", controller.AdoptInput{HostID: repoHost, Destination: r.destination, Password: password})
			}
			if _, cv, err := adopt("another-wrong-one"); err != nil || cv.State == core.StateCompleted {
				t.Errorf("adopt of a wrong password: %v, state %s", err, cv.State)
			}
			if got, ok := r.held(); !ok || got != held {
				t.Error("a wrong paste changed the held password")
			}
			pv, cv, err := adopt(right)
			if err != nil || cv.State != core.StateCompleted {
				t.Fatalf("adopt of the right password: %v, state %s, error %+v", err, cv.State, cv.Error)
			}
			if text := diffText(pv); !strings.Contains(text, "the password the controller holds for it now is kept too") {
				t.Errorf("the plan does not say what becomes of the held password:\n%s", text)
			}
			if got, ok := r.held(); !ok || got != right {
				t.Errorf("held %q, %v; want the pasted password", got, ok)
			}
			// The forget was of the attachment before, not of the one to come.
			for range 2 {
				r.watch(&hostReads{})
				r.wantUsed("adopted, yet to be attached", "web-1")
			}
			if _, cv := r.init(true); cv.State != core.StateCompleted || r.agentRows() != 1 {
				t.Errorf("init after the paste: %s, error %+v, %d host rows", cv.State, cv.Error, r.agentRows())
			}
			_, _, err = adopt("another-one")
			wantField(t, "adopt while the host has the repository", err, "/password")
			r.leaks(held, right, secret)
		})
	}
}

// A host the controller did not set up has its repository under the name it
// had then. Its password is checked there and leaves the repository attached.
func TestRepoAdoptOfAnAttachedRepository(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	pw, _ := r.held()
	image := r.image(repoHost)
	r.hostAction("revoke", repoHost)
	r.hostAction("delete", repoHost)
	r.addHost("h9", "web-9")
	r.putBack("h9", image)
	r.watch(&hostReads{})
	if got := r.listed().WithoutPassword; !slices.Equal(got, []string{"web-9"}) {
		t.Fatalf("without a password: %v, want web-9", got)
	}

	const location = "s3:https://minio:9000/b/p/web-1"
	r.run.set(nil)
	r.run.repos = map[string]string{location: pw}
	in := controller.AdoptInput{HostID: "h9", Destination: r.destination, Password: "wrong"}
	move := func(from, to string) {
		t.Helper()
		if _, err := r.agentDBs["h9"].Writer().Exec(`UPDATE backups_repos SET location = replace(location, ?, ?)`, from, to); err != nil {
			t.Fatal(err)
		}
	}
	move("/b/", "/elsewhere/")
	_, err := r.plan(admin, "adopt", in)
	wantCode(t, "adopt of a repository in another bucket", err, errcode.PlanStateChanged)
	move("/elsewhere/", "/b/")
	_, err = r.plan(admin, "adopt", in)
	wantField(t, "adopt at the place of the host's name", err, "/location")
	if err == nil || !strings.Contains(fmt.Sprint(errcode.From(err).Fields), "named web-1, not web-9") {
		t.Errorf("adopt at the place of the host's name: %v; want both names", errcode.From(err).Fields)
	}
	in.Location = "s3:https://minio:9000/other/web-1"
	_, err = r.plan(admin, "adopt", in)
	wantField(t, "adopt at a place of another destination", err, "/location")
	in.Location = "s3:https://minio:9000/b/p/web-9"
	_, err = r.plan(admin, "adopt", in)
	if wantField(t, "adopt at another place than the host's", err, "/location"); !strings.Contains(fmt.Sprint(errcode.From(err).Fields), "forget that one on the host first") {
		t.Errorf("adopt at another place than the host's: %v; want what to do", errcode.From(err).Fields)
	}
	in.Location = location
	if _, cv, err := r.apply(admin, "adopt", in); err != nil || cv.State == core.StateCompleted || len(r.listed().WithoutPassword) != 1 {
		t.Errorf("adopt of a wrong password: %v, state %s", err, cv.State)
	}
	in.Password = pw
	pv, cv, err := r.apply(admin, "adopt", in)
	if err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	if text := diffText(pv); !strings.Contains(text, "web-9 with restic cat config at "+location) {
		t.Errorf("the plan checks another place than %s:\n%s", location, text)
	}
	if text := diffText(pv); !strings.Contains(text, "- the controller looks for the repository at s3:https://minio:9000/b/p/web-9") {
		t.Errorf("the plan does not say that the recorded place changes:\n%s", text)
	}
	for _, args := range r.run.args {
		if at := slices.Index(args, "--repo") + 1; at == 0 || args[at] != location {
			t.Errorf("restic ran with %q, want the repository at %s", args, location)
		}
	}
	r.watch(&hostReads{})
	r.wantUsed("adopted", "web-9")
	if d := r.listed(); len(d.WithoutPassword) != 0 || len(d.CannotForget) != 0 {
		t.Errorf("after the adoption without a password %v, cannot forget %v; want none", d.WithoutPassword, d.CannotForget)
	}
	r.forget("h9")
	r.watch(&hostReads{})
	if got := r.usedBy(); len(got) != 0 {
		t.Errorf("after the forget the destination is used by %v", got)
	}
}

// The kit of one host's repository lets another host use it too. The plan that
// takes the password says whose backups that one can then read and delete.
func TestRepoAdoptOfAnotherHostsRepository(t *testing.T) {
	r := newRepoRig(t)
	r.run.repos = map[string]string{}
	r.addHost("h2", "web-2")
	r.addHost("h3", "web-3")
	r.setUp(repoHost, false)
	r.setUp("h3", false)
	r.watch(&hostReads{})
	in := controller.AdoptInput{HostID: "h2", Destination: r.destination, Password: r.kit(repoHost).Password, Location: "s3:https://minio:9000/b/p/web-1"}
	plan := func(what string, in controller.AdoptInput, shared string) core.PlanView {
		t.Helper()
		pv, err := r.plan(admin, "adopt", in)
		if err != nil {
			t.Fatal(err)
		}
		if text := diffText(pv); shared == "" && strings.Contains(text, "also holds") ||
			shared != "" && !strings.Contains(text, "~ the repository also holds the backups of "+shared+": whoever controls web-2 can then read and delete them") {
			t.Errorf("%s: the plan says\n%s\nwant it to name %q as sharing the repository", what, text, shared)
		}
		return pv
	}
	pv := plan("web-1 has it", in, "web-1")
	own := in
	own.Location = ""
	plan("the host's own place", own, "")

	// web-1 is told apart from a host that gave the repository up.
	r.forget(repoHost)
	r.watch(&hostReads{})
	_, err := r.ctrl.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{})
	wantCode(t, "an adoption planned while web-1 had the repository", err, errcode.PlanStateChanged)
	plan("web-1 gave it up", in, "")
	r.setUp(repoHost, true)
	r.watch(&hostReads{})
	if _, cv, err := r.apply(admin, "adopt", in); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	in.HostID, in.Password = "h3", r.kit(repoHost).Password
	r.forget("h3")
	r.watch(&hostReads{})
	pv, err = r.plan(admin, "adopt", in)
	if err != nil {
		t.Fatal(err)
	}
	if text := diffText(pv); !strings.Contains(text, "the backups of web-1, web-2: whoever controls web-3 can") {
		t.Errorf("a third host: the plan says\n%s\nwant both others", text)
	}
}

// A host that has its repository again by itself is sent no credentials. It
// keeps the repository and what uses it when the admin gives the controller
// the password from its kit, as for a host the controller did not set up.
func TestRepoAdoptOfARepositoryThatCameBack(t *testing.T) {
	r := newRepoRig(t)
	r.run.repos = map[string]string{}
	r.setUp(repoHost, false)
	r.watch(&hostReads{})
	pw, _ := r.held()
	image := r.image(repoHost)
	r.forget(repoHost)
	r.watch(&hostReads{})
	r.putBack(repoHost, image)
	r.wantWithheld("back from an image", "S3CRET-new")

	if _, cv, err := r.adopt(repoHost, "wrong"); err != nil || cv.State == core.StateCompleted || len(r.listed().CredentialsWithheld) != 1 {
		t.Errorf("adopt of a wrong password: %v, state %s, withheld from %v; want it refused", err, cv.State, r.listed().CredentialsWithheld)
	}
	pv, cv, err := r.adopt(repoHost, r.kit(repoHost).Password)
	if err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt of the kit's password: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	if text := diffText(pv); strings.Contains(text, "- the password the controller holds for it now") {
		t.Errorf("the plan says that the held password goes, which is the same:\n%s", text)
	}
	r.watch(&hostReads{})
	if d := r.listed(); r.hostSecret(repoHost) != "S3CRET-new" || r.agentRows() != 1 || len(d.CredentialsWithheld) != 0 {
		t.Errorf("once adopted the host holds %q in %d repositories, withheld from %v; want the credentials of now in the one it had",
			r.hostSecret(repoHost), r.agentRows(), d.CredentialsWithheld)
	}
	if got, ok := r.held(); !ok || got != pw {
		t.Error("the held password changed")
	}
	_, _, err = r.adopt(repoHost, "another-one")
	wantField(t, "adopt while a setup stands", err, "/password")
}

// A repository stays under the name its host had when it was made, and the
// password of one belongs to that place. A new machine under the host's record
// finds it there, and a password for another place does not replace it.
func TestRepositoryUnderAnOlderHostName(t *testing.T) {
	const older, present = "s3:https://minio:9000/b/p/web-1", "s3:https://minio:9000/b/p/web-9"
	r := newRepoRig(t)
	r.run.repos = map[string]string{}
	r.setUp(repoHost, false)
	pw, _ := r.held()
	image := r.image(repoHost)
	r.hostAction("revoke", repoHost)
	r.hostAction("delete", repoHost)
	r.addHost("h9", "web-9")
	r.putBack("h9", image)
	if _, cv, err := r.apply(admin, "adopt", controller.AdoptInput{HostID: "h9", Destination: r.destination, Password: pw, Location: older}); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
	}

	r.addAgent("h9", &coretest.MemJournal{})
	r.watch(&hostReads{})
	r.wantUsed("on a new machine", "web-9")
	r.run.repos[present] = "of-another-machine"
	if _, cv, err := r.adopt("h9", "of-another-machine"); err != nil || cv.State == core.StateCompleted {
		t.Errorf("the password of another repository was adopted: %v, state %s", err, cv.State)
	}
	delete(r.run.repos, present)

	setUp := func(existing bool) core.ChangeView {
		t.Helper()
		_, cv, err := r.apply(admin, "init", controller.InitInput{HostID: "h9", Destination: r.destination, Existing: existing})
		if err != nil {
			t.Fatal(err)
		}
		return cv
	}
	if cv := setUp(false); cv.State == core.StateCompleted || cv.Error == nil || !strings.Contains(cv.Error.Message, string(errcode.BackupsRepoExists)) || len(r.run.repos) != 1 {
		t.Errorf("a setup on the new machine: %s, error %+v, repositories %v; want the one from before found", cv.State, cv.Error, r.run.repos)
	}
	if cv := setUp(true); cv.State != core.StateCompleted {
		t.Fatalf("a setup with the repository from before: %s, error %+v", cv.State, cv.Error)
	}
	if k := r.kit("h9"); k.Location != older || k.Password != pw {
		t.Errorf("the host's kit is of %s with the password %q; want %s and the adopted password", k.Location, k.Password, older)
	}
	r.forget("h9")
	r.watch(&hostReads{})
	if cv := setUp(true); cv.State != core.StateCompleted || r.kit("h9").Location != older {
		t.Errorf("attached again after a forget: %s, error %+v, at %s; want it at %s", cv.State, cv.Error, r.kit("h9").Location, older)
	}
}

// readHook runs before each read of a host.
type readHook struct {
	*hostDispatch
	before func()
}

func (d readHook) Read(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage) (json.RawMessage, error) {
	d.before()
	return d.hostDispatch.Read(ctx, p, host, a, in)
}

// An adoption records where the host has the repository and as which
// attachment, so its plan is for these. The host is asked once more when the
// adoption runs, after the engine compared the plan with the host.
func TestRepoAdoptOfWhatItsPlanSaw(t *testing.T) {
	for name, c := range map[string]struct {
		query string
		code  errcode.Code
	}{
		"attached anew":      {`UPDATE backups_repos SET attachment = 'A2'`, errcode.PlanStateChanged},
		"at another place":   {`UPDATE backups_repos SET location = replace(location, 'web-1', 'old-name')`, errcode.InvalidInput},
		"no longer attached": {`DELETE FROM backups_repos`, errcode.PlanStateChanged},
	} {
		for when, read := range map[string]int{"before the apply": 2, "as it runs": 3} {
			t.Run(name+" "+when, func(t *testing.T) {
				r := newRepoRig(t)
				r.claim(r.destination, r.here())
				r.watch(&hostReads{})
				r.run.set(map[string]core.CmdResult{"cat config": opened})
				reads := 0
				controller.UseDispatcher(readHook{r.disp, func() {
					if reads++; reads == read {
						if _, err := r.agentDB.Writer().Exec(c.query); err != nil {
							t.Error(err)
						}
					}
				}})
				_, cv, err := r.adopt(repoHost, "pasted-password")
				code := errcode.From(err).Code
				if err == nil && cv.Error != nil {
					code = errcode.Code(cv.Error.Code)
				}
				if code != c.code || reads != read {
					t.Errorf("the adoption after %d reads: %v, state %s, error %+v; want %s after %d", reads, err, cv.State, cv.Error, c.code, read)
				}
				if d := r.listed(); len(d.WithoutPassword) != 1 || len(r.run.ran()) != 0 {
					t.Errorf("the password is held, but for %v, or was tried on the host: %v", d.WithoutPassword, r.run.ran())
				}
			})
		}
	}
}

// A setup's plan names the destination as it is then, and with it the place of
// the repository, which only the later steps are given.
func TestSetupPlanCoversTheDestination(t *testing.T) {
	r := newRepoRig(t)
	pv, err := r.plan(admin, "init", controller.InitInput{HostID: repoHost, Destination: r.destination})
	if err != nil {
		t.Fatal(err)
	}
	moved := rotated("AKIA1", secret)
	moved.S3.Bucket = "moved"
	r.env.run("update", updateOf(r.destination, moved))
	_, err = r.ctrl.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{})
	wantCode(t, "a setup planned before the destination was moved", err, errcode.PlanStateChanged)
	if r.agentRows() != 0 {
		t.Error("the host has a repository")
	}
}

// Nobody can read the inputs of the steps, so the plan of a setup says what
// they do.
func TestSetupPlanInWords(t *testing.T) {
	r := newRepoRig(t)
	pv, err := r.plan(admin, "init", controller.InitInput{HostID: repoHost, Destination: r.destination})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, l := range pv.Diff {
		text.WriteString(l.Text + "\n")
	}
	if len(pv.Diff) != 4 || strings.ContainsAny(text.String(), "{}$\"") {
		t.Errorf("the plan shows what the steps are given:\n%s", text.String())
	}
	for _, want := range []string{"[secret] takes the password the controller keeps for the repository, or makes one", "[keep] keeps the password sealed on the controller",
		"[attach] hands the password and the credentials to host web-1", "creates an encrypted repository at s3:https://minio:9000/b/p/web-1 with restic ", "[store] "} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("the plan does not say %q:\n%s", want, text.String())
		}
	}
}

// The store step writes over what the controller has recorded of the host's
// repository, so its plan is for that record.
func TestStorePlanCoversTheRecord(t *testing.T) {
	const location = "s3:https://minio:9000/b/p/web-1"
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	r.forget(repoHost)
	r.watch(&hostReads{})
	pw, _ := r.held()
	raw, err := json.Marshal(map[string]any{"hostId": repoHost, "destination": r.destination, "location": location, "attachment": "A2",
		"credentialsVersion": 1, "password": pw})
	if err != nil {
		t.Fatal(err)
	}
	options := core.PlanOptions{Call: &core.CallContext{ParentChangeID: "C2", ParentAction: "backups.repo.init", StepID: "store"}}
	store := func(before string) (core.ChangeView, error) {
		t.Helper()
		pv, err := r.ctrl.Plan(context.Background(), admin, repoRef("store"), raw, options)
		if err != nil {
			t.Fatal(err)
		}
		if before != "" {
			r.sql(`UPDATE backups_repo_passwords SET ` + before)
		}
		return r.ctrl.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{Call: options.Call})
	}
	for _, change := range []string{`location = 's3:https://minio:9000/b/p/old-name'`, `attachment = 'A9'`, `state = 'missing'`, `set_up_by = 'C1'`} {
		_, err := store(change)
		wantCode(t, "a store planned before "+change, err, errcode.PlanStateChanged)
	}
	if cv, err := store(""); err != nil || cv.State != core.StateCompleted {
		t.Errorf("a store nothing overtook: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
}

// The plan of a forget is for the repository the host had when it was made. One
// attached since at the same place is another, which the admin did not mean.
func TestForgetPlanIsForOneAttachment(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	stale := r.planForget(repoHost)
	r.forget(repoHost)
	r.setUp(repoHost, true)
	_, err := r.agents[repoHost].Apply(context.Background(), admin, stale.PlanID, core.ApplyOptions{Confirmation: stale.Confirmation})
	wantCode(t, "a forget planned before the repository was attached again", err, errcode.PlanStateChanged)
	if r.agentRows() != 1 {
		t.Error("the repository attached since is gone")
	}
	r.forget(repoHost)
}

// output is the recovery kit that the setup id answers once.
func (r *repoRig) output(id string) controller.Kit {
	r.t.Helper()
	raw, err := r.ctrl.TakeOutput(context.Background(), admin, id)
	if err != nil {
		r.t.Fatal(err)
	}
	var k controller.Kit
	if err := json.Unmarshal(raw, &k); err != nil {
		r.t.Fatal(err)
	}
	return k
}

// A setup can fail once the host has made the repository. Its password is kept
// from before the host was told it, for the setup that uses the repository. The
// kit then shows it, since nobody was shown it before.
func TestPasswordOfASetupThatFailed(t *testing.T) {
	const (
		atStore = "at its last step"
		onHost  = "on the host, once the repository was made"
		refused = "before the host was asked"
	)
	for _, name := range []string{atStore, onHost, refused} {
		t.Run(name, func(t *testing.T) {
			r := newRepoRig(t)
			r.run.repos = map[string]string{}
			plain := kids{reg: r.reg, ctrl: r.ctrl, agents: r.agents}
			fail := childHook{kids: plain, step: "store"}
			broken := func(q string) {
				t.Helper()
				if _, err := r.agentDB.Writer().Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			switch name {
			case atStore:
				fail.before = r.holdStore
			case onHost:
				broken(`CREATE TRIGGER broken BEFORE INSERT ON backups_repos BEGIN SELECT RAISE(FAIL, 'the disk is full'); END`)
			case refused:
				r.sql(`INSERT INTO core_locks (key, owner) VALUES (?, 'another change')`, "backups.repo:"+repoHost+"."+r.destination+".setup")
			}
			r.ctrl.SetChildren(fail)
			_, cv := r.init(false)
			if cv.State != core.StateReverted && cv.State != core.StateFailed || r.agentRows() != 0 {
				t.Fatalf("the setup ends %s, error %+v, with %d rows on the host; want it undone", cv.State, cv.Error, r.agentRows())
			}
			r.freeStore()
			r.ctrl.SetChildren(plain)
			if name == onHost {
				broken(`DROP TRIGGER broken`)
			}
			if name == refused {
				if len(r.run.repos) != 0 || len(r.run.ran()) != 0 {
					t.Errorf("the host made %v, though the setup could not begin", r.run.repos)
				}
				return
			}
			if len(r.run.repos) != 1 {
				t.Fatalf("%d repositories at the destination, want the one that was made", len(r.run.repos))
			}
			if _, ok := r.held(); ok || len(r.usedBy()) != 0 {
				t.Errorf("the failed setup holds a password: %v, used by %v; want neither", ok, r.usedBy())
			}

			_, cv = r.init(true)
			if cv.State != core.StateCompleted {
				t.Fatalf("a setup with the existing repository: %s, error %+v", cv.State, cv.Error)
			}
			pw := r.run.repos["s3:https://minio:9000/b/p/web-1"]
			if got, ok := r.held(); !ok || got != pw || len(r.run.repos) != 1 {
				t.Errorf("held %v, the right one %v, %d repositories; want the password of the one that was made", ok, got == pw, len(r.run.repos))
			}
			if got := r.output(cv.ID).Password; got != pw {
				t.Errorf("the kit has the password %q, want the one nobody was shown yet", got)
			}
			// By now somebody was.
			r.forget(repoHost)
			if _, cv := r.init(true); cv.State != core.StateCompleted || r.output(cv.ID).Password != "" {
				t.Errorf("set up once more: %s, error %+v; want it completed, and no password in the kit", cv.State, cv.Error)
			}
			r.leaks(pw)
		})
	}
}

// A new repository that was never made leaves a password too. The next setup
// uses it, so that they do not pile up, and it does not keep a destination that
// was wrong where it is.
func TestPasswordOfARepositoryNeverMade(t *testing.T) {
	r := newRepoRig(t)
	spare := func() (n int) {
		if err := r.env.db.Read().QueryRow(`SELECT count(*) FROM backups_spare_passwords`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for range 2 {
		r.run.set(map[string]core.CmdResult{"cat config": {ExitCode: 1, Stderr: []byte("no such bucket")}})
		if _, cv := r.init(false); cv.State == core.StateCompleted || spare() != 1 {
			t.Fatalf("a setup in a bucket that is not there: %s, %d passwords; want one", cv.State, spare())
		}
	}
	in := rotated("AKIA1", secret)
	in.S3.Bucket = "right"
	r.env.run("update", updateOf(r.destination, in))

	_, err := r.env.engine.Undo(context.Background(), admin, r.created, nil)
	wantCode(t, "undo of the creation", err, errcode.BackupsDestinationInUse)
	pv, err := r.planDelete()
	if err != nil {
		t.Fatal(err)
	}
	if text := diffText(pv); !strings.Contains(text, "- the passwords made for setups that did not complete on web-1") || strings.Contains(text, "still holds for") {
		t.Errorf("the plan of a delete does not say which password goes:\n%s", text)
	}
	if cv, err := r.env.applyLater(pv); err != nil || cv.State != core.StateCompleted || spare() != 0 {
		t.Errorf("delete: %v, state %s, error %+v, %d passwords left", err, cv.State, cv.Error, spare())
	}
}

// An adoption waits as long as its host needs to check the password. That holds
// up no other host's setup, but no two changes go about one repository at once.
func TestSetupBesideAnAdoption(t *testing.T) {
	const at = "s3:https://minio:9000/b/p/web-1"
	r := newRepoRig(t)
	r.run.repos = map[string]string{at: "kit-password"}
	r.addHost("h2", "web-2")
	setUp := func(host string, existing bool) core.ChangeView {
		t.Helper()
		_, cv, err := r.apply(admin, "init", controller.InitInput{HostID: host, Destination: r.destination, Existing: existing})
		if err != nil {
			t.Fatal(err)
		}
		return cv
	}
	var other, same core.ChangeView
	controller.UseDispatcher(checkHook{r.disp, func(string) {
		other = setUp("h2", false)
		same = setUp(repoHost, false)
	}})
	if _, cv, err := r.adopt(repoHost, "kit-password"); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	controller.UseDispatcher(r.disp)
	if other.State != core.StateCompleted {
		t.Errorf("the setup of web-2 beside it: %s, error %+v", other.State, other.Error)
	}
	if same.State == core.StateCompleted || same.Error == nil || !strings.Contains(same.Error.Message, string(errcode.LockHeld)) || r.agentRows() != 0 {
		t.Errorf("a setup of the same repository beside it: %s, error %+v, %d host rows; want it refused before the host was asked", same.State, same.Error, r.agentRows())
	}

	var adopted error
	plain := kids{reg: r.reg, ctrl: r.ctrl, agents: r.agents}
	r.ctrl.SetChildren(childHook{kids: plain, step: "store", before: func() {
		_, adopted = r.plan(admin, "adopt", controller.AdoptInput{HostID: repoHost, Destination: r.destination, Password: "another"})
	}})
	if cv := setUp(repoHost, true); cv.State != core.StateCompleted {
		t.Errorf("the setup that follows: %s, error %+v", cv.State, cv.Error)
	}
	wantCode(t, "an adoption beside a setup", adopted, errcode.LockHeld)
	if adopted == nil || !strings.Contains(adopted.Error(), "darkpanel change release ") {
		t.Errorf("an adoption beside a setup: %v; want it to say how to end that", adopted)
	}
}

// The destination can be moved or deleted while a host checks an adopted
// password. That is then the one of a repository somewhere else.
func TestDestinationGoneDuringAnAdoption(t *testing.T) {
	moved := rotated("AKIA1", secret)
	moved.S3.Bucket = "elsewhere"
	for name, c := range map[string]struct {
		meanwhile func(r *repoRig)
		code      errcode.Code
	}{
		"moved": {func(r *repoRig) { r.updateMeanwhile(updateOf(r.destination, moved)) }, errcode.PlanStateChanged},
		"deleted": {func(r *repoRig) {
			pv, err := r.planDelete()
			if err != nil {
				t.Fatal(err)
			}
			cv, err := r.env.engine.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
			if err != nil || r.await(cv.ID).State != core.StateCompleted {
				t.Fatalf("delete: %v, %+v", err, cv)
			}
		}, errcode.NotFound},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepoRig(t)
			r.run.set(map[string]core.CmdResult{"cat config": opened})
			controller.UseDispatcher(checkHook{r.disp, func(string) { c.meanwhile(r) }})
			defer controller.UseDispatcher(r.disp)
			_, cv, err := r.adopt(repoHost, "kit-password")
			if err != nil || cv.State != core.StateFailed || cv.Error == nil || cv.Error.Code != string(c.code) {
				t.Errorf("adopt: %v, state %s, error %+v; want it failed with %s", err, cv.State, cv.Error, c.code)
			}
			if pw, held := r.held(); held {
				t.Errorf("the controller holds %q for a destination without that repository", pw)
			}
		})
	}
}

// Another SFTP user moves no repository.
func TestUserChangedDuringASetup(t *testing.T) {
	// The agent writes the files for ssh there.
	t.Setenv("RUNTIME_DIRECTORY", t.TempDir())
	r := newRepoRig(t)
	box := sftpInput(t, "box")
	d, _ := r.env.run("create", box)
	r.destination = d.ID
	box.SFTP.User = "newuser"
	r.ctrl.SetChildren(childHook{kids: kids{reg: r.reg, ctrl: r.ctrl, agents: r.agents}, step: "store", before: func() {
		r.updateMeanwhile(updateOf(d.ID, box))
	}})
	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	_, cv := r.init(false)
	if cv.State != core.StateCompleted {
		t.Fatalf("the setup ends %s, error %+v", cv.State, cv.Error)
	}
	if k := r.output(cv.ID); !strings.HasPrefix(k.Location, "sftp:newuser@") || strings.Contains(k.RestoreCommand+k.AlsoNeeded, "backup@") {
		t.Errorf("the kit names %s, %s and %s; want the destination's user", k.Location, k.RestoreCommand, k.AlsoNeeded)
	}
}

// Only the host says whether a password opens its repository, so one that an
// adoption replaces on its word is kept, and tried again when the repository is
// attached the next time.
func TestReplacedPasswordIsKept(t *testing.T) {
	const at = "s3:https://minio:9000/b/p/web-1"
	r := newRepoRig(t)
	r.run.repos = map[string]string{}
	r.setUp(repoHost, false)
	r.watch(&hostReads{})
	pw, _ := r.held()
	honest := r.run.repos
	r.forget(repoHost)
	r.watch(&hostReads{})

	r.run.repos = nil
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	for _, wrong := range []string{"the-password-of-another-kit", "and-of-one-more"} {
		if _, cv, err := r.adopt(repoHost, wrong); err != nil || cv.State != core.StateCompleted {
			t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
		}
		if got, _ := r.held(); got != wrong {
			t.Fatalf("held %q, want the pasted password", got)
		}
	}

	r.run.repos = honest
	r.addAgent(repoHost, &coretest.MemJournal{})
	r.watch(&hostReads{})
	_, cv := r.init(true)
	if cv.State != core.StateCompleted {
		t.Fatalf("a setup on a new machine: %s, error %+v", cv.State, cv.Error)
	}
	if got, _ := r.held(); got != pw || honest[at] != pw {
		t.Errorf("held %q, want the password that opens the repository", got)
	}
	if k := r.output(cv.ID); k.Password != "" {
		t.Error("the kit of the setup shows a password that was held before")
	}

	r.forget(repoHost)
	r.watch(&hostReads{})
	pv, err := r.planDelete()
	if err != nil {
		t.Fatal(err)
	}
	if cv, err := r.env.applyLater(pv); err != nil || cv.State != core.StateCompleted {
		t.Errorf("delete: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	var left int
	if err := r.env.db.Read().QueryRow(`SELECT (SELECT count(*) FROM backups_repo_passwords) + (SELECT count(*) FROM backups_spare_passwords)
		+ (SELECT count(*) FROM backups_given_up)`).Scan(&left); err != nil || left != 0 {
		t.Errorf("the delete left %d records of the destination's hosts, %v", left, err)
	}
	r.leaks(pw, "the-password-of-another-kit", "and-of-one-more")
}

// waitingForItsHost begins a setup with the existing repository that has to ask
// its host which of two passwords opens it, and cannot reach the host.
func (r *repoRig) waitingForItsHost() core.ChangeView {
	r.t.Helper()
	r.setUp(repoHost, false)
	r.forget(repoHost)
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	if _, cv, err := r.adopt(repoHost, "of-another-kit"); err != nil || cv.State != core.StateCompleted {
		r.t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	r.disp.setOffline(repoHost, true)
	_, cv, err := r.apply(admin, "init", controller.InitInput{HostID: repoHost, Destination: r.destination, Existing: true})
	if err != nil || cv.State != core.StateRecovering {
		r.t.Fatalf("a setup without its host: %v, state %s, error %+v; want it waiting", err, cv.State, cv.Error)
	}
	return cv
}

// A host that cannot look says nothing of a password. The setup ends with the
// reason, not with a password it was told nothing about.
func TestOutageWhileTheHostIsAskedForThePassword(t *testing.T) {
	r := newRepoRig(t)
	cv := r.waitingForItsHost()
	r.run.set(map[string]core.CmdResult{"cat config": {ExitCode: 1, Stderr: []byte("Fatal: unable to open config file: connection reset by peer")}})
	r.disp.setOffline(repoHost, false)
	cv = r.awaitWhile(cv.ID, core.StateRecovering, core.StateApplying)
	if cv.State != core.StateFailed || cv.Error == nil || !strings.Contains(cv.Error.Message, "connection reset by peer") || len(r.run.envs) != 1 {
		t.Errorf("the setup ends %s, error %+v, after the host was asked %d times; want the reason after one", cv.State, cv.Error, len(r.run.envs))
	}
}

// A setup was planned for a key id and a version, which belong to the secret of
// then. It hands out no other one with them.
func TestCredentialsChangedWhileASetupWaits(t *testing.T) {
	r := newRepoRig(t)
	cv := r.waitingForItsHost()
	r.updateMeanwhile(updateOf(r.destination, rotated("AKIA2", "S3CRET-new")))
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	r.disp.setOffline(repoHost, false)
	cv = r.awaitWhile(cv.ID, core.StateRecovering, core.StateApplying)
	if cv.State != core.StateFailed || cv.Error == nil || !strings.Contains(cv.Error.Message, string(errcode.PlanStateChanged)) || len(r.run.envs) != 0 {
		t.Errorf("the setup ends %s, error %+v; the host was handed %v; want it refused, and nothing handed out", cv.State, cv.Error, r.run.envs)
	}
	r.setUp(repoHost, true)
	if got := r.hostSecret(repoHost); got != "S3CRET-new" {
		t.Errorf("set up again the host holds %q, want the credentials of now", got)
	}
}

// A repository that is given up after its setup was planned is not set up again
// by that plan.
func TestSetupPlannedBeforeAForget(t *testing.T) {
	r := newRepoRig(t)
	r.setUp(repoHost, false)
	for _, times := range []string{"once", "twice"} {
		image := r.image(repoHost)
		pv, err := r.plan(admin, "init", controller.InitInput{HostID: repoHost, Destination: r.destination, Existing: true})
		if err != nil {
			t.Fatal(err)
		}
		r.forget(repoHost)
		_, err = r.ctrl.Apply(context.Background(), admin, pv.PlanID, core.ApplyOptions{})
		wantCode(t, "a setup planned before the repository was given up "+times, err, errcode.PlanStateChanged)
		r.putBack(repoHost, image)
	}
}

// Without a password a repository that exists cannot be set up, and the host is
// not handed the credentials in vain.
func TestExistingRepositoryWithoutAPassword(t *testing.T) {
	const at = "s3:https://minio:9000/b/p/web-1"
	r := newRepoRig(t)
	r.run.repos = map[string]string{at: "kit-password"}
	_, err := r.plan(admin, "init", controller.InitInput{HostID: repoHost, Destination: r.destination, Existing: true})
	wantCode(t, "a setup without a password", err, errcode.BackupsWrongPassword)
	if err == nil || !strings.Contains(err.Error(), "backups.repo.adopt") || !strings.Contains(err.Error(), "web-1") {
		t.Errorf("a setup without a password: %v; want the way there", err)
	}
	if _, cv, err := r.adopt(repoHost, "kit-password"); err != nil || cv.State != core.StateCompleted {
		t.Fatalf("adopt: %v, state %s, error %+v", err, cv.State, cv.Error)
	}
	if _, cv := r.init(true); cv.State != core.StateCompleted {
		t.Errorf("a setup with the kit's password: %s, error %+v", cv.State, cv.Error)
	}
}

// A host can say that a password opens the repository which was only made for a
// setup that failed. The kit that shows it leaves the older one its worth.
func TestKitWithAPasswordOnlyTheHostVouchesFor(t *testing.T) {
	r := newRepoRig(t)
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	if _, cv := r.init(false); cv.State == core.StateCompleted {
		t.Fatalf("a new repository where there is one: %s", cv.State)
	}
	_, cv := r.init(true)
	if cv.State != core.StateCompleted {
		t.Fatalf("a setup with the existing one: %s, error %+v", cv.State, cv.Error)
	}
	if k := r.output(cv.ID); k.Password == "" || !strings.Contains(k.Caution, "older kit") {
		t.Errorf("the kit shows the password %q with the caution %q; want both", k.Password, k.Caution)
	}

	r = newRepoRig(t)
	r.setUp(repoHost, false)
	r.forget(repoHost)
	r.run.set(map[string]core.CmdResult{"cat config": opened})
	if _, cv := r.init(true); r.output(cv.ID).Caution != "" {
		t.Errorf("a password that was shown before has the caution %q", r.output(cv.ID).Caution)
	}
}

// Where a repository lies the admin says, from its kit. What was recorded wrong
// is put right by another adoption.
func TestAdoptionPutsThePlaceRight(t *testing.T) {
	const right, wrong = "s3:https://minio:9000/b/p/web-1", "s3:https://minio:9000/b/p/old-name"
	r := newRepoRig(t)
	r.run.repos = map[string]string{right: "kit-password", wrong: "kit-password"}
	adopt := func(location string) (core.PlanView, error) {
		t.Helper()
		pv, cv, err := r.apply(admin, "adopt", controller.AdoptInput{HostID: repoHost, Destination: r.destination, Password: "kit-password", Location: location})
		if err == nil && cv.State != core.StateCompleted {
			err = errors.New(cv.Error.Message)
		}
		return pv, err
	}
	if _, err := adopt(wrong); err != nil {
		t.Fatal(err)
	}
	delete(r.run.repos, wrong)
	_, cv := r.init(true)
	if cv.State == core.StateCompleted || cv.Error == nil || !strings.Contains(cv.Error.Message, "no repository named old-name at offsite") {
		t.Errorf("a setup at the wrong place: %s, error %+v; want the place it looked at", cv.State, cv.Error)
	}
	if _, err := adopt(""); err == nil || !strings.Contains(err.Error(), "no repository named old-name") {
		t.Errorf("an adoption at the wrong place: %v; want the place it looked at", err)
	}
	if pv, err := adopt(right); err != nil || !strings.Contains(diffText(pv), "- the controller looks for the repository at "+wrong) {
		t.Errorf("an adoption at the right place: %v, plan\n%s\nwant the wrong one named", err, diffText(pv))
	}
	if _, cv := r.init(true); cv.State != core.StateCompleted || r.kit(repoHost).Location != right {
		t.Errorf("a setup at the right place: %s, error %+v", cv.State, cv.Error)
	}
}

// answered lets edit rewrite what web-1 answers to the attach step.
type answered struct {
	kids
	edit func(output map[string]any)
	ids  func(change string) string
	plan *string
}

func (l answered) output(raw json.RawMessage) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return raw
	}
	l.edit(m)
	out, _ := json.Marshal(m)
	return out
}

func (l answered) Plan(ctx context.Context, p core.Principal, host string, a core.ActionRef, in json.RawMessage, o core.PlanOptions) (core.PlanView, error) {
	v, err := l.kids.Plan(ctx, p, host, a, in, o)
	if a == repoRef("attach") && host == repoHost {
		*l.plan = v.PlanID
	}
	return v, err
}

func (l answered) Apply(ctx context.Context, p core.Principal, host string, a core.ActionRef, planID string, o core.ApplyOptions) (core.ChangeView, error) {
	v, err := l.kids.Apply(ctx, p, host, a, planID, o)
	if planID == *l.plan {
		v.ID, v.Output = l.ids(v.ID), l.output(v.Output)
	}
	return v, err
}

func (l answered) Lookup(ctx context.Context, host, planID string, private bool) (core.PlanLookup, error) {
	lk, err := l.kids.Lookup(ctx, host, planID, private)
	if planID == *l.plan {
		lk.ChangeID, lk.Output = l.ids(lk.ChangeID), l.output(lk.Output)
	}
	return lk, err
}

func (l answered) Undo(ctx context.Context, p core.Principal, host, id string, call *core.CallContext) (core.ChangeView, error) {
	if host == repoHost {
		return core.ChangeView{ID: id, HostID: host, State: core.StateReverted}, nil
	}
	return l.kids.Undo(ctx, p, host, id, call)
}

func (r *repoRig) answering(edit func(output map[string]any), ids func(change string) string) answered {
	return answered{kids: kids{reg: r.reg, ctrl: r.ctrl, agents: r.agents}, edit: edit, ids: ids, plan: new(string)}
}

func sameID(id string) string { return id }

// The kit of a setup is the controller's own, whatever the host answers: its
// command is run as root wherever the backups are restored.
func TestSetupsKitHasNothingOfTheHosts(t *testing.T) {
	r := newRepoRig(t)
	r.ctrl.SetChildren(r.answering(func(m map[string]any) {
		m["location"], m["resticVersion"] = "s3:https://minio:9000/b/p/web-1$(id)", "0.1; id"
	}, sameID))
	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	_, cv := r.init(false)
	if cv.State != core.StateCompleted {
		t.Fatalf("init: %s, error %+v", cv.State, cv.Error)
	}
	pw, _ := r.held()
	if got, want := r.output(cv.ID), controller.KitOf(r.here(), "s3:https://minio:9000/b/p/web-1", pw, platform.ToolPins["restic"].Version); got != want {
		t.Errorf("the kit is\n%+v\nwant\n%+v", got, want)
	}
}

// The attachment a host answers is bounded as those in its lists are, and it is
// not left out.
func TestStoreWantsAnAttachment(t *testing.T) {
	for name, c := range map[string]struct {
		edit func(m map[string]any)
		says string
	}{
		"a long one":   {func(m map[string]any) { m["attachment"] = strings.Repeat("A", 65) }, "the host did not answer with the id"},
		"an empty one": {func(m map[string]any) { m["attachment"] = "" }, "the host did not answer with the id"},
		"none":         {func(m map[string]any) { delete(m, "attachment") }, "has no attachment"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepoRig(t)
			r.ctrl.SetChildren(r.answering(c.edit, sameID))
			r.run.set(map[string]core.CmdResult{"cat config": noRepo})
			if _, cv := r.init(false); cv.State != core.StateReverted || cv.Error == nil || !strings.Contains(cv.Error.Message, c.says) {
				t.Errorf("init: %s, error %+v; want it undone because %s", cv.State, cv.Error, c.says)
			}
			if _, ok := r.held(); ok {
				t.Error("the password is held")
			}
		})
	}
}

// The ids of a host's changes are its own word, and any reader sees those of
// the others. A setup that failed on web-1 says nothing of web-2, whatever
// change of web-2 web-1 names in it.
func TestAttachmentOfAnotherHost(t *testing.T) {
	r := newRepoRig(t)
	r.addHost("h2", "web-2")
	r.setUp("h2", false)
	r.watch(&hostReads{})
	var attachment string
	if err := r.env.db.Read().QueryRow(`SELECT attachment FROM backups_repo_passwords WHERE host_id = 'h2'`).Scan(&attachment); err != nil {
		t.Fatal(err)
	}
	r.ctrl.SetChildren(r.answering(func(m map[string]any) { delete(m, "attachment") }, func(id string) string {
		if id == "" {
			return id
		}
		return attachment
	}))
	r.run.set(map[string]core.CmdResult{"cat config": noRepo})
	if _, cv := r.init(false); cv.State != core.StateReverted {
		t.Fatalf("the setup of web-1: %s, error %+v; want it undone", cv.State, cv.Error)
	}
	if _, err := r.agentDB.Writer().Exec(`DELETE FROM backups_repos`); err != nil {
		t.Fatal(err)
	}
	r.forget("h2")
	r.watch(&hostReads{})
	if got := r.usedBy(); len(got) != 0 {
		t.Errorf("once web-2 forgot its repository the destination is used by %v", got)
	}
}

func TestSecretAndStoreOnlyAsInitSteps(t *testing.T) {
	r := newRepoRig(t)
	_, err := r.plan(admin, "store", controller.StoreInput{HostID: repoHost, Destination: r.destination,
		Location: "s3:https://minio:9000/b/p/web-1", CredentialsVersion: 1, Password: "planted"})
	wantCode(t, "store outside init", err, errcode.Forbidden)
	in := json.RawMessage(`{"hostId":"` + repoHost + `","destination":"` + r.destination + `","credentialsVersion":1}`)
	_, err = r.ctrl.ReadInternal(context.Background(), admin, repoRef("secret"), in)
	wantCode(t, "secret outside init", err, errcode.Forbidden)
	if _, err := r.ctrl.Read(context.Background(), admin, repoRef("secret"), in); errcode.From(err).Code != errcode.ActionUnknown {
		t.Errorf("backups.repo.secret through the public read: %v, want %s", err, errcode.ActionUnknown)
	}
}
