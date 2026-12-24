package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

const (
	helperArg     = "darkpanel-exec-helper"
	helperForkArg = "darkpanel-exec-helper-fork"
	helperTailArg = "darkpanel-exec-helper-tail"
	// helperStderrArg writes 36 KiB of 'a' then 64 KiB of 'b' to stderr and
	// exits 3; helperEnvArg prints RESTIC_PASSWORD and PLAIN_NAME to stderr
	// and exits 1.
	helperStderrArg = "darkpanel-exec-helper-stderr"
	helperEnvArg    = "darkpanel-exec-helper-env"
	// helperStdinArg reads stdin to its end, then prints "eof".
	helperStdinArg = "darkpanel-exec-helper-stdin"
)

// TestExecHelperProcess is not a test: Run starts the test binary with
// helperArg so a program can write more than 4 MiB to stderr, which no
// standard program does without a shell, or with helperForkArg so a program
// leaves a descendant running and prints its PID.
func TestExecHelperProcess(*testing.T) {
	if os.Args[len(os.Args)-1] == helperForkArg {
		child := exec.Command("/usr/bin/sleep", "30")
		child.Stdout = os.Stdout
		if err := child.Start(); err != nil {
			os.Exit(2)
		}
		_, _ = os.Stdout.WriteString(strconv.Itoa(child.Process.Pid) + "\n")
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	if os.Args[len(os.Args)-1] == helperTailArg {
		_, _ = os.Stdout.Write(bytes.Repeat([]byte("x"), 6<<20))
		_, _ = os.Stdout.WriteString("END")
		os.Exit(0)
	}
	if os.Args[len(os.Args)-1] == helperStderrArg {
		_, _ = os.Stderr.Write(bytes.Repeat([]byte("a"), 36<<10))
		_, _ = os.Stderr.Write(bytes.Repeat([]byte("b"), 64<<10))
		os.Exit(3)
	}
	if os.Args[len(os.Args)-1] == helperStdinArg {
		_, _ = io.Copy(io.Discard, os.Stdin)
		_, _ = os.Stdout.WriteString("eof\n")
		os.Exit(0)
	}
	if os.Args[len(os.Args)-1] == helperEnvArg {
		_, _ = os.Stderr.WriteString("secret=" + os.Getenv("RESTIC_PASSWORD") + " plain=" + os.Getenv("PLAIN_NAME") + "\n")
		os.Exit(1)
	}
	if os.Args[len(os.Args)-1] != helperArg {
		return
	}
	_, _ = os.Stderr.Write(bytes.Repeat([]byte("e"), maxOutput+1))
	os.Exit(0)
}

// execAny allows every argument vector of each path.
func execAny(paths ...string) []ExecRule {
	rules := make([]ExecRule, 0, len(paths))
	for _, p := range paths {
		rules = append(rules, ExecRule{Path: p, Match: func([]string) error { return nil }})
	}
	return rules
}

func TestRunRefusesUnlistedPrograms(t *testing.T) {
	r := NewRunner(execAny("/usr/bin/printf"))
	for _, path := range []string{"/usr/bin/env", "printf", "/usr/bin/../bin/printf"} {
		if _, err := r.Run(context.Background(), core.Cmd{Path: path}); err == nil {
			t.Errorf("Run(%q) succeeded, want a refusal", path)
		}
	}
}

func TestNewRunnerPanicsOnBadRules(t *testing.T) {
	for name, rule := range map[string]ExecRule{
		"relative path": {Path: "printf", Match: func([]string) error { return nil }},
		"unclean path":  {Path: "/usr/bin/../bin/printf", Match: func([]string) error { return nil }},
		"no Match":      {Path: "/usr/bin/printf"},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("NewRunner accepted the rule")
				}
			}()
			NewRunner([]ExecRule{rule})
		})
	}
}

