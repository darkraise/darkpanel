package rules

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/report"
)

func release(id, version, codename string) func(*fixture) {
	return func(f *fixture) { f.Facts.OS.ID, f.Facts.OS.Version, f.Facts.OS.Codename = id, version, codename }
}

func at(day string) func(*fixture) {
	return func(f *fixture) {
		t, err := time.Parse(time.RFC3339, day+"T12:00:00Z")
		if err != nil {
			panic(err)
		}
		f.now = t
	}
}

// waiting makes a security update wait that was first seen some days ago.
func waiting(name string, days float64) func(*fixture) {
	return func(f *fixture) {
		f.Updates.Answer.Upgradable = append(f.Updates.Answer.Upgradable, Upgradable{Name: name, From: "1.0", Origin: "Debian:13.8/stable", Security: true})
		f.rows.Updates = append(f.rows.Updates, Update{Package: name, Installed: "1.0", FirstSeen: f.now.Add(-time.Duration(days * float64(day)))})
	}
}

// keptBack is a security update that apt does not install, for a reason.
func keptBack(name, reason string, days float64) func(*fixture) {
	return func(f *fixture) {
		f.Updates.Answer.HeldBack = append(f.Updates.Answer.HeldBack, Held{Name: name, Reason: reason, Security: true})
		f.rows.Updates = append(f.rows.Updates, Update{Package: name, FirstSeen: f.now.Add(-time.Duration(days * float64(day)))})
	}
}

// vendor makes an update of another vendor wait.
func vendor(name, origin string, days float64) func(*fixture) {
	return func(f *fixture) {
		f.Updates.Answer.Upgradable = append(f.Updates.Answer.Upgradable, Upgradable{Name: name, From: "1.0", Origin: origin})
		f.rows.Updates = append(f.rows.Updates, Update{Package: name, Installed: "1.0", FirstSeen: f.now.Add(-time.Duration(days * float64(day)))})
	}
}

// vendorKept is an update of another vendor that apt does not install, for a
// reason.
func vendorKept(name, origin, reason string, days float64) func(*fixture) {
	return func(f *fixture) {
		f.Updates.Answer.HeldBack = append(f.Updates.Answer.HeldBack, Held{Name: name, Origin: origin, Reason: reason})
		f.rows.Updates = append(f.rows.Updates, Update{Package: name, FirstSeen: f.now.Add(-time.Duration(days * float64(day)))})
	}
}

func noUpdates(f *fixture) {
	f.Updates = Read[Updates]{Err: errcode.New(errcode.HostOffline, "host h1 is not connected")}
}

func dpkgInterrupted(f *fixture) { f.Updates.Answer.DpkgInterrupted = true }

func auto(change func(f *fixture, a *AutoUpdates)) func(*fixture) {
	return func(f *fixture) { change(f, f.AutoUpdates.Answer) }
}

// restartDue needs a restart that was first seen some days ago, on a host that
// started some days ago.
func restartDue(seen, started float64) func(*fixture) {
	return func(f *fixture) {
		f.Reboot.Answer = &Reboot{Required: true, Kernel: &Kernel{Running: "6.12.57-1", Newest: "6.12.63-1"}}
		f.rows.Findings = append(f.rows.Findings, Known{Check: "updates.reboot", FirstSeen: f.now.Add(-time.Duration(seen * float64(day)))})
		f.Facts.OS.UptimeSeconds = int64(started * 86400)
	}
}

func inContainer(f *fixture) { f.Facts.OS.Container = "lxc" }

func osLate(f *fixture) { f.fail(facts.PartOS, facts.ReasonLate) }

const (
	isContainer = "This host is a container. Its kernel belongs to the machine around it."
	offlineHost = "The host is offline."
	broken      = "A package installation was interrupted. The waiting updates cannot be read before the packages are repaired."
	noArchive   = "The package lists hold no security archive of the last 7 days, so nobody can see whether a security update waits."
)

func pkg(names ...string) func(*fixture) {
	return func(f *fixture) {
		for _, name := range names {
			f.Facts.Packages = append(f.Facts.Packages, facts.Package{Name: name, Version: "1.2"})
		}
	}
}

func packagesLate(f *fixture) { f.fail(facts.PartPackages, facts.ReasonLate) }

