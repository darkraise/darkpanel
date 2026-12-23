package facts

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/modules/users"
	"github.com/darkraise/darkpanel/internal/platform/netstat"
)

// sudoHost is web-1 with the accounts root, deploy, who is in ops, and other.
// /etc/sudoers is Debian's, without its comments.
func sudoHost(t *testing.T) *fakeHost {
	h := newHost(t)
	h.file("/usr/bin/sudo", 0, 0, 0o4755, "")
	h.root("/etc/sudoers", "Defaults\tenv_reset\nDefaults\tsecure_path=\"/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\"\nDefaults\tuse_pty\n\n"+
		"# User privilege specification\nroot\tALL=(ALL:ALL) ALL\n%sudo   ALL=(ALL:ALL) ALL\n@includedir /etc/sudoers.d\n")
	h.dir("/etc/sudoers.d", 0, 0, 0o755)
	h.accounts = []users.AccountFact{
		{Name: "root", Groups: []string{"root"}}, {Name: "deploy", UID: 1000, Groups: []string{"deploy", "ops"}}, {Name: "other", UID: 1001, Groups: []string{"other", "sudo"}},
	}
	h.groups = map[int]string{0: "root", 27: "sudo", 1000: "deploy", 1100: "ops"}
	h.ifaces = []netstat.Interface{{Name: "lo", Loopback: true, Addrs: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/8")}},
		{Name: "eth0", Addrs: []netip.Prefix{netip.MustParsePrefix("192.0.2.10/24")}}}
	return h
}

// What sudo does when deploy runs a command as root.
const (
	root  = "root"  // it runs it and asks for nothing
	asked = "asked" // it asks for a password
	none  = "none"  // it refuses
)

// sudoCases are files of rules with what the classic sudo makes of them. Each
// was tried with that of Debian 12 and 13 and Ubuntu 22.04, 24.04 and 26.04.
var sudoCases = []struct {
	what  string
	files string // the name of a file in sudoers.d and its lines, each after the other, split by |
	want  string // of the above, with " partly" where the reader cannot follow all of it
}{
	{"every command", "10|deploy ALL=(ALL) NOPASSWD: ALL", root},
	{"any group too", "10|deploy ALL=(ALL:ALL) NOPASSWD: ALL", root},
	{"no runas", "10|deploy ALL=NOPASSWD: ALL", root},
	{"another runas", "10|deploy ALL=(www-data) NOPASSWD: ALL", none},
	{"root among others", "10|deploy ALL=(www-data,root) NOPASSWD: ALL", root},
	{"root by its id", "10|deploy ALL=(#0) NOPASSWD: ALL", root},
	{"another group alone", "10|deploy ALL=(:ops) NOPASSWD: ALL", none},
	{"everybody but root", "10|deploy ALL=(ALL,!root) NOPASSWD: ALL", none},
	{"taken back later", "10|deploy ALL=(ALL) NOPASSWD: ALL|20|deploy ALL=(ALL) PASSWD: ALL", asked},
	{"given later", "10|deploy ALL=(ALL) ALL|20|deploy ALL=(ALL) NOPASSWD: ALL", root},
	{"taken back for another runas", "10|deploy ALL=(ALL) NOPASSWD: ALL|20|deploy ALL=(www-data) PASSWD: ALL", root},
	{"taken back for one command", "10|deploy ALL=(ALL) NOPASSWD: ALL|20|deploy ALL=(ALL) PASSWD: /usr/bin/vi", root},
	{"one command", "10|deploy ALL=(ALL) NOPASSWD: /usr/bin/systemctl restart app", none},
	{"a group", "10|%ops ALL=(ALL) NOPASSWD: ALL", root},
	{"the primary group", "10|%deploy ALL=(ALL) NOPASSWD: ALL", root},
	{"a group, then the user with a password", "10|%ops ALL=(ALL) NOPASSWD: ALL|20|deploy ALL=(ALL) ALL", asked},
	{"the user, then a group with a password", "10|deploy ALL=(ALL) NOPASSWD: ALL|20|%ops ALL=(ALL) ALL", asked},
	{"the user's id", "10|#1000 ALL=(ALL) NOPASSWD: ALL", root},
	{"a user alias", "10|User_Alias OPS = deploy, other|OPS ALL=(ALL) NOPASSWD: ALL", root},
	{"a command alias of ALL", "10|Cmnd_Alias EVERY = ALL|deploy ALL=(ALL) NOPASSWD: EVERY", root},
	{"every command but one", "10|deploy ALL=(ALL) NOPASSWD: ALL, !/usr/bin/su", root},
	{"a tag carries over", "10|deploy ALL=(ALL) NOPASSWD: /usr/bin/true, ALL", root},
	{"until another tag", "10|deploy ALL=(ALL) NOPASSWD: /usr/bin/true, PASSWD: ALL", asked},
	{"!authenticate for all", "10|Defaults !authenticate|deploy ALL=(ALL) ALL", root},
	{"!authenticate for the user", "10|Defaults:deploy !authenticate|deploy ALL=(ALL) ALL", root},
	{"!authenticate for another", "10|Defaults:other !authenticate|deploy ALL=(ALL) ALL", asked},
	{"!authenticate, but a tag", "10|Defaults !authenticate|deploy ALL=(ALL) PASSWD: ALL", asked},
	{"another host", "10|deploy otherhost=(ALL) NOPASSWD: ALL", none},
	{"everybody but the user", "10|ALL,!deploy ALL=(ALL) NOPASSWD: ALL", none},
	{"a file name with a dot", "10.conf|deploy ALL=(ALL) NOPASSWD: ALL", none},
	{"a file name with a tilde", "10~|deploy ALL=(ALL) NOPASSWD: ALL", none},
	{"a line that goes on", "10|deploy ALL=(ALL) \\\n NOPASSWD: ALL", root},
	{"a line that ends in two backslashes", "10|deploy ALL=NOPASSWD: /bin/a x\\\\\ndeploy ALL=NOPASSWD: ALL", root},
	{"a line that goes on behind two backslashes", "10|deploy ALL=NOPASSWD: /bin/a x\\\\\\\n, ALL", root},
	{"a line that goes on behind a blank", "10|deploy ALL=(ALL) \\ \n NOPASSWD: ALL", root},
	{"a file with a mistake beside a good one", "10|deploy ALL=(ALL) NOPASSWD: ALL|20|deploy ALL=(ALL NOPASSWD ALL", root + " partly"},

	{"the order of a list decides", "10|!deploy, ALL ALL=(ALL) NOPASSWD: ALL", root},
	{"!authenticate for a group", "10|Defaults:%ops !authenticate|deploy ALL=(ALL) ALL", root},
	{"!authenticate for a user of a group's rule", "10|Defaults:deploy !authenticate|%ops ALL=(ALL) ALL", root},
	{"!authenticate taken back", "10|Defaults !authenticate|Defaults authenticate|deploy ALL=(ALL) ALL", asked},
	{"!authenticate for this host", "10|Defaults@web-1 !authenticate, !lecture|deploy ALL=(ALL) ALL", root},
	{"!authenticate for another host", "10|Defaults@web-2 !authenticate|deploy ALL=(ALL) ALL", asked},
	{"!authenticate for commands as root", "10|Defaults>root !authenticate|deploy ALL=(ALL) ALL", root},
	{"!authenticate for one command", "10|Defaults!/usr/bin/vi !authenticate|deploy ALL=(ALL) ALL", asked},
	{"a runas carries over", "10|deploy ALL=(www-data) NOPASSWD: /bin/a, ALL", none},
	{"a runas of its own", "10|deploy ALL=(www-data) NOPASSWD: /bin/a, (root) ALL", root},
	{"a runas alias", "10|Runas_Alias OP = root, www-data|deploy ALL=(OP) NOPASSWD: ALL", root},
	{"a host alias, in small letters", "10|Host_Alias WEB = WEB-1, web-2 : DB = db-1|deploy WEB=(ALL) NOPASSWD: ALL", root},
	{"a pattern of hosts", "10|deploy web-*=(ALL) NOPASSWD: ALL", root},
	{"every host but this one", "10|deploy ALL,!web-1=(ALL) NOPASSWD: ALL", none},
	{"this host's network", "10|deploy 192.0.2.0/24=(ALL) NOPASSWD: ALL", root},
	{"this host's network with a mask", "10|deploy 192.0.2.0/255.255.255.0=(ALL) NOPASSWD: ALL", root},
	{"this host's network without a size", "10|deploy 192.0.2.0=NOPASSWD: ALL", root},
	{"another network", "10|deploy 198.51.100.0/24, 127.0.0.1=(ALL) NOPASSWD: ALL", none},
	{"the second host of a line", "10|deploy db-1=ALL : web-1=(ALL) NOPASSWD: ALL", root},
	{"an alias of nobody in particular", "10|User_Alias OPS = ALL, !deploy|OPS ALL=NOPASSWD: ALL", none},
	{"an alias turned round", "10|User_Alias OPS = ALL, !deploy|!OPS ALL=NOPASSWD: ALL", root},
	{"an alias defined after its use", "10|OPS ALL=NOPASSWD: ALL|User_Alias OPS = deploy", root},
	// Here sudo refuses, and the rule reads as one that asks.
	{"no command at all", "10|deploy ALL=NOPASSWD: ALL|deploy ALL=NOPASSWD: ALL, !ALL", asked},
	{"tags and options", "10|deploy ALL=(ALL) CWD=* TIMEOUT=5m NOEXEC: SETENV:NOPASSWD : ALL # a comment", root},
	{"arguments with special characters", `10|deploy ALL=(ALL) NOPASSWD: /bin/a b\,c\:d \=e "f g" (h) !i, sudoedit /etc/x, ALL`, root},
	{"digests", "10|deploy ALL=NOPASSWD: sha256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU= /bin/a, ALL", root},
	{"a digest limits ALL", "10|deploy ALL=NOPASSWD: sha256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU= ALL", none},
	{"a comma at the end", "10|deploy ALL=NOPASSWD: /bin/a, ALL,", none + " partly"},
	{"a word behind ALL", "10|deploy ALL=NOPASSWD: ALL extra", none + " partly"},
	{"a command without its path", "10|deploy ALL=NOPASSWD: ls, ALL", none + " partly"},
	{"an empty runas", "10|deploy ALL=()NOPASSWD:ALL", none},
	{"a runas with a colon and no group", "10|deploy ALL=(root:) NOPASSWD: ALL", none + " partly"},
	{"users and groups as runas", "10|deploy,root ALL=(root:root,adm)NOPASSWD:ALL", root},
	{"the last of two tags", "10|deploy ALL=PASSWD:NOPASSWD: ALL", root},
	{"everybody but root himself", "10|!root ALL=NOPASSWD: ALL", none},
	{"two exclamation marks", "10|!!deploy ALL=NOPASSWD: ALL", root},
	{"a comment behind ALL", "10|deploy ALL=NOPASSWD: ALL#comment", root},
	{"a comment that ends in a backslash", "10|# comment \\\ndeploy ALL=NOPASSWD: ALL # another \\\nother ALL=ALL", root},
	{"a commented rule", "10|#deploy ALL=NOPASSWD: ALL", none},
	{"!authenticate for some users", "10|Defaults: deploy,root !authenticate|deploy ALL=ALL", root},
	{"!authenticate in quotes", "10|Defaults env_keep += \"A B, !authenticate\"|deploy ALL=ALL", asked},
	{"!!authenticate", "10|Defaults !authenticate|Defaults !!authenticate|deploy ALL=ALL", asked},
	{"!authenticate in a line with a mistake", "10|Defaults !authenticate lecture|deploy ALL=ALL", asked + " partly"},
	{"!authenticate before a comma at the end", "10|Defaults !authenticate,|deploy ALL=ALL", asked + " partly"},
	{"authenticate with a value", "10|Defaults !authenticate|Defaults authenticate=yes|deploy ALL=ALL", root},
	{"!authenticate, but not for commands as root", "10|Defaults:deploy !authenticate|Defaults>root authenticate|deploy ALL=ALL", asked},
	{"!authenticate for commands as root, but not for the user", "10|Defaults>root !authenticate|Defaults:deploy authenticate|deploy ALL=ALL", asked},
	{"!authenticate, but not for any command", "10|Defaults!ALL authenticate|Defaults !authenticate|deploy ALL=ALL", asked},
	{"!authenticate for every command", "10|Defaults!ALL !authenticate|deploy ALL=ALL", root},
	{"!authenticate for a list of commands", "10|Defaults!/usr/bin/vi, ALL !authenticate|deploy ALL=ALL", root},
	{"two aliases of one name", "10|User_Alias OPS = root|User_Alias OPS = deploy|OPS ALL=NOPASSWD: ALL", none},
	{"an alias in an alias", "10|User_Alias OPS = deploy, NOT|User_Alias NOT = !deploy|OPS ALL=NOPASSWD: ALL", none},
	{"an alias that names itself", "10|User_Alias OPS = OPS, deploy|OPS ALL=NOPASSWD: ALL", root + " partly"},
	{"a command alias turned round", "10|Cmnd_Alias NOTHING = !ALL|deploy ALL=NOPASSWD: !NOTHING", root},
	{"a host alias turned round", "10|Host_Alias NOWHERE = !ALL|deploy !NOWHERE=NOPASSWD: ALL", root},
	{"a runas alias turned round", "10|Runas_Alias OTHERS = ALL, !root|deploy ALL=(!OTHERS) NOPASSWD: ALL", root},
	{"the group root as runas", "10|deploy ALL=(%root) NOPASSWD: ALL", root},
	{"the word ALL as an alias", "10|User_Alias ALL = root|ALL ALL=NOPASSWD: ALL", root + " partly"},
	{"a quoted name", `10|"deploy" ALL=(ALL) NOPASSWD: ALL`, root},
	{"an escaped name", `10|de\ploy ALL=(ALL) NOPASSWD: ALL`, root},
	{"a group by its id", "10|%#1100 ALL=NOPASSWD: ALL", root},
	{"a list across a line's end", "10|other, \\\n deploy \\\n ALL=NOPASSWD: ALL", root},
	{"a user in capitals", "10|DEPLOY ALL=NOPASSWD: ALL", root},
	{"a group in capitals", "10|%Ops ALL=NOPASSWD: ALL", root},

	{"a netgroup", "10|+admins ALL=NOPASSWD: ALL", none + " partly"},
	{"a netgroup beside the user", "10|+admins, deploy ALL=NOPASSWD: ALL", root + " partly"},
	{"a group from elsewhere", `10|%:DOMAIN\\ops ALL=NOPASSWD: ALL`, none + " partly"},
	{"a netgroup of hosts", "10|deploy +web=NOPASSWD: ALL", none + " partly"},
	{"a rule that ends some day", "10|deploy ALL=NOTAFTER=20270101000000Z NOPASSWD: ALL", none + " partly"},
	{"a group that sudo asks for nothing", "10|Defaults exempt_group=ops|deploy ALL=PASSWD: ALL", root},
	{"such a group for another user", "10|Defaults:other exempt_group=ops|deploy ALL=ALL", asked},
	{"such a group on another host", "10|Defaults@db-1 exempt_group=ops|deploy ALL=ALL", asked},
	{"such a group for one command", "10|Defaults!/usr/bin/vi exempt_group=ops|deploy ALL=ALL", asked},
	{"such a group for commands as another user", "10|Defaults>www-data exempt_group=ops|deploy ALL=ALL", asked},
	{"such a group for the user", "10|Defaults:deploy exempt_group=ops|deploy ALL=ALL", root},
	{"such a group on this host", "10|Defaults@web-1 exempt_group=ops|deploy ALL=ALL", root},
	{"such a group for every command", "10|Defaults!ALL exempt_group=ops|deploy ALL=ALL", root},
	{"such a group for commands as root", "10|Defaults>root exempt_group=ops|deploy ALL=ALL", root},
	{"such a group taken back for the user", "10|Defaults exempt_group=ops|Defaults:deploy !exempt_group|deploy ALL=ALL", asked},
	{"such a group by its id", "10|Defaults exempt_group=\\#1100|deploy ALL=ALL", root},
	{"such a group in capitals", "10|Defaults exempt_group=OPS|deploy ALL=ALL", root},
	{"such a group added to another", "10|Defaults exempt_group += ops|deploy ALL=ALL", asked},
	{"such a group behind a setting that nobody knows", "10|Defaults nonsense=3, exempt_group=ops|deploy ALL=ALL", root},
	{"such a group by its id, which begins a comment", "10|Defaults exempt_group=#1100|deploy ALL=ALL", asked + " partly"},
	{"another account than root by default", "10|Defaults runas_default=www-data|deploy ALL=NOPASSWD: ALL", none},
	{"such an account for another user", "10|Defaults:other runas_default=www-data|deploy ALL=NOPASSWD: ALL", root},
	{"such an account for another user of the rule", "10|Defaults:other runas_default=www-data|ALL ALL=NOPASSWD: ALL", root},
	{"such an account on another host", "10|Defaults@db-1 runas_default=www-data|deploy ALL=NOPASSWD: ALL", root},
	{"such an account for one command", "10|Defaults!/usr/bin/vi runas_default=www-data|deploy ALL=NOPASSWD: ALL", root},
	{"such an account for commands as another user", "10|Defaults>www-data runas_default=www-data|deploy ALL=NOPASSWD: ALL", root},
	{"such an account for the user", "10|Defaults:deploy runas_default=www-data|deploy ALL=NOPASSWD: ALL", none},
	{"such an account for the user of a group's rule", "10|Defaults:deploy runas_default=www-data|%ops ALL=NOPASSWD: ALL", none},
	{"such an account for the user, and an older rule", "10|Defaults:deploy runas_default=www-data|deploy ALL=(ALL) NOPASSWD: ALL|%ops ALL=ALL", root},
	{"such an account on this host", "10|Defaults@web-1 runas_default=www-data|deploy ALL=NOPASSWD: ALL", none},
	{"such an account for every command", "10|Defaults!ALL runas_default=www-data|deploy ALL=NOPASSWD: ALL", none},
	{"such an account for commands as root", "10|Defaults>root runas_default=www-data|deploy ALL=NOPASSWD: ALL", none},
	{"such an account, but root for the user", "10|Defaults runas_default=www-data|Defaults:deploy runas_default=root|%ops ALL=NOPASSWD: ALL", root},
	{"root by default, by its id", "10|Defaults runas_default=\\#0|deploy ALL=NOPASSWD: ALL", root},
	{"no account at all, which sudo passes over", "10|Defaults !runas_default|deploy ALL=NOPASSWD: ALL", root},
	{"such an account taken back, which sudo does not do", "10|Defaults runas_default=www-data|Defaults !runas_default|deploy ALL=NOPASSWD: ALL", none},
	{"a group by default, which nobody can become", "10|Defaults runas_default=%root|deploy ALL=NOPASSWD: ALL", none},
	{"root by default, in capitals", "10|Defaults runas_default=ROOT|deploy ALL=NOPASSWD: ALL", root},
}

// answer is what the rules of files, written as in sudoCases, let deploy do.
func (h *fakeHost) sudoAnswer(files string) (string, Facts) {
	h.t.Helper()
	name := ""
	for _, p := range strings.Split(files, "|") {
		if strings.Trim(p, "0123456789") == "" || strings.HasPrefix(p, "10.") || p == "10~" {
			name = "/etc/sudoers.d/" + p
			h.file(name, 0, 0, 0o440, "")
			continue
		}
		n := h.nodes[name]
		n.text += p + "\n"
		h.nodes[name] = n
	}
	f, got := h.read(PartSudo, testEnv(h.t), Input{})
	is := none
	for _, rule := range f.Sudo {
		if len(rule.Who) == 0 || rule.File != sudoersFile && rule.File != sudoersRS && !strings.HasPrefix(rule.File, "/etc/sudoers.d/") {
			h.t.Errorf("%s: the rule %+v", files, rule)
		}
		if names(rule.Who, h.accounts[1]) {
			if is = root; rule.Password {
				is = asked
			}
		}
	}
	if len(got.missed) > 0 {
		is += " partly"
	}
	return is, f
}

func TestSudoers(t *testing.T) {
	for _, c := range sudoCases {
		if is, f := sudoHost(t).sudoAnswer(c.files); is != c.want {
			t.Errorf("%s: %s, want %s; rules %+v, failed %+v", c.what, is, c.want, f.Sudo, f.Failed)
		}
	}
}

// Where sudo-rs is the only sudo, what it does not know does nothing. Each
// case was tried with that of Ubuntu 26.04.
func TestSudoersOfSudoRS(t *testing.T) {
	for _, c := range []struct{ what, files, want string }{
		{"every command", "10|deploy ALL=(ALL) NOPASSWD: ALL", root},
		{"!authenticate for all", "10|Defaults !authenticate|deploy ALL=(ALL) ALL", asked},
		{"an exempt group", "10|Defaults exempt_group=ops|deploy ALL=(ALL) ALL", asked},
		{"another default account", "10|Defaults runas_default=www-data|deploy ALL=NOPASSWD: ALL", root},
		{"a user in capitals", "10|DEPLOY ALL=NOPASSWD: ALL", none},
		{"this host", "10|deploy web-1=NOPASSWD: ALL", root},
		{"a pattern of hosts", "10|deploy web-*=NOPASSWD: ALL", none},
		{"this host's network", "10|deploy 192.0.2.0/24=NOPASSWD: ALL", none},
		{"a runas with a colon and no group", "10|deploy ALL=(root:) NOPASSWD: ALL", root},
		// It leaves out a line with a form that it does not know.
		{"a pattern among the hosts", "10|deploy ALL,web-*=NOPASSWD: ALL", none},
		{"a network among the hosts", "10|deploy ALL,192.0.2.0/24=NOPASSWD: ALL", none},
		{"a pattern in an alias of hosts", "10|Host_Alias WEB = web-1, web-*|deploy WEB=NOPASSWD: ALL", root},
		{"a network in an alias of hosts", "10|Host_Alias WEB = ALL, 192.0.2.0/24|deploy WEB=NOPASSWD: ALL", none},
		{"a netgroup among the users", "10|deploy,+admins ALL=NOPASSWD: ALL", none},
		{"a digest", "10|deploy ALL=NOPASSWD: sha256:47DEQpj8HBSa+/TImW+5JCeuQeRkm5NMpJWZG3hSuFU= /bin/a, ALL", none},
		{"a regular expression", "10|deploy ALL=NOPASSWD: ^/bin/a$, ALL", none},
		{"a rule that ends some day", "10|deploy ALL=NOTAFTER=20300101000000Z NOPASSWD: ALL", none},
		{"another option", "10|deploy ALL=NOPASSWD: ALL|deploy ALL=TIMEOUT=5m PASSWD: ALL", root},
		{"another tag", "10|deploy ALL=NOPASSWD: ALL|deploy ALL=INTERCEPT: PASSWD: ALL", root},
		{"that tag turned round", "10|deploy ALL=NOINTERCEPT: NOPASSWD: ALL", root},
	} {
		h := sudoHost(t)
		h.file(sudoRS, 0, 0, 0o4755, "")
		h.link("/usr/bin/sudo", "/etc/alternatives/sudo")
		h.link("/etc/alternatives/sudo", sudoRS)
		if is, _ := h.sudoAnswer(c.files); is != c.want {
			t.Errorf("%s: %s, want %s", c.what, is, c.want)
		}
	}
}

// Everybody can start both programs where both are installed. Each goes by a
// file and by rules of its own, and an account gets what the more generous one
// allows it.
func TestBothSudos(t *testing.T) {
	const free, asks = "deploy ALL=(ALL) NOPASSWD: ALL\n", "deploy ALL=(ALL) ALL\n"
	for _, c := range []struct {
		what, files, rs string // rs is /etc/sudoers-rs, which is not there when it is empty
		want            string
		rules           int
	}{
		{"one file, which both read alike", "10|" + free, "", root, 3},
		{"one file with what sudo-rs does not know", "10|Defaults !authenticate|deploy ALL=(ALL) ALL", "", root, 3},
		{"one file with a rule that is for root in sudo-rs alone", "10|Defaults runas_default=www-data|deploy ALL=NOPASSWD: ALL", "", root, 3},
		{"a rule for the classic sudo alone", "10|" + free, "%sudo ALL=(ALL:ALL) ALL\n", root, 3},
		{"a rule for sudo-rs alone", "10|other ALL=ALL", free, root, 4},
		{"sudo-rs asks for a password", "10|" + free, asks, root, 3},
		{"the classic sudo asks for a password", "10|" + asks, free, root, 4},
		{"both ask for a password", "10|" + asks, asks, asked, 3},
		{"neither has a rule", "10|other ALL=ALL", "other ALL=ALL\n", none, 3},
	} {
		h := sudoHost(t)
		h.file(sudoRS, 0, 0, 0o4755, "")
		h.link("/usr/bin/sudo", sudoRS)
		h.file("/usr/bin/sudo.ws", 0, 0, 0o4755, "")
		if c.rs != "" {
			h.root(sudoersRS, c.rs)
		}
		if is, f := h.sudoAnswer(c.files); is != c.want || len(f.Sudo) != c.rules {
			t.Errorf("%s: %s, want %s and %d rules; rules %+v", c.what, is, c.want, c.rules, f.Sudo)
		}
	}
}

// What leaves the host names whom a rule is for as the file does, and where
// it stands; what could not be followed is named by its line alone.
func TestSudoRules(t *testing.T) {
	h := sudoHost(t)
	h.root("/etc/sudoers.d/90-cloud", "# made by cloud-init\nUser_Alias OPS = %ops, !#1001\nALL, !OPS, anna ALL=(ALL) NOPASSWD:ALL\ndeploy ALL=(ALL NOPASSWD: /bin/x --password hunter2\n")
	h.root("/etc/sudoers.d/95-more", "@include ../more/%h.rules\n#include \"/etc/more/not there\"\n")
	h.root("/etc/more/web-1.rules", "Defaults:deploy !authenticate\n%sudo, deploy ALL=ALL\n")
	f, got := h.read(PartSudo, testEnv(t), Input{})
	want := []SudoRule{
		{Who: []string{"root"}, File: "/etc/sudoers", Password: true},
		{Who: []string{"%sudo"}, File: "/etc/sudoers", Password: true},
		{Who: []string{"ALL", "!%ops", "#1001", "anna"}, File: "/etc/sudoers.d/90-cloud"},
		{Who: []string{"%sudo", "deploy"}, File: "/etc/more/web-1.rules", Password: true},
		{Who: []string{"deploy"}, File: "/etc/more/web-1.rules"},
	}
	if fmt.Sprint(f.Sudo) != fmt.Sprint(want) {
		t.Errorf("rules\n%+v\nwant\n%+v", f.Sudo, want)
	}
	if want := []string{"/etc/sudoers.d/90-cloud line 4 could not be followed"}; !slices.Equal(got.missed, want) {
		t.Errorf("missed %q, want %q", got.missed, want)
	}
}

// Where Defaults make a rule without a runas list one about another account for
// some, the rule leaves those out, and names nobody that it does not name in
// the file.
func TestSudoRunasDefault(t *testing.T) {
	for _, c := range []struct{ defaults, rule, want string }{
		{"Defaults:other runas_default=www-data", "ALL", "[ALL !other]"},
		{"Defaults:other runas_default=www-data", "%ops", "[%ops]"},
		{"Defaults runas_default=www-data\nDefaults:other runas_default=root", "ALL", "[other]"},
		{"Defaults runas_default=www-data\nDefaults:other runas_default=root", "deploy", ""},
	} {
		h := sudoHost(t)
		h.root("/etc/sudoers", c.defaults+"\n"+c.rule+" ALL=NOPASSWD: ALL\n")
		f, _ := h.read(PartSudo, testEnv(t), Input{})
		got := ""
		for _, r := range f.Sudo {
			got += fmt.Sprint(r.Who)
		}
		if got != c.want {
			t.Errorf("%s, a rule for %s: it is for %s, want %s", c.defaults, c.rule, got, c.want)
		}
	}
}

// Aliases that name each other again and again would never come to an end.
func TestAliasesAreLimited(t *testing.T) {
	text := ""
	for i := range 6 {
		next := fmt.Sprintf("A%d", i+1)
		text += fmt.Sprintf("User_Alias A%d = %s\n", i, strings.Join(slices.Repeat([]string{next}, 10), ", "))
	}
	h := sudoHost(t)
	h.root("/etc/sudoers.d/10", text+"User_Alias A6 = deploy\nA0 ALL=NOPASSWD: ALL\n")
	if _, got := h.read(PartSudo, testEnv(t), Input{}); !slices.Equal(got.missed, []string{"/etc/sudoers.d/10 line 8 could not be followed"}) {
		t.Errorf("a million names in one alias: missed %q", got.missed)
	}
}

func TestSudoersFiles(t *testing.T) {
	h := newHost(t)
	if f, got := h.read(PartSudo, testEnv(t), Input{}); len(f.Sudo) != 0 || len(got.missed) != 0 {
		t.Errorf("without sudo: %+v, missed %q", f.Sudo, got.missed)
	}
	h = sudoHost(t)
	delete(h.nodes, "/usr/bin/sudo")
	if f, got := h.read(PartSudo, testEnv(t), Input{}); len(f.Sudo) != 0 || len(got.missed) != 0 {
		t.Errorf("without the program: %+v, missed %q", f.Sudo, got.missed)
	}
	h = sudoHost(t)
	h.root(sudoersRS, "deploy ALL=(ALL) NOPASSWD: ALL\n")
	if f, _ := h.read(PartSudo, testEnv(t), Input{}); len(f.Sudo) != 2 || f.Sudo[0].File != sudoersFile {
		t.Errorf("the classic sudo: rules %+v, want those of %s alone", f.Sudo, sudoersFile)
	}
	delete(h.nodes, "/usr/bin/sudo")
	h.file(sudoRS, 0, 0, 0o4755, "")
	if f, _ := h.read(PartSudo, testEnv(t), Input{}); len(f.Sudo) != 1 || f.Sudo[0].File != sudoersRS {
		t.Errorf("sudo-rs: rules %+v, want those of %s alone", f.Sudo, sudoersRS)
	}
	h = sudoHost(t)
	h.root("/etc/sudoers.d/loop", "@include loop\ndeploy ALL=NOPASSWD: ALL\n")
	if f, got := h.read(PartSudo, testEnv(t), Input{}); len(f.Sudo) != 3 || !slices.Equal(got.missed, []string{"/etc/sudoers.d/loop line 1 could not be followed"}) {
		t.Errorf("a file that includes itself: %d rules, missed %q", len(f.Sudo), got.missed)
	}
	h = sudoHost(t)
	for i := range maxSudoers + 5 {
		h.root(fmt.Sprintf("/etc/sudoers.d/%03d", i), "deploy ALL=NOPASSWD: ALL\n")
	}
	if f, got := h.read(PartSudo, testEnv(t), Input{}); len(f.Sudo) != 2+maxSudoers-1 || !got.cut {
		t.Errorf("%d files: %d rules, cut %t", maxSudoers+5, len(f.Sudo), got.cut)
	}
	h = sudoHost(t)
	h.root("/etc/sudoers.d/large", strings.Repeat("#", maxSmall+1))
	if _, got := h.read(PartSudo, testEnv(t), Input{}); len(got.missed) != 1 || !strings.Contains(got.missed[0], "/etc/sudoers.d/large") {
		t.Errorf("a file of more than 256 KiB: missed %q", got.missed)
	}
}

func FuzzSudoers(f *testing.F) {
	for _, line := range []string{
		"deploy ALL=(ALL:ALL) NOPASSWD: ALL", "%ops, !#1000 web-1,10.0.0.0/8 = (root) NOPASSWD: /bin/a b\\,c, !ALL : ALL = ALL",
		"User_Alias A = B : B = A\nA ALL=ALL\n!A ALL=ALL", "Cmnd_Alias X = ALL, !X\ndeploy ALL = X", "Defaults:deploy,%ops !authenticate, env_keep += \"A B\"",
		"Defaults>root !authenticate\nDefaults!ALL !authenticate\nDefaults@web-1 authenticate", "@includedir /etc/sudoers.d\n#include \"a b\"\\\n", "\"%a b\" ALL=(\"x y\":z) CWD=/ sha224:x ALL#",
	} {
		f.Add([]byte(line))
	}
	f.Fuzz(func(t *testing.T, text []byte) {
		if net, ok := network(string(text)); ok && net != net.Masked() {
			t.Errorf("the network %s", net)
		}
		h := sudoHost(t)
		h.root("/etc/sudoers", string(text))
		facts, _ := h.read(PartSudo, testEnv(t), Input{})
		for _, r := range facts.Sudo {
			if len(r.Who) == 0 || slices.Contains(r.Who, "") || slices.Contains(r.Who, "!") {
				t.Errorf("a rule for %q in %s", r.Who, r.File)
			}
			for _, who := range r.Who {
				if strings.HasPrefix(who, "!!") || strings.Contains(who, "\n") {
					t.Errorf("a rule for %q in %s", r.Who, r.File)
				}
			}
		}
	})
}
