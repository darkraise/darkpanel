package rules

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

// everyModule are the modules whose pages carry out a remedy.
var everyModule = []string{"users", "fail2ban", "system", "firewall", "docker", "services", "tuning"}

// sound fails for what no judgement may hold, whatever a host has answered.
func sound(t testing.TB, j Judgement) {
	t.Helper()
	checks := Checks()
	if len(j.Outcomes) != len(checks) {
		t.Fatalf("%d outcomes of %d checks", len(j.Outcomes), len(checks))
	}
	for i, o := range j.Outcomes {
		if o.ID != checks[i].ID {
			t.Fatalf("outcome %d is of %s, want %s", i, o.ID, checks[i].ID)
		}
		got, ok := o.Show(Host{ID: "h1"})
		plain(t, o.ID+": reason", got.Reason, 600)
		private, _ := o.Show(Host{ID: "h1", Admin: true})
		plain(t, o.ID+": reason for admins", private.Reason, 600)
		plain(t, o.ID+": read", got.Read, maxRead)
		if !ok || got.Title == "" || got.Expected == "" || got.Why == "" {
			t.Errorf("%s has no texts: %+v", o.ID, got)
		}
		whole := map[string]bool{
			report.OutcomePassed:        got.Reason == "" && got.Read != "" && len(o.Findings) == 0,
			report.OutcomeFinding:       got.Read == "" && len(o.Findings) > 0,
			report.OutcomeUnknown:       got.Reason != "" && got.Read == "" && len(o.Findings) == 0,
			report.OutcomeNotApplicable: got.Reason != "" && got.Read == "" && len(o.Findings) == 0,
		}
		if !whole[o.Outcome] {
			t.Errorf("%s: %s with %d findings, reason %q and read %q", o.ID, o.Outcome, len(o.Findings), got.Reason, got.Read)
		}
		if len(o.Findings) > report.MaxFindings || o.More != nil && len(o.Findings) < report.MaxFindings {
			t.Errorf("%s: %d findings and %+v more", o.ID, len(o.Findings), o.More)
		}
		seen := map[string]bool{}
		for _, f := range o.Findings {
			at := o.ID + " " + f.Object
			if seen[f.Object] {
				t.Errorf("%s: two findings", at)
			}
			seen[f.Object] = true
			soundFinding(t, at, checks[i], f)
		}
	}
	if len(j.Updates) > maxUpdates {
		t.Errorf("%d waiting updates", len(j.Updates))
	}
}

func soundFinding(t testing.TB, at string, c Check, f Finding) {
	t.Helper()
	if report.Rank(f.Severity) == 0 || len(f.Fingerprint) != 16 {
		t.Errorf("%s: severity %q, fingerprint %q", at, f.Severity, f.Fingerprint)
	}
	i := slices.IndexFunc(c.remedies, func(r remedy) bool { return r.cause == f.Data.Cause })
	if i < 0 {
		t.Errorf("%s: no remedy for the cause %q", at, f.Data.Cause)
		return
	}
	for _, rest := range strings.Split(c.remedies[i].text, "{")[1:] {
		if name, _, _ := strings.Cut(rest, "}"); len(f.Data.Args[name]) == 0 {
			t.Errorf("%s: nothing stands for {%s} in %q", at, name, c.remedies[i].text)
		}
	}
	for _, on := range []Host{{ID: "h1", Admin: true}, {ID: "h1", Admin: true, Off: everyModule}, {ID: "h1"}} {
		got := f.Show(c.ID, on)
		plain(t, at+": object", got.Object, 2*maxText+20)
		plain(t, at+": title", got.Title, 90)
		plain(t, at+": value", got.Value, maxRead)
		plain(t, at+": read", got.Read, maxRead)
		plain(t, at+": expected", got.Expected, maxTitle)
		plain(t, at+": remedy", got.Remedy.Text, 60*maxText)
		if got.Title == "" || got.Read == "" || got.Remedy.Text == "" || got.Remedy.Cause == "" {
			t.Errorf("%s: a text is missing: %+v", at, got)
		}
		commands := got.Remedy.Commands
		if !on.Admin {
			if len(commands) > 0 || strings.Contains(got.Read, "path /") {
				t.Errorf("%s: somebody below admin reads %+v", at, got)
			}
			continue
		}
		if on.Off != nil && got.Remedy.Page != "" {
			if len(commands) == 0 || !strings.HasPrefix(commands[0].Text, "darkpanel module enable --host-id h1 --module-id ") || got.Remedy.Scope != admin {
				t.Errorf("%s: the module is off, and the remedy is %+v", at, got.Remedy)
				continue
			}
			commands = commands[1:]
		}
		for _, command := range commands {
			if !written(t, c.remedies[i], f.Data.Args, command) {
				t.Errorf("%s: %q does not name %v and nothing else", at, command.Text, f.Data.Args)
			}
		}
	}
}

