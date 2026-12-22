package platform

import (
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

func TestToolPins(t *testing.T) {
	pin, ok := ToolPins["restic"]
	if !ok {
		t.Fatal("ToolPins has no restic")
	}
	if !versionAtLeast(pin.Version, 0, 17, 0) {
		t.Errorf("restic %s, want at least 0.17.0", pin.Version)
	}
	if want := "https://github.com/restic/restic/releases/download/v" + pin.Version + "/"; pin.BaseURL != want {
		t.Errorf("BaseURL %q, want %q", pin.BaseURL, want)
	}
	hex64 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	for _, arch := range []string{"amd64", "arm64"} {
		a, ok := pin.Assets[arch]
		if !ok {
			t.Errorf("no %s asset", arch)
			continue
		}
		if want := "restic_" + pin.Version + "_linux_" + arch + ".bz2"; a.Name != want {
			t.Errorf("%s asset %q, want %q", arch, a.Name, want)
		}
		if !hex64.MatchString(a.SHA256) || !hex64.MatchString(a.BinarySHA256) {
			t.Errorf("%s sums %q, %q are not 64 hex digits", arch, a.SHA256, a.BinarySHA256)
		}
	}
}

func versionAtLeast(v string, major, minor, patch int) bool {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return false
	}
	var n [3]int
	for i, p := range parts {
		x, err := strconv.Atoi(p)
		if err != nil {
			return false
		}
		n[i] = x
	}
	return slices.Compare(n[:], []int{major, minor, patch}) >= 0
}

// toolFixture serves testdata/tools/<asset> and pins it as the amd64 build of
// tool "t" 1.0.0; the arm64 build is tool-arm64.bz2.
type toolFixture struct {
	tools    *Tools
	requests atomic.Int32
	body     []byte // of the amd64 build
}

