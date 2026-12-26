package stacks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // G505: the hash OpenSSH's known_hosts uses
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform"
)

// sshPath is the ssh client git runs for an SSH repository.
const sshPath = "/usr/bin/ssh"

// agentRuntimeDir holds the SSH files of git calls the agent makes itself.
const agentRuntimeDir = "/run/darkpanel-agent"

// runtimeBase is where a git call's SSH files go: the unit's runtime
// directory in a task unit, which systemd names in RUNTIME_DIRECTORY,
// otherwise the agent's.
func runtimeBase() string {
	if d, _, _ := strings.Cut(os.Getenv("RUNTIME_DIRECTORY"), ":"); d != "" {
		return d
	}
	return agentRuntimeDir
}

// gitConfig is the configuration of every git call (spec 4), passed as
// GIT_CONFIG_KEY_<i> and GIT_CONFIG_VALUE_<i> in this order: no hooks, no
// symlinks in a checkout, only the https and ssh transports, no
// submodules and no redirects.
var gitConfig = [][2]string{
	{"core.hooksPath", "/dev/null"},
	{"core.symlinks", "false"},
	{"protocol.allow", "never"},
	{"protocol.https.allow", "always"},
	{"protocol.ssh.allow", "always"},
	{"submodule.recurse", "false"},
	{"http.followRedirects", "false"},
}

// stackCtx is one stack's repository as git reaches it.
type stackCtx struct {
	exec  core.Runner
	lstat func(string) (fs.FileInfo, error)
	// runtime is where the files of one call go, in a directory of their
	// own; runtimeBase() when empty.
	runtime string
	// dir is the checkout.
	dir  string
	url  string
	repo repoURL
	// https is set for a stack whose auth is token and that has credentials.
	https *httpsCredentials
	// key is the deploy key of an SSH repository.
	key []byte
	// knownHosts is the line the operator pasted, and hostKey the one ssh
	// recorded on the first use without it.
	knownHosts, hostKey string
	// learned, when set, receives the known_hosts line ssh recorded during
	// a call that accepted the server's key on first use.
	learned *string

	// The stack as a deploy runs it: its name and branch, whether the
	// untrusted stack policy is off for it, its Compose files relative to
	// dir, its Compose project, its data directory and the module's tree.
	name, branch string
	trusted      bool
	files        []string
	// commit, when set, is the one whose files are gone again once its check
	// failed: a plan and the check before an undo remove their extract, and a
	// deploy checks the previous commit out again.
	commit  string
	project update.Project
	dataDir string
	tree    core.TreeFiles
	// readFile is, with lstat, what engine.CheckComposeRun reads the host
	// with; resolved checks a resolved configuration, CheckResolved when
	// nil.
	readFile func(string) ([]byte, error)
	resolved func(cfg []byte, repoDir, dataDir string) []Violation
	// env, when set, is the .env file a plan or the check before an undo gives
	// Compose: an apply or an undo writes this one from the stored values first,
	// whatever is on the host.
	env []byte
	// configTimeout, when set, replaces the constant.
	configTimeout time.Duration
	// unset, when set, gets the names of the variables that a config used and
	// found neither a value nor a default for.
	unset *[]string
}

func (st stackCtx) checkResolved(cfg []byte, repoDir, dataDir string) []Violation {
	if st.resolved != nil {
		return st.resolved(cfg, repoDir, dataDir)
	}
	return CheckResolved(cfg, repoDir, dataDir)
}

// gitError is a git call that exited non-zero, with its stderr.
type gitError struct {
	verb   string
	stderr string
}

func (e *gitError) Error() string { return "git " + e.verb + " failed: " + lastLines(e.stderr, 4) }

// gitEnv is the environment of every git call, the HTTPS token's header
// included as the one secret value.
func gitEnv(st stackCtx) map[string]string {
	env := map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_TERMINAL_PROMPT": "0"}
	for i, kv := range gitConfig {
		env["GIT_CONFIG_KEY_"+strconv.Itoa(i)] = kv[0]
		env["GIT_CONFIG_VALUE_"+strconv.Itoa(i)] = kv[1]
	}
	n := len(gitConfig)
	if st.https != nil {
		// Scoped to the stack's URL, and redirects are off, so the header
		// goes to no other server.
		env["GIT_CONFIG_KEY_"+strconv.Itoa(n)] = "http." + st.url + ".extraHeader"
		env["GIT_CONFIG_VALUE_"+strconv.Itoa(n)] = "Authorization: Basic " + basicAuth(st.https)
		n++
	}
	env["GIT_CONFIG_COUNT"] = strconv.Itoa(n)
	return env
}