// plain fails for a text that is too long, or that holds what breaks a line or
// turns its direction.
func plain(t testing.TB, at, s string, most int) {
	t.Helper()
	if n := utf8.RuneCountInString(s); n > most {
		t.Errorf("%s holds %d characters, want at most %d: %q", at, n, most, s)
	}
	if strings.ContainsFunc(s, func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) }) {
		t.Errorf("%s holds a character that no text has: %q", at, s)
	}
}

// written reports whether a shell reads a command as one of r's, with each
// name of a as one word or a part of one.
func written(t testing.TB, r remedy, a args, got report.Command) bool {
	t.Helper()
	for _, c := range r.commands {
		if c.label != got.Label {
			continue
		}
		lines := []args{a}
		if c.each != "" {
			lines = nil
			for _, value := range a[c.each] {
				lines = append(lines, args{c.each: {value}, "name": a["name"]})
			}
		}
		for _, names := range lines {
			var want []string
			for _, word := range words(c.line) {
				before, rest, holds := strings.Cut(word, "{")
				if !holds {
					want = append(want, word)
					continue
				}
				name, after, _ := strings.Cut(rest, "}")
				for _, value := range names[name] {
					want = append(want, before+value+after)
				}
			}
			if slices.Equal(words(got.Text), want) {
				return true
			}
		}
	}
	return false
}

// words are the words a shell makes of a line. One that it would not take as
// it stands comes back marked.
func words(line string) []string {
	var out []string
	var word strings.Builder
	open := false // a word has begun
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == ' ':
			if open {
				out = append(out, word.String())
			}
			word.Reset()
			open = false
		case c == '\'':
			end := strings.IndexByte(line[i+1:], '\'')
			if end < 0 {
				return append(out, "UNCLOSED "+line[i:])
			}
			word.WriteString(line[i+1 : i+1+end])
			i += end + 1
			open = true
		case c == '\\' && i+1 < len(line):
			i++
			word.WriteByte(line[i])
			open = true
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', strings.IndexByte("-_./:=@%+,{}|&", c) >= 0:
			word.WriteByte(c)
			open = true
		default:
			return append(out, fmt.Sprintf("BARE %c", c))
		}
	}
	if open {
		out = append(out, word.String())
	}
	return out
}

