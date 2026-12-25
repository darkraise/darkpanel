package docs_test

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/darkraise/darkpanel/internal/cli"
	"github.com/darkraise/darkpanel/internal/modules/baseline/facts"
	"github.com/darkraise/darkpanel/internal/modules/baseline/rules"
	"github.com/darkraise/darkpanel/internal/registry"
)

// dnPage is one module page and the facts it must state, each verbatim: an error code a refusal answers with, a
// port, a path a module creates on the host, a name the page's reader types or finds.
type dnPage struct {
	module string
	path   string
	facts  []string
}

var dnPages = []dnPage{
	{"derp", "docs/user/modules/derp.md", []string{
		"derp.port_in_use", "derp.not_ready", "derp.region_taken", "derp.no_fallback", "derp.verify_failed",
		"`80/tcp`", "`443/tcp`", "`3478/udp`",
		"/usr/local/lib/darkpanel/derper", "/etc/systemd/system/darkpanel-derper.service", "/var/lib/darkpanel/derp", "darkpanel-derp",
		"-verify-clients", "letsencrypt", "sha256-raw:", "30 days", "omitDefaultRegions", "tailscaled", "an id from 900 to 999",
	}},
	{"wireguard", "docs/user/modules/wireguard.md", []string{
		"wireguard.unsupported", "wireguard.range_in_use", "wireguard.port_in_use", "wireguard.name_in_use", "wireguard.agent_path", "wireguard.agents_unknown",
		"wireguard.not_ready", "wireguard.limit_reached", "wireguard.lockout", "/var/lib/darkpanel/agent/wireguard/office.json",
		"/etc/systemd/system/darkpanel-wg-office.service", "`wg-office`", "`WireGuard office`", "`raw` table of iptables", "the lowest from 51820", "modprobe wireguard", "/etc/modules-load.d",
		"20, and 8 on one host", "| Hosts in a network | 64 |", "| Devices in a network | 100 |", "every 20 seconds", "It is shown once",
		"systemctl disable --now darkpanel-wg-office", "The old key is never accepted again", "--agent-advertise", "--keep-data", "restored from a", "Not part of a network here",
	}},
	{"headscale", "docs/user/modules/headscale.md", []string{
		"headscale.not_deployed", "headscale.already_deployed", "headscale.data_exists", "headscale.data_missing", "headscale.not_ready",
		"headscale.relays_unreachable", "headscale.name_proxied", "headscale.name_taken", "headscale.in_use", "headscale.code_unknown",
		"headscale.policy_changed", "headscale.policy_invalid", "headscale.refused",
		"tailscale.other_network", "tailscale.control_unreachable", "tailscale.login_failed", "tailscale.client_too_old", "npm.certificate_failed",
		"darkpanel-headscale-data", "172.31.254.0/24", "192.168.254.0/24", "/var/lib/darkpanel/agent/headscale-copies",
		"cache-network-maps", "agentOverTailnet", "1,024", "DNS only", "No port of the", "Not deployed by this controller", "it takes back a deployment",
		// The web links to these sections by their names.
		"## Before you start", "### Add a laptop or phone",
	}},
	{"npm", "docs/user/modules/npm.md", []string{
		"npm.not_public", "npm.unsupported_target", "npm.reserved", "npm.setup_failed", "npm.unhealthy",
		"darkpanel-npm", "darkpanel-npm-data", "darkpanel-npm-letsencrypt", "127.0.0.1:81",
		"/var/lib/darkpanel/agent/npm-backups", "Docker 28.0", "user-defined bridge network", "--acme-email", "derp.port_in_use",
		"npm.forward_unanswered", "npm.forward_unresolved", "npm.reconcile", "npm.certificate_failed",
	}},
	{"cloudflare", "docs/user/modules/cloudflare.md", []string{
		"cloud.not_connected", "cloud.auth_failed", "cloud.permission_missing", "cloud.rate_limited", "cloud.conflict",
		"cloud.uncertain_outcome", "cloud.cleanup_pending", "cloudflare.reserved", "cloudflare.unsupported_target",
		"cloudflare.connector_missing", "Cloudflare Tunnel: Edit", "Zone Read", "DNS: Edit",
		"cloudflare.record_locked", "cloudflare.record_quota",
		"cloudflare.mail", "cloudflare.names", "cloudflare.certificates", "cloudflare.origin",
		"darkpanel-cloudflared-", "/var/lib/darkpanel/agent/cloudflare-tokens", "user-defined bridge network", "its own write is overwritten",
	}},
	{"panel", "docs/user/modules/panel.md", []string{
		"panel.wrong_host", "panel.totp_incomplete", "panel.already_exposed", "panel.not_exposed",
		"npm.not_public", "cloudflare.connector_missing", "darkpanel-panel", "dp-panel", "172.31.255.0/24", "9443",
		"sudo darkpanel panel listener revoke", "Panel exposed via", "Let's Encrypt",
	}},
	{"services", "docs/user/modules/services.md", []string{
		"services.protected", "services.network_stack", "services.tailnet_link", "services.module_change", "core.stream_limit",
		"services.journal-follow", "Use Reboot on the System tab", "Darkpanel manages its own units", "--confirmation",
		"RefuseManualStart", "SuccessAction", "systemd-journald.service", "at most 8", "2 MiB",
	}},
	{"users", "docs/user/modules/users.md", []string{
		"users.no_way_in", "auth.step_up_required", "/etc/ssh/sshd_config.d/00-darkpanel.conf", "50-cloud-init.conf",
		"sshd -T", "sshd -t", "usermod --expiredate 1", "/var/lib/darkpanel/users", "3072 bits", "yescrypt",
		"authorizedkeysfile", "Match", "--confirm-timeout", "UID 1000 to 59999", "sshd_config.d/*.conf",
	}},
	{"fail2ban", "docs/user/modules/fail2ban.md", []string{
		"fail2ban.self_ban", "system.removal_refused", "/etc/fail2ban/jail.d/zz-darkpanel.local", "python3-systemd",
		"nftables-multiport", "backend = systemd", "100.64.0.0/10", "fd7a:115c:a1e0::/48", "recidive", "inet f2b-table",
		"CrowdSec", "fail2ban: <n> banned addresses", "reports the firewall unsupported",
	}},
	{"console", "docs/user/modules/console.md", []string{
		"auth.step_up_required", "auth.step_up_unavailable", "auth.step_up_wait", "console.limit", "files.conflict",
		"files.not_text", "module.unavailable", "Update the agent to use the terminal",
		"Turned off on this host by its policy file", "/etc/darkpanel/agent-policy.json", "darkpanel agent policy deny",
		"core.module.enable", "nohup", "tmux", "SIGHUP", "darkpanel-console-", "30 minutes", "12 hours",
		"Terminal needs WebSocket passthrough", "512 MiB", "1 MiB", "console.terminal.open", "console.terminal.close",
		".darkpanel-tmp-", "The agent restarted; open a new terminal",
	}},
	{"jobs", "docs/user/modules/jobs.md", []string{
		"auth.step_up_required", "darkpanel-job-", "/var/lib/darkpanel/jobs", "systemd-analyze calendar", "OnCalendar=",
		"Persistent=", "RandomizedDelaySec=", "/etc/crontab", "/etc/cron.d", "/var/spool/cron/crontabs",
		"darkpanel agent policy deny", "core.module.enable",
	}},
	{"tuning", "docs/user/modules/tuning.md", []string{
		"/etc/sysctl.d/99-zz-darkpanel.conf", "/etc/ufw/sysctl.conf", "/darkpanel.swap", "/etc/fstab", "ext4", "xfs",
		"256 MiB", "64 GiB", "available memory less 256 MiB", "--confirm-timeout", "vm.swappiness",
		"net.ipv4.tcp_congestion_control", "net.ipv4.ip_local_port_range",
	}},
	{"backups", "docs/user/modules/backups.md", []string{
		"restic", "/var/lib/darkpanel-data/restores", "recovery kit", "backups.repo_exists", "backups.busy", "darkpanel agent backup run",
		// Refusals and plans of a PostgreSQL database's restore point to these sections by their names.
		"### Restoring large databases", "### Loading a dump by hand", "### Removing a temporary user by hand", "### Letting users into a restored database",
		"GRANT CONNECT ON DATABASE shop_copy TO reader",
		"backups.superuser_needed", "backups.load_refused", "A dump is loaded with the rights of the users whose data it is",
		"Every statement of the dump then runs as the superuser", "only when you trust all of them", "An owner of the database can cause the refusal",
		"no proof that nobody took it over", "ALTER SYSTEM SET max_locks_per_transaction", "pg_restore -U postgres",
	}},
	{"databases", "docs/user/modules/databases.md", []string{
		"darkpanel-data", "127.0.0.1", "databases.volume_exists", "pg_dump", "mysqldump", "image.update_available", "info",
		"max_locks_per_transaction", "Temporary, made by a restore",
	}},
	{"stacks", "docs/user/modules/stacks.md", []string{
		"stacks.restricted", "DARKPANEL_STACK_DATA", "Trusted with root", "system:auto-deploy", "Host key trusted on first use",
	}},
	{"monitors", "docs/user/modules/monitors.md", []string{
		"monitors.limit", "monitors.not_running", "monitors.undo_refused", "169.254.169.254", "500 monitors", "after 24 hours",
		"/etc/ssl/certs/ca-certificates.crt", "Darkpanel-Monitor", "--input -", "former place checks 200 monitors", "cut off", "10 messages an hour", "60, and after that one every 10 minutes", "rounded down", "400 days", "begin with `*.`",
		"one host checks 200 at most", "up to 200 monitors", "up to 50 monitors", "up to 100 checks", "at most 10 messages an hour", "one such alert at a time",
		"Self-signed ones", "Several servers behind one name", "certificate that ends first counts", "STARTTLS", "HTTP/2", "Proxies",
		"`/etc/hosts`", "`/healthz`", "without a sign-in", "auth.forbidden", "has no list of trusted authorities",
	}},
	{"baseline", "docs/user/modules/baseline.md", []string{
		"baseline.not_running", "baseline.finding_changed", "module.unavailable", "New security findings", "once a day", "It changes nothing",
		"medium after 2 days, high after 7 days", "more than 3 days old", "high after 14 days", "Medium 30 days after", "180 days before",
		"Portainer, Traefik and Watchtower", "sudo rules that come from LDAP", "a second SSH server", "a firewall of your provider",
		"addresses that a router forwards", "files on network drives", "a host that lies", "a script or a line of a cron file",
		"archive is more than 7 days old", "interval and 2 days more",
		// What never leaves the host.
		"only the name of the method", "commands of sudo rules", "a unit starts its", "Environment variables and commands of containers",
		"addresses of package sources", "SSH keys themselves", "start options", "private host keys", "token of Ubuntu Pro",
	}},
}

