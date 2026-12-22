package users

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/platform/sshdconf"
)

// TestAccountFacts reads every account of the host, those the module does
// not manage among them, and gives no hash away.
func TestAccountFacts(t *testing.T) {
	const des = "ab" + "0123456789A"
	r := newRig(t)
	r.files[passwdFile] += `sync:x:4:65534:sync:/bin:/bin/sync
toor:x:0:0::/root:/bin/sh
old::1003:1003::/home/old:/bin/bash
guest:x:1004:1004::/home/guest:
lost:x:1005:1005::/home/lost:/bin/bash
inline:` + des + `:1006:27::/home/inline:/usr/bin/false
off:x:1007:1007::/home/off:/bin/bash
off:x:1008:0::/home/twice:/bin/bash
broken:x:1009
short:` + des + `: 0:0
nis:*NP*:1010:1010::/home/nis:/bin/bash
hash:##hash:1011:1011::/home/hash:/bin/bash
other:##hash:1012:1012::/home/other:/bin/bash
`
	r.files[shadowFile] += `sync:*:20000:0:99999:7:::
toor:$1$s4lt$md5hash:20000:0:99999:7:::
old:$6$s4lt$sha512hash:20000:0:99999:7:::
guest::20000:0:99999:
guest:*:20000:0:99999:7:::
off:!$y$j9T$0ff:20000:0:99999:7:::
short:*:20000:0:99999:7::1:
nis:$5$s4lt$sha256hash:20000:0:99999:7:::
hash:$2b$05$s4lt:20000:0:99999:7:::
other::20000:0:99999:7:::
root:*:20000:0:99999:7:::
lost:$y$j9T$s4lt:20000
`
	got, unread, err := r.module().accountFacts(today)
	if err != nil {
		t.Fatal(err)
	}
	want := []AccountFact{
		{Name: "root", Home: "/root", UID: 0, Login: true, Password: PasswordSet, Scheme: "yescrypt", Groups: []string{"root"}},
		{Name: "toor", Home: "/root", UID: 0, Login: true, Password: PasswordSet, Scheme: "md5", Groups: []string{"root"}},
		// PAM asks nothing of /etc/shadow for it, neither a password nor an expiry.
		{Name: "short", UID: 0, Login: true, Password: PasswordSet, Scheme: "des", Groups: []string{"root"},
			withoutPAM: &AccountFact{Name: "short", UID: 0, Login: true, Expired: true, Password: PasswordLocked, Groups: []string{"root"}}},
		{Name: "daemon", Home: "/usr/sbin", UID: 1, Password: PasswordLocked, Groups: []string{}},
		{Name: "sync", Home: "/bin", UID: 4, Password: PasswordLocked, Groups: []string{}},
		{Name: "svc", Home: "/var/lib/svc", UID: 998, Password: PasswordLocked, Groups: []string{"svc"}},
		{Name: "alice", Home: "/home/alice", UID: 1000, Login: true, Password: PasswordLocked, Groups: []string{"alice"}},
		{Name: "bob", Home: "/home/bob", UID: 1001, Login: true, Expired: true, Password: PasswordSet, Scheme: "yescrypt", Groups: []string{"bob", "sudo"}},
		{Name: "darkpanel", Home: "/var/lib/darkpanel", UID: 1002, Password: PasswordLocked, Groups: []string{"darkpanel"}},
		{Name: "old", Home: "/home/old", UID: 1003, Login: true, Password: PasswordNone, Groups: []string{},
			withoutPAM: &AccountFact{Name: "old", Home: "/home/old", UID: 1003, Login: true, Password: PasswordSet, Scheme: "sha512", Groups: []string{}}},
		// Without a shell the account gets /bin/sh.
		{Name: "guest", Home: "/home/guest", UID: 1004, Login: true, Password: PasswordNone, Groups: []string{}},
		{Name: "lost", Home: "/home/lost", UID: 1005, Login: true, Password: PasswordLocked, Groups: []string{}},
		{Name: "inline", Home: "/home/inline", UID: 1006, Password: PasswordSet, Scheme: "des", Groups: []string{"sudo"}},
		{Name: "off", Home: "/home/off", UID: 1007, Login: true, Password: PasswordLocked, Groups: []string{}},
		{Name: "nis", Home: "/home/nis", UID: 1010, Login: true, Password: PasswordSet, Scheme: "sha256", Groups: []string{}},
		{Name: "hash", Home: "/home/hash", UID: 1011, Login: true, Password: PasswordSet, Scheme: "bcrypt", Groups: []string{}},
		{Name: "other", Home: "/home/other", UID: 1012, Login: true, Password: PasswordLocked, Groups: []string{},
			withoutPAM: &AccountFact{Name: "other", Home: "/home/other", UID: 1012, Login: true, Password: PasswordNone, Groups: []string{}}},
		{Name: "nobody", Home: "/nonexistent", UID: 65534, Password: PasswordLocked, Groups: []string{}},
	}
	show := func(as []AccountFact) string {
		var b strings.Builder
		for _, a := range as {
			fmt.Fprintf(&b, "%+v, without PAM %+v\n", a, a.withoutPAM)
		}
		return b.String()
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("accounts\n%s\nwant\n%s", show(got), show(want))
	}
	if !slices.Equal(unread, []string{"/etc/passwd line 16", "/etc/shadow line 19"}) {
		t.Errorf("unread lines %q", unread)
	}
	for _, hash := range []string{"j9T", "s4lt", des} {
		if strings.Contains(show(got), hash) {
			t.Errorf("the accounts hold part of a password's hash: %q", hash)
		}
	}
	delete(r.files, shadowFile)
	if got, _, err := r.module().accountFacts(today); err == nil {
		t.Errorf("without /etc/shadow the accounts are %+v, want an error", got)
	}
}

