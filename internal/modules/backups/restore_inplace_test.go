package backups

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// inplaceRig is a restore rig whose host has the Docker daemon of
// stopDocker, a runtime directory for each task unit, and only the paths in
// on: "dir", "file", "link", "fifo", "socket" or "device" each.
type inplaceRig struct {
	*restoreRig
	docker *stopDocker
	on     map[string]string
	// links are where the paths that are links lead.
	links map[string]string
	// files are the paths of the host whose size, other names or file system
	// matter.
	files map[string]hostFile
}

// hostFile is what lstat tells of a path.
type hostFile struct {
	fs.FileInfo
	size   int64
	holes  int64 // how much of size takes no room
	time   time.Time
	linked bool   // the file has another name
	dev    uint64 // its file system
}

func (f hostFile) Size() int64 { return f.size }

func (f hostFile) ModTime() time.Time { return f.time }

func (f hostFile) Sys() any {
	st := &syscall.Stat_t{Nlink: 1, Dev: f.dev, Blocks: (f.size - f.holes + 4095) / 4096 * 8}
	if f.linked {
		st.Nlink++
	}
	return st
}

func newInplaceRig(t *testing.T) *inplaceRig {
	t.Helper()
	r := &inplaceRig{restoreRig: newRestoreRig(t, time.Hour), on: map[string]string{}, links: map[string]string{}, files: map[string]hostFile{}}
	r.hostFree = func(string) uint64 { return 100 << 30 }
	r.docker = r.useStopDocker()
	r.fake.event = r.docker.add
	t.Setenv("RUNTIME_DIRECTORY", "")
	r.tasks.runtime = t.TempDir()

	dir := t.TempDir()
	file, link := filepath.Join(dir, "f"), filepath.Join(dir, "l")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	fifo, socket := filepath.Join(dir, "p"), filepath.Join(dir, "s")
	if err := errors.Join(syscall.Mkfifo(fifo, 0o600), syscall.Mknod(socket, syscall.S_IFSOCK|0o600, 0)); err != nil {
		t.Fatal(err)
	}
	infos := map[string]fs.FileInfo{}
	for kind, p := range map[string]string{"dir": dir, "file": file, "link": link, "fifo": fifo, "socket": socket, "device": os.DevNull} {
		info, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		infos[kind] = info
	}
	oldDocker, oldLstat, oldWalk, oldEval := newDocker, lstatPath, walkDir, evalSymlinks
	newDocker = func() *dockerapi.Client { return dockerapi.New(r.docker.sock) }
	lstatPath = func(p string) (fs.FileInfo, error) {
		if f, ok := r.files[p]; ok {
			f.FileInfo = infos[cmp.Or(r.on[p], "file")]
			return f, nil
		}
		if kind, ok := r.on[p]; ok {
			return infos[kind], nil
		}
		if p == "/" {
			return infos["dir"], nil
		}
		for _, known := range slices.AppendSeq(slices.Collect(maps.Keys(r.on)), maps.Keys(r.files)) {
			if strings.HasPrefix(known, p+"/") {
				return infos["dir"], nil
			}
		}
		return nil, &fs.PathError{Op: "lstat", Path: p, Err: fs.ErrNotExist}
	}
	walkDir = func(root string, fn fs.WalkDirFunc) error {
		for _, p := range slices.Sorted(maps.Keys(r.on)) {
			if p != root && !strings.HasPrefix(p, root+"/") {
				continue
			}
			if err := fn(p, fs.FileInfoToDirEntry(infos[r.on[p]]), nil); err != nil {
				return err
			}
		}
		return nil
	}
	evalSymlinks = func(p string) (string, error) {
		for from, to := range r.links {
			if p == from || strings.HasPrefix(p, from+"/") {
				return to + strings.TrimPrefix(p, from), nil
			}
		}
		return p, nil
	}
	t.Cleanup(func() { newDocker, lstatPath, walkDir, evalSymlinks = oldDocker, oldLstat, oldWalk, oldEval })
	return r
}

// volumeSnapshot makes the rig's snapshot one of volume pgdata, read at
// mount.
func (r *inplaceRig) volumeSnapshot(mount string) {
	r.fake.snap = resticSnap(0, agentT0.Add(-time.Hour), "darkpanel", "plan:nightly", "run", "kind:volume", "volume:pgdata")
	r.fake.snap["paths"] = []string{mount}
}

// restored applies backups.restore.inplace and returns its change and
// output.
func (r *inplaceRig) restored(in RestoreInplaceInput) (core.ChangeView, RestoredInplace) {
	r.t.Helper()
	cv, err := r.act("inplace", in)
	if err != nil || cv.State != core.StateCompleted {
		r.t.Fatalf("backups.restore.inplace: %s, %v", cv.State, err)
	}
	var out RestoredInplace
	if err := json.Unmarshal(cv.Output, &out); err != nil {
		r.t.Fatalf("output %s: %v", cv.Output, err)
	}
	return cv, out
}

// changing are the restic calls that write to the repository or the host.
func (r *inplaceRig) changing() []string {
	var out []string
	for _, sub := range []string{"backup", "restore"} {
		for _, c := range r.fake.ran(sub) {
			out = append(out, strings.Join(resticArgs(c), " "))
		}
	}
	return out
}

