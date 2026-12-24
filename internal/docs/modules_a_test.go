package docs_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/cli"
	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules"
	"github.com/darkraise/darkpanel/internal/modules/firewall/guard"
	"github.com/darkraise/darkpanel/internal/modules/hostinfo"
	"github.com/darkraise/darkpanel/internal/modules/tailscale/link"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
	"github.com/darkraise/darkpanel/internal/registry"
)

// dmPages maps each module this file covers to its page.
var dmPages = map[string]string{
	"hostinfo":  "docs/user/modules/hostinfo.md",
	"firewall":  "docs/user/modules/firewall.md",
	"docker":    "docs/user/modules/docker.md",
	"tailscale": "docs/user/modules/tailscale.md",
	"tailnet":   "docs/user/modules/tailnet.md",
	"system":    "docs/user/modules/system.md",
}

var (
	dmCodeRE = regexp.MustCompile("`[^`]*`")
	dmHTMLRE = regexp.MustCompile(`</?[A-Za-z][^>]*>`)
)

// dmFields returns the JSON names of the fields of typ, with the fields of
// embedded structs flattened in and the "guard" of a guarded
// action left out.
func dmFields(typ reflect.Type) []string {
	var out []string
	for i := range typ.NumField() {
		f := typ.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		switch {
		case f.Anonymous && f.Type.Kind() == reflect.Struct && name == "":
			out = append(out, dmFields(f.Type)...)
		case name == "" || name == "-" || name == "guard" || name == "overrides" || !f.IsExported():
		default:
			out = append(out, name)
		}
	}
	return out
}

// dmInputFields returns the JSON names of the input of the action name.
func dmInputFields(t *testing.T, name string) []string {
	t.Helper()
	reg, err := registry.Build()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range reg.Actions() {
		if a.Spec.Name == name {
			fields := dmFields(a.InputType)
			if len(fields) == 0 {
				t.Fatalf("docs: %s has no input fields", name)
			}
			return fields
		}
	}
	t.Fatalf("docs: the registry has no action %s", name)
	return nil
}

// dmUninstallOptions returns module id's uninstall options as
// <module>.<key>=<value>, one per allowed value.
func dmUninstallOptions(t *testing.T, id string) []string {
	t.Helper()
	var out []string
	for _, m := range modules.All() {
		if un, ok := m.(core.Uninstaller); ok && m.Manifest().ID == id {
			for _, o := range un.UninstallOptions() {
				for _, v := range o.Values {
					out = append(out, id+"."+o.Key+"="+v)
				}
			}
		}
	}
	if len(out) == 0 {
		t.Fatalf("docs: module %s declares no uninstall option", id)
	}
	return out
}

func dmCodes(codes ...errcode.Code) []string {
	out := make([]string, len(codes))
	for i, c := range codes {
		out[i] = string(c)
	}
	return out
}

// TestDmEveryActionAndResourceIsDocumented holds each page to naming every
// action and resource of its module in the registry, with the command the
// CLI generates for it.
func TestDmEveryActionAndResourceIsDocumented(t *testing.T) {
	for id, page := range dmPages {
		names := dcModuleNames(t, id)
		if len(names) == 0 {
			t.Fatalf("docs: the registry has no action or resource of module %s", id)
		}
		dcMentions(t, page, names...)
		var commands []string
		for _, n := range names {
			commands = append(commands, "darkpanel "+strings.Join(cli.CommandPath(n), " "))
		}
		dcMentions(t, page, commands...)
	}
}

// TestDmHostinfo holds the page's field table to a row for each field of the summary.
func TestDmHostinfo(t *testing.T) {
	var rows []string
	for _, f := range dmFields(reflect.TypeFor[hostinfo.Summary]()) {
		rows = append(rows, "\n| `"+f+"` |")
	}
	dcMentions(t, dmPages["hostinfo"], rows...)
}

