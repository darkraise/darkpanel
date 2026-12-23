//go:build harness

package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	baseline "github.com/darkraise/darkpanel/internal/modules/baseline/controller"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
	"github.com/darkraise/darkpanel/internal/paths"
	"github.com/darkraise/darkpanel/internal/update"
	"github.com/darkraise/darkpanel/test/harness/vm"
)

// m13CheckWithin is how long a check that somebody asked for may take: the
// four minutes of its reads, and what it waits for a place.
const m13CheckWithin = 6 * time.Minute

// m13Run is what the steps of TestM13 share. The m12Run gives the commands on
// the agent's host, and host the actions there that are confirmed.
type m13Run struct {
	m12Run
	host *m9VM
}

// load reads the report of the agent's host.
func (r *m13Run) load(ctx context.Context) (report.Report, error) {
	var rep report.Report
	err := r.f.api.Read(ctx, "", "baseline.report.get/v1", baseline.HostInput{HostID: r.f.agentID}, &rep)
	return rep, err
}

// check does what Check now does and returns the report of the check that it
// starts. One that runs already may have looked at the host before the step
// changed it, so the next one counts then.
func (r *m13Run) check(t *testing.T) report.Report {
	t.Helper()
	before, err := r.load(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	r.eventually(t, m13CheckWithin, func(ctx context.Context) error {
		var asked baseline.CheckResult
		if err := r.f.api.Read(ctx, "", "baseline.report.check/v1", baseline.HostInput{HostID: r.f.agentID}, &asked); err != nil {
			return err
		}
		if asked.State != "started" {
			return fmt.Errorf("harness: Check now answers %q, want a check of its own", asked.State)
		}
		return nil
	})
	var rep report.Report
	r.eventually(t, m13CheckWithin, func(ctx context.Context) error {
		var err error
		if rep, err = r.load(ctx); err != nil {
			return err
		}
		return m13xEnded(before, rep)
	})
	if rep.Failed != nil {
		t.Fatalf("the check of %s failed: %s", rep.Failed.At, rep.Failed.Reason)
	}
	return rep
}

// m13xEnded accepts a report that a check has stored since before was read.
func m13xEnded(before, now report.Report) error {
	switch {
	case now.Checking != "":
		return fmt.Errorf("harness: the check is %s", now.Checking)
	case now.Failed != nil && (before.Failed == nil || before.Failed.At != now.Failed.At):
		return nil
	case now.CheckedAt == before.CheckedAt:
		return fmt.Errorf("harness: no check has stored a report since the one of %q", before.CheckedAt)
	}
	return nil
}

// facts reads the facts of the agent's host as a check does.
func (r *m13Run) facts(ctx context.Context) (facts.Facts, error) {
	var f facts.Facts
	err := r.f.api.Read(ctx, r.f.agentID, "baseline.host.facts/v1", rules.Input(false), &f)
	return f, err
}

// found requires that rep has a finding about object, and returns it.
func (r *m13Run) found(t *testing.T, rep report.Report, check, object, severity string) (report.Finding, bool) {
	t.Helper()
	f, err := m13xFound(rep, check, object, severity)
	if err != nil {
		t.Error(err)
	}
	return f, err == nil
}

func m13xFound(rep report.Report, check, object, severity string) (report.Finding, error) {
	c, err := m13xCheck(rep, check)
	if err != nil {
		return report.Finding{}, err
	}
	i := slices.IndexFunc(c.Findings, func(f report.Finding) bool { return f.Object == object })
	switch {
	case i < 0:
		return report.Finding{}, fmt.Errorf("harness: no finding about %q:\n%s", object, m13xSaid(c))
	case c.Findings[i].Severity != severity:
		return report.Finding{}, fmt.Errorf("harness: the finding about %q is %s, want %s:\n%s", object, c.Findings[i].Severity, severity, m13xSaid(c))
	}
	return c.Findings[i], nil
}

// m13xGone accepts a report whose check came to a result without a finding
// about object.
func m13xGone(rep report.Report, check, object string) error {
	c, err := m13xCheck(rep, check)
	switch {
	case err != nil:
		return err
	case slices.ContainsFunc(c.Findings, func(f report.Finding) bool { return f.Object == object }):
		return fmt.Errorf("harness: the finding about %q is still there:\n%s", object, m13xSaid(c))
	case c.Outcome == report.OutcomeUnknown:
		return fmt.Errorf("harness: nobody knows whether the finding about %q is gone:\n%s", object, m13xSaid(c))
	}
	return nil
}

func m13xCheck(rep report.Report, id string) (report.Check, error) {
	i := slices.IndexFunc(rep.Checks, func(c report.Check) bool { return c.ID == id })
	if i < 0 {
		return report.Check{}, fmt.Errorf("harness: the report of %q, in state %s, has no check %s", rep.CheckedAt, rep.State, id)
	}
	return rep.Checks[i], nil
}

// m13xSaid is a check with its findings, for the log.
func m13xSaid(c report.Check) string {
	var b strings.Builder
	b.WriteString(c.ID + ": " + c.Outcome)
	for _, s := range []string{c.Reason, c.Read} {
		if s != "" {
			b.WriteString(", " + s)
		}
	}
	for _, f := range c.Findings {
		fmt.Fprintf(&b, "\n  %s, %q: %s (value %q; read %s; remedy %s on page %q)", f.Severity, f.Object, f.Title, f.Value, f.Read, f.Remedy.Cause, f.Remedy.Page)
		if f.Unconfirmed {
			b.WriteString(" not confirmed")
		}
	}
	return b.String() + "\n"
}

// m13xText is what a report says besides the checks that passed or do not
// apply, for the log.
func m13xText(rep report.Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s, checked at %q, %s\n", rep.State, rep.CheckedAt, m3JSON(rep.Counts))
	if rep.Failed != nil {
		fmt.Fprintf(&b, "the check of %s failed: %s\n", rep.Failed.At, rep.Failed.Reason)
	}
	for _, c := range rep.Checks {
		if c.Outcome == report.OutcomeFinding || c.Outcome == report.OutcomeUnknown {
			b.WriteString(m13xSaid(c))
		}
	}
	return b.String()
}

// explain logs what a failed step leaves to look at, because the log of the
// test is all that comes back. It has a context of its own: that of the test
// may have ended.
func (r *m13Run) explain(t *testing.T, step string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if rep, err := r.load(ctx); err != nil {
		t.Logf("after %s: no report: %v", step, err)
	} else {
		t.Logf("after %s, the report of the agent's host: %s", step, m13xText(rep))
	}
	journal := func(unit string) string { return "sudo journalctl -u " + unit + " -n 60 --no-pager -o short-iso" }
	for _, look := range []struct {
		where string
		v     *vm.VM
		cmd   string
	}{
		{"agent", r.f.agent, journal(update.AgentUnit)},
		{"agent", r.f.agent, "date -u; uptime; free -m; systemctl --failed --no-legend --no-pager; sudo ss -Hltunp; sudo ufw status numbered; sudo docker ps -a"},
		{"controller", r.f.controller, journal(update.ControllerUnit)},
	} {
		out, err := look.v.Run(ctx, look.cmd)
		t.Logf("after %s, on the %s, %s (%v):\n%s", step, look.where, look.cmd, err, out)
	}
}

// query runs SQL on the controller's database as the account that owns it.
func (r *m13Run) query(t *testing.T, sql string) string {
	t.Helper()
	return strings.TrimSpace(m3Run(r.ctx, t, r.f.controller, "sudo -u darkpanel sqlite3 "+paths.Production().ControllerDB()+" "+m3Quote(".timeout 10000")+" "+m3Quote(sql)))
}

// quiet stops apt's daily work and waits for the end of a run of it, which
// would hold dpkg's lock and change what a check reads. A timer that is
// stopped stays turned on for the check.
func (r *m13Run) quiet(t *testing.T) {
	t.Helper()
	r.root(t, m13StopApt)
	r.eventually(t, 10*time.Minute, func(ctx context.Context) error {
		out, err := r.f.agent.Run(ctx, "systemctl is-active apt-daily.service apt-daily-upgrade.service || true")
		if err == nil && m13Active.MatchString(out) {
			err = fmt.Errorf("harness: apt's daily work still runs: %q", out)
		}
		return err
	})
}

// m13Active is a unit that runs in what systemctl is-active prints.
var m13Active = regexp.MustCompile(`(?m)^(active|activating|deactivating)$`)

const m13StopApt = "systemctl stop apt-daily.timer apt-daily-upgrade.timer"

// m13xDiff says which lines only one of two lists has.
func m13xDiff(what, first, second string, a, b []string) error {
	only := func(name string, in, other []string) (out []string) {
		for _, line := range in {
			if !slices.Contains(other, line) {
				out = append(out, "only "+name+": "+line)
			}
		}
		return out
	}
	lines := slices.Concat(only(first, a, b), only(second, b, a))
	if lines == nil {
		return nil
	}
	const most = 80
	if n := len(lines); n > most {
		lines = append(lines[:most], fmt.Sprintf("and %d more", n-most))
	}
	return fmt.Errorf("harness: %s differ:\n%s", what, strings.Join(lines, "\n"))
}

// m13Tools asks the host's own tools for what the facts say. Each of its
// sections has a heading, "== " and a name of m13xFacts.
func m13Tools(sysctls []string) string {
	return `set -uf
export LC_ALL=C
echo "== accounts"
getent -s files passwd | while IFS=: read -r name _ uid _ _ _ shell; do
	field=$(getent -s files shadow "$name" | cut -d: -f2)
	case "$field" in '') password=none ;; '$'*) password=set ;; *) password=locked ;; esac
	case "${shell##*/}" in nologin | false | sync) login=false ;; *) login=true ;; esac
	echo "$name $uid login=$login $password $(id -nG "$name" | tr ' ' '\n' | sort -u | paste -sd, -)"
done
echo "== listeners"
ss -Hltunp
echo "== setuid"
{
	find /usr /etc /opt /srv /tmp /var/tmp /dev/shm -xdev -type f -user root -perm -4000
	find /root /home -xdev -maxdepth 3 -type f -user root -perm -4000
} | while read -r file; do
	package=$(dpkg -S "$file" 2>/dev/null || dpkg -S "${file#/usr}" 2>/dev/null)
	echo "$file ${package%%:*}"
done
echo "== sysctls"
outside=$(ip -4 -o route show default | grep -o ' dev [^ ]*' | cut -d' ' -f3 | sort -u)
for key in ` + strings.Join(sysctls, " ") + `; do
	names=-
	case "$key" in *'*'*) names="all $outside" ;; esac
	for name in $names; do
		file=$(echo "$key" | tr . / | sed "s,\*,$name,")
		if [ -e "/proc/sys/$file" ]; then echo "$file $(sysctl -n "$file")"; else echo "$file absent"; fi
	done
done
echo "== kernel"
echo "apparmor $(cat /sys/module/apparmor/parameters/enabled) $(wc -l < /sys/kernel/security/apparmor/profiles)"
echo "clock $(timedatectl show -p NTPSynchronized --value)"
echo "system $(. /etc/os-release && echo "$ID $VERSION_ID $VERSION_CODENAME") $(systemd-detect-virt --container)"
echo "== containers"
docker ps -q | xargs -r docker inspect --format '{{json .}}'
`
}

// m13xTools reads what the script of m13Tools prints, as sorted lines by
// section.
func m13xTools(out string) (map[string][]string, error) {
	got := map[string][]string{}
	section := ""
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(line, "== "); ok {
			section, got[name] = name, []string{}
			continue
		}
		if line == "" {
			continue
		}
		var err error
		switch section {
		case "listeners":
			line, err = m13xSocket(line)
		case "containers":
			line, err = m13xInspected(line)
		}
		if err != nil {
			return nil, err
		}
		got[section] = append(got[section], strings.TrimSpace(line))
	}
	m13xSort(got)
	return got, nil
}

