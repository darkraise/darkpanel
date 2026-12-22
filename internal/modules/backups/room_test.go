package backups

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// What a restore needs is told by what the host has: its directories, links,
// holes and names. TestInplaceRoom has a host made up for sizes no test can
// write; here it is a real directory.
func TestRoomOfRealFiles(t *testing.T) {
	const block = fsBlock
	when := time.Date(2026, 12, 6, 3, 0, 0, 123456789, time.UTC)
	type host struct {
		t   *testing.T
		dir string
	}
	at := func(h host, name string) string { return filepath.Join(h.dir, name) }
	must := func(h host, err error) {
		h.t.Helper()
		if err != nil {
			h.t.Fatal(err)
		}
	}
	mkdir := func(h host, name string) { h.t.Helper(); must(h, os.Mkdir(at(h, name), 0o700)) }
	// file writes blocks of data and leaves it as old as the snapshot's.
	file := func(h host, name string, blocks int) {
		h.t.Helper()
		must(h, os.WriteFile(at(h, name), make([]byte, blocks*block), 0o600))
		must(h, os.Chtimes(at(h, name), when, when))
	}
	inode := uint64(100)
	f := func(name string, blocks int64) resticNode {
		inode++
		return resticNode{Type: "file", Path: name, Size: blocks * block, ModTime: when, Inode: inode}
	}
	d := func(name string) resticNode { return resticNode{Type: "dir", Path: name} }

	for name, tt := range map[string]struct {
		has  func(h host)
		held []resticNode // as restic lists them
		want uint64       // blocks
	}{
		"files as they were, one shorter and one gone": {
			func(h host) { file(h, "a", 3); file(h, "b", 1) },
			[]resticNode{f("a", 3), f("b", 3), f("c", 3)}, 2 + 3,
		},
		"a file of holes that is not the snapshot's": {
			func(h host) {
				file(h, "a", 1)
				must(h, os.Truncate(at(h, "a"), 64*block))
			},
			[]resticNode{f("a", 64)}, 63,
		},
		"a directory that a link leads to": {
			func(h host) {
				mkdir(h, "elsewhere")
				file(h, "elsewhere/a", 3)
				must(h, os.Symlink(at(h, "elsewhere"), at(h, "media")))
			},
			[]resticNode{d("media"), f("media/a", 3)}, 1 + 3,
		},
		"a name that is not UTF-8": {
			func(h host) { file(h, "caf\xe9", 3); file(h, "caf", 9) },
			[]resticNode{f("caf\ufffd", 3)}, 0,
		},
		"such a name of a file that grew": {
			func(h host) { file(h, "caf\xe9", 1) },
			[]resticNode{f("caf\ufffd", 3)}, 2,
		},
		"such a name that is gone": {
			func(h host) { file(h, "caf\xe9s", 3) },
			[]resticNode{f("caf\ufffd", 3)}, 3,
		},
		"a directory with such a name": {
			func(h host) {
				mkdir(h, "M\xfcller")
				file(h, "M\xfcller/a", 3)
				mkdir(h, "M\xfcller/men\xfa")
				file(h, "M\xfcller/men\xfa/a", 3)
			},
			[]resticNode{d("M\ufffdller"), f("M\ufffdller/a", 3), f("M\ufffdller/b", 5), d("M\ufffdller/men\ufffd"), f("M\ufffdller/men\ufffd/a", 3)}, 5,
		},
		"a directory with such a name that is gone": {
			func(host) {},
			[]resticNode{d("M\ufffdller"), f("M\ufffdller/a", 3), f("M\ufffdller/men\ufffd", 3)}, 1 + 3 + 3,
		},
		// Which of them the listing means cannot be told.
		"two names that read the same": {
			func(h host) {
				file(h, "caf\xe8", 1)
				file(h, "caf\xe9", 9)
				mkdir(h, "M\xf6ller")
				mkdir(h, "M\xfcller")
			},
			[]resticNode{f("a", 1), f("caf\ufffd", 9), f("caf\ufffd", 9), d("M\ufffdller"), f("M\ufffdller/a", 3), f("z", 1)}, 1 + 1,
		},
		"a name that has U+FFFD on the host too": {
			func(h host) { file(h, "caf\ufffd", 3) },
			[]resticNode{f("caf\ufffd", 3)}, 0,
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := host{t: t, dir: t.TempDir()}
			tt.has(h)
			r := newRoom()
			for _, n := range tt.held {
				if err := r.add(at(h, n.Path), n); err != nil {
					t.Fatal(err)
				}
			}
			var need uint64
			for _, on := range r.disks {
				need += on.need
			}
			if need != tt.want*block {
				t.Errorf("the restore needs %d bytes, want %d blocks of %d", need, tt.want, block)
			}
		})
	}
}

