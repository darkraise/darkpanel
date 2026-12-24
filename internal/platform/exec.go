package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// maxOutput is the most a program may write to either stream.
const maxOutput = 4 << 20

// maxExecArg is the longest argument the runner passes on.
const maxExecArg = 4096

// environment is the base environment of every program; a rule adds its
// FixedEnv, a call the Env its rule allows, and nothing is inherited from the
// agent's own (ADR 0009).
var environment = []string{"PATH=" + fixedPath, "LANG=C.UTF-8", "LC_ALL=C.UTF-8"}

// fixedPath is the PATH of every program the agent runs, the console's
// shell included.
const fixedPath = "/usr/sbin:/usr/bin:/sbin:/bin"

var errOutputTooLarge = errors.New("output too large")

// ExecRule allows a program to run with the argument vectors Match accepts.
type ExecRule struct {
	Path  string                    // absolute, clean
	Match func(args []string) error // nil error: the vector is allowed
	// Stdin checks what a call of Run gives the program to read; nil leaves it
	// unchecked. Pipe refuses a rule that has one, because it does not know its
	// input before the program starts, and Stream gives none.
	Stdin func(stdin []byte) error
	// FixedEnv holds KEY=VALUE pairs appended to the base environment;
	// nothing else is inherited.
	FixedEnv []string
	// Env names the variables a call may set through core.Cmd.Env; their
	// values are left in the stderr the runner returns.
	Env []string
	// SecretEnv names the variables a call may set whose values are secrets:
	// every stderr text the runner returns has each value replaced by
	// [redacted]. A name in neither list is refused with exec.env_refused.
	SecretEnv []string
	// KeepTail keeps the last bytes of each stream, up to the rule's cap,
	// instead of cancelling the program: a mutating apt or dpkg run killed
	// for its output would leave dpkg interrupted.
	KeepTail bool
	// MaxOutput is the rule's cap on each stream; 0 means maxOutput. A rule
	// raises it only for a read whose full output it needs.
	MaxOutput int
}

// Runner is the core.Runner of the agent: it runs only programs a rule
// allows, by absolute path, with an argument vector a rule of that path
// accepts, and never through a shell.
type Runner struct {
	rules          map[string][]ExecRule
	defaultTimeout time.Duration // applied when the caller's context has no deadline
}

var _ core.Runner = (*Runner)(nil)

// NewRunner returns a runner for rules; several rules may share a path. A
// relative or unclean path, or a rule without Match, is a programming error
// and panics.
func NewRunner(rules []ExecRule) *Runner {
	r := &Runner{rules: map[string][]ExecRule{}, defaultTimeout: 30 * time.Second}
	for _, rule := range rules {
		if !filepath.IsAbs(rule.Path) || filepath.Clean(rule.Path) != rule.Path {
			panic(fmt.Sprintf("platform: exec rule path %q is not a clean absolute path", rule.Path))
		}
		if rule.Match == nil {
			panic(fmt.Sprintf("platform: exec rule for %s has no Match", rule.Path))
		}
		r.rules[rule.Path] = append(r.rules[rule.Path], rule)
	}
	return r
}

// match returns the environment of the first rule of path that allows args.
func (r *Runner) match(path string, args []string) ([]string, error) {
	rule, err := r.matchRule(path, args)
	if err != nil {
		return nil, err
	}
	return append(slices.Clone(environment), rule.FixedEnv...), nil
}

// callEnv returns the environment of cmd under rule and the values of its
// SecretEnv names. Its error names a refused variable, never a value.
func callEnv(rule ExecRule, cmd core.Cmd) (env, secrets []string, err error) {
	env = append(slices.Clone(environment), rule.FixedEnv...)
	for _, name := range slices.Sorted(maps.Keys(cmd.Env)) {
		value := cmd.Env[name]
		switch {
		case slices.Contains(rule.SecretEnv, name):
			if value != "" {
				secrets = append(secrets, value)
			}
		case slices.Contains(rule.Env, name):
		default:
			return nil, nil, errcode.New(errcode.ExecEnvRefused, fmt.Sprintf("%s: environment variable %s is not allowed", cmd.Path, name))
		}
		env = append(env, name+"="+value)
	}
	return env, secrets, nil
}

// redacted replaces a secret value in the stderr the runner returns.
var redacted = []byte("[redacted]")