var updateCases = []testCase{
	{check: "os.ended", name: "Debian 13", outcome: pass, read: "Debian 13; last day 2030-06-30"},
	{check: "os.ended", name: "Debian 12 with LTS", change: release("debian", "12", "bookworm"), outcome: pass, read: "Debian 12; last day 2028-06-30"},
	{check: "os.ended", name: "Ubuntu 22.04 soon", change: release("ubuntu", "22.04", "jammy"), outcome: finding,
		found: []result{{severity: low, cause: "ubuntu", title: "Ubuntu 22.04 gets security updates until 1 June 2027", value: "Ubuntu 22.04",
			read: "Ubuntu 22.04; last day 2027-06-01; Ubuntu Pro not attached"}}},
	{check: "os.ended", name: "Ubuntu 22.04 with Pro", change: both(release("ubuntu", "22.04", "jammy"), func(f *fixture) { f.Facts.OS.Pro = true }), outcome: pass,
		read: "Ubuntu 22.04; last day 2032-04-21; Ubuntu Pro attached"},
	{check: "os.ended", name: "Debian 13 ended", change: at("2030-07-01"), outcome: finding,
		found: []result{{severity: critical, cause: "debian", title: "Debian 13 got its last security updates on 30 June 2030", value: "Debian 13"}}},
	{check: "os.ended", name: "a release nobody knows", change: release("debian", "14", "forky"), outcome: unsure,
		reason: "Darkpanel does not know until when Debian 14 gets security updates."},
	{check: "os.ended", name: "late", change: osLate, outcome: unsure, reason: late},

	{check: "updates.security", name: "nothing waits", outcome: pass, read: "no security update waits; security archive of 2026-12-22"},
	{check: "updates.security", name: "since yesterday", change: both(waiting("openssl", 1.2), waiting("curl", 0.2)), outcome: finding,
		found: []result{{severity: low, cause: "waiting", title: "2 security updates wait, the oldest for 1 day", value: "curl, openssl",
			read: "2 of 2 waiting updates hold a security fix; openssl waits since 2026-12-21"}}},
	{check: "updates.security", name: "one since today", change: waiting("openssl", 0.1), outcome: finding,
		found: []result{{severity: low, cause: "waiting", title: "1 security update waits", value: "openssl"}}},
	{check: "updates.security", name: "one for three days", change: waiting("openssl", 3), outcome: finding,
		found: []result{{severity: medium, cause: "waiting", title: "1 security update waits for 3 days", value: "openssl"}}},
	{check: "updates.security", name: "held for nine days", change: both(waiting("curl", 1), keptBack("openssl", "held", 9), keptBack("libssl3", "held", 9)), outcome: finding,
		found: []result{{severity: high, cause: "held", title: "3 security updates wait, the oldest for 9 days", value: "curl, libssl3, openssl"}}},
	{check: "updates.security", name: "blocked", change: keptBack("openssl", "blocked", 1), outcome: finding,
		found: []result{{severity: low, cause: "blocked", title: "1 security update waits for 1 day", value: "openssl"}}},
	{check: "updates.security", name: "blocked beside others", change: both(keptBack("openssl", "blocked", 1), waiting("curl", 0)), outcome: finding,
		found: []result{{severity: low, cause: "waiting", title: "2 security updates wait, the oldest for 1 day", value: "curl, openssl"}}},
	{check: "updates.security", name: "phased", change: keptBack("openssl", "phased", 2), outcome: finding,
		found: []result{{severity: medium, cause: "phased", title: "1 security update waits for 2 days", value: "openssl"}}},
	{check: "updates.security", name: "ordinary ones, and one that is new", change: func(f *fixture) {
		f.Updates.Answer.Upgradable = []Upgradable{{Name: "tzdata", From: "1", Origin: "Debian:13-updates/stable-updates"}, {Name: "linux-image-6.12.63", Origin: "Debian-Security:13/stable-security", Security: true}}
		f.Updates.Answer.HeldBack = []Held{{Name: "udev", Reason: "held"}}
	}, outcome: pass, read: "no security update waits; security archive of 2026-12-22"},
	{check: "updates.security", name: "an old archive", change: func(f *fixture) { f.Updates.Answer.SecurityArchiveAt = f.ago(8) }, outcome: unsure, reason: noArchive},
	{check: "updates.security", name: "no archive", change: func(f *fixture) { f.Updates.Answer.SecurityArchiveAt = ptr("") }, outcome: unsure, reason: noArchive},
	{check: "updates.security", name: "no lists", change: func(f *fixture) { f.Updates.Answer.SecurityArchiveAt = nil }, outcome: unsure, reason: noArchive},
	{check: "updates.security", name: "dpkg was interrupted", change: dpkgInterrupted, outcome: unsure, reason: broken},
	{check: "updates.security", name: "offline", change: noUpdates, outcome: unsure, reason: offlineHost},

	{check: "updates.automatic", name: "they run", outcome: pass, read: "unattended-upgrades on; apt's timers on; interval 1 day; last good run 2026-12-22"},
	{check: "updates.automatic", name: "missing", change: auto(func(_ *fixture, a *AutoUpdates) { *a = AutoUpdates{} }), outcome: finding,
		found: []result{{severity: medium, cause: "missing", title: "Automatic security updates do not run", value: "missing", read: "unattended-upgrades not installed"}}},
	{check: "updates.automatic", name: "off", change: auto(func(_ *fixture, a *AutoUpdates) { a.Enabled, a.IntervalDays = false, 0 }), outcome: finding,
		found: []result{{severity: medium, cause: "off", title: "Automatic security updates do not run", value: "off", read: "unattended-upgrades off; apt's timers on; last good run 2026-12-22"}}},
	{check: "updates.automatic", name: "a timer is off", change: auto(func(_ *fixture, a *AutoUpdates) { a.Timers = false }), outcome: finding,
		found: []result{{severity: medium, cause: "timers", title: "Automatic security updates do not run", value: "timer off"}}},
	{check: "updates.automatic", name: "no good run, and a fix waits", change: both(waiting("openssl", 7), auto(func(f *fixture, a *AutoUpdates) { a.LastRunAt = f.ago(9) })), outcome: finding,
		found: []result{{severity: high, cause: "no_run", title: "Automatic security updates do not run", value: "no good run",
			read: "unattended-upgrades on; apt's timers on; interval 1 day; last good run 2026-12-13; security updates wait for 7 days or more"}}},
	{check: "updates.automatic", name: "off, and nobody knows what waits", change: both(noUpdates, auto(func(_ *fixture, a *AutoUpdates) { *a = AutoUpdates{} })), outcome: finding,
		found: []result{{severity: high, cause: "missing", title: "Automatic security updates do not run", value: "missing",
			read: "unattended-upgrades not installed; whether security updates wait could not be read"}}},
	{check: "updates.automatic", name: "too late", change: func(f *fixture) { f.AutoUpdates = Read[AutoUpdates]{Err: errcode.New(errcode.DeadlineExceeded, "x")} }, outcome: unsure, reason: late},

	{check: "updates.reboot", name: "none", outcome: pass, read: "no restart required"},
	{check: "updates.reboot", name: "a kernel", change: restartDue(3, 30), outcome: finding,
		found: []result{{severity: medium, cause: "due", title: "A restart has been due for 3 days", value: "6.12.63-1", read: "kernel running 6.12.57-1, installed 6.12.63-1; last start 2026-11-22"}}},
	{check: "updates.reboot", name: "packages, just now", change: func(f *fixture) { f.Reboot.Answer = &Reboot{Required: true, Packages: []string{"libc6", "dbus"}} }, outcome: finding,
		found: []result{{severity: medium, cause: "due", title: "A restart is due", value: "dbus, libc6"}}},
	{check: "updates.reboot", name: "nobody says for what", change: func(f *fixture) { f.Reboot.Answer.Required = true }, outcome: finding,
		found: []result{{severity: medium, cause: "due", title: "A restart is due", value: "restart required"}}},
	{check: "updates.reboot", name: "for two weeks", change: restartDue(14, 30), outcome: finding,
		found: []result{{severity: high, cause: "due", title: "A restart has been due for 14 days", value: "6.12.63-1"}}},
	{check: "updates.reboot", name: "in a container", change: both(restartDue(3, 30), inContainer), outcome: spared, reason: isContainer},
	{check: "updates.reboot", name: "perhaps a container", change: osLate, outcome: unsure, reason: late},
	{check: "updates.reboot", name: "the read failed", change: func(f *fixture) { f.Reboot = Read[Reboot]{Err: errors.New("dispatch: broken pipe")} }, outcome: unsure,
		reason: "The host could not read this: Internal error."},

	{check: "apt.unsigned", name: "none", outcome: pass, read: "no source without a signature; no setting that turns the check off"},
	{check: "apt.unsigned", name: "a source and a setting", change: func(f *fixture) {
		f.Facts.Apt = &facts.Apt{Unsigned: []string{"/etc/apt/sources.list.d/vendor.list"}, Settings: []string{"APT::Get::AllowUnauthenticated"}}
	}, outcome: finding, found: []result{
		{severity: high, cause: "source", object: "file:/etc/apt/sources.list.d/vendor.list", title: "apt trusts vendor.list without a signature", value: "signature not checked"},
		{severity: high, cause: "setting", object: "option:APT::Get::AllowUnauthenticated", title: "apt takes packages without a signature: APT::Get::AllowUnauthenticated", value: "true"},
	}},
	{check: "apt.unsigned", name: "late", change: func(f *fixture) { f.fail(facts.PartApt, facts.ReasonLate) }, outcome: unsure, reason: late},
	{check: "apt.unsigned", name: "a file could not be read", change: func(f *fixture) { f.partly(facts.PartApt, "x.list: it is no text") }, outcome: unsure,
		reason: "The host could not read this: x.list: it is no text."},

	{check: "apt.stale", name: "fresh", outcome: pass, read: "refreshed 2026-12-22; security archive of 2026-12-22"},
	{check: "apt.stale", name: "old lists", change: func(f *fixture) {
		f.Updates.Answer.RefreshedAt, f.Updates.Answer.SecurityArchiveAt = f.ago(5), f.ago(6)
	}, outcome: finding,
		found: []result{{severity: medium, cause: "refresh", title: "The package lists are 5 days old", value: "old", read: "refreshed 2026-12-17; security archive of 2026-12-16"}}},
	{check: "apt.stale", name: "never read", change: func(f *fixture) { f.Updates.Answer.RefreshedAt, f.Updates.Answer.SecurityArchiveAt = nil, nil }, outcome: finding,
		found: []result{{severity: medium, cause: "refresh", title: "The package lists were never read", value: "never", read: "no lists"}}},
	{check: "apt.stale", name: "a new cloud image", change: func(f *fixture) { f.Updates.Answer.SecurityArchiveAt = nil }, outcome: finding,
		found: []result{{severity: medium, cause: "refresh", title: "The package lists were never read", value: "never", read: "no lists"}}},
	{check: "apt.stale", name: "a date without lists", change: func(f *fixture) { f.Updates.Answer.RefreshedAt = nil }, outcome: finding,
		found: []result{{severity: medium, cause: "refresh", title: "The package lists were never read", value: "never", read: "no lists"}}},
	{check: "apt.stale", name: "a source failed", change: func(f *fixture) {
		f.Updates.Answer.FailedSources = []string{"https://user:geheim@apt.example.com/debian trixie", "cdrom:[Debian] trixie"}
	}, outcome: finding, found: []result{{severity: medium, cause: "refresh", title: "2 package sources failed at the last refresh", value: "a source without a host name, apt.example.com",
		read: "refreshed 2026-12-22; security archive of 2026-12-22; failed a source without a host name, apt.example.com"}}},
	{check: "apt.stale", name: "an old security archive", change: func(f *fixture) { f.Updates.Answer.SecurityArchiveAt = ptr("2026-12-05T10:00:00Z") }, outcome: finding,
		found: []result{{severity: high, cause: "refresh", title: "The security archive was last read on 5 December (UTC)", value: "security archive old"}}},
	{check: "apt.stale", name: "a new host with the lists of its image", change: func(f *fixture) {
		f.Facts.OS.UptimeSeconds, f.Updates.Answer.RefreshedAt, f.Updates.Answer.SecurityArchiveAt = 60, f.ago(60), f.ago(61)
	}, outcome: finding, found: []result{{severity: medium, cause: "refresh", title: "apt has not read the package lists since this host started", value: "security archive old"}}},
	{check: "apt.stale", name: "a host with the lists of its image after a day", change: func(f *fixture) {
		f.Facts.OS.UptimeSeconds, f.Updates.Answer.RefreshedAt, f.Updates.Answer.SecurityArchiveAt = 86400, f.ago(60), f.ago(61)
	}, outcome: finding, found: []result{{severity: high, cause: "refresh", title: "The security archive was last read on 22 October (UTC)", value: "security archive old"}}},
	{check: "apt.stale", name: "a host that started today, and whose apt ran since", change: func(f *fixture) {
		f.Facts.OS.UptimeSeconds, f.Updates.Answer.SecurityArchiveAt = 7200, f.ago(20)
		f.Updates.Answer.RefreshedAt = ptr(f.now.Add(-time.Hour).UTC().Format(time.RFC3339))
	}, outcome: finding, found: []result{{severity: high, cause: "refresh", title: "The security archive was last read on 2 December (UTC)", value: "security archive old"}}},
	{check: "apt.stale", name: "a security archive of last year", change: func(f *fixture) { f.Updates.Answer.SecurityArchiveAt = ptr("2025-06-05T10:00:00Z") }, outcome: finding,
		found: []result{{severity: high, cause: "refresh", title: "The security archive was last read on 5 June 2025 (UTC)", value: "security archive old"}}},
	{check: "apt.stale", name: "no security archive of Debian", change: func(f *fixture) { f.Updates.Answer.SecurityArchiveAt = ptr("") }, outcome: finding,
		found: []result{{severity: high, cause: "no_debian_archive", title: "The package lists hold no security archive", value: "no security archive", read: "refreshed 2026-12-22; no list of the security archive"}}},
	{check: "apt.stale", name: "no security archive of Ubuntu", change: both(release("ubuntu", "24.04", "noble"), func(f *fixture) { f.Updates.Answer.SecurityArchiveAt = ptr("") }), outcome: finding,
		found: []result{{severity: high, cause: "no_ubuntu_archive", title: "The package lists hold no security archive", value: "no security archive"}}},
	{check: "apt.stale", name: "dpkg was interrupted", change: dpkgInterrupted, outcome: pass, read: "refreshed 2026-12-22; security archive of 2026-12-22"},
	{check: "apt.stale", name: "offline", change: noUpdates, outcome: unsure, reason: offlineHost},

	{check: "packages.unsupported", name: "none", outcome: pass, read: "none of 4 packages is installed"},
	{check: "packages.unsupported", name: "on Debian 13", change: pkg("consul", "dnsdist"), outcome: finding,
		found: []result{{severity: medium, cause: "installed", object: "package:consul", title: "Debian no longer repairs consul", value: "installed", read: "consul 1.2"}}},
	{check: "packages.unsupported", name: "on Debian 12", change: both(release("debian", "12", "bookworm"), pkg("php-horde-core", "pdns-server", "consul", "php-hordeless")), outcome: finding, found: []result{
		{severity: medium, cause: "installed", object: "package:pdns-server", title: "Debian no longer repairs pdns-server", value: "installed"},
		{severity: medium, cause: "installed", object: "package:php-horde-core", title: "Debian no longer repairs php-horde-core", value: "installed"},
		{severity: medium, cause: "installed", object: "package:php-hordeless", title: "Debian no longer repairs php-hordeless", value: "installed"},
	}},
	{check: "packages.unsupported", name: "Ubuntu", change: both(release("ubuntu", "24.04", "noble"), pkg("consul")), outcome: spared, reason: "On Ubuntu the command pro security-status lists such packages."},
	{check: "packages.unsupported", name: "a release nobody knows", change: release("debian", "14", "forky"), outcome: unsure, reason: "Darkpanel does not know which packages Debian 14 no longer repairs."},
	{check: "packages.unsupported", name: "late", change: packagesLate, outcome: unsure, reason: late},
	{check: "packages.unsupported", name: "not every package was listed", change: both(pkg("consul"), func(f *fixture) { f.partly(facts.PartPackages, "x") }), outcome: finding,
		reason: "The host could not read this: x.", found: []result{{severity: medium, cause: "installed", object: "package:consul", title: "Debian no longer repairs consul", value: "installed"}}},

	{check: "packages.vendor-behind", name: "none", outcome: pass, read: "no update of another vendor waits"},
	{check: "packages.vendor-behind", name: "not for long", change: both(vendor("docker-ce", "Docker CE:trixie", 29.9), vendor("tzdata", "Debian:13.8/stable", 60)), outcome: pass, read: "Docker CE waits since 2026-11-22"},
	{check: "packages.vendor-behind", name: "for a month", change: both(vendor("docker-ce", "Docker CE:trixie", 41), vendor("containerd.io", "Docker CE:trixie", 30), vendor("docker-ce-cli", "Docker CE:trixie", 3),
		vendor("kubectl", "isv:kubernetes:core:stable:v1.33:v1.33.0/deb", 35), vendor("tailscale", "Tailscale:pkgs.tailscale.com", 2)), outcome: finding, found: []result{
		{severity: medium, cause: "waiting", object: "archive:Docker CE", title: "2 updates of Docker CE have waited 41 days", value: "containerd.io, docker-ce"},
		{severity: medium, cause: "waiting", object: "archive:isv:kubernetes:core:stable:v1.33", title: "1 update of isv:kubernetes…re:stable:v1.33 has waited 35 days", value: "kubectl"},
	}},
	{check: "packages.vendor-behind", name: "on hold", change: both(vendorKept("docker-ce", "Docker CE:trixie", "held", 41), vendor("containerd.io", "Docker CE:trixie", 35)), outcome: finding,
		found: []result{{severity: medium, cause: "held", object: "archive:Docker CE", title: "2 updates of Docker CE have waited 41 days", value: "containerd.io, docker-ce"}}},
	{check: "packages.vendor-behind", name: "blocked", change: vendorKept("kubelet", "isv:kubernetes:core:stable:v1.33:pkgs.k8s.io", "blocked", 30), outcome: finding,
		found: []result{{severity: medium, cause: "blocked", object: "archive:isv:kubernetes:core:stable:v1.33", title: "1 update of isv:kubernetes…re:stable:v1.33 has waited 30 days", value: "kubelet"}}},
	{check: "packages.vendor-behind", name: "phased", change: vendorKept("tool", "Acme:1/stable", "phased", 30), outcome: finding,
		found: []result{{severity: medium, cause: "phased", object: "archive:Acme", title: "1 update of Acme has waited 30 days", value: "tool"}}},
	{check: "packages.vendor-behind", name: "on hold since last week", change: vendorKept("docker-ce", "Docker CE:trixie", "held", 7), outcome: pass, read: "Docker CE waits since 2026-12-15"},
	{check: "packages.vendor-behind", name: "the distribution's own", change: both(vendorKept("udev", "Debian:13.8/stable", "held", 60), vendor("tzdata", "Ubuntu:24.04/noble-updates", 60),
		vendorKept("local", "", "held", 60)), outcome: pass, read: "no update of another vendor waits"},
	{check: "packages.vendor-behind", name: "dpkg was interrupted", change: dpkgInterrupted, outcome: unsure, reason: broken},
}

