package databases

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
	"net"
	"os"
	"path/filepath"
	"reflect"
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
	"github.com/darkraise/darkpanel/internal/modules/docker/autoupdate"
	"github.com/darkraise/darkpanel/internal/modules/docker/compose"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine/enginetest"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth/registryauthtest"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var (
	rigT0     = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	rigAdmin  = core.Principal{Actor: "user:u1", UserID: "u1", Scope: core.ScopeAdmin, Source: "test"}
	rigOther  = core.Principal{Actor: "user:u2", UserID: "u2", Scope: core.ScopeAdmin, Source: "test"}
	refCreate = core.ActionRef{Name: "databases.instance.create", Version: 1}
)

// The passwords the rig's generator hands out, in order: an instance's
// superuser password, then its owner's.
const (
	rigSuper = "Pw000000000000000000000000000001"
	rigOwner = "Pw000000000000000000000000000002"
)

var errNoSuch = &dockerapi.APIError{StatusCode: 404, Message: "no such object"}

type execCall struct {
	Container string
	Cmd       []string
	Env       []string
	User      string
	Stdin     string
}

// fakeDocker is the Docker daemon the module sees: volumes, networks and
// containers in memory, and every exec recorded.
type fakeDocker struct {
	mu         sync.Mutex
	versionErr error
	volumes    map[string]bool
	networks   map[string]dockerapi.Network
	containers map[string]dockerapi.ContainerJSON
	netCreates []dockerapi.NetworkCreate
	execs      []execCall
	// starting is how many inspections a new container answers "starting"
	// before it is healthy; negative never becomes healthy.
	starting int
	// execExit and execStderr answer every exec once execExit is not zero.
	execExit   int
	execStderr string
	// execOut is what an exec that succeeds prints.
	execOut func(execCall) string
	// execFails picks the execs that exit 1 with execStderr.
	execFails func(execCall) bool
	// volumeLabels are the labels of the volumes Compose made, volumeBusy the
	// volumes whose removal the daemon answers 409, and calls every change
	// the module asked of the daemon.
	volumeLabels map[string]map[string]string
	volumeBusy   map[string]bool
	calls        []string
	// startState is the state a started container is left in; nil is
	// running and healthy.
	startState *dockerapi.ContainerState
	// onUp, when set, finishes the container docker compose up makes.
	onUp func(project string, c *dockerapi.ContainerJSON)
	// images is nil until a test keeps images (rig.keepImages).
	images *fakeImages
	registryauthtest.Registries
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{volumes: map[string]bool{}, networks: map[string]dockerapi.Network{}, containers: map[string]dockerapi.ContainerJSON{},
		volumeLabels: map[string]map[string]string{}, volumeBusy: map[string]bool{}}
}

func (d *fakeDocker) Version(context.Context) (dockerapi.VersionInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return dockerapi.VersionInfo{Version: "28.0.0", APIVersion: "1.49"}, d.versionErr
}

func (d *fakeDocker) InspectVolume(_ context.Context, name string) (dockerapi.Volume, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.volumes[name] {
		return dockerapi.Volume{}, errNoSuch
	}
	return dockerapi.Volume{Name: name}, nil
}

func (d *fakeDocker) InspectNetwork(_ context.Context, id string) (dockerapi.Network, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n, ok := d.networks[id]
	if !ok {
		return dockerapi.Network{}, errNoSuch
	}
	return n, nil
}

func (d *fakeDocker) CreateNetwork(_ context.Context, n dockerapi.NetworkCreate) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.netCreates = append(d.netCreates, n)
	d.networks[n.Name] = dockerapi.Network{Name: n.Name, ID: "net-" + n.Name, Driver: n.Driver, Labels: n.Labels}
	return "net-" + n.Name, nil
}

func (d *fakeDocker) InspectContainer(_ context.Context, id string) (dockerapi.ContainerJSON, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.containers[id]
	if !ok {
		return dockerapi.ContainerJSON{}, errNoSuch
	}
	if d.starting != 0 {
		if d.starting > 0 {
			d.starting--
		}
		c.State.Health = &dockerapi.ContainerHealth{Status: "starting"}
	}
	return c, nil
}

func (d *fakeDocker) ExecAttach(_ context.Context, container string, ec dockerapi.ExecCreate, stdin io.Reader, stdout io.Writer) (int, []byte, error) {
	var in []byte
	if stdin != nil {
		in, _ = io.ReadAll(stdin)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	call := execCall{Container: container, Cmd: ec.Cmd, Env: ec.Env, User: ec.User, Stdin: string(in)}
	if ec.User == "postgres" && !slices.ContainsFunc(ec.Env, func(e string) bool { return e == pinned15 || e == pinned16 || e == pinned17 }) {
		return 0, nil, fmt.Errorf("fakeDocker: %q is not pinned: %q", ec.Cmd, ec.Env)
	}
	d.execs = append(d.execs, call)
	if d.execFails != nil && d.execFails(call) {
		return 1, []byte(d.execStderr), nil
	}
	if d.execOut != nil && d.execExit == 0 {
		_, _ = io.WriteString(stdout, d.execOut(call))
	}
	return d.execExit, []byte(d.execStderr), nil
}

func (d *fakeDocker) up(project string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	labels := map[string]string{projectLabel: project, core.LabelModule: ID}
	c := dockerapi.ContainerJSON{
		ID: "id-" + project, Name: "/" + project,
		State:  dockerapi.ContainerState{Status: "running", Running: true, Health: &dockerapi.ContainerHealth{Status: "healthy"}},
		Config: dockerapi.ContainerConfig{Labels: labels},
	}
	if d.onUp != nil {
		d.onUp(project, &c)
	}
	d.containers[project] = c
	d.volumes[project+"-data"] = true
	d.volumeLabels[project+"-data"] = labels
}

func (d *fakeDocker) down(project string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.containers, project)
}

func (d *fakeDocker) has(kind, name string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if kind == "volume" {
		return d.volumes[name]
	}
	_, ok := d.containers[name]
	return ok
}

