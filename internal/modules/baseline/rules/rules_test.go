package rules

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/modules/firewall/dockerfw"
	"github.com/darkraise/darkpanel/internal/modules/firewall/exposure"
	"github.com/darkraise/darkpanel/internal/platform/sshdconf"
)

// fixture is a host, and what earlier checks of it left.
type fixture struct {
	Answers
	rows        Rows
	joined, now time.Time
}

func (f *fixture) judge() Judgement { return Judge(f.Answers, f.rows, f.joined, f.now) }

// outcome judges the host and returns what one check came to.
func (f *fixture) outcome(t *testing.T, id string) Outcome {
	t.Helper()
	for _, o := range f.judge().Outcomes {
		if o.ID == id {
			return o
		}
	}
	t.Fatalf("no check %s", id)
	return Outcome{}
}

func ptr[T any](v T) *T { return &v }

func (f *fixture) ago(days float64) *string {
	return ptr(f.now.Add(-time.Duration(days * float64(day))).Format(time.RFC3339))
}

// printed is what sshd prints on a system whose settings nobody changed.
func printed(t testing.TB, system string) map[string][]string {
	t.Helper()
	out, err := fs.ReadFile(os.DirFS("testdata/sshd"), system+".txt")
	if err != nil {
		t.Fatal(err)
	}
	return sshdconf.Parse(out)
}

// row is a port that a program listens on, and what happens there to a
// stranger.
func row(proto, addr string, port uint16, process, stranger, origin string) firewall.ExposureRow {
	family := "v4"
	if strings.Contains(addr, ":") {
		family = "v6"
	}
	return firewall.ExposureRow{Proto: proto, Addr: addr, Port: port, Family: family, Process: process,
		Classes: []exposure.Verdict{{Class: "internet", Stranger: stranger, Origin: origin}, {Class: "localhost", Verdict: "open"}}}
}

// published is a port that a container publishes.
func published(addr string, port, inside uint16, container, stranger, origin string) firewall.ExposureRow {
	r := row("tcp", addr, port, "", stranger, origin)
	r.Container = &firewall.ExposureContainer{Name: container, ContainerPort: inside, Binding: dockerfw.Binding{Selector: container, HostPort: port, Proto: "tcp"}}
	return r
}

// keys are kernel keys as the facts hold them. In net.ipv4.conf.eth0.x the
// third word is an interface.
func keys(values ...string) []facts.Sysctl {
	var out []facts.Sysctl
	for _, v := range values {
		key, value, _ := strings.Cut(v, " ")
		s := facts.Sysctl{Key: strings.ReplaceAll(key, ".", "/"), Value: &value}
		if rest, ok := strings.CutPrefix(key, "net.ipv4.conf."); ok {
			s.Interface = rest[:strings.LastIndex(rest, ".")]
			s.Key = "net/ipv4/conf/" + s.Interface + "/" + rest[strings.LastIndex(rest, ".")+1:]
		}
		out = append(out, s)
	}
	return out
}

// set gives a kernel key another value; null stands for a key the kernel does
// not have.
func (f *fixture) set(key, value string) {
	k := keys(key + " " + value)[0]
	if value == "null" {
		k.Value = nil
	}
	i := slices.IndexFunc(f.Facts.Sysctls, func(s facts.Sysctl) bool { return s.Key == k.Key })
	if i < 0 {
		f.Facts.Sysctls = append(f.Facts.Sysctls, k)
		return
	}
	f.Facts.Sysctls[i] = k
}

// fail takes a part of the facts away.
func (f *fixture) fail(part, reason string) {
	f.Facts.Failed = append(f.Facts.Failed, facts.Gap{Part: part, Reason: reason})
	switch part {
	case facts.PartOS:
		f.Facts.OS = nil
	case facts.PartSSH:
		f.Facts.SSH = nil
	case facts.PartAccounts:
		f.Facts.Accounts = nil
	case facts.PartKeys:
		f.Facts.Keys = nil
	case facts.PartSudo:
		f.Facts.Sudo = nil
	case facts.PartApt:
		f.Facts.Apt = nil
	case facts.PartPackages:
		f.Facts.Packages = nil
	case facts.PartListeners:
		f.Facts.Listeners = nil
	case facts.PartDocker:
		f.Facts.Docker = nil
	case facts.PartFiles:
		f.Facts.Files = nil
	case facts.PartSecrets:
		f.Facts.Secrets = nil
	case facts.PartKernel:
		f.Facts.Kernel = nil
	case facts.PartSysctls:
		f.Facts.Sysctls = nil
	case facts.PartSetuid:
		f.Facts.Setuid = nil
	}
}