// An update that waits already when nobody has looked before counts as 2 days
// old, and as 7 where no automatic updates run. Its title names no age, and it
// goes on from there.
func TestFirstLookAtUpdates(t *testing.T) {
	const n = 44
	first := func(running bool) *fixture {
		f := healthy(t)
		f.rows.UpdatesAt = time.Time{}
		for i := range n {
			f.Updates.Answer.Upgradable = append(f.Updates.Answer.Upgradable, Upgradable{Name: fmt.Sprintf("lib%02d", i), From: "1", Origin: "Debian-Security:13/stable-security", Security: true})
		}
		f.Updates.Answer.Upgradable = append(f.Updates.Answer.Upgradable, Upgradable{Name: "docker-ce", From: "1", Origin: "Docker CE:trixie"})
		f.AutoUpdates.Answer.Installed = running
		return f
	}
	for _, c := range []struct {
		running          bool
		severity         string
		automatic, after string // the severity of updates.automatic, and that of the updates the next day
	}{{true, medium, "", medium}, {false, high, high, high}} {
		f := first(c.running)
		got := f.judge()
		o := f.outcome(t, "updates.security").Findings[0]
		if o.Severity != c.severity || o.Data.Title != "44 security updates wait" {
			t.Errorf("automatic updates %t: %s, %q; want %s without an age", c.running, o.Severity, o.Data.Title, c.severity)
		}
		if strings.Contains(o.Data.Read, "2026") {
			t.Errorf("what was read names a day that nobody saw: %q", o.Data.Read)
		}
		if a := f.outcome(t, "updates.automatic").Findings; c.automatic == "" && a != nil || c.automatic != "" && (len(a) != 1 || a[0].Severity != c.automatic ||
			!strings.HasSuffix(a[0].Data.Read, "; security updates waited before Darkpanel first looked")) {
			t.Errorf("automatic updates %t: updates.automatic came to %+v, want %q without an age", c.running, a, c.automatic)
		}
		if len(got.Updates) != n+1 || !got.UpdatesRead {
			t.Fatalf("%d updates kept, want %d", len(got.Updates), n+1)
		}
		for _, u := range got.Updates {
			if vendor := u.Package == "docker-ce"; u.Assumed == vendor || vendor && !u.FirstSeen.Equal(f.now) {
				t.Errorf("%+v; only the security fixes are taken for older", u)
			}
		}
		// The next day, and once more on the day that makes them high.
		for i, days := range []int{1, 5} {
			f.rows = Rows{Updates: got.Updates, UpdatesAt: f.now}
			f.now = f.now.Add(time.Duration(days) * day)
			f.Updates.Answer.SecurityArchiveAt, f.Updates.Answer.RefreshedAt, f.AutoUpdates.Answer.LastRunAt = f.ago(0), f.ago(0), f.ago(0)
			want := []string{c.after, high}[i]
			if o := f.outcome(t, "updates.security").Findings[0]; o.Severity != want || o.Data.Title != "44 security updates wait" {
				t.Errorf("automatic updates %t, %d days later: %s, %q; want %s", c.running, days, o.Severity, o.Data.Title, want)
			}
			got = f.judge()
		}
	}
}

