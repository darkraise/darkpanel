package stacks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/platform"
)

// The result codes of a fetch (spec 1.5).
const (
	fetchOK              = "ok"
	fetchAuthFailed      = "auth_failed"
	fetchHostKeyMismatch = "host_key_mismatch"
	fetchTimeout         = "timeout"
	fetchUnreachable     = "unreachable"
)

const (
	fetchBudget = 5 * time.Minute
	// maxCommits is how many commits between the deployed commit and the
	// branch head a fetch keeps; git log is given the same number.
	maxCommits = "50"
	// headTimeFormat is that of the engine's times, which stacks_fetch.head_at
	// is compared with.
	headTimeFormat = "2006-01-02T15:04:05.000000000Z"
)

var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// FetchInput names the stack to fetch.
type FetchInput struct {
	Name string `json:"name" jsonschema:"minLength=1,maxLength=40" jsonschema_description:"The stack's name."`
}

// Commit is one commit between the deployed commit and the branch head.
type Commit struct {
	Hash    string `json:"hash"`
	Subject string `json:"subject"`
	Author  string `json:"author"`
	Date    string `json:"date"`
}

// FetchOutput is what the last fetch of a stack found.
type FetchOutput struct {
	Name               string   `json:"name"`
	Deployed           string   `json:"deployed" jsonschema_description:"The deployed commit, empty before the first deploy."`
	Head               string   `json:"head" jsonschema_description:"The branch head at the last fetch that succeeded."`
	Commits            []Commit `json:"commits" jsonschema_description:"Up to 50 commits after the deployed commit, newest first; none before the first deploy."`
	FetchedAt          string   `json:"fetchedAt" jsonschema_description:"When the last fetch ran, success or not; empty before the first."`
	Result             string   `json:"result" jsonschema:"enum=,enum=ok,enum=auth_failed,enum=host_key_mismatch,enum=timeout,enum=unreachable" jsonschema_description:"How the last fetch ended."`
	HostKeyFingerprint string   `json:"hostKeyFingerprint,omitempty" jsonschema_description:"The SHA256 fingerprint of the SSH server key the stack checks: the pasted one, or the one trusted on first use."`
}

func (m module) fetchAction() core.ActionDef {
	return core.DefineRead[FetchInput, FetchOutput](core.ActionSpec{
		Name: ID + ".stack.fetch", Version: 1, Class: core.ClassRead, Side: core.SideAgent, MinScope: core.ScopeOperate,
		Refreshes: true, ApplyTimeout: fetchBudget,
		Summary: "Fetch a stack's branch and cache its head and the commits after the deployed one; the checkout is left as it is.",
	}, fetch{m: m})
}

type fetch struct{ m module }

// Read clones the stack's repository on first use, without a checkout, and
// fetches it afterwards, then caches what it found. While another git call
// of the stack holds its mutex, it answers the cache without calling git.
func (h fetch) Read(ctx context.Context, env core.Env, in FetchInput) (FetchOutput, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return FetchOutput{}, err
	}
	unlock, ok, err := tryLockStack(filepath.Join(h.m.d.treeDir, r.Name))
	if err != nil {
		return FetchOutput{}, notFetched(ctx, env, r, err)
	}
	if !ok {
		return cachedFetch(ctx, env.DB.Read(), r.Name)
	}
	defer unlock()
	st, err := h.m.stackCtx(ctx, env, r)
	if err != nil {
		return FetchOutput{}, notFetched(ctx, env, r, err)
	}
	if _, err := h.m.refresh(ctx, env, st, r); err != nil {
		return FetchOutput{}, err
	}
	return cachedFetch(context.WithoutCancel(ctx), env.DB.Read(), r.Name)
}