func TestDmFirewall(t *testing.T) {
	page := dmPages["firewall"]
	dcMentions(t, page, guard.GuardID, string(errcode.PlanGuardFailed))
	dcMentions(t, page, dmCodes(
		errcode.FirewallManualRequired, errcode.FirewallUnsupportedConfiguration, errcode.FirewallUnsupportedIntegration,
		errcode.FirewallDockerUserInUse, errcode.FirewallPredictionMismatch,
	)...)
	dcMentions(t, page, dmInputFields(t, "firewall.docker.set-sources")...)
	dcMentions(t, page, "--confirm-timeout", "--confirm", "sets 10 to 900 seconds", "baseline, which is never pruned", "firewall.reconcile",
		"darkpanel.module")
	dcMentions(t, page, "sudo darkpanel firewall rollback --local",
		"sudo darkpanel "+strings.Join(cli.CommandPath("firewall.snapshot.restore"), " ")+" --local")
	for _, o := range dmUninstallOptions(t, "firewall") {
		dcMentions(t, page, "--module-option "+o)
	}
}

// TestDmDockerBackends holds the pages to what an admin meets on a host whose
// Docker keeps its firewall rules in nftables, or is about to: the inputs, why a
// change is refused, each issue of the Docker card, and what to run when
// Darkpanel is gone or older.
func TestDmDockerBackends(t *testing.T) {
	page := dmPages["firewall"]
	dcMentions(t, page, dmInputFields(t, "firewall.docker.repair")...)
	dcMentions(t, page, "`pinBackend`", "`gateOnly`", "--pin-backend", "--gate-only", "`--manual`",
		`{"firewall-backend": "iptables"}`, "--firewall-backend", "older than 29.0", "29.10.0", "net/ipv6/conf/eth0.100/accept_ra = 2",
		"ufw route allow in on wg0 out on eth0 keeps it", "[Darkpanel Docker table]", "[Docker nftables]", "request.invalid_input")
	code := dmLiterals(t, "../modules/firewall", "../modules/firewall/dockerfw")
	// A row stands on the page, and its text in the code: "<…>" and "{…}" are what the
	// code fills in, of which the page shows the second as it is.
	row := func(texts ...string) (rows []string) {
		for _, text := range texts {
			for _, part := range regexp.MustCompile(`<[^>]*>|\{[^}]*\}`).Split(text, -1) {
				if !strings.Contains(code, part) {
					t.Errorf("no text of the firewall module has %q, which the page explains in %q", part, text)
				}
			}
			rows = append(rows, "\n| `"+strings.NewReplacer("{", "", "}", "").Replace(text)+"` | ")
		}
		return rows
	}
	dcMentions(t, page, row(
		`Docker <version> uses its nftables backend, which Darkpanel supports from Docker 29.10.0: update Docker, or set "firewall-backend" to "iptables" in <file> and restart Docker`,
		"Docker Swarm is on, which Darkpanel does not support with Docker's nftables backend",
		`Docker's firewall rules are switched off ("iptables": false in <file>)`,
		"UFW's iptables variant is not known",
		"install the nftables package so Darkpanel can read every rule",
		"the packet mark {0x1000000} is used by a rule that is not Darkpanel's: <rule>",
		`interface {"}<name>{"} is not Docker's, and Darkpanel's table would take it for Docker's: its name has other characters than letters, digits, '_', '-' and '.'`,

		"the Docker integration is not supported on this host: <reasons>",
		"the Docker integration needs UFW's default for routed traffic to be deny or reject while Docker uses its nftables backend",
		"Docker's backend cannot be kept in {/etc/docker/daemon.json}: <reason>",
		"there is nothing to prepare: Docker uses iptables, and its next start does not use nftables",
		"UFW's default for routed traffic changes to deny{}, and this traffic stops{: }<from> to <to>; set manual: true to {go on}",
		"the Docker integration has set UFW's default for routed traffic to deny{}, and this traffic stops{: }<from> to <to>; set manual: true to {go on}",
		"the snapshot cannot come back while the integration is on and Docker is unavailable: <reason>",
		"{Darkpanel's table for Docker} differs after the change: chain <name>",
		"there is nothing to prepare: UFW is off",
		"install the nftables package: without the program nft neither Docker nor Darkpanel can use nftables",
		"the Docker integration is off, so there is nothing to repair",
		"load {Darkpanel's table for Docker: }<first line of nft>",
		"{Darkpanel's table for Docker} would be larger than {2} MiB",

		"Darkpanel's table for Docker is not loaded.",
		"Darkpanel's table for Docker differs from the stored rules.",
		"UFW lacks the rule for traffic that Darkpanel's table allows ({IPv4}).",
		"UFW lacks the rule for replies to containers ({IPv4}).",
		"Docker's nftables rules are incomplete.",
		"IPv4 forwarding is off.",
		"IPv6 forwarding is off.",
		"IPv4 forwarding is not turned on at boot.",
		"IPv6 forwarding is not turned on at boot.",
		"{eth0} loses its IPv6 route when forwarding is turned on.",
		"UFW lets routed traffic pass by default.",
		"Darkpanel's table is not loaded at boot: its unit is missing or off.",
		`Docker does not start again: "firewall-backend" is set twice.`,
		"Docker starts with nftables next, and Darkpanel's table is not loaded.",
		"Docker writes no firewall rules after its next start.",
		"nftables.service is running.",
		"DOCKER-USER holds rules that stop working at the next start.",
		"Docker's tables have parts that Darkpanel does not know.",
		"Docker's tables could not be read.",
		"IPV6=no in /etc/default/ufw: UFW drops the IPv6 traffic of Docker network <name>",
		"UFW is off.",
	)...)

	// And the other way round: each issue of a Docker on nftables is on the page.
	_, issues, _ := strings.Cut(dcRead(t, page), "\n### What the Docker card says\n")
	reasons := dmIssues(t, "../modules/firewall/dockerfw/health_nft.go")
	if len(reasons) < 15 {
		t.Errorf("only %d issues are found in the code: %q", len(reasons), reasons)
	}
	for _, parts := range reasons {
		for _, part := range parts {
			if !strings.Contains(issues, part) {
				t.Errorf("%s does not explain the issue with %q", page, part)
			}
		}
	}

	const off, remove = "sudo systemctl disable --now darkpanel-docker-gate.service", "sudo nft delete table inet darkpanel_docker"
	dcMentions(t, page, off, remove, "/etc/ufw/darkpanel-docker.nft", "# BEGIN DARKPANEL docker")
	dcMentions(t, "docs/user/lockout-recovery.md", off, remove)
	dcMentions(t, "docs/user/uninstall.md", "sudo ufw default allow routed", "/etc/ufw/darkpanel-docker.nft")
	dcMentions(t, dmPages["docker"], "`pinBackend`", `Docker may change its firewall backend with this update. To stay on iptables, choose "Keep iptables" on the Firewall page first`)
	dcMentions(t, dmPages["system"], "`pinBackend`", "`manual`")
	dcMentions(t, "docs/user/modules/npm.md", "UFW's incoming rules open no container port over IPv4 while Docker uses its nftables backend: turn the Docker integration on, or deploy without opening ports")
}

