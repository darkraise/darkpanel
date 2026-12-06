package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
)

var (
	agentT0    = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	agentAdmin = core.Principal{Actor: "user:u1", UserID: "u1", Scope: core.ScopeAdmin, Source: "test"}
)

const (
	repoPassword = "pw-0123456789abcdefghijklmnopqrstuvwxyzABCDE"
	repoSecret   = "S3CRET-key"
)

type fakeTools struct{}

func (fakeTools) Ensure(context.Context, string) (string, error) {
	return "/var/lib/darkpanel/tools/restic-" + resticVersion(), nil
}

// agentRig is an agent database and engine over the backups module, with a
// fake runner.
type agentRig struct {
	t       *testing.T
	db      *store.DB
	run     *fakeRunner
	journal *coretest.MemJournal
	engine  *lifecycle.Engine
	inits   int // the init composites the rig's attach steps belong to
}

func newAgentRig(t *testing.T) *agentRig {
	t.Helper()
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	set, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	m := Module()
	if _, err := store.Migrate(ctx, db, store.MigrateOptions{
		Side: store.SideAgent, BinaryVersion: "test", BackupRoot: filepath.Join(t.TempDir(), "backups"), Keep: 5, Now: agentT0,
	}, set, []store.MigrationSet{{Module: ID, FS: m.Manifest().Migrations[core.SideAgent]}}); err != nil {
		t.Fatal(err)
	}
	r := &agentRig{t: t, db: db, run: &fakeRunner{}, journal: &coretest.MemJournal{}}
	reg, err := core.NewRegistry(m)
	if err != nil {
		t.Fatal(err)
	}
	r.engine, err = lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: r.journal, Redact: schema.Redact,
		Base: core.Env{HostID: "h1", DB: db, Exec: r.run, Tools: fakeTools{}, Sealer: coretest.Sealer{},
			Clock: coretest.NewFakeClock(agentT0), Log: slog.New(slog.DiscardHandler)},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.engine.Close)
	return r
}

func s3Target() controller.Target {
	return controller.Target{Kind: controller.KindS3, Endpoint: "https://minio:9000", Bucket: "b", Prefix: "p", AccessKeyID: "AKIA1"}
}

func attachInput(existing bool) AttachInput {
	t := s3Target()
	return AttachInput{Destination: "D1", DestinationName: "offsite", Target: t, Location: t.Location("web-1"),
		CredentialsVersion: 1, Existing: existing, Password: repoPassword, Secret: repoSecret}
}

func (r *agentRig) apply(name string, in any) (core.ChangeView, error) {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	ref := core.ActionRef{Name: ID + ".repo." + name, Version: 1}
	var call *core.CallContext
	if name == "attach" {
		r.inits++
		call = &core.CallContext{ParentChangeID: fmt.Sprintf("init-%d", r.inits), ParentAction: ID + ".repo.init", StepID: "attach"}
	}
	pv, err := r.engine.Plan(context.Background(), agentAdmin, ref, raw, core.PlanOptions{Call: call})
	if err != nil {
		return core.ChangeView{}, err
	}
	cv, err := r.engine.Apply(context.Background(), agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation, Call: call})
	// A LongRunning change answers while it is still applying.
	for deadline := time.Now().Add(10 * time.Second); err == nil && cv.State == core.StateApplying && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
		cv, err = r.engine.Change(context.Background(), cv.ID)
	}
	if err == nil && cv.State == core.StateApplying {
		r.t.Fatalf("change %s still applying", cv.ID)
	}
	if err == nil && cv.Error != nil {
		err = errcode.New(errcode.Code(cv.Error.Code), cv.Error.Message)
	}
	return cv, err
}

