package platform_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/platform"
)

func TestA7_RecursiveDeleteRefusesABindMountAndKeepsItsContent(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("a bind mount needs root")
	}
	root := t.TempDir()
	tree := filepath.Join(root, "srv", "tree")
	source := filepath.Join(root, "srv", "source")
	mount := filepath.Join(tree, "mounted")
	for _, d := range []string{tree, source, mount} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(source, "precious"), []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "plain"), []byte("plain"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(source, mount, "", unix.MS_BIND, ""); err != nil {
		t.Skipf("bind mounts are not permitted here: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(mount, unix.MNT_DETACH) })

	f := platform.NewConsoleFiles(platform.ConsoleFilesConfig{
		Root: root, Binary: "/usr/local/bin/darkpanel", FreeSpace: func(int) (int64, error) { return 1 << 40, nil }})
	err := f.Delete(context.Background(), "/srv/tree", "/srv/tree")
	if err == nil {
		t.Fatal("the delete of a tree holding a bind mount succeeded")
	}
	if !strings.Contains(err.Error(), "is a mount point") {
		t.Errorf("error %q does not say the path is a mount point", err)
	}
	if b, err := os.ReadFile(filepath.Join(mount, "precious")); err != nil || string(b) != "keep me" { //nolint:gosec // G304: the test's temporary directory
		t.Errorf("content seen through the mount: %q, %v; want it left in place", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(source, "precious")); err != nil || string(b) != "keep me" { //nolint:gosec // G304: the test's temporary directory
		t.Errorf("the mount's source content: %q, %v; want it left in place", b, err)
	}
}