func basicAuth(c *httpsCredentials) string {
	return base64.StdEncoding.EncodeToString([]byte(c.User + ":" + c.Token))
}

// sshHost is how known_hosts names the repository's server: host, or
// [host]:port off port 22. ssh writes a name in lower case and an address in
// its short form, however the URL spells them.
func (u repoURL) sshHost() string {
	host, port := strings.ToLower(u.Host), "22"
	if a, err := netip.ParseAddr(host); err == nil {
		host = a.String()
	}
	if n, err := strconv.Atoi(u.Port); err == nil {
		port = strconv.Itoa(n)
	}
	return knownhosts.Normalize(net.JoinHostPort(host, port))
}

// namedIn reports whether ssh finds the repository's server in hosts, the host
// field of a known_hosts line. Off port 22 it looks for [host]:port and then
// for the host alone.
func (u repoURL) namedIn(hosts []string) bool {
	return namesHost(hosts, u.sshHost()) || namesHost(hosts, repoURL{Host: u.Host}.sshHost())
}

// namesHost reports whether ssh reads host, as sshHost gives it, in the host
// field of a known_hosts line: one hashed name, or patterns with * and ?, of
// which one after ! rules out what it matches.
func namesHost(hosts []string, host string) bool {
	if strings.HasPrefix(hosts[0], "|") {
		return len(hosts) == 1 && hashes(hosts[0], host)
	}
	named := false
	for _, h := range hosts {
		pattern, negated := strings.CutPrefix(strings.ToLower(h), "!")
		if ok, _ := path.Match(hostPattern.Replace(pattern), host); !ok {
			continue
		}
		if negated {
			return false
		}
		named = true
	}
	return named
}