func TestTexts(t *testing.T) {
	checks := Checks()
	if len(checks) != 43 {
		t.Errorf("%d checks, want 43", len(checks))
	}
	seen := map[string]bool{}
	for _, c := range checks {
		if seen[c.ID] {
			t.Errorf("%s is there twice", c.ID)
		}
		seen[c.ID] = true
		if c.Since < 1 || c.Since > RuleSet || c.Group == "" || c.judge == nil {
			t.Errorf("%s: %+v", c.ID, c)
		}
		if c.Expected == c.Why || !strings.HasSuffix(c.Why, ".") || strings.HasSuffix(c.Expected, ".") || strings.HasSuffix(c.Title, ".") {
			t.Errorf("%s: a sentence ends in a full stop, a title and what is expected do not: %q, %q, %q", c.ID, c.Title, c.Expected, c.Why)
		}
		causes := map[string]bool{}
		for _, r := range c.remedies {
			if causes[r.cause] || r.cause == "" || strings.Count(r.text, "**")%2 != 0 || !strings.HasSuffix(r.text, ".") {
				t.Errorf("%s %q: the cause is there twice, or its text is wrong: %q", c.ID, r.cause, r.text)
			}
			causes[r.cause] = true
			if r.page == "" && r.scope != admin {
				t.Errorf("%s %q: a remedy without a page is for a root shell, so for admins", c.ID, r.cause)
			}
		}
	}

	// No text of any case is out of bounds, nor holds a name that was not
	// filled in.
	for _, c := range slices.Concat(allCases...) {
		f := healthy(t)
		if c.change != nil {
			c.change(f)
		}
		got := f.judge()
		sound(t, got)
		for _, o := range got.Outcomes {
			for _, g := range o.Findings {
				shown := g.Show(o.ID, Host{ID: "h1", Admin: true})
				all := []string{shown.Title, shown.Remedy.Text}
				for _, c := range shown.Remedy.Commands {
					all = append(all, c.Text)
				}
				if text := strings.Join(all, " "); strings.ContainsAny(text, "{}") {
					t.Errorf("%s/%s: %s: a name is missing in %q", c.check, c.name, o.ID, text)
				}
			}
		}
	}

	// Nor is one whatever the names are.
	for _, name := range []string{strings.Repeat("n", 5000), strings.Repeat("ü", 5000), "a\nb\u202ec\x1b[31m", "", "'; reboot; '", "**x**", "{name}", "%s%d", "-rf", "; ; "} {
		f := healthy(t)
		everythingWrong(f)
		renamed(f, name)
		Clean(&f.Answers)
		got := f.judge()
		sound(t, got)
		if n := len(got.Outcomes); n == 0 {
			t.Fatal("nothing was judged")
		}
	}
}

// everythingWrong makes each check that names something find it.
func everythingWrong(f *fixture) {
	for _, change := range []func(*fixture){
		signIn(byPassword("root"), byPassword("anna"), byPassword("deploy")), setting("permitemptypasswords", "yes"), setting("permituserenvironment", "LANG"),
		account(guest), account(backup), account(facts.Account{Name: "toor", UID: 0, Password: "set", Scheme: "md5"}),
		rule(false, "/etc/sudoers.d/app", "www-data"),
		keptBack("openssl", "held", 9), vendor("docker-ce", "Docker CE:trixie", 41), pkg("consul", "telnetd"),
		listens(row("tcp", "0.0.0.0", 6379, "redis-server", "open", "ufw"), row("tcp", "0.0.0.0", 5432, "postgres", "open", "other"), row("tcp", "0.0.0.0", 9000, "python3", "open", "other"),
			published("0.0.0.0", 3306, 3306, "db", "open", "docker"), row("udp", "0.0.0.0", 9999, "", "open", "other")),
		warned("192.0.2.10:2375"), runs(facts.Container{Name: "traefik", Privileged: true, Mounts: mounts("/run/docker.sock")}),
		others(file("/usr/local/bin/backup.sh", "deploy", "root", "0755"), ofUnit(file("/opt/app/run", "deploy", "root", "0755"), "app.service")),
		secret(file("/etc/shadow", "deploy", "shadow", "0640")), setuid(facts.SetuidFile{Path: "/opt/x"}), clockFree,
		key("net.ipv4.conf.all.rp_filter", "0"), key("net.ipv4.conf.all.accept_redirects", "1"),
		func(f *fixture) {
			f.Facts.Apt.Unsigned, f.Facts.Apt.Settings = []string{"/etc/apt/sources.list.d/vendor.list"}, []string{"APT::Get::AllowUnauthenticated"}
			f.Facts.Keys.Keys[0].Bits, f.Facts.SSH.HostKeys[0].Bits = 1024, 1024
			f.Facts.Keys.Unread = []facts.Unread{{Account: "deploy", Reason: "authorized_keys is a link"}}
			f.Updates.Answer.FailedSources = []string{"https://apt.example.com/debian"}
		},
	} {
		change(f)
	}
}

