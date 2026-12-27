package install

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/secret"
	"github.com/darkraise/darkpanel/internal/core/store"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/update"
)

// How long to wait for a stopped unit to become inactive. The services stop
// within their TimeoutStopSec of 10 s. A task unit has systemd's 90 s, after
// which it kills what ignores its signal. A backup plan's unit has them for its
// run, which starts the containers again that it stopped, and as much for the
// step after it that does so for a run that was killed.
const (
	StopTimeout       = 30 * time.Second
	TaskStopTimeout   = 90*time.Second + StopTimeout
	BackupStopTimeout = 2*90*time.Second + StopTimeout
)

// taskUnits matches the transient units a change's task runs in (spec 1.3c),
// and backupUnits the backup runs, which the barrier treats alike.
const (
	taskUnits   = "darkpanel-task-*.service"
	backupUnits = "darkpanel-backup-*.service"
)

// UninstallConfig is what darkpanel uninstall needs.
type UninstallConfig struct {
	Layout Layout
	// KeepData keeps the data and configuration directories, with the
	// databases, backups, update records, role keys and agent credentials,
	// and every user, so that a later install finds them.
	KeepData bool
	// StopTasks is --stop-tasks: the barrier step stops the active task
	// units instead of refusing while one runs.
	StopTasks bool
	// Actor is the audit actor of AbortUninstall: local:root@<host id>, or
	// core.ActorUnenrolled before the agent enrolled.
	Actor string
	// Modules are the compiled-in modules; each that implements
	// core.Uninstaller runs its step.
	Modules []core.Module
	// ModuleOptions are the --module-option values, by module id and
	// option key; PlanUninstall checks them against the declared options.
	ModuleOptions map[string]map[string]string
	Systemd       platform.Systemd
	Exec          core.Runner
	Users         Users
	Clock         core.Clock
	Log           *slog.Logger
	// FilesTestMode is platform.FilesConfig.TestMode: false in production.
	FilesTestMode bool
	// PollInterval and StopTimeout pace the wait for stopped units; zero
	// means 1 s, and TaskStopTimeout for a task unit, BackupStopTimeout for
	// a backup plan's and StopTimeout for any other.
	PollInterval time.Duration
	StopTimeout  time.Duration
	// SwapFile is the tuning module's swap file; "" means platform.SwapFile.
	SwapFile string
	// ReadProc reads /proc/swaps and /proc/meminfo; nil means os.ReadFile.
	ReadProc func(name string) ([]byte, error)
}

func (c UninstallConfig) check() error {
	required := []struct {
		name string
		set  bool
	}{
		{"Systemd", c.Systemd != nil}, {"Exec", c.Exec != nil}, {"Users", c.Users != nil},
		{"Clock", c.Clock != nil}, {"Log", c.Log != nil},
	}
	for _, r := range required {
		if !r.set {
			return fmt.Errorf("install: UninstallConfig.%s is required", r.name)
		}
	}
	return nil
}

// Uninstall is a planned uninstall: the ownership manifest, read into memory
// before anything is removed, and the steps that remove it.
type Uninstall struct {
	cfg     UninstallConfig
	db      *store.DB      // nil when agent.db does not exist
	own     core.Ownership // nil without db
	files   *platform.Files
	sealer  core.Sealer
	keyErr  error // why an existing agent key could not be loaded
	entries []core.OwnedEntry
	steps   []uninstallStep
	lockFD  int // the agent lock, -1 until taken
	// options are each Uninstaller's options with every value filled, and
	// optionLines their lines in the plan.
	options     map[string]map[string]string
	optionLines []string
	// lost are the lines on what goes for good with the databases.
	lost []string
}

type uninstallStep struct {
	name string
	plan []string // what the step does, for Describe
	run  func(ctx context.Context) (string, error)
}

// PlanUninstall reads the ownership manifest of agent.db, adds the core's
// paths in case the manifest lacks them, and plans the steps. Nothing on the
// host changes until Run. Call Run or Close.
func PlanUninstall(ctx context.Context, cfg UninstallConfig) (*Uninstall, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = pollInterval
	}
	if cfg.SwapFile == "" {
		cfg.SwapFile = platform.SwapFile
	}
	if cfg.ReadProc == nil {
		cfg.ReadProc = os.ReadFile
	}
	options, lines, err := moduleOptions(cfg.Modules, cfg.ModuleOptions)
	if err != nil {
		return nil, err
	}
	u := &Uninstall{cfg: cfg, lockFD: -1, options: options, optionLines: lines}
	if err := u.load(ctx); err != nil {
		_ = u.Close()
		return nil, fmt.Errorf("install: plan uninstall: %w", err)
	}
	if !cfg.KeepData {
		u.lost = u.losses(ctx)
	}
	u.steps = u.plan()
	return u, nil
}

