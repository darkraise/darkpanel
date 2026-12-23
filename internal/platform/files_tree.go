package platform

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
)

const (
	// treeRootMode is the mode of a tree root Tree creates; trees hold host
	// data such as restored files and database instances.
	treeRootMode = 0o700
	// treeParentMode is the mode of a missing ancestor Tree creates, such as
	// /var/lib/darkpanel-data.
	treeParentMode = 0o755
	// treeReadLimit caps ReadFile.
	treeReadLimit = 64 << 20
)

// tree is the core.TreeFiles of one declared tree root.
type tree struct {
	root    string
	dir     *os.File // the root, opened once; its finalizer closes it once the tree is dropped
	scratch bool     // writes are not synced
}

var _ core.TreeFiles = (*tree)(nil)

// Scratch is t without the syncs of its writes.
func (t *tree) Scratch() core.TreeFiles { return &tree{root: t.root, dir: t.dir, scratch: true} }

// Tree opens root, which a module declares as kind tree, creating it with
// mode 0700 when it is missing and any missing ancestor with mode 0755. The
// root and its parent are opened without following a symlink, and both must
// be owned by root (the effective uid in test mode) and not writable by
// group or others.
func (f *Files) Tree(root string) (core.TreeFiles, error) {
	if !f.declaresTree(root) {
		return nil, fmt.Errorf("platform: no module declares tree %s", root)
	}
	parentDir, name := filepath.Split(root)
	pfd, err := f.ensureDir(filepath.Clean(parentDir))
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(pfd) }()
	fd, err := openBeneath(pfd, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if errors.Is(err, unix.ENOENT) {
		fd, err = makeDirAt(pfd, name, root, treeRootMode)
	} else if err != nil {
		err = fmt.Errorf("platform: open tree %s: %w", root, err)
	}
	if err != nil {
		return nil, err
	}
	if err := f.checkDirFD(fd, root); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	return &tree{root: root, dir: os.NewFile(uintptr(fd), root)}, nil
}

// declaresTree reports whether some module declares root as kind tree.
func (f *Files) declaresTree(root string) bool {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" {
		return false
	}
	for _, ops := range f.cfg.Owned {
		if slices.ContainsFunc(ops, func(op core.OwnedPath) bool { return op.Kind == core.OwnedTree && op.Path == root }) {
			return true
		}
	}
	return false
}

// ensureDir opens the directory dir as openDir does, first creating it and
// any missing ancestor with mode 0755, each inside an ancestor opened
// without following a symlink.
func (f *Files) ensureDir(dir string) (int, error) {
	fd, err := f.openDir(dir)
	if err == nil || !errors.Is(err, unix.ENOENT) || dir == "/" {
		return fd, err
	}
	pfd, err := f.ensureDir(filepath.Dir(dir))
	if err != nil {
		return -1, err
	}
	defer func() { _ = unix.Close(pfd) }()
	cfd, err := makeDirAt(pfd, filepath.Base(dir), dir, treeParentMode)
	if err != nil {
		return -1, err
	}
	_ = unix.Close(cfd)
	return f.openDir(dir)
}

// checkDirFD applies openDir's owner and mode checks to an open directory.
func (f *Files) checkDirFD(fd int, dir string) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return fmt.Errorf("platform: stat directory %s: %w", dir, err)
	}
	switch {
	case int(st.Uid) != f.parentUID:
		return fmt.Errorf("platform: directory %s is owned by uid %d, want %d", dir, st.Uid, f.parentUID)
	case st.Mode&0o022 != 0:
		return fmt.Errorf("platform: directory %s is writable by group or others", dir)
	}
	return nil
}

// makeDirAt creates the directory name in dirfd with exactly mode, opens it
// and syncs dirfd. A directory another caller created first is opened.
func makeDirAt(dirfd int, name, path string, mode uint32) (int, error) {
	return newDirAt(dirfd, name, path, mode, true)
}

