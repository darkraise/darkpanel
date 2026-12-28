package stacks

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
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
	"github.com/darkraise/darkpanel/internal/modules/docker"
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine/enginetest"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var (
	rigT0     = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	rigAdmin  = core.Principal{Actor: "user:u1", UserID: "u1", Scope: core.ScopeAdmin, Source: "test"}
	refCreate = core.ActionRef{Name: "stacks.stack.create", Version: 1}
	refEdit   = core.ActionRef{Name: "stacks.stack.edit", Version: 1}
	refList   = core.ActionRef{Name: "stacks.stack.list", Version: 1}
)

// fakeDocker answers the daemon's version and the objects that carry a
// Compose project's label: counts of nameless ones, and the named
// containers, volumes and networks a delete works on.
type fakeDocker struct {
	versionErr                    error
	containers, volumes, networks map[string]int
	askedMu                       sync.Mutex
	asked                         []string
	conts                         []dockerapi.ContainerSummary
	vols                          []dockerapi.Volume
	nets                          []dockerapi.Network
	// ignoreFilter answers every object, whatever label the call asks for.
	ignoreFilter bool
	// calls are the stops and removals, as "<verb> <kind> <id>".
	calls []string
	// failRemove is the id of a container or network the daemon refuses to
	// remove.
	failRemove string
	// listErr, when set, is how every container list fails.
	listErr error
	// w, when set, is the deploy tests' world, whose containers the
	// daemon lists and inspects.
	w *world
	registryauthtest.Registries
}

func (d *fakeDocker) Version(context.Context) (dockerapi.VersionInfo, error) {
	return dockerapi.VersionInfo{Version: "28.0.0", APIVersion: "1.49"}, d.versionErr
}

func (d *fakeDocker) labelled(kind string, counts map[string]int, f dockerapi.Filters) int {
	d.askedMu.Lock()
	d.asked = append(d.asked, kind+" "+strings.Join(f["label"], ","))
	d.askedMu.Unlock()
	n := 0
	for _, l := range f["label"] {
		n += counts[strings.TrimPrefix(l, projectLabel+"=")]
	}
	return n
}

// matches reports whether labels carry every label f asks for.
func (d *fakeDocker) matches(labels map[string]string, f dockerapi.Filters) bool {
	if d.ignoreFilter {
		return true
	}
	for _, l := range f["label"] {
		k, v, valued := strings.Cut(l, "=")
		if got, ok := labels[k]; !ok || valued && got != v {
			return false
		}
	}
	return true
}

func (d *fakeDocker) ListContainers(_ context.Context, o dockerapi.ListContainersOptions) ([]dockerapi.ContainerSummary, error) {
	if !o.All {
		return nil, errors.New("fakeDocker: stopped containers were left out")
	}
	if d.listErr != nil {
		return nil, d.listErr
	}
	out := make([]dockerapi.ContainerSummary, d.labelled("containers", d.containers, o.Filters))
	for _, c := range d.conts {
		if d.matches(c.Labels, o.Filters) {
			out = append(out, c)
		}
	}
	more, err := d.worldContainers(o)
	return append(out, more...), err
}

func (d *fakeDocker) ListVolumes(_ context.Context, f dockerapi.Filters) ([]dockerapi.Volume, error) {
	out := make([]dockerapi.Volume, d.labelled("volumes", d.volumes, f))
	for _, v := range d.vols {
		if d.matches(v.Labels, f) {
			out = append(out, v)
		}
	}
	return out, nil
}

func (d *fakeDocker) ListNetworks(_ context.Context, f dockerapi.Filters) ([]dockerapi.Network, error) {
	out := make([]dockerapi.Network, d.labelled("networks", d.networks, f))
	for _, n := range d.nets {
		if d.matches(n.Labels, f) {
			out = append(out, n)
		}
	}
	return out, nil
}

func (d *fakeDocker) StopContainer(_ context.Context, id string, _ time.Duration) (bool, error) {
	d.calls = append(d.calls, "stop container "+id)
	return true, nil
}

func (d *fakeDocker) RemoveContainer(_ context.Context, id string, o dockerapi.RemoveContainerOptions) error {
	if o.Volumes {
		return errors.New("fakeDocker: a container's anonymous volumes were asked to go")
	}
	if id == d.failRemove {
		return errors.New("fakeDocker: container " + id + " is stuck")
	}
	d.calls = append(d.calls, "remove container "+id)
	d.conts = slices.DeleteFunc(d.conts, func(c dockerapi.ContainerSummary) bool { return c.ID == id })
	if d.w != nil {
		d.w.mu.Lock()
		defer d.w.mu.Unlock()
		delete(d.w.containers, id)
	}
	return nil
}

func (d *fakeDocker) RemoveVolume(_ context.Context, name string, force bool) error {
	if force {
		return errors.New("fakeDocker: a volume was removed by force")
	}
	if slices.ContainsFunc(d.conts, func(c dockerapi.ContainerSummary) bool { return c.Labels["uses"] == name }) {
		return errors.New("fakeDocker: volume " + name + " is in use")
	}
	d.calls = append(d.calls, "remove volume "+name)
	d.vols = slices.DeleteFunc(d.vols, func(v dockerapi.Volume) bool { return v.Name == name })
	return nil
}

func (d *fakeDocker) RemoveNetwork(_ context.Context, id string) error {
	if id == d.failRemove {
		return errors.New("fakeDocker: network " + id + " has active endpoints")
	}
	d.calls = append(d.calls, "remove network "+id)
	d.nets = slices.DeleteFunc(d.nets, func(n dockerapi.Network) bool { return n.ID == id })
	return nil
}

