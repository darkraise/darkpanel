package backups

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform"
)

const (
	lockA = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	lockB = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
)

// lockedRepo answers the restic calls that list, read and remove the locks
// of a repository, whose lock files are its values.
type lockedRepo map[string]string

func (l lockedRepo) run(cmd core.Cmd) (core.CmdResult, error) {
	switch cmd.Args[0] {
	case "list":
		return core.CmdResult{Stdout: []byte(strings.Join(slices.Sorted(maps.Keys(l)), "\n") + "\n")}, nil
	case "cat":
		if cmd.Args[1] == "config" {
			return core.CmdResult{}, nil
		}
		if file, ok := l[cmd.Args[2]]; ok {
			return core.CmdResult{Stdout: []byte(file)}, nil
		}
		return core.CmdResult{ExitCode: 1, Stderr: []byte("the lock is gone")}, nil
	case "unlock":
		clear(l)
	case "stats":
		return core.CmdResult{Stdout: []byte(`{"total_size":1}`)}, nil
	}
	return core.CmdResult{}, nil
}

func lockFile(host string, pid int, at time.Time) string {
	return fmt.Sprintf(`{"time":%q,"exclusive":true,"hostname":%q,"username":"root","pid":%d}`, at.Format(time.RFC3339Nano), host, pid)
}

// useProcesses makes this host web-1, whose processes run the programs of
// exes, by process id; one with no name cannot be read.
func useProcesses(t *testing.T, exes map[int]string) {
	t.Helper()
	oldHost, oldExe := hostname, processExe
	hostname = func() (string, error) { return "web-1", nil }
	processExe = func(pid int) (string, error) {
		if exe, ok := exes[pid]; ok {
			if exe == "" {
				return "", fs.ErrPermission
			}
			return exe, nil
		}
		return "", fs.ErrNotExist
	}
	t.Cleanup(func() { hostname, processExe = oldHost, oldExe })
}

// TestUnlockStale: restic signals the process that a young lock of this
// host names, so unlock runs only when no other program has that id now.
func TestUnlockStale(t *testing.T) {
	young, old := agentT0.Add(-29*time.Minute), agentT0.Add(-31*time.Minute)
	for _, tt := range []struct {
		name  string
		locks lockedRepo
		want  bool
	}{
		{"no lock", lockedRepo{}, false},
		{"process gone", lockedRepo{lockA: lockFile("web-1", 100, young)}, true},
		{"a running restic", lockedRepo{lockA: lockFile("web-1", 200, young)}, true},
		{"a restic replaced on disk", lockedRepo{lockA: lockFile("web-1", 201, young)}, true},
		{"the id of another program", lockedRepo{lockA: lockFile("web-1", 300, young)}, false},
		{"the id of another program, too old to be asked", lockedRepo{lockA: lockFile("web-1", 300, old)}, true},
		{"the same id on another host", lockedRepo{lockA: lockFile("db-1", 300, young)}, true},
		{"one gone, one the id of another program", lockedRepo{lockA: lockFile("web-1", 100, young), lockB: lockFile("web-1", 300, young)}, false},
		{"a process that cannot be read", lockedRepo{lockA: lockFile("web-1", 400, young)}, false},
		{"the id of init", lockedRepo{lockA: lockFile("web-1", 1, young)}, false},
		{"no process id", lockedRepo{lockA: lockFile("web-1", 0, young)}, false},
		{"the id of a process group", lockedRepo{lockA: lockFile("web-1", -300, young)}, false},
		{"not a lock file", lockedRepo{lockA: "{"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			useProcesses(t, map[int]string{200: "/var/lib/darkpanel/tools/restic-0.20.0", 201: "/usr/bin/restic (deleted)", 300: "/usr/sbin/sshd", 400: ""})
			fake := &pipeFake{run: tt.locks.run}
			unlockStale(context.Background(), resticCtxFor(fake, "/restic", s3Target(), "s3:https://x/y", repoPassword, repoSecret), agentT0, nil)
			var ran [][]string
			for _, c := range fake.calls {
				ran = append(ran, resticArgs(c))
			}
			if got := slices.ContainsFunc(ran, func(a []string) bool { return slices.Equal(a, []string{"unlock"}) }); got != tt.want {
				t.Errorf("unlock ran: %t, want %t; calls %q", got, tt.want, ran)
			}
		})
	}
}

// TestRunUnlocksFirst: a run clears what a killed one left before its first
// snapshot, under the host lock, and goes on when it cannot.
func TestRunUnlocksFirst(t *testing.T) {
	useProcesses(t, nil)
	r := newRunRig(t)
	r.apply("create", validPlan("a"))
	repo := lockedRepo{lockA: lockFile("web-1", 100, agentT0)}
	r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) {
		if cmd.Args[0] == "unlock" && !r.held {
			t.Error("restic unlock ran without the host's backup lock")
		}
		return repo.run(cmd)
	}
	if rec, err := Run(context.Background(), r.deps, "a"); err != nil || rec.State != RunSucceeded {
		t.Fatalf("run: %+v, %v", rec, err)
	}
	var subs []string
	for _, c := range r.pipe.calls {
		subs = append(subs, c.Args[0])
	}
	unlock, backup := slices.Index(subs, "unlock"), slices.Index(subs, "backup")
	if unlock < 0 || backup < 0 || unlock > backup {
		t.Errorf("calls %q, want unlock before the first backup", subs)
	}

	r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) {
		if cmd.Args[0] == "list" {
			return core.CmdResult{}, errors.New("the locks cannot be listed")
		}
		return repo.run(cmd)
	}
	if rec, err := Run(context.Background(), r.deps, "a"); err != nil || rec.State != RunSucceeded {
		t.Errorf("a run whose locks cannot be listed: %+v, %v", rec, err)
	}
}

