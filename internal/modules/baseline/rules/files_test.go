package rules

import (
	"time"

	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
)

// file is one that others than root might change.
func file(path, owner, group, mode string, members ...string) facts.File {
	return facts.File{Path: path, Owner: owner, Group: group, Mode: mode, Members: members}
}

func others(files ...facts.File) func(*fixture) {
	return func(f *fixture) { f.Facts.Files = append(f.Facts.Files, files...) }
}

func ofUnit(f facts.File, unit string) facts.File {
	f.Unit = unit
	return f
}

func inHome(f facts.File) facts.File {
	f.Home = true
	return f
}

func leadsTo(f facts.File, target string) facts.File {
	f.Target = target
	return f
}

// secret gives one of the healthy host's secret files another owner or mode,
// or adds one.
func secret(s facts.File) func(*fixture) {
	return func(f *fixture) {
		for i, old := range f.Facts.Secrets {
			if old.Path == s.Path {
				f.Facts.Secrets[i] = s
				return
			}
		}
		f.Facts.Secrets = append(f.Facts.Secrets, s)
	}
}

func setuid(files ...facts.SetuidFile) func(*fixture) {
	return func(f *fixture) { f.Facts.Setuid.Files = append(f.Facts.Setuid.Files, files...) }
}

func kernel(k facts.Kernel) func(*fixture) { return func(f *fixture) { f.Facts.Kernel = &k } }

func kernelLate(f *fixture) { f.fail(facts.PartKernel, facts.ReasonLate) }

// clockFree is a host whose clock nobody sets.
func clockFree(f *fixture) { f.Facts.Kernel.ClockSet = false }

func without(name string) func(*fixture) {
	return func(f *fixture) {
		left := []facts.Package{}
		for _, p := range f.Facts.Packages {
			if p.Name != name {
				left = append(left, p)
			}
		}
		f.Facts.Packages = left
	}
}

const (
	notEveryFile = "The host could not look at every file that root runs. An admin can see why."
	moreFiles    = "The host has more than 200 such files; the rest was not looked at."
	shippedFiles = "/etc/shadow 0640 root shadow; /etc/gshadow 0640 root shadow; /etc/sudoers 0440 root root; /etc/ssh/ssh_host_ed25519_key 0600 root root"
)

