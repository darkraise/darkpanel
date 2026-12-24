package docs_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/cli"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/modules"
	"github.com/darkraise/darkpanel/internal/registry"
)

// duPages are the pages of docs/user this file's tests read; the README
// indexes them and the module pages.
var duPages = []string{
	"docs/user/install.md",
	"docs/user/first-admin.md",
	"docs/user/lockout-recovery.md",
	"docs/user/uninstall.md",
	"docs/user/administration.md",
	"docs/user/users-and-roles.md",
	"docs/user/sign-in.md",
	"docs/user/notifications.md",
	"docs/user/metrics-and-alerts.md",
}

// duIndexed are the link targets docs/user/README.md must carry, relative to
// docs/user.
var duIndexed = []string{
	"install.md", "first-admin.md", "lockout-recovery.md", "uninstall.md", "administration.md",
	"users-and-roles.md", "sign-in.md", "notifications.md", "metrics-and-alerts.md",
	"modules/hostinfo.md", "modules/firewall.md", "modules/docker.md", "modules/tailscale.md", "modules/tailnet.md",
	"modules/derp.md", "modules/npm.md", "modules/cloudflare.md", "modules/panel.md", "modules/system.md",
	"modules/services.md", "modules/users.md", "modules/fail2ban.md", "modules/console.md", "modules/jobs.md",
	"modules/tuning.md",
	"../dev/module-guide.md", "../api/README.md", "../versioning.md",
}

// duFlags returns the first submatch of every match of re in the file at rel,
// sorted and without duplicates, failing when none matches.
func duFlags(t *testing.T, rel string, re *regexp.Regexp) []string {
	t.Helper()
	var out []string
	for _, m := range re.FindAllStringSubmatch(dcRead(t, rel), -1) {
		out = append(out, m[1])
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) == 0 {
		t.Fatalf("docs: no flag found in %s with %s", rel, re)
	}
	return out
}

func duDashed(flags []string) []string {
	out := make([]string, len(flags))
	for i, f := range flags {
		out[i] = "--" + f
	}
	return out
}

// TestBackupsScopesSayWhere: the page tells an admin of one host what to ask a
// fleet admin for. An action the controller runs needs its scope on every host,
// also when it is about one.
func TestBackupsScopesSayWhere(t *testing.T) {
	const page = "docs/user/modules/backups.md"
	reg, err := registry.Build()
	if err != nil {
		t.Fatal(err)
	}
	specs := map[string]core.ActionSpec{}
	for _, a := range reg.Actions() {
		specs[a.Spec.Name] = a.Spec
	}
	names := regexp.MustCompile("`(backups\\.[a-z.-]+)`")
	said := 0
	for _, row := range regexp.MustCompile("(?m)^\\| ([^|]+) \\| [^|]+ \\| `([a-z]+)` on (the|every|any) host").FindAllStringSubmatch(dcRead(t, page), -1) {
		for _, m := range names.FindAllStringSubmatch(row[1], -1) {
			spec, ok := specs[m[1]]
			if !ok {
				t.Errorf("%s has a row for %s, which is no action", page, m[1])
				continue
			}
			said++
			where := "the"
			if spec.Side == core.SideController {
				if where = "every"; spec.AnyHostScope {
					where = "any"
				}
			}
			if scope := string(core.RequiredScope(spec)); row[2] != scope || row[3] != where {
				t.Errorf("%s says that %s needs %s on %s host; it needs %s on %s host", page, m[1], row[2], row[3], scope, where)
			}
		}
	}
	if said < 20 {
		t.Errorf("%s says it of %d actions, want them all", page, said)
	}
}

