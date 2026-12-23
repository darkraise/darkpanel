//go:build harness

package harness

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
	"github.com/darkraise/darkpanel/internal/modules/docker"
	"github.com/darkraise/darkpanel/internal/modules/notify"
	"github.com/darkraise/darkpanel/internal/modules/system"
	"github.com/darkraise/darkpanel/internal/modules/tuning"
	"github.com/darkraise/darkpanel/internal/modules/users"
	"github.com/darkraise/darkpanel/internal/update"
	"github.com/darkraise/darkpanel/test/harness/vm"
)

// clean runs a command on the agent's host when the step ends, however it
// ends.
func (r *m13Run) clean(t *testing.T, cmd string) {
	t.Cleanup(func() {
		if out, err := r.f.agent.Run(r.ctx, "sudo bash -c "+m3Quote(cmd)); err != nil {
			t.Logf("clean up: %v\n%s", err, out)
		}
	})
}

// serve holds a TCP port of the agent's host open until the step ends.
func (r *m13Run) serve(t *testing.T, unit, addr string, port int) {
	t.Helper()
	script := fmt.Sprintf("import socket,time\ns=socket.create_server((%q,%d))\ntime.sleep(7200)\n", addr, port)
	r.root(t, "systemd-run --quiet --collect --unit="+unit+" /usr/bin/python3 -c "+m3Quote(script))
	r.clean(t, "systemctl stop "+unit)
	r.eventually(t, time.Minute, func(ctx context.Context) error {
		_, err := r.f.agent.Run(ctx, fmt.Sprintf("ss -Hltn 'sport = :%d' | grep .", port))
		return err
	})
}

// factsMatch: what the agent reads of its host is what the host's own
// tools say of it.
func (r *m13Run) factsMatch(t *testing.T) {
	r.retry(t, "docker pull --quiet "+m12Busybox)
	r.clean(t, "docker rm -f m13-plain m13-caps m13-rights; docker volume rm m13-data; true")
	for _, flags := range []string{
		"--name m13-plain --user 1000:1000 -v /srv:/data:ro",
		"--name m13-caps --cap-add NET_ADMIN --cap-add SYS_ADMIN --security-opt apparmor=unconfined --security-opt no-new-privileges -v m13-data:/data",
		"--name m13-rights --privileged --pid host -v /:/host -v /var/run/docker.sock:/var/run/docker.sock:ro",
	} {
		r.root(t, "docker run -d --init "+flags+" "+m12Busybox+" tail -f /dev/null")
	}
	// Two that no package brought, and one that does not start as root.
	home := "/home/" + vm.User + "/bin"
	r.clean(t, "rm -rf /usr/local/bin/m13-setuid /usr/local/bin/m13-other "+home)
	r.root(t, "install -m 4755 /bin/true /usr/local/bin/m13-setuid && install -D -m 4755 /bin/true "+home+"/m13-setuid"+
		" && install -o nobody -m 4755 /bin/true /usr/local/bin/m13-other")

	tools := "sudo bash -c " + m3Quote(m13Tools(rules.Input(false).Sysctls))
	// A socket can come or go between the two looks, so both look again.
	r.eventually(t, 3*time.Minute, func(ctx context.Context) error {
		start := time.Now()
		f, err := r.facts(ctx)
		if err != nil {
			return err
		}
		took := time.Since(start)
		out, err := r.f.agent.Run(ctx, tools)
		if err != nil {
			return err
		}
		if err := m13xSame(f, out); err != nil {
			return err
		}
		t.Logf("%d accounts, %d listeners, %d setuid files, %d kernel keys and %d containers are the same; the facts took %s",
			len(f.Accounts), len(f.Listeners), len(f.Setuid.Files), len(f.Sysctls), len(f.Docker.Containers), took.Round(time.Millisecond))
		return nil
	})
}

