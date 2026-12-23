package stacks

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
)

var refFetch = core.ActionRef{Name: "stacks.stack.fetch", Version: 1}

const (
	deployedSHA = "1111111111111111111111111111111111111111"
	headSHA     = "2222222222222222222222222222222222222222"
)

// fakeGit is a remote repository as the rig's git sees it: a clone makes
// the checkout's .git directory, the branch head is head, and log answers
// commits lines. fail, when set, answers every network call.
type fakeGit struct {
	head    string
	commits int
	fail    func(ctx context.Context) (core.CmdResult, error)
	// presents is the known_hosts line ssh records on a first use.
	presents string
}

func (g *fakeGit) run(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
	a := cmd.Args
	switch {
	case a[0] == "clone" || len(a) > 2 && a[2] == "fetch":
		if g.presents != "" && strings.Contains(cmd.Env["GIT_SSH_COMMAND"], "accept-new") {
			var known string
			for _, f := range strings.Fields(cmd.Env["GIT_SSH_COMMAND"]) {
				if v, ok := strings.CutPrefix(f, "UserKnownHostsFile="); ok {
					known = v
				}
			}
			if err := os.WriteFile(known, []byte(g.presents+"\n"), 0o600); err != nil {
				return core.CmdResult{}, err
			}
		}
		if g.fail != nil {
			return g.fail(ctx)
		}
		if a[0] == "clone" {
			return core.CmdResult{}, os.MkdirAll(filepath.Join(a[8], ".git"), 0o750)
		}
	case a[2] == "rev-parse" && a[3] == "refs/remotes/origin/main":
		return core.CmdResult{Stdout: []byte(g.head + "\n")}, nil
	case a[2] == "log":
		var out strings.Builder
		for i := range g.commits {
			fmt.Fprintf(&out, "%040x\x1fAda Lovelace\x1f2026-12-0%dT10:00:00+01:00\x1fChange %d: tidy $HOME | \"quotes\"\n", i+3, i%9+1, i)
		}
		return core.CmdResult{Stdout: []byte(out.String())}, nil
	}
	return core.CmdResult{}, nil
}

func (r *rig) fetch(ctx context.Context, name string) FetchOutput {
	r.t.Helper()
	raw, err := r.engine.Read(ctx, rigAdmin, refFetch, json.RawMessage(`{"name":"`+name+`"}`))
	if err != nil {
		r.t.Fatalf("fetch: %v", err)
	}
	var out FetchOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *rig) gitVectors() []string {
	var out []string
	for _, v := range r.run.vectors() {
		if rest, ok := strings.CutPrefix(v, platform.GitPath+" "); ok {
			out = append(out, rest)
		}
	}
	return out
}

func (r *rig) deployed(commit string) {
	r.exec(`INSERT INTO stacks_deploys (stack, change_id, actor, from_commit, to_commit, result, at)
		VALUES ('shop', 'c0', 'user:u1', '', ?, 'succeeded', '2026-12-01T00:00:00Z')`, commit)
}

func (r *rig) count(table string) int {
	r.t.Helper()
	var n int
	if err := r.db.Read().QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil { //nolint:gosec // G202: a test's own table names
		r.t.Fatal(err)
	}
	return n
}

func TestFetchSpec(t *testing.T) {
	r := newRig(t)
	def, ok := r.reg.Action(refFetch)
	if !ok {
		t.Fatal("stacks.stack.fetch is not registered")
	}
	s := def.Spec
	if s.Class != core.ClassRead || !s.Refreshes || s.MinScope != core.ScopeOperate || s.ApplyTimeout != 5*time.Minute ||
		s.Side != core.SideAgent || s.StepUp || s.LockKeysFor != nil || len(s.LockKeys) != 0 {
		t.Errorf("spec = %+v", s)
	}
}

