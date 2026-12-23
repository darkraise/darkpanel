package rules

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
)

// word is the severity of a check's first finding, or its outcome without one.
func (f *fixture) word(t *testing.T, id string) string {
	t.Helper()
	o := f.outcome(t, id)
	if o.Outcome == finding {
		return o.Findings[0].Severity
	}
	return o.Outcome
}

// Each number of days counts from the minute it is reached, or passed where
// something may be that old.
func TestThresholds(t *testing.T) {
	since := func(change func(f *fixture, days float64)) func(float64) func(*fixture) {
		return func(days float64) func(*fixture) { return func(f *fixture) { change(f, days) } }
	}
	ranDays := func(interval int) func(float64) func(*fixture) {
		return since(func(f *fixture, days float64) {
			f.AutoUpdates.Answer.IntervalDays, f.AutoUpdates.Answer.LastRunAt = interval, f.ago(days)
		})
	}
	for _, c := range []struct {
		name, check   string
		days          float64
		at            func(days float64) func(*fixture)
		before, after string
	}{
		{"a security update is medium", "updates.security", 2, func(d float64) func(*fixture) { return waiting("openssl", d) }, low, medium},
		{"a security update is high", "updates.security", 7, func(d float64) func(*fixture) { return waiting("openssl", d) }, medium, high},
		{"a held one ages as well", "updates.security", 7, func(d float64) func(*fixture) { return keptBack("openssl", "held", d) }, medium, high},
		{"the package lists", "apt.stale", 3, since(func(f *fixture, d float64) { f.Updates.Answer.RefreshedAt = f.ago(d) }), pass, medium},
		{"the security archive", "apt.stale", 7, since(func(f *fixture, d float64) { f.Updates.Answer.SecurityArchiveAt = f.ago(d) }), pass, high},
		{"what an old archive proves", "updates.security", 7, since(func(f *fixture, d float64) { f.Updates.Answer.SecurityArchiveAt = f.ago(d) }), pass, unsure},
		{"daily automatic updates", "updates.automatic", 3, ranDays(1), pass, medium},
		{"weekly automatic updates", "updates.automatic", 9, ranDays(7), pass, medium},
		{"a restart is high", "updates.reboot", 14, func(d float64) func(*fixture) { return restartDue(d, 100) }, medium, high},
		{"updates of another vendor", "packages.vendor-behind", 30, func(d float64) func(*fixture) { return vendor("docker-ce", "Docker CE:trixie", d) }, pass, medium},
		{"the end of a release is near", "os.ended", -180, since(func(f *fixture, d float64) {
			f.now = time.Date(2030, 6, 30, 0, 0, 0, 0, time.UTC).Add(time.Duration(d * float64(day)))
		}), pass, low},
		{"a release has ended", "os.ended", 1, since(func(f *fixture, d float64) {
			f.now = time.Date(2030, 6, 30, 0, 0, 0, 0, time.UTC).Add(time.Duration(d * float64(day)))
		}), low, critical},
	} {
		const minute = 1.0 / (24 * 60)
		for days, want := range map[float64]string{c.days - minute: c.before, c.days + minute: c.after} {
			f := healthy(t)
			c.at(days)(f)
			if got := f.word(t, c.check); got != want {
				t.Errorf("%s: %s after %.4f days, want %s", c.name, got, days, want)
			}
		}
	}

	// Automatic updates get as long after they were turned on, and after the
	// host joined, as after a good run.
	for _, c := range []struct {
		ran, set *float64
		joined   float64
		want     string
	}{
		{nil, ptr(0.0), 30, pass}, {ptr(60.0), ptr(0.1), 30, pass}, {nil, ptr(2.9), 30, pass}, {nil, ptr(3.1), 30, medium},
		{nil, ptr(300.0), 2.9, pass}, {ptr(20.0), ptr(300.0), 3.1, medium}, {nil, nil, 1, pass}, {nil, nil, 4, medium},
	} {
		f := healthy(t)
		f.joined = f.now.Add(-time.Duration(c.joined * float64(day)))
		f.AutoUpdates.Answer.LastRunAt, f.AutoUpdates.Answer.SetAt = nil, nil
		if c.ran != nil {
			f.AutoUpdates.Answer.LastRunAt = f.ago(*c.ran)
		}
		if c.set != nil {
			f.AutoUpdates.Answer.SetAt = f.ago(*c.set)
		}
		if got := f.word(t, "updates.automatic"); got != c.want {
			t.Errorf("last run %v, set %v, joined %v days ago: %s, want %s", c.ran, c.set, c.joined, got, c.want)
		}
	}
}