func TestRunnerAppliesRules(t *testing.T) {
	matched := 0
	r := NewRunner([]ExecRule{
		{Path: "/usr/bin/printf", Match: func(args []string) error {
			matched++
			if len(args) == 2 && args[0] == "%s" {
				return nil
			}
			return errors.New("not a %s vector")
		}},
		{Path: "/usr/bin/printf", Match: func(args []string) error {
			if slices.Equal(args, []string{"two"}) {
				return nil
			}
			return errors.New("not the second rule's vector")
		}},
	})
	tests := []struct {
		name    string
		args    []string
		out     string
		wantErr string
		matches bool // Match ran
	}{
		{"an allowed vector", []string{"%s", "hello"}, "hello", "", true},
		{"an argument of 4096 bytes", []string{"%s", strings.Repeat("a", 4096)}, strings.Repeat("a", 4096), "", true},
		{"a second rule of the path", []string{"two"}, "two", "", true},
		{"a refused vector", []string{"%s|", "s3cret-arg"}, "", "platform: /usr/bin/printf: argument vector not allowed", true},
		{"an argument of 4097 bytes", []string{"%s", strings.Repeat("a", 4097)}, "",
			"platform: /usr/bin/printf: argument 1 is longer than 4096 bytes", false},
		{"a NUL", []string{"%s", "s3cret\x00arg"}, "", "platform: /usr/bin/printf: argument 1 contains a control character", false},
		{"a newline", []string{"%s", "s3cret\narg"}, "", "platform: /usr/bin/printf: argument 1 contains a control character", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matched = 0
			res, err := r.Run(context.Background(), core.Cmd{Path: "/usr/bin/printf", Args: tt.args})
			if tt.wantErr == "" {
				if err != nil || string(res.Stdout) != tt.out {
					t.Fatalf("Run = %q, %v; want %q", res.Stdout, err, tt.out)
				}
			} else if err == nil || err.Error() != tt.wantErr {
				t.Fatalf("Run error %v, want %q", err, tt.wantErr)
			}
			if (matched > 0) != tt.matches {
				t.Errorf("Match ran %d times, want it to run: %v", matched, tt.matches)
			}
		})
	}
}

func TestRunnerEnvironment(t *testing.T) {
	t.Setenv("DARKPANEL_LEAK", "1")
	t.Setenv("HOME", "/root/darkpanel-leak")
	base := "PATH=/usr/sbin:/usr/bin:/sbin:/bin\nLANG=C.UTF-8\nLC_ALL=C.UTF-8\n"
	tests := []struct {
		name string
		env  []string
		want string
	}{
		{"the base environment", nil, base},
		{"a rule's environment", []string{"A=1"}, base + "A=1\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRunner([]ExecRule{{Path: "/usr/bin/env", Match: func([]string) error { return nil }, FixedEnv: tt.env}})
			res, err := r.Run(context.Background(), core.Cmd{Path: "/usr/bin/env"})
			if err != nil || string(res.Stdout) != tt.want {
				t.Errorf("environment = %q, %v; want %q", res.Stdout, err, tt.want)
			}
		})
	}
}