func TestFetchCaches(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	git := &fakeGit{head: headSHA, commits: 50}
	r.run.gitRun = git.run
	r.done(refCreate, shopHTTPS)
	r.deployed(deployedSHA)
	plans, changes := r.count("core_plans"), r.count("core_changes")
	checkout := filepath.Join(r.treeDir, "shop", "repo")

	first := r.fetch(ctx, "shop")
	got := r.gitVectors()
	wantClone := "clone --branch main --single-branch --no-tags --no-checkout -- " + shopHTTPS.URL + " " + checkout
	if len(got) == 0 || got[0] != wantClone {
		t.Fatalf("first fetch ran %q, want a clone without checkout first: %q", got, wantClone)
	}
	if first.Result != fetchOK || first.Deployed != deployedSHA || first.Head != headSHA || len(first.Commits) != 50 ||
		first.FetchedAt != rigT0.UTC().Format(time.RFC3339) {
		t.Errorf("first fetch = %+v", first)
	}
	c := first.Commits[0]
	if c.Hash != fmt.Sprintf("%040x", 3) || c.Author != "Ada Lovelace" || c.Date != "2026-12-01T10:00:00+01:00" ||
		c.Subject != `Change 0: tidy $HOME | "quotes"` {
		t.Errorf("commit = %+v", c)
	}
	if !slices.Contains(got, "-C "+checkout+" log "+platform.GitLogFormat+" -n 50 "+deployedSHA+".."+headSHA) {
		t.Errorf("no log of the deployed commit to the head in %q", got)
	}

	r.run.calls = nil
	git.head, git.commits = "3333333333333333333333333333333333333333", 2
	second := r.fetch(ctx, "shop")
	got = r.gitVectors()
	wantFetch := "-C " + checkout + " fetch --prune --no-tags -- " + shopHTTPS.URL + " +refs/heads/main:refs/remotes/origin/main"
	if len(got) == 0 || got[0] != wantFetch {
		t.Fatalf("second fetch ran %q, want a fetch of the stack's URL first: %q", got, wantFetch)
	}
	for _, v := range got {
		if strings.Contains(v, " checkout ") || strings.Contains(v, " archive ") || strings.HasPrefix(v, "clone ") {
			t.Errorf("a fetch ran %q: it must leave the checkout alone", v)
		}
	}
	if second.Head != git.head || len(second.Commits) != 2 || second.Result != fetchOK {
		t.Errorf("second fetch = %+v", second)
	}
	if r.count("core_plans") != plans || r.count("core_changes") != changes {
		t.Errorf("a fetch made a plan or a change")
	}
	var row struct{ deployed, head, commits, at, code string }
	if err := r.db.Read().QueryRow("SELECT deployed, head, commits_json, fetched_at, result_code FROM stacks_fetch WHERE stack = 'shop'").
		Scan(&row.deployed, &row.head, &row.commits, &row.at, &row.code); err != nil {
		t.Fatal(err)
	}
	if row.deployed != deployedSHA || row.head != git.head || row.code != fetchOK || !strings.Contains(row.commits, `"subject"`) {
		t.Errorf("cache row = %+v", row)
	}

	t.Run("never deployed", func(t *testing.T) {
		r := newRig(t)
		r.run.gitRun = (&fakeGit{head: headSHA, commits: 5}).run
		r.done(refCreate, shopHTTPS)
		out := r.fetch(ctx, "shop")
		if out.Deployed != "" || out.Head != headSHA || len(out.Commits) != 0 || out.Result != fetchOK {
			t.Errorf("fetch = %+v, want the head and no commits", out)
		}
		for _, v := range r.gitVectors() {
			if strings.Contains(v, " log ") {
				t.Errorf("ran %q with nothing deployed", v)
			}
		}
	})

	t.Run("deployed head", func(t *testing.T) {
		r := newRig(t)
		r.run.gitRun = (&fakeGit{head: headSHA, commits: 5}).run
		r.done(refCreate, shopHTTPS)
		r.deployed(headSHA)
		if out := r.fetch(ctx, "shop"); out.Deployed != headSHA || len(out.Commits) != 0 {
			t.Errorf("fetch = %+v, want no commits behind", out)
		}
	})
}