// row is the record of restore id: "kind target paths pre-restore outcome".
func (r *inplaceRig) row(id string) string {
	r.t.Helper()
	var kind, target, paths, pre, outcome string
	err := r.db.Read().QueryRow(`SELECT kind, target, path, pre_restore_snapshot, outcome FROM backups_restores WHERE id = ?`, id).
		Scan(&kind, &target, &paths, &pre, &outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.Join([]string{kind, target, paths, pre, outcome}, " ")
}

// stopFiles are the names of the stop-state files.
func (r *planRig) stopFiles() []string {
	r.t.Helper()
	entries, err := os.ReadDir(r.stateDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		r.t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

const inplaceListing = `{"struct_type":"snapshot"}` + "\n" +
	`{"name":"a","type":"dir","path":"/srv/a","size":4096,"struct_type":"node"}` + "\n" +
	`{"name":"one","type":"file","path":"/srv/a/one","size":10,"struct_type":"node"}` + "\n" +
	`{"name":"app","type":"file","path":"/etc/app","size":20,"struct_type":"node"}` + "\n"

func TestInplaceFiles(t *testing.T) {
	id := snapID(0)
	preTags := "darkpanel,pre-restore,restore-of:nightly,kind:files"

	t.Run("chosen paths", func(t *testing.T) {
		r := newInplaceRig(t)
		r.fake.listing = inplaceListing
		r.on["/srv/a"] = "dir" // /etc/app is gone from the host
		in := RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files", Paths: []string{"/srv/a", "/etc/app"}}
		pv, err := r.planRestore("inplace", in)
		if err != nil {
			t.Fatal(err)
		}
		if pv.Confirmation != "nightly" {
			t.Errorf("the plan asks for the phrase %q, want the plan slug nightly", pv.Confirmation)
		}
		if !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool {
			return strings.Contains(l.Text, "does not hold") && strings.Contains(l.Text, "stay")
		}) {
			t.Errorf("the plan %+v does not say that files absent from the snapshot stay", pv.Diff)
		}
		if got := r.changing(); len(got) != 0 {
			t.Fatalf("planning ran %q", got)
		}

		cv, out := r.restored(in)
		backups, restores := r.fake.ran("backup"), r.fake.ran("restore")
		if len(backups) != 1 || len(restores) != 1 {
			t.Fatalf("restic ran %q, want one backup and one restore", r.changing())
		}
		b := backups[0].Args
		if tags := values(b, "--tag"); !slices.Equal(tags, []string{preTags}) || strings.Contains(strings.Join(b, " "), "plan:") {
			t.Errorf("the pre-restore snapshot is tagged %q, want %q and no plan: tag", tags, preTags)
		}
		if got := operands(b); !slices.Equal(got, []string{"/srv/a"}) {
			t.Errorf("the pre-restore snapshot reads %q, want the one target that exists, /srv/a", got)
		}
		if host, _ := optionValue(b, "--host"); host != runHost {
			t.Errorf("the pre-restore snapshot has --host %q, want this host's id", host)
		}
		if ex := values(b, "--exclude"); !slices.Equal(ex, fixedExcludes) {
			t.Errorf("the pre-restore snapshot excludes %q, want the fixed excludes %q", ex, fixedExcludes)
		}
		want := []string{"restore", id, "--target", "/", "--include", "/srv/a", "--include", "/etc/app"}
		if got := resticArgs(restores[0]); !slices.Equal(got, want) {
			t.Errorf("restic %q, want %q", got, want)
		}
		if events := r.docker.take(); !slices.Equal(events, []string{"restic backup", "restic restore"}) {
			t.Errorf("events %q, want the pre-restore snapshot before the restore, and no container touched", events)
		}
		// Three plans read the snapshot; the task runs list locks, snapshots,
		// ls, backup and restore.
		if n := len(r.fake.held); n != 8 || slices.Contains(r.fake.held[3:], false) || slices.Contains(r.fake.held[:3], true) {
			t.Errorf("host lock held at the restic calls: %v, want only the task's five", r.fake.held)
		}
		allowedByRules(t, r.fake.calls)
		wantOut := RestoredInplace{Snapshot: id, Kind: "files", Targets: in.Paths, PreRestoreSnapshot: preRestoreID}
		if out.Snapshot != wantOut.Snapshot || out.Kind != "files" || !slices.Equal(out.Targets, in.Paths) || out.PreRestoreSnapshot != preRestoreID {
			t.Errorf("output %+v, want %+v", out, wantOut)
		}
		if got, want := r.row(cv.ID), `files / ["/srv/a","/etc/app"] `+preRestoreID+" succeeded"; got != want {
			t.Errorf("the restore's record %q, want %q", got, want)
		}
		if list := r.restores(); len(list) != 0 {
			t.Errorf("backups.restore.list names a restore in place as a copy: %+v", list)
		}
	})

	t.Run("a whole snapshot", func(t *testing.T) {
		r := newInplaceRig(t)
		r.on["/srv"], r.on["/etc/app"] = "dir", "file"
		_, out := r.restored(RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files"})
		// restic is told the paths that were checked, so it restores nothing
		// a snapshot holds beside the paths it declares.
		want := []string{"backup --json --tag " + preTags, "restore " + id + " --target / --include /srv --include /etc/app"}
		got := r.changing()
		if len(got) != 2 || !strings.HasPrefix(got[0], want[0]) || !strings.HasSuffix(got[0], " /srv /etc/app") || got[1] != want[1] {
			t.Errorf("restic ran %q, want a pre-restore snapshot of /srv and /etc/app, then %q", got, want[1])
		}
		if !slices.Equal(out.Targets, []string{"/srv", "/etc/app"}) {
			t.Errorf("targets %q, want the snapshot's paths", out.Targets)
		}
		sized := append(r.fake.ran("ls"), r.fake.ran("stats")...)
		if want := []string{"ls", "--no-lock", "--json", "--recursive", id, "/srv", "/etc/app"}; len(sized) != 1 || !slices.Equal(resticArgs(sized[0]), want) {
			t.Errorf("the restore was sized by %q, want one call of %q", sized, want)
		}
		allowedByRules(t, r.fake.calls)
	})

	t.Run("nothing to overwrite", func(t *testing.T) {
		r := newInplaceRig(t)
		r.fake.listing = inplaceListing
		cv, out := r.restored(RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files", Paths: []string{"/srv/a"}})
		if got := r.changing(); len(got) != 1 || !strings.HasPrefix(got[0], "restore ") || out.PreRestoreSnapshot != "" {
			t.Errorf("restic ran %q with pre-restore snapshot %q; want the restore alone, since no target exists", got, out.PreRestoreSnapshot)
		}
		if got, want := r.row(cv.ID), `files / ["/srv/a"]  succeeded`; got != want {
			t.Errorf("the restore's record %q, want %q", got, want)
		}
	})

	t.Run("a file where the snapshot has a directory", func(t *testing.T) {
		r := newInplaceRig(t)
		r.fake.listing = inplaceListing
		r.on["/srv"] = "file" // restic replaces it by the directory /srv
		r.restored(RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files", Paths: []string{"/srv/a"}})
		if b := r.fake.ran("backup"); len(b) != 1 || !slices.Equal(operands(b[0].Args), []string{"/srv"}) {
			t.Errorf("pre-restore snapshots %q, want one of the file /srv that the restore replaces", r.changing())
		}
	})

	t.Run("refused roots", func(t *testing.T) {
		r := newInplaceRig(t)
		for _, root := range RefusedRoots {
			for _, p := range []string{root, root + "/x"} {
				_, err := r.planRestore("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files", Paths: []string{"/srv/a", p}})
				if errcode.From(err).Code != errcode.BackupsSourceRefused {
					t.Errorf("a restore in place of %s: %v, want %s", p, err, errcode.BackupsSourceRefused)
				}
			}
		}
		if n := len(r.fake.calls); n != 0 {
			t.Errorf("restic ran %d times for refused paths, want none", n)
		}
		// A whole snapshot restores every path it names.
		r.fake.snap["paths"] = []string{"/srv", "/etc/darkpanel/keys"}
		if _, err := r.planRestore("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files"}); errcode.From(err).Code != errcode.BackupsSourceRefused {
			t.Errorf("a whole snapshot that names /etc/darkpanel/keys: %v, want %s", err, errcode.BackupsSourceRefused)
		}
		if got := r.changing(); len(got) != 0 {
			t.Errorf("restic ran %q for refused paths", got)
		}
	})

	t.Run("refusals in the task change nothing", func(t *testing.T) {
		for name, tt := range map[string]struct {
			prepare func(r *inplaceRig)
			paths   []string
			want    errcode.Code // "" for any failure
			backups int
		}{
			"a path the snapshot does not hold": {func(r *inplaceRig) { r.on["/srv/b"] = "dir" }, []string{"/srv/a", "/srv/b"}, errcode.InvalidInput, 0},
			"a path reached through a link": {func(r *inplaceRig) {
				r.on["/srv"], r.on["/srv/a"], r.links["/srv"] = "link", "dir", "/mnt/data"
			}, []string{"/srv/a"}, errcode.InvalidInput, 0},
			"a pre-restore snapshot that failed": {func(r *inplaceRig) {
				r.on["/srv/a"] = "dir"
				r.fake.backup = func(core.Cmd, io.Writer) error {
					return &platform.StreamExit{Code: 1, Stderr: "Fatal: unable to save snapshot: " + repoPassword + "\n"}
				}
			}, []string{"/srv/a"}, "", 1},
			"a pre-restore snapshot that misses files": {func(r *inplaceRig) {
				r.on["/srv/a"] = "dir"
				r.fake.backup = func(c core.Cmd, w io.Writer) error {
					_ = preRestoreSummary(c, w)
					return &platform.StreamExit{Code: 3, Stderr: "Warning: at least one source file could not be read\n"}
				}
			}, []string{"/srv/a"}, "", 1},
			"a pre-restore snapshot without a summary": {func(r *inplaceRig) {
				r.on["/srv/a"] = "dir"
				r.fake.backup = func(core.Cmd, io.Writer) error { return nil }
			}, []string{"/srv/a"}, "", 1},
		} {
			t.Run(name, func(t *testing.T) {
				r := newInplaceRig(t)
				r.fake.listing = inplaceListing
				tt.prepare(r)
				cv, err := r.act("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files", Paths: tt.paths})
				// The plan already refuses what it can see on the host.
				if (cv.State != core.StateFailed && cv.State != "") || err == nil || (tt.want != "" && errcode.From(err).Code != tt.want) {
					t.Errorf("change %q, %v; want refused or failed with %q", cv.State, err, tt.want)
				}
				if n := len(r.fake.ran("backup")); n != tt.backups {
					t.Errorf("restic backup ran %d times, want %d", n, tt.backups)
				}
				if strings.Contains(fmt.Sprint(err), repoPassword) {
					t.Errorf("the error holds a secret: %v", err)
				}
				if n := len(r.fake.ran("restore")); n != 0 {
					t.Errorf("restic restore ran %d times, want none", n)
				}
				if row := r.row(cv.ID); row != "" {
					t.Errorf("a restore that overwrote nothing is recorded: %q", row)
				}
			})
		}
	})

	// Only something other than a Darkpanel run writes a snapshot that holds
	// a refused root, which every run excludes.
	t.Run("a refused root inside a target", func(t *testing.T) {
		etc := `{"name":"etc","type":"dir","path":"/etc","size":4096,"struct_type":"node"}` + "\n"
		in := RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files", Paths: []string{"/etc"}}

		r := newInplaceRig(t)
		r.fake.listing = etc
		r.on["/etc"] = "dir"
		r.restored(in)
		var looked [][]string
		for _, c := range r.fake.ran("ls") {
			if !slices.Contains(c.Args, "--recursive") {
				looked = append(looked, resticArgs(c))
			}
		}
		if want := []string{"ls", "--no-lock", "--json", id, "/etc/darkpanel"}; len(looked) != 1 || !slices.Equal(looked[0], want) {
			t.Errorf("the snapshot was searched by %q, want one call of %q", looked, want)
		}
		allowedByRules(t, r.fake.calls)

		r = newInplaceRig(t)
		r.fake.listing = etc + `{"name":"agent.key","type":"file","path":"/etc/darkpanel/agent.key","size":32,"struct_type":"node"}` + "\n"
		r.on["/etc"] = "dir"
		cv, err := r.act("inplace", in)
		if cv.State != core.StateFailed || errcode.From(err).Code != errcode.BackupsSourceRefused || !strings.Contains(fmt.Sprint(err), "/etc/darkpanel") {
			t.Errorf("change %s, %v; want failed with %s naming /etc/darkpanel", cv.State, err, errcode.BackupsSourceRefused)
		}
		if got := r.changing(); len(got) != 0 || r.row(cv.ID) != "" {
			t.Errorf("restic ran %q and the restore is recorded as %q, want nothing", got, r.row(cv.ID))
		}

		// A whole snapshot of / is searched for every refused root.
		r = newInplaceRig(t)
		r.fake.snap["paths"] = []string{"/"}
		r.restored(RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files"})
		var roots []string
		for _, c := range r.fake.ran("ls") {
			if args := resticArgs(c); !slices.Contains(args, "--recursive") {
				roots = append(roots, args[len(args)-1])
			}
		}
		if !slices.Equal(roots, RefusedRoots) {
			t.Errorf("a whole snapshot of / was searched for %q, want %q", roots, RefusedRoots)
		}

		// restic would read a declared path with a pattern character as a pattern.
		r = newInplaceRig(t)
		r.fake.snap["paths"] = []string{"/srv/[data]"}
		if _, err := r.planRestore("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files"}); errcode.From(err).Code != errcode.InvalidInput {
			t.Errorf("a whole snapshot of /srv/[data]: %v, want %s", err, errcode.InvalidInput)
		}
	})

	// On a host whose /var is a link to another disk, the refused roots are
	// on that disk: they are refused, searched for and excluded there too.
	t.Run("a refused root behind a link", func(t *testing.T) {
		linked := func() *inplaceRig {
			r := newInplaceRig(t)
			r.links["/var"], r.on["/data"] = "/data", "dir"
			r.fake.listing = `{"name":"data","type":"dir","path":"/data","size":4096,"struct_type":"node"}` + "\n"
			return r
		}
		in := RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files", Paths: []string{"/data"}}

		r := linked()
		for _, p := range []string{"/data/lib/darkpanel", "/data/lib/darkpanel/agent/agent.db"} {
			_, err := r.planRestore("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files", Paths: []string{p}})
			if errcode.From(err).Code != errcode.BackupsSourceRefused {
				t.Errorf("a restore in place of %s: %v, want %s", p, err, errcode.BackupsSourceRefused)
			}
			r.fake.snap["paths"] = []string{p}
			_, err = r.planRestore("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files"})
			if errcode.From(err).Code != errcode.BackupsSourceRefused {
				t.Errorf("a whole snapshot of %s: %v, want %s", p, err, errcode.BackupsSourceRefused)
			}
		}
		r.fake.snap["tags"], r.fake.snap["paths"] = []string{"darkpanel", "plan:nightly", "kind:volume", "volume:data"}, []string{"/data/lib"}
		if _, err := r.planRestore("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "volume"}); errcode.From(err).Code != errcode.BackupsSourceRefused {
			t.Errorf("a volume that is the directory above it: %v, want %s", err, errcode.BackupsSourceRefused)
		}

		r = linked()
		r.restored(in)
		want := append(slices.Clone(fixedExcludes), "/data/lib/darkpanel", "/data/cache/darkpanel-restic", "/data/lib/darkpanel-data/restores")
		if b := r.fake.ran("backup"); len(b) != 1 || !slices.Equal(values(b[0].Args, "--exclude"), want) {
			t.Errorf("the pre-restore snapshots %q, want one that excludes %q", b, want)
		}

		// A run that excluded the root only as written stored it.
		r = linked()
		r.fake.listing += `{"name":"agent.db","type":"file","path":"/data/lib/darkpanel/agent/agent.db","size":32,"struct_type":"node"}` + "\n"
		cv, err := r.act("inplace", in)
		if cv.State != core.StateFailed || errcode.From(err).Code != errcode.BackupsSourceRefused || !strings.Contains(fmt.Sprint(err), "/data/lib/darkpanel") {
			t.Errorf("change %s, %v; want failed with %s naming /data/lib/darkpanel", cv.State, err, errcode.BackupsSourceRefused)
		}
		if got := r.changing(); len(got) != 0 {
			t.Errorf("restic ran %q, want nothing", got)
		}
	})

	// The record of an attempt that was cut off during its restore is put in
	// place while the task waits for the host lock.
	laterAttempt := func(t *testing.T, recordedSnapshot, recordedTarget, first string) (*inplaceRig, core.ChangeView) {
		t.Helper()
		r := newInplaceRig(t)
		r.fake.listing = inplaceListing
		r.on["/srv/a"] = "dir"
		ctx := context.Background()
		pv, err := r.planRestore("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files", Paths: []string{"/srv/a"}})
		if err != nil {
			t.Fatal(err)
		}
		release, err := HostLock(ctx, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		cv, err := r.eng.Apply(ctx, agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
		if err == nil {
			err = r.db.Write(ctx, func(tx *sql.Tx) error {
				_, err := tx.Exec(`INSERT INTO backups_restores (id, change_id, kind, snapshot, target, path, pre_restore_snapshot, outcome, created_at)
					VALUES (?, ?, 'files', ?, ?, '["/srv/a"]', ?, 'running', ?)`, cv.ID, cv.ID, recordedSnapshot, recordedTarget, first, agentT0.Format(timeFormat))
				return err
			})
		}
		release()
		if err != nil {
			t.Fatal(err)
		}
		return r, r.until(cv.ID, ended)
	}

	t.Run("a later attempt keeps the first pre-restore snapshot", func(t *testing.T) {
		first := strings.Repeat("cd", 32)
		r, done := laterAttempt(t, id, "/", first)
		var out RestoredInplace
		if err := json.Unmarshal(done.Output, &out); err != nil || done.State != core.StateCompleted {
			t.Fatalf("change %s with output %s: %v, %+v", done.State, done.Output, err, done.Error)
		}
		if n := len(r.fake.ran("backup")); n != 0 || out.PreRestoreSnapshot != first {
			t.Errorf("%d new pre-restore snapshots and the result names %s; want none, and %s: a new one would hold a half-restored target",
				n, out.PreRestoreSnapshot, first)
		}
		if got, want := r.row(done.ID), `files / ["/srv/a"] `+first+" succeeded"; got != want {
			t.Errorf("the restore's record %q, want %q", got, want)
		}
		if n := len(r.fake.ran("restore")); n != 1 {
			t.Errorf("restic restore ran %d times, want once", n)
		}
	})

	t.Run("a later attempt that is not the recorded restore stops", func(t *testing.T) {
		first := strings.Repeat("cd", 32)
		for name, rec := range map[string][2]string{"another snapshot": {snapID(7), "/"}, "another target": {id, "/mnt/elsewhere"}} {
			r, done := laterAttempt(t, rec[0], rec[1], first)
			if done.State != core.StateFailed || len(r.changing()) != 0 {
				t.Errorf("%s: change %s and restic ran %q; want failed with nothing run", name, done.State, r.changing())
			}
			if got, want := r.row(done.ID), "files "+rec[1]+` ["/srv/a"] `+first+" running"; got != want {
				t.Errorf("%s: the record %q, want it left as it was: %q", name, got, want)
			}
		}
	})

	t.Run("a restore that fails names the way back", func(t *testing.T) {
		r := newInplaceRig(t)
		r.fake.listing = inplaceListing
		r.on["/srv/a"] = "dir"
		r.fake.restore = func(core.Cmd) error {
			return &platform.StreamExit{Code: 1, Stderr: "Fatal: write /srv/a/one: no space left on device\n"}
		}
		cv, err := r.act("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files", Paths: []string{"/srv/a"}})
		if cv.State != core.StateFailed || errcode.From(err).Code != errcode.BackupsNoSpace || !strings.Contains(fmt.Sprint(err), preRestoreID) {
			t.Errorf("change %s, %v; want failed with %s and the pre-restore snapshot %s", cv.State, err, errcode.BackupsNoSpace, preRestoreID)
		}
		if got, want := r.row(cv.ID), `files / ["/srv/a"] `+preRestoreID+" failed"; got != want {
			t.Errorf("the restore's record %q, want %q", got, want)
		}
	})
}

