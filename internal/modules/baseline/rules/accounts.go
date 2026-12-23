package rules

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
	"github.com/darkraise/darkpanel/internal/platform"
)

var accountChecks = []Check{
	{
		ID: "accounts.empty-password", Title: "Accounts without a password", Group: "Accounts", Since: 1,
		Expected: "A password or a lock",
		Why:      "Whoever reaches the console, or is on the host as another user, becomes this account without typing anything.",
		judge:    (*host).emptyPassword,
		remedies: []remedy{
			{cause: "user", page: "users", scope: admin, text: "Choose **Set password** for {name}."},
			{cause: "service", scope: admin, text: "Lock the account {name}.",
				commands: []command{{label: "Lock the account", line: "sudo passwd -l {name}"}}},
		},
	},
	{
		ID: "accounts.uid0", Title: "Second root accounts", Group: "Accounts", Since: 1,
		Expected: "Only root has user id 0",
		Why:      "This account is root under another name. Intruders add one to come back.",
		judge:    (*host).secondRoot,
		remedies: []remedy{
			{cause: "uid0", scope: admin,
				text: "Find out who made it. If nobody knows, treat the host as broken into. Otherwise remove the line of {name} from both files.",
				commands: []command{
					{label: "Edit the accounts", line: "sudo vipw"},
					{label: "Edit the passwords", line: "sudo vipw -s"},
				}},
		},
	},
	{
		ID: "accounts.weak-hash", Title: "Old password storage", Group: "Accounts", Since: 1,
		Expected: "yescrypt, bcrypt or SHA-512",
		Why:      "If the password file ever leaks, passwords stored this way are found within minutes.",
		judge:    (*host).weakHash,
		remedies: []remedy{
			{cause: "user", page: "users", scope: admin, text: "Choose **Set password** for {name}, which stores it as yescrypt."},
			{cause: "service", scope: admin, text: "Set the password of {name} again, which stores it as yescrypt.",
				commands: []command{{label: "Set the password", line: "sudo passwd {name}"}}},
		},
	},
	{
		ID: "sudo.passwordless", Title: "Root without a password", Group: "Accounts", Since: 1,
		Expected: "Such rights only for people who sign in with a key",
		Why:      "Whoever takes over this account is root at once.",
		judge:    (*host).passwordless,
		remedies: []remedy{
			{cause: "rule", scope: admin,
				text:     "In {file} remove NOPASSWD from the rule that covers {name}, or the line with !authenticate.",
				commands: []command{{label: "Edit the rule", line: "sudo visudo -f {path}"}}},
			{cause: "group", scope: admin,
				text:     "The members of {group} are root whenever they want. Take {name} out, unless it needs that.",
				commands: []command{{label: "Take the account out of the group", line: "sudo gpasswd -d {name} {group}", each: "group"}}},
		},
	},
}

// account returns the host's account of a name.
func (h *host) account(name string) (facts.Account, bool) {
	i := slices.IndexFunc(h.Facts.Accounts, func(a facts.Account) bool { return a.Name == name })
	if i < 0 {
		return facts.Account{}, false
	}
	return h.Facts.Accounts[i], true
}

// eachAccount lets judge look at every account that could be read.
func (h *host) eachAccount(judge func(v *verdict, a facts.Account)) verdict {
	g := h.gap(facts.PartAccounts)
	if g.all {
		return unknown(g.why)
	}
	var v verdict
	for _, a := range h.Facts.Accounts {
		judge(&v, a)
		v.missing.look("account:" + a.Name)
	}
	if g.why != "" {
		v.missing.add(g.why, "account:")
	}
	return v
}

// about is a finding about an account. A remedy whose cause it leaves empty is
// carried out on the page that lists the accounts, or by a command for those
// that are not on it.
func about(a facts.Account, severity string, d Data) Finding {
	if d.Cause == "" {
		d.Cause = "service"
		if managed(a) {
			d.Cause = "user"
		}
	}
	if d.Args == nil {
		d.Args = args{}
	}
	d.Args["name"] = []string{a.Name}
	return Finding{Object: "account:" + a.Name, Severity: severity, Data: d}
}

// managed reports whether the page Users and SSH lists an account, so that its
// password and keys can be changed there.
func managed(a facts.Account) bool {
	return platform.LoginName(a.Name) && (a.Name == "root" && a.UID == 0 || a.UID >= 1000 && a.UID <= 59999)
}

// names lists the accounts that fit.
func (h *host) names(fits func(facts.Account) bool) string {
	var out []string
	for _, a := range h.Facts.Accounts {
		if fits(a) {
			out = append(out, a.Name)
		}
	}
	return cmp.Or(strings.Join(out, ", "), "none")
}