// A finding that time alone makes more severe says when, and it is as severe
// from that moment on.
func TestRises(t *testing.T) {
	seen := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	fix := func(at time.Time) func(*fixture) {
		return func(f *fixture) {
			f.now = at
			waiting("openssl", at.Sub(seen).Hours()/24)(f)
			f.rows.Updates[0].FirstSeen = seen
		}
	}
	ends := func(at time.Time) func(*fixture) { return func(f *fixture) { f.now = at } } // Debian 13
	for _, c := range []struct {
		check string
		on    func(time.Time) func(*fixture)
		at    string
		want  []string // the severity, and when it becomes which
	}{
		{"updates.security", fix, "2026-12-20T10:00:00Z", []string{low, medium, "2026-12-22T09:00:00Z"}},
		{"updates.security", fix, "2026-12-22T09:00:00Z", []string{medium, high, "2026-12-27T09:00:00Z"}},
		{"updates.security", fix, "2026-12-27T09:00:00Z", []string{high}},
		{"os.ended", ends, "2030-06-30T23:59:59Z", []string{low, critical, "2030-07-01T00:00:00Z"}},
		{"os.ended", ends, "2030-07-01T00:00:00Z", []string{critical}},
	} {
		at, err := time.Parse(time.RFC3339, c.at)
		if err != nil {
			t.Fatal(err)
		}
		f := healthy(t)
		c.on(at)(f)
		g := f.outcome(t, c.check).Findings[0]
		got := []string{g.Severity}
		if r := g.Data.Rises; r != nil {
			got = append(got, r.Severity, r.At)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s at %s: %q, want %q", c.check, c.at, got, c.want)
		}
	}
}

// The fingerprint decides when an acceptance ends, so it stands for the check
// and for all of what was found, and for nothing else. Accepted findings are
// stored with it: another way to make it would end them all.
func TestFingerprint(t *testing.T) {
	of := func(check string, change func(*Finding)) string {
		f := Finding{Object: "file:/x", Severity: high, Data: Data{Title: "x", Value: "anna, deploy", Read: "x", Cause: "x"}}
		change(&f)
		return Check{ID: check}.outcome(found(f), nil).Findings[0].Fingerprint
	}
	value := func(v string) func(*Finding) { return func(f *Finding) { f.Data.Value = v } }
	long := strings.Repeat("v", 400)
	if got := of("ssh.password", value("anna, deploy")); got != "422d6f6c14ede333" {
		t.Errorf("%s stands for the accounts anna and deploy of ssh.password", got)
	}
	if got := of("files.root-runs-writable", func(f *Finding) { f.Data.Value, f.Data.Private = "deploy", "path /opt/app/run" }); got != "4bb750e776b5b5ac" {
		t.Errorf("%s stands for deploy, who can change /opt/app/run", got)
	}
	for name, c := range map[string]struct {
		a, b string
		same bool
	}{
		"another severity, title and text": {of("a", value("v")), of("a", func(f *Finding) {
			f.Severity, f.Data = low, Data{Title: "y", Value: "v", Read: "y", Cause: "y", Expected: "y", Args: args{"y": {"y"}}, Rises: rise(high, time.Time{})}
		}), true},
		"another check":                   {of("a", value("v")), of("b", value("v")), false},
		"another value":                   {of("a", value("v")), of("a", value("w")), false},
		"another private part":            {of("a", value("v")), of("a", func(f *Finding) { f.Data.Value, f.Data.Private = "v", "p" }), false},
		"a value that differs at its end": {of("a", value(long+"a")), of("a", value(long+"b")), false},
	} {
		if (c.a == c.b) != c.same {
			t.Errorf("%s: %s and %s", name, c.a, c.b)
		}
	}
}