// redactTail replaces each secret in a stream's kept bytes by [redacted] and
// returns at most limit bytes. When cut, the buffer lost its head, which may
// have split a secret: a leading run that ends any secret is dropped first,
// so no fragment survives.
func redactTail(buf []byte, limit int, cut bool, secrets []string) []byte {
	if len(secrets) == 0 {
		return buf
	}
	secrets = slices.Clone(secrets)
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	if cut {
		for _, s := range secrets {
			for k := len(s) - 1; k > 0; k-- {
				if bytes.HasPrefix(buf, []byte(s[len(s)-k:])) {
					buf = buf[k:]
					break
				}
			}
		}
	}
	for _, s := range secrets {
		buf = bytes.ReplaceAll(buf, []byte(s), redacted)
	}
	if len(buf) > limit {
		buf = buf[len(buf)-limit:]
	}
	return buf
}

// matchRule returns the first rule of path that allows args. Its errors name
// the path and an argument's position, never an argument, which may carry a
// secret.
func (r *Runner) matchRule(path string, args []string) (ExecRule, error) {
	rules, ok := r.rules[path]
	if !ok {
		return ExecRule{}, fmt.Errorf("platform: %s is not in the exec allowlist", path)
	}
	for i, a := range args {
		if len(a) > maxExecArg {
			return ExecRule{}, fmt.Errorf("platform: %s: argument %d is longer than %d bytes", path, i, maxExecArg)
		}
		if strings.ContainsFunc(a, unicode.IsControl) {
			return ExecRule{}, fmt.Errorf("platform: %s: argument %d contains a control character", path, i)
		}
	}
	for _, rule := range rules {
		if rule.Match(args) == nil {
			return rule, nil
		}
	}
	return ExecRule{}, fmt.Errorf("platform: %s: argument vector not allowed", path)
}

// cappedBuffer keeps at most limit bytes. When a program writes more, it
// cancels the run, or with keepTail drops the oldest bytes.
type cappedBuffer struct {
	buf      bytes.Buffer
	limit    int
	keepTail bool
	over     bool
	cut      bool // keepTail dropped bytes from the head
	cancel   context.CancelCauseFunc
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.keepTail {
		n := len(p)
		if n >= c.limit {
			c.cut = c.cut || n > c.limit || c.buf.Len() > 0
			c.buf.Reset()
			p = p[n-c.limit:]
		} else if drop := c.buf.Len() + n - c.limit; drop > 0 {
			c.cut = true
			c.buf.Next(drop)
		}
		c.buf.Write(p)
		return n, nil
	}
	if c.buf.Len()+len(p) > c.limit {
		c.over = true
		c.cancel(errOutputTooLarge)
		return 0, errOutputTooLarge
	}
	return c.buf.Write(p)
}

const (
	// prlimitPath, of the essential package util-linux, sets the limit of a
	// call with MaxMemory on itself and then becomes the program, so whatever
	// the program starts has the limit too.
	prlimitPath = "/usr/bin/prlimit"
	// threadMemory is added to a limit for each CPU. The kernel counts the 8
	// MiB that a C thread reserves for its stack, and docker starts threads by
	// the number of CPUs: with 256 of them it needs more than 512 MiB for a
	// project of one service.
	threadMemory = 16 << 20
)

// command is the program of cmd, under its memory limit.
func command(ctx context.Context, cmd core.Cmd) *exec.Cmd {
	path, args := cmd.Path, cmd.Args
	if cmd.MaxMemory > 0 {
		limit := int64(cmd.MaxMemory) + int64(runtime.NumCPU())*threadMemory
		path, args = prlimitPath, append([]string{"--data=" + strconv.FormatInt(limit, 10), "--", path}, args...)
	}
	return exec.CommandContext(ctx, path, args...) //nolint:gosec // G204: an allowlisted absolute path and an argument vector, never a shell
}

// inputRefused names no part of the input, which may carry a secret.
func inputRefused(path string) error {
	return fmt.Errorf("platform: %s: input not allowed", path)
}

