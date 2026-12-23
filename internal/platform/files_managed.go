package platform

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

// managedDirMode is the mode of a managed directory: its files may be
// secrets (tunnel tokens), so only root reads them.
const managedDirMode = 0o700

// managedDefaultName is a managed directory's file-name pattern when the
// declaration sets none.
var managedDefaultName = lazyregexp.New(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// WriteManaged writes the regular file name directly inside dir, which module
// declares as kind managed-dir, with data, mode's permission bits and the
// owner uid:gid. The directory is recorded, then created root-owned with mode
// 0700, on the first write; an existing directory the ownership store does not
// record as module's is refused. SweepManaged's leftovers go first.
func (f *Files) WriteManaged(ctx context.Context, module, dir, name string, data []byte, mode fs.FileMode, uid, gid int) error {
	op, err := f.declaredKind(module, dir, core.OwnedManagedDir)
	if err != nil {
		return err
	}
	if err := managedName(op, name); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	defer f.lock(dir)()
	fd, err := f.openManaged(ctx, module, dir, true)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	if err := sweepTemps(fd, dir, name); err != nil {
		return err
	}
	return writeFileAt(fd, name, filepath.Join(dir, name), data, mode, uid, gid)
}

// RemoveManaged removes the file name from dir, which module declares as kind
// managed-dir, and SweepManaged's leftovers. A missing directory or name is not
// an error, a symlink is unlinked without being followed, and a subdirectory or
// a directory the ownership store does not record as module's is refused.
func (f *Files) RemoveManaged(ctx context.Context, module, dir, name string) error {
	return f.clearManaged(ctx, module, dir, name, false)
}

// SweepManaged removes the leftovers of name from dir, which module declares as
// kind managed-dir: the temporary files of writes that were killed. The file
// name itself stays. A write that is still going on would lose its own, so two
// processes must not use one name at the same time: their callers' locks see to
// that.
func (f *Files) SweepManaged(ctx context.Context, module, dir, name string) error {
	return f.clearManaged(ctx, module, dir, name, true)
}

func (f *Files) clearManaged(ctx context.Context, module, dir, name string, keep bool) error {
	op, err := f.declaredKind(module, dir, core.OwnedManagedDir)
	if err != nil {
		return err
	}
	if err := managedName(op, name); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	defer f.lock(dir)()
	fd, err := f.openManaged(ctx, module, dir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	if err := sweepTemps(fd, dir, name); err != nil {
		return err
	}
	if !keep {
		path := filepath.Join(dir, name)
		var st unix.Stat_t
		err = unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
		switch {
		case errors.Is(err, unix.ENOENT):
		case err != nil:
			return fmt.Errorf("platform: stat %s: %w", path, err)
		case st.Mode&unix.S_IFMT == unix.S_IFDIR:
			return fmt.Errorf("platform: %s is a directory", path)
		}
		if err := unix.Unlinkat(fd, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("platform: remove %s: %w", path, err)
		}
	}
	if err := unix.Fsync(fd); err != nil {
		return fmt.Errorf("platform: sync directory %s: %w", dir, err)
	}
	return nil
}

// sweepTemps removes each temporary file of name from the directory dirfd.
func sweepTemps(dirfd int, dir, name string) error {
	names, err := purgeListing(dirfd, dir)
	if err != nil {
		return err
	}
	return unlinkAll(dirfd, dir, slices.DeleteFunc(names, func(n string) bool {
		id, ok := strings.CutPrefix(n, tempPrefix(name))
		_, err := hex.DecodeString(id)
		return !ok || err != nil || len(id) != 16
	}))
}

// managedName refuses a name that is not one flat entry matching the
// declaration's Pattern, or the default pattern without one.
func managedName(op core.OwnedPath, name string) error {
	var pattern interface{ MatchString(string) bool } = managedDefaultName
	if op.Pattern != "" {
		var err error
		if pattern, err = regexp.Compile(op.Pattern); err != nil {
			return fmt.Errorf("platform: managed directory %s: pattern: %w", op.Path, err)
		}
	}
	if name == "." || name == ".." || filepath.Base(name) != name || !pattern.MatchString(name) {
		return fmt.Errorf("platform: %q is not a valid file name in %s", name, op.Path)
	}
	return nil
}

// recordedDir is how a directory Darkpanel makes and records is kept: its
// kind in the ownership store, the mode it is made with, and the permission
// bits it must not have.
type recordedDir struct {
	kind string
	mode uint32
	deny uint32
}

var (
	managedDir = recordedDir{kind: core.OwnedManagedDir, mode: managedDirMode, deny: 0o077}
	// patternDir is a dir with a Pattern: only its owner opens it, as
	// systemd reads its files for another user. A recorded directory an
	// older agent made 0755 is tightened on the next write; one others may
	// write is refused.
	patternDir = recordedDir{kind: core.OwnedDir, mode: 0o700, deny: 0o022}
)

// openManaged opens dir, through its parent opened as openDir opens one, and
// checks that it is module's recorded directory, owned like that parent with
// no group or other access. With create, a missing dir is recorded, then made
// with mode 0700; without, a missing dir fails with an error wrapping
// fs.ErrNotExist.
func (f *Files) openManaged(ctx context.Context, module, dir string, create bool) (int, error) {
	return f.openRecorded(ctx, module, dir, managedDir, create)
}

// openRecorded is openManaged for a directory kept as rd.
func (f *Files) openRecorded(ctx context.Context, module, dir string, rd recordedDir, create bool) (int, error) {
	parentDir, name := filepath.Split(dir)
	pfd, err := f.openDir(parentDir)
	if err != nil {
		return -1, err
	}
	defer func() { _ = unix.Close(pfd) }()
	fd, err := openBeneath(pfd, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	switch {
	case errors.Is(err, unix.ENOENT) && create:
		if fd, err = f.createRecorded(ctx, module, dir, pfd, name, rd); err != nil {
			return -1, err
		}
	case err != nil:
		return -1, fmt.Errorf("platform: open directory %s: %w", dir, err)
	default:
		owned, err := f.cfg.Ownership.Owns(ctx, module, dir)
		if err == nil && !owned {
			err = fmt.Errorf("platform: directory %s exists and is not Darkpanel's", dir)
		}
		if err != nil {
			_ = unix.Close(fd)
			return -1, err
		}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("platform: stat directory %s: %w", dir, err)
	}
	switch {
	case int(st.Uid) != f.parentUID:
		_ = unix.Close(fd)
		return -1, fmt.Errorf("platform: directory %s is owned by uid %d, want %d", dir, st.Uid, f.parentUID)
	case st.Mode&rd.deny != 0:
		_ = unix.Close(fd)
		return -1, fmt.Errorf("platform: directory %s has mode %o, want %o", dir, st.Mode&0o7777, rd.mode)
	}
	return fd, nil
}

// createRecorded records dir as module's, makes it in pfd as name and opens it.
// One that a task of the agent made in between is opened instead.
func (f *Files) createRecorded(ctx context.Context, module, dir string, pfd int, name string, rd recordedDir) (int, error) {
	// Recorded before the directory exists, so a crash after the mkdir still
	// leaves it for uninstall to find.
	entry := core.OwnedEntry{Path: dir, Module: module, Kind: rd.kind, CreatedAt: f.cfg.Clock.Now().UTC()}
	if err := f.cfg.Ownership.Record(ctx, entry); err != nil {
		return -1, err
	}
	if err := unix.Mkdirat(pfd, name, rd.mode); err != nil && !errors.Is(err, unix.EEXIST) {
		return -1, fmt.Errorf("platform: create directory %s: %w", dir, err)
	}
	if err := unix.Fsync(pfd); err != nil {
		return -1, fmt.Errorf("platform: sync directory of %s: %w", dir, err)
	}
	fd, err := openBeneath(pfd, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return -1, fmt.Errorf("platform: open directory %s: %w", dir, err)
	}
	// Mkdirat applies the umask; the mode must not depend on it.
	if err := unix.Fchmod(fd, rd.mode); err != nil {
		_ = unix.Close(fd)
		return -1, fmt.Errorf("platform: chmod directory %s: %w", dir, err)
	}
	return fd, nil
}