// TestRestoresUnlockFirst: restic restore, dump and backup all refuse a
// repository that a killed prune left locked.
func TestRestoresUnlockFirst(t *testing.T) {
	for name, restore := range map[string]func(t *testing.T) *restoreFake{
		"copy": func(t *testing.T) *restoreFake {
			r := newRestoreRig(t, time.Second)
			r.fake.locks = lockedRepo{lockA: lockFile("web-1", 100, agentT0)}
			r.copied(RestoreCopyInput{Repo: "D1", Snapshot: snapID(0)})
			return r.fake
		},
		"in place": func(t *testing.T) *restoreFake {
			r := newInplaceRig(t)
			r.fake.locks = lockedRepo{lockA: lockFile("web-1", 100, agentT0)}
			r.volumeSnapshot(pgdataPath)
			r.restored(RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "volume"})
			return r.fake
		},
	} {
		t.Run(name, func(t *testing.T) {
			useProcesses(t, nil)
			fake := restore(t)
			allowedByRules(t, fake.calls)
			at := slices.IndexFunc(fake.calls, func(c core.Cmd) bool { return c.Args[0] == "unlock" })
			first := slices.IndexFunc(fake.calls, func(c core.Cmd) bool { return c.Args[0] == "backup" || c.Args[0] == "restore" })
			if at < 0 || first < 0 || at > first || !fake.held[at] {
				t.Errorf("unlock is call %d and the first call that takes a lock is %d, want it earlier, under the host lock", at, first)
			}
		})
	}
}

// TestRunUnlocksAfterAKilledRestic: a restic that a run killed for its dump,
// or that was killed for memory, leaves its lock, and each later call that
// needs the repository to itself would wait half an hour for it.
func TestRunUnlocksAfterAKilledRestic(t *testing.T) {
	killed := &platform.StreamExit{Path: platform.ResticPath(), Code: -1}
	for name, tt := range map[string]struct {
		dumpFails bool
		backup    func(cmd core.Cmd, stdout io.Writer) error
		forgets   int
		cause     string
	}{
		"the dump failed": {dumpFails: true, forgets: 2, cause: "exited 1", backup: func(cmd core.Cmd, stdout io.Writer) error {
			// restic had stored the cut stream when it was killed.
			err := summaryOK(cmd, stdout)
			if values(cmd.Args, "--stdin-filename")[0] == "pg1/logs.pgdump" {
				err = errors.Join(err, killed)
			}
			return err
		}},
		"killed for memory": {forgets: 1, cause: "restic was killed before it ended", backup: func(cmd core.Cmd, stdout io.Writer) error {
			if values(cmd.Args, "--stdin-filename")[0] == "pg1/logs.pgdump" {
				return killed
			}
			return summaryOK(cmd, stdout)
		}},
		"its storage was away": {forgets: 1, cause: "connection lost", backup: func(cmd core.Cmd, stdout io.Writer) error {
			if values(cmd.Args, "--stdin-filename")[0] == "pg1/logs.pgdump" {
				return &platform.StreamExit{Path: platform.ResticPath(), Code: 1, Stderr: "Fatal: unable to save snapshot: connection lost"}
			}
			return summaryOK(cmd, stdout)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			useProcesses(t, nil)
			r := newRunRig(t)
			d := r.useDumps("pg1", databases.EnginePostgres)
			d.names["darkpanel-db-pg1"] = []string{"logs", "shop"}
			if tt.dumpFails {
				d.fail["logs"] = 1
			}
			r.apply("create", instancePlan("a", "pg1"))
			repo, forgets := lockedRepo{}, 0
			r.pipe.backup = func(cmd core.Cmd, stdout io.Writer) error {
				if values(cmd.Args, "--stdin-filename")[0] == "pg1/logs.pgdump" {
					repo[lockA] = lockFile("web-1", 100, agentT0)
				}
				return tt.backup(cmd, stdout)
			}
			r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) {
				if cmd.Args[0] == "forget" {
					forgets++
					if len(repo) > 0 {
						t.Errorf("restic %q met the lock of a restic that is gone", cmd.Args)
					}
				}
				return repo.run(cmd)
			}
			if rec := r.mustRun("a"); rec.State != RunPartial || forgets != tt.forgets || !strings.Contains(rec.Snapshots[0].Cause, tt.cause) {
				t.Errorf("record %+v after %d forgets, want partial after %d, for %q", rec, forgets, tt.forgets, tt.cause)
			}
		})
	}
}