// Run runs cmd. A non-zero exit is reported in the result's ExitCode, not as
// an error; a refused path, a timeout or a failure to start is an error, and
// more than the rule's cap (4 MiB by default) on either stream fails with
// exec.output_too_large, unless the rule keeps the tail. A cmd.Env name the
// rule does not allow fails with exec.env_refused before the program starts;
// a cmd.Stdin its check refuses is an error before that too.
func (r *Runner) Run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	rule, err := r.matchRule(cmd.Path, cmd.Args)
	if err != nil {
		return core.CmdResult{}, err
	}
	if rule.Stdin != nil && rule.Stdin(cmd.Stdin) != nil {
		return core.CmdResult{}, inputRefused(cmd.Path)
	}
	env, secrets, err := callEnv(rule, cmd)
	if err != nil {
		return core.CmdResult{}, err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.defaultTimeout)
		defer cancel()
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	c := command(ctx, cmd)
	c.Env = env
	c.Dir = "/"
	if len(cmd.Stdin) > 0 {
		c.Stdin = bytes.NewReader(cmd.Stdin)
	}
	limit := maxOutput
	if rule.MaxOutput > 0 {
		limit = rule.MaxOutput
	}
	stdout := &cappedBuffer{limit: limit, keepTail: rule.KeepTail, cancel: cancel}
	stderr := &cappedBuffer{limit: limit, keepTail: rule.KeepTail, cancel: cancel}
	c.Stdout, c.Stderr = stdout, stderr
	// The program leads its own process group so that the timeout and the
	// output cap stop every process it started, not only the program itself.
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	// A descendant that left the group and still holds the output pipes would
	// otherwise keep Run waiting after the group was killed.
	c.WaitDelay = time.Second

	err = c.Run()
	if stdout.over || stderr.over {
		return core.CmdResult{}, errcode.New(errcode.ExecOutputTooLarge, fmt.Sprintf("%s wrote more than %d MiB", cmd.Path, limit>>20))
	}
	res := core.CmdResult{Stdout: stdout.buf.Bytes(), Stderr: redactTail(stderr.buf.Bytes(), limit, stderr.cut, secrets)}
	if c.ProcessState != nil {
		res.ExitCode = c.ProcessState.ExitCode()
	}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return res, nil
	// A program killed by the context also ends in an ExitError; the context
	// must win so the timeout is not hidden behind exit code -1.
	case ctx.Err() != nil:
		return res, fmt.Errorf("platform: %s: %w", cmd.Path, context.Cause(ctx))
	case errors.As(err, &exitErr):
		return res, nil
	}
	return res, fmt.Errorf("platform: run %s: %w", cmd.Path, err)
}

// maxStreamLine is the longest line Stream delivers; the rest of a longer
// line is discarded. journalctl writes each byte of a message that is not
// plain text as a number, with up to five characters.
const maxStreamLine = 1 << 20

// maxStreamStderr is how much of a streamed program's stderr is kept for the
// error of a non-zero exit.
const maxStreamStderr = 4 << 10

// lineWriter splits a program's stdout into lines for onLine.
type lineWriter struct {
	onLine  func(line []byte) error
	line    []byte
	discard bool // the current line reached maxStreamLine and was delivered
	err     error
	cancel  context.CancelCauseFunc
}

func (w *lineWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 && w.err == nil {
		i := bytes.IndexByte(p, '\n')
		chunk := p
		if i >= 0 {
			chunk = p[:i]
		}
		if !w.discard {
			room := maxStreamLine - len(w.line)
			w.line = append(w.line, chunk[:min(room, len(chunk))]...)
			if len(w.line) == maxStreamLine {
				w.deliver()
				w.discard = true
			}
		}
		if i < 0 {
			break
		}
		if !w.discard {
			w.deliver()
		}
		w.discard = false
		p = p[i+1:]
	}
	if w.err != nil {
		return 0, w.err
	}
	return n, nil
}

func (w *lineWriter) deliver() {
	if err := w.onLine(w.line); err != nil {
		w.err = err
		w.cancel(err)
	}
	w.line = w.line[:0]
}

// Stream runs an allowlisted program like Run and hands each line of its
// stdout, without the newline, to onLine, which must not keep the slice. A
// line longer than 1 MiB is cut there and the rest of it discarded. Stream
// has no default timeout: it lasts until the program exits, onLine returns an
// error, which Stream returns, or ctx ends, when the program's process group
// is killed. A non-zero exit is an error carrying the code and stderr's tail.
func (r *Runner) Stream(ctx context.Context, path string, args []string, onLine func(line []byte) error) error {
	env, err := r.match(path, args)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	c := exec.CommandContext(ctx, path, args...) //nolint:gosec // G204: an allowlisted absolute path and an argument vector, never a shell
	c.Env = env
	c.Dir = "/"
	stdout := &lineWriter{onLine: onLine, cancel: cancel}
	stderr := &cappedBuffer{limit: maxStreamStderr, keepTail: true}
	c.Stdout, c.Stderr = stdout, stderr
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	c.WaitDelay = time.Second

	err = c.Run()
	var exitErr *exec.ExitError
	switch {
	case stdout.err != nil:
		return stdout.err
	case ctx.Err() != nil:
		return fmt.Errorf("platform: %s: %w", path, context.Cause(ctx))
	case err != nil && !errors.As(err, &exitErr):
		return fmt.Errorf("platform: run %s: %w", path, err)
	}
	if len(stdout.line) > 0 && !stdout.discard {
		stdout.deliver()
		if stdout.err != nil {
			return stdout.err
		}
	}
	if exitErr != nil {
		return &StreamExit{Path: path, Code: exitErr.ExitCode(), Stderr: string(bytes.TrimSpace(stderr.buf.Bytes()))}
	}
	return nil
}

