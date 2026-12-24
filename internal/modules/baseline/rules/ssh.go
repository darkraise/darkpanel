package rules

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

var sshChecks = []Check{
	{
		ID: "ssh.root-password", Title: "Root sign-in with a password", Group: "SSH", Since: 1,
		Expected: "Root uses a key or does not sign in",
		Why:      "Everybody knows this account's name. One right guess gives full control of the host.",
		judge:    (*host).rootPassword,
		remedies: []remedy{
			{cause: "settings", page: "users", scope: admin,
				text: "Try a key first. Then open **Edit hardening** and set **Root login** to **Keys only**."},
			{cause: "match", scope: admin,
				text:     "Try a key first. A Match block in sshd's files lets root in: find it, change it, then test the settings and reload SSH.",
				commands: []command{findMatch, reloadSSH}},
		},
	},
	{
		ID: "ssh.password", Title: "Password sign-in over SSH", Group: "SSH", Since: 1,
		Expected: "Keys only, or SSH open to chosen addresses only",
		Why:      "Programs try passwords on every public SSH port all day. One weak or reused password is enough.",
		judge:    (*host).passwords,
		remedies: []remedy{
			{cause: "password", page: "users", scope: admin,
				text: "Add a key for each account and try it. Then open **Edit hardening** and turn off **Password login**."},
			{cause: "keyboard", page: "users", scope: admin,
				text: "Add a key for each account and try it. Then open **Edit hardening** and turn off **Keyboard-interactive login**."},
			{cause: "both", page: "users", scope: admin,
				text: "Add a key for each account and try it. Then open **Edit hardening** and turn off **Password login** and **Keyboard-interactive login**."},
			{cause: "match", scope: admin,
				text:     "Add a key for each account and try it. A Match block in sshd's files lets them in: find it, change it, then test the settings and reload SSH.",
				commands: []command{findMatch, reloadSSH}},
		},
	},
	{
		ID: "ssh.guessing", Title: "Brake on password guessing", Group: "SSH", Since: 1,
		Expected: "fail2ban, CrowdSec or sshd's own penalties",
		Why:      "A program can try thousands of passwords an hour.",
		judge:    (*host).guessing,
		remedies: []remedy{
			{cause: "not_installed", page: "fail2ban", scope: admin,
				text: "Press **Install fail2ban**. Turning passwords off is better."},
			{cause: "not_running", scope: admin,
				text: "fail2ban is installed, but its jail sshd does not run. The commands say why. Turning passwords off is better.",
				commands: []command{
					{label: "List the jails", line: "sudo fail2ban-client status"},
					{label: "Read fail2ban's log", line: "sudo journalctl -u fail2ban -n 30"},
				}},
		},
	},
	{
		ID: "ssh.weak-algorithms", Title: "Old SSH encryption", Group: "SSH", Since: 1,
		Expected: "No algorithm that OpenSSH has turned off",
		Why:      "OpenSSH turned these algorithms off because they are known to be weak. A setting on this host turns them on again.",
		judge:    (*host).weakAlgorithms,
		remedies: []remedy{
			{cause: "setting", scope: admin,
				text: "Find the lines that turn them on and remove them. Then test the settings and reload SSH.",
				commands: []command{
					{label: "Find the setting", line: "sudo grep -rniE '(kexalgorithms|ciphers|macs|keyalgorithms|acceptedalgorithms|acceptedkeytypes)' /etc/ssh/sshd_config /etc/ssh/sshd_config.d"},
					reloadSSH,
				}},
		},
	},
	{
		ID: "ssh.weak-keys", Title: "Weak SSH keys", Group: "SSH", Since: 1,
		Expected: "Ed25519, ECDSA, or RSA from 2,048 bits",
		Why:      "A key this short can be computed, and then it opens the host.",
		judge:    (*host).weakKeys,
		remedies: []remedy{
			{cause: "account", page: "users", scope: admin,
				text: "Open **Keys** of the account {name}, add a new key and try it, then remove the weak one."},
			{cause: "service_account", scope: admin,
				text: "Add a new key to .ssh/authorized_keys in the home of {name} and try it, then remove the weak one."},
			{cause: "host_rsa", scope: admin,
				text: "Make a new key of 3,072 bits in place of {name}. Clients warn once about it.",
				commands: []command{{label: "Make a new host key",
					line: "sudo ssh-keygen -q -t rsa -b 3072 -N '' -f {file}.new && sudo mv {file} {file}.old && sudo mv {file}.new {file}" +
						" && sudo mv {file}.new.pub {file}.pub && " + reloadSSH.line}}},
			{cause: "host_dsa", scope: admin,
				text: "Remove the HostKey line that names {name}. Then test the settings and reload SSH.",
				commands: []command{
					{label: "Find the line", line: "sudo grep -rnF {file} /etc/ssh/sshd_config /etc/ssh/sshd_config.d"},
					reloadSSH,
				}},
		},
	},
	{
		ID: "ssh.risky-options", Title: "Risky SSH options", Group: "SSH", Since: 1,
		Expected: "The settings Debian and Ubuntu ship",
		Why:      "This option weakens a check that sshd makes by default.",
		judge:    (*host).riskyOptions,
		remedies: []remedy{
			{cause: "option", scope: admin,
				text: "Find the line with {option} and remove it. Then test the settings and reload SSH.",
				commands: []command{
					{label: "Find the setting", line: "sudo grep -rni {option} /etc/ssh/sshd_config /etc/ssh/sshd_config.d"},
					reloadSSH,
				}},
			{cause: "usepam", scope: admin,
				text: "Write UsePAM yes in place of the line with UsePAM. Without the line it stays off, because that is OpenSSH's own default. Then test the settings and reload SSH.",
				commands: []command{
					{label: "Find the setting", line: "sudo grep -rni UsePAM /etc/ssh/sshd_config /etc/ssh/sshd_config.d"},
					reloadSSH,
				}},
		},
	},
}

