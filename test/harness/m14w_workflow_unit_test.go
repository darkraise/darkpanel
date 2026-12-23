//go:build harness

package harness

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	m14wJob     = "vm-m14"
	m14wRunStep = "Run the M14 harness"
	// m14wJobLimit is the job's timeout-minutes.
	m14wJobLimit = 75
	// m14wRest is the part of the step's -timeout that is not for
	// TestM14WireGuard: 10 minutes for the test of DNS records in the same step,
	// and 2 for the cleanups that stop the VMs.
	m14wRest = 12 * time.Minute
)

// m14wWorkflow checks the text of harness.yml for TestM14WireGuard, which runs nowhere else: the vm-m14 job has the vm
// jobs' setup on the five systems, a timeout-minutes of m14wJobLimit, a step with the test's flag, the lab's flags and
// a -timeout that leaves m14wRest beside the test's deadline, and the logs of a failure; and no other job holds the
// test.
func m14wWorkflow(yml string) error {
	job, ok := m3dxExpoJob(yml, m14wJob)
	if !ok {
		return fmt.Errorf("harness: the workflow has no %s job", m14wJob)
	}
	for _, name := range fpYmlJobs(yml) {
		other, _ := m3dxExpoJob(yml, name)
		if name != m14wJob && (strings.Contains(other, "TestM14WireGuard") || strings.Contains(other, "TestM14(WireGuard") ||
			slices.Contains(strings.Fields(other), "-m14")) {
			return fmt.Errorf("harness: the %s job holds TestM14WireGuard or its flag, which belong to the %s job", name, m14wJob)
		}
	}
	for _, want := range slices.Concat([]string{
		"needs: build", "runs-on: ubuntu-24.04", "fail-fast: false", "os: [ubuntu-22.04, ubuntu-24.04, ubuntu-26.04, debian-12, debian-13]",
		"if: failure()", "name: logs-m14-${{ matrix.os }}", "harness-m14/**/*.log",
	}, m4lSetup) {
		if !strings.Contains(job, want) {
			return fmt.Errorf("harness: the %s job lacks %s", m14wJob, want)
		}
	}
	limit := m3dxExpoLimitRE.FindStringSubmatch(job)
	if limit == nil {
		return fmt.Errorf("harness: the %s job has no timeout-minutes", m14wJob)
	}
	if have, _ := strconv.Atoi(limit[1]); have != m14wJobLimit || have > m4lJobMax {
		return fmt.Errorf("harness: the %s job has timeout-minutes %d, want %d", m14wJob, have, m14wJobLimit)
	}
	run, ok := m4lStep(job, m14wRunStep)
	if !ok {
		return fmt.Errorf("harness: the %s job has no step named %q", m14wJob, m14wRunStep)
	}
	if words := strings.Fields(run); !slices.Contains(words, "-m14") {
		return fmt.Errorf("harness: the step %q lacks -m14, without which the test skips itself", m14wRunStep)
	}
	for _, want := range []string{
		"-run '^TestM14(WireGuard|DNS)$'", "-os ${{ matrix.os }}",
		`-bin "$GITHUB_WORKSPACE/bin/darkpanel-linux-amd64"`, `-m2 "$GITHUB_WORKSPACE/bin/harness"`, `-commit "$GITHUB_SHA"`,
		`-workdir "$RUNNER_TEMP/harness-m14/labs"`, `-cache "$HOME/.cache/darkpanel-harness"`,
	} {
		if !strings.Contains(run, want) {
			return fmt.Errorf("harness: the step %q lacks %s", m14wRunStep, want)
		}
	}
	m := m3dxExpoTimeoutRE.FindStringSubmatch(run)
	if m == nil {
		return errors.New("harness: the step " + m14wRunStep + " has no -timeout <n>m")
	}
	if n, _ := strconv.Atoi(m[1]); time.Duration(n)*time.Minute < m14wDeadline+m14wRest || n > m14wJobLimit-20 {
		return fmt.Errorf("harness: the step %q has -timeout %sm, want at least the deadline %s plus %s, and 20 minutes less than the job", m14wRunStep, m[1], m14wDeadline, m14wRest)
	}
	return nil
}

// TestM14wUnitWorkflow checks the committed workflow, and that the check refuses each break of the job.
func TestM14wUnitWorkflow(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/harness.yml")
	if err != nil {
		t.Fatal(err)
	}
	yml := string(b)
	if err := m14wWorkflow(yml); err != nil {
		t.Fatal(err)
	}
	for _, test := range []string{"TestM14WireGuard$", "TestM14(WireGuard|DNS)$"} {
		if m14wWorkflow(strings.Replace(yml, "-run '^TestM9System'", "-run '^TestM9System|^"+test+"'", 1)) == nil {
			t.Errorf("another job with %s passes", test)
		}
	}
	job, _ := m3dxExpoJob(yml, m14wJob)
	for _, c := range []struct{ from, to string }{
		{"  vm-m14:\n", "  vm-other:\n"},
		{"needs: build", "needs: other"},
		{"timeout-minutes: 75", "timeout-minutes: 50"},
		{", debian-13]", "]"},
		{"actions/setup-go@", "actions/setup-node@"},
		{"- name: " + m14wRunStep, "- name: Run it"},
		{"-timeout 50m", "-timeout 45m"},
		{"'^TestM14(WireGuard|DNS)$'", "'^TestM14DNS$'"},
		{"matrix.os }} -m14", "matrix.os }} -m1"},
		{"/bin/harness\"\n", "/bin\"\n"},
		{"/harness-m14/labs\"", "/harness-m12\""},
		{"/harness-m14/**/*.log", "/harness-m12/**/*.log"},
		{"name: logs-m14-", "name: logs-m12-"},
	} {
		if n := strings.Count(job, c.from); n != 1 {
			t.Errorf("the %s job holds %q %d times, want once", m14wJob, c.from, n)
			continue
		}
		if m14wWorkflow(strings.Replace(yml, job, strings.Replace(job, c.from, c.to, 1), 1)) == nil {
			t.Errorf("a %s job with %q in place of %q passes", m14wJob, c.to, c.from)
		}
	}
}
