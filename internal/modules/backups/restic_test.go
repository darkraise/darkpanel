package backups

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/darkraise/darkpanel/internal/platform"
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
		want := "sftp.command=ssh -F /dev/null bk@h -p 2222 -i " + dir + "/key -E " + dir + "/ssh.log -o IdentitiesOnly=yes -o BatchMode=yes " +
			"-o ConnectTimeout=30 -o ServerAliveInterval=60 -o ServerAliveCountMax=5 -o StrictHostKeyChecking=yes -o UserKnownHostsFile=" + dir + "/known_hosts -s sftp"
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

// The destinations of the tests of what a cause shows. minor's settings are
// as short as they may be.
var (
	hiddenS3   = controller.Target{Kind: controller.KindS3, Endpoint: "https://nas.example.com:9000", Bucket: "shop-backups", Prefix: "fleet/a", AccessKeyID: "AKIA1"}
	hiddenSFTP = controller.Target{Kind: controller.KindSFTP, Host: "nas.example.com", Port: 22, User: "keeper", BasePath: "/srv/vault", KnownHosts: "nas.example.com ssh-ed25519 AAAA"}
	minorSFTP  = controller.Target{Kind: controller.KindSFTP, Host: "n", Port: 22, User: "u", BasePath: "/", KnownHosts: "n ssh-ed25519 AAAA"}
	ipv6SFTP   = controller.Target{Kind: controller.KindSFTP, Host: "2001:db8::7", Port: 2222, User: "keeper", BasePath: "/srv/vault", KnownHosts: "[2001:db8::7]:2222 ssh-ed25519 AAAA"}
)

// gone is what restic 0.20.0 prints for a repository that is not there, as
// JSON when it was asked for JSON.
func gone(why, location string, asJSON bool) string {
	text := "Fatal: repository does not exist: unable to open config file: " + why + "\nIs there a repository at the following location?\n" + location
	if !asJSON {
		return text + "\n"
	}
	raw, _ := json.Marshal(map[string]any{"message_type": "exit_error", "code": 10, "message": text})
	return string(raw) + "\n"
}

// changedHostKey is what OpenSSH 10 logs when the server has another host key
// than the known one.
const changedHostKey = `@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@
@    WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!     @
@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@@
IT IS POSSIBLE THAT SOMEONE IS DOING SOMETHING NASTY!
Someone could be eavesdropping on you right now (man-in-the-middle attack)!
It is also possible that a host key has just been changed.
The fingerprint for the ED25519 key sent by the remote host is
SHA256:94FrrASo3quNTADQglw5H5w/vd2Qmmk/3G8MMYFL6lM.
Please contact your system administrator.
Add correct host key in /run/backups-sftp-1/known_hosts to get rid of this message.
Offending ED25519 key in /run/backups-sftp-1/known_hosts:1
  remove with:
  ssh-keygen -f '/run/backups-sftp-1/known_hosts' -R 'nas.example.com'
Host key for nas.example.com has changed and you have requested strict checking.
Host key verification failed.
`

// weakAlgorithms is what OpenSSH from 10.1 on logs of every server that has no
// post-quantum key exchange.
const weakAlgorithms = `** WARNING: connection is not using a post-quantum key exchange algorithm.
** This session may be vulnerable to "store now, decrypt later" attacks.
** The server may need to be upgraded. See https://openssh.com/pq.html
`

// sshLogs writes what ssh said where cmd, a restic call for an SFTP location, has
// it logged.
func sshLogs(t *testing.T, cmd core.Cmd, said string) {
	t.Helper()
	if said == "" {
		return
	}
	command, _ := optionValue(cmd.Args, "-o")
	_, after, ok := strings.Cut(command, " -E ")
	if !ok {
		t.Errorf("ssh has no log in %q", command)
		return
	}
	path, _, _ := strings.Cut(after, " ")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(said, "\n", "\r\n")), 0o600); err != nil {
		t.Error(err)
	}
}

