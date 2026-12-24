package rules

import (
	"errors"
	"slices"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
)

const (
	noServer    = "No SSH server is installed on this host."
	refused     = "The host could not read this: /etc/ssh/sshd_config line 12: Bad configuration option: PermitRotLogin."
	ownOptions  = "sshd is started with options of its own."
	late        = "The host did not answer in time."
	oldAgent    = "This host's agent is too old for this check. Update it."
	nobodySigns = "Nobody on the internet can sign in over SSH with a password."
)

func notInstalled(f *fixture) { f.Facts.SSH = &facts.SSH{} }
func sshdRefuses(f *fixture) {
	f.Facts.SSH.Settings = map[string][]string{}
	f.Facts.SSH.Refused = "/etc/ssh/sshd_config line 12: Bad configuration option: PermitRotLogin"
}
func startedDifferently(f *fixture) {
	f.Facts.SSH.Differs = "sshd is started with options of its own"
}
func sshLate(f *fixture) { f.fail(facts.PartSSH, facts.ReasonLate) }

// setting changes what sshd prints for a keyword.
func setting(keyword string, values ...string) func(*fixture) {
	return func(f *fixture) { f.Facts.SSH.Settings[keyword] = values }
}

// signIn lets accounts sign in from the internet with a password alone.
func signIn(accounts ...facts.Password) func(*fixture) {
	return func(f *fixture) {
		f.Facts.SSH.Passwords = slices.Clone(accounts)
		f.Facts.SSH.Settings["passwordauthentication"] = []string{"yes"}
		for i, a := range f.Facts.Accounts {
			if slices.ContainsFunc(accounts, func(p facts.Password) bool { return p.Account == a.Name }) {
				f.Facts.Accounts[i].Password = "set"
			}
		}
	}
}

func byPassword(name string) facts.Password {
	return facts.Password{Account: name, Ways: []string{"password"}}
}

// sshIs sets what happens to a stranger at SSH's port.
func sshIs(stranger, origin, note string) func(*fixture) {
	return func(f *fixture) {
		r := row("tcp", "0.0.0.0", 22, "sshd", stranger, origin)
		r.Classes[0].Note = note
		f.Exposure.Answer.Rows[0] = r
	}
}

// both changes a host twice.
func both(changes ...func(*fixture)) func(*fixture) {
	return func(f *fixture) {
		for _, c := range changes {
			c(f)
		}
	}
}

