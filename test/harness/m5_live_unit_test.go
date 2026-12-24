//go:build harness

package harness

import (
	"context"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/platform/tslocal"
)

func TestM5lUnitCommand(t *testing.T) {
	got := m5lCommand("/var/tmp/tslocal.test", "/var/run/tailscale/tailscaled.sock")
	want := "sudo env DARKPANEL_TAILSCALED_SOCKET=/var/run/tailscale/tailscaled.sock /var/tmp/tslocal.test" +
		" -test.run '^TestTailscaledLive$' -test.v -test.timeout 5m 2>&1"
	if got != want {
		t.Errorf("m5lCommand =\n%s\nwant\n%s", got, want)
	}
	got = m5lCommand("/var/tmp/my test", "/run/a b.sock")
	want = "sudo env DARKPANEL_TAILSCALED_SOCKET='/run/a b.sock' '/var/tmp/my test'" +
		" -test.run '^TestTailscaledLive$' -test.v -test.timeout 5m 2>&1"
	if got != want {
		t.Errorf("m5lCommand with spaces =\n%s\nwant\n%s", got, want)
	}
	if m5lSocket != tslocal.DefaultSocket {
		t.Errorf("m5lSocket = %q, want tailscaled's socket %q", m5lSocket, tslocal.DefaultSocket)
	}
}

func TestM5lUnitVerdict(t *testing.T) {
	const pass = "=== RUN   TestTailscaledLive\n--- PASS: TestTailscaledLive (2.34s)\nPASS\n"
	cases := []struct {
		name, out string
		want      string // "" when accepted, else a substring of the error
	}{
		{"pass", pass, ""},
		{"pass with logs", "    live_test.go:1: status\n" + pass, ""},
		{"skipped, which the binary still reports as PASS", "=== RUN   TestTailscaledLive\n    live_test.go:20: set DARKPANEL_TAILSCALED_SOCKET to drive a real tailscaled\n--- SKIP: TestTailscaledLive (0.00s)\nPASS\n", "--- SKIP"},
		{"failed", "=== RUN   TestTailscaledLive\n    live_test.go:90: boom\n--- FAIL: TestTailscaledLive (1.00s)\nFAIL\n", "--- FAIL"},
		{"failed without the summary line", "FAIL\n", "FAIL"},
		{"panic", "panic: runtime error\n", "panic:"},
		{"empty", "", "no --- PASS"},
		{"another test passed", "--- PASS: TestOther (0.00s)\nPASS\n", "no --- PASS"},
		{"the docker test passed", "--- PASS: TestDockerLive (1.00s)\nPASS\n", "no --- PASS"},
	}
	for _, c := range cases {
		err := m5lVerdict(c.out)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v, want it accepted", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "TestTailscaledLive")):
			t.Errorf("%s: %v, want an error naming TestTailscaledLive and containing %q", c.name, err, c.want)
		}
	}
}

func TestM5lUnitStep(t *testing.T) {
	steps := m5pSteps(context.Background(), nil)
	if len(steps) != 4 {
		t.Fatalf("m5pSteps has %d steps, want install, package-install, pin-rollback, tailscaled-live", len(steps))
	}
	for i, want := range []struct {
		name string
		gate bool
	}{{"install", true}, {"package-install", true}, {"pin-rollback", false}, {"tailscaled-live", false}} {
		if steps[i].name != want.name || steps[i].gate != want.gate || steps[i].run == nil {
			t.Errorf("step %d = %q (gate %t, run set %t), want %q (gate %t)", i, steps[i].name, steps[i].gate, steps[i].run != nil, want.name, want.gate)
		}
	}
}
