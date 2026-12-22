package stacks

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // G505: the hash of OpenSSH's known_hosts
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// testHostKey is a known_hosts line for git.example.com.
const testHostKey = "git.example.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"

func wantRefusal(t *testing.T, err error, code errcode.Code, path string) {
	t.Helper()
	e := errcode.From(err)
	if err == nil || e.Code != code {
		t.Fatalf("err = %v, want code %s", err, code)
	}
	if path != "" && !slices.ContainsFunc(e.Fields, func(f errcode.FieldError) bool { return f.Path == path }) {
		t.Errorf("refusal %v names the fields %+v, want %s", err, e.Fields, path)
	}
}

func TestRepoURLs(t *testing.T) {
	for raw, want := range map[string]repoURL{
		"https://git.example.com/a/b.git": {Host: "git.example.com", Path: "/a/b.git"},
		"https://10.0.0.5:8443/a/b":       {Host: "10.0.0.5", Port: "8443", Path: "/a/b"},
		"https://[2001:db8::1]/a/b":       {Host: "2001:db8::1", Path: "/a/b"},
		"ssh://git@host:2222/a/b.git":     {SSH: true, User: "git", Host: "host", Port: "2222", Path: "/a/b.git"},
		"git@host:a/b.git":                {SSH: true, User: "git", Host: "host", Path: "a/b.git"},
		"git@10.0.0.5:a/b.git":            {SSH: true, User: "git", Host: "10.0.0.5", Path: "a/b.git"},
		"git@node.1:a/b.git":              {SSH: true, User: "git", Host: "node.1", Path: "a/b.git"},
	} {
		got, err := parseRepoURL(raw)
		if err != nil || got != want {
			t.Errorf("parseRepoURL(%q) = %+v, %v; want %+v", raw, got, err, want)
		}
	}
	for _, raw := range []string{
		"", "file:///srv/r", "ext::sh -c x", "ext::sh", "git://host/r", "http://host/r", "/srv/r", "./r", "r", "host:r",
		"https://user:pw@host/r", "https://user@host/r", "ssh://git:pw@host/r", "ssh://host/r",
		"ssh://-oProxyCommand=x@host/r", "-oProxyCommand=x@host:r", "-x@host:r", "ssh://-x@host/r",
		"https://a b/r", "https://a'b/r", "git@a b:r", "git@a'b:r", "git@-host:r", "ssh://git@-host/r",
		"https://host", "https://host/", "https://host/r?x=1", "https://host/r#x", "https://host:99999/r",
		"https://host/\"r\"", "https://host/r\\x", "git@host:r\nx", "https://host/r\x00", "https://fe80::1%25eth0/r",
		// ssh reads each of these as an IPv4 address and records another text.
		"git@127.1:r", "git@0x7f000001:r", "git@2130706433:r", "ssh://git@010.0.0.5/r", "https://10.0.0.005/r",
		"https://" + strings.Repeat("a", 2100) + "/r",
	} {
		_, err := parseRepoURL(raw)
		if err == nil {
			t.Errorf("parseRepoURL(%q) is accepted", raw)
			continue
		}
		wantRefusal(t, err, errcode.StacksURLRefused, "/repository")
	}
}

