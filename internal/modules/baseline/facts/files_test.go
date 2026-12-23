package facts

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules/users"
	"github.com/darkraise/darkpanel/internal/platform"
)

func TestAccounts(t *testing.T) {
	h := newHost(t)
	h.accounts = []users.AccountFact{
		{Name: "root", Home: "/root", Login: true, Password: users.PasswordSet, Scheme: "yescrypt", Groups: []string{"root"}},
		{Name: "guest", UID: 1000, Home: "/home/guest", Login: true, Expired: true, Password: users.PasswordNone, Groups: []string{}},
	}
	h.unread = []string{"/etc/passwd line 12", "/etc/shadow line 3"}
	f, got := h.read(PartAccounts, testEnv(t), Input{})
	want := []Account{{Name: "root", Login: true, Password: "set", Scheme: "yescrypt", Groups: []string{"root"}},
		{Name: "guest", UID: 1000, Login: true, Expired: true, Password: "none", Groups: []string{}}}
	if fmt.Sprintf("%+v", f.Accounts) != fmt.Sprintf("%+v", want) {
		t.Errorf("%+v, want %+v", f.Accounts, want)
	}
	if want := []string{"these lines hold no account: /etc/passwd line 12, /etc/shadow line 3"}; !slices.Equal(got.missed, want) {
		t.Errorf("missed %q, want %q", got.missed, want)
	}
}

// ownedHost has the account deploy with a group of its own, anna with it as
// her second group, and an empty group staff.
func ownedHost(t *testing.T) *fakeHost {
	h := newHost(t)
	h.accounts = []users.AccountFact{
		{Name: "root", Home: "/root", Login: true, Groups: []string{"root"}},
		{Name: "daemon", UID: 1, Home: "/", Login: true, Groups: []string{"daemon"}},
		{Name: "deploy", UID: 1000, Home: "/home/deploy", Login: true, Groups: []string{"deploy"}},
		{Name: "anna", UID: 1001, Home: "/home/anna", Login: true, Groups: []string{"anna", "ops"}},
		{Name: "app", UID: 998, Home: "/srv/app", Groups: []string{"app"}},
	}
	h.groups = map[int]string{0: "root", 50: "staff", 1000: "deploy", 1001: "anna", 1100: "ops", 998: "app"}
	return h
}

func lines(files []File) []string {
	var out []string
	for _, f := range files {
		line := fmt.Sprintf("%s %s:%s%q %s", f.Path, f.Owner, f.Group, f.Members, f.Mode)
		for _, more := range []string{f.Unit, f.Target} {
			if more != "" {
				line += " " + more
			}
		}
		if f.Home {
			line += " home"
		}
		out = append(out, line)
	}
	return out
}

// deploy is a member of the group deploy although /etc/group lists nobody
// there: it is the group of his account.
func TestPrimaryGroupMembers(t *testing.T) {
	h := ownedHost(t)
	h.file("/usr/local/bin/backup.sh", 0, 1000, 0o775, "")
	f, _ := h.read(PartFiles, testEnv(t), Input{})
	if want := []string{`/usr/local/bin/backup.sh root:deploy["deploy"] 0775`}; !slices.Equal(lines(f.Files), want) {
		t.Errorf("%q, want %q", lines(f.Files), want)
	}
}