// dmLiterals returns the text of every string in the Go files of dirs, tests left out.
func dmLiterals(t *testing.T, dirs ...string) string {
	t.Helper()
	var out strings.Builder
	for _, dir := range dirs {
		files, err := filepath.Glob(dir + "/*.go")
		if err != nil || len(files) == 0 {
			t.Fatalf("docs: no Go files in %s: %v", dir, err)
		}
		for _, file := range files {
			if !strings.HasSuffix(file, "_test.go") {
				out.WriteString(strings.Join(dmStrings(t, dmParse(t, file)), "\x00") + "\x00")
			}
		}
	}
	return out.String()
}

func dmParse(t *testing.T, file string) *ast.File {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// dmStrings returns the string literals below a node in their order.
func dmStrings(t *testing.T, n ast.Node) (out []string) {
	t.Helper()
	ast.Inspect(n, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			text, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, text)
		}
		return true
	})
	return out
}

// dmIssues returns the literals of each health issue's reason in a Go file: the first
// text that its function add gets, or the field Reason of an Issue.
func dmIssues(t *testing.T, file string) (out [][]string) {
	t.Helper()
	ast.Inspect(dmParse(t, file), func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if name, ok := n.Fun.(*ast.Ident); ok && name.Name == "add" {
				for _, arg := range n.Args {
					if parts := dmStrings(t, arg); len(parts) > 0 {
						out = append(out, parts)
						break
					}
				}
			}
		case *ast.KeyValueExpr:
			if name, ok := n.Key.(*ast.Ident); ok && name.Name == "Reason" {
				if parts := dmStrings(t, n.Value); len(parts) > 0 {
					out = append(out, parts)
				}
			}
		}
		return true
	})
	return out
}