// What the lists of the rules hold.
func TestLists(t *testing.T) {
	fields := func(s string) []string { return strings.Fields(strings.ReplaceAll(s, "\n", " ")) }
	finds := func(check, what string, want string, changes ...func(*fixture)) {
		t.Helper()
		f := healthy(t)
		both(changes...)(f)
		if got := f.outcome(t, check).Findings; !slices.ContainsFunc(got, func(g Finding) bool { return g.Object == want || g.Data.Value == want }) {
			t.Errorf("%s does not find %s: %+v", check, what, got)
		}
	}
	for keyword, names := range map[string]string{
		"kexalgorithms":            "diffie-hellman-group1-sha1 diffie-hellman-group14-sha1 diffie-hellman-group-exchange-sha1",
		"ciphers":                  "3des-cbc aes128-cbc aes192-cbc aes256-cbc",
		"macs":                     "hmac-md5 hmac-md5-96 hmac-sha1-96 hmac-md5-etm@openssh.com hmac-md5-96-etm@openssh.com hmac-sha1-96-etm@openssh.com",
		"hostkeyalgorithms":        "ssh-dss ssh-rsa",
		"pubkeyacceptedalgorithms": "ssh-dss ssh-rsa",
	} {
		for _, name := range fields(names) {
			finds("ssh.weak-algorithms", keyword+" "+name, name, setting(keyword, "fine,"+name))
		}
	}
	for _, name := range fields(`telnetd inetutils-telnetd telnetd-ssl rsh-server rsh-redone-server tftpd-hpa atftpd xinetd openbsd-inetd inetutils-inetd
		nis ypserv ypbind-mt talkd inetutils-talkd fingerd cfingerd efingerd ftpd inetutils-ftpd`) {
		finds("services.legacy", name, "package:"+name, pkg(name))
	}
	for version, names := range map[string]string{
		"12": "dnsdist pdns-server pdns-recursor suricata lxd mimetex opennds-daemon smb4k php-horde-x",
		"13": "isc-dhcp-server isc-dhcp-relay isc-dhcp-client consul",
	} {
		for _, name := range fields(names) {
			finds("packages.unsupported", name, "package:"+name, release("debian", version, ""), pkg(name))
		}
	}
	for _, name := range fields("docker lxd incus-admin") {
		finds("sudo.passwordless", name, "group "+name, account(facts.Account{Name: "svc", UID: 7, Groups: []string{name}}))
	}
	for _, name := range fields(`bash dash sh zsh ksh93 mksh fish busybox python3 perl5.40.1 ruby3.3 node php8.4 lua5.4 env find vim.basic nano less more cp mv dd tar
		gawk mawk sed tee nmap gdb strace openssl curl wget docker systemctl`) {
		finds("files.setuid-unowned", name, "file:/usr/bin/"+name, setuid(facts.SetuidFile{Path: "/usr/bin/" + name, Package: "a-package"}))
	}
	for _, name := range fields("ALL SYS_ADMIN SYS_MODULE") {
		finds("docker.privileged", name, name, runs(facts.Container{Name: "x", Caps: []string{name}}))
	}
	for _, folder := range fields("/ /etc /root /dev /var/lib/docker") {
		finds("docker.privileged", folder, "mount "+folder, runs(facts.Container{Name: "x", Mounts: mounts(folder)}))
	}
	for _, folder := range fields("/ /run /var /var/run /run/docker.sock /var/run/docker.sock") {
		finds("docker.socket-mount", folder, folder, runs(facts.Container{Name: "x", Root: true, Mounts: mounts(folder)}))
	}

	services := func(check string, severity map[string]string) {
		for of, ports := range severity {
			for _, at := range fields(ports) {
				var number uint16
				var proto string
				if _, err := fmt.Sscanf(at, "%d/%s", &number, &proto); err != nil {
					t.Fatal(err)
				}
				f := healthy(t)
				listens(row(proto, "0.0.0.0", number, "x", "open", "ufw"))(f)
				if got := f.outcome(t, check).Findings; len(got) != 1 || got[0].Severity != of {
					t.Errorf("%s at %s: %+v, want it %s", check, at, got, of)
				}
			}
		}
	}
	services("ports.no-login-service", map[string]string{critical: "6379/tcp 11211/tcp 11211/udp 27017/tcp 9200/tcp 5984/tcp 4369/tcp 2379/tcp"})
	services("ports.internal-service", map[string]string{
		high:   "3306/tcp 5432/tcp 1433/tcp 1434/udp 445/tcp 139/tcp 137/udp 3389/tcp 5900/tcp 389/tcp 161/udp 631/tcp",
		medium: "21/tcp 23/tcp 69/udp 873/tcp 111/tcp 111/udp 53/udp 123/udp 5353/udp 1883/tcp 5672/tcp",
	})

	// The last days are those of distro-info-data.
	for _, c := range []struct {
		id, version, last string
		pro               bool
	}{
		{"debian", "12", "2028-06-30", false}, {"debian", "13", "2030-06-30", false},
		{"ubuntu", "22.04", "2027-06-01", false}, {"ubuntu", "24.04", "2029-05-31", false}, {"ubuntu", "26.04", "2031-05-29", false},
		{"ubuntu", "22.04", "2032-04-21", true}, {"ubuntu", "24.04", "2034-04-25", true}, {"ubuntu", "26.04", "2036-04-23", true},
	} {
		f := healthy(t)
		both(release(c.id, c.version, ""), at(c.last))(f)
		f.Facts.OS.Pro = c.pro
		before := f.word(t, "os.ended")
		f.now = f.now.Add(day)
		if after := f.word(t, "os.ended"); before != low || after != critical {
			t.Errorf("%s %s, Pro %t: %s on %s and %s the day after, want low and critical", c.id, c.version, c.pro, before, c.last, after)
		}
	}
}