// m13xSort orders the lines of each section, each once.
func m13xSort(sections map[string][]string) {
	for name, lines := range sections {
		slices.Sort(lines)
		sections[name] = slices.Compact(lines)
	}
}

var m13Process = regexp.MustCompile(`\("([^"]+)",pid=`)

// m13xSocket is a line of ss as m13xFacts writes a listener.
func m13xSocket(line string) (string, error) {
	fields := strings.Fields(line)
	if len(fields) < 6 {
		return "", fmt.Errorf("harness: ss printed %q", line)
	}
	i := strings.LastIndex(fields[4], ":")
	addr, port := listenHost(fields[4]), fields[4][i+1:]
	if addr == "*" {
		addr = "::"
	}
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return "", fmt.Errorf("harness: ss printed %q: %w", line, err)
	}
	var names []string
	for _, m := range m13Process.FindAllStringSubmatch(line, -1) {
		names = append(names, m[1])
	}
	return fields[0] + " " + ip.Unmap().String() + " " + port + " " + m13xNames(names), nil
}

func m13xNames(names []string) string {
	return strings.Join(slices.Compact(slices.Sorted(slices.Values(names))), ",")
}

// m13xInspected is a container of docker inspect as m13xFacts writes one.
func m13xInspected(line string) (string, error) {
	var c struct {
		Name       string
		Config     struct{ User string }
		HostConfig struct {
			Privileged          bool
			PidMode             string
			CapAdd, SecurityOpt []string
		}
		Mounts []struct {
			Type, Source string
			RW           bool
		}
	}
	if err := json.Unmarshal([]byte(line), &c); err != nil {
		return "", fmt.Errorf("harness: docker inspect: %w", err)
	}
	user, _, _ := strings.Cut(c.Config.User, ":")
	var caps, mounts []string
	for _, name := range c.HostConfig.CapAdd {
		caps = append(caps, strings.TrimPrefix(name, "CAP_"))
	}
	for _, m := range c.Mounts {
		if m.Type == "bind" {
			mounts = append(mounts, m13xMount(m.Source, !m.RW))
		}
	}
	return m13xContainer(strings.TrimPrefix(c.Name, "/"), user == "" || user == "0" || user == "root", c.HostConfig.Privileged,
		c.HostConfig.PidMode == "host", caps, c.HostConfig.SecurityOpt, mounts), nil
}