// restic also gives the directories above what it restores what the snapshot
// has of them, so rights that were tightened since are gone after a restore
// of one file below.
func TestInplacePlanNamesTheDirectoriesAbove(t *testing.T) {
	for name, tt := range map[string]struct {
		paths []string // chosen ones; the snapshot holds /srv/app/data and /etc
		want  string
	}{
		"one file":               {[]string{"/srv/app/conf/x"}, "/srv, /srv/app, /srv/app/conf"},
		"paths that share some":  {[]string{"/srv/app/conf/x", "/srv/app/data", "/etc"}, "/srv, /srv/app, /srv/app/conf"},
		"a whole snapshot":       {nil, "/srv, /srv/app"},
		"only the root above it": {[]string{"/etc"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newInplaceRig(t)
			r.fake.snap["paths"] = []string{"/srv/app/data", "/etc"}
			pv, err := r.planRestore("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "files", Paths: tt.paths})
			if err != nil {
				t.Fatal(err)
			}
			var got []core.DiffLine
			for _, l := range pv.Diff {
				if strings.Contains(l.Text, "owner, mode and times") {
					got = append(got, l)
				}
			}
			switch {
			case tt.want == "" && len(got) != 0:
				t.Errorf("the plan says %+v though nothing but / is above", got)
			case tt.want != "" && (len(got) != 1 || got[0].Op != "~" || !strings.HasSuffix(got[0].Text, ": "+tt.want)):
				t.Errorf("the plan says %+v, want one line of change for %s", got, tt.want)
			}
		})
	}
}

// listed is restic's listing of roots, which hold the files in sizes, by path.
// Those in one are the names of one file. They were all written at agentT0,
// and their inodes use all 64 bits, as those of some file systems do. A
// directory comes right before what is in it.
func listed(roots []string, sizes map[string]int64, one []string) string {
	nodes := map[string]string{}
	for i, p := range slices.Sorted(maps.Keys(sizes)) {
		inode := math.MaxUint64 - uint64(i)
		if slices.Contains(one, p) {
			inode = math.MaxUint64
		}
		nodes[p] = fmt.Sprintf(`{"name":%q,"type":"file","path":%q,"size":%d,"mtime":%q,"inode":%d,"struct_type":"node"}`,
			filepath.Base(p), p, sizes[p], agentT0.Format(time.RFC3339Nano), inode)
		for dir := filepath.Dir(p); slices.ContainsFunc(roots, func(root string) bool { return strings.HasPrefix(dir+"/", root+"/") }); dir = filepath.Dir(dir) {
			nodes[dir] = fmt.Sprintf(`{"name":%q,"type":"dir","path":%q,"struct_type":"node"}`, filepath.Base(dir), dir)
		}
	}
	var b strings.Builder
	for _, p := range slices.SortedFunc(maps.Keys(nodes), func(a, b string) int {
		return slices.Compare(strings.Split(a, "/"), strings.Split(b, "/"))
	}) {
		b.WriteString(nodes[p] + "\n")
	}
	return b.String()
}

// A restore that fills the disk leaves its target half restored and the
// host's other services without room. restic writes over a file in place, so
// only what a file grows by needs room, and its holes, which restic fills. One
// with other names it writes anew, but once for them all and not when it is
// unchanged. A link where the snapshot has a directory it replaces, and writes
// anew all that the link hid. What --delete removes from a volume it removes
// last.
func TestInplaceRoom(t *testing.T) {
	id := snapID(0)
	const data = "/var/lib/docker/volumes/pgdata/_data"
	volume := RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "volume"}
	files := func(paths ...string) RestoreInplaceInput {
		return RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files", Paths: paths}
	}
	three := map[string]int64{"/srv/a/one": 2 * gib, "/srv/a/two": 2 * gib, "/srv/a/three": 2 * gib}
	small, deep := map[string]int64{}, map[string]int64{}
	for i := range 1000 {
		small[fmt.Sprintf("/srv/a/%d", i)] = 1
		deep[fmt.Sprintf("/srv/a/%d/%d/%d/%d", i/100, i/10, i, i)] = 1
	}
	for name, tt := range map[string]struct {
		in     RestoreInplaceInput
		held   map[string]int64 // the snapshot's files
		one    []string         // those that are names of one file
		host   map[string]hostFile
		links  []string          // the host's paths that are links
		free   map[string]uint64 // of the file system each directory is on
		refuse []string          // what the refusal says; the restore goes on when empty
	}{
		// 5 GiB and the block of the directory that is made for them.
		"an empty volume": {in: volume, held: map[string]int64{"/old/_data/base/1": 5 * gib},
			free: map[string]uint64{data: 1 << 30}, refuse: []string{"5121 MiB", "1024 MiB", data}},
		"files that are gone": {in: files("/srv/a"), held: map[string]int64{"/srv/a/one": 5 * gib},
			free: map[string]uint64{"/srv": 1 << 30}, refuse: []string{"5121 MiB", "1024 MiB", "/srv"}},
		"a whole snapshot of files": {in: files(), held: map[string]int64{"/srv/a/one": 5 * gib},
			free: map[string]uint64{"/srv": 1 << 30}, refuse: []string{"5121 MiB", "1024 MiB", "/srv"}},
		"files that fit": {in: files("/srv/a"), held: map[string]int64{"/srv/a/one": 5 * gib},
			free: map[string]uint64{"/srv": 5<<30 + 4096}},
		"files that are there": {in: files("/srv/a"), held: map[string]int64{"/srv/a/one": 5 * gib, "/srv/a/two": 3 * gib},
			host: map[string]hostFile{"/srv/a/one": {size: 6 * gib}, "/srv/a/two": {size: 2 * gib}},
			free: map[string]uint64{"/srv/a": 1 << 30}},
		"files that grew since": {in: files("/srv/a"), held: map[string]int64{"/srv/a/one": 5 * gib},
			host: map[string]hostFile{"/srv/a/one": {size: 3 * gib}},
			free: map[string]uint64{"/srv/a": 1 << 30}, refuse: []string{"2048 MiB", "1024 MiB"}},
		"many small files": {in: files("/srv/a"), held: small,
			free: map[string]uint64{"/srv": 1 << 20}, refuse: []string{"4 MiB", "1 MiB", "/srv"}},
		"small files that fit": {in: files("/srv/a"), held: small,
			free: map[string]uint64{"/srv": 1001 * 4096}},
		// 1111 directories hold the 1000 files.
		"many directories": {in: files("/srv/a"), held: deep,
			free: map[string]uint64{"/srv": 5 << 20}, refuse: []string{"9 MiB", "5 MiB", "/srv"}},
		"many directories that fit": {in: files("/srv/a"), held: deep,
			free: map[string]uint64{"/srv": 2111 * 4096}},
		"directories that are there": {in: files("/srv/a"), held: map[string]int64{"/srv/a/x/one": 3000, "/srv/a/x-y/one": 3000, "/srv/a/z/one": 3000},
			host: map[string]hostFile{"/srv/a/x/one": {size: 1}, "/srv/a/x-y/one": {size: 1}},
			free: map[string]uint64{"/srv/a/x": 2 * 4096}},
		"a directory beside one that is gone": {in: files("/srv/a"), held: map[string]int64{"/srv/a/x/one": 3000, "/srv/a/x-y/one": 5 * gib},
			host: map[string]hostFile{"/srv/a/x-y/one": {size: 5 * gib, time: agentT0}},
			free: map[string]uint64{"/srv/a": 2 * 4096}},
		"small files that are there": {in: files("/srv/a"), held: map[string]int64{"/srv/a/one": 3000, "/srv/a/two": 5000},
			host: map[string]hostFile{"/srv/a/one": {size: 1}, "/srv/a/two": {size: 4097}},
			free: map[string]uint64{"/srv/a": 0}},
		"a changed file with another name": {in: files("/srv/a"), held: map[string]int64{"/srv/a/one": 5 * gib},
			host: map[string]hostFile{"/srv/a/one": {size: 5 * gib, time: agentT0.Add(time.Nanosecond), linked: true}},
			free: map[string]uint64{"/srv/a": 1 << 30}, refuse: []string{"5120 MiB"}},
		"an unchanged file with another name": {in: files("/srv/a"), held: map[string]int64{"/srv/a/one": 5 * gib},
			host: map[string]hostFile{"/srv/a/one": {size: 5 * gib, time: agentT0, linked: true}},
			free: map[string]uint64{"/srv/a": 1 << 30}},
		"a file by three names": {in: files("/srv/a"), held: three, one: slices.Collect(maps.Keys(three)),
			free: map[string]uint64{"/srv": 3 << 30}},
		"a file by three names without room": {in: files("/srv/a"), held: three, one: slices.Collect(maps.Keys(three)),
			free: map[string]uint64{"/srv": 1 << 30}, refuse: []string{"2049 MiB", "1024 MiB"}},
		"three files of one size and time": {in: files("/srv/a"), held: three,
			free: map[string]uint64{"/srv": 3 << 30}, refuse: []string{"6145 MiB", "3072 MiB"}},
		"a file whose other name is gone": {in: files("/srv/a"), held: three, one: slices.Collect(maps.Keys(three)),
			host: map[string]hostFile{"/srv/a/one": {size: 2 * gib, time: agentT0}},
			free: map[string]uint64{"/srv/a": 0}},
		"a file whose first name is gone": {in: files("/srv/a"), held: three, one: slices.Collect(maps.Keys(three)),
			host: map[string]hostFile{"/srv/a/two": {size: 2 * gib, time: agentT0}},
			free: map[string]uint64{"/srv/a": 1 << 30}, refuse: []string{"2048 MiB"}},
		"a file that a full disk cut short": {in: files("/srv/a"), held: map[string]int64{"/srv/a/one": 5 * gib},
			host: map[string]hostFile{"/srv/a/one": {size: 5*gib - 1, holes: 3 * gib, time: agentT0.Add(time.Hour)}},
			free: map[string]uint64{"/srv/a": 1 << 30}, refuse: []string{"3072 MiB", "1024 MiB"}},
		"an empty image of the same size": {in: files("/srv/a"), held: map[string]int64{"/srv/a/one": 5 * gib},
			host: map[string]hostFile{"/srv/a/one": {size: 5 * gib, holes: 5 * gib, time: agentT0.Add(time.Hour)}},
			free: map[string]uint64{"/srv/a": 1 << 30}, refuse: []string{"5120 MiB", "1024 MiB"}},
		"an unchanged file with holes": {in: files("/srv/a"), held: map[string]int64{"/srv/a/one": 5 * gib},
			host: map[string]hostFile{"/srv/a/one": {size: 5 * gib, holes: 4 * gib, time: agentT0}},
			free: map[string]uint64{"/srv/a": 0}},
		// A restore that was killed: restic allots a file's room before it writes.
		"a file with more room than bytes": {in: files("/srv/a"), held: map[string]int64{"/srv/a/one": 5 * gib},
			host: map[string]hostFile{"/srv/a/one": {size: gib, holes: -4 * gib, time: agentT0.Add(time.Hour)}},
			free: map[string]uint64{"/srv/a": 0}},
		"a directory that is a link now": {in: files("/srv/a"), held: map[string]int64{"/srv/a/media/film": 5 * gib, "/srv/a/one": gib},
			host:  map[string]hostFile{"/srv/a/media/film": {size: 5 * gib, time: agentT0, dev: 7}, "/srv/a/one": {size: gib, time: agentT0}},
			links: []string{"/srv/a/media"},
			free:  map[string]uint64{"/srv/a": 1 << 30}, refuse: []string{"5121 MiB", "1024 MiB", "/srv/a"}},
		"a chosen directory that is a link now": {in: files("/srv/a"), held: map[string]int64{"/srv/a/media/film": 5 * gib},
			host:  map[string]hostFile{"/srv/a/media": {dev: 7}, "/srv/a/media/film": {size: 5 * gib, time: agentT0, dev: 7}},
			links: []string{"/srv/a"},
			free:  map[string]uint64{"/srv": 1 << 30}, refuse: []string{"5121 MiB", "1024 MiB", "/srv"}},
		"a volume's directory that is a link now": {in: volume, held: map[string]int64{"/old/_data/base/1": 5 * gib},
			host:  map[string]hostFile{data + "/base/1": {size: 5 * gib, time: agentT0, dev: 7}},
			links: []string{data + "/base"},
			free:  map[string]uint64{data: 1 << 30}, refuse: []string{"5121 MiB", "1024 MiB", data}},
		"a volume that is a link now": {in: volume, held: map[string]int64{"/old/_data/base/1": 5 * gib},
			host:  map[string]hostFile{data + "/base/1": {size: 5 * gib, time: agentT0, dev: 7}},
			links: []string{data},
			free:  map[string]uint64{filepath.Dir(data): 1 << 30}, refuse: []string{"5121 MiB", "1024 MiB"}},
		"a file that is a link now": {in: files("/srv/a"), held: map[string]int64{"/srv/a/one": 5 * gib},
			host:  map[string]hostFile{"/srv/a/one": {}},
			links: []string{"/srv/a/one"},
			free:  map[string]uint64{"/srv/a": 1 << 30}, refuse: []string{"5120 MiB", "1024 MiB"}},
		"what the restore deletes": {in: volume, held: map[string]int64{"/old/_data/new": 5 * gib},
			host: map[string]hostFile{data + "/old": {size: 9 * gib}},
			free: map[string]uint64{data: 1 << 30}, refuse: []string{"5120 MiB"}},
		"a volume that is mostly there": {in: volume, held: map[string]int64{"/old/_data/base/1": 5 * gib, "/old/_data/base/2": gib},
			host: map[string]hostFile{data + "/base/1": {size: 5 * gib}},
			free: map[string]uint64{data + "/base": 1 << 30}},
		// Inode numbers are those of a file system, so two may share one.
		"two files of one inode, size and time": {in: files("/etc/app", "/srv/a"), held: map[string]int64{"/etc/app": 5 * gib, "/srv/a/one": 5 * gib},
			one: []string{"/etc/app", "/srv/a/one"}, host: map[string]hostFile{"/srv": {dev: 7}},
			free: map[string]uint64{"/etc": 6 << 30, "/srv": 1 << 30}, refuse: []string{"5121 MiB", "1024 MiB", "/srv"}},
		"two file systems": {in: files("/etc/app", "/srv/a"), held: map[string]int64{"/etc/app": 20, "/srv/a/one": 5 * gib},
			host: map[string]hostFile{"/srv": {dev: 7}},
			free: map[string]uint64{"/etc": 1 << 20, "/srv": 6 << 30}},
		"two file systems of which one is full": {in: files("/etc/app", "/srv/a"), held: map[string]int64{"/etc/app": 20, "/srv/a/one": 5 * gib},
			host: map[string]hostFile{"/srv": {dev: 7}},
			free: map[string]uint64{"/etc": 10, "/srv": 6 << 30}, refuse: []string{"1 MiB", "0 MiB", "/etc"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newInplaceRig(t)
			r.files = tt.host
			r.on["/etc"], r.on["/srv"] = "dir", "dir"
			roots := tt.in.Paths
			if tt.in.Kind == "volume" {
				roots = []string{"/old/_data"}
				r.volumeSnapshot(roots[0])
				r.on[data] = "dir"
			} else if len(roots) == 0 {
				roots = []string{"/srv/a"}
				r.fake.snap["paths"] = roots
			}
			for _, p := range tt.links {
				r.on[p] = "link"
			}
			r.fake.listing = listed(roots, tt.held, tt.one)
			r.hostFree = func(dir string) uint64 {
				free, ok := tt.free[dir]
				if !ok {
					t.Errorf("free space asked of %s, want %v", dir, tt.free)
				}
				return free
			}
			cv, err := r.act("inplace", tt.in)
			allowedByRules(t, r.fake.calls)
			if len(tt.refuse) == 0 {
				if cv.State != core.StateCompleted || len(r.fake.ran("restore")) != 1 {
					t.Errorf("change %s, %v and restic restore ran %d times; want it completed", cv.State, err, len(r.fake.ran("restore")))
				}
				return
			}
			if cv.State != core.StateFailed || errcode.From(err).Code != errcode.BackupsNoSpace {
				t.Fatalf("change %s, %v; want failed with %s", cv.State, err, errcode.BackupsNoSpace)
			}
			for _, says := range tt.refuse {
				if !strings.Contains(err.Error(), says) {
					t.Errorf("the refusal %q does not say %q", err, says)
				}
			}
			if got, events := r.changing(), r.docker.take(); len(got) != 0 || len(events) != 0 || r.row(cv.ID) != "" {
				t.Errorf("restic ran %q, Docker saw %q and the restore is recorded as %q; want nothing touched", got, events, r.row(cv.ID))
			}
		})
	}
}