// fakeRunner records every command and plays docker compose up and down on
// the fake daemon; fail gives a verb's exit status, onFail, when set, plays what
// one that fails did before, and onPull a pull that succeeds. answer, when set,
// answers the commands that it gives a result for.
type fakeRunner struct {
	mu     sync.Mutex
	calls  []core.Cmd
	docker *fakeDocker
	fail   map[string]int
	onFail func()
	onPull func(cmd core.Cmd)
	answer func(verb string) *core.CmdResult
}

func (f *fakeRunner) Run(_ context.Context, cmd core.Cmd) (core.CmdResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, cmd)
	f.mu.Unlock()
	verb := ""
	for _, v := range []string{"up", "down", "pull", "config"} {
		if slices.Contains(cmd.Args, v) {
			verb = v
		}
	}
	if f.answer != nil {
		if res := f.answer(verb); res != nil {
			return *res, nil
		}
	}
	if code := f.fail[verb]; code != 0 {
		if f.onFail != nil {
			f.onFail()
		}
		return core.CmdResult{ExitCode: code, Stderr: []byte("compose says no")}, nil
	}
	switch verb {
	case "pull":
		if f.onPull != nil {
			f.onPull(cmd)
		}
	case "up":
		f.docker.up(cmd.Args[4])
	case "down":
		f.docker.down(cmd.Args[4])
	}
	return core.CmdResult{}, nil
}

func (f *fakeRunner) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("fakeRunner: Stream")
}

