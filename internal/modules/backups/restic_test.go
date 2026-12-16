package backups

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
)

// fakeRunner answers restic calls from answer and records each call.
type fakeRunner struct {
	calls  []core.Cmd
	answer func(cmd core.Cmd) (core.CmdResult, error)
}

func (f *fakeRunner) Run(_ context.Context, cmd core.Cmd) (core.CmdResult, error) {
	f.calls = append(f.calls, cmd)
	if f.answer == nil {
		return core.CmdResult{}, nil
	}
	return f.answer(cmd)
}

func (f *fakeRunner) Stream(context.Context, string, []string, func([]byte) error) error {
	return errors.New("fakeRunner: Stream")
}

func (f *fakeRunner) Pipe(_ context.Context, cmd core.Cmd, _ io.Reader, stdout io.Writer) error {
	f.calls = append(f.calls, cmd)
	if f.answer == nil {
		return nil
	}
	res, err := f.answer(cmd)
	if err == nil && stdout != nil {
		_, err = stdout.Write(res.Stdout)
	}
	return err
}

// subcommand is the restic subcommand of args: the first argument.
func subcommand(args []string) string {
	if len(args) == 0 {
		return ""
	}
	if args[0] == "cat" && len(args) > 1 {
		return "cat " + args[1]
	}
	return args[0]
}

// withRuntimeBase points the SFTP file directories at a new directory.
func withRuntimeBase(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	old := runtimeBase
	runtimeBase = func() string { return dir }
	t.Cleanup(func() { runtimeBase = old })
	return dir
}

func withSSH(t *testing.T, present bool) {
	t.Helper()
	old := statSSH
	statSSH = func(string) (fs.FileInfo, error) {
		if present {
			return nil, nil
		}
		return nil, fs.ErrNotExist
	}
	t.Cleanup(func() { statSSH = old })
}

func optionValue(args []string, name string) (string, bool) {
	i := slices.Index(args, name)
	if i < 0 || i+1 >= len(args) {
		return "", false
	}
	return args[i+1], true
}

func TestSFTPInvocation(t *testing.T) {
	base := withRuntimeBase(t)
	withSSH(t, true)
	target := controller.Target{Kind: controller.KindSFTP, Host: "h", Port: 2222, User: "bk", BasePath: "/srv/backups",
		KnownHosts: "[h]:2222 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEXAMPLE"}
	location := target.Location("web-1")
	if location != "sftp:bk@h:/srv/backups/web-1" {
		t.Fatalf("location %q, want sftp:bk@h:/srv/backups/web-1", location)
	}
	var dir string
	r := &fakeRunner{answer: func(cmd core.Cmd) (core.CmdResult, error) {
		o, ok := optionValue(cmd.Args, "-o")
		if !ok {
			t.Fatalf("no -o in %q", cmd.Args)
		}
		i := strings.Index(o, " -i ")
		if i < 0 {
			t.Fatalf("no -i in %q", o)
		}
		key := strings.Fields(o[i+4:])[0]
		dir = filepath.Dir(key)
		want := "sftp.command=ssh -F /dev/null bk@h -p 2222 -i " + dir + "/key -o IdentitiesOnly=yes -o BatchMode=yes " +
			"-o StrictHostKeyChecking=yes -o UserKnownHostsFile=" + dir + "/known_hosts -s sftp"
		if o != want {
			t.Errorf("-o %q\nwant %q", o, want)
		}
		if filepath.Dir(dir) != base {
			t.Errorf("SFTP files in %s, want a directory under %s", dir, base)
		}
		if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
			t.Errorf("directory %s: %v, mode %v; want 0700", dir, err, st.Mode().Perm())
		}
		for name, content := range map[string]string{"key": "PRIVATE KEY", "known_hosts": target.KnownHosts + "\n"} {
			p := filepath.Join(dir, name)
			st, err := os.Stat(p)
			if err != nil || st.Mode().Perm() != 0o600 {
				t.Errorf("%s: %v; want mode 0600", p, err)
				continue
			}
			if b, _ := os.ReadFile(p); string(b) != content { //nolint:gosec // G304: a path the test made under its own temporary directory
				t.Errorf("%s holds %q, want %q", p, b, content)
			}
		}
		if v, _ := optionValue(cmd.Args, "--repo"); v != location {
			t.Errorf("--repo %q, want %q", v, location)
		}
		if cmd.Env["RESTIC_PASSWORD"] != "pw" || strings.Contains(strings.Join(cmd.Args, " "), "PRIVATE KEY") {
			t.Errorf("env %v, args %q: want the password in the environment and the key only in its file", cmd.Env, cmd.Args)
		}
		if subcommand(cmd.Args) == "init" {
			return core.CmdResult{ExitCode: 1, Stderr: []byte("Fatal: create repository failed")}, nil
		}
		return core.CmdResult{Stdout: []byte("{}")}, nil
	}}
	rc := resticCtxFor(r, "/var/lib/darkpanel/tools/restic-x", target, location, "pw", "PRIVATE KEY")
	if _, err := resticRun(context.Background(), rc, "cat", "config"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after a call the directory %s remains: %v", dir, err)
	}
	if _, err := resticRun(context.Background(), rc, "init"); err == nil {
		t.Error("a failed init answered no error")
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after a failed call the directory %s remains: %v", dir, err)
	}

	withSSH(t, false)
	r.calls = nil
	for _, call := range []func() error{
		func() error { _, err := resticRun(context.Background(), rc, "cat", "config"); return err },
		func() error { return resticPipe(context.Background(), rc, nil, io.Discard, "dump", "abcd1234", "/x") },
	} {
		if err := call(); errcode.From(err).Code != errcode.BackupsSSHMissing {
			t.Errorf("without ssh: %v, want %s", err, errcode.BackupsSSHMissing)
		}
	}
	if len(r.calls) != 0 {
		t.Errorf("without ssh restic ran %d times", len(r.calls))
	}
	if entries, _ := os.ReadDir(base); len(entries) != 0 {
		t.Errorf("without ssh %d entries were written under %s", len(entries), base)
	}
}

func TestB2Location(t *testing.T) {
	target := controller.Target{Kind: controller.KindB2, Bucket: "panel-backups", Prefix: "fleet", Region: "us-west-004",
		KeyID: "0012ab"}
	location := target.Location("web-1")
	if want := "s3:https://s3.us-west-004.backblazeb2.com/panel-backups/fleet/web-1"; location != want {
		t.Fatalf("location %q, want %q", location, want)
	}
	r := &fakeRunner{}
	rc := resticCtxFor(r, "/restic", target, location, "pw", "K001-app-key")
	if _, err := resticRun(context.Background(), rc, "cat", "config"); err != nil {
		t.Fatal(err)
	}
	cmd := r.calls[0]
	if cmd.Env["AWS_ACCESS_KEY_ID"] != "0012ab" || cmd.Env["AWS_SECRET_ACCESS_KEY"] != "K001-app-key" || cmd.Env["RESTIC_PASSWORD"] != "pw" {
		t.Errorf("env %v: want the key id, application key and password", cmd.Env)
	}
	if slices.Contains(cmd.Args, "-o") || strings.Contains(strings.Join(cmd.Args, " "), "K001-app-key") {
		t.Errorf("args %q: want no -o and no secret", cmd.Args)
	}
}