// restic opens what the host has in the place of a file before it looks what
// that is. A FIFO holds it there for ever, also against SIGTERM, and with it
// the host's backup lock; at a socket the restore ends half done.
func TestInplaceRefusesWhatResticCannotOpen(t *testing.T) {
	const data = pgdataPath
	files := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "files", Paths: []string{"/srv/a"}}
	file := files
	file.Paths = []string{"/srv/a/one"}
	volume := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"}
	for name, tt := range map[string]struct {
		in    RestoreInplaceInput
		on    map[string]string
		names []string // those the refusal has; the restore goes on when empty
	}{
		"a FIFO":               {files, map[string]string{"/srv/a/one": "fifo"}, []string{"/srv/a/one"}},
		"a socket":             {files, map[string]string{"/srv/a/one": "socket"}, []string{"/srv/a/one"}},
		"a device":             {files, map[string]string{"/srv/a/one": "device"}, []string{"/srv/a/one"}},
		"for an empty file":    {files, map[string]string{"/srv/a/empty": "fifo"}, []string{"/srv/a/empty"}},
		"at a target":          {file, map[string]string{"/srv/a/one": "fifo"}, []string{"/srv/a/one"}},
		"in a volume":          {volume, map[string]string{data + "/sub/two": "fifo"}, []string{data + "/sub/two"}},
		"two":                  {files, map[string]string{"/srv/a/one": "fifo", "/srv/a/sub/two": "socket"}, []string{"/srv/a/one", "/srv/a/sub/two"}},
		"for a directory":      {files, map[string]string{"/srv/a/sub": "fifo"}, nil},
		"for a link":           {files, map[string]string{"/srv/a/link": "socket"}, nil},
		"not in the snapshot":  {files, map[string]string{"/srv/a/other": "fifo"}, nil},
		"where a link leads":   {files, map[string]string{"/srv/a/sub": "link", "/srv/a/sub/two": "fifo"}, nil},
		"a file, as it was":    {files, map[string]string{"/srv/a/one": "file"}, nil},
		"nothing of a volume":  {volume, nil, nil},
		"a volume's own files": {volume, map[string]string{data + "/run.sock": "socket"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			r := newInplaceRig(t)
			root := "/srv/a"
			r.on["/srv/a"], r.on[data] = "dir", "dir"
			if tt.in.Kind == "volume" {
				root = "/old/_data"
				r.volumeSnapshot(root)
			}
			maps.Copy(r.on, tt.on)
			for _, n := range [][2]string{{"", "dir"}, {"/empty", "file"}, {"/link", "symlink"}, {"/one", "file"}, {"/sub", "dir"}, {"/sub/two", "file"}} {
				size := 0
				if n[1] == "file" && n[0] != "/empty" {
					size = 10
				}
				r.fake.listing += fmt.Sprintf(`{"type":%q,"path":%q,"size":%d,"struct_type":"node"}`+"\n", n[1], root+n[0], size)
			}
			cv, err := r.act("inplace", tt.in)
			if len(tt.names) == 0 {
				if cv.State != core.StateCompleted {
					t.Errorf("change %s, %v; want it completed", cv.State, err)
				}
				return
			}
			if cv.State != core.StateFailed || errcode.From(err).Code != errcode.Unavailable {
				t.Errorf("change %s, %v; want failed with %s", cv.State, err, errcode.Unavailable)
			}
			for _, says := range append(tt.names, "nothing was restored") {
				if !strings.Contains(fmt.Sprint(err), says) {
					t.Errorf("the refusal %v does not say %q", err, says)
				}
			}
			if got, events := r.changing(), r.docker.take(); len(got) != 0 || len(events) != 0 || r.row(cv.ID) != "" {
				t.Errorf("restic ran %q, Docker saw %q and the restore is recorded as %q; want nothing touched", got, events, r.row(cv.ID))
			}
		})
	}
}