// hostPattern makes a known_hosts pattern one of path.Match, where brackets
// and backslashes mean something too.
var hostPattern = strings.NewReplacer(`\`, `\\`, `[`, `\[`)

// hashes reports whether entry, |1|<salt>|<hash>, is host's name as
// HashKnownHosts writes it.
func hashes(entry, host string) bool {
	parts := strings.Split(entry, "|")
	if len(parts) != 4 || parts[1] != "1" {
		return false
	}
	salt, err := base64.StdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	mac := hmac.New(sha1.New, salt)
	mac.Write([]byte(host))
	return parts[3] == base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// coversHost reports whether every line of known names host and holds a
// key, so ssh can check the server against it.
func coversHost(known, host string) bool {
	rest := []byte(known)
	found := false
	for len(bytes.TrimSpace(rest)) > 0 {
		marker, hosts, _, _, next, err := ssh.ParseKnownHosts(rest)
		if err != nil || marker != "" {
			return false
		}
		named := false
		for _, h := range hosts {
			named = named || h == host
		}
		if !named {
			return false
		}
		found, rest = true, next
	}
	return found
}

// hostKeyFingerprint is the SHA256 fingerprint of the first key of a
// known_hosts line, empty when there is none.
func hostKeyFingerprint(known string) string {
	_, _, key, _, _, err := ssh.ParseKnownHosts([]byte(known))
	if err != nil {
		return ""
	}
	return ssh.FingerprintSHA256(key)
}

// hostKeyCheck is the known_hosts file and the StrictHostKeyChecking mode
// of a call: the pasted line, else the line recorded for the server on its
// first use, both checked strictly; with neither, ssh accepts the key the
// server shows and records it.
func (st stackCtx) hostKeyCheck() (known, mode string) {
	switch {
	case st.knownHosts != "":
		return st.knownHosts + "\n", "yes"
	case st.hostKey != "" && coversHost(st.hostKey, st.repo.sshHost()):
		return st.hostKey + "\n", "yes"
	}
	return "", "accept-new"
}

// callDir makes the directory for the files of one call, such as a key: only
// root reads it, and it is kept in memory. The caller removes it.
func (st stackCtx) callDir(kind string) (string, error) {
	base := st.runtime
	if base == "" {
		base = runtimeBase()
	}
	dir, err := os.MkdirTemp(base, "stacks-"+kind+"-")
	if err != nil {
		return "", fmt.Errorf("stacks: make the %s file directory: %w", kind, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: a directory needs its search bit; only root reads it
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("stacks: make the %s file directory: %w", kind, err)
	}
	return dir, nil
}

// gitRun runs git with args in st's environment and returns its stdout. For
// an SSH repository it writes the deploy key and known_hosts files, 0600 in
// a new 0700 directory, for this call only.
func gitRun(ctx context.Context, st stackCtx, args ...string) ([]byte, error) {
	cmd := core.Cmd{Path: platform.GitPath, Args: args, Env: gitEnv(st), MaxMemory: gitMemory(args)}
	if !st.repo.SSH {
		return st.run(ctx, cmd)
	}
	if _, err := st.lstat(sshPath); err != nil {
		return nil, errcode.New(errcode.StacksSSHMissing, "this host has no "+sshPath+", which SSH repositories need")
	}
	dir, err := st.callDir("git")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	key, knownFile := filepath.Join(dir, "key"), filepath.Join(dir, "known_hosts")
	known, mode := st.hostKeyCheck()
	if err := os.WriteFile(key, st.key, 0o600); err != nil {
		return nil, fmt.Errorf("stacks: write the deploy key: %w", err)
	}
	if err := os.WriteFile(knownFile, []byte(known), 0o600); err != nil {
		return nil, fmt.Errorf("stacks: write known_hosts: %w", err)
	}
	cmd.Env["GIT_SSH_COMMAND"] = "ssh -F /dev/null -i " + key + " -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile=" +
		knownFile + " -o StrictHostKeyChecking=" + mode
	out, err := st.run(ctx, cmd)
	if mode == "accept-new" && st.learned != nil {
		// The key is trusted from the first connection on, whether or not
		// the call then succeeded: a clone refused for a deploy key not yet
		// added still met the server.
		if b, rerr := os.ReadFile(knownFile); rerr == nil && coversHost(string(b), st.repo.sshHost()) { //nolint:gosec // G304: the call's own file
			*st.learned = strings.TrimSpace(string(b))
		}
	}
	return out, err
}

// gitVerb is the git command of args.
func gitVerb(args []string) string {
	if args[0] == "-C" && len(args) > 2 {
		return args[2]
	}
	return args[0]
}

func (st stackCtx) run(ctx context.Context, cmd core.Cmd) ([]byte, error) {
	res, err := st.exec.Run(ctx, cmd)
	if err == nil && res.ExitCode == 0 {
		return res.Stdout, nil
	}
	verb := gitVerb(cmd.Args)
	if err != nil {
		return nil, fmt.Errorf("stacks: git %s: %w", verb, err)
	}
	return nil, &gitError{verb: verb, stderr: st.scrub(string(res.Stderr))}
}

// scrub takes the HTTPS token out of git's stderr in every form it was
// handed over, beside the runner's own redaction of the whole header.
func (st stackCtx) scrub(s string) string {
	if st.https == nil {
		return s
	}
	for _, secret := range []string{basicAuth(st.https), st.https.Token} {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[redacted]")
		}
	}
	return s
}

// lastLines is the last n non-empty lines of out, joined by "; ".
func lastLines(out string, n int) string {
	var lines []string
	for l := range strings.SplitSeq(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "; ")
}

// tryLockStack takes the stack's mutex, a flock on its directory, without
// waiting: ok is false while another holder has it. A flock serialises the
// git calls of the agent and of task units alike.
func tryLockStack(dir string) (unlock func(), ok bool, err error) {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0) //nolint:gosec // G304: the stack's own directory
	if err != nil {
		return nil, false, fmt.Errorf("stacks: open %s: %w", dir, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("stacks: lock %s: %w", dir, err)
	}
	return func() { _ = f.Close() }, true, nil
}