func (f *fakeRunner) Pipe(context.Context, core.Cmd, io.Reader, io.Writer) error {
	return errors.New("fakeRunner: Pipe")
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

// rig is an agent database and engine over the databases module, with the
// module's tree in a temporary directory, the real file writer and the fake
// daemon and runner.
type rig struct {
	t *testing.T
	// noCompose takes the Compose plugin off the rig's host.
	noCompose bool
	// foreignCompose makes the plugin another user's.
	foreignCompose bool
	signIns        registryauthtest.Dir
	dbDir          string
	db             *store.DB
	docker         *fakeDocker
	run            *fakeRunner
	m              module
	treeDir        string
	journal        *coretest.MemJournal
	reg            *core.Registry
	cfg            lifecycle.Config
	engine         *lifecycle.Engine
}

func newRig(t *testing.T) *rig {
	t.Helper()
	ctx := context.Background()
	r := &rig{t: t, dbDir: t.TempDir(), docker: newFakeDocker(), treeDir: filepath.Join(t.TempDir(), "databases"),
		journal: &coretest.MemJournal{}}
	r.run = &fakeRunner{docker: r.docker, fail: map[string]int{}}
	var err error
	if r.db, err = store.Open(ctx, filepath.Join(r.dbDir, "agent.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.db.Close() })
	var mu sync.Mutex
	issued := 0
	r.m = module{d: deps{
		docker: r.docker, treeDir: r.treeDir, portFree: portFree, healthWait: 5 * time.Second, healthPoll: time.Millisecond, createWait: time.Minute,
		lstat: r.signIns.Lstat(func(path string) (fs.FileInfo, error) {
			if r.noCompose {
				return nil, fs.ErrNotExist
			}
			if r.foreignCompose && path == engine.ComposePlugin {
				return enginetest.File{Perm: 0o755, UID: 1000}, nil
			}
			return enginetest.Lstat(path)
		}),
		readFile: r.signIns.ReadFile(enginetest.ReadFile),
		plansOf: func(_ context.Context, _ *store.DB, instance string) ([]string, error) {
			if instance == "pg2" {
				return []string{"nightly", "weekly"}, nil
			}
			return nil, nil
		},
		password: func() (string, error) {
			mu.Lock()
			defer mu.Unlock()
			issued++
			return fmt.Sprintf("Pw%030d", issued), nil
		},
	}}
	set, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(ctx, r.db, store.MigrateOptions{
		Side: store.SideAgent, BinaryVersion: "test", BackupRoot: filepath.Join(t.TempDir(), "backups"), Keep: 5, Now: rigT0,
	}, set, []store.MigrationSet{{Module: ID, FS: r.m.Manifest().Migrations[core.SideAgent]}}); err != nil {
		t.Fatal(err)
	}
	// The docker module's tables of automatic updates, which an update and a
	// removal write, and of registry sign-ins; this package cannot import the
	// docker module, which imports it.
	for _, name := range []string{"0002_image_checks.sql", "0003_image_updates.sql", "0004_registry_logins.sql"} {
		autoSQL, err := os.ReadFile("../docker/migrations/agent/" + name) //nolint:gosec // G304: a migration of this repository
		if err != nil {
			t.Fatal(err)
		}
		if err := r.db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, string(autoSQL))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	writer := platform.NewFiles(platform.FilesConfig{
		Owned: map[string][]core.OwnedPath{ID: {{Path: r.treeDir, Kind: core.OwnedTree, Keep: true}}}, TestMode: true,
	})
	r.cfg = lifecycle.Config{
		Side: core.SideAgent, Validator: schema.NewValidator(), Journal: r.journal, Redact: schema.Redact,
		Base: core.Env{HostID: "h1", DB: r.db, Exec: r.run, Files: r.signIns.Files(writer), Sealer: coretest.Sealer{}, Principal: rigAdmin,
			Clock: coretest.NewFakeClock(rigT0), Log: slog.New(slog.DiscardHandler)},
	}
	r.open()
	return r
}

// open starts an engine over the rig's current module value, closing the
// one before it, so a test can change the module's deps.
func (r *rig) open() {
	r.t.Helper()
	if r.engine != nil {
		r.engine.Close()
	}
	reg, err := core.NewRegistry(r.m)
	if err != nil {
		r.t.Fatal(err)
	}
	cfg := r.cfg
	cfg.Registry = reg
	eng, err := lifecycle.New(cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.reg, r.engine = reg, eng
	r.t.Cleanup(eng.Close)
}

func (r *rig) plan(in any) (core.PlanView, error) {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.engine.Plan(context.Background(), rigAdmin, refCreate, raw, core.PlanOptions{})
}

// create plans and applies in and returns the change once it left applying.
func (r *rig) create(in CreateInput) core.ChangeView {
	r.t.Helper()
	ctx := context.Background()
	pv, err := r.plan(in)
	if err != nil {
		r.t.Fatalf("plan: %v", err)
	}
	v, err := r.engine.Apply(ctx, rigAdmin, pv.PlanID, core.ApplyOptions{})
	if err != nil {
		r.t.Fatalf("apply: %v", err)
	}
	if v.State != core.StateApplying || v.Output != nil {
		r.t.Fatalf("apply answered %s with output %s, want the applying change with none", v.State, v.Output)
	}
	return r.settled(v.ID, core.StateApplying)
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

func (r *rig) instances() []Instance {
	r.t.Helper()
	list, err := ListInstances(context.Background(), r.db)
	if err != nil {
		r.t.Fatal(err)
	}
	return list
}

// treeFile is a file of the module's tree with its mode, "" when missing.
func (r *rig) treeFile(rel string) (string, os.FileMode) {
	r.t.Helper()
	p := filepath.Join(r.treeDir, rel)
	info, err := os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return "", 0
	}
	if err != nil {
		r.t.Fatal(err)
	}
	b, err := os.ReadFile(p) //nolint:gosec // G304: a path in the test's temporary tree
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b), info.Mode().Perm()
}

// wantNowhere fails when secret is in the agent database files, the
// journal, or text.
func (r *rig) wantNowhere(secret string, text ...string) {
	r.t.Helper()
	entries, err := os.ReadDir(r.dbDir)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(r.dbDir, e.Name())) //nolint:gosec // G304: the test's database directory
		if err != nil {
			r.t.Fatal(err)
		}
		if bytes.Contains(b, []byte(secret)) {
			r.t.Errorf("%s holds %s in the clear", e.Name(), secret)
		}
	}
	for _, e := range r.journal.Entries() {
		if b, err := json.Marshal(e); err != nil || bytes.Contains(b, []byte(secret)) {
			r.t.Errorf("journal entry %s (%v) holds %s", b, err, secret)
		}
	}
	for _, s := range text {
		if strings.Contains(s, secret) {
			r.t.Errorf("%q holds %s", s, secret)
		}
	}
}

func wantRefusal(t *testing.T, err error, code errcode.Code, path string) {
	t.Helper()
	e := errcode.From(err)
	if err == nil || e.Code != code {
		t.Fatalf("err = %v, want code %s", err, code)
	}
	if path == "" {
		return
	}
	if !slices.ContainsFunc(e.Fields, func(f errcode.FieldError) bool { return f.Path == path }) {
		t.Errorf("refusal %v names the fields %+v, want %s", err, e.Fields, path)
	}
}

var pg1 = CreateInput{Name: "pg1", Engine: EnginePostgres, Major: "16", Database: "app", Owner: "app_owner"}

func TestCreateValidation(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	bound := ln.Addr().(*net.TCPAddr).Port

	with := func(f func(*CreateInput)) CreateInput {
		in := pg1
		f(&in)
		return in
	}
	mysql := CreateInput{Name: "my1", Engine: EngineMySQL, Major: "8.4", Database: "app", Owner: "app"}
	for _, c := range []struct {
		name string
		in   CreateInput
		path string
	}{
		{"an upper case name", with(func(in *CreateInput) { in.Name = "Pg" }), "/name"},
		{"a name that starts with a hyphen", with(func(in *CreateInput) { in.Name = "-x" }), "/name"},
		{"a 32-character name", with(func(in *CreateInput) { in.Name = strings.Repeat("a", 32) }), "/name"},
		{"an owner that starts with a digit", with(func(in *CreateInput) { in.Owner = "1abc" }), "/owner"},
		{"a 64-character database", with(func(in *CreateInput) { in.Database = strings.Repeat("d", 64) }), "/database"},
		{"the superuser as owner", with(func(in *CreateInput) { in.Owner = "postgres" }), "/owner"},
		{"a reserved role prefix", with(func(in *CreateInput) { in.Owner = "pg_app" }), "/owner"},
		{"a system database", with(func(in *CreateInput) { in.Database = "template1" }), "/database"},
		{"an engine that is not offered", with(func(in *CreateInput) { in.Engine = "mariadb" }), "/engine"},
		{"a major that is not offered", with(func(in *CreateInput) { in.Major = "14" }), "/major"},
		{"a privileged port", with(func(in *CreateInput) { in.LoopbackPort = 80 }), "/loopbackPort"},
		{"a port above the range", with(func(in *CreateInput) { in.LoopbackPort = 70000 }), "/loopbackPort"},
		{"a port in use", with(func(in *CreateInput) { in.LoopbackPort = bound }), "/loopbackPort"},
		{"128 MiB of memory", with(func(in *CreateInput) { in.MemoryMiB = 128 }), "/memoryMiB"},
		{"65 GiB of memory", with(func(in *CreateInput) { in.MemoryMiB = 65 * 1024 }), "/memoryMiB"},
		{"MySQL's root as owner", CreateInput{Name: "my1", Engine: EngineMySQL, Major: "8.4", Database: "app", Owner: "root"}, "/owner"},
		{"a MySQL system schema", CreateInput{Name: "my1", Engine: EngineMySQL, Major: "8.4", Database: "mysql", Owner: "app"}, "/database"},
		{"a 33-character MySQL user", CreateInput{Name: "my1", Engine: EngineMySQL, Major: "8.4", Database: "app",
			Owner: strings.Repeat("u", 33)}, "/owner"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			_, err := r.plan(c.in)
			wantRefusal(t, err, errcode.InvalidInput, c.path)
			if len(r.run.vectors()) != 0 || len(r.instances()) != 0 {
				t.Errorf("a refused plan ran %v and left %v", r.run.vectors(), r.instances())
			}
		})
	}

	t.Run("accepted limits", func(t *testing.T) {
		r := newRig(t)
		for _, in := range []CreateInput{
			with(func(in *CreateInput) { in.Name = strings.Repeat("a", 31); in.MemoryMiB = 256 }),
			with(func(in *CreateInput) { in.MemoryMiB = 64 * 1024; in.Owner = strings.Repeat("o", 63) }),
			mysql,
		} {
			if _, err := r.plan(in); err != nil {
				t.Errorf("plan of %+v: %v", in, err)
			}
		}
	})

	t.Run("the data volume exists", func(t *testing.T) {
		r := newRig(t)
		r.docker.volumes["darkpanel-db-pg1-data"] = true
		_, err := r.plan(pg1)
		wantRefusal(t, err, errcode.DatabasesVolumeExists, "")
		if !strings.Contains(err.Error(), "darkpanel-db-pg1-data") {
			t.Errorf("refusal %q does not name the volume", err)
		}
	})

	t.Run("a container has the name", func(t *testing.T) {
		r := newRig(t)
		r.docker.containers["darkpanel-db-pg1"] = dockerapi.ContainerJSON{ID: "x", Name: "/darkpanel-db-pg1"}
		_, err := r.plan(pg1)
		wantRefusal(t, err, errcode.InvalidInput, "/name")
	})

	t.Run("a network of the name that is not Darkpanel's", func(t *testing.T) {
		r := newRig(t)
		r.docker.networks[compose.DataNetwork] = dockerapi.Network{Name: compose.DataNetwork, ID: "n1"}
		_, err := r.plan(pg1)
		wantRefusal(t, err, errcode.DockerOwned, "")
	})

	t.Run("the instance and its port are taken", func(t *testing.T) {
		r := newRig(t)
		first := with(func(in *CreateInput) { in.LoopbackPort = freePort(t) })
		if v := r.create(first); v.State != core.StateCompleted {
			t.Fatalf("create ended %s: %+v", v.State, v.Error)
		}
		_, err := r.plan(first)
		wantRefusal(t, err, errcode.InvalidInput, "/name")
		_, err = r.plan(with(func(in *CreateInput) { in.Name = "pg2"; in.LoopbackPort = first.LoopbackPort }))
		wantRefusal(t, err, errcode.InvalidInput, "/loopbackPort")
	})
}