func TestFiles(t *testing.T) {
	for _, c := range []struct {
		what  string
		build func(h *fakeHost)
		want  []string
	}{
		{"as shipped", func(h *fakeHost) {
			h.root("/etc/crontab", "")
			h.root("/etc/cron.d/e2scrub_all", "")
			h.link("/etc/systemd/system/sshd.service", "/usr/lib/systemd/system/ssh.service")
			h.root("/usr/lib/systemd/system/ssh.service", "")
			h.link("/etc/systemd/system/sudo.service", "/dev/null")
			h.file("/etc/sudoers", 0, 0, 0o440, "")
		}, nil},
		{"Debian's group staff", func(h *fakeHost) {
			h.dir("/usr/local", 0, 50, 0o2775)
			h.dir("/usr/local/bin", 0, 50, 0o2775)
			h.dir("/usr/local/sbin", 0, 0, 0o755)
		}, []string{`/usr/local root:staff[] 2775`, `/usr/local/bin root:staff[] 2775`}},
		{"owners, groups and everybody", func(h *fakeHost) {
			h.file("/etc/cron.daily/a", 1000, 1000, 0o755, "")
			h.file("/etc/cron.daily/b", 0, 1100, 0o770, "")
			h.file("/etc/cron.daily/c", 0, 1100, 0o755, "")
			h.file("/etc/profile.d/d.sh", 0, 0, 0o646, "")
			h.file("/etc/environment", 4242, 4343, 0o664, "")
			h.dir("/etc/cron.d", 0, 0, 0o1777)
		}, []string{`/etc/cron.d root:root["root"] 1777`, `/etc/cron.daily/a deploy:deploy["deploy"] 0755`, `/etc/cron.daily/b root:ops["anna"] 0770`,
			`/etc/environment 4242:4343[] 0664`, `/etc/profile.d/d.sh root:root["root"] 0646`}},
		{"the group root", func(h *fakeHost) {
			h.file("/etc/crontab", 0, 0, 0o664, "")
			h.accounts = append(h.accounts, users.AccountFact{Name: "toor", Groups: []string{"root"}})
		}, nil},
		{"the group root with somebody else in it", func(h *fakeHost) {
			h.file("/etc/crontab", 0, 0, 0o664, "")
			h.accounts[3].Groups = append(h.accounts[3].Groups, "root")
		}, []string{`/etc/crontab root:root["root" "anna"] 0664`}},
		{"a link into a home, and who owns the folders there", func(h *fakeHost) {
			h.link("/usr/local/bin/tool", "/home/deploy/bin/tool")
			h.file("/home/deploy/bin/tool", 1000, 1000, 0o755, "")
			h.dir("/home/deploy/bin", 1000, 1000, 0o755)
			h.dir("/home/deploy", 1000, 1000, 0o750)
		}, []string{`/usr/local/bin/tool deploy:deploy["deploy"] 0755 /home/deploy/bin/tool home`}},
		{"a link whose folder belongs to somebody else", func(h *fakeHost) {
			h.link("/usr/local/bin/tool", "/srv/app/bin/tool")
			h.root("/srv/app/bin/tool", "")
			h.dir("/srv/app/bin", 998, 998, 0o755)
			h.dir("/srv/app", 0, 1100, 0o775)
		}, []string{`/srv/app root:ops["anna"] 0775`, `/srv/app/bin app:app["app"] 0755`}},
		{"a link that leads nowhere yet", func(h *fakeHost) {
			h.link("/usr/local/bin/tool", "/srv/app/tool")
			h.dir("/srv/app", 998, 998, 0o755)
		}, []string{`/srv/app app:app["app"] 0755`}},
		{"drop-ins of units", func(h *fakeHost) {
			h.file("/etc/systemd/system/ssh.service.d/x.conf", 1000, 1000, 0o644, "")
			h.file("/etc/systemd/system/multi-user.target.wants/note", 1000, 1000, 0o644, "")
		}, []string{`/etc/systemd/system/ssh.service.d/x.conf deploy:deploy["deploy"] 0644`}},
		{"a program of a unit", func(h *fakeHost) {
			h.root("/etc/systemd/system/app.service", "[Service]\nExecStart=/home/deploy/app/run.sh --token s3cret\nExecStop=/usr/local/bin/stop\n")
			h.file("/home/deploy/app/run.sh", 1000, 1000, 0o755, "")
			h.dir("/home/deploy/app", 1000, 1000, 0o755)
			h.dir("/home/deploy", 1000, 1000, 0o750)
			h.file("/usr/local/bin/stop", 1001, 1001, 0o755, "")
		}, []string{`/home/deploy/app/run.sh deploy:deploy["deploy"] 0755 app.service home`, `/usr/local/bin/stop anna:anna["anna"] 0755`}},
		{"a home that is a link", func(h *fakeHost) {
			h.link("/home/deploy", "/usr/local/deploy")
			h.root("/etc/systemd/system/app.service", "[Service]\nExecStart=/usr/local/deploy/run.sh\n")
			h.file("/usr/local/deploy/run.sh", 1000, 1000, 0o755, "")
		}, []string{`/usr/local/deploy/run.sh deploy:deploy["deploy"] 0755 app.service home`}},
		{"a folder that holds a home", func(h *fakeHost) {
			h.accounts[2].Home = "/usr/local/shop/home"
			h.root("/etc/systemd/system/app.service", "[Service]\nExecStart=/usr/local/shop/run\nExecStop=/usr/local/shopper\n")
			h.root("/usr/local/shop/run", "")
			h.file("/usr/local/shopper", 1000, 1000, 0o755, "")
			h.dir("/usr/local/shop", 1000, 1000, 0o755)
		}, []string{`/usr/local/shop deploy:deploy["deploy"] 0755 app.service home`, `/usr/local/shopper deploy:deploy["deploy"] 0755 app.service`}},
		{"a home on a drive that may not answer", func(h *fakeHost) {
			h.mounts += "31 30 0:31 / /home rw - nfs4 nas:/ rw\n"
			h.file("/usr/local/bin/tool", 1000, 1000, 0o755, "")
		}, []string{`/usr/local/bin/tool deploy:deploy["deploy"] 0755`}},
		{"a program of two units, and only its folder is at fault", func(h *fakeHost) {
			h.root("/etc/systemd/system/a.service", "[Service]\nExecStart=/srv/app/run\n")
			h.root("/etc/systemd/system/b.service", "[Service]\nExecStart=/srv/app/run\nUser=app\nExecStartPre=+/srv/app/run\nExecStop=/usr/bin/python3 /srv/app/stop.py\n")
			h.root("/etc/systemd/system/c.service", "[Service]\nUser=app\nExecStart=/srv/app/run\n")
			h.root("/srv/app/run", "")
			h.dir("/srv/app", 998, 998, 0o755)
		}, []string{`/srv/app app:app["app"] 0755 a.service`, `/srv/app app:app["app"] 0755 b.service`}},
	} {
		h := ownedHost(t)
		for _, dir := range []string{"/etc/cron.d", "/etc/cron.daily", "/usr/local/bin", "/usr/local/sbin", "/etc/systemd/system"} {
			h.dir(dir, 0, 0, 0o755)
		}
		c.build(h)
		f, got := h.read(PartFiles, testEnv(t), Input{})
		if !slices.Equal(lines(f.Files), c.want) || len(got.missed) != 0 || got.cut {
			t.Errorf("%s:\n%s\nmissed %q, want\n%s", c.what, strings.Join(lines(f.Files), "\n"), got.missed, strings.Join(c.want, "\n"))
		}
	}
}

