package stacks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/modules/firewall"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// NoInput is the input of a read that takes none.
type NoInput struct{}

// GetInput names the stack stacks.stack.get reads.
type GetInput struct {
	Name string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,39}$" jsonschema_description:"The stack."`
}

// AutoAttempt is the last automatic deploy of a stack.
type AutoAttempt struct {
	Commit   string `json:"commit"`
	Result   string `json:"result" jsonschema:"enum=started,enum=succeeded,enum=failed,enum=refused" jsonschema_description:"How the attempt ended; started while its change is still running."`
	Code     string `json:"code" jsonschema_description:"The error code of a failed or refused attempt."`
	ChangeID string `json:"changeId" jsonschema_description:"The deploy change; empty for a refused plan, which made none."`
	At       string `json:"at"`
}

// StackRow is one stack of stacks.stack.list. It holds no credential: the
// repository URL never carries a user or token, which
// stacks.stack.set-secrets keeps sealed.
type StackRow struct {
	Name              string   `json:"name"`
	URL               string   `json:"repository"`
	Branch            string   `json:"branch"`
	Subdirectory      string   `json:"subdirectory"`
	ComposeFiles      []string `json:"composeFiles"`
	Profiles          []string `json:"profiles"`
	Auth              string   `json:"auth"`
	PollMinutes       int      `json:"pollMinutes"`
	HealthWaitMinutes int      `json:"healthWaitMinutes"`
	AutoDeploy        bool     `json:"autoDeploy"`
	AutoDue           bool     `json:"autoDue" jsonschema_description:"The branch head waits for an automatic deploy: auto-deploy is on, a person has tried a first deploy, and the head is new since the last automatic deploy and the last deploy by a person. When the plan of its automatic deploy was cut short, as by a time limit, it waits once more from the next fetch on, and when a registry refused the deploy, once a sign-in was made or accepted after it began."`
	Trusted           bool     `json:"trusted" jsonschema_description:"The untrusted stack policy is off for the stack: its containers can hold root on the host."`
	HostKey           string   `json:"hostKey,omitempty" jsonschema_description:"How an SSH repository's host key is trusted: pinned, or on first use."`
	CreatedAt         string   `json:"createdAt"`
	Deployed          string   `json:"deployed" jsonschema_description:"The commit the stack runs, empty before its first deploy."`
	DeployedAt        string   `json:"deployedAt" jsonschema_description:"When the stack started running that commit."`
	Head              string   `json:"head" jsonschema_description:"The branch head at the last fetch that succeeded, empty before the first."`
	Behind            *int     `json:"behind" jsonschema:"nullable" jsonschema_description:"The commits of the branch after the deployed one, from the last fetch; 50 means 50 or more. Null when unknown until the next fetch."`
	Running           *int     `json:"running" jsonschema:"nullable" jsonschema_description:"The stack's containers that run; null when Docker did not answer."`
	Containers        *int     `json:"containers" jsonschema:"nullable" jsonschema_description:"The stack's containers, running or not; null when Docker did not answer."`
	FetchedAt         string   `json:"fetchedAt" jsonschema_description:"When the last fetch ran, empty before the first."`
	FetchResult       string   `json:"fetchResult" jsonschema:"enum=,enum=ok,enum=auth_failed,enum=host_key_mismatch,enum=timeout,enum=unreachable"`
	// Auto is the stacks_auto row (Contracts, Stacks): the web shows
	// "Auto-deploy stopped at <short hash>" from it when it failed or was
	// refused. No other field carries it.
	Auto *AutoAttempt `json:"auto" jsonschema:"nullable" jsonschema_description:"The last automatic deploy, null when there was none since a person deployed and while a plan that was cut short waits to be made once more."`
}

// StackList is the output of stacks.stack.list.
type StackList struct {
	Stacks       []StackRow           `json:"stacks"`
	ComposeIssue *engine.ComposeIssue `json:"composeIssue,omitempty" jsonschema:"nullable" jsonschema_description:"Why no stack can be deployed or updated on this host; absent when they can."`
}

