package system

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
)

// waiting registers sim as both dist-upgrade reads and names as held.
func (h *sysHost) waiting(sim string, held ...string) {
	h.updatesReadable()
	h.run(shJoin(aptGet, platform.SystemAptRead("dist-upgrade", nil, nil)), sim, 0)
	h.run(shJoin(aptGet, platform.SystemAptRead("dist-upgrade", phasedOpts, nil)), sim, 0)
	h.run(shJoin(aptMark, platform.SystemAptMarkShowhold()), strings.Join(held, "\n")+"\n", 0)
}

// readUpdates is the updates resource, read again after a change of the host.
func (h *sysHost) readUpdates(t *testing.T) Updates {
	t.Helper()
	h.touch(dpkgStatus)
	var out Updates
	if err := json.Unmarshal([]byte(h.readResource(t, "updates")), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestUpdatesResource(t *testing.T) {
	h := newSysHost(t)
	read := "/usr/bin/apt-get " + strings.Join(platform.SystemAptRead("dist-upgrade", nil, nil), " ")
	phased := "/usr/bin/apt-get " + strings.Join(platform.SystemAptRead("dist-upgrade", []string{"-o", "APT::Get::Always-Include-Phased-Updates=true"}, nil), " ")
	h.run(read, "The following packages have been kept back:\n  nginx systemd\nInst openssl [3.0.2-0ubuntu1.15] (3.0.2-0ubuntu1.18 Ubuntu:22.04/jammy-security [amd64])\nInst curl [7.81.0-1] (7.81.0-1ubuntu1.20 Ubuntu:22.04/jammy-updates [amd64])\nRemv oldlib [1.0]\n2 upgraded, 0 newly installed, 1 to remove and 2 not upgraded.\n", 0)
	h.run(phased, "The following packages have been kept back:\n  nginx\nInst openssl [3.0.2-0ubuntu1.15] (3.0.2-0ubuntu1.18 Ubuntu:22.04/jammy-security [amd64])\nInst curl [7.81.0-1] (7.81.0-1ubuntu1.20 Ubuntu:22.04/jammy-updates [amd64])\nInst systemd [249.11-0ubuntu3.12] (249.11-0ubuntu3.16 Ubuntu:22.04/jammy-updates [amd64])\nRemv oldlib [1.0]\n3 upgraded, 0 newly installed, 1 to remove and 1 not upgraded.\n", 0)
	h.run("/usr/bin/apt-mark showhold", "nginx\n", 0)
	h.run("/usr/bin/apt-cache policy -- curl nginx openssl systemd", `nginx:
  Installed: 1.18.0-6ubuntu14.4
  Candidate: 1.18.0-6ubuntu14.6
systemd:
  Installed: 249.11-0ubuntu3.12
  Candidate: 249.11-0ubuntu3.16
  Version table:
     249.11-0ubuntu3.16 500 (phased 20%)
        500 http://archive.ubuntu.com/ubuntu jammy-updates/main amd64 Packages
     249.11-0ubuntu3.15 500
        500 http://security.ubuntu.com/ubuntu jammy-security/main amd64 Packages
 *** 249.11-0ubuntu3.12 100
        100 /var/lib/dpkg/status
`, 0)
	h.run("/usr/bin/dpkg --audit", "", 0)
	h.file("/var/lib/apt/periodic/update-success-stamp", nil)
	h.osRelease("ubuntu", "jammy", "amd64")
	h.file("/var/lib/apt/lists/security.ubuntu.com_ubuntu_dists_jammy-security_InRelease", []byte("Origin: Ubuntu\nSuite: jammy-security\nDate: Wed, 18 Nov 2026 07:00:00 UTC\n"))
	h.file("/var/lib/darkpanel/system/failed-sources", []byte("https://bad.example stable\n"))
	out := h.readResource(t, "updates")
	want := `{"upgradable":[{"name":"curl","from":"7.81.0-1","to":"7.81.0-1ubuntu1.20","origin":"Ubuntu:22.04/jammy-updates","security":false},{"name":"openssl","from":"3.0.2-0ubuntu1.15","to":"3.0.2-0ubuntu1.18","origin":"Ubuntu:22.04/jammy-security","security":true}],"removals":["oldlib"],"heldBack":[{"name":"nginx","version":"1.18.0-6ubuntu14.6","origin":"","reason":"held","security":false},{"name":"systemd","version":"249.11-0ubuntu3.16","origin":"Ubuntu:22.04/jammy-updates","reason":"phased","security":true}],"refreshedAt":"2026-11-19T12:00:00Z","securityArchiveAt":"2026-11-18T07:00:00Z","failedSources":["https://bad.example stable"],"dpkgInterrupted":false}`
	if out != want {
		t.Fatalf("updates =\n%s\nwant\n%s", out, want)
	}
	n := len(h.calls())
	_ = h.readResource(t, "updates")
	if len(h.calls()) != n {
		t.Fatal("second read within 60 s ran apt again")
	}
	h.clock.Advance(updatesTTL)
	_ = h.readResource(t, "updates")
	if len(h.calls()) == n {
		t.Fatal("a read 60 s later answered from the cache")
	}
}

// TestUpdatesFollowTheHost: a package change runs in a process of its own, or
// in somebody's shell, so the answer kept for 60 s is told by the host's files
// alone that it is out of date.
func TestUpdatesFollowTheHost(t *testing.T) {
	h := newSysHost(t)
	h.updatesReadable()
	read := func(m module) (ran bool) {
		t.Helper()
		n := len(h.calls())
		if _, err := m.updates(t.Context(), h.env()); err != nil {
			t.Fatal(err)
		}
		return len(h.calls()) > n
	}
	for what, file := range map[string]string{
		"dpkg recorded a package":                    dpkgStatus,
		"dpkg was cut off and left its journal":      dpkgJournal,
		"apt fetched a list":                         aptLists,
		"a refresh ended that found the lists fresh": failedSourcesFile,
	} {
		_ = read(h.mod())
		if read(h.mod()) {
			t.Errorf("%s: apt runs again although nothing changed", what)
		}
		h.touch(file)
		if !read(h.mod()) {
			t.Errorf("%s, and the old answer still stands", what)
		}
	}
	// What changes while apt is read may be missing from the answer.
	busy := h.mod()
	busy.d.listDir = func(name string) ([]string, error) {
		h.touch(dpkgStatus)
		return h.listDir(name)
	}
	h.touch(aptLists)
	if !read(busy) || !read(h.mod()) {
		t.Error("a change in the middle of a read is not read again")
	}
}

// TestSecurityFromTheVersionTable: a package whose ordinary update is newer
// than its last security fix is a security fix still, also while it is held,
// although apt names no security archive for the version it would install.
func TestSecurityFromTheVersionTable(t *testing.T) {
	for _, c := range []struct {
		release, codename string
		fixes             []string // of the five packages set back
		unnamed           []string // those that the simulation calls no security fix
	}{
		{"debian-12", "bookworm", []string{"openssh-sftp-server", "tzdata", "udev"}, []string{"openssh-sftp-server", "udev"}},
		{"debian-13", "trixie", []string{"openssh-sftp-server"}, []string{"openssh-sftp-server"}},
		{"ubuntu-22.04", "jammy", []string{"openssh-sftp-server", "tar", "tzdata", "udev"}, nil},
		{"ubuntu-24.04", "noble", []string{"openssh-sftp-server", "tar", "tzdata", "udev"}, []string{"udev"}},
		{"ubuntu-26.04", "resolute", []string{"openssh-sftp-server", "tar", "tzdata", "udev"}, []string{"udev"}},
	} {
		t.Run(c.release, func(t *testing.T) {
			sim, policy := fixtureBlock(t, c.release, "set-back", 0), fixtureBlock(t, c.release, "set-back", 1)
			names := []string{"base-files", "openssh-sftp-server", "tar", "tzdata", "udev"}
			h := newSysHost(t)
			h.osRelease(strings.Split(c.release, "-")[0], c.codename, "amd64")
			h.run(shJoin(aptCache, platform.SystemAptCachePolicy(names)), policy, 0)
			h.waiting(sim)
			var got, unnamed []string
			for _, u := range h.readUpdates(t).Upgradable {
				if u.Security {
					got = append(got, u.Name)
					if !strings.HasSuffix(u.Origin, "-security") {
						unnamed = append(unnamed, u.Name)
					}
				}
			}
			if !slices.Equal(got, c.fixes) || !slices.Equal(unnamed, c.unnamed) {
				t.Errorf("security fixes %q, of them without the archive's name %q; want %q and %q", got, unnamed, c.fixes, c.unnamed)
			}

			h.waiting("The following packages have been kept back:\n  base-files openssh-sftp-server tar tzdata udev\n0 upgraded, 0 newly installed, 0 to remove and 5 not upgraded.\n", names...)
			got = nil
			for _, held := range h.readUpdates(t).HeldBack {
				if held.Security {
					got = append(got, held.Name)
				}
			}
			if !slices.Equal(got, c.fixes) {
				t.Errorf("held security fixes %q, want %q", got, c.fixes)
			}

			// One of them on hold, and another that a held package needs as it is.
			h.run(shJoin(aptCache, platform.SystemAptCachePolicy(names)), fixtureBlock(t, c.release, "kept-back", 1), 0)
			h.waiting(fixtureBlock(t, c.release, "kept-back", 0), "dp-pin", "tar")
			back := h.readUpdates(t).HeldBack
			if len(back) != 2 || back[0].Name != "tar" || back[0].Reason != "held" || back[1].Name != "tzdata" || back[1].Reason != "blocked" || back[1].Version == "" {
				t.Fatalf("held back %+v, want tar on hold and tzdata blocked", back)
			}
			for _, held := range back {
				if held.Security != slices.Contains(c.fixes, held.Name) {
					t.Errorf("%s is a security fix: %v", held.Name, held.Security)
				}
			}
		})
	}
}

// TestWhyAptKeepsAPackageBack: each package that a full upgrade leaves alone
// is listed once with its reason, whatever keeps it.
func TestWhyAptKeepsAPackageBack(t *testing.T) {
	table := func(section, installed string, security bool) string {
		archive := "noble-updates"
		if security {
			archive = "noble-security"
		}
		return section + ":\n  Installed: " + installed + "\n  Candidate: 2\n  Version table:\n     2 500\n        500 http://archive.ubuntu.com/ubuntu " + archive + "/main amd64 Packages\n"
	}
	names := []string{"behind", "blocked", "foreign", "late", "moved", "native", "phased", "pinned", "replaced"}
	h := newSysHost(t)
	h.run(shJoin(aptCache, platform.SystemAptCachePolicy(names)), table("behind", "1", false)+table("blocked", "1", true)+table("foreign:i386", "1", true)+
		table("late", "1", true)+table("moved", "1", false)+table("native", "1", true)+table("phased", "1", false)+table("pinned", "1", true)+table("replaced", "1", false), 0)
	for _, suite := range []string{"noble-updates", "noble-security"} {
		h.file(aptLists+"/archive.ubuntu.com_ubuntu_dists_"+suite+"_InRelease", []byte("Label: Ubuntu\nSuite: "+suite+"\nVersion: 24.04\n"))
	}
	// "never" is on hold, but not installed, and "fresh" waits for nothing.
	h.waiting("", "fresh", "native:i386", "never", "pinned")
	h.run(shJoin(aptGet, platform.SystemAptRead("dist-upgrade", nil, nil)), `The following packages have been kept back:
  blocked foreign:i386 late native native:i386 phased pinned replaced
The following packages will be upgraded:
  moved
Inst moved [1] (2 Ubuntu:24.04/noble-updates [amd64])
1 upgraded, 0 newly installed, 0 to remove and 8 not upgraded.
`, 0)
	h.run(shJoin(aptGet, platform.SystemAptRead("dist-upgrade", phasedOpts, nil)), `The following packages have been kept back:
  behind blocked foreign:i386 moved native native:i386 pinned
Inst late [1] (2 Ubuntu:24.04/noble-security [amd64])
Inst phased [1] (2 Ubuntu:24.04/noble-updates [amd64])
Remv replaced [1]
2 upgraded, 0 newly installed, 1 to remove and 7 not upgraded.
`, 0)
	const updates, fixes = "Ubuntu:24.04/noble-updates", "Ubuntu:24.04/noble-security"
	want := []Held{
		{"behind", "2", updates, "blocked", false}, {"blocked", "2", fixes, "blocked", true}, {"foreign:i386", "2", fixes, "blocked", true}, {"late", "2", fixes, "phased", true},
		{"native", "2", fixes, "blocked", true}, {"native:i386", "2", fixes, "held", true}, {"phased", "2", updates, "phased", false}, {"pinned", "2", fixes, "held", true}, {"replaced", "2", updates, "blocked", false},
	}
	got := h.readUpdates(t)
	if !slices.Equal(got.HeldBack, want) {
		t.Errorf("held back\n%+v\nwant\n%+v", got.HeldBack, want)
	}
	if len(got.Upgradable) != 1 || got.Upgradable[0].Name != "moved" {
		t.Errorf("upgradable %+v", got.Upgradable)
	}
}

// TestHeldPackagesNameTheirArchive: a package that apt keeps back has the
// origin that a simulation gives it once it is released. Each archive is one
// that apt was tried with, as its policy prints it, with its Release file and
// what the simulation called it.
func TestHeldPackagesNameTheirArchive(t *testing.T) {
	for name, c := range map[string]struct{ archive, file, release, want string }{
		"a suite and a version":     {"http://127.0.0.1:8080/dist stable/main amd64 Packages", "127.0.0.1:8080_dist_dists_stable_InRelease", "Label: Acme Tools\nSuite: stable\nVersion: 2.1\n", "Acme Tools:2.1/stable"},
		"no version":                {"https://download.docker.com/linux/debian trixie/stable amd64 Packages", "download.docker.com_linux_debian_dists_trixie_InRelease", "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\nLabel: Docker CE\nOrigin: Docker\nSuite: trixie\n", "Docker CE:trixie"},
		"characters apt writes out": {"http://127.0.0.1:8080/~me/a_b old/updates/main amd64 Packages", "127.0.0.1:8080_%7eme_a%5fb_dists_old_updates_Release", "Label: Me: tools\nSuite: old\n", "Me: tools:old"},
		"no label":                  {"http://127.0.0.1:8080/nolabel stable/main amd64 Packages", "127.0.0.1:8080_nolabel_dists_stable_Release", "Suite: stable\nVersion: 7\n", "7/stable"},
		"no suites at all":          {"http://127.0.0.1:8080/flat  Packages", "127.0.0.1:8080_flat_InRelease", "Label: isv:acme:core:v1.33\nArchive: deb\n", "isv:acme:core:v1.33:127.0.0.1"},
		"a folder for a suite":      {"http://127.0.0.1:8080/dot ./ Packages", "127.0.0.1:8080_dot_._Release", "Label: Dotted\nSuite: now\n", "Dotted:now"},
		"no Release file":           {"http://127.0.0.1:8080/bare  Packages", "127.0.0.1:8080_bare_Packages", "Package: acme\n", "127.0.0.1"},
		"a folder of the host":      {"file:/srv/file local/main amd64 Packages", "_srv_file_dists_local_Release", "Label: Local files\nSuite: local\n", "Local files:local"},
		"a list of mirrors":         {"mirror+file:/etc/apt/mirror.list trixie/main amd64 Packages", "_etc_apt_mirror.list_dists_trixie_InRelease", "Label: Debian\nSuite: stable\nVersion: 13.7\n", "Debian:13.7/stable"},
	} {
		h := newSysHost(t)
		h.file(aptLists+"/"+c.file, []byte(c.release))
		h.run(shJoin(aptCache, platform.SystemAptCachePolicy([]string{"acme"})), "acme:\n  Installed: 1\n  Candidate: 2\n  Version table:\n"+
			"     3 1\n          1 http://other.example trixie/main amd64 Packages\n     2 500\n        500 "+c.archive+"\n *** 1 100\n        100 /var/lib/dpkg/status\n", 0)
		h.waiting("The following packages have been kept back:\n  acme\n0 upgraded, 0 newly installed, 0 to remove and 1 not upgraded.\n", "acme")
		if got := h.readUpdates(t).HeldBack; len(got) != 1 || got[0].Origin != c.want {
			t.Errorf("%s: %+v, want the origin %q", name, got, c.want)
		}
	}
}

// TestNotEveryVersionTableIsAFix: what is no security fix although a
// security archive offers the package, and the names apt-cache policy is not
// asked for, which go by the archive of the version apt would install.
func TestNotEveryVersionTableIsAFix(t *testing.T) {
	table := func(name, installed string, more ...string) string {
		return name + ":\n  Installed: " + installed + "\n  Candidate: 9\n  Version table:\n" + strings.Join(more, "\n") + "\n"
	}
	const security = "        500 http://security.ubuntu.com/ubuntu noble-security/main amd64 Packages"
	const updates = "        500 http://archive.ubuntu.com/ubuntu noble-updates/main amd64 Packages"
	policy := table("fixed", "5", "     9 500", updates, " *** 5 500", security, "        100 /var/lib/dpkg/status") +
		table("ahead", "7", "     9 500 (phased 20%)", updates, " *** 7 100", "        100 /var/lib/dpkg/status", "     5 500", security) +
		table("lookalike", "1", "     9 500", "        500 https://deb.example.com/noble-security noble/main amd64 Packages", " *** 1 100", "        100 /var/lib/dpkg/status") +
		table("newcomer", "(none)", "     9 500", updates, "     5 500", security) +
		table("waits", "1", "     9 500 (phased 20%)", updates, "     5 500", security, " *** 1 100", "        100 /var/lib/dpkg/status")
	names := []string{"ahead", "brought", "fixed", "lookalike", "newcomer", "waits"}
	h := newSysHost(t)
	h.run(shJoin(aptCache, platform.SystemAptCachePolicy(names)), policy, 0)
	h.waiting(`Inst fixed [5] (9 Ubuntu:24.04/noble-updates [amd64])
Inst ahead [7] (9 Ubuntu:24.04/noble-updates [amd64])
Inst lookalike [1] (9 Example:1/noble [amd64])
Inst newcomer (9 Ubuntu:24.04/noble-updates [amd64])
Inst brought (9 Ubuntu:24.04/noble-security [amd64])
Inst waits [1] (9 Ubuntu:24.04/noble-updates [amd64])
Inst waits:i386 [1] (9 Ubuntu:24.04/noble-updates [i386])
Inst libc6:i386 [1] (9 Ubuntu:24.04/noble-updates, Ubuntu:24.04/noble-security [i386])
6 upgraded, 2 newly installed, 0 to remove and 0 not upgraded.
`)
	want := map[string]bool{"fixed": false, "ahead": false, "lookalike": false, "newcomer": false, "brought": true, "waits": true, "waits:i386": false, "libc6:i386": true}
	got := h.readUpdates(t).Upgradable
	if len(got) != len(want) {
		t.Errorf("%d packages wait, want %d", len(got), len(want))
	}
	for _, u := range got {
		if u.Security != want[u.Name] {
			t.Errorf("%s is a security fix: %v, want %v", u.Name, u.Security, want[u.Name])
		}
	}
}

// TestPolicyTakes500NamesAtATime: a host that nobody patched for years.
func TestPolicyTakes500NamesAtATime(t *testing.T) {
	h := newSysHost(t)
	var sim strings.Builder
	var names []string
	for i := range 1100 {
		n := fmt.Sprintf("lib%04d", i)
		names = append(names, n)
		fmt.Fprintf(&sim, "Inst %s [1] (3 Ubuntu:24.04/noble-updates [amd64])\n", n)
	}
	for chunk := range slices.Chunk(names, 500) {
		var policy strings.Builder
		for _, n := range chunk {
			fmt.Fprintf(&policy, "%s:\n  Installed: 1\n  Candidate: 3\n  Version table:\n     2 500\n        500 http://security.ubuntu.com/ubuntu noble-security/main amd64 Packages\n", n)
		}
		h.run(shJoin(aptCache, platform.SystemAptCachePolicy(chunk)), policy.String(), 0)
	}
	h.waiting(sim.String() + "1100 upgraded, 0 newly installed, 0 to remove and 0 not upgraded.\n")
	fixes := 0
	for _, u := range h.readUpdates(t).Upgradable {
		if u.Security {
			fixes++
		}
	}
	if fixes != len(names) {
		t.Errorf("%d of %d packages are security fixes", fixes, len(names))
	}
}

// TestSecurityArchive reads how old the list of the distribution's own
// security archive is, by the date it was signed with.
func TestSecurityArchive(t *testing.T) {
	const lists = "/var/lib/apt/lists/"
	const signed = "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA512\n\n"
	ubuntu := func(suite, date string) string {
		return signed + "Origin: Ubuntu\nLabel: Ubuntu\nSuite: " + suite + "\nVersion: 24.04\nCodename: noble\nDate: " + date + "\nArchitectures: amd64\nMD5Sum:\n 0 0 main\n"
	}
	debian := func(suite, codename, date string) string {
		return "Origin: Debian\nLabel: Debian-Security\nSuite: " + suite + "\nCodename: " + codename + "\nDate: " + date + "\nValid-Until: Tue, 29 Dec 2026 18:33:18 UTC\nSHA256:\n"
	}
	at := func(s string) *string { return &s }
	for name, c := range map[string]struct {
		id, codename string
		files        map[string]string
		want         *string
	}{
		"Ubuntu": {"ubuntu", "noble", map[string]string{
			"archive.ubuntu.com_ubuntu_dists_noble-updates_InRelease":     ubuntu("noble-updates", "Wed, 18 Nov 2026 14:03:08 UTC"),
			"security.ubuntu.com_ubuntu_dists_noble-security_InRelease":   ubuntu("noble-security", "Tue, 17 Nov 2026 12:06:38 UTC"),
			"security.ubuntu.com_ubuntu_dists_noble-security_main_binary": "",
		}, at("2026-11-17T12:06:38Z")},
		"the newer of a mirror and the archive": {"ubuntu", "noble", map[string]string{
			"mirror.example_ubuntu_dists_noble-security_InRelease":      ubuntu("noble-security", "Sun,  1 Nov 2026  9:00:01 UTC"),
			"security.ubuntu.com_ubuntu_dists_noble-security_InRelease": ubuntu("noble-security", "Sat, 31 Oct 2026 23:00:00 UTC"),
		}, at("2026-11-01T09:00:01Z")},
		"lists of 200 days ago": {"ubuntu", "noble", map[string]string{
			"security.ubuntu.com_ubuntu_dists_noble-security_InRelease": ubuntu("noble-security", "Sun, 03 May 2026 12:00:00 UTC"),
		}, at("2026-05-03T12:00:00Z")},
		"Debian by codename": {"debian", "bookworm", map[string]string{
			"deb.debian.org_debian-security_dists_bookworm-security_InRelease": signed + debian("oldstable-security", "bookworm-security", "Tue, 17 Nov 2026 18:33:18 UTC"),
		}, at("2026-11-17T18:33:18Z")},
		"Debian by suite, unsigned": {"debian", "trixie", map[string]string{
			"deb.debian.org_debian-security_dists_stable-security_Release":     debian("stable-security", "trixie-security", "Tue, 17 Nov 2026 18:33:18 UTC"),
			"deb.debian.org_debian-security_dists_stable-security_Release.gpg": debian("stable-security", "trixie-security", "Wed, 18 Nov 2026 18:33:18 UTC"),
		}, at("2026-11-17T18:33:18Z")},
		"another release's archive": {"debian", "trixie", map[string]string{
			"deb.debian.org_debian-security_dists_bookworm-security_InRelease": debian("oldstable-security", "bookworm-security", "Tue, 17 Nov 2026 18:33:18 UTC"),
		}, at("")},
		"Ubuntu Pro's archive alone": {"ubuntu", "jammy", map[string]string{
			"esm.ubuntu.com_infra_ubuntu_dists_jammy-infra-security_InRelease": "Origin: UbuntuESM\nSuite: jammy-infra-security\nCodename: jammy\nDate: Tue, 17 Nov 2026 18:33:18 UTC\n",
			"esm.ubuntu.com_apps_ubuntu_dists_jammy-security_InRelease":        "Origin: UbuntuESMApps\nSuite: jammy-security\nCodename: jammy\nDate: Tue, 17 Nov 2026 18:33:18 UTC\n",
		}, at("")},
		"a vendor's archive alone": {"ubuntu", "noble", map[string]string{
			"deb.example.com_dists_noble-security_InRelease": "Origin: Example\nSuite: noble-security\nCodename: noble\nDate: Tue, 17 Nov 2026 18:33:18 UTC\n",
		}, at("")},
		"a date nobody can read": {"ubuntu", "noble", map[string]string{
			"security.ubuntu.com_ubuntu_dists_noble-security_InRelease": ubuntu("noble-security", "yesterday"),
		}, at("")},
		"an unsigned source without a Release file": {"ubuntu", "noble", map[string]string{"deb.example.com_._Packages": ""}, at("")},
		"no list yet": {"ubuntu", "noble", map[string]string{"lock": ""}, nil},
		"nothing":     {"ubuntu", "noble", nil, nil},
	} {
		h := newSysHost(t)
		h.osRelease(c.id, c.codename, "amd64")
		h.updatesReadable()
		h.file(refreshStamp, nil)
		for file, text := range c.files {
			h.file(lists+file, []byte(text))
		}
		got := h.readUpdates(t)
		show := func(s *string) string {
			if s == nil {
				return "null"
			}
			return fmt.Sprintf("%q", *s)
		}
		if show(got.SecurityArchiveAt) != show(c.want) || show(got.RefreshedAt) != `"2026-11-19T12:00:00Z"` {
			t.Errorf("%s: the security archive is of %s, refreshed at %s; want %s", name, show(got.SecurityArchiveAt), show(got.RefreshedAt), show(c.want))
		}
	}
}

// TestRefreshedAt is the newest of what says that apt refreshed its lists:
// Ubuntu's stamp of any refresh, apt's own of its daily one, the lists, and
// Darkpanel's record of a refresh that reached every source.
func TestRefreshedAt(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 11, d, 7, 0, 0, 0, time.UTC) }
	const daily = "/var/lib/apt/periodic/update-stamp"
	for name, c := range map[string]struct {
		at     map[string]time.Time
		failed string // the sources Darkpanel's last refresh missed
		want   string
	}{
		"Ubuntu's stamp":                {map[string]time.Time{refreshStamp: day(18), daily: day(17), aptLists: day(3)}, "", "2026-11-18T07:00:00Z"},
		"apt's stamp":                   {map[string]time.Time{refreshStamp: day(2), daily: day(17), aptLists: day(3)}, "", "2026-11-17T07:00:00Z"},
		"the lists":                     {map[string]time.Time{daily: day(17), aptLists: day(18)}, "", "2026-11-18T07:00:00Z"},
		"Darkpanel's refresh":           {map[string]time.Time{failedSourcesFile: day(18), aptLists: day(3)}, "", "2026-11-18T07:00:00Z"},
		"one that missed a source":      {map[string]time.Time{failedSourcesFile: day(18), aptLists: day(3)}, "https://bad.example stable\n", "2026-11-03T07:00:00Z"},
		"only one that missed a source": {map[string]time.Time{failedSourcesFile: day(18)}, "https://bad.example stable\n", ""},
		"nothing":                       {nil, "", ""},
	} {
		h := newSysHost(t)
		h.updatesReadable()
		h.files[failedSourcesFile] = []byte(c.failed)
		h.mtimes = c.at
		got := ""
		var out Updates
		if err := json.Unmarshal([]byte(h.readResource(t, "updates")), &out); err != nil {
			t.Fatal(err)
		}
		if out.RefreshedAt != nil {
			got = *out.RefreshedAt
		}
		if got != c.want {
			t.Errorf("%s: refreshed at %q, want %q", name, got, c.want)
		}
	}
}