// A stack's stored user and token reach the two git calls that name its
// repository, in their environment alone.
func TestFetchSendsTheStoredToken(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	git := &fakeGit{head: headSHA}
	r.run.gitRun = git.run
	r.done(refCreate, shopToken)
	r.done(refSecrets, SecretsInput{Name: "shop", HTTPSUser: secretUser, HTTPSToken: secretToken})
	basic := base64.StdEncoding.EncodeToString([]byte(secretUser + ":" + secretToken))
	for _, verb := range []string{"clone", "fetch"} {
		r.run.calls = nil
		if out := r.fetch(ctx, "shop"); out.Result != fetchOK {
			t.Fatalf("the %s ended %s", verb, out.Result)
		}
		named := 0
		for _, c := range r.run.calls {
			for _, a := range c.Args {
				if strings.Contains(a, secretToken) || strings.Contains(a, basic) || strings.Contains(a, secretUser) {
					t.Errorf("git %q carries the sign-in in an argument", c.Args)
				}
			}
			if !slices.Contains(c.Args, shopToken.URL) {
				continue
			}
			named++
			if !slices.Contains(c.Args, verb) || c.Env["GIT_CONFIG_COUNT"] != "8" || c.Env["GIT_CONFIG_KEY_7"] != "http."+shopToken.URL+".extraHeader" ||
				c.Env["GIT_CONFIG_VALUE_7"] != "Authorization: Basic "+basic {
				t.Errorf("git %q runs with %s = %s, want a %s with the stored user and token as the repository's header", c.Args, c.Env["GIT_CONFIG_KEY_7"],
					c.Env["GIT_CONFIG_VALUE_7"], verb)
			}
		}
		if named != 1 {
			t.Errorf("%d git calls name the repository, want the %s alone", named, verb)
		}
	}
}

// ssh gets the stack's own key, for the first clone and for every later fetch.
func TestFetchSignsInWithTheStacksKey(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	presented, _ := hostLine(t, "git.example.com")
	git := &fakeGit{head: headSHA, presents: presented}
	var keys []string
	r.run.gitRun = func(ctx context.Context, cmd core.Cmd) (core.CmdResult, error) {
		if a := cmd.Args; a[0] == "clone" || len(a) > 2 && a[2] == "fetch" {
			_, after, _ := strings.Cut(cmd.Env["GIT_SSH_COMMAND"], " -i ")
			path, _, _ := strings.Cut(after, " ")
			key, err := os.ReadFile(path) //nolint:gosec // G304: the path is the one git is given
			if err != nil {
				t.Errorf("the key of %v: %v", cmd.Args, err)
			}
			keys = append(keys, string(key))
		}
		return git.run(ctx, cmd)
	}
	r.done(refCreate, shopSSH)
	r.fetch(ctx, "shop")
	r.fetch(ctx, "shop")
	want := string(r.privateKey("shop"))
	if len(keys) != 2 || want == "" || keys[0] != want || keys[1] != want {
		t.Errorf("ssh was given %d keys, and not the stack's own each time", len(keys))
	}
}