// newDirAt is makeDirAt, which syncs dirfd only if durable.
func newDirAt(dirfd int, name, path string, mode uint32, durable bool) (int, error) {
	created := true
	if err := unix.Mkdirat(dirfd, name, mode); errors.Is(err, unix.EEXIST) {
		created = false
	} else if err != nil {
		return -1, fmt.Errorf("platform: create directory %s: %w", path, err)
	}
	fd, err := openBeneath(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return -1, fmt.Errorf("platform: open directory %s: %w", path, err)
	}
	if created {
		// Mkdirat applies the umask.
		if err := unix.Fchmod(fd, mode); err != nil {
			_ = unix.Close(fd)
			return -1, fmt.Errorf("platform: chmod directory %s: %w", path, err)
		}
		if durable {
			if err := fsyncDir(dirfd); err != nil {
				_ = unix.Close(fd)
				return -1, fmt.Errorf("platform: sync directory of %s: %w", path, err)
			}
		}
	}
	return fd, nil
}

// treeRel checks rel: relative, clean and without "..". "." names the root
// and is allowed only where self is.
func (t *tree) treeRel(rel string, self bool) (string, error) {
	switch {
	case rel == "." && self:
		return rel, nil
	case rel == "" || rel == "." || path.IsAbs(rel) || path.Clean(rel) != rel || rel == ".." || strings.HasPrefix(rel, "../"):
		return "", fmt.Errorf("platform: %q is not a clean path below tree %s", rel, t.root)
	}
	return rel, nil
}

// fd is the root's descriptor. Every method that uses it keeps t.dir alive
// to its end, so the finalizer cannot close the descriptor mid-call.
func (t *tree) fd() int { return int(t.dir.Fd()) } //nolint:gosec // G115: a file descriptor fits an int

func (t *tree) full(rel string) string { return path.Join(t.root, rel) }

// open opens rel below the root as openBeneath does, naming the path in the
// error; a missing path answers an error that is fs.ErrNotExist.
func (t *tree) open(rel string, flags uint64) (int, error) {
	fd, err := openBeneath(t.fd(), rel, flags, 0)
	switch {
	case errors.Is(err, unix.ELOOP):
		return -1, fmt.Errorf("platform: %s has a symbolic link in its path: %w", t.full(rel), err)
	case errors.Is(err, unix.EXDEV):
		return -1, fmt.Errorf("platform: %s is outside tree %s: %w", t.full(rel), t.root, err)
	case err != nil:
		return -1, fmt.Errorf("platform: open %s: %w", t.full(rel), err)
	}
	return fd, nil
}

// parent opens the directory of rel and returns it with rel's last name.
func (t *tree) parent(rel string) (int, string, error) {
	dir, name := path.Split(rel)
	if dir == "" {
		fd, err := unix.Dup(t.fd())
		if err != nil {
			return -1, "", fmt.Errorf("platform: open tree %s: %w", t.root, err)
		}
		return fd, name, nil
	}
	fd, err := t.open(path.Clean(dir), unix.O_RDONLY|unix.O_DIRECTORY)
	return fd, name, err
}

// MkdirAll creates rel and every missing directory above it below the root
// with mode; existing directories keep theirs.
func (t *tree) MkdirAll(rel string, mode fs.FileMode) error {
	defer runtime.KeepAlive(t.dir)
	rel, err := t.treeRel(rel, true)
	if err != nil || rel == "." {
		return err
	}
	fd, err := unix.Dup(t.fd())
	if err != nil {
		return fmt.Errorf("platform: open tree %s: %w", t.root, err)
	}
	done := ""
	for name := range strings.SplitSeq(rel, "/") {
		done = path.Join(done, name)
		next, err := openBeneath(fd, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		switch {
		case errors.Is(err, unix.ENOENT):
			next, err = newDirAt(fd, name, t.full(done), uint32(mode.Perm()), !t.scratch)
		case errors.Is(err, unix.ELOOP):
			err = fmt.Errorf("platform: %s is a symbolic link: %w", t.full(done), err)
		case err != nil:
			err = fmt.Errorf("platform: open directory %s: %w", t.full(done), err)
		}
		_ = unix.Close(fd)
		if err != nil {
			return err
		}
		fd = next
	}
	return unix.Close(fd)
}

// WriteFile replaces the regular file rel with data and mode through a
// temporary file renamed over it; its directory must exist. A symlink or
// anything but a regular file at rel is refused.
func (t *tree) WriteFile(rel string, data []byte, mode fs.FileMode) error {
	defer runtime.KeepAlive(t.dir)
	rel, err := t.treeRel(rel, false)
	if err != nil {
		return err
	}
	dfd, name, err := t.parent(rel)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(dfd) }()
	if err := checkFileAt(dfd, name, t.full(rel)); err != nil {
		return err
	}
	return putAt(dfd, name, t.full(rel), data, uint32(mode.Perm()), -1, -1, !t.scratch)
}

