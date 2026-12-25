package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// staleLockAge is the age from which restic takes a lock for stale without
// asking after its process: a running restic renews its lock.
const staleLockAge = 30 * time.Minute

// Seams for tests.
var (
	hostname   = os.Hostname
	processExe = func(pid int) (string, error) { return os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe") }
)

// resticLock is one lock of a repository, as restic cat lock prints it.
type resticLock struct {
	Time     time.Time `json:"time"`
	Hostname string    `json:"hostname"`
	PID      int       `json:"pid"`
}

// unlockStale removes the locks that killed restic processes left in the
// repository. Any lock holds up forget, prune and check, and one that a
// prune or check left makes backups and restores fail too. The caller holds
// the host's backup lock. A failure is only logged: the restic call that
// meets the lock reports it.
//
// To see whether a lock younger than staleLockAge is still held, restic
// unlock sends SIGHUP to the process the lock names, which ends most
// programs. When that id belongs to another program by now, after a reboot
// for instance, no unlock runs, and a later run removes the lock by its age.
func unlockStale(ctx context.Context, rc resticCtx, now time.Time, secrets []string) {
	if err := func() error {
		locks, err := listLocks(ctx, rc)
		if err != nil || len(locks) == 0 {
			return err
		}
		host, err := hostname()
		if err != nil {
			return err
		}
		for _, l := range locks {
			if l.Hostname != host || now.Sub(l.Time) > staleLockAge {
				continue
			}
			// A signal to an id below 1 goes to a whole process group.
			if l.PID <= 1 {
				return fmt.Errorf("the lock of %s names process %d, which no restic is", l.Time.UTC().Format(time.RFC3339), l.PID)
			}
			switch exe, err := processExe(l.PID); {
			case errors.Is(err, fs.ErrNotExist):
			case err != nil:
				return fmt.Errorf("read the program of process %d: %w", l.PID, err)
			case !strings.HasPrefix(filepath.Base(exe), "restic"):
				return fmt.Errorf("the lock of %s names process %d, which is %s now", l.Time.UTC().Format(time.RFC3339), l.PID, exe)
			}
		}
		_, err = resticRun(ctx, rc, "unlock")
		return err
	}(); err != nil {
		_, cause := failure(err, secrets)
		slog.Warn("backups: remove the repository's stale locks", "cause", cause)
	}
}

// unlockFailed is unlockStale when a snapshot of the run failed: restic may
// have been killed for its dump or for memory, or have lost the storage before
// it could remove its lock.
func (r *runner) unlockFailed(ctx context.Context) {
	if slices.ContainsFunc(r.snaps, func(s SnapshotRun) bool { return s.State == RunFailed }) {
		unlockStale(ctx, r.rc, r.d.Clock.Now(), r.secrets())
	}
}

func listLocks(ctx context.Context, rc resticCtx) ([]resticLock, error) {
	ids, err := resticRun(ctx, rc, "list", "locks")
	if err != nil {
		return nil, err
	}
	var out []resticLock
	for id := range strings.FieldsSeq(string(ids)) {
		if !snapshotIDPattern.MatchString(id) {
			return nil, errors.New("backups: restic's list of locks is not understood")
		}
		file, err := resticRun(ctx, rc, "cat", "lock", id, "--no-lock")
		if err != nil {
			return nil, err
		}
		var l resticLock
		if err := json.Unmarshal(file, &l); err != nil || l.Time.IsZero() {
			return nil, errors.New("backups: restic's lock " + shortID(id) + " is not understood")
		}
		out = append(out, l)
	}
	return out, nil
}