func TestFetchHostKey(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	presented, key := hostLine(t, "git.example.com")
	git := &fakeGit{head: headSHA, presents: presented}
	r.run.gitRun = git.run
	r.done(refCreate, shopSSH)

	first := r.fetch(ctx, "shop")
	if first.Result != fetchOK || first.HostKeyFingerprint != hostKeyFingerprint(presented) || first.HostKeyFingerprint == "" {
		t.Errorf("first fetch = %+v, want the presented key's fingerprint %s", first, key.Type())
	}
	var stored string
	if err := r.db.Read().QueryRow("SELECT host_key FROM stacks_stacks WHERE name = 'shop'").Scan(&stored); err != nil || stored != presented {
		t.Errorf("host_key = %q (%v), want %q", stored, err, presented)
	}
	if cmd := r.run.calls[0].Env["GIT_SSH_COMMAND"]; !strings.HasSuffix(cmd, "StrictHostKeyChecking=accept-new") {
		t.Errorf("first clone ran with %q", cmd)
	}

	r.run.calls = nil
	git.presents, _ = hostLine(t, "git.example.com")
	r.fetch(ctx, "shop")
	if cmd := r.run.calls[0].Env["GIT_SSH_COMMAND"]; !strings.HasSuffix(cmd, "StrictHostKeyChecking=yes") {
		t.Errorf("a later fetch ran with %q, want strict checking", cmd)
	}
	if err := r.db.Read().QueryRow("SELECT host_key FROM stacks_stacks WHERE name = 'shop'").Scan(&stored); err != nil || stored != presented {
		t.Errorf("host_key = %q (%v), want the first key kept", stored, err)
	}

	// ssh records a server in a form of its own, whatever the URL says.
	for url, recorded := range map[string]string{
		"git@Git.Example.COM:a/shop.git":              "git.example.com",
		"ssh://git@[2001:DB8:0:0::1]:2222/a/shop.git": "[2001:db8::1]:2222",
	} {
		t.Run(url, func(t *testing.T) {
			r := newRig(t)
			presented, _ := hostLine(t, recorded)
			git := &fakeGit{head: headSHA, presents: presented}
			r.run.gitRun = git.run
			r.done(refCreate, CreateInput{Name: "shop", URL: url, Auth: AuthKey})
			if got := r.fetch(ctx, "shop").HostKeyFingerprint; got == "" || got != hostKeyFingerprint(presented) {
				t.Errorf("after the first fetch the fingerprint is %q, want the presented key's", got)
			}
			r.run.calls = nil
			git.presents, _ = hostLine(t, recorded)
			if got := r.fetch(ctx, "shop").HostKeyFingerprint; got != hostKeyFingerprint(presented) {
				t.Errorf("after a fetch from a server with another key the fingerprint is %q, want the first key's", got)
			}
			if cmd := r.run.calls[0].Env["GIT_SSH_COMMAND"]; !strings.HasSuffix(cmd, "StrictHostKeyChecking=yes") {
				t.Errorf("the second fetch ran with %q, want strict checking", cmd)
			}
		})
	}

	t.Run("pasted line", func(t *testing.T) {
		r := newRig(t)
		pasted, _ := hostLine(t, "git.example.com")
		r.run.gitRun = (&fakeGit{head: headSHA, presents: presented}).run
		in := shopSSH
		in.KnownHosts = pasted
		r.done(refCreate, in)
		out := r.fetch(ctx, "shop")
		if out.HostKeyFingerprint != hostKeyFingerprint(pasted) {
			t.Errorf("fingerprint = %q, want the pasted key's", out.HostKeyFingerprint)
		}
		if cmd := r.run.calls[0].Env["GIT_SSH_COMMAND"]; !strings.HasSuffix(cmd, "StrictHostKeyChecking=yes") {
			t.Errorf("first clone with a pasted line ran with %q", cmd)
		}
		var stored string
		if err := r.db.Read().QueryRow("SELECT host_key FROM stacks_stacks WHERE name = 'shop'").Scan(&stored); err != nil || stored != "" {
			t.Errorf("host_key = %q (%v), want none learned", stored, err)
		}
	})
}