func m13xMount(source string, readOnly bool) string {
	if readOnly {
		return source + ":ro"
	}
	return source + ":rw"
}

func m13xContainer(name string, root, privileged, hostPID bool, caps, options, mounts []string) string {
	return fmt.Sprintf("%s root=%t privileged=%t hostpid=%t caps=%s security=%s mounts=%s", name, root, privileged, hostPID,
		m13xNames(caps), m13xNames(options), m13xNames(mounts))
}

// m13xFacts writes the facts the way m13xTools does the answers of the host's
// tools.
func m13xFacts(f facts.Facts) (map[string][]string, error) {
	if f.OS == nil || f.Kernel == nil || f.Setuid == nil || f.Docker == nil {
		return nil, fmt.Errorf("harness: the facts lack a part: %s", m3JSON(f.Failed))
	}
	got := map[string][]string{"accounts": {}, "listeners": {}, "setuid": {}, "sysctls": {}, "containers": {}}
	add := func(section, line string) { got[section] = append(got[section], strings.TrimSpace(line)) }
	for _, a := range f.Accounts {
		add("accounts", fmt.Sprintf("%s %d login=%t %s %s", a.Name, a.UID, a.Login, a.Password, m13xNames(a.Groups)))
	}
	for _, l := range f.Listeners {
		add("listeners", fmt.Sprintf("%s %s %d %s", l.Proto, l.Addr, l.Port, m13xNames(strings.Split(l.Process, ", "))))
	}
	for _, s := range f.Setuid.Files {
		add("setuid", s.Path+" "+s.Package)
	}
	for _, s := range f.Sysctls {
		value := "absent"
		if s.Value != nil {
			value = *s.Value
		}
		add("sysctls", s.Key+" "+value)
	}
	word := func(on bool, yes, no string) string {
		if on {
			return yes
		}
		return no
	}
	container := f.OS.Container
	if container == "" {
		container = "none"
	}
	add("kernel", "apparmor "+word(f.Kernel.AppArmor, "Y", "N")+" "+strconv.Itoa(f.Kernel.Profiles))
	add("kernel", "clock "+word(f.Kernel.ClockSet, "yes", "no"))
	add("kernel", "system "+f.OS.ID+" "+f.OS.Version+" "+f.OS.Codename+" "+container)
	for _, c := range f.Docker.Containers {
		var mounts []string
		for _, m := range c.Mounts {
			mounts = append(mounts, m13xMount(m.Source, m.ReadOnly))
		}
		add("containers", m13xContainer(c.Name, c.Root, c.Privileged, c.HostPID, c.Caps, c.SecurityOpt, mounts))
	}
	m13xSort(got)
	return got, nil
}

