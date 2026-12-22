package stacks

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
)

//nolint:gosec // G101: test values
const (
	gitCheckoutDir = "/var/lib/darkpanel-data/stacks/shop/repo"
	tokenURL       = "https://git.example.com/a/shop.git"
	gitTokenUser   = "deployer"
	gitToken       = "ghp_s3cretT0ken"
)

// wantConfig is the configuration every git call carries, in its order.
var wantConfig = [][2]string{
	{"core.hooksPath", "/dev/null"},
	{"core.symlinks", "false"},
	{"protocol.allow", "never"},
	{"protocol.https.allow", "always"},
	{"protocol.ssh.allow", "always"},
	{"submodule.recurse", "false"},
	{"http.followRedirects", "false"},
}

func wantGitEnv(extra map[string]string) map[string]string {
	want := map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_TERMINAL_PROMPT": "0"}
	for i, kv := range wantConfig {
		want["GIT_CONFIG_KEY_"+strconv.Itoa(i)] = kv[0]
		want["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] = kv[1]
	}
	want["GIT_CONFIG_COUNT"] = "7"
	maps.Copy(want, extra)
	return want
}

func mustRepo(t *testing.T, url string) repoURL {
	t.Helper()
	u, err := parseRepoURL(url)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// pathRunner runs a call of from as a call of to: the production git rule
// on a stand-in program.
type pathRunner struct {
	core.Runner
	from, to string
}

func (p pathRunner) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	if cmd.Path == p.from {
		cmd.Path = p.to
	}
	return p.Runner.Run(ctx, cmd)
}

func TestGitEnvironment(t *testing.T) {
	ctx := context.Background()
	args := []string{"-C", gitCheckoutDir, "rev-parse", "HEAD"}

	t.Run("without a token", func(t *testing.T) {
		run := &fakeRunner{}
		st := stackCtx{exec: run, dir: gitCheckoutDir, url: tokenURL, repo: mustRepo(t, tokenURL)}
		if _, err := gitRun(ctx, st, args...); err != nil {
			t.Fatal(err)
		}
		if len(run.calls) != 1 || !maps.Equal(run.calls[0].Env, wantGitEnv(nil)) {
			t.Fatalf("env = %v, want %v", run.calls[0].Env, wantGitEnv(nil))
		}
		if run.calls[0].Path != platform.GitPath || strings.Join(run.calls[0].Args, " ") != strings.Join(args, " ") {
			t.Errorf("ran %s %q, want %s %q", run.calls[0].Path, run.calls[0].Args, platform.GitPath, args)
		}
	})

	t.Run("with a token", func(t *testing.T) {
		run := &fakeRunner{}
		st := stackCtx{exec: run, dir: gitCheckoutDir, url: tokenURL, repo: mustRepo(t, tokenURL),
			https: &httpsCredentials{User: gitTokenUser, Token: gitToken}}
		if _, err := gitRun(ctx, st, args...); err != nil {
			t.Fatal(err)
		}
		header := "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(gitTokenUser+":"+gitToken))
		want := wantGitEnv(map[string]string{
			"GIT_CONFIG_COUNT": "8", "GIT_CONFIG_KEY_7": "http." + tokenURL + ".extraHeader", "GIT_CONFIG_VALUE_7": header,
		})
		if !maps.Equal(run.calls[0].Env, want) {
			t.Fatalf("env = %v, want %v", run.calls[0].Env, want)
		}
		for _, a := range run.calls[0].Args {
			if strings.Contains(a, gitToken) || strings.Contains(a, base64.StdEncoding.EncodeToString([]byte(gitTokenUser+":"+gitToken))) {
				t.Errorf("argument %q carries the token", a)
			}
		}
	})

	t.Run("stderr redacted", func(t *testing.T) {
		var rule platform.ExecRule
		for _, r := range platform.ProductionRules() {
			if r.Path == platform.GitPath {
				rule = r
			}
		}
		script := filepath.Join(t.TempDir(), "git")
		body := "#!/bin/sh\necho \"fatal: header $GIT_CONFIG_VALUE_7 protocol $GIT_CONFIG_VALUE_2 global $GIT_CONFIG_GLOBAL\" >&2\nexit 128\n"
		if err := os.WriteFile(script, []byte(body), 0o700); err != nil { //nolint:gosec // G306: the stand-in must run
			t.Fatal(err)
		}
		rule.Path = script
		st := stackCtx{exec: pathRunner{Runner: platform.NewRunner([]platform.ExecRule{rule}), from: platform.GitPath, to: script},
			dir: gitCheckoutDir, url: tokenURL, repo: mustRepo(t, tokenURL), https: &httpsCredentials{User: gitTokenUser, Token: gitToken}}
		_, err := gitRun(ctx, st, args...)
		var ge *gitError
		if !errors.As(err, &ge) {
			t.Fatalf("err = %v, want a git failure", err)
		}
		msg := err.Error()
		if strings.Contains(msg, gitToken) || strings.Contains(msg, base64.StdEncoding.EncodeToString([]byte(gitTokenUser+":"+gitToken))) ||
			!strings.Contains(msg, "[redacted]") {
			t.Errorf("error %q shows the token or no [redacted]", msg)
		}
		if !strings.Contains(msg, "protocol never") || !strings.Contains(msg, "global /dev/null") {
			t.Errorf("error %q hides the plain values", msg)
		}
	})
}

// committer is the environment of a person who commits.
var committer = map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_AUTHOR_NAME": "a", "GIT_AUTHOR_EMAIL": "a@example.com",
	"GIT_COMMITTER_NAME": "a", "GIT_COMMITTER_EMAIL": "a@example.com"}