// A container runs until it is stopped, and what it writes to its volume after
// the first look is looked at again before restic opens anything.
func TestInplaceVolumeIsLookedAtAgain(t *testing.T) {
	id := snapID(0)
	in := RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "volume"}
	var many []string
	for i := range maxAsked + 1 {
		many = append(many, fmt.Sprintf("run%d", i))
	}
	for name, tt := range map[string]struct {
		makes   []string // the FIFOs the container makes as it stops
		refused bool
		asked   []string // the paths restic is asked about after that
	}{
		"nothing":                 {},
		"one in a file's place":   {[]string{"base/1"}, true, []string{"/old/_data/base/1"}},
		"one by a name not UTF-8": {[]string{"base/caf\xe9"}, true, []string{"/old/_data/base/caf\xe9"}},
		"one of its own":          {[]string{"run"}, false, []string{"/old/_data/run"}},
		// The runner takes no argument with a control character.
		"one with a line break":             {[]string{"base/a\nb"}, true, []string{"/old/_data/base"}},
		"one of its own with a line break":  {[]string{"run\n"}, false, []string{"/old/_data"}},
		"one in a directory with a control": {[]string{"x\x01/y/run"}, false, []string{"/old/_data"}},
		"many of its own":                   {many, false, []string{"/old/_data"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newInplaceRig(t)
			lstatPath, walkDir = os.Lstat, filepath.WalkDir
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(base, "_data")
			if err := errors.Join(os.MkdirAll(filepath.Join(dir, "base"), 0o700), os.MkdirAll(filepath.Join(dir, "x\x01/y"), 0o700)); err != nil {
				t.Fatal(err)
			}
			for _, f := range []string{"base/1", "base/caf\xe9", "base/a\nb"} {
				if err := os.WriteFile(filepath.Join(dir, f), []byte("new"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r.links[pgdataPath] = dir
			r.volumeSnapshot("/old/_data")
			r.fake.listing = listed([]string{"/old/_data"}, map[string]int64{"/old/_data/base/1": 3, "/old/_data/base/caf\ufffd": 3, "/old/_data/base/a\nb": 3}, nil)
			r.docker.onStop = func(id string) {
				if id != "c2" {
					return
				}
				for _, p := range tt.makes {
					p = filepath.Join(dir, p)
					_ = os.Remove(p)
					if err := syscall.Mkfifo(p, 0o600); err != nil {
						t.Error(err)
					}
				}
			}
			cv, err := r.act("inplace", in)
			events := []string{"stop c1 t=60", "stop c2 t=60", "restic backup", "restic restore", "start c1", "start c2"}
			if tt.refused {
				events = slices.Delete(events, 3, 4)
				if cv.State != core.StateFailed || !strings.Contains(fmt.Sprint(err), strconv.Quote(filepath.Join(dir, tt.makes[0]))) ||
					!strings.Contains(fmt.Sprint(err), "nothing was restored") {
					t.Errorf("change %s, %v; want failed, naming %s", cv.State, err, tt.makes)
				}
				if row := r.row(cv.ID); row != "" {
					t.Errorf("a restore that overwrote nothing is recorded: %q", row)
				}
			} else if cv.State != core.StateCompleted {
				t.Errorf("change %s, %v; want it completed", cv.State, err)
			}
			if got := r.docker.take(); !slices.Equal(got, events) {
				t.Errorf("events %q, want %q", got, events)
			}
			var asked []string
			for _, c := range r.fake.ran("ls")[1:] {
				asked = append(asked, operands(c.Args)[1:]...)
			}
			if !slices.Equal(asked, tt.asked) {
				t.Errorf("restic was asked about %q after the containers stopped, want %q", asked, tt.asked)
			}
			allowedByRules(t, r.fake.calls)
		})
	}
}

// restic's latest is the newest snapshot that has every tag it is asked for,
// and what a restore in place is about to overwrite is stored as files too.
func TestRecoveryKitTakesARunsFiles(t *testing.T) {
	r := newInplaceRig(t)
	r.apply("create", validPlan("a"))
	if _, err := Run(context.Background(), r.deps, "a"); err != nil {
		t.Fatal(err)
	}
	r.fake.listing = inplaceListing
	r.on["/srv/a"] = "dir"
	r.restored(RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "files", Paths: []string{"/srv/a"}})
	runs, restores := r.pipe.ran("backup"), r.fake.ran("backup")
	if len(runs) != 1 || len(restores) != 1 {
		t.Fatalf("the run took %d snapshots and the restore %d, want one of each", len(runs), len(restores))
	}

	kit := controller.KitOf(s3Target(), s3Target().Location("web-1"), repoPassword, resticVersion())
	asked := strings.Split(strings.Join(values(strings.Fields(kit.RestoreCommand), "--tag"), " "), ",")
	takes := func(c core.Cmd) bool {
		tags := strings.Split(strings.Join(values(c.Args, "--tag"), ","), ",")
		return !slices.ContainsFunc(asked, func(tag string) bool { return !slices.Contains(tags, tag) })
	}
	if !takes(runs[0]) {
		t.Errorf("the kit asks for the tags %q, which a run's files lack: %q", asked, values(runs[0].Args, "--tag"))
	}
	if takes(restores[0]) {
		t.Errorf("the kit asks for the tags %q, which what a restore overwrote has too: %q", asked, values(restores[0].Args, "--tag"))
	}
}

// Without Darkpanel a person has restic and the runbook, which tells by the
// tags what a snapshot holds, and what loads a dump once it is restored. That
// has to be true of every snapshot that a run takes.
func TestRunbookKnowsTheSnapshotsOfARun(t *testing.T) {
	r := newRunRig(t)
	r.useStopDocker()
	d := r.useDumps("pg1", databases.EnginePostgres, "my1", databases.EngineMySQL)
	d.names["darkpanel-db-pg1"], d.names["darkpanel-db-my1"] = []string{"shop"}, []string{"shop"}
	in := validPlan("nightly")
	in.Sources = Sources{Paths: []string{"/srv"}, Volumes: []VolumeSource{{Name: "appdata"}, {Name: "pgdata", StopContainers: true}},
		Instances: []string{"pg1", "my1"}}
	r.apply("create", in)
	if rec, err := Run(context.Background(), r.deps, "nightly"); err != nil || rec.State != RunSucceeded {
		t.Fatalf("run: %+v, %v", rec, err)
	}

	page, err := os.ReadFile("../../../docs/runbook.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(page), "\n### Without Darkpanel\n")
	list, rest, _ := strings.Cut(section, "\n4. ")
	items := strings.Split(list, "\n   - `")
	everyRun := items[0]
	said := map[string][]string{} // the tags that the list explains, by the kind
	for _, item := range items[1:] {
		spans := strings.Split(item, "`")
		for i := 2; i < len(spans); i += 2 {
			if tag, _, ok := strings.Cut(spans[i], ":<"); ok {
				said[spans[0]] = append(said[spans[0]], tag)
			}
		}
	}
	wrote := map[string][]string{}
	for _, c := range r.pipe.ran("backup") {
		tags := strings.Split(strings.Join(values(c.Args, "--tag"), ","), ",")
		if !slices.Contains(tags, "run") || !strings.Contains(list, "all tagged `run`") {
			t.Errorf("a snapshot is tagged %q; the runbook tells a run's snapshots by the tag run", tags)
		}
		kind := tags[slices.IndexFunc(tags, func(tag string) bool { return strings.HasPrefix(tag, "kind:") })]
		for _, tag := range tags {
			name, value, _ := strings.Cut(tag, ":")
			if value == "" || name == "kind" {
				continue
			}
			wrote[kind] = append(wrote[kind], name)
			if !strings.Contains(everyRun, "`"+name+":<") && !slices.Contains(said[kind], name) {
				t.Errorf("the runbook does not say what the tag %s of a snapshot of %s is", tag, kind)
			}
		}
	}
	for _, kind := range []string{"kind:files", "kind:volume", "kind:db"} {
		if len(said[kind]) == 0 {
			t.Errorf("the runbook tells no %s snapshot from another", kind)
		}
		for _, name := range said[kind] {
			if !slices.Contains(wrote[kind], name) {
				t.Errorf("the runbook looks for a tag %s: at %s, and a run writes only %q there", name, kind, wrote[kind])
			}
		}
	}

	loads := map[string]string{"pg1/globals.sql": "psql", "pg1/shop.pgdump": "pg_restore", "my1/shop.sql": "mysql", "my1/globals.sql": "mysql"}
	for _, c := range r.pipe.ran("backup") {
		for _, file := range values(c.Args, "--stdin-filename") {
			restored := "/restore/" + strings.NewReplacer("pg1", "<instance>", "my1", "<instance>", "shop", "<database>").Replace(file)
			if !slices.ContainsFunc(strings.Split(rest, "\n"), func(line string) bool {
				return loads[file] != "" && strings.HasPrefix(line, loads[file]+" ") && strings.HasSuffix(line, " "+restored)
			}) {
				t.Errorf("no command of the runbook loads %s from %s with %q", file, restored, loads[file])
			}
			delete(loads, file)
		}
	}
	if len(loads) != 0 {
		t.Errorf("the run stored no %v", loads)
	}
}

func TestInplaceVolume(t *testing.T) {
	id := snapID(0)
	in := RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "volume"}
	preTags := "darkpanel,pre-restore,restore-of:nightly,kind:volume,volume:pgdata"

	t.Run("stops, snapshots, restores and starts", func(t *testing.T) {
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		var files, units []string
		var containers [][]string
		r.docker.onStop = func(id string) {
			names := r.stopFiles()
			files = append(files, names...)
			for _, name := range names {
				st, _ := r.stopFile(name)
				units, containers = append(units, st.Unit), append(containers, st.Containers)
				if st.Stopping != id {
					t.Errorf("while %s stops the stop-state file names %q as stopping, so a restore that is killed now leaves it down", id, st.Stopping)
				}
			}
			if rows := r.lockRows(); !slices.ContainsFunc(rows, func(row string) bool { return strings.HasPrefix(row, "compose:shop ") }) {
				t.Errorf("a container is stopped with lock rows %q, want compose:shop held", rows)
			}
		}
		r.docker.onStart = func(id string) {
			if len(r.stopFiles()) != 1 {
				t.Errorf("starting %s after the stop-state file was cleared", id)
			}
		}
		pv, err := r.planRestore("inplace", in)
		if err != nil {
			t.Fatal(err)
		}
		if pv.Confirmation != "nightly" || !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool {
			return strings.Contains(l.Text, "c1") && strings.Contains(l.Text, "c2") && !strings.Contains(l.Text, "c3")
		}) {
			t.Errorf("the plan asks for %q and says %+v; want the phrase nightly and the running containers c1 and c2", pv.Confirmation, pv.Diff)
		}

		cv, out := r.restored(in)
		file := "restore-" + cv.ID + ".restore-stopped"
		unit := lifecycle.TaskUnitName(cv.ID, core.TaskOpApply, 1)
		if !slices.Equal(files, []string{file, file}) || !slices.Equal(units, []string{unit, unit}) ||
			len(containers) != 2 || !slices.Equal(containers[0], []string{"c1", "c2"}) {
			t.Errorf("at each stop the stop-state files were %q naming units %q and containers %q; want %s naming %s and c1, c2",
				files, units, containers, file, unit)
		}
		wantEvents := []string{"stop c1 t=60", "stop c2 t=60", "restic backup", "restic restore", "start c1", "start c2"}
		if got := r.docker.take(); !slices.Equal(got, wantEvents) {
			t.Errorf("events %q, want %q", got, wantEvents)
		}
		b := r.fake.ran("backup")[0].Args
		if tags := values(b, "--tag"); !slices.Equal(tags, []string{preTags}) || !slices.Equal(operands(b), []string{pgdataPath}) {
			t.Errorf("the pre-restore snapshot %q, want tags %q of %s", b, preTags, pgdataPath)
		}
		want := []string{"restore", id + ":" + pgdataPath, "--target", pgdataPath, "--delete"}
		if got := resticArgs(r.fake.ran("restore")[0]); !slices.Equal(got, want) {
			t.Errorf("restic %q, want %q", got, want)
		}
		allowedByRules(t, r.fake.calls)
		if left := r.stopFiles(); len(left) != 0 {
			t.Errorf("stop-state files %q remain after the restore", left)
		}
		if out.PreRestoreSnapshot != preRestoreID || out.Kind != "volume" || !slices.Equal(out.Targets, []string{pgdataPath}) {
			t.Errorf("output %+v, want the pre-restore snapshot %s and the mount point", out, preRestoreID)
		}
		if got, want := r.row(cv.ID), "volume "+pgdataPath+" [] "+preRestoreID+" succeeded"; got != want {
			t.Errorf("the restore's record %q, want %q", got, want)
		}
		if rows := r.lockRows(); len(rows) != 0 {
			t.Errorf("lock rows %q after the restore, want none", rows)
		}
	})

	t.Run("a mount point that moved", func(t *testing.T) {
		r := newInplaceRig(t)
		r.volumeSnapshot("/mnt/old/pgdata/_data")
		r.restored(in)
		want := []string{"restore", id + ":/mnt/old/pgdata/_data", "--target", pgdataPath, "--delete"}
		if got := resticArgs(r.fake.ran("restore")[0]); !slices.Equal(got, want) {
			t.Errorf("restic %q, want the recorded mount point restored into the current one: %q", got, want)
		}
		if b := r.fake.ran("backup"); !slices.Equal(operands(b[0].Args), []string{pgdataPath}) {
			t.Errorf("the pre-restore snapshot reads %q, want the current mount point", operands(b[0].Args))
		}
	})

	t.Run("a volume that is gone", func(t *testing.T) {
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		delete(r.docker.volumes, "pgdata")
		_, err := r.planRestore("inplace", in)
		if e := errcode.From(err); e.Code != errcode.NotFound || !strings.HasPrefix(e.Detail, "there is no Docker volume pgdata: create it ") {
			t.Errorf("the plan: %v, want one that says to create the volume first", err)
		}
	})

	// The volume's data was moved to another disk. A snapshot of the mount
	// point itself would hold nothing but the link.
	t.Run("a mount point that is a link", func(t *testing.T) {
		const disk = "/disk/pgdata"
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		r.links[pgdataPath], r.on[pgdataPath], r.on[disk] = disk, "link", "dir"
		_, out := r.restored(in)
		if b := r.fake.ran("backup"); len(b) != 1 || !slices.Equal(operands(b[0].Args), []string{disk}) || out.PreRestoreSnapshot != preRestoreID {
			t.Errorf("the pre-restore snapshot %s is of %q, want one of %s", out.PreRestoreSnapshot, b, disk)
		}
		want := []string{"restore", id + ":" + pgdataPath, "--target", disk, "--delete"}
		if got := resticArgs(r.fake.ran("restore")[0]); !slices.Equal(got, want) || !slices.Equal(out.Targets, []string{disk}) {
			t.Errorf("restic %q over %q, want %q, which leaves the link", got, out.Targets, want)
		}
	})

	t.Run("containers start again when a step fails", func(t *testing.T) {
		for name, tt := range map[string]struct {
			prepare    func(r *inplaceRig)
			wantEvents []string
			wantRow    string
		}{
			"the restore": {
				func(r *inplaceRig) {
					r.fake.restore = func(core.Cmd) error { return &platform.StreamExit{Code: 1, Stderr: "Fatal: pack is damaged\n"} }
				},
				[]string{"stop c1 t=60", "stop c2 t=60", "restic backup", "restic restore", "start c1", "start c2"},
				"volume " + pgdataPath + " [] " + preRestoreID + " failed",
			},
			"the pre-restore snapshot": {
				func(r *inplaceRig) {
					r.fake.backup = func(core.Cmd, io.Writer) error { return &platform.StreamExit{Code: 1, Stderr: "Fatal: nope\n"} }
				},
				[]string{"stop c1 t=60", "stop c2 t=60", "restic backup", "start c1", "start c2"}, "",
			},
		} {
			t.Run(name, func(t *testing.T) {
				r := newInplaceRig(t)
				r.volumeSnapshot(pgdataPath)
				tt.prepare(r)
				cv, err := r.act("inplace", in)
				if cv.State != core.StateFailed || err == nil {
					t.Errorf("change %s, %v; want failed", cv.State, err)
				}
				if got := r.docker.take(); !slices.Equal(got, tt.wantEvents) {
					t.Errorf("events %q, want %q", got, tt.wantEvents)
				}
				if left := r.stopFiles(); len(left) != 0 {
					t.Errorf("stop-state files %q remain though every container started", left)
				}
				if got := r.row(cv.ID); got != tt.wantRow {
					t.Errorf("the restore's record %q, want %q", got, tt.wantRow)
				}
			})
		}
	})

	// restic's listing of a large volume takes minutes, and the restore starts
	// again what ran when it began to stop, not what ran before that.
	t.Run("a container stopped by hand while restic lists the snapshot", func(t *testing.T) {
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		r.fake.onList = func() { r.docker.stop("c2") }
		r.restored(in)
		want := []string{"stop c1 t=60", "restic backup", "restic restore", "start c1"}
		if got := r.docker.take(); !slices.Equal(got, want) {
			t.Errorf("events %q, want %q", got, want)
		}
	})

	// Starting them has its own time, of which a restore of hours uses none.
	t.Run("containers start again after a long restore", func(t *testing.T) {
		shorten(t, &putBackTimeout, time.Second)
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		r.fake.restore = func(core.Cmd) error {
			time.Sleep(putBackTimeout + 100*time.Millisecond)
			return nil
		}
		r.restored(in)
		want := []string{"stop c1 t=60", "stop c2 t=60", "restic backup", "restic restore", "start c1", "start c2"}
		if got := r.docker.take(); !slices.Equal(got, want) {
			t.Errorf("events %q, want %q", got, want)
		}
		if left := r.stopFiles(); len(left) != 0 {
			t.Errorf("stop-state files %q remain though every container started", left)
		}
	})

	t.Run("a container that will not start stays listed", func(t *testing.T) {
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		r.docker.failStart["c1"] = true
		cv, err := r.act("inplace", in)
		if cv.State != core.StateFailed || err == nil || !strings.Contains(fmt.Sprint(err), "c1") || !strings.Contains(fmt.Sprint(err), preRestoreID) {
			t.Errorf("change %s, %v; want failed, naming container c1 and the pre-restore snapshot", cv.State, err)
		}
		st, ok := r.stopFile("restore-" + cv.ID + ".restore-stopped")
		if !ok || !slices.Equal(st.Containers, []string{"c1"}) || st.Unit != lifecycle.TaskUnitName(cv.ID, core.TaskOpApply, 1) {
			t.Errorf("the stop-state file %+v (%v), want it to keep c1 for the agent's reconcile", st, ok)
		}
		if n := len(r.fake.ran("restore")); n != 1 {
			t.Errorf("restic restore ran %d times, want once", n)
		}
	})

	t.Run("a container that starts using the volume meanwhile", func(t *testing.T) {
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		r.docker.has(dockerContainer("c1", "shop", "pgdata"))
		r.docker.onStop = func(string) {
			r.docker.has(dockerContainer("c1", "shop", "pgdata"), dockerContainer("c9", "shop", "pgdata"))
		}
		cv, err := r.act("inplace", in)
		if cv.State != core.StateFailed || !strings.Contains(fmt.Sprint(err), "c9") {
			t.Errorf("change %s, %v; want failed, naming container c9", cv.State, err)
		}
		if got := r.docker.take(); !slices.Equal(got, []string{"stop c1 t=60", "start c1"}) {
			t.Errorf("events %q, want c1 stopped and started with no restic call between", got)
		}
	})

	t.Run("containers an earlier attempt left stopped are started first", func(t *testing.T) {
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		ctx := context.Background()
		pv, err := r.planRestore("inplace", in)
		if err != nil {
			t.Fatal(err)
		}
		// The task waits for the host lock while the file of an attempt that
		// was cut off is put in place.
		release, err := HostLock(ctx, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		cv, err := r.eng.Apply(ctx, agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
		if err != nil {
			release()
			t.Fatal(err)
		}
		r.putStopFile("restore-"+cv.ID+".restore-stopped", `{"unit":"darkpanel-task-`+cv.ID+`-apply-0.service","containers":["c7"]}`)
		release()
		if done := r.until(cv.ID, ended); done.State != core.StateCompleted {
			t.Fatalf("change %s: %+v", done.State, done.Error)
		}
		want := []string{"start c7", "stop c1 t=60", "stop c2 t=60", "restic backup", "restic restore", "start c1", "start c2"}
		if got := r.docker.take(); !slices.Equal(got, want) {
			t.Errorf("events %q, want %q", got, want)
		}
		if left := r.stopFiles(); len(left) != 0 {
			t.Errorf("stop-state files %q remain", left)
		}
	})
}

// TestRunHoldsModuleContainers: a container that a module of Darkpanel made
// outside any Compose project is held by its name while a run or a restore in
// place has it stopped, since the module's own changes take that key.
func TestRunHoldsModuleContainers(t *testing.T) {
	const key = "container:darkpanel-headscale"
	server := dockerContainer("c1", "", "pgdata")
	server.Name, server.Config.Labels = "/darkpanel-headscale", map[string]string{core.LabelModule: "headscale"}
	t.Run("a run", func(t *testing.T) {
		r := newRunRig(t)
		d := r.useStopDocker()
		d.has(server, dockerContainer("c3", "", "pgdata"))
		r.apply("create", stopPlan("a"))
		stopped := false
		d.onStop = func(id string) {
			stopped = true
			if got := r.lockRows(); id != "c1" || !slices.Equal(got, []string{key + " backup-run:a"}) {
				t.Errorf("%s is stopped with lock rows %q, want %s held by the run", id, got, key)
			}
		}
		if rec, err := Run(context.Background(), r.deps, "a"); err != nil || rec.State != RunSucceeded || !stopped {
			t.Errorf("the run ended %+v, %v", rec, err)
		}
		if got := r.lockRows(); len(got) != 0 {
			t.Errorf("lock rows %q after the run", got)
		}
	})
	t.Run("a restore in place", func(t *testing.T) {
		r := newInplaceRig(t)
		r.docker.has(server, dockerContainer("c3", "", "pgdata"))
		r.volumeSnapshot(pgdataPath)
		stopped := false
		r.docker.onStop = func(string) {
			stopped = true
			if rows := r.lockRows(); !slices.ContainsFunc(rows, func(row string) bool { return strings.HasPrefix(row, key+" ") }) {
				t.Errorf("the container is stopped with lock rows %q, want %s held", rows, key)
			}
		}
		r.restored(RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"})
		if !stopped {
			t.Error("the restore did not stop the container")
		}
	})
}

// A restore that uninstall --stop-tasks ends leaves its containers to the agent,
// as a backup run does whose own step could not start one, and the uninstall
// takes the agent away. Its step for the module starts them, or names those that
// stay down.
func TestUninstallStartsWhatIsStopped(t *testing.T) {
	r := newInplaceRig(t)
	r.volumeSnapshot(pgdataPath)
	var file, left string // what a restore killed under restic leaves
	r.fake.restore = func(core.Cmd) error {
		file = r.stopFiles()[0]
		b, err := os.ReadFile(filepath.Join(r.stateDir, file)) //nolint:gosec // G304: the test's temporary tree
		left = string(b)
		return err
	}
	r.restored(RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"})
	r.putStopFile(file, left)
	r.putStopFile("nightly.stopped", `{"unit":"darkpanel-backup-nightly.service","containers":["c5"]}`)
	for _, id := range []string{"c1", "c2", "c5"} {
		r.docker.stop(id)
	}
	step, ok := any(r.m).(core.Uninstaller)
	if !ok {
		t.Fatalf("the module has no step in an uninstall, so containers %q stay down", r.docker.down())
	}
	r.docker.failStart["c2"] = true
	err := step.Uninstall(context.Background(), r.env(agentAdmin), false, nil)
	if err == nil || !strings.Contains(err.Error(), "c2") || strings.Contains(err.Error(), "c1") || !strings.Contains(err.Error(), file) {
		t.Errorf("a step that cannot start c2: %v, want an error that names c2 alone and %s", err, file)
	}
	if down := r.docker.down(); !slices.Equal(down, []string{"c2"}) || !slices.Equal(r.stopFiles(), []string{file}) {
		t.Errorf("containers %q are down and files %q left; want c2 and its file", down, r.stopFiles())
	}
	r.docker.failStart["c2"] = false
	if err := step.Uninstall(context.Background(), r.env(agentAdmin), true, nil); err != nil || len(r.docker.down()) > 0 || len(r.stopFiles()) > 0 {
		t.Errorf("run again: %v, containers %q are down and files %q left; want none", err, r.docker.down(), r.stopFiles())
	}
}

// restic restores <id>:<path> into its target directory and leaves that
// itself as it is. A volume made anew is root's, and a container that runs as
// another user could not write to it.
func TestInplaceVolumeDirectory(t *testing.T) {
	in := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"}
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		uid, gid = 1001, 1002
	}
	const mode = fs.ModeDir | fs.ModeSetgid | 0o750
	when := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
	// The volume pgdata is the directory dir, which is not as it was in the
	// snapshot.
	rig := func(t *testing.T) (r *inplaceRig, dir string) {
		r = newInplaceRig(t)
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		dir = filepath.Join(base, "home/app/_data")
		if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // G301: as Docker makes it
			t.Fatal(err)
		}
		r.links[pgdataPath], r.on[dir] = dir, "dir"
		r.volumeSnapshot("/old/_data")
		r.fake.listing = fmt.Sprintf(`{"name":"_data","type":"dir","path":"/old/_data","uid":%d,"gid":%d,"mode":%d,"mtime":%q,"struct_type":"node"}`+"\n"+
			`{"name":"base","type":"dir","path":"/old/_data/base","uid":7,"gid":7,"mode":2147484096,"mtime":"2020-01-01T00:00:00Z","struct_type":"node"}`+"\n",
			uid, gid, uint32(mode), when.Format(time.RFC3339Nano))
		r.fake.restore = func(core.Cmd) error { return os.Mkdir(filepath.Join(dir, "base"), 0o700) }
		return r, dir
	}
	as := func(dir string) string {
		info, err := os.Lstat(dir)
		if err != nil {
			return err.Error()
		}
		st := fileStat(info)
		return fmt.Sprintf("%d:%d %s %s", st.Uid, st.Gid, info.Mode(), info.ModTime().UTC().Format(time.RFC3339Nano))
	}
	want := fmt.Sprintf("%d:%d %s %s", uid, gid, mode, when.Format(time.RFC3339Nano))

	t.Run("gets its owner, mode and time", func(t *testing.T) {
		r, dir := rig(t)
		var started []string
		r.docker.onStart = func(string) { started = append(started, as(dir)) }
		r.restored(in)
		if got := as(dir); got != want || !slices.Equal(started, []string{want, want}) {
			t.Errorf("the volume's directory is %s, and was %q as its containers started; want %s", got, started, want)
		}
	})

	// Whoever may write above the directory, as in a user's home, can put
	// something else in a part of its path while restic runs.
	for name, swap := range map[string]func(home, dir, other string) error{
		"is gone": func(_, dir, _ string) error { return os.Remove(dir) },
		"has a link above it": func(home, _, other string) error {
			return errors.Join(os.Rename(home, home+".old"), os.Symlink(filepath.Dir(filepath.Dir(other)), home))
		},
		"is a link": func(_, dir, other string) error { return errors.Join(os.Remove(dir), os.Symlink(other, dir)) },
		"is another": func(home, _, other string) error {
			return errors.Join(os.Rename(home, home+".old"), os.Rename(filepath.Dir(filepath.Dir(other)), home))
		},
	} {
		t.Run(name+" after the restore", func(t *testing.T) {
			r, dir := rig(t)
			home := filepath.Dir(filepath.Dir(dir))
			other := filepath.Join(filepath.Dir(home), "elsewhere/app/_data")
			if err := os.MkdirAll(other, 0o700); err != nil {
				t.Fatal(err)
			}
			info, err := os.Lstat(other)
			if err != nil {
				t.Fatal(err)
			}
			was := as(other)
			r.fake.restore = func(core.Cmd) error { return swap(home, dir, other) }
			cv, err := r.act("inplace", in)
			if cv.State != core.StateFailed || !strings.Contains(fmt.Sprint(err), "owner and mode") || !strings.Contains(fmt.Sprint(err), preRestoreID) {
				t.Errorf("change %s, %v; want failed for the directory's owner and mode, naming the pre-restore snapshot", cv.State, err)
			}
			for _, p := range []string{other, dir} {
				if at, err := os.Lstat(p); err == nil && os.SameFile(at, info) && as(p) != was {
					t.Errorf("a directory that is not the volume's is %s now, was %s", as(p), was)
				}
			}
			if down := r.docker.down(); len(down) != 0 {
				t.Errorf("containers %q are down after the restore", down)
			}
		})
	}

	t.Run("has a link above it before the restore", func(t *testing.T) {
		r, dir := rig(t)
		home := filepath.Dir(filepath.Dir(dir))
		if err := errors.Join(os.Rename(home, home+".old"), os.Symlink(home+".old", home)); err != nil {
			t.Fatal(err)
		}
		cv, err := r.act("inplace", in)
		if cv.State != core.StateFailed || !strings.Contains(fmt.Sprint(err), dir) || !strings.Contains(fmt.Sprint(err), "nothing was restored") {
			t.Errorf("change %s, %v; want failed, naming %s", cv.State, err, dir)
		}
		if got, events := r.changing(), r.docker.take(); len(got) != 0 || len(events) != 0 || r.row(cv.ID) != "" {
			t.Errorf("restic ran %q, Docker saw %q and the restore is recorded as %q; want nothing touched", got, events, r.row(cv.ID))
		}
	})
}

// A plan tells whose the restored directories are afterwards.
func TestInplacePlanNamesTheOwner(t *testing.T) {
	for _, kind := range []string{"files", "volume"} {
		r := newInplaceRig(t)
		if kind == "volume" {
			r.volumeSnapshot(pgdataPath)
		}
		pv, err := r.planRestore("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		if l := pv.Diff[0]; l.Op != "~" || !strings.Contains(l.Text, "owner and mode") {
			t.Errorf("%s: the plan begins with %+v, want it to say that the owner and mode are the snapshot's", kind, l)
		}
	}
}

// The snapshot of another host at the repository can have this host's plan and
// paths, so the plan of a restore in place says whose it is.
func TestInplacePlanTellsAnotherHostsSnapshot(t *testing.T) {
	r := newInplaceRig(t)
	line := func() string {
		t.Helper()
		pv, err := r.planRestore("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: restoreKindFiles})
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range pv.Diff {
			if strings.Contains(l.Text, "host id") {
				return l.Op + " " + l.Text
			}
		}
		return ""
	}
	if got := line(); got != "" {
		t.Errorf("of this host's own snapshot the plan says %q", got)
	}
	r.fake.snap["hostname"] = otherHost
	if got, want := line(), "~ snapshot "+snapID(0)[:8]+" is of another host, or of this one before it was enrolled anew: its host id is "+otherHost; got != want {
		t.Errorf("the plan says %q\nwant %q", got, want)
	}
}

// TestPlansTellOfAnIncompleteSnapshot: a snapshot that lacks files restores
// what it has, and the plan says before what becomes of the rest.
func TestPlansTellOfAnIncompleteSnapshot(t *testing.T) {
	r := newInplaceRig(t)
	files := r.fake.snap
	r.volumeSnapshot("/var/lib/docker/volumes/pgdata/_data")
	volume := r.fake.snap
	tell := func(verb string, in any) string {
		t.Helper()
		pv, err := r.planRestore(verb, in)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range pv.Diff {
			if strings.Contains(l.Text, "incomplete") {
				return l.Op + " " + l.Text
			}
		}
		return ""
	}
	inFiles := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: restoreKindFiles}
	inVolume := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: restoreKindVolume}
	aCopy := RestoreCopyInput{Repo: "D1", Snapshot: snapID(0)[:12]}
	check := func(what, why string) {
		t.Helper()
		start := "snapshot " + snapID(0)[:8] + " is incomplete: restic could not read every file when it was taken"
		r.fake.snap = files
		if got, want := tell("inplace", inFiles), "  "+start+why+"; those stay as they are on this host"; got != want {
			t.Errorf("%s, files in place: %q\nwant %q", what, got, want)
		}
		r.fake.snap = volume
		if got, want := tell("inplace", inVolume), "- "+start+", or a container used the volume meanwhile"+why+"; files that it lacks are deleted from the volume, and only the pre-restore snapshot has them then"; got != want {
			t.Errorf("%s, a volume in place: %q\nwant %q", what, got, want)
		}
	}
	for _, s := range []map[string]any{files, volume} {
		s["tags"] = append(slices.Clone(s["tags"].([]string)), "incomplete")
	}
	check("the tag alone", "")
	r.addRun("nightly", agentT0, SnapshotRun{ID: snapID(0), Kind: "files", Source: "/srv", State: RunPartial, Incomplete: true, Cause: "/srv/a: permission denied"})
	check("with this host's record", " (/srv/a: permission denied)")
	if got, want := tell("copy", aCopy), "  snapshot "+snapID(0)[:8]+" is incomplete: restic could not read every file when it was taken (/srv/a: permission denied); so is the copy"; got != want {
		t.Errorf("a copy: %q\nwant %q", got, want)
	}
	r.exec(`UPDATE backups_runs SET snapshots_json = replace(snapshots_json, '"incomplete":true,', '')`)
	files["tags"], volume["tags"] = []string{"darkpanel", "plan:nightly", "run", "kind:files"}, []string{"darkpanel", "plan:nightly", "run", "kind:volume", "volume:pgdata"}
	r.fake.snap = files
	if got := tell("inplace", inFiles) + tell("copy", aCopy); got != "" {
		t.Errorf("a whole snapshot of a run that ended partial: %q, want nothing", got)
	}
}

// restic puts a directory where the host has a link to one, as is left when
// data moves to a bigger disk, and stores the link alone before that.
func TestInplacePlanTellsOfLinks(t *testing.T) {
	for _, kind := range []string{"files", "volume"} {
		r := newInplaceRig(t)
		if kind == "volume" {
			r.volumeSnapshot(pgdataPath)
		}
		pv, err := r.planRestore("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: kind})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool {
			return l.Op == "~" && strings.Contains(l.Text, "symbolic link") && strings.Contains(l.Text, "replaced by that directory") &&
				strings.Contains(l.Text, "pre-restore snapshot holds only the link")
		}) {
			t.Errorf("%s: the plan %+v does not say that a directory takes the place of a link", kind, pv.Diff)
		}
	}
}