func TestFetchResultCodes(t *testing.T) {
	failing := func(stderr string) func(context.Context) (core.CmdResult, error) {
		return func(context.Context) (core.CmdResult, error) {
			return core.CmdResult{ExitCode: 128, Stderr: []byte(stderr)}, nil
		}
	}
	for _, tc := range []struct {
		name string
		fail func(context.Context) (core.CmdResult, error)
		want string
	}{
		{"auth", failing("remote: Invalid username or token.\nfatal: Authentication failed for 'https://git.example.com/a/shop.git/'\n"), fetchAuthFailed},
		{"no prompt", failing("fatal: could not read Username for 'https://git.example.com': terminal prompts disabled\n"), fetchAuthFailed},
		{"deploy key", failing("git@git.example.com: Permission denied (publickey).\nfatal: Could not read from remote repository.\n"), fetchAuthFailed},
		{"host key", failing("Host key verification failed.\nfatal: Could not read from remote repository.\n"), fetchHostKeyMismatch},
		{"changed host key", failing("@@@ WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED! @@@\nHost key verification failed.\n"), fetchHostKeyMismatch},
		{"dns", failing("fatal: unable to access 'https://git.example.com/a/shop.git/': Could not resolve host: git.example.com\n"), fetchUnreachable},
		{"refused", failing("ssh: connect to host git.example.com port 22: Connection refused\n"), fetchUnreachable},
		{"deadline", func(ctx context.Context) (core.CmdResult, error) {
			<-ctx.Done()
			return core.CmdResult{ExitCode: -1}, ctx.Err()
		}, fetchTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.run.gitRun = (&fakeGit{head: headSHA, fail: tc.fail}).run
			r.done(refCreate, shopHTTPS)
			ctx := context.Background()
			if tc.want == fetchTimeout {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 50*time.Millisecond)
				defer cancel()
			}
			out := r.fetch(ctx, "shop")
			if out.Result != tc.want || out.FetchedAt == "" {
				t.Errorf("fetch = %+v, want result %s", out, tc.want)
			}
			var code string
			if err := r.db.Read().QueryRow("SELECT result_code FROM stacks_fetch WHERE stack = 'shop'").Scan(&code); err != nil || code != tc.want {
				t.Errorf("cached code = %q (%v), want %s", code, err, tc.want)
			}
		})
	}

	t.Run("failure keeps the last head", func(t *testing.T) {
		r := newRig(t)
		git := &fakeGit{head: headSHA, commits: 1}
		r.run.gitRun = git.run
		r.done(refCreate, shopHTTPS)
		r.deployed(deployedSHA)
		r.fetch(context.Background(), "shop")
		git.fail = failing("fatal: Authentication failed\n")
		out := r.fetch(context.Background(), "shop")
		if out.Result != fetchAuthFailed || out.Head != headSHA || len(out.Commits) != 1 {
			t.Errorf("fetch = %+v, want auth_failed beside the last head and commits", out)
		}
	})
}