// losses asks the modules what goes for good with the databases of this host.
// A database that cannot be read does not keep its host from being cleaned up:
// the plan says that nobody knows what it holds.
func (u *Uninstall) losses(ctx context.Context) []string {
	var agent, controller *sql.DB
	if u.db != nil {
		agent = u.db.Read()
	}
	path := u.cfg.Layout.Paths.ControllerDB()
	if _, err := os.Lstat(path); err == nil {
		// Read-only, since the controller may run and may go on after a no: run
		// as root, SQLite gives what it creates beside the file the file's owner.
		db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(1)")
		if err != nil {
			return []string{"could not tell what is lost with " + path + ": " + err.Error()}
		}
		defer func() { _ = db.Close() }()
		controller = db
	}
	var out []string
	for _, m := range u.cfg.Modules {
		loss, ok := m.(core.UninstallLoss)
		if !ok {
			continue
		}
		lines, err := loss.LostWithData(ctx, agent, controller)
		if err != nil {
			lines = append(lines, "module "+m.Manifest().ID+" could not tell what is lost with its data: "+err.Error())
		}
		out = append(out, lines...)
	}
	return out
}

// load opens agent.db and the agent key when they exist and collects the
// entries to remove. The service user is removed only when the manifest
// records it, never because a role declares it. A damaged agent key is
// remembered rather than failing the plan; the modules step reports it.
func (u *Uninstall) load(ctx context.Context) error {
	p := u.cfg.Layout.Paths
	if _, err := os.Lstat(p.AgentDB()); err == nil {
		if u.db, err = store.Open(ctx, p.AgentDB()); err != nil {
			return err
		}
		u.own = platform.NewOwnership(u.db)
		if u.entries, err = u.own.List(ctx); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, op := range OwnedPaths(u.cfg.Layout, RoleController) {
		if op.Kind == core.OwnedUser {
			continue
		}
		e := core.OwnedEntry{Path: op.Path, Module: core.ModuleIDCore, Kind: op.Kind}
		if !slices.ContainsFunc(u.entries, func(x core.OwnedEntry) bool { return x.Path == e.Path && x.Module == e.Module && x.BlockID == "" }) {
			u.entries = append(u.entries, e)
		}
	}
	if _, err := os.Lstat(p.AgentKey); err == nil {
		key, err := secret.LoadOrCreateKey(p.AgentKey)
		var s *secret.Sealer
		if err == nil {
			s, err = secret.NewSealer(key)
		}
		if err != nil {
			u.keyErr = err
		} else {
			u.sealer = s
		}
	}
	if u.db != nil {
		u.files = platform.NewFiles(platform.FilesConfig{
			Owned: u.owned(), Ownership: u.own, Clock: u.cfg.Clock, TestMode: u.cfg.FilesTestMode,
		})
	}
	return nil
}

// declared is every module's declaration, by module id.
func (u *Uninstall) declared() map[string][]core.OwnedPath {
	var mans []core.Manifest
	for _, m := range u.cfg.Modules {
		mans = append(mans, m.Manifest())
	}
	return platform.OwnedPaths(mans)
}

// owned is every module's declaration plus every file, block, unit file and
// service directory of the manifest, so an entry whose module no longer
// declares it is still removed.
func (u *Uninstall) owned() map[string][]core.OwnedPath {
	owned := u.declared()
	for _, e := range u.entries {
		ops := owned[e.Module]
		i := slices.IndexFunc(ops, func(op core.OwnedPath) bool { return op.Path == e.Path && op.Kind == e.Kind })
		switch {
		case e.Kind != core.OwnedFile && e.Kind != core.OwnedBlock && e.Kind != core.OwnedUnit && e.Kind != core.OwnedServiceDir:
		case i < 0:
			op := core.OwnedPath{Path: e.Path, Kind: e.Kind}
			if e.BlockID != "" {
				op.BlockIDs = []string{e.BlockID}
			}
			owned[e.Module] = append(ops, op)
		case e.BlockID != "" && !slices.Contains(ops[i].BlockIDs, e.BlockID):
			ops[i].BlockIDs = append(slices.Clone(ops[i].BlockIDs), e.BlockID)
		}
	}
	return owned
}

// trees splits the trees the modules declare into those the files step
// removes and those it leaves because they are Keep. A tree --keep-data
// keeps is in neither. Trees are found from the declarations, which name
// the root and Keep (spec 1.2).
func (u *Uninstall) trees() (remove, keep []core.OwnedEntry) {
	for _, m := range u.cfg.Modules {
		man := m.Manifest()
		for _, op := range man.OwnedPaths {
			if op.Kind != core.OwnedTree {
				continue
			}
			e := core.OwnedEntry{Path: op.Path, Module: man.ID, Kind: op.Kind}
			switch {
			case op.Keep:
				keep = append(keep, e)
			case !u.kept(e):
				remove = append(remove, e)
			}
		}
	}
	return remove, keep
}

// within reports whether path is dir or lies under it.
func within(path, dir string) bool { return path == dir || strings.HasPrefix(path, dir+"/") }

// kept reports whether the files step leaves e: --keep-data keeps everything
// under the data and configuration directories, and otherwise the core's
// entries there go with the data step, so the agent key outlives every step
// that can fail before it.
func (u *Uninstall) kept(e core.OwnedEntry) bool {
	l := u.cfg.Layout
	return (u.cfg.KeepData || e.Module == core.ModuleIDCore) && (within(e.Path, l.DataDir) || within(e.Path, l.ConfigDir))
}

// selectEntries returns the entries for which keep is true.
func (u *Uninstall) selectEntries(keep func(e core.OwnedEntry) bool) []core.OwnedEntry {
	var out []core.OwnedEntry
	for _, e := range u.entries {
		if keep(e) {
			out = append(out, e)
		}
	}
	return out
}

func describe(entries []core.OwnedEntry) []string {
	var out []string
	for _, e := range entries {
		line := e.Kind + " " + e.Path
		if e.BlockID != "" {
			line += " (block " + e.BlockID + ")"
		}
		out = append(out, line+", of module "+e.Module)
	}
	return out
}

func (u *Uninstall) plan() []uninstallStep {
	l := u.cfg.Layout
	isCore := func(e core.OwnedEntry) bool { return e.Module == core.ModuleIDCore }
	blocks := u.selectEntries(func(e core.OwnedEntry) bool { return e.Kind == core.OwnedBlock && !u.kept(e) })
	files := u.selectEntries(func(e core.OwnedEntry) bool {
		return e.Kind == core.OwnedFile && (!isCore(e) || e.Path != l.Paths.BinaryLink) && !u.kept(e)
	})
	dirs := u.selectEntries(func(e core.OwnedEntry) bool {
		return e.Kind == core.OwnedDir && !isCore(e) && !within(e.Path, l.UnitDir) && !u.kept(e)
	})
	managed := u.selectEntries(func(e core.OwnedEntry) bool { return e.Kind == core.OwnedManagedDir && !u.kept(e) })
	trees, keptTrees := u.trees()
	serviceDirs := u.selectEntries(func(e core.OwnedEntry) bool { return e.Kind == core.OwnedServiceDir && !u.kept(e) })
	declared := u.declared()
	inSet := func(e core.OwnedEntry) bool {
		return e.Kind == core.OwnedUnit && !isCore(e) && platform.InUnitSet(declared[e.Module], e.Path)
	}
	units := u.selectEntries(func(e core.OwnedEntry) bool { return e.Kind == core.OwnedUnit && !inSet(e) })
	modUnits := u.selectEntries(func(e core.OwnedEntry) bool { return e.Kind == core.OwnedUnit && !isCore(e) && !inSet(e) })
	unitDirs := u.selectEntries(func(e core.OwnedEntry) bool { return e.Kind == core.OwnedDir && within(e.Path, l.UnitDir) })
	users := u.selectEntries(func(e core.OwnedEntry) bool { return e.Kind == core.OwnedUser })
	// Timers first, so no job starts while its service is being stopped.
	unitSets := u.selectEntries(inSet)
	slices.SortStableFunc(unitSets, func(a, b core.OwnedEntry) int {
		return cmpBool(!strings.HasSuffix(a.Path, ".timer"), !strings.HasSuffix(b.Path, ".timer"))
	})
	services := []string{RestartUnit, update.ControllerUnit, update.AgentUnit, update.RollbackUnit, RecoverUnit}

	servicePlan := []string{"stop and disable " + strings.Join(services, ", ")}
	for _, line := range describe(slices.Concat(modUnits, unitSets)) {
		servicePlan = append(servicePlan, "stop and disable "+line)
	}

	barrier := "refuse new changes (the uninstall barrier); refuse to go on while a change is unfinished or a " +
		taskUnits + " or " + backupUnits + " unit is active"
	if u.cfg.StopTasks {
		barrier = "refuse new changes (the uninstall barrier), then stop every active " + taskUnits + " and " +
			backupUnits + " unit and wait until each is inactive"
	}
	filesPlan := describe(slices.Concat(files, managed, serviceDirs, trees, dirs))
	for _, e := range keptTrees {
		filesPlan = append(filesPlan, "keep tree "+e.Path+", of module "+e.Module+": host data uninstall leaves in place")
	}
	for _, e := range hostEffects {
		if slices.ContainsFunc(files, func(f core.OwnedEntry) bool { return f.Module == e.module && f.Path == e.path }) {
			filesPlan = append(filesPlan, "then "+e.effect)
		}
	}
	steps := []uninstallStep{
		{name: "barrier", plan: []string{barrier}, run: u.setBarrier},
		{name: "services", plan: servicePlan,
			run: func(ctx context.Context) (string, error) {
				line, err := u.stopServices(ctx, services)
				if err != nil {
					return "", err
				}
				var names []string
				for _, e := range slices.Concat(modUnits, unitSets) {
					unit := filepath.Base(e.Path)
					if err := u.stopUnit(ctx, unit); err != nil {
						return "", err
					}
					names = append(names, unit)
				}
				if len(names) > 0 {
					line += "; stopped and disabled module units " + strings.Join(names, ", ")
				}
				return line, nil
			}},
		{name: "agent lock", plan: []string{"make sure no agent runs (" + filepath.Join(l.Paths.AgentDir, AgentLockName) + ")"},
			run: u.takeAgentLock},
		{name: "modules", plan: append([]string{"run each module's uninstall step"}, u.optionLines...), run: u.runModules},
	}
	if u.hasSwap() {
		steps = append(steps, uninstallStep{name: "swap", plan: []string{
			"turn off the swap file " + u.cfg.SwapFile + " (swapoff) before it and its /etc/fstab line go; before any step, " +
				"refuse while its swapped memory exceeds available memory less 256 MiB",
		}, run: u.swapOff})
	}
	if len(unitSets) > 0 {
		steps = append(steps, uninstallStep{name: "unit sets", plan: describe(unitSets),
			run: func(ctx context.Context) (string, error) { return u.removeUnitSets(ctx, unitSets) }})
	}
	steps = append(steps, []uninstallStep{
		{name: "marked blocks", plan: describe(blocks), run: func(ctx context.Context) (string, error) { return u.removeBlocks(ctx, blocks) }},
		{name: "files", plan: filesPlan,
			run: func(ctx context.Context) (string, error) {
				return u.removeFiles(ctx, files, managed, serviceDirs, trees, keptTrees, dirs)
			}},
		{name: "units", plan: describe(append(slices.Clone(units), unitDirs...)),
			run: func(ctx context.Context) (string, error) { return u.removeUnits(ctx, units, unitDirs) }},
		{name: "binary", plan: []string{"remove " + l.Paths.BinaryDir + " and " + l.Paths.BinaryLink}, run: u.removeBinary},
	}...)
	if u.cfg.KeepData {
		steps = append(steps, uninstallStep{name: "data",
			plan: []string{"keep " + l.DataDir + ", " + l.ConfigDir + " and every user", "clear the uninstall barrier, so a later install accepts changes"},
			run: func(ctx context.Context) (string, error) {
				if err := u.clearBarrier(ctx); err != nil {
					return "", err
				}
				return "kept " + l.DataDir + ", " + l.ConfigDir + " and every user", u.closeDB()
			}})
	} else {
		steps = append(steps, uninstallStep{name: "data",
			plan: slices.Concat([]string{"remove the users, then " + l.DataDir + " except agent.db, then " + l.ConfigDir +
				" with the agent key, and agent.db last"}, describe(users), u.lost),
			run: func(ctx context.Context) (string, error) { return u.removeData(ctx, users) }})
	}
	return steps
}

// Describe writes the plan, one line per step and one per entry it removes.
func (u *Uninstall) Describe(w io.Writer) {
	_, _ = fmt.Fprintln(w, "darkpanel uninstall will, in this order:")
	for i, s := range u.steps {
		_, _ = fmt.Fprintf(w, "%d. %s\n", i+1, s.name)
		for _, line := range s.plan {
			_, _ = fmt.Fprintf(w, "     %s\n", line)
		}
	}
}

// Run runs the steps in order, printing one line per finished step. A failed
// step stops the run, and the error names the steps that did not run;
// running a new plan later picks up where this one stopped. Run closes the
// plan.
func (u *Uninstall) Run(ctx context.Context, w io.Writer) error {
	defer func() { _ = u.Close() }()
	if u.hasSwap() {
		if _, refusal, err := u.swapState(); err != nil {
			return fmt.Errorf("uninstall: %w", err)
		} else if refusal != "" {
			return fmt.Errorf("uninstall: nothing was changed: %s", refusal)
		}
	}
	for i, s := range u.steps {
		line, err := s.run(ctx)
		if err != nil {
			var rest []string
			for _, r := range u.steps[i+1:] {
				rest = append(rest, r.name)
			}
			if len(rest) == 0 {
				return fmt.Errorf("uninstall: %s: %w", s.name, err)
			}
			return fmt.Errorf("uninstall: %s: %w; not run: %s", s.name, err, strings.Join(rest, ", "))
		}
		_, _ = fmt.Fprintf(w, "%s: %s\n", s.name, line)
	}
	return nil
}

// Close releases agent.db and the agent lock; it is safe to call twice.
func (u *Uninstall) Close() error {
	err := u.closeDB()
	if u.lockFD >= 0 {
		if cerr := unix.Close(u.lockFD); err == nil {
			err = cerr
		}
		u.lockFD = -1
	}
	return err
}

func (u *Uninstall) closeDB() error {
	if u.db == nil {
		return nil
	}
	err := u.db.Close()
	u.db, u.own = nil, nil
	return err
}

// forget drops e from the manifest, which --keep-data keeps.
func (u *Uninstall) forget(ctx context.Context, e core.OwnedEntry) error {
	if u.own == nil {
		return nil
	}
	return u.own.Forget(ctx, e.Module, e.Path, e.BlockID)
}

// setBarrier sets the uninstall barrier, so the agent accepts no new change
// and starts no task while the uninstall runs (spec 1.3c and 1.11). Without
// --stop-tasks it refuses, before setting the barrier, while a task unit is
// active or a change is unfinished. With --stop-tasks it sets the barrier
// first, so no task starts after its unit was stopped, then stops every
// active task unit and waits for each to stop.
func (u *Uninstall) setBarrier(ctx context.Context) (string, error) {
	if u.db == nil {
		return "no agent database; no change can be running", nil
	}
	if !u.cfg.StopTasks {
		active, err := u.activeTaskUnits(ctx)
		if err != nil {
			return "", err
		}
		if len(active) > 0 {
			return "", errcode.New(errcode.ChangeBusy, "the units "+strings.Join(active, ", ")+
				" are active; wait for them to finish, or uninstall with --stop-tasks")
		}
		if err := lifecycle.BeginUninstall(ctx, u.db, false); err != nil {
			return "", err
		}
		return "set the uninstall barrier; no change is unfinished", nil
	}
	if err := lifecycle.BeginUninstall(ctx, u.db, true); err != nil {
		return "", err
	}
	active, err := u.activeTaskUnits(ctx)
	if err != nil {
		return "", err
	}
	for _, unit := range active {
		if err := u.cfg.Systemd.Stop(ctx, unit); err != nil {
			return "", err
		}
	}
	for _, unit := range active {
		if err := u.waitStopped(ctx, unit); err != nil {
			return "", err
		}
	}
	if len(active) == 0 {
		return "set the uninstall barrier; no task unit was active", nil
	}
	return "set the uninstall barrier and stopped " + strings.Join(active, ", "), nil
}

// activeTaskUnits names the task and backup units that are neither inactive
// nor failed, as waitStopped counts a stopped unit.
func (u *Uninstall) activeTaskUnits(ctx context.Context) ([]string, error) {
	var active []string
	for _, pattern := range []string{taskUnits, backupUnits} {
		units, err := u.cfg.Systemd.List(ctx, pattern)
		if err != nil {
			return nil, err
		}
		for _, st := range units {
			if st.ActiveState != "inactive" && st.ActiveState != "failed" {
				active = append(active, st.Name)
			}
		}
	}
	return active, nil
}

// clearBarrier removes the uninstall barrier from the agent database
// --keep-data keeps: the uninstall finished, and a later install must
// accept changes.
func (u *Uninstall) clearBarrier(ctx context.Context) error {
	if u.db == nil {
		return nil
	}
	return u.db.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM core_meta WHERE key = ?", lifecycle.MetaUninstalling)
		return err
	})
}