// sshd says that the settings of SSH can be judged.
func (h *host) sshd() (verdict, bool) {
	s := h.Facts.SSH
	switch g := h.gap(facts.PartSSH); {
	case g.all:
		return unknown(g.why), false
	case !s.Installed:
		return skipped("No SSH server is installed on this host."), false
	case s.Refused != "":
		return unknown(unread(s.Refused)), false
	case len(s.Settings) == 0:
		return unknown(unread("")), false
	}
	return verdict{}, true
}

// sshDoubt is why the running sshd may do something else than the settings
// that were read, "" when it does not.
func (h *host) sshDoubt() string {
	if v, _ := h.sshd(); v.missing.why != "" {
		return v.missing.why
	}
	if differs := h.Facts.SSH.Differs; differs != "" {
		return quoted(differs)
	}
	return ""
}

// sshPassed is the verdict of a check that found nothing in sshd's settings.
func (h *host) sshPassed(values ...string) verdict {
	if why := h.sshDoubt(); why != "" {
		return unknown(why)
	}
	return passed(values...)
}

// setting is the first value of a keyword of sshd, "" for one it does not
// know.
func (h *host) setting(keyword string) string {
	if values := h.Facts.SSH.Settings[keyword]; len(values) > 0 {
		return values[0]
	}
	return ""
}

// shown is a keyword with its value, as the page shows it.
func (h *host) shown(keyword string) string {
	return keyword + " " + cmp.Or(h.setting(keyword), "absent")
}

// sshReached tells how far a stranger gets to each of SSH's ports.
func (h *host) sshReached() string {
	var out []string
	for _, number := range h.Facts.SSH.Ports {
		reach, _ := h.reach("tcp", number)
		out = append(out, fmt.Sprintf("%d/tcp %s", number, reach))
	}
	if out == nil {
		return "SSH " + reachNone
	}
	return "port " + strings.Join(out, ", ")
}

func (h *host) rootPassword() verdict {
	if v, ok := h.sshd(); !ok {
		return v
	}
	i := slices.IndexFunc(h.Facts.SSH.Passwords, func(p facts.Password) bool { return p.Account == "root" })
	if i < 0 {
		root, _ := h.account("root")
		// The accounts are asked about in the order of their ids, root first.
		if g := h.gap(facts.PartSSH); g.why != "" && !g.cut && root.Password != "locked" {
			return unknown(g.why)
		}
		return h.sshPassed(h.shown("permitrootlogin"), "root password "+cmp.Or(root.Password, "unknown"))
	}
	f, reached := Finding{Severity: report.SeverityHigh}, h.sshReached()
	switch reach, _ := h.sshReach(); reach {
	case reachOpen:
		f.Severity = report.SeverityCritical
	case reachUnknown:
		f.Severity, f.Sure, reached = report.SeverityCritical, report.SeverityHigh, "whether SSH is open could not be read"
	}
	root := h.Facts.SSH.Passwords[i]
	ways, cause := list(root.Ways), "settings"
	if root.Match {
		cause = "match"
	}
	f.Data = Data{Title: "Root can sign in over SSH with a password", Value: ways, Cause: cause,
		Read: read(h.shown("permitrootlogin"), "root "+ways, reached)}
	return found(f)
}

