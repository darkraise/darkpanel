package rules

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
)

var (
	ofSSH    = []string{"ssh.root-password", "ssh.password", "ssh.guessing", "ssh.weak-algorithms", "ssh.weak-keys", "ssh.risky-options"}
	ofPorts  = []string{"ports.no-login-service", "ports.internal-service", "ports.unplanned"}
	ofDocker = []string{"docker.api-tcp", "docker.socket-mount", "docker.privileged"}
	ofKernel = []string{"kernel.aslr", "kernel.bpf", "kernel.links", "kernel.suid-dumps", "kernel.log", "kernel.ptrace", "kernel.pointers", "kernel.userns"}
	ofNet    = []string{"net.forwarding", "net.redirects", "net.rp-filter", "net.syncookies"}
)

// unreadBy is what turns unknown on the healthy host without a read. Every
// other check comes to the same as with it.
var unreadBy = map[string][]string{
	facts.PartOS: slices.Concat(ofKernel, []string{"os.ended", "updates.reboot", "packages.unsupported", "apparmor.off", "time.unsynced"}),
	// deploy may use Docker, so how it signs in counts.
	facts.PartSSH:       append(slices.Clone(ofSSH), "sudo.passwordless"),
	facts.PartAccounts:  {"accounts.empty-password", "accounts.uid0", "accounts.weak-hash", "sudo.passwordless"},
	facts.PartKeys:      {"ssh.weak-keys"},
	facts.PartSudo:      {"sudo.passwordless"},
	facts.PartApt:       {"apt.unsigned"},
	facts.PartPackages:  {"packages.unsupported", "services.legacy"},
	facts.PartListeners: {"docker.api-tcp"},
	facts.PartExposure:  nil, // the firewall module answered
	facts.PartDocker:    ofDocker,
	facts.PartFiles:     {"files.root-runs-writable"},
	facts.PartSecrets:   {"files.secret-modes"},
	facts.PartKernel:    {"apparmor.off", "time.unsynced"},
	facts.PartSysctls:   slices.Concat(ofKernel, ofNet),
	facts.PartSetuid:    {"files.setuid-unowned"},

	"firewall.exposure":   slices.Concat(ofPorts, []string{"firewall.off", "net.forwarding", "net.redirects"}),
	"system.updates":      {"updates.security", "apt.stale", "packages.vendor-behind"},
	"system.autoupdates":  {"updates.automatic"},
	"system.reboot":       {"updates.reboot"},
	"fail2ban.status.get": nil, // nobody signs in with a password
}

func TestAMissingRead(t *testing.T) {
	failed := errcode.New(errcode.DeadlineExceeded, "x")
	before := outcomes(healthy(t))
	for _, read := range slices.Concat(facts.Parts(), []string{"firewall.exposure", "system.updates", "system.autoupdates", "system.reboot", "fail2ban.status.get"}) {
		want, known := unreadBy[read]
		if !known {
			t.Errorf("nothing says what needs %s", read)
		}
		f := healthy(t)
		switch read {
		case "firewall.exposure":
			f.Exposure = Read[firewall.ExposureView]{Err: failed}
		case "system.updates":
			f.Updates = Read[Updates]{Err: failed}
		case "system.autoupdates":
			f.AutoUpdates = Read[AutoUpdates]{Err: failed}
		case "system.reboot":
			f.Reboot = Read[Reboot]{Err: failed}
		case "fail2ban.status.get":
			f.Fail2ban = Read[Fail2ban]{Err: failed}
		default:
			f.fail(read, facts.ReasonLate)
		}
		for _, o := range f.judge().Outcomes {
			switch {
			case slices.Contains(want, o.ID):
				if o.Outcome != unsure || o.Reason != late {
					t.Errorf("without %s, %s is %s, %q; want unknown, %q", read, o.ID, o.Outcome, o.Reason, late)
				}
			case o.Outcome != before[o.ID]:
				t.Errorf("without %s, %s is %s, %q; want %s as before", read, o.ID, o.Outcome, o.Reason, before[o.ID])
			}
		}
	}

	// A read that only sets the severity leaves the finding, with the higher
	// one, and says so. Sure is the lower one.
	for _, c := range []struct {
		check, severity, sure, read string
		change                      func(*fixture)
	}{
		{"ssh.root-password", critical, high, "whether SSH is open could not be read", both(signIn(byPassword("root")), unsupported("refused"))},
		{"ssh.root-password", critical, high, "whether SSH is open could not be read", both(signIn(byPassword("root")), noExposure)},
		{"accounts.empty-password", critical, high, "whether SSH takes empty passwords could not be read", both(account(guest), sshLate)},
		{"updates.automatic", high, medium, "whether security updates wait could not be read", both(auto(func(_ *fixture, a *AutoUpdates) { a.Enabled = false }), noUpdates)},
		{"updates.automatic", high, medium, "whether security updates wait could not be read", both(auto(func(_ *fixture, a *AutoUpdates) { a.Enabled = false }), dpkgInterrupted)},
		{"firewall.off", high, medium, "whether more ports are open could not be read", both(withoutFirewall("off", "open"), dockerSilent)},
		{"firewall.off", high, high, "whether more ports are open could not be read",
			both(withoutFirewall("off", "open"), dockerSilent, listens(row("tcp", "0.0.0.0", 9000, "python3", "open", "policy")))},
		{"docker.api-tcp", critical, high, "whether the port is open could not be read", both(warned("0.0.0.0:2375"), noExposure)},
	} {
		f := healthy(t)
		c.change(f)
		got := f.outcome(t, c.check)
		if len(got.Findings) != 1 || got.Findings[0].Severity != c.severity || got.Findings[0].Sure != c.sure || !strings.HasSuffix(got.Findings[0].Data.Read, c.read) {
			t.Errorf("%s: %+v, want a %s finding, surely %s, whose text ends with %q", c.check, got, c.severity, c.sure, c.read)
		}
	}
}