// fakeRunner records every command; an apt-get install puts git on the
// rig's host unless aptExit says it fails, a compose config answers config,
// or a project without services, and exits configExit, a compose down exits
// downExit after calling down, and gitRun answers a git call.
type fakeRunner struct {
	mu         sync.Mutex
	calls      []core.Cmd
	aptExit    int
	git        *bool
	config     string
	configExit int
	down       func()
	downExit   int
	gitRun     func(ctx context.Context, cmd core.Cmd) (core.CmdResult, error)
	// realGit runs what git lists of a checkout with the machine's git, and
	// gitErr, when set, is how it fails. Without either, git finds nothing that
	// containers wrote.
	realGit bool
	gitErr  error
}

func (f *fakeRunner) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, cmd)
	if cmd.Path == platform.GitPath && f.gitRun != nil {
		return f.gitRun(ctx, cmd)
	}
	if cmd.Path == platform.GitPath && f.realGit {
		var out bytes.Buffer
		err := runGit(ctx, cmd, &out)
		return core.CmdResult{Stdout: out.Bytes()}, err
	}
	if slices.Contains(cmd.Args, "install") {
		if f.aptExit != 0 {
			return core.CmdResult{ExitCode: f.aptExit, Stderr: []byte("Reading package lists...\nE: Unable to locate package git\n")}, nil
		}
		*f.git = true
	}
	if n := len(cmd.Args); n > 2 && slices.Equal(cmd.Args[n-3:], []string{"config", "--format", "json"}) {
		return core.CmdResult{ExitCode: f.configExit, Stdout: []byte(cmp.Or(f.config, `{"name":"shop","services":{}}`))}, nil
	}
	if len(cmd.Args) > 0 && cmd.Args[len(cmd.Args)-1] == "down" {
		if f.down != nil {
			f.down()
		}
		return core.CmdResult{ExitCode: f.downExit, Stderr: []byte("compose says DB_URL=postgres://u:p@db/shop")}, nil
	}
	return core.CmdResult{}, nil
}

func (f *fakeRunner) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("fakeRunner: Stream")
}

func (f *fakeRunner) Pipe(ctx context.Context, cmd core.Cmd, _ io.Reader, out io.Writer) error {
	switch {
	case cmd.Path != platform.GitPath || cmd.Args[2] != "ls-files" && cmd.Args[2] != "diff-index":
		return errors.New("fakeRunner: Pipe")
	case f.gitErr == nil && f.realGit:
		return runGit(ctx, cmd, out)
	}
	return f.gitErr
}

func (f *fakeRunner) vectors() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = c.Path + " " + strings.Join(c.Args, " ")
	}
	return out
}

// rig is an agent database and engine over the stacks module, with the
// module's tree in a temporary directory, the real file writer and a fake
// daemon and runner.
type rig struct {
	t      *testing.T
	db     *store.DB
	docker *fakeDocker
	run    *fakeRunner
	git    bool
	// noCompose takes the Compose plugin off the rig's host.
	noCompose bool
	// foreignCompose makes the plugin another user's.
	foreignCompose bool
	signIns        registryauthtest.Dir
	m              module
	treeDir        string
	journal        *coretest.MemJournal
	reg            *core.Registry
	env            core.Env
	engine         *lifecycle.Engine
}