// DeployEntry is one deploy of a stack's history.
type DeployEntry struct {
	ChangeID string `json:"changeId"`
	Actor    string `json:"actor"`
	From     string `json:"from" jsonschema_description:"The commit before, empty for a first deploy."`
	To       string `json:"to"`
	Result   string `json:"result" jsonschema:"enum=succeeded,enum=failed,enum=undone"`
	At       string `json:"at"`
}

// StackDetail is the output of stacks.stack.get: the stack's list row with
// its deploy history, its keys and the names of its env values, never a
// value, a token or a private key.
type StackDetail struct {
	StackRow
	Commits            []Commit      `json:"commits" jsonschema_description:"The commits behind counts, newest first, from the last fetch; at most 50, and empty when behind is null or 0."`
	Deploys            []DeployEntry `json:"deploys" jsonschema_description:"The last 20 deploys, newest first."`
	PublicKey          string        `json:"publicKey,omitempty" jsonschema_description:"The deploy key's public half."`
	HostKeyFingerprint string        `json:"hostKeyFingerprint,omitempty" jsonschema_description:"The SHA256 fingerprint of the SSH server key the stack checks."`
	EnvNames           []string      `json:"envNames" jsonschema_description:"The names of the stack's env values."`
	Credentials        bool          `json:"credentials" jsonschema_description:"An HTTPS user and token are stored."`
}

func (m module) readActions() []core.ActionDef {
	read := func(verb, summary string) core.ActionSpec {
		return core.ActionSpec{Name: ID + ".stack." + verb, Version: 1, Class: core.ClassRead, Side: core.SideAgent, MinScope: core.ScopeRead, Summary: summary}
	}
	return []core.ActionDef{
		core.DefineRead[NoInput, StackList](read("list", "List this host's stacks: repository, branch, deployed commit, commits behind, "+
			"trust, running containers, the last fetch and the last automatic deploy."), list{m: m}),
		core.DefineRead[GetInput, StackDetail](read("get", "Read one stack: what the list shows, the commits it is behind, its last 20 deploys, its deploy "+
			"key's public half, its host key fingerprint and the names of its env values."), get{m: m}),
	}
}

// counts are the containers of a stack: all of them, and those running.
type counts struct{ all, running int }

// containerCounts are the containers of every Compose project, by project,
// nil when Docker did not answer: a read still reports the rest. The controller
// repeats the list by itself, and a connection would start a Docker that
// somebody has stopped.
func (m module) containerCounts(ctx context.Context, env core.Env) map[string]counts {
	if firewall.DockerStopped(ctx, env) {
		return nil
	}
	list, err := m.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true, Filters: dockerapi.Filters{"label": {projectLabel}}})
	if err != nil {
		env.Log.Debug("stacks: the container counts are unknown", "error", err)
		return nil
	}
	out := map[string]counts{}
	for _, c := range list {
		project, ok := c.Labels[projectLabel]
		if !ok {
			continue
		}
		n := out[project]
		n.all++
		if c.State == "running" {
			n.running++
		}
		out[project] = n
	}
	return out
}