// machineGit runs the machine's git in dir and answers what it printed.
func machineGit(t *testing.T, dir string, env map[string]string, args ...string) string {
	t.Helper()
	cmd := exec.Command(platform.GitPath, append([]string{"-C", dir}, args...)...) //nolint:gosec // G204: a test's own arguments
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + dir}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %q: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// The settings of a git call, tried with the machine's git: a checkout runs no
// hook and writes a symlink as a plain file that holds its target.
func TestCheckoutRunsNoHookAndMakesNoLink(t *testing.T) {
	if _, err := os.Stat(platform.GitPath); err != nil {
		t.Skip("this machine has no " + platform.GitPath)
	}
	dir, marker := t.TempDir(), filepath.Join(t.TempDir(), "hook-ran")
	git := func(env map[string]string, args ...string) string {
		t.Helper()
		return machineGit(t, dir, env, args...)
	}
	git(committer, "init", "--quiet")
	link := filepath.Join(dir, "link")
	if err := os.Symlink("/etc/passwd", link); err != nil {
		t.Fatal(err)
	}
	git(committer, "add", "link")
	git(committer, "commit", "--quiet", "-m", "a link")
	commit := git(committer, "rev-parse", "HEAD")
	hook := filepath.Join(dir, ".git", "hooks", "post-checkout")
	if err := os.MkdirAll(filepath.Dir(hook), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho ran > "+marker+"\n"), 0o700); err != nil { //nolint:gosec // G306: a hook must run
		t.Fatal(err)
	}
	checkedOutAs := func(env map[string]string) (mode fs.FileMode, hookRan bool) {
		t.Helper()
		_, _ = os.Remove(link), os.Remove(marker)
		git(env, "checkout", "--force", "--detach", commit)
		info, err := os.Lstat(link)
		if err != nil {
			t.Fatal(err)
		}
		_, err = os.Stat(marker)
		return info.Mode(), err == nil
	}

	// Without the settings the same checkout does both.
	if mode, ran := checkedOutAs(committer); mode&fs.ModeSymlink == 0 || !ran {
		t.Fatalf("a plain checkout made mode %v and ran the hook: %t; want a link and the hook, or this test shows nothing", mode, ran)
	}
	mode, ran := checkedOutAs(gitEnv(stackCtx{}))
	if ran {
		t.Error("the checkout ran a hook of the repository")
	}
	if b, err := os.ReadFile(link); !mode.IsRegular() || err != nil || string(b) != "/etc/passwd" { //nolint:gosec // G304: the test's own file
		t.Errorf("the committed link is %v holding %q (%v), want a plain file that holds its target", mode, b, err)
	}
}

