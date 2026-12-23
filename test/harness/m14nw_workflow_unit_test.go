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
	// m14nwTestStep runs TestM14DockerNFT, with m14nwTestTimeout for its -timeout.
	m14nwTestStep    = "Run the integration on nftables"
	m14nwTestTimeout = 75
)

// m14nwWorkflow checks the text of harness.yml for TestM14DockerNFTProbe and TestM14DockerNFT, which run nowhere else:
// the vm-m14n job has the vm jobs' setup on the five systems, a step for each test with the lab's flags, a work
// directory of its own and the logs of a failure, the second also after a probe that failed; and no other job holds
// one of the tests.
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
	for _, step := range []struct {
		name    string
		timeout int
		wants   []string
	}{
		{m14nwStep, m14nwTimeout, []string{"-run '^TestM14DockerNFTProbe$'"}},
		{m14nwTestStep, m14nwTestTimeout, []string{"-run '^TestM14DockerNFT$'", "if: ${{ !cancelled() }}",
			`-bin "$GITHUB_WORKSPACE/bin/darkpanel-linux-amd64"`, `-m2 "$GITHUB_WORKSPACE/bin/harness"`, `-commit "$GITHUB_SHA"`}},
	} {
		run, ok := m4lStep(job, step.name)
		if !ok {
			return fmt.Errorf("harness: the %s job has no step named %q", m14nwJob, step.name)
		}
		for _, want := range append(step.wants, fmt.Sprintf("-timeout %dm ", step.timeout), "-os ${{ matrix.os }} -m14n\n",
			`-workdir "$RUNNER_TEMP/harness-m14n"`, `-cache "$HOME/.cache/darkpanel-harness"`) {
			if !strings.Contains(run, want) {
				return fmt.Errorf("harness: the step %q lacks %s", step.name, want)
			}
		}
	}
	return nil
}

func TestM14nwUnitWorkflow(t *testing.T) {
	if m14nProbeDeadline+5*time.Minute > m14nwTimeout*time.Minute {
		t.Errorf("the probe's deadline %s leaves less than 5 of the step's %d minutes for the lab's cleanups", m14nProbeDeadline, m14nwTimeout)
	}
	if dnftDeadline+10*time.Minute > m14nwTestTimeout*time.Minute {
		t.Errorf("the test's deadline %s leaves less than 10 of the step's %d minutes for the lab's cleanups", dnftDeadline, m14nwTestTimeout)
	}
	if m14nwTimeout+m14nwTestTimeout+20 > m14nwLimit {
		t.Errorf("the job's %d minutes leave less than 20 for the setup beside its steps' %d and %d", m14nwLimit, m14nwTimeout, m14nwTestTimeout)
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
	for _, name := range []string{m14nwStep, m14nwTestStep} {
		step, _ := m4lStep(job, name)
		for _, tc := range []struct{ from, to string }{
			{" -m14n\n", "\n"},
			{"-workdir \"$RUNNER_TEMP/harness-m14n\"", "-workdir \"$RUNNER_TEMP/harness-m12\""},
		} {
			if n := strings.Count(step, tc.from); n != 1 {
				t.Errorf("the step %q holds %q %d times, want once", name, tc.from, n)
				continue
			}
			if m14nwWorkflow(strings.Replace(yml, step, strings.Replace(step, tc.from, tc.to, 1), 1)) == nil {
				t.Errorf("a step %q with %q in place of %q passes", name, tc.to, tc.from)
			}
		}
	}
	for _, tc := range []struct{ from, to string }{
		{"  vm-m14n:\n", "  vm-other:\n"},
		{"needs: build", "needs: other"},
		{"timeout-minutes: 120", "timeout-minutes: 20"},
		{", debian-13]", "]"},
		{"actions/setup-go@", "actions/setup-node@"},
		{"- name: " + m14nwStep, "- name: Run it"},
		{"-timeout 25m", "-timeout 15m"},
		{"'^TestM14DockerNFTProbe$'", "'^TestM14$'"},
		{"- name: " + m14nwTestStep, "- name: Run it"},
		{"-timeout 75m", "-timeout 70m"},
		{"'^TestM14DockerNFT$'", "'^TestM14$'"},
		{"if: ${{ !cancelled() }}", "if: success()"},
		{"-m2 \"$GITHUB_WORKSPACE/bin/harness\"", "-m2 \"$GITHUB_WORKSPACE/bin\""},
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