// ReadFile returns the content of the regular file rel, of at most 64 MiB.
func (t *tree) ReadFile(rel string) ([]byte, error) {
	defer runtime.KeepAlive(t.dir)
	rel, err := t.treeRel(rel, false)
	if err != nil {
		return nil, err
	}
	// O_NONBLOCK keeps a FIFO planted at rel from blocking the open.
	fd, err := t.open(rel, unix.O_RDONLY|unix.O_NONBLOCK)
	if err != nil {
		return nil, err
	}
	return readOpenRegular(fd, t.full(rel), treeReadLimit)
}

// Stat describes rel, "." being the root; a symlink is refused.
func (t *tree) Stat(rel string) (fs.FileInfo, error) {
	defer runtime.KeepAlive(t.dir)
	rel, err := t.treeRel(rel, true)
	if err != nil {
		return nil, err
	}
	fd, err := t.open(rel, unix.O_PATH)
	if err != nil {
		return nil, err
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return nil, fmt.Errorf("platform: stat %s: %w", t.full(rel), err)
	}
	return newStatInfo(path.Base(t.full(rel)), &st), nil
}

// ReadDir lists the directory rel, "." being the root, sorted by name. Each
// entry is described without following a symlink.
func (t *tree) ReadDir(rel string) ([]fs.DirEntry, error) {
	defer runtime.KeepAlive(t.dir)
	rel, err := t.treeRel(rel, true)
	if err != nil {
		return nil, err
	}
	fd, err := t.open(rel, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), t.full(rel))
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, fmt.Errorf("platform: read directory %s: %w", t.full(rel), err)
	}
	slices.Sort(names)
	out := make([]fs.DirEntry, 0, len(names))
	for _, name := range names {
		var st unix.Stat_t
		err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("platform: stat %s: %w", path.Join(t.full(rel), name), err)
		}
		out = append(out, fs.FileInfoToDirEntry(newStatInfo(name, &st)))
	}
	return out, nil
}

// Remove removes the file, symlink or empty directory rel; a missing rel is
// not an error.
func (t *tree) Remove(rel string) error {
	defer runtime.KeepAlive(t.dir)
	rel, err := t.treeRel(rel, false)
	if err != nil {
		return err
	}
	dfd, name, err := t.parent(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(dfd) }()
	var st unix.Stat_t
	err = unix.Fstatat(dfd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil
	case err != nil:
		return fmt.Errorf("platform: stat %s: %w", t.full(rel), err)
	}
	flags := 0
	if st.Mode&unix.S_IFMT == unix.S_IFDIR {
		flags = unix.AT_REMOVEDIR
	}
	if err := unix.Unlinkat(dfd, name, flags); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("platform: remove %s: %w", t.full(rel), err)
	}
	return syncDirFD(dfd, t.full(rel))
}

// RemoveAll removes rel and everything below it; a symlink is unlinked,
// never followed, and a missing rel is not an error.
func (t *tree) RemoveAll(rel string) error {
	defer runtime.KeepAlive(t.dir)
	rel, err := t.treeRel(rel, false)
	if err != nil {
		return err
	}
	dfd, name, err := t.parent(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(dfd) }()
	if err := removeTreeAt(dfd, name, t.full(rel)); err != nil {
		return err
	}
	return syncDirFD(dfd, t.full(rel))
}

// Rename moves the entry from to to, with everything below it; a symlink is
// moved itself. The directory of to must exist, and to must not.
func (t *tree) Rename(from, to string) error {
	defer runtime.KeepAlive(t.dir)
	from, err := t.treeRel(from, false)
	if err != nil {
		return err
	}
	if to, err = t.treeRel(to, false); err != nil {
		return err
	}
	ffd, fname, err := t.parent(from)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(ffd) }()
	tfd, tname, err := t.parent(to)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(tfd) }()
	// Not RENAME_NOREPLACE, which not every file system knows.
	var st unix.Stat_t
	switch err := unix.Fstatat(tfd, tname, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil:
		return fmt.Errorf("platform: move %s: %s: %w", t.full(from), t.full(to), fs.ErrExist)
	case !errors.Is(err, unix.ENOENT):
		return fmt.Errorf("platform: stat %s: %w", t.full(to), err)
	}
	if err := unix.Renameat(ffd, fname, tfd, tname); err != nil {
		return fmt.Errorf("platform: move %s to %s: %w", t.full(from), t.full(to), err)
	}
	return errors.Join(syncDirFD(tfd, t.full(to)), syncDirFD(ffd, t.full(from)))
}

