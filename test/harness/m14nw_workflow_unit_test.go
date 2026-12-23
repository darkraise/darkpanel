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
	m14nwJob  = "vm-m14n"
	m14nwStep = "Probe Docker on nftables"
	// m14nwTimeout is the -timeout in minutes of the probe's step, and m14nwLimit the job's timeout-minutes.
	m14nwTimeout = 25
	m14nwLimit   = m4lJobMax
)

// m14nwWorkflow checks the text of harness.yml for TestM14DockerNFTProbe, which runs nowhere else: the vm-m14n job has
// the vm jobs' setup on the five systems, and the step with the lab's flags, a work directory of its own and its logs
// when it fails; and no other job holds the test.
func m14nwWorkflow(yml string) error {
	job, ok := m3dxExpoJob(yml, m14nwJob)
	if !ok {
		return fmt.Errorf("harness: the workflow has no %s job", m14nwJob)
	}
	for _, name := range fpYmlJobs(yml) {
		other, _ := m3dxExpoJob(yml, name)
		for _, text := range []string{"TestM14DockerNFT", "harness-m14n", " -m14n\n"} {
			if name != m14nwJob && strings.Contains(other, text) {
				return fmt.Errorf("harness: the %s job holds %q, which belongs to the %s job", name, text, m14nwJob)
			}
		}
	}
	for _, want := range slices.Concat([]string{
		"needs: build", "runs-on: ubuntu-24.04", fmt.Sprintf("timeout-minutes: %d\n", m14nwLimit), "fail-fast: false",
		"os: [ubuntu-22.04, ubuntu-24.04, ubuntu-26.04, debian-12, debian-13]", "if: failure()", "name: logs-m14n-${{ matrix.os }}", "harness-m14n/**/*.log",
	}, m4lSetup) {
		if !strings.Contains(job, want) {
			return fmt.Errorf("harness: the %s job lacks %s", m14nwJob, want)
		}
	}
	run, ok := m4lStep(job, m14nwStep)
	if !ok {
		return fmt.Errorf("harness: the %s job has no step named %q", m14nwJob, m14nwStep)
	}
	for _, want := range []string{
		fmt.Sprintf("-timeout %dm ", m14nwTimeout), "-run '^TestM14DockerNFTProbe$'", "-os ${{ matrix.os }} -m14n\n",
		`-workdir "$RUNNER_TEMP/harness-m14n"`, `-cache "$HOME/.cache/darkpanel-harness"`,
	} {
		if !strings.Contains(run, want) {
			return fmt.Errorf("harness: the step %q lacks %s", m14nwStep, want)
		}
	}
	return nil
}

func TestM14nwUnitWorkflow(t *testing.T) {
	if m14nProbeDeadline+5*time.Minute > m14nwTimeout*time.Minute {
		t.Errorf("the probe's deadline %s leaves less than 5 of the step's %d minutes for the lab's cleanups", m14nProbeDeadline, m14nwTimeout)
	}
	b, err := os.ReadFile("../../.github/workflows/harness.yml")
	if err != nil {
		t.Fatal(err)
	}
	yml := string(b)
	if err := m14nwWorkflow(yml); err != nil {
		t.Fatal(err)
	}
	if m14nwWorkflow(strings.Replace(yml, "-run '^TestM9System'", "-run '^TestM9System|^TestM14DockerNFTProbe$'", 1)) == nil {
		t.Error("the probe in another job passes")
	}
	job, _ := m3dxExpoJob(yml, m14nwJob)
	for _, tc := range []struct{ from, to string }{
		{"  vm-m14n:\n", "  vm-other:\n"},
		{"needs: build", "needs: other"},
		{"timeout-minutes: 120", "timeout-minutes: 20"},
		{", debian-13]", "]"},
		{"actions/setup-go@", "actions/setup-node@"},
		{"- name: " + m14nwStep, "- name: Run it"},
		{"-timeout 25m", "-timeout 15m"},
		{"'^TestM14DockerNFTProbe$'", "'^TestM14$'"},
		{" -m14n\n", "\n"},
		{"-workdir \"$RUNNER_TEMP/harness-m14n\"", "-workdir \"$RUNNER_TEMP/harness-m12\""},
		{"/harness-m14n/**/*.log", "/harness-m12/**/*.log"},
		{"name: logs-m14n-", "name: logs-m12-"},
	} {
		if n := strings.Count(job, tc.from); n != 1 {
			t.Errorf("the %s job holds %q %d times, want once", m14nwJob, tc.from, n)
			continue
		}
		if m14nwWorkflow(strings.Replace(yml, job, strings.Replace(job, tc.from, tc.to, 1), 1)) == nil {
			t.Errorf("a %s job with %q in place of %q passes", m14nwJob, tc.to, tc.from)
		}
	}
}