// TestInplaceKeepsDockersWordsForAdmins: a restore gives what Docker refused under
// a code that keeps it for admins, also beside an error of another kind.
func TestInplaceKeepsDockersWordsForAdmins(t *testing.T) {
	for name, setup := range map[string]func(r *inplaceRig){
		"a container that does not stop":        func(r *inplaceRig) { r.docker.failStop["c2"] = true },
		"a container that does not start again": func(r *inplaceRig) { r.docker.failStart["c1"] = true },
		"one that does not start and one that outlasts the wait": func(r *inplaceRig) {
			r.docker.failStart["c1"] = true
			r.docker.answer = func(w http.ResponseWriter, req *http.Request, id string) bool {
				if id == "c2" {
					gaveUp(w, req)
				}
				return id == "c2"
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newInplaceRig(t)
			r.volumeSnapshot(pgdataPath)
			setup(r)
			_, err := r.act("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"})
			r.docker.goDown("c2")
			if e := errcode.From(err); e.Code != errcode.DockerFailed || !strings.Contains(e.Detail, "cannot st") {
				t.Errorf("the restore answers %v, want what Docker said under %s", err, errcode.DockerFailed)
			}
			if want := "the containers of volume pgdata did not start again: container c1: Docker answered: cannot start;"; name == "a container that does not start again" && !strings.HasPrefix(errcode.From(err).Detail, want) {
				t.Errorf("the restore answers %q, want it to begin with %q", errcode.From(err).Detail, want)
			}
		})
	}
}

