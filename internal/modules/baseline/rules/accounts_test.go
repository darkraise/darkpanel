package rules

import (
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
)

// account changes one of the healthy host's accounts, or adds one.
func account(a facts.Account) func(*fixture) {
	return func(f *fixture) {
		for i, old := range f.Facts.Accounts {
			if old.Name == a.Name {
				f.Facts.Accounts[i] = a
				return
			}
		}
		f.Facts.Accounts = append(f.Facts.Accounts, a)
	}
}

func rule(password bool, file string, who ...string) func(*fixture) {
	return func(f *fixture) {
		f.Facts.Sudo = append(f.Facts.Sudo, facts.SudoRule{Who: who, File: file, Password: password})
	}
}

func noAccounts(f *fixture) { f.fail(facts.PartAccounts, facts.ReasonLate) }

const moreAccounts = "The host has more than 500 accounts; the rest was not looked at."

func cutAccounts(f *fixture) { f.Facts.Cut = append(f.Facts.Cut, facts.PartAccounts) }

var (
	guest  = facts.Account{Name: "guest", UID: 1002, Login: true, Password: "none"}
	backup = facts.Account{Name: "backup", UID: 34, Login: true, Password: "none"}

	rootWithPassword = facts.Account{Name: "root", UID: 0, Login: true, Password: "set", Scheme: "yescrypt", Groups: []string{"root"}}
)

