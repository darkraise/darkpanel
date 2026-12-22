package backups

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// fsBlock is the block size of nearly every file system. A file or directory
// takes whole blocks, so many small ones need far more room than their bytes.
const fsBlock = 4096

// room adds up what a restore in place needs on each file system of the host.
// It follows restic 0.20.0, which
//   - writes over a file that is there, but allots it its whole size first, so
//     that its holes need room too;
//   - makes a changed file that has other names on the host anew;
//   - writes a file of the snapshot once, by its first name, and links its
//     other names to that one, whatever the host has there;
//   - puts a directory where the host has something else, also a link to one,
//     and then writes all that is below it anew;
//   - lists a directory right before what is in it.
type room struct {
	disks map[uint64]*disk // by device number
	seen  map[listedFile]bool
	// names are, by directory of the host and by how the listing gives them,
	// its names that are not UTF-8.
	names map[string]map[string][]string
	// made is the directory being listed that the host lacks, if any, and on
	// the file system that the node being added comes to.
	made string
	on   *disk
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
		at, ok := r.onHost(p)
		if !ok {
			return nil
		}
		var err error
		if info, err = lstatPath(at); err == nil && info.IsDir() && n.Type == "dir" {
			return nil
		}
		if r.on, err = r.disk(filepath.Dir(at)); err != nil {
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

// onHost is the path that the host has for p of the listing. That is JSON and
// has U+FFFD for each byte that is not UTF-8, so a name with one is looked for
// in its directory. It is false when several names there read the same: no
// restore is refused for what cannot be told.
func (r *room) onHost(p string) (string, bool) {
	if !strings.ContainsRune(p, utf8.RuneError) {
		return p, true
	}
	name := filepath.Base(p)
	dir, ok := r.onHost(filepath.Dir(p))
	if !ok || !strings.ContainsRune(name, utf8.RuneError) {
		return filepath.Join(dir, name), ok
	}
	if r.names[dir] == nil {
		r.names[dir] = map[string][]string{}
		entries, _ := os.ReadDir(dir) // a directory that is not there has none
		for _, e := range entries {
			if as := string([]rune(e.Name())); strings.ContainsRune(as, utf8.RuneError) {
				r.names[dir][as] = append(r.names[dir][as], e.Name())
			}
		}
	}
	switch same := r.names[dir][name]; len(same) {
	case 0:
	case 1:
		name = same[0]
	default:
		return "", false
	}
	return filepath.Join(dir, name), true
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

// check refuses, with backups.no_space, a restore that needs more room on a
// file system than free says it has.
func (r *room) check(free func(dir string) (uint64, error)) error {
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