// dnNoActions are the modules whose page documents channels and file
// endpoints rather than actions.
var dnNoActions = []string{"console"}

// dnSections are the level-two headings every page has, in this order.
var dnSections = []string{
	"## Overview", "## Before you start", "## Use it in the web UI", "## Use it from the CLI",
	"## What it changes on the host", "## When something goes wrong",
}

var (
	dnFenceTags = []string{"sh", "json", "text", "nginx"}
	// dnInternalRE finds words that name the plan, the wave or the register a page must never mention.
	dnInternalRE = regexp.MustCompile(`(?i)\b(wave [0-9]|register row|W[0-9]+-R[0-9]+|task [0-9]+|plan [0-9])`)
	// dnHTMLRE finds an HTML tag outside inline code, which dnInlineRE removes first.
	dnHTMLRE   = regexp.MustCompile(`</?[a-z][a-z0-9]*[ />]`)
	dnInlineRE = regexp.MustCompile("`[^`]*`")
)

func TestDnPagesNameEveryAction(t *testing.T) {
	for _, p := range dnPages {
		t.Run(p.module, func(t *testing.T) {
			names := dcModuleNames(t, p.module)
			if slices.Contains(dnNoActions, p.module) {
				if len(names) != 0 {
					t.Fatalf("module %s now has actions %v; take it out of dnNoActions", p.module, names)
				}
				return
			}
			if len(names) == 0 {
				t.Fatalf("module %s has no action or resource to document", p.module)
			}
			dcMentions(t, p.path, names...)
		})
	}
}