// AbortUninstall clears the uninstall barrier an uninstall set before it
// stopped the services, so the agent accepts changes again (spec 1.11), and
// audits it as cfg.Actor in the agent journal. It acts only while the agent
// service is active: once the services were stopped, running the uninstall
// again is the only way on, and AbortUninstall reports that it changed
// nothing. A service between the two, such as one restarting for an
// update, is refused, since the barrier would then stay without a sign. It
// uses cfg's Layout, Systemd and Actor.
func AbortUninstall(ctx context.Context, cfg UninstallConfig) (string, error) {
	switch {
	case cfg.Systemd == nil:
		return "", errors.New("install: UninstallConfig.Systemd is required")
	case cfg.Actor == "":
		return "", errors.New("install: UninstallConfig.Actor is required")
	}
	st, err := cfg.Systemd.State(ctx, update.AgentUnit)
	if err != nil {
		return "", err
	}
	switch st.ActiveState {
	case "active":
	case "inactive", "failed":
		return "the services were stopped; there is nothing to abort", nil
	default:
		return "", fmt.Errorf("install: abort uninstall: the agent service is %s; run it again once the service is active or stopped",
			st.ActiveState)
	}
	db, err := store.Open(ctx, cfg.Layout.Paths.AgentDB())
	if err != nil {
		return "", fmt.Errorf("install: abort uninstall: %w", err)
	}
	err = lifecycle.AbortUninstall(ctx, db, cfg.Actor)
	if cerr := db.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	return "the uninstall barrier is cleared; the agent accepts changes again", nil
}

