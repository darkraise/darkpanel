package backups

import (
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
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/core/schema"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/platform"
)

const gib = int64(1) << 30

// restoreFake is the runner of a restore: Pipe answers restic snapshots
// with snap, stats with size as the restore size, ls with listing, backup
// through backup (the summary of snapshot preRestoreID when nil), and
// restore by writing srv/a.txt under a target below writeUnder and then
// running restore. It records each call and whether the host's backup lock
// was held then, and reports each backup and restore to event.
type restoreFake struct {
	mu    sync.Mutex
	calls []core.Cmd
	held  []bool
	snap  map[string]any
	// others are what a listing by tag holds beside snap.
	others  []map[string]any
	size    int64
	listing string
	backup  func(cmd core.Cmd, stdout io.Writer) error
	restore func(cmd core.Cmd) error
	event   func(string)
	// onList runs before ls answers.
	onList func()
	// dump writes what restic dump prints ("file <path>" when nil), and
	// inputs are what each backup --stdin read.
	dump   func(cmd core.Cmd, stdout io.Writer) error
	inputs []string
	// locks are the repository's locks.
	locks lockedRepo
	// fails is what a subcommand ends with in place of its answer.
	fails map[string]error
	// writeUnder keeps a restore whose target is the host itself from
	// writing anything.
	writeUnder string
}

// preRestoreID is the snapshot restoreFake's backup takes.
var preRestoreID = strings.Repeat("ab", 32)

func preRestoreSummary(_ core.Cmd, stdout io.Writer) error {
	_, err := io.WriteString(stdout, `{"message_type":"summary","total_files_processed":3,"data_added":64,"snapshot_id":"`+preRestoreID+`"}`+"\n")
	return err
}

func (f *restoreFake) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	if !slices.Contains([]string{"list", "cat", "unlock"}, cmd.Args[0]) {
		return core.CmdResult{}, errors.New("restoreFake: unexpected Run")
	}
	f.record(ctx, cmd)
	return f.locks.run(cmd)
}

// record keeps cmd and whether the host's backup lock is held now.
func (f *restoreFake) record(ctx context.Context, cmd core.Cmd) {
	held := false
	if release, err := HostLock(ctx, 0); err != nil {
		held = true
	} else {
		release()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, cmd)
	f.held = append(f.held, held)
}

func (f *restoreFake) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("restoreFake: Stream")
}

func (f *restoreFake) Pipe(ctx context.Context, cmd core.Cmd, stdin io.Reader, stdout io.Writer) error {
	f.record(ctx, cmd)
	f.mu.Lock()
	fails := f.fails[cmd.Args[0]]
	f.mu.Unlock()
	if fails != nil {
		return fails
	}
	f.mu.Lock()
	snap, others, size, listing, backup, restore, event, dump := f.snap, f.others, f.size, f.listing, f.backup, f.restore, f.event, f.dump
	f.mu.Unlock()
	if sub := cmd.Args[0]; event != nil && (sub == "backup" || sub == "restore") {
		event("restic " + sub)
	}
	switch cmd.Args[0] {
	case "snapshots":
		list := []any{}
		if snap != nil {
			list = append(list, snap)
		}
		if slices.Contains(cmd.Args, "--tag") {
			for _, s := range others {
				list = append(list, s)
			}
		}
		return json.NewEncoder(stdout).Encode(list)
	case "stats":
		_, err := fmt.Fprintf(stdout, `{"total_size":%d,"total_file_count":3,"snapshots_count":1}`+"\n", size)
		return err
	case "ls":
		if f.onList != nil {
			f.onList()
		}
		_, err := io.WriteString(stdout, listing)
		return err
	case "backup":
		var in []byte
		if slices.Contains(cmd.Args, "--stdin") {
			var err error
			in, err = io.ReadAll(stdin)
			f.mu.Lock()
			f.inputs = append(f.inputs, string(in))
			f.mu.Unlock()
			if err != nil {
				return err
			}
		}
		if backup == nil {
			backup = preRestoreSummary
		}
		if err := backup(cmd, stdout); err != nil {
			return err
		}
		return readNothing(cmd, string(in))
	case "dump":
		if dump != nil {
			return dump(cmd, stdout)
		}
		args := resticArgs(cmd)
		_, err := io.WriteString(stdout, "file "+args[len(args)-1])
		return err
	case "restore":
		target, _ := optionValue(cmd.Args, "--target")
		if f.writeUnder != "" && strings.HasPrefix(target, f.writeUnder+"/") {
			if err := os.MkdirAll(filepath.Join(target, "srv"), 0o700); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(target, "srv", "a.txt"), []byte("restored"), 0o600); err != nil {
				return err
			}
		}
		if restore != nil {
			return restore(cmd)
		}
		return nil
	}
	return fmt.Errorf("restoreFake: unexpected restic %q", cmd.Args)
}

// ran are the calls of subcommand sub, in order.
func (f *restoreFake) ran(sub string) []core.Cmd {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []core.Cmd
	for _, c := range f.calls {
		if c.Args[0] == sub {
			out = append(out, c)
		}
	}
	return out
}