// refresh fetches stack r's branch, while the caller holds the stack's
// mutex, caches what the fetch found and answers its result code. An error
// is one that is not git's.
func (m module) refresh(ctx context.Context, env core.Env, st stackCtx, r row) (string, error) {
	var learned string
	st.learned = &learned
	found, ferr := m.fetchRepo(ctx, env, st, r)
	code, err := fetchCode(ctx, ferr)
	if err != nil {
		return "", notFetched(ctx, env, r, err)
	}
	if code != fetchOK {
		env.Log.Info("stack fetch failed", "stack", r.Name, "result", code, "error", ferr.Error())
	}
	// A fetch that ran out of time still records that it did.
	if err := storeFetch(context.WithoutCancel(ctx), env, r, found, code, learned); err != nil {
		return "", err
	}
	return code, nil
}

// notFetched answers err, which is not git's and ended a fetch of stack r, and
// caches a failed fetch: the last good one would still be shown, and no new
// commit found. A caller that went away is no failure.
func notFetched(ctx context.Context, env core.Env, r row, err error) error {
	if ctx.Err() == nil {
		env.Log.Info("stack fetch failed", "stack", r.Name, "result", fetchUnreachable, "error", err.Error())
		if serr := storeFetch(ctx, env, r, fetched{}, fetchUnreachable, ""); serr != nil {
			env.Log.Error("stacks: record a failed fetch", "stack", r.Name, "error", serr)
		}
	}
	return err
}

// checkoutCtx is stack r's checkout with what the policy and Compose read it
// with: a stack whose stored secrets no longer open can still be deleted.
func (m module) checkoutCtx(env core.Env, r row) (stackCtx, error) {
	tree, err := env.Files.Tree(m.d.treeDir)
	if err != nil {
		return stackCtx{}, fmt.Errorf("stacks: open %s: %w", m.d.treeDir, err)
	}
	st := stackCtx{
		exec: env.Exec, lstat: m.d.lstat, dir: m.d.treeDir + "/" + r.Name + "/" + repoDir,
		name: r.Name, trusted: r.Trusted, project: m.project(r), dataDir: m.d.treeDir + "/" + r.Name + "/" + dataDir,
		tree: tree, readFile: m.d.readFile, resolved: m.d.resolved, configTimeout: m.d.config,
	}
	for _, f := range r.ComposeFiles {
		st.files = append(st.files, path.Join(r.Subdirectory, f))
	}
	return st, nil
}

// stackCtx is checkoutCtx with what git reads stack r's repository with.
func (m module) stackCtx(ctx context.Context, env core.Env, r row) (stackCtx, error) {
	u, err := parseRepoURL(r.URL)
	if err != nil {
		return stackCtx{}, err
	}
	st, err := m.checkoutCtx(env, r)
	if err != nil {
		return stackCtx{}, err
	}
	st.runtime, st.branch = m.d.runtime, r.Branch
	st.url, st.repo = r.URL, u
	st.knownHosts, st.hostKey = r.KnownHosts, r.HostKey
	switch r.Auth {
	case AuthToken:
		s, err := loadSecrets(ctx, env.DB.Read(), env.Sealer, r.Name)
		if err != nil {
			return stackCtx{}, err
		}
		if s != nil {
			st.https = s.HTTPS
		}
	case AuthKey:
		if st.key, err = privateKey(ctx, env, r.Name); err != nil {
			return stackCtx{}, err
		}
	}
	return st, nil
}

// planCtx is stackCtx for a plan or the check before an undo: it holds the .env
// file as the apply or the undo writes it.
func (m module) planCtx(ctx context.Context, env core.Env, r row) (stackCtx, error) {
	st, err := m.stackCtx(ctx, env, r)
	if err != nil {
		return stackCtx{}, err
	}
	values, err := storedEnv(ctx, env, r.Name)
	if err != nil {
		return stackCtx{}, err
	}
	st.env, err = m.envFile(r.Name, values)
	return st, err
}

// fetched is what a fetch that succeeded found.
type fetched struct {
	deployed, head string
	commits        []Commit
}

