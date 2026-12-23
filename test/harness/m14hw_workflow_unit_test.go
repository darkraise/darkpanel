//go:build harness

package harness

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	m14hwJob  = "vm-m14h"
	m14hwStep = "Run the M14 Headscale harness"
	// m14hwTimeout is the -timeout in minutes of the step.
	m14hwTimeout = 60
)

// m14hwWorkflow checks the text of harness.yml for TestM14Headscale, which runs nowhere else: the vm-m14h job has the
// vm jobs' setup, a limit of 25 minutes more than its step, and the step with the lab's flags, a work directory of
// its own and its logs when it fails.
func m14hwWorkflow(yml string) error {
	job, ok := m3dxExpoJob(yml, m14hwJob)
	if !ok {
		return fmt.Errorf("harness: the workflow has no %s job", m14hwJob)
	}
	for _, want := range slices.Concat([]string{
		"needs: build", "runs-on: ubuntu-24.04", fmt.Sprintf("timeout-minutes: %d\n", m14hwTimeout+25), "fail-fast: false",
		"os: [ubuntu-22.04, ubuntu-24.04, ubuntu-26.04, debian-12, debian-13]", "if: failure()", "name: logs-m14h-${{ matrix.os }}", "harness-m14h/**/*.log",
	}, m4lSetup) {
		if !strings.Contains(job, want) {
			return fmt.Errorf("harness: the %s job lacks %s", m14hwJob, want)
		}
	}
	run, ok := m4lStep(job, m14hwStep)
	if !ok {
		return fmt.Errorf("harness: the %s job has no step named %q", m14hwJob, m14hwStep)
	}
	for _, want := range []string{
		fmt.Sprintf("-timeout %dm ", m14hwTimeout), "-run '^TestM14Headscale$'", "-os ${{ matrix.os }} -m14h\n",
		`-bin "$GITHUB_WORKSPACE/bin/darkpanel-linux-amd64"`, `-m2 "$GITHUB_WORKSPACE/bin/harness"`, `-commit "$GITHUB_SHA"`,
		`-workdir "$RUNNER_TEMP/harness-m14h"`, `-cache "$HOME/.cache/darkpanel-harness"`,
		`-derper "$GITHUB_WORKSPACE/bin/harness/derper-$(cat release/derper.version)-linux-amd64"`,
	} {
		if !strings.Contains(run, want) {
			return fmt.Errorf("harness: the step %q lacks %s", m14hwStep, want)
		}
	}
	return nil
}

func TestM14hUnitWorkflow(t *testing.T) {
	if m14hDeadline+10*time.Minute > m14hwTimeout*time.Minute {
		t.Errorf("the test's deadline %s leaves less than 10 of the step's %d minutes for the lab's cleanups", m14hDeadline, m14hwTimeout)
	}
	b, err := os.ReadFile("../../.github/workflows/harness.yml")
	if err != nil {
		t.Fatal(err)
	}
	yml := string(b)
	if err := m14hwWorkflow(yml); err != nil {
		t.Fatal(err)
	}
	job, _ := m3dxExpoJob(yml, m14hwJob)
	for _, tc := range []struct{ from, to string }{
		{"  vm-m14h:\n", "  vm-other:\n"},
		{"needs: build", "needs: other"},
		{"timeout-minutes: 85", "timeout-minutes: 60"},
		{", debian-13]", "]"},
		{"actions/setup-go@", "actions/setup-node@"},
		{"Run the M14 Headscale harness", "Run it"},
		{"-timeout 60m", "-timeout 50m"},
		{"'^TestM14Headscale$'", "'^TestM14$'"},
		{" -m14h\n", "\n"},
		{"/bin/harness\"\n", "/bin\"\n"},
		{" -derper ", " -other "},
		{"-workdir \"$RUNNER_TEMP/harness-m14h\"", "-workdir \"$RUNNER_TEMP/harness-m6n\""},
		{"/harness-m14h/**/*.log", "/harness-m6n/**/*.log"},
		{"name: logs-m14h-", "name: logs-m6n-"},
	} {
		if n := strings.Count(job, tc.from); n != 1 {
			t.Errorf("the %s job holds %q %d times, want once", m14hwJob, tc.from, n)
			continue
		}
		if m14hwWorkflow(strings.Replace(yml, job, strings.Replace(job, tc.from, tc.to, 1), 1)) == nil {
			t.Errorf("a %s job with %q in place of %q passes", m14hwJob, tc.to, tc.from)
		}
	}
}