// stopServices stops the services that exist, waits until they are down,
// and disables them with the boot recovery unit.
func (u *Uninstall) stopServices(ctx context.Context, units []string) (string, error) {
	var present []string
	for _, unit := range units {
		st, err := u.cfg.Systemd.State(ctx, unit)
		if err != nil {
			return "", err
		}
		if st.LoadState == "not-found" {
			continue
		}
		present = append(present, unit)
		if unit == RecoverUnit {
			continue
		}
		if err := u.cfg.Systemd.Stop(ctx, unit); err != nil {
			return "", err
		}
		if err := u.waitStopped(ctx, unit); err != nil {
			return "", err
		}
	}
	if len(present) == 0 {
		return "no Darkpanel service is installed", nil
	}
	if err := u.cfg.Systemd.Disable(ctx, present...); err != nil {
		return "", err
	}
	return "stopped and disabled " + strings.Join(present, ", "), nil
}

func (u *Uninstall) waitStopped(ctx context.Context, unit string) error {
	timeout := StopTimeout
	if task, _ := filepath.Match(taskUnits, unit); task {
		timeout = TaskStopTimeout
	}
	if backup, _ := filepath.Match(backupUnits, unit); backup {
		timeout = BackupStopTimeout
	}
	return waitStopped(ctx, u.cfg.Systemd, unit, u.cfg.PollInterval, cmp.Or(u.cfg.StopTimeout, timeout))
}