// The policy writes over the Compose files of a checkout. A checkout of the
// commit it holds, as a deploy of the same commit is, puts them back.
func TestCheckoutPutsBackWhatWasWrittenOver(t *testing.T) {
	if _, err := os.Stat(platform.GitPath); err != nil {
		t.Skip("this machine has no " + platform.GitPath)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "compose.yaml")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	machineGit(t, dir, committer, "init", "--quiet")
	write(webCompose)
	machineGit(t, dir, committer, "add", "compose.yaml")
	machineGit(t, dir, committer, "commit", "--quiet", "-m", "a stack")
	commit := machineGit(t, dir, committer, "rev-parse", "HEAD")
	write(checkedHeader)
	machineGit(t, dir, gitEnv(stackCtx{}), "checkout", "--force", "--detach", commit)
	if b, err := os.ReadFile(file); err != nil || string(b) != webCompose { //nolint:gosec // G304: the test's own file
		t.Errorf("after the checkout the file holds %q (%v), want the committed text", b, err)
	}
}

// hostLine is a known_hosts line of a new ed25519 key for host.
func hostLine(t *testing.T, host string) (line string, key ssh.PublicKey) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if key, err = ssh.NewPublicKey(pub); err != nil {
		t.Fatal(err)
	}
	return host + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))), key
}

// The names OpenSSH 10.0 records for a server on its first use. A line that is
// looked for under another name counts as none, and the next fetch accepts any
// key again.
func TestSSHHost(t *testing.T) {
	for url, want := range map[string]string{
		"git@git.example.com:a/b.git":              "git.example.com",
		"git@GitHub.com:a/b.git":                   "github.com",
		"ssh://git@GitHub.com:2222/a/b.git":        "[github.com]:2222",
		"ssh://git@git.example.com:22/a/b.git":     "git.example.com",
		"ssh://git@git.example.com:0022/a/b.git":   "git.example.com",
		"ssh://git@git.example.com:02222/a/b.git":  "[git.example.com]:2222",
		"git@192.0.2.4:a/b.git":                    "192.0.2.4",
		"ssh://git@[2001:db8::1]/a/b.git":          "2001:db8::1",
		"ssh://git@[2001:DB8:0:0::1]/a/b.git":      "2001:db8::1",
		"ssh://git@[2001:DB8:0:0::1]:2222/a/b.git": "[2001:db8::1]:2222",
		"ssh://git@[::FFFF:c000:0204]/a/b.git":     "::ffff:192.0.2.4",
	} {
		if got := mustRepo(t, url).sshHost(); got != want {
			t.Errorf("%s: %q, want %q", url, got, want)
		}
	}
}

// sshServerKey names the variable with the host key file of the server that
// TestSSHServerProcess is.
const sshServerKey = "DARKPANEL_TEST_SSH_SERVER_KEY"

// stdio is a connection over the process's stdin and stdout.
type stdio struct{ net.Conn }

func (stdio) Read(b []byte) (int, error)  { return os.Stdin.Read(b) }
func (stdio) Write(b []byte) (int, error) { return os.Stdout.Write(b) }
func (stdio) Close() error                { return nil }

// TestSSHServerProcess is not a test: ssh starts the test binary as its
// ProxyCommand, and gets an SSH server that lets nobody sign in.
func TestSSHServerProcess(t *testing.T) {
	file := os.Getenv(sshServerKey)
	if file == "" {
		return
	}
	private, err := os.ReadFile(file) //nolint:gosec // G304: the test's own file
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
		return nil, errors.New("nobody signs in here")
	}}
	config.AddHostKey(signer)
	_, _, _, _ = ssh.NewServerConn(stdio{}, config)
	os.Exit(0)
}

