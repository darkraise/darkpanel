package docker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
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
	if k.d.docker == nil || k.d.lstat == nil || k.d.readFile == nil || k.d.tryOpen == nil || k.d.secrets == nil {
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
	for name, want := range map[string]error{
		"empty": nil, "to-empty": nil, "huge": nil, "/dev/zero": nil, "pipe": nil, "to-pipe": nil,
		"dir": syscall.EISDIR, "to-dir": syscall.EISDIR, "gone": fs.ErrNotExist, "to-gone": fs.ErrNotExist, "empty/x": syscall.ENOTDIR,
	} {
		path := name
		if !filepath.IsAbs(name) {
			path = at(name)
		}
		got := make(chan error, 1)
		go func() { got <- tryOpen(path) }()
		select {
		case err := <-got:
			if !errors.Is(err, want) {
				t.Errorf("%s: %v, want %v", name, err, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the open still waits after 10 s", name)
		}
	}
	if n := read() - before; n > 1<<20 {
		t.Errorf("%d bytes were read, want nothing of a file", n)
	}
}

func TestDKModuleWiresTheProductionDK(t *testing.T) {
	m, ok := Module().(module)
	if !ok || m.k.d.docker == nil {
		t.Fatalf("Module() = %#v, want a module over the production dk", Module())
	}
}

// TestDKAdapterReturnsNilInterfaces: a stream call that fails returns a nil
// interface, not the client's nil pointer inside one.
func TestDKAdapterReturnsNilInterfaces(t *testing.T) {
	c := newDockerClient(filepath.Join(t.TempDir(), "absent.sock"))
	ctx := context.Background()

	ps, err := c.PullImage(ctx, "busybox:1.36")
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