// The listing has U+FFFD for each byte of a name that is not UTF-8, so several
// names of the host may be the one it means. Room is asked for none of them,
// but restic hangs at a FIFO by any.
func TestRoomLooksAtEveryNameThatReadsTheSame(t *testing.T) {
	file := func(name string) resticNode { return resticNode{Type: "file", Path: name, Size: 1} }
	dir := func(name string) resticNode { return resticNode{Type: "dir", Path: name} }
	for name, tt := range map[string]struct {
		files, fifos []string
		held         []resticNode
		blocked      string // "" for none
	}{
		"one name":                               {nil, []string{"caf\xe9"}, []resticNode{file("caf\ufffd")}, "caf\xe9"},
		"two names":                              {[]string{"caf\xe8"}, []string{"caf\xe9"}, []resticNode{file("caf\ufffd")}, "caf\xe9"},
		"two names in the snapshot too":          {[]string{"caf\xe8"}, []string{"caf\xe9"}, []resticNode{file("caf\ufffd"), file("caf\ufffd")}, "caf\xe9"},
		"a directory and a file in the snapshot": {[]string{"caf\xe8"}, []string{"caf\xe9"}, []resticNode{dir("caf\ufffd"), file("caf\ufffd")}, "caf\xe9"},
		"two names, itself":                      {[]string{"caf\xe8"}, []string{"caf\ufffd"}, []resticNode{file("caf\ufffd")}, "caf\ufffd"},
		"two directories": {[]string{"M\xf6ller/a", "M\xfcller/b"}, []string{"M\xfcller/a"},
			[]resticNode{dir("M\ufffdller"), file("M\ufffdller/a"), file("M\ufffdller/b")}, "M\xfcller/a"},
		"for a directory": {[]string{"caf\xe8"}, []string{"caf\xe9"}, []resticNode{dir("caf\ufffd")}, ""},
		"another name":    {[]string{"caf\xe8", "caf\xe9"}, []string{"cafe\xe9"}, []resticNode{file("caf\ufffd")}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			host := t.TempDir()
			for i, p := range append(tt.files, tt.fifos...) {
				p = filepath.Join(host, p)
				err := os.MkdirAll(filepath.Dir(p), 0o700)
				if err == nil && i < len(tt.files) {
					err = os.WriteFile(p, nil, 0o600)
				} else if err == nil {
					err = syscall.Mkfifo(p, 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			r := newRoom()
			for _, n := range tt.held {
				if err := r.add(filepath.Join(host, n.Path), n); err != nil {
					t.Fatal(err)
				}
			}
			err := r.check(func(string) (uint64, error) { return 1 << 30, nil })
			if tt.blocked == "" {
				if err != nil {
					t.Errorf("refused: %v", err)
				}
				return
			}
			if err == nil || strings.Count(err.Error(), strconv.Quote(filepath.Join(host, tt.blocked))) != 1 {
				t.Errorf("%v, want a refusal that names %q once", err, tt.blocked)
			}
		})
	}
}
