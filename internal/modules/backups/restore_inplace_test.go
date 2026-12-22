package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// inplaceRig is a restore rig whose host has the Docker daemon of
// stopDocker, a runtime directory for each task unit, and only the paths in
// on: "dir", "file" or "link" each.
type inplaceRig struct {
	*restoreRig
	docker *stopDocker
	on     map[string]string
	// links are where the paths that are links lead.
	links map[string]string
}

func newInplaceRig(t *testing.T) *inplaceRig {
	t.Helper()
	r := &inplaceRig{restoreRig: newRestoreRig(t, time.Hour), on: map[string]string{}, links: map[string]string{}}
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
	infos := map[string]fs.FileInfo{}
	for kind, p := range map[string]string{"dir": dir, "file": file, "link": link} {
		info, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		infos[kind] = info
	}
	oldDocker, oldLstat, oldEval := newDocker, lstatPath, evalSymlinks
	newDocker = func() *dockerapi.Client { return dockerapi.New(r.docker.sock) }
	lstatPath = func(p string) (fs.FileInfo, error) {
		if kind, ok := r.on[p]; ok {
			return infos[kind], nil
		}
		if p == "/" {
			return infos["dir"], nil
		}
		for known := range r.on {
			if strings.HasPrefix(known, p+"/") {
				return infos["dir"], nil
			}
		}
		return nil, &fs.PathError{Op: "lstat", Path: p, Err: fs.ErrNotExist}
	}
	evalSymlinks = func(p string) (string, error) {
		for from, to := range r.links {
			if p == from || strings.HasPrefix(p, from+"/") {
				return to + strings.TrimPrefix(p, from), nil
			}
		}
		return p, nil
	}
	t.Cleanup(func() { newDocker, lstatPath, evalSymlinks = oldDocker, oldLstat, oldEval })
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
func (r *inplaceRig) stopFiles() []string {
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
		if host, _ := optionValue(b, "--host"); host != "h1" {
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
		if len(r.fake.ran("ls"))+len(r.fake.ran("stats")) != 0 {
			t.Error("a whole snapshot restored in place was sized, which nothing needs")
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
			args := resticArgs(c)
			roots = append(roots, args[len(args)-1])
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
		return r, r.until(cv.ID, func(v core.ChangeView) bool { return v.State != core.StateApplying })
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
		tags := strings.Split(strings.Join(values(c.Args, "--tag"), " "), ",")
		return !slices.ContainsFunc(asked, func(tag string) bool { return !slices.Contains(tags, tag) })
	}
	if !takes(runs[0]) {
		t.Errorf("the kit asks for the tags %q, which a run's files lack: %q", asked, values(runs[0].Args, "--tag"))
	}
	if takes(restores[0]) {
		t.Errorf("the kit asks for the tags %q, which what a restore overwrote has too: %q", asked, values(restores[0].Args, "--tag"))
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
		r.docker.onStop = func(string) {
			names := r.stopFiles()
			files = append(files, names...)
			for _, name := range names {
				st, _ := r.stopFile(name)
				units, containers = append(units, st.Unit), append(containers, st.Containers)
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
			"a stop": {
				func(r *inplaceRig) { r.docker.failStop["c2"] = true },
				[]string{"stop c1 t=60", "stop c2 t=60", "start c1", "start c2"}, "",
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

	// Starting them has its own time, of which a restore of hours uses none.
	t.Run("containers start again after a long restore", func(t *testing.T) {
		old := startAgainTimeout
		startAgainTimeout = time.Second
		t.Cleanup(func() { startAgainTimeout = old })
		r := newInplaceRig(t)
		r.volumeSnapshot(pgdataPath)
		r.fake.restore = func(core.Cmd) error {
			time.Sleep(startAgainTimeout + 100*time.Millisecond)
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
		var lists atomic.Int32
		r.docker.users = func() string {
			// The plan, apply's plan and the task list c1; after the stop, c9 runs.
			if lists.Add(1) <= 3 {
				return `[{"Id":"c1","State":"running","Labels":{"com.docker.compose.project":"shop"}}]`
			}
			return `[{"Id":"c1","State":"exited","Labels":{"com.docker.compose.project":"shop"}},` +
				`{"Id":"c9","State":"running","Labels":{"com.docker.compose.project":"shop"}}]`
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
		if done := r.until(cv.ID, func(v core.ChangeView) bool { return v.State != core.StateApplying }); done.State != core.StateCompleted {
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

func TestInplaceGuards(t *testing.T) {
	id := snapID(0)
	in := RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "volume"}
	ctx := context.Background()
	shop := `[{"Id":"c1","State":"running","Labels":{"com.docker.compose.project":"shop"}}]`
	blog := `[{"Id":"c1","State":"running","Labels":{"com.docker.compose.project":"shop"}},` +
		`{"Id":"c4","State":"running","Labels":{"com.docker.compose.project":"blog"}}]`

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
			!slices.Equal(s.LockKeyPrefixes, []string{"compose:"}) {
			t.Errorf("backups.restore.inplace %+v (%v): want an irreversible admin task with step-up, 24 h, lock backups:restore and compose: keys", s, ok)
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
		r.docker.users = func() string { return blog }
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
		answer := shop
		r.docker.users = func() string { return answer }
		pv, err := r.planRestore("inplace", in)
		if err != nil {
			t.Fatal(err)
		}
		answer = blog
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
		var lists atomic.Int32
		r.docker.users = func() string {
			if lists.Add(1) <= 2 { // the plan and apply's plan
				return shop
			}
			return blog
		}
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
		done := r.until(id, func(v core.ChangeView) bool { return v.State != core.StateApplying })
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
			if done := r.until(id, func(v core.ChangeView) bool { return v.State != core.StateApplying }); done.State != core.StateCompleted {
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
		if done := r.until(id, func(v core.ChangeView) bool { return v.State != core.StateApplying }); done.State != core.StateCompleted {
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
		done := r.until(id, func(v core.ChangeView) bool { return v.State != core.StateApplying })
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