func TestFilesAreLimited(t *testing.T) {
	h := ownedHost(t)
	h.dir("/etc/systemd/system", 0, 0, 0o755)
	for i := range MaxFiles + 1 {
		h.file(fmt.Sprintf("/usr/local/bin/%03d", i), 1000, 1000, 0o755, "")
	}
	if f, got := h.read(PartFiles, testEnv(t), Input{}); len(f.Files) != MaxFiles || !got.cut || len(got.missed) != 0 {
		t.Errorf("%d files, cut %t, missed %q", len(f.Files), got.cut, got.missed)
	}
	h = ownedHost(t)
	h.dir("/etc/systemd/system", 0, 0, 0o755)
	for i := range maxPaths + 100 {
		h.root(fmt.Sprintf("/usr/local/bin/%05d", i), "")
	}
	if _, got := h.read(PartFiles, testEnv(t), Input{}); !slices.Equal(got.missed, []string{tooMany}) {
		t.Errorf("more paths than are looked at: missed %q", got.missed)
	}
	if len(h.touched) > 2*maxPaths {
		t.Errorf("%d paths were touched", len(h.touched))
	}
}

func TestSecrets(t *testing.T) {
	h, env := sshHost(t)
	h.groups[42] = "shadow"
	asSshd(&env, sshdPrints, 22, nil)
	h.file("/etc/shadow", 0, 42, 0o640, "root:$y$j9T$s3cret:20000")
	h.file("/etc/shadow-", 0, 42, 0o644, "")
	h.file("/etc/gshadow", 0, 42, 0o640, "")
	h.link("/etc/sudoers", "/etc/sudoers.real")
	h.file("/etc/sudoers.real", 1000, 1000, 0o440, "")
	f, got := h.read(PartSecrets, env, Input{})
	want := []string{`/etc/shadow root:shadow[] 0640`, `/etc/shadow- root:shadow[] 0644`, `/etc/gshadow root:shadow[] 0640`,
		`/etc/sudoers deploy:1000[] 0440 /etc/sudoers.real`, `/etc/ssh/ssh_host_rsa_key root:root["root"] 0600`, `/etc/ssh/ssh_host_ed25519_key root:root["root"] 0600`}
	if !slices.Equal(lines(f.Secrets), want) || len(got.missed) != 0 {
		t.Errorf("%q, missed %q, want %q", lines(f.Secrets), got.missed, want)
	}
	if len(h.opened) != 0 {
		t.Errorf("%q were opened", h.opened)
	}
	// While sshd refuses its settings its own names of the keys stand for them.
	env.Exec = programs{platform.SshdPath + " -T": core.CmdResult{ExitCode: 255}}
	h.file("/etc/ssh/ssh_host_dsa_key", 0, 0, 0o600, "")
	if f, got = h.read(PartSecrets, env, Input{}); len(f.Secrets) != 7 || len(got.missed) != 0 {
		t.Errorf("sshd refuses: %q, missed %q", lines(f.Secrets), got.missed)
	}
	delete(h.nodes, platform.SshdPath)
	if f, got = h.read(PartSecrets, env, Input{}); len(f.Secrets) != 4 || len(got.missed) != 0 {
		t.Errorf("without a server: %q, missed %q", lines(f.Secrets), got.missed)
	}
}
