package backups

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/platform"
)

// sshPath is the ssh client restic's sftp backend runs.
const sshPath = "/usr/bin/ssh"

// agentRuntimeDir holds the 0700 directories of SFTP files for calls that
// run outside a unit with its own runtime directory.
const agentRuntimeDir = "/run/darkpanel-agent"

// Seams for tests.
var (
	statSSH     = os.Stat
	runtimeBase = func() string {
		// systemd sets RUNTIME_DIRECTORY for a unit with RuntimeDirectory=,
		// as the agent's is. Several are colon-separated.
		if d, _, _ := strings.Cut(os.Getenv("RUNTIME_DIRECTORY"), ":"); d != "" {
			return d
		}
		return agentRuntimeDir
	}
)

// resticCtx is one repository as restic reaches it: the pinned binary, the
// recorded location, the secret environment, and for an sftp location the
// target and private key written to files for each call.
type resticCtx struct {
	exec     core.Runner
	bin      string
	location string
	env      map[string]string
	sftp     *controller.Target
	key      string
	// runtime is where the SFTP files of each call go, in a directory of
	// their own: that of the unit a run or restore has; runtimeBase() when
	// empty.
	runtime string
	// hides is the destination whose settings no cause shows; nil for a
	// caller that may see them.
	hides *controller.Target
}

// newResticCtx ensures the pinned restic and builds the context for the
// repository at location of the destination t, with the repository password
// and the destination's secret (S3 secret key, B2 application key or SFTP
// private key).
func newResticCtx(ctx context.Context, env core.Env, t controller.Target, location, password, secret string) (resticCtx, error) {
	if env.Tools == nil {
		return resticCtx{}, errors.New("backups: no tool installer")
	}
	bin, err := env.Tools.Ensure(ctx, "restic")
	switch {
	case err != nil && ctx.Err() != nil:
		// A call that waited for another one's download has nothing but
		// the context's error, which tells the operator no reason.
		return resticCtx{}, errcode.Wrap(errcode.DeadlineExceeded, err, "restic was not downloaded to this host in time; try again")
	case err != nil:
		return resticCtx{}, err
	}
	return resticCtxFor(env.Exec, bin, t, location, password, secret), nil
}

func resticCtxFor(exec core.Runner, bin string, t controller.Target, location, password, secret string) resticCtx {
	rc := resticCtx{exec: exec, bin: bin, location: location, env: map[string]string{"RESTIC_PASSWORD": password}, hides: &t}
	switch t.Kind {
	case controller.KindS3, controller.KindB2:
		rc.env["AWS_ACCESS_KEY_ID"] = t.AccessKey()
		rc.env["AWS_SECRET_ACCESS_KEY"] = secret
	case controller.KindSFTP:
		tt := t
		rc.sftp, rc.key = &tt, secret
	}
	return rc
}

// resticExit is a restic call that exited non-zero; Stderr is redacted of
// every secret environment value by the runner, and SSH is what ssh logged for an
// sftp location. Both still tell where the repository is, which said leaves out.
type resticExit struct {
	Code     int
	Stderr   string
	SSH      string
	location string
	hides    *controller.Target
}

// output is all that the call said, ssh first.
func (e *resticExit) output() string { return e.SSH + e.Stderr }

func (e *resticExit) Error() string {
	return fmt.Sprintf("restic exited %d: %s", e.Code, strings.TrimSpace(e.output()))
}

// said is what restic or ssh gives as the reason, for a run record, a change's
// error or a log, which every reader of the host may see.
func (e *resticExit) said() string {
	text := e.sshReason()
	if text == "" && e.Code < 0 && strings.TrimSpace(e.Stderr) == "" {
		return "restic was killed before it ended, as when the host runs out of memory"
	}
	if text == "" {
		text = lastMessage(e.Stderr, e.location)
	}
	if e.hides == nil {
		return text
	}
	text = settingsOf(*e.hides, e.location).ReplaceAllString(text, "[redacted]")
	text = dialled.ReplaceAllString(text, "${1}${2}[redacted]${3}")
	// ssh names the user and the server before it says what they refused.
	return strings.Replace(text, "ssh: [redacted]: ", "ssh: ", 1)
}