// TestDnUndoIsPromisedOnlyWhereThereIsOne checks that no page sends its reader
// to `change undo` for an action without an undo handler.
func TestDnUndoIsPromisedOnlyWhereThereIsOne(t *testing.T) {
	reg, err := registry.Build()
	if err != nil {
		t.Fatal(err)
	}
	undoes := map[string]bool{}
	for _, a := range reg.Actions() {
		undoes[a.Spec.Name] = a.Handler.Inverse != nil
	}
	pages, err := filepath.Glob(filepath.Join(dcRoot(t), "docs/user/modules/*.md"))
	if err != nil || len(pages) == 0 {
		t.Fatalf("docs: module pages %v, %v", pages, err)
	}
	for _, page := range pages {
		page = "docs/user/modules/" + filepath.Base(page)
		for line := range strings.Lines(dcRead(t, page)) {
			name, _, ok := strings.Cut(strings.TrimPrefix(line, "| `"), "` |")
			if undo, action := undoes[name]; ok && action && !undo && strings.Contains(line, "Undo with `change undo`") {
				t.Errorf("%s promises an undo of %s, which has none", page, name)
			}
		}
	}
}

func TestDnPagesStateTheirFacts(t *testing.T) {
	for _, p := range dnPages {
		t.Run(p.module, func(t *testing.T) { dcMentions(t, p.path, p.facts...) })
	}
}