func (r *agentRig) rows() int {
	r.t.Helper()
	var n int
	if err := r.db.Read().QueryRow(`SELECT count(*) FROM backups_repos`).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// subcommands are the restic subcommands run so far.
func (r *agentRig) subcommands() []string {
	var out []string
	for _, c := range r.run.calls {
		out = append(out, subcommand(c.Args))
	}
	return out
}

func answers(m map[string]core.CmdResult) func(core.Cmd) (core.CmdResult, error) {
	return func(cmd core.Cmd) (core.CmdResult, error) { return m[subcommand(cmd.Args)], nil }
}

var (
	noRepo   = core.CmdResult{ExitCode: 10, Stderr: []byte("Fatal: unable to open config file: Stat: The specified key does not exist.\nIs there a repository at the following location?")}
	wrongPwd = core.CmdResult{ExitCode: 12, Stderr: []byte("Fatal: wrong password or no key found")}
)

func TestRepoAttachOnlyAsInitStep(t *testing.T) {
	r := newAgentRig(t)
	r.run.answer = answers(map[string]core.CmdResult{"cat config": noRepo})
	raw, err := json.Marshal(attachInput(false)) //nolint:gosec // G117: the test plans an attach directly to prove it is refused
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.engine.Plan(context.Background(), agentAdmin, core.ActionRef{Name: ID + ".repo.attach", Version: 1}, raw, core.PlanOptions{})
	if errcode.From(err).Code != errcode.Forbidden {
		t.Errorf("a direct attach: %v, want %s", err, errcode.Forbidden)
	}
	if got := r.subcommands(); len(got) != 0 || r.rows() != 0 {
		t.Errorf("a direct attach ran %v and left %d rows", got, r.rows())
	}
}

func TestRepoAttachRunsInit(t *testing.T) {
	r := newAgentRig(t)
	r.run.answer = answers(map[string]core.CmdResult{"cat config": noRepo})
	if _, err := r.apply("attach", attachInput(false)); err != nil {
		t.Fatal(err)
	}
	if got := r.subcommands(); !slices.Equal(got, []string{"cat config", "init"}) {
		t.Fatalf("restic ran %v, want cat config then init", got)
	}
	init := r.run.calls[1]
	want := []string{"init", "--repo", "s3:https://minio:9000/b/p/web-1", "--cache-dir", "/var/cache/darkpanel-restic"}
	if !slices.Equal(init.Args, want) {
		t.Errorf("init args %q, want %q", init.Args, want)
	}
	if init.Env["RESTIC_PASSWORD"] != repoPassword || init.Env["AWS_ACCESS_KEY_ID"] != "AKIA1" || init.Env["AWS_SECRET_ACCESS_KEY"] != repoSecret {
		t.Errorf("init env %v: want the password, access key id and secret key", init.Env)
	}
	for _, c := range r.run.calls {
		if a := strings.Join(c.Args, " "); strings.Contains(a, repoPassword) || strings.Contains(a, repoSecret) {
			t.Errorf("a secret is on the arguments %q", a)
		}
	}
	var pw, sec []byte
	if err := r.db.Read().QueryRow(`SELECT password_ct, secret_ct FROM backups_repos WHERE destination_id = 'D1'`).Scan(&pw, &sec); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(pw), repoPassword) || strings.Contains(string(sec), repoSecret) {
		t.Error("the agent row holds a secret in the clear")
	}
	if got, err := (coretest.Sealer{}).Open(passwordAD("D1"), pw); err != nil || string(got) != repoPassword {
		t.Errorf("sealed password opens to %q, %v", got, err)
	}
	if got, err := (coretest.Sealer{}).Open(secretAD("D1"), sec); err != nil || string(got) != repoSecret {
		t.Errorf("sealed secret opens to %q, %v", got, err)
	}
	for _, e := range r.journal.Entries() {
		if b, _ := json.Marshal(e); strings.Contains(string(b), repoPassword) || strings.Contains(string(b), repoSecret) {
			t.Errorf("journal entry holds a secret: %s", b)
		}
	}
}

func TestRepoExists(t *testing.T) {
	for name, cat := range map[string]core.CmdResult{"opened": {Stdout: []byte("{}")}, "another password": wrongPwd} {
		r := newAgentRig(t)
		r.run.answer = answers(map[string]core.CmdResult{"cat config": cat})
		_, err := r.apply("attach", attachInput(false))
		if errcode.From(err).Code != errcode.BackupsRepoExists {
			t.Errorf("%s: %v, want %s", name, err, errcode.BackupsRepoExists)
		}
		if slices.Contains(r.subcommands(), "init") || r.rows() != 0 {
			t.Errorf("%s: restic ran %v and %d rows were written", name, r.subcommands(), r.rows())
		}
	}
}