// freePort is a loopback port nothing listens on now.
func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestCreateFlow(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.docker.starting = 2
	def, ok := r.reg.Action(refCreate)
	if !ok {
		t.Fatal("databases.instance.create is not registered")
	}
	s := def.Spec
	if s.Class != core.ClassCompensable || s.Side != core.SideAgent || s.MinScope != core.ScopeAdmin || !s.LongRunning ||
		s.ApplyTimeout != 15*time.Minute || s.StepUp || len(s.LockKeys) != 0 || !slices.Equal(s.LockKeyPrefixes, []string{"compose:"}) {
		t.Errorf("spec = %+v, want compensable, agent side, admin, long-running 15 min, no step-up, computed compose keys", s)
	}
	for _, name := range []string{"ConnectionString", "Password"} {
		if f, ok := def.OutputType.FieldByName(name); !ok || f.Tag.Get("secret") != "true" {
			t.Errorf("output field %s is not marked secret", name)
		}
	}
	if d := Module(nil).(module).d; d.healthWait != 3*time.Minute {
		t.Errorf("the production health wait is %v, want 3 minutes", d.healthWait)
	} else if left := createTimeout - d.createWait; left < 15*time.Second {
		t.Errorf("a create has %v to say that its time is over", left)
	}

	port := freePort(t)
	in := pg1
	in.LoopbackPort, in.MemoryMiB = port, 512
	pv, err := r.plan(in)
	if err != nil {
		t.Fatal(err)
	}
	var diff []string
	for _, l := range pv.Diff {
		diff = append(diff, l.Text)
	}
	done := r.create(in)
	if done.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", done.State, done.Error)
	}

	if want := []dockerapi.NetworkCreate{{Name: compose.DataNetwork, Driver: "bridge", Labels: map[string]string{core.LabelModule: ID}}}; !reflect.DeepEqual(r.docker.netCreates, want) {
		t.Errorf("networks created = %+v, want %+v", r.docker.netCreates, want)
	}
	dir := filepath.Join(r.treeDir, "pg1")
	if got, want := r.run.vectors(), []string{"/usr/bin/docker compose --project-directory " + dir + " -p darkpanel-db-pg1 -f " +
		filepath.Join(dir, "compose.yaml") + " up -d --no-build"}; !slices.Equal(got, want) {
		t.Errorf("commands = %q, want %q", got, want)
	}
	composeText, composePerm := r.treeFile("pg1/compose.yaml")
	wantCompose, err := renderCompose(record{Name: "pg1", Engine: EnginePostgres, Major: "16", Port: port, MemoryMiB: 512})
	if err != nil {
		t.Fatal(err)
	}
	if composeText != string(wantCompose) || composePerm != 0o640 {
		t.Errorf("compose.yaml (mode %o) = %q, want mode 640 and %q", composePerm, composeText, wantCompose)
	}
	if text, perm := r.treeFile("pg1/.env"); text != "POSTGRES_PASSWORD="+rigSuper+"\n" || perm != 0o600 {
		t.Errorf(".env (mode %o) = %q, want mode 600 holding the superuser password", perm, text)
	}

	wantExec := []execCall{{
		Container: "darkpanel-db-pg1", User: "postgres", Env: []string{pinned16},
		Cmd: []string{"psql", "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "postgres",
			"-v", "db=app", "-v", "owner=app_owner"},
		Stdin: pgUnlogged + `CREATE ROLE :"owner" LOGIN PASSWORD '` + rigOwner + `';
CREATE DATABASE :"db";
REVOKE CONNECT, TEMPORARY ON DATABASE :"db" FROM PUBLIC;
ALTER DATABASE :"db" OWNER TO :"owner";
REVOKE CONNECT, TEMPORARY ON DATABASE postgres, template1 FROM PUBLIC;
`,
	}}
	if !reflect.DeepEqual(r.docker.execs, wantExec) {
		t.Errorf("execs =\n%+v\nwant\n%+v", r.docker.execs, wantExec)
	}
	if r.docker.starting != 0 {
		t.Errorf("the first database was created before the container was healthy (%d starting answers left)", r.docker.starting)
	}

	inst, err := LoadInstance(ctx, r.db, coretest.Sealer{}, "pg1")
	wantInst := Instance{Name: "pg1", Engine: EnginePostgres, Major: "16", Container: "darkpanel-db-pg1",
		DataPath: "/var/lib/postgresql/data", SuperPassword: rigSuper}
	if err != nil || inst != wantInst {
		t.Errorf("LoadInstance = %+v, %v; want %+v", inst, err, wantInst)
	}
	wantInst.SuperPassword = ""
	if got := r.instances(); !slices.Equal(got, []Instance{wantInst}) {
		t.Errorf("ListInstances = %+v, want %+v without the password", got, wantInst)
	}
	if _, err := LoadInstance(ctx, r.db, coretest.Sealer{}, "nope"); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("LoadInstance of an unknown instance: %v, want %s", err, errcode.NotFound)
	}

	var keys string
	if err := r.db.Read().QueryRow("SELECT lock_keys FROM core_changes WHERE id = ?", done.ID).Scan(&keys); err != nil ||
		keys != `["compose:darkpanel-db-pg1"]` {
		t.Errorf("stored lock keys = %s, %v; want compose:darkpanel-db-pg1", keys, err)
	}

	if string(done.Output) != `{"connectionString":"[redacted]","password":"[redacted]"}` {
		t.Errorf("recorded output = %s, want both fields redacted", done.Output)
	}
	if _, err := r.engine.TakeOutput(ctx, rigOther, done.ID); errcode.From(err).Code != errcode.ChangeNotFound {
		t.Errorf("take by another principal: %v, want %s", err, errcode.ChangeNotFound)
	}
	r.wantNowhere(rigOwner, append(diff, string(done.Output))...)
	r.wantNowhere(rigSuper, append(diff, string(done.Output), composeText)...)
	out, err := r.engine.TakeOutput(ctx, rigAdmin, done.ID)
	wantOut := `{"connectionString":"postgresql://app_owner:` + rigOwner + `@darkpanel-db-pg1:5432/app","password":"` + rigOwner + `"}`
	if err != nil || string(out) != wantOut {
		t.Errorf("take = %s, %v; want %s", out, err, wantOut)
	}
	if _, err := r.engine.TakeOutput(ctx, rigAdmin, done.ID); errcode.From(err).Code != errcode.ChangeNotFound {
		t.Errorf("a second take: %v, want %s", err, errcode.ChangeNotFound)
	}
	r.wantNowhere(rigOwner)
	r.wantNowhere(rigSuper)
}