func TestRunPassesArgumentsAndStdin(t *testing.T) {
	r := NewRunner(execAny("/usr/bin/printf", "/usr/bin/cat"))
	res, err := r.Run(context.Background(), core.Cmd{Path: "/usr/bin/printf", Args: []string{"%s|", "a b", "--x", "$(id)"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(res.Stdout); got != "a b|--x|$(id)|" {
		t.Errorf("printf output = %q", got)
	}
	res, err = r.Run(context.Background(), core.Cmd{Path: "/usr/bin/cat", Stdin: []byte("hello")})
	if err != nil || string(res.Stdout) != "hello" {
		t.Errorf("cat = %q, %v; want hello", res.Stdout, err)
	}
}

func TestRunReportsExitCodeAndStderr(t *testing.T) {
	r := NewRunner(execAny("/usr/bin/false", "/usr/bin/cat"))
	res, err := r.Run(context.Background(), core.Cmd{Path: "/usr/bin/false"})
	if err != nil || res.ExitCode != 1 {
		t.Errorf("false = exit %d, %v; want exit 1 and no error", res.ExitCode, err)
	}
	res, err = r.Run(context.Background(), core.Cmd{Path: "/usr/bin/cat", Args: []string{"--", "/nonexistent-darkpanel"}})
	if err != nil || res.ExitCode == 0 || !strings.Contains(string(res.Stderr), "nonexistent-darkpanel") {
		t.Errorf("cat missing file = exit %d, stderr %q, %v", res.ExitCode, res.Stderr, err)
	}
}

func TestRunTimesOut(t *testing.T) {
	r := NewRunner(execAny("/usr/bin/sleep"))
	r.defaultTimeout = 100 * time.Millisecond
	start := time.Now()
	_, err := r.Run(context.Background(), core.Cmd{Path: "/usr/bin/sleep", Args: []string{"10"}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("no deadline: err = %v, want the default timeout", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	r.defaultTimeout = time.Hour
	_, err = r.Run(ctx, core.Cmd{Path: "/usr/bin/sleep", Args: []string{"10"}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("caller deadline: err = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("timeouts took %v", elapsed)
	}
}

func TestRunStopsDescendants(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := NewRunner(execAny(self))
	r.defaultTimeout = 500 * time.Millisecond
	start := time.Now()
	res, err := r.Run(context.Background(), core.Cmd{Path: self, Args: []string{"-test.run=^TestExecHelperProcess$", "--", helperForkArg}})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the default timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("Run took %v", elapsed)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(res.Stdout)))
	if err != nil {
		t.Fatalf("helper printed %q, want the descendant's PID", res.Stdout)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if descendantGone(pid) {
			return
		}
	}
	t.Errorf("descendant %d still runs after Run returned", pid)
}

// descendantGone reports whether pid no longer runs. A killed descendant
// whose parent died first may stay a zombie when nothing reaps orphans.
func descendantGone(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(stat)
	return strings.HasPrefix(s[strings.LastIndex(s, ")")+1:], " Z")
}

func TestRunCapsOutput(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := NewRunner(execAny("/usr/bin/cat", "/usr/bin/yes", self))
	ctx := context.Background()
	res, err := r.Run(ctx, core.Cmd{Path: "/usr/bin/cat", Stdin: bytes.Repeat([]byte("x"), maxOutput)})
	if err != nil || len(res.Stdout) != maxOutput {
		t.Errorf("exactly 4 MiB: %d bytes, %v; want it accepted", len(res.Stdout), err)
	}
	cmds := map[string]core.Cmd{
		"stdout one byte over": {Path: "/usr/bin/cat", Stdin: bytes.Repeat([]byte("x"), maxOutput+1)},
		"stdout endless":       {Path: "/usr/bin/yes"},
		"stderr":               {Path: self, Args: []string{"-test.run=^TestExecHelperProcess$", "--", helperArg}},
	}
	for name, cmd := range cmds {
		_, err := r.Run(ctx, cmd)
		var coded *errcode.Error
		if !errors.As(err, &coded) || coded.Code != errcode.ExecOutputTooLarge {
			t.Errorf("%s: err = %v, want %s", name, err, errcode.ExecOutputTooLarge)
		}
	}
}

// timeout starts dd as a child of its own, as docker starts its plugins. dd
// asks for the memory of a block before it reads, and then touches none of it.
func TestMaxMemory(t *testing.T) {
	const limit = 64 << 20
	beyond := limit + int64(runtime.NumCPU())*threadMemory + 1<<20
	r := NewRunner(execAny("/usr/bin/timeout"))
	for name, c := range map[string]struct {
		block int64
		limit core.Memory
		fails bool
	}{
		"within the limit": {limit, limit, false},
		"beyond the limit": {beyond, limit, true},
		"without a limit":  {beyond, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := core.Cmd{Path: "/usr/bin/timeout", MaxMemory: c.limit,
				Args: []string{"20", "/usr/bin/dd", "if=/dev/null", "bs=" + strconv.FormatInt(c.block, 10)}}
			res, err := r.Run(context.Background(), cmd)
			if err != nil || (res.ExitCode != 0) != c.fails {
				t.Errorf("Run: exit %d, %v: %s; want it to fail: %t", res.ExitCode, err, res.Stderr, c.fails)
			}
			if err := r.Pipe(context.Background(), cmd, nil, io.Discard); (err != nil) != c.fails {
				t.Errorf("Pipe: %v; want it to fail: %t", err, c.fails)
			}
		})
	}
}

func TestRunKeepTail(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := core.Cmd{Path: self, Args: []string{"-test.run=^TestExecHelperProcess$", "--", helperTailArg}}
	always := func([]string) error { return nil }

	tail := NewRunner([]ExecRule{{Path: self, Match: always, KeepTail: true}})
	res, err := tail.Run(context.Background(), cmd)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("KeepTail: %v, exit %d; want the run to finish", err, res.ExitCode)
	}
	if !bytes.HasSuffix(res.Stdout, []byte("END")) || len(res.Stdout) != maxOutput {
		t.Errorf("KeepTail: %d bytes ending %q; want the last %d bytes", len(res.Stdout), res.Stdout[max(0, len(res.Stdout)-8):], maxOutput)
	}

	capped := NewRunner([]ExecRule{{Path: self, Match: always}})
	_, err = capped.Run(context.Background(), cmd)
	var coded *errcode.Error
	if !errors.As(err, &coded) || coded.Code != errcode.ExecOutputTooLarge {
		t.Errorf("without KeepTail: err = %v, want %s", err, errcode.ExecOutputTooLarge)
	}
}

func TestRunMaxOutput(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := core.Cmd{Path: self, Args: []string{"-test.run=^TestExecHelperProcess$", "--", helperTailArg}}
	always := func([]string) error { return nil }

	raised := NewRunner([]ExecRule{{Path: self, Match: always, MaxOutput: 8 << 20}})
	res, err := raised.Run(context.Background(), cmd)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("MaxOutput 8 MiB: %v, exit %d; want the 6 MiB run to finish", err, res.ExitCode)
	}
	if !bytes.HasSuffix(res.Stdout, []byte("END")) || len(res.Stdout) != 6<<20+3 {
		t.Errorf("MaxOutput 8 MiB: %d bytes; want all %d", len(res.Stdout), 6<<20+3)
	}

	_, err = NewRunner([]ExecRule{{Path: self, Match: always}}).Run(context.Background(), cmd)
	var coded *errcode.Error
	if !errors.As(err, &coded) || coded.Code != errcode.ExecOutputTooLarge || !strings.Contains(coded.Detail, "4 MiB") {
		t.Errorf("default cap: err = %v, want %s naming 4 MiB", err, errcode.ExecOutputTooLarge)
	}
}

func TestCappedBufferKeepTail(t *testing.T) {
	c := &cappedBuffer{limit: 8, keepTail: true}
	for _, w := range []string{"abc", "defgh", "ij", "klmnopqrstuvwxyz", "1"} {
		if n, err := c.Write([]byte(w)); n != len(w) || err != nil {
			t.Fatalf("Write(%q) = %d, %v", w, n, err)
		}
	}
	if got := c.buf.String(); got != "tuvwxyz1" || c.over {
		t.Errorf("kept %q (over %v), want the last 8 bytes", got, c.over)
	}
}

// streamLines runs Stream and collects every line it delivers.
func streamLines(ctx context.Context, r *Runner, path string, args ...string) ([]string, error) {
	var lines []string
	err := r.Stream(ctx, path, args, func(line []byte) error {
		lines = append(lines, string(line))
		return nil
	})
	return lines, err
}

func TestStreamLines(t *testing.T) {
	r := NewRunner(execAny("/usr/bin/printf"))
	lines, err := streamLines(context.Background(), r, "/usr/bin/printf", `a\nb\n`)
	if err != nil || !slices.Equal(lines, []string{"a", "b"}) {
		t.Fatalf("Stream = %q, %v; want [a b], nil", lines, err)
	}
}

func TestStreamLineCap(t *testing.T) {
	r := NewRunner([]ExecRule{{Path: "/usr/bin/head", Match: func(args []string) error {
		if slices.Equal(args, []string{"-c", "1100000", "/dev/zero"}) {
			return nil
		}
		return errors.New("not the test vector")
	}}})
	lines, err := streamLines(context.Background(), r, "/usr/bin/head", "-c", "1100000", "/dev/zero")
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || len(lines[0]) != 1<<20 || strings.Trim(lines[0], "\x00") != "" {
		lens := make([]int, len(lines))
		for i, l := range lines {
			lens[i] = len(l)
		}
		t.Fatalf("delivered lines of %v bytes, want one of 1 MiB of NUL bytes", lens)
	}
}

func TestStreamStopsOnCallbackError(t *testing.T) {
	r := NewRunner(execAny("/usr/bin/printf"))
	stop := errors.New("enough")
	var lines []string
	err := r.Stream(context.Background(), "/usr/bin/printf", []string{`a\nb\nc\n`}, func(line []byte) error {
		lines = append(lines, string(line))
		return stop
	})
	if !errors.Is(err, stop) || !slices.Equal(lines, []string{"a"}) {
		t.Fatalf("Stream = %q, %v; want [a], the callback's error", lines, err)
	}
}

func TestStreamReportsExitCode(t *testing.T) {
	r := NewRunner(execAny("/usr/bin/ls"))
	_, err := streamLines(context.Background(), r, "/usr/bin/ls", "/nonexistent-darkpanel-path")
	if err == nil || !strings.Contains(err.Error(), "exited with code 2") {
		t.Fatalf("err = %v, want the exit code", err)
	}
	var exit *StreamExit
	if !errors.As(err, &exit) || exit.Code != 2 || !strings.Contains(exit.Stderr, "nonexistent-darkpanel-path") {
		t.Errorf("err = %#v, want a StreamExit with code 2 and stderr", err)
	}
}

// childPID returns the PID of a child of this process running comm.
func childPID(comm string) (int, bool) {
	entries, _ := os.ReadDir("/proc")
	self := strconv.Itoa(os.Getpid())
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile("/proc/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		s := string(stat)
		open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
		if open < 0 || end < open {
			continue
		}
		fields := strings.Fields(s[end+1:])
		if s[open+1:end] == comm && len(fields) > 1 && fields[1] == self {
			return pid, true
		}
	}
	return 0, false
}

func TestStreamCancelKills(t *testing.T) {
	r := NewRunner(execAny("/usr/bin/sleep"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := streamLines(ctx, r, "/usr/bin/sleep", "30")
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	pid, ok := childPID("sleep")
	if !ok {
		t.Fatal("no sleep child found after 100 ms")
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stream did not return within 2 s of the cancel")
	}
	if !descendantGone(pid) {
		t.Errorf("sleep %d still runs after Stream returned", pid)
	}
}

// restic ignores SIGTERM while it waits in the open of a FIFO, so the end of
// a call's context has to kill it.
func TestPipeEndsWhatIgnoresSIGTERM(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &firstWriter{first: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- NewRunner(execAny("/bin/sh")).Pipe(ctx, core.Cmd{Path: "/bin/sh", Args: []string{"-c", `trap "" TERM; echo; : <"$0"`, fifo}}, nil, out)
	}()
	select {
	case <-out.first:
	case err := <-done:
		t.Fatalf("Pipe ended before the open: %v", err)
	}
	pid, ok := childPID("sh")
	if !ok {
		t.Fatal("no sh child found")
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("the program ended at SIGTERM: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || !descendantGone(pid) {
			t.Errorf("err = %v and sh %d gone: %v, want context.Canceled and it gone", err, pid, descendantGone(pid))
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Pipe did not return within 10 s of the cancel")
	}
}

func TestStreamAllowlist(t *testing.T) {
	r := NewRunner(execAny("/usr/bin/printf"))
	err := r.Stream(context.Background(), "/usr/bin/env", nil, func([]byte) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "is not in the exec allowlist") {
		t.Fatalf("err = %v, want the allowlist refusal", err)
	}
}

// chunkReader yields size bytes in chunks; once waitAt bytes are out it waits
// for first, so a Pipe that read all of stdin before writing stdout stalls.
type chunkReader struct {
	size, chunk, waitAt, sent int
	first                     <-chan struct{}
	waited, stalled           bool
	next                      byte
	sum                       uint32
}

func (r *chunkReader) Read(p []byte) (int, error) {
	if r.sent >= r.size {
		return 0, io.EOF
	}
	if r.sent >= r.waitAt && !r.waited {
		r.waited = true
		select {
		case <-r.first:
		case <-time.After(10 * time.Second):
			r.stalled = true
		}
	}
	n := min(len(p), r.chunk, r.size-r.sent)
	for i := range n {
		p[i] = r.next
		r.next++
	}
	r.sum = crc32.Update(r.sum, crc32.IEEETable, p[:n])
	r.sent += n
	return n, nil
}

// firstWriter counts what it is given and closes first on its first write.
type firstWriter struct {
	first chan struct{}
	once  sync.Once
	n     int
	sum   uint32
}

func (w *firstWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.first) })
	w.n += len(p)
	w.sum = crc32.Update(w.sum, crc32.IEEETable, p)
	return len(p), nil
}

func TestPipeStreams(t *testing.T) {
	r := NewRunner(execAny("/usr/bin/cat"))
	first := make(chan struct{})
	src := &chunkReader{size: 8 << 20, chunk: 64 << 10, waitAt: 1 << 20, first: first}
	dst := &firstWriter{first: first}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := r.Pipe(ctx, core.Cmd{Path: "/usr/bin/cat"}, src, dst); err != nil {
		t.Fatal(err)
	}
	if src.stalled {
		t.Error("stdout saw nothing before stdin ended: Pipe buffered the input")
	}
	if dst.n != src.size || dst.sum != src.sum {
		t.Errorf("stdout got %d bytes (crc %08x), want %d (crc %08x)", dst.n, dst.sum, src.size, src.sum)
	}
}

func TestPipeStderrTail(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := NewRunner([]ExecRule{{Path: self, Match: func([]string) error { return nil }}})
	cmd := core.Cmd{Path: self, Args: []string{"-test.run=^TestExecHelperProcess$", "--", helperStderrArg}}
	err = r.Pipe(context.Background(), cmd, nil, io.Discard)
	var exit *StreamExit
	if !errors.As(err, &exit) || exit.Code != 3 {
		t.Fatalf("Pipe = %v, want exit code 3", err)
	}
	if len(exit.Stderr) != 64<<10 || strings.Contains(exit.Stderr, "a") {
		t.Errorf("stderr tail is %d bytes (holds 'a': %v), want the last 64 KiB", len(exit.Stderr), strings.Contains(exit.Stderr, "a"))
	}
}

// TestStdinCheck: a rule that checks its input runs a program on what the
// check takes and on nothing else; Pipe does not know the input beforehand.
func TestStdinCheck(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "started")
	r := NewRunner([]ExecRule{{Path: "/usr/bin/tee", Match: func([]string) error { return nil }, Stdin: func(in []byte) error {
		if string(in) != "good" {
			return fmt.Errorf("refused: %s", in)
		}
		return nil
	}}})
	cmd := core.Cmd{Path: "/usr/bin/tee", Args: []string{mark}}
	const want = "platform: /usr/bin/tee: input not allowed"
	for _, in := range []string{"", "s3cret", "good "} {
		cmd.Stdin = []byte(in)
		if _, err := r.Run(context.Background(), cmd); err == nil || err.Error() != want {
			t.Errorf("Run on %q = %v, want %q", in, err, want)
		}
	}
	cmd.Stdin = []byte("good")
	for name, in := range map[string]io.Reader{"input": strings.NewReader("good"), "no input": nil} {
		if err := r.Pipe(context.Background(), cmd, in, io.Discard); err == nil || err.Error() != want {
			t.Errorf("Pipe with %s = %v, want %q", name, err, want)
		}
	}
	if _, err := os.Stat(mark); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the program ran on a refused input (stat: %v)", err)
	}
	if res, err := r.Run(context.Background(), cmd); err != nil || string(res.Stdout) != "good" {
		t.Errorf("Run on the input the check takes = %q, %v", res.Stdout, err)
	}
}

func TestSecretEnvRefused(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "started")
	r := NewRunner([]ExecRule{{Path: "/usr/bin/touch", Match: func([]string) error { return nil }, Env: []string{"PLAIN_NAME"}, SecretEnv: []string{"RESTIC_PASSWORD"}}})
	cmd := core.Cmd{Path: "/usr/bin/touch", Args: []string{mark}, Env: map[string]string{"FOO": "x"}}
	_, runErr := r.Run(context.Background(), cmd)
	pipeErr := r.Pipe(context.Background(), cmd, nil, io.Discard)
	for name, err := range map[string]error{"Run": runErr, "Pipe": pipeErr} {
		var coded *errcode.Error
		if !errors.As(err, &coded) || coded.Code != errcode.ExecEnvRefused {
			t.Errorf("%s: err = %v, want %s", name, err, errcode.ExecEnvRefused)
		}
	}
	if _, err := os.Stat(mark); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the program ran despite the refused name (stat: %v)", err)
	}
}