// sshdStopped: the settings of an SSH server that does not run are read
// where sshd can tell them without /run/sshd. Where it cannot, the checks of
// SSH say so in its words, and every other one has a result.
func (r *m13Run) sshdStopped(t *testing.T) {
	before, err := r.load(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	units := strings.Join(strings.Fields(r.root(t, "for u in ssh.socket ssh.service; do ! systemctl -q is-active $u || echo $u; done")), " ")
	if units == "" {
		t.Fatal("neither ssh.socket nor ssh.service is active")
	}
	back := "mkdir -p /run/sshd && systemctl start " + units
	t.Cleanup(func() {
		out, err := r.f.agent.Run(r.ctx, "sudo bash -c "+m3Quote(back))
		t.Logf("start %s again: %v %s", units, err, out)
		if err := eventually(r.ctx, 4*time.Minute, func(ctx context.Context) error {
			out, err := r.f.agent.Run(ctx, "timeout 10 bash -c 'exec 3<>/dev/tcp/127.0.0.1/22 && head -c 4 <&3'")
			if err == nil && out != "SSH-" {
				err = fmt.Errorf("harness: port 22 says %q, want an SSH server", out)
			}
			return err
		}); err != nil {
			t.Errorf("SSH does not come back: %v", err)
		}
	})
	// The connection that this comes over outlives the server. The timer brings
	// the server back should the connection break all the same.
	r.root(t, "systemd-run --quiet --collect --unit=m13-ssh --on-active=120 bash -c "+m3Quote(back)+
		" && systemctl stop ssh.socket ssh.service && rm -rf /run/sshd")
	r.root(t, "[ ! -e /run/sshd ] && ! ss -Hltn 'sport = :22' | grep .")

	mute := slices.Contains([]string{"debian-12", "ubuntu-22.04"}, r.f.os.ID) // their sshd does not know -G
	f, err := r.facts(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if f.SSH == nil {
		t.Fatalf("the facts say nothing of SSH: %s", m3JSON(f.Failed))
	}
	t.Logf("sshd refuses: %q; %d settings", f.SSH.Refused, len(f.SSH.Settings))
	if refused := f.SSH.Refused != ""; refused != mute || !refused && len(f.SSH.Settings) == 0 {
		t.Errorf("sshd refuses its settings with %q and gives %d, want it to refuse: %t", f.SSH.Refused, len(f.SSH.Settings), mute)
	}
	var st users.SshdState
	err = r.f.api.Read(r.ctx, r.f.agentID, "users.sshd.get/v1", struct{}{}, &st)
	switch t.Logf("users.sshd.get: %v, %s", err, m3JSON(st.Effective)); {
	case mute:
	case err != nil:
		t.Errorf("users.sshd.get with SSH stopped: %v", err)
	case st.Effective.PermitRootLogin == "":
		t.Errorf("users.sshd.get gives no settings: %s", m3JSON(st))
	}

	rep := r.check(t)
	for _, c := range rep.Checks {
		half := c.Outcome == report.OutcomeUnknown || c.Outcome == report.OutcomeFinding && c.Reason != ""
		if c.Group == "SSH" && mute {
			if c.Outcome != report.OutcomeUnknown || !strings.Contains(c.Reason, "/run/sshd") {
				t.Errorf("without sshd's settings, want it unknown in sshd's words: %s", m13xSaid(c))
			}
			continue
		}
		if was, err := m13xCheck(before, c.ID); half && (err != nil || was.Outcome != report.OutcomeUnknown) {
			t.Errorf("a stopped SSH server costs this check its result: %s", m13xSaid(c))
		}
	}
}

// securityUpdates: system.updates marks as security fixes what apt
// itself would install from the security archive alone.
func (r *m13Run) securityUpdates(t *testing.T) {
	const status, saved = "/var/lib/dpkg/status", "/var/lib/dpkg/status.m13"
	suite := r.root(t, `. /etc/os-release && echo "$VERSION_CODENAME-security"`)
	policy := func(names string) string { return r.root(t, "LC_ALL=C apt-cache policy "+names) }
	offered := m13xOffered(policy(`$(dpkg-query -W -f '${db:Status-Status} ${Package}\n' | awk '$1 == "installed" {print $2}')`), suite)
	installed := r.root(t, "cp -p "+status+" "+saved+" && cat "+status) + "\n"
	r.clean(t, "cp -p "+saved+" "+status+" && rm "+saved)

	// Two packages get an older version that the others can live with.
	var older []string
	var last error
	set := func(names []string) {
		text, err := m13xOlder(installed, names)
		if err != nil {
			t.Fatal(err)
		}
		r.put(t, status, "0644", []byte(text))
	}
	for _, name := range offered {
		if len(older) == 2 {
			break
		}
		try := append(slices.Clone(older), name)
		set(try)
		if _, last = r.f.agent.Run(r.ctx, "sudo apt-get -o DPkg::Lock::Timeout=300 check"); last == nil {
			older = try
		}
	}
	if len(older) < 2 {
		t.Fatalf("of the %d installed packages in %s only %q can be older; the last error: %v\n%q", len(offered), suite, older, last, offered)
	}
	set(older)
	// Before the hold: apt 3.2 leaves a held package out in spite of --ignore-hold.
	fixes := m13xFixes(r.root(t, "LC_ALL=C apt-get -s -t "+suite+" dist-upgrade"))
	r.root(t, "apt-mark hold "+older[1])

	var u rules.Updates
	if err := r.f.api.Resource(r.ctx, r.f.agentID, "system.updates", &u); err != nil {
		t.Fatal(err)
	}
	marked := m13xMarked(u)
	t.Logf("%s set back, the second on hold; %d packages marked, %d in the simulation", older, len(marked), len(fixes))
	if err := m13xDiff("the security fixes", "marked by system.updates", "in the simulation", marked, fixes); err != nil {
		names := slices.DeleteFunc(slices.Concat(marked, fixes), func(n string) bool { return slices.Contains(marked, n) && slices.Contains(fixes, n) })
		t.Errorf("%v\n%s\n%s", err, policy(strings.Join(names, " ")), m3JSON(u))
	}
	for _, name := range older {
		if !slices.Contains(marked, name) || !slices.Contains(fixes, name) {
			t.Errorf("%s has an older version than %s offers; marked %t, in the simulation %t\n%s", name, suite,
				slices.Contains(marked, name), slices.Contains(fixes, name), policy(name))
		}
	}
}

// message: a new critical finding sends one message, and its next check
// none.
func (r *m13Run) message(t *testing.T) {
	hook := m10StartHook(t, rand.Text())
	r.eventually(t, time.Minute, func(ctx context.Context) error {
		_, err := r.f.controller.Run(ctx, "curl -fsS --max-time 10 -o /dev/null -X POST --data '{}' "+hook.url())
		return err
	})
	var ch notify.Channel
	in := notify.ChannelInput{Kind: "webhook", Name: "M13 runner", MinSeverity: "info", Webhook: &notify.WebhookInput{URL: hook.url(), Secret: hook.secret}}
	if _, err := r.f.api.Apply(r.ctx, "", "notify.channel.create/v1", in, &ch); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := r.f.api.Apply(r.ctx, "", "notify.channel.delete/v1", notify.ChannelIDInput{ID: ch.ID}, nil); err != nil {
			t.Logf("delete the channel: %v", err)
		}
	})

	r.serve(t, "m13-redis", agentIPv4, 6379)
	r.root(t, "ufw allow 6379/tcp")
	r.clean(t, "ufw delete allow 6379/tcp")
	r.eventually(t, time.Minute, func(ctx context.Context) error {
		_, err := r.f.scanner.Run(ctx, "timeout 10 bash -c '</dev/tcp/"+agentIPv4+"/6379'")
		return err
	})
	told := func(context.Context) error {
		want := []string{"critical: New security findings on agent: 1 critical"}
		got, err := m13xTold(hook.deliveries(), r.f.agentID)
		if err == nil && !slices.Equal(got, want) {
			err = fmt.Errorf("harness: the webhook got %q about the agent's findings, want %q", got, want)
		}
		return err
	}
	r.found(t, r.check(t), "ports.no-login-service", "port:tcp/6379", report.SeverityCritical)
	r.eventually(t, 3*time.Minute, told)
	r.found(t, r.check(t), "ports.no-login-service", "port:tcp/6379", report.SeverityCritical)
	select {
	case <-r.ctx.Done():
	case <-time.After(45 * time.Second):
	}
	if err := told(r.ctx); err != nil {
		t.Errorf("after the next check: %v", err)
	}
}

