package system

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/platform"
)

func TestRebootResource(t *testing.T) {
	cases := []struct {
		name  string
		setup func(h *sysHost)
		want  string
	}{
		{"reboot-required file", func(h *sysHost) {
			h.file("/run/reboot-required", nil)
			h.file("/run/reboot-required.pkgs", []byte("linux-image-6.8.0-48-generic\nlibc6\n"))
		}, `"required":true,"packages":["libc6","linux-image-6.8.0-48-generic"]`},
		{"debian kernel newer than running", func(h *sysHost) {
			h.osRelease("debian", "bookworm", "amd64")
			h.unameR("6.1.0-18-amd64")
			h.file("/proc/version", []byte("Linux version 6.1.0-18-amd64 (debian-kernel@lists.debian.org) #1 SMP PREEMPT_DYNAMIC Debian 6.1.76-1 (2024-02-01)\n"))
			h.dpkgVersions(map[string]string{"linux-image-6.1.0-18-amd64": "6.1.90-1"})
		}, `"required":true,"packages":[],"kernel":{"running":"6.1.76-1","newest":"6.1.90-1"}`},
		{"nothing pending", func(h *sysHost) {
			h.osRelease("debian", "bookworm", "amd64")
			h.unameR("6.1.0-18-amd64")
			h.file("/proc/version", []byte("Linux version 6.1.0-18-amd64 #1 SMP PREEMPT_DYNAMIC Debian 6.1.90-1 (2024-05-01)\n"))
			h.dpkgVersions(map[string]string{"linux-image-6.1.0-18-amd64": "6.1.90-1"})
		}, `"required":false`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newSysHost(t)
			c.setup(h)
			h.run("/usr/sbin/needrestart -b -r l", "NEEDRESTART-SVC: ssh.service\n", 0)
			out := h.readResource(t, "reboot")
			if !strings.Contains(out, c.want) || !strings.Contains(out, `"services":["ssh.service"]`) {
				t.Fatalf("reboot = %s", out)
			}
		})
	}
}

