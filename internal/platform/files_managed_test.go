package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
)

// mgdFiles returns a writer for module "mgd", which declares <root>/tokens as
// a managed-dir with the default pattern and <root>/debs with the pattern
// ^[0-9]+\.deb$, and <root>/app.conf as a file.
func mgdFiles(t *testing.T) (*Files, *fakeOwnership, string) {
	t.Helper()
	root := t.TempDir()
	f, own := fpFiles(t, FilesConfig{Owned: map[string][]core.OwnedPath{"mgd": {
		{Path: filepath.Join(root, "tokens"), Kind: core.OwnedManagedDir},
		{Path: filepath.Join(root, "debs"), Kind: core.OwnedManagedDir, Pattern: `^[0-9]+\.deb$`},
		{Path: filepath.Join(root, "app.conf"), Kind: core.OwnedFile},
	}}})
	return f, own, root
}

func TestWriteManagedCreatesDir(t *testing.T) {
	f, own, root := mgdFiles(t)
	ctx := context.Background()
	dir := filepath.Join(root, "tokens")
	own.onRecord = func(e core.OwnedEntry) {
		if _, err := os.Lstat(e.Path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s exists when it is recorded (%v); it must be recorded first", e.Path, err)
		}
	}
	uid, gid := os.Geteuid(), os.Getegid()
	if err := f.WriteManaged(ctx, "mgd", dir, "abc.token", []byte("secret"), 0o600, uid, gid); err != nil {
		t.Fatalf("WriteManaged: %v", err)
	}
	own.onRecord = nil
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || info.Mode().Perm() != 0o700 || int(st.Uid) != os.Geteuid() {
		t.Errorf("directory mode %v owner %d, want a 0700 directory owned by %d", info.Mode(), st.Uid, os.Geteuid())
	}
	file := filepath.Join(dir, "abc.token")
	finfo, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	fst := finfo.Sys().(*syscall.Stat_t)
	if readFile(t, file) != "secret" || finfo.Mode().Perm() != 0o600 || int(fst.Uid) != uid || int(fst.Gid) != gid {
		t.Errorf("file mode %o owner %d:%d, want 600 and %d:%d", finfo.Mode().Perm(), fst.Uid, fst.Gid, uid, gid)
	}
	if err := f.WriteManaged(ctx, "mgd", dir, "abc.token", []byte("rotated"), 0o600, uid, gid); err != nil {
		t.Fatalf("WriteManaged (replace): %v", err)
	}
	if got := readFile(t, file); got != "rotated" {
		t.Errorf("file = %q after the second write", got)
	}
	if names := dirNames(t, dir); !reflect.DeepEqual(names, []string{"abc.token"}) {
		t.Errorf("directory holds %v, want only abc.token", names)
	}
	want := []core.OwnedEntry{{Path: dir, Module: "mgd", Kind: core.OwnedManagedDir, CreatedAt: filesNow}}
	if got, _ := own.List(ctx); !reflect.DeepEqual(got, want) {
		t.Errorf("ownership = %+v, want %+v", got, want)
	}
}

func TestManagedNames(t *testing.T) {
	cases := []struct {
		dir, name string
		ok        bool
	}{
		{"tokens", "abc.token", true},
		{"tokens", "0-a_b.c", true},
		{"tokens", ".hidden", false},
		{"tokens", "A.token", false},
		{"tokens", "a/b", false},
		{"tokens", "..", false},
		{"tokens", strings.Repeat("a", 65), false},
		{"debs", "1.deb", true},
		{"debs", "a.deb", false},
	}
	for _, c := range cases {
		t.Run(c.dir+"/"+c.name, func(t *testing.T) {
			f, _, root := mgdFiles(t)
			dir := filepath.Join(root, c.dir)
			err := f.WriteManaged(context.Background(), "mgd", dir, c.name, []byte("x"), 0o600, os.Geteuid(), os.Getegid())
			if c.ok != (err == nil) {
				t.Fatalf("WriteManaged(%s) = %v, want ok %v", c.name, err, c.ok)
			}
			if rerr := f.RemoveManaged(context.Background(), "mgd", dir, c.name); c.ok != (rerr == nil) {
				t.Errorf("RemoveManaged(%s) = %v, want ok %v", c.name, rerr, c.ok)
			}
			if !c.ok {
				if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("a refused name created %s", dir)
				}
			}
		})
	}
}