// The largest answer that Clean leaves is judged at once, also when a part of
// it is missing: nobody else can write to the database meanwhile, and no time
// limit stops it.
func TestTheLargestAnswerIsJudgedAtOnce(t *testing.T) {
	f := healthy(t)
	in := &f.Facts
	for i := range maxRows {
		name := fmt.Sprintf("%05d%s", i, strings.Repeat(" ,", maxText/2-3))
		in.Accounts = append(in.Accounts, facts.Account{Name: name, UID: i, Login: true, Password: "none", Scheme: "md5", Groups: []string{"docker", name}})
		in.Sudo = append(in.Sudo, facts.SudoRule{Who: []string{name}, File: name})
		in.Keys.Keys = append(in.Keys.Keys, facts.Key{Account: name, Type: "ssh-dss"})
		in.Packages = append(in.Packages, facts.Package{Name: "php-horde" + name})
		in.Listeners = append(in.Listeners, facts.Listener{Proto: "tcp", Port: 10000 + i, Process: name, Systemd: true})
		in.Files = append(in.Files, facts.File{Path: name, Owner: name, Mode: "0777"})
		in.Setuid.Files = append(in.Setuid.Files, facts.SetuidFile{Path: name})
		in.Sysctls = append(in.Sysctls, facts.Sysctl{Key: "net/ipv4/conf/" + name + "/rp_filter", Interface: name, Value: ptr("0")})
		in.Docker.Containers = append(in.Docker.Containers, facts.Container{Name: name, Privileged: true, Root: true, Mounts: mounts("/", "/etc")})
		in.Docker.Warned = append(in.Docker.Warned, fmt.Sprintf("192.0.2.1:%d", 10000+i))
		r := row("tcp", "0.0.0.0", uint16(10000+i), name, "open", "other") //nolint:gosec // G115: below 65536
		if i%2 == 0 {
			r = published("0.0.0.0", uint16(10000+i), 80, name, "open", "docker") //nolint:gosec // G115: below 65536
		}
		f.Exposure.Answer.Rows = append(f.Exposure.Answer.Rows, r)
		f.Updates.Answer.Upgradable = append(f.Updates.Answer.Upgradable, Upgradable{Name: name, From: "1", Origin: name + ":1/x"})
		f.Updates.Answer.HeldBack = append(f.Updates.Answer.HeldBack, Held{Name: "held" + name, Origin: name + ":1/x", Reason: "held"})
	}
	Clean(&f.Answers)
	for part, lose := range map[string]func(*fixture){"nothing": func(*fixture) {}, "the part ssh": sshLate, "the part docker": dockerLate, "the part accounts": noAccounts} {
		h := *f
		lose(&h)
		start := time.Now()
		h.judge()
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("without %s it takes %s", part, took)
		}
	}
}