func TestUpdatesReportsInterruptedDpkgAsAField(t *testing.T) {
	h := newSysHost(t)
	h.run("/usr/bin/dpkg --audit", "The following packages are only half configured:\n curl\n", 0)
	out := h.readResource(t, "updates")
	if !strings.Contains(out, `"dpkgInterrupted":true`) {
		t.Fatalf("updates = %s", out)
	}
}

func TestSearchIsASubstringFilter(t *testing.T) {
	h := newSysHost(t)
	h.run("/usr/bin/apt-cache pkgnames", "a.out-tools\nabc\nlibva.2\n", 0)
	h.run("/usr/bin/apt-cache policy -- a.out-tools libva.2", "a.out-tools:\n  Installed: (none)\n  Candidate: 1.0\nlibva.2:\n  Installed: (none)\n  Candidate: 2.1\n", 0)
	h.installed("abc")
	out := h.callRead(t, "system.packages.search", `{"term":"a."}`)
	if !strings.HasPrefix(out, `[{"name":"a.out-tools","candidate":`) || strings.Contains(out, `"abc"`) || !strings.Contains(out, `{"name":"libva.2","candidate":`) || !strings.Contains(out, `"installed":false}`) {
		t.Fatalf("search = %s", out)
	}
	if _, err := h.callReadErr("system.packages.search", `{"term":"-o"}`); errcode.From(err).Code != "system.name_invalid" {
		t.Fatalf("option-shaped term not refused: %v", err)
	}
}