// renamed gives everything on the host that somebody chose a name for the
// name given, but for the first letters that tell the rules what it is.
func renamed(f *fixture, name string) {
	in := &f.Facts
	for i := range in.Accounts {
		in.Accounts[i].Name = name
	}
	in.SSH.Settings["permituserenvironment"] = []string{name}
	in.SSH.Settings["hostkey"] = []string{"/etc/ssh/" + name}
	in.SSH.HostKeys = []facts.HostKey{{File: "/etc/ssh/" + name, Type: "ssh-rsa", Bits: 1024}}
	in.SSH.Passwords = append(in.SSH.Passwords, byPassword(name))
	in.Keys.Keys = append(in.Keys.Keys, facts.Key{Account: name, Type: "ssh-dss", Fingerprint: name})
	in.Keys.Unread = append(in.Keys.Unread, facts.Unread{Account: name, Reason: name})
	in.Sudo = append(in.Sudo, facts.SudoRule{Who: []string{"ALL"}, File: "/etc/sudoers.d/" + name})
	in.Apt.Unsigned, in.Apt.Settings = append(in.Apt.Unsigned, "/etc/apt/sources.list.d/"+name), append(in.Apt.Settings, name)
	in.Packages = append(in.Packages, facts.Package{Name: "php-horde" + name, Version: name})
	in.OS.Version = "12"
	in.Docker.Containers = append(in.Docker.Containers, facts.Container{Name: name, Privileged: true, SecurityOpt: []string{name}, Mounts: mounts("/run/docker.sock", name)},
		facts.Container{Image: name, Made: true, Privileged: true}, facts.Container{Project: name, Service: name, Privileged: true})
	in.Docker.Warned = append(in.Docker.Warned, name+":2375", "["+name+"]:2376")
	in.Files = append(in.Files, file("/usr/local/bin/"+name, name, name, "0777"), ofUnit(file(name, name, name, "0775", name), name), leadsTo(file("/etc/"+name, name, name, "0700"), name))
	in.Secrets = append(in.Secrets, file("/etc/ssh/"+name, name, name, "0660", name))
	in.Setuid.Files = append(in.Setuid.Files, facts.SetuidFile{Path: "/opt/" + name}, facts.SetuidFile{Path: "/opt/" + name + "/bash", Package: name})
	in.Setuid.Unfinished = []string{name, name}
	for _, key := range []string{"accept_redirects", "accept_source_route", "forwarding", "rp_filter"} {
		in.Sysctls = append(in.Sysctls, facts.Sysctl{Key: "net/ipv4/conf/" + name + "/" + key, Interface: name, Value: ptr("1")})
	}
	in.Failed = append(in.Failed, facts.Gap{Part: facts.PartSudo, Reason: name, Partly: true})
	listens(row("tcp", "0.0.0.0", 40000, name, "open", "other"), published("0.0.0.0", 8080, 80, name, "open", "docker"), row(name, name, 7, name, name, name),
		row(name, name, 8, name, "open", "other"), row("tcp", name, 9, "", "inside", name))(f)
	f.Exposure.Answer.DockerUnavailable = name
	f.Updates.Answer.Upgradable = append(f.Updates.Answer.Upgradable, Upgradable{Name: name, From: "1", Origin: name + ":1/x"}, Upgradable{Name: name + "2", From: "1", Security: true})
	f.Updates.Answer.HeldBack = append(f.Updates.Answer.HeldBack, Held{Name: name, Reason: "held", Security: true}, Held{Name: name + "3", Reason: name, Security: true})
	f.Updates.Answer.FailedSources = append(f.Updates.Answer.FailedSources, "http://"+name+"/x", name)
	f.Reboot.Answer = &Reboot{Required: true, Packages: []string{name}, Kernel: &Kernel{Running: name, Newest: name}}
}

