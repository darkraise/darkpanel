package platform

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
)

// treeFiles returns a writer for module "trees", which declares
// <dir>/data/restores as a tree, and that root; <dir>/data does not exist yet.
func treeFiles(t *testing.T) (*Files, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "data", "restores")
	f, _ := fpFiles(t, FilesConfig{Owned: map[string][]core.OwnedPath{"trees": {
		{Path: root, Kind: core.OwnedTree, Keep: true},
	}}})
	return f, root
}

func openTree(t *testing.T, f *Files, root string) core.TreeFiles {
	t.Helper()
	tr, err := f.Tree(root)
	if err != nil {
		t.Fatalf("Tree(%s): %v", root, err)
	}
	return tr
}

func perm(t *testing.T, path string) fs.FileMode {
	t.Helper()
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode()
}

func TestTreeNestedWrites(t *testing.T) {
	f, root := treeFiles(t)
	tr := openTree(t, f, root)
	if got := perm(t, root); got != fs.ModeDir|0o700 {
		t.Errorf("root mode %v, want a 0700 directory", got)
	}
	if got := perm(t, filepath.Dir(root)); got != fs.ModeDir|0o755 {
		t.Errorf("created ancestor mode %v, want a 0755 directory", got)
	}
	if err := tr.MkdirAll("a/b", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	for _, dir := range []string{"a", "a/b"} {
		if got := perm(t, filepath.Join(root, dir)); got != fs.ModeDir|0o755 {
			t.Errorf("%s mode %v, want a 0755 directory", dir, got)
		}
	}
	if err := tr.MkdirAll("a/b", 0o700); err != nil {
		t.Fatalf("MkdirAll again: %v", err)
	}
	if got := perm(t, filepath.Join(root, "a", "b")); got != fs.ModeDir|0o755 {
		t.Errorf("an existing directory's mode changed to %v", got)
	}
	if err := tr.WriteFile("a/b/c", []byte("first"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	c := filepath.Join(root, "a", "b", "c")
	if got := perm(t, c); got != 0o600 || readFile(t, c) != "first" {
		t.Errorf("a/b/c mode %v content %q, want 0600 and %q", got, readFile(t, c), "first")
	}
	if err := tr.WriteFile("a/b/c", []byte("second"), 0o640); err != nil {
		t.Fatalf("WriteFile over the file: %v", err)
	}
	if got := perm(t, c); got != 0o640 || readFile(t, c) != "second" {
		t.Errorf("rewritten a/b/c mode %v content %q, want 0640 and %q", got, readFile(t, c), "second")
	}

	// A write that fails part-way leaves the old file and no temporary file.
	fail := errors.New("disk gone")
	write := writeTemp
	writeTemp = func(f *os.File, data []byte) error {
		_, _ = f.Write(data[:len(data)/2])
		return fail
	}
	errOver := tr.WriteFile("a/b/c", []byte("a long third version"), 0o600)
	errNew := tr.WriteFile("a/b/d", []byte("a new file"), 0o600)
	writeTemp = write
	if !errors.Is(errOver, fail) || !errors.Is(errNew, fail) {
		t.Fatalf("WriteFile with a failing write = %v, %v; want %v", errOver, errNew, fail)
	}
	if got := dirNames(t, filepath.Join(root, "a", "b")); !slices.Equal(got, []string{"c"}) {
		t.Errorf("after the failed writes a/b holds %q, want only c", got)
	}
	if readFile(t, c) != "second" {
		t.Errorf("a failed write changed a/b/c to %q", readFile(t, c))
	}

	if data, err := tr.ReadFile("a/b/c"); err != nil || string(data) != "second" {
		t.Errorf("ReadFile = %q, %v", data, err)
	}
	if st, err := tr.Stat("a/b/c"); err != nil || st.Name() != "c" || st.Size() != 6 || st.Mode() != 0o640 {
		t.Errorf("Stat = %v, %v; want c of 6 bytes, mode 0640", st, err)
	}
	if st, err := tr.Stat("."); err != nil || !st.IsDir() {
		t.Errorf("Stat(.) = %v, %v; want the root directory", st, err)
	}
	if _, err := tr.Stat("a/missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Stat of a missing path = %v, want fs.ErrNotExist", err)
	}
	if err := tr.WriteFile("a/e", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	entries, err := tr.ReadDir("a")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name()+map[bool]string{true: "/", false: ""}[e.IsDir()])
	}
	if want := []string{"b/", "e"}; !slices.Equal(names, want) {
		t.Errorf("ReadDir(a) = %q, want %q", names, want)
	}
	if err := tr.Remove("a/b"); err == nil {
		t.Error("Remove of a non-empty directory succeeded")
	}
	if err := tr.Remove("a/e"); err != nil {
		t.Errorf("Remove: %v", err)
	}
	if err := tr.Remove("a/e"); err != nil {
		t.Errorf("Remove of a missing file: %v", err)
	}
	if err := tr.RemoveAll("a"); err != nil {
		t.Fatalf("RemoveAll: %v", err)
	}
	if got := dirNames(t, root); len(got) != 0 {
		t.Errorf("after RemoveAll the root holds %q", got)
	}
	if err := tr.RemoveAll("a"); err != nil {
		t.Errorf("RemoveAll of a missing directory: %v", err)
	}

	if _, err := f.Tree(filepath.Join(filepath.Dir(root), "other")); err == nil || !strings.Contains(err.Error(), "no module declares tree") {
		t.Errorf("Tree of an undeclared root = %v", err)
	}
	if err := os.Chmod(root, 0o777); err != nil { //nolint:gosec // G302: the test makes the root unsafe on purpose
		t.Fatal(err)
	}
	if _, err := f.Tree(root); err == nil || !strings.Contains(err.Error(), "writable by group or others") {
		t.Errorf("Tree of a world-writable root = %v, want a refusal", err)
	}
}

// Syncing a file takes a disk many milliseconds, which nobody needs for
// thousands of files that are removed again.
func TestScratchTreeSyncsNothing(t *testing.T) {
	syncs := 0
	file, dir := fsyncFile, fsyncDir
	t.Cleanup(func() { fsyncFile, fsyncDir = file, dir })
	fsyncFile = func(f *os.File) error { syncs++; return file(f) }
	fsyncDir = func(fd int) error { syncs++; return dir(fd) }

	f, root := treeFiles(t)
	tree := openTree(t, f, root)
	for _, c := range []struct {
		name  string
		tree  core.TreeFiles
		syncs bool
	}{{"kept", tree, true}, {"scratch", tree.Scratch(), false}} {
		syncs = 0
		if err := c.tree.MkdirAll(c.name+"/a/b", 0o755); err != nil {
			t.Fatal(err)
		}
		for _, text := range []string{"first", "second"} {
			if err := c.tree.WriteFile(c.name+"/a/b/file", []byte(text), 0o640); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, c.name, "a", "b", "file")
			b, err := os.ReadFile(path) //nolint:gosec // G304: the test's own tree
			info, _ := os.Lstat(path)
			if err != nil || string(b) != text || info.Mode().Perm() != 0o640 {
				t.Errorf("%s: the file holds %q (%v), want %q of mode 640", c.name, b, err, text)
			}
		}
		if (syncs > 0) != c.syncs {
			t.Errorf("%s: %d syncs, want some: %t", c.name, syncs, c.syncs)
		}
		if left, _ := filepath.Glob(filepath.Join(root, c.name, "a", "b", ".*")); len(left) > 0 {
			t.Errorf("%s: left %v", c.name, left)
		}
		if err := os.Symlink("/etc", filepath.Join(root, c.name, "link")); err != nil {
			t.Fatal(err)
		}
		if c.tree.WriteFile(c.name+"/link/x", nil, 0o600) == nil || c.tree.WriteFile(c.name+"/link", nil, 0o600) == nil || c.tree.MkdirAll(c.name+"/link/x", 0o755) == nil {
			t.Errorf("%s: a write through or over a symlink passed", c.name)
		}
	}
}

