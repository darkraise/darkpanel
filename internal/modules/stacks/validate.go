package stacks

import (
	"bytes"
	"fmt"
	"net/netip"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
)

// The patterns of spec section 4. A Git user, host or branch never starts
// with "-" and holds no space or quote: each becomes an argument of git or
// of the ssh it starts.
var (
	namePattern    = lazyregexp.New(`^[a-z0-9][a-z0-9-]{0,39}$`)
	gitUserPattern = lazyregexp.New(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`)
	gitHostPattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)
	branchPattern  = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	profilePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	scpLikePattern = lazyregexp.New(`^([^@/:]+)@([^@/:]+):(.+)$`)
	// numericPattern matches what ssh reads as an IPv4 address: one to four
	// numbers, each decimal, octal or hexadecimal.
	numericPattern = lazyregexp.New(`^(0[xX][0-9A-Fa-f]+|[0-9]+)(\.(0[xX][0-9A-Fa-f]+|[0-9]+)){0,3}$`)
)

// The auth kinds of a stack.
const (
	AuthNone  = "none"
	AuthToken = "token"
	AuthKey   = "key"
)

const (
	// reservedPrefix starts the Compose project names Darkpanel makes itself.
	reservedPrefix     = "darkpanel"
	defaultBranch      = "main"
	defaultComposeFile = "compose.yaml"
	maxComposeFiles    = 4
	maxProfiles        = 16
	minPollMinutes     = 5
	maxPollMinutes     = 24 * 60
	defaultPollMinutes = 15
	minHealthMinutes   = 1
	maxHealthMinutes   = 30
	defaultHealth      = 3
	maxURLBytes        = 2048
	maxPathBytes       = 255
	maxKnownHostsBytes = 4096
)

func fieldRefusal(code errcode.Code, path, msg string) error {
	return core.Definite(&errcode.Error{Code: code, Detail: msg, Fields: []errcode.FieldError{{Path: path, Message: msg}}})
}

func invalid(path, msg string) error { return fieldRefusal(errcode.InvalidInput, path, msg) }

func refuse(code errcode.Code, format string, args ...any) error {
	return core.Definite(errcode.New(code, fmt.Sprintf(format, args...)))
}

// checkName refuses a name that is no stack name. A stack's name is its
// Compose project name.
func checkName(name string) error {
	switch {
	case !namePattern.MatchString(name):
		return invalid("/name", "a stack name is 1 to 40 lower case letters, digits and hyphens, and starts with a letter or digit")
	case strings.HasPrefix(name, reservedPrefix):
		return invalid("/name", "names that start with "+reservedPrefix+" are Darkpanel's own")
	}
	return nil
}

// repoURL is a repository URL the module accepts.
type repoURL struct {
	// SSH is true for ssh://user@host[:port]/path and user@host:path, false
	// for https://.
	SSH              bool
	User, Host, Port string
	Path             string
}

func urlRefused(msg string) error { return fieldRefusal(errcode.StacksURLRefused, "/repository", msg) }

// parseRepoURL accepts https://host[:port]/path, ssh://user@host[:port]/path
// and user@host:path, and refuses everything else: file:, ext::, git://,
// local paths, and a URL that carries a user's password or an HTTPS user.
func parseRepoURL(raw string) (repoURL, error) {
	if raw == "" || len(raw) > maxURLBytes {
		return repoURL{}, urlRefused("a repository URL is 1 to " + strconv.Itoa(maxURLBytes) + " characters")
	}
	if strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r >= 0x7f || strings.ContainsRune("'\"`\\", r) }) {
		return repoURL{}, urlRefused("a repository URL holds no space, quote, backslash or character outside ASCII")
	}
	scheme, _, hasScheme := strings.Cut(raw, "://")
	if !hasScheme {
		m := scpLikePattern.FindStringSubmatch(raw)
		if m == nil {
			return repoURL{}, urlRefused("a repository URL is https://host/path, ssh://user@host/path or user@host:path; local paths and other transports are refused")
		}
		u := repoURL{SSH: true, User: m[1], Host: m[2], Path: m[3]}
		return u, u.check()
	}
	if scheme != "https" && scheme != "ssh" {
		return repoURL{}, urlRefused("only https:// and ssh:// repositories are fetched; " + scheme + ":// is refused")
	}
	p, err := url.Parse(raw)
	switch {
	case err != nil:
		return repoURL{}, urlRefused("the repository URL does not parse")
	case p.RawQuery != "" || p.ForceQuery || p.Fragment != "" || p.Opaque != "":
		return repoURL{}, urlRefused("a repository URL has no query and no fragment")
	}
	u := repoURL{SSH: scheme == "ssh", Host: p.Hostname(), Port: p.Port(), Path: p.Path}
	switch _, hasPassword := p.User.Password(); {
	case hasPassword:
		return repoURL{}, urlRefused("a repository URL carries no password")
	case !u.SSH && p.User != nil:
		return repoURL{}, urlRefused("an https:// URL names no user: the HTTPS user and token are set with stacks.stack.set-secrets")
	case u.SSH && p.User == nil:
		return repoURL{}, urlRefused("an ssh:// URL names its user: ssh://user@host/path")
	case u.SSH:
		u.User = p.User.Username()
	}
	if u.Path == "" || u.Path == "/" {
		return repoURL{}, urlRefused("the repository URL names no repository path")
	}
	return u, u.check()
}