// A name that no command may hold gives none, and any other stays one word of
// it.
func TestCommands(t *testing.T) {
	show := func(id, object string, change func(*fixture)) []report.Command {
		t.Helper()
		f := healthy(t)
		change(f)
		Clean(&f.Answers)
		o := f.outcome(t, id)
		i := slices.IndexFunc(o.Findings, func(g Finding) bool { return strings.HasPrefix(g.Object, object) })
		if i < 0 {
			t.Fatalf("%s: no finding about %q in %+v", id, object, o.Findings)
		}
		return o.Findings[i].Show(id, Host{ID: "h1", Admin: true}).Remedy.Commands
	}
	texts := func(commands []report.Command) []string {
		var out []string
		for _, c := range commands {
			out = append(out, c.Text)
		}
		return out
	}
	for _, c := range []struct {
		id, object string
		change     func(*fixture)
		want       []string
	}{
		{"files.setuid-unowned", "file:/x", setuid(facts.SetuidFile{Path: "/x'; reboot; '"}), []string{`sudo chmod u-s '/x'\''; reboot; '\'''`}},
		{"files.setuid-unowned", "file:/x", setuid(facts.SetuidFile{Path: "/x\nreboot"}), nil},
		{"files.setuid-unowned", "file:/x", setuid(facts.SetuidFile{Path: "/x/é"}), nil},
		{"files.setuid-unowned", "file:-", setuid(facts.SetuidFile{Path: "-rf"}), nil},
		{"files.root-runs-writable", "file:", others(file("/etc/cron.d/$(reboot)", "deploy", "root", "0644")),
			[]string{"sudo chown root:root '/etc/cron.d/$(reboot)' && sudo chmod go-w '/etc/cron.d/$(reboot)'"}},
		{"sudo.passwordless", "account:", account(facts.Account{Name: "x y", UID: 7, Groups: []string{"docker", "lxd"}}), []string{"sudo gpasswd -d 'x y' 'docker'", "sudo gpasswd -d 'x y' 'lxd'"}},
		{"sudo.passwordless", "account:", account(facts.Account{Name: "-x", UID: 7, Groups: []string{"docker"}}), nil},
		{"sudo.passwordless", "account:", rule(false, "/etc/sudoers.d/a b", "www-data"), []string{"sudo visudo -f '/etc/sudoers.d/a b'"}},
		{"updates.security", "", both(keptBack("openssl", "held", 1), keptBack("libssl3:i386", "held", 1)), []string{"sudo apt-mark unhold 'libssl3:i386' 'openssl'"}},
		{"net.redirects", "interface:../x", func(f *fixture) {
			for _, word := range []string{"accept_redirects", "accept_source_route", "forwarding"} {
				f.Facts.Sysctls = append(f.Facts.Sysctls, facts.Sysctl{Key: "net/ipv4/conf/../x/" + word, Interface: "../x", Value: ptr("1")})
			}
			f.set("net.ipv4.conf.all.accept_redirects", "1")
		}, []string{"sudo sysctl -w 'net/ipv4/conf/all/accept_redirects=0'", `printf '%s\n' 'net/ipv4/conf/all/accept_redirects=0' | sudo tee -a /etc/ufw/sysctl.conf`}},
		{"net.redirects", "interface:eth0", key("net.ipv4.conf.all.accept_redirects", "1"), []string{
			"sudo sysctl -w 'net/ipv4/conf/all/accept_redirects=0' 'net/ipv4/conf/eth0/accept_redirects=0'",
			`printf '%s\n' 'net/ipv4/conf/all/accept_redirects=0' 'net/ipv4/conf/eth0/accept_redirects=0' | sudo tee -a /etc/ufw/sysctl.conf`}},
	} {
		if got := texts(show(c.id, c.object, c.change)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.id, got, c.want)
		}
	}

	// No command takes a file away from its owner outside /etc and /usr, or in
	// somebody's home, or where a path leads elsewhere than it says.
	for _, f := range []facts.File{
		file("/opt/app/run", "deploy", "root", "0755"), file("/home/deploy/x", "deploy", "root", "0755"), file("/etcetera", "deploy", "root", "0755"), file("/", "deploy", "root", "0755"),
		file("/etc/../home/deploy/x", "deploy", "root", "0755"), file("/usr/../root", "deploy", "root", "0755"), file("etc/x", "deploy", "root", "0755"), file("/etc//x/", "deploy", "root", "0755"),
		inHome(file("/usr/local/deploy", "deploy", "root", "0755")), leadsTo(file("/etc/cron.d/x", "deploy", "root", "0755"), "/home/deploy/x"),
		leadsTo(file("/etc/cron.d/x", "deploy", "root", "0755"), "/etc/../srv/x"), leadsTo(file("/opt/x", "deploy", "root", "0755"), "/etc/x"),
	} {
		if got := texts(show("files.root-runs-writable", "file:", others(f))); got != nil {
			t.Errorf("%+v is taken from its owner by %q", f, got)
		}
		if got := texts(show("files.secret-modes", "file:", func(x *fixture) { x.Facts.Secrets = []facts.File{f} })); f.Path != "/opt/x" && got != nil {
			t.Errorf("the key %+v is taken from its owner by %q", f, got)
		}
	}

	// What reloads SSH tests its settings first, so that it never locks
	// somebody out, and has what sshd needs for that.
	reloads := 0
	for _, c := range Checks() {
		for _, r := range c.remedies {
			for _, command := range r.commands {
				if line := words(command.line); !slices.Contains(line, "ssh") {
					continue
				}
				reloads++
				if !strings.HasSuffix(command.line, "sudo mkdir -p /run/sshd && sudo sshd -t && sudo systemctl try-reload-or-restart ssh") {
					t.Errorf("%s %s: %q reloads SSH without a test of its settings", c.ID, r.cause, command.line)
				}
			}
		}
	}
	if reloads == 0 {
		t.Error("no command reloads SSH")
	}
}

