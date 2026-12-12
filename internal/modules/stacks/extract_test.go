package stacks

import (
	"archive/tar"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform"
)

func tarOf(t *testing.T, entries ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, h := range entries {
		body := []byte("content of " + h.Name)
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(body))
		}
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := w.Write(body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func extractTree(t *testing.T) (string, core.TreeFiles) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "stacks")
	files := platform.NewFiles(platform.FilesConfig{
		Owned: map[string][]core.OwnedPath{ID: {{Path: root, Kind: core.OwnedTree, Keep: true}}}, TestMode: true,
	})
	if err := os.MkdirAll(root, 0o750); err != nil {
		t.Fatal(err)
	}
	tree, err := files.Tree(root)
	if err != nil {
		t.Fatal(err)
	}
	return root, tree
}

func TestExtractRefuses(t *testing.T) {
	reg := func(name string) tar.Header { return tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644} }
	for name, bad := range map[string]tar.Header{
		"symlink":   {Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc"},
		"hard link": {Name: "hard", Typeflag: tar.TypeLink, Linkname: "compose.yaml"},
		"device":    {Name: "dev", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3},
		"fifo":      {Name: "fifo", Typeflag: tar.TypeFifo},
		"climbing":  reg("../x"),
		"absolute":  reg("/etc/x"),
		"unclean":   reg("a/../../x"),
	} {
		t.Run(name, func(t *testing.T) {
			root, tree := extractTree(t)
			archive := tarOf(t, reg("compose.yaml"), bad)
			if err := ExtractArchive(bytes.NewReader(archive), tree, "shop/plan-c1"); err == nil {
				t.Fatal("extract succeeded")
			}
			if _, err := os.Lstat(filepath.Join(root, "shop", "plan-c1")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the extract directory is left (%v)", err)
			}
			if _, err := os.Lstat(filepath.Join(root, "x")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a file was written outside the extract directory (%v)", err)
			}
		})
	}

	t.Run("regular", func(t *testing.T) {
		root, tree := extractTree(t)
		archive := tarOf(t, tar.Header{Name: "pax_global_header", Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": "abc"}},
			tar.Header{Name: "deploy/", Typeflag: tar.TypeDir, Mode: 0o755}, reg("compose.yaml"), reg("deploy/app.env"),
			tar.Header{Name: "bin/run.sh", Typeflag: tar.TypeReg, Mode: 0o755})
		if err := ExtractArchive(bytes.NewReader(archive), tree, "shop/plan-c1"); err != nil {
			t.Fatal(err)
		}
		for rel, mode := range map[string]os.FileMode{"compose.yaml": 0o644, "deploy/app.env": 0o644, "bin/run.sh": 0o755} {
			path := filepath.Join(root, "shop", "plan-c1", rel)
			b, err := os.ReadFile(path) //nolint:gosec // G304: the test's tree
			info, _ := os.Lstat(path)
			if err != nil || string(b) != "content of "+rel || info.Mode().Perm() != mode {
				t.Errorf("%s: %q, %v, mode %v; want its content and mode %o", rel, b, err, info.Mode(), mode)
			}
		}
		if _, err := os.Lstat(filepath.Join(root, "shop", "plan-c1", "pax_global_header")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the global header was written as a file (%v)", err)
		}
	})
}
