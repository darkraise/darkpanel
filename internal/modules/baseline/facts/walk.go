package facts

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
)

const (
	// searchTime is how long the search for files may take, and searchRest what
	// is left then to find their packages.
	searchTime = 30 * time.Second
	searchRest = 5 * time.Second
	// maxEntries is how many files and folders the search looks at.
	maxEntries = 1_000_000
	// restAfter entries the search rests, because a disk has other work.
	restAfter = 2000
	restTime  = 10 * time.Millisecond
	// maxDepth bounds the folders that the search holds open.
	maxDepth = 200
	// namesAtOnce is how many bytes of names it reads of a folder at a time.
	namesAtOnce = 32 << 10
)

// folder is where to look for files that run as root whoever starts them.
type folder struct {
	path   string
	levels int // how deep; 0 is to the bottom
}

// holds reports whether the search of f comes to what is in dir, a folder
// below it.
func (f folder) holds(dir string) bool {
	return dir != f.path && below(f.path, dir) && (f.levels == 0 || strings.Count(dir[len(f.path):], "/") < f.levels)
}

// Searched says where the search looks, for the report of a host on which it
// found nothing wrong.
const Searched = "/usr, /etc, /opt, /srv, /tmp, /var/tmp and /dev/shm, and three levels of /home and /root"

// searchFolders are the folders whose files anybody can start; those that
// only root can fill come first.
func searchFolders() []folder {
	return []folder{{path: "/usr"}, {path: "/etc"}, {path: "/opt"}, {path: "/srv"}, {path: "/root", levels: 3},
		{path: "/tmp"}, {path: "/var/tmp"}, {path: "/dev/shm"}, {path: "/home", levels: 3}}
}

// searched is what a search found.
type searched struct {
	files      []string
	unfinished []string // the folders whose search did not end
}

func (d *deps) readSetuid(ctx context.Context, _ core.Env, _ Input) (reading, error) {
	k, err := d.disk()
	if err != nil {
		return reading{}, err
	}
	got := reading{}
	var folders []folder
	for _, f := range searchFolders() {
		// No file on a mount with nosuid runs as its owner.
		if k.mounts.of(f.path).nosuid {
			continue
		}
		at, _, err := k.follow(f.path, nobody)
		got.miss(err)
		if err != nil || k.mounts.of(at).nosuid || slices.ContainsFunc(folders, func(o folder) bool { return o.path == at }) {
			continue
		}
		folders = append(folders, folder{path: at, levels: f.levels})
	}
	until := time.Now().Add(searchTime)
	if end, ok := ctx.Deadline(); ok && end.Add(-searchRest).Before(until) {
		until = end.Add(-searchRest)
	}
	short, cancel := context.WithDeadline(ctx, until)
	defer cancel()
	k.passOver(folders)
	found := d.search(short, &walker{left: maxEntries, mounted: k.mounts.points()}, folders)
	if len(found.files) > MaxSetuid {
		found.files, got.cut = found.files[:MaxSetuid], true
	}
	owners := map[string]string{}
	if len(found.files) > 0 {
		if _, _, err := k.follow(dpkgInfo, nobody); err != nil {
			return reading{}, err
		}
		if owners, err = d.packages(found.files); err != nil {
			return reading{}, err
		}
	}
	out := &Setuid{Files: []SetuidFile{}, Unfinished: append([]string{}, found.unfinished...)}
	for _, file := range found.files {
		out.Files = append(out.Files, SetuidFile{Path: file, Package: owners[file]})
	}
	got.set = func(f *Facts) { f.Setuid = out }
	return k.with(got), nil
}

// passOver notes the mounts below folders that the search does not enter
// because they may not answer. Other disks below them are not searched either:
// each folder stands for the file system that it lies on.
func (k *disk) passOver(folders []folder) {
	for _, on := range k.mounts {
		for _, m := range on {
			hidden := k.mounts.of(m.point).id != m.id
			if hidden || m.nosuid || m.local() || slices.Contains(kernelKinds, m.kind) {
				continue
			}
			if slices.ContainsFunc(folders, func(f folder) bool { return f.holds(m.point) }) {
				k.away[m.point] = m.kind
			}
		}
	}
}

// walker searches folders for files that run as their owner whoever starts
// them. It opens folders only, and follows no link.
type walker struct {
	owner   int
	left    int                 // how many entries it may still look at
	mounted map[string][]string // the names in a folder that something is mounted on
	bounded bool                // nobody asked for what lies below the last level
	names   [namesAtOnce]byte
	out     searched
}