func TestCreateFlowMySQL(t *testing.T) {
	r := newRig(t)
	done := r.create(CreateInput{Name: "my1", Engine: EngineMySQL, Major: "8.4", Database: "shop", Owner: "shop_rw"})
	if done.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", done.State, done.Error)
	}
	wantExec := []execCall{{
		Container: "darkpanel-db-my1", Env: []string{"MYSQL_PWD=" + rigSuper},
		Cmd: []string{"mysql", "--batch", "--skip-column-names", "-u", "root"},
		Stdin: "CREATE DATABASE `shop`;\nCREATE USER 'shop_rw'@'%' IDENTIFIED BY '" + rigOwner + "';\n" +
			"GRANT ALL PRIVILEGES ON `shop`.* TO 'shop_rw'@'%';\n",
	}}
	if !reflect.DeepEqual(r.docker.execs, wantExec) {
		t.Errorf("execs =\n%+v\nwant\n%+v", r.docker.execs, wantExec)
	}
	if text, perm := r.treeFile("my1/.env"); text != "MYSQL_ROOT_PASSWORD="+rigSuper+"\n" || perm != 0o600 {
		t.Errorf(".env (mode %o) = %q", perm, text)
	}
	out, err := r.engine.TakeOutput(context.Background(), rigAdmin, done.ID)
	wantOut := `{"connectionString":"mysql://shop_rw:` + rigOwner + `@darkpanel-db-my1:3306/shop","password":"` + rigOwner + `"}`
	if err != nil || string(out) != wantOut {
		t.Errorf("take = %s, %v; want %s", out, err, wantOut)
	}
	r.wantNowhere(rigOwner)
	r.wantNowhere(rigSuper)

	// An underscore in the database's name is escaped in the grant alone:
	// MySQL reads it there as a wildcard.
	r.docker.edit(func() { r.docker.execs = nil })
	if done := r.create(CreateInput{Name: "my2", Engine: EngineMySQL, Major: "8.4", Database: "app_db", Owner: "app_rw"}); done.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", done.State, done.Error)
	}
	if got, want := r.docker.execs[0].Stdin, "CREATE DATABASE `app_db`;\nCREATE USER 'app_rw'@'%' IDENTIFIED BY 'Pw000000000000000000000000000004';\n"+
		"GRANT ALL PRIVILEGES ON `app\\_db`.* TO 'app_rw'@'%';\n"; got != want {
		t.Errorf("the first database's statements = %q, want %q", got, want)
	}
}