// causes is what a record gives as the reason of a restic call for target that
// ended with stderr after ssh had logged said, by the way it was made.
func causes(t *testing.T, target controller.Target, said, stderr string) map[string]string {
	t.Helper()
	withRuntimeBase(t)
	withSSH(t, true)
	run := &pipeFake{
		backup: func(cmd core.Cmd, _ io.Writer) error {
			sshLogs(t, cmd, said)
			return &platform.StreamExit{Code: 1, Stderr: stderr}
		},
		run: func(cmd core.Cmd) (core.CmdResult, error) {
			sshLogs(t, cmd, said)
			return core.CmdResult{ExitCode: 1, Stderr: []byte(stderr)}, nil
		},
	}
	rc := resticCtxFor(run, platform.ResticPath(), target, target.Location("web-1"), "pw", "sk")
	_, runErr := resticRun(context.Background(), rc, "forget")
	out := map[string]string{}
	for how, err := range map[string]error{"Run": runErr, "Pipe": resticPipe(context.Background(), rc, nil, io.Discard, "backup")} {
		_, out[how] = failure(fmt.Errorf("read the repository: %w", err), nil)
	}
	return out
}

func TestCauseHidesTheRepository(t *testing.T) {
	b2 := controller.Target{Kind: controller.KindB2, Bucket: "panel-backups", Prefix: "fleet", Region: "us-west-004", KeyID: "0012ab"}
	aws := controller.Target{Kind: controller.KindS3, Endpoint: "https://s3.amazonaws.com", Bucket: "shop-backups", AccessKeyID: "AKIA1"}
	// How restic 0.20.0 ends a restore that could not write two files.
	const neverWrote = "ignoring error for /srv/a: lchown /target/srv/a: no such file or directory\n" +
		"ignoring error for /srv/b: lchown /target/srv/b: no such file or directory\n" +
		"Summary: Restored 2 / 4 files/dirs (0 B / 15.000 MiB) in 0:00\nFatal: There were 4 errors\n"
	for _, c := range []struct {
		name         string
		target       controller.Target
		stderr, want string
	}{
		{"a bucket that is gone, as JSON", hiddenS3, gone("Stat: The specified bucket does not exist", hiddenS3.Location("web-1"), true),
			"Fatal: repository does not exist: unable to open config file: Stat: The specified bucket does not exist"},
		{"a directory that is gone", hiddenSFTP, gone("stat /srv/vault/web-1/config: no such file or directory", hiddenSFTP.Location("web-1"), false),
			"Fatal: repository does not exist: unable to open config file: stat [redacted]/config: no such file or directory"},
		{"the location as the last line of another failure", hiddenS3, "signal terminated received, cleaning up\nFatal: unable to open config file: context canceled\n" + hiddenS3.Location("web-1") + "\n",
			"Fatal: unable to open config file: context canceled"},
		{"an endpoint that refuses", hiddenS3, `Fatal: Stat: Get "https://nas.example.com:9000/shop-backups/?location=": dial tcp 203.0.113.7:9000: connect: connection refused`,
			`Fatal: Stat: Get "[redacted]": dial tcp [redacted]: connect: connection refused`},
		{"an endpoint reached over IPv6", hiddenS3, "Fatal: read tcp [2001:db8::5]:40112->[2001:db8::7]:9000: i/o timeout", "Fatal: read tcp [redacted]: i/o timeout"},
		{"an endpoint under another name", aws, "Fatal: dial tcp: lookup shop-backups.s3.dualstack.eu-central-1.amazonaws.com on 127.0.0.53:53: no such host",
			"Fatal: dial tcp: lookup [redacted] on 127.0.0.53:53: no such host"},
		{"a certificate of another name", hiddenS3, "Fatal: tls: failed to verify certificate: x509: certificate is valid for s3.acme.example, not nas.example.com",
			"Fatal: tls: failed to verify certificate: x509: certificate is valid for [redacted]"},
		{"the endpoint of a region", b2, "Fatal: S3.us-west-004.backblazeb2.com answered 403 for panel-backups below fleet/web-1", "Fatal: [redacted] answered 403 for [redacted] below [redacted]"},
		{"ssh's own words", hiddenSFTP, "ssh: connect to host nas.example.com port 22: Connection refused\nConnection closed by 203.0.113.7 port 22", "Connection closed by [redacted] port 22"},
		{"a host key", hiddenSFTP, "Host key for nas.example.com has changed and you have requested strict checking.", "Host key for [redacted] has changed and you have requested strict checking."},
		{"the host key of an IPv6 address", ipv6SFTP, "No ED25519 host key is known for [2001:db8::7]:2222 and you have requested strict checking.",
			"No ED25519 host key is known for [redacted]:2222 and you have requested strict checking."},
		// A setting is a whole word: b, p, n, u and / stand in most words and paths.
		{"a bucket and a prefix of one letter", s3Target(), "Fatal: unable to save snapshot: bucket b is full below p/web-1 and p", "Fatal: unable to save snapshot: bucket [redacted] is full below [redacted] and [redacted]"},
		{"a base path of / on a host of one letter", minorSFTP, "Fatal: unable to save snapshot: open /web-1/tmp/0a on n as u@n: / is mounted read-only",
			"Fatal: unable to save snapshot: open [redacted]/tmp/0a on [redacted] as [redacted]: / is mounted read-only"},
		// What names no repository stays, so the admin still learns which file it was.
		{"a source file", hiddenS3, `{"message_type":"error","error":{"message":"permission denied"},"during":"archival","item":"/srv/203.0.113.7/lookup.log"}`,
			"/srv/203.0.113.7/lookup.log: permission denied"},
		{"files it could not read", hiddenS3, `{"message_type":"error","error":{"message":"openfile for readdirnames failed: open /srv/a: permission denied"},"during":"scan","item":"/srv/a"}` + "\n" +
			`{"message_type":"error","error":{"message":"failed to save /srv/b: read /srv/b: input/output error"},"during":"archival","item":"/srv/b"}` + "\n" +
			`{"message_type":"exit_error","code":3,"message":"Warning: at least one source file could not be read"}` + "\n", "failed to save /srv/b: read /srv/b: input/output error"},
		{"an error of no file", hiddenS3, `{"message_type":"error","error":{"message":"the scan was cut off"},"during":"scan"}`, "the scan was cut off"},
		{"files it does not name", hiddenS3, "Warning: at least one source file could not be read\n", "Warning: at least one source file could not be read"},
		{"files a restore could not read", hiddenS3, "ignoring error for /srv/a: ReadFull(<data/1561>): the file does not exist\n" +
			"ignoring error for /srv/b: ReadFull(<data/27ac>): the file does not exist\n" + neverWrote,
			"/srv/a: ReadFull(<data/1561>): the file does not exist"},
		{"files a restore could not give their owner", hiddenS3, "ignoring error for /srv/a: lchown /target/srv/a: operation not permitted\nFatal: There were 1 errors\n",
			"/srv/a: lchown /target/srv/a: operation not permitted"},
		{"files a restore did not write, the reason cut off", hiddenS3, neverWrote, "Fatal: There were 4 errors"},
		{"a count of errors alone", hiddenS3, "Fatal: There were 2 errors\n", "Fatal: There were 2 errors"},
		{"nothing but the location", hiddenS3, "Is there a repository at the following location?\n" + hiddenS3.Location("web-1"), "restic failed without a message"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for how, cause := range causes(t, c.target, "", c.stderr) {
				if cause != c.want {
					t.Errorf("%s: cause %q\nwant %q", how, cause, c.want)
				}
			}
		})
	}
}