func TestPasswordField(t *testing.T) {
	const salt = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	for field, want := range map[string][2]string{
		"":                       {PasswordNone, ""},
		"*":                      {PasswordLocked, ""},
		"!":                      {PasswordLocked, ""},
		"!!":                     {PasswordLocked, ""},
		"!*":                     {PasswordLocked, ""},
		"!$6$s$h":                {PasswordLocked, ""},
		"*LK*":                   {PasswordLocked, ""},
		"x":                      {PasswordLocked, ""},
		"NP":                     {PasswordLocked, ""},
		"abcdefghijkl":           {PasswordLocked, ""}, // one short of a DES hash
		"abcdefghijklm,":         {PasswordLocked, ""},
		"abcdefghijklm":          {PasswordSet, "des"},
		salt[:24]:                {PasswordSet, "des"}, // bigcrypt
		"_J9..rasmBYk8r9AiWNc":   {PasswordSet, "des"},
		"$1$salt$hash":           {PasswordSet, "md5"},
		"$md5,rounds=5000$s$$h":  {PasswordSet, "md5"},
		"$3$$8846f7eaee8fb117ad": {PasswordSet, "nt"},
		"$2a$05$hash":            {PasswordSet, "bcrypt"},
		"$2b$12$hash":            {PasswordSet, "bcrypt"},
		"$2y$12$hash":            {PasswordSet, "bcrypt"},
		"$5$salt$hash":           {PasswordSet, "sha256"},
		"$6$rounds=5000$s$h":     {PasswordSet, "sha512"},
		"$7$CU..../....salt$h":   {PasswordSet, "scrypt"},
		"$y$j9T$salt$hash":       {PasswordSet, "yescrypt"},
		"$gy$j9T$salt$hash":      {PasswordSet, "gost-yescrypt"},
		"$sha1$40000$salt$hash":  {PasswordSet, "other"},
		"$argon2id$v=19$m=1$s$h": {PasswordSet, "other"},
	} {
		if state, scheme := passwordField(field); state != want[0] || scheme != want[1] {
			t.Errorf("passwordField(%q) = %q, %q; want %q, %q", field, state, scheme, want[0], want[1])
		}
	}
}

// FuzzScheme feeds arbitrary text to the reader of the shadow file's
// password field: an account is open only with an empty field, a ! or * in
// front locks it, and a scheme is named exactly for a password that is set.
func FuzzScheme(f *testing.F) {
	for _, s := range []string{"", "*", "!$6$s$h", "$y$j9T$salt$hash", "abcdefghijklm", "_J9..rasmBYk8r9AiWNc", "$", "$1$", "x"} {
		f.Add(s)
	}
	names := []string{"yescrypt", "gost-yescrypt", "scrypt", "bcrypt", "sha512", "sha256", "md5", "des", "nt", "other"}
	f.Fuzz(func(t *testing.T, field string) {
		state, scheme := passwordField(field)
		ok := false
		switch state {
		case PasswordNone:
			ok = field == "" && scheme == ""
		case PasswordLocked:
			ok = field != "" && scheme == ""
		case PasswordSet:
			ok = !strings.HasPrefix(field, "!") && !strings.HasPrefix(field, "*") && slices.Contains(names, scheme)
		}
		if !ok {
			t.Errorf("passwordField(%q) = %q, %q", field, state, scheme)
		}
	})
}