// taskUnits starts a task unit by running the agent task process in this
// test: the unit is active until RunTask returns, as systemd shows a
// transient service. Every other unit is the rig's.
type taskUnits struct {
	*fakeUnits
	run func(changeID, op string, attempt int)
	// runtime, when set, is where each unit gets its runtime directory, as
	// systemd makes one under /run and names it in RUNTIME_DIRECTORY.
	runtime string
}

func (u *taskUnits) StartTransientService(_ context.Context, name string, svc core.TransientService) error {
	u.record("StartTransientService " + name)
	u.set(name, true)
	go func() {
		defer u.set(name, false)
		if u.runtime != "" {
			dir := filepath.Join(u.runtime, svc.RuntimeDirectory)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return
			}
			_ = os.Setenv("RUNTIME_DIRECTORY", dir)
		}
		if attempt, err := strconv.Atoi(svc.ExecStart[5]); err == nil {
			u.run(svc.ExecStart[3], svc.ExecStart[4], attempt)
		}
	}()
	return nil
}

// restoreRig is a run rig whose module restores into a temporary tree, with
// an agent engine that starts task units and a second engine that is the
// task process, as cmd/darkpanel builds one for each unit.
type restoreRig struct {
	*runRig
	fake  *restoreFake
	mod   module
	files *platform.Files
	clock *coretest.FakeClock
	tasks *taskUnits
	dir   string // the restores tree
	free  uint64 // free bytes under dir
	// hostFree answers the free bytes of every other directory of the host.
	hostFree func(dir string) uint64
	eng      *lifecycle.Engine
	proc     *lifecycle.Engine
}

func newRestoreRig(t *testing.T, lockWait time.Duration) *restoreRig {
	t.Helper()
	rr := newRunRig(t)
	r := &restoreRig{runRig: rr, clock: coretest.NewFakeClock(agentT0), dir: filepath.Join(t.TempDir(), "restores"), free: 100 << 30}
	r.fake = &restoreFake{snap: resticSnap(0, agentT0.Add(-time.Hour), "darkpanel", "plan:nightly", "run", "kind:files"), size: 4096,
		writeUnder: r.dir}
	oldLock := HostLockPath
	HostLockPath = filepath.Join(t.TempDir(), "backup.lock")
	t.Cleanup(func() { HostLockPath = oldLock })
	r.mod = rr.m
	r.mod.d.restoresDir, r.mod.d.lockWait = r.dir, lockWait
	r.mod.d.free = func(dir string) (uint64, error) {
		switch {
		case dir == r.dir:
			return r.free, nil
		case r.hostFree != nil:
			return r.hostFree(dir), nil
		}
		return 0, fmt.Errorf("free space asked of %s, want %s", dir, r.dir)
	}
	r.files = platform.NewFiles(platform.FilesConfig{
		Owned: map[string][]core.OwnedPath{ID: {
			{Path: rr.unitDir, Kind: core.OwnedUnitSet, Pattern: UnitPattern},
			{Path: r.dir, Kind: core.OwnedTree, Keep: true},
		}},
		Ownership: platform.NewOwnership(rr.db), Clock: r.clock, TestMode: true,
	})
	r.tasks = &taskUnits{fakeUnits: rr.units, run: func(changeID, op string, attempt int) {
		if err := r.proc.RunTask(context.Background(), changeID, op, attempt); err != nil {
			t.Errorf("RunTask %s %s %d: %v", changeID, op, attempt, err)
		}
	}}
	r.eng, r.proc = r.open(true), r.open(false)
	return r
}

// open builds an engine over the rig's database: the agent's, which starts
// and follows task units, or a task process's, which has no unit client of
// its own.
func (r *restoreRig) open(agent bool) *lifecycle.Engine {
	r.t.Helper()
	reg, err := core.NewRegistry(r.mod)
	if err != nil {
		r.t.Fatal(err)
	}
	cfg := lifecycle.Config{
		Side: core.SideAgent, Registry: reg, Validator: schema.NewValidator(), Journal: lifecycle.NewAgentJournal(r.db), Redact: schema.Redact,
		Base: core.Env{HostID: runHost, DB: r.db, Exec: r.fake, Files: r.files, Tools: fakeTools{}, Sealer: coretest.Sealer{},
			Clock: r.clock, Log: slog.New(slog.DiscardHandler)},
		ModuleUnits: func(string) core.Units { return r.units },
	}
	if agent {
		cfg.Units, cfg.TaskBinary = r.tasks, testBinary
	}
	eng, err := lifecycle.New(cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(eng.Close)
	return eng
}

// until advances the clock poll by poll until done accepts change id.
func (r *restoreRig) until(id string, done func(core.ChangeView) bool) core.ChangeView {
	r.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		v, err := r.eng.Change(context.Background(), id)
		if err != nil {
			r.t.Fatal(err)
		}
		if done(v) {
			return v
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("change %s stays %s (owner %q, error %+v)", id, v.State, v.Owner, v.Error)
		}
		if r.clock.Pending() > 0 {
			r.clock.Advance(lifecycle.TaskPoll)
		}
		time.Sleep(time.Millisecond)
	}
}