// RemoveTree removes the directory root with everything below it, as an
// owned tree is removed: a symlink in any component of root is refused, one
// below it is unlinked and never followed, and a missing root is not an
// error.
func RemoveTree(root string) error {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" {
		return fmt.Errorf("platform: refusing to remove tree %q", root)
	}
	parentDir, name := filepath.Split(root)
	pfd, err := unix.Openat2(unix.AT_FDCWD, parentDir, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil
	case err != nil:
		return fmt.Errorf("platform: open directory of tree %s: %w", root, err)
	}
	defer func() { _ = unix.Close(pfd) }()
	var st unix.Stat_t
	err = unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW)
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil
	case err != nil:
		return fmt.Errorf("platform: stat tree %s: %w", root, err)
	case st.Mode&unix.S_IFMT != unix.S_IFDIR:
		return fmt.Errorf("platform: tree %s is not a directory", root)
	}
	if err := removeTreeAt(pfd, name, root); err != nil {
		return err
	}
	return syncDirFD(pfd, root)
}

// removeTreeAt removes name in dirfd with everything below it. A directory is
// opened with openat2(RESOLVE_NO_SYMLINKS), so a symlink put in its place
// between the checks is unlinked rather than followed.
func removeTreeAt(dirfd int, name, path string) error {
	fd, err := openBeneath(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	switch {
	case errors.Is(err, unix.ENOENT):
		return nil
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR):
		if err := unix.Unlinkat(dirfd, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return fmt.Errorf("platform: remove %s: %w", path, err)
		}
		return nil
	case err != nil:
		return fmt.Errorf("platform: open directory %s: %w", path, err)
	}
	dir := os.NewFile(uintptr(fd), path)
	names, err := dir.Readdirnames(-1)
	if err == nil {
		for _, child := range names {
			if err = removeTreeAt(fd, child, path+"/"+child); err != nil {
				break
			}
		}
	} else {
		err = fmt.Errorf("platform: read directory %s: %w", path, err)
	}
	_ = dir.Close()
	if err != nil {
		return err
	}
	if err := unix.Unlinkat(dirfd, name, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
		return fmt.Errorf("platform: remove %s: %w", path, err)
	}
	return nil
}

func syncDirFD(fd int, path string) error {
	if err := unix.Fsync(fd); err != nil {
		return fmt.Errorf("platform: sync directory of %s: %w", path, err)
	}
	return nil
}

// statInfo is the fs.FileInfo of a unix.Stat_t.
type statInfo struct {
	name string
	st   unix.Stat_t
}

func newStatInfo(name string, st *unix.Stat_t) *statInfo { return &statInfo{name: name, st: *st} }

func (s *statInfo) Name() string { return s.name }
func (s *statInfo) Size() int64  { return s.st.Size }
func (s *statInfo) ModTime() time.Time {
	return time.Unix(s.st.Mtim.Sec, s.st.Mtim.Nsec)
}
func (s *statInfo) IsDir() bool       { return s.Mode().IsDir() }
func (s *statInfo) Sys() any          { return &s.st }
func (s *statInfo) Mode() fs.FileMode { return unixFileMode(s.st.Mode) }

// unixFileMode converts st_mode to an fs.FileMode, as os.Stat does.
func unixFileMode(m uint32) fs.FileMode {
	mode := fs.FileMode(m & 0o777)
	switch m & unix.S_IFMT {
	case unix.S_IFDIR:
		mode |= fs.ModeDir
	case unix.S_IFLNK:
		mode |= fs.ModeSymlink
	case unix.S_IFIFO:
		mode |= fs.ModeNamedPipe
	case unix.S_IFSOCK:
		mode |= fs.ModeSocket
	case unix.S_IFBLK:
		mode |= fs.ModeDevice
	case unix.S_IFCHR:
		mode |= fs.ModeDevice | fs.ModeCharDevice
	}
	if m&unix.S_ISUID != 0 {
		mode |= fs.ModeSetuid
	}
	if m&unix.S_ISGID != 0 {
		mode |= fs.ModeSetgid
	}
	if m&unix.S_ISVTX != 0 {
		mode |= fs.ModeSticky
	}
	return mode
}