// maxPipeStderr is how much of a piped program's stderr is kept for the
// error of a non-zero exit.
const maxPipeStderr = 64 << 10

// Pipe runs an allowlisted program like Run, reading its stdin from stdin and
// handing its stdout to stdout as they flow, neither held whole; cmd.Stdin is
// not used. A nil stdin is empty. Pipe has no default timeout: it lasts until
// the program exits or ctx ends, when the program's process group is killed;
// a stdin read still blocked then is left to return on its own. An error
// reading stdin or writing stdout kills the program too, before its stdin
// closes, and is returned. A non-zero exit is a *StreamExit carrying
// the last 64 KiB of stderr, each SecretEnv value redacted.
func (r *Runner) Pipe(ctx context.Context, cmd core.Cmd, stdin io.Reader, stdout io.Writer) error {
	rule, err := r.matchRule(cmd.Path, cmd.Args)
	if err != nil {
		return err
	}
	if rule.Stdin != nil {
		return inputRefused(cmd.Path)
	}
	env, secrets, err := callEnv(rule, cmd)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	c := command(ctx, cmd)
	c.Env = env
	c.Dir = "/"
	var stdinW io.WriteCloser
	if stdin != nil {
		if stdinW, err = c.StdinPipe(); err != nil {
			return fmt.Errorf("platform: run %s: %w", cmd.Path, err)
		}
	}
	if stdout != nil {
		c.Stdout = &pipeOutput{w: stdout, cancel: cancel}
	}
	stderr := &cappedBuffer{limit: maxPipeStderr, keepTail: true}
	c.Stderr = stderr
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	c.WaitDelay = time.Second

	if err := c.Start(); err != nil {
		return fmt.Errorf("platform: run %s: %w", cmd.Path, err)
	}
	if stdin != nil {
		go feedStdin(c.Process, stdinW, stdin, cancel)
	}
	err = c.Wait()
	var exitErr *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("platform: %s: %w", cmd.Path, context.Cause(ctx))
	case errors.As(err, &exitErr):
		tail := redactTail(stderr.buf.Bytes(), maxPipeStderr, stderr.cut, secrets)
		return &StreamExit{Path: cmd.Path, Code: exitErr.ExitCode(), Stderr: string(tail)}
	case err != nil:
		return fmt.Errorf("platform: run %s: %w", cmd.Path, err)
	}
	return nil
}

// feedStdin copies in to the program's stdin. A read error other than EOF
// kills the program before its stdin closes, so the program never takes a
// failed input's end for the end of the data: restic would store a cut dump
// as a complete snapshot. Pipe does not wait for it, because exec's own copy
// would hold Wait for as long as a read blocks after the program exited.
func feedStdin(proc *os.Process, w io.WriteCloser, in io.Reader, cancel context.CancelCauseFunc) {
	src := &readErrs{r: in}
	_, _ = io.Copy(w, src)
	if src.err != nil {
		cancel(src.err)
		// The cancel's group kill is asynchronous; Kill stops the program now.
		// It signals through a pidfd and answers os.ErrProcessDone once Wait
		// reaped the program, so a read failing after the exit never signals
		// a process that reused the PID.
		_ = proc.Kill()
	}
	_ = w.Close()
}

// readErrs records the first read error other than EOF.
type readErrs struct {
	r   io.Reader
	err error
}

func (r *readErrs) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && r.err == nil {
		r.err = err
	}
	return n, err
}

// pipeOutput is Pipe's stdout; a write error ends the run with that error as
// its cause.
type pipeOutput struct {
	w      io.Writer
	cancel context.CancelCauseFunc
}

func (p *pipeOutput) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	if err != nil {
		p.cancel(err)
	}
	return n, err
}

// StreamExit is the error of Stream and Pipe for a program that exited with
// a code other than 0.
type StreamExit struct {
	Path   string
	Code   int
	Stderr string // Stream: the last 4 KiB, trimmed; Pipe: the last 64 KiB, secrets redacted
}

func (e *StreamExit) Error() string {
	return fmt.Sprintf("platform: %s exited with code %d: %s", e.Path, e.Code, e.Stderr)
}
