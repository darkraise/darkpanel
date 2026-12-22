package platform

import (
	"context"
	"os"
	"regexp"
	"testing"

	"golang.org/x/sys/unix"
)

var thpLine = regexp.MustCompile(`(?m)^THP_enabled:\s*(\d)$`)

func thpEnabled(t *testing.T) string {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	m := thpLine.FindSubmatch(status)
	if m == nil {
		t.Skip("this kernel does not report THP_enabled")
	}
	return string(m[1])
}

// allowHugePages lifts the test process's own setting now and at the end.
func allowHugePages(t *testing.T) {
	t.Helper()
	lift := func() {
		if err := unix.Prctl(unix.PR_SET_THP_DISABLE, 0, 0, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	lift()
	t.Cleanup(lift)
}

func TestDisableHugePages(t *testing.T) {
	allowHugePages(t)
	if got := thpEnabled(t); got != "1" {
		t.Skipf("THP_enabled is %s before the test", got)
	}
	if err := DisableHugePages(); err != nil {
		t.Fatal(err)
	}
	if got := thpEnabled(t); got != "0" {
		t.Errorf("THP_enabled = %s after DisableHugePages, want 0", got)
	}
}

// A child inherits the setting through fork and exec; an admin's shell, and
// what they start from it, must run as the host is configured.
func TestShellKeepsHugePages(t *testing.T) {
	needRoot(t)
	allowHugePages(t)
	thpEnabled(t)
	if err := DisableHugePages(); err != nil {
		t.Fatal(err)
	}
	sess, err := NewShell(noScopes{}).Start(context.Background(), 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close() }()
	out := watch(sess)
	typeLine(t, sess, `echo "thp"=$(sed -n 's/^THP_enabled:[[:space:]]*//p' /proc/self/status)`)
	out.waitFor(t, `thp=1\r?\n`)
	if got := thpEnabled(t); got != "0" {
		t.Errorf("THP_enabled of the agent = %s after a shell started, want 0", got)
	}
}
