package docker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine/enginetest"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

func TestDKConstants(t *testing.T) {
	if lockKey != "docker" || commitWait != 2*time.Minute || stopTimeout != 10*time.Second {
		t.Errorf("lockKey %q, commitWait %v, stopTimeout %v", lockKey, commitWait, stopTimeout)
	}
}

// TestDKProductionDK: the production wiring opens no connection, and its
// host functions are the operating system's.
func TestDKProductionDK(t *testing.T) {
	k := productionDK()
	if k.d.docker == nil || k.d.lstat == nil || k.d.readFile == nil || k.d.tryOpen == nil || k.d.readRegular == nil || k.d.secrets == nil {
		t.Fatalf("incomplete wiring: %+v", k.d)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if fi, err := k.d.lstat(dir); err != nil || !fi.IsDir() {
		t.Errorf("lstat(dir) = %v, %v", fi, err)
	}
	if b, err := k.d.readFile(file); err != nil || string(b) != "data" {
		t.Errorf("readFile = %q, %v", b, err)
	}
	if s, err := k.d.secrets(context.Background(), core.Env{}, "abc"); s != nil || errcode.From(err).Code != errcode.DockerEngineUnavailable {
		t.Errorf("secrets = %v, %v; want no secrets and docker.engine_unavailable, because the owner is read from the container", s, err)
	}
}

// What stands at the path of an env file can be a link to anything. The agent
// opens it and reads nothing, so it neither waits for a pipe nor takes a huge
// file into memory.
func TestTryOpen(t *testing.T) {
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	for _, err := range []error{
		syscall.Mkfifo(at("pipe"), 0o600), os.Mkdir(at("dir"), 0o700),
		os.WriteFile(at("empty"), nil, 0o600), os.WriteFile(at("huge"), nil, 0o600), os.Truncate(at("huge"), 1<<30),
		os.Symlink("pipe", at("to-pipe")), os.Symlink("empty", at("to-empty")), os.Symlink("dir", at("to-dir")), os.Symlink("gone", at("to-gone")),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	read := bytesRead(t)
	for name, want := range map[string]error{
		"empty": nil, "to-empty": nil, "huge": nil, "/dev/zero": nil, "pipe": nil, "to-pipe": nil,
		"dir": syscall.EISDIR, "to-dir": syscall.EISDIR, "gone": fs.ErrNotExist, "to-gone": fs.ErrNotExist, "empty/x": syscall.ENOTDIR,
	} {
		path := name
		if !filepath.IsAbs(name) {
			path = at(name)
		}
		if err := atOnce(t, name, func() error { return tryOpen(path) }); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", name, err, want)
		}
	}
	if n := read(); n > 1<<20 {
		t.Errorf("%d bytes were read, want nothing of a file", n)
	}
}

func TestReadRegular(t *testing.T) {
	const limit = 16
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	for _, err := range []error{
		syscall.Mkfifo(at("pipe"), 0o600), os.Mkdir(at("dir"), 0o700), os.Symlink("pipe", at("to-pipe")), os.Symlink("full", at("to-full")),
		os.WriteFile(at("empty"), nil, 0o600), os.WriteFile(at("full"), []byte("sixteen bytes ok"), 0o600),
		os.WriteFile(at("over"), []byte("sixteen bytes ok!"), 0o600), os.WriteFile(at("huge"), nil, 0o600), os.Truncate(at("huge"), 1<<30),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	read := bytesRead(t)
	for name, want := range map[string]string{
		"empty": "", "full": "sixteen bytes ok",
		"over": "refused", "huge": "refused", "pipe": "refused", "to-pipe": "refused", "to-full": "refused", "dir": "refused", "gone": "refused", "/dev/zero": "refused",
	} {
		path := name
		if !filepath.IsAbs(name) {
			path = at(name)
		}
		got := atOnce(t, name, func() string {
			data, err := readRegular(path, limit)
			if err != nil {
				return "refused"
			}
			return string(data)
		})
		if got != want {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
	if n := read(); n > 1<<20 {
		t.Errorf("%d bytes were read, want no more than the limit of a file", n)
	}
}

// An open for reading reaches the driver of a device already, and some act on
// it: a watchdog starts to count. So a file is looked at first, and only a
// regular one is opened. That is the file that was looked at, whatever has
// taken its place since.
func TestOnlyARegularFileIsOpened(t *testing.T) {
	const limit = 16
	dir := t.TempDir()
	at := func(name string) string { return filepath.Join(dir, name) }
	for _, err := range []error{
		syscall.Mkfifo(at("pipe"), 0o600), os.Symlink("/dev/zero", at("to-zero")), os.Symlink("pipe", at("to-pipe")), os.Symlink("file", at("to-file")),
		os.WriteFile(at("file"), []byte("content"), 0o600), os.WriteFile(at("huge"), nil, 0o600), os.Truncate(at("huge"), 1<<30), os.WriteFile(at("locked"), nil, 0),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	var opened []string
	looked := func() {}
	openFile = func(name string, flag int, perm fs.FileMode) (*os.File, error) {
		f, err := os.OpenFile(name, flag, perm) //nolint:gosec // G304: a path of this test
		if flag&unix.O_PATH == 0 {
			opened = append(opened, name)
		} else {
			looked()
		}
		return f, err
	}
	t.Cleanup(func() { openFile = os.OpenFile })

	for _, path := range []string{"/dev/zero", at("to-zero"), at("pipe"), at("to-pipe"), dir} {
		_ = tryOpen(path)
		_, _ = readRegular(path, limit)
	}
	_, _ = readRegular(at("huge"), limit)
	_, _ = readRegular(at("to-file"), limit)
	if len(opened) != 0 {
		t.Errorf("%q were opened for reading, want none", opened)
	}

	opened = nil
	if err := tryOpen(at("to-file")); err != nil || len(opened) != 1 {
		t.Errorf("a link to a file: %v after opens of %q, want one", err, opened)
	}
	if err := tryOpen(at("locked")); os.Getuid() != 0 && !errors.Is(err, fs.ErrPermission) {
		t.Errorf("a file that may not be read: %v", err)
	}
	looked = func() {
		if err := errors.Join(os.Remove(at("file")), syscall.Mkfifo(at("file"), 0o600)); err != nil {
			t.Error(err)
		}
	}
	if data, err := readRegular(at("file"), limit); string(data) != "content" {
		t.Errorf("a pipe took the place of the file after the look: %q, %v; want the file's content", data, err)
	}
}

// atOnce is what f answers, which looks at the file name and may not wait
// for it.
func atOnce[T any](t *testing.T, name string, f func() T) T {
	t.Helper()
	got := make(chan T, 1)
	go func() { got <- f() }()
	select {
	case v := <-got:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: the look still waits after 10 s", name)
		panic("unreachable")
	}
}

// bytesRead counts the bytes that this process reads from now on.
func bytesRead(t *testing.T) func() int64 {
	t.Helper()
	read := func() (n int64) {
		b, err := os.ReadFile("/proc/self/io")
		if err == nil {
			_, err = fmt.Sscanf(string(b), "rchar: %d", &n)
		}
		if err != nil {
			t.Fatalf("the bytes this process has read: %v", err)
		}
		return n
	}
	before := read()
	return func() int64 { return read() - before }
}

func TestDKModuleWiresTheProductionDK(t *testing.T) {
	m, ok := Module().(module)
	if !ok || m.k.d.docker == nil {
		t.Fatalf("Module() = %#v, want a module over the production dk", Module())
	}
}

// TestRegistrySignIns: a call of an action finds the sign-ins that another one
// stored, writes the file that Compose reads, and removes both.
func TestRegistrySignIns(t *testing.T) {
	h, k := icHost(t)
	ctx := context.Background()
	l := registryauth.Login{Registry: "ghcr.io", Username: "acme", Password: "right", Tag: "t1", State: registryauth.Accepted}
	if err := k.signIns(h.env("")).Put(ctx, l); err != nil {
		t.Fatal(err)
	}
	if err := k.signIns(h.env("")).Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := string(h.managed[dockerConfigDir+"/config.json"]), `{"auths":{"ghcr.io":{"auth":"YWNtZTpyaWdodA=="}}}`+"\n"; got != want {
		t.Errorf("the file holds %q, want %q", got, want)
	}
	if err := engine.CheckComposeRun(func(path string) (fs.FileInfo, error) {
		if strings.HasPrefix(path, dockerConfigDir) {
			return k.d.lstat(path)
		}
		return enginetest.Lstat(path)
	}, k.d.readFile); err != nil {
		t.Errorf("Compose does not run with the file: %v", err)
	}
	if err := k.signIns(h.env("")).InSync(ctx); err != nil {
		t.Error(err)
	}
	if err := k.signIns(h.env("")).Remove(ctx, "ghcr.io"); err != nil {
		t.Error(err)
	}
	if left, err := k.signIns(h.env("")).List(ctx); err != nil || len(left) != 0 || h.managed[dockerConfigDir+"/config.json"] != nil {
		t.Errorf("after the sign-out there are %v (%v), and the file holds %q", left, err, h.managed[dockerConfigDir+"/config.json"])
	}
}

// TestDKAdapterReturnsNilInterfaces: a stream call that fails returns a nil
// interface, not the client's nil pointer inside one.
func TestDKAdapterReturnsNilInterfaces(t *testing.T) {
	c := newDockerClient(filepath.Join(t.TempDir(), "absent.sock"))
	ctx := context.Background()

	ps, err := c.PullImage(ctx, "busybox:1.36", dockerapi.RegistryAuth{})
	if ps != nil || !errors.Is(err, dockerapi.ErrUnavailable) {
		t.Errorf("PullImage = %v, %v; want a nil interface and ErrUnavailable", ps, err)
	}
	ls, err := c.Logs(ctx, "abc", dockerapi.LogsOptions{Stdout: true})
	if ls != nil || !errors.Is(err, dockerapi.ErrUnavailable) {
		t.Errorf("Logs = %v, %v; want a nil interface and ErrUnavailable", ls, err)
	}
	ss, err := c.Stats(ctx, "abc", false)
	if ss != nil || !errors.Is(err, dockerapi.ErrUnavailable) {
		t.Errorf("Stats = %v, %v; want a nil interface and ErrUnavailable", ss, err)
	}
}
