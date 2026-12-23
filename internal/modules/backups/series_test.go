package backups

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/databases"
)

const otherHost = "01JHOSTBBBBBBBBBBBBBBBBBBB"

// keepLast is a plan of paths that keeps the last n snapshots.
func keepLast(n int, paths ...string) PlanInput {
	return PlanInput{Slug: "nightly", Repo: "D1", Sources: Sources{Paths: paths}, Retention: &Retention{Last: n}}
}

// takes runs plan nightly n times, an hour apart, and answers the snapshots
// that its records name, oldest first.
func (r *runRig) takes(n int) []string {
	r.t.Helper()
	var ids []string
	for range n {
		r.clock.Advance(time.Hour)
		for _, s := range r.mustRun("nightly").Snapshots {
			if s.ID != "" {
				ids = append(ids, s.ID)
			}
		}
	}
	return ids
}

// left fails unless the repository holds the snapshots of ids and no other.
func (p *resticRepo) left(what string, ids ...[]string) {
	p.r.t.Helper()
	want := slices.Sorted(slices.Values(slices.Concat(ids...)))
	var got []string
	for _, s := range p.snaps {
		got = append(got, s.ID)
	}
	slices.Sort(got)
	short := func(ids []string) (out []string) {
		for _, id := range ids {
			out = append(out, id[60:])
		}
		return out
	}
	if !slices.Equal(got, want) {
		p.r.t.Errorf("%s: the repository holds the snapshots %q, want %q", what, short(got), short(want))
	}
}

// missing makes path one that the host does not have now, "" none.
func missing(path string) {
	evalSymlinks = func(p string) (string, error) {
		if p == path {
			return "", fs.ErrNotExist
		}
		return p, nil
	}
}

// The keep rules of a plan remove only what this very plan on this very host
// stored of the same sources.
func TestRetentionKeepsToItsOwnSnapshots(t *testing.T) {
	const a, b = "/srv/accounts", "/srv/photos"
	// first is a rig with the last 3 of a plan's snapshots of a and b.
	first := func(t *testing.T) (*runRig, *resticRepo, []string) {
		r := newRunRig(t)
		repo := r.useRepository()
		r.apply("create", keepLast(3, a, b))
		took := r.takes(4)
		repo.left("four runs of a plan that keeps three", took[1:])
		return r, repo, took[1:]
	}
	another := func(t *testing.T, repo *resticRepo, hostID string) *runRig {
		r := newRunRig(t)
		r.deps.HostID = hostID
		r.attach(repo)
		r.apply("create", keepLast(1, a, b))
		return r
	}

	t.Run("a plan of the same name on another host", func(t *testing.T) {
		_, repo, old := first(t)
		took := another(t, repo, otherHost).takes(3)
		repo.left("after the runs of the other host", old, took[2:])
	})
	t.Run("the same plan on a machine that was cloned", func(t *testing.T) {
		r, repo, old := first(t)
		clone := another(t, repo, otherHost)
		clone.exec(`UPDATE backups_plans SET id = ?`, r.row("nightly").ID)
		took := clone.takes(3)
		repo.left("after the runs of the clone", old, took[2:])
	})
	t.Run("a plan with the name of a deleted one", func(t *testing.T) {
		r, repo, old := first(t)
		r.apply("delete", SlugInput{Slug: "nightly"})
		r.apply("create", keepLast(1, a, b))
		took := r.takes(3)
		repo.left("after the runs of the new plan", old, took[2:])
	})
	t.Run("the plan made again on a rebuilt host", func(t *testing.T) {
		_, repo, old := first(t)
		took := another(t, repo, runHost).takes(3)
		repo.left("after the runs of the rebuilt host", old, took[2:])
	})
	t.Run("a path that left the plan", func(t *testing.T) {
		r, repo, old := first(t)
		r.apply("update", keepLast(1, b))
		took := r.takes(3)
		repo.left("after runs without the path", old, took[2:])
	})
	t.Run("a path that is not there for a while", func(t *testing.T) {
		r, repo, old := first(t)
		missing(b)
		lack := r.takes(5)
		repo.left("after runs that lacked a path", old, lack[2:])
		missing("")
		whole := r.takes(1)
		repo.left("after the next whole run", old[1:], lack[2:], whole)
	})
	t.Run("a mount point that lacks its disk for a while", func(t *testing.T) {
		r, repo, old := first(t)
		oldEmpty := emptyDir
		t.Cleanup(func() { emptyDir = oldEmpty })
		emptyDir = func(p string) bool { return p == b }
		lack := r.takes(5)
		repo.left("after runs that found an empty directory", old, lack[2:])
		emptyDir = oldEmpty
		whole := r.takes(1)
		repo.left("after the run with the disk", old[1:], lack[2:], whole)
	})
	t.Run("files that cannot be read for a while", func(t *testing.T) {
		r, repo, old := first(t)
		repo.unread[b] = true
		lack := r.takes(5)
		repo.left("after runs that could not read a file", old, lack[2:])
		repo.unread[b] = false
		whole := r.takes(1)
		repo.left("after the next whole run", old[1:], lack[2:], whole)
	})
	t.Run("a volume and an instance that left the plan", func(t *testing.T) {
		r := newRunRig(t)
		r.useStopDocker()
		r.useDumps("pg1", databases.EnginePostgres).names["darkpanel-db-pg1"] = []string{"shop"}
		repo := r.useRepository()
		in := keepLast(2, a)
		in.Sources.Volumes = []VolumeSource{{Name: "pgdata", StopContainers: true}}
		in.Sources.Instances = []string{"pg1"}
		r.apply("create", in)
		took := r.takes(3) // of each run the files, the volume, the dump and the globals
		repo.left("a plan of everything", took[4:])
		r.apply("update", keepLast(1, a))
		files := r.takes(1)
		repo.left("after a run of the path alone that keeps one", took[5:8], took[9:], files)
	})
}