// remember leaves on the host what this check of it would.
func (f *fixture) remember() {
	got, before := f.judge(), f.rows.Findings
	f.rows = Rows{Updates: got.Updates, UpdatesAt: f.now}
	for _, o := range got.Outcomes {
		for _, g := range o.Findings {
			k := Known{Check: o.ID, Object: g.Object, Severity: g.Severity, Value: g.Data.Value, FirstSeen: f.now}
			if i := slices.IndexFunc(before, func(b Known) bool { return b.Check == k.Check && b.Object == k.Object }); i >= 0 {
				k.FirstSeen = before[i].FirstSeen
			}
			f.rows.Findings = append(f.rows.Findings, k)
		}
	}
}

// lists are the lists of the facts, each by the part that is not whole when an
// entry of it is missing.
var lists = []struct {
	part string
	of   func(*facts.Facts) any
}{
	{facts.PartSSH, func(f *facts.Facts) any { return &f.SSH.Passwords }}, {facts.PartAccounts, func(f *facts.Facts) any { return &f.Accounts }},
	{facts.PartKeys, func(f *facts.Facts) any { return &f.Keys.Keys }}, {facts.PartSudo, func(f *facts.Facts) any { return &f.Sudo }},
	{facts.PartApt, func(f *facts.Facts) any { return &f.Apt.Unsigned }}, {facts.PartApt, func(f *facts.Facts) any { return &f.Apt.Settings }},
	{facts.PartPackages, func(f *facts.Facts) any { return &f.Packages }}, {facts.PartListeners, func(f *facts.Facts) any { return &f.Listeners }},
	{facts.PartDocker, func(f *facts.Facts) any { return &f.Docker.Containers }}, {facts.PartFiles, func(f *facts.Facts) any { return &f.Files }},
	{facts.PartSecrets, func(f *facts.Facts) any { return &f.Secrets }}, {facts.PartSysctls, func(f *facts.Facts) any { return &f.Sysctls }},
	{facts.PartSetuid, func(f *facts.Facts) any { return &f.Setuid.Files }},
}

// losses are the ways in which one read of the host can fail or come back
// without one of the entries by which it differs from the healthy one.
func losses(t *testing.T, change func(*fixture)) map[string]func(*fixture) {
	out := map[string]func(*fixture){"the exposure": noExposure, "the updates": noUpdates, "Docker": dockerFrozen("docker-proxy"), "Docker, which has no proxy": dockerFrozen("dockerd")}
	for _, part := range facts.Parts() {
		out[part] = func(f *fixture) { f.fail(part, facts.ReasonLate) }
	}
	f, plain := healthy(t), healthy(t)
	change(f)
	for n, l := range lists {
		now, before := reflect.ValueOf(l.of(&f.Facts)).Elem(), reflect.ValueOf(l.of(&plain.Facts)).Elem()
	entries:
		for i := range now.Len() {
			for j := range before.Len() {
				if reflect.DeepEqual(now.Index(i).Interface(), before.Index(j).Interface()) {
					continue entries
				}
			}
			if rule, ok := now.Index(i).Interface().(facts.SudoRule); ok && rule.Password {
				continue // it takes an earlier one back: without it that one counts, beside a word that there may be more
			}
			out[fmt.Sprintf("entry %d of list %d, %s", i, n, l.part)] = func(f *fixture) {
				list := reflect.ValueOf(l.of(&f.Facts)).Elem()
				list.Set(reflect.AppendSlice(list.Slice3(0, i, i), list.Slice(i+1, list.Len())))
				f.partly(l.part, facts.ReasonLate)
			}
		}
	}
	return out
}

