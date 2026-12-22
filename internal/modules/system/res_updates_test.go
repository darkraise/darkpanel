package system

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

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

// readUpdates is the updates resource, read again.
func (h *sysHost) readUpdates(t *testing.T) Updates {
	t.Helper()
	invalidateUpdates("h1")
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
	h.run(read, "Inst openssl [3.0.2-0ubuntu1.15] (3.0.2-0ubuntu1.18 Ubuntu:22.04/jammy-security [amd64])\nInst curl [7.81.0-1] (7.81.0-1ubuntu1.20 Ubuntu:22.04/jammy-updates [amd64])\nRemv oldlib [1.0]\n2 upgraded, 0 newly installed, 1 to remove and 2 not upgraded.\n", 0)
	h.run(phased, "Inst openssl [3.0.2-0ubuntu1.15] (3.0.2-0ubuntu1.18 Ubuntu:22.04/jammy-security [amd64])\nInst curl [7.81.0-1] (7.81.0-1ubuntu1.20 Ubuntu:22.04/jammy-updates [amd64])\nInst systemd [249.11-0ubuntu3.12] (249.11-0ubuntu3.16 Ubuntu:22.04/jammy-updates [amd64])\nRemv oldlib [1.0]\n3 upgraded, 0 newly installed, 1 to remove and 1 not upgraded.\n", 0)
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
	h.file("/var/lib/darkpanel/system/failed-sources", []byte("https://bad.example stable\n"))
	out := h.readResource(t, "updates")
	want := `{"upgradable":[{"name":"curl","from":"7.81.0-1","to":"7.81.0-1ubuntu1.20","origin":"Ubuntu:22.04/jammy-updates","security":false},{"name":"openssl","from":"3.0.2-0ubuntu1.15","to":"3.0.2-0ubuntu1.18","origin":"Ubuntu:22.04/jammy-security","security":true}],"removals":["oldlib"],"heldBack":[{"name":"nginx","version":"1.18.0-6ubuntu14.6","reason":"held","security":false},{"name":"systemd","version":"249.11-0ubuntu3.16","reason":"phased","security":true}],"refreshedAt":"2026-11-19T12:00:00Z","failedSources":["https://bad.example stable"],"dpkgInterrupted":false}`
	if out != want {
		t.Fatalf("updates =\n%s\nwant\n%s", out, want)
	}
	n := len(h.calls())
	_ = h.readResource(t, "updates")
	if len(h.calls()) != n {
		t.Fatal("second read within 60 s ran apt again")
	}
	// Additions to the plan's cases: invalidation and expiry read again.
	invalidateUpdates("h1")
	_ = h.readResource(t, "updates")
	if len(h.calls()) == n {
		t.Fatal("a read after invalidateUpdates answered from the cache")
	}
	n = len(h.calls())
	h.clock.Advance(updatesTTL)
	_ = h.readResource(t, "updates")
	if len(h.calls()) == n {
		t.Fatal("a read 60 s later answered from the cache")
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

			h.waiting("0 upgraded, 0 newly installed, 0 to remove and 5 not upgraded.\n", names...)
			got = nil
			for _, held := range h.readUpdates(t).HeldBack {
				if held.Security {
					got = append(got, held.Name)
				}
			}
			if !slices.Equal(got, c.fixes) {
				t.Errorf("held security fixes %q, want %q", got, c.fixes)
			}
		})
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