func TestRemoveManaged(t *testing.T) {
	f, own, root := mgdFiles(t)
	ctx := context.Background()
	dir := filepath.Join(root, "tokens")
	if err := f.RemoveManaged(ctx, "mgd", dir, "a.token"); err != nil {
		t.Errorf("RemoveManaged before the directory exists: %v", err)
	}
	uid, gid := os.Geteuid(), os.Getegid()
	for _, name := range []string{"a.token", "b.token"} {
		if err := f.WriteManaged(ctx, "mgd", dir, name, []byte(name), 0o600, uid, gid); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.RemoveManaged(ctx, "mgd", dir, "a.token"); err != nil {
		t.Fatalf("RemoveManaged: %v", err)
	}
	if err := f.RemoveManaged(ctx, "mgd", dir, "a.token"); err != nil {
		t.Errorf("RemoveManaged of a missing name: %v", err)
	}
	victim := filepath.Join(root, "victim")
	if err := os.WriteFile(victim, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, "c.token")); err != nil {
		t.Fatal(err)
	}
	if err := f.RemoveManaged(ctx, "mgd", dir, "c.token"); err != nil {
		t.Fatalf("RemoveManaged of a symlink: %v", err)
	}
	if got := readFile(t, victim); got != "keep\n" {
		t.Errorf("symlink target changed to %q", got)
	}
	if err := os.Mkdir(filepath.Join(dir, "d.token"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.RemoveManaged(ctx, "mgd", dir, "d.token"); err == nil {
		t.Error("RemoveManaged of a subdirectory succeeded")
	}
	if names := dirNames(t, dir); !reflect.DeepEqual(names, []string{"b.token", "d.token"}) {
		t.Errorf("directory holds %v, want b.token and d.token", names)
	}
	if got, _ := own.List(ctx); len(got) != 1 {
		t.Errorf("ownership = %+v, want the directory still recorded", got)
	}
}

// A write that is killed leaves its temporary file, with all that the file was
// to hold. It goes with the next write or removal of the file, and nothing else
// does.
func TestRegistryManagedLeftovers(t *testing.T) {
	ctx, uid, gid := context.Background(), os.Geteuid(), os.Getegid()
	others := []string{".a.token.darkpanel-0123", ".a.token.darkpanel-0123456789abcdeg", ".aa.token.darkpanel-0123456789abcdef", ".b.token.darkpanel-0123456789abcdef", "b.token"}
	for name, c := range map[string]struct {
		do    func(f *Files, dir string) error
		stays string
	}{
		"WriteManaged": {func(f *Files, dir string) error {
			return f.WriteManaged(ctx, "mgd", dir, "a.token", []byte("new"), 0o600, uid, gid)
		}, "new"},
		"RemoveManaged": {func(f *Files, dir string) error { return f.RemoveManaged(ctx, "mgd", dir, "a.token") }, ""},
		"SweepManaged":  {func(f *Files, dir string) error { return f.SweepManaged(ctx, "mgd", dir, "a.token") }, "old"},
	} {
		t.Run(name, func(t *testing.T) {
			f, _, root := mgdFiles(t)
			dir := filepath.Join(root, "tokens")
			var temp string
			write := writeTemp
			writeTemp = func(file *os.File, data []byte) error { temp = file.Name(); return write(file, data) }
			err := f.WriteManaged(ctx, "mgd", dir, "a.token", []byte("old"), 0o600, uid, gid)
			writeTemp = write
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range append([]string{temp, ".a.token.darkpanel-0123456789abcdef"}, others...) {
				if err := os.WriteFile(filepath.Join(dir, n), []byte("secret"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 { // the second time without anything left
				if err := c.do(f, dir); err != nil {
					t.Fatal(err)
				}
				want := slices.Clone(others)
				if c.stays != "" {
					want = append(want, "a.token")
				}
				slices.Sort(want)
				if got := dirNames(t, dir); !slices.Equal(got, want) {
					t.Errorf("the directory holds %q, want %q", got, want)
				}
			}
			if c.stays != "" && readFile(t, filepath.Join(dir, "a.token")) != c.stays {
				t.Errorf("the file holds %q, want %q", readFile(t, filepath.Join(dir, "a.token")), c.stays)
			}
		})
	}

	t.Run("without the file", func(t *testing.T) {
		f, own, root := mgdFiles(t)
		dir := filepath.Join(root, "tokens")
		if err := f.SweepManaged(ctx, "mgd", dir, "a.token"); err != nil {
			t.Errorf("SweepManaged before the directory exists: %v", err)
		}
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("SweepManaged made the directory (%v)", err)
		}
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		mgdRecord(t, own, dir)
		if err := os.WriteFile(filepath.Join(dir, ".a.token.darkpanel-0123456789abcdef"), []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := f.RemoveManaged(ctx, "mgd", dir, "a.token"); err != nil {
			t.Error(err)
		}
		if got := dirNames(t, dir); len(got) != 0 {
			t.Errorf("the directory holds %q, want nothing", got)
		}
	})
}

func TestManagedRefusals(t *testing.T) {
	cases := []struct {
		name  string
		dir   string // relative to the test directory
		setup func(t *testing.T, root string, own *fakeOwnership)
		want  string // in the error
	}{
		{name: "undeclared directory", dir: "other", want: "does not declare"},
		{name: "kind file", dir: "app.conf", want: "does not declare"},
		{name: "directory is a symlink", dir: "tokens", setup: func(t *testing.T, root string, own *fakeOwnership) {
			if err := os.Mkdir(filepath.Join(root, "real"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("real", filepath.Join(root, "tokens")); err != nil {
				t.Fatal(err)
			}
			mgdRecord(t, own, filepath.Join(root, "tokens"))
		}, want: "symbolic link"},
		{name: "directory not recorded", dir: "tokens", setup: func(t *testing.T, root string, _ *fakeOwnership) {
			if err := os.Mkdir(filepath.Join(root, "tokens"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, want: "is not Darkpanel's"},
		{name: "directory open to others", dir: "tokens", setup: func(t *testing.T, root string, own *fakeOwnership) {
			if err := os.Mkdir(filepath.Join(root, "tokens"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(root, "tokens"), 0o750); err != nil { //nolint:gosec // G302: the unsafe mode under test
				t.Fatal(err)
			}
			mgdRecord(t, own, filepath.Join(root, "tokens"))
		}, want: "has mode 750"},
		{name: "directory of another user", dir: "tokens", setup: func(t *testing.T, root string, own *fakeOwnership) {
			if os.Geteuid() != 0 {
				t.Skip("needs root to own a directory by another user")
			}
			if err := os.Mkdir(filepath.Join(root, "tokens"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(filepath.Join(root, "tokens"), 12345, 12345); err != nil {
				t.Fatal(err)
			}
			mgdRecord(t, own, filepath.Join(root, "tokens"))
		}, want: "owned by uid 12345"},
		{name: "parent writable by others", dir: "tokens", setup: func(t *testing.T, root string, _ *fakeOwnership) {
			if err := os.Chmod(root, 0o707); err != nil { //nolint:gosec // G302: the unsafe mode under test
				t.Fatal(err)
			}
		}, want: "writable by group or others"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, own, root := mgdFiles(t)
			if c.setup != nil {
				c.setup(t, root, own)
			}
			dir := filepath.Join(root, c.dir)
			err := f.WriteManaged(context.Background(), "mgd", dir, "a.token", []byte("x"), 0o600, os.Geteuid(), os.Getegid())
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("WriteManaged = %v, want a refusal containing %q", err, c.want)
			}
			for call, err := range map[string]error{
				"RemoveManaged": f.RemoveManaged(context.Background(), "mgd", dir, "a.token"),
				"SweepManaged":  f.SweepManaged(context.Background(), "mgd", dir, "a.token"),
			} {
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("%s = %v, want a refusal containing %q", call, err, c.want)
				}
			}
			for _, d := range []string{"real", "tokens"} {
				if _, err := os.Lstat(filepath.Join(root, d, "a.token")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("a refused write created %s/a.token", d)
				}
			}
		})
	}
}

// A caller that writes inside a transaction of its own makes the directory
// before it, because the first use records it in another.
func TestRegistryMakeManagedDir(t *testing.T) {
	f, own, root := mgdFiles(t)
	ctx := context.Background()
	dir := filepath.Join(root, "tokens")
	old := syscall.Umask(0o277)
	defer syscall.Umask(old)
	own.onRecord = func(core.OwnedEntry) {
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the directory exists when it is recorded (%v)", err)
		}
	}
	if err := f.MakeDir(ctx, "mgd", dir); err != nil {
		t.Fatal(err)
	}
	own.onRecord = func(core.OwnedEntry) { t.Error("a directory that is there was recorded again") }
	if err := f.MakeDir(ctx, "mgd", dir); err != nil {
		t.Errorf("MakeDir of a directory that is there: %v", err)
	}
	if info, err := os.Lstat(dir); err != nil || info.Mode() != os.ModeDir|0o700 {
		t.Errorf("made %v, %v; want a directory 0700", info, err)
	}
	if got, _ := own.List(ctx); len(got) != 1 || got[0].Path != dir || got[0].Kind != core.OwnedManagedDir {
		t.Errorf("ownership = %+v, want the directory", got)
	}
	if err := f.WriteManaged(ctx, "mgd", dir, "a.token", []byte("x"), 0o600, os.Geteuid(), os.Getegid()); err != nil {
		t.Errorf("WriteManaged after MakeDir: %v", err)
	}
	if err := f.MakeDir(ctx, "other", dir); err == nil {
		t.Error("MakeDir took another module's directory")
	}

	foreign := filepath.Join(root, "debs")
	own.onRecord = nil
	syscall.Umask(0o022)
	if err := os.Mkdir(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := f.MakeDir(ctx, "mgd", foreign); err == nil || !strings.Contains(err.Error(), "is not Darkpanel's") {
		t.Errorf("MakeDir of somebody else's directory = %v, want a refusal", err)
	}
}

// The agent and a task of it may find the directory missing at the same time.
func TestRegistryManagedDirMadeMeanwhile(t *testing.T) {
	for name, use := range map[string]func(f *Files, dir string) error{
		"MakeDir": func(f *Files, dir string) error { return f.MakeDir(context.Background(), "mgd", dir) },
		"WriteManaged": func(f *Files, dir string) error {
			return f.WriteManaged(context.Background(), "mgd", dir, "a.token", []byte("x"), 0o600, os.Geteuid(), os.Getegid())
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, own, root := mgdFiles(t)
			dir := filepath.Join(root, "tokens")
			own.onRecord = func(core.OwnedEntry) {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Error(err)
				}
			}
			if err := use(f, dir); err != nil {
				t.Errorf("%s = %v, want the other's directory used", name, err)
			}
		})
	}
}

// mgdRecord records dir as module mgd's managed directory.
func mgdRecord(t *testing.T, own *fakeOwnership, dir string) {
	t.Helper()
	if err := own.Record(context.Background(), core.OwnedEntry{Path: dir, Module: "mgd", Kind: core.OwnedManagedDir, CreatedAt: filesNow}); err != nil {
		t.Fatal(err)
	}
}