// sshReason is why ssh got restic no session, the last line it logged, and "" when
// it did get one. restic itself then only ends on a connection that was closed.
func (e *resticExit) sshReason() string {
	lines := strings.Split(strings.TrimSpace(e.SSH), "\n")
	last := lines[len(lines)-1]
	if last == "" || !strings.Contains(e.Stderr, "unable to start the sftp session") {
		return ""
	}
	return "ssh: " + strings.TrimPrefix(last, "ssh: ")
}

// sshLog is what ssh logged to the file at path, except for its warnings about a
// server's algorithms: they begin with "** " and end no session.
func sshLog(path string) string {
	raw, _ := os.ReadFile(path) //nolint:gosec // G304: a file in a directory of the module's own
	var said strings.Builder
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimRight(line, "\r\n"); !strings.HasPrefix(line, "** ") {
			said.WriteString(line + "\n")
		}
	}
	return said.String()
}

// settingsOf matches the location and what it is made of, the settings of
// destination t, each as whole words: a bucket of one letter is not cut out
// of other words, and a base path of / alone is no word.
func settingsOf(t controller.Target, location string) *regexp.Regexp {
	name := path.Base(location)
	values := []string{location, t.Bucket, t.Prefix, t.Host, t.BasePath}
	if t.Prefix != "" {
		values = append(values, path.Join(t.Prefix, name))
	}
	if t.Host != "" {
		values = append(values, t.User+"@"+t.Host, path.Join(t.BasePath, name))
	}
	if u, err := url.Parse(strings.TrimPrefix(t.Base(), "s3:")); err == nil {
		values = append(values, u.Host, u.Hostname())
	}
	// The first alternative that matches wins, and a longer value may hold
	// a shorter one.
	slices.SortFunc(values, func(a, b string) int { return len(b) - len(a) })
	word := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	var words []string
	for _, v := range values {
		if !strings.ContainsFunc(v, word) {
			continue
		}
		w := regexp.QuoteMeta(v)
		if word(rune(v[0])) {
			w = `\b` + w
		}
		if word(rune(v[len(v)-1])) {
			w += `\b`
		}
		words = append(words, w)
	}
	return regexp.MustCompile(`(?i)` + strings.Join(words, "|"))
}

// dialled matches the other words that tell where a repository is: a URL,
// and a name or address that restic or ssh looks up, dials or is shown. They
// need not be the settings' own: an S3 endpoint answers under other names,
// and every name has an address.
var dialled = lazyregexp.New(`(?i)https?://[^\s"']*[^\s"':]|` +
	`(\b(?:lookup|(?:dial|read|write) (?:tcp|udp)[46]?|resolve hostname) )\S*[^\s:]|` +
	`(\bcertificate is valid for ).*|` +
	`\S+( port [0-9]+\b)`)

// resticCut is a restic call its context ended. Stderr is what restic had
// printed by then, redacted as a resticExit's.
type resticCut struct {
	err    error
	Stderr string
}

func (e *resticCut) Error() string { return e.err.Error() }
func (e *resticCut) Unwrap() error { return e.err }

// restic's exit codes for a missing repository and a wrong password
// (restic 0.17 and later).
const (
	resticNoRepo        = 10
	resticWrongPassword = 12
)

// noRepository reports whether err says no repository is at the location.
func noRepository(err error) bool {
	var x *resticExit
	return errors.As(err, &x) && (x.Code == resticNoRepo ||
		strings.Contains(x.Stderr, "Is there a repository at the following location?") ||
		strings.Contains(x.Stderr, "repository does not exist"))
}

// wrongPassword reports whether err says the password opens no key.
func wrongPassword(err error) bool {
	var x *resticExit
	return errors.As(err, &x) && (x.Code == resticWrongPassword || strings.Contains(x.Stderr, "wrong password or no key found"))
}