// partly says that some of a part could not be read.
func (f *fixture) partly(part, reason string) {
	f.Facts.Failed = append(f.Facts.Failed, facts.Gap{Part: part, Reason: reason, Partly: true})
}

// healthy is a Debian 13 server with Docker behind UFW, on which every check
// passes or does not apply.
func healthy(t testing.TB) *fixture {
	t.Helper()
	f := &fixture{now: time.Date(2026, 12, 22, 13, 22, 0, 0, time.UTC)}
	f.joined = f.now.Add(-90 * day)
	f.rows.UpdatesAt = f.now.Add(-day)
	f.Facts = facts.Facts{
		Failed: []facts.Gap{}, Cut: []string{},
		OS: &facts.OS{ID: "debian", Version: "13", Codename: "trixie", UptimeSeconds: 10 * 86400},
		SSH: &facts.SSH{Installed: true, Ports: []int{22}, Settings: printed(t, "debian-13"), Passwords: []facts.Password{}, HostKeys: []facts.HostKey{
			{File: "/etc/ssh/ssh_host_rsa_key", Type: "ssh-rsa", Bits: 3072},
			{File: "/etc/ssh/ssh_host_ecdsa_key", Type: "ecdsa-sha2-nistp256", Bits: 256},
			{File: "/etc/ssh/ssh_host_ed25519_key", Type: "ssh-ed25519", Bits: 256},
		}},
		Accounts: []facts.Account{
			{Name: "root", UID: 0, Login: true, Password: "locked", Groups: []string{"root"}},
			{Name: "daemon", UID: 1, Password: "locked", Groups: []string{"daemon"}},
			{Name: "www-data", UID: 33, Password: "locked", Groups: []string{"www-data"}},
			{Name: "anna", UID: 1000, Login: true, Password: "set", Scheme: "yescrypt", Groups: []string{"anna", "sudo"}},
			{Name: "deploy", UID: 1001, Login: true, Password: "set", Scheme: "yescrypt", Groups: []string{"deploy", "docker"}},
		},
		Keys: &facts.Keys{Keys: []facts.Key{{Account: "anna", Type: "ssh-rsa", Fingerprint: "SHA256:anna", Bits: 4096}}, Unread: []facts.Unread{}},
		Sudo: []facts.SudoRule{
			{Who: []string{"root"}, File: "/etc/sudoers", Password: true},
			{Who: []string{"%sudo"}, File: "/etc/sudoers", Password: true},
		},
		Apt:      &facts.Apt{Unsigned: []string{}, Settings: []string{}},
		Packages: []facts.Package{{Name: "systemd-timesyncd", Version: "257.8-1"}},
		Listeners: []facts.Listener{
			{Proto: "tcp", Addr: "0.0.0.0", Port: 22, Process: "sshd"},
			{Proto: "tcp", Addr: "0.0.0.0", Port: 8443, Process: "darkpanel", Own: true},
			{Proto: "tcp", Addr: "10.0.0.5", Port: 5432, Process: "postgres"},
		},
		Docker: &facts.Docker{Present: true, Warned: []string{}, Containers: []facts.Container{
			{Name: "shop-web-1", Image: "nginx:1.29", Project: "shop", Service: "web", Root: true, Caps: []string{"NET_ADMIN"},
				Mounts: []facts.Mount{{Source: "/etc", ReadOnly: true}, {Source: "/srv/shop"}}},
		}},
		Files: []facts.File{},
		Secrets: []facts.File{
			{Path: "/etc/shadow", Owner: "root", Group: "shadow", Members: []string{}, Mode: "0640"},
			{Path: "/etc/gshadow", Owner: "root", Group: "shadow", Members: []string{}, Mode: "0640"},
			{Path: "/etc/sudoers", Owner: "root", Group: "root", Members: []string{"root"}, Mode: "0440"},
			{Path: "/etc/ssh/ssh_host_ed25519_key", Owner: "root", Group: "root", Members: []string{"root"}, Mode: "0600"},
		},
		Setuid: &facts.Setuid{Files: []facts.SetuidFile{{Path: "/usr/bin/su", Package: "util-linux"}, {Path: "/usr/bin/sudo", Package: "sudo"}}, Unfinished: []string{}},
		Kernel: &facts.Kernel{AppArmor: true, Profiles: 38, ClockSet: true},
		Sysctls: keys("net.ipv4.ip_forward 1", "net.ipv6.conf.all.forwarding 0", "kernel.randomize_va_space 2", "kernel.unprivileged_bpf_disabled 2",
			"fs.protected_symlinks 1", "fs.protected_hardlinks 1", "fs.protected_fifos 1", "fs.protected_regular 2", "fs.suid_dumpable 0",
			"net.ipv4.tcp_syncookies 1", "kernel.dmesg_restrict 1", "kernel.yama.ptrace_scope 1", "kernel.kptr_restrict 0",
			"net.ipv4.conf.all.accept_redirects 0", "net.ipv4.conf.eth0.accept_redirects 1",
			"net.ipv4.conf.all.accept_source_route 0", "net.ipv4.conf.eth0.accept_source_route 1",
			"net.ipv4.conf.all.forwarding 1", "net.ipv4.conf.eth0.forwarding 1", "net.ipv4.conf.all.rp_filter 2", "net.ipv4.conf.eth0.rp_filter 0"),
	}
	f.Facts.SSH.Settings["passwordauthentication"] = []string{"no"}
	f.set("kernel.apparmor_restrict_unprivileged_userns", "null")
	f.Exposure.Answer = &firewall.ExposureView{
		UFW:      "on",
		Defaults: []exposure.Default{{Family: "v4", In: "refused", Forward: "refused"}, {Family: "v6", In: "unreachable", Forward: "refused"}},
		Rows: []firewall.ExposureRow{
			row("tcp", "0.0.0.0", 22, "sshd", "open", "ufw"),
			row("tcp", "::", 22, "sshd", "unreachable", ""),
			published("0.0.0.0", 80, 80, "shop-web-1", "open", "darkpanel"),
			row("tcp", "10.0.0.5", 5432, "postgres", "unreachable", ""),
			row("tcp", "0.0.0.0", 8443, "darkpanel", "open", "ufw"),
			row("udp", "0.0.0.0", 68, "dhclient", "open", "ufw-framework"),
		},
	}
	f.Updates.Answer = &Updates{RefreshedAt: f.ago(0.3), SecurityArchiveAt: f.ago(0.5)}
	f.AutoUpdates.Answer = &AutoUpdates{Installed: true, Enabled: true, Timers: true, IntervalDays: 1, LastRunAt: f.ago(0.3), SetAt: f.ago(60)}
	f.Reboot.Answer = &Reboot{Packages: []string{}}
	f.Fail2ban.Answer = &Fail2ban{Installed: true, Jails: []Jail{{Name: "sshd"}}}
	return f
}

