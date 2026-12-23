package facts

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// localKinds are the file systems whose files are looked at. One of another
// kind, such as a network drive or one that a program serves, may never
// answer.
var localKinds = []string{"ext2", "ext3", "ext4", "xfs", "btrfs", "zfs", "f2fs", "bcachefs", "overlay", "tmpfs", "squashfs"}

// kernelKinds are file systems of the kernel's own, which a folder for chroot
// has as well. They always answer, and hold no program.
var kernelKinds = []string{"proc", "sysfs", "devtmpfs", "devpts", "hugetlbfs"}

// mount is a line of /proc/self/mountinfo.
type mount struct {
	id     int
	point  string // where it is mounted
	kind   string // the type of its file system
	nosuid bool   // no file on it runs as its owner
}

func (m mount) local() bool { return slices.Contains(localKinds, m.kind) }

// mounts are the host's mounts by the mount that each lies on; those that
// lie on none of the table are under noMount.
type mounts map[int][]mount

const noMount = -1

// parseMounts reads /proc/self/mountinfo (proc(5)). It passes over the lines
// of an unknown form; unknown is the number of the first, 0 without one.
func parseMounts(mountinfo []byte) (table mounts, unknown int) {
	type line struct {
		mount
		parent int
	}
	var lines []line
	known := map[int]bool{}
	number := 0
	for text := range strings.Lines(string(mountinfo)) {
		number++
		m, parent, ok := parseMount(strings.TrimSuffix(text, "\n"))
		if !ok {
			unknown = cmp.Or(unknown, number)
			continue
		}
		known[m.id] = true
		lines = append(lines, line{m, parent})
	}
	table = mounts{}
	for _, l := range lines {
		if !known[l.parent] || l.parent == l.id {
			l.parent = noMount
		}
		table[l.parent] = append(table[l.parent], l.mount)
	}
	return table, unknown
}

// parseMount reads a line of the table and the id of the mount that its mount
// lies on. One blank stands between two fields, and the source, which a mount
// need not have, may be empty. The kernel escapes a blank, a tab, a line end
// and a backslash in a name, and no other white space.
func parseMount(line string) (m mount, parent int, ok bool) {
	about, system, _ := strings.Cut(line, " - ")
	f, s := strings.Split(about, " "), strings.Split(system, " ")
	if len(f) < 6 || len(s) < 3 {
		return mount{}, 0, false
	}
	id, err := strconv.Atoi(f[0])
	parent, perr := strconv.Atoi(f[1])
	m = mount{id: id, point: unescape(f[4]), kind: s[0], nosuid: slices.Contains(strings.Split(f[5], ","), "nosuid")}
	return m, parent, err == nil && perr == nil && id >= 0
}

// unescape decodes the \ooo that the kernel writes for a space, a tab, a line
// end and a backslash.
func unescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// below reports whether name is dir or lies in it.
func below(dir, name string) bool {
	return name == dir || strings.HasPrefix(name, strings.TrimSuffix(dir, "/")+"/")
}

// of returns the mount that name lies on. Like the kernel it goes from mount
// to mount, each time into the first one on the way: the table also holds
// mounts that a later one hides.
func (t mounts) of(name string) mount {
	var at mount
	parent := noMount
	for range t { // a table in a circle must not hold it
		i := -1
		for j, m := range t[parent] {
			if below(m.point, name) && (i < 0 || len(m.point) < len(t[parent][i].point)) {
				i = j
			}
		}
		if i < 0 {
			break
		}
		at = t[parent][i]
		parent = at.id
	}
	return at
}

// points lists the names that something is mounted on by their folder.
func (t mounts) points() map[string][]string {
	out := map[string][]string{}
	for _, on := range t {
		for _, m := range on {
			dir, name := path.Split(m.point)
			dir = path.Clean(dir)
			out[dir] = append(out[dir], name)
		}
	}
	return out
}

// inode is what the facts use of a file's inode.
type inode struct {
	mode     uint32 // of stat(2), the type among it
	uid, gid int
}

func (n inode) is(kind uint32) bool { return n.mode&unix.S_IFMT == kind }
func (n inode) isFile() bool        { return n.is(unix.S_IFREG) }
func (n inode) isDir() bool         { return n.is(unix.S_IFDIR) }
func (n inode) isLink() bool        { return n.is(unix.S_IFLNK) }

// disk is the host's files as one part reads them. It leaves alone what lies
// on a file system that may not answer.
type disk struct {
	d       *deps
	mounts  mounts
	unknown []string          // says which line of the mount table nobody could read
	inodes  map[string]inode  // what was looked at
	away    map[string]string // the mounts left alone: where they are and their kind
}