func (h *host) emptyPassword() verdict {
	severity, sure, sshd := report.SeverityHigh, "", ""
	switch {
	case h.setting("permitemptypasswords") == "yes":
		severity, sshd = report.SeverityCritical, h.shown("permitemptypasswords")
	case h.sshDoubt() != "":
		severity, sure, sshd = report.SeverityCritical, report.SeverityHigh, "whether SSH takes empty passwords could not be read"
	}
	v := h.eachAccount(func(v *verdict, a facts.Account) {
		if a.Password == "none" && a.Login && !a.Expired {
			f := about(a, severity, Data{Title: title("%s has no password", a.Name), Value: "no password",
				Read: read("password none", fmt.Sprintf("user id %d", a.UID), sshd)})
			f.Sure = sure
			v.found = append(v.found, f)
		}
	})
	v.read = read("accounts with a login shell: " + h.names(func(a facts.Account) bool { return a.Login }))
	return v
}

func (h *host) secondRoot() verdict {
	v := h.eachAccount(func(v *verdict, a facts.Account) {
		if a.UID == 0 && a.Name != "root" {
			v.found = append(v.found, about(a, report.SeverityCritical, Data{Title: title("%s is a second root account", a.Name), Value: "user id 0",
				Read: read("user id 0", "password "+a.Password), Cause: "uid0"}))
		}
	})
	v.read = read("user id 0: " + h.names(func(a facts.Account) bool { return a.UID == 0 }))
	return v
}

func (h *host) weakHash() verdict {
	var looked []string
	v := h.eachAccount(func(v *verdict, a facts.Account) {
		if a.Scheme != "" {
			looked = append(looked, a.Name+" "+a.Scheme)
		}
		if slices.Contains([]string{"md5", "des", "nt"}, a.Scheme) {
			v.found = append(v.found, about(a, report.SeverityMedium, Data{Title: title("The password of %s is stored in an outdated way", a.Name),
				Value: strings.ToUpper(a.Scheme), Read: read("password "+a.Password, "stored as "+strings.ToUpper(a.Scheme))}))
		}
	})
	v.read = cmp.Or(read(looked...), "no account has a password")
	return v
}

// rootGroups are the groups whose members become root without a password.
var rootGroups = []string{"docker", "lxd", "incus-admin"}

func (h *host) passwordless() verdict {
	rules := h.gap(facts.PartSudo)
	v := h.eachAccount(func(v *verdict, a facts.Account) {
		if a.UID == 0 {
			return
		}
		// The account that a group's own service brings, as LXD's on Ubuntu, runs
		// that service, and nobody signs in with it.
		groups := slices.DeleteFunc(sorted(a.Groups), func(g string) bool {
			return !slices.Contains(rootGroups, g) || g == a.Name && !a.Login
		})
		rule, ruled := h.sudoRule(a)
		free := ruled && !rule.Password
		reached, why := h.takenOver(a)
		if !reached && why == "" {
			return
		}
		if rules.why != "" {
			v.missing.add(rules.why, "account:"+a.Name) // the last rule, which decides, can be missing
		}
		switch {
		case !free && len(groups) == 0:
		case !reached:
			v.missing.add(why, "account:"+a.Name)
		default:
			d := Data{Title: title("%s can become root without a password", a.Name), Cause: "group", Args: args{"group": groups}}
			var ways []string
			for _, g := range groups {
				ways = append(ways, "group "+g)
			}
			if free {
				ways = append(ways, "rule in "+rule.File)
				d.Cause, d.Args = "rule", args{"file": {rule.File}, "path": absolute(rule.File)}
			}
			d.Value = list(ways)
			d.Read = read(fmt.Sprintf("user id %d", a.UID), d.Value)
			v.found = append(v.found, about(a, report.SeverityHigh, d))
		}
	})
	var looked []string
	for _, rule := range h.Facts.Sudo {
		asks := " without a password"
		if rule.Password {
			asks = " with a password"
		}
		looked = append(looked, "rule for "+strings.Join(rule.Who, ", ")+asks)
	}
	v.read = cmp.Or(read(looked...), "no rule for every command")
	return v
}

// takenOver reports whether somebody could take over an account by an attack
// on a service or by a guessed password, and why nobody can tell.
func (h *host) takenOver(a facts.Account) (yes bool, why string) {
	switch {
	case a.UID < 1000, slices.ContainsFunc(h.Facts.SSH.Passwords, func(p facts.Password) bool { return p.Account == a.Name }):
		return true, ""
	case a.Password == "locked":
		return false, ""
	}
	return false, cmp.Or(h.sshDoubt(), h.gap(facts.PartSSH).why)
}

// sudoRule is the last rule that allows an account every command as root,
// which is the one that sudo goes by.
func (h *host) sudoRule(a facts.Account) (facts.SudoRule, bool) {
	names := map[string]bool{"ALL": true, a.Name: true, "#" + strconv.Itoa(a.UID): true}
	for _, group := range a.Groups {
		names["%"+group] = true
	}
	for _, rule := range slices.Backward(h.Facts.Sudo) {
		if covers(rule.Who, names) {
			return rule, true
		}
	}
	return facts.SudoRule{}, false
}

// covers reports whether a rule is for the account that goes by names: the
// last entry that fits decides, and one with a ! in front leaves the account
// out.
func covers(who []string, names map[string]bool) bool {
	for _, entry := range slices.Backward(who) {
		if name := strings.TrimLeft(entry, "!"); names[name] {
			return (len(entry)-len(name))%2 == 0
		}
	}
	return false
}