// takeAgentLock holds the lock a running agent holds, so nothing below
// races an agent that was started by hand.
func (u *Uninstall) takeAgentLock(context.Context) (string, error) {
	dir := u.cfg.Layout.Paths.AgentDir
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return "no agent directory", nil
	}
	fd, err := lockAgentDir(dir)
	if err != nil {
		return "", err
	}
	u.lockFD = fd
	return "no agent runs", nil
}

// runModules runs each module's uninstall step before its blocks and files
// go, so a module can still read them.
func (u *Uninstall) runModules(ctx context.Context) (string, error) {
	if u.db == nil {
		return "no agent database; no module installed anything", nil
	}
	key := u.cfg.Layout.Paths.AgentKey
	if u.keyErr != nil {
		return "", fmt.Errorf("the agent key %s cannot be read (%w); restore it, or delete it to skip the module steps", key, u.keyErr)
	}
	if u.sealer == nil {
		return "no agent key at " + key + "; skipped the module steps, which need it", nil
	}
	env := core.Env{DB: u.db, Exec: u.cfg.Exec, Files: u.files, Sealer: u.sealer, Clock: u.cfg.Clock, Log: u.cfg.Log}
	var ran []string
	for _, m := range u.cfg.Modules {
		un, ok := m.(core.Uninstaller)
		if !ok {
			continue
		}
		id := m.Manifest().ID
		if err := un.Uninstall(ctx, env, u.cfg.KeepData, u.options[id]); err != nil {
			return "", fmt.Errorf("module %s: %w", id, err)
		}
		ran = append(ran, id)
	}
	if len(ran) == 0 {
		return "no module has an uninstall step", nil
	}
	return "ran the uninstall steps of " + strings.Join(ran, ", "), nil
}