var accountCases = []testCase{
	{check: "accounts.empty-password", name: "every one is closed", outcome: pass, read: "accounts with a login shell: root, anna, deploy"},
	{check: "accounts.empty-password", name: "of a person", change: account(guest), outcome: finding,
		found: []result{{severity: high, cause: "user", object: "account:guest", title: "guest has no password", value: "no password", read: "password none; user id 1002"}}},
	{check: "accounts.empty-password", name: "sshd takes it", change: both(account(guest), setting("permitemptypasswords", "yes")), outcome: finding,
		found: []result{{severity: critical, cause: "user", object: "account:guest", title: "guest has no password", value: "no password",
			read: "password none; user id 1002; permitemptypasswords yes"}}},
	{check: "accounts.empty-password", name: "nobody knows whether sshd takes it", change: both(account(guest), sshLate), outcome: finding,
		found: []result{{severity: critical, cause: "user", object: "account:guest", title: "guest has no password", value: "no password",
			read: "password none; user id 1002; whether SSH takes empty passwords could not be read"}}},
	{check: "accounts.empty-password", name: "sshd may run with other settings", change: both(account(guest), startedDifferently), outcome: finding,
		found: []result{{severity: critical, cause: "user", object: "account:guest", title: "guest has no password", value: "no password"}}},
	{check: "accounts.empty-password", name: "no SSH server", change: both(account(guest), notInstalled), outcome: finding,
		found: []result{{severity: high, cause: "user", object: "account:guest", title: "guest has no password", value: "no password"}}},
	{check: "accounts.empty-password", name: "of a service", change: account(backup), outcome: finding,
		found: []result{{severity: high, cause: "service", object: "account:backup", title: "backup has no password", value: "no password"}}},
	{check: "accounts.empty-password", name: "without a login shell, and expired", change: both(account(facts.Account{Name: "games", UID: 5, Password: "none"}),
		account(facts.Account{Name: "old", UID: 1003, Login: true, Expired: true, Password: "none"})), outcome: pass, read: "accounts with a login shell: root, anna, deploy, old"},
	{check: "accounts.empty-password", name: "late", change: noAccounts, outcome: unsure, reason: late},
	{check: "accounts.empty-password", name: "too many", change: cutAccounts, outcome: unsure, reason: moreAccounts},
	{check: "accounts.empty-password", name: "too many, and one is open", change: both(cutAccounts, account(guest)), outcome: finding, reason: moreAccounts,
		found: []result{{severity: high, cause: "user", object: "account:guest", title: "guest has no password", value: "no password"}}},

	{check: "accounts.uid0", name: "root alone", outcome: pass, read: "user id 0: root"},
	{check: "accounts.uid0", name: "toor", change: account(facts.Account{Name: "toor", UID: 0, Password: "set"}), outcome: finding,
		found: []result{{severity: critical, cause: "uid0", object: "account:toor", title: "toor is a second root account", value: "user id 0"}}},
	{check: "accounts.uid0", name: "late", change: noAccounts, outcome: unsure, reason: late},

	{check: "accounts.weak-hash", name: "new ones", outcome: pass, read: "anna yescrypt; deploy yescrypt"},
	{check: "accounts.weak-hash", name: "bcrypt and SHA-512", change: both(account(facts.Account{Name: "a", UID: 1005, Password: "set", Scheme: "bcrypt"}),
		account(facts.Account{Name: "b", UID: 1006, Password: "set", Scheme: "sha512"})), outcome: pass, read: "anna yescrypt; deploy yescrypt; a bcrypt; b sha512"},
	{check: "accounts.weak-hash", name: "old ones", change: both(account(facts.Account{Name: "anna", UID: 1000, Password: "set", Scheme: "md5"}),
		account(facts.Account{Name: "ftp", UID: 101, Password: "set", Scheme: "des"}), account(facts.Account{Name: "win", UID: 1004, Password: "set", Scheme: "nt"})), outcome: finding, found: []result{
		{severity: medium, cause: "user", object: "account:anna", title: "The password of anna is stored in an outdated way", value: "MD5", read: "password set; stored as MD5"},
		{severity: medium, cause: "service", object: "account:ftp", title: "The password of ftp is stored in an outdated way", value: "DES"},
		{severity: medium, cause: "user", object: "account:win", title: "The password of win is stored in an outdated way", value: "NT"},
	}},
	{check: "accounts.weak-hash", name: "late", change: noAccounts, outcome: unsure, reason: late},

	{check: "sudo.passwordless", name: "with a password, or with a key", outcome: pass, read: "rule for root with a password; rule for %sudo with a password"},
	{check: "sudo.passwordless", name: "a cloud image's first user", change: both(rule(false, "/etc/sudoers.d/90-cloud-init-users", "ubuntu"),
		account(facts.Account{Name: "ubuntu", UID: 1002, Login: true, Password: "locked", Groups: []string{"lxd"}})), outcome: pass,
		read: "rule for root with a password; rule for %sudo with a password; rule for ubuntu without a password"},
	{check: "sudo.passwordless", name: "a service with a rule", change: rule(false, "/etc/sudoers.d/app", "www-data"), outcome: finding,
		found: []result{{severity: high, cause: "rule", object: "account:www-data", title: "www-data can become root without a password", value: "rule in /etc/sudoers.d/app",
			read: "user id 33; rule in /etc/sudoers.d/app"}}},
	{check: "sudo.passwordless", name: "a service in a group", change: account(facts.Account{Name: "www-data", UID: 33, Groups: []string{"www-data", "lxd", "docker"}}), outcome: finding,
		found: []result{{severity: high, cause: "group", object: "account:www-data", title: "www-data can become root without a password", value: "group docker, group lxd"}}},
	{check: "sudo.passwordless", name: "the account that LXD brings", change: account(facts.Account{Name: "lxd", UID: 998, Password: "locked", Groups: []string{"lxd"}}), outcome: pass,
		read: "rule for root with a password; rule for %sudo with a password"},
	{check: "sudo.passwordless", name: "a person named like the group", change: account(facts.Account{Name: "docker", UID: 999, Login: true, Groups: []string{"docker"}}), outcome: finding,
		found: []result{{severity: high, cause: "group", object: "account:docker", title: "docker can become root without a password", value: "group docker", read: "user id 999; group docker"}}},
	{check: "sudo.passwordless", name: "a service in a group and with a rule", change: both(rule(false, "/etc/sudoers.d/app", "www-data"),
		account(facts.Account{Name: "www-data", UID: 33, Groups: []string{"www-data", "docker"}})), outcome: finding,
		found: []result{{severity: high, cause: "rule", object: "account:www-data", title: "www-data can become root without a password", value: "group docker, rule in /etc/sudoers.d/app"}}},
	{check: "sudo.passwordless", name: "a person who signs in with a password", change: signIn(byPassword("deploy")), outcome: finding,
		found: []result{{severity: high, cause: "group", object: "account:deploy", title: "deploy can become root without a password", value: "group docker"}}},
	{check: "sudo.passwordless", name: "the last service and the first person", change: both(account(facts.Account{Name: "svc", UID: 999, Groups: []string{"docker"}}),
		account(facts.Account{Name: "first", UID: 1000, Login: true, Groups: []string{"docker"}})), outcome: finding,
		found: []result{{severity: high, cause: "group", object: "account:svc", title: "svc can become root without a password", value: "group docker"}}},
	{check: "sudo.passwordless", name: "a later rule asks", change: both(rule(false, "/etc/sudoers.d/a", "%www-data"), rule(true, "/etc/sudoers.d/b", "www-data")), outcome: pass,
		read: "rule for root with a password; rule for %sudo with a password; rule for %www-data without a password; rule for www-data with a password"},
	{check: "sudo.passwordless", name: "sudo is late", change: func(f *fixture) { f.fail(facts.PartSudo, facts.ReasonLate) }, outcome: unsure, reason: late},
	{check: "sudo.passwordless", name: "sudo is late, and a service is in a group", change: both(func(f *fixture) { f.fail(facts.PartSudo, facts.ReasonLate) },
		account(facts.Account{Name: "www-data", UID: 33, Groups: []string{"docker"}})), outcome: finding, reason: late,
		found: []result{{severity: high, cause: "group", object: "account:www-data", title: "www-data can become root without a password", value: "group docker"}}},
	{check: "sudo.passwordless", name: "nobody knows how deploy signs in", change: sshLate, outcome: unsure, reason: late},
	{check: "sudo.passwordless", name: "deploy has no password to sign in with", change: both(sshLate, account(facts.Account{Name: "deploy", UID: 1001, Login: true, Password: "locked", Groups: []string{"docker"}})),
		outcome: pass, read: "rule for root with a password; rule for %sudo with a password"},
	{check: "sudo.passwordless", name: "sshd refuses", change: sshdRefuses, outcome: unsure, reason: refused},
	{check: "sudo.passwordless", name: "sshd may run with other settings", change: startedDifferently, outcome: unsure, reason: ownOptions},
	{check: "sudo.passwordless", name: "not every account was asked for", change: func(f *fixture) { f.partly(facts.PartSSH, "no account name: é") }, outcome: unsure,
		reason: "The host could not read this: no account name: é."},
	{check: "sudo.passwordless", name: "the accounts are late", change: noAccounts, outcome: unsure, reason: late},
}

