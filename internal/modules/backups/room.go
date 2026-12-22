package backups

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// fsBlock is the block size of nearly every file system. A file or directory
// takes whole blocks, so many small ones need far more room than their bytes.
const fsBlock = 4096

// maxBlocked is how many paths a refusal names.
const maxBlocked = 5

// notOpened are the types of what restic cannot open in the place of a file.
const notOpened = fs.ModeNamedPipe | fs.ModeSocket | fs.ModeDevice

// room adds up what a restore in place needs on each file system of the host.
// It follows restic 0.20.0, which
//   - writes over a file that is there, but allots it its whole size first, so
//     that its holes need room too;
//   - makes a changed file that has other names on the host anew;
//   - writes a file of the snapshot once, by its first name, and links its
//     other names to that one, whatever the host has there;
//   - puts a directory where the host has something else, also a link to one,
//     and then writes all that is below it anew;
//   - opens what is in the place of a file before it looks what that is, where
//     a FIFO blocks it for good, also against SIGTERM, a socket is an error and
//     a device does what its driver does;
//   - lists a directory right before what is in it.
type room struct {
	disks map[uint64]*disk // by device number
	seen  map[listedFile]bool
	// names are, by directory of the host and by how the listing gives their
	// names, the paths of those in it whose names are not UTF-8.
	names map[string]map[string][]string
	// made is the directory being listed that the host lacks, if any, and on
	// the file system that the node being added comes to.
	made string
	on   *disk
	// blocked are the host's paths, quoted and at most maxBlocked, where
	// restic would write a file and comes upon what it cannot open.
	blocked []string
}

// disk is a file system that a restore writes to.
type disk struct {
	dir  string // a directory on it
	need uint64
}

// listedFile tells whether two names are of one file: restic's listing has the
// file once for each and tells neither their number nor the device.
type listedFile struct {
	on         *disk
	inode      uint64
	size, time int64
}

func newRoom() *room {
	return &room{disks: map[uint64]*disk{}, seen: map[listedFile]bool{}, names: map[string]map[string][]string{}}
}

// add counts node n of the listing, which the restore puts at p.
func (r *room) add(p string, n resticNode) error {
	var info fs.FileInfo // what the host has at p, nil for nothing
	below := r.made != "" && strings.HasPrefix(p, r.made+"/")
	if !below {
		r.made = ""
		paths := r.onHost(p)
		var err error
		for _, at := range paths {
			info, err = lstatPath(at)
			if err != nil || n.Type != "file" || info.Mode()&notOpened == 0 {
				continue
			}
			// Several files of the snapshot can read the same too.
			if at = strconv.Quote(at); len(r.blocked) < maxBlocked && !slices.Contains(r.blocked, at) {
				r.blocked = append(r.blocked, at)
			}
		}
		switch {
		case len(paths) > 1:
			// Which of them it is cannot be told, and no restore is refused for
			// room that it may not need.
			return nil
		case err == nil && info.IsDir() && n.Type == "dir":
			return nil
		}
		if r.on, err = r.disk(filepath.Dir(paths[0])); err != nil {
			return err
		}
	}
	switch {
	case n.Type == "dir":
		if !below {
			r.made = p
		}
		r.on.need += fsBlock
	case n.Type == "file" && n.Size > 0:
		r.on.need += r.grows(info, n)
	}
	return nil
}

// grows is the room that file n of the listing takes beyond that of info, what
// the host has in its place.
func (r *room) grows(info fs.FileInfo, n resticNode) uint64 {
	if n.Inode != 0 {
		f := listedFile{on: r.on, inode: n.Inode, size: n.Size, time: n.ModTime.UnixNano()}
		if r.seen[f] {
			return 0
		}
		r.seen[f] = true
	}
	need := (uint64(n.Size) + fsBlock - 1) / fsBlock * fsBlock //nolint:gosec // G115: only a file with a size is counted
	if info == nil || !info.Mode().IsRegular() {
		return need
	}
	st := fileStat(info)
	switch {
	case info.Size() == n.Size && info.ModTime().Equal(n.ModTime):
		return 0
	case st.Nlink > 1:
		return need
	}
	return need - min(need, uint64(st.Blocks)*512) //nolint:gosec // G115: a file has no negative number of blocks
}

// onHost are the paths that the host may have for p of the listing, at least
// one. The listing is JSON and has U+FFFD for each byte that is not UTF-8, so
// a name with one is looked for in its directory, where several names may read
// the same.
func (r *room) onHost(p string) []string {
	if !strings.ContainsRune(p, utf8.RuneError) {
		return []string{p}
	}
	name := filepath.Base(p)
	var paths []string
	for _, dir := range r.onHost(filepath.Dir(p)) {
		if !strings.ContainsRune(name, utf8.RuneError) {
			paths = append(paths, filepath.Join(dir, name))
			continue
		}
		if r.names[dir] == nil {
			r.names[dir] = map[string][]string{}
			entries, _ := os.ReadDir(dir) // a directory that is not there has none
			for _, e := range entries {
				if as := string([]rune(e.Name())); strings.ContainsRune(as, utf8.RuneError) {
					r.names[dir][as] = append(r.names[dir][as], filepath.Join(dir, e.Name()))
				}
			}
		}
		same := r.names[dir][name]
		if len(same) == 0 {
			same = []string{filepath.Join(dir, name)}
		}
		paths = append(paths, same...)
	}
	return paths
}

// disk is the file system that what is made in dir comes to: that of dir or,
// while the host has no such directory, of the nearest one above it.
func (r *room) disk(dir string) (*disk, error) {
	for {
		info, err := lstatPath(dir)
		switch {
		case err == nil && info.IsDir():
			dev := fileStat(info).Dev
			if r.disks[dev] == nil {
				r.disks[dev] = &disk{dir: dir}
			}
			return r.disks[dev], nil
		case dir == "/":
			return nil, fmt.Errorf("backups: look at /: %w", err)
		}
		dir = filepath.Dir(dir)
	}
}

// check refuses a restore that would come upon something restic cannot open
// and, with backups.no_space, one that needs more room on a file system than
// free says it has.
func (r *room) check(free func(dir string) (uint64, error)) error {
	if len(r.blocked) > 0 {
		return errcode.New(errcode.Unavailable, "restic cannot write a file over a FIFO, a socket or a device, and this host has one at "+
			strings.Join(r.blocked, ", ")+", so nothing was restored; remove it, then restore again")
	}
	for _, dev := range slices.Sorted(maps.Keys(r.disks)) {
		d := r.disks[dev]
		if d.need == 0 {
			continue
		}
		has, err := free(d.dir)
		if err != nil {
			return err
		}
		if d.need > has {
			return errcode.New(errcode.BackupsNoSpace, fmt.Sprintf(
				"the restore needs %d MiB on the file system of %s, which has %d MiB free, so nothing was restored",
				(d.need+1<<20-1)>>20, d.dir, has>>20))
		}
	}
	return nil
}

func fileStat(info fs.FileInfo) *syscall.Stat_t { return info.Sys().(*syscall.Stat_t) }
