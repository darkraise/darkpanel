package backups

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"golang.org/x/crypto/ssh"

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

// plan plans backups.repo.<name> as the rig's admin.
func (r *agentRig) plan(name string, in any) (core.PlanView, error) {
	r.t.Helper()
	pv, _, err := r.planCall(name, in)
	return pv, err
}

func (r *agentRig) planCall(name string, in any) (core.PlanView, *core.CallContext, error) {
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
	pv, err := r.engine.Plan(context.Background(), rigPrincipal(name), ref, raw, core.PlanOptions{Call: call})
	return pv, call, err
}

// rigPrincipal applies backups.repo.<name>: the controller's pusher for
// credentials, the rig's admin otherwise.
func rigPrincipal(name string) core.Principal {
	if name == "credentials" {
		return core.Principal{Actor: core.ActorBackupCredentials, Scope: core.ScopeAdmin}
	}
	return agentAdmin
}

func (r *agentRig) apply(name string, in any) (core.ChangeView, error) {
	r.t.Helper()
	pv, call, err := r.planCall(name, in)
	if err != nil {
		return core.ChangeView{}, err
	}
	cv, err := r.engine.Apply(context.Background(), rigPrincipal(name), pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation, Call: call})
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

// An IPv6 address on its way from the init's step to restic and ssh: in
// restic's URL form in the location, and bare for ssh.
func TestRepoAttachOverIPv6(t *testing.T) {
	const hostKey = " ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIO8MzM9e23qqwM54E+K0sz39amGfD79ZXZ0SBU3nf2wt"
	withRuntimeBase(t)
	withSSH(t, true)
	r := newAgentRig(t)
	r.run.answer = answers(map[string]core.CmdResult{"cat config": noRepo})
	in := attachInput(false)
	in.Target = controller.Target{Kind: controller.KindSFTP, Host: "2001:db8::1", Port: 2222, User: "bk", BasePath: "/srv/backups",
		KnownHosts: "[2001:db8::1]:2222" + hostKey}
	in.Location = in.Target.Location("web-1")
	if _, err := r.apply("attach", in); err != nil {
		t.Fatal(err)
	}
	if got := r.subcommands(); !slices.Equal(got, []string{"cat config", "init"}) {
		t.Errorf("restic ran %v, want cat config then init", got)
	}
	for _, c := range r.run.calls {
		if repo, _ := optionValue(c.Args, "--repo"); repo != "sftp://bk@[2001:db8::1]//srv/backups/web-1" {
			t.Errorf("--repo %q, want sftp://bk@[2001:db8::1]//srv/backups/web-1", repo)
		}
		if o, _ := optionValue(c.Args, "-o"); !strings.HasPrefix(o, "sftp.command=ssh -F /dev/null bk@2001:db8::1 -p 2222 ") {
			t.Errorf("-o %q, want ssh to bk@2001:db8::1 on port 2222", o)
		}
	}

	// ssh would look for the short form and not find this line.
	in.Destination, in.Target.Host, in.Target.KnownHosts = "D2", "2001:DB8:0:0::1", "[2001:DB8:0:0::1]:2222"+hostKey
	in.Location = in.Target.Location("web-1")
	if _, err := r.apply("attach", in); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("a long form of the address: %v, want %s", err, errcode.InvalidInput)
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
	snaps := `[{"id":"` + snapshotA + `","time":"2026-12-01T00:00:00Z","tags":["darkpanel","plan:old","kind:files"]}]`
	r.run.answer = answers(map[string]core.CmdResult{"cat config": {Stdout: []byte("{}")}, "snapshots": {Stdout: []byte(snaps)},
		"stats": {Stdout: []byte(`{"total_size":4096}`)}})
	if _, err := r.apply("attach", attachInput(true)); err != nil {
		t.Fatal(err)
	}
	if got := r.subcommands(); !slices.Equal(got, []string{"cat config", "snapshots", "stats"}) || r.rows() != 1 {
		t.Errorf("re-attach ran %v and left %d rows; want a check, what it holds, and 1 row", got, r.rows())
	}
	var size int64
	var count int
	if err := r.db.Read().QueryRow(`SELECT size_bytes, snapshot_count FROM backups_repos`).Scan(&size, &count); err != nil || size != 4096 || count != 1 {
		t.Errorf("a re-attached repository holds %d bytes and %d snapshots (%v), want 4096 and 1", size, count, err)
	}

	// A repository that opens is attached even when it cannot be measured.
	r = newAgentRig(t)
	r.run.answer = answers(map[string]core.CmdResult{"cat config": {Stdout: []byte("{}")}, "stats": {ExitCode: 1, Stderr: []byte("Fatal: no")}})
	if _, err := r.apply("attach", attachInput(true)); err != nil || r.rows() != 1 {
		t.Errorf("re-attach without a size: %v and %d rows, want it attached", err, r.rows())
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

// Why a destination takes no repository, only restic knows. An admin who sets
// one up reads it, without the secrets and settings that restic repeats.
func TestRepoAtADestinationThatRefuses(t *testing.T) {
	refused := core.CmdResult{ExitCode: 1, Stderr: []byte("Fatal: unable to open config file: Stat: AKIA1 at https://minio:9000/b/p does not take " + repoSecret)}
	const says = "Stat: [redacted] at [redacted] does not take [redacted]"
	check := func(what string, err error) {
		t.Helper()
		if e := errcode.From(err); e.Code != errcode.BackupsResticFailed || e.Code.Status() >= 500 || !strings.Contains(e.Detail, says) {
			t.Errorf("%s: %v; want %s with %q", what, err, errcode.BackupsResticFailed, says)
		}
	}
	for what, c := range map[string]struct {
		existing bool
		restic   map[string]core.CmdResult
	}{
		"look for a repository": {false, map[string]core.CmdResult{"cat config": refused}},
		"make a repository":     {false, map[string]core.CmdResult{"cat config": noRepo, "init": refused}},
		"use a repository":      {true, map[string]core.CmdResult{"cat config": refused}},
	} {
		r := newAgentRig(t)
		r.run.answer = answers(c.restic)
		_, err := r.apply("attach", attachInput(c.existing))
		check(what, err)
		if r.rows() != 0 {
			t.Errorf("%s: %d rows are left", what, r.rows())
		}
	}
	r := newAgentRig(t)
	r.run.answer = answers(map[string]core.CmdResult{"cat config": refused})
	in := attachInput(true)
	raw, _ := json.Marshal(CheckInput{Destination: in.Destination, Target: in.Target, Location: in.Location, Password: in.Password, Secrets: in.Secret}) //nolint:gosec // G117: made up
	_, err := r.engine.ReadInternal(context.Background(), agentAdmin, core.ActionRef{Name: ID + ".repo.check", Version: 1}, raw)
	check("check a password", err)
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
	var kit controller.RevealedKit
	if err := json.Unmarshal(out, &kit); err != nil {
		t.Fatal(err)
	}
	want := controller.RevealedKit{Kit: controller.KitOf(s3Target(), "s3:https://minio:9000/b/p/web-1", repoPassword, resticVersion()), Target: s3Target()}
	if kit != want {
		t.Errorf("kit %+v\nwant %+v", kit, want)
	}
	if kit.Password != repoPassword || strings.Contains(kit.RestoreCommand, repoPassword) ||
		kit.RestoreCommand != "RESTIC_PASSWORD='<password>' restic -r s3:https://minio:9000/b/p/web-1 restore latest --tag run,kind:files --target /restore" ||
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
	// The host cannot tell whether its copy of the password is the last one.
	if diff := fmt.Sprint(pv.Diff); !strings.Contains(diff, "save the recovery kit first") {
		t.Errorf("the forget's plan %s does not say when the recovery kit is needed", diff)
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

func TestRepoCredentialsForwardOnly(t *testing.T) {
	r := newAgentRig(t)
	def, ok := r.engineAction("credentials")
	if !ok {
		t.Fatal("backups.repo.credentials is not registered")
	}
	if s := def.Spec; s.Class != core.ClassCompensable || !s.ForwardOnly || !s.Converges || s.Side != core.SideAgent ||
		s.MinScope != core.ScopeAdmin || !slices.Equal(s.LockKeys, []string{LockKey}) || s.LongRunning || def.Handler.Inverse != nil {
		t.Fatalf("spec %+v, inverse %v: want an agent compensable, ForwardOnly, Converges action at admin, lock backups, no undo",
			s, def.Handler.Inverse != nil)
	}
	r.run.answer = answers(map[string]core.CmdResult{"cat config": noRepo})
	if _, err := r.apply("attach", attachInput(false)); err != nil {
		t.Fatal(err)
	}
	const newSecret = "NEW-s3cret-key"
	target := s3Target()
	target.AccessKeyID = "AKIA2"
	in := CredentialsInput{Destination: "D1", Target: target, CredentialsVersion: 2, Secret: newSecret}
	raw, err := json.Marshal(CredentialsInput{Destination: "D1", Target: target, CredentialsVersion: 99, Secret: "forged"}) //nolint:gosec // G117: a test input
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.engine.Plan(context.Background(), agentAdmin, core.ActionRef{Name: ID + ".repo.credentials", Version: 1}, raw,
		core.PlanOptions{}); errcode.From(err).Code != errcode.Forbidden {
		t.Errorf("a push by an admin: %v, want %s", err, errcode.Forbidden)
	}
	if row, _ := loadRepo(context.Background(), r.db.Read(), "D1"); row.CredentialsVersion != 1 {
		t.Errorf("a refused push left version %d, want 1", row.CredentialsVersion)
	}
	var ids []string
	for i := range 2 {
		cv, err := r.apply("credentials", in)
		if err != nil {
			t.Fatalf("apply %d: %v", i+1, err)
		}
		ids = append(ids, cv.ID)
		row, err := loadRepo(context.Background(), r.db.Read(), "D1")
		if err != nil {
			t.Fatal(err)
		}
		pw, sec, err := opened(core.Env{Sealer: coretest.Sealer{}}, row)
		if err != nil {
			t.Fatal(err)
		}
		if row.CredentialsVersion != 2 || sec != newSecret || pw != repoPassword || row.Target.AccessKeyID != "AKIA2" ||
			row.Location != attachInput(false).Location {
			t.Errorf("apply %d: version %d, secret %q, password %q, key id %q, location %s; want version 2, the new secret and key id, the same password and location",
				i+1, row.CredentialsVersion, sec, pw, row.Target.AccessKeyID, row.Location)
		}
	}
	if pv, err := r.plan("credentials", in); err != nil || len(pv.Diff) != 0 {
		t.Errorf("plan once applied: diff %+v, %v; want an empty diff", pv.Diff, err)
	}
	if _, err := r.engine.Undo(context.Background(), agentAdmin, ids[0], nil); err == nil {
		t.Error("undo of backups.repo.credentials succeeded; it offers none")
	}
	stale := in
	stale.CredentialsVersion = 1
	if _, err := r.apply("credentials", stale); errcode.From(err).Code != errcode.PlanStateChanged {
		t.Errorf("an older version: %v, want %s", err, errcode.PlanStateChanged)
	}
	moved := in
	moved.CredentialsVersion = 3
	moved.Target.Bucket = "other"
	if _, err := r.apply("credentials", moved); err == nil {
		t.Error("credentials for a moved location were accepted")
	}
	if row, _ := loadRepo(context.Background(), r.db.Read(), "D1"); row.CredentialsVersion != 2 {
		t.Errorf("refused pushes left version %d, want 2", row.CredentialsVersion)
	}
	for _, e := range r.journal.Entries() {
		if b, _ := json.Marshal(e); strings.Contains(string(b), newSecret) {
			t.Errorf("journal entry holds the secret: %s", b)
		}
	}
}

func TestRepoListScopes(t *testing.T) {
	r := newAgentRig(t)
	r.run.answer = answers(map[string]core.CmdResult{"cat config": noRepo})
	if _, err := r.apply("attach", attachInput(false)); err != nil {
		t.Fatal(err)
	}
	ref := core.ActionRef{Name: ID + ".repo.list", Version: 1}
	if def, ok := r.engineAction("list"); !ok || def.Spec.MinScope != core.ScopeRead {
		t.Fatalf("backups.repo.list registered %v: want a read at read scope", ok)
	}
	on := func(s core.Scope) core.Principal {
		return core.Principal{Actor: "user:u2", UserID: "u2", Source: "test", Access: core.Access{Hosts: map[string]core.Scope{"h1": s}}}
	}
	location := attachInput(false).Location
	for _, c := range []struct {
		name     string
		p        core.Principal
		location string
	}{
		{"admin", agentAdmin, location},
		{"host admin", on(core.ScopeAdmin), location},
		{"operator", on(core.ScopeOperate), ""},
		{"viewer", on(core.ScopeRead), ""},
	} {
		out, err := r.engine.Read(context.Background(), c.p, ref, json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var list RepoList
		if err := json.Unmarshal(out, &list); err != nil {
			t.Fatal(err)
		}
		if len(list.Repos) != 1 {
			t.Fatalf("%s: %s, want one repository", c.name, out)
		}
		got := list.Repos[0]
		if got.Location != c.location || got.DestinationName != "offsite" || got.Kind != controller.KindS3 ||
			got.CredentialsVersion != 1 || got.Destination != "D1" {
			t.Errorf("%s: %+v; want location %q, the destination's name and kind, credentials version 1", c.name, got, c.location)
		}
		if c.location == "" && strings.Contains(string(out), "minio") {
			t.Errorf("%s: the answer names the destination's endpoint: %s", c.name, out)
		}
	}
}

// An SFTP destination's user is part of the location, and the old account may
// be gone from the server by the time somebody needs the recovery kit.
func TestCredentialsMoveTheUser(t *testing.T) {
	withRuntimeBase(t)
	withSSH(t, true)
	r := newAgentRig(t)
	r.run.answer = answers(map[string]core.CmdResult{"cat config": noRepo})
	in := attachInput(false)
	in.Target = controller.Target{Kind: controller.KindSFTP, Host: "box.example", Port: 23, User: "old", BasePath: "/srv/backups",
		KnownHosts: "[box.example]:23 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIO8MzM9e23qqwM54E+K0sz39amGfD79ZXZ0SBU3nf2wt"}
	in.Location = in.Target.Location("web-1")
	if _, err := r.apply("attach", in); err != nil {
		t.Fatal(err)
	}
	target := in.Target
	target.User = "new"
	if _, err := r.apply("credentials", CredentialsInput{Destination: "D1", Target: target, CredentialsVersion: 2, Secret: "k2"}); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(RepoInput{Destination: "D1"})
	out, err := r.engine.Reveal(context.Background(), agentAdmin, core.ActionRef{Name: ID + ".repo.reveal", Version: 1}, raw)
	if err != nil {
		t.Fatal(err)
	}
	var kit controller.Kit
	if err := json.Unmarshal(out, &kit); err != nil {
		t.Fatal(err)
	}
	const location = "sftp:new@box.example:/srv/backups/web-1"
	if kit != controller.KitOf(target, location, repoPassword, resticVersion()) {
		t.Errorf("the kit after the user changed is %+v, want one of %s", kit, location)
	}
	if out, err = r.engine.Read(context.Background(), agentAdmin, core.ActionRef{Name: ID + ".repo.list", Version: 1}, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	var list RepoList
	if err := json.Unmarshal(out, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Repos) != 1 || list.Repos[0].Location != location {
		t.Errorf("backups.repo.list %s, want the location %s", out, location)
	}
	if pv, err := r.plan("forget", RepoInput{Destination: "D1"}); err != nil || pv.Confirmation != "web-1" {
		t.Errorf("forget asks for %q (%v), want the host name web-1 still", pv.Confirmation, err)
	}
}

// The list names what attached each repository and what this host gave up. A
// repository that is only missing, as from an older image of the disk, is not
// among those, and one attached again is another attachment.
func TestRepoListNamesAttachments(t *testing.T) {
	r := newAgentRig(t)
	r.run.answer = answers(map[string]core.CmdResult{"cat config": noRepo})
	want := func(label, attached string, forgotten ...string) {
		t.Helper()
		out, err := r.engine.Read(context.Background(), agentAdmin, core.ActionRef{Name: ID + ".repo.list", Version: 1}, json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		var list RepoList
		if err := json.Unmarshal(out, &list); err != nil {
			t.Fatal(err)
		}
		var got string
		for _, e := range list.Repos {
			got += e.Attachment
		}
		slices.Sort(list.Forgotten)
		slices.Sort(forgotten)
		if got != attached || !slices.Equal(list.Forgotten, forgotten) {
			t.Errorf("%s: attached %q and forgotten %q, want %q and %q", label, got, list.Forgotten, attached, forgotten)
		}
	}
	attach := func() string {
		t.Helper()
		cv, err := r.apply("attach", attachInput(false))
		if err != nil {
			t.Fatal(err)
		}
		return cv.ID
	}
	first := attach()
	want("attached", first)
	if _, err := r.apply("forget", RepoInput{Destination: "D1"}); err != nil {
		t.Fatal(err)
	}
	want("forgotten", "", first)
	second := attach()
	want("attached again", second, first)
	cv, err := r.engine.Undo(context.Background(), agentAdmin, second,
		&core.CallContext{ParentChangeID: "init-2", ParentAction: ID + ".repo.init", StepID: "attach"})
	for deadline := time.Now().Add(10 * time.Second); err == nil && cv.State == core.StateUndoing && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
		cv, err = r.engine.Change(context.Background(), second)
	}
	if err != nil || cv.State != core.StateReverted {
		t.Fatalf("undo of the second setup: %v, state %s", err, cv.State)
	}
	want("the setup undone", "", first, second)

	attach()
	if err := r.db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`DELETE FROM backups_repos`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want("missing without a forget", "", first, second)
}

// Repositories attached before attachments were kept each get one of their
// own, so a forget of theirs can be told.
func TestAttachmentsMigrate(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	db, err := store.Open(ctx, filepath.Join(dir, "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	coreSet, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	all, before := Module().Manifest().Migrations[core.SideAgent], fstest.MapFS{}
	files, err := fs.Glob(all, "000[123]_*.sql")
	if err != nil || len(files) != 3 {
		t.Fatalf("the migrations from before: %v, %v", files, err)
	}
	for _, name := range files {
		data, err := fs.ReadFile(all, name)
		if err != nil {
			t.Fatal(err)
		}
		before[name] = &fstest.MapFile{Data: data}
	}
	migrate := func(version string, set fs.FS) {
		t.Helper()
		res, err := store.Migrate(ctx, db, store.MigrateOptions{Side: store.SideAgent, BinaryVersion: version,
			BackupRoot: filepath.Join(dir, "backups"), Keep: 5, Now: agentT0}, coreSet, []store.MigrationSet{{Module: ID, FS: set}})
		if err != nil || len(res.Failed) > 0 {
			t.Fatalf("migrate to %s: %v, %+v", version, err, res.Failed)
		}
	}
	migrate("before", before)
	if _, err := db.Writer().Exec(`INSERT INTO backups_repos (destination_id, destination_name, location, target_json, credentials_version,
		password_ct, secret_ct, created_at) VALUES ('D1', 'a', 'l', '{}', 1, x'00', x'00', ''), ('D2', 'b', 'l', '{}', 1, x'00', x'00', '')`); err != nil {
		t.Fatal(err)
	}
	migrate("after", all)
	var distinct int
	if err := db.Read().QueryRow(`SELECT count(DISTINCT attachment) FROM backups_repos WHERE length(attachment) >= 26`).Scan(&distinct); err != nil || distinct != 2 {
		t.Errorf("%d attachments after the migration, %v; want one for each repository", distinct, err)
	}
}

func TestCredentialsKeepLocation(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	old := controller.Target{Kind: controller.KindSFTP, Host: "sftp.example", Port: 22, User: "backup", BasePath: "/srv/b",
		KnownHosts: "sftp.example " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))}
	r := repoRow{Destination: "D1", Target: old, Location: old.Location("web-1"), CredentialsVersion: 1}
	user := old
	user.User = "restic"
	if _, err := credentialsFor(core.Env{Sealer: coretest.Sealer{}}, r, CredentialsInput{Destination: "D1", Target: user,
		CredentialsVersion: 2, Secret: "k"}); err != nil {
		t.Errorf("a new sftp user: %v, want accepted", err)
	}
	moved := old
	moved.BasePath = "/srv/other"
	if _, err := credentialsFor(core.Env{Sealer: coretest.Sealer{}}, r, CredentialsInput{Destination: "D1", Target: moved,
		CredentialsVersion: 2, Secret: "k"}); errcode.From(err).Code != errcode.PlanStateChanged {
		t.Errorf("a new sftp base path: %v, want %s", err, errcode.PlanStateChanged)
	}
}

// A setup ends soon with what restic said when the destination cannot be opened.
func TestRepoAttachEndsWhatRetryingCannotCure(t *testing.T) {
	old := openTimeout
	openTimeout = 10 * time.Millisecond
	t.Cleanup(func() { openTimeout = old })
	const again = "Stat(<config/>) returned error, retrying after 1.111165796s: "
	for _, c := range []struct{ name, stderr, code, reason string }{
		{"an unknown certificate", again + `Head "https://minio:9000/b/p/web-1/config": tls: failed to verify certificate: x509: certificate signed by unknown authority` + "\n",
			string(errcode.BackupsResticFailed), "tls: failed to verify certificate: x509: certificate signed by unknown authority"},
		{"a missing bucket", again + "The specified bucket does not exist\n", string(errcode.BackupsResticFailed), "The specified bucket does not exist"},
		{"no answer", "", string(errcode.BackupsResticFailed), "no answer within"},
	} {
		env := core.Env{Exec: &stuckRunner{stderr: c.stderr}, Tools: fakeTools{}, Call: core.CallContext{ParentAction: ID + ".repo.init"}}
		_, err := repoAttach{}.Apply(context.Background(), env, attachInput(false))
		if e := errcode.From(err); string(e.Code) != c.code || !strings.HasPrefix(e.Detail, "restic could not open the destination: ") ||
			!strings.Contains(e.Detail, c.reason) || strings.Contains(e.Detail, "retrying") || strings.Contains(e.Detail, "minio") {
			t.Errorf("%s: %v, want %s with %q", c.name, err, c.code, c.reason)
		}
	}
}