func (h *host) passwords() verdict {
	if v, ok := h.sshd(); !ok {
		return v
	}
	looked := []string{h.shown("passwordauthentication"), h.shown("kbdinteractiveauthentication"), h.sshReached()}
	var names []string
	var password, keyboard bool // the ways in that no Match block opens
	for _, p := range h.Facts.SSH.Passwords {
		if p.Account == "root" {
			continue
		}
		names = append(names, p.Account)
		looked = append(looked, p.Account+" "+list(p.Ways))
		password = password || !p.Match && slices.Contains(p.Ways, "password")
		keyboard = keyboard || !p.Match && slices.Contains(p.Ways, "keyboard-interactive")
	}
	severity := report.SeverityHigh
	switch reach, why := h.sshReach(); {
	case reach == reachLimited || reach == reachNone:
		return h.sshPassed(looked...)
	case names == nil && h.gap(facts.PartSSH).why != "":
		return unknown(h.gap(facts.PartSSH).why)
	case names == nil:
		return h.sshPassed(looked...)
	case reach == reachUnknown:
		return unknown(why)
	case reach == reachInside:
		severity = report.SeverityMedium
	}
	cause := "match"
	switch {
	case password && keyboard:
		cause = "both"
	case password:
		cause = "password"
	case keyboard:
		cause = "keyboard"
	}
	names = sorted(names)
	v := found(Finding{Severity: severity, Data: Data{Title: count(len(names), "account") + " can sign in over SSH with a password",
		Value: list(names), Read: read(looked...), Cause: cause}})
	if why := h.gap(facts.PartSSH).why; why != "" {
		v.missing.add(why, "")
	}
	return v
}

func (h *host) guessing() verdict {
	if v, ok := h.sshd(); !ok {
		return v
	}
	root, others := h.rootPassword(), h.passwords()
	if root.found == nil && others.found == nil {
		if why := cmp.Or(root.missing.why, others.missing.why); why != "" {
			return unknown(why)
		}
		return skipped("Nobody on the internet can sign in over SSH with a password.")
	}
	brakes := h.Fail2ban.Answer
	penalties := h.setting("persourcepenalties")
	switch {
	case brakes != nil && slices.Contains(brakes.Jails, Jail{Name: "sshd"}):
		return h.sshPassed("jail sshd running")
	case brakes != nil && brakes.CrowdSec:
		return h.sshPassed("CrowdSec installed")
	case penalties != "" && penalties != "no":
		return h.sshPassed("persourcepenalties " + penalties)
	case brakes == nil:
		return unknown(Reason("fail2ban", h.Fail2ban.Err))
	}
	value, cause := "not installed", "not_installed"
	if brakes.Installed {
		value, cause = "jail sshd not running", "not_running"
	}
	return found(Finding{Severity: report.SeverityMedium, Data: Data{Title: "Nothing slows down password guessing", Value: value, Cause: cause,
		Read: read(h.shown("persourcepenalties"), "fail2ban "+value, "CrowdSec not installed")}})
}

// weak are the algorithms that OpenSSH still supports, but has turned off
// because they are weak, by the keyword that lists them.
var weak = []struct {
	keyword string
	names   []string
}{
	{"kexalgorithms", []string{"diffie-hellman-group1-sha1", "diffie-hellman-group14-sha1", "diffie-hellman-group-exchange-sha1"}},
	{"ciphers", []string{"3des-cbc", "aes128-cbc", "aes192-cbc", "aes256-cbc"}},
	{"macs", []string{"hmac-md5", "hmac-md5-96", "hmac-sha1-96",
		"hmac-md5-etm@openssh.com", "hmac-md5-96-etm@openssh.com", "hmac-sha1-96-etm@openssh.com"}},
	{"hostkeyalgorithms", []string{"ssh-dss", "ssh-rsa"}},
	{"pubkeyacceptedalgorithms", []string{"ssh-dss", "ssh-rsa"}},
}

func (h *host) weakAlgorithms() verdict {
	if v, ok := h.sshd(); !ok {
		return v
	}
	var looked, names, where []string
	var v verdict
	for _, w := range weak {
		offered := h.setting(w.keyword)
		if offered == "" {
			v.missing.add(unread(w.keyword), "")
			continue
		}
		all := strings.Split(offered, ",")
		looked = append(looked, fmt.Sprintf("%s %d, none weak", w.keyword, len(all)))
		if bad := slices.DeleteFunc(all, func(name string) bool { return !slices.Contains(w.names, name) }); len(bad) > 0 {
			names = append(names, bad...)
			where = append(where, w.keyword+" "+list(bad))
		}
	}
	switch {
	case names != nil:
		v.found = []Finding{{Severity: report.SeverityMedium, Data: Data{Title: "SSH offers weak algorithms", Value: list(names),
			Read: read(where...), Cause: "setting"}}}
	case v.missing.objects == nil:
		return h.sshPassed(looked...)
	}
	return v
}

// weakKey reports whether a key can be computed from its public half.
func weakKey(kind string, bits int) bool {
	return kind == "ssh-dss" || kind == "ssh-rsa" && bits < 2048
}