// The entries of a rule count in sudo's order: the last one that fits an
// account decides, and the last rule for an account decides about it.
func TestSudoOrder(t *testing.T) {
	deploy := facts.Account{Name: "deploy", UID: 1001, Groups: []string{"deploy", "ops"}}
	for _, c := range []struct {
		who  []string
		want bool
	}{
		{[]string{"deploy"}, true}, {[]string{"%ops"}, true}, {[]string{"#1001"}, true}, {[]string{"ALL"}, true},
		{[]string{"anna"}, false}, {[]string{"%sudo"}, false}, {[]string{"#1002"}, false}, {[]string{"%deplo"}, false}, {nil, false},
		{[]string{"ALL", "!deploy"}, false}, {[]string{"!deploy", "ALL"}, true}, {[]string{"!!deploy"}, true}, {[]string{"ALL", "!%ops"}, false},
		{[]string{"ALL", "!anna"}, true},
	} {
		h := &host{Answers: Answers{Facts: facts.Facts{Sudo: []facts.SudoRule{{Who: c.who}}}}}
		if _, got := h.sudoRule(deploy); got != c.want {
			t.Errorf("%q covers deploy: %t, want %t", c.who, got, c.want)
		}
	}
	// A rule that leaves an account out takes nothing back from an earlier one.
	f := healthy(t)
	rule(false, "/etc/sudoers.d/a", "www-data")(f)
	rule(true, "/etc/sudoers.d/b", "ALL", "!www-data")(f)
	if got := f.outcome(t, "sudo.passwordless"); got.Outcome != finding {
		t.Errorf("a rule that leaves www-data out took its rights back: %s", got.Outcome)
	}
}
