//go:build harness

package harness

import (
	"context"
	"flag"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/platform/tslocal"
	"github.com/darkraise/darkpanel/test/harness/vm"
)

var m5lBinaryFlag = flag.String("tslocal-test", "", "path of the compiled tslocal test binary")

const (
	// m5lSocket is the local API socket of the tailscaled the pin scenario
	// leaves running on each VM.
	m5lSocket = tslocal.DefaultSocket
	// m5lRemote is where the tslocal test binary is copied on a VM.
	m5lRemote = "/var/tmp/tslocal.test"
)

// m5lCommand is the command line that runs TestTailscaledLive from binary on
// a VM, against the tailscaled socket.
func m5lCommand(binary, socket string) string {
	return "sudo env DARKPANEL_TAILSCALED_SOCKET=" + m3dxShell(socket) + " " + m3dxShell(binary) +
		" -test.run '^TestTailscaledLive$' -test.v -test.timeout 5m 2>&1"
}

// m5lVerdict reads the -test.v output of TestTailscaledLive. A skipped test
// still ends with PASS, so only its --- PASS line counts.
func m5lVerdict(out string) error {
	passed := false
	for _, line := range strings.Split(out, "\n") {
		for _, bad := range []string{"--- SKIP", "--- FAIL", "FAIL", "panic:"} {
			if strings.HasPrefix(line, bad) {
				return fmt.Errorf("harness: TestTailscaledLive did not pass: %q\n%s", line, out)
			}
		}
		if strings.HasPrefix(line, "--- PASS: TestTailscaledLive") {
			passed = true
		}
	}
	if !passed {
		return fmt.Errorf("harness: the output has no --- PASS: TestTailscaledLive line\n%s", out)
	}
	return nil
}

// m5lLive runs TestTailscaledLive on the controller and on the agent, each
// against the tailscaled it runs.
func m5lLive(ctx context.Context, t *testing.T, f *fleet) {
	if *m5lBinaryFlag == "" {
		t.Fatal("harness: -tslocal-test is required: the path of the tslocal test binary the workflow builds")
	}
	for _, h := range []struct {
		name string
		vm   *vm.VM
	}{{"controller", f.controller}, {"agent", f.agent}} {
		t.Run(h.name, func(t *testing.T) {
			if got := unitState(ctx, h.vm, "tailscaled"); got != "active" {
				t.Fatalf("harness: tailscaled is %q on the %s, want active", got, h.name)
			}
			if err := h.vm.CopyFile(ctx, *m5lBinaryFlag, m5lRemote, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				_, _ = h.vm.Run(ctx, "sudo rm -f "+m3dxShell(m5lRemote))
			})
			out, err := h.vm.Run(ctx, m5lCommand(m5lRemote, m5lSocket))
			t.Logf("TestTailscaledLive on the %s:\n%s", h.name, out)
			if err != nil {
				t.Fatalf("harness: TestTailscaledLive: %v", err)
			}
			if err := m5lVerdict(out); err != nil {
				t.Fatal(err)
			}
		})
	}
}