func (h *host) weakKeys() verdict {
	start, ok := h.sshd()
	if start.skip != "" {
		return start
	}
	var v verdict
	var looked []string
	files := h.Facts.SSH.Settings["hostkey"]
	switch {
	case !ok:
		v.missing.add(start.missing.why, "file:")
	case len(files) == 0:
		looked = []string{"no host key"} // sshd does not start without one
	}
	for _, file := range files {
		name := path.Base(file)
		i := slices.IndexFunc(h.Facts.SSH.HostKeys, func(k facts.HostKey) bool { return k.File == file && k.Type != "" })
		if i < 0 {
			v.missing.add(unread("the public half of "+file), "file:"+file)
			continue
		}
		k := h.Facts.SSH.HostKeys[i]
		size := fmt.Sprintf("%s %d bits", k.Type, k.Bits)
		looked = append(looked, name+" "+size)
		if !weakKey(k.Type, k.Bits) {
			continue
		}
		cause := "host_rsa"
		if k.Type == "ssh-dss" {
			cause = "host_dsa"
		}
		v.found = append(v.found, Finding{Object: "file:" + file, Severity: report.SeverityMedium, Data: Data{
			Title: title("The host key %s is weak", name), Value: size, Read: read(name + " " + size), Cause: cause,
			Args: args{"name": {name}, "file": systemPath(file)}}})
	}

	keys := h.gap(facts.PartKeys).why
	if keys != "" {
		v.missing.add(keys, "account:")
	}
	for _, u := range h.Facts.Keys.Unread {
		v.missing.add("The keys of "+u.Account+" are not all known: "+quoted(u.Reason), "account:"+u.Account)
	}
	byAccount := map[string][]facts.Key{}
	for _, k := range h.Facts.Keys.Keys {
		byAccount[k.Account] = append(byAccount[k.Account], k)
	}
	for _, name := range slices.Sorted(maps.Keys(byAccount)) {
		var bad []string
		for _, k := range byAccount[name] {
			if weakKey(k.Type, k.Bits) {
				bad = append(bad, fmt.Sprintf("%s %d bits %s", k.Type, k.Bits, k.Fingerprint))
			}
		}
		if bad == nil {
			looked = append(looked, "keys of "+name+" from 2048 bits")
			continue
		}
		if keys != "" {
			v.missing.add(keys, "account:"+name)
		}
		cause := "account"
		if a, known := h.account(name); known && !managed(a) {
			cause = "service_account"
		}
		v.found = append(v.found, Finding{Object: "account:" + name, Severity: report.SeverityMedium, Data: Data{
			Title: title("A key of %s is weak", name), Value: list(bad), Read: read(sorted(bad)...), Cause: cause, Args: args{"name": {name}}}})
	}
	if v.found == nil && v.missing.objects == nil {
		return h.sshPassed(looked...)
	}
	return v
}

// risky are the options of sshd that a value other than the shipped one makes
// dangerous.
var risky = []struct {
	name     string
	expected string
	safe     bool     // values are those that are fine, and any other is not
	values   []string // in small letters
}{
	{name: "PermitEmptyPasswords", expected: "no", values: []string{"yes"}},
	{name: "HostbasedAuthentication", expected: "no", values: []string{"yes"}},
	{name: "IgnoreRhosts", expected: "yes", values: []string{"no"}},
	{name: "StrictModes", expected: "yes", values: []string{"no"}},
	{name: "UsePAM", expected: "yes", values: []string{"no"}},
	{name: "GatewayPorts", expected: "no", safe: true, values: []string{"no"}},
	{name: "PermitTunnel", expected: "no", safe: true, values: []string{"no"}},
	{name: "PermitUserEnvironment", expected: "no", safe: true, values: []string{"no"}},
	{name: "LogLevel", expected: "INFO", values: []string{"quiet", "fatal", "error"}},
	{name: "LoginGraceTime", expected: "120", values: []string{"0"}},
}

func (h *host) riskyOptions() verdict {
	if v, ok := h.sshd(); !ok {
		return v
	}
	var v verdict
	var looked []string
	for _, o := range risky {
		keyword := strings.ToLower(o.name)
		value := h.setting(keyword)
		looked = append(looked, h.shown(keyword))
		if value == "" || slices.Contains(o.values, strings.ToLower(value)) == o.safe {
			continue
		}
		cause := "option"
		if o.name == "UsePAM" {
			cause = "usepam"
		}
		v.found = append(v.found, Finding{Object: "option:" + keyword, Severity: report.SeverityMedium, Data: Data{
			Title: title(o.name+" is %s", value), Value: value, Read: read(h.shown(keyword)), Expected: o.expected, Cause: cause,
			Args: args{"option": {o.name}}}})
	}
	if v.found == nil {
		return h.sshPassed(looked...)
	}
	return v
}