func TestSecretEnvRedacted(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const secret, plain = "s3cret-value-42", "plain-value-7"
	r := NewRunner([]ExecRule{{Path: self, Match: func([]string) error { return nil }, Env: []string{"PLAIN_NAME"}, SecretEnv: []string{"RESTIC_PASSWORD"}}})
	cmd := core.Cmd{
		Path: self, Args: []string{"-test.run=^TestExecHelperProcess$", "--", helperEnvArg},
		Env: map[string]string{"RESTIC_PASSWORD": secret, "PLAIN_NAME": plain},
	}
	res, err := r.Run(context.Background(), cmd)
	if err != nil || res.ExitCode != 1 {
		t.Fatalf("Run = %v, exit %d; want exit 1", err, res.ExitCode)
	}
	pipeErr := r.Pipe(context.Background(), cmd, nil, io.Discard)
	var exit *StreamExit
	if !errors.As(pipeErr, &exit) || exit.Code != 1 {
		t.Fatalf("Pipe = %v, want exit code 1", pipeErr)
	}
	for name, text := range map[string]string{"Run stderr": string(res.Stderr), "Pipe error": pipeErr.Error()} {
		if strings.Contains(text, secret) || !strings.Contains(text, "secret=[redacted]") || !strings.Contains(text, "plain="+plain) {
			t.Errorf("%s = %q, want the secret value redacted and the plain value kept", name, text)
		}
	}
}