func (u repoURL) check() error {
	if u.SSH && !gitUserPattern.MatchString(u.User) {
		return urlRefused("the URL's user is 1 to 64 letters, digits, dots, underscores and hyphens, and starts with a letter, digit or underscore")
	}
	// ssh reads spellings such as 127.1 and 010.0.0.5 as addresses and records
	// the address, so a host key learned for one would not be found again.
	if !gitHostPattern.MatchString(u.Host) || numericPattern.MatchString(u.Host) {
		addr, err := netip.ParseAddr(u.Host)
		if err != nil || addr.Zone() != "" {
			return urlRefused("the URL's host is a host name of letters, digits, dots and hyphens, or an IP address")
		}
	}
	if u.Port != "" {
		if n, err := strconv.Atoi(u.Port); err != nil || n < 1 || n > 65535 {
			return urlRefused("the URL's port is 1 to 65535")
		}
	}
	return nil
}

func checkBranch(branch string) error {
	if !branchPattern.MatchString(branch) || strings.Contains(branch, "..") {
		return invalid("/branch", "a branch is 1 to 200 letters, digits, dots, underscores, slashes and hyphens, starts with a letter or digit and holds no ..")
	}
	return nil
}

// checkRelPath refuses p unless it is a clean relative path that stays
// below the directory it is read from.
func checkRelPath(field, p string) error {
	switch {
	case p == "" || len(p) > maxPathBytes:
		return invalid(field, "a path is 1 to "+strconv.Itoa(maxPathBytes)+" bytes")
	case strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return invalid(field, "a path holds no control character")
	case path.IsAbs(p) || path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../"):
		return invalid(field, "a path is relative and clean, without .. and without a leading or trailing slash")
	}
	return nil
}

// checkKnownHosts refuses line unless it is one known_hosts line in which ssh
// finds the server of u: with another server's, every fetch would end as a
// changed host key.
func checkKnownHosts(line string, u repoURL) error {
	bad := invalid("/knownHosts", "a known_hosts line is one line: <host> <key type> <key>")
	if len(line) > maxKnownHostsBytes || strings.ContainsAny(line, "\r\n") {
		return bad
	}
	marker, hosts, _, _, rest, err := ssh.ParseKnownHosts([]byte(line))
	if err != nil || marker != "" || len(hosts) == 0 || len(bytes.TrimSpace(rest)) != 0 {
		return bad
	}
	if !u.namedIn(hosts) {
		return invalid("/knownHosts", "the known_hosts line does not name the repository's server; a line for it starts with "+u.sshHost())
	}
	return nil
}

// fields are what a stack's record holds besides its name, and what
// stacks.stack.edit changes.
type fields struct {
	URL               string   `json:"repository"`
	Branch            string   `json:"branch"`
	Subdirectory      string   `json:"subdirectory"`
	ComposeFiles      []string `json:"composeFiles"`
	Profiles          []string `json:"profiles"`
	Auth              string   `json:"auth"`
	KnownHosts        string   `json:"knownHosts"`
	PollMinutes       int      `json:"pollMinutes"`
	HealthWaitMinutes int      `json:"healthWaitMinutes"`
	AutoDeploy        bool     `json:"autoDeploy"`
}

// check refuses fields no stack may have.
func (f fields) check() error {
	u, err := parseRepoURL(f.URL)
	if err != nil {
		return err
	}
	if err := checkBranch(f.Branch); err != nil {
		return err
	}
	if f.Subdirectory != "" {
		if err := checkRelPath("/subdirectory", f.Subdirectory); err != nil {
			return err
		}
	}
	if n := len(f.ComposeFiles); n < 1 || n > maxComposeFiles {
		return invalid("/composeFiles", "a stack has 1 to "+strconv.Itoa(maxComposeFiles)+" Compose files")
	}
	for i, file := range f.ComposeFiles {
		at := "/composeFiles/" + strconv.Itoa(i)
		if err := checkRelPath(at, file); err != nil {
			return err
		}
		if slices.Contains(f.ComposeFiles[:i], file) {
			return invalid(at, file+" is listed twice")
		}
	}
	if len(f.Profiles) > maxProfiles {
		return invalid("/profiles", "a stack has at most "+strconv.Itoa(maxProfiles)+" profiles")
	}
	for i, p := range f.Profiles {
		at := "/profiles/" + strconv.Itoa(i)
		switch {
		case !profilePattern.MatchString(p):
			return invalid(at, "a profile is 1 to 64 letters, digits, dots, underscores and hyphens, and starts with a letter or digit")
		case slices.Contains(f.Profiles[:i], p):
			return invalid(at, p+" is listed twice")
		}
	}
	switch {
	case f.Auth != AuthNone && f.Auth != AuthToken && f.Auth != AuthKey:
		return invalid("/auth", "auth is none, token or key")
	case f.Auth == AuthToken && u.SSH:
		return invalid("/auth", "an HTTPS token needs an https:// repository")
	case f.Auth == AuthKey && !u.SSH:
		return invalid("/auth", "a deploy key needs an SSH repository")
	case u.SSH && f.Auth != AuthKey:
		return invalid("/auth", "an SSH repository is read with the stack's deploy key: set auth to key")
	}
	if f.KnownHosts != "" {
		if !u.SSH {
			return invalid("/knownHosts", "only an SSH repository takes a known_hosts line")
		}
		if err := checkKnownHosts(f.KnownHosts, u); err != nil {
			return err
		}
	}
	if f.PollMinutes < minPollMinutes || f.PollMinutes > maxPollMinutes {
		return invalid("/pollMinutes", "the poll interval is 5 minutes to 24 hours")
	}
	if f.HealthWaitMinutes < minHealthMinutes || f.HealthWaitMinutes > maxHealthMinutes {
		return invalid("/healthWaitMinutes", "the health wait is 1 to 30 minutes")
	}
	return nil
}

// trustsOnFirstUse reports whether the stack's first clone accepts the host
// key the server shows: an SSH repository without a pasted known_hosts line.
func (f fields) trustsOnFirstUse() bool {
	u, err := parseRepoURL(f.URL)
	return err == nil && u.SSH && f.KnownHosts == ""
}