func newRig(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	r := &rig{t: t, git: true, treeDir: filepath.Join(t.TempDir(), "stacks"), journal: &coretest.MemJournal{},
		docker: &fakeDocker{containers: map[string]int{}, volumes: map[string]int{}, networks: map[string]int{}}}
	r.run = &fakeRunner{git: &r.git}
	var err error
	if r.db, err = store.Open(ctx, filepath.Join(t.TempDir(), "agent.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.db.Close() })
	r.m = module{d: deps{docker: r.docker, treeDir: r.treeDir, runtime: t.TempDir(), gitInstalled: func() (bool, error) { return r.git, nil }, keyPair: keyPair,
		lstat: r.signIns.Lstat(func(path string) (fs.FileInfo, error) {
			switch {
			case r.noCompose:
				return nil, fs.ErrNotExist
			case r.foreignCompose && path == engine.ComposePlugin:
				return enginetest.File{Perm: 0o755, UID: 1000}, nil
			case path == sshPath:
				return enginetest.File{Perm: 0o755}, nil
			}
			return enginetest.Lstat(path)
		}), readFile: r.signIns.ReadFile(enginetest.ReadFile),
		logTail: func(context.Context, string, int) ([]byte, error) { return []byte("what the container wrote\n"), nil }}}
	set, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(ctx, r.db, store.MigrateOptions{
		Side: store.SideAgent, BinaryVersion: "test", BackupRoot: filepath.Join(t.TempDir(), "backups"), Keep: 5, Now: rigT0,
	}, set, []store.MigrationSet{
		{Module: ID, FS: r.m.Manifest().Migrations[core.SideAgent]},
		// The agent runs every module's migrations; a delete reads the backups
		// module's run records and clears what the docker module keeps of the
		// stack's project.
		{Module: backups.ID, FS: backups.Module().Manifest().Migrations[core.SideAgent]},
		{Module: docker.ID, FS: docker.Module().Manifest().Migrations[core.SideAgent]},
	}); err != nil {
		t.Fatal(err)
	}
	writer := platform.NewFiles(platform.FilesConfig{
		Owned: map[string][]core.OwnedPath{ID: {{Path: r.treeDir, Kind: core.OwnedTree, Keep: true}}}, TestMode: true,
	})
	r.env = core.Env{HostID: "h1", DB: r.db, Exec: r.run, Files: r.signIns.Files(writer), Sealer: coretest.Sealer{}, Principal: rigAdmin,
		Clock: coretest.NewFakeClock(rigT0), Log: slog.New(slog.DiscardHandler)}
	if r.reg, err = core.NewRegistry(r.m); err != nil {
		t.Fatal(err)
	}
	if r.engine, err = lifecycle.New(lifecycle.Config{
		Side: core.SideAgent, Validator: schema.NewValidator(), Journal: r.journal, Redact: schema.Redact, Base: r.env, Registry: r.reg,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.engine.Close)
	return r
}

func (r *rig) exec(query string, args ...any) {
	r.t.Helper()
	if err := r.db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(query, args...)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
}

// discovered records Compose project name in dir, as the docker module does
// when it sees a container of it.
func (r *rig) discovered(name, dir string) {
	r.t.Helper()
	r.exec(`INSERT OR IGNORE INTO docker_projects (name, directory, files_json, env_files_json, first_seen)
		VALUES (?, ?, ?, '[]', '2026-12-08T12:00:00.000000000Z')`, name, dir, `["`+dir+`/compose.yaml"]`)
}

func (r *rig) plan(ref core.ActionRef, in any) (core.PlanView, error) {
	r.t.Helper()
	raw, ok := in.(json.RawMessage)
	if !ok {
		var err error
		if raw, err = json.Marshal(in); err != nil {
			r.t.Fatal(err)
		}
	}
	return r.engine.Plan(context.Background(), rigAdmin, ref, raw, core.PlanOptions{})
}

// apply plans and applies in and returns the change once it settled.
func (r *rig) apply(ref core.ActionRef, in any) core.ChangeView {
	r.t.Helper()
	pv, err := r.plan(ref, in)
	if err != nil {
		r.t.Fatalf("plan: %v", err)
	}
	v, err := r.engine.Apply(context.Background(), rigAdmin, pv.PlanID, core.ApplyOptions{})
	if err != nil {
		r.t.Fatalf("apply: %v", err)
	}
	return r.settled(v.ID, core.StateApplying)
}

// done is apply for a change that must complete.
func (r *rig) done(ref core.ActionRef, in any) core.ChangeView {
	r.t.Helper()
	v := r.apply(ref, in)
	if v.State != core.StateCompleted {
		r.t.Fatalf("%s ended %s: %+v", ref.Name, v.State, v.Error)
	}
	return v
}

// settled waits until change id left state.
func (r *rig) settled(id, state string) core.ChangeView {
	r.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		v, err := r.engine.Change(context.Background(), id)
		if err != nil {
			r.t.Fatal(err)
		}
		if v.State != state {
			return v
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("change %s is still %s", id, state)
		}
	}
}

// undo undoes change id and returns it once the undo ended.
func (r *rig) undo(id string) core.ChangeView {
	r.t.Helper()
	if _, err := r.engine.Undo(context.Background(), rigAdmin, id, nil); err != nil {
		r.t.Fatalf("undo: %v", err)
	}
	return r.settled(id, core.StateUndoing)
}

func (r *rig) row(name string) *row {
	r.t.Helper()
	got, err := loadRow(context.Background(), r.db.Read(), name)
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

func (r *rig) list() []StackRow {
	r.t.Helper()
	raw, err := r.engine.Read(context.Background(), rigAdmin, refList, json.RawMessage(`{}`))
	if err != nil {
		r.t.Fatal(err)
	}
	var out StackList
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatal(err)
	}
	return out.Stacks
}

// mode is the permission bits of a path in the tree, and whether it is a
// directory; ok is false when it is missing.
func (r *rig) mode(rel string) (perm os.FileMode, dir, ok bool) {
	r.t.Helper()
	info, err := os.Lstat(filepath.Join(r.treeDir, rel))
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, false
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return info.Mode().Perm(), info.IsDir(), true
}

func says(diff []core.DiffLine, text string) bool {
	return slices.ContainsFunc(diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, text) })
}

var (
	shopHTTPS = CreateInput{Name: "shop", URL: "https://git.example.com/a/shop.git"}
	shopSSH   = CreateInput{Name: "shop", URL: "git@git.example.com:a/shop.git", Auth: AuthKey}
)