// hostEffects are what removing a module's file does to the host beyond
// the file (M11 spec section 7).
var hostEffects = []struct{ module, path, effect string }{
	{"users", "/etc/ssh/sshd_config.d/00-darkpanel.conf", "sshd falls back to its other files and defaults (often password login on)"},
	{"fail2ban", "/etc/fail2ban/jail.d/zz-darkpanel.local", "fail2ban falls back to its package defaults"},
	{"tuning", "/etc/sysctl.d/99-zz-darkpanel.conf", "kernel parameters fall back to their boot values at the next boot"},
	{"firewall", "/etc/ufw/darkpanel-docker.nft", "Docker's published ports are open to everyone while Docker uses iptables; while it uses nftables UFW's default for routed traffic decides about them, and a default that Darkpanel changed goes back to allow"},
}

// hasSwap reports whether the manifest records the tuning module's swap
// file.
func (u *Uninstall) hasSwap() bool {
	return slices.ContainsFunc(u.entries, func(e core.OwnedEntry) bool {
		return e.Module == "tuning" && e.Kind == core.OwnedFile && e.Path == u.cfg.SwapFile
	})
}

// swapState reports whether the swap file is on and, if so, why turning it
// off is refused ("" when it is not): the guard tuning.swap.remove uses.
func (u *Uninstall) swapState() (bool, string, error) {
	data, err := u.cfg.ReadProc("/proc/swaps")
	if err != nil {
		return false, "", fmt.Errorf("read /proc/swaps: %w", err)
	}
	areas, err := platform.ParseSwaps(data)
	if err != nil {
		return false, "", err
	}
	i := slices.IndexFunc(areas, func(a platform.SwapArea) bool { return a.Path == u.cfg.SwapFile })
	if i < 0 {
		return false, "", nil
	}
	if data, err = u.cfg.ReadProc("/proc/meminfo"); err != nil {
		return false, "", fmt.Errorf("read /proc/meminfo: %w", err)
	}
	mem, err := platform.ParseMeminfo(data)
	if err != nil {
		return false, "", err
	}
	return true, platform.SwapoffRefusal(areas[i].Used, mem), nil
}