// m13xSame accepts facts that say what the host's own tools say, and nothing
// that they could not read.
func m13xSame(f facts.Facts, tools string) error {
	said, err := m13xFacts(f)
	if err != nil {
		return err
	}
	host, err := m13xTools(tools)
	if err != nil {
		return err
	}
	var errs []error
	if len(f.Failed) > 0 || len(f.Cut) > 0 {
		errs = append(errs, fmt.Errorf("harness: the facts are not whole: failed %s, cut %q", m3JSON(f.Failed), f.Cut))
	}
	for _, section := range []string{"accounts", "listeners", "setuid", "sysctls", "kernel", "containers"} {
		if len(host[section]) == 0 {
			errs = append(errs, fmt.Errorf("harness: the host's tools say nothing of its %s", section))
		}
		errs = append(errs, m13xDiff(section, "in the facts", "on the host", said[section], host[section]))
	}
	return errors.Join(errs...)
}

// m13xOffered lists the packages of apt-cache policy whose installed version
// the archive suite offers, those of programs before libraries, which others
// need in a certain version.
func m13xOffered(policy, suite string) []string {
	var out []string
	name, installed := "", false
	for line := range strings.Lines(policy) {
		f := strings.Fields(line)
		switch {
		case len(f) == 1 && !strings.HasPrefix(line, " "):
			name, installed = strings.TrimSuffix(f[0], ":"), false
		case strings.HasPrefix(line, " *** "):
			installed = true
		case strings.HasPrefix(line, "        "):
			if installed && len(f) > 2 && strings.HasPrefix(f[2], suite+"/") && !slices.Contains(out, name) {
				out = append(out, name)
			}
		default:
			installed = false
		}
	}
	slices.SortStableFunc(out, func(a, b string) int {
		rank := func(name string) int {
			if strings.HasPrefix(name, "lib") || strings.HasPrefix(name, "linux-") {
				return 1
			}
			return 0
		}
		return rank(a) - rank(b)
	})
	return out
}