// hashedHost is host as ssh-keygen -H writes it into known_hosts.
func hashedHost(host string) string {
	salt := []byte("0123456789abcdefghij")
	mac := hmac.New(sha1.New, salt)
	mac.Write([]byte(host))
	return "|1|" + base64.StdEncoding.EncodeToString(salt) + "|" + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

const (
	plainRepo = "git@git.example.com:a/b.git"
	portRepo  = "ssh://git@git.example.com:2222/a/b.git"
	ipv6Repo  = "ssh://git@[2001:DB8:0:0::1]/a/b.git"
	ipv6Port  = "ssh://git@[2001:DB8:0:0::1]:2222/a/b.git"
)

// knownHostsLines are host fields of a pasted line, and whether OpenSSH finds
// the server of url in one.
var knownHostsLines = []struct {
	url, hosts string
	found      bool
}{
	{plainRepo, "git.example.com", true},
	{plainRepo, "github.com", false},
	{plainRepo, "Git.Example.COM", true},
	{"git@Git.Example.COM:a/b.git", "git.example.com", true},
	{plainRepo, "192.0.2.4,git.example.com", true},
	{plainRepo, "*.example.com", true},
	{plainRepo, "gi?.example.com", true},
	{plainRepo, "*.example.org", false},
	{plainRepo, "*.example.com,!git.example.com", false},
	{plainRepo, "!github.com", false},
	{plainRepo, "git.example.co", false},
	{plainRepo, "gitXexample.com", false},
	{plainRepo, "[git.example.com]:22", false},
	{plainRepo, "[git.example.com]:2222", false},
	{plainRepo, hashedHost("git.example.com"), true},
	{plainRepo, hashedHost("github.com"), false},
	{plainRepo, "|1|nonsense", false},
	{plainRepo, "|2|" + strings.TrimPrefix(hashedHost("git.example.com"), "|1|"), false},
	{portRepo, "[git.example.com]:2222", true},
	{portRepo, "[*.example.com]:2222", true},
	{portRepo, "[git.example.com]:23", false},
	{portRepo, hashedHost("[git.example.com]:2222"), true},
	// ssh looks for the host alone when it finds no line with the port.
	{portRepo, "git.example.com", true},
	{portRepo, hashedHost("git.example.com"), true},
	{portRepo, "github.com", false},
	{ipv6Repo, "2001:db8::1", true},
	{ipv6Repo, "2001:DB8::1", true},
	{ipv6Repo, "2001:DB8:0:0::1", false},
	{ipv6Repo, "[2001:db8::1]", false},
	{ipv6Port, "[2001:db8::1]:2222", true},
}

// A line that ssh does not find the server in fails every fetch as a changed
// host key, which reads as an attack.
func TestKnownHostsNamesTheServer(t *testing.T) {
	_, key, _ := strings.Cut(testHostKey, " ")
	for _, c := range knownHostsLines {
		u := mustRepo(t, c.url)
		err := checkKnownHosts(c.hosts+" "+key, u)
		switch {
		case c.found && err != nil:
			t.Errorf("%s with a line for %s: %v", c.url, c.hosts, err)
		case !c.found && err == nil:
			t.Errorf("%s with a line for %s is accepted", c.url, c.hosts)
		case !c.found:
			wantRefusal(t, err, errcode.InvalidInput, "/knownHosts")
			if !strings.Contains(err.Error(), u.sshHost()) {
				t.Errorf("%s with a line for %s: %q does not say that a line names %s", c.url, c.hosts, err, u.sshHost())
			}
		}
	}
}

func TestStackFields(t *testing.T) {
	for _, name := range []string{"darkpanel-x", "darkpanel", "Shop", "", "-shop", "shop_1", strings.Repeat("a", 41)} {
		if err := checkName(name); err == nil {
			t.Errorf("name %q is accepted", name)
		} else {
			wantRefusal(t, err, errcode.InvalidInput, "/name")
		}
	}
	for _, name := range []string{"shop", "0-shop", strings.Repeat("a", 40)} {
		if err := checkName(name); err != nil {
			t.Errorf("name %q: %v", name, err)
		}
	}

	good := func() fields {
		return fields{
			URL: "https://git.example.com/a/b.git", Branch: "main", ComposeFiles: []string{"compose.yaml"}, Profiles: []string{},
			Auth: AuthNone, PollMinutes: 15, HealthWaitMinutes: 3,
		}
	}
	ssh := func(f *fields) { f.URL, f.Auth = "git@git.example.com:a/b.git", AuthKey }
	if err := good().check(); err != nil {
		t.Fatalf("the default fields: %v", err)
	}
	for name, c := range map[string]struct {
		set  func(f *fields)
		path string
	}{
		"branch main":             {func(f *fields) { f.Branch = "main" }, ""},
		"branch release/1.2":      {func(f *fields) { f.Branch = "release/1.2" }, ""},
		"branch a..b":             {func(f *fields) { f.Branch = "a..b" }, "/branch"},
		"branch -x":               {func(f *fields) { f.Branch = "-x" }, "/branch"},
		"branch a b":              {func(f *fields) { f.Branch = "a b" }, "/branch"},
		"branch empty":            {func(f *fields) { f.Branch = "" }, "/branch"},
		"subdirectory deploy/app": {func(f *fields) { f.Subdirectory = "deploy/app" }, ""},
		"subdirectory ../x":       {func(f *fields) { f.Subdirectory = "../x" }, "/subdirectory"},
		"subdirectory /abs":       {func(f *fields) { f.Subdirectory = "/abs" }, "/subdirectory"},
		"subdirectory a/../b":     {func(f *fields) { f.Subdirectory = "a/../b" }, "/subdirectory"},
		"subdirectory ..":         {func(f *fields) { f.Subdirectory = ".." }, "/subdirectory"},
		"subdirectory a/":         {func(f *fields) { f.Subdirectory = "a/" }, "/subdirectory"},
		"no Compose file":         {func(f *fields) { f.ComposeFiles = nil }, "/composeFiles"},
		"four Compose files":      {func(f *fields) { f.ComposeFiles = []string{"a.yaml", "b.yaml", "c.yaml", "d/e.yaml"} }, ""},
		"five Compose files":      {func(f *fields) { f.ComposeFiles = []string{"a", "b", "c", "d", "e"} }, "/composeFiles"},
		"Compose file ../x.yaml":  {func(f *fields) { f.ComposeFiles = []string{"../x.yaml"} }, "/composeFiles/0"},
		"Compose file /x.yaml":    {func(f *fields) { f.ComposeFiles = []string{"ok.yaml", "/x.yaml"} }, "/composeFiles/1"},
		"a Compose file twice":    {func(f *fields) { f.ComposeFiles = []string{"a.yaml", "a.yaml"} }, "/composeFiles/1"},
		"profile -x":              {func(f *fields) { f.Profiles = []string{"-x"} }, "/profiles/0"},
		"profile web":             {func(f *fields) { f.Profiles = []string{"web"} }, ""},
		"poll 4 min":              {func(f *fields) { f.PollMinutes = 4 }, "/pollMinutes"},
		"poll 5 min":              {func(f *fields) { f.PollMinutes = 5 }, ""},
		"poll 24 h":               {func(f *fields) { f.PollMinutes = 24 * 60 }, ""},
		"poll 25 h":               {func(f *fields) { f.PollMinutes = 25 * 60 }, "/pollMinutes"},
		"health wait 0":           {func(f *fields) { f.HealthWaitMinutes = 0 }, "/healthWaitMinutes"},
		"health wait 30 min":      {func(f *fields) { f.HealthWaitMinutes = 30 }, ""},
		"health wait 31 min":      {func(f *fields) { f.HealthWaitMinutes = 31 }, "/healthWaitMinutes"},
		"auth unknown":            {func(f *fields) { f.Auth = "password" }, "/auth"},
		"token over https":        {func(f *fields) { f.Auth = AuthToken }, ""},
		"key over https":          {func(f *fields) { f.Auth = AuthKey }, "/auth"},
		"key over ssh":            {ssh, ""},
		"token over ssh":          {func(f *fields) { ssh(f); f.Auth = AuthToken }, "/auth"},
		"no key over ssh":         {func(f *fields) { ssh(f); f.Auth = AuthNone }, "/auth"},
		"a host key over ssh":     {func(f *fields) { ssh(f); f.KnownHosts = testHostKey }, ""},
		"a host key over https":   {func(f *fields) { f.KnownHosts = testHostKey }, "/knownHosts"},
		"another server's key":    {func(f *fields) { ssh(f); f.URL, f.KnownHosts = "git@github.com:a/b.git", testHostKey }, "/knownHosts"},
		"two host key lines":      {func(f *fields) { ssh(f); f.KnownHosts = testHostKey + "\n" + testHostKey }, "/knownHosts"},
		"a certificate authority": {func(f *fields) { ssh(f); f.KnownHosts = "@cert-authority " + testHostKey }, "/knownHosts"},
		"no host key at all":      {func(f *fields) { ssh(f); f.KnownHosts = "git.example.com ssh-ed25519 nonsense" }, "/knownHosts"},
	} {
		f := good()
		c.set(&f)
		err := f.check()
		switch {
		case c.path == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.path != "" && err == nil:
			t.Errorf("%s is accepted", name)
		case c.path != "":
			t.Run(name, func(t *testing.T) { wantRefusal(t, err, errcode.InvalidInput, c.path) })
		}
	}
	f := good()
	f.URL = "git://host/r"
	wantRefusal(t, f.check(), errcode.StacksURLRefused, "/repository")
}