// result is a finding as a test expects it. What it leaves empty is not
// compared, but for the object and the expected value.
type result struct {
	severity, cause, object, title, value, read string
	private, expected                           string
}

// testCase is what a check makes of the healthy host after a change.
type testCase struct {
	check, name string
	change      func(*fixture)
	outcome     string
	reason      string // of an unknown check, one that does not apply, or findings that are not all
	read        string // of a check that passed
	found       []result
}

const (
	pass    = report.OutcomePassed
	finding = report.OutcomeFinding
	unsure  = report.OutcomeUnknown
	spared  = report.OutcomeNotApplicable

	critical = report.SeverityCritical
	high     = report.SeverityHigh
	medium   = report.SeverityMedium
	low      = report.SeverityLow
)

var allCases = [][]testCase{sshCases, accountCases, updateCases, portCases, dockerCases, fileCases, kernelCases}

func (c testCase) run(t *testing.T) Outcome {
	t.Helper()
	f := healthy(t)
	if c.change != nil {
		c.change(f)
	}
	return f.outcome(t, c.check)
}

func TestCases(t *testing.T) {
	for _, c := range slices.Concat(allCases...) {
		t.Run(c.check+"/"+c.name, func(t *testing.T) {
			got := c.run(t)
			if got.Outcome != c.outcome || got.Reason != c.reason {
				t.Errorf("%s, %q; want %s, %q", got.Outcome, got.Reason, c.outcome, c.reason)
			}
			if c.outcome == pass && got.Read != c.read {
				t.Errorf("read %q, want %q", got.Read, c.read)
			}
			if len(got.Findings) != len(c.found) {
				t.Fatalf("%d findings, want %d: %+v", len(got.Findings), len(c.found), got.Findings)
			}
			for i, w := range c.found {
				g := got.Findings[i]
				for _, p := range [][3]string{{"severity", g.Severity, w.severity}, {"cause", g.Data.Cause, w.cause}, {"title", g.Data.Title, w.title},
					{"value", g.Data.Value, w.value}, {"read", g.Data.Read, w.read}, {"private part", g.Data.Private, w.private}} {
					if p[1] != p[2] && p[2] != "" {
						t.Errorf("finding %d: %s %q, want %q", i, p[0], p[1], p[2])
					}
				}
				if g.Object != w.object || g.Data.Expected != w.expected {
					t.Errorf("finding %d: object %q, expected %q; want %q, %q", i, g.Object, g.Data.Expected, w.object, w.expected)
				}
				if w.severity == "" || w.cause == "" || w.title == "" || w.value == "" {
					t.Errorf("finding %d: the case names no severity, cause, title or value", i)
				}
			}
		})
	}
}