// A fetch that git had no part in ending has failed too: the stack shows it, or
// it would show the last good one while no new commit arrives. One whose caller
// went away found nothing out.
func TestFetchFailsOutsideGit(t *testing.T) {
	for name, c := range map[string]struct {
		breaks func(r *rig, git *fakeGit, cancel func())
		code   errcode.Code
		stored string
	}{
		"no ssh client": {func(r *rig, _ *fakeGit, _ func()) {
			lstat := r.m.d.lstat
			r.m.d.lstat = func(path string) (fs.FileInfo, error) {
				if path == sshPath {
					return nil, fs.ErrNotExist
				}
				return lstat(path)
			}
		}, errcode.StacksSSHMissing, fetchUnreachable},
		"git cannot start": {func(_ *rig, git *fakeGit, _ func()) {
			git.fail = func(context.Context) (core.CmdResult, error) { return core.CmdResult{}, fs.ErrNotExist }
		}, errcode.Internal, fetchUnreachable},
		"a deploy key that does not open": {func(r *rig, _ *fakeGit, _ func()) {
			r.exec("UPDATE stacks_stacks SET key_ct = x'00'")
		}, errcode.Internal, fetchUnreachable},
		"no directory": {func(r *rig, _ *fakeGit, _ func()) {
			if err := os.RemoveAll(filepath.Join(r.treeDir, "shop")); err != nil {
				r.t.Fatal(err)
			}
		}, errcode.Internal, fetchUnreachable},
		"no caller": {func(_ *rig, git *fakeGit, cancel func()) {
			git.fail = func(ctx context.Context) (core.CmdResult, error) {
				cancel()
				return core.CmdResult{ExitCode: -1}, ctx.Err()
			}
		}, errcode.Internal, fetchOK},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			git := &fakeGit{head: headSHA, commits: 1}
			r.run.gitRun = git.run
			r.done(refCreate, shopSSH)
			r.deployed(deployedSHA)
			good := r.fetch(context.Background(), "shop")
			r.env.Clock.(*coretest.FakeClock).Advance(time.Hour)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c.breaks(r, git, cancel)
			_, err := (fetch{m: r.m}).Read(ctx, r.env, FetchInput{Name: "shop"})
			wantCode(t, err, c.code)
			got := r.list()[0]
			if got.FetchResult != c.stored || (got.FetchedAt == good.FetchedAt) != (c.stored == fetchOK) || got.Head != headSHA || *got.Behind != 1 {
				t.Errorf("the stack shows a fetch at %s that ended %q, head %s and %d behind; want %q beside the last head", got.FetchedAt,
					got.FetchResult, got.Head, *got.Behind, c.stored)
			}
		})
	}
}

func TestFetchMutex(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	git := &fakeGit{head: headSHA, commits: 1}
	r.run.gitRun = git.run
	r.done(refCreate, shopHTTPS)
	r.deployed(deployedSHA)
	cached := r.fetch(ctx, "shop")

	unlock, ok, err := tryLockStack(filepath.Join(r.treeDir, "shop"))
	if err != nil || !ok {
		t.Fatalf("lock: %v, %v", ok, err)
	}
	r.run.calls = nil
	git.head = "4444444444444444444444444444444444444444"
	held := r.fetch(ctx, "shop")
	if got := r.gitVectors(); len(got) != 0 {
		t.Errorf("a fetch under a held mutex ran %q", got)
	}
	if held.Head != cached.Head || held.FetchedAt != cached.FetchedAt || held.Result != cached.Result {
		t.Errorf("fetch under a held mutex = %+v, want the cache %+v", held, cached)
	}
	unlock()
	if out := r.fetch(ctx, "shop"); out.Head != git.head {
		t.Errorf("fetch after the release = %+v, want the new head", out)
	}
}

// TestFetchDeployedRule pins that a fetch caches the commit the stack's
// newest deploy row names: after deploys of deployedSHA and then of a
// later commit, a newer failed deploy row or the undo of that later deploy
// leaves deployedSHA deployed, though the newest succeeded row names the
// later commit.
func TestFetchDeployedRule(t *testing.T) {
	ctx := context.Background()
	const later = "3333333333333333333333333333333333333333"
	for _, result := range []string{"failed", "undone"} {
		t.Run(result, func(t *testing.T) {
			r := newRig(t)
			r.run.gitRun = (&fakeGit{head: headSHA, commits: 3}).run
			r.done(refCreate, shopHTTPS)
			r.deployed(deployedSHA)
			for _, row := range [][2]string{{later, "succeeded"}, {later, result}} {
				r.exec(`INSERT INTO stacks_deploys (stack, change_id, actor, from_commit, to_commit, result, at)
					VALUES ('shop', 'c1', 'user:u1', ?, ?, ?, '2026-12-02T00:00:00Z')`, deployedSHA, row[0], row[1])
			}
			if got := r.fetch(ctx, "shop"); got.Deployed != deployedSHA || len(got.Commits) != 3 {
				t.Errorf("fetch = deployed %s with %d commits, want %s and the commits after it", got.Deployed, len(got.Commits), deployedSHA)
			}
		})
	}
}