// TestTheRolesPageSaysWhatAnOperatorMayDo: an admin reads the page before
// handing out the role. For what keeps data or runs what an admin set up, it
// names each action that needs `operate`, and none that needs `admin`.
func TestTheRolesPageSaysWhatAnOperatorMayDo(t *testing.T) {
	const page = "docs/user/users-and-roles.md"
	r, err := registry.Build()
	if err != nil {
		t.Fatal(err)
	}
	for module, prefix := range map[string]string{
		"backups": "backups.", "databases": "databases.", "stacks": "stacks.", "docker": "docker.compose.",
		"monitors": "monitors.", "baseline": "baseline.",
	} {
		m := regexp.MustCompile(`(?m)^  - ([^.;]*)\]\(modules/` + module + `\.md\)`).FindStringSubmatch(dcRead(t, page))
		if m == nil {
			t.Errorf("%s has no line on what an operator may do in %s", page, module)
			continue
		}
		for _, a := range r.Actions() {
			scope := core.RequiredScope(a.Spec)
			if !strings.HasPrefix(a.Spec.Name, prefix) || scope == core.ScopeRead {
				continue
			}
			verb := a.Spec.Name[strings.LastIndexByte(a.Spec.Name, '.')+1:]
			if named := regexp.MustCompile(`\b` + verb + `\b`).MatchString(m[1]); named != (scope == core.ScopeOperate) {
				t.Errorf("%s names %s for an operator: %t; it needs %s", page, a.Spec.Name, named, scope)
			}
		}
	}
}

// TestTheRolesPageSaysWhatMembersDoNotRead: it names each module of which a
// change keeps its record from members, and says what else needs an admin.
func TestTheRolesPageSaysWhatMembersDoNotRead(t *testing.T) {
	const page = "docs/user/users-and-roles.md"
	r, err := registry.Build()
	if err != nil {
		t.Fatal(err)
	}
	hidden := map[string]string{
		"backups": "where backups go", "monitors": "what a monitor checks", "cloudflare": "a DNS record",
		"headscale": "the users and devices of a Headscale server", "wireguard": "the hosts and devices of a WireGuard network",
		"docker": "the registry sign-ins of a host",
	}
	says := map[string]bool{}
	for _, a := range r.Actions() {
		if module, _, _ := strings.Cut(a.Spec.Name, "."); a.Spec.AdminRecord && !says[module] {
			says[module] = true
			if hidden[module] == "" {
				t.Errorf("%s keeps its record from members, and %s has no words for it", a.Spec.Name, page)
				continue
			}
			dcSays(t, page, hidden[module])
		}
	}
	if len(says) != len(hidden) {
		t.Errorf("records are kept in %v, want each of %v", says, hidden)
	}
	dcSays(t, page, "for [registry sign-ins](modules/docker.md#registry-sign-ins), [monitors](modules/monitors.md), [DNS records](modules/cloudflare.md#dns-records), "+
		"[Headscale servers](modules/headscale.md) and [WireGuard networks](modules/wireguard.md), and to accept a finding of the security check")
}

func TestDuIndexLinksEveryPage(t *testing.T) {
	var links []string
	for _, target := range duIndexed {
		links = append(links, "]("+target+")")
	}
	dcMentions(t, "docs/user/README.md", links...)
}

// duGuideElsewhere are the modules whose guide is a page of docs/user
// rather than of docs/user/modules, relative to docs/user.
var duGuideElsewhere = map[string]string{"notify": "notifications.md", "metrics": "metrics-and-alerts.md"}

func TestDuEveryModuleHasAPage(t *testing.T) {
	root := dcRoot(t)
	dirs, err := os.ReadDir(filepath.Join(root, "internal", "modules"))
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, m := range modules.All() {
		ids[m.Manifest().ID] = true
	}
	index := dcRead(t, "docs/user/README.md")
	for _, d := range dirs {
		if !d.IsDir() || !ids[d.Name()] {
			continue
		}
		page, ok := duGuideElsewhere[d.Name()]
		if !ok {
			page = "modules/" + d.Name() + ".md"
		}
		if _, err := os.Stat(filepath.Join(root, "docs", "user", filepath.FromSlash(page))); err != nil {
			t.Errorf("docs: module %s has no page docs/user/%s", d.Name(), page)
			continue
		}
		if !strings.Contains(index, "]("+page+")") {
			t.Errorf("docs: docs/user/README.md does not link the page of module %s, %s", d.Name(), page)
		}
	}
}