// Since when an update waits is kept while the same version waits for it.
func TestUpdatesKeepTheirDay(t *testing.T) {
	f := healthy(t)
	seen := f.now.Add(-5 * day)
	f.rows.Updates = []Update{
		{Package: "curl", Installed: "1", FirstSeen: seen}, {Package: "openssl", Installed: "1", FirstSeen: seen},
		{Package: "gone", Installed: "1", FirstSeen: seen}, {Package: "held", FirstSeen: seen}, {Package: "nginx", Installed: "1", FirstSeen: seen},
		{Package: "docker-ce", Installed: "1", FirstSeen: seen},
	}
	f.Updates.Answer.Upgradable = []Upgradable{
		{Name: "curl", From: "1", Security: true}, {Name: "openssl", From: "2", Security: true}, {Name: "held", From: "7", Security: true},
	}
	f.Updates.Answer.HeldBack = []Held{{Name: "nginx", Reason: "held", Security: true}, {Name: "docker-ce", Origin: "Docker CE:trixie", Reason: "held"}}
	want := []Update{
		{Package: "curl", Installed: "1", FirstSeen: seen}, {Package: "held", Installed: "7", FirstSeen: seen},
		{Package: "nginx", Installed: "1", FirstSeen: seen}, {Package: "openssl", Installed: "2", FirstSeen: f.now},
		{Package: "docker-ce", Installed: "1", FirstSeen: seen},
	}
	got := f.judge()
	if fmt.Sprint(got.Updates) != fmt.Sprint(want) || !got.UpdatesRead {
		t.Errorf("kept %v, want %v", got.Updates, want)
	}
	for _, unread := range []func(*fixture){dpkgInterrupted, noUpdates} {
		unread(f)
		if got := f.judge(); got.UpdatesRead || got.Updates != nil {
			t.Errorf("updates that could not be read replace the kept ones: %v", got.Updates)
		}
	}
}