// The names in a remedy are those to look for on its page, or to type.
func TestRemedyNames(t *testing.T) {
	udp := published("0.0.0.0", 5353, 53, "dns", "open", "docker")
	udp.Proto = "udp"
	for _, c := range []struct {
		id     string
		change func(*fixture)
		want   string
	}{
		{"ports.no-login-service", listens(published("0.0.0.0", 6379, 6380, "shop-redis-1", "open", "docker")), "In Compose publish it as 127.0.0.1:6379:6380. Or press"},
		{"ports.internal-service", listens(udp), "In Compose publish it as 127.0.0.1:5353:53/udp. Or press"},
		{"ports.internal-service", listens(published("0.0.0.0", 3306, 3306, "shop-web-1", "open", "darkpanel")), "In Compose publish it as 127.0.0.1:3306:3306. Or take back"},
		{"ports.internal-service", both(listens(published("0.0.0.0", 3306, 3307, "db", "open", "darkpanel")), dockerFrozen("docker-proxy")), "In Compose publish it as 127.0.0.1:3306:PORT, with the container's own port as PORT. Or take back"},
		{"ports.internal-service", both(listens(udp), dockerFrozen("docker-proxy")), "In Compose publish it as 127.0.0.1:5353:PORT/udp, with the container's own port as PORT. Or press"},
		{"updates.security", both(keptBack("openssl", "held", 1), keptBack("curl", "held", 1)), "On hold at their version: curl, openssl."},
		{"files.root-runs-writable", others(ofUnit(file("/opt/x", "deploy", "root", "0755"), "x.service")), "or give the unit User=deploy."},
		{"ssh.risky-options", setting("permittunnel", "yes"), "Find the line with PermitTunnel and remove it."},
		{"time.unsynced", clockFree, "Choose **Start** for systemd-timesyncd.service. If it runs already, it reaches no time server: **View logs** says why."},
		{"time.unsynced", both(clockFree, pkg("chrony")), "Choose **Start** for chrony.service."},
		{"time.unsynced", both(clockFree, packagesLate), "Choose **Start** for chrony.service or systemd-timesyncd.service."},
		{"docker.privileged", runs(facts.Container{Name: "x", Caps: []string{"CAP_SYS_ADMIN", "NET_ADMIN"}}), "Take SYS_ADMIN out of cap_add when you start it anew, and leave only"},
		{"docker.privileged", runs(facts.Container{Name: "a-x-1", Project: "a", Service: "x", Privileged: true}), "Replace privileged by cap_add or devices in its Compose file."},
		{"docker.privileged", runs(facts.Container{Name: "x.1.8d", Service: "x", Root: true, HostPID: true}), "Leave pid: host out in its swarm service."},
		{"docker.socket-mount", runs(facts.Container{Name: "traefik", Mounts: mounts("/run/docker.sock")}), "Leave the mount out when you start it anew, or put a proxy"},
	} {
		f := healthy(t)
		c.change(f)
		if got := f.outcome(t, c.id).Findings[0].Show(c.id, Host{ID: "h1"}).Remedy.Text; !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q in it", c.id, got, c.want)
		}
	}
}