// errEnough ends a search at one of its limits.
var errEnough = errors.New("the search has reached its limit")

func (w *walker) search(ctx context.Context, folders []folder) searched {
	for i, f := range folders {
		var st unix.Stat_t
		if err := unix.Lstat(f.path, &st); err != nil {
			continue
		}
		levels := f.levels
		if w.bounded = levels > 0; !w.bounded {
			levels = maxDepth
		}
		whole, err := w.walk(ctx, unix.AT_FDCWD, f.path, f.path, st.Dev, levels)
		if err != nil {
			for _, rest := range folders[i:] {
				w.out.unfinished = append(w.out.unfinished, rest.path)
			}
			break
		}
		if !whole {
			w.out.unfinished = append(w.out.unfinished, f.path)
		}
	}
	return w.out
}

// walk searches the folder name of the open folder dir, down to levels, on
// the device dev alone. It reports whether it could read all of it; its error
// is errEnough.
func (w *walker) walk(ctx context.Context, dir int, name, path string, dev uint64, levels int) (whole bool, err error) {
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Openat(dir, name, flags|unix.O_NOATIME, 0)
	if errors.Is(err, unix.EPERM) { // who is neither root nor its owner cannot leave its time alone
		fd, err = unix.Openat(dir, name, flags, 0)
	}
	if err != nil {
		// It has gone, or something else has its name now.
		return errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP), nil
	}
	defer func() { _ = unix.Close(fd) }()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Dev != dev {
		return err == nil, nil
	}
	if levels == 0 {
		return w.bounded, nil
	}
	mounted := w.mounted[path]
	whole = true
	for {
		n, err := unix.ReadDirent(fd, w.names[:])
		if err != nil || n <= 0 {
			return whole && err == nil, nil
		}
		_, _, names := unix.ParseDirent(w.names[:n], -1, nil)
		var folders []string
		for _, name := range names {
			if err := w.count(ctx); err != nil {
				return false, err
			}
			if slices.Contains(mounted, name) || unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil {
				continue
			}
			switch st.Mode & unix.S_IFMT {
			case unix.S_IFDIR:
				folders = append(folders, name)
			case unix.S_IFREG:
				if st.Mode&unix.S_ISUID != 0 && int(st.Uid) == w.owner {
					w.out.files = append(w.out.files, filepath.Join(path, name))
				}
			}
		}
		// The folders of one lot of names come before the next lot, so that a
		// folder with a million of them takes no more memory than any other.
		for _, name := range folders {
			all, err := w.walk(ctx, fd, name, filepath.Join(path, name), dev, levels-1)
			if err != nil {
				return false, err
			}
			whole = whole && all
		}
	}
}

// count counts an entry, and rests after many.
func (w *walker) count(ctx context.Context) error {
	if w.left == 0 || ctx.Err() != nil {
		return errEnough
	}
	if w.left--; w.left%restAfter == 0 {
		time.Sleep(restTime)
	}
	return nil
}

// dpkgInfo is where dpkg keeps the lists of the files of its packages.
const dpkgInfo = "/var/lib/dpkg/info"

// packagesOf finds the packages of files in dpkg's lists, which are in dir. A
// package may list a file of /usr/bin as one of /bin, from the time when the
// two were not one.
func packagesOf(dir string, files []string) (map[string]string, error) {
	lists, err := filepath.Glob(filepath.Join(dir, "*.list"))
	if err != nil {
		return nil, err
	}
	if len(lists) == 0 {
		return nil, fmt.Errorf("%s holds no lists of packages", dir)
	}
	asked := map[string]string{}
	for _, file := range files {
		asked[file] = file
		if short, ok := strings.CutPrefix(file, "/usr/"); ok {
			asked["/"+short] = file
		}
	}
	out := map[string]string{}
	buffer := make([]byte, 0, 64<<10)
	read := func(list string) error {
		f, err := os.Open(list) //nolint:gosec // G304: a file of dpkg's folder
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		name, _, _ := strings.Cut(strings.TrimSuffix(filepath.Base(list), ".list"), ":")
		lines := bufio.NewScanner(f)
		lines.Buffer(buffer, cap(buffer))
		for lines.Scan() {
			if file, ok := asked[string(lines.Bytes())]; ok {
				out[file] = name
			}
		}
		return lines.Err()
	}
	for _, list := range lists {
		if err := read(list); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read the files of a package: %w", err)
		}
	}
	return out, nil
}