// swapOff turns the swap file off, checking the memory guard again.
func (u *Uninstall) swapOff(ctx context.Context) (string, error) {
	on, refusal, err := u.swapState()
	switch {
	case err != nil:
		return "", err
	case !on:
		return u.cfg.SwapFile + " is off", nil
	case refusal != "":
		return "", errors.New(refusal)
	}
	res, err := u.cfg.Exec.Run(ctx, core.Cmd{Path: platform.SwapoffPath, Args: []string{u.cfg.SwapFile}})
	if err != nil {
		return "", fmt.Errorf("swapoff %s: %w", u.cfg.SwapFile, err)
	}
	if res.ExitCode != 0 {
		return "", fmt.Errorf("swapoff %s exited %d: %s", u.cfg.SwapFile, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
	}
	return "turned off " + u.cfg.SwapFile, nil
}

// removeUnitSets removes the units of the unit sets before the files go,
// so no unit is left naming a removed script; the units step reloads
// systemd.
func (u *Uninstall) removeUnitSets(ctx context.Context, units []core.OwnedEntry) (string, error) {
	for _, e := range units {
		// Unit-set entries come from agent.db, so u.files exists.
		if err := u.files.Remove(ctx, e.Module, e.Path); err != nil {
			return "", err
		}
		if err := u.files.RemoveTimerStamp(filepath.Base(e.Path)); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("removed %d unit files", len(units)), nil
}

// cmpBool orders false before true.
func cmpBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

func (u *Uninstall) removeBlocks(ctx context.Context, blocks []core.OwnedEntry) (string, error) {
	for _, e := range blocks {
		if err := u.files.RemoveBlock(ctx, e.Module, e.Path, e.BlockID); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("removed %d marked blocks", len(blocks)), nil
}

// removeFiles removes the files, the managed directories with their
// contents, the service directories through RemoveServiceDir, which stops at
// a directory the module does not declare, the trees without Keep, and then
// the other directories. It names each Keep tree it leaves.
func (u *Uninstall) removeFiles(ctx context.Context, files, managed, serviceDirs, trees, keptTrees, dirs []core.OwnedEntry) (string, error) {
	for _, e := range files {
		var err error
		if u.files != nil {
			err = u.files.Remove(ctx, e.Module, e.Path)
		} else {
			err = removeTree(e.Path)
		}
		if err != nil {
			return "", err
		}
	}
	for _, e := range managed {
		if err := removeManagedDir(e.Path); err != nil {
			return "", err
		}
		if err := u.forget(ctx, e); err != nil {
			return "", err
		}
	}
	for _, e := range serviceDirs {
		// Service directories come from agent.db, so u.files exists.
		if err := u.files.RemoveServiceDir(ctx, e.Module, e.Path); err != nil {
			return "", err
		}
	}
	for _, e := range trees {
		if err := platform.RemoveTree(e.Path); err != nil {
			return "", err
		}
	}
	for _, e := range dirs {
		if err := removeTree(e.Path); err != nil {
			return "", err
		}
		if err := u.forget(ctx, e); err != nil {
			return "", err
		}
	}
	line := fmt.Sprintf("removed %d files and %d directories", len(files), len(managed)+len(serviceDirs)+len(trees)+len(dirs))
	for _, e := range keptTrees {
		line += "\nKept " + e.Path + ", host data of module " + e.Module
	}
	return line, nil
}

// removeManagedDir removes a managed directory with everything in it. A
// symlink in any component of the path is refused, never followed (ADR 0009);
// removeTree then removes a symlink inside the directory itself.
func removeManagedDir(path string) error {
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil
	case err != nil:
		return fmt.Errorf("install: open managed directory %s: %w", path, err)
	}
	_ = unix.Close(fd)
	return removeTree(path)
}

// removeUnits removes the unit files, then their drop-in directories when
// nothing else is left in them, and reloads systemd. The services step
// stopped and disabled every unit before any file went.
func (u *Uninstall) removeUnits(ctx context.Context, units, dirs []core.OwnedEntry) (string, error) {
	for _, e := range units {
		if e.Module != core.ModuleIDCore && u.files != nil {
			if err := u.files.Remove(ctx, e.Module, e.Path); err != nil {
				return "", err
			}
			continue
		}
		if err := os.Remove(e.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		if err := u.forget(ctx, e); err != nil {
			return "", err
		}
	}
	var left []string
	for _, e := range dirs {
		err := os.Remove(e.Path)
		switch {
		case errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST):
			left = append(left, e.Path)
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return "", err
		}
		if err := u.forget(ctx, e); err != nil {
			return "", err
		}
	}
	if err := u.cfg.Systemd.Reload(ctx); err != nil {
		return "", err
	}
	line := fmt.Sprintf("removed %d unit files and reloaded systemd", len(units))
	if len(left) > 0 {
		line += "; kept " + strings.Join(left, ", ") + ", which holds files Darkpanel did not write"
	}
	return line, nil
}

// stopUnit stops a module's unit, waits until it is down and disables it; a
// unit systemd does not know is left to the file removal.
func (u *Uninstall) stopUnit(ctx context.Context, unit string) error {
	st, err := u.cfg.Systemd.State(ctx, unit)
	if err != nil {
		return err
	}
	if st.LoadState == "not-found" {
		return nil
	}
	if err := u.cfg.Systemd.Stop(ctx, unit); err != nil {
		return err
	}
	if err := u.waitStopped(ctx, unit); err != nil {
		return err
	}
	// systemd goes on listing a failed unit after its file is gone.
	if st, err = u.cfg.Systemd.State(ctx, unit); err != nil {
		return err
	}
	if st.ActiveState == "failed" {
		if err := u.cfg.Systemd.ResetFailed(ctx, unit); err != nil {
			return err
		}
	}
	return u.cfg.Systemd.Disable(ctx, unit)
}

func (u *Uninstall) removeBinary(ctx context.Context) (string, error) {
	p := u.cfg.Layout.Paths
	for _, path := range []string{p.BinaryLink, p.BinaryDir} {
		if err := removeTree(path); err != nil {
			return "", err
		}
	}
	for _, e := range u.selectEntries(func(e core.OwnedEntry) bool {
		return e.Module == core.ModuleIDCore && (e.Path == p.BinaryLink || e.Path == p.BinaryDir)
	}) {
		if err := u.forget(ctx, e); err != nil {
			return "", err
		}
	}
	return "removed " + p.BinaryDir + " and " + p.BinaryLink, nil
}

// removeData removes the users, the data directory except agent.db, then the
// configuration directory with the agent key, and agent.db last, so a run
// that stops early can be planned again and still has the key unless the
// module steps already ran.
func (u *Uninstall) removeData(ctx context.Context, users []core.OwnedEntry) (string, error) {
	l, p := u.cfg.Layout, u.cfg.Layout.Paths
	var removed []string
	for _, e := range users {
		_, _, found, err := u.cfg.Users.Lookup(e.Path)
		if err != nil {
			return "", err
		}
		if !found {
			continue
		}
		res, err := u.cfg.Exec.Run(ctx, core.Cmd{Path: "/usr/sbin/userdel", Args: []string{e.Path}})
		if err != nil {
			return "", err
		}
		if res.ExitCode != 0 {
			return "", fmt.Errorf("userdel %s exited %d: %s", e.Path, res.ExitCode, strings.TrimSpace(string(res.Stderr)))
		}
		removed = append(removed, e.Path)
	}
	keep := map[string]bool{p.AgentDir: true, filepath.Join(p.AgentDir, AgentLockName): true}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		keep[p.AgentDB()+suffix] = true
	}
	if err := clearExcept(l.DataDir, keep); err != nil {
		return "", err
	}
	if err := removeTree(l.ConfigDir); err != nil {
		return "", err
	}
	// The agent lock stays held through the removal (Linux unlinks a locked
	// file); Run's deferred Close releases it, so no agent starts against a
	// half-removed data directory.
	if err := u.closeDB(); err != nil {
		return "", err
	}
	if err := removeTree(l.DataDir); err != nil {
		return "", err
	}
	line := "removed " + l.ConfigDir + " and " + l.DataDir
	if len(removed) > 0 {
		line += " and the users " + strings.Join(removed, ", ")
	}
	return line, nil
}

// clearExcept removes everything under dir except the paths in keep, going
// into a kept directory to clear the rest of it.
func clearExcept(dir string, keep map[string]bool) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		switch {
		case keep[path] && e.IsDir():
			if err := clearExcept(path, keep); err != nil {
				return err
			}
		case keep[path]:
		default:
			if err := removeTree(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// removeTree removes path and everything under it; a symlink is removed
// itself, never followed, and a missing path is not an error.
func removeTree(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return fmt.Errorf("refusing to remove %q", path)
	}
	st, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case st.IsDir():
		return os.RemoveAll(path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