// FuzzHostListed feeds arbitrary text to the reader of a USER@HOST entry's
// host part: the order of its parts says nothing, one more that fits takes
// nobody out, and one with a ! that fits every address takes everybody out.
func FuzzHostListed(f *testing.F) {
	for _, s := range []string{"10.8.0.0/24", "!203.0.113.0/24,*", "*,!10.0.0.0/8", "203.0.113.?", "", ",", "!", "2000::/3", "0/0", "0xcb.0.0161.001/024"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, list string) {
		parts := strings.Split(list, ",")
		slices.Reverse(parts)
		in := hostListed(list, sshdconf.Internet)
		if hostListed(strings.Join(parts, ","), sshdconf.Internet) != in {
			t.Errorf("hostListed(%q) is %v, and not the other way round", list, in)
		}
		if in && !hostListed("*,"+list, sshdconf.Internet) || hostListed(list+",!*", sshdconf.Internet) {
			t.Errorf("hostListed(%q) is %v, and wrong with one more part", list, in)
		}
	})
}

// TestSSHPasswordFromTheInternet: who gets in with a password alone, for a
// client that no rule of the host names.
func TestSSHPasswordFromTheInternet(t *testing.T) {
	const defaults = "usepam yes\npermitrootlogin without-password\npubkeyauthentication yes\npasswordauthentication yes\n" +
		"kbdinteractiveauthentication no\npermitemptypasswords no\nauthenticationmethods any\nauthorizedkeysfile " + defaultKeysFile + "\n"
	account := func(edit func(*AccountFact)) AccountFact {
		a := AccountFact{Name: "deploy", UID: 1000, Login: true, Password: PasswordSet, Scheme: "yescrypt", Groups: []string{"deploy", "sudo"}}
		if edit != nil {
			edit(&a)
		}
		return a
	}
	deploy := account(nil)
	root := account(func(a *AccountFact) { a.Name, a.UID, a.Groups = "root", 0, []string{"root"} })
	toor := account(func(a *AccountFact) { a.Name, a.UID, a.Groups = "toor", 0, []string{"root"} })
	open := account(func(a *AccountFact) { a.Password, a.Scheme = PasswordNone, "" })
	hidden := account(func(a *AccountFact) { a.Password, a.Scheme, a.withoutPAM = PasswordLocked, "", &deploy })
	password, kbd, both := []string{"password"}, []string{"keyboard-interactive"}, []string{"password", "keyboard-interactive"}
	for _, tt := range []struct {
		name string
		with string // lines in place of the defaults with their keywords, and more
		who  AccountFact
		want []string
	}{
		{"as Debian ships sshd", "", deploy, password},
		{"root as Debian ships sshd", "", root, nil},
		{"no way in", "passwordauthentication no", deploy, nil},
		{"keyboard-interactive alone", "passwordauthentication no\nkbdinteractiveauthentication yes", deploy, kbd},
		{"both ways", "kbdinteractiveauthentication yes", deploy, both},
		{"keyboard-interactive has no way to ask without PAM", "passwordauthentication no\nkbdinteractiveauthentication yes\nusepam no", deploy, nil},
		{"a password needs no PAM", "usepam no", deploy, password},
		{"root with a password", "permitrootlogin yes", root, password},
		{"a second root with a password", "permitrootlogin yes", toor, password},
		{"a second root where root needs a key", "", toor, nil},
		{"root not at all", "permitrootlogin no", root, nil},
		{"root for a command only", "permitrootlogin forced-commands-only", root, nil},
		{"a method list that asks for a key", "authenticationmethods publickey,password", deploy, nil},
		{"a second method list without a key", "authenticationmethods publickey,password password", deploy, password},
		{"a method list for both ways", "authenticationmethods password,keyboard-interactive:pam\nkbdinteractiveauthentication yes", deploy, both},
		{"a method list for a way that is off", "authenticationmethods password,keyboard-interactive", deploy, nil},
		{"every connection of the internet refused", "refuseconnection yes", deploy, nil},

		{"allowed from a private network", "allowusers deploy@10.8.0.0/24", deploy, nil},
		{"allowed from a private network, listed last", "allowusers anna\nallowusers deploy@10.8.0.0/24", deploy, nil},
		{"allowed from a private network and from everywhere", "allowusers deploy@10.8.0.0/24\nallowusers dep*", deploy, password},
		{"allowed from everywhere but the client's network", "allowusers deploy@!203.0.113.0/24,*", deploy, nil},
		{"the same the other way round", "allowusers deploy@*,!203.0.113.0/24", deploy, nil},
		{"allowed from everywhere but another network", "allowusers deploy@!10.0.0.0/8,*", deploy, password},
		{"allowed from every address", "allowusers *@*", deploy, password},
		{"allowed from every network", "allowusers deploy@0.0.0.0/0", deploy, password},
		{"allowed from the client's address", "allowusers deploy@203.0.113.1", deploy, password},
		{"allowed from every network, in short", "allowusers deploy@0/0", deploy, password},
		{"allowed from every network, with a zero too many", "allowusers deploy@0.0.0.0/00", deploy, password},
		{"allowed from the client's network, in another base", "allowusers deploy@0xCB.0.0x7100/24", deploy, password},
		{"allowed from the client's address, padded", "allowusers deploy@203.0.113.001", deploy, password},
		{"a padded address is an octal one", "allowusers deploy@0203.0.113.1", deploy, nil},
		{"an address in three parts is another one", "allowusers deploy@203.0.113", deploy, nil},
		{"allowed from every network but the client's, in short", "allowusers deploy@!203.0/16,0/0", deploy, nil},
		{"the address next to the client's, padded", "allowusers deploy@203.0.113.002", deploy, nil},
		{"five parts are no address", "allowusers deploy@203.0.113.0.1", deploy, nil},
		{"no network", "allowusers deploy@0/x", deploy, nil},
		{"no network either", "allowusers deploy@0/33", deploy, nil},
		{"root from every network, in short", "permitrootlogin yes\nallowusers root@0/0", root, password},
		{"allowed by a name only", "allowusers deploy@*.example.com", deploy, nil},
		{"allowed over IPv6 only", "allowusers deploy@2000::/3", deploy, nil},
		{"another account is allowed", "allowusers anna", deploy, nil},
		{"a name with an @ in it", "allowusers deploy@corp@203.0.113.0/24", account(func(a *AccountFact) { a.Name = "deploy@corp" }), password},
		{"denied from the client's network", "denyusers *@203.0.113.*", deploy, nil},
		{"denied from another network", "denyusers *@10.0.0.0/8", deploy, password},
		{"denied from every network, in short", "denyusers deploy@0/0", deploy, nil},
		{"denied", "denyusers dep?oy", deploy, nil},
		{"denied beats allowed", "denyusers deploy@203.0.113.0/24\nallowusers deploy", deploy, nil},
		{"an ! before a name is part of the name", "denyusers !deploy", deploy, password},
		{"in an allowed group", "allowgroups sudo", deploy, password},
		{"in no allowed group", "allowgroups ssh wheel", deploy, nil},
		{"in a denied group", "denygroups su*", deploy, nil},
		{"in no group, where another one is denied", "denygroups ops", account(func(a *AccountFact) { a.Groups = nil }), nil},
		{"in no group, where none is denied", "", account(func(a *AccountFact) { a.Groups = nil }), password},
		{"root from a private network", "permitrootlogin yes\nallowusers root@10.0.0.0/8", root, nil},

		{"a locked password", "", account(func(a *AccountFact) { a.Password, a.Scheme = PasswordLocked, "" }), nil},
		{"no password", "", open, nil},
		{"no password, and sshd takes that", "permitemptypasswords yes", open, password},
		{"sshd asks for nothing", "authenticationmethods none\npermitemptypasswords yes", open, password},
		{"sshd asks for nothing, then for a password", "authenticationmethods none,password\npermitemptypasswords yes", open, password},
		{"sshd asks for nothing, then for a key", "authenticationmethods none,publickey\npermitemptypasswords yes", open, nil},
		{"sshd asks for nothing, but takes no empty password", "authenticationmethods none", open, nil},
		{"sshd asks for nothing, but takes no password", "authenticationmethods none\npermitemptypasswords yes\npasswordauthentication no", open, nil},
		{"sshd asks for nothing, and the account has a password", "authenticationmethods none\npermitemptypasswords yes", deploy, nil},
		{"an expired account", "", account(func(a *AccountFact) { a.Expired = true }), nil},
		{"no login shell", "", account(func(a *AccountFact) { a.Login = false }), nil},
		{"a password that only sshd without PAM knows", "usepam no", hidden, password},
		{"a password that only sshd without PAM knows, with PAM", "usepam yes", hidden, nil},
	} {
		s := sshdconf.Parse([]byte(defaults))
		with := sshdconf.Parse([]byte(tt.with))
		for keyword, values := range with {
			s[keyword] = values
		}
		if got := SSHPassword(s, tt.who); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %s gets in with %q, want %q", tt.name, tt.who.Name, got, tt.want)
		}
	}
}

// TestSSHPasswordOfAMatchBlock: the settings for a connection tell apart who
// gets in only because of a Match block, which the files alone do not show.
func TestSSHPasswordOfAMatchBlock(t *testing.T) {
	deploy := AccountFact{Name: "deploy", UID: 1000, Login: true, Password: PasswordSet}
	files := sshdconf.Parse([]byte("usepam yes\npasswordauthentication no\n"))
	conn := sshdconf.Parse([]byte("usepam yes\npasswordauthentication yes\n"))
	if got := SSHPassword(files, deploy); len(got) != 0 {
		t.Errorf("by the files alone deploy gets in with %q", got)
	}
	if got := SSHPassword(conn, deploy); !slices.Equal(got, []string{"password"}) {
		t.Errorf("with the block that fits the connection deploy gets in with %q", got)
	}
}