// Additions to the plan's cases.

func TestSearchCapsAtFiftyAndMarksInstalled(t *testing.T) {
	h := newSysHost(t)
	var all, policy, first []string
	for i := range 60 {
		n := "lib" + string(rune('a'+i/26)) + string(rune('a'+i%26))
		all = append(all, n)
		if i < 50 {
			first = append(first, n)
			policy = append(policy, n+":\n  Installed: (none)\n  Candidate: 1.0")
		}
	}
	h.run("/usr/bin/apt-cache pkgnames", strings.Join(all, "\n")+"\n", 0)
	h.run("/usr/bin/apt-cache policy -- "+strings.Join(first, " "), strings.Join(policy, "\n")+"\n", 0)
	h.installed("libaa")
	out := h.callRead(t, "system.packages.search", `{"term":"lib"}`)
	if strings.Count(out, `"name":`) != 50 || !strings.HasPrefix(out, `[{"name":"libaa","candidate":"1.0","installed":true}`) {
		t.Fatalf("search = %s", out)
	}
	if out := h.callRead(t, "system.packages.search", `{"term":"zz"}`); out != "[]" {
		t.Fatalf("search with no match = %s, want []", out)
	}
}

func TestPackagesResourceMarksProtected(t *testing.T) {
	h := newSysHost(t)
	h.installed("jq", "openssh-server")
	out := h.readResource(t, "packages")
	if !strings.Contains(out, `{"name":"jq","version":"1.0-1","arch":"amd64","description":"jq package","protected":null}`) ||
		!strings.Contains(out, `{"name":"openssh-server","version":"1.0-1","arch":"amd64","description":"openssh-server package","protected":"remote access to the host"}`) {
		t.Fatalf("packages = %s", out)
	}
}

