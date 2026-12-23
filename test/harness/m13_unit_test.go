//go:build harness

package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
)

// m13wants holds err to want, a part of its text; an empty want accepts nil.
func m13wants(t *testing.T, name string, err error, want string) {
	t.Helper()
	if (want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), want) {
		t.Errorf("%s: %v, want %q", name, err, want)
	}
}

func TestM13xScripts(t *testing.T) {
	for _, script := range []string{m13Tools(rules.Input(false).Sysctls), m13ImageBrings, m13FreshScript} {
		bashSyntax(t, script)
	}
}

// m13ToolsSaid is what the script of m13Tools prints on a small host.
const m13ToolsSaid = `== accounts
root 0 login=true locked root
sync 4 login=false locked nogroup
harness 1000 login=true set harness,sudo
guest 1001 login=true none guest
== listeners
udp   UNCONN 0      0          10.0.2.15%dpmgmt:68         0.0.0.0:*    users:(("systemd-network",pid=480,fd=20))
udp   UNCONN 0      0                      [::]:41641         [::]:*
tcp   LISTEN 0      4096                      *:22               *:*    users:(("sshd",pid=900,fd=3),("systemd",pid=1,fd=101))
tcp   LISTEN 0      5      [::ffff:198.18.0.11]:6379             *:*    users:(("python3",pid=950,fd=3))
== setuid
/usr/bin/su util-linux
/usr/local/bin/m13-setuid
== sysctls
kernel/randomize_va_space 2
net/ipv4/conf/all/rp_filter 0
net/ipv4/conf/dpmgmt/rp_filter 2
kernel/apparmor_restrict_unprivileged_userns absent
== kernel
apparmor Y 43
clock yes
system debian 13 trixie none
== containers
{"Name":"/web","Config":{"User":"1000:1000"},"HostConfig":{"Privileged":false,"PidMode":"","CapAdd":["CAP_SYS_ADMIN","CAP_NET_ADMIN"],"SecurityOpt":["no-new-privileges"]},"Mounts":[{"Type":"bind","Source":"/srv","RW":false},{"Type":"volume","Source":"/var/lib/docker/volumes/x/_data","RW":true}]}
{"Name":"/top","Config":{"User":""},"HostConfig":{"Privileged":true,"PidMode":"host","CapAdd":null,"SecurityOpt":["label=disable"]},"Mounts":[{"Type":"bind","Source":"/","RW":true}]}
`

// m13FactsSaid are the facts of the same host.
func m13FactsSaid() facts.Facts {
	value := func(s string) *string { return &s }
	return facts.Facts{
		OS:     &facts.OS{ID: "debian", Version: "13", Codename: "trixie"},
		Kernel: &facts.Kernel{AppArmor: true, Profiles: 43, ClockSet: true},
		Accounts: []facts.Account{
			{Name: "root", Login: true, Password: "locked", Groups: []string{"root"}},
			{Name: "sync", UID: 4, Password: "locked", Groups: []string{"nogroup"}},
			{Name: "harness", UID: 1000, Login: true, Password: "set", Groups: []string{"sudo", "harness"}},
			{Name: "guest", UID: 1001, Login: true, Password: "none", Groups: []string{"guest"}},
		},
		Listeners: []facts.Listener{
			{Proto: "tcp", Addr: "::", Port: 22, Process: "systemd, sshd"}, {Proto: "tcp", Addr: "198.18.0.11", Port: 6379, Process: "python3"},
			{Proto: "udp", Addr: "10.0.2.15", Port: 68, Process: "systemd-network"}, {Proto: "udp", Addr: "::", Port: 41641},
		},
		Setuid: &facts.Setuid{Files: []facts.SetuidFile{{Path: "/usr/bin/su", Package: "util-linux"}, {Path: "/usr/local/bin/m13-setuid"}}},
		Sysctls: []facts.Sysctl{{Key: "kernel/randomize_va_space", Value: value("2")}, {Key: "net/ipv4/conf/all/rp_filter", Value: value("0")},
			{Key: "net/ipv4/conf/dpmgmt/rp_filter", Value: value("2")}, {Key: "kernel/apparmor_restrict_unprivileged_userns"}},
		Docker: &facts.Docker{Containers: []facts.Container{
			{Name: "top", Root: true, Privileged: true, HostPID: true, SecurityOpt: []string{"label=disable"}, Mounts: []facts.Mount{{Source: "/"}}},
			{Name: "web", Caps: []string{"NET_ADMIN", "SYS_ADMIN"}, SecurityOpt: []string{"no-new-privileges"}, Mounts: []facts.Mount{{Source: "/srv", ReadOnly: true}}},
		}},
	}
}