// Where nothing changed but that something could not be read, there is no news:
// no finding is new, has another value, is less severe or surely more severe,
// and none is forgotten.
func TestAFailedReadIsNoNews(t *testing.T) {
	hosts := map[string]func(*fixture){"everything wrong": everythingWrong}
	for _, c := range slices.Concat(allCases...) {
		f := healthy(t)
		if c.change == nil {
			continue
		}
		if c.change(f); len(f.Facts.Failed)+len(f.Facts.Cut) == 0 && f.Exposure.Err == nil && f.Updates.Err == nil {
			hosts[c.check+", "+c.name] = c.change
		}
	}
	for host, change := range hosts {
		before := healthy(t)
		change(before)
		before.remember()
		for what, lose := range losses(t, change) {
			f := healthy(t)
			change(f)
			f.rows = before.rows
			lose(f)
			for _, o := range f.judge().Outcomes {
				stands := slices.Clone(o.Unconfirmed)
				for _, g := range o.Findings {
					stands = append(stands, g.Object)
					as := func(k Known) bool { return k.Check == o.ID && k.Object == g.Object && k.Value == g.Data.Value }
					if i := slices.IndexFunc(f.rows.Findings, as); i < 0 || report.Rank(g.Severity) < report.Rank(f.rows.Findings[i].Severity) ||
						report.Rank(g.Sure) > report.Rank(f.rows.Findings[i].Severity) {
						t.Errorf("%s, without %s: %s has news about %q: %s, surely %s, %q, %q", host, what, o.ID, g.Object, g.Severity, g.Sure, g.Data.Title, g.Data.Value)
					}
				}
				for _, k := range f.rows.Findings {
					if k.Check == o.ID && !slices.Contains(stands, k.Object) {
						t.Errorf("%s, without %s: %s has forgotten %q", host, what, o.ID, k.Object)
					}
				}
			}
		}
	}
}

// A finding of which some could not be read stands as it was, unless it is
// worse than before all the same. When nobody knew of it, it is news.
func TestHalfReadFindings(t *testing.T) {
	silent := func(f *fixture) { f.partly(facts.PartSSH, "sshd does not say who gets in") }
	const why = "The host could not read this: sshd does not say who gets in."
	anna, deploy, bob := byPassword("anna"), byPassword("deploy"), byPassword("bob")
	private := sshIs("inside", "ufw", "")
	for _, c := range []struct {
		name            string
		earlier, change func(*fixture)
		outcome, reason string
		value           string // of the finding, "" without one
		stands          []string
	}{
		{"nobody has looked before", nil, both(signIn(anna), silent), finding, why, "anna", nil},
		{"less was read than before", signIn(anna, deploy), both(signIn(anna), silent), unsure, why, "", []string{""}},
		{"as much was read as before", signIn(anna), both(signIn(anna), silent), finding, why, "anna", nil},
		{"somebody else gets in", signIn(anna, deploy), both(signIn(anna, bob), silent), finding, why, "anna, bob", nil},
		{"it is more severe", both(signIn(anna, deploy), private), both(signIn(anna), silent), finding, why, "anna", nil},
		{"it is less severe", signIn(anna, deploy), both(signIn(anna), silent, private), unsure, why, "", []string{""}},
		{"everything was read", signIn(anna, deploy), signIn(anna), finding, "", "anna", nil},
	} {
		f := healthy(t)
		if c.earlier != nil {
			c.earlier(f)
			f.remember()
			rows := f.rows
			f = healthy(t)
			f.rows = rows
		}
		c.change(f)
		got := f.outcome(t, "ssh.password")
		value := ""
		if len(got.Findings) == 1 {
			value = got.Findings[0].Data.Value
		}
		if got.Outcome != c.outcome || got.Reason != c.reason || value != c.value || !slices.Equal(got.Unconfirmed, c.stands) {
			t.Errorf("%s: %s, %q, value %q, cannot confirm %q; want %s, %q, %q, %q", c.name, got.Outcome, got.Reason, value, got.Unconfirmed, c.outcome, c.reason, c.value, c.stands)
		}
	}
}