func TestCreateLayout(t *testing.T) {
	ctx := context.Background()
	t.Run("deploy key", func(t *testing.T) {
		r := newRig(t)
		pv, err := r.plan(refCreate, shopSSH)
		if err != nil {
			t.Fatal(err)
		}
		if says(pv.Diff, "Installs git") {
			t.Errorf("the plan installs git on a host that has it: %+v", pv.Diff)
		}
		if !says(pv.Diff, "ed25519 deploy key") || !says(pv.Diff, "nothing is cloned") {
			t.Errorf("the plan %+v names no deploy key, or does not say that nothing is cloned", pv.Diff)
		}
		done := r.done(refCreate, shopSSH)
		for rel, want := range map[string]os.FileMode{"shop/repo": 0o755, "shop/data": 0o755} {
			if perm, dir, ok := r.mode(rel); !ok || !dir || perm != want {
				t.Errorf("%s: mode %o, directory %v, present %v; want a directory of mode %o", rel, perm, dir, ok, want)
			}
		}
		if perm, dir, ok := r.mode("shop/.env"); !ok || dir || perm != 0o600 {
			t.Errorf("shop/.env: mode %o, directory %v, present %v; want a file of mode 600", perm, dir, ok)
		}
		env, err := os.ReadFile(filepath.Join(r.treeDir, "shop", ".env")) //nolint:gosec // G304: the test's temporary tree
		if want := "DARKPANEL_STACK_DATA='" + r.treeDir + "/shop/data'\n"; err != nil || string(env) != want {
			t.Errorf(".env = %q (%v), want %q", env, err, want)
		}
		if entries, err := os.ReadDir(filepath.Join(r.treeDir, "shop", "repo")); err != nil || len(entries) != 0 {
			t.Errorf("repo holds %d entries (%v), want none: create clones nothing", len(entries), err)
		}
		if got := r.run.vectors(); len(got) != 0 {
			t.Errorf("create ran %q, want no command on a host with git", got)
		}
		var out CreateOutput
		if err := json.Unmarshal(done.Output, &out); err != nil || !strings.HasPrefix(out.PublicKey, "ssh-ed25519 AAAA") ||
			!strings.HasSuffix(out.PublicKey, " darkpanel-stack-shop") {
			t.Fatalf("output %s (%v), want the deploy key's public half", done.Output, err)
		}
		var ct []byte
		if err := r.db.Read().QueryRowContext(ctx, "SELECT key_ct FROM stacks_stacks WHERE name = 'shop'").Scan(&ct); err != nil {
			t.Fatal(err)
		}
		private, err := coretest.Sealer{}.Open(keyAD("shop"), ct)
		if err != nil || !strings.Contains(string(private), "OPENSSH PRIVATE KEY") {
			t.Errorf("the sealed key opens to %q (%v), want an OpenSSH private key", private, err)
		}
		if _, err := (coretest.Sealer{}).Open(keyAD("other"), ct); err == nil {
			t.Error("the key opens under another stack's name")
		}
		body := strings.Split(strings.TrimSpace(string(private)), "\n")
		for _, e := range r.journal.Entries() {
			if b, _ := json.Marshal(e); len(body) > 2 && strings.Contains(string(b), body[1]) {
				t.Errorf("journal entry %s holds the private key", b)
			}
		}
		if strings.Contains(string(done.Output), "PRIVATE") {
			t.Errorf("the output %s holds the private key", done.Output)
		}
		got := r.row("shop")
		if got == nil || got.PublicKey != out.PublicKey || got.Branch != "main" || !slices.Equal(got.ComposeFiles, []string{"compose.yaml"}) ||
			got.PollMinutes != 15 || got.HealthWaitMinutes != 3 || got.AutoDeploy || got.Trusted || got.HasCredentials {
			t.Errorf("record %+v, want the defaults of spec 4 and the public key", got)
		}
	})

	t.Run("no key without deploy-key auth", func(t *testing.T) {
		r := newRig(t)
		done := r.done(refCreate, shopHTTPS)
		var ct []byte
		if err := r.db.Read().QueryRowContext(ctx, "SELECT key_ct FROM stacks_stacks WHERE name = 'shop'").Scan(&ct); err != nil || ct != nil {
			t.Errorf("key_ct = %x (%v), want none", ct, err)
		}
		if string(done.Output) != "{}" {
			t.Errorf("output %s, want no public key", done.Output)
		}
	})

	t.Run("git is installed when missing", func(t *testing.T) {
		r := newRig(t)
		r.git = false
		pv, err := r.plan(refCreate, shopHTTPS)
		if err != nil {
			t.Fatal(err)
		}
		if !says(pv.Diff, "Installs git") {
			t.Fatalf("the plan %+v does not say that it installs git", pv.Diff)
		}
		if len(r.run.vectors()) != 0 {
			t.Errorf("the plan ran %q", r.run.vectors())
		}
		r.done(refCreate, shopHTTPS)
		install := "/usr/bin/apt-get " + strings.Join(platform.SystemAptRun("install", []string{"git"}), " ")
		if got := r.run.vectors(); len(got) != 2 || got[1] != install {
			t.Fatalf("create ran %q, want apt's lock probe and then %q", got, install)
		}
		for _, c := range r.run.calls {
			if !slices.ContainsFunc(platform.ProductionRules(), func(rule platform.ExecRule) bool { return rule.Path == c.Path && rule.Match(c.Args) == nil }) {
				t.Errorf("no production exec rule allows %s %q", c.Path, c.Args)
			}
		}
	})

	t.Run("a failed install creates nothing", func(t *testing.T) {
		r := newRig(t)
		r.git, r.run.aptExit = false, 100
		v := r.apply(refCreate, shopHTTPS)
		if v.State == core.StateCompleted || v.Error == nil || v.Error.Code != string(errcode.Unavailable) ||
			!strings.Contains(v.Error.Message, "Unable to locate package git") {
			t.Fatalf("create ended %s with %+v, want it failed with apt's last line", v.State, v.Error)
		}
		if _, _, ok := r.mode("shop"); ok || r.row("shop") != nil {
			t.Error("a create whose git install failed left a directory or a record")
		}
	})

	t.Run("no secret field", func(t *testing.T) {
		r := newRig(t)
		for _, member := range []string{`"token":"t0ken"`, `"env":{"A":"b"}`, `"user":"u"`} {
			_, err := r.plan(refCreate, json.RawMessage(`{"name":"shop","repository":"https://git.example.com/a/shop.git",`+member+`}`))
			if err == nil || errcode.From(err).Code != errcode.InvalidInput {
				t.Errorf("create with %s: %v, want a schema error", member, err)
			}
		}
		_, err := r.plan(refEdit, json.RawMessage(`{"name":"shop","token":"t0ken"}`))
		if err == nil || errcode.From(err).Code != errcode.InvalidInput {
			t.Errorf("edit with a token: %v, want a schema error", err)
		}
	})

	t.Run("spec", func(t *testing.T) {
		r := newRig(t)
		for ref, timeout := range map[core.ActionRef]time.Duration{refCreate: 10 * time.Minute, refEdit: 30 * time.Second} {
			def, ok := r.reg.Action(ref)
			if !ok {
				t.Fatalf("%s is not registered", ref)
			}
			s := def.Spec
			if s.Class != core.ClassCompensable || s.MinScope != core.ScopeAdmin || s.StepUp || s.UndoStepUp || s.Task ||
				s.ApplyTimeout != timeout || s.LongRunning != (timeout > 45*time.Second) {
				t.Errorf("%s: %+v, want the row of the spec's action table", ref, s)
			}
			keys, err := s.LockKeysFor(json.RawMessage(`{"name":"shop"}`))
			if err != nil || !slices.Equal(keys, []string{"compose:shop", "stacks:shop"}) {
				t.Errorf("%s: lock keys %q (%v), want compose:shop and stacks:shop", ref, keys, err)
			}
			if _, err := s.LockKeysFor(json.RawMessage(`{"name":"darkpanel-db-pg1"}`)); err == nil {
				t.Errorf("%s computes a lock key for a name of Darkpanel's own", ref)
			}
		}
	})
}