// ended reports whether change v has come to its end, that of its recovery
// handler included.
func ended(v core.ChangeView) bool {
	return v.State != core.StateApplying && v.State != core.StateRecovering
}

func restoreRef(verb string) core.ActionRef {
	return core.ActionRef{Name: ID + ".restore." + verb, Version: 1}
}

func (r *restoreRig) planRestore(verb string, in any) (core.PlanView, error) {
	r.t.Helper()
	raw, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.eng.Plan(context.Background(), agentAdmin, restoreRef(verb), raw, core.PlanOptions{})
}

// act plans and applies backups.restore.<verb> with the plan's phrase and
// waits for the change to end; a failed change is the error.
func (r *restoreRig) act(verb string, in any) (core.ChangeView, error) {
	r.t.Helper()
	pv, err := r.planRestore(verb, in)
	if err != nil {
		return core.ChangeView{}, err
	}
	cv, err := r.eng.Apply(context.Background(), agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
	if err != nil {
		return cv, err
	}
	cv = r.until(cv.ID, ended)
	if cv.Error != nil {
		err = errcode.New(errcode.Code(cv.Error.Code), cv.Error.Message)
	}
	return cv, err
}

// copied applies backups.restore.copy and returns its change and output.
func (r *restoreRig) copied(in RestoreCopyInput) (core.ChangeView, RestoredCopy) {
	r.t.Helper()
	cv, err := r.act("copy", in)
	if err != nil || cv.State != core.StateCompleted {
		r.t.Fatalf("backups.restore.copy: %s, %v", cv.State, err)
	}
	var out RestoredCopy
	if err := json.Unmarshal(cv.Output, &out); err != nil {
		r.t.Fatalf("output %s: %v", cv.Output, err)
	}
	return cv, out
}

func (r *restoreRig) restores() []RestoredCopy {
	r.t.Helper()
	raw, err := r.eng.Read(context.Background(), viewer, restoreRef("list"), json.RawMessage(`{}`))
	if err != nil {
		r.t.Fatal(err)
	}
	var out RestoreList
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatal(err)
	}
	return out.Restores
}

