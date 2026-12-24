package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/agent/daemon"
	"github.com/darkraise/darkpanel/internal/cli"
	"github.com/darkraise/darkpanel/internal/controller/server"
	"github.com/darkraise/darkpanel/internal/install"
	"github.com/darkraise/darkpanel/internal/update"
)

const hungServeEnv = "DARKPANEL_TEST_HUNG_SERVE"

// w10csInterrupt sends this test process SIGTERM and waits until ctx, the
// signal context of the command under test, has ended. Call it only from a
// seam that runs after the command installed its signal handler: with no
// handler the signal would end the test binary.
func w10csInterrupt(ctx context.Context, t *testing.T) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.Error("the signal context did not end within 10 s of SIGTERM")
	}
}

// w10csCancelled is the error a startup step returns when ctx ended under it.
func w10csCancelled(ctx context.Context) error { return fmt.Errorf("startup: %w", ctx.Err()) }

// w10csStrayCancel is a cancellation error from a context that no signal ended.
func w10csStrayCancel(context.Context) error { return fmt.Errorf("startup: %w", context.Canceled) }

// w10csFailure is a failure that is not a cancellation.
func w10csFailure(context.Context) error { return errors.New("the database is locked") }

// TestHungServe is the child of TestSecondInterruptKillsServe: a serve whose
// shutdown never finishes.
func TestHungServe(t *testing.T) {
	if os.Getenv(hungServeEnv) != "1" {
		t.Skip("runs only as the child of TestSecondInterruptKillsServe")
	}
	geteuid = func() int { return 1000 }
	crashAtStart = false
	serveRun = func(ctx context.Context, _ server.Options) error {
		fmt.Println("ready")
		<-ctx.Done()
		fmt.Println("stopping")
		time.Sleep(time.Hour)
		return nil
	}
	run([]string{"serve", "--dev"}, cli.Options{})
}

// TestSecondInterruptKillsServe shows that once the first interrupt has
// started the shutdown, another one ends the process by the default action.
func TestSecondInterruptKillsServe(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHungServe$", "-test.count=1") //nolint:gosec // G204: the test binary runs itself
	child.Env = append(os.Environ(), hungServeEnv+"=1", "XDG_STATE_HOME="+t.TempDir(), "XDG_RUNTIME_DIR=")
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stdout)
	waitFor := func(want string) {
		t.Helper()
		for lines.Scan() {
			if strings.TrimSpace(lines.Text()) == want {
				return
			}
		}
		t.Fatalf("the child ended before printing %q", want)
	}
	waitFor("ready")
	if err := child.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	waitFor("stopping")
	exited := make(chan error, 1)
	go func() { exited <- child.Wait() }()
	// The handler is released just after the context ends, so interrupt
	// until the default action applies.
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-exited:
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("child: %v, want it killed by SIGINT", err)
			}
			if ws, ok := exit.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGINT {
				t.Fatalf("child ended with %v, want it killed by SIGINT", exit)
			}
			return
		case <-tick.C:
			_ = child.Process.Signal(os.Interrupt)
		case <-ctx.Done():
			t.Fatal("a second interrupt did not end the hung serve")
		}
	}
}

// TestUnitsGiveTheServicesTheirTime: systemd kills a service that has not ended
// TimeoutStopSec after it was asked to. That is a failure, which starts the
// rollback of an update that runs.
func TestUnitsGiveTheServicesTheirTime(t *testing.T) {
	units, err := install.Units(install.Production(), install.RoleController, nil, "", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{update.ControllerUnit, update.AgentUnit} {
		i := slices.IndexFunc(units, func(u install.UnitFile) bool { return filepath.Base(u.Path) == name })
		if i < 0 {
			t.Fatalf("no unit %s", name)
		}
		m := regexp.MustCompile(`(?m)^TimeoutStopSec=(\S+)$`).FindSubmatch(units[i].Content)
		if m == nil {
			t.Fatalf("%s has no TimeoutStopSec", name)
		}
		kill, err := time.ParseDuration(string(m[1]))
		if err != nil {
			t.Fatal(err)
		}
		if stopTimeout > kill-2*time.Second {
			t.Errorf("%s may take %v to end, and systemd kills it after %v", name, stopTimeout, kill)
		}
	}
	if server.ShutdownTimeout >= stopTimeout {
		t.Errorf("the controller's own shutdown may take %v and is cut off after %v", server.ShutdownTimeout, stopTimeout)
	}
}

// TestServicesEndInTime: a service that something holds up ends all the same,
// with the exit code of a stop.
func TestServicesEndInTime(t *testing.T) {
	defer func(d time.Duration) { stopTimeout = d }(stopTimeout)
	stopTimeout = 100 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	hung := func(ctx context.Context) error {
		w10csInterrupt(ctx, t)
		<-release
		return errors.New("nobody waits for this")
	}
	for _, args := range [][]string{{"serve", "--dev"}, {"agent", "run"}} {
		t.Run(args[0], func(t *testing.T) {
			fakeAgent(t, 0)
			fakeServe(t, 0, nil)
			serveRun = func(ctx context.Context, _ server.Options) error { return hung(ctx) }
			daemonRun = func(ctx context.Context, _ daemon.Config) error { return hung(ctx) }
			type end struct {
				out  string
				code int
			}
			ended := make(chan end, 1)
			go func() {
				out, code := runArgs(args...)
				ended <- end{out, code}
			}()
			select {
			case e := <-ended:
				if e.code != cli.ExitOK || !strings.Contains(e.out, "level=WARN") {
					t.Errorf("exit %d, output %q; want exit 0 and a warning", e.code, e.out)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the service that hangs did not end")
			}
		})
	}
}
