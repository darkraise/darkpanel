package install

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/secret"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/platform"
)

// demoModule owns a file, a block of a shared file, a directory, a unit and
// a user, and has an uninstall step without options that records what it saw.
type demoModule struct {
	l     Layout
	calls []string
	opts  []map[string]string
}

func (m *demoModule) paths() (conf, hosts, data, unit string) {
	return filepath.Join(m.l.ConfigDir, "..", "demo.conf"), filepath.Join(m.l.ConfigDir, "..", "hosts"),
		filepath.Join(m.l.DataDir, "..", "demo-data"), m.l.UnitPath("demo.service")
}

func (m *demoModule) Manifest() core.Manifest {
	conf, hosts, data, unit := m.paths()
	return core.Manifest{ID: "demo", Version: 1, OwnedPaths: []core.OwnedPath{
		{Path: filepath.Clean(conf), Kind: core.OwnedFile},
		{Path: filepath.Clean(hosts), Kind: core.OwnedBlock, BlockIDs: []string{"names"}},
		{Path: filepath.Clean(data), Kind: core.OwnedDir},
		{Path: unit, Kind: core.OwnedUnit},
		{Path: "demo", Kind: core.OwnedUser},
	}}
}

func (m *demoModule) UninstallOptions() []core.UninstallOption { return nil }

func (m *demoModule) Uninstall(_ context.Context, env core.Env, keepData bool, opts map[string]string) error {
	m.opts = append(m.opts, opts)
	_, hosts, _, _ := m.paths()
	b, err := os.ReadFile(filepath.Clean(hosts))
	if err != nil {
		return err
	}
	m.calls = append(m.calls, "uninstall keepData="+map[bool]string{true: "true", false: "false"}[keepData]+
		" block present="+map[bool]string{true: "yes", false: "no"}[strings.Contains(string(b), "demo-name")]+
		" env="+map[bool]string{true: "complete", false: "incomplete"}[env.DB != nil && env.Files != nil && env.Sealer != nil])
	return nil
}

var _ core.Uninstaller = (*demoModule)(nil)