// Docker may still be taking a container down when it answers that it did not
// stop, and a start does nothing until it is, so the restore waits for that,
// and leaves one that does not go down on record for the agent.
func TestInplaceStopThatFails(t *testing.T) {
	in := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"}
	failing := func(t *testing.T, ends bool) (*inplaceRig, core.ChangeView, string) {
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		var stops atomic.Int32
		r.docker.answer = func(w http.ResponseWriter, req *http.Request, id string) bool {
			if id != "c2" {
				return false
			}
			if ends && stops.Add(1) > 1 {
				go r.docker.goDown(id)
				return false
			}
			gaveUp(w, req)
			return true
		}
		cv, err := r.act("inplace", in)
		if cv.State != core.StateFailed || !strings.Contains(fmt.Sprint(err), "container c2 did not stop, so nothing was restored") {
			t.Errorf("change %s, %v; want failed because c2 did not stop", cv.State, err)
		}
		if got := r.changing(); len(got) != 0 {
			t.Errorf("restic ran %q though a container did not stop", got)
		}
		return r, cv, fmt.Sprint(err)
	}

	t.Run("and ends later", func(t *testing.T) {
		r, _, err := failing(t, true)
		r.docker.goDown("c2")
		if down := r.docker.down(); len(down) != 0 {
			t.Errorf("containers %q are down after the restore, want none", down)
		}
		if got, want := r.docker.take(), []string{"stop c1 t=60", "stop c2 t=60", "start c1", "stop c2 t=60", "start c2"}; !slices.Equal(got, want) {
			t.Errorf("events %q, want %q", got, want)
		}
		if left := r.stopFiles(); len(left) != 0 || strings.Contains(err, "start again") {
			t.Errorf("stop-state files %q remain and the error is %q, though every container started", left, err)
		}
	})

	t.Run("and does not end", func(t *testing.T) {
		r, cv, err := failing(t, false)
		if got, want := r.docker.take(), []string{"stop c1 t=60", "stop c2 t=60", "start c1", "stop c2 t=60"}; !slices.Equal(got, want) {
			t.Errorf("events %q, want %q", got, want)
		}
		if !strings.Contains(err, "did not start again") {
			t.Errorf("the error %q does not say that a container is not back", err)
		}
		st, ok := r.stopFile("restore-" + cv.ID + ".restore-stopped")
		if !ok || !slices.Equal(st.Containers, []string{"c2"}) || st.Stopping != "c2" || st.Unit != lifecycle.TaskUnitName(cv.ID, core.TaskOpApply, 1) {
			t.Errorf("the stop-state file %+v (%v), want c2 left as stopping for the agent", st, ok)
		}
		r.docker.goDown("c2")
		if err := Reconcile(context.Background(), r.deps, &stateUnits{}); err != nil {
			t.Error(err)
		}
		if got := r.docker.take(); !slices.Equal(got, []string{"start c2"}) || !r.docker.runs("c2") || len(r.stopFiles()) != 0 {
			t.Errorf("once c2 is down: events %q and stop-state files %q, want it started and none left", got, r.stopFiles())
		}
	})
}

func TestInplaceGuards(t *testing.T) {
	id := snapID(0)
	in := RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "volume"}
	ctx := context.Background()
	shop, blog := dockerContainer("c1", "shop", "pgdata"), dockerContainer("c4", "blog", "pgdata")

	// The controller refuses the plan and the apply of a StepUp action to a
	// session outside its 15-minute window and to every API token, before
	// anything reaches the host: TestBackupsRestoreInplaceStepUp in
	// internal/controller/api drives this action through that gate.
	t.Run("declaration", func(t *testing.T) {
		reg, err := core.NewRegistry(Module())
		if err != nil {
			t.Fatal(err)
		}
		def, ok := reg.Action(restoreRef("inplace"))
		if s := def.Spec; !ok || s.Class != core.ClassIrreversible || !s.StepUp || s.MinScope != core.ScopeAdmin || !s.Task || !s.LongRunning ||
			s.Side != core.SideAgent || s.ApplyTimeout != 24*time.Hour || !slices.Equal(s.LockKeys, []string{"backups:restore"}) ||
			!slices.Equal(s.LockKeyPrefixes, []string{"compose:", "container:"}) {
			t.Errorf("backups.restore.inplace %+v (%v): want an irreversible admin task with step-up, 24 h, lock backups:restore, compose: and container: keys", s, ok)
		}
	})

	t.Run("no phrase, no restore", func(t *testing.T) {
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		pv, err := r.planRestore("inplace", in)
		if err != nil {
			t.Fatal(err)
		}
		for _, phrase := range []string{"", "restore", id} {
			if _, err := r.eng.Apply(ctx, agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: phrase}); errcode.From(err).Code != errcode.PlanConfirmationNeeded {
				t.Errorf("apply with the phrase %q: %v, want %s", phrase, err, errcode.PlanConfirmationNeeded)
			}
		}
		if got, events := r.changing(), r.docker.take(); len(got) != 0 || len(events) != 0 || len(r.stopFiles()) != 0 {
			t.Errorf("without the phrase restic ran %q and Docker saw %q, want nothing", got, events)
		}
	})

	t.Run("the planned keys name the volume's projects", func(t *testing.T) {
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		r.docker.has(shop, blog)
		pv, err := r.planRestore("inplace", in)
		if err != nil {
			t.Fatal(err)
		}
		var keys string
		if err := r.db.Read().QueryRow(`SELECT lock_keys FROM core_plans WHERE id = ?`, pv.PlanID).Scan(&keys); err != nil {
			t.Fatal(err)
		}
		if keys != `["compose:blog","compose:shop"]` {
			t.Errorf("the plan's lock keys %s, want compose:blog and compose:shop", keys)
		}
		// Another change holds one of them.
		r.holdLock("compose:blog", "01JZZZZZZZZZZZZZZZZZZZZZZZ")
		if _, err := r.eng.Apply(ctx, agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation}); errcode.From(err).Code != errcode.LockHeld {
			t.Errorf("apply while compose:blog is held: %v, want %s", err, errcode.LockHeld)
		}
		if got, events := r.changing(), r.docker.take(); len(got) != 0 || len(events) != 0 {
			t.Errorf("restic ran %q and Docker saw %q, want nothing", got, events)
		}
	})

	t.Run("a project that changed before the apply", func(t *testing.T) {
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		r.docker.has(shop)
		pv, err := r.planRestore("inplace", in)
		if err != nil {
			t.Fatal(err)
		}
		r.docker.has(shop, blog)
		if _, err := r.eng.Apply(ctx, agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation}); errcode.From(err).Code != errcode.PlanStateChanged {
			t.Errorf("apply after project blog began using the volume: %v, want %s", err, errcode.PlanStateChanged)
		}
		if got, events := r.changing(), r.docker.take(); len(got) != 0 || len(events) != 0 {
			t.Errorf("restic ran %q and Docker saw %q, want nothing", got, events)
		}
	})

	t.Run("a project that changed before the task", func(t *testing.T) {
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		r.docker.has(shop)
		// The task alone asks restic what the snapshot holds.
		r.fake.onList = func() { r.docker.has(shop, blog) }
		cv, err := r.act("inplace", in)
		if cv.State != core.StateFailed || errcode.From(err).Code != errcode.PlanStateChanged {
			t.Errorf("change %s, %v; want failed with %s", cv.State, err, errcode.PlanStateChanged)
		}
		if got, events := r.changing(), r.docker.take(); len(got) != 0 || len(events) != 0 || len(r.stopFiles()) != 0 {
			t.Errorf("restic ran %q and Docker saw %q, want nothing: the task holds no key of project blog", got, events)
		}
	})

	t.Run("refused inputs and snapshots", func(t *testing.T) {
		r := newInplaceRig(t)
		for name, tt := range map[string]struct {
			in   RestoreInplaceInput
			tags []string
			want errcode.Code
		}{
			"paths for a volume": {RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "volume", Paths: []string{"/a"}},
				[]string{"darkpanel", "plan:nightly", "kind:volume", "volume:pgdata"}, errcode.InvalidInput},
			"a files snapshot restored as a volume": {in, []string{"darkpanel", "plan:nightly", "kind:files"}, errcode.InvalidInput},
			"a volume snapshot restored as files": {RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files"},
				[]string{"darkpanel", "plan:nightly", "kind:volume", "volume:pgdata"}, errcode.InvalidInput},
			"a snapshot of no plan":             {in, []string{"darkpanel", "kind:volume", "volume:pgdata"}, errcode.InvalidInput},
			"a volume tag that names no volume": {in, []string{"darkpanel", "plan:nightly", "kind:volume", "volume:pg,plan:x"}, errcode.InvalidInput},
			"a volume Docker lacks":             {in, []string{"darkpanel", "plan:nightly", "kind:volume", "volume:gone"}, errcode.NotFound},
			// With --delete, a restore onto / would remove what backups leave out.
			"a volume bound to the host": {in, []string{"darkpanel", "plan:nightly", "kind:volume", "volume:rootbind"}, errcode.BackupsSourceRefused},
			"a volume on a device":       {in, []string{"darkpanel", "plan:nightly", "kind:volume", "volume:disk"}, errcode.BackupsSourceRefused},
			"a pattern path": {RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "files", Paths: []string{"/srv/*"}},
				[]string{"darkpanel", "plan:nightly", "kind:files"}, errcode.InvalidInput},
		} {
			r.fake.snap["tags"], r.fake.snap["paths"] = tt.tags, []string{pgdataPath}
			if _, err := r.planRestore("inplace", tt.in); errcode.From(err).Code != tt.want {
				t.Errorf("%s: %v, want %s", name, err, tt.want)
			}
		}
		if got, events := r.changing(), r.docker.take(); len(got) != 0 || len(events) != 0 {
			t.Errorf("planning ran %q and Docker saw %q, want nothing", got, events)
		}
	})

	t.Run("a pre-restore snapshot is restored under its plan's name", func(t *testing.T) {
		r := newInplaceRig(t)
		r.fake.snap = resticSnap(0, agentT0, "darkpanel", "pre-restore", "restore-of:nightly", "kind:volume", "volume:pgdata")
		r.fake.snap["paths"] = []string{pgdataPath}
		pv, err := r.planRestore("inplace", in)
		if err != nil || pv.Confirmation != "nightly" {
			t.Errorf("the plan of a pre-restore snapshot: phrase %q, %v; want nightly", pv.Confirmation, err)
		}
		const line = " is a pre-restore one: it holds the state just before an earlier restore, and is no backup of plan nightly"
		if !strings.Contains(planText(pv), line) {
			t.Errorf("the plan does not say what the snapshot is:%s", planText(pv))
		}
		r.volumeSnapshot(pgdataPath)
		if pv, err := r.planRestore("inplace", in); err != nil || strings.Contains(planText(pv), line) {
			t.Errorf("the plan of a backup, %v:%s", err, planText(pv))
		}
	})

	t.Run("outside a task unit a volume is not touched", func(t *testing.T) {
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		r.tasks.runtime = ""
		cv, err := r.act("inplace", in)
		if cv.State != core.StateFailed || err == nil {
			t.Errorf("change %s, %v; want failed: the stop-state file must name the task's unit", cv.State, err)
		}
		if got, events := r.changing(), r.docker.take(); len(got) != 0 || len(events) != 0 {
			t.Errorf("restic ran %q and Docker saw %q, want nothing", got, events)
		}
	})
}