func TestCreateNameTaken(t *testing.T) {
	for name, take := range map[string]func(r *rig){
		"a recorded Compose project": func(r *rig) {
			dir := r.t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), nil, 0o600); err != nil {
				r.t.Fatal(err)
			}
			r.discovered("shop", dir)
		},
		"a container": func(r *rig) { r.docker.containers["shop"] = 1 },
		"a volume":    func(r *rig) { r.docker.volumes["shop"] = 2 },
		"a network":   func(r *rig) { r.docker.networks["shop"] = 1 },
		"a stack":     func(r *rig) { r.done(refCreate, shopHTTPS) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			if _, err := r.plan(refCreate, shopHTTPS); err != nil {
				t.Fatalf("the free name: %v", err)
			}
			take(r)
			_, err := r.plan(refCreate, shopHTTPS)
			wantRefusal(t, err, errcode.StacksNameTaken, "")
			other := shopHTTPS
			other.Name = "shop2"
			if _, err := r.plan(refCreate, other); err != nil {
				t.Errorf("another name: %v", err)
			}
		})
	}
	r := newRig(t)
	if _, err := r.plan(refCreate, shopHTTPS); err != nil {
		t.Fatal(err)
	}
	want := []string{"containers com.docker.compose.project=shop", "volumes com.docker.compose.project=shop", "networks com.docker.compose.project=shop"}
	if !slices.Equal(r.docker.asked, want) {
		t.Errorf("the daemon was asked %q, want %q", r.docker.asked, want)
	}
}

// The record of a Compose project whose files are gone holds no name, and the
// stack that takes it is no project of that directory.
func TestCreateTakesTheNameOfAGoneProject(t *testing.T) {
	r := newRig(t)
	r.discovered("shop", filepath.Join(r.t.TempDir(), "gone"))
	ctx := context.Background()
	if err := autoupdate.SetWindow(ctx, r.db, "shop", autoupdate.Window{Start: "02:00", End: "04:00"}); err != nil {
		t.Fatal(err)
	}
	if err := autoupdate.RecordAttempt(ctx, r.db, autoupdate.Attempt{Project: "shop", Digest: "sha256:a", Result: autoupdate.Failed}); err != nil {
		t.Fatal(err)
	}
	r.done(refCreate, shopHTTPS)
	if w, err := autoupdate.GetWindow(ctx, r.db, "shop"); err != nil || !w.Off() {
		t.Errorf("the stack has the window %v of the gone project (%v)", w, err)
	}
	if a, ok, err := autoupdate.LastAttempt(ctx, r.db, "shop"); err != nil || ok {
		t.Errorf("the stack has the attempt %+v of the gone project (%v)", a, err)
	}
	var n int
	if err := r.db.Read().QueryRow("SELECT count(*) FROM docker_projects WHERE name = 'shop'").Scan(&n); err != nil || n != 0 {
		t.Errorf("%d records of the gone project (%v), want none", n, err)
	}
}

// TestCreateOverKeptDirectory shows that create never takes over a
// directory the tree already holds: an uninstall keeps the tree, so an
// earlier stack's data and .env may be there.
func TestCreateOverKeptDirectory(t *testing.T) {
	for name, leave := range map[string]func(t *testing.T, dir string){
		"an earlier stack's data and .env": func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Join(dir, "data", "db"), 0o750); err != nil {
				t.Fatal(err)
			}
			for rel, text := range map[string]string{"data/db/rows": "kept", ".env": "TOKEN='kept'\n"} {
				if err := os.WriteFile(filepath.Join(dir, rel), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		},
		"an empty directory": func(t *testing.T, dir string) {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				t.Fatal(err)
			}
		},
		"a symlink": func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Dir(dir), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), dir); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			dir := filepath.Join(r.treeDir, "shop")
			leave(t, dir)
			before := snapshot(t, dir)
			_, err := r.plan(refCreate, shopHTTPS)
			wantRefusal(t, err, errcode.StacksNameTaken, "")
			if msg := err.Error(); !strings.Contains(msg, dir) || strings.Contains(msg, "rows") {
				t.Errorf("refusal %q, want the directory named and nothing it holds", msg)
			}
			if r.row("shop") != nil {
				t.Error("the refused create left a record")
			}
			if after := snapshot(t, dir); !slices.Equal(after, before) {
				t.Errorf("the refused create changed the directory: %q, was %q", after, before)
			}
		})
	}

	// A directory that appears between the plan and the apply is not taken
	// over either, and the apply's cleanup leaves it alone.
	r := newRig(t)
	pv, err := r.plan(refCreate, shopHTTPS)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r.treeDir, "shop")
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data", "rows"), []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, dir)
	v, err := r.engine.Apply(context.Background(), rigAdmin, pv.PlanID, core.ApplyOptions{})
	if err == nil {
		v = r.settled(v.ID, core.StateApplying)
		if v.State == core.StateCompleted {
			t.Fatalf("the apply over a directory that appeared completed")
		}
	}
	if after := snapshot(t, dir); !slices.Equal(after, before) || r.row("shop") != nil {
		t.Errorf("the apply changed the directory (%q, was %q) or left a record", after, before)
	}
}