func TestM13xSame(t *testing.T) {
	for _, c := range []struct {
		name     string
		change   func(f *facts.Facts)
		from, to string // in what the tools say
		want     string
	}{
		{name: "the same"},
		{name: "an account", change: func(f *facts.Facts) { f.Accounts[3].Password = "locked" }, want: "only in the facts: guest 1001 login=true locked guest"},
		{name: "a listener", change: func(f *facts.Facts) { f.Listeners = f.Listeners[1:] }, want: "only on the host: tcp :: 22 sshd,systemd"},
		{name: "a setuid file", from: "/usr/bin/su util-linux\n", want: "only in the facts: /usr/bin/su util-linux"},
		{name: "a kernel key", from: "va_space 2", to: "va_space 0", want: "only on the host: kernel/randomize_va_space 0"},
		{name: "a key that is there", from: "userns absent", to: "userns 1", want: "only in the facts: kernel/apparmor_restrict_unprivileged_userns absent"},
		{name: "the clock", from: "clock yes", to: "clock no", want: "kernel differ"},
		{name: "a container's right", change: func(f *facts.Facts) { f.Docker.Containers[0].HostPID = false }, want: "only on the host: top root=true privileged=true hostpid=true"},
		{name: "a gap", change: func(f *facts.Facts) { f.Failed = []facts.Gap{{Part: "keys", Reason: "late"}} }, want: `the facts are not whole: failed [{"part":"keys"`},
		{name: "a part that is missing", change: func(f *facts.Facts) { f.Docker = nil }, want: "the facts lack a part"},
		{name: "a tool that says nothing", from: "/usr/bin/su util-linux\n/usr/local/bin/m13-setuid\n", want: "the host's tools say nothing of its setuid"},
		{name: "another ss", from: "tcp   LISTEN 0      5 ", to: "tcp   LISTEN ", want: "ss printed"},
	} {
		f, said := m13FactsSaid(), m13ToolsSaid
		if c.change != nil {
			c.change(&f)
		}
		if c.from != "" {
			if !strings.Contains(said, c.from) {
				t.Fatalf("%s: the tools do not say %q", c.name, c.from)
			}
			said = strings.Replace(said, c.from, c.to, 1)
		}
		m13wants(t, c.name, m13xSame(f, said), c.want)
	}
}

func m13Report() report.Report {
	return report.Report{State: report.StateChecked, CheckedAt: "2026-12-23T10:00:00Z", Counts: report.Counts{High: 1, Unknown: 1}, Checks: []report.Check{
		{ID: "accounts.empty-password", Outcome: report.OutcomeFinding, Findings: []report.Finding{{Object: "account:guest", Severity: report.SeverityHigh,
			Title: "guest has no password", Value: "no password", Remedy: report.Remedy{Cause: "user", Page: "users"}}}},
		{ID: "ssh.password", Outcome: report.OutcomeUnknown, Reason: "The host did not answer in time."},
		{ID: "accounts.uid0", Outcome: report.OutcomePassed, Read: "user id 0: root"},
	}}
}