func TestSecretEnvRedactedAcrossTheTailCut(t *testing.T) {
	secret := strings.Repeat("k", 40)
	kept := &cappedBuffer{limit: 14, keepTail: true}
	_, _ = kept.Write(bytes.Repeat([]byte("."), 1000))
	_, _ = kept.Write([]byte(secret + "tail"))
	got := string(redactTail(kept.buf.Bytes(), 14, kept.cut, []string{secret}))
	if got != "tail" {
		t.Errorf("redactTail = %q, want %q: the cut left a fragment of the secret", got, "tail")
	}
}

// failingReader yields data once, then fails.
type failingReader struct{ sent bool }

func (r *failingReader) Read(p []byte) (int, error) {
	if !r.sent {
		r.sent = true
		return copy(p, "partial dump\n"), nil
	}
	return 0, errors.New("dump failed")
}

func TestPipeInputErrorKillsTheProgram(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := NewRunner([]ExecRule{{Path: self, Match: func([]string) error { return nil }}})
	cmd := core.Cmd{Path: self, Args: []string{"-test.run=^TestExecHelperProcess$", "--", helperStdinArg}}
	var out bytes.Buffer
	err = r.Pipe(context.Background(), cmd, &failingReader{}, &out)
	if err == nil || !strings.Contains(err.Error(), "dump failed") {
		t.Errorf("Pipe = %v, want the input's error", err)
	}
	if strings.Contains(out.String(), "eof") {
		t.Error("the program read the failed input's end as the end of its data")
	}
}