// An answer that is there without its parts is no healthy host.
func TestNothingRead(t *testing.T) {
	a := Answers{Exposure: Read[firewall.ExposureView]{Err: errors.New("x")}}
	got := Judge(a, Rows{}, time.Time{}, healthy(t).now)
	sound(t, got)
	for _, o := range got.Outcomes {
		if o.Outcome == pass || o.Outcome == finding {
			t.Errorf("%s is %s without an answer", o.ID, o.Outcome)
		}
	}
	if got.UpdatesRead {
		t.Error("waiting updates were read without an answer")
	}
}

// Earlier findings that a check could not look at again are not gone. Those it
// looked at are, although it could not see everything.
func TestUnconfirmed(t *testing.T) {
	for _, c := range []struct {
		name, check     string
		change          func(*fixture)
		earlier, stands []string
	}{
		{"the check passed", "accounts.uid0", nil, []string{"account:toor"}, nil},
		{"it was not read", "accounts.uid0", noAccounts, []string{"account:toor"}, []string{"account:toor"}},
		{"too many accounts", "accounts.uid0", cutAccounts, []string{"account:toor", "account:anna"}, []string{"account:toor"}},
		{"the host as a whole", "apparmor.off", kernelLate, []string{""}, []string{""}},
		{"it does not apply any more", "net.redirects", withoutFirewall("off", "open"), []string{"interface:eth0"}, nil},
		{"the keys of one account", "ssh.weak-keys", func(f *fixture) { f.Facts.Keys.Unread = []facts.Unread{{Account: "deploy", Reason: "x"}} },
			[]string{"account:deploy", "account:anna", "file:/etc/ssh/ssh_host_rsa_key"}, []string{"account:deploy"}},
		{"sshd's settings", "ssh.weak-keys", sshdRefuses, []string{"account:anna", "file:/etc/ssh/ssh_host_rsa_key"}, []string{"file:/etc/ssh/ssh_host_rsa_key"}},
		{"a folder was not searched to its end", "files.setuid-unowned", func(f *fixture) { f.Facts.Setuid.Unfinished = []string{"/home", "/srv/"} },
			[]string{"file:/home/x/y", "file:/srv/z", "file:/homes/x", "file:/opt/x"}, []string{"file:/home/x/y", "file:/srv/z"}},
		{"it found that one again", "files.setuid-unowned", both(setuid(facts.SetuidFile{Path: "/home/x"}), func(f *fixture) { f.Facts.Setuid.Unfinished = []string{"/home"} }),
			[]string{"file:/home/x", "file:/home/y"}, []string{"file:/home/y"}},
		{"Docker's ports are not listed", "ports.unplanned", both(dockerSilent, listens(row("tcp", "0.0.0.0", 9000, "python3", "refused", ""))),
			[]string{"port:tcp/9000", "port:tcp/8080"}, []string{"port:tcp/8080"}},
		{"one port cannot be judged", "ports.internal-service", listens(row("tcp", "0.0.0.0", 3306, "mariadbd", "unknown", "")), []string{"port:tcp/3306", "port:tcp/21"}, []string{"port:tcp/3306"}},
		{"a container has too many mounts", "docker.socket-mount", both(runs(facts.Container{Name: "a", Mounts: make([]facts.Mount, facts.MaxMounts)}, facts.Container{Name: "b"}),
			func(f *fixture) { f.Facts.Cut = []string{facts.PartDocker} }), []string{"container:a", "container:b", "container:c"}, []string{"container:a", "container:c"}},
		{"one key was not read", "kernel.links", func(f *fixture) { f.Facts.Sysctls = f.Facts.Sysctls[:5] }, []string{"key:fs.protected_symlinks", "key:fs.protected_regular"}, []string{"key:fs.protected_regular"}},
		{"nothing was read, and nothing says why", "files.secret-modes", func(f *fixture) { f.Facts.Secrets = []facts.File{} }, []string{"file:/etc/shadow"}, []string{"file:/etc/shadow"}},
		{"Docker names a container otherwise", "ports.unplanned", both(listens(published("0.0.0.0", 40000, 80, "shop-app-1", "open", "docker")), dockerLate),
			[]string{"port:tcp/container shop/app", "port:tcp/8080"}, []string{"port:tcp/container shop/app"}},
	} {
		f := healthy(t)
		if c.change != nil {
			c.change(f)
		}
		for _, object := range c.earlier {
			f.rows.Findings = append(f.rows.Findings, Known{Check: c.check, Object: object, FirstSeen: f.now.Add(-day)}, Known{Check: "other", Object: object})
		}
		if got := f.outcome(t, c.check).Unconfirmed; !slices.Equal(got, c.stands) {
			t.Errorf("%s: %s cannot confirm %q, want %q", c.name, c.check, got, c.stands)
		}
	}
}
