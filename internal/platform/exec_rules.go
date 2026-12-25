package platform

import (
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

// TailscaleDebDir is the tailscale module's managed-dir of staged packages
// (spec 4.1).
const TailscaleDebDir = "/var/lib/darkpanel/agent/tailscale-debs"

const aptLockTimeout = "DPkg::Lock::Timeout=120"

var (
	aptVersionPattern = lazyregexp.New(`^[0-9][0-9A-Za-z.+~-]{0,63}$`)
	// aptDebStemPattern is the managed-dir default name pattern, which a
	// staged package's name before ".deb" matches.
	aptDebStemPattern  = lazyregexp.New(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	execNftNamePattern = lazyregexp.New(`^[A-Za-z0-9_.][A-Za-z0-9_.-]{0,63}$`)
)

// errExecVector is a Match refusal and errExecInput one of Stdin; the runner
// reports them without the arguments and the input.
var (
	errExecVector = errors.New("argument vector not allowed")
	errExecInput  = errors.New("input not allowed")
)

var (
	execSystemUsers = []string{"darkpanel", "darkpanel-derp"}
	execUfwVerbs    = []string{
		"allow", "deny", "reject", "limit", "route", "insert", "prepend", "delete", "default", "logging",
		"enable", "disable", "reload",
	}
	execSaveTables  = []string{"filter", "nat", "raw", "mangle", "security"}
	execNftFamilies = []string{"ip", "ip6", "inet", "arp", "bridge", "netdev"}
	// execGateWords are what a rule of gateTable starts with.
	execGateWords = []string{"meta", "ct", "iifname", "oifname", "ip", "ip6", "jump", "accept", "return", "limit", "drop"}
)

// AptUpdateTailscale is APT-1: refresh the Tailscale repository only.
func AptUpdateTailscale() []string {
	return []string{
		"update", "-o", aptLockTimeout, "-o", "Dir::Etc::sourcelist=/etc/apt/sources.list.d/tailscale.list",
		"-o", "Dir::Etc::sourceparts=-", "-o", "APT::Get::List-Cleanup=0",
	}
}

// AptInstallTailscale is APT-2: install or update to the repository's
// current version.
func AptInstallTailscale() []string {
	return []string{"install", "-o", aptLockTimeout, "-y", "tailscale"}
}

// AptInstallVersion is APT-3: install an exact version.
func AptInstallVersion(version string) []string {
	return []string{"install", "-o", aptLockTimeout, "-y", "--allow-downgrades", "tailscale=" + version}
}

// AptStageVersion is APT-4: download a version's package without
// installing it.
func AptStageVersion(version string) []string {
	return []string{
		"install", "-o", aptLockTimeout, "-y", "--allow-downgrades", "--download-only", "--reinstall", "tailscale=" + version,
	}
}

// AptInstallDeb is APT-5: install a staged package, TailscaleDebDir/<name>.deb.
func AptInstallDeb(deb string) []string {
	return []string{"install", "-o", aptLockTimeout, "-y", "--allow-downgrades", deb}
}

// AptRemoveTailscale is APT-6: uninstall.
func AptRemoveTailscale() []string {
	return []string{"remove", "-o", aptLockTimeout, "-y", "tailscale"}
}

// GitPath is the git the stacks module runs. GitPackages is what
// stacks.stack.create installs when it is missing, through SystemAptRun.
const GitPath = "/usr/bin/git"

// GitPackages is the distribution's git package.
var GitPackages = []string{"git"}

// GitLogFormat is the one format git log is given: hash, author, author
// date and subject, separated by the unit separator.
const GitLogFormat = "--format=%H%x1f%an%x1f%aI%x1f%s"

// gitEnv are the variables a git call sets in the clear: no system or user
// configuration, no prompt, the stacks module's configuration as
// GIT_CONFIG_KEY_<i>/GIT_CONFIG_VALUE_<i> pairs, and the ssh command.
// gitSecretEnv is the eighth value, the HTTPS token's header (spec 4).
var (
	gitEnv = append([]string{
		"GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_GLOBAL", "GIT_TERMINAL_PROMPT", "GIT_CONFIG_COUNT", "GIT_SSH_COMMAND",
		"GIT_CONFIG_KEY_7",
	}, gitConfigPairs(7)...)
	gitSecretEnv = []string{"GIT_CONFIG_VALUE_7"}
)

func gitConfigPairs(n int) []string {
	var names []string
	for i := range n {
		names = append(names, "GIT_CONFIG_KEY_"+strconv.Itoa(i), "GIT_CONFIG_VALUE_"+strconv.Itoa(i))
	}
	return names
}

var (
	// gitCheckout is a stack's checkout: <tree>/<stack>/repo.
	gitCheckout = lazyregexp.New(`^/var/lib/darkpanel-data/stacks/[a-z0-9][a-z0-9-]{0,39}/repo$`)
	gitBranch   = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	gitCommit   = lazyregexp.New(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	// gitURL is an https:// or ssh:// URL, or an SSH user@host:path; the
	// stacks module checks the parts, and this keeps every other transport
	// and anything git would read as an option off the vector.
	gitURL = lazyregexp.New(`^(https://|ssh://)[!-~]+$|^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}@[A-Za-z0-9.:\[\]-]+:[!-~]+$`)
)

func gitBranchOK(b string) bool { return gitBranch.MatchString(b) && !strings.Contains(b, "..") }

func gitURLOK(u string) bool { return gitURL.MatchString(u) && !strings.Contains(u, "::") }

// execMatchGit allows the shapes of spec 4: a clone without checkout, a fetch
// of one branch from the stack's URL, rev-parse, log of a commit range,
// archive and a detached checkout of one commit, and the two listings that
// tell what that checkout would replace, each in a stack's checkout. Nothing
// sets configuration on the vector.
func execMatchGit(args []string) error {
	if len(args) == 9 && args[0] == "clone" {
		if !gitBranchOK(args[2]) || !gitURLOK(args[7]) || !gitCheckout.MatchString(args[8]) {
			return errExecVector
		}
		return execOneOf(args, []string{"clone", "--branch", args[2], "--single-branch", "--no-tags", "--no-checkout", "--", args[7], args[8]})
	}
	if len(args) < 3 || args[0] != "-C" || !gitCheckout.MatchString(args[1]) {
		return errExecVector
	}
	rest := args[2:]
	switch rest[0] {
	case "fetch":
		if len(rest) != 6 || !gitURLOK(rest[4]) {
			return errExecVector
		}
		branch, ok := strings.CutPrefix(rest[5], "+refs/heads/")
		branch, tracking, ok2 := strings.Cut(branch, ":")
		if !ok || !ok2 || !gitBranchOK(branch) || tracking != "refs/remotes/origin/"+branch {
			return errExecVector
		}
		return execOneOf(rest, []string{"fetch", "--prune", "--no-tags", "--", rest[4], rest[5]})
	case "rev-parse":
		if len(rest) != 2 {
			return errExecVector
		}
		ref := rest[1]
		if tracked, ok := strings.CutPrefix(ref, "refs/remotes/origin/"); ref == "HEAD" || gitCommit.MatchString(ref) || ok && gitBranchOK(tracked) {
			return nil
		}
		return errExecVector
	case "log":
		if len(rest) != 5 {
			return errExecVector
		}
		from, to, ok := strings.Cut(rest[4], "..")
		if !ok || !gitCommit.MatchString(from) || !gitCommit.MatchString(to) {
			return errExecVector
		}
		return execOneOf(rest, []string{"log", GitLogFormat, "-n", "50", rest[4]})
	case "archive":
		if len(rest) != 3 || !gitCommit.MatchString(rest[2]) {
			return errExecVector
		}
		return execOneOf(rest, []string{"archive", "--format=tar", rest[2]})
	case "checkout":
		if len(rest) != 4 || !gitCommit.MatchString(rest[3]) {
			return errExecVector
		}
		return execOneOf(rest, []string{"checkout", "--force", "--detach", rest[3]})
	case "ls-files":
		return execOneOf(rest, []string{"ls-files", "-z", "-t", "-s", "--modified", "--others", "--directory", "--no-empty-directory"})
	case "diff-index":
		if len(rest) != 6 || !gitCommit.MatchString(rest[5]) {
			return errExecVector
		}
		return execOneOf(rest, []string{"diff-index", "--cached", "--no-renames", "--diff-filter=ADMT", "-z", rest[5]})
	}
	return errExecVector
}

// ProductionRules is the complete exec allowlist of the agent binary (spec
// 1.8); nothing else may run. Which caller may run a vector is a code rule,
// not a runner rule, and systemd stays on D-Bus (ADR 0012).
func ProductionRules() []ExecRule {
	exactly := func(vectors ...[]string) func([]string) error {
		return func(args []string) error { return execOneOf(args, vectors...) }
	}
	noninteractive := []string{"DEBIAN_FRONTEND=noninteractive"}
	rules := []ExecRule{
		{Path: "/usr/sbin/useradd", Match: execMatchUseradd},
		{Path: "/usr/sbin/userdel", Match: execMatchUserdel},
		{Path: UseraddPath, Match: execMatchLoginUseradd},
		{Path: UserdelPath, Match: execMatchLoginUserdel},
		{Path: UsermodPath, Match: execMatchUsermod},
		{Path: ChpasswdPath, Match: exactly(Chpasswd())},
		{Path: GpasswdPath, Match: execMatchGpasswd},
		{Path: PasswdPath, Match: exactly(PasswdStatusAll())},
		{Path: "/usr/sbin/ufw", Match: execMatchUfw},
		{Path: "/usr/sbin/iptables", Match: exactly([]string{"--version"})},
		{Path: "/usr/sbin/ip6tables", Match: exactly([]string{"--version"})},
		{Path: "/usr/bin/apt-get", Match: execMatchAptGet, FixedEnv: noninteractive},
		{Path: "/usr/bin/apt-mark", Match: exactly([]string{"hold", "tailscale"}, []string{"unhold", "tailscale"}, []string{"showhold"})},
		{Path: "/usr/bin/dpkg", Match: exactly([]string{"--configure", "-a"}), FixedEnv: slices.Clone(noninteractive)},
		// Docker writes several rules for each published port into its tables,
		// and one that is cut short cannot be judged.
		{Path: "/usr/sbin/nft", Match: execMatchNft, MaxOutput: 8 << 20},
		{Path: "/usr/sbin/nft", Match: exactly([]string{"-c", "-f", "-"}, []string{"-f", "-"}), Stdin: execGateScript},
		// Without HOME, which Compose puts in place of a leading ~, no path in
		// a Compose file leads to the passwords below DOCKER_CONFIG that way.
		{Path: "/usr/bin/docker", Match: execMatchDocker, FixedEnv: []string{
			"DOCKER_CONFIG=/var/lib/darkpanel/agent/docker-config",
			"COMPOSE_EXPERIMENTAL_GIT_REMOTE=false", "COMPOSE_EXPERIMENTAL_OCI_REMOTE=false",
		}},
	}
	rules = append(rules, ExecRule{Path: ResticPath(), Match: execMatchRestic, SecretEnv: resticSecretEnv},
		ExecRule{Path: GitPath, Match: execMatchGit, Env: gitEnv, SecretEnv: gitSecretEnv})
	rules = append(rules, systemRules()...)
	// Debian's docker.io has the daemon in /usr/sbin, the other packages in /usr/bin.
	for _, dockerd := range []string{"/usr/bin/dockerd", "/usr/sbin/dockerd"} {
		rules = append(rules, ExecRule{Path: dockerd, Match: exactly([]string{"--validate", "--config-file=/etc/docker/daemon.json"})})
	}
	for _, family := range []string{"iptables", "ip6tables"} {
		for _, variant := range []string{"", "-legacy", "-nft"} {
			rules = append(rules,
				ExecRule{Path: "/usr/sbin/" + family + variant + "-save", Match: execMatchSave},
				ExecRule{Path: "/usr/sbin/" + family + variant + "-restore", Match: exactly([]string{"-n"})},
			)
		}
	}
	return rules
}

func execOneOf(args []string, vectors ...[]string) error {
	for _, v := range vectors {
		if slices.Equal(args, v) {
			return nil
		}
	}
	return errExecVector
}

func execMatchUseradd(args []string) error {
	if len(args) == 0 || !slices.Contains(execSystemUsers, args[len(args)-1]) {
		return errExecVector
	}
	return execOneOf(args, []string{"--system", "--no-create-home", "--shell", "/usr/sbin/nologin", args[len(args)-1]})
}

func execMatchUserdel(args []string) error {
	if len(args) != 1 || !slices.Contains(execSystemUsers, args[0]) {
		return errExecVector
	}
	return nil
}

// execMatchUfw allows [--force | --dry-run] <verb> <arg>...; the arguments
// after the verb are constrained by the firewall module's input schema.
func execMatchUfw(args []string) error {
	if len(args) > 0 && (args[0] == "--force" || args[0] == "--dry-run") {
		args = args[1:]
	}
	if len(args) == 0 || !slices.Contains(execUfwVerbs, args[0]) {
		return errExecVector
	}
	return nil
}

func execMatchSave(args []string) error {
	if len(args) != 2 || args[0] != "-t" || !slices.Contains(execSaveTables, args[1]) {
		return errExecVector
	}
	return nil
}

func execMatchNft(args []string) error {
	if slices.Equal(args, []string{"list", "tables"}) {
		return nil
	}
	if len(args) != 4 || args[0] != "list" || args[1] != "table" ||
		!slices.Contains(execNftFamilies, args[2]) || !execNftNamePattern.MatchString(args[3]) {
		return errExecVector
	}
	return nil
}

// gateTable is Darkpanel's table for Docker, the only one nft may change, and
// gateHook the line that puts one of its chains into the path of packets.
const (
	gateTable = "table inet darkpanel_docker"
	gateHook  = "\t\ttype filter hook forward priority filter - 10; policy accept;"
)

var gateChain = lazyregexp.New(`^\tchain [a-z0-9-]+ \{$`)

// execGateScript allows the input that removes gateTable or replaces it, and
// nothing else of nft's language. Both declare the table first, because one
// that is not there cannot be deleted.
func execGateScript(stdin []byte) error {
	frame := []string{gateTable + " {", "}", "delete " + gateTable, gateTable + " {", "}"}
	const removed, inTable, replaced = 3, 4, 5
	at, inChain := 0, false // at counts the lines of frame that have come
	for line := range strings.Lines(string(stdin)) {
		line, whole := strings.CutSuffix(line, "\n")
		text := strings.TrimLeft(line, "\t")
		switch {
		case !whole || at == replaced || strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r > '~' }):
			return errExecInput
		case text == "" || text[0] == '#':
		case inChain && line == "\t}":
			inChain = false
		case inChain && (line == gateHook || gateRule(line)):
		case at == inTable && !inChain && gateChain.MatchString(line):
			inChain = true
		case !inChain && line == frame[at]:
			at++
		default:
			return errExecInput
		}
	}
	if at != removed && at != replaced {
		return errExecInput
	}
	return nil
}

// gateRule reports whether nft reads line as one rule: no character in it ends
// a statement, opens or closes a block, names a set or a variable, starts a
// comment or joins the next line, and neither does a string without its end.
func gateRule(line string) bool {
	rule, ok := strings.CutPrefix(line, "\t\t")
	word, _, _ := strings.Cut(rule, " ")
	return ok && slices.Contains(execGateWords, word) && !strings.ContainsAny(rule, `{};\$@#`) && strings.Count(rule, `"`)%2 == 0
}

// execMatchAptGet allows exactly the vectors APT-1 to APT-6.
func execMatchAptGet(args []string) error {
	if len(args) == 0 {
		return errExecVector
	}
	last := args[len(args)-1]
	allowed := [][]string{AptUpdateTailscale(), AptInstallTailscale(), AptRemoveTailscale()}
	if version, ok := strings.CutPrefix(last, "tailscale="); ok && aptVersionPattern.MatchString(version) {
		allowed = append(allowed, AptInstallVersion(version), AptStageVersion(version))
	}
	if aptStagedDeb(last) {
		allowed = append(allowed, AptInstallDeb(last))
	}
	return execOneOf(args, allowed...)
}

// aptStagedDeb reports whether deb is TailscaleDebDir/<name>.deb.
func aptStagedDeb(deb string) bool {
	dir, file := filepath.Split(deb)
	stem, ok := strings.CutSuffix(file, ".deb")
	return ok && dir == TailscaleDebDir+"/" && aptDebStemPattern.MatchString(stem)
}

// composeOrphanTrees are the trees whose Compose projects a module owns
// whole, so up may remove the containers their files no longer declare.
var composeOrphanTrees = []string{"/var/lib/darkpanel-data/stacks/", "/var/lib/darkpanel-data/databases/"}

var (
	composeServicePattern = lazyregexp.New(`^[a-zA-Z0-9._-]+$`)
	composeScalePattern   = lazyregexp.New(`^--scale=[a-zA-Z0-9._-]+=[0-9]+$`)
)

// execMatchDocker allows compose --project-directory <dir> -p <name>
// (-f <file>)+ (--env-file <f>)* (--profile <p>)* <verb>, every path
// absolute and clean; up --remove-orphans only for a directory in
// composeOrphanTrees; config --hash only with the literal "*"; up --pull only
// with missing; an up or a pull of some services as execComposeServices has it.
func execMatchDocker(args []string) error {
	if len(args) < 5 || args[0] != "compose" || args[1] != "--project-directory" || !execCleanAbs(args[2]) ||
		args[3] != "-p" || args[4] == "" {
		return errExecVector
	}
	rest := args[5:]
	files := 0
	for len(rest) >= 2 && rest[0] == "-f" && execCleanAbs(rest[1]) {
		rest, files = rest[2:], files+1
	}
	for len(rest) >= 2 && rest[0] == "--env-file" && execCleanAbs(rest[1]) {
		rest = rest[2:]
	}
	for len(rest) >= 2 && rest[0] == "--profile" && rest[1] != "" {
		rest = rest[2:]
	}
	if files == 0 {
		return errExecVector
	}
	verbs := [][]string{{"up", "-d", "--no-build"}, {"up", "-d", "--no-build", "--pull", "missing"}, {"down"}, {"pull"}, {"restart"},
		{"config", "--format", "json"}, {"config", "--format", "json", "--no-interpolate"}, {"config", "--hash", "*"}}
	if slices.ContainsFunc(composeOrphanTrees, func(tree string) bool { return strings.HasPrefix(args[2], tree) }) {
		verbs = append(verbs, []string{"up", "-d", "--no-build", "--remove-orphans"}, []string{"up", "-d", "--no-build", "--pull", "missing", "--remove-orphans"})
	}
	verb, err := execComposeServices(rest)
	if err != nil {
		return err
	}
	return execOneOf(verb, verbs...)
}

// execComposeServices is the verb of args without the services it names:
// pull [--policy always [--ignore-pull-failures]] -- <service>+, or up ...
// [[--no-start] --force-recreate] --no-deps (--scale=<service>=<n>)* -- <service>+. A name
// comes after --, so none is an option.
func execComposeServices(args []string) ([]string, error) {
	i := slices.Index(args, "--")
	if i < 1 {
		return args, nil
	}
	verb, names := args[:i], args[i+1:]
	if len(names) == 0 || slices.ContainsFunc(names, func(n string) bool { return !composeServicePattern.MatchString(n) }) {
		return nil, errExecVector
	}
	if verb[0] == "up" {
		for composeScalePattern.MatchString(verb[len(verb)-1]) {
			verb = verb[:len(verb)-1]
		}
		if rest, alone := cutLast(verb, "--no-deps"); alone {
			if anew, ok := cutLast(rest, "--force-recreate"); ok {
				rest, _ = cutLast(anew, "--no-start")
			}
			return rest, nil
		}
	}
	if verb[0] == "pull" && execOneOf(verb[1:], []string{}, []string{"--policy", "always"}, []string{"--policy", "always", "--ignore-pull-failures"}) == nil {
		return verb[:1], nil
	}
	return nil, errExecVector
}

// cutLast is args without its last one, when that is flag.
func cutLast(args []string, flag string) ([]string, bool) {
	if last := len(args) - 1; last >= 0 && args[last] == flag {
		return args[:last], true
	}
	return args, false
}

// The programs of the users module's login accounts (M11 spec section 3).
//
//nolint:gosec // G101: program paths, not credentials
const (
	UseraddPath  = "/usr/sbin/useradd"
	UserdelPath  = "/usr/sbin/userdel"
	UsermodPath  = "/usr/sbin/usermod"
	ChpasswdPath = "/usr/sbin/chpasswd"
	GpasswdPath  = "/usr/bin/gpasswd"
	PasswdPath   = "/usr/bin/passwd"
)

// SudoGroup is the one group the users module adds accounts to or removes
// them from.
const SudoGroup = "sudo"

var (
	loginNamePattern = lazyregexp.New(`^[a-z_][a-z0-9_-]{0,31}$`)
	loginShellPath   = lazyregexp.New(`^/[A-Za-z0-9_.+/-]{1,255}$`)
	expiryDate       = lazyregexp.New(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
)

// LoginName reports whether name is a login name the users module may manage:
// the M11 name pattern, and not one of Darkpanel's own system users.
func LoginName(name string) bool {
	return loginNamePattern.MatchString(name) && !SystemUser(name)
}

// SystemUser reports whether name is one of Darkpanel's own system users.
func SystemUser(name string) bool { return slices.Contains(execSystemUsers, name) }

// LoginUseradd creates a login account with its home and its own group.
func LoginUseradd(name, shell string) []string {
	return []string{"--create-home", "--user-group", "--shell", shell, "--", name}
}

// LoginUserdel deletes a login account, with its home when removeHome.
func LoginUserdel(name string, removeHome bool) []string {
	if removeHome {
		return []string{"--remove", "--", name}
	}
	return []string{"--", name}
}

// UsermodExpiry sets an account's expiry: "1" locks it, "" clears it, and
// a YYYY-MM-DD date restores one.
func UsermodExpiry(name, expiry string) []string {
	return []string{"--expiredate", expiry, "--", name}
}

// UsermodNoPassword sets an account's password hash to "*".
func UsermodNoPassword(name string) []string { return []string{"--password", "*", "--", name} }

// Chpasswd reads one "name:password" line from stdin and hashes the password
// with the host's configured method.
func Chpasswd() []string { return []string{} }

// GpasswdSudo adds name to the sudo group, or removes it.
func GpasswdSudo(name string, add bool) []string {
	if add {
		return []string{"--add", name, SudoGroup}
	}
	return []string{"--delete", name, SudoGroup}
}

// PasswdStatusAll prints every account's password status.
func PasswdStatusAll() []string { return []string{"-S", "-a"} }

// execMatchLoginUseradd allows LoginUseradd with a login name and an
// absolute shell path.
func execMatchLoginUseradd(args []string) error {
	if len(args) != 6 || !LoginName(args[5]) || args[5] == "root" ||
		!loginShellPath.MatchString(args[3]) || !execCleanAbs(args[3]) {
		return errExecVector
	}
	return execOneOf(args, LoginUseradd(args[5], args[3]))
}

// execMatchLoginUserdel allows LoginUserdel of any login account but root.
func execMatchLoginUserdel(args []string) error {
	if len(args) == 0 || !LoginName(args[len(args)-1]) || args[len(args)-1] == "root" {
		return errExecVector
	}
	name := args[len(args)-1]
	return execOneOf(args, LoginUserdel(name, false), LoginUserdel(name, true))
}

// execMatchUsermod allows UsermodExpiry (never locking root) and
// UsermodNoPassword of a login account.
func execMatchUsermod(args []string) error {
	if len(args) != 4 || !LoginName(args[3]) {
		return errExecVector
	}
	name := args[3]
	switch exp := args[1]; {
	case args[0] == "--password":
		return execOneOf(args, UsermodNoPassword(name))
	case exp == "1" && name == "root":
		return errExecVector
	case exp == "1" || exp == "" || expiryDate.MatchString(exp):
		return execOneOf(args, UsermodExpiry(name, exp))
	}
	return errExecVector
}

// execMatchGpasswd allows GpasswdSudo of a login account.
func execMatchGpasswd(args []string) error {
	if len(args) != 3 || !LoginName(args[1]) {
		return errExecVector
	}
	return execOneOf(args, GpasswdSudo(args[1], true), GpasswdSudo(args[1], false))
}

func execCleanAbs(p string) bool { return filepath.IsAbs(p) && filepath.Clean(p) == p }

// resticSecretEnv are the variables a restic call may set: the repository
// password and the S3 and B2 credentials (spec 2.3).
var resticSecretEnv = []string{"RESTIC_PASSWORD", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "B2_ACCOUNT_ID", "B2_ACCOUNT_KEY"}

// ResticCacheDir is the cache every restic call uses.
const ResticCacheDir = "/var/cache/darkpanel-restic"

// ResticPath is the pinned restic program; no other restic runs.
func ResticPath() string { return ToolsDir + "/restic-" + ToolPins["restic"].Version }

var (
	resticRepo       = lazyregexp.New(`^(s3|sftp):[^\s]+$`)
	resticSnapshotID = lazyregexp.New(`^[0-9a-f]{8,64}$`)
	resticTag        = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9:._@-]{0,127}$`)
	resticHost       = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	// A plain file name, or a database dump's: <instance>/<database>.<ext>,
	// whose extension keeps the file part from being . or ..
	resticFileName  = lazyregexp.New(`^([A-Za-z0-9][A-Za-z0-9._-]{0,127}|[a-z0-9][a-z0-9-]{0,30}/[A-Za-z0-9_.-]{1,63}\.(pgdump|sql))$`)
	resticKeepCount = lazyregexp.New(`^[0-9]{1,6}$`)
	resticGroupBy   = lazyregexp.New(`^(host|paths|tags)(,(host|paths|tags)){0,2}$`)
	// resticSFTPCommand is the one -o restic is given: ssh with no user
	// configuration, a key, a log and known_hosts in a runtime directory, and
	// strict host key checking (spec 2.3).
	resticSFTPCommand = lazyregexp.New(`^sftp\.command=ssh -F /dev/null [a-z_][a-z0-9_.-]{0,31}@[A-Za-z0-9.:-]{1,253} ` +
		`-p ([0-9]{1,5}) -i (/run/[A-Za-z0-9._/-]+) -E (/run/[A-Za-z0-9._/-]+) -o IdentitiesOnly=yes -o BatchMode=yes -o ConnectTimeout=30 -o ServerAliveInterval=60 -o ServerAliveCountMax=5 -o StrictHostKeyChecking=yes ` +
		`-o UserKnownHostsFile=(/run/[A-Za-z0-9._/-]+) -s sftp$`)
)

// resticFlag is one allowed option: a switch when value is nil, else an
// option whose next argument value must accept.
type resticFlag struct {
	value  func(string) bool
	repeat bool
}

var resticGlobalFlags = map[string]resticFlag{
	"--repo":      {value: resticRepo.MatchString},
	"--cache-dir": {value: func(v string) bool { return v == ResticCacheDir }},
	"-o":          {value: resticSFTPOption},
	"--json":      {},
}

var (
	resticRetryLock = resticFlag{value: func(v string) bool { return v == "30m" }}
	// The shorter wait is for a backup of what is out of use until it ends.
	resticBackupRetryLock = resticFlag{value: func(v string) bool { return v == "1m" || v == "30m" }}
	resticNoLock          = resticFlag{}
	resticTags            = resticFlag{value: resticTagList, repeat: true}
	resticHostFlag        = resticFlag{value: resticHost.MatchString}
	// restic reads an --include value as a pattern, so one holding a
	// pattern character names more than the one path its caller checked.
	resticIncludes = resticFlag{value: func(v string) bool { return execCleanAbs(v) && !strings.ContainsAny(v, `*?[\`) }, repeat: true}
	resticKeep     = resticFlag{value: resticKeepCount.MatchString}
)

// resticCommands are the subcommands of spec 2.3, each with its own
// options and a check of its operands and the options given.
var resticCommands = map[string]struct {
	flags map[string]resticFlag
	check func(operands []string, given map[string][]string) error
}{
	"init": {check: resticNoOperands},
	"cat": {
		flags: map[string]resticFlag{"--no-lock": resticNoLock, "--retry-lock": resticRetryLock},
		check: func(ops []string, given map[string][]string) error {
			if len(ops) == 2 && ops[0] == "lock" && resticSnapshotID.MatchString(ops[1]) {
				return resticWith(given, "--no-lock", nil)
			}
			// With the lock it waits until the repository is free.
			if (given["--no-lock"] == nil) == (given["--retry-lock"] == nil) {
				return errExecVector
			}
			return execOneOf(ops, []string{"config"})
		},
	},
	"list": {check: func(ops []string, _ map[string][]string) error {
		return execOneOf(ops, []string{"locks"})
	}},
	// Without --remove-all, which would take the locks of running programs.
	"unlock": {check: resticNoOperands},
	"backup": {
		flags: map[string]resticFlag{
			"--tag": resticTags, "--host": resticHostFlag, "--retry-lock": resticBackupRetryLock, "--stdin": {},
			"--stdin-filename": {value: resticFileName.MatchString},
			"--exclude":        {value: func(v string) bool { return v != "" && !strings.HasPrefix(v, "-") }, repeat: true},
		},
		check: func(ops []string, given map[string][]string) error {
			_, stdin := given["--stdin"]
			_, name := given["--stdin-filename"]
			if stdin != name || stdin == (len(ops) > 0) {
				return errExecVector
			}
			return resticAll(ops, execCleanAbs)
		},
	},
	"snapshots": {
		flags: map[string]resticFlag{"--no-lock": resticNoLock, "--tag": resticTags, "--host": resticHostFlag},
		check: func(ops []string, given map[string][]string) error {
			return resticWith(given, "--no-lock", resticAll(ops, resticSnapshotID.MatchString))
		},
	},
	"ls": {
		flags: map[string]resticFlag{"--no-lock": resticNoLock, "--recursive": {}},
		check: func(ops []string, given map[string][]string) error {
			// One directory level of at most one directory, or with
			// --recursive everything below one or more paths, which is how
			// the size of chosen paths is worked out.
			paths := len(ops) - 1
			_, recursive := given["--recursive"]
			if paths < 0 || recursive && paths == 0 || !recursive && paths > 1 ||
				!resticSnapshotID.MatchString(ops[0]) || resticAll(ops[1:], execCleanAbs) != nil {
				return errExecVector
			}
			return resticWith(given, "--no-lock", nil)
		},
	},
	"stats": {
		// restic 0.20.0's stats has no --include and takes no <id>:<subfolder>.
		flags: map[string]resticFlag{
			"--no-lock": resticNoLock,
			"--mode":    {value: func(v string) bool { return v == "raw-data" || v == "restore-size" }},
		},
		check: func(ops []string, given map[string][]string) error {
			switch mode := given["--mode"]; {
			case slices.Equal(mode, []string{"raw-data"}) && len(ops) == 0:
			case slices.Equal(mode, []string{"restore-size"}) && len(ops) == 1 && resticSnapshotID.MatchString(ops[0]):
			default:
				return errExecVector
			}
			return resticWith(given, "--no-lock", nil)
		},
	},
	"forget": {
		flags: map[string]resticFlag{
			"--keep-last": resticKeep, "--keep-hourly": resticKeep, "--keep-daily": resticKeep,
			"--keep-weekly": resticKeep, "--keep-monthly": resticKeep, "--keep-yearly": resticKeep,
			"--tag": resticTags, "--host": resticHostFlag, "--prune": {}, "--retry-lock": resticRetryLock,
			"--group-by": {value: resticGroupBy.MatchString},
		},
		check: func(ops []string, _ map[string][]string) error { return resticAll(ops, resticSnapshotID.MatchString) },
	},
	// Without an id restic would change every snapshot of the repository.
	"tag": {
		flags: map[string]resticFlag{"--add": resticTags, "--retry-lock": resticRetryLock},
		check: func(ops []string, given map[string][]string) error {
			if len(ops) == 0 {
				return errExecVector
			}
			return resticWith(given, "--add", resticAll(ops, resticSnapshotID.MatchString))
		},
	},
	"prune": {flags: map[string]resticFlag{"--retry-lock": resticRetryLock}, check: resticNoOperands},
	"check": {flags: map[string]resticFlag{"--retry-lock": resticRetryLock}, check: resticNoOperands},
	"restore": {
		flags: map[string]resticFlag{"--target": {value: execCleanAbs}, "--include": resticIncludes, "--delete": {}},
		check: func(ops []string, given map[string][]string) error {
			if len(ops) != 1 || given["--target"] == nil {
				return errExecVector
			}
			id, sub, hasSub := strings.Cut(ops[0], ":")
			if !resticSnapshotID.MatchString(id) || hasSub && !execCleanAbs(sub) {
				return errExecVector
			}
			// --delete removes what the snapshot does not hold from the
			// target: only one directory of a snapshot restored into one
			// directory may, never a whole snapshot or the host's root.
			if _, del := given["--delete"]; del && (!hasSub || given["--target"][0] == "/") {
				return errExecVector
			}
			return nil
		},
	},
	"dump": {
		flags: map[string]resticFlag{"--no-lock": resticNoLock},
		check: func(ops []string, _ map[string][]string) error {
			if len(ops) != 2 || !resticSnapshotID.MatchString(ops[0]) || !execCleanAbs(ops[1]) {
				return errExecVector
			}
			return nil
		},
	},
}

// execMatchRestic allows [global options] <command> [options and
// operands], where the global options are --repo <s3: or sftp: location>
// and --cache-dir ResticCacheDir, both required, --json, and -o with the
// SFTP command, which an sftp: location requires and no other allows.
func execMatchRestic(args []string) error {
	given := map[string][]string{}
	take := func(flags map[string]resticFlag, i int) (int, bool) {
		f, ok := flags[args[i]]
		if !ok {
			return i, false
		}
		name := args[i]
		if _, dup := given[name]; dup && !f.repeat {
			return i, false
		}
		if f.value == nil {
			given[name] = append(given[name], "")
			return i + 1, true
		}
		if i+1 >= len(args) || !f.value(args[i+1]) {
			return i, false
		}
		given[name] = append(given[name], args[i+1])
		return i + 2, true
	}
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		next, ok := take(resticGlobalFlags, i)
		if !ok {
			return errExecVector
		}
		i = next
	}
	if i >= len(args) {
		return errExecVector
	}
	cmd, ok := resticCommands[args[i]]
	if !ok {
		return errExecVector
	}
	var operands []string
	for i++; i < len(args); {
		if !strings.HasPrefix(args[i], "-") {
			operands = append(operands, args[i])
			i++
			continue
		}
		next, ok := take(resticGlobalFlags, i)
		if !ok {
			if next, ok = take(cmd.flags, i); !ok {
				return errExecVector
			}
		}
		i = next
	}
	repo := given["--repo"]
	if len(repo) != 1 || given["--cache-dir"] == nil ||
		strings.HasPrefix(repo[0], "sftp:") != (given["-o"] != nil) {
		return errExecVector
	}
	return cmd.check(operands, given)
}

func resticSFTPOption(v string) bool {
	m := resticSFTPCommand.FindStringSubmatch(v)
	if m == nil || !execCleanAbs(m[2]) || !execCleanAbs(m[3]) || !execCleanAbs(m[4]) {
		return false
	}
	port, err := strconv.Atoi(m[1])
	return err == nil && port >= 1 && port <= 65535
}

// resticTagList accepts one --tag value: up to 16 comma-separated tags.
func resticTagList(v string) bool {
	tags := strings.Split(v, ",")
	return len(tags) <= 16 && resticAll(tags, resticTag.MatchString) == nil
}

func resticNoOperands(ops []string, _ map[string][]string) error {
	if len(ops) != 0 {
		return errExecVector
	}
	return nil
}

func resticAll(ops []string, valid func(string) bool) error {
	for _, op := range ops {
		if !valid(op) {
			return errExecVector
		}
	}
	return nil
}

// resticWith requires the switch name, then returns err.
func resticWith(given map[string][]string, name string, err error) error {
	if given[name] == nil {
		return errExecVector
	}
	return err
}