// A restart is due since its finding is known, but never for longer than the
// host is up: one that restarts every night waits for hours only.
func TestRestartAge(t *testing.T) {
	for _, c := range []struct {
		seen, started   float64 // days ago
		title, severity string
	}{
		{0, 200, "A restart is due", medium},
		{40, 0.4, "A restart is due", medium},
		{40, 1.5, "A restart has been due for 1 day", medium},
		{40, 13.9, "A restart has been due for 13 days", medium},
		{40, 14, "A restart has been due for 14 days", high},
		{2.5, 40, "A restart has been due for 2 days", medium},
	} {
		f := healthy(t)
		restartDue(c.seen, c.started)(f)
		got := f.outcome(t, "updates.reboot").Findings[0]
		if got.Data.Title != c.title || got.Severity != c.severity {
			t.Errorf("seen %v days ago, started %v days ago: %q, %s; want %q, %s", c.seen, c.started, got.Data.Title, got.Severity, c.title, c.severity)
		}
		since := min(c.seen, c.started)
		if want := f.now.Add(-time.Duration(since * float64(day))).Add(14 * day).Format(time.RFC3339); c.severity == medium && (got.Data.Rises == nil || *got.Data.Rises != (report.Rise{Severity: high, At: want})) {
			t.Errorf("seen %v days ago, started %v days ago: rises %+v, want high at %s", c.seen, c.started, got.Data.Rises, want)
		}
	}
}