func TestTreeRename(t *testing.T) {
	f, root := treeFiles(t)
	tr := openTree(t, f, root)
	for _, dir := range []string{"a/data/sub", "b"} {
		if err := tr.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir()
	for _, err := range []error{
		tr.WriteFile("a/file", []byte("first"), 0o640), tr.WriteFile("a/data/sub/rows", []byte("rows"), 0o600), tr.WriteFile("b/taken", []byte("second"), 0o600),
		os.Symlink(outside, filepath.Join(root, "a", "link")), os.Symlink(outside, filepath.Join(root, "c")),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	for from, to := range map[string]string{"a/file": "b/file", "a/data": "b/data", "a/link": "b/link"} {
		if err := tr.Rename(from, to); err != nil {
			t.Errorf("Rename(%s, %s): %v", from, to, err)
		}
	}
	if got := dirNames(t, filepath.Join(root, "a")); len(got) != 0 {
		t.Errorf("a still holds %q", got)
	}
	if got := readFile(t, filepath.Join(root, "b", "data", "sub", "rows")) + perm(t, filepath.Join(root, "b", "file")).String(); got != "rows-rw-r-----" {
		t.Errorf("moved %q, want the directory with what is below it and the file with its mode", got)
	}
	if to, err := os.Readlink(filepath.Join(root, "b", "link")); err != nil || to != outside {
		t.Errorf("the link leads to %q (%v), want it moved itself", to, err)
	}

	for name, c := range map[string][2]string{
		"over a file": {"b/file", "b/taken"}, "over a directory": {"b/file", "b/data"}, "out through a link": {"b/file", "c/file"},
		"in through a link": {"c/file", "b/x"}, "into nothing": {"b/file", "gone/file"}, "of nothing": {"b/gone", "b/x"},
		"above the root": {"b/file", "../file"}, "of the root": {".", "b/x"},
	} {
		if err := tr.Rename(c[0], c[1]); err == nil {
			t.Errorf("a rename %s succeeded", name)
		}
	}
	if err := tr.Rename("b/gone", "b/x"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Rename of a missing path = %v, want fs.ErrNotExist", err)
	}
	if err := tr.Rename("b/file", "b/taken"); !errors.Is(err, fs.ErrExist) || readFile(t, filepath.Join(root, "b", "taken")) != "second" {
		t.Errorf("Rename over a file = %v, want fs.ErrExist and the file as it was", err)
	}
}

func TestTreeRefusesSymlinks(t *testing.T) {
	f, root := treeFiles(t)
	tr := openTree(t, f, root)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "c"), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "a")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "c"), filepath.Join(root, "l")); err != nil {
		t.Fatal(err)
	}
	checks := []struct {
		name string
		call func() error
	}{
		{"WriteFile through a/", func() error { return tr.WriteFile("a/c", []byte("x"), 0o600) }},
		{"WriteFile at the link l", func() error { return tr.WriteFile("l", []byte("x"), 0o600) }},
		{"ReadFile through a/", func() error { _, err := tr.ReadFile("a/c"); return err }},
		{"ReadFile of the link l", func() error { _, err := tr.ReadFile("l"); return err }},
		{"MkdirAll through a/", func() error { return tr.MkdirAll("a/d", 0o755) }},
		{"MkdirAll of the link a", func() error { return tr.MkdirAll("a", 0o755) }},
		{"Stat through a/", func() error { _, err := tr.Stat("a/c"); return err }},
		{"ReadDir of the link a", func() error { _, err := tr.ReadDir("a"); return err }},
		{"Remove through a/", func() error { return tr.Remove("a/c") }},
		{"RemoveAll through a/", func() error { return tr.RemoveAll("a/c") }},
	}
	for _, c := range checks {
		if err := c.call(); err == nil {
			t.Errorf("%s succeeded", c.name)
		}
	}
	for _, rel := range []string{"..", "../x", "a/../../x", "/etc/passwd", "", ".", "a/./c", "a//c"} {
		if err := tr.WriteFile(rel, []byte("x"), 0o600); err == nil || !strings.Contains(err.Error(), "is not a clean path below tree") {
			t.Errorf("WriteFile(%q) = %v, want a refusal", rel, err)
		}
		if _, err := tr.ReadFile(rel); err == nil {
			t.Errorf("ReadFile(%q) succeeded", rel)
		}
		if err := tr.RemoveAll(rel); err == nil {
			t.Errorf("RemoveAll(%q) succeeded", rel)
		}
	}
	if err := tr.MkdirAll("../escape", 0o755); err == nil {
		t.Error("MkdirAll(../escape) succeeded")
	}
	if got := dirNames(t, outside); !slices.Equal(got, []string{"c"}) || readFile(t, filepath.Join(outside, "c")) != "outside" {
		t.Errorf("outside the root: %q holding %q, want only c unchanged", got, readFile(t, filepath.Join(outside, "c")))
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(root), "escape")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a directory was created beside the root: %v", err)
	}

	// Removing a link removes the link alone.
	if err := tr.Remove("l"); err != nil {
		t.Errorf("Remove(l): %v", err)
	}
	if err := tr.RemoveAll("a"); err != nil {
		t.Errorf("RemoveAll(a): %v", err)
	}
	if got := dirNames(t, root); len(got) != 0 {
		t.Errorf("the root holds %q after removing both links", got)
	}
	if got := dirNames(t, outside); !slices.Equal(got, []string{"c"}) {
		t.Errorf("removing the links changed their target directory: %q", got)
	}

	// A symlinked root, or a symlinked ancestor of it, is refused.
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, root); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Tree(root); err == nil {
		t.Error("Tree of a symlinked root succeeded")
	}
	data := filepath.Dir(root)
	if err := os.RemoveAll(data); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, data); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Tree(root); err == nil {
		t.Error("Tree below a symlinked ancestor succeeded")
	}
	if got := dirNames(t, outside); !slices.Equal(got, []string{"c"}) {
		t.Errorf("Tree created %q in the symlink's target", got)
	}
}

func TestRemoveTree(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "tools")
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "b", "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "a", "link")); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTree(root); err != nil {
		t.Fatalf("RemoveTree: %v", err)
	}
	if _, err := os.Lstat(root); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s is left: %v", root, err)
	}
	if got := dirNames(t, outside); !slices.Equal(got, []string{"keep"}) {
		t.Errorf("the link's target holds %q, want keep", got)
	}
	if err := RemoveTree(root); err != nil {
		t.Errorf("RemoveTree of a missing tree: %v", err)
	}
	if err := os.Symlink(outside, root); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTree(root); err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Errorf("RemoveTree of a symlinked root = %v, want a refusal", err)
	}
	if err := RemoveTree(filepath.Join(root, "x")); err == nil {
		t.Error("RemoveTree below a symlink succeeded")
	}
	if got := dirNames(t, outside); !slices.Equal(got, []string{"keep"}) {
		t.Errorf("the link's target holds %q, want keep", got)
	}
}