// m13Older ends a version that is older than the same without it.
const m13Older = "~m13"

// m13xOlder is dpkg's status file with an older version of each of names.
func m13xOlder(status string, names []string) (string, error) {
	paragraphs := strings.Split(status, "\n\n")
	for _, name := range names {
		done := false
		for i, p := range paragraphs {
			if !strings.HasPrefix(strings.TrimLeft(p, "\n"), "Package: "+name+"\n") {
				continue
			}
			before, after, ok := strings.Cut(p, "\nVersion: ")
			version, rest, _ := strings.Cut(after, "\n")
			if ok {
				paragraphs[i], done = before+"\nVersion: "+version+m13Older+"\n"+rest, true
			}
		}
		if !done {
			return "", fmt.Errorf("harness: dpkg's status file has no version of %s", name)
		}
	}
	return strings.Join(paragraphs, "\n\n"), nil
}

// m13Inst is an upgrade in what apt-get -s prints; a package that is not
// installed yet has no version in brackets.
var m13Inst = regexp.MustCompile(`^Inst (\S+) \[[^\]]+\] \(\S+ ([^)]*)\)`)

// m13Security is the suite of a security archive among those of an upgrade.
var m13Security = regexp.MustCompile(`-security[,\s]`)

// m13xFixes lists the installed packages that a simulation of apt-get upgrades
// from a security archive.
func m13xFixes(simulation string) []string {
	out := []string{}
	for line := range strings.Lines(simulation) {
		if m := m13Inst.FindStringSubmatch(line); m != nil && m13Security.MatchString(m[2]+" ") {
			out = append(out, m[1])
		}
	}
	slices.Sort(out)
	return out
}