func TestDuInstall(t *testing.T) {
	// The flags install.sh accepts are its case labels in main.
	flags := duFlags(t, "install.sh.in", regexp.MustCompile(`(?m)^\t\t--([a-z][a-z-]*)\)`))
	want := []string{"agent-advertise", "agent-listen", "base-url", "role", "token-file", "version", "web-listen", "web-port"}
	if !slices.Equal(flags, want) {
		t.Fatalf("docs: install.sh.in accepts %v, want %v; update this test and docs/user/install.md together", flags, want)
	}
	dcMentions(t, "docs/user/install.md", duDashed(flags)...)
	dcMentions(t, "docs/user/install.md",
		"install.sh", "sudo sh install.sh --role controller", "sudo sh install.sh --role agent",
		"sudo darkpanel agent enroll", "darkpanel host create", "darkpanel system install")
}

func TestDuFirstAdmin(t *testing.T) {
	dcMentions(t, "docs/user/first-admin.md",
		"sudo darkpanel user create --username", "darkpanel user activate", "sudo darkpanel user reset-totp", "TOTP", "authenticator")
}

func TestDuLockoutRecovery(t *testing.T) {
	// The commands are generated from the core action names, so the page
	// follows a rename of an action.
	var userCommands []string
	for _, verb := range []string{"core.user.list", "core.user.reset-password", "core.user.reset-totp", "core.user.delete"} {
		if !slices.Contains(dcModuleNames(t, "core"), verb) {
			t.Fatalf("docs: the registry has no action %s", verb)
		}
		userCommands = append(userCommands, "sudo darkpanel "+strings.Join(cli.CommandPath(verb), " "))
	}
	dcMentions(t, "docs/user/lockout-recovery.md", userCommands...)
	dcMentions(t, "docs/user/lockout-recovery.md",
		"sudo darkpanel update rollback --local", "sudo darkpanel update recover",
		"sudo darkpanel firewall rollback --local",
		"sudo darkpanel "+strings.Join(cli.CommandPath("firewall.snapshot.restore"), " ")+" --local")
}

func TestDuUninstall(t *testing.T) {
	// cmd/darkpanel is package main and cannot be imported, so the flags are
	// read from the source of the command that registers them.
	flags := duFlags(t, "cmd/darkpanel/uninstall.go", regexp.MustCompile(`cmd\.Flags\(\)\.[A-Za-z]+Var\(&\w+, "([a-z-]+)"`))
	want := []string{"abort", "keep-data", "module-option", "stop-tasks", "yes"}
	if !slices.Equal(flags, want) {
		t.Fatalf("docs: darkpanel uninstall registers %v, want %v; update this test and docs/user/uninstall.md together", flags, want)
	}
	dcMentions(t, "docs/user/uninstall.md", duDashed(flags)...)
	dcMentions(t, "docs/user/uninstall.md", "sudo darkpanel uninstall")

	var options []string
	for _, m := range modules.All() {
		un, ok := m.(core.Uninstaller)
		if !ok {
			continue
		}
		for _, o := range un.UninstallOptions() {
			for _, v := range o.Values {
				options = append(options, m.Manifest().ID+"."+o.Key+"="+v)
			}
		}
	}
	if len(options) == 0 {
		t.Fatal("docs: no module declares an uninstall option")
	}
	dcMentions(t, "docs/user/uninstall.md", options...)

	// What removing the host administration modules' files does to the host,
	// and the host data uninstall leaves.
	dcMentions(t, "docs/user/uninstall.md",
		"/var/lib/darkpanel-data", "A backup run counts as a task here",
		"/etc/ssh/sshd_config.d/00-darkpanel.conf", "sshd falls back to its other files and defaults",
		"/etc/fail2ban/jail.d/zz-darkpanel.local", "fail2ban falls back to its package defaults",
		"/etc/sysctl.d/99-zz-darkpanel.conf", "kernel parameters fall back to their boot values",
		"/darkpanel.swap", "swapoff", "available memory less 256 MiB",
		"login users", "authorized keys", "passwords stay")
}

