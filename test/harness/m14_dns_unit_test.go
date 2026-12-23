//go:build harness

package harness

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

func TestM14dUnitAddresses(t *testing.T) {
	want := []string{agentIPv4, agentIPv6}
	for _, c := range []struct {
		name string
		got  *[]string
		ok   bool
	}{
		{"the public interface", &[]string{agentIPv4, agentIPv6}, true},
		{"the private one too", &[]string{agentIPv4, agentPriv, agentIPv6}, false},
		{"Docker's bridge too", &[]string{agentIPv4, "203.0.113.1", agentIPv6}, false},
		{"IPv6 first", &[]string{agentIPv6, agentIPv4}, false},
		{"IPv4 alone", &[]string{agentIPv4}, false},
		{"none", &[]string{}, false},
		{"not read", nil, false},
	} {
		if err := m14dAddresses(c.got, want); (err == nil) != c.ok {
			t.Errorf("%s: %v, want ok %v", c.name, err, c.ok)
		}
	}
}

func TestM14dUnitCommandRefused(t *testing.T) {
	const cmd = "vm c: darkpanel cloudflare zone list: Process exited with status "
	for _, c := range []struct {
		name string
		err  error
		ok   bool
	}{
		{"refused", errors.New(cmd + "1: darkpanel: no Cloudflare account is connected (cloud.not_connected)"), true},
		{"another refusal", errors.New(cmd + "4: darkpanel: this request needs a login (auth.required)"), false},
		{"not refused", nil, false},
		{"no such command", errors.New(cmd + `2: darkpanel: unknown command "zone" for "darkpanel cloudflare"`), false},
	} {
		if err := m14dCommandRefused(c.err, errcode.CloudNotConnected); (err == nil) != c.ok {
			t.Errorf("%s: %v, want ok %v", c.name, err, c.ok)
		}
	}
}

const (
	m14dJob  = "vm-m14"
	m14dStep = "Run the M14 harness"
	// m14dTimeout is the -timeout in minutes of the step, and m14dLimit the job's timeout-minutes.
	m14dTimeout = 50
	m14dLimit   = 75
)

// m14dWorkflow checks the text of harness.yml for TestM14DNS, which runs nowhere else: the vm-m14 job has the vm jobs'
// setup on the five systems, and a step with the test's flag, the lab's flags, a work directory below the job's and its
// logs when it fails; and no other job holds the test.
func m14dWorkflow(yml string) error {
	job, ok := m3dxExpoJob(yml, m14dJob)
	if !ok {
		return fmt.Errorf("harness: the workflow has no %s job", m14dJob)
	}
	for _, name := range fpYmlJobs(yml) {
		other, _ := m3dxExpoJob(yml, name)
		for _, text := range []string{"|DNS)$'", "TestM14DNS", " -m14d\n"} {
			if name != m14dJob && strings.Contains(other, text) {
				return fmt.Errorf("harness: the %s job holds %q, which belongs to the %s job", name, text, m14dJob)
			}
		}
	}
	for _, want := range slices.Concat([]string{
		"needs: build", "runs-on: ubuntu-24.04", fmt.Sprintf("timeout-minutes: %d\n", m14dLimit), "fail-fast: false",
		"os: [ubuntu-22.04, ubuntu-24.04, ubuntu-26.04, debian-12, debian-13]", "if: failure()", "name: logs-m14-${{ matrix.os }}", "harness-m14/**/*.log",
	}, m4lSetup) {
		if !strings.Contains(job, want) {
			return fmt.Errorf("harness: the %s job lacks %s", m14dJob, want)
		}
	}
	run, ok := m4lStep(job, m14dStep)
	if !ok {
		return fmt.Errorf("harness: the %s job has no step named %q", m14dJob, m14dStep)
	}
	for _, want := range []string{
		fmt.Sprintf("-timeout %dm ", m14dTimeout), "-run '^TestM14(WireGuard|DNS)$'", "-os ${{ matrix.os }}", " -m14d\n",
		`-bin "$GITHUB_WORKSPACE/bin/darkpanel-linux-amd64"`, `-m2 "$GITHUB_WORKSPACE/bin/harness"`, `-commit "$GITHUB_SHA"`,
		`-workdir "$RUNNER_TEMP/harness-m14/labs"`, `-cache "$HOME/.cache/darkpanel-harness"`,
	} {
		if !strings.Contains(run, want) {
			return fmt.Errorf("harness: the step %q lacks %s", m14dStep, want)
		}
	}
	return nil
}

func TestM14dUnitWorkflow(t *testing.T) {
	if m14dDeadline > 10*time.Minute {
		t.Errorf("the deadline of TestM14DNS is %s, and its step has 10 minutes for it", m14dDeadline)
	}
	b, err := os.ReadFile("../../.github/workflows/harness.yml")
	if err != nil {
		t.Fatal(err)
	}
	yml := string(b)
	if err := m14dWorkflow(yml); err != nil {
		t.Fatal(err)
	}
	if m14dWorkflow(strings.Replace(yml, "-run '^TestM9System'", "-run '^TestM9System|^TestM14DNS$'", 1)) == nil {
		t.Error("the test in another job passes")
	}
	job, _ := m3dxExpoJob(yml, m14dJob)
	for _, tc := range []struct{ from, to string }{
		{"  vm-m14:\n", "  vm-other:\n"},
		{"needs: build", "needs: other"},
		{"timeout-minutes: 75", "timeout-minutes: 50"},
		{", debian-13]", "]"},
		{"actions/setup-go@", "actions/setup-node@"},
		{"- name: " + m14dStep, "- name: Run it"},
		{"-timeout 50m", "-timeout 5m"},
		{"'^TestM14(WireGuard|DNS)$'", "'^TestM14WireGuard$'"},
		{" -m14d\n", "\n"},
		{"/bin/harness\"\n", "/bin\"\n"},
		{"/harness-m14/labs\"", "/harness-m12\""},
		{"/harness-m14/**/*.log", "/harness-m12/**/*.log"},
		{"name: logs-m14-", "name: logs-m12-"},
	} {
		if n := strings.Count(job, tc.from); n != 1 {
			t.Errorf("the %s job holds %q %d times, want once", m14dJob, tc.from, n)
			continue
		}
		if m14dWorkflow(strings.Replace(yml, job, strings.Replace(job, tc.from, tc.to, 1), 1)) == nil {
			t.Errorf("a %s job with %q in place of %q passes", m14dJob, tc.to, tc.from)
		}
	}
}