func TestM13xReport(t *testing.T) {
	rep := m13Report()
	for _, c := range []struct{ name, check, object, severity, want string }{
		{"found", "accounts.empty-password", "account:guest", report.SeverityHigh, ""},
		{"milder", "accounts.empty-password", "account:guest", report.SeverityCritical, "is high, want critical"},
		{"another object", "accounts.empty-password", "account:anna", report.SeverityHigh, `"account:guest": guest has no password (value "no password"`},
		{"passed", "accounts.uid0", "account:toor", report.SeverityCritical, "accounts.uid0: passed, user id 0: root"},
		{"no such check", "files.none", "", report.SeverityHigh, "has no check files.none"},
	} {
		_, err := m13xFound(rep, c.check, c.object, c.severity)
		m13wants(t, c.name, err, c.want)
	}
	m13wants(t, "gone", m13xGone(rep, "accounts.uid0", "account:toor"), "")
	m13wants(t, "still there", m13xGone(rep, "accounts.empty-password", "account:guest"), "is still there")
	m13wants(t, "not known", m13xGone(rep, "ssh.password", ""), "The host did not answer in time.")

	text := m13xText(rep)
	for _, want := range []string{"checked at", "guest has no password", "ssh.password: unknown"} {
		if !strings.Contains(text, want) {
			t.Errorf("the report in the log lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "accounts.uid0") {
		t.Errorf("the report in the log holds a check that passed:\n%s", text)
	}

	running, later, failed := m13Report(), m13Report(), m13Report()
	running.CheckedAt, running.Checking = "2026-12-23T10:05:00Z", report.CheckingRunning
	later.CheckedAt = "2026-12-23T10:05:00Z"
	failed.Failed = &report.Attempt{At: "2026-12-23T10:05:00Z", Reason: "The host is offline."}
	m13wants(t, "running", m13xEnded(rep, running), "the check is running")
	m13wants(t, "nothing new", m13xEnded(rep, m13Report()), "no check has stored a report")
	m13wants(t, "a report", m13xEnded(rep, later), "")
	m13wants(t, "a failure", m13xEnded(rep, failed), "")
	m13wants(t, "the failure of before", m13xEnded(failed, failed), "no check has stored a report")
}

const m13Policy = `openssl:
  Installed: 3.0.13-0ubuntu3.16
  Candidate: 3.0.13-0ubuntu3.16
  Version table:
 *** 3.0.13-0ubuntu3.16 500
        500 http://archive.ubuntu.com/ubuntu noble-updates/main amd64 Packages
        500 http://security.ubuntu.com/ubuntu noble-security/main amd64 Packages
        100 /var/lib/dpkg/status
     3.0.13-0ubuntu3 500
        500 http://archive.ubuntu.com/ubuntu noble/main amd64 Packages
libssl3t64:
  Installed: 3.0.13-0ubuntu3.16
  Candidate: 3.0.13-0ubuntu3.16
  Version table:
 *** 3.0.13-0ubuntu3.16 500
        500 mirror+file:/etc/apt/mirrors/debian-security.list noble-security/main amd64 Packages
        100 /var/lib/dpkg/status
curl:
  Installed: 8.5.0-2ubuntu10.15
  Candidate: 8.5.0-2ubuntu10.16
  Version table:
     8.5.0-2ubuntu10.16 500
        500 http://security.ubuntu.com/ubuntu noble-security/main amd64 Packages
 *** 8.5.0-2ubuntu10.15 100
        100 /var/lib/dpkg/status
wget:
  Installed: 1.21.4-1ubuntu4.5
  Candidate: 1.21.4-1ubuntu4.5
  Version table:
 *** 1.21.4-1ubuntu4.5 500
        500 http://security.ubuntu.com/ubuntu noble-security/main amd64 Packages
        100 /var/lib/dpkg/status
`

const m13Simulation = `NOTE: This is only a simulation!
Inst openssl [3.0.13-0ubuntu3.16~m13] (3.0.13-0ubuntu3.16 Ubuntu:24.04/noble-updates, Ubuntu:24.04/noble-security [amd64])
Inst curl [7.88.1-10+deb12u14] (7.88.1-10+deb12u15 Debian-Security:12/oldstable-security [amd64]) []
Inst tzdata [2026a] (2026b Ubuntu:24.04/noble-updates [all])
Inst linux-image-6.8.0-95-generic (6.8.0-95.95 Ubuntu:24.04/noble-security [amd64])
Conf openssl (3.0.13-0ubuntu3.16 Ubuntu:24.04/noble-security [amd64])
`

func TestM13xUpdates(t *testing.T) {
	if got, want := m13xOffered(m13Policy, "noble-security"), []string{"openssl", "wget", "libssl3t64"}; !slices.Equal(got, want) {
		t.Errorf("m13xOffered = %q, want %q", got, want)
	}
	if got, want := m13xFixes(m13Simulation), []string{"curl", "openssl"}; !slices.Equal(got, want) {
		t.Errorf("m13xFixes = %q, want %q", got, want)
	}
	u := rules.Updates{Upgradable: []rules.Upgradable{{Name: "openssl", From: "1", Security: true}, {Name: "tzdata", From: "1"}, {Name: "linux-image", Security: true}},
		HeldBack: []rules.Held{{Name: "curl", Security: true}, {Name: "docker-ce"}}}
	if got, want := m13xMarked(u), []string{"curl", "openssl"}; !slices.Equal(got, want) {
		t.Errorf("m13xMarked = %q, want %q", got, want)
	}

	const status = "Package: openssl\nStatus: install ok installed\nVersion: 3.0.13-1\nDepends: libssl3\n\nPackage: openssl-provider\nVersion: 3.0.13-1\n\nPackage: g++\nVersion: 4:13\nPriority: x\n"
	got, err := m13xOlder(status, []string{"openssl", "g++"})
	want := strings.NewReplacer("Version: 3.0.13-1\nDepends", "Version: 3.0.13-1~m13\nDepends", "Version: 4:13", "Version: 4:13~m13").Replace(status)
	if err != nil || got != want {
		t.Errorf("m13xOlder = %v\n%s\nwant\n%s", err, got, want)
	}
	_, err = m13xOlder(status, []string{"wget"})
	m13wants(t, "a package that is not there", err, "no version of wget")
}

func TestM13xTold(t *testing.T) {
	d := func(kind, host string, signed bool) m10Delivery {
		return m10Delivery{Kind: kind, Severity: "critical", HostID: host, Title: "New security findings on agent: 1 critical", Signed: signed}
	}
	ds := []m10Delivery{d(core.NotifyBaselineFindings, "h2", true), d(core.NotifyAlertFiring, "h1", true), d(core.NotifyBaselineFindings, "h1", true)}
	if got, err := m13xTold(ds, "h1"); err != nil || !slices.Equal(got, []string{"critical: New security findings on agent: 1 critical"}) {
		t.Errorf("m13xTold = %q, %v", got, err)
	}
	_, err := m13xTold([]m10Delivery{d(core.NotifyBaselineFindings, "h1", false)}, "h1")
	m13wants(t, "unsigned", err, "no valid signature")
}

// TestM13xKeys judges a host with the kernel keys that breakAndRepair breaks:
// each has to be a finding whose remedy names it, and gives it another value.
func TestM13xKeys(t *testing.T) {
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	f := facts.Facts{OS: &facts.OS{ID: "ubuntu", Version: "24.04"}}
	var keys []string
	for _, k := range m13Keys {
		f.Sysctls = append(f.Sysctls, facts.Sysctl{Key: strings.ReplaceAll(k.key, ".", "/"), Value: &k.bad})
		keys = append(keys, k.key)
	}
	var rep report.Report
	for _, o := range rules.Judge(rules.Answers{Facts: f}, rules.Rows{}, at, at).Outcomes {
		c, _ := o.Show(rules.Host{})
		for _, one := range o.Findings {
			c.Findings = append(c.Findings, one.Show(o.ID, rules.Host{Admin: true}))
		}
		rep.Checks = append(rep.Checks, c)
	}
	finds := m13xKeyFinds(rep, keys)
	if len(finds) != len(keys) {
		t.Errorf("%d findings about %d keys: %+v", len(finds), len(keys), finds)
	}
	for _, want := range finds {
		one, err := m13xFound(rep, want.check, want.object, want.severity)
		if err != nil {
			t.Fatal(err)
		}
		key, value, err := m13xSetting(one.Remedy)
		i := slices.IndexFunc(m13Keys, func(k struct{ key, bad string }) bool { return k.key == key })
		if err != nil || i < 0 || value == m13Keys[i].bad {
			t.Errorf("the remedy of %s sets %q to %q: %v", want.check, key, value, err)
		}
	}
	_, _, err := m13xSetting(report.Remedy{Page: "users", Text: "Set **x** to 1 and press **Review changes**."})
	m13wants(t, "another page", err, "no key and value")
}

// TestM13xRecording takes the recording of a container apart, as the probe
// writes one, and puts it together again.
func TestM13xRecording(t *testing.T) {
	raw, err := os.ReadFile("../../internal/modules/baseline/rules/testdata/fresh/ubuntu-24.04.json")
	if err != nil {
		t.Fatal(err)
	}
	var answers map[string]json.RawMessage
	if err := json.Unmarshal(raw, &answers); err != nil {
		t.Fatal(err)
	}
	delete(answers, "recordedAt")
	delete(answers, "firewall.exposure")
	failed := map[string]m13Refusal{"firewall.exposure": {Code: "module.unavailable", Detail: "module firewall is unavailable on host h1: install UFW"}}
	at := time.Date(2026, 12, 23, 4, 0, 0, 0, time.UTC)
	said, err := m13xJudged(at, answers, failed)
	m13wants(t, "a container's facts", err, `failed [{"part":"kernel"`)
	for _, want := range []string{"updates.security: finding", "firewall.off: unknown, Firewall is unavailable on this host: install UFW."} {
		if !strings.Contains(said, want) {
			t.Errorf("the rules do not say %q:\n%s", want, said)
		}
	}

	recording, err := m13xRecording(at, answers, failed)
	if err != nil {
		t.Fatal(err)
	}
	var again struct {
		RecordedAt time.Time
		Failed     map[string]m13Refusal
		Facts      facts.Facts `json:"baseline.host.facts"`
	}
	if err := json.Unmarshal(recording, &again); err != nil || !again.RecordedAt.Equal(at) || again.Failed["firewall.exposure"] != failed["firewall.exposure"] ||
		again.Facts.OS == nil {
		t.Errorf("the recording holds %+v, %v", again, err)
	}
	var taken strings.Builder
	for line := range strings.Lines(m13xPrinted("/out/a.json", recording)) {
		_, rest, ok := strings.Cut("2026-12-23T10:00:00Z         "+line, "a.json| ")
		if !ok {
			t.Fatalf("the line %q lacks the name of the file", line)
		}
		taken.WriteString(rest)
	}
	if taken.String() != string(recording) {
		t.Error("the lines of the log are not the recording")
	}
}

// m13wJob is what a job of the workflow has to be.
type m13wJob struct {
	name, step, test, flag string
	setup, args            []string
	uploads                []string
	timeout, limit         int // in minutes
	deadline               time.Duration
}

var m13wJobs = []m13wJob{
	{name: "vm-m13", step: "Run the M13 harness", test: "TestM13", flag: " -m13\n", setup: m4lSetup,
		args: []string{`-bin "$GITHUB_WORKSPACE/bin/darkpanel-linux-amd64"`, `-m2 "$GITHUB_WORKSPACE/bin/harness"`, `-commit "$GITHUB_SHA"`,
			`-workdir "$RUNNER_TEMP/harness-m13"`},
		uploads: []string{"name: logs-m13-${{ matrix.os }}", "/harness-m13/**/*.log"},
		timeout: 70, limit: 100, deadline: m13Deadline},
	{name: "vm-m13p", step: "Record what a fresh system answers", test: "TestM13BaselineProbe", flag: " -m13\n",
		setup: slices.DeleteFunc(slices.Clone(m4lSetup), func(s string) bool { return s == "name: darkpanel-harness" }),
		args: []string{`-bin "$GITHUB_WORKSPACE/bin/darkpanel-linux-amd64"`, `-m13-record "$RUNNER_TEMP/m13-recordings"`,
			`-workdir "$RUNNER_TEMP/harness-m13p"`},
		uploads: []string{"if: always()", "name: m13-recordings-${{ matrix.os }}", "path: ${{ runner.temp }}/m13-recordings",
			"name: logs-m13p-${{ matrix.os }}", "/harness-m13p/**/*.log"},
		timeout: 30, limit: 50, deadline: m13ProbeDeadline},
}

// m13wWorkflow checks the text of harness.yml for TestM13 and its probe: each
// job has the vm jobs' setup on the five OS images, its limit, a step that
// runs the test with the lab flags, a work directory of its own and a -timeout
// that covers the test's deadline, and its uploads; and no other job holds
// either test.
func m13wWorkflow(yml string) error {
	for _, name := range fpYmlJobs(yml) {
		if slices.ContainsFunc(m13wJobs, func(j m13wJob) bool { return j.name == name }) {
			continue
		}
		other, _ := m3dxExpoJob(yml, name)
		for _, text := range []string{"TestM13", "harness-m13", " -m13"} {
			if strings.Contains(other, text) {
				return fmt.Errorf("harness: the %s job holds %s, which belongs to vm-m13 or vm-m13p", name, text)
			}
		}
	}
	for _, j := range m13wJobs {
		if err := j.check(yml); err != nil {
			return err
		}
	}
	return nil
}

func (j m13wJob) check(yml string) error {
	job, ok := m3dxExpoJob(yml, j.name)
	if !ok {
		return fmt.Errorf("harness: the workflow has no %s job", j.name)
	}
	musts := []string{"needs: build", "runs-on: ubuntu-24.04", "fail-fast: false", "os: [ubuntu-22.04, ubuntu-24.04, ubuntu-26.04, debian-12, debian-13]"}
	for _, want := range slices.Concat(musts, j.setup, j.uploads) {
		if !strings.Contains(job, want) {
			return fmt.Errorf("harness: the %s job lacks %s", j.name, want)
		}
	}
	limit := m3dxExpoLimitRE.FindStringSubmatch(job)
	if limit == nil || limit[1] != strconv.Itoa(j.limit) || j.limit > m4lJobMax {
		return fmt.Errorf("harness: the %s job has the limit %q, want %d minutes", j.name, limit, j.limit)
	}
	run, ok := m4lStep(job, j.step)
	if !ok {
		return fmt.Errorf("harness: the %s job has no step named %q", j.name, j.step)
	}
	args := []string{"-run '^" + j.test + "$'", "-os ${{ matrix.os }}", j.flag, `-cache "$HOME/.cache/darkpanel-harness"`}
	for _, want := range append(args, j.args...) {
		if !strings.Contains(run, want) {
			return fmt.Errorf("harness: the step %q lacks %s", j.step, want)
		}
	}
	m := m3dxExpoTimeoutRE.FindStringSubmatch(run)
	switch {
	case m == nil:
		return fmt.Errorf("harness: the step %q has no -timeout <n>m", j.step)
	case m[1] != strconv.Itoa(j.timeout):
		return fmt.Errorf("harness: the step %q has -timeout %sm, want %dm", j.step, m[1], j.timeout)
	case time.Duration(j.timeout)*time.Minute < j.deadline+10*time.Minute, j.limit < j.timeout+20:
		return errors.New("harness: " + j.name + " leaves no room for the cleanups or the setup")
	}
	return nil
}

// TestM13wUnitWorkflowFile checks the committed workflow, which is the only
// place TestM13 and its probe run, and that the check refuses each break of
// the jobs.
func TestM13wUnitWorkflowFile(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/harness.yml")
	if err != nil {
		t.Fatal(err)
	}
	yml := string(b)
	if err := m13wWorkflow(yml); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, from, to, want string }{
		{"no job", "  vm-m13:\n", "  vm-other:\n", "vm-m13 or vm-m13p"},
		{"no probe", "  vm-m13p:\n", "  vm-other:\n", "vm-m13 or vm-m13p"},
		{"no step", "- name: Run the M13 harness", "- name: Run M13", `no step named "Run the M13 harness"`},
		{"wrong test", "-run '^TestM13$'", "-run '^TestM12$'", "^TestM13$"},
		{"wrong probe", "-run '^TestM13BaselineProbe$'", "-run '^TestM13$'", "TestM13BaselineProbe"},
		{"no builds", "          -m2 \"$GITHUB_WORKSPACE/bin/harness\"\n          -commit \"$GITHUB_SHA\"\n          -workdir \"$RUNNER_TEMP/harness-m13\"\n",
			"          -commit \"$GITHUB_SHA\"\n          -workdir \"$RUNNER_TEMP/harness-m13\"\n", "-m2"},
		{"no recordings", "          -m13-record \"$RUNNER_TEMP/m13-recordings\"\n", "", "-m13-record"},
		{"recordings that stay", "name: m13-recordings-${{ matrix.os }}", "name: other-${{ matrix.os }}", "m13-recordings-"},
		{"short timeout", "-timeout 70m -v -run '^TestM13$'", "-timeout 60m -v -run '^TestM13$'", "-timeout 60m"},
		{"short probe", "-timeout 30m -v -run '^TestM13BaselineProbe$'", "-timeout 20m -v -run '^TestM13BaselineProbe$'", "-timeout 20m"},
		{"no failure logs", "name: logs-m13-${{ matrix.os }}", "name: logs-x-${{ matrix.os }}", "logs-m13-"},
		{"test in another job", "-run '^TestM10$'", "-run '^TestM10$|^TestM13$'", "vm-m10 job holds TestM13"},
	} {
		if n := strings.Count(yml, c.from); n != 1 {
			t.Fatalf("%s: the workflow holds %q %d times, want once", c.name, c.from, n)
		}
		m13wants(t, c.name, m13wWorkflow(strings.Replace(yml, c.from, c.to, 1)), c.want)
	}
}
