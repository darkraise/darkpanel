package registryauth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var rigStart = time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)

// rig is a host that several processes of an agent work on: one database file
// and one directory in the place of engine.DockerConfigDir.
type rig struct {
	t     *testing.T
	dir   string
	path  string
	clock *coretest.FakeClock
}

func newRig(t *testing.T) *rig {
	t.Helper()
	root := t.TempDir()
	r := &rig{t: t, dir: filepath.Join(root, "docker-config"), path: filepath.Join(root, "agent.db"), clock: coretest.NewFakeClock(rigStart)}
	db, err := store.Open(t.Context(), r.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	set, err := store.CoreMigrations(store.SideAgent)
	if err != nil {
		t.Fatal(err)
	}
	res, err := store.Migrate(t.Context(), db, store.MigrateOptions{Side: store.SideAgent, BinaryVersion: "test",
		BackupRoot: filepath.Join(root, "backups"), Keep: 5, Now: rigStart}, set, []store.MigrationSet{{Module: "docker", FS: os.DirFS("../migrations/agent")}})
	if err != nil || len(res.Failed) > 0 {
		t.Fatalf("migrate: %+v, %v", res, err)
	}
	return r
}

// process is one process of the agent: its connection to the database, its
// file writer and its sign-ins. before, when set, runs ahead of each look at
// the host.
type process struct {
	*Host
	engine *fakeEngine
	files  *movedFiles
	log    *bytes.Buffer
	before func(path string)
}

func (r *rig) process() *process {
	r.t.Helper()
	db, err := store.Open(r.t.Context(), r.path)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = db.Close() })
	p := &process{engine: &fakeEngine{}, log: &bytes.Buffer{}}
	p.files = &movedFiles{dir: r.dir, Files: platform.NewFiles(platform.FilesConfig{
		Owned:     map[string][]core.OwnedPath{"docker": {{Path: r.dir, Kind: core.OwnedManagedDir, Pattern: `^config\.json$`}}},
		Ownership: platform.NewOwnership(db), Clock: r.clock, TestMode: true,
	})}
	moved := func(path string) string {
		if p.before != nil {
			p.before(path)
		}
		return r.dir + strings.TrimPrefix(path, engine.DockerConfigDir)
	}
	env := core.Env{DB: db, Files: p.files, Sealer: coretest.Sealer{}, Clock: r.clock, Log: slog.New(slog.NewTextHandler(p.log, nil))}
	p.Host = New(env, p.engine, func(path string) (fs.FileInfo, error) { return os.Lstat(moved(path)) },
		func(path string) ([]byte, error) { return os.ReadFile(moved(path)) }) //nolint:gosec // G304: the test's own directory
	return p
}

// movedFiles is the agent's file writer with the directory somewhere else and
// files that belong to whoever runs the test. before holds what runs once ahead
// of a method, fail the methods that do nothing but fail, and late those that
// fail after they did their work.
type movedFiles struct {
	*platform.Files
	dir        string
	before     map[string]func()
	fail, late map[string]error
}

func (f *movedFiles) call(method string, do func() error) error {
	if first := f.before[method]; first != nil {
		delete(f.before, method)
		first()
	}
	if err := f.fail[method]; err != nil {
		return err
	}
	return errors.Join(do(), f.late[method])
}

func (f *movedFiles) MakeDir(ctx context.Context, module, _ string) error {
	return f.call("MakeDir", func() error { return f.Files.MakeDir(ctx, module, f.dir) })
}

func (f *movedFiles) WriteManaged(ctx context.Context, module, _, name string, data []byte, mode fs.FileMode, _, _ int) error {
	return f.call("WriteManaged", func() error {
		return f.Files.WriteManaged(ctx, module, f.dir, name, data, mode, os.Geteuid(), os.Getegid())
	})
}

func (f *movedFiles) RemoveManaged(ctx context.Context, module, _, name string) error {
	return f.call("RemoveManaged", func() error { return f.Files.RemoveManaged(ctx, module, f.dir, name) })
}

func (f *movedFiles) SweepManaged(ctx context.Context, module, _, name string) error {
	return f.call("SweepManaged", func() error { return f.Files.SweepManaged(ctx, module, f.dir, name) })
}

func (f *movedFiles) Owns(ctx context.Context, module, _ string) (bool, error) {
	return f.Files.Owns(ctx, module, f.dir)
}

// fakeEngine answers CheckAuth with answer and keeps what it was asked.
type fakeEngine struct {
	mu     sync.Mutex
	asked  []dockerapi.RegistryAuth
	answer func(ctx context.Context, auth dockerapi.RegistryAuth) error
}

func (e *fakeEngine) CheckAuth(ctx context.Context, auth dockerapi.RegistryAuth) error {
	e.mu.Lock()
	e.asked = append(e.asked, auth)
	answer := e.answer
	e.mu.Unlock()
	if answer == nil {
		return nil
	}
	return answer(ctx, auth)
}

func ok(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// login is a sign-in to registry whose password names it.
func login(registry, state string) Login {
	at := rigStart.Add(-48 * time.Hour)
	return Login{Registry: registry, Username: "acme", Password: "pw of " + registry, Tag: "tag of " + registry, State: state,
		SetAt: at, StateAt: at, AskedAt: at, UsableSince: at}
}

// put stores the sign-ins without a look at the file.
func (p *process) put(t *testing.T, logins ...Login) {
	t.Helper()
	for _, l := range logins {
		ok(t, p.Put(t.Context(), l))
	}
}

// states is the state of each sign-in as the list shows it.
func (p *process) states(t *testing.T) map[string]string {
	t.Helper()
	logins, err := p.List(t.Context())
	ok(t, err)
	out := map[string]string{}
	for _, l := range logins {
		out[l.Registry] = l.State
	}
	return out
}

// spoil replaces the sealed password of registry with one that does not open.
func (p *process) spoil(t *testing.T, registry string) {
	t.Helper()
	p.exec(t, "UPDATE docker_registry_logins SET password_ct = x'00' WHERE registry = ?", registry)
}

func (p *process) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	ok(t, p.env.DB.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), query, args...)
		return err
	}))
}

// entries is what the file holds: the password by the key of its registry, nil
// for a missing file, and empty for noEntry.
func (r *rig) entries() map[string]string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, "config.json"))
	if os.IsNotExist(err) {
		return nil
	}
	ok(r.t, err)
	var config struct {
		Auths map[string]struct{ Auth string }
	}
	ok(r.t, json.Unmarshal(data, &config))
	out := map[string]string{}
	for key, e := range config.Auths {
		if key == noRegistry {
			continue
		}
		plain, err := base64.StdEncoding.DecodeString(e.Auth)
		ok(r.t, err)
		user, password, _ := strings.Cut(string(plain), ":")
		if user != "acme" {
			r.t.Errorf("the entry for %s is of user %q", key, user)
		}
		out[key] = password
	}
	return out
}

// text is the file as it is, "" for a missing one.
func (r *rig) text() string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, "config.json"))
	if !os.IsNotExist(err) {
		ok(r.t, err)
	}
	return string(data)
}

// write puts a file in the directory as root does by hand.
func (r *rig) write(text string) {
	r.t.Helper()
	ok(r.t, os.MkdirAll(r.dir, 0o700))
	ok(r.t, os.WriteFile(filepath.Join(r.dir, "config.json"), []byte(text), 0o600))
}