func TestParseSimReadsOrigins(t *testing.T) {
	sim, err := ParseSim([]byte("Inst libc6 [2.35-0ubuntu3.15] (2.35-0ubuntu3.18 Ubuntu:22.04/jammy-updates, Ubuntu:22.04/jammy-security [amd64])\n1 upgraded, 0 newly installed, 0 to remove and 0 not upgraded.\n"))
	if err != nil {
		t.Fatal(err)
	}
	u := upgradable(sim.Ops[0])
	if len(sim.Ops[0].Origins) != 2 || u.Origin != "Ubuntu:22.04/jammy-security" || !u.Security || u.To != "2.35-0ubuntu3.18" {
		t.Fatalf("op = %+v, upgradable = %+v", sim.Ops[0], u)
	}
}

func TestUpdatesCacheIsPerAgent(t *testing.T) {
	a, b := newSysHost(t), newSysHost(t)
	a.run("/usr/bin/dpkg --audit", "half configured\n", 0)
	if out := a.readResource(t, "updates"); !strings.Contains(out, `"dpkgInterrupted":true`) {
		t.Fatalf("a = %s", out)
	}
	b.updatesReadable()
	if out := b.readResource(t, "updates"); !strings.Contains(out, `"dpkgInterrupted":false`) {
		t.Fatalf("b answered from a's cache: %s", out)
	}
}