// stackRow is stack r as the reads report it, with its containers from n.
func stackRow(ctx context.Context, q querier, r row, n map[string]counts) (StackRow, error) {
	s := StackRow{
		Name: r.Name, URL: r.URL, Branch: r.Branch, Subdirectory: r.Subdirectory, ComposeFiles: r.ComposeFiles, Profiles: r.Profiles,
		Auth: r.Auth, PollMinutes: r.PollMinutes, HealthWaitMinutes: r.HealthWaitMinutes, AutoDeploy: r.AutoDeploy,
		Trusted: r.Trusted, CreatedAt: r.CreatedAt,
	}
	switch {
	case r.KnownHosts != "":
		s.HostKey = hostKeyPinned
	case r.trustsOnFirstUse():
		s.HostKey = hostKeyFirstUse
	}
	if n != nil {
		c := n[r.Name]
		s.Containers, s.Running = &c.all, &c.running
	}
	var err error
	if s.Deployed, err = deployedCommit(ctx, q, r.Name); err != nil {
		return StackRow{}, err
	}
	if s.Deployed != "" {
		if s.DeployedAt, err = deployedAt(ctx, q, r.Name); err != nil {
			return StackRow{}, err
		}
	}
	f, err := cachedFetch(ctx, q, r.Name)
	if err != nil {
		return StackRow{}, err
	}
	s.Head, s.FetchedAt, s.FetchResult, s.Behind = f.Head, f.FetchedAt, f.Result, behind(f, s.Deployed)
	last, err := lastAuto(ctx, q, r.Name)
	if err != nil {
		return StackRow{}, err
	}
	if s.AutoDue, err = autoDue(ctx, q, r, f, s.Deployed, last); err != nil {
		return StackRow{}, err
	}
	if last != nil && last.Result != autoSeen && last.Result != autoCutShort {
		s.Auto = last
	}
	return s, nil
}

// autoDue reports whether an automatic deploy of the branch head that f, the
// last fetch of stack r, found is due: auto-deploy is on, and the head is not
// what the stack runs nor the commit of last, which an automatic deploy
// tried or a person knew when they deployed. When the plan of last was cut
// short, a fetch since then makes its commit due again, and when a registry
// refused last, a sign-in that became usable since it began. Without a last
// nobody has deployed the stack yet, and its secrets may still be missing.
func autoDue(ctx context.Context, q querier, r row, f FetchOutput, deployed string, last *AutoAttempt) (bool, error) {
	switch {
	case !r.AutoDeploy || last == nil || f.Head == "" || f.Head == deployed:
		return false, nil
	case f.Head != last.Commit || last.Result == autoCutShort && f.FetchedAt > last.At:
		return true, nil
	}
	return registryauth.TryAgain(ctx, q, last.Code, last.ChangeID)
}

// deployedAt is when stack name started running its deployed commit: the
// time of its newest deploy row that moved it, a failed deploy having put
// the commit before back.
func deployedAt(ctx context.Context, q querier, name string) (string, error) {
	var at string
	err := q.QueryRowContext(ctx, `SELECT at FROM stacks_deploys WHERE stack = ? AND result != ? ORDER BY id DESC LIMIT 1`,
		name, deployFailed).Scan(&at)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("stacks: read the deploys of %s: %w", name, err)
	}
	return at, nil
}

// waiting are the commits of the branch that follow deployed at the last
// fetch f, newest first, ok false when f cannot tell: before a first deploy
// or fetch, or once the stack went to a commit that fetch did not list.
func waiting(f FetchOutput, deployed string) (commits []Commit, ok bool) {
	switch {
	case deployed == "" || f.Head == "":
		return nil, false
	case deployed == f.Head:
		return nil, true
	case deployed == f.Deployed:
		return f.Commits, true
	}
	i := slices.IndexFunc(f.Commits, func(c Commit) bool { return c.Hash == deployed })
	if i < 0 {
		return nil, false
	}
	return f.Commits[:i], true
}

// behind is how many commits wait for a deploy, nil when f cannot tell.
func behind(f FetchOutput, deployed string) *int {
	commits, ok := waiting(f, deployed)
	if !ok {
		return nil
	}
	n := len(commits)
	return &n
}

// lastAuto is stack name's stacks_auto row, a seen one included, nil when it
// has none. A started row whose change is over was cut off before it could
// record its end, and reads as the change ended.
func lastAuto(ctx context.Context, q querier, name string) (*AutoAttempt, error) {
	var a AutoAttempt
	var state, code string
	err := q.QueryRowContext(ctx, `SELECT a.commit_hash, a.result, a.code, a.change_id, a.at, coalesce(c.state, ''), coalesce(c.error_code, '')
		FROM stacks_auto a LEFT JOIN core_changes c ON c.id = a.change_id WHERE a.stack = ?`, name).
		Scan(&a.Commit, &a.Result, &a.Code, &a.ChangeID, &a.At, &state, &code)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("stacks: read the automatic deploy of %s: %w", name, err)
	case a.Result != autoStarted || state == core.StateApplying || state == core.StateRecovering:
	case state == core.StateCompleted:
		a.Result = autoSucceeded
	default:
		a.Result, a.Code = autoFailed, code
	}
	return &a, nil
}