// m13Finds is a finding that a broken setting has to show.
type m13Finds struct{ check, object, severity, page string }

// m13Break is what breakAndRepair breaks of one group of checks, and how the
// remedy of what it finds is carried out.
type m13Break struct {
	group  string
	finds  []m13Finds
	repair func(t *testing.T, found []report.Finding)
}

// m13Keys are the kernel keys that the page Tuning sets back, with a value
// that a check refuses.
var m13Keys = []struct{ key, bad string }{
	{"kernel.randomize_va_space", "0"}, {"kernel.unprivileged_bpf_disabled", "0"},
	{"fs.protected_symlinks", "0"}, {"fs.protected_hardlinks", "0"}, {"fs.protected_fifos", "0"}, {"fs.protected_regular", "0"},
	{"fs.suid_dumpable", "1"}, {"net.ipv4.tcp_syncookies", "0"}, {"kernel.dmesg_restrict", "0"}, {"kernel.yama.ptrace_scope", "0"},
	{"kernel.kptr_restrict", "0"}, {"kernel.apparmor_restrict_unprivileged_userns", "0"},
}

const (
	m13Guest = "m13guest"
	m13Proxy = "m13-proxy"
	m13Dir   = "/srv/" + m13Proxy
)

// breakAndRepair: a setting of each group is broken by hand, the next
// check finds each, the remedies that the report gives are carried out, and
// the check after that finds none of them.
func (r *m13Run) breakAndRepair(t *testing.T) {
	before, err := r.load(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("before: %s", m13xText(before))
	// Without automatic updates a security fix that waits is as severe.
	automatic := report.SeverityMedium
	if c, err := m13xCheck(before, "updates.security"); err == nil && len(c.Findings) > 0 && c.Findings[0].Severity == report.SeverityHigh {
		automatic = report.SeverityHigh
	}

	r.rootInput(t, "let root in with a password", "set -e\necho 'root:"+rand.Text()+`' | chpasswd
printf 'PermitRootLogin yes\nPasswordAuthentication yes\n' > /etc/ssh/sshd_config.d/10-m13.conf
systemctl try-reload-or-restart ssh.service
`)
	r.clean(t, "usermod -p '*' root; rm -f /etc/ssh/sshd_config.d/10-m13.conf; systemctl try-reload-or-restart ssh.service")
	r.clean(t, "userdel -r "+m13Guest+" 2>/dev/null; rm -f /usr/local/bin/m13-backup /usr/local/bin/m13-setuid")
	r.root(t, "useradd -m -s /bin/bash "+m13Guest+" && passwd -d "+m13Guest+
		" && install -o "+m13Guest+" -m 0755 /bin/true /usr/local/bin/m13-backup && install -m 4755 /bin/true /usr/local/bin/m13-setuid")
	r.root(t, `printf 'APT::Periodic::Update-Package-Lists "0";\nAPT::Periodic::Unattended-Upgrade "0";\n' > /etc/apt/apt.conf.d/20auto-upgrades`)
	r.serve(t, "m13-postgres", "0.0.0.0", 5432)
	r.root(t, "ufw allow 5432/tcp")
	r.clean(t, "ufw delete allow 5432/tcp || true")
	r.proxy(t, "    privileged: true\n    volumes: [\"/var/run/docker.sock:/var/run/docker.sock:ro\"]\n")
	compose := "docker compose -p " + m13Proxy + " -f " + m13Dir + "/compose.yaml "
	r.retry(t, "docker pull --quiet "+m12Busybox)
	r.root(t, compose+"up -d")
	r.clean(t, compose+"down")
	var set strings.Builder
	for _, k := range m13Keys {
		// A kernel lacks some of the keys, one can be locked until the next
		// start, and Ubuntu's sysctl calls a refused write a success.
		fmt.Fprintf(&set, "sysctl -q -w %[1]s=%[2]s; [ \"$(sysctl -n %[1]s)\" != %[2]s ] || echo %[1]s\n", k.key, k.bad)
	}
	keys := strings.Fields(r.root(t, "exec 2>/dev/null\n"+set.String()))
	if r.f.os.Family == "debian" { // it ships both at 0, which a check accepts there
		keys = slices.DeleteFunc(keys, func(key string) bool {
			return key == "kernel.kptr_restrict" || key == "kernel.apparmor_restrict_unprivileged_userns"
		})
	}
	t.Logf("kernel keys broken: %q", keys)

	rep := r.check(t)
	t.Logf("broken: %s", m13xText(rep))
	breaks := []m13Break{
		{"ssh", []m13Finds{{"ssh.root-password", "", report.SeverityCritical, "users"}}, r.repairSSH},
		{"accounts", []m13Finds{{"accounts.empty-password", "account:" + m13Guest, report.SeverityHigh, "users"}}, r.repairAccount},
		{"updates", []m13Finds{{"updates.automatic", "", automatic, "system"}}, func(t *testing.T, _ []report.Finding) {
			r.host.apply(t, "system.autoupdates.set", m3JSON(system.AutoupdatesInput{Enabled: true}), "")
		}},
		{"firewall-and-ports", []m13Finds{{"ports.internal-service", "port:tcp/5432", report.SeverityHigh, "firewall"}}, r.repairPort},
		{"docker", []m13Finds{
			{"docker.socket-mount", "compose:" + m13Proxy + "/proxy", report.SeverityHigh, "docker"},
			{"docker.privileged", "compose:" + m13Proxy + "/proxy", report.SeverityHigh, "docker"},
		}, r.repairProxy},
		{"files-and-services", []m13Finds{
			{"files.root-runs-writable", "file:/usr/local/bin/m13-backup", report.SeverityHigh, ""},
			{"files.setuid-unowned", "file:/usr/local/bin/m13-setuid", report.SeverityHigh, ""},
		}, r.repairByCommand},
		{"kernel", m13xKeyFinds(rep, keys), r.repairKernel},
	}
	if n := len(breaks[len(breaks)-1].finds); n != len(keys) || n == 0 {
		t.Errorf("%d findings have a remedy for one of the %d broken kernel keys %q", n, len(keys), keys)
	}
	for _, b := range breaks {
		var found []report.Finding
		for _, want := range b.finds {
			if f, ok := r.found(t, rep, want.check, want.object, want.severity); ok {
				found = append(found, f)
				if f.Remedy.Page != want.page {
					t.Errorf("the remedy of %s is on page %q, want %q: %s", want.check, f.Remedy.Page, want.page, m3JSON(f.Remedy))
				}
			}
		}
		if len(found) == len(b.finds) {
			t.Run(b.group, func(t *testing.T) { b.repair(t, found) })
		}
	}

	rep = r.check(t)
	t.Logf("repaired: %s", m13xText(rep))
	for _, b := range breaks {
		for _, f := range b.finds {
			if err := m13xGone(rep, f.check, f.object); err != nil {
				t.Errorf("after the repair of %s: %v", b.group, err)
			}
		}
	}
}

// m13xKeyFinds are the findings of rep whose remedy is one of the kernel keys.
func m13xKeyFinds(rep report.Report, keys []string) (out []m13Finds) {
	for _, c := range rep.Checks {
		for _, f := range c.Findings {
			if f.Remedy.Page == "tuning" && slices.Contains(keys, f.Remedy.Cause) {
				out = append(out, m13Finds{c.ID, f.Object, f.Severity, "tuning"})
			}
		}
	}
	return out
}

// repairSSH sets what Edit hardening does. Password sign-in was off before
// the step, and the account it makes gets a password.
func (r *m13Run) repairSSH(t *testing.T, _ []report.Finding) {
	off := false
	r.host.apply(t, "users.sshd.apply", m3JSON(users.SshdInput{SshdSettings: users.SshdSettings{
		PermitRootLogin: "prohibit-password", PasswordAuthentication: &off}}), "")
}

func (r *m13Run) repairAccount(t *testing.T, _ []report.Finding) {
	r.stepUp(t)
	r.host.apply(t, "users.password.set", m3JSON(users.PasswordInput{Name: m13Guest, Password: rand.Text()}), "")
}

func (r *m13Run) repairPort(t *testing.T, _ []report.Finding) {
	st, err := r.f.api.m3Status(r.ctx, r.f.agentID)
	if err != nil {
		t.Fatal(err)
	}
	rule, ok := m3FindRule(st.Rules, m3ManualPort("5432", ""))
	if !ok {
		t.Fatalf("the firewall lists no rule for 5432/tcp: %s", m3JSON(st.Rules))
	}
	r.host.apply(t, "firewall.rule.delete", m3JSON(map[string]any{"id": rule.ID, "manual": true}), "")
}

// proxy writes the Compose file of a container with settings of its own.
func (r *m13Run) proxy(t *testing.T, settings string) {
	t.Helper()
	m4cWrite(r.ctx, t, r.f.agent, m13Dir+"/compose.yaml", "services:\n  proxy:\n    image: "+m12Busybox+"\n    init: true\n    command: "+m12Forever+"\n"+settings)
}

// repairProxy leaves out of the Compose file what the remedies name, and lets
// Darkpanel apply it.
func (r *m13Run) repairProxy(t *testing.T, _ []report.Finding) {
	m4cWaitProject(r.ctx, t, r.f, m13Proxy, func(p docker.Project) error {
		if p.Running != 1 {
			return fmt.Errorf("harness: %d containers of %s run, want 1", p.Running, m13Proxy)
		}
		return nil
	})
	r.proxy(t, "")
	r.host.apply(t, "docker.compose.up", m3JSON(docker.ComposeInput{Project: m13Proxy}), "")
}

// repairByCommand runs the commands of the remedies as the report gives them.
func (r *m13Run) repairByCommand(t *testing.T, found []report.Finding) {
	for _, f := range found {
		if len(f.Remedy.Commands) == 0 {
			t.Errorf("the remedy of %q has no command: %s", f.Title, m3JSON(f.Remedy))
		}
		for _, c := range f.Remedy.Commands {
			t.Logf("%s: %s %s", c.Label, c.Text, r.root(t, c.Text))
		}
	}
}

func (r *m13Run) repairKernel(t *testing.T, found []report.Finding) {
	values := map[string]string{}
	for _, f := range found {
		key, value, err := m13xSetting(f.Remedy)
		if err != nil {
			t.Fatal(err)
		}
		values[key] = value
	}
	r.host.apply(t, "tuning.sysctl.apply", m3JSON(tuning.SysctlInput{Values: values}), "")
}

// writesNothing: a check leaves /etc and the units as they are.
func (r *m13Run) writesNothing(t *testing.T) {
	const look = `find /etc -xdev -printf '%p %y %m %U:%G %s %T@ %l\n' && find /etc -xdev -type f -exec sha256sum {} + && ` +
		`systemctl list-unit-files --no-legend --no-pager --plain | grep -v ' transient '`
	lines := func() []string { return strings.Split(r.root(t, "set -o pipefail; "+look), "\n") }
	before := lines()
	r.check(t)
	after := lines()
	if err := m13xDiff("/etc and the units", "before the check", "after it", before, after); err != nil {
		t.Error(err)
	}
	t.Logf("%d lines about /etc and the units are the same", len(before))
}

// missedMinute: a host whose daily minute passed while the controller
// did not run is checked soon after its start.
func (r *m13Run) missedMinute(t *testing.T) {
	before, err := r.load(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	control := func(verb string) error {
		_, err := r.f.controller.Run(r.ctx, "sudo systemctl "+verb+" "+update.ControllerUnit)
		return err
	}
	t.Cleanup(func() { _ = control("start") })
	if err := control("stop"); err != nil {
		t.Fatal(err)
	}
	back := r.query(t, "UPDATE baseline_reports SET checked_at = strftime('%Y-%m-%dT%H:%M:%SZ', checked_at, '-25 hours') WHERE host_id = '"+
		r.f.agentID+"' RETURNING checked_at")
	if back == "" || back >= before.CheckedAt {
		t.Fatalf("the report of %s is set back to %q, want a day before", before.CheckedAt, back)
	}
	start := time.Now()
	if err := control("start"); err != nil {
		t.Fatal(err)
	}
	r.eventually(t, 5*time.Minute, func(ctx context.Context) error {
		rep, err := r.load(ctx)
		if err == nil && rep.CheckedAt <= before.CheckedAt {
			err = fmt.Errorf("harness: the last report is of %q, check %q, failed %s", rep.CheckedAt, rep.Checking, m3JSON(rep.Failed))
		}
		return err
	})
	took := time.Since(start).Round(time.Second)
	t.Logf("set back to %s; checked %s after the controller's start", back, took)
	if took > 3*time.Minute { // two ticks and the check
		t.Errorf("the check came %s after the controller's start, want it at its next tick", took)
	}
}

// cost: a check is over within a minute on one processor, and leaves
// the agent as small as TestFootprint wants it.
func (r *m13Run) cost(t *testing.T) {
	r.root(t, "systemctl set-property --runtime "+update.AgentUnit+" CPUQuota=100%")
	r.clean(t, "systemctl set-property --runtime "+update.AgentUnit+" CPUQuota=")
	cpu := func() float64 {
		n, _ := strconv.ParseFloat(r.root(t, "systemctl show -p CPUUsageNSec --value "+update.AgentUnit), 64)
		return n / 1e9
	}
	used := cpu()
	r.check(t)
	used = cpu() - used
	ms, err := strconv.Atoi(r.query(t, "SELECT took_ms FROM baseline_reports WHERE host_id = '"+r.f.agentID+"'"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the check took %d ms, and the agent %.1f s of processor time", ms, used)
	if ms >= 60_000 {
		t.Errorf("the check took %d ms, want less than 60 s", ms)
	}

	select {
	case <-r.ctx.Done():
		t.Fatal(r.ctx.Err())
	case <-time.After(10 * time.Minute):
	}
	pid, err := fpMainPID(r.ctx, r.f.agent, update.AgentUnit)
	if err != nil {
		t.Fatal(err)
	}
	var samples []int64
	for range 6 {
		rss, err := fpRSS(r.ctx, r.f.agent, pid)
		if err != nil {
			t.Fatal(err)
		}
		samples = append(samples, rss)
		time.Sleep(fpSampleEvery)
	}
	t.Logf("10 minutes later the agent holds %v bytes", samples)
	if err := fpCheckBudget("agent", samples, fpAgentMax, len(samples)); err != nil {
		t.Error(err)
	}
}

// fromNothing: on a Debian without a firewall a check makes the kernel
// load no module, and the remedy of what it finds leads to a firewall without
// a restart of the agent.
func (r *m13Run) fromNothing(t *testing.T) {
	onlyOn(t, "debian-12", "debian-13")
	r.root(t, "DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=600 -y -q purge "+
		"ufw nftables iptables docker-ce docker-ce-cli containerd.io docker-compose-plugin tailscale")
	if err := r.f.agent.Reboot(r.ctx); err != nil {
		t.Fatal(err)
	}
	waitHosts(r.ctx, t, r.f, 5*time.Minute, hostsAt(versionN, r.f.agentID))
	t.Logf("the host is %s", r.root(t, "timeout 180 systemctl is-system-running --wait || true"))
	r.quiet(t)
	agent := func() string { return r.root(t, "systemctl show -p InvocationID --value "+update.AgentUnit) }
	modules := func() []string { return strings.Fields(r.root(t, "cut -d' ' -f1 /proc/modules | sort")) }

	run, loaded := agent(), modules()
	if slices.Contains(loaded, "nf_tables") {
		t.Errorf("nf_tables is loaded before the check, so nothing shows that the check does not load it: %q", loaded)
	}
	rep := r.check(t)
	if err := m13xDiff("the kernel's modules", "before the check", "after it", loaded, modules()); err != nil {
		t.Error(err)
	}
	t.Logf("without a firewall: %s", m13xText(rep))
	c, err := m13xCheck(rep, "firewall.off")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Findings) != 1 || c.Findings[0].Remedy.Cause != "missing" || c.Findings[0].Remedy.Page != "system/packages" {
		t.Fatalf("want one finding whose remedy is to install ufw on the page of the packages: %s", m13xSaid(c))
	}

	r.host.apply(t, "system.packages.install", m3JSON(system.InstallInput{Names: []string{"ufw"}}), "")
	r.waitUsable(t, "firewall")
	r.host.apply(t, "firewall.rule.add", m3JSON(m3PortRule(22)), "")
	r.host.apply(t, "firewall.state.enable", "{}", "")
	if err := m13xGone(r.check(t), "firewall.off", ""); err != nil {
		t.Error(err)
	}
	if now := agent(); now != run {
		t.Errorf("the agent runs as invocation %q, want %q, the one before ufw came", now, run)
	}
}