// fetchRepo brings the branch of stack r into its checkout's object store
// and remote refs; it never touches the checkout's files or HEAD.
func (m module) fetchRepo(ctx context.Context, env core.Env, st stackCtx, r row) (fetched, error) {
	tree, err := env.Files.Tree(m.d.treeDir)
	if err != nil {
		return fetched{}, fmt.Errorf("stacks: open %s: %w", m.d.treeDir, err)
	}
	switch _, err := tree.Stat(r.Name + "/" + repoDir + "/.git"); {
	case errors.Is(err, fs.ErrNotExist):
		_, err = gitRun(ctx, st, "clone", "--branch", r.Branch, "--single-branch", "--no-tags", "--no-checkout", "--", r.URL, st.dir)
		if err != nil {
			return fetched{}, err
		}
	case err != nil:
		return fetched{}, fmt.Errorf("stacks: look for the checkout of %s: %w", r.Name, err)
	default:
		// The URL and refspec are always given, so nothing depends on the
		// checkout's .git/config, and a new branch is fetched after a
		// --single-branch clone.
		if _, err := gitRun(ctx, st, "-C", st.dir, "fetch", "--prune", "--no-tags", "--", r.URL,
			"+refs/heads/"+r.Branch+":refs/remotes/origin/"+r.Branch); err != nil {
			return fetched{}, err
		}
	}
	out, err := gitRun(ctx, st, "-C", st.dir, "rev-parse", "refs/remotes/origin/"+r.Branch)
	if err != nil {
		return fetched{}, err
	}
	f := fetched{head: strings.TrimSpace(string(out)), commits: []Commit{}}
	if !commitPattern.MatchString(f.head) {
		return fetched{}, fmt.Errorf("stacks: git rev-parse answered %q for the head of %s", f.head, r.Branch)
	}
	if f.deployed, err = deployedCommit(ctx, env.DB.Read(), r.Name); err != nil {
		return fetched{}, err
	}
	if f.deployed == "" || f.deployed == f.head {
		return f, nil
	}
	if out, err = gitRun(ctx, st, "-C", st.dir, "log", platform.GitLogFormat, "-n", maxCommits, f.deployed+".."+f.head); err != nil {
		return fetched{}, err
	}
	f.commits = parseLog(out)
	return f, nil
}

// deployedCommit is the commit stack name runs, as its newest deploy row
// says: the commit a deploy that succeeded went to, the one a failed deploy
// or an undo went back to; empty when the stack has no row. It is the one
// rule for the commit a stack runs.
func deployedCommit(ctx context.Context, q querier, name string) (string, error) {
	var to, from, result string
	err := q.QueryRowContext(ctx, `SELECT to_commit, from_commit, result FROM stacks_deploys WHERE stack = ?
		ORDER BY id DESC LIMIT 1`, name).Scan(&to, &from, &result)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("stacks: read the deploys of %s: %w", name, err)
	case result == deploySucceeded:
		return to, nil
	}
	return from, nil
}

// parseLog reads git log lines in platform.GitLogFormat. A long subject or
// author is cut.
func parseLog(out []byte) []Commit {
	commits := []Commit{}
	for line := range strings.SplitSeq(strings.TrimRight(string(out), "\n"), "\n") {
		parts := strings.SplitN(line, "\x1f", 4)
		if len(parts) != 4 || !commitPattern.MatchString(parts[0]) {
			continue
		}
		commits = append(commits, Commit{Hash: parts[0], Author: cut(parts[1]), Date: parts[2], Subject: cut(parts[3])})
	}
	return commits
}

// fetchCode is the result code of a fetch that ended with err; an error
// that is not git's is returned.
func fetchCode(ctx context.Context, err error) (string, error) {
	if err == nil {
		return fetchOK, nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fetchTimeout, nil
	}
	var ge *gitError
	if !errors.As(err, &ge) {
		return "", err
	}
	s := strings.ToLower(ge.stderr)
	has := func(subs ...string) bool {
		for _, sub := range subs {
			if strings.Contains(s, sub) {
				return true
			}
		}
		return false
	}
	switch {
	case has("host key verification failed", "remote host identification has changed"):
		return fetchHostKeyMismatch, nil
	case has("authentication failed", "permission denied", "could not read username", "could not read password",
		"returned error: 401", "returned error: 403"):
		return fetchAuthFailed, nil
	}
	return fetchUnreachable, nil
}