var sshCases = []testCase{
	{check: "ssh.root-password", name: "a key only", outcome: pass, read: "permitrootlogin without-password; root password locked"},
	{check: "ssh.root-password", name: "SSH is open", change: both(signIn(byPassword("root")), setting("permitrootlogin", "yes")), outcome: finding,
		found: []result{{severity: critical, cause: "settings", title: "Root can sign in over SSH with a password", value: "password",
			read: "permitrootlogin yes; root password; port 22/tcp open"}}},
	{check: "ssh.root-password", name: "private host", change: both(signIn(byPassword("root")), sshIs("inside", "ufw", "")), outcome: finding,
		found: []result{{severity: high, cause: "settings", title: "Root can sign in over SSH with a password", value: "password"}}},
	{check: "ssh.root-password", name: "SSH is limited", change: both(signIn(byPassword("root")), sshIs("refused", "", "")), outcome: finding,
		found: []result{{severity: high, cause: "settings", title: "Root can sign in over SSH with a password", value: "password"}}},
	{check: "ssh.root-password", name: "SSH does not listen", change: both(signIn(byPassword("root")), func(f *fixture) { f.Facts.SSH.Ports = nil }), outcome: finding,
		found: []result{{severity: high, cause: "settings", title: "Root can sign in over SSH with a password", value: "password",
			read: "permitrootlogin without-password; root password; SSH not listening"}}},
	{check: "ssh.root-password", name: "one of two ports is open", change: both(signIn(byPassword("root")), sshIs("refused", "", ""), func(f *fixture) {
		f.Facts.SSH.Ports = []int{22, 2222}
		f.Exposure.Answer.Rows = append(f.Exposure.Answer.Rows, row("tcp", "0.0.0.0", 2222, "sshd", "open", "ufw"))
	}), outcome: finding, found: []result{{severity: critical, cause: "settings", title: "Root can sign in over SSH with a password", value: "password",
		read: "permitrootlogin without-password; root password; port 22/tcp limited, 2222/tcp open"}}},
	{check: "ssh.root-password", name: "a Match block", change: signIn(facts.Password{Account: "root", Ways: []string{"password", "keyboard-interactive"}, Match: true}),
		outcome: finding, found: []result{{severity: critical, cause: "match", title: "Root can sign in over SSH with a password", value: "keyboard-interactive, password"}}},
	{check: "ssh.root-password", name: "no server", change: notInstalled, outcome: spared, reason: noServer},
	{check: "ssh.root-password", name: "sshd refuses", change: sshdRefuses, outcome: unsure, reason: refused},
	{check: "ssh.root-password", name: "late", change: sshLate, outcome: unsure, reason: late},
	{check: "ssh.root-password", name: "other options", change: startedDifferently, outcome: unsure, reason: ownOptions},
	{check: "ssh.root-password", name: "other options and a finding", change: both(startedDifferently, signIn(byPassword("root"))), outcome: finding,
		found: []result{{severity: critical, cause: "settings", title: "Root can sign in over SSH with a password", value: "password"}}},
	{check: "ssh.root-password", name: "sshd does not say who gets in", change: both(account(rootWithPassword), func(f *fixture) { f.partly(facts.PartSSH, "sshd does not say who gets in") }),
		outcome: unsure, reason: "The host could not read this: sshd does not say who gets in."},
	{check: "ssh.root-password", name: "nor is it asked about a locked root", change: func(f *fixture) { f.partly(facts.PartSSH, "sshd does not say who gets in") },
		outcome: pass, read: "permitrootlogin without-password; root password locked"},
	{check: "ssh.root-password", name: "root comes before the limit", change: both(account(rootWithPassword), func(f *fixture) { f.Facts.Cut = []string{facts.PartSSH} }),
		outcome: pass, read: "permitrootlogin without-password; root password set"},
	{check: "ssh.root-password", name: "the accounts are late", change: noAccounts, outcome: pass, read: "permitrootlogin without-password; root password unknown"},

	{check: "ssh.password", name: "keys only", outcome: pass, read: "passwordauthentication no; kbdinteractiveauthentication no; port 22/tcp open"},
	{check: "ssh.password", name: "SSH is open", change: signIn(byPassword("root"), byPassword("deploy"), byPassword("anna")), outcome: finding,
		found: []result{{severity: high, cause: "password", title: "2 accounts can sign in over SSH with a password", value: "anna, deploy",
			read: "passwordauthentication yes; kbdinteractiveauthentication no; port 22/tcp open; deploy password; anna password"}}},
	{check: "ssh.password", name: "private host", change: both(signIn(byPassword("anna")), sshIs("inside", "ufw", "")), outcome: finding,
		found: []result{{severity: medium, cause: "password", title: "1 account can sign in over SSH with a password", value: "anna"}}},
	{check: "ssh.password", name: "keyboard-interactive", change: signIn(facts.Password{Account: "anna", Ways: []string{"keyboard-interactive"}}), outcome: finding,
		found: []result{{severity: high, cause: "keyboard", title: "1 account can sign in over SSH with a password", value: "anna"}}},
	{check: "ssh.password", name: "both ways", change: signIn(facts.Password{Account: "anna", Ways: []string{"keyboard-interactive"}}, byPassword("deploy")), outcome: finding,
		found: []result{{severity: high, cause: "both", title: "2 accounts can sign in over SSH with a password", value: "anna, deploy"}}},
	{check: "ssh.password", name: "a Match block", change: signIn(facts.Password{Account: "anna", Ways: []string{"password"}, Match: true}), outcome: finding,
		found: []result{{severity: high, cause: "match", title: "1 account can sign in over SSH with a password", value: "anna"}}},
	{check: "ssh.password", name: "a Match block for one of them", change: signIn(facts.Password{Account: "anna", Ways: []string{"password"}, Match: true}, byPassword("deploy")),
		outcome: finding, found: []result{{severity: high, cause: "password", title: "2 accounts can sign in over SSH with a password", value: "anna, deploy"}}},
	{check: "ssh.password", name: "SSH is limited", change: both(signIn(byPassword("anna")), sshIs("refused", "", "")), outcome: pass,
		read: "passwordauthentication yes; kbdinteractiveauthentication no; port 22/tcp limited; anna password"},
	{check: "ssh.password", name: "SSH does not listen", change: both(signIn(byPassword("anna")), func(f *fixture) { f.Facts.SSH.Ports = nil }), outcome: pass,
		read: "passwordauthentication yes; kbdinteractiveauthentication no; SSH not listening; anna password"},
	{check: "ssh.password", name: "the firewall is unknown", change: both(signIn(byPassword("anna")), sshIs("unknown", "", "match set @office")), outcome: unsure,
		reason: "The firewall of this host has a rule Darkpanel cannot judge: match set @office."},
	{check: "ssh.password", name: "not every account", change: func(f *fixture) { f.partly(facts.PartSSH, "no account name: é") }, outcome: unsure,
		reason: "The host could not read this: no account name: é."},
	{check: "ssh.password", name: "not every account and a finding", change: both(signIn(byPassword("anna")), func(f *fixture) { f.Facts.Cut = []string{facts.PartSSH} }), outcome: finding,
		reason: "The host has more than 32 accounts with a password; the rest was not looked at.",
		found:  []result{{severity: high, cause: "password", title: "1 account can sign in over SSH with a password", value: "anna"}}},
	{check: "ssh.password", name: "no server", change: notInstalled, outcome: spared, reason: noServer},

	{check: "ssh.guessing", name: "nobody signs in so", outcome: spared, reason: nobodySigns},
	{check: "ssh.guessing", name: "no server", change: notInstalled, outcome: spared, reason: noServer},
	{check: "ssh.guessing", name: "a jail", change: signIn(byPassword("anna")), outcome: pass, read: "jail sshd running"},
	{check: "ssh.guessing", name: "CrowdSec", change: both(signIn(byPassword("root")), func(f *fixture) { f.Fail2ban.Answer = &Fail2ban{CrowdSec: true} }), outcome: pass, read: "CrowdSec installed"},
	{check: "ssh.guessing", name: "sshd's penalties", change: both(signIn(byPassword("anna")), setting("persourcepenalties", "crash:90 authfail:5"), func(f *fixture) { f.Fail2ban = Read[Fail2ban]{Err: errors.New("x")} }),
		outcome: pass, read: "persourcepenalties crash:90 authfail:5"},
	{check: "ssh.guessing", name: "nothing", change: both(signIn(byPassword("anna")), setting("persourcepenalties"), func(f *fixture) { f.Fail2ban.Answer = &Fail2ban{} }), outcome: finding,
		found: []result{{severity: medium, cause: "not_installed", title: "Nothing slows down password guessing", value: "not installed",
			read: "persourcepenalties absent; fail2ban not installed; CrowdSec not installed"}}},
	{check: "ssh.guessing", name: "another jail", change: both(signIn(byPassword("root")), setting("persourcepenalties", "no"), func(f *fixture) { f.Fail2ban.Answer.Jails = []Jail{{Name: "nginx"}} }), outcome: finding,
		found: []result{{severity: medium, cause: "not_running", title: "Nothing slows down password guessing", value: "jail sshd not running"}}},
	{check: "ssh.guessing", name: "fail2ban is off", change: both(signIn(byPassword("anna")), setting("persourcepenalties", "no"), func(f *fixture) {
		f.Fail2ban = Read[Fail2ban]{Err: errcode.New(errcode.ModuleUnavailable, "module fail2ban is unavailable on host h1: disabled")}
	}), outcome: unsure, reason: "The Intrusion prevention module is turned off on this host."},
	{check: "ssh.guessing", name: "sshd refuses", change: sshdRefuses, outcome: unsure, reason: refused},
	{check: "ssh.guessing", name: "nobody knows who signs in", change: both(signIn(byPassword("anna")), sshIs("unknown", "", "")), outcome: unsure,
		reason: "The firewall of this host has a rule Darkpanel cannot judge."},

	{check: "ssh.weak-algorithms", name: "as Debian 13 has them", outcome: pass,
		read: "kexalgorithms 8, none weak; ciphers 6, none weak; macs 10, none weak; hostkeyalgorithms 16, none weak; pubkeyacceptedalgorithms 16, none weak"},
	{check: "ssh.weak-algorithms", name: "old ones", change: both(setting("kexalgorithms", "curve25519-sha256,diffie-hellman-group1-sha1"),
		setting("macs", "hmac-sha1,hmac-md5-etm@openssh.com,umac-64@openssh.com"), setting("pubkeyacceptedalgorithms", "ssh-ed25519,ssh-rsa"), setting("hostkeyalgorithms", "ssh-rsa")), outcome: finding,
		found: []result{{severity: medium, cause: "setting", title: "SSH offers weak algorithms", value: "diffie-hellman-group1-sha1, hmac-md5-etm@openssh.com, ssh-rsa",
			read: "kexalgorithms diffie-hellman-group1-sha1; macs hmac-md5-etm@openssh.com; hostkeyalgorithms ssh-rsa; pubkeyacceptedalgorithms ssh-rsa"}}},
	{check: "ssh.weak-algorithms", name: "a list that sshd did not print", change: setting("macs"), outcome: unsure, reason: "The host could not read this: macs."},
	{check: "ssh.weak-algorithms", name: "no server", change: notInstalled, outcome: spared, reason: noServer},
	{check: "ssh.weak-algorithms", name: "other options", change: startedDifferently, outcome: unsure, reason: ownOptions},

	{check: "ssh.weak-keys", name: "long ones", outcome: pass,
		read: "ssh_host_rsa_key ssh-rsa 3072 bits; ssh_host_ecdsa_key ecdsa-sha2-nistp256 256 bits; ssh_host_ed25519_key ssh-ed25519 256 bits; keys of anna from 2048 bits"},
	{check: "ssh.weak-keys", name: "just long enough", change: func(f *fixture) { f.Facts.Keys.Keys[0].Bits, f.Facts.SSH.HostKeys[0].Bits = 2048, 2048 }, outcome: pass,
		read: "ssh_host_rsa_key ssh-rsa 2048 bits; ssh_host_ecdsa_key ecdsa-sha2-nistp256 256 bits; ssh_host_ed25519_key ssh-ed25519 256 bits; keys of anna from 2048 bits"},
	{check: "ssh.weak-keys", name: "of an account", change: func(f *fixture) {
		f.Facts.Keys.Keys = append(f.Facts.Keys.Keys, facts.Key{Account: "anna", Type: "ssh-rsa", Bits: 1024, Fingerprint: "SHA256:b"}, facts.Key{Account: "anna", Type: "ssh-dss", Bits: 1024, Fingerprint: "SHA256:a"})
	}, outcome: finding, found: []result{{severity: medium, cause: "account", object: "account:anna", title: "A key of anna is weak", value: "ssh-dss 1024 bits SHA256:a, ssh-rsa 1024 bits SHA256:b"}}},
	{check: "ssh.weak-keys", name: "of a service", change: func(f *fixture) {
		f.Facts.Accounts[2].Login = true
		f.Facts.Keys.Keys = []facts.Key{{Account: "www-data", Type: "ssh-rsa", Bits: 2047, Fingerprint: "SHA256:w"}}
	}, outcome: finding, found: []result{{severity: medium, cause: "service_account", object: "account:www-data", title: "A key of www-data is weak", value: "ssh-rsa 2047 bits SHA256:w"}}},
	{check: "ssh.weak-keys", name: "of the host", change: func(f *fixture) {
		f.Facts.SSH.HostKeys[0].Bits = 1024
		f.Facts.SSH.HostKeys[1] = facts.HostKey{File: "/etc/ssh/ssh_host_ecdsa_key", Type: "ssh-dss", Bits: 1024}
	}, outcome: finding, found: []result{
		{severity: medium, cause: "host_dsa", object: "file:/etc/ssh/ssh_host_ecdsa_key", title: "The host key ssh_host_ecdsa_key is weak", value: "ssh-dss 1024 bits"},
		{severity: medium, cause: "host_rsa", object: "file:/etc/ssh/ssh_host_rsa_key", title: "The host key ssh_host_rsa_key is weak", value: "ssh-rsa 1024 bits"},
	}},
	{check: "ssh.weak-keys", name: "an account that could not be read", change: func(f *fixture) {
		f.Facts.Keys.Unread = []facts.Unread{{Account: "deploy", Reason: "authorized_keys is a link"}}
	}, outcome: unsure, reason: "The keys of deploy are not all known: authorized_keys is a link."},
	{check: "ssh.weak-keys", name: "a host key without its public half", change: func(f *fixture) { f.Facts.SSH.HostKeys[2].Type = "" }, outcome: unsure,
		reason: "The host could not read this: the public half of /etc/ssh/ssh_host_ed25519_key."},
	{check: "ssh.weak-keys", name: "the host has none yet", change: setting("hostkey"), outcome: pass, read: "no host key; keys of anna from 2048 bits"},
	{check: "ssh.weak-keys", name: "the keys are late", change: func(f *fixture) { f.fail(facts.PartKeys, facts.ReasonLate) }, outcome: unsure, reason: late},
	{check: "ssh.weak-keys", name: "sshd refuses, and a key is weak", change: both(sshdRefuses, func(f *fixture) { f.Facts.Keys.Keys[0].Bits = 1024 }), outcome: finding, reason: refused,
		found: []result{{severity: medium, cause: "account", object: "account:anna", title: "A key of anna is weak", value: "ssh-rsa 1024 bits SHA256:anna"}}},
	{check: "ssh.weak-keys", name: "no server", change: notInstalled, outcome: spared, reason: noServer},

	{check: "ssh.risky-options", name: "as Debian 13 has them", outcome: pass,
		read: "permitemptypasswords no; hostbasedauthentication no; ignorerhosts yes; strictmodes yes; usepam yes; gatewayports no; permittunnel no; permituserenvironment no; loglevel INFO; logingracetime 120"},
	{check: "ssh.risky-options", name: "each of them", change: both(setting("permitemptypasswords", "yes"), setting("hostbasedauthentication", "yes"), setting("ignorerhosts", "no"),
		setting("strictmodes", "no"), setting("usepam", "no"), setting("gatewayports", "clientspecified"), setting("permittunnel", "yes"), setting("permituserenvironment", "LANG,LC_*"),
		setting("loglevel", "QUIET"), setting("logingracetime", "0")), outcome: finding, found: []result{
		{severity: medium, cause: "option", object: "option:gatewayports", title: "GatewayPorts is clientspecified", value: "clientspecified", expected: "no"},
		{severity: medium, cause: "option", object: "option:hostbasedauthentication", title: "HostbasedAuthentication is yes", value: "yes", expected: "no"},
		{severity: medium, cause: "option", object: "option:ignorerhosts", title: "IgnoreRhosts is no", value: "no", expected: "yes"},
		{severity: medium, cause: "option", object: "option:logingracetime", title: "LoginGraceTime is 0", value: "0", expected: "120"},
		{severity: medium, cause: "option", object: "option:loglevel", title: "LogLevel is QUIET", value: "QUIET", expected: "INFO"},
		{severity: medium, cause: "option", object: "option:permitemptypasswords", title: "PermitEmptyPasswords is yes", value: "yes", expected: "no"},
		{severity: medium, cause: "option", object: "option:permittunnel", title: "PermitTunnel is yes", value: "yes", expected: "no"},
		{severity: medium, cause: "option", object: "option:permituserenvironment", title: "PermitUserEnvironment is LANG,LC_*", value: "LANG,LC_*", expected: "no"},
		{severity: medium, cause: "option", object: "option:strictmodes", title: "StrictModes is no", value: "no", expected: "yes"},
		{severity: medium, cause: "usepam", object: "option:usepam", title: "UsePAM is no", value: "no", expected: "yes"},
	}},
	{check: "ssh.risky-options", name: "ways that are fine", change: both(setting("ignorerhosts", "shosts-only"), setting("loglevel", "VERBOSE"), setting("logingracetime", "30"), setting("x11forwarding", "yes"), setting("maxauthtries", "10")),
		outcome: pass, read: "permitemptypasswords no; hostbasedauthentication no; ignorerhosts shosts-only; strictmodes yes; usepam yes; gatewayports no; permittunnel no; permituserenvironment no; loglevel VERBOSE; logingracetime 30"},
	{check: "ssh.risky-options", name: "no server", change: notInstalled, outcome: spared, reason: noServer},
	{check: "ssh.risky-options", name: "too old an agent", change: func(f *fixture) { f.fail(facts.PartSSH, tooOld) }, outcome: unsure, reason: oldAgent},
}