func TestCreateFailures(t *testing.T) {
	t.Run("compose up fails before the volume exists", func(t *testing.T) {
		r := newRig(t)
		im := r.keepImages()
		r.run.fail["up"] = 1
		v := r.create(pg1)
		if v.State != core.StateFailed || v.Error == nil || !strings.Contains(v.Error.Message, "docker compose") ||
			strings.Contains(v.Error.Message, "compose says no") {
			t.Fatalf("change = %s, %+v; want failed with the compose command and without its stderr", v.State, v.Error)
		}
		// The files a Compose command would read are removed.
		if msg := v.Error.Message; strings.Contains(msg, r.treeDir) || !strings.HasSuffix(msg, "to see why, run this on the host: HOME= DOCKER_CONFIG=/var/lib/darkpanel/agent/docker-config docker pull '"+pgRef+"'") {
			t.Errorf("error %q; want the command that shows why the image is missing, and none that reads the removed files", msg)
		}
		im.tags[pgRef], im.known[pgFirst] = pgFirst, true
		if v := r.create(pg1); v.Error == nil || !strings.HasSuffix(v.Error.Message, "failed with exit status 1") {
			t.Errorf("with its image on the host the error is %+v; want no command", v.Error)
		}
		if text, _ := r.treeFile("pg1/compose.yaml"); text != "" || len(r.instances()) != 0 {
			t.Errorf("the failed create left files (%q) or a record (%v)", text, r.instances())
		}
		r.run.fail["up"] = 0
		if v := r.create(pg1); v.State != core.StateCompleted {
			t.Errorf("a second create ended %s: %+v", v.State, v.Error)
		}
	})

	t.Run("compose up fails once the volume exists", func(t *testing.T) {
		r := newRig(t)
		r.run.fail["up"] = 1
		r.run.onFail = func() { r.docker.volumes["darkpanel-db-pg1-data"] = true }
		v := r.create(pg1)
		if v.Error == nil || !strings.Contains(v.Error.Message, "run this on the host: HOME= DOCKER_CONFIG=/var/lib/darkpanel/agent/docker-config docker compose --project-directory "+r.treeDir+"/pg1 ") {
			t.Fatalf("change = %s, %+v; want failed with the command that shows why", v.State, v.Error)
		}
		if text, _ := r.treeFile("pg1/compose.yaml"); text == "" {
			t.Error("the command reads files that are gone")
		}
		if want := "; instance pg1 is kept with its data volume: undo this change or remove the instance"; v.Error != nil && !strings.HasSuffix(v.Error.Message, want) {
			t.Errorf("error %q does not say what is left", v.Error.Message)
		}
	})

	t.Run("Compose stops working before anything was started", func(t *testing.T) {
		r := newRig(t)
		im := r.keepImages()
		im.tags[pgRef], im.known[pgFirst] = pgFirst, true
		r.run.fail["up"], r.run.fail["down"] = 1, 1
		if v := r.create(pg1); v.State != core.StateFailed {
			t.Fatalf("create = %s, %+v", v.State, v.Error)
		}
		if text, _ := r.treeFile("pg1/compose.yaml"); text != "" || len(r.instances()) != 0 {
			t.Errorf("the failed create left files (%q) or a record (%v)", text, r.instances())
		}
	})

	t.Run("what is left cannot be removed", func(t *testing.T) {
		r := newRig(t)
		r.run.fail["up"], r.run.fail["down"] = 1, 1
		r.run.onFail = func() { r.docker.up("darkpanel-db-pg1"); delete(r.docker.volumes, "darkpanel-db-pg1-data") }
		v := r.create(pg1)
		if v.Error == nil || v.Error.Code != string(errcode.DockerComposeUnavailable) ||
			!strings.HasSuffix(v.Error.Message, "; what it left could not be removed, so instance pg1 is kept: undo this change or remove the instance") {
			t.Errorf("error = %+v, want what is left", v.Error)
		}
	})

	t.Run("the container never becomes healthy", func(t *testing.T) {
		r := newRig(t)
		r.m.d.healthWait = 30 * time.Millisecond
		r.open()
		r.docker.starting = -1
		v := r.create(pg1)
		if v.State != core.StateFailed || v.Error == nil || !strings.Contains(v.Error.Message, "healthy") {
			t.Fatalf("change = %s, %+v; want failed for the health wait", v.State, v.Error)
		}
		// Its data volume exists now, so the instance stays with it: the
		// volume's superuser password is only in the record.
		if got := r.instances(); len(got) != 1 || !r.docker.has("volume", "darkpanel-db-pg1-data") || !r.docker.has("container", "darkpanel-db-pg1") {
			t.Errorf("instances %v; want pg1 kept with its volume and container", got)
		}
		if len(r.docker.execs) != 0 {
			t.Errorf("a database was created in a container that is not healthy: %+v", r.docker.execs)
		}
		// The failure tells the operator to undo the change, so that works.
		if _, err := r.engine.Undo(context.Background(), rigAdmin, v.ID, nil); err != nil {
			t.Fatalf("undo of the failed create: %v", err)
		}
		if u := r.settled(v.ID, core.StateUndoing); u.State != core.StateReverted {
			t.Fatalf("undo of the failed create ended %s: %+v", u.State, u.Error)
		}
		if len(r.instances()) != 0 || r.docker.has("container", "darkpanel-db-pg1") || !r.docker.has("volume", "darkpanel-db-pg1-data") {
			t.Errorf("after the undo: instances %v; want none, no container and the volume kept", r.instances())
		}
	})

	t.Run("its time is over", func(t *testing.T) {
		r := newRig(t)
		r.m.d.createWait = 50 * time.Millisecond
		r.open()
		r.docker.starting = -1
		v := r.create(pg1)
		if v.State != core.StateFailed || v.Error == nil || v.Error.Code != string(errcode.DeadlineExceeded) ||
			v.Error.Message != "the create did not finish within 50ms; instance pg1 is kept: undo this change or remove the instance" {
			t.Fatalf("change = %s, %+v; want failed, and what became of the instance", v.State, v.Error)
		}
		if got := r.instances(); len(got) != 1 {
			t.Errorf("instances %v; want pg1 kept", got)
		}
	})

	t.Run("a statement fails", func(t *testing.T) {
		r := newRig(t)
		r.docker.execExit = 3
		r.docker.execStderr = `ERROR:  role "app_owner" already exists` + "\nSTATEMENT:  CREATE ROLE app_owner LOGIN PASSWORD '" + rigOwner + "';"
		v := r.create(pg1)
		if v.State != core.StateFailed || v.Error == nil || !strings.Contains(v.Error.Message, "already exists") ||
			v.Error.Code != string(errcode.DatabasesEngineRefused) {
			t.Fatalf("change = %s, %+v; want failed with the statement's error, under the code that keeps it for admins", v.State, v.Error)
		}
		r.wantNowhere(rigOwner, v.Error.Message, v.Error.Cause)
		r.wantNowhere(rigSuper, v.Error.Message, v.Error.Cause)
	})
}