// The machine's ssh, called as git calls it, says in which lines it finds a
// server: it goes on to the sign-in then, and ends before it otherwise.
func TestSSHFindsTheServerInTheLine(t *testing.T) {
	if _, err := os.Stat(sshPath); err != nil {
		t.Skip("this machine has no " + sshPath)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	private, public, err := keyPair("")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "host_key")
	if err := os.WriteFile(keyFile, []byte(private), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ended := make([]string, len(knownHostsLines))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i, c := range knownHostsLines {
		u := mustRepo(t, c.url)
		run := &fakeRunner{gitRun: func(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
			command := cmd.Env["GIT_SSH_COMMAND"] + " -o ProxyCommand='" + self + " -test.run=^TestSSHServerProcess$'"
			if u.Port != "" {
				command += " -p " + u.Port
			}
			call := exec.CommandContext(ctx, "/bin/sh", "-c", command+" "+u.User+"@"+u.Host+" git-upload-pack") //nolint:gosec // G204: the test's own command
			call.Env = append(os.Environ(), sshServerKey+"="+keyFile)
			out, err := call.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				return core.CmdResult{}, errors.Join(errors.New("ssh signed in or did not run"), err)
			}
			return core.CmdResult{ExitCode: exit.ExitCode(), Stderr: out}, nil
		}}
		st := stackCtx{exec: run, runtime: dir, lstat: os.Lstat, repo: u, key: []byte(private), knownHosts: c.hosts + " " + public}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			_, err := gitRun(ctx, st, "fetch")
			if ended[i], err = fetchCode(ctx, err); err != nil {
				ended[i] = err.Error()
			}
		})
	}
	wg.Wait()
	for i, c := range knownHostsLines {
		if want := map[bool]string{true: fetchAuthFailed, false: fetchHostKeyMismatch}[c.found]; ended[i] != want {
			t.Errorf("%s with a line for %s: ssh ended as %s, want %s", c.url, c.hosts, ended[i], want)
		}
	}
}

// sshCall is what a git call over SSH saw of its key and known_hosts files.
type sshCall struct {
	command, dir, key, known    string
	dirMode, keyMode, knownMode fs.FileMode
}

