package facts

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// plant writes files that run as their owner, below dir.
func plant(t *testing.T, dir string, names ...string) (paths []string) {
	t.Helper()
	for _, name := range names {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(file, 0o700|os.ModeSetuid); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, file)
	}
	return paths
}

// walkAs searches for the files of the account that runs the tests, since a
// test cannot make one of root's.
func walkAs(t *testing.T, limit int, folders ...folder) searched {
	t.Helper()
	return (&walker{owner: os.Getuid(), left: limit}).search(t.Context(), folders)
}

func TestWalk(t *testing.T) {
	dir := t.TempDir()
	deep := strings.Repeat("d/", 40)
	want := plant(t, dir, "a", "b/c", deep+"x", "z")
	slices.Sort(want)
	outside := t.TempDir()
	plant(t, outside, "x")
	for _, name := range []string{"b/link", "link"} {
		if err := os.Symlink(outside, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "plain"), nil, 0o700); err != nil { //nolint:gosec // G306: a program
		t.Fatal(err)
	}
	if err := unix.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := walkAs(t, 1000, folder{path: dir}, folder{path: filepath.Join(dir, "link")}, folder{path: filepath.Join(dir, "gone")})
	slices.Sort(got.files)
	if !slices.Equal(got.files, want) || len(got.unfinished) != 0 {
		t.Errorf("found %q, unfinished %q; want %q", got.files, got.unfinished, want)
	}
	// The files of another account do not count.
	w := walker{owner: os.Getuid() + 1, left: 1000}
	if got := w.search(t.Context(), []folder{{path: dir}}); len(got.files) != 0 {
		t.Errorf("found %q, want none of another owner", got.files)
	}
}

// A check that passes has to say where it looked: it knows nothing of a program
// elsewhere.
func TestSearchedNamesTheFolders(t *testing.T) {
	var whole, upper []string
	for _, f := range searchFolders() {
		switch f.levels {
		case 0:
			whole = append(whole, f.path)
		case 3:
			upper = append(upper, f.path)
		default:
			t.Errorf("%s is searched %d levels deep, which the words do not say", f.path, f.levels)
		}
	}
	folders := regexp.MustCompile(`/[a-z/]+`)
	first, last, _ := strings.Cut(Searched, "three levels of")
	for words, want := range map[string][]string{first: whole, last: upper} {
		got := folders.FindAllString(words, -1)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%q names %q, and the search looks in %q", words, got, want)
		}
	}
}

func TestWalkDepth(t *testing.T) {
	dir := t.TempDir()
	want := plant(t, dir, "1", "a/2", "a/b/3")
	plant(t, dir, "a/b/c/4")
	got := walkAs(t, 1000, folder{path: dir, levels: 3})
	slices.Sort(got.files)
	if !slices.Equal(got.files, want) || len(got.unfinished) != 0 {
		t.Errorf("found %q, unfinished %q; want the three upper levels %q", got.files, got.unfinished, want)
	}
	// A folder deeper than the walk can go has not been searched.
	bottom := t.TempDir()
	for i := range 20 {
		if i == 10 {
			plant(t, bottom, strings.Repeat("d/", maxDepth+1)+"x")
		}
		plant(t, bottom, fmt.Sprintf("%d/x", i))
	}
	if got := walkAs(t, 1000, folder{path: bottom}); len(got.files) != 20 || !slices.Equal(got.unfinished, []string{bottom}) {
		t.Errorf("found %q, unfinished %q; want the 20 others and %s unfinished", got.files, got.unfinished, bottom)
	}
}

// At its limits the walk names the folders that it did not end, those that it
// did not begin among them.
func TestWalkLimits(t *testing.T) {
	first, second, third := t.TempDir(), t.TempDir(), t.TempDir()
	want := plant(t, first, "a")
	plant(t, third, "x")
	for i := range 50 {
		if err := os.WriteFile(filepath.Join(second, fmt.Sprint(i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	folders := []folder{{path: first}, {path: second}, {path: third}}
	got := walkAs(t, 20, folders...)
	if !slices.Equal(got.files, want) || !slices.Equal(got.unfinished, []string{second, third}) {
		t.Errorf("found %q, unfinished %q; want %q and the second and the third folder", got.files, got.unfinished, want)
	}
	if got := walkAs(t, 52, folders...); len(got.files) != 2 || len(got.unfinished) != 0 {
		t.Errorf("found %q, unfinished %q; want all of 52 entries", got.files, got.unfinished)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	w := walker{owner: os.Getuid(), left: 1000}
	if got := w.search(ctx, folders); len(got.files) != 0 || !slices.Equal(got.unfinished, []string{first, second, third}) {
		t.Errorf("after its time: found %q, unfinished %q", got.files, got.unfinished)
	}
}

// The walk stays on the file system of each folder, and does not even look
// at a folder that another one is mounted on.
func TestWalkStaysOnItsFileSystem(t *testing.T) {
	dir := t.TempDir()
	want := plant(t, dir, "a")
	plant(t, dir, "mounted/x")
	w := walker{owner: os.Getuid(), left: 1000, mounted: map[string][]string{dir: {"mounted"}}}
	if got := w.search(t.Context(), []folder{{path: dir}}); !slices.Equal(got.files, want) {
		t.Errorf("found %q, want %q", got.files, want)
	}

	var above, below unix.Stat_t
	if unix.Stat("/dev", &above) != nil || unix.Stat("/dev/shm", &below) != nil || above.Dev == below.Dev || unix.Access("/dev/shm", unix.W_OK) != nil {
		t.Skip("/dev/shm is no file system of its own that a test may write to")
	}
	other, err := os.MkdirTemp("/dev/shm", "walk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(other) })
	planted := plant(t, other, "x")
	if got := walkAs(t, 100_000, folder{path: "/dev"}); slices.Contains(got.files, planted[0]) {
		t.Errorf("the search of /dev went into /dev/shm")
	}
	if got := walkAs(t, 100_000, folder{path: "/dev/shm"}); !slices.Contains(got.files, planted[0]) {
		t.Errorf("the search of /dev/shm did not find %s", planted[0])
	}
}

func TestPackagesOf(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"login.list":         "/.\n/bin\n/bin/su\n/usr/share/doc/login\n",
		"sudo.list":          "/.\n/usr/bin/sudo",
		"libc6:amd64.list":   "/usr/lib/x\n",
		"sudo.md5sums":       "/usr/bin/other\n",
		"google-chrome.list": "/opt/google/chrome/chrome-sandbox\n",
		"long.list":          strings.Repeat("/usr/share/a-long-name\n", 10_000) + "/usr/bin/last\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := packagesOf(dir, []string{"/usr/bin/su", "/usr/bin/sudo", "/usr/lib/x", "/usr/bin/other", "/opt/google/chrome/chrome-sandbox", "/opt/usr/bin/sudo", "/usr/bin/last", "/usr/bin/sud"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"/usr/bin/su": "login", "/usr/bin/sudo": "sudo", "/usr/lib/x": "libc6", "/opt/google/chrome/chrome-sandbox": "google-chrome", "/usr/bin/last": "long"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("packages %v, want %v", got, want)
	}
	if _, err := packagesOf(filepath.Join(dir, "gone"), []string{"/usr/bin/su"}); err == nil {
		t.Error("without dpkg's lists no file belongs to a package, and nobody would know")
	}
}