// The data directory of an instance holds its superuser password and its
// engine's files: one from before the instance was made is another's.
func TestInplaceVolumeOfAnInstance(t *testing.T) {
	const mount = "/var/lib/docker/volumes/" + pg1Volume + "/_data"
	taken := agentT0.Add(-time.Hour)
	in := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"}
	rig := func(t *testing.T, created time.Time, tags ...string) *dbRig {
		r := newDBRig(t)
		if len(tags) == 0 {
			tags = []string{"darkpanel", "plan:nightly", "kind:volume", "volume:" + pg1Volume}
		}
		r.fake.snap = resticSnap(0, taken, tags...)
		r.fake.snap["paths"] = []string{mount}
		r.createdAt(created)
		return r
	}
	refused := func(t *testing.T, err error) {
		t.Helper()
		e := errcode.From(err)
		if err == nil || e.Code != errcode.InvalidInput {
			t.Fatalf("%v, want %s", err, errcode.InvalidInput)
		}
		for _, says := range []string{"pg1", "superuser password", "dumps", "copy"} {
			if !strings.Contains(e.Detail, says) {
				t.Errorf("the refusal %q does not say %q", e.Detail, says)
			}
		}
	}
	untouched := func(t *testing.T, r *dbRig) {
		t.Helper()
		if got, events := r.changing(), r.docker.take(); len(got) != 0 || len(events) != 0 {
			t.Errorf("restic ran %q and Docker saw %q, want nothing", got, events)
		}
	}

	for name, tags := range map[string][]string{
		"made again after a run's snapshot":     nil,
		"made again after a restore's snapshot": {"darkpanel", "pre-restore", "restore-of:nightly", "kind:volume", "volume:" + pg1Volume},
	} {
		t.Run(name, func(t *testing.T) {
			r := rig(t, taken.Add(time.Second), tags...)
			_, err := r.planRestore("inplace", in)
			refused(t, err)
			if e := errcode.From(err); len(e.Fields) != 1 || e.Fields[0].Path != "/snapshot" {
				t.Errorf("the refusal names %+v, want /snapshot", e.Fields)
			}
			untouched(t, r)
		})
	}

	t.Run("made again while the restore waits", func(t *testing.T) {
		r := rig(t, taken.Add(-time.Second))
		id, release := r.waiting(in)
		r.createdAt(taken.Add(time.Second))
		release()
		done := r.until(id, ended)
		if done.State != core.StateFailed || done.Error == nil {
			t.Fatalf("change %s, want failed", done.State)
		}
		refused(t, errcode.New(errcode.Code(done.Error.Code), done.Error.Message))
		untouched(t, r)
	})

	t.Run("older than the snapshot", func(t *testing.T) {
		r := rig(t, taken)
		if _, out := r.restored(in); !slices.Equal(out.Targets, []string{mount}) {
			t.Errorf("restored %+v, want the instance's volume", out)
		}
	})

	t.Run("gone, with its volume kept", func(t *testing.T) {
		r := rig(t, taken.Add(time.Second))
		r.exec(`DELETE FROM databases_instances WHERE name = 'pg1'`)
		if _, out := r.restored(in); !slices.Equal(out.Targets, []string{mount}) {
			t.Errorf("restored %+v, want the volume of no instance", out)
		}
	})
}

// createdAt sets when the instance pg1 was created.
func (r *runRig) createdAt(at time.Time) {
	r.t.Helper()
	r.exec(`UPDATE databases_instances SET created_at = ? WHERE name = 'pg1'`, at.Format(timeFormat))
}

// waiting applies a restore in place while a run has the host's backup
// lock, which release frees, and returns the change once its task waits.
func (r *inplaceRig) waiting(in RestoreInplaceInput) (id string, release func()) {
	r.t.Helper()
	ctx := context.Background()
	pv, err := r.planRestore("inplace", in)
	if err != nil {
		r.t.Fatal(err)
	}
	if release, err = HostLock(ctx, time.Hour); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(release)
	cv, err := r.eng.Apply(ctx, agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
	if err != nil {
		r.t.Fatal(err)
	}
	r.docker.take()
	return cv.ID, release
}

// runWaiting runs plan slug with the clock following its waits, and tells
// how long it waited.
func (r *runRig) runWaiting(slug string) (rec RunRecord, waited time.Duration) {
	r.t.Helper()
	start := r.clock.Now()
	done := make(chan error, 1)
	go func() {
		var err error
		rec, err = Run(context.Background(), r.deps, slug)
		done <- err
	}()
	for {
		select {
		case err := <-done:
			if err != nil {
				r.t.Fatal(err)
			}
			return rec, r.clock.Now().Sub(start)
		default:
		}
		if r.clock.Pending() > 0 {
			r.clock.Advance(lockRetryEvery)
		} else {
			time.Sleep(time.Millisecond)
		}
	}
}

// A restore in place holds its projects' keys from its apply and waits for
// the host's backup lock before it changes anything, so the run it waits for
// goes on with them.
func TestRunWhileARestoreWaits(t *testing.T) {
	for name, c := range map[string]struct {
		key     string
		plan    PlanInput
		restore func(r *dbRig) RestoreInplaceInput
		done    []string // what the restore does once the run has ended
	}{
		"for a database": {"compose:darkpanel-db-pg1", instancePlan("a", "pg1"), func(r *dbRig) RestoreInplaceInput {
			r.dumpSnapshot("pg1", "shop", "/pg1/shop.pgdump", true)
			return RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "database"}
		}, []string{"restic backup"}},
		"for a volume": {"compose:shop", stopPlan("a"), func(r *dbRig) RestoreInplaceInput {
			r.volumeSnapshot(pgdataPath)
			return RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"}
		}, []string{"stop c1 t=60", "stop c2 t=60", "restic backup", "restic restore", "start c1", "start c2"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDBRig(t)
			in := c.restore(r)
			r.apply("create", c.plan)
			id, release := r.waiting(in)
			var during []string
			r.inst.during = func(string) { during = append(during, r.lockRows()...) }
			r.docker.onStop = func(string) { during = append(during, r.lockRows()...) }
			rec, waited := r.runWaiting("a")
			if rec.State != RunSucceeded || waited != 0 {
				t.Errorf("the run waited %s and is recorded %+v, want it to go on at once and succeed", waited, rec)
			}
			if !slices.Contains(during, c.key+" backup-run:a") || slices.Contains(during, c.key+" "+id) {
				t.Errorf("lock rows while the run works %q, want %s held by the run", during, c.key)
			}
			if rows, want := r.lockRows(), []string{RestoreLockKey + " " + id, c.key + " " + id}; !slices.Equal(rows, want) {
				t.Errorf("lock rows after the run %q, want the restore to have its key back: %q", rows, want)
			}
			if v, err := r.eng.Change(context.Background(), id); err != nil || v.State != core.StateApplying {
				t.Fatalf("the restore is %s (%v), want it waiting still", v.State, err)
			}
			r.docker.onStop = nil
			r.docker.take()
			release()
			if done := r.until(id, ended); done.State != core.StateCompleted {
				t.Fatalf("change %s: %+v", done.State, done.Error)
			}
			if got := r.docker.take(); !slices.Equal(got, c.done) {
				t.Errorf("after the run the restore did %q, want %q", got, c.done)
			}
			if rows := r.lockRows(); len(rows) != 0 {
				t.Errorf("lock rows after the restore %q, want none", rows)
			}
		})
	}
}

// restart is a new agent process, whose start takes the restore that waits
// over: its task goes on, and its change is recovering from then on.
func (r *inplaceRig) restart(id string) {
	r.t.Helper()
	r.eng.Close()
	r.eng = r.open(true)
	if err := r.eng.Recover(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	if v, err := r.eng.Change(context.Background(), id); err != nil || v.State != core.StateRecovering {
		r.t.Fatalf("after the restart the restore is %s, %v; want it recovering", v.State, err)
	}
}

// The agent restarts while a restore waits for the host's backup lock. The run
// that has it borrows the restore's keys all the same, before the restart and
// after it, and gives them back.
func TestRunWhileARestoreWaitsThroughARestart(t *testing.T) {
	for name, during := range map[string]bool{"before the run": false, "while the run has the key": true} {
		t.Run(name, func(t *testing.T) {
			r := newInplaceRig(t)
			r.volumeSnapshot(pgdataPath)
			r.apply("create", stopPlan("a"))
			id, release := r.waiting(RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"})
			restart := sync.OnceFunc(func() { r.restart(id) })
			if during {
				r.docker.onStop = func(string) { restart() }
			} else {
				restart()
			}
			if rec, waited := r.runWaiting("a"); rec.State != RunSucceeded || waited != 0 {
				t.Errorf("the run waited %s and is recorded %+v, want it to go on at once and succeed", waited, rec)
			}
			r.docker.onStop = nil
			if rows, want := r.lockRows(), []string{RestoreLockKey + " " + id, "compose:shop " + id}; !slices.Equal(rows, want) {
				t.Errorf("lock rows after the run %q, want the restore to have its key back: %q", rows, want)
			}
			release()
			if done := r.until(id, func(v core.ChangeView) bool { return v.State != core.StateRecovering }); done.State != core.StateCompleted {
				t.Errorf("the restore ends %s: %+v", done.State, done.Error)
			}
		})
	}
}

// A run that is killed leaves containers stopped, which its unit's stop
// step starts after the kernel freed the host lock. The restore that waited
// for the run changes nothing before that.
func TestRestoreWaitsForAKilledRunsContainers(t *testing.T) {
	start := func(t *testing.T) (r *inplaceRig, id string, release func()) {
		r = newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		r.apply("create", stopPlan("a"))
		id, release = r.waiting(RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"})
		r.pipe.backup = func(core.Cmd, io.Writer) error { panic(errKilled) }
		func() {
			defer func() {
				if e := recover(); e != errKilled {
					t.Fatalf("the run was not killed: %v", e)
				}
			}()
			_, _ = Run(context.Background(), r.deps, "a")
		}()
		if got, want := r.docker.take(), []string{"stop c1 t=60", "stop c2 t=60"}; !slices.Equal(got, want) {
			t.Fatalf("the killed run did %q, want %q", got, want)
		}
		return r, id, release
	}

	t.Run("until they run again", func(t *testing.T) {
		r, id, release := start(t)
		release()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
			free, err := HostLock(context.Background(), 0)
			if err != nil {
				break
			}
			free()
			if time.Now().After(deadline) {
				t.Fatal("the restore never took the host lock")
			}
		}
		time.Sleep(50 * time.Millisecond)
		if got := r.docker.take(); len(got) != 0 {
			t.Errorf("the restore did %q while the killed run's containers were stopped, want nothing", got)
		}
		if err := Finish(context.Background(), r.deps, "a"); err != nil {
			t.Fatal(err)
		}
		if done := r.until(id, ended); done.State != core.StateCompleted {
			t.Fatalf("change %s: %+v", done.State, done.Error)
		}
		want := []string{"start c1", "start c2", "stop c1 t=60", "stop c2 t=60", "restic backup", "restic restore", "start c1", "start c2"}
		if got := r.docker.take(); !slices.Equal(got, want) {
			t.Errorf("events %q, want the run's containers started before the restore stops them: %q", got, want)
		}
		if rows := r.lockRows(); len(rows) != 0 {
			t.Errorf("lock rows %q, want none", rows)
		}
	})

	t.Run("for 10 minutes", func(t *testing.T) {
		r, id, release := start(t)
		release()
		done := r.until(id, ended)
		if done.State != core.StateFailed || done.Error == nil || done.Error.Code != string(errcode.BackupsBusy) || !strings.Contains(done.Error.Message, "nothing was restored") {
			t.Errorf("change %s, %+v; want failed with %s", done.State, done.Error, errcode.BackupsBusy)
		}
		if got := r.docker.take(); len(got) != 0 || len(r.fake.ran("restore")) != 0 || r.row(id) != "" {
			t.Errorf("Docker saw %q, restic restore ran %d times, record %q; want nothing touched", got, len(r.fake.ran("restore")), r.row(id))
		}
		if rows, want := r.lockRows(), []string{"compose:shop backup-run:a"}; !slices.Equal(rows, want) {
			t.Errorf("lock rows %q, want the killed run's still: %q", rows, want)
		}
	})
}