func TestRebootKernelIgnoresMetaPackagesAndReadsTheKernelsOwnDebianVersion(t *testing.T) {
	cases := []struct {
		name  string
		setup func(h *sysHost)
		want  string
	}{
		{"ubuntu meta-package dotted version", func(h *sysHost) {
			h.unameR("6.8.0-45-generic")
			h.dpkgVersions(map[string]string{"linux-image-6.8.0-45-generic": "6.8.0-45.45", "linux-image-generic": "6.8.0.45.45", "linux-image-virtual": "6.8.0.45.45"})
		}, `"required":false`},
		{"ubuntu unsigned kernel", func(h *sysHost) {
			h.unameR("6.8.0-45-generic")
			h.dpkgVersions(map[string]string{"linux-image-unsigned-6.8.0-45-generic": "6.8.0-45.45", "linux-image-unsigned-6.8.0-48-generic": "6.8.0-48.48"})
		}, `"kernel":{"running":"6.8.0-45.45","newest":"6.8.0-48.48"}`},
		{"debian compiler string first", func(h *sysHost) {
			h.osRelease("debian", "bookworm", "amd64")
			h.unameR("6.1.0-18-amd64")
			h.file("/proc/version", []byte("Linux version 6.1.0-18-amd64 (debian-kernel@lists.debian.org) (gcc-12 (Debian 12.2.0-14) 12.2.0, GNU ld (GNU Binutils for Debian) 2.40) #1 SMP PREEMPT_DYNAMIC Debian 6.1.76-1 (2024-02-01)\n"))
			h.dpkgVersions(map[string]string{"linux-image-6.1.0-18-amd64": "6.1.76-1", "linux-image-6.1.0-21-amd64": "6.1.90-1", "linux-image-amd64": "6.1.90-1", "linux-image-6.1.0-21-amd64-dbg": "6.1.99-1"})
		}, `"kernel":{"running":"6.1.76-1","newest":"6.1.90-1"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newSysHost(t)
			c.setup(h)
			h.run("/usr/sbin/needrestart -b -r l", "", 0)
			if out := h.readResource(t, "reboot"); !strings.Contains(out, c.want) {
				t.Fatalf("reboot = %s", out)
			}
		})
	}
}

func TestRebootKernelOnUbuntu(t *testing.T) {
	h := newSysHost(t)
	h.unameR("6.8.0-45-generic")
	h.dpkgVersions(map[string]string{"linux-image-6.8.0-45-generic": "6.8.0-45.45", "linux-image-6.8.0-48-generic": "6.8.0-48.48"})
	if out := h.readResource(t, "reboot"); !strings.Contains(out, `"kernel":{"running":"6.8.0-45.45","newest":"6.8.0-48.48"}`) {
		t.Fatalf("reboot = %s", out)
	}
}

// The brief's docker-ce cases register no apt-cache policy answer, which the
// updateAvailable read needs.
const (
	dockerPolicy    = "/usr/bin/apt-cache policy -- docker-ce"
	dockerPolicyOut = "docker-ce:\n  Installed: 1.0-1\n  Candidate: 5:27.3.1-1~ubuntu.24.04~noble\n"
)

func TestDockerResource(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(h *sysHost)
		substrs []string
	}{
		{"absent, config-files leftover counts as absent", func(h *sysHost) { h.dpkgStatus("docker.io", "deinstall ok config-files") }, []string{`"state":"absent"`}},
		{"distro", func(h *sysHost) { h.installed("docker.io", "runc") }, []string{`"state":"distro","conflicts":["docker.io","runc"]`}},
		{"docker-ce with daemon down and a newer candidate", func(h *sysHost) {
			h.installed("docker-ce")
			h.dockerDaemon(false)
			h.run(dockerPolicy, dockerPolicyOut, 0)
		}, []string{`"state":"docker-ce","version":`, `"running":false`, `"updateAvailable":true`}},
		{"docker-ce with counts and labelled", func(h *sysHost) {
			h.installed("docker-ce")
			h.run(dockerPolicy, dockerPolicyOut, 0)
			h.dockerDaemon(true)
			h.dockerCounts(3, 7, 2, map[string]string{"npm-1": "npm"})
		}, []string{`"running":true`, `"containers":3,"images":7,"volumes":2,"labelled":[{"name":"npm-1","module":"npm"}]`}},
		{"docker-ce at its candidate", func(h *sysHost) {
			h.installed("docker-ce")
			h.run(dockerPolicy, "docker-ce:\n  Installed: 1.0-1\n  Candidate: 1.0-1\n", 0)
			h.dockerDaemon(true)
		}, []string{`"updateAvailable":false`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newSysHost(t)
			c.setup(h)
			out := h.readResource(t, "docker")
			for _, want := range c.substrs {
				if !strings.Contains(out, want) {
					t.Fatalf("docker = %s, want %s", out, want)
				}
			}
		})
	}
}

// timers links apt's two timers as its package does and adds files.
func (h *sysHost) timers(files map[string]string) {
	for _, name := range []string{"apt-daily.timer", "apt-daily-upgrade.timer"} {
		h.file("/etc/systemd/system/timers.target.wants/"+name, []byte("[Timer]\nOnCalendar=*-*-* 6:00\n"))
	}
	for name, text := range files {
		h.file(name, []byte(text))
	}
}

func (h *sysHost) periodic(lists, upgrade string) {
	h.run(shJoin(aptConfig, platform.SystemAptConfigDump()),
		fmt.Sprintf("APT::Periodic \"\";\nAPT::Periodic::Update-Package-Lists %q;\nAPT::Periodic::Unattended-Upgrade %q;\n", lists, upgrade), 0)
}

func TestAutoupdatesResource(t *testing.T) {
	h := newSysHost(t)
	h.installed("unattended-upgrades")
	h.periodic("1", "1")
	h.timers(nil)
	h.file(upgradeStamp, nil)
	h.mtimes[upgradeStamp] = shStart.Add(-30 * time.Hour)
	h.file(distroAutoUpgrades, nil)
	if out := h.readResource(t, "autoupdates"); out != `{"installed":true,"enabled":true,"timers":true,"intervalDays":1,"lastRunAt":"2026-11-18T06:00:00Z","setAt":"2026-11-19T12:00:00Z"}` {
		t.Fatalf("autoupdates = %s", out)
	}
	h = newSysHost(t)
	if out := h.readResource(t, "autoupdates"); out != `{"installed":false,"enabled":false,"timers":false,"intervalDays":0,"lastRunAt":null,"setAt":null}` {
		t.Fatalf("autoupdates of a bare host = %s", out)
	}
}

// TestAutoUpdatesValues: the settings count as apt's own daily script reads
// them, and the file that was written last says since when they stand.
func TestAutoUpdatesValues(t *testing.T) {
	read := func(h *sysHost) AutoUpdates {
		t.Helper()
		var out AutoUpdates
		if err := json.Unmarshal([]byte(h.readResource(t, "autoupdates")), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, c := range []struct {
		lists, upgrade string
		days           int // between two runs, 0 for never
	}{
		{"1", "1", 1}, {"1", "7", 7}, {"1", "1d", 1}, {"1", "14d", 14}, {"always", "always", 1}, {"1", "always", 1}, {"3", "1", 1},
		{"1", "24h", 1}, {"1", "36h", 2}, {"1", "6h", 1}, {"1", "1440m", 1}, {"1", "86401s", 2}, {"1", "1s", 1},
		{"1", "0", 0}, {"0", "1", 0}, {"1", "", 0}, {"", "1", 0}, {"1", "0d", 0}, {"1", "-1", 0}, {"1", "+1", 0}, {"1", "yes", 0}, {"1", "1w", 0},
		{"1", "d", 0}, {"1", "99999999999999999999d", 0}, {"1", "Always", 0},
	} {
		h := newSysHost(t)
		h.periodic(c.lists, c.upgrade)
		if got := read(h); got.Enabled != (c.days > 0) || got.IntervalDays != c.days {
			t.Errorf("lists %q, upgrade %q: enabled %v every %d days, want every %d", c.lists, c.upgrade, got.Enabled, got.IntervalDays, c.days)
		}
	}
	for enable, want := range map[string]bool{"0": false, "1": true, "": true} {
		h := newSysHost(t)
		h.run(shJoin(aptConfig, platform.SystemAptConfigDump()),
			"APT::Periodic::Enable \""+enable+"\";\nAPT::Periodic::Update-Package-Lists \"1\";\nAPT::Periodic::Unattended-Upgrade \"1\";\n", 0)
		if got := read(h); got.Enabled != want || (got.IntervalDays == 1) != want {
			t.Errorf("APT::Periodic::Enable %q: enabled %v every %d days, want %v", enable, got.Enabled, got.IntervalDays, want)
		}
	}

	// apt takes a name in any case and prints that of its first mention.
	h := newSysHost(t)
	h.run(shJoin(aptConfig, platform.SystemAptConfigDump()),
		"APT::periodic \"\";\nAPT::periodic::update-package-lists \"1\";\nAPT::periodic::unattended-upgrade \"7\";\n", 0)
	if got := read(h); !got.Enabled || got.IntervalDays != 7 {
		t.Errorf("names in small letters: enabled %v every %d days, want every 7", got.Enabled, got.IntervalDays)
	}

	// The distribution's file keeps the date it has in its package, so what
	// counts is when it came to this host.
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	for name, c := range map[string]struct {
		at   map[string]time.Time
		want string
	}{
		"the distribution's file alone": {map[string]time.Time{distroAutoUpgrades: day(3)}, "2026-11-03T07:00:00Z"},
		"Darkpanel's is newer":          {map[string]time.Time{distroAutoUpgrades: day(3), autoUpgradesFile: day(9)}, "2026-11-09T07:00:00Z"},
		"the distribution's is newer":   {map[string]time.Time{distroAutoUpgrades: day(12), autoUpgradesFile: day(9)}, "2026-11-12T07:00:00Z"},
	} {
		h := newSysHost(t)
		h.ctimes = c.at
		for name := range c.at {
			h.mtimes[name] = time.Date(2024, 2, 12, 17, 50, 35, 0, time.UTC)
		}
		if got := read(h); got.SetAt == nil || *got.SetAt != c.want {
			t.Errorf("%s: set at %v, want %s", name, got.SetAt, c.want)
		}
	}
}

func TestAutoUpdatesTimers(t *testing.T) {
	const wants, etc, run = "/etc/systemd/system/timers.target.wants/", "/etc/systemd/system/", "/run/systemd/system/"
	for name, c := range map[string]struct {
		files  map[string]string // "" is a link to /dev/null
		remove string
		want   bool
	}{
		"as the package leaves them":   {want: true},
		"an admin's own unit":          {files: map[string]string{etc + "apt-daily.timer": "[Timer]\nOnCalendar=daily\n"}, want: true},
		"one is disabled":              {remove: wants + "apt-daily-upgrade.timer"},
		"the other is disabled":        {remove: wants + "apt-daily.timer"},
		"one is masked":                {files: map[string]string{etc + "apt-daily-upgrade.timer": ""}},
		"one is masked until a reboot": {files: map[string]string{run + "apt-daily.timer": ""}},
	} {
		h := newSysHost(t)
		h.timers(c.files)
		delete(h.files, c.remove)
		var got AutoUpdates
		if err := json.Unmarshal([]byte(h.readResource(t, "autoupdates")), &got); err != nil {
			t.Fatal(err)
		}
		if got.Timers != c.want {
			t.Errorf("%s: timers %v, want %v", name, got.Timers, c.want)
		}
	}
}