func TestCreateUndoKeepsVolume(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	def, _ := r.reg.Action(refCreate)
	if !def.Spec.UndoStepUp || !def.UndoNeedsStepUp() {
		t.Error("the undo of databases.instance.create needs no step-up")
	}
	pv, err := r.plan(pg1)
	if err != nil {
		t.Fatal(err)
	}
	kept := slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool {
		return strings.Contains(l.Text, "undo") && strings.Contains(l.Text, "keeps the data volume darkpanel-db-pg1-data")
	})
	if !kept {
		t.Errorf("the plan does not say an undo keeps the data volume: %+v", pv.Diff)
	}
	done := r.create(pg1)
	if done.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", done.State, done.Error)
	}
	if err := r.db.Write(ctx, func(tx *sql.Tx) error { return RecordDump(ctx, tx, "pg1", rigT0) }); err != nil {
		t.Fatal(err)
	}

	if _, err := r.engine.Undo(ctx, rigAdmin, done.ID, nil); err != nil {
		t.Fatal(err)
	}
	if v := r.settled(done.ID, core.StateUndoing); v.State != core.StateReverted {
		t.Fatalf("undo ended %s: %+v", v.State, v.Error)
	}
	dir := filepath.Join(r.treeDir, "pg1")
	if got := r.run.vectors(); len(got) != 2 || got[1] != "/usr/bin/docker compose --project-directory "+dir+
		" -p darkpanel-db-pg1 -f "+filepath.Join(dir, "compose.yaml")+" down" {
		t.Errorf("commands = %q, want up then down", got)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the instance's files are still there: %v", err)
	}
	if len(r.instances()) != 0 || r.docker.has("container", "darkpanel-db-pg1") {
		t.Errorf("the undo left a record (%v) or the container", r.instances())
	}
	var dumps int
	if err := r.db.Read().QueryRow("SELECT count(*) FROM databases_dumps").Scan(&dumps); err != nil || dumps != 0 {
		t.Errorf("dump rows after the undo = %d, %v", dumps, err)
	}
	if !r.docker.has("volume", "darkpanel-db-pg1-data") {
		t.Error("the undo removed the data volume")
	}
	if _, err := r.plan(pg1); errcode.From(err).Code != errcode.DatabasesVolumeExists {
		t.Errorf("create over the kept volume: %v, want %s", err, errcode.DatabasesVolumeExists)
	}
	if _, ok := r.docker.networks[compose.DataNetwork]; !ok {
		t.Error("the undo removed the shared network")
	}
}

// stoppedDocker is a host on which systemd waits at Docker's socket.
type stoppedDocker struct{ core.Units }

func (stoppedDocker) State(context.Context, string) (core.UnitState, error) {
	return core.UnitState{LoadState: "loaded", ActiveState: "active", SubState: "listening"}, nil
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
	if len(checks) != 1 || checks[0].ID != "databases.docker" {
		t.Fatalf("preflight = %+v, want the one Docker check", checks)
	}
	err := checks[0].Run(context.Background(), core.Env{Clock: core.SystemClock{}})
	if err == nil || !strings.HasPrefix(err.Error(), "Install Docker to use databases: ") || !strings.Contains(err.Error(), "docker.sock is missing") {
		t.Errorf("preflight = %v, want Install Docker to use databases with the reason", err)
	}
	_, err = r.plan(pg1)
	wantRefusal(t, err, errcode.ModuleUnavailable, "")
	if !strings.Contains(err.Error(), "Install Docker to use databases") {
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
	if out, _, err := r.list(rigViewer); err != nil || out.ComposeIssue == nil || !strings.HasPrefix(out.ComposeIssue.Reason, engine.ComposePlugin+" is owned by uid 1000") {
		t.Errorf("the list with another user's plugin: %+v, %v", out.ComposeIssue, err)
	}

	// The Engine answers and the Compose plugin is missing.
	r.noCompose = true
	err = checks[0].Run(context.Background(), core.Env{Clock: core.SystemClock{}})
	if err == nil || !strings.HasPrefix(err.Error(), "Install the Docker Compose plugin to use databases: "+engine.ComposePlugin+" does not exist") || !strings.Contains(err.Error(), "Run on the host: sudo apt-get install") {
		t.Errorf("preflight without the plugin = %v, want the missing plugin and the command", err)
	}
	_, err = r.plan(pg1)
	wantRefusal(t, err, errcode.ModuleUnavailable, "")
	if !strings.Contains(err.Error(), "Install the Docker Compose plugin to use databases") {
		t.Errorf("refusal without the plugin = %v", err)
	}
}

func TestPasswordsAndLiterals(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		pw, err := newPassword()
		if err != nil {
			t.Fatal(err)
		}
		if len(pw) != 32 || strings.Trim(pw, passwordAlphabet) != "" || seen[pw] {
			t.Fatalf("password %q: want 32 fresh characters of the alphabet", pw)
		}
		seen[pw] = true
		if lit, err := sqlSecret(pw); err != nil || lit != "'"+pw+"'" {
			t.Errorf("sqlSecret(%q) = %q, %v", pw, lit, err)
		}
	}
	for _, bad := range []string{"", "it's", `a\b`, "a b", "a;b", "a\nb"} {
		if lit, err := sqlSecret(bad); err == nil {
			t.Errorf("sqlSecret(%q) = %q, want a refusal", bad, lit)
		}
	}
}