// TestDnSecurityCheckNamesEveryCheck: the page's table has each group of
// checks with their titles, in the order the report shows them.
func TestDnSecurityCheckNamesEveryCheck(t *testing.T) {
	const page = "docs/user/modules/baseline.md"
	checks := rules.Checks()
	var groups []string
	titles := map[string][]string{}
	for _, c := range checks {
		if !slices.Contains(groups, c.Group) {
			groups = append(groups, c.Group)
		}
		titles[c.Group] = append(titles[c.Group], c.Title)
	}
	var rows strings.Builder
	for _, g := range groups {
		fmt.Fprintf(&rows, "| %s | %s |\n", g, strings.Join(titles[g], ", "))
	}
	dcMentions(t, page, fmt.Sprintf("The rules are %d checks:", len(checks)), rows.String())
}

// TestDnSecurityCheckSaysWhatItSees: the page names every folder in which the
// check looks for programs that start as root, and that it knows of none
// elsewhere. What it says of a stopped Docker, of an old report and of the end
// of an acceptance holds in every state, there and in the decision record and
// the threat model.
func TestDnSecurityCheckSaysWhatItSees(t *testing.T) {
	const page = "docs/user/modules/baseline.md"
	_, reads, _ := strings.Cut(dcRead(t, page), "### What it reads")
	reads, _, _ = strings.Cut(reads, "\n### ")
	for _, folder := range regexp.MustCompile(`/[a-z/]+`).FindAllString(facts.Searched, -1) {
		if !strings.Contains(reads, "`"+folder+"`") {
			t.Errorf("%s does not say that the check reads %s", page, folder)
		}
	}
	dcSays(t, page, "programs that start as root in other folders",
		"the check asks a stopped Docker nothing",
		"On the tab of a host, the number of critical or high findings stands in its place while any is open.")
	dcSays(t, "docs/adr/0022-monitoring-and-audit.md", "ends when what was found changes or becomes more severe")
	threats := w10tmParse(dcRead(t, w10tmPage)).parts["Security check/Mitigations"]
	for _, name := range dcMissing(strings.Join(threats, "\n"), []string{"A stopped Docker is asked nothing", "internal/modules/firewall/exposure_resource.go", "internal/modules/baseline/facts/walk.go"}) {
		t.Errorf("the mitigations of the security check do not name %q", name)
	}
}

// TestDnTemporaryUserGoesToAnOrdinaryUser: what a restore's temporary user owns
// can hold code of the dump, which runs with the rights of whoever gets it. The
// commands may not hand it to the superuser, who owns every database that was
// added on the Databases tab.
func TestDnTemporaryUserGoesToAnOrdinaryUser(t *testing.T) {
	const page = "docs/user/modules/backups.md"
	_, section, found := strings.Cut(dcRead(t, page), "### Removing a temporary user by hand\n")
	section, _, _ = strings.Cut(section, "\n## ")
	heirs := regexp.MustCompile(`(?:REASSIGN OWNED BY "[^"]*"|OWNER) TO (\S+?)'`).FindAllStringSubmatch(section, -1)
	if !found || len(heirs) == 0 {
		t.Fatalf("%s does not say how to give away what a temporary user owns", page)
	}
	for _, heir := range heirs {
		if heir[1] != "app" {
			t.Errorf("%s gives it to %s, want app, whom the text explains", page, heir[1])
		}
	}
	dcSays(t, page, "`app` for one of the users that the plan of the restore named", "Never name `postgres` there")
}

func TestDnPagesHaveTheirSections(t *testing.T) {
	for _, p := range dnPages {
		t.Run(p.module, func(t *testing.T) {
			lines := strings.Split(dcRead(t, p.path), "\n")
			titles := 0
			next := 0
			for _, line := range lines {
				switch {
				case strings.HasPrefix(line, "# "):
					titles++
				case next < len(dnSections) && line == dnSections[next]:
					next++
				}
			}
			if titles != 1 || !strings.HasPrefix(lines[0], "# ") {
				t.Errorf("%s has %d level-one headings and starts with %q, want one, on the first line", p.path, titles, lines[0])
			}
			if next < len(dnSections) {
				t.Errorf("%s lacks the heading %q, or has it out of order", p.path, dnSections[next])
			}
		})
	}
}