func TestReattach(t *testing.T) {
	r := newAgentRig(t)
	r.run.answer = answers(map[string]core.CmdResult{"cat config": {Stdout: []byte("{}")}})
	if _, err := r.apply("attach", attachInput(true)); err != nil {
		t.Fatal(err)
	}
	if got := r.subcommands(); !slices.Equal(got, []string{"cat config"}) || r.rows() != 1 {
		t.Errorf("re-attach ran %v and left %d rows; want cat config alone and 1 row", got, r.rows())
	}

	r = newAgentRig(t)
	r.run.answer = answers(map[string]core.CmdResult{"cat config": wrongPwd})
	if _, err := r.apply("attach", attachInput(true)); errcode.From(err).Code != errcode.BackupsWrongPassword {
		t.Errorf("re-attach with a wrong password: %v, want %s", err, errcode.BackupsWrongPassword)
	}
	if r.rows() != 0 {
		t.Errorf("a wrong password left %d rows", r.rows())
	}

	def, ok := r.engineAction("check")
	if !ok || !def.Spec.Internal || def.Spec.MinScope != core.ScopeAdmin {
		t.Fatalf("backups.repo.check: registered %v, spec %+v; want an internal read at admin", ok, def.Spec)
	}
	in := attachInput(true)
	check := CheckInput{Destination: in.Destination, Target: in.Target, Location: in.Location, Password: in.Password, Secrets: in.Secret}
	raw, _ := json.Marshal(check) //nolint:gosec // G117: the test marshals a check input to prove its redaction
	redacted := string(schema.Redact(def.InputType, raw))
	if strings.Contains(redacted, repoPassword) || strings.Contains(redacted, repoSecret) {
		t.Errorf("the check input's password and secrets are not secret fields: %s", redacted)
	}
	for _, c := range []struct {
		cat  core.CmdResult
		code errcode.Code
	}{
		{core.CmdResult{Stdout: []byte("{}")}, ""},
		{wrongPwd, errcode.BackupsWrongPassword},
		{noRepo, errcode.NotFound},
	} {
		r.run.calls = nil
		r.run.answer = answers(map[string]core.CmdResult{"cat config": c.cat})
		_, err := r.engine.ReadInternal(context.Background(), agentAdmin, def.Ref(), raw)
		if got := errcode.From(err).Code; c.code == "" && err != nil || c.code != "" && got != c.code {
			t.Errorf("check with %q: %v, want %q", c.cat.Stderr, err, c.code)
		}
		if got := r.subcommands(); !slices.Equal(got, []string{"cat config"}) {
			t.Errorf("check ran %v, want cat config", got)
		} else if a := strings.Join(r.run.calls[0].Args, " "); strings.Contains(a, repoPassword) || r.run.calls[0].Env["RESTIC_PASSWORD"] != repoPassword {
			t.Errorf("check args %q env %v: want the password only in the environment", a, r.run.calls[0].Env)
		}
		if r.rows() != 0 {
			t.Errorf("check wrote %d rows", r.rows())
		}
	}
}

func (r *agentRig) engineAction(name string) (core.ActionDef, bool) {
	for _, d := range Module().Manifest().Actions {
		if d.Spec.Name == ID+".repo."+name {
			return d, true
		}
	}
	return core.ActionDef{}, false
}

func TestRepoRevealAndForget(t *testing.T) {
	r := newAgentRig(t)
	r.run.answer = answers(map[string]core.CmdResult{"cat config": noRepo})
	if _, err := r.apply("attach", attachInput(false)); err != nil {
		t.Fatal(err)
	}
	def, _ := r.engineAction("reveal")
	if !def.Spec.Reveal || def.Spec.MinScope != core.ScopeAdmin || !def.Spec.StepUp {
		t.Errorf("backups.repo.reveal spec %+v: want a reveal at admin with StepUp", def.Spec)
	}
	raw, _ := json.Marshal(RepoInput{Destination: "D1"})
	out, err := r.engine.Reveal(context.Background(), agentAdmin, def.Ref(), raw)
	if err != nil {
		t.Fatal(err)
	}
	var kit controller.Kit
	if err := json.Unmarshal(out, &kit); err != nil {
		t.Fatal(err)
	}
	want := controller.KitOf(s3Target(), "s3:https://minio:9000/b/p/web-1", repoPassword, resticVersion())
	if kit != want {
		t.Errorf("kit %+v\nwant %+v", kit, want)
	}
	if kit.Password != repoPassword || strings.Contains(kit.RestoreCommand, repoPassword) ||
		kit.RestoreCommand != "RESTIC_PASSWORD=<password> restic -r s3:https://minio:9000/b/p/web-1 restore latest --target /restore" ||
		!strings.Contains(kit.AlsoNeeded, "AKIA1") {
		t.Errorf("kit %+v: want the restore command and the access key named", kit)
	}

	if err := r.db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `INSERT INTO backups_plans (slug, repo, sources_json, schedule, retention_json,
			timeout_s, created_at) VALUES ('nightly', 'D1', '[]', 'daily', '{}', 3600, '2026-12-06T12:00:00.000000000Z')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.apply("forget", RepoInput{Destination: "D1"}); errcode.From(err).Code != errcode.BackupsRepoInUse {
		t.Errorf("forget while a plan uses it: %v, want %s", err, errcode.BackupsRepoInUse)
	}
	if err := r.db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(context.Background(), `DELETE FROM backups_plans`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(RepoInput{Destination: "D1"})
	pv, err := r.engine.Plan(context.Background(), agentAdmin, core.ActionRef{Name: ID + ".repo.forget", Version: 1}, raw, core.PlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if pv.Confirmation != "web-1" {
		t.Errorf("forget asks for %q, want the host name web-1", pv.Confirmation)
	}
	if _, err := r.engine.Apply(context.Background(), agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: "wrong"}); err == nil {
		t.Error("forget applied with a wrong phrase")
	}
	if _, err := r.apply("forget", RepoInput{Destination: "D1"}); err != nil {
		t.Fatal(err)
	}
	if r.rows() != 0 {
		t.Errorf("after forget %d rows remain", r.rows())
	}
}