// resticRun runs restic with args and the repository's global options and
// answers its stdout; a non-zero exit is a *resticExit, and a call its
// context ended after restic printed something a *resticCut.
func resticRun(ctx context.Context, rc resticCtx, args ...string) ([]byte, error) {
	var out []byte
	err := rc.with(func(full []string) error {
		res, err := rc.exec.Run(ctx, core.Cmd{Path: rc.bin, Args: full, Env: rc.env})
		if err != nil {
			if ctx.Err() != nil && len(res.Stderr) > 0 {
				return &resticCut{err: err, Stderr: string(res.Stderr)}
			}
			return err
		}
		if res.ExitCode != 0 {
			return rc.exit(res.ExitCode, string(res.Stderr))
		}
		out = res.Stdout
		return nil
	}, args)
	return out, err
}

// resticPipe runs restic with args, streaming stdin and stdout; a non-zero
// exit is a *resticExit.
func resticPipe(ctx context.Context, rc resticCtx, stdin io.Reader, stdout io.Writer, args ...string) error {
	return rc.with(func(full []string) error {
		err := rc.exec.Pipe(ctx, core.Cmd{Path: rc.bin, Args: full, Env: rc.env}, stdin, stdout)
		var s *platform.StreamExit
		if errors.As(err, &s) {
			return rc.exit(s.Code, s.Stderr)
		}
		return err
	}, args)
}

func (rc resticCtx) exit(code int, stderr string) error {
	return &resticExit{Code: code, Stderr: stderr, location: rc.location, hides: rc.hides}
}

// with calls run with args followed by the global options. For an sftp
// location it first writes the key and known_hosts files, 0600 in a new
// 0700 directory, and removes them when run returns. A resticExit is given what
// ssh logged there.
func (rc resticCtx) with(run func(full []string) error, args []string) error {
	full := append(append([]string{}, args...), "--repo", rc.location, "--cache-dir", platform.ResticCacheDir)
	if rc.sftp == nil {
		return run(full)
	}
	if _, err := statSSH(sshPath); err != nil {
		return errcode.New(errcode.BackupsSSHMissing, "this host has no "+sshPath+", which SFTP destinations need")
	}
	base := rc.runtime
	if base == "" {
		base = runtimeBase()
	}
	dir, err := os.MkdirTemp(base, "backups-sftp-")
	if err != nil {
		return fmt.Errorf("backups: make the SFTP file directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: a directory needs its search bit; only root reads it
		return fmt.Errorf("backups: make the SFTP file directory: %w", err)
	}
	key, known, log := filepath.Join(dir, "key"), filepath.Join(dir, "known_hosts"), filepath.Join(dir, "ssh.log")
	if err := os.WriteFile(key, []byte(rc.key), 0o600); err != nil {
		return fmt.Errorf("backups: write the SFTP key: %w", err)
	}
	if err := os.WriteFile(known, []byte(rc.sftp.KnownHosts+"\n"), 0o600); err != nil {
		return fmt.Errorf("backups: write the SFTP known_hosts: %w", err)
	}
	t := rc.sftp
	// restic starts ssh in a process group of its own, which ending restic does
	// not end. Without ConnectTimeout an ssh whose server never answers stays, and
	// without ServerAlive one whose server falls silent later: restic would wait for
	// it until the plan's timeout, with containers stopped.
	// ssh logs to a file: restic passes on what it prints, but mixed with the
	// server's banner, and loses the last line when it exits first.
	command := "sftp.command=ssh -F /dev/null " + t.User + "@" + t.Host + " -p " + strconv.Itoa(t.Port) +
		" -i " + key + " -E " + log + " -o IdentitiesOnly=yes -o BatchMode=yes -o ConnectTimeout=30 -o ServerAliveInterval=60 -o ServerAliveCountMax=5 -o StrictHostKeyChecking=yes -o UserKnownHostsFile=" + known +
		" -s sftp"
	err = run(append(full, "-o", command))
	var x *resticExit
	if errors.As(err, &x) {
		x.SSH = sshLog(log)
	}
	return err
}