// m13xMarked lists the installed packages that system.updates calls a security
// fix.
func m13xMarked(u rules.Updates) []string {
	out := []string{}
	for _, p := range u.Upgradable {
		if p.Security && p.From != "" {
			out = append(out, p.Name)
		}
	}
	for _, p := range u.HeldBack {
		if p.Security {
			out = append(out, p.Name)
		}
	}
	slices.Sort(out)
	return out
}

// m13xTold lists the messages about findings of host, as "<severity>: <title>".
func m13xTold(ds []m10Delivery, host string) ([]string, error) {
	out := []string{}
	for _, d := range ds {
		if d.Kind != core.NotifyBaselineFindings || d.HostID != host {
			continue
		}
		if !d.Signed {
			return nil, fmt.Errorf("harness: the message %q has no valid signature", d.Title)
		}
		out = append(out, d.Severity+": "+d.Title)
	}
	return out, nil
}

var m13Setting = regexp.MustCompile(`^Set \*\*([a-z0-9_.]+)\*\* to (\S+) and press`)

// m13xSetting is the kernel key that a remedy on the page Tuning names, and
// the value to give it.
func m13xSetting(remedy report.Remedy) (key, value string, err error) {
	m := m13Setting.FindStringSubmatch(remedy.Text)
	if m == nil || remedy.Page != "tuning" {
		return "", "", fmt.Errorf("harness: no key and value in the remedy %q on page %q", remedy.Text, remedy.Page)
	}
	return m[1], m[2], nil
}

// m13Refusal is why a read gave no answer.
type m13Refusal struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// m13xRecording is what a host answered at a moment, in the form that
// TestFreshSystems of the rules reads: each answer under the name of its read,
// and why there is none under failed.
func m13xRecording(at time.Time, answers map[string]json.RawMessage, failed map[string]m13Refusal) ([]byte, error) {
	all := map[string]any{"recordedAt": at.UTC().Format(time.RFC3339)}
	for read, raw := range answers {
		all[read] = raw
	}
	if len(failed) > 0 {
		all["failed"] = failed
	}
	b, err := json.MarshalIndent(all, "", " ")
	return append(b, '\n'), err
}

// m13xPrinted is a recording for the log, from which
//
//	sed -n 's/^.*<file>| //p'
//
// takes it again.
func m13xPrinted(file string, recording []byte) string {
	var b strings.Builder
	for line := range strings.Lines(string(recording)) {
		b.WriteString(path.Base(file) + "| " + line)
	}
	return b.String()
}
