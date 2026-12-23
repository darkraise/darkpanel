//go:build harness

package harness

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	m14wJob       = "vm-m14"
	m14wBuildStep = "Build the wireguard live test"
	m14wRunStep   = "Probe WireGuard"
	// m14wStepTimeout is the -timeout in minutes of the probe's step and m14wJobLimit the job's timeout-minutes.
	m14wStepTimeout = 25
	m14wJobLimit    = 75
)

// m14wWorkflow checks the text of harness.yml for TestM14WireGuardProbe: the build job compiles the wireguard
// module's test binary into the uploaded bin/harness; the vm-m14 job has the vm jobs' setup on the five OS images, a
// timeout-minutes of m14wJobLimit, a step that runs the test with that binary, a work directory of its own and a
// -timeout of m14wStepTimeout minutes, and its failure logs; and no other job holds the test.
func m14wWorkflow(yml string) error {
	build, _ := m3dxExpoJob(yml, "build")
	step, ok := m4lStep(build, m14wBuildStep)
	if !ok {
		return fmt.Errorf("harness: the build job has no step named %q", m14wBuildStep)
	}
	for _, want := range []string{"CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64", "go test -c", "-o bin/harness/wireguard.test", "./internal/modules/wireguard"} {
		if !strings.Contains(step, want) {
			return fmt.Errorf("harness: the step %q lacks %s", m14wBuildStep, want)
		}
	}
	if !m4lStepBefore(build, step, "path: bin/harness\n") {
		return fmt.Errorf("harness: the build job does not run the step %q before it uploads path: bin/harness", m14wBuildStep)
	}

	job, ok := m3dxExpoJob(yml, m14wJob)
	if !ok {
		return fmt.Errorf("harness: the workflow has no %s job", m14wJob)
	}
	for _, name := range fpYmlJobs(yml) {
		if name == m14wJob {
			continue
		}
		other, _ := m3dxExpoJob(yml, name)
		for _, text := range []string{"TestM14WireGuard", "harness-m14/", " -m14\n"} {
			if strings.Contains(other, text) {
				return fmt.Errorf("harness: the %s job holds %q, which belongs to the %s job", name, text, m14wJob)
			}
		}
	}
	musts := []string{"needs: build", "runs-on: ubuntu-24.04", "fail-fast: false", "os: [ubuntu-22.04, ubuntu-24.04, ubuntu-26.04, debian-12, debian-13]",
		"name: logs-m14-${{ matrix.os }}", "harness-m14/**/*.log"}
	for _, want := range append(musts, m4lSetup...) {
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
	for _, want := range []string{
		"-run '^TestM14WireGuardProbe$'", " -m14\n", "-os ${{ matrix.os }}",
		`-bin "$GITHUB_WORKSPACE/bin/darkpanel-linux-amd64"`,
		`-wireguard-test "$GITHUB_WORKSPACE/bin/harness/wireguard.test"`,
		`-commit "$GITHUB_SHA"`,
		`-workdir "$RUNNER_TEMP/harness-m14"`,
		`-cache "$HOME/.cache/darkpanel-harness"`,
	} {
		if !strings.Contains(run, want) {
			return fmt.Errorf("harness: the step %q lacks %s", m14wRunStep, want)
		}
	}
	m := m3dxExpoTimeoutRE.FindStringSubmatch(run)
	if m == nil {
		return errors.New("harness: the step " + m14wRunStep + " has no -timeout <n>m")
	}
	if n, _ := strconv.Atoi(m[1]); n != m14wStepTimeout || time.Duration(n)*time.Minute < m14wgDeadline+5*time.Minute {
		return fmt.Errorf("harness: the step %q has -timeout %sm, want %dm, at least the deadline %s plus 5 minutes", m14wRunStep, m[1], m14wStepTimeout, m14wgDeadline)
	}
	return nil
}

// TestM14wUnitWorkflowFile checks the committed workflow, which is the only place the probe runs, and that the check
// refuses each break of the job.
func TestM14wUnitWorkflowFile(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/harness.yml")
	if err != nil {
		t.Fatal(err)
	}
	yml := string(b)
	if err := m14wWorkflow(yml); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, from, to, want string }{
		{"no build step", "- name: " + m14wBuildStep, "- name: Build something", "no step named"},
		{"another package built", "-o bin/harness/wireguard.test ./internal/modules/wireguard\n", "-o bin/harness/wireguard.test ./internal/platform/wg\n", "lacks ./internal/modules/wireguard"},
		{"no job", "  vm-m14:\n", "  vm-other:\n", "no vm-m14 job"},
		{"no step", "- name: " + m14wRunStep, "- name: Run M14", "no step named"},
		{"wrong test", "'^TestM14WireGuardProbe$'", "'^TestM14Probe$'", "^TestM14WireGuardProbe$"},
		{"no flag", " -m14\n", "\n", "lacks  -m14"},
		{"no test binary", "-wireguard-test \"$GITHUB_WORKSPACE/bin/harness/wireguard.test\"", "", "-wireguard-test"},
		{"no workdir", "-workdir \"$RUNNER_TEMP/harness-m14\"", "-workdir \"$RUNNER_TEMP/harness-m1x\"", "harness-m14"},
		{"short timeout", "-timeout 25m -v -run '^TestM14WireGuardProbe$'", "-timeout 20m -v -run '^TestM14WireGuardProbe$'", "-timeout 20m"},
		{"no failure logs", "name: logs-m14-${{ matrix.os }}", "name: logs-m1x-${{ matrix.os }}", "logs-m14-"},
		{"test in another job", "-run '^TestM9System'", "-run '^TestM9System|^TestM14WireGuardProbe$'", "m9-system job holds"},
	} {
		if n := strings.Count(yml, c.from); n != 1 {
			t.Fatalf("%s: the workflow holds %q %d times, want once", c.name, c.from, n)
		}
		if err := m14wWorkflow(strings.Replace(yml, c.from, c.to, 1)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error naming %q", c.name, err, c.want)
		}
	}
}