// storeFetch caches what a fetch of stack r found, and the host key ssh
// recorded on its first use. A failed fetch keeps the last head and
// commits beside its time and code. Nothing is written for a stack
// deleted, or moved to another repository or branch, meanwhile.
func storeFetch(ctx context.Context, env core.Env, r row, f fetched, code, learned string) error {
	now := env.Clock.Now().UTC()
	at := now.Format(timeFormat)
	commits, err := json.Marshal(f.commits)
	if err != nil {
		return fmt.Errorf("stacks: encode the commits of %s: %w", r.Name, err)
	}
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		if learned != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE stacks_stacks SET host_key = ? WHERE name = ? AND url = ? AND known_hosts = ''`,
				learned, r.Name, r.URL); err != nil {
				return err
			}
		}
		if code != fetchOK {
			_, err := tx.ExecContext(ctx, `INSERT INTO stacks_fetch (stack, fetched_at, result_code)
				SELECT name, ?, ? FROM stacks_stacks WHERE name = ? AND url = ? AND branch = ?
				ON CONFLICT (stack) DO UPDATE SET fetched_at = excluded.fetched_at, result_code = excluded.result_code`,
				at, code, r.Name, r.URL, r.Branch)
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO stacks_fetch (stack, deployed, head, head_at, commits_json, fetched_at, result_code)
			SELECT name, ?, ?, ?, ?, ?, ? FROM stacks_stacks WHERE name = ? AND url = ? AND branch = ?
			ON CONFLICT (stack) DO UPDATE SET deployed = excluded.deployed,
				head_at = CASE WHEN head = excluded.head THEN head_at ELSE excluded.head_at END, head = excluded.head,
				commits_json = excluded.commits_json, fetched_at = excluded.fetched_at, result_code = excluded.result_code`,
			f.deployed, f.head, now.Format(headTimeFormat), string(commits), at, code, r.Name, r.URL, r.Branch)
		return err
	}); err != nil {
		return fmt.Errorf("stacks: cache the fetch of %s: %w", r.Name, err)
	}
	return nil
}

// cachedFetch is the last fetch of stack name as the cache holds it.
func cachedFetch(ctx context.Context, q querier, name string) (FetchOutput, error) {
	out := FetchOutput{Name: name, Commits: []Commit{}}
	var url, known, learned, commits string
	err := q.QueryRowContext(ctx, `SELECT s.url, s.known_hosts, s.host_key, coalesce(f.deployed, ''), coalesce(f.head, ''),
			coalesce(f.commits_json, '[]'), coalesce(f.fetched_at, ''), coalesce(f.result_code, '')
		FROM stacks_stacks s LEFT JOIN stacks_fetch f ON f.stack = s.name WHERE s.name = ?`, name).
		Scan(&url, &known, &learned, &out.Deployed, &out.Head, &commits, &out.FetchedAt, &out.Result)
	if err != nil {
		return FetchOutput{}, fmt.Errorf("stacks: read the fetch of %s: %w", name, err)
	}
	if err := json.Unmarshal([]byte(commits), &out.Commits); err != nil {
		return FetchOutput{}, fmt.Errorf("stacks: the cached commits of %s: %w", name, err)
	}
	switch u, err := parseRepoURL(url); {
	case err != nil || !u.SSH:
	case known != "":
		out.HostKeyFingerprint = hostKeyFingerprint(known)
	case coversHost(learned, u.sshHost()):
		out.HostKeyFingerprint = hostKeyFingerprint(learned)
	}
	return out, nil
}