func TestDuAdministration(t *testing.T) {
	dcMentions(t, "docs/user/administration.md", dcModuleNames(t, "core")...)

	// Backup, restore and the restore quarantine are hand-written commands
	// of package cli, so their flags are read from the files that add them.
	flag := regexp.MustCompile(`cmd\.Flags\(\)\.[A-Za-z]+\("([a-z0-9-]+)"`)
	backup := duFlags(t, "internal/cli/controller_backup.go", flag)
	if !slices.Contains(backup, "passphrase-file") {
		t.Fatalf("docs: controller_backup.go flags %v lack passphrase-file", backup)
	}
	dcMentions(t, "docs/user/administration.md", duDashed(backup)...)
	dcMentions(t, "docs/user/administration.md", duDashed(duFlags(t, "internal/cli/controller_quarantine.go", flag))...)
	dcMentions(t, "docs/user/administration.md",
		"darkpanel controller backup", "darkpanel controller restore", "darkpanel controller quarantine")
	// What an update or a stop cuts off, and what is taken up again after it.
	dcSays(t, "docs/user/administration.md",
		"A change that the controller makes itself, such as enabling a module, that of a monitor, or one of a DNS record or at Tailscale, has 5 seconds to end",
		"[Monitors](modules/monitors.md) are not checked while the controller is away, and none goes down in the two minutes after it is back",
		"A [security check](modules/baseline.md) that was due meanwhile is made up")
}

var (
	duHeadingRE = regexp.MustCompile(`^(#{1,6}) +\S`)
	duFenceRE   = regexp.MustCompile("^```([A-Za-z]*)\\s*$")
	duCodeRE    = regexp.MustCompile("`[^`]*`")
	duHTMLRE    = regexp.MustCompile(`</?[A-Za-z][^>]*>`)
	duLinkRE    = regexp.MustCompile(`\[([^\]]*)\]\(`)
	duPlanRE    = regexp.MustCompile(`(?i)\b(task [0-9]+|W9-R[0-9]+|register row|wave [0-9]+|coming soon|will be added|TODO)\b`)
)

// TestDuStyle holds the pages to the documentation style: one title first,
// headings that never skip a level, fenced blocks that are tagged, no HTML,
// links whose text says where they go, and no mention of the plan.
func TestDuStyle(t *testing.T) {
	for _, rel := range append([]string{"docs/user/README.md"}, duPages...) {
		lines := strings.Split(dcRead(t, rel), "\n")
		level, titles, inFence := 0, 0, false
		for i, line := range lines {
			at := func(msg string) { t.Errorf("docs: %s:%d: %s: %q", rel, i+1, msg, line) }
			if m := duFenceRE.FindStringSubmatch(line); m != nil || strings.HasPrefix(line, "```") {
				switch {
				case inFence:
					inFence = false
				case m == nil || !slices.Contains([]string{"sh", "json", "text"}, m[1]):
					at("a fenced block must be tagged sh, json or text")
					inFence = true
				default:
					inFence = true
				}
				continue
			}
			if inFence {
				continue
			}
			if m := duHeadingRE.FindStringSubmatch(line); m != nil {
				n := len(m[1])
				if n == 1 {
					titles++
					if i != 0 {
						at("the title must be the first line")
					}
				}
				if n > level+1 {
					at("a heading skips a level")
				}
				level = n
			}
			prose := duCodeRE.ReplaceAllString(line, "")
			if duHTMLRE.MatchString(prose) {
				at("HTML in a page")
			}
			for _, m := range duLinkRE.FindAllStringSubmatch(prose, -1) {
				if text := strings.ToLower(strings.TrimSpace(m[1])); slices.Contains([]string{"", "here", "click here", "link", "this link", "this page", "more"}, text) {
					at("link text does not say where the link goes")
				}
			}
			if duPlanRE.MatchString(prose) {
				at("a page names the plan or promises future work")
			}
		}
		if inFence {
			t.Errorf("docs: %s ends inside a fenced block", rel)
		}
		if titles != 1 {
			t.Errorf("docs: %s has %d titles, want 1", rel, titles)
		}
	}
}