// TestCauseNamesWhatSSHSaid: when ssh gets restic no session, the reason is in
// ssh's log. When it does and the session fails, restic says how. The server's
// banner, which restic passes on, is never the reason. The words are those of
// restic 0.20.0 and of OpenSSH 8.9 to 10.2.
func TestCauseNamesWhatSSHSaid(t *testing.T) {
	const (
		banner = "subprocess ssh: Authorized users only.\nsubprocess ssh: All activity is monitored and reported.\n"
		closed = "server unexpectedly closed connection: unexpected EOF"
		noise  = "packet too long" // the account has no shell, or one that talks
	)
	noSession := func(target controller.Target, how string) string {
		return "Fatal: unable to open repository at " + target.Location("web-1") + ": unable to start the sftp session, error: error receiving version packet from server: " + how
	}
	for _, c := range []struct {
		name        string
		target      controller.Target
		ssh, stderr string
		want        string
	}{
		{"the key is refused", hiddenSFTP, "keeper@nas.example.com: Permission denied (publickey).\n", noSession(hiddenSFTP, closed), "ssh: Permission denied (publickey)."},
		{"the key is refused at an IPv6 address", ipv6SFTP, "keeper@2001:db8::7: Permission denied (publickey).\n", noSession(ipv6SFTP, closed), "ssh: Permission denied (publickey)."},
		{"the key is refused after a warning", hiddenSFTP, weakAlgorithms + "keeper@nas.example.com: Permission denied (publickey,password).\n", noSession(hiddenSFTP, closed),
			"ssh: Permission denied (publickey,password)."},
		{"another host key", hiddenSFTP, changedHostKey, noSession(hiddenSFTP, closed), "ssh: Host key verification failed."},
		{"nobody there", hiddenSFTP, "ssh: connect to host nas.example.com port 22: Connection refused\n",
			"Fatal: Fatal: create repository at " + hiddenSFTP.Location("web-1") + " failed: unable to start the sftp session, error: error receiving version packet from server: " + closed,
			"ssh: connect to host [redacted] port 22: Connection refused"},
		{"a name that is gone", hiddenSFTP, "ssh: Could not resolve hostname nas.example.com: Name or service not known\n", noSession(hiddenSFTP, closed),
			"ssh: Could not resolve hostname [redacted]: Name or service not known"},
		{"no answer", hiddenSFTP, "Connection timed out during banner exchange\nConnection to nas.example.com port 22 timed out\n", noSession(hiddenSFTP, closed),
			"ssh: Connection to [redacted] port 22 timed out"},
		{"an old server", hiddenSFTP, "Unable to negotiate with 203.0.113.7 port 22: no matching host key type found. Their offer: ssh-rsa\n", noSession(hiddenSFTP, closed),
			"ssh: Unable to negotiate with [redacted] port 22: no matching host key type found. Their offer: ssh-rsa"},
		{"no sftp on the server", hiddenSFTP, "subsystem request failed on channel 0\n", noSession(hiddenSFTP, closed), "ssh: subsystem request failed on channel 0"},
		{"an account without a shell", hiddenSFTP, "", noSession(hiddenSFTP, noise),
			"Fatal: unable to open repository at [redacted]: unable to start the sftp session, error: error receiving version packet from server: packet too long"},
		{"an account without a shell, after a warning", hiddenSFTP, weakAlgorithms, noSession(hiddenSFTP, noise),
			"Fatal: unable to open repository at [redacted]: unable to start the sftp session, error: error receiving version packet from server: packet too long"},
		{"an account whose shell says nothing", hiddenSFTP, weakAlgorithms, noSession(hiddenSFTP, closed),
			"Fatal: unable to open repository at [redacted]: unable to start the sftp session, error: error receiving version packet from server: server unexpectedly closed connection: unexpected EOF"},
		{"a session that ended later", hiddenSFTP, "Connection to nas.example.com closed by remote host.\n", "Fatal: unable to save snapshot: connection lost",
			"Fatal: unable to save snapshot: connection lost"},
	} {
		t.Run(c.name, func(t *testing.T) {
			asJSON, err := json.Marshal(map[string]any{"message_type": "exit_error", "code": 1, "message": c.stderr})
			if err != nil {
				t.Fatal(err)
			}
			for _, stderr := range []string{c.stderr, string(asJSON)} {
				for how, cause := range causes(t, c.target, c.ssh, banner+stderr+"\n") {
					if cause != c.want {
						t.Errorf("%s of %q: cause %q\nwant %q", how, stderr, cause, c.want)
					}
				}
			}
		})
	}
}