func TestSSHCommand(t *testing.T) {
	ctx := context.Background()
	const url = "ssh://git@git.example.com:2222/a/shop.git"
	pasted, _ := hostLine(t, "[git.example.com]:2222")
	learned, _ := hostLine(t, "[git.example.com]:2222")
	elsewhere, _ := hostLine(t, "git.other.example")
	presented, presentedKey := hostLine(t, "[git.example.com]:2222")

	call := func(t *testing.T, st stackCtx, presents string) sshCall {
		t.Helper()
		var seen sshCall
		run := &fakeRunner{gitRun: func(_ context.Context, cmd core.Cmd) (core.CmdResult, error) {
			seen.command = cmd.Env["GIT_SSH_COMMAND"]
			fields := strings.Fields(seen.command)
			for i, f := range fields {
				if f == "-i" && i+1 < len(fields) {
					seen.dir = filepath.Dir(fields[i+1])
				}
			}
			info, err := os.Stat(seen.dir)
			if err != nil {
				t.Fatal(err)
			}
			seen.dirMode = info.Mode().Perm()
			for _, f := range []struct {
				name string
				body *string
				mode *fs.FileMode
			}{{"key", &seen.key, &seen.keyMode}, {"known_hosts", &seen.known, &seen.knownMode}} {
				b, err := os.ReadFile(filepath.Join(seen.dir, f.name)) //nolint:gosec // G304: the call's own directory
				if err != nil {
					t.Fatal(err)
				}
				info, _ := os.Stat(filepath.Join(seen.dir, f.name))
				*f.body, *f.mode = string(b), info.Mode().Perm()
			}
			if presents != "" && strings.Contains(seen.command, "StrictHostKeyChecking=accept-new") {
				// ssh records the key the server presented.
				if err := os.WriteFile(filepath.Join(seen.dir, "known_hosts"), []byte(presents+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			return core.CmdResult{}, nil
		}}
		st.exec, st.runtime, st.dir, st.url, st.repo = run, t.TempDir(), gitCheckoutDir, url, mustRepo(t, url)
		st.key = []byte("-----BEGIN OPENSSH PRIVATE KEY-----\nkey\n-----END OPENSSH PRIVATE KEY-----\n")
		st.lstat = func(string) (fs.FileInfo, error) { return nil, nil }
		if _, err := gitRun(ctx, st, "-C", gitCheckoutDir, "fetch", "--prune", "--no-tags", "--", url,
			"+refs/heads/main:refs/remotes/origin/main"); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(seen.dir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the call's directory %s is still there (%v)", seen.dir, err)
		}
		if !strings.HasPrefix(seen.dir, st.runtime+"/") {
			t.Errorf("the call's directory %s is not in the runtime directory %s", seen.dir, st.runtime)
		}
		if seen.dirMode != 0o700 || seen.keyMode != 0o600 || seen.knownMode != 0o600 {
			t.Errorf("modes: directory %o, key %o, known_hosts %o; want 700, 600, 600", seen.dirMode, seen.keyMode, seen.knownMode)
		}
		if seen.key != string(st.key) {
			t.Errorf("key file = %q, want the stack's key", seen.key)
		}
		return seen
	}
	command := func(dir, mode string) string {
		return "ssh -F /dev/null -i " + dir + "/key -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=" + dir +
			"/known_hosts -o StrictHostKeyChecking=" + mode
	}

	for _, tc := range []struct {
		name               string
		knownHosts, learnt string
		mode, file         string
	}{
		{"pasted line", pasted, "", "yes", pasted + "\n"},
		{"pasted line beside a learned one", pasted, learned, "yes", pasted + "\n"},
		{"learned on the first clone", "", learned, "yes", learned + "\n"},
		{"first clone", "", "", "accept-new", ""},
		{"learned for another host", "", elsewhere, "accept-new", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ""
			seen := call(t, stackCtx{knownHosts: tc.knownHosts, hostKey: tc.learnt, learned: &got}, presented)
			if want := command(seen.dir, tc.mode); seen.command != want {
				t.Errorf("GIT_SSH_COMMAND = %q, want %q", seen.command, want)
			}
			if seen.known != tc.file {
				t.Errorf("known_hosts = %q, want %q", seen.known, tc.file)
			}
			switch {
			case tc.mode == "accept-new" && got != presented:
				t.Errorf("learned %q, want the presented key %q", got, presented)
			case tc.mode == "yes" && got != "":
				t.Errorf("learned %q under strict checking, want nothing", got)
			}
		})
	}

	t.Run("fingerprint", func(t *testing.T) {
		if got, want := hostKeyFingerprint(presented), ssh.FingerprintSHA256(presentedKey); got != want {
			t.Errorf("fingerprint = %q, want %q", got, want)
		}
		if got := hostKeyFingerprint(""); got != "" {
			t.Errorf("fingerprint of nothing = %q, want none", got)
		}
	})

	t.Run("no ssh", func(t *testing.T) {
		run := &fakeRunner{}
		st := stackCtx{exec: run, runtime: t.TempDir(), dir: gitCheckoutDir, url: url, repo: mustRepo(t, url), key: []byte("k"),
			lstat: func(p string) (fs.FileInfo, error) {
				if p == "/usr/bin/ssh" {
					return nil, fs.ErrNotExist
				}
				return nil, nil
			}}
		_, err := gitRun(ctx, st, "-C", gitCheckoutDir, "rev-parse", "HEAD")
		if err == nil || errcode.From(err).Code != errcode.StacksSSHMissing {
			t.Errorf("err = %v, want %s", err, errcode.StacksSSHMissing)
		}
		if len(run.calls) != 0 {
			t.Errorf("ran %q without ssh", run.vectors())
		}
	})
}