// lateReader blocks until release, then fails.
type lateReader struct{ release chan struct{} }

func (r *lateReader) Read([]byte) (int, error) {
	<-r.release
	return 0, errors.New("late failure")
}

func TestPipeReturnsWhileItsInputBlocks(t *testing.T) {
	r := NewRunner(execAny("/usr/bin/true"))
	in := &lateReader{release: make(chan struct{})}
	defer close(in.release)
	done := make(chan error, 1)
	go func() { done <- r.Pipe(context.Background(), core.Cmd{Path: "/usr/bin/true"}, in, io.Discard) }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Pipe = %v, want nil: the program exited 0", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Pipe waited on an input read after the program exited")
	}
}

func TestSecretEnvNotInheritedOrLogged(t *testing.T) {
	t.Setenv("RESTIC_PASSWORD", "parent-leak")
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	const value = "child-only-9"
	r := NewRunner([]ExecRule{{Path: "/usr/bin/env", Match: func([]string) error { return nil }, SecretEnv: []string{"RESTIC_PASSWORD"}}})
	with := core.Cmd{Path: "/usr/bin/env", Env: map[string]string{"RESTIC_PASSWORD": value}}

	res, err := r.Run(context.Background(), with)
	if err != nil || !strings.Contains(string(res.Stdout), "RESTIC_PASSWORD="+value+"\n") {
		t.Errorf("Run environment = %q, %v; want RESTIC_PASSWORD=%s", res.Stdout, err, value)
	}
	var piped bytes.Buffer
	if err := r.Pipe(context.Background(), with, nil, &piped); err != nil || !strings.Contains(piped.String(), "RESTIC_PASSWORD="+value+"\n") {
		t.Errorf("Pipe environment = %q, %v; want RESTIC_PASSWORD=%s", piped.String(), err, value)
	}
	res, err = r.Run(context.Background(), core.Cmd{Path: "/usr/bin/env"})
	if err != nil || strings.Contains(string(res.Stdout), "RESTIC_PASSWORD") {
		t.Errorf("environment without Env = %q, %v; want no RESTIC_PASSWORD from the agent", res.Stdout, err)
	}
	if _, err := r.Run(context.Background(), core.Cmd{Path: "/usr/bin/env", Env: map[string]string{"FOO": value}}); err == nil {
		t.Error("a refused name ran")
	}
	if strings.Contains(logs.String(), value) || strings.Contains(logs.String(), "parent-leak") {
		t.Errorf("the runner logged a secret value: %q", logs.String())
	}
}