// installHost installs role on a fresh test host, puts the binary and its
// link where install.sh would, and lets the demo module write its paths.
func installHost(t *testing.T, role Role) (*testHost, *demoModule) {
	t.Helper()
	h := newTestHost(t)
	ctx := context.Background()
	cfg := h.config(role)
	if role == RoleAgent {
		cfg.Token = "dpe1.t"
	}
	if err := Install(ctx, cfg); err != nil {
		t.Fatalf("Install: %v", err)
	}
	p := h.layout.Paths
	if err := os.WriteFile(p.Binary(), []byte("binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.PrevBinary(), []byte("previous"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p.Binary(), p.BinaryLink); err != nil {
		t.Fatal(err)
	}
	m := &demoModule{l: h.layout}
	conf, hosts, data, unit := m.paths()
	if err := os.WriteFile(filepath.Clean(hosts), []byte("127.0.0.1 localhost\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, p.AgentDB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	own := platform.NewOwnership(db)
	files := platform.NewFiles(platform.FilesConfig{
		Owned: platform.OwnedPaths([]core.Manifest{m.Manifest()}), Ownership: own, Clock: h.clock, TestMode: true,
	})
	if err := files.WriteFile(ctx, "demo", filepath.Clean(conf), []byte("x=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := files.ReplaceBlock(ctx, "demo", filepath.Clean(hosts), "names", []byte("10.0.0.1 demo-name\n")); err != nil {
		t.Fatal(err)
	}
	for _, e := range []core.OwnedEntry{
		{Path: filepath.Clean(data), Module: "demo", Kind: core.OwnedDir, CreatedAt: installTime},
		{Path: unit, Module: "demo", Kind: core.OwnedUnit, CreatedAt: installTime},
		{Path: "demo", Module: "demo", Kind: core.OwnedUser, CreatedAt: installTime},
	} {
		if err := own.Record(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(filepath.Clean(data), "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unit, []byte("[Service]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.users.users["demo"] = [2]int{991, 991}
	h.systemd.calls = nil
	h.runner.cmds = nil
	return h, m
}

func (h *testHost) uninstallConfig(m *demoModule, keepData bool) UninstallConfig {
	return UninstallConfig{
		Layout: h.layout, KeepData: keepData, Modules: []core.Module{m}, Systemd: h.systemd, Exec: h.runner, Users: h.users,
		Clock: h.clock, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), FilesTestMode: true,
		PollInterval: time.Millisecond, StopTimeout: time.Second,
	}
}

func exists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func runUninstall(t *testing.T, cfg UninstallConfig) (string, error) {
	t.Helper()
	u, err := PlanUninstall(context.Background(), cfg)
	if err != nil {
		t.Fatalf("PlanUninstall: %v", err)
	}
	var out bytes.Buffer
	err = u.Run(context.Background(), &out)
	return out.String(), err
}

func TestUninstallRemovesEverything(t *testing.T) {
	h, m := installHost(t, RoleController)
	out, err := runUninstall(t, h.uninstallConfig(m, false))
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	l, p := h.layout, h.layout.Paths
	conf, hosts, data, unit := m.paths()
	for _, path := range []string{
		l.DataDir, l.ConfigDir, p.BinaryDir, p.BinaryLink, filepath.Clean(conf), filepath.Clean(data), unit,
		filepath.Join(l.UnitDir, DropInDir), l.UnitPath("darkpanel-controller.service"), l.UnitPath("darkpanel-agent.service"),
		l.UnitPath("darkpanel-rollback.service"), l.UnitPath(RecoverUnit), l.UnitPath(RestartUnit),
	} {
		if exists(t, path) {
			t.Errorf("%s is left", path)
		}
	}
	if got := string(readBytes(t, filepath.Clean(hosts))); got != "127.0.0.1 localhost\n" {
		t.Errorf("hosts holds %q, want only the line Darkpanel did not write", got)
	}
	if want := []string{"uninstall keepData=false block present=yes env=complete"}; !reflect.DeepEqual(m.calls, want) {
		t.Errorf("module steps %v, want %v", m.calls, want)
	}
	if got, want := h.runner.commands(), []string{"/usr/sbin/userdel darkpanel", "/usr/sbin/userdel demo"}; !reflect.DeepEqual(got, want) {
		t.Errorf("commands %v, want %v", got, want)
	}
	want := []string{
		"Stop darkpanel-restart.service", "Stop darkpanel-controller.service", "Stop darkpanel-agent.service", "Stop darkpanel-rollback.service",
		"Disable darkpanel-restart.service darkpanel-controller.service darkpanel-agent.service darkpanel-rollback.service darkpanel-update-recover.service",
		"Stop demo.service", "Disable demo.service", "Reload",
	}
	if got := h.systemd.recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("systemd calls\n got %v\nwant %v", got, want)
	}
	for _, step := range []string{"barrier:", "services:", "agent lock:", "modules:", "marked blocks:", "files:", "units:", "binary:", "data:"} {
		if !strings.Contains(out, "\n"+step) && !strings.HasPrefix(out, step) {
			t.Errorf("output lacks the step %s:\n%s", step, out)
		}
	}
}

func TestUninstallAgentRole(t *testing.T) {
	h, m := installHost(t, RoleAgent)
	h.systemd.missing["darkpanel-controller.service"] = true
	if out, err := runUninstall(t, h.uninstallConfig(m, false)); err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if exists(t, h.layout.DataDir) || exists(t, h.layout.Paths.BinaryDir) || exists(t, h.layout.UnitPath("darkpanel-agent.service")) {
		t.Error("the agent role's paths are left")
	}
	if got := h.systemd.recorded(); len(got) < 2 || got[0] != "Stop darkpanel-restart.service" || got[1] != "Stop darkpanel-agent.service" {
		t.Fatalf("systemd calls %v, want the restarts and the agent stopped first; the controller unit does not exist", got)
	}
	if got := h.runner.commands(); !reflect.DeepEqual(got, []string{"/usr/sbin/userdel demo"}) {
		t.Errorf("commands %v: the agent role has no darkpanel user to remove", got)
	}
}

func TestUninstallKeepDataThenReinstall(t *testing.T) {
	h, m := installHost(t, RoleController)
	p := h.layout.Paths
	key, err := secret.LoadOrCreateKey(p.AgentKey)
	if err != nil {
		t.Fatal(err)
	}
	sealer, err := secret.NewSealer(key)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := sealer.Seal("test", []byte("kept secret"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	db, err := store.Open(ctx, p.AgentDB())
	if err != nil {
		t.Fatal(err)
	}
	err = db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO core_meta (key, value) VALUES ('test_sealed', ?)`, hex.EncodeToString(sealed))
		return err
	})
	if cerr := db.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	controllerKey := readBytes(t, p.ControllerKey)

	if out, err := runUninstall(t, h.uninstallConfig(m, true)); err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	for _, path := range []string{p.AgentDB(), p.AgentKey, p.ControllerKey, p.ControllerDir, p.UpdateDir, p.AgentTLSCurrent()} {
		if !exists(t, path) {
			t.Errorf("--keep-data removed %s", path)
		}
	}
	for _, path := range []string{p.BinaryDir, p.BinaryLink, h.layout.UnitPath("darkpanel-agent.service")} {
		if exists(t, path) {
			t.Errorf("--keep-data kept %s", path)
		}
	}
	if len(h.runner.commands()) != 0 {
		t.Errorf("--keep-data ran %v; every user is kept", h.runner.commands())
	}
	if want := []string{"uninstall keepData=true block present=yes env=complete"}; !reflect.DeepEqual(m.calls, want) {
		t.Errorf("module steps %v, want %v", m.calls, want)
	}

	if err := Install(ctx, h.config(RoleController)); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if !bytes.Equal(readBytes(t, p.ControllerKey), controllerKey) {
		t.Error("the reinstall replaced the controller key")
	}
	key, err = secret.LoadOrCreateKey(p.AgentKey)
	if err != nil {
		t.Fatal(err)
	}
	if sealer, err = secret.NewSealer(key); err != nil {
		t.Fatal(err)
	}
	// The kept key opens what the kept database holds.
	if db, err = store.Open(ctx, p.AgentDB()); err != nil {
		t.Fatal(err)
	}
	var stored string
	err = db.Read().QueryRowContext(ctx, `SELECT value FROM core_meta WHERE key = 'test_sealed'`).Scan(&stored)
	if cerr := db.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatalf("the kept agent.db lost its row: %v", err)
	}
	if sealed, err = hex.DecodeString(stored); err != nil {
		t.Fatal(err)
	}
	if plain, err := sealer.Open("test", sealed); err != nil || string(plain) != "kept secret" {
		t.Errorf("the kept agent key opens %q, %v", plain, err)
	}
	// --keep-data keeps every user, so the module's user stays recorded.
	want := append(wantManifest(h.layout, RoleController), "user demo (module demo)")
	if got := manifest(t, h.layout); !reflect.DeepEqual(got, want) {
		t.Errorf("manifest after the reinstall\n got %v\nwant %v", got, want)
	}
	if len(h.agent.tokens) != 1 {
		t.Errorf("the reinstall enrolled again (%v); the kept credentials were valid", h.agent.tokens)
	}
}

func TestUninstallKeepDataKeepsModuleData(t *testing.T) {
	h, m := installHost(t, RoleController)
	ctx := context.Background()
	db, err := store.Open(ctx, h.layout.Paths.AgentDB())
	if err != nil {
		t.Fatal(err)
	}
	err = platform.NewOwnership(db).Record(ctx, core.OwnedEntry{
		Path: filepath.Join(h.layout.DataDir, "demo"), Module: "demo", Kind: core.OwnedDir, CreatedAt: installTime,
	})
	if cerr := db.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(h.layout.DataDir, "demo", "sub")
	if err := os.MkdirAll(kept, 0o700); err != nil {
		t.Fatal(err)
	}
	if out, err := runUninstall(t, h.uninstallConfig(m, true)); err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if !exists(t, kept) {
		t.Errorf("--keep-data removed the module's %s", kept)
	}
	conf, _, _, _ := m.paths()
	if exists(t, filepath.Clean(conf)) {
		t.Errorf("--keep-data kept the module's %s, which is outside the data directory", filepath.Clean(conf))
	}
}

func TestUninstallRefusesARunningAgent(t *testing.T) {
	h, m := installHost(t, RoleController)
	lock := filepath.Join(h.layout.Paths.AgentDir, AgentLockName)
	fd, err := unix.Open(lock, unix.O_RDWR|unix.O_CREAT|unix.O_CLOEXEC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	_, err = runUninstall(t, h.uninstallConfig(m, false))
	if err == nil || !strings.Contains(err.Error(), "an agent still runs") ||
		!strings.Contains(err.Error(), "not run: modules, marked blocks, files, units, binary, data") {
		t.Fatalf("Run = %v, want a refusal naming the steps not run", err)
	}
	if !exists(t, h.layout.Paths.Binary()) || len(m.calls) != 0 {
		t.Error("a refused uninstall removed something")
	}
}

func TestUninstallStopsAtAFailedStepAndResumes(t *testing.T) {
	h, m := installHost(t, RoleController)
	h.systemd.failOn("Reload", errors.New("bus gone"))
	_, err := runUninstall(t, h.uninstallConfig(m, false))
	if err == nil || !strings.Contains(err.Error(), "units: bus gone; not run: binary, data") {
		t.Fatalf("Run = %v", err)
	}
	if !exists(t, h.layout.Paths.Binary()) || !exists(t, h.layout.Paths.AgentDB()) {
		t.Fatal("the steps after the failure ran")
	}
	if !exists(t, h.layout.Paths.AgentKey) {
		t.Fatal("the failed run removed the agent key, which the resumed module steps need")
	}
	h.systemd.failOn("Reload", nil)
	if out, err := runUninstall(t, h.uninstallConfig(m, false)); err != nil {
		t.Fatalf("second Run: %v\n%s", err, out)
	}
	if exists(t, h.layout.DataDir) || exists(t, h.layout.Paths.BinaryDir) {
		t.Error("the second run left data or the binary")
	}
	want := []string{"uninstall keepData=false block present=yes env=complete", "uninstall keepData=false block present=no env=complete"}
	if !reflect.DeepEqual(m.calls, want) {
		t.Errorf("module steps %v, want %v", m.calls, want)
	}
}

func TestUninstallPassesOptionsMap(t *testing.T) {
	h, m := installHost(t, RoleController)
	if out, err := runUninstall(t, h.uninstallConfig(m, false)); err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if len(m.opts) != 1 || m.opts[0] == nil || len(m.opts[0]) != 0 {
		t.Errorf("the module step got options %v, want one empty, non-nil map", m.opts)
	}
}

func TestUninstallResumeWithoutAgentKeySkipsModules(t *testing.T) {
	h, m := installHost(t, RoleController)
	h.systemd.failOn("Reload", errors.New("bus gone"))
	if _, err := runUninstall(t, h.uninstallConfig(m, false)); err == nil {
		t.Fatal("the first Run succeeded")
	}
	if err := os.Remove(h.layout.Paths.AgentKey); err != nil {
		t.Fatal(err)
	}
	h.systemd.failOn("Reload", nil)
	out, err := runUninstall(t, h.uninstallConfig(m, false))
	if err != nil {
		t.Fatalf("second Run: %v\n%s", err, out)
	}
	if want := []string{"uninstall keepData=false block present=yes env=complete"}; !reflect.DeepEqual(m.calls, want) {
		t.Errorf("module steps %v, want %v: without the agent key no module step runs", m.calls, want)
	}
	if !strings.Contains(out, "modules: no agent key") {
		t.Errorf("output %s does not say the module steps were skipped", out)
	}
}

func TestUninstallWaitsForServicesToStop(t *testing.T) {
	h, m := installHost(t, RoleController)
	h.systemd.stuck["darkpanel-agent.service"] = true
	cfg := h.uninstallConfig(m, false)
	cfg.StopTimeout = 20 * time.Millisecond
	_, err := runUninstall(t, cfg)
	if err == nil || !strings.Contains(err.Error(), "darkpanel-agent.service is still active") {
		t.Fatalf("Run = %v, want the stop wait to fail", err)
	}
	if !exists(t, h.layout.Paths.AgentDB()) {
		t.Error("the run went on after a service did not stop")
	}
}

func TestUninstallWithoutAgentDatabase(t *testing.T) {
	h := newTestHost(t)
	l := h.layout
	unit := l.UnitPath("darkpanel-agent.service")
	for _, path := range []string{l.Paths.Binary(), unit} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runUninstall(t, h.uninstallConfig(&demoModule{l: l}, false))
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if exists(t, l.Paths.BinaryDir) || exists(t, unit) {
		t.Error("the binary or the unit is left")
	}
	if !strings.Contains(out, "modules: no agent database") {
		t.Errorf("output %s does not say the module steps were skipped", out)
	}
}

func TestDescribeUninstall(t *testing.T) {
	h, m := installHost(t, RoleController)
	u, err := PlanUninstall(context.Background(), h.uninstallConfig(m, true))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = u.Close() }()
	var out bytes.Buffer
	u.Describe(&out)
	conf, hosts, _, _ := m.paths()
	for _, want := range []string{
		"1. barrier", "2. services", "9. data", "keep " + h.layout.DataDir, "file " + filepath.Clean(conf) + ", of module demo",
		"block " + filepath.Clean(hosts) + " (block names), of module demo", "unit " + h.layout.DropInPath() + ", of module core",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("plan lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "file "+h.layout.Paths.AgentKey) {
		t.Errorf("the --keep-data plan removes the agent key:\n%s", out.String())
	}
	u2, err := PlanUninstall(context.Background(), h.uninstallConfig(m, false))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = u2.Close() }()
	var full bytes.Buffer
	u2.Describe(&full)
	if want := "remove the users, then " + h.layout.DataDir + " except agent.db, then " + h.layout.ConfigDir +
		" with the agent key, and agent.db last"; !strings.Contains(full.String(), want) {
		t.Errorf("plan lacks %q:\n%s", want, full.String())
	}
}

// lossModule tells what goes with the databases it is handed.
type lossModule struct{ err error }

func (lossModule) Manifest() core.Manifest { return core.Manifest{ID: "loss", Version: 1} }

func (m lossModule) LostWithData(ctx context.Context, agent, controller *sql.DB) ([]string, error) {
	if m.err != nil {
		return nil, m.err
	}
	var out []string
	for side, db := range map[string]*sql.DB{"agent": agent, "controller": controller} {
		if db == nil {
			continue
		}
		var tables int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name = 'core_migrations'`).Scan(&tables); err != nil {
			return nil, err
		}
		if _, err := db.ExecContext(ctx, `CREATE TABLE written (x)`); err == nil {
			return nil, errors.New("the database can be written")
		}
		out = append(out, fmt.Sprintf("lost with the %s's database: %d", side, tables))
	}
	return out, nil
}

// The plan says what nobody can get back once the databases are gone, which
// planning it does not touch.
func TestUninstallPlanSaysWhatIsLost(t *testing.T) {
	for _, role := range []Role{RoleController, RoleAgent} {
		t.Run(string(role), func(t *testing.T) {
			h, m := installHost(t, role)
			p := h.layout.Paths
			if role == RoleController {
				db, err := store.Open(context.Background(), p.ControllerDB())
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.Writer().Exec(`CREATE TABLE core_migrations (x)`)
				if err := errors.Join(err, db.Close()); err != nil {
					t.Fatal(err)
				}
				if os.Geteuid() == 0 {
					if err := os.Chown(p.ControllerDB(), 65534, 65534); err != nil {
						t.Fatal(err)
					}
				}
			}
			plan := func(keepData bool, loss lossModule) string {
				t.Helper()
				cfg := h.uninstallConfig(m, keepData)
				cfg.Modules = append(cfg.Modules, loss)
				u, err := PlanUninstall(context.Background(), cfg)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = u.Close() }()
				var out bytes.Buffer
				u.Describe(&out)
				_, data, _ := strings.Cut(out.String(), ". data\n")
				return data
			}
			if got := plan(false, lossModule{}); !strings.Contains(got, "lost with the agent's database: 1") ||
				strings.Contains(got, "lost with the controller's database: 1") != (role == RoleController) {
				t.Errorf("the data step says\n%s\nwant what is lost with each database of the host", got)
			}
			if got := plan(true, lossModule{}); strings.Contains(got, "lost") {
				t.Errorf("with --keep-data the data step says\n%s", got)
			}
			if got := plan(false, lossModule{errors.New("no such table")}); !strings.Contains(got, "module loss could not tell what is lost with its data: no such table") {
				t.Errorf("the data step says\n%s\nwant that it is not known", got)
			}
			// The controller goes on when the plan is not wanted, so the files
			// SQLite put beside its database are its own.
			if role == RoleController {
				for _, suffix := range []string{"-wal", "-shm"} {
					var db, beside unix.Stat_t
					if err := errors.Join(unix.Stat(p.ControllerDB(), &db), unix.Stat(p.ControllerDB()+suffix, &beside)); err != nil && !errors.Is(err, fs.ErrNotExist) {
						t.Fatal(err)
					} else if err == nil && beside.Uid != db.Uid {
						t.Errorf("controller.db%s belongs to %d, want %d as controller.db", suffix, beside.Uid, db.Uid)
					}
				}
			}
		})
	}
}

// kindsModule declares a managed directory outside the data directory and one
// inside it, a service directory with the subdirectory certs, a unit, a
// restore file and a kernel parameter.
type kindsModule struct{ l Layout }

func (m kindsModule) paths() (outside, inside, svc, unit, restore string) {
	etc := filepath.Dir(m.l.ConfigDir)
	return filepath.Join(etc, "kinds-debs"), filepath.Join(m.l.DataDir, "kinds-tokens"), filepath.Join(etc, "kinds-svc"),
		m.l.UnitPath("darkpanel-kinds.service"), filepath.Join(etc, "kinds.rules")
}

func (m kindsModule) Manifest() core.Manifest {
	outside, inside, svc, unit, restore := m.paths()
	return core.Manifest{ID: "kinds", Version: 1, OwnedPaths: []core.OwnedPath{
		{Path: outside, Kind: core.OwnedManagedDir},
		{Path: inside, Kind: core.OwnedManagedDir},
		{Path: svc, Kind: core.OwnedServiceDir, User: "kinds", Subdirs: []string{"certs"}},
		{Path: unit, Kind: core.OwnedUnit},
		{Path: restore, Kind: core.OwnedRestore},
		{Path: "net/ipv4/ip_forward", Kind: core.OwnedSysctl, Pattern: `^[01]$`},
	}}
}

// kindsInstall lets kindsModule write its paths on h, as its actions would:
// two files in each managed directory, the service directory with a
// certificate, the unit file and the restore file.
func kindsInstall(t *testing.T, h *testHost) kindsModule {
	t.Helper()
	ctx := context.Background()
	m := kindsModule{l: h.layout}
	outside, inside, svc, unit, restore := m.paths()
	db, err := store.Open(ctx, h.layout.Paths.AgentDB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	uid, gid := os.Geteuid(), os.Getegid()
	files := platform.NewFiles(platform.FilesConfig{
		Owned: platform.OwnedPaths([]core.Manifest{m.Manifest()}), Ownership: platform.NewOwnership(db), Clock: h.clock,
		TestMode: true, LookupUser: func(string) (int, int, error) { return uid, gid, nil },
	})
	for _, dir := range []string{outside, inside} {
		for _, name := range []string{"a.token", "b.token"} {
			if err := files.WriteManaged(ctx, "kinds", dir, name, []byte(name), 0o600, uid, gid); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := files.EnsureServiceDir(ctx, "kinds", svc); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(svc, "certs", "a.crt"), []byte("cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := files.WriteFile(ctx, "kinds", unit, []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(restore, []byte("rules\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return m
}

// kindsConfig is h's uninstall with the demo module and kindsModule.
func kindsConfig(h *testHost, m *demoModule, km kindsModule, keepData bool) UninstallConfig {
	cfg := h.uninstallConfig(m, keepData)
	cfg.Modules = append(cfg.Modules, km)
	return cfg
}

func TestUninstallRemovesManagedDirs(t *testing.T) {
	h, m := installHost(t, RoleController)
	km := kindsInstall(t, h)
	outside, inside, _, _, _ := km.paths()
	u, err := PlanUninstall(context.Background(), kindsConfig(h, m, km, false))
	if err != nil {
		t.Fatal(err)
	}
	var plan bytes.Buffer
	u.Describe(&plan)
	_ = u.Close()
	for _, dir := range []string{outside, inside} {
		if want := "managed-dir " + dir + ", of module kinds"; !strings.Contains(plan.String(), want) {
			t.Errorf("plan lacks %q:\n%s", want, plan.String())
		}
	}
	if out, err := runUninstall(t, kindsConfig(h, m, km, false)); err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	for _, dir := range []string{outside, inside} {
		if exists(t, dir) {
			t.Errorf("%s is left", dir)
		}
	}

	h, m = installHost(t, RoleController)
	km = kindsInstall(t, h)
	outside, inside, _, _, _ = km.paths()
	if out, err := runUninstall(t, kindsConfig(h, m, km, true)); err != nil {
		t.Fatalf("Run with --keep-data: %v\n%s", err, out)
	}
	if exists(t, outside) {
		t.Errorf("--keep-data kept %s, which is outside the data directory", outside)
	}
	for _, name := range []string{"a.token", "b.token"} {
		if !exists(t, filepath.Join(inside, name)) {
			t.Errorf("--keep-data removed %s from %s", name, inside)
		}
	}
	got := manifest(t, h.layout)
	if !slices.Contains(got, "managed-dir "+inside+" (module kinds)") || slices.Contains(got, "managed-dir "+outside+" (module kinds)") {
		t.Errorf("manifest %v: want the kept directory recorded and the removed one forgotten", got)
	}
}

func TestUninstallRefusesSymlinkedManagedDir(t *testing.T) {
	h, m := installHost(t, RoleController)
	km := kindsInstall(t, h)
	outside, _, _, _, _ := km.paths()
	if err := os.Rename(outside, outside+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(outside)+".real", outside); err != nil {
		t.Fatal(err)
	}
	_, err := runUninstall(t, kindsConfig(h, m, km, false))
	if err == nil || !strings.Contains(err.Error(), "files: install: open managed directory "+outside) {
		t.Fatalf("Run = %v, want the files step to refuse the symlinked %s", err, outside)
	}
	if !exists(t, filepath.Join(outside+".real", "a.token")) {
		t.Error("the symlink's target directory lost its files")
	}
}

func TestUninstallRemovesServiceDirs(t *testing.T) {
	h, m := installHost(t, RoleController)
	km := kindsInstall(t, h)
	_, _, svc, _, _ := km.paths()
	extra := filepath.Join(svc, "extra")
	if err := os.Mkdir(extra, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := runUninstall(t, kindsConfig(h, m, km, true))
	if err == nil || !strings.Contains(err.Error(), "files: ") || !strings.Contains(err.Error(), "extra") {
		t.Fatalf("Run = %v, want the files step to stop at the undeclared extra", err)
	}
	if !exists(t, filepath.Join(svc, "certs", "a.crt")) {
		t.Fatal("the refused removal removed part of the service directory")
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	if out, err := runUninstall(t, kindsConfig(h, m, km, true)); err != nil {
		t.Fatalf("second Run: %v\n%s", err, out)
	}
	if exists(t, svc) {
		t.Errorf("%s is left", svc)
	}
	if got := manifest(t, h.layout); slices.Contains(got, "service-dir "+svc+" (module kinds)") {
		t.Errorf("manifest %v still records %s", got, svc)
	}
}

func TestUninstallStopsModuleUnits(t *testing.T) {
	h, m := installHost(t, RoleController)
	km := kindsInstall(t, h)
	_, _, _, unit, _ := km.paths()
	h.systemd.failOn("Disable darkpanel-kinds.service", errors.New("refused"))
	_, err := runUninstall(t, kindsConfig(h, m, km, false))
	if err == nil || !strings.Contains(err.Error(), "services: refused") {
		t.Fatalf("Run = %v, want the services step to fail at Disable", err)
	}
	if !exists(t, unit) {
		t.Fatal("the unit file was removed before the unit was disabled")
	}
	h.systemd.failOn("Disable darkpanel-kinds.service", nil)
	h.systemd.calls = nil
	if out, err := runUninstall(t, kindsConfig(h, m, km, false)); err != nil {
		t.Fatalf("second Run: %v\n%s", err, out)
	}
	if exists(t, unit) {
		t.Errorf("%s is left", unit)
	}
	want := []string{
		"Stop darkpanel-restart.service", "Stop darkpanel-controller.service", "Stop darkpanel-agent.service", "Stop darkpanel-rollback.service",
		"Disable darkpanel-restart.service darkpanel-controller.service darkpanel-agent.service darkpanel-rollback.service darkpanel-update-recover.service",
		"Stop darkpanel-kinds.service", "Disable darkpanel-kinds.service", "Stop demo.service", "Disable demo.service", "Reload",
	}
	if got := h.systemd.recorded(); !reflect.DeepEqual(got, want) {
		t.Errorf("systemd calls\n got %v\nwant %v", got, want)
	}
}

func TestUninstallLeavesRestoreAndSysctl(t *testing.T) {
	h, m := installHost(t, RoleController)
	km := kindsInstall(t, h)
	_, _, _, _, restore := km.paths()
	u, err := PlanUninstall(context.Background(), kindsConfig(h, m, km, false))
	if err != nil {
		t.Fatal(err)
	}
	var plan bytes.Buffer
	u.Describe(&plan)
	_ = u.Close()
	for _, s := range []string{restore, "ip_forward"} {
		if strings.Contains(plan.String(), s) {
			t.Errorf("the plan names %s:\n%s", s, plan.String())
		}
	}
	if out, err := runUninstall(t, kindsConfig(h, m, km, false)); err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if got := string(readBytes(t, restore)); got != "rules\n" {
		t.Errorf("the restore file holds %q, want it untouched", got)
	}
}

func TestUninstallKeepsAUserItDidNotCreate(t *testing.T) {
	for _, role := range []Role{RoleController, RoleAgent} {
		h := newTestHost(t)
		h.users.users[ServiceUser] = [2]int{1500, 1500}
		cfg := h.config(role)
		if role == RoleAgent {
			cfg.Token = "dpe1.t"
		}
		if err := Install(context.Background(), cfg); err != nil {
			t.Fatalf("%s: Install: %v\n%s", role, err, h.out)
		}
		if role == RoleAgent {
			h.systemd.missing["darkpanel-controller.service"] = true
		}
		ucfg := h.uninstallConfig(&demoModule{l: h.layout}, false)
		ucfg.Modules = nil
		if out, err := runUninstall(t, ucfg); err != nil {
			t.Fatalf("%s: Run: %v\n%s", role, err, out)
		}
		if got := h.runner.commands(); slices.Contains(got, "/usr/sbin/userdel "+ServiceUser) {
			t.Errorf("%s: commands %v, want the pre-existing user %s kept", role, got, ServiceUser)
		}
		if _, _, found, _ := h.users.Lookup(ServiceUser); !found {
			t.Errorf("%s: the pre-existing user %s was removed", role, ServiceUser)
		}
	}
}

func TestUninstallWithADamagedAgentKey(t *testing.T) {
	h, m := installHost(t, RoleController)
	key := h.layout.Paths.AgentKey
	if err := os.WriteFile(key, []byte("damaged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := runUninstall(t, h.uninstallConfig(m, false))
	if err == nil || !strings.Contains(err.Error(), "uninstall: modules: the agent key "+key+" cannot be read") ||
		!strings.Contains(err.Error(), "restore it, or delete it to skip the module steps") {
		t.Fatalf("Run = %v, want the modules step to name the damaged key %s\n%s", err, key, out)
	}
	if len(m.calls) != 0 || !exists(t, key) {
		t.Error("a module step ran, or the damaged key was removed")
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	out, err = runUninstall(t, h.uninstallConfig(m, false))
	if err != nil {
		t.Fatalf("second Run: %v\n%s", err, out)
	}
	if !strings.Contains(out, "modules: no agent key at "+key+"; skipped the module steps, which need it") {
		t.Errorf("output does not say the module steps were skipped:\n%s", out)
	}
	if exists(t, h.layout.DataDir) || exists(t, h.layout.ConfigDir) {
		t.Error("the data or configuration directory is left")
	}
}

func TestUninstallStopsAtAFailingUserdel(t *testing.T) {
	h, m := installHost(t, RoleController)
	h.runner.exit = 1
	_, err := runUninstall(t, h.uninstallConfig(m, false))
	if err == nil || !strings.Contains(err.Error(), "uninstall: data: userdel darkpanel exited 1: refused") {
		t.Fatalf("Run = %v, want the data step to stop at the failing userdel", err)
	}
	if !exists(t, h.layout.ConfigDir) || !exists(t, h.layout.Paths.AgentKey) {
		t.Error("the data step removed the configuration directory or the agent key after a failed userdel")
	}
}

// swapModule stands for the tuning module: a swap file and its fstab
// block under the test host's root.
type swapModule struct{ swap, fstab string }

func (m swapModule) Manifest() core.Manifest {
	return core.Manifest{ID: "tuning", Version: 1, OwnedPaths: []core.OwnedPath{
		{Path: m.swap, Kind: core.OwnedFile},
		{Path: m.fstab, Kind: core.OwnedBlock, BlockIDs: []string{"swap"}},
	}}
}

// TestUninstallSwapoff is M11 spec section 7's uninstall: the swap file is
// turned off before it and its fstab line go, the memory guard refuses
// before any step, and the plan names what removing the wave's files does
// to the host.
func TestUninstallSwapoff(t *testing.T) {
	ctx := context.Background()
	const swapsHeader = "Filename\tType\tSize\tUsed\tPriority\n"
	for name, c := range map[string]struct {
		used      int64 // KiB swapped out; -1: the swap file is off
		available int64 // KiB
		refused   bool
		shrinks   bool // available memory falls to 512 MiB after the first read
	}{
		"on, with room":           {used: 500 << 10, available: 1 << 20},
		"off":                     {used: -1, available: 1 << 20},
		"more used than the room": {used: 900 << 10, available: 1 << 20, refused: true},
		"memory runs short later": {used: 500 << 10, available: 1 << 20, shrinks: true},
	} {
		t.Run(name, func(t *testing.T) {
			h, m := installHost(t, RoleController)
			sm := swapModule{swap: filepath.Join(h.layout.ConfigDir, "..", "darkpanel.swap"), fstab: filepath.Join(h.layout.ConfigDir, "..", "fstab")}
			sm.swap, sm.fstab = filepath.Clean(sm.swap), filepath.Clean(sm.fstab)
			if err := os.WriteFile(sm.fstab, []byte("UUID=1 / ext4 defaults 0 1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(ctx, h.layout.Paths.AgentDB())
			if err != nil {
				t.Fatal(err)
			}
			files := platform.NewFiles(platform.FilesConfig{
				Owned: platform.OwnedPaths([]core.Manifest{sm.Manifest()}), Ownership: platform.NewOwnership(db), Clock: h.clock, TestMode: true,
			})
			if err := files.WriteFile(ctx, "tuning", sm.swap, []byte{}, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := files.ReplaceBlock(ctx, "tuning", sm.fstab, "swap", []byte(sm.swap+" none swap sw 0 0\n")); err != nil {
				t.Fatal(err)
			}
			_ = db.Close()
			swaps := swapsHeader
			if c.used >= 0 {
				swaps += fmt.Sprintf("%s file 1048572 %d -2\n", sm.swap, c.used)
			}
			cfg := h.uninstallConfig(m, false)
			cfg.Modules = append(cfg.Modules, sm)
			cfg.SwapFile = sm.swap
			cfg.ReadProc = func(name string) ([]byte, error) {
				switch name {
				case "/proc/swaps":
					return []byte(swaps), nil
				case "/proc/meminfo":
					available := c.available
					if c.shrinks {
						c.available = 512 << 10
					}
					return fmt.Appendf(nil, "MemTotal: 4194304 kB\nMemAvailable: %d kB\n", available), nil
				}
				return nil, fmt.Errorf("read %s", name)
			}
			swapoff := platform.SwapoffPath + " " + sm.swap
			h.runner.onRun = func(cmd string) {
				if cmd == swapoff && (!exists(t, sm.swap) || !strings.Contains(string(readBytes(t, sm.fstab)), sm.swap)) {
					t.Error("swapoff ran after the swap file or its fstab line was removed")
				}
			}

			out, err := runUninstall(t, cfg)
			ran := slices.Contains(h.runner.commands(), swapoff)
			if c.shrinks {
				if err == nil || !strings.Contains(err.Error(), "uninstall: swap: ") || ran || !exists(t, sm.swap) {
					t.Errorf("Run with memory short at the swap step: %v, swapoff %v\n%s", err, ran, out)
				}
				return
			}
			if c.refused {
				if err == nil || !strings.Contains(err.Error(), "holds 900 MiB of swapped memory, more than the 1024 MiB available less 256 MiB") {
					t.Fatalf("Run: %v, want the memory guard's refusal\n%s", err, out)
				}
				if ran || out != "" || len(h.systemd.calls) != 0 || !exists(t, sm.swap) {
					t.Errorf("a refused uninstall did something: swapoff %v, output %q, systemd %v", ran, out, h.systemd.calls)
				}
				return
			}
			if err != nil {
				t.Fatalf("Run: %v\n%s", err, out)
			}
			if ran != (c.used >= 0) {
				t.Errorf("swapoff ran %v with the swap file on %v", ran, c.used >= 0)
			}
			if exists(t, sm.swap) || strings.Contains(string(readBytes(t, sm.fstab)), sm.swap) {
				t.Error("the swap file or its fstab line is still there")
			}
		})
	}

	// The plan names what removing the wave's files does to the host, and
	// only when those files are there.
	h, m := installHost(t, RoleController)
	u, err := PlanUninstall(ctx, h.uninstallConfig(m, false))
	if err != nil {
		t.Fatal(err)
	}
	var bare bytes.Buffer
	u.Describe(&bare)
	_ = u.Close()
	if strings.Contains(bare.String(), "falls back") || strings.Contains(bare.String(), "fall back") || strings.Contains(bare.String(), "published ports") {
		t.Errorf("a plan without the wave's files names their effects:\n%s", bare.String())
	}
	db, err := store.Open(ctx, h.layout.Paths.AgentDB())
	if err != nil {
		t.Fatal(err)
	}
	own := platform.NewOwnership(db)
	for module, path := range map[string]string{
		"users": "/etc/ssh/sshd_config.d/00-darkpanel.conf", "fail2ban": "/etc/fail2ban/jail.d/zz-darkpanel.local",
		"tuning": "/etc/sysctl.d/99-zz-darkpanel.conf", "firewall": "/etc/ufw/darkpanel-docker.nft",
	} {
		if err := own.Record(ctx, core.OwnedEntry{Path: path, Module: module, Kind: core.OwnedFile, CreatedAt: installTime}); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	if u, err = PlanUninstall(ctx, h.uninstallConfig(m, false)); err != nil {
		t.Fatal(err)
	}
	var plan bytes.Buffer
	u.Describe(&plan)
	_ = u.Close()
	for _, line := range []string{
		"then sshd falls back to its other files and defaults (often password login on)",
		"then fail2ban falls back to its package defaults",
		"then kernel parameters fall back to their boot values at the next boot",
		"then Docker's published ports are open to everyone while Docker uses iptables; while it uses nftables UFW's default for routed traffic decides about them, and a default that Darkpanel changed goes back to allow",
	} {
		if !strings.Contains(plan.String(), line) {
			t.Errorf("the plan does not say %q:\n%s", line, plan.String())
		}
	}
	if strings.Contains(plan.String(), "swapoff") {
		t.Errorf("the plan turns off swap Darkpanel did not make:\n%s", plan.String())
	}
}

// unitSetModule is module jobs: a unit set in the unit directory and a
// scripts directory in the data directory.
type unitSetModule struct{ l Layout }

func (m unitSetModule) scripts() string { return filepath.Join(m.l.DataDir, "jobs") }

func (m unitSetModule) Manifest() core.Manifest {
	return core.Manifest{ID: "jobs", Version: 1, OwnedPaths: []core.OwnedPath{
		{Path: m.l.UnitDir, Kind: core.OwnedUnitSet, Pattern: `^darkpanel-job-[a-z0-9][a-z0-9-]{0,39}\.(service|timer)$`},
		{Path: m.scripts(), Kind: core.OwnedDir, Pattern: `^[a-z0-9][a-z0-9-]{0,39}\.sh$`},
	}}
}

// TestUninstallUnitSet is M11 spec section 6's uninstall: every recorded
// job timer is stopped and disabled first, then the units, the scripts and
// the jobs directory go, in that order.
func TestUninstallUnitSet(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (*testHost, *demoModule, unitSetModule, UninstallConfig) {
		h, m := installHost(t, RoleController)
		jm := unitSetModule{l: h.layout}
		db, err := store.Open(ctx, h.layout.Paths.AgentDB())
		if err != nil {
			t.Fatal(err)
		}
		files := platform.NewFiles(platform.FilesConfig{
			Owned: platform.OwnedPaths([]core.Manifest{jm.Manifest()}), Ownership: platform.NewOwnership(db), Clock: h.clock, TestMode: true,
		})
		for _, slug := range []string{"a", "b"} {
			for _, suffix := range []string{".service", ".timer"} {
				if err := files.WriteUnitInSet(ctx, "jobs", "darkpanel-job-"+slug+suffix, []byte("[Unit]\n")); err != nil {
					t.Fatal(err)
				}
			}
			if err := files.WriteDirFile(ctx, "jobs", jm.scripts(), slug+".sh", []byte("true\n"), 0o750, os.Getegid()); err != nil {
				t.Fatal(err)
			}
		}
		_ = db.Close()
		cfg := h.uninstallConfig(m, false)
		cfg.Modules = append(cfg.Modules, jm)
		return h, m, jm, cfg
	}
	unitFiles := func(h *testHost) []string {
		var out []string
		for _, slug := range []string{"a", "b"} {
			out = append(out, h.layout.UnitPath("darkpanel-job-"+slug+".service"), h.layout.UnitPath("darkpanel-job-"+slug+".timer"))
		}
		return out
	}

	h, _, jm, cfg := setup(t)
	u, err := PlanUninstall(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	var plan bytes.Buffer
	u.Describe(&plan)
	_ = u.Close()
	for _, line := range []string{
		"stop and disable unit " + h.layout.UnitPath("darkpanel-job-a.timer") + ", of module jobs",
		"unit " + h.layout.UnitPath("darkpanel-job-b.service") + ", of module jobs",
		"file " + filepath.Join(jm.scripts(), "a.sh") + ", of module jobs",
		"dir " + jm.scripts() + ", of module jobs",
	} {
		if !strings.Contains(plan.String(), line) {
			t.Errorf("plan lacks %q:\n%s", line, plan.String())
		}
	}

	// A timer that cannot be disabled stops the run before any file goes.
	h.systemd.failOn("Disable darkpanel-job-b.timer", errors.New("refused"))
	if _, err := runUninstall(t, cfg); err == nil || !strings.Contains(err.Error(), "services: refused") {
		t.Fatalf("Run = %v, want the services step to fail at Disable", err)
	}
	for _, path := range append(unitFiles(h), filepath.Join(jm.scripts(), "a.sh")) {
		if !exists(t, path) {
			t.Errorf("%s was removed before every timer was disabled", path)
		}
	}
	h.systemd.failOn("Disable darkpanel-job-b.timer", nil)
	// b's last run failed, which systemd would go on listing without the unit.
	h.systemd.setState("darkpanel-job-b.service", "failed")
	h.systemd.calls = nil
	out, err := runUninstall(t, cfg)
	if err != nil {
		t.Fatalf("second Run: %v\n%s", err, out)
	}
	got := h.systemd.recorded()
	jobCalls := slices.DeleteFunc(slices.Clone(got), func(c string) bool { return !strings.Contains(c, "darkpanel-job-") })
	want := []string{
		"Stop darkpanel-job-a.timer", "Disable darkpanel-job-a.timer", "Stop darkpanel-job-b.timer", "Disable darkpanel-job-b.timer",
		"Stop darkpanel-job-a.service", "Disable darkpanel-job-a.service", "Stop darkpanel-job-b.service", "ResetFailed darkpanel-job-b.service", "Disable darkpanel-job-b.service",
	}
	if !reflect.DeepEqual(jobCalls, want) {
		t.Errorf("job unit calls\n got %v\nwant %v", jobCalls, want)
	}
	if i := slices.Index(got, "Stop darkpanel-job-a.timer"); i < 0 || slices.Index(got, "Stop darkpanel-agent.service") > i {
		t.Errorf("systemd calls %v: want the job timers stopped after the Darkpanel services", got)
	}
	steps := []string{}
	for line := range strings.Lines(out) {
		steps = append(steps, strings.SplitN(line, ":", 2)[0])
	}
	if a, b := slices.Index(steps, "unit sets"), slices.Index(steps, "files"); a < 0 || b < a {
		t.Errorf("steps %v: want the unit sets removed before the files", steps)
	}
	for _, path := range append(unitFiles(h), filepath.Join(jm.scripts(), "a.sh"), jm.scripts()) {
		if exists(t, path) {
			t.Errorf("%s is left", path)
		}
	}

	// A script that cannot be removed stops the files step after the units
	// went and before the directory goes.
	h, _, jm, cfg = setup(t)
	script := filepath.Join(jm.scripts(), "b.sh")
	if err := os.Remove(script); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(script, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := runUninstall(t, cfg); err == nil || !strings.Contains(err.Error(), "files: ") {
		t.Fatalf("Run = %v, want the files step to fail at %s", err, script)
	}
	for _, path := range unitFiles(h) {
		if exists(t, path) {
			t.Errorf("%s is left after the unit sets step", path)
		}
	}
	if !exists(t, jm.scripts()) {
		t.Error("the jobs directory went before its scripts")
	}
	if man := manifest(t, h.layout); slices.Contains(man, "unit "+h.layout.UnitPath("darkpanel-job-a.timer")+" (module jobs)") ||
		!slices.Contains(man, "dir "+jm.scripts()+" (module jobs)") {
		t.Errorf("manifest %v: want the units forgotten and the directory still recorded", man)
	}
}

// treesModule declares the backups module's trees under h's root: the tools
// and stop-state trees inside the data directory, the restic cache outside
// it, and the restores tree with Keep.
type treesModule struct{ root string }

func (m treesModule) paths() (tools, state, cache, restores string) {
	return filepath.Join(m.root, "var/lib/darkpanel/tools"), filepath.Join(m.root, "var/lib/darkpanel/backups"),
		filepath.Join(m.root, "var/cache/darkpanel-restic"), filepath.Join(m.root, "var/lib/darkpanel-data/restores")
}

func (m treesModule) Manifest() core.Manifest {
	tools, state, cache, restores := m.paths()
	return core.Manifest{ID: "backups", Version: 1, OwnedPaths: []core.OwnedPath{
		{Path: tools, Kind: core.OwnedTree},
		{Path: state, Kind: core.OwnedTree},
		{Path: cache, Kind: core.OwnedTree},
		{Path: restores, Kind: core.OwnedTree, Keep: true},
	}}
}

// treesInstall writes a nested file into each tree of treesModule on h, as
// the module would, and returns the module and its configuration.
func treesInstall(t *testing.T, h *testHost, m *demoModule, keepData bool) (treesModule, UninstallConfig) {
	t.Helper()
	tm := treesModule{root: strings.TrimSuffix(h.layout.DataDir, "/var/lib/darkpanel")}
	files := platform.NewFiles(platform.FilesConfig{
		Owned: platform.OwnedPaths([]core.Manifest{tm.Manifest()}), Clock: h.clock, TestMode: true,
	})
	tools, state, cache, restores := tm.paths()
	for _, root := range []string{tools, state, cache, restores} {
		tr, err := files.Tree(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := tr.MkdirAll("a/b", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := tr.WriteFile("a/b/c", []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := h.uninstallConfig(m, keepData)
	cfg.Modules = append(cfg.Modules, tm)
	return tm, cfg
}

func TestUninstallKeepTrees(t *testing.T) {
	h, m := installHost(t, RoleController)
	tm, cfg := treesInstall(t, h, m, false)
	tools, state, cache, restores := tm.paths()
	u, err := PlanUninstall(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	var plan bytes.Buffer
	u.Describe(&plan)
	_ = u.Close()
	for _, want := range []string{
		"tree " + tools + ", of module backups", "tree " + cache + ", of module backups",
		"keep tree " + restores + ", of module backups: host data uninstall leaves in place",
	} {
		if !strings.Contains(plan.String(), want) {
			t.Errorf("plan lacks %q:\n%s", want, plan.String())
		}
	}
	if strings.Contains(plan.String(), "\n     tree "+restores) {
		t.Errorf("plan removes the Keep tree %s:\n%s", restores, plan.String())
	}
	out, err := runUninstall(t, cfg)
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	for _, root := range []string{tools, state, cache} {
		if exists(t, root) {
			t.Errorf("%s is left", root)
		}
	}
	if string(readBytes(t, filepath.Join(restores, "a/b/c"))) != "data" {
		t.Errorf("the Keep tree %s lost its file", restores)
	}
	if want := "\nKept " + restores + ", host data of module backups\n"; !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}

	// --keep-data also keeps the trees inside the data directory, and
	// removes the cache outside it.
	h, m = installHost(t, RoleController)
	tm, cfg = treesInstall(t, h, m, true)
	tools, state, cache, restores = tm.paths()
	if out, err := runUninstall(t, cfg); err != nil {
		t.Fatalf("Run with --keep-data: %v\n%s", err, out)
	}
	for _, root := range []string{tools, state, restores} {
		if string(readBytes(t, filepath.Join(root, "a/b/c"))) != "data" {
			t.Errorf("--keep-data removed the file of %s", root)
		}
	}
	if exists(t, cache) {
		t.Errorf("--keep-data kept %s, which is outside the data directory", cache)
	}
}