// kept are the entries of the restores tree.
func (r *restoreRig) kept() []string {
	r.t.Helper()
	entries, err := os.ReadDir(r.dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// untouched fails the test unless the failed change id left nothing: no
// restic restore, no entry in the tree, no record and no effect.
func (r *restoreRig) untouched(id string) {
	r.t.Helper()
	if n := len(r.fake.ran("restore")); n != 0 {
		r.t.Errorf("restic restore ran %d times, want none", n)
	}
	if kept := r.kept(); len(kept) != 0 {
		r.t.Errorf("the restores tree holds %q, want nothing", kept)
	}
	if list := r.restores(); len(list) != 0 {
		r.t.Errorf("restores recorded: %+v, want none", list)
	}
	effects, err := r.eng.Effects(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, e := range effects {
		if e.State != core.EffectSkipped {
			r.t.Errorf("effect %d of the failed change is %s, want none made", e.Seq, e.State)
		}
	}
}

// resticArgs are a restic call's arguments before the global options the
// module appends.
func resticArgs(cmd core.Cmd) []string {
	if i := slices.Index(cmd.Args, "--repo"); i >= 0 {
		return cmd.Args[:i]
	}
	return cmd.Args
}

func TestRestoreCopy(t *testing.T) {
	id := snapID(0)
	listing := `{"time":"2026-12-06T11:00:00Z","paths":["/srv","/etc/app"],"id":"` + id + `","struct_type":"snapshot","message_type":"snapshot"}` + "\n" +
		`{"name":"a","type":"dir","path":"/srv/a","size":4096,"struct_type":"node","message_type":"node"}` + "\n" +
		`{"name":"one","type":"file","path":"/srv/a/one","size":10,"struct_type":"node","message_type":"node"}` + "\n" +
		`{"name":"link","type":"symlink","path":"/srv/a/link","size":7,"struct_type":"node","message_type":"node"}` + "\n" +
		`{"name":"app","type":"file","path":"/etc/app","size":20,"struct_type":"node","message_type":"node"}` + "\n"
	for _, tt := range []struct {
		name      string
		tags      []string
		snapPaths []string
		paths     []string
		wantTail  []string // the restic restore arguments after the target
		wantSized []string // the call that sized the copy
		wantSize  int64
		wantPath  string // below the restore's directory
	}{
		{
			name: "a whole snapshot", tags: []string{"darkpanel", "plan:nightly", "kind:files"}, snapPaths: []string{"/srv", "/etc/app"},
			wantSized: []string{"stats", "--no-lock", "--json", "--mode", "restore-size", id}, wantSize: 4096,
		},
		{
			name: "chosen paths", tags: []string{"darkpanel", "plan:nightly", "kind:files"}, snapPaths: []string{"/srv", "/etc/app"},
			paths: []string{"/srv/a", "/etc/app"}, wantTail: []string{"--include", "/srv/a", "--include", "/etc/app"},
			wantSized: []string{"ls", "--no-lock", "--json", "--recursive", id, "/srv/a", "/etc/app"}, wantSize: 30,
		},
		{
			name: "a database snapshot as its dump file", tags: []string{"darkpanel", "plan:nightly", "kind:db", "instance:pg1", "db:shop"},
			snapPaths: []string{"/pg1/shop.pgdump"},
			wantSized: []string{"stats", "--no-lock", "--json", "--mode", "restore-size", id}, wantSize: 4096, wantPath: "pg1/shop.pgdump",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRestoreRig(t, time.Hour)
			r.fake.snap["tags"], r.fake.snap["paths"] = tt.tags, tt.snapPaths
			r.fake.listing = listing
			if slices.Contains(tt.tags, "kind:db") {
				// Only a dump a run record names as succeeded is offered.
				r.addRuns("nightly", agentT0.Add(-2*time.Hour), 1, id)
			}
			cv, out := r.copied(RestoreCopyInput{Repo: "D1", Snapshot: id, Paths: tt.paths})
			dir := filepath.Join(r.dir, cv.ID)

			restores := r.fake.ran("restore")
			want := append([]string{"restore", id, "--target", dir}, tt.wantTail...)
			if len(restores) != 1 || !slices.Equal(resticArgs(restores[0]), want) {
				t.Fatalf("restic restore calls %q, want one of %q", restores, want)
			}
			sized := append(r.fake.ran("stats"), r.fake.ran("ls")...)
			if len(sized) != 1 || !slices.Equal(resticArgs(sized[0]), tt.wantSized) {
				t.Errorf("the copy was sized by %q, want one call of %q", sized, tt.wantSized)
			}
			if slices.Contains(r.fake.held, false) || len(r.fake.held) != 4 {
				t.Errorf("host lock held at each of the restic calls: %v, want four calls, all under the lock", r.fake.held)
			}
			if release, err := HostLock(context.Background(), 0); err != nil {
				t.Errorf("after the restore the host lock is still held: %v", err)
			} else {
				release()
			}
			allowedByRules(t, r.fake.calls)

			wantOut := RestoredCopy{ID: cv.ID, Snapshot: id, Paths: tt.paths, Path: filepath.Join(dir, tt.wantPath), Size: tt.wantSize,
				CreatedAt: out.CreatedAt}
			if wantOut.Paths == nil {
				wantOut.Paths = []string{}
			}
			if !slices.Equal(out.Paths, wantOut.Paths) || out.ID != wantOut.ID || out.Snapshot != id || out.Path != wantOut.Path ||
				out.Size != tt.wantSize || out.CreatedAt.IsZero() {
				t.Errorf("output %+v, want %+v with a creation time", out, wantOut)
			}
			if list := r.restores(); len(list) != 1 || list[0].ID != cv.ID || list[0].Path != wantOut.Path || list[0].Size != tt.wantSize ||
				list[0].Snapshot != id || !slices.Equal(list[0].Paths, wantOut.Paths) || !list[0].CreatedAt.Equal(out.CreatedAt) {
				t.Errorf("backups.restore.list = %+v, want the one restore %+v", list, wantOut)
			}
			if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
				t.Errorf("the restore's directory: %v, %v; want mode 0700", info, err)
			}
			if b, err := os.ReadFile(filepath.Join(dir, "srv", "a.txt")); err != nil || string(b) != "restored" { //nolint:gosec // G304: the test's temporary tree
				t.Fatalf("the restored file: %q, %v", b, err)
			}

			if _, err := r.eng.Undo(context.Background(), agentAdmin, cv.ID, nil); err != nil {
				t.Fatal(err)
			}
			if v := r.until(cv.ID, func(v core.ChangeView) bool { return v.State != core.StateUndoing }); v.State != core.StateReverted {
				t.Fatalf("the undo ended %s: %+v", v.State, v.Error)
			}
			if kept := r.kept(); len(kept) != 0 {
				t.Errorf("after the undo the restores tree holds %q, want nothing", kept)
			}
			if list := r.restores(); len(list) != 0 {
				t.Errorf("after the undo backups.restore.list = %+v, want none", list)
			}
		})
	}
}

func TestRestoreCopyRefusals(t *testing.T) {
	id := snapID(0)
	t.Run("inputs", func(t *testing.T) {
		r := newRestoreRig(t, time.Hour)
		for name, in := range map[string]RestoreCopyInput{
			"a snapshot id restic never gives": {Repo: "D1", Snapshot: "latest"},
			"a relative path":                  {Repo: "D1", Snapshot: id, Paths: []string{"srv"}},
			"a climbing path":                  {Repo: "D1", Snapshot: id, Paths: []string{"/srv/../etc"}},
			"a path with a control character":  {Repo: "D1", Snapshot: id, Paths: []string{"/srv/a\nb"}},
			"the same path twice":              {Repo: "D1", Snapshot: id, Paths: []string{"/srv", "/srv"}},
			"a path with a star":               {Repo: "D1", Snapshot: id, Paths: []string{"/srv/*"}},
			"a path with a question mark":      {Repo: "D1", Snapshot: id, Paths: []string{"/srv/a?"}},
			"a path with a bracket":            {Repo: "D1", Snapshot: id, Paths: []string{"/srv/[a]"}},
			"a path with a backslash":          {Repo: "D1", Snapshot: id, Paths: []string{`/srv/a\b`}},
		} {
			if _, err := r.planRestore("copy", in); errcode.From(err).Code != errcode.InvalidInput {
				t.Errorf("%s: %v, want %s", name, err, errcode.InvalidInput)
			}
		}
		if _, err := r.planRestore("copy", RestoreCopyInput{Repo: "D9", Snapshot: id}); errcode.From(err).Code != errcode.NotFound {
			t.Errorf("a destination with no repository here: %v, want %s", err, errcode.NotFound)
		}
		if n := len(r.fake.calls); n != 0 {
			t.Errorf("planning ran restic %d times, want none", n)
		}
	})
	t.Run("a snapshot the repository does not hold", func(t *testing.T) {
		r := newRestoreRig(t, time.Hour)
		r.fake.snap = nil
		cv, err := r.act("copy", RestoreCopyInput{Repo: "D1", Snapshot: id})
		if errcode.From(err).Code != errcode.NotFound || cv.State != core.StateFailed {
			t.Errorf("change %s, %v; want failed with %s", cv.State, err, errcode.NotFound)
		}
		r.untouched(cv.ID)
	})
	// restic lists nothing for a path the snapshot does not hold and exits 0,
	// and a restore of it writes nothing.
	t.Run("a chosen path the snapshot does not hold", func(t *testing.T) {
		r := newRestoreRig(t, time.Hour)
		r.fake.listing = `{"struct_type":"snapshot","id":"` + id + `"}` + "\n" +
			`{"name":"a","type":"dir","path":"/srv/a","size":4096,"struct_type":"node"}` + "\n" +
			`{"name":"one","type":"file","path":"/srv/a/one","size":10,"struct_type":"node"}` + "\n"
		cv, err := r.act("copy", RestoreCopyInput{Repo: "D1", Snapshot: id, Paths: []string{"/srv/a", "/srv/b"}})
		if errcode.From(err).Code != errcode.InvalidInput || cv.State != core.StateFailed || !strings.Contains(fmt.Sprint(err), "/srv/b") {
			t.Errorf("change %s, %v; want failed with %s naming /srv/b", cv.State, err, errcode.InvalidInput)
		}
		r.untouched(cv.ID)
	})
	// Wrapped around, these three sizes sum to 8 bytes.
	t.Run("sizes that sum past what a size holds", func(t *testing.T) {
		r := newRestoreRig(t, time.Hour)
		r.free = 1 << 62
		r.fake.listing = `{"name":"a","type":"dir","path":"/srv/a","size":4096,"struct_type":"node"}` + "\n" +
			`{"name":"one","type":"file","path":"/srv/a/one","size":9223372036854775807,"struct_type":"node"}` + "\n" +
			`{"name":"two","type":"file","path":"/srv/a/two","size":9223372036854775807,"struct_type":"node"}` + "\n" +
			`{"name":"ten","type":"file","path":"/srv/a/ten","size":10,"struct_type":"node"}` + "\n"
		cv, err := r.act("copy", RestoreCopyInput{Repo: "D1", Snapshot: id, Paths: []string{"/srv/a"}})
		if err == nil || cv.State != core.StateFailed {
			t.Errorf("change %s, %v; want failed: the sizes cannot be summed", cv.State, err)
		}
		r.untouched(cv.ID)
	})
	t.Run("a failed restore leaves nothing", func(t *testing.T) {
		r := newRestoreRig(t, time.Hour)
		r.fake.restore = func(core.Cmd) error {
			return &platform.StreamExit{Code: 1, Stderr: "Fatal: write /x: no space left on device\n"}
		}
		cv, err := r.act("copy", RestoreCopyInput{Repo: "D1", Snapshot: id})
		if errcode.From(err).Code != errcode.BackupsNoSpace || cv.State != core.StateFailed {
			t.Errorf("change %s, %v; want failed with %s", cv.State, err, errcode.BackupsNoSpace)
		}
		if strings.Contains(fmt.Sprint(err), repoPassword) || strings.Contains(fmt.Sprint(err), repoSecret) {
			t.Errorf("the error holds a secret: %v", err)
		}
		if kept := r.kept(); len(kept) != 0 {
			t.Errorf("the restores tree holds %q after a failed restore, want nothing", kept)
		}
		if list := r.restores(); len(list) != 0 {
			t.Errorf("a failed restore is listed: %+v", list)
		}
	})
}

// TestRestoreSFTPFiles: in a task unit the SFTP key and known_hosts go to
// the unit's own runtime directory, and outside one the restore runs
// nothing rather than write them elsewhere.
func TestRestoreSFTPFiles(t *testing.T) {
	r := newRestoreRig(t, time.Hour)
	withSSH(t, true)
	target := controller.Target{Kind: controller.KindSFTP, Host: "h", Port: 2222, User: "bk", BasePath: "/srv/backups",
		KnownHosts: "[h]:2222 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEXAMPLE"}
	raw, err := json.Marshal(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.db.Write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE backups_repos SET target_json = ?, location = ? WHERE destination_id = 'D1'`, string(raw), target.Location("web-1"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	elsewhere := withRuntimeBase(t)

	t.Setenv("RUNTIME_DIRECTORY", "")
	cv, err := r.act("copy", RestoreCopyInput{Repo: "D1", Snapshot: snapID(0)})
	if err == nil || cv.State != core.StateFailed || len(r.fake.calls) != 0 {
		t.Errorf("outside a task unit: change %s, %v, %d restic calls; want failed with none", cv.State, err, len(r.fake.calls))
	}

	unitDir := t.TempDir()
	t.Setenv("RUNTIME_DIRECTORY", unitDir)
	r.copied(RestoreCopyInput{Repo: "D1", Snapshot: snapID(0)})
	if len(r.fake.calls) != 4 {
		t.Fatalf("restic ran %d times, want 4", len(r.fake.calls))
	}
	for _, c := range r.fake.calls {
		o, _ := optionValue(c.Args, "-o")
		if !strings.Contains(o, " -i "+unitDir+"/backups-sftp-") || !strings.Contains(o, "UserKnownHostsFile="+unitDir+"/backups-sftp-") {
			t.Errorf("restic %s reads its SFTP files from %q, want them under %s", c.Args[0], o, unitDir)
		}
	}
	for _, dir := range []string{unitDir, elsewhere} {
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Errorf("%d entries remain under %s after the restore", len(entries), dir)
		}
	}
}

func TestRestoreNoSpace(t *testing.T) {
	id := snapID(0)
	nine := `{"struct_type":"snapshot","id":"` + id + `"}` + "\n" +
		`{"name":"a","type":"dir","path":"/srv/a","size":123456789,"struct_type":"node"}` + "\n" +
		`{"name":"big","type":"file","path":"/srv/a/big","size":6442450944,"struct_type":"node"}` + "\n" +
		`{"name":"more","type":"file","path":"/srv/a/more","size":3221225472,"struct_type":"node"}` + "\n"
	for _, tt := range []struct {
		name  string
		paths []string
		size  int64 // what stats answers
		free  int64
		fits  bool
	}{
		{"a whole snapshot of 9 GiB with 9.5 GiB free", nil, 9 * gib, 9*gib + gib/2, false},
		{"chosen paths of 9 GiB with 9.5 GiB free", []string{"/srv/a"}, 1, 9*gib + gib/2, false},
		{"one byte more than free space less 1 GiB", nil, 9*gib + 1, 10 * gib, false},
		{"exactly free space less 1 GiB", nil, 9 * gib, 10 * gib, true},
		{"less than 1 GiB free", nil, 1, gib / 2, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRestoreRig(t, time.Hour)
			r.fake.size, r.fake.listing, r.free = tt.size, nine, uint64(tt.free) //nolint:gosec // G115: positive test sizes
			cv, err := r.act("copy", RestoreCopyInput{Repo: "D1", Snapshot: id, Paths: tt.paths})
			for _, c := range r.fake.ran("stats") {
				if slices.Contains(c.Args, "--include") {
					t.Errorf("restic stats ran with --include, which restic 0.20.0 does not have: %q", c.Args)
				}
			}
			allowedByRules(t, r.fake.calls)
			if tt.fits {
				if err != nil || cv.State != core.StateCompleted {
					t.Errorf("change %s, %v; want completed", cv.State, err)
				}
				return
			}
			if errcode.From(err).Code != errcode.BackupsNoSpace || cv.State != core.StateFailed {
				t.Errorf("change %s, %v; want failed with %s", cv.State, err, errcode.BackupsNoSpace)
			}
			r.untouched(cv.ID)
		})
	}
}

func TestRestoreBusy(t *testing.T) {
	r := newRestoreRig(t, 50*time.Millisecond)
	ctx := context.Background()
	if d := Module().(module).d; d.lockWait != time.Hour || d.restoresDir != "/var/lib/darkpanel-data/restores" {
		t.Errorf("the module waits %s for the host lock and restores into %s; want 1h0m0s and /var/lib/darkpanel-data/restores",
			d.lockWait, d.restoresDir)
	}
	// As a backup run holds it.
	release, err := HostLock(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ran := false
	if err := withHostLock(ctx, 50*time.Millisecond, func() error { ran = true; return nil }); errcode.From(err).Code != errcode.BackupsBusy || ran {
		t.Errorf("withHostLock while a run holds the lock: %v, ran %v; want %s without running", err, ran, errcode.BackupsBusy)
	}

	r.apply("create", validPlan("nightly"))
	r.units.set(serviceName("nightly"), true)
	pv, err := r.planRestore("copy", RestoreCopyInput{Repo: "D1", Snapshot: snapID(0)})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool {
		return strings.Contains(l.Text, "nightly") && strings.Contains(l.Text, "running")
	}) {
		t.Errorf("the plan %+v names no running backup, want plan nightly", pv.Diff)
	}
	cv, err := r.act("copy", RestoreCopyInput{Repo: "D1", Snapshot: snapID(0)})
	if errcode.From(err).Code != errcode.BackupsBusy || cv.State != core.StateFailed {
		t.Errorf("a restore that could not take the host lock: change %s, %v; want failed with %s", cv.State, err, errcode.BackupsBusy)
	}
	if n := len(r.fake.calls); n != 0 {
		t.Errorf("restic ran %d times without the host lock", n)
	}
	r.untouched(cv.ID)

	release()
	sentinel := errors.New("from fn")
	if err := withHostLock(ctx, 50*time.Millisecond, func() error {
		if _, err := HostLock(ctx, 0); errcode.From(err).Code != errcode.BackupsBusy {
			t.Errorf("inside withHostLock a second HostLock: %v, want %s", err, errcode.BackupsBusy)
		}
		return sentinel
	}); !errors.Is(err, sentinel) {
		t.Errorf("withHostLock answered %v, want its function's error", err)
	}
	if again, err := HostLock(ctx, 0); err != nil {
		t.Errorf("after withHostLock the lock is still held: %v", err)
	} else {
		again()
	}
}

func TestRestoreDelete(t *testing.T) {
	r := newRestoreRig(t, time.Hour)
	ctx := context.Background()
	cv, out := r.copied(RestoreCopyInput{Repo: "D1", Snapshot: snapID(0)})
	dir := filepath.Join(r.dir, cv.ID)

	pv, err := r.planRestore("delete", RestoreDeleteInput{ID: out.ID})
	if err != nil {
		t.Fatal(err)
	}
	if pv.Confirmation != out.ID {
		t.Errorf("delete asks for the phrase %q, want the restore id %s", pv.Confirmation, out.ID)
	}
	if _, err := r.eng.Apply(ctx, agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: "delete"}); err == nil {
		t.Error("delete applied with a wrong phrase")
	}
	if _, err := os.Stat(filepath.Join(dir, "srv", "a.txt")); err != nil {
		t.Fatalf("after a refused delete: %v", err)
	}
	for name, id := range map[string]string{"an unknown id": "01JZZZZZZZZZZZZZZZZZZZZZZZ", "a path": "../" + out.ID, "nothing": ""} {
		_, err := r.planRestore("delete", RestoreDeleteInput{ID: id})
		want := errcode.InvalidInput
		if name == "an unknown id" {
			want = errcode.NotFound
		}
		if errcode.From(err).Code != want {
			t.Errorf("delete of %s: %v, want %s", name, err, want)
		}
	}

	del, err := r.act("delete", RestoreDeleteInput{ID: out.ID})
	if err != nil || del.State != core.StateCompleted {
		t.Fatalf("backups.restore.delete: %s, %v", del.State, err)
	}
	if kept := r.kept(); len(kept) != 0 {
		t.Errorf("after the delete the restores tree holds %q", kept)
	}
	if list := r.restores(); len(list) != 0 {
		t.Errorf("after the delete backups.restore.list = %+v", list)
	}
	if _, err := r.planRestore("delete", RestoreDeleteInput{ID: out.ID}); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("a second delete: %v, want %s", err, errcode.NotFound)
	}
}

// TestRestoreSurvivesAgentRestart: the restore runs in its task unit, so an
// agent that restarts meanwhile neither stops it nor starts it again, and
// records the change once the unit has ended.
func TestRestoreSurvivesAgentRestart(t *testing.T) {
	r := newRestoreRig(t, time.Hour)
	ctx := context.Background()
	started, finish := make(chan struct{}), make(chan struct{})
	r.fake.restore = func(core.Cmd) error {
		close(started)
		<-finish
		return nil
	}
	pv, err := r.planRestore("copy", RestoreCopyInput{Repo: "D1", Snapshot: snapID(0)})
	if err != nil {
		t.Fatal(err)
	}
	cv, err := r.eng.Apply(ctx, agentAdmin, pv.PlanID, core.ApplyOptions{})
	if err != nil || cv.State != core.StateApplying {
		t.Fatalf("Apply = %s, %v; want applying", cv.State, err)
	}
	select {
	case <-started:
	case <-time.After(20 * time.Second):
		t.Fatal("the restore did not start")
	}
	unit := lifecycle.TaskUnitName(cv.ID, core.TaskOpApply, 1)

	r.eng.Close()
	r.eng = r.open(true)
	if err := r.eng.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if r.clock.Pending() > 0 {
			r.clock.Advance(lifecycle.TaskPoll)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if st, err := r.units.State(ctx, unit); err != nil || st.ActiveState != "active" {
		t.Errorf("after the agent restarted, unit %s is %q, %v; want still active", unit, st.ActiveState, err)
	}
	if v, err := r.eng.Change(ctx, cv.ID); err != nil || v.State != core.StateRecovering {
		t.Errorf("while its unit runs the change is %s, %v; want recovering, which follows the unit", v.State, err)
	}

	close(finish)
	done := r.until(cv.ID, func(v core.ChangeView) bool { return v.State != core.StateRecovering })
	var out RestoredCopy
	if err := json.Unmarshal(done.Output, &out); err != nil || done.State != core.StateCompleted || out.ID != cv.ID ||
		out.Path != filepath.Join(r.dir, cv.ID) {
		t.Errorf("change %s with output %s (%v, error %+v); want completed with the restore at %s",
			done.State, done.Output, err, done.Error, filepath.Join(r.dir, cv.ID))
	}
	if starts := r.units.take(); !slices.Equal(starts, []string{"StartTransientService " + unit}) {
		t.Errorf("unit calls %q, want the one start of %s", starts, unit)
	}
	if n := len(r.fake.ran("restore")); n != 1 {
		t.Errorf("restic restore ran %d times, want once", n)
	}
}

// TestRestoreCopyCutOff: a restore killed while restic writes, alone or with
// the whole host, fails and frees backups:restore, so another can start.
// What it wrote goes with its undo, or once a later restore has ended that,
// with backups.restore.delete.
func TestRestoreCopyCutOff(t *testing.T) {
	r := newRestoreRig(t, time.Hour)
	ctx := context.Background()
	in := RestoreCopyInput{Repo: "D1", Snapshot: snapID(0)}
	cut := func(host bool) core.ChangeView {
		t.Helper()
		started, die := make(chan struct{}), make(chan struct{})
		r.fake.restore = func(core.Cmd) error {
			close(started)
			<-die
			goruntime.Goexit()
			return nil
		}
		pv, err := r.planRestore("copy", in)
		if err != nil {
			t.Fatal(err)
		}
		cv, err := r.eng.Apply(ctx, agentAdmin, pv.PlanID, core.ApplyOptions{})
		if err != nil {
			t.Fatal(err)
		}
		<-started
		if host {
			r.eng.Close()
		}
		close(die)
		if host {
			r.eng = r.open(true)
			if err := r.eng.Recover(ctx); err != nil {
				t.Fatal(err)
			}
		}
		cv = r.until(cv.ID, ended)
		r.fake.restore = nil
		if cv.State != core.StateFailed || cv.Error == nil || cv.Error.Message != "the task ended without recording a result" {
			t.Fatalf("a restore cut off (with its host: %t) ended %s: %+v, want failed because its task ended", host, cv.State, cv.Error)
		}
		if kept := r.kept(); !slices.Contains(kept, cv.ID) {
			t.Fatalf("the restores tree holds %q, want what restore %s wrote", kept, cv.ID)
		}
		return cv
	}

	for _, host := range []bool{false, true} {
		cv := cut(host)
		if _, err := r.eng.Undo(ctx, agentAdmin, cv.ID, nil); err != nil {
			t.Fatal(err)
		}
		if v := r.until(cv.ID, func(v core.ChangeView) bool { return v.State != core.StateUndoing }); v.State != core.StateReverted {
			t.Errorf("the undo ended %s: %+v", v.State, v.Error)
		}
		if kept := r.kept(); len(kept) != 0 {
			t.Errorf("after the undo the restores tree holds %q, want nothing", kept)
		}
	}

	left := cut(false)
	_, whole := r.copied(in)
	if _, err := r.eng.Undo(ctx, agentAdmin, left.ID, nil); errcode.From(err).Code != errcode.UndoConflict {
		t.Fatalf("an undo after a later restore: %v, want %s", err, errcode.UndoConflict)
	}
	if list := r.restores(); len(list) != 1 || list[0].ID != whole.ID {
		t.Errorf("backups.restore.list = %+v, want the whole copy %s alone", list, whole.ID)
	}
	del, err := r.act("delete", RestoreDeleteInput{ID: left.ID})
	if err != nil || del.State != core.StateCompleted {
		t.Fatalf("backups.restore.delete of the cut-off restore: %s, %v", del.State, err)
	}
	if kept := r.kept(); !slices.Equal(kept, []string{whole.ID}) {
		t.Errorf("after the delete the restores tree holds %q, want %s alone", kept, whole.ID)
	}
	if _, err := r.planRestore("delete", RestoreDeleteInput{ID: left.ID}); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("a second delete: %v, want %s", err, errcode.NotFound)
	}

	// A copy whose directory somebody removed is still undone.
	cv, out := r.copied(in)
	if err := os.RemoveAll(out.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := r.eng.Undo(ctx, agentAdmin, cv.ID, nil); err != nil {
		t.Fatal(err)
	}
	if v := r.until(cv.ID, func(v core.ChangeView) bool { return v.State != core.StateUndoing }); v.State != core.StateReverted || len(r.restores()) != 1 {
		t.Errorf("the undo of a copy without its directory ended %s: %+v, with %+v listed", v.State, v.Error, r.restores())
	}
}