// Whatever a check of SSH passes for, it is unknown once the running sshd may
// have other settings than those that were read.
func TestNoSSHCheckPassesWhileSSHDDiffers(t *testing.T) {
	left := map[string]bool{}
	for _, c := range Checks() {
		if c.Group == "SSH" {
			left[c.ID] = true
		}
	}
	for _, c := range sshCases {
		if c.outcome != pass {
			continue
		}
		delete(left, c.check)
		change := startedDifferently
		if c.change != nil {
			change = both(c.change, startedDifferently)
		}
		t.Run(c.check+"/"+c.name, func(t *testing.T) {
			if got := (testCase{check: c.check, change: change}).run(t); got.Outcome != unsure || got.Reason != ownOptions {
				t.Errorf("%s, %q; want %s, %q", got.Outcome, got.Reason, unsure, ownOptions)
			}
		})
	}
	for id := range left {
		t.Errorf("no case in which %s passes", id)
	}
}

// What sshd offers and allows on a system whose settings nobody changed is no
// finding on any of the five.
func TestShippedSSHSettingsPass(t *testing.T) {
	for _, system := range []string{"debian-12", "debian-13", "ubuntu-22.04", "ubuntu-24.04", "ubuntu-26.04"} {
		f := healthy(t)
		f.Facts.SSH.Settings = printed(t, system)
		for _, id := range []string{"ssh.root-password", "ssh.password", "ssh.weak-algorithms", "ssh.weak-keys", "ssh.risky-options"} {
			if got := f.outcome(t, id); got.Outcome != pass {
				t.Errorf("%s on %s: %s, %+v", id, system, got.Outcome, got.Findings)
			}
		}
		// Only the two newest slow down guessing by themselves.
		f.Facts.SSH.Passwords, f.Fail2ban.Answer = []facts.Password{byPassword("anna")}, &Fail2ban{}
		want := finding
		if slices.Contains([]string{"debian-13", "ubuntu-26.04"}, system) {
			want = pass
		}
		if got := f.outcome(t, "ssh.guessing"); got.Outcome != want {
			t.Errorf("ssh.guessing on %s: %s, want %s", system, got.Outcome, want)
		}
	}
}