// severities are those each check can give, as the design's table has them.
var severities = map[string]string{
	"ssh.root-password": "critical high", "ssh.password": "high medium", "ssh.guessing": medium, "ssh.weak-algorithms": medium,
	"ssh.weak-keys": medium, "ssh.risky-options": medium,
	"accounts.empty-password": "critical high", "accounts.uid0": critical, "accounts.weak-hash": medium, "sudo.passwordless": high,
	"os.ended": "critical low", "updates.security": "high medium low", "updates.automatic": "high medium", "updates.reboot": "high medium",
	"apt.unsigned": high, "apt.stale": "high medium", "packages.unsupported": medium, "packages.vendor-behind": medium,
	"firewall.off": "high medium", "ports.no-login-service": "critical high", "ports.internal-service": "high medium low", "ports.unplanned": "high medium",
	"docker.api-tcp": "critical high", "docker.socket-mount": high, "docker.privileged": high,
	"files.root-runs-writable": "high low", "files.secret-modes": high, "files.setuid-unowned": high, "services.legacy": medium,
	"apparmor.off": medium, "time.unsynced": medium,
	"net.forwarding": medium, "kernel.aslr": medium, "kernel.bpf": medium, "kernel.links": medium, "kernel.suid-dumps": medium,
	"net.redirects": low, "net.rp-filter": low, "net.syncookies": low, "kernel.log": low, "kernel.ptrace": low, "kernel.pointers": low, "kernel.userns": low,
}

// A read that fails makes every check unknown. These can also fail to apply.
var conditional = []string{
	"ssh.root-password", "ssh.password", "ssh.guessing", "ssh.weak-algorithms", "ssh.weak-keys", "ssh.risky-options",
	"updates.reboot", "packages.unsupported", "ports.unplanned", "docker.api-tcp", "docker.socket-mount", "docker.privileged",
	"apparmor.off", "time.unsynced", "net.forwarding", "kernel.aslr", "kernel.bpf", "kernel.links", "kernel.suid-dumps", "net.redirects",
	"net.rp-filter", "net.syncookies", "kernel.log", "kernel.ptrace", "kernel.pointers", "kernel.userns",
}

// Every check has a case for each outcome it can come to, for each severity
// and for each cause of its remedies, and no case gives anything else.
func TestEveryCheckHasItsCases(t *testing.T) {
	missing := map[string]bool{}
	for _, c := range Checks() {
		for _, o := range []string{pass, finding, unsure} {
			missing[c.ID+" "+o] = true
		}
		if slices.Contains(conditional, c.ID) {
			missing[c.ID+" "+spared] = true
		}
		for _, s := range strings.Fields(severities[c.ID]) {
			missing[c.ID+" severity "+s] = true
		}
		for _, r := range c.remedies {
			missing[c.ID+" cause "+r.cause] = true
		}
	}
	allowed := map[string]bool{}
	for k := range missing {
		allowed[k] = true
	}
	for _, c := range slices.Concat(allCases...) {
		got := c.run(t)
		tags := []string{c.check + " " + got.Outcome}
		for _, f := range got.Findings {
			tags = append(tags, c.check+" severity "+f.Severity, c.check+" severity "+f.Sure, c.check+" cause "+f.Data.Cause)
		}
		for _, tag := range tags {
			if !allowed[tag] {
				t.Errorf("%s/%s came to %q, which the check cannot", c.check, c.name, tag)
			}
			delete(missing, tag)
		}
	}
	for tag := range missing {
		t.Errorf("no case for %s", tag)
	}
}

func TestTheHealthyHostHasNothingOpen(t *testing.T) {
	for _, o := range healthy(t).judge().Outcomes {
		if o.Outcome == finding || o.Outcome == unsure {
			t.Errorf("%s: %s, %q, %+v", o.ID, o.Outcome, o.Reason, o.Findings)
		}
	}
}