func TestHoldsNothing(t *testing.T) {
	empty, full := t.TempDir(), t.TempDir()
	file := filepath.Join(full, "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(full, "l")
	if err := os.Symlink(empty, link); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{empty: true, link: true, full: false, file: false, filepath.Join(full, "gone"): false} {
		if got := holdsNothing(path); got != want {
			t.Errorf("%s holds nothing: %v, want %v", path, got, want)
		}
	}
}

// What does not change the sources of a plan leaves its count as it is, and an
// undo brings an earlier one back.
func TestRetentionGoesOnCounting(t *testing.T) {
	const a, b = "/srv/accounts", "/srv/photos"
	r := newRunRig(t)
	r.useDumps("pg1", databases.EnginePostgres).names["darkpanel-db-pg1"] = nil
	repo := r.useRepository()
	r.apply("create", keepLast(2, a, b))
	took := r.takes(2)
	goesOn := func(what string) {
		t.Helper()
		took = append(took[1:], r.takes(1)...)
		repo.left(what, took)
	}
	goesOn("the plan as it was")

	r.apply("update", keepLast(2, b, a))
	goesOn("the paths in another order")
	in := keepLast(2, a, b)
	in.Excludes, in.Schedule, in.TimeoutSeconds = []string{"*.tmp"}, "weekly", 7200
	r.apply("update", in)
	goesOn("another schedule, timeout and exclude")
	evalSymlinks = func(p string) (string, error) {
		if p == b {
			return "/mnt/disk/photos", nil
		}
		return p, nil
	}
	goesOn("a path that a link leads elsewhere by now")

	in.Sources.Instances = []string{"pg1"}
	added := r.apply("update", in)
	with := r.takes(1) // the files and the instance's globals
	repo.left("an instance beside the paths", took[1:], with)
	took = []string{took[1], with[0]}
	r.undo(added.ID)
	took = append(took[1:], r.takes(1)...)
	repo.left("the undo of adding it", took, with[1:])

	in.Sources = Sources{Paths: []string{a}}
	dropped := r.apply("update", in)
	alone := r.takes(1)
	repo.left("a path less", took, with[1:], alone)
	r.undo(dropped.ID)
	took = append(took[1:], r.takes(1)...)
	repo.left("the undo of that", took, with[1:], alone)

	deleted := r.apply("delete", SlugInput{Slug: "nightly"})
	r.undo(deleted.ID)
	took = append(took[1:], r.takes(1)...)
	repo.left("the undo of its deletion", took, with[1:], alone)
}

// A snapshot that lacks files is marked as such in the repository, where every
// host that uses it can tell, and in the run's record.
func TestIncompleteSnapshotIsMarked(t *testing.T) {
	r := newRunRig(t)
	repo := r.useRepository()
	r.apply("create", keepLast(1, "/srv/accounts", "/srv/photos"))
	whole := r.takes(1)
	repo.unread["/srv/photos"] = true
	r.clock.Advance(time.Hour)
	rec := r.mustRun("nightly")
	s := rec.Snapshots[0]
	if rec.State != RunPartial || s.State != RunPartial || !s.Incomplete || s.Cause != "error: open /srv/photos/f: input/output error" {
		t.Errorf("record %+v, want a partial snapshot that is incomplete, with the reason", rec)
	}
	repo.left("after a run that could not read a file", whole, []string{s.ID})
	if got := repo.snaps[1]; !slices.Contains(got.Tags, "incomplete") || slices.Contains(repo.snaps[0].Tags, "incomplete") {
		t.Errorf("the snapshots are tagged %q and %q, want the second marked incomplete alone", repo.snaps[0].Tags, got.Tags)
	}
	allowedByRules(t, r.pipe.ran("tag"))

	// One that could not be marked is marked before the next keep rules, which
	// would count it as a whole one and forget the good copy for it.
	good := r.pipe.run
	for what, bad := range map[string]core.CmdResult{
		"repository is already locked": {ExitCode: 11, Stderr: []byte("repository is already locked")},
		"restic did not say":           {Stdout: []byte(`{"message_type":"summary","changed_snapshots":0}` + "\n")},
	} {
		lacks := rec.Snapshots[0].ID
		r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) {
			if cmd.Args[0] == "tag" {
				return bad, nil
			}
			return good(cmd)
		}
		r.clock.Advance(time.Hour)
		rec = r.mustRun("nightly")
		if s := rec.Snapshots[0]; rec.State != RunPartial || !s.Incomplete || !strings.Contains(rec.Cause, "input/output error; retention or check: ") || !strings.Contains(rec.Cause, what) {
			t.Errorf("%s: record %+v, want an incomplete snapshot and both reasons", what, rec)
		}
		repo.left("after a run that could not mark its snapshot", whole, []string{lacks, rec.Snapshots[0].ID})
		r.pipe.run = good
		r.clock.Advance(time.Hour)
		rec = r.mustRun("nightly")
		repo.left("after the run that marked it", whole, []string{rec.Snapshots[0].ID})
	}
}