type list struct{ m module }

func (h list) Read(ctx context.Context, env core.Env, _ NoInput) (StackList, error) {
	q := env.DB.Read()
	rows, err := q.QueryContext(ctx, "SELECT "+rowColumns+" FROM stacks_stacks ORDER BY name")
	if err != nil {
		return StackList{}, fmt.Errorf("stacks: list the stacks: %w", err)
	}
	var stacks []row
	for rows.Next() {
		r, err := scanRow(rows.Scan)
		if err != nil {
			_ = rows.Close()
			return StackList{}, fmt.Errorf("stacks: read a stack: %w", err)
		}
		stacks = append(stacks, r)
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return StackList{}, fmt.Errorf("stacks: list the stacks: %w", err)
	}
	out := StackList{Stacks: []StackRow{}, ComposeIssue: engine.FindComposeIssue(h.m.d.lstat, h.m.d.readFile)}
	if len(stacks) == 0 {
		return out, nil
	}
	n := h.m.containerCounts(ctx, env)
	for _, r := range stacks {
		s, err := stackRow(ctx, q, r, n)
		if err != nil {
			return StackList{}, err
		}
		out.Stacks = append(out.Stacks, s)
	}
	return out, nil
}

type get struct{ m module }

func (h get) Read(ctx context.Context, env core.Env, in GetInput) (StackDetail, error) {
	if err := checkName(in.Name); err != nil {
		return StackDetail{}, err
	}
	q := env.DB.Read()
	r, err := loadRow(ctx, q, in.Name)
	if err != nil {
		return StackDetail{}, err
	}
	if r == nil {
		return StackDetail{}, refuse(errcode.NotFound, "stack %s does not exist", in.Name)
	}
	s, err := stackRow(ctx, q, *r, h.m.containerCounts(ctx, env))
	if err != nil {
		return StackDetail{}, err
	}
	out := StackDetail{StackRow: s, PublicKey: r.PublicKey, Commits: []Commit{}, EnvNames: []string{}}
	if out.Deploys, err = deployHistory(ctx, q, r.Name); err != nil {
		return StackDetail{}, err
	}
	f, err := cachedFetch(ctx, q, r.Name)
	if err != nil {
		return StackDetail{}, err
	}
	out.HostKeyFingerprint = f.HostKeyFingerprint
	if commits, _ := waiting(f, s.Deployed); commits != nil {
		out.Commits = commits
	}
	sec, err := loadSecrets(ctx, q, env.Sealer, r.Name)
	if err != nil {
		return StackDetail{}, err
	}
	if sec != nil {
		out.EnvNames, out.Credentials = envNames(sec.Env), sec.HTTPS != nil
	}
	return out, nil
}

// deployHistory is stack name's deploy rows, newest first.
func deployHistory(ctx context.Context, q querier, name string) ([]DeployEntry, error) {
	rows, err := q.QueryContext(ctx, `SELECT change_id, actor, from_commit, to_commit, result, at FROM stacks_deploys
		WHERE stack = ? ORDER BY id DESC LIMIT ?`, name, keepDeploys)
	if err != nil {
		return nil, fmt.Errorf("stacks: read the deploys of %s: %w", name, err)
	}
	defer func() { _ = rows.Close() }()
	out := []DeployEntry{}
	for rows.Next() {
		var d DeployEntry
		if err := rows.Scan(&d.ChangeID, &d.Actor, &d.From, &d.To, &d.Result, &d.At); err != nil {
			return nil, fmt.Errorf("stacks: read a deploy of %s: %w", name, err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("stacks: read the deploys of %s: %w", name, err)
	}
	return out, nil
}