func TestDnPagesFollowTheStyle(t *testing.T) {
	for _, p := range dnPages {
		t.Run(p.module, func(t *testing.T) {
			text := dcRead(t, p.path)
			open := false
			for i, line := range strings.Split(text, "\n") {
				if rest, ok := strings.CutPrefix(line, "```"); ok {
					switch {
					case open && rest != "":
						t.Errorf("%s:%d: a closing fence carries %q", p.path, i+1, rest)
					case !open && !slices.Contains(dnFenceTags, rest):
						t.Errorf("%s:%d: a code block tagged %q, want one of %v", p.path, i+1, rest, dnFenceTags)
					}
					open = !open
				}
				if !open && dnHTMLRE.MatchString(dnInlineRE.ReplaceAllString(line, "")) {
					t.Errorf("%s:%d: HTML in %q", p.path, i+1, line)
				}
			}
			if open {
				t.Errorf("%s ends inside a code block", p.path)
			}
			if m := dnInternalRE.FindString(text); m != "" {
				t.Errorf("%s names %q; a page never names a plan, wave, task or register row", p.path, m)
			}
		})
	}
}

// dnCommand is one command line of a code block tagged sh: the words that name the command and the flags it passes.
type dnCommand struct {
	line  string
	words []string
	flags []string
}

// dnCommands returns the darkpanel command lines of the sh blocks of md. A trailing backslash continues a line; the
// words are those before the first flag or placeholder.
func dnCommands(md string) []dnCommand {
	var cmds []dnCommand
	inSh, in := false, false
	var cur string
	for _, raw := range strings.Split(md, "\n") {
		if rest, ok := strings.CutPrefix(raw, "```"); ok {
			in = !in
			inSh = in && rest == "sh"
			cur = ""
			continue
		}
		if !inSh {
			continue
		}
		line := strings.TrimSpace(raw)
		if cur != "" {
			line = cur + " " + line
		}
		if strings.HasSuffix(line, "\\") {
			cur = strings.TrimSpace(strings.TrimSuffix(line, "\\"))
			continue
		}
		cur = ""
		line = strings.TrimPrefix(strings.TrimPrefix(line, "$ "), "sudo ")
		if !strings.HasPrefix(line, "darkpanel ") {
			continue
		}
		c := dnCommand{line: line}
		for _, f := range strings.Fields(line)[1:] {
			switch {
			case strings.HasPrefix(f, "--"):
				name, _, _ := strings.Cut(strings.TrimPrefix(f, "--"), "=")
				c.flags = append(c.flags, name)
			case len(c.flags) == 0 && !strings.ContainsAny(f[:1], "-<[$'\"|>"):
				c.words = append(c.words, f)
			}
		}
		cmds = append(cmds, c)
	}
	return cmds
}

func TestDnCommandsParse(t *testing.T) {
	md := "text\n```sh\n$ sudo darkpanel panel listener revoke --yes\ndarkpanel derp server deploy \\\n  --host-id <id> --mode=ip\necho hi\nsudo darkpanel npm instance status --local\n```\n```text\ndarkpanel nothing here\n```\n"
	got := dnCommands(md)
	want := []dnCommand{
		{"darkpanel panel listener revoke --yes", []string{"panel", "listener", "revoke"}, []string{"yes"}},
		{"darkpanel derp server deploy --host-id <id> --mode=ip", []string{"derp", "server", "deploy"}, []string{"host-id", "mode"}},
		{"darkpanel npm instance status --local", []string{"npm", "instance", "status"}, []string{"local"}},
	}
	if len(got) != len(want) {
		t.Fatalf("dnCommands found %d commands, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].line != want[i].line || !slices.Equal(got[i].words, want[i].words) || !slices.Equal(got[i].flags, want[i].flags) {
			t.Errorf("command %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestDnCommandsExist(t *testing.T) {
	reg, err := registry.Build()
	if err != nil {
		t.Fatal(err)
	}
	root, err := cli.NewRoot(cli.Options{Registry: reg, Commands: []*cobra.Command{{Use: "serve"}, {Use: "version"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range dnPages {
		t.Run(p.module, func(t *testing.T) {
			for _, c := range dnCommands(dcRead(t, p.path)) {
				cmd, rest, err := root.Find(c.words)
				if err != nil || len(rest) != 0 || cmd == root {
					t.Errorf("%s: %q names no command of the CLI (found %v, leftover %v, error %v)", p.path, c.line, cmd.CommandPath(), rest, err)
					continue
				}
				for _, f := range c.flags {
					if f != "help" && cmd.Flag(f) == nil {
						t.Errorf("%s: %q passes --%s, which %s does not have", p.path, c.line, f, cmd.CommandPath())
					}
				}
			}
		})
	}
}