// Whoever reads the report below admin sees no command and not where a unit's
// program lies.
func TestShowBelowAdmin(t *testing.T) {
	f := healthy(t)
	both(others(ofUnit(file("/opt/app/run", "deploy", "root", "0755"), "app.service")), pkg("consul"))(f)
	found := f.outcome(t, "files.root-runs-writable").Findings[0]
	const read = "owner deploy; group root; mode 0755"
	if got := found.Show("files.root-runs-writable", Host{ID: "h1", Admin: true}).Read; got != "path /opt/app/run; "+read {
		t.Errorf("an admin reads %q", got)
	}
	if got := found.Show("files.root-runs-writable", Host{ID: "h1"}).Read; got != read {
		t.Errorf("a member reads %q", got)
	}

	// What the host could not look at can be such a program, too.
	const program = "/srv/customer-x/app/run: not a directory"
	for _, unread := range []func(*fixture){func(f *fixture) { f.partly(facts.PartFiles, program) }, func(f *fixture) { f.fail(facts.PartFiles, program) }} {
		f := healthy(t)
		unread(f)
		o := f.outcome(t, "files.root-runs-writable")
		if got, _ := o.Show(Host{ID: "h1", Admin: true}); got.Reason != "The host could not read this: "+program+"." {
			t.Errorf("an admin reads %q", got.Reason)
		}
		if got, _ := o.Show(Host{ID: "h1"}); got.Reason != notEveryFile {
			t.Errorf("a member reads %q", got.Reason)
		}
	}

	// Where the page's module is turned off, that comes first.
	found = f.outcome(t, "packages.unsupported").Findings[0]
	got := found.Show("packages.unsupported", Host{ID: "h1", Admin: true, Off: []string{"docker", "system"}}).Remedy
	want := report.Remedy{Cause: "installed", Page: "system/packages", Scope: "admin",
		Text:     "The System module is turned off on this host. Turn it on first. Replace consul by another package, or take it from a newer release.",
		Commands: []report.Command{{Label: "Turn the module on", Text: "darkpanel module enable --host-id h1 --module-id system"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("with the module off: %+v, want %+v", got, want)
	}
}

// A report made before an update may name a check or a cause that the rules no
// longer have.
func TestShowOfAnOlderReport(t *testing.T) {
	if _, ok := (Outcome{ID: "ssh.gone", Outcome: pass}).Show(Host{}); ok {
		t.Error("a check that is gone is shown")
	}
	got := Finding{Severity: high, Data: Data{Title: "Old", Cause: "gone"}}.Show("ssh.password", Host{ID: "h1", Admin: true})
	if got.Title != "Old" || got.Remedy.Cause != "gone" || got.Remedy.Scope != admin || got.Remedy.Commands == nil {
		t.Errorf("a cause that is gone: %+v", got)
	}
}