func TestDmDocker(t *testing.T) {
	page := dmPages["docker"]
	dcMentions(t, page, dmCodes(errcode.DockerEngineUnavailable, errcode.DockerFailed, errcode.DockerNotPossible, errcode.DockerInUse, errcode.DockerOwned, errcode.DockerComposeUnavailable,
		errcode.DockerRegistryRefused, errcode.DockerRegistryUnreachable, errcode.DockerRegistryInvalid, errcode.DockerPullFailed)...)
	dcMentions(t, page, dockerapi.MinAPIVersion, "[redacted]", "darkpanel.module", "has a `provider` key", "--no-build",
		"a remote `include`", "has a `profile`", "com.docker.compose.project",
		"docker.images.check", "image.update_available", "docker.compose_config_changed")
	dcSays(t, page,
		"Whoever writes a stack or Compose file for the host can run every image that its sign-ins can read",
		"Type its name only if you know whose it is",
		"The first sign-in replaces the whole file, and its plan names each entry and setting that goes",
		"Uninstalling Docker with Darkpanel removes the sign-ins. When somebody removed Docker by hand, they stay",
		"While the docker module is off, stacks and databases go on using the sign-ins",
		"Only revoking the token ends its use everywhere")
	if m := regexp.MustCompile(`(?i)[^.]*private registr[^.]*not supported`).FindString(dcRead(t, page)); m != "" {
		t.Errorf("%s says of private registries:%s", page, m)
	}
}

func TestDmTailscale(t *testing.T) {
	page := dmPages["tailscale"]
	dcMentions(t, page, link.GuardID)
	dcMentions(t, page, dmCodes(
		errcode.TailscaleUnavailable, errcode.TailscaleRepoConflict, errcode.TailscalePackagePresent,
		errcode.TailscalePackageHeld, errcode.TailscalePinFailed, errcode.TailscaleOtherNetwork,
		errcode.TailscaleControlUnreachable, errcode.TailscaleClientTooOld, errcode.TailscaleLoginFailed,
	)...)
	dcMentions(t, page, dmInputFields(t, "tailscale.node.login")...)
	dcMentions(t, page, dmInputFields(t, "tailscale.prefs.set")...)
	dcMentions(t, page, "STUN", "DERP")
	for _, o := range dmUninstallOptions(t, "tailscale") {
		dcMentions(t, page, "--module-option "+o)
	}
}

func TestDmTailnet(t *testing.T) {
	page := dmPages["tailnet"]
	dcMentions(t, page, dmCodes(errcode.TailnetPolicyConflict, errcode.TailnetPolicyInvalid)...)
	dcMentions(t, page, dmInputFields(t, "tailnet.account.connect")...)
	dcMentions(t, page, dmInputFields(t, "tailnet.authkey.create")...)
	dcMentions(t, page, "devices:core", "devices:routes", "auth_keys", "policy_file")
	dcMentions(t, page, "`set`", "`delete`", "`addItem`", "`removeItem`", "--tailnet-join", "ETag")
}

// TestDmStyle holds the module pages to the documentation style that
// matters to a reader of the source: one title on the first line, fenced
// blocks that are tagged, and no HTML.
func TestDmStyle(t *testing.T) {
	ids := make([]string, 0, len(dmPages))
	for id := range dmPages {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		rel := dmPages[id]
		titles, inFence := 0, false
		for i, line := range strings.Split(dcRead(t, rel), "\n") {
			if strings.HasPrefix(line, "```") {
				if !inFence && !slices.Contains([]string{"```sh", "```json", "```text"}, strings.TrimSpace(line)) {
					t.Errorf("docs: %s:%d: a fenced block must be tagged sh, json or text: %q", rel, i+1, line)
				}
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			if strings.HasPrefix(line, "# ") {
				titles++
				if i != 0 {
					t.Errorf("docs: %s:%d: the title must be the first line", rel, i+1)
				}
			}
			if prose := dmCodeRE.ReplaceAllString(line, ""); dmHTMLRE.MatchString(prose) {
				t.Errorf("docs: %s:%d: HTML in a page: %q", rel, i+1, line)
			}
		}
		if titles != 1 {
			t.Errorf("docs: %s has %d titles, want 1", rel, titles)
		}
	}
}