func newToolFixture(t *testing.T, asset string) *toolFixture {
	t.Helper()
	read := func(name string) []byte {
		body, err := os.ReadFile(filepath.Join("testdata", "tools", name)) //nolint:gosec // G304: the test's own fixture
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	const arm = "tool-arm64.bz2"
	f, armBody := &toolFixture{body: read(asset)}, read(arm)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)
		switch r.URL.Path {
		case "/" + asset:
			_, _ = w.Write(f.body)
		case "/" + arm:
			_, _ = w.Write(armBody)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	f.tools = &Tools{
		Dir: filepath.Join(t.TempDir(), "tools"), Client: srv.Client(), Arch: "amd64",
		Pins: map[string]ToolPin{"t": {Version: "1.0.0", BaseURL: srv.URL + "/", Assets: map[string]ToolAsset{
			"amd64": {Name: asset, SHA256: sum(f.body), BinarySHA256: sum(decompressed(t, f.body))},
			"arm64": {Name: arm, SHA256: sum(armBody), BinarySHA256: sum(decompressed(t, armBody))},
		}}},
	}
	return f
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func decompressed(t *testing.T, b []byte) []byte {
	t.Helper()
	out, err := io.ReadAll(io.LimitReader(bzip2.NewReader(strings.NewReader(string(b))), 1<<20))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// toolDirNames lists dir, without the lock file.
func toolDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if e.Name() != "t.lock" {
			names = append(names, e.Name())
		}
	}
	return names
}

// The agent installs the pinned tools for the machine it runs on, at the path
// the runner may start restic from.
func TestNewTools(t *testing.T) {
	tools := NewTools()
	if tools.Dir != ToolsDir || tools.Arch != runtime.GOARCH || !reflect.DeepEqual(tools.Pins, ToolPins) {
		t.Errorf("NewTools installs %d pins for %s into %s, want ToolPins for %s into %s", len(tools.Pins), tools.Arch, tools.Dir, runtime.GOARCH, ToolsDir)
	}
	if path, err := tools.Path("restic"); err != nil || path != ResticPath() {
		t.Errorf("restic is installed at %q (%v), and the runner starts %q", path, err, ResticPath())
	}
}

func TestEnsureInstalls(t *testing.T) {
	for arch, program := range map[string]string{"amd64": "#!/bin/sh\necho tool\n", "arm64": "#!/bin/sh\necho arm64 tool\n"} {
		t.Run(arch, func(t *testing.T) {
			f := newToolFixture(t, "tool.bz2")
			f.tools.Arch = arch
			path, err := f.tools.Ensure(context.Background(), "t")
			if err != nil {
				t.Fatal(err)
			}
			if want := filepath.Join(f.tools.Dir, "t-1.0.0"); path != want {
				t.Errorf("path %q, want %q", path, want)
			}
			st, err := os.Stat(path)
			if err != nil || st.Mode().Perm() != 0o755 {
				t.Fatalf("stat %s: %v, mode %v; want 0755", path, err, st.Mode())
			}
			if got, _ := os.ReadFile(path); string(got) != program { //nolint:gosec // G304: the test's temporary file
				t.Errorf("installed %q, want %q", got, program)
			}
			if _, err := f.tools.Ensure(context.Background(), "t"); err != nil {
				t.Fatal(err)
			}
			if n := f.requests.Load(); n != 1 {
				t.Errorf("%d requests, want 1", n)
			}
			if names := toolDirNames(t, f.tools.Dir); !slices.Equal(names, []string{"t-1.0.0"}) {
				t.Errorf("directory holds %q, want only t-1.0.0 and the lock", names)
			}
		})
	}
}

func TestEnsureChecksumMismatch(t *testing.T) {
	cases := map[string]func(a *ToolAsset){
		"compressed": func(a *ToolAsset) { a.SHA256 = strings.Repeat("0", 64) },
		"binary":     func(a *ToolAsset) { a.BinarySHA256 = strings.Repeat("0", 64) },
	}
	for name, spoil := range cases {
		t.Run(name, func(t *testing.T) {
			f := newToolFixture(t, "tool.bz2")
			a := f.tools.Pins["t"].Assets["amd64"]
			spoil(&a)
			f.tools.Pins["t"].Assets["amd64"] = a
			_, err := f.tools.Ensure(context.Background(), "t")
			if code := errcode.From(err).Code; code != errcode.ToolsChecksumMismatch {
				t.Fatalf("Ensure = %v, want %s", err, errcode.ToolsChecksumMismatch)
			}
			if names := toolDirNames(t, f.tools.Dir); len(names) != 0 {
				t.Errorf("directory holds %q, want only the lock", names)
			}
		})
	}
}

func TestEnsureCaps(t *testing.T) {
	t.Run("asset", func(t *testing.T) {
		f := newToolFixture(t, "tool.bz2")
		f.body = make([]byte, toolMaxAsset+1)
		_, err := f.tools.Ensure(context.Background(), "t")
		if code := errcode.From(err).Code; code != errcode.ToolsDownloadFailed {
			t.Fatalf("Ensure = %v, want %s", err, errcode.ToolsDownloadFailed)
		}
		if names := toolDirNames(t, f.tools.Dir); len(names) != 0 {
			t.Errorf("directory holds %q, want only the lock", names)
		}
	})
	t.Run("program", func(t *testing.T) {
		f := newToolFixture(t, "zeros-129m.bz2")
		a := f.tools.Pins["t"].Assets["amd64"]
		a.BinarySHA256 = strings.Repeat("0", 64) // the fixture's real sum would need decompressing 129 MiB here
		f.tools.Pins["t"].Assets["amd64"] = a
		_, err := f.tools.Ensure(context.Background(), "t")
		if code := errcode.From(err).Code; code != errcode.ToolsDownloadFailed {
			t.Fatalf("Ensure = %v, want %s", err, errcode.ToolsDownloadFailed)
		}
		if names := toolDirNames(t, f.tools.Dir); len(names) != 0 {
			t.Errorf("directory holds %q, want only the lock", names)
		}
	})
}

func TestEnsureReplacesTampered(t *testing.T) {
	f := newToolFixture(t, "tool.bz2")
	path, err := f.tools.Ensure(context.Background(), "t")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho evil\n"), 0o755); err != nil { //nolint:gosec // G306: the test's executable
		t.Fatal(err)
	}
	if _, err := f.tools.Ensure(context.Background(), "t"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "#!/bin/sh\necho tool\n" { //nolint:gosec // G304: the test's temporary file
		t.Errorf("after Ensure the file holds %q", got)
	}
	if n := f.requests.Load(); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

func TestEnsureConcurrent(t *testing.T) {
	f := newToolFixture(t, "tool.bz2")
	var wg sync.WaitGroup
	paths := make([]string, 8)
	errs := make([]error, 8)
	for i := range paths {
		wg.Go(func() { paths[i], errs[i] = f.tools.Ensure(context.Background(), "t") })
	}
	wg.Wait()
	for i := range paths {
		if errs[i] != nil || paths[i] != paths[0] {
			t.Errorf("call %d: %q, %v; want %q", i, paths[i], errs[i], paths[0])
		}
	}
	if n := f.requests.Load(); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}
}

func TestPruneKeepsCurrent(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"restic-0.17.0", "restic-0.20.0", "restic.lock", "other-1.0.0"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tools := &Tools{Dir: dir, Pins: ToolPins}
	if err := tools.Prune("restic", "0.20.0"); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"other-1.0.0", "restic-0.20.0", "restic.lock"}; !slices.Equal(names, want) {
		t.Errorf("after Prune %q, want %q", names, want)
	}
}