var (
	errAway  = errors.New("may not answer")
	errLinks = errors.New("too many links")
	// errNull is a link that stands for nothing, such as a masked unit.
	errNull = errors.New("it leads to /dev/null")
)

// maxLinks is how many links the kernel follows in a path.
const maxLinks = 40

func (d *deps) disk() (*disk, error) {
	table, err := d.mountinfo()
	if err != nil {
		return nil, fmt.Errorf("read the mount table: %w", err)
	}
	t, line := parseMounts(table)
	if len(t) == 0 {
		return nil, errors.New("the mount table has an unknown form")
	}
	k := &disk{d: d, mounts: t, inodes: map[string]inode{}, away: map[string]string{}}
	if line > 0 {
		k.unknown = []string{fmt.Sprintf("line %d of the mount table has an unknown form", line)}
	}
	return k, nil
}

// look returns the inode of name, whose folder has no link on its way.
func (k *disk) look(name string) (inode, error) {
	if n, ok := k.inodes[name]; ok {
		return n, nil
	}
	if m := k.mounts.of(name); !m.local() {
		k.away[m.point] = m.kind
		return inode{}, fmt.Errorf("%s (%s) %w", m.point, m.kind, errAway)
	}
	n, err := k.d.lstat(name)
	if err != nil {
		return inode{}, err
	}
	k.inodes[name] = n
	return n, nil
}

// follow goes to name from the root, through links, and returns where it
// ends. It calls visit for each folder that it comes through and for the end.
func (k *disk) follow(name string, visit func(name string, n inode)) (string, inode, error) {
	at, links := "/", 0
	n, err := k.look(at)
	if err != nil {
		return "", inode{}, err
	}
	visit(at, n)
	for rest := strings.Split(name, "/"); len(rest) > 0; {
		step := rest[0]
		rest = rest[1:]
		if step == "" || step == "." {
			continue
		}
		next := path.Join(at, step)
		if n, err = k.look(next); err != nil {
			return "", inode{}, err
		}
		if n.isLink() {
			if links++; links > maxLinks {
				return "", inode{}, fmt.Errorf("%s: %w", name, errLinks)
			}
			to, err := k.d.readlink(next)
			if err != nil {
				return "", inode{}, err
			}
			if to == "/dev/null" {
				return "", inode{}, fmt.Errorf("%s: %w", name, errNull)
			}
			if path.IsAbs(to) {
				at = "/"
				visit(at, k.inodes[at])
			}
			rest = append(strings.Split(to, "/"), rest...)
			continue
		}
		at = next
		visit(at, n)
	}
	return at, k.inodes[at], nil
}

func nobody(string, inode) {}

// read returns the content of the file at name, links followed.
func (k *disk) read(name string, limit int64) ([]byte, error) {
	at, _, err := k.follow(name, nobody)
	if err != nil {
		return nil, err
	}
	return k.d.read(at, limit)
}

// list returns the names in the folder at name, links followed, and where
// that leads.
func (k *disk) list(name string) (string, []string, error) {
	at, _, err := k.follow(name, nobody)
	if err != nil {
		return "", nil, err
	}
	names, err := k.d.list(at)
	return at, names, err
}

func (k *disk) isFile(name string) bool {
	_, n, err := k.follow(name, nobody)
	return err == nil && n.isFile()
}

// isLink reports whether the last name of name is a link.
func (k *disk) isLink(name string) bool {
	dir, _, err := k.follow(path.Dir(name), nobody)
	if err != nil {
		return false
	}
	n, err := k.look(path.Join(dir, path.Base(name)))
	return err == nil && n.isLink()
}

// miss adds to got why a file could not be read. One that does not exist or
// that stands for nothing is none, and with tells of those left alone.
func (g *reading) miss(err error) {
	if err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNull) || errors.Is(err, errAway) {
		return
	}
	if why := reason(err); !slices.Contains(g.missed, why) {
		g.missed = append(g.missed, why)
	}
}

// with is got with what k left alone.
func (k *disk) with(got reading) reading {
	got.missed = append(got.missed, k.missed()...)
	return got
}

// missed says what was left alone, and what of the mount table is unknown.
func (k *disk) missed() []string {
	if len(k.away) == 0 {
		return k.unknown
	}
	const most = 5
	var names []string
	for _, point := range slices.Sorted(maps.Keys(k.away)) {
		names = append(names, fmt.Sprintf("%s (%s)", point, k.away[point]))
	}
	more := ""
	if len(names) > most {
		more = fmt.Sprintf(" and %d more", len(names)-most)
		names = names[:most]
	}
	return append(slices.Clone(k.unknown), "files below "+strings.Join(names, ", ")+more+", which may not answer")
}