var fileCases = []testCase{
	{check: "files.root-runs-writable", name: "none", outcome: pass, read: "no file or folder that others could change"},
	{check: "files.root-runs-writable", name: "an owner", change: others(file("/usr/local/bin/backup.sh", "deploy", "root", "0755", "root")), outcome: finding,
		found: []result{{severity: high, cause: "etc_usr", object: "file:/usr/local/bin/backup.sh", title: "deploy can change /usr/local/bin/backup.sh", value: "deploy",
			read: "owner deploy; group root; mode 0755; members root"}}},
	{check: "files.root-runs-writable", name: "a group, and everybody", change: others(file("/etc/cron.d", "root", "ops", "0775", "anna", "deploy", "root"), file("/etc/profile", "root", "root", "0666")), outcome: finding, found: []result{
		{severity: high, cause: "etc_usr", object: "file:/etc/cron.d", title: "2 accounts can change /etc/cron.d", value: "anna, deploy"},
		{severity: high, cause: "etc_usr", object: "file:/etc/profile", title: "Everybody can change /etc/profile", value: "everybody"},
	}},
	{check: "files.root-runs-writable", name: "an id that no account has", change: others(file("/usr/local/sbin/x", "1005", "root", "0755"), file("/usr/local/sbin/y", "root", "1006", "0775")), outcome: finding, found: []result{
		{severity: low, cause: "etc_usr", object: "file:/usr/local/sbin/x", title: "The user id 1005 can change /usr/local/sbin/x", value: "user id 1005"},
		{severity: low, cause: "etc_usr", object: "file:/usr/local/sbin/y", title: "The group id 1006 can change /usr/local/sbin/y", value: "group id 1006"},
	}},
	{check: "files.root-runs-writable", name: "programs of units", change: others(ofUnit(inHome(file("/home/deploy/run.sh", "deploy", "deploy", "0755", "deploy")), "backup.service"),
		ofUnit(file("/opt/app/bin/serve", "root", "root", "0777"), "app.service")), outcome: finding, found: []result{
		{severity: high, cause: "elsewhere", object: "unit:app.service#bfa4934b", title: "Everybody can change a program that app.service starts", value: "everybody", private: "path /opt/app/bin/serve"},
		{severity: high, cause: "unit", object: "unit:backup.service#5029c3be", title: "deploy can change a program that backup.service starts", value: "deploy", private: "path /home/deploy/run.sh"},
	}},
	{check: "files.root-runs-writable", name: "a link that leads elsewhere", change: others(leadsTo(file("/usr/local/bin/tool", "deploy", "deploy", "0755", "deploy"), "/opt/tool/run")), outcome: finding,
		found: []result{{severity: high, cause: "elsewhere", object: "file:/usr/local/bin/tool", title: "deploy can change /usr/local/bin/tool", value: "deploy"}}},
	{check: "files.root-runs-writable", name: "as Debian ships them", change: others(file("/usr/local", "root", "staff", "2775"), file("/etc/profile", "root", "users", "0644", "anna")), outcome: pass,
		read: "no file or folder that others could change"},
	{check: "files.root-runs-writable", name: "too many", change: func(f *fixture) { f.Facts.Cut = []string{facts.PartFiles} }, outcome: unsure, reason: moreFiles},
	{check: "files.root-runs-writable", name: "one could not be looked at", change: func(f *fixture) { f.partly(facts.PartFiles, "/opt/x: not a directory") }, outcome: unsure, reason: notEveryFile},
	{check: "files.root-runs-writable", name: "none could be looked at", change: func(f *fixture) { f.fail(facts.PartFiles, "read the mount table: x") }, outcome: unsure, reason: notEveryFile},
	{check: "files.root-runs-writable", name: "an old agent", change: func(f *fixture) { f.fail(facts.PartFiles, tooOld) }, outcome: unsure, reason: oldAgent},

	{check: "files.secret-modes", name: "as they are shipped", outcome: pass, read: shippedFiles},
	{check: "files.secret-modes", name: "everybody reads the hashes", change: secret(file("/etc/shadow", "root", "shadow", "0644")), outcome: finding,
		found: []result{{severity: high, cause: "passwords", object: "file:/etc/shadow", title: "Everybody can read /etc/shadow", value: "everybody can read", read: "owner root; group shadow; mode 0644"}}},
	{check: "files.secret-modes", name: "a member of the group shadow", change: secret(file("/etc/shadow", "root", "shadow", "0640", "anna")), outcome: pass, read: shippedFiles},
	{check: "files.secret-modes", name: "a group of its own", change: secret(file("/etc/gshadow-", "root", "ops", "0640", "anna")), outcome: finding,
		found: []result{{severity: high, cause: "passwords", object: "file:/etc/gshadow-", title: "anna can read /etc/gshadow-", value: "anna can read"}}},
	{check: "files.secret-modes", name: "the host's key and sudo's rules", change: both(secret(file("/etc/ssh/ssh_host_ed25519_key", "root", "ssh_keys", "0640", "deploy")),
		secret(file("/etc/sudoers", "root", "root", "0446"))), outcome: finding, found: []result{
		{severity: high, cause: "host_key", object: "file:/etc/ssh/ssh_host_ed25519_key", title: "deploy can read /etc/ssh/ssh_host_ed25519_key", value: "deploy can read"},
		{severity: high, cause: "sudoers", object: "file:/etc/sudoers", title: "Everybody can change /etc/sudoers", value: "everybody can change, everybody can read"},
	}},
	{check: "files.secret-modes", name: "an empty group", change: secret(file("/etc/sudoers", "root", "admin", "0460")), outcome: pass,
		read: "/etc/shadow 0640 root shadow; /etc/gshadow 0640 root shadow; /etc/sudoers 0460 root admin; /etc/ssh/ssh_host_ed25519_key 0600 root root"},
	{check: "files.secret-modes", name: "a member of the group shadow could change the hashes", change: secret(file("/etc/shadow", "root", "shadow", "0660", "anna")), outcome: finding,
		found: []result{{severity: high, cause: "passwords", object: "file:/etc/shadow", title: "anna can change /etc/shadow", value: "anna can change"}}},
	{check: "files.secret-modes", name: "one could not be looked at", change: func(f *fixture) { f.partly(facts.PartSecrets, "/etc/gshadow: x") }, outcome: unsure,
		reason: "The host could not read this: /etc/gshadow: x."},
	{check: "files.secret-modes", name: "none was found", change: func(f *fixture) { f.Facts.Secrets = []facts.File{} }, outcome: unsure, reason: unexplained},
	{check: "files.secret-modes", name: "late", change: func(f *fixture) { f.fail(facts.PartSecrets, facts.ReasonLate) }, outcome: unsure, reason: late},

	{check: "files.setuid-unowned", name: "packages brought them", outcome: pass,
		read: "2 files, all of packages; searched /usr, /etc, /opt, /srv, /tmp, /var/tmp and /dev/shm, and three levels of /home and /root"},
	{check: "files.setuid-unowned", name: "one of nobody", change: setuid(facts.SetuidFile{Path: "/usr/local/bin/x"}), outcome: finding,
		found: []result{{severity: high, cause: "unowned", object: "file:/usr/local/bin/x", title: "/usr/local/bin/x starts as root and belongs to no package", value: "no package"}}},
	{check: "files.setuid-unowned", name: "programs that open the host", change: setuid(facts.SetuidFile{Path: "/usr/bin/python3.13", Package: "python3.13-minimal"}, facts.SetuidFile{Path: "/tmp/bash"},
		facts.SetuidFile{Path: "/usr/bin/findmnt", Package: "util-linux"}), outcome: finding, found: []result{
		{severity: high, cause: "never", object: "file:/tmp/bash", title: "/tmp/bash starts as root, which it never needs", value: "no package"},
		{severity: high, cause: "never", object: "file:/usr/bin/python3.13", title: "/usr/bin/python3.13 starts as root, which it never needs", value: "package python3.13-minimal"},
	}},
	{check: "files.setuid-unowned", name: "the search did not end", change: func(f *fixture) { f.Facts.Setuid.Unfinished = []string{"/home", "/var/tmp"} }, outcome: unsure,
		reason: "The search did not end in /home and /var/tmp."},
	{check: "files.setuid-unowned", name: "the search did not end, and one of nobody", change: both(setuid(facts.SetuidFile{Path: "/opt/x"}), func(f *fixture) { f.Facts.Setuid.Unfinished = []string{"/home"} }), outcome: finding,
		reason: "The search did not end in /home.", found: []result{{severity: high, cause: "unowned", object: "file:/opt/x", title: "/opt/x starts as root and belongs to no package", value: "no package"}}},
	{check: "files.setuid-unowned", name: "late", change: func(f *fixture) { f.fail(facts.PartSetuid, facts.ReasonLate) }, outcome: unsure, reason: late},

	{check: "services.legacy", name: "none", outcome: pass, read: "none of 20 packages is installed"},
	{check: "services.legacy", name: "telnetd", change: pkg("telnetd", "telnet", "ftp"), outcome: finding,
		found: []result{{severity: medium, cause: "installed", object: "package:telnetd", title: "telnetd is installed", value: "installed", read: "telnetd 1.2"}}},
	{check: "services.legacy", name: "a version that looks like two values", change: func(f *fixture) {
		f.Facts.Packages = append(f.Facts.Packages, facts.Package{Name: "nis", Version: "1; 2"})
	}, outcome: finding, found: []result{{severity: medium, cause: "installed", object: "package:nis", title: "nis is installed", value: "installed", read: "nis 1, 2"}}},
	{check: "services.legacy", name: "late", change: packagesLate, outcome: unsure, reason: late},

	{check: "apparmor.off", name: "on", outcome: pass, read: "on; 38 profiles"},
	{check: "apparmor.off", name: "off", change: kernel(facts.Kernel{ClockSet: true}), outcome: finding, found: []result{{severity: medium, cause: "off", title: "AppArmor is off", value: "off", read: "off in the kernel"}}},
	{check: "apparmor.off", name: "no profile", change: kernel(facts.Kernel{AppArmor: true, ClockSet: true}), outcome: finding,
		found: []result{{severity: medium, cause: "no_profiles", title: "AppArmor is on, but has no profile", value: "no profile"}}},
	{check: "apparmor.off", name: "in a container", change: both(kernel(facts.Kernel{}), inContainer), outcome: spared, reason: isContainer},
	{check: "apparmor.off", name: "late", change: kernelLate, outcome: unsure, reason: late},

	{check: "time.unsynced", name: "set", outcome: pass, read: "the kernel's clock is set"},
	{check: "time.unsynced", name: "stopped", change: clockFree, outcome: finding, found: []result{{severity: medium, cause: "stopped", title: "Nothing sets this host's clock", value: "not set"}}},
	{check: "time.unsynced", name: "missing", change: both(clockFree, without("systemd-timesyncd")), outcome: finding, found: []result{{severity: medium, cause: "missing", title: "Nothing sets this host's clock", value: "not set"}}},
	{check: "time.unsynced", name: "just started", change: both(clockFree, func(f *fixture) { f.Facts.OS.UptimeSeconds = int64((14 * time.Minute).Seconds()) }), outcome: unsure,
		reason: "The host started less than 15 minutes ago, and its clock may still be set."},
	{check: "time.unsynced", name: "in a container", change: both(clockFree, inContainer), outcome: spared, reason: isContainer},
	{check: "time.unsynced", name: "late", change: kernelLate, outcome: unsure, reason: late},
}