func TestExecSQL(t *testing.T) {
	ctx := context.Background()
	d := newFakeDocker()
	pg := Instance{Name: "pg1", Engine: EnginePostgres, Major: "16", Container: "darkpanel-db-pg1"}
	if _, err := execSQL(ctx, d, pg, "app", "SELECT 1;\n", map[string]string{"b": "2", "a": "x y"}); err != nil {
		t.Fatal(err)
	}
	my := Instance{Name: "my1", Engine: EngineMySQL, Major: "8.4", Container: "darkpanel-db-my1", SuperPassword: rigSuper}
	if _, err := execSQL(ctx, d, my, "shop", "SELECT 1;\n", nil); err != nil {
		t.Fatal(err)
	}
	want := []execCall{
		{Container: "darkpanel-db-pg1", User: "postgres", Env: []string{pinned16}, Stdin: "SELECT 1;\n",
			Cmd: []string{"psql", "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", "app", "-v", "a=x y", "-v", "b=2"}},
		{Container: "darkpanel-db-my1", Env: []string{"MYSQL_PWD=" + rigSuper}, Stdin: "SELECT 1;\n",
			Cmd: []string{"mysql", "--batch", "--skip-column-names", "-u", "root", "shop"}},
	}
	if !reflect.DeepEqual(d.execs, want) {
		t.Errorf("execs =\n%+v\nwant\n%+v", d.execs, want)
	}
	if _, err := execSQL(ctx, d, my, "", "SELECT 1;", map[string]string{"a": "1"}); err == nil {
		t.Error("a MySQL statement took psql variables")
	}
	if _, err := execSQL(ctx, d, Instance{Engine: "mariadb"}, "", "SELECT 1;", nil); err == nil {
		t.Error("an unknown engine ran a statement")
	}
	// A PostgreSQL script that holds a secret first stops the server from
	// logging statements, so a failing one never reaches the container log.
	d.execs = nil
	if _, err := execScript(ctx, d, pg, "", "ALTER ROLE x PASSWORD 'p';\n", nil, "p"); err != nil {
		t.Fatal(err)
	}
	if _, err := execScript(ctx, d, my, "", "ALTER USER x IDENTIFIED BY 'p';\n", nil, "p"); err != nil {
		t.Fatal(err)
	}
	wantQuiet := "SET log_statement = 'none'; SET log_min_duration_statement = -1; SET log_min_error_statement = 'panic';\n"
	if pgUnlogged != wantQuiet || d.execs[0].Stdin != wantQuiet+"ALTER ROLE x PASSWORD 'p';\n" || d.execs[1].Stdin != "ALTER USER x IDENTIFIED BY 'p';\n" {
		t.Errorf("secret scripts read %q and %q; want the PostgreSQL one after %q and the MySQL one as it is", d.execs[0].Stdin, d.execs[1].Stdin, wantQuiet)
	}
	d.execExit, d.execStderr = 1, "ERROR 1045 (28000): Access denied, MYSQL_PWD="+rigSuper
	_, err := execSQL(ctx, d, my, "", "SELECT 1;", nil)
	if err == nil || !strings.Contains(err.Error(), "Access denied") || strings.Contains(err.Error(), rigSuper) {
		t.Errorf("a failed statement answered %v, want its error without the superuser password", err)
	}
}

func TestRecordDump(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	for _, at := range []time.Time{rigT0, rigT0.Add(time.Hour)} {
		if err := r.db.Write(ctx, func(tx *sql.Tx) error { return RecordDump(ctx, tx, "pg1", at) }); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var at string
	if err := r.db.Read().QueryRow("SELECT count(*), max(at) FROM databases_dumps WHERE instance = 'pg1'").Scan(&n, &at); err != nil ||
		n != 1 || at != "2026-12-07T13:00:00.000000000Z" {
		t.Errorf("dump rows = %d at %s, %v; want the one newest", n, at, err)
	}
}

func TestLockKeys(t *testing.T) {
	keys, err := instanceLockKeys(json.RawMessage(`{"name":"pg1","engine":"postgres"}`))
	if err != nil || !slices.Equal(keys, []string{"compose:darkpanel-db-pg1"}) {
		t.Errorf("lock keys = %v, %v", keys, err)
	}
	for _, bad := range []string{`{"name":"../x"}`, `{"name":""}`, `{}`, `[]`} {
		if keys, err := instanceLockKeys(json.RawMessage(bad)); err == nil {
			t.Errorf("lock keys of %s = %v, want a refusal", bad, keys)
		}
	}
}

// TestComposeVectorsPassTheExecRule runs the module's two Compose vectors
// through the agent's production exec allowlist.
func TestComposeVectorsPassTheExecRule(t *testing.T) {
	p := module{d: deps{treeDir: TreeDir}}.project("pg1")
	for _, verb := range [][]string{{"up", "-d", "--no-build"}, {"down"}} {
		args := p.Args(verb...)
		matched := false
		for _, rule := range platform.ProductionRules() {
			if rule.Path == update.DockerPath && rule.Match(args) == nil {
				matched = true
			}
		}
		if !matched {
			t.Errorf("no production exec rule allows %s %v", update.DockerPath, args)
		}
	}
}

func TestRemoveForgetsAutoAttempt(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	if done := r.create(pg1); done.State != core.StateCompleted {
		t.Fatalf("create ended %s: %+v", done.State, done.Error)
	}
	for _, p := range []string{"darkpanel-db-pg1", "darkpanel-db-pg2"} {
		if err := autoupdate.RecordAttempt(ctx, r.db, autoupdate.Attempt{Project: p, Digest: "sha256:d", Result: autoupdate.Failed}); err != nil {
			t.Fatal(err)
		}
	}
	r.completed(refRemove, RemoveInput{Name: "pg1"}, "pg1")
	if ok, err := autoupdate.Attempted(ctx, r.db, "darkpanel-db-pg1", "sha256:d"); err != nil || ok {
		t.Errorf("pg1's attempt after its removal: %t, %v", ok, err)
	}
	if ok, _ := autoupdate.Attempted(ctx, r.db, "darkpanel-db-pg2", "sha256:d"); !ok {
		t.Error("the removal of pg1 forgot pg2's attempt")
	}
}
