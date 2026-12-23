package facts

import (
	"errors"
	"io/fs"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

// The kernel lists /sys and /run before the root on a host that booted with an
// initial file system, and lists a mount that another one hides as well.
const bootedMounts = `24 30 0:22 / /sys rw,nosuid,nodev,noexec,relatime shared:7 - sysfs sysfs rw
28 30 0:25 / /run rw,nosuid,nodev,noexec,relatime shared:5 - tmpfs tmpfs rw,size=401M
30 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
31 30 8:2 / /home rw,relatime shared:2 - xfs /dev/sda2 rw
32 31 0:50 / /home/anna/My\040files rw,nosuid,nodev,relatime shared:3 - fuse.sshfs anna@nas:/ rw
33 30 0:51 / /srv rw,relatime shared:4 - autofs systemd-1 rw
34 33 0:52 / /srv rw,relatime shared:6 - nfs4 nas:/srv rw
40 30 8:3 / /opt/app/data rw,relatime - ext4 /dev/sda3 rw
41 30 0:60 / /opt/app rw,relatime - cifs //nas/app rw
50 30 0:70 / /tmp rw,nosuid,nodev - tmpfs tmpfs rw
51 50 8:4 / /tmp rw,relatime - btrfs /dev/sda4 rw
60 31 0:80 / /home/eve/drive rw,nosuid,nodev,relatime - fuse.x  rw,user_id=1000
` + "61 31 0:81 / /home/eve/My\u00a0files rw,nosuid,nodev,relatime - fuse.sshfs eve@nas:/ rw\n" +
	"62 31 0:82 / /home/eve/a\vb rw,nosuid,nodev,relatime - fuse.sshfs eve@nas:/ rw\n"

func TestMountOf(t *testing.T) {
	table, unknown := parseMounts([]byte(bootedMounts))
	if unknown != 0 {
		t.Errorf("line %d of the table is unknown", unknown)
	}
	for _, c := range []struct {
		path, point, kind string
		nosuid            bool
	}{
		{"/", "/", "ext4", false},
		{"/etc/passwd", "/", "ext4", false},
		{"/run/systemd/container", "/run", "tmpfs", true},
		{"/runner", "/", "ext4", false},
		{"/home", "/home", "xfs", false},
		{"/home/anna/.ssh", "/home", "xfs", false},
		{"/home/anna/My files/x", "/home/anna/My files", "fuse.sshfs", true},
		{"/srv", "/srv", "nfs4", false},
		{"/srv/www", "/srv", "nfs4", false},
		{"/opt/app/data/x", "/opt/app", "cifs", false}, // the older mount below it is hidden
		{"/tmp/x", "/tmp", "btrfs", false},
		{"/home/eve/drive/x", "/home/eve/drive", "fuse.x", true},                     // it has no source
		{"/home/eve/My\u00a0files/x", "/home/eve/My\u00a0files", "fuse.sshfs", true}, // the kernel escapes neither of these
		{"/home/eve/a\vb/x", "/home/eve/a\vb", "fuse.sshfs", true},
	} {
		if m := table.of(c.path); m.point != c.point || m.kind != c.kind || m.nosuid != c.nosuid {
			t.Errorf("%s lies on %+v, want %s (%s), nosuid: %t", c.path, m, c.point, c.kind, c.nosuid)
		}
	}
	if m := (mounts{}).of("/etc"); m.kind != "" {
		t.Errorf("a path on no mount lies on %+v", m)
	}
	for _, bad := range []string{"30 1 8:1 / / rw - ext4\n", "30 1 8:1 / / rw,relatime shared:1 ext4 /dev/sda1 rw\n", "x 1 8:1 / / rw - ext4 /dev/sda1 rw\n", "\n"} {
		table, unknown := parseMounts([]byte(rootMount + bad + procMount + bad))
		if unknown != 2 || table.of("/proc/x").kind != "proc" || table.of("/etc").kind != "ext4" {
			t.Errorf("%q: the first unknown line is %d, want 2 and the others read", bad, unknown)
		}
	}
}

func TestPoints(t *testing.T) {
	table, _ := parseMounts([]byte(bootedMounts))
	points := table.points()
	for dir, want := range map[string][]string{"/home/anna": {"My files"}, "/opt": {"app"}, "/opt/app": {"data"}, "/etc": nil} {
		if !slices.Equal(points[dir], want) {
			t.Errorf("mounted in %s: %q, want %q", dir, points[dir], want)
		}
	}
	for _, name := range []string{"sys", "run", "home", "srv", "tmp"} {
		if !slices.Contains(points["/"], name) {
			t.Errorf("mounted in /: %q, want %s among them", points["/"], name)
		}
	}
}

func FuzzMounts(f *testing.F) {
	f.Add([]byte(bootedMounts), "/srv/www")
	f.Add([]byte("5 6 0:1 / / rw - ext4 a rw\n6 5 0:1 / /a rw - ext4 a rw\n5 9 0:1 / /a/b rw - ext4 a rw\n"), "/a/b/c")
	f.Add([]byte(`1 1 0:1 / /\040\134 rw - ext4 a rw`), "/ \\")
	f.Add([]byte("30 1 8:1 / / rw - ext4 a rw\n31 30 0:31 / /home/eve/m rw,nosuid - fuse.x  rw,user_id=1000\n"), "/home/eve/m/x")
	f.Add([]byte("30 1 8:1 / / rw - ext4 a rw\nx\n31 30 0:31 / /home/eve/My\u00a0files rw,nosuid - fuse.sshfs nas:/ rw\n"), "/home/eve/My\u00a0files")
	f.Fuzz(func(t *testing.T, table []byte, path string) {
		m, _ := parseMounts(table)
		if at := m.of(path); at.point != "" && !below(at.point, path) {
			t.Errorf("%q does not lie on %q", path, at.point)
		}
	})
}

func TestFollow(t *testing.T) {
	h := newHost(t)
	h.root("/usr/bin/tool", "")
	h.link("/bin", "usr/bin")
	h.link("/usr/local/bin/tool", "../../../bin/tool")
	h.link("/opt/current", "/opt/v2/")
	h.root("/opt/v2/run", "")
	h.link("/etc/loop", "loop")
	h.link("/etc/gone", "/opt/v3/run")
	h.link("/etc/top", "/")
	for _, c := range []struct {
		path, end string
		way       []string
		err       error
	}{
		{path: "/usr/bin/tool", end: "/usr/bin/tool", way: []string{"/", "/usr", "/usr/bin", "/usr/bin/tool"}},
		{path: "/usr/local/bin/tool", end: "/usr/bin/tool", way: []string{"/", "/usr", "/usr/local", "/usr/local/bin", "/usr/bin", "/usr/bin/tool"}},
		{path: "/opt/current/run", end: "/opt/v2/run", way: []string{"/", "/opt", "/opt/v2", "/opt/v2/run"}},
		{path: "/etc/top", end: "/", way: []string{"/", "/etc"}},
		{path: "/opt/../usr/./bin", end: "/usr/bin", way: []string{"/", "/opt", "/usr", "/usr/bin"}},
		{path: "/etc/gone", way: []string{"/", "/etc", "/opt"}, err: fs.ErrNotExist},
		{path: "/etc/loop", err: errLinks},
	} {
		k, err := h.deps().disk()
		if err != nil {
			t.Fatal(err)
		}
		var way []string
		end, n, err := k.follow(c.path, func(p string, _ inode) {
			if !slices.Contains(way, p) {
				way = append(way, p)
			}
		})
		if !errors.Is(err, c.err) || end != c.end {
			t.Errorf("%s ends at %q, %v, want %q, %v", c.path, end, err, c.end, c.err)
		}
		if c.way != nil && !slices.Equal(way, c.way) {
			t.Errorf("%s leads through %q, want %q", c.path, way, c.way)
		}
		if err == nil && n != h.nodes[end].inode {
			t.Errorf("%s has the inode %+v, want that of %s", c.path, n, end)
		}
	}
}

// Nothing on a file system that may not answer is touched, wherever a link
// leads, and the disk remembers what it left alone.
func TestDiskLeavesForeignMountsAlone(t *testing.T) {
	h := newHost(t)
	h.mounts = bootedMounts
	h.root("/etc/os-release", "")
	h.link("/etc/tool", "/srv/tool")
	h.dir("/opt", 0, 0, 0o755)
	h.dir("/home/anna", 1000, 1000, 0o755)
	k, err := h.deps().disk()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.read("/etc/os-release", 100); err != nil || len(k.missed()) != 0 {
		t.Errorf("a local file: %v, missed %q", err, k.missed())
	}
	for _, p := range []string{"/etc/tool", "/srv", "/opt/app/data/x", "/opt/app", "/home/anna/My files/x"} {
		if _, err := k.read(p, 100); !errors.Is(err, errAway) {
			t.Errorf("%s: %v, want it left alone", p, err)
		}
		if _, _, err := k.list(p); !errors.Is(err, errAway) {
			t.Errorf("%s: %v, want it left alone", p, err)
		}
	}
	for _, p := range h.touched {
		if below("/srv", p) || below("/opt/app", p) || below("/home/anna/My files", p) {
			t.Errorf("%s was touched", p)
		}
	}
	want := []string{"files below /home/anna/My files (fuse.sshfs), /opt/app (cifs), /srv (nfs4), which may not answer"}
	if got := k.missed(); !slices.Equal(got, want) {
		t.Errorf("missed %q, want %q", got, want)
	}
}

// The gap names a few of many.
func TestMissedIsShort(t *testing.T) {
	k := &disk{away: map[string]string{}}
	for c := 'a'; c <= 'z'; c++ {
		k.away["/mnt/"+string(c)] = "nfs4"
	}
	want := "files below /mnt/a (nfs4), /mnt/b (nfs4), /mnt/c (nfs4), /mnt/d (nfs4), /mnt/e (nfs4) and 21 more, which may not answer"
	if got := k.missed(); !slices.Equal(got, []string{want}) {
		t.Errorf("missed %q, want %q", got, want)
	}
	k.unknown = []string{"line 3"}
	if got := k.missed(); !slices.Equal(got, []string{"line 3", want}) {
		t.Errorf("missed %q, want the line of the table too", got)
	}
}

func TestInodeKinds(t *testing.T) {
	for _, c := range []struct {
		mode            uint32
		file, dir, link bool
	}{{unix.S_IFREG | 0o644, true, false, false}, {unix.S_IFDIR | 0o755, false, true, false}, {unix.S_IFLNK | 0o777, false, false, true}, {unix.S_IFCHR | 0o666, false, false, false}} {
		n := inode{mode: c.mode}
		if n.isFile() != c.file || n.isDir() != c.dir || n.isLink() != c.link {
			t.Errorf("%o: file %t, folder %t, link %t", c.mode, n.isFile(), n.isDir(), n.isLink())
		}
	}
}