// snapshot lists dir's entries, each with its content or link target,
// without following a link at dir itself.
func snapshot(t *testing.T, dir string) []string {
	t.Helper()
	if target, err := os.Readlink(dir); err == nil {
		return []string{"-> " + target}
	}
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		line := strings.TrimPrefix(p, dir)
		if !d.IsDir() {
			b, err := os.ReadFile(p) //nolint:gosec // G304: the test's temporary tree
			if err != nil {
				return err
			}
			line += "=" + string(b)
		}
		out = append(out, line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The controller repeats the check, which would start a Docker that somebody has
// stopped.
func TestPreflightLeavesAStoppedDockerAlone(t *testing.T) {
	r := newRig(t)
	r.docker.versionErr = errors.New("a stopped Docker was asked")
	if err := r.m.Manifest().Preflight[0].Run(t.Context(), core.Env{Clock: core.SystemClock{}, Units: stoppedDocker{}}); err != nil {
		t.Error(err)
	}
}

func TestUnavailableWithoutDocker(t *testing.T) {
	r := newRig(t)
	r.docker.versionErr = fmt.Errorf("%w: dial unix /var/run/docker.sock: %w", dockerapi.ErrUnavailable, os.ErrNotExist)
	checks := r.m.Manifest().Preflight
	if len(checks) != 1 || checks[0].ID != "stacks.docker" {
		t.Fatalf("preflight = %+v, want the one Docker check", checks)
	}
	err := checks[0].Run(context.Background(), core.Env{Clock: core.SystemClock{}})
	if want := coretest.MissingProgram(t, ID); err == nil || err.Error() != want {
		t.Errorf("preflight = %v, want %q", err, want)
	}
	_, err = r.plan(refCreate, shopHTTPS)
	wantRefusal(t, err, errcode.ModuleUnavailable, "")
	if !strings.Contains(err.Error(), "Install Docker to use stacks") {
		t.Errorf("refusal = %v", err)
	}
	r.docker.versionErr = nil
	if err := checks[0].Run(context.Background(), core.Env{Clock: core.SystemClock{}}); err != nil {
		t.Errorf("preflight with Docker answering: %v", err)
	}

	// A plugin that Compose must not be run with leaves the module available:
	// its reads do not need it, and tell of it.
	r.foreignCompose = true
	if err := checks[0].Run(context.Background(), core.Env{Clock: core.SystemClock{}}); err != nil {
		t.Errorf("preflight with another user's plugin: %v", err)
	}
	raw, err := r.engine.Read(context.Background(), rigAdmin, refList, json.RawMessage(`{}`))
	if err != nil || !strings.Contains(string(raw), `"reason":"`+engine.ComposePlugin+` is owned by uid 1000`) {
		t.Errorf("the list with another user's plugin = %s, %v", raw, err)
	}

	// The Engine answers and the Compose plugin is missing.
	r.noCompose = true
	err = checks[0].Run(context.Background(), core.Env{Clock: core.SystemClock{}})
	if err == nil || !strings.HasPrefix(err.Error(), "Install the Docker Compose plugin to use stacks: "+engine.ComposePlugin+" does not exist") || !strings.Contains(err.Error(), "Run on the host: sudo apt-get install") {
		t.Errorf("preflight without the plugin = %v, want the missing plugin and the command", err)
	}
	_, err = r.plan(refCreate, shopHTTPS)
	wantRefusal(t, err, errcode.ModuleUnavailable, "")
	if !strings.Contains(err.Error(), "Install the Docker Compose plugin to use stacks") {
		t.Errorf("refusal without the plugin = %v", err)
	}
}

func TestCreateHostKeyText(t *testing.T) {
	const text = "Host key trusted on first use"
	for name, c := range map[string]struct {
		in   CreateInput
		want bool
	}{
		"ssh without a pasted line": {shopSSH, true},
		"ssh with a pasted line":    {CreateInput{Name: "shop", URL: "ssh://git@git.example.com/a/shop.git", Auth: AuthKey, KnownHosts: testHostKey}, false},
		"https":                     {shopHTTPS, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			pv, err := r.plan(refCreate, c.in)
			if err != nil {
				t.Fatal(err)
			}
			if got := says(pv.Diff, text); got != c.want {
				t.Errorf("the plan says %q: %v, want %v: %+v", text, got, c.want, pv.Diff)
			}
			r.done(refCreate, c.in)
			rows := r.list()
			if len(rows) != 1 || rows[0].Name != "shop" || (rows[0].HostKey == text) != c.want {
				t.Errorf("stacks.stack.list = %+v, want one row of shop saying %q: %v", rows, text, c.want)
			}
			if b, _ := json.Marshal(rows); strings.Contains(string(b), "PRIVATE") || strings.Contains(string(b), "key_ct") {
				t.Errorf("the list %s holds a key", b)
			}
		})
	}
}

func TestCreateUndo(t *testing.T) {
	ctx := context.Background()
	created := func(t *testing.T) (*rig, core.ChangeView, core.ActionDef, []core.Effect) {
		r := newRig(t)
		done := r.done(refCreate, shopSSH)
		def, _ := r.reg.Action(refCreate)
		if def.Handler.UndoCheck == nil || def.Handler.Inverse == nil {
			t.Fatal("stacks.stack.create has no UndoCheck or no Inverse")
		}
		return r, done, def, []core.Effect{{ChangeID: done.ID, Seq: 1, Resource: "stacks.stack:shop", Before: doc(nil)}}
	}

	t.Run("a stack never deployed with empty data is removed", func(t *testing.T) {
		r, done, def, effs := created(t)
		if err := def.Handler.UndoCheck(ctx, r.env, effs); err != nil {
			t.Fatalf("UndoCheck: %v", err)
		}
		if v := r.undo(done.ID); v.State != core.StateReverted {
			t.Fatalf("undo ended %s: %+v", v.State, v.Error)
		}
		if _, _, ok := r.mode("shop"); ok || r.row("shop") != nil {
			t.Error("the undo left the stack's directory or its record, which holds the sealed key")
		}
		if _, err := r.plan(refCreate, shopSSH); err != nil {
			t.Errorf("create after the undo: %v", err)
		}
	})

	for name, c := range map[string]struct {
		hold   func(r *rig)
		reason string
	}{
		"a succeeded deploy": {func(r *rig) {
			r.exec("INSERT INTO stacks_deploys (stack, change_id, actor, to_commit, result, at) VALUES ('shop', 'c1', 'user:u1', 'abc', 'succeeded', 'now')")
		}, "was deployed"},
		"a failed deploy": {func(r *rig) {
			r.exec("INSERT INTO stacks_deploys (stack, change_id, actor, to_commit, result, at) VALUES ('shop', 'c1', 'user:u1', 'abc', 'failed', 'now')")
		}, "was deployed"},
		"a file in data": {func(r *rig) {
			if err := os.WriteFile(filepath.Join(r.treeDir, "shop", "data", "s3cret-name.db"), []byte("x"), 0o600); err != nil {
				r.t.Fatal(err)
			}
		}, "has files in its data directory"},
	} {
		t.Run(name+" refuses the undo", func(t *testing.T) {
			r, done, def, effs := created(t)
			key := r.row("shop").PublicKey
			c.hold(r)
			check := def.Handler.UndoCheck(ctx, r.env, effs)
			wantRefusal(t, check, errcode.StacksUndoRefused, "")
			if msg := check.Error(); !strings.Contains(msg, "stack shop") || !strings.Contains(msg, c.reason) || !strings.Contains(msg, "delete it instead") ||
				strings.Contains(msg, "s3cret-name") {
				t.Errorf("refusal %q, want the stack, the reason and what to do instead, and no file name", msg)
			}
			_, inverse := def.Handler.Inverse(ctx, r.env, effs[0])
			if !core.IsDefinite(inverse) {
				t.Errorf("Inverse = %v, want a Definite refusal", inverse)
			}
			wantRefusal(t, inverse, errcode.StacksUndoRefused, "")

			v, err := r.engine.Undo(ctx, rigAdmin, done.ID, nil)
			wantRefusal(t, err, errcode.StacksUndoRefused, "")
			if v.ID != "" {
				t.Errorf("the refused undo answered %+v", v)
			}
			if now, err := r.engine.Change(ctx, done.ID); err != nil || now.State != core.StateCompleted {
				t.Errorf("the change is %s (%v), want it still completed", now.State, err)
			}
			var locks int
			if err := r.db.Read().QueryRowContext(ctx, "SELECT count(*) FROM core_locks").Scan(&locks); err != nil || locks != 0 {
				t.Errorf("lock rows = %d (%v), want none: the stack must stay free for a delete", locks, err)
			}
			got := r.row("shop")
			if got == nil || got.PublicKey != key {
				t.Fatalf("record %+v, want it kept with its key", got)
			}
			for _, rel := range []string{"shop/repo", "shop/data", "shop/.env"} {
				if _, _, ok := r.mode(rel); !ok {
					t.Errorf("%s is gone after a refused undo", rel)
				}
			}
		})
	}

	t.Run("no stack answers nil", func(t *testing.T) {
		r := newRig(t)
		def, _ := r.reg.Action(refCreate)
		if err := def.Handler.UndoCheck(ctx, r.env, []core.Effect{{Resource: "stacks.stack:gone", Before: doc(nil)}}); err != nil {
			t.Errorf("UndoCheck for no stack: %v", err)
		}
	})
}

func ptr[T any](v T) *T { return &v }

func TestEditClears(t *testing.T) {
	ctx := context.Background()
	// trusted is a stack with trust and HTTPS credentials, which Task 28's
	// and Task 32's actions give.
	trusted := func(t *testing.T) *rig {
		r := newRig(t)
		in := shopHTTPS
		in.Auth = AuthToken
		r.done(refCreate, in)
		r.exec("UPDATE stacks_stacks SET trusted = 1, https_ct = x'0102' WHERE name = 'shop'")
		return r
	}
	const otherURL = "https://git.example.com/b/other.git"

	t.Run("a new repository clears trust and credentials", func(t *testing.T) {
		r := trusted(t)
		in := EditInput{Name: "shop", URL: ptr(otherURL)}
		pv, err := r.plan(refEdit, in)
		if err != nil {
			t.Fatal(err)
		}
		if !says(pv.Diff, "Clears the stack's trust") || !says(pv.Diff, "Clears the stored HTTPS user and token") || !says(pv.Diff, "but not what this change clears") {
			t.Errorf("the plan %+v does not list what it clears, or that an undo keeps it cleared", pv.Diff)
		}
		done := r.done(refEdit, in)
		var out EditOutput
		if err := json.Unmarshal(done.Output, &out); err != nil || !slices.Equal(out.Cleared, []string{"trust", "credentials"}) {
			t.Errorf("output %s (%v), want trust and credentials cleared", done.Output, err)
		}
		if got := r.row("shop"); got.URL != otherURL || got.Trusted || got.HasCredentials {
			t.Fatalf("after the edit: %+v, want the new repository without trust or credentials", got)
		}
		if v := r.undo(done.ID); v.State != core.StateReverted {
			t.Fatalf("undo ended %s: %+v", v.State, v.Error)
		}
		if got := r.row("shop"); got.URL != shopHTTPS.URL || got.Trusted || got.HasCredentials {
			t.Errorf("after the undo: %+v, want the first repository, still without trust or credentials", got)
		}
	})

	for name, c := range map[string]struct {
		in      EditInput
		cleared bool
	}{
		"branch":        {EditInput{Name: "shop", Branch: ptr("release/1.2")}, true},
		"subdirectory":  {EditInput{Name: "shop", Subdirectory: ptr("deploy")}, true},
		"Compose files": {EditInput{Name: "shop", ComposeFiles: ptr([]string{"compose.yaml", "prod.yaml"})}, true},
		"poll interval": {EditInput{Name: "shop", PollMinutes: ptr(60), AutoDeploy: ptr(true)}, false},
		"profiles":      {EditInput{Name: "shop", Profiles: ptr([]string{"web"})}, false},
	} {
		t.Run("a new "+name, func(t *testing.T) {
			r := trusted(t)
			before := *r.row("shop")
			pv, err := r.plan(refEdit, c.in)
			if err != nil {
				t.Fatal(err)
			}
			if got := says(pv.Diff, "Clears the stack's trust"); got != c.cleared {
				t.Errorf("the plan says it clears trust: %v, want %v: %+v", got, c.cleared, pv.Diff)
			}
			if says(pv.Diff, "HTTPS user and token") {
				t.Errorf("the plan %+v clears credentials the repository still takes", pv.Diff)
			}
			done := r.done(refEdit, c.in)
			got := r.row("shop")
			if got.Trusted == c.cleared || !got.HasCredentials || got.URL != before.URL {
				t.Errorf("after the edit: trusted %v, credentials %v, want trust cleared: %v and the credentials kept", got.Trusted, got.HasCredentials, c.cleared)
			}
			if string(doc(&got.record).State) == string(doc(&before.record).State) {
				t.Error("the edit changed nothing of the record")
			}
			if v := r.undo(done.ID); v.State != core.StateReverted {
				t.Fatalf("undo ended %s: %+v", v.State, v.Error)
			}
			back := r.row("shop")
			if string(doc(&back.record).State) != string(doc(&before.record).State) {
				t.Errorf("after the undo: %s, want the record of before: %s", doc(&back.record).State, doc(&before.record).State)
			}
			if back.Trusted == c.cleared || !back.HasCredentials {
				t.Errorf("after the undo: trusted %v, credentials %v; want cleared trust still cleared and the credentials kept", back.Trusted, back.HasCredentials)
			}
		})
	}

	t.Run("an undo never carries trust to the repository of before", func(t *testing.T) {
		r := newRig(t)
		r.done(refCreate, shopHTTPS)
		done := r.done(refEdit, EditInput{Name: "shop", URL: ptr(otherURL)})
		r.exec("UPDATE stacks_stacks SET trusted = 1, https_ct = x'0102' WHERE name = 'shop'")
		if v := r.undo(done.ID); v.State != core.StateReverted {
			t.Fatalf("undo ended %s: %+v", v.State, v.Error)
		}
		if got := r.row("shop"); got.URL != shopHTTPS.URL || got.Trusted || got.HasCredentials {
			t.Errorf("after the undo: %+v, want the first repository without the trust and credentials given for the other", got)
		}
	})

	t.Run("refusals", func(t *testing.T) {
		r := trusted(t)
		_, err := r.plan(refEdit, EditInput{Name: "shop", Branch: ptr("main")})
		wantRefusal(t, err, errcode.InvalidInput, "")
		_, err = r.plan(refEdit, EditInput{Name: "none", Branch: ptr("x")})
		wantRefusal(t, err, errcode.NotFound, "")
		_, err = r.plan(refEdit, EditInput{Name: "shop", URL: ptr("git://host/r")})
		wantRefusal(t, err, errcode.StacksURLRefused, "/repository")
		_, err = r.plan(refEdit, EditInput{Name: "shop", URL: ptr("git@git.example.com:a/shop.git"), Auth: ptr(AuthKey)})
		wantRefusal(t, err, errcode.InvalidInput, "/auth")
		if got := r.row("shop"); !got.Trusted || !got.HasCredentials {
			t.Errorf("a refused edit changed the stack: %+v", got)
		}
		_ = ctx
	})
}
