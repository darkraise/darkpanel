package stacks

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	effectPrefix     = ID + ".stack:"
	composeKeyPrefix = "compose:"
	stackKeyPrefix   = ID + ":"
	projectLabel     = "com.docker.compose.project"
	timeFormat       = "2006-01-02T15:04:05Z"
	aptGet           = "/usr/bin/apt-get"

	// createTimeout covers the install of git on a host without it.
	createTimeout = 10 * time.Minute
	editTimeout   = 30 * time.Second

	// The entries of a stack's directory in the tree.
	repoDir     = "repo"
	dataDir     = "data"
	envFileName = ".env"
	// dataEnv is the variable a stack's Compose files mount their data below.
	dataEnv = "DARKPANEL_STACK_DATA"

	hostKeyFirstUse = "Host key trusted on first use"
	hostKeyPinned   = "Host key pinned"

	maxErrorLine = 300
)

// record is a stack as its effects describe it: what create writes and edit
// changes. Trust, the deploy key and the HTTPS credentials are not part of
// it, so an undo never puts them back.
type record struct {
	Name string `json:"name"`
	fields
	CreatedAt string `json:"createdAt"`
}

// row is a stack's record with what it holds besides.
type row struct {
	record
	Trusted        bool
	PublicKey      string
	HasCredentials bool
	// HostKey is the known_hosts line ssh recorded on the first fetch
	// without a pasted one.
	HostKey string
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

const rowColumns = `name, url, branch, subdirectory, files_json, profiles_json, auth, known_hosts, poll_minutes,
	health_minutes, auto_deploy, trusted, key_public, https_ct IS NOT NULL, created_at, host_key`

func scanRow(scan func(dest ...any) error) (row, error) {
	var r row
	var files, profiles string
	if err := scan(&r.Name, &r.URL, &r.Branch, &r.Subdirectory, &files, &profiles, &r.Auth, &r.KnownHosts, &r.PollMinutes,
		&r.HealthWaitMinutes, &r.AutoDeploy, &r.Trusted, &r.PublicKey, &r.HasCredentials, &r.CreatedAt, &r.HostKey); err != nil {
		return row{}, err
	}
	if err := json.Unmarshal([]byte(files), &r.ComposeFiles); err != nil {
		return row{}, fmt.Errorf("the Compose files of %s: %w", r.Name, err)
	}
	if err := json.Unmarshal([]byte(profiles), &r.Profiles); err != nil {
		return row{}, fmt.Errorf("the profiles of %s: %w", r.Name, err)
	}
	return r, nil
}

// loadRow is stack name's row, nil when there is none.
func loadRow(ctx context.Context, q querier, name string) (*row, error) {
	r, err := scanRow(q.QueryRowContext(ctx, "SELECT "+rowColumns+" FROM stacks_stacks WHERE name = ?", name).Scan)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("stacks: read stack %s: %w", name, err)
	}
	return &r, nil
}

// doc is the state document of a stack's effect: its record, or null for no
// stack.
func doc(r *record) core.StateDoc {
	if r == nil {
		return core.StateDoc{State: json.RawMessage("null")}
	}
	b, _ := json.Marshal(r)
	return core.StateDoc{State: b}
}

func docRecord(d core.StateDoc) (*record, error) {
	var r *record
	if err := json.Unmarshal(d.State, &r); err != nil {
		return nil, err
	}
	return r, nil
}

func resource(name string) string { return effectPrefix + name }

func keyAD(name string) string { return "stacks_stacks.key_ct." + name }

// stackLockKeys is the LockKeysFor of every stack action: the stack's
// Compose project and the stack itself.
func stackLockKeys(input json.RawMessage) ([]string, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, invalid("/name", "the input names no stack")
	}
	if err := checkName(in.Name); err != nil {
		return nil, err
	}
	return []string{composeKeyPrefix + in.Name, stackKeyPrefix + in.Name}, nil
}

// keyPair is a new ed25519 deploy key: the OpenSSH private key and the
// authorized_keys line of its public half.
func keyPair(comment string) (private, public string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", fmt.Errorf("stacks: generate a deploy key: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return "", "", fmt.Errorf("stacks: encode the deploy key: %w", err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", "", fmt.Errorf("stacks: encode the deploy key's public half: %w", err)
	}
	return string(pem.EncodeToMemory(block)), strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " " + comment, nil
}

// CreateInput is the input of stacks.stack.create. It takes no secret: the
// env values and the HTTPS user and token are set with
// stacks.stack.set-secrets.
type CreateInput struct {
	Name              string   `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,39}$" jsonschema_description:"The stack's name, which is its Compose project name: lower case letters, digits and hyphens."`
	URL               string   `json:"repository" jsonschema:"minLength=1,maxLength=2048" jsonschema_description:"The repository: https://host/path, ssh://user@host[:port]/path or user@host:path, without credentials."`
	Branch            string   `json:"branch,omitempty" jsonschema:"maxLength=200" jsonschema_description:"The branch to deploy; main when omitted."`
	Subdirectory      string   `json:"subdirectory,omitempty" jsonschema:"maxLength=255" jsonschema_description:"The directory of the repository the Compose files are in; its root when omitted."`
	ComposeFiles      []string `json:"composeFiles,omitempty" jsonschema:"maxItems=4" jsonschema_description:"One to four Compose files, relative to the subdirectory; compose.yaml when omitted."`
	Profiles          []string `json:"profiles,omitempty" jsonschema:"maxItems=16" jsonschema_description:"The Compose profiles to turn on."`
	Auth              string   `json:"auth,omitempty" jsonschema:"enum=none,enum=token,enum=key" jsonschema_description:"How the repository is read: none, token (an HTTPS user and token) or key (a deploy key the host generates); none when omitted."`
	KnownHosts        string   `json:"knownHosts,omitempty" jsonschema:"maxLength=4096" jsonschema_description:"The SSH server's known_hosts line; without it the first fetch trusts the key the server shows."`
	PollMinutes       *int     `json:"pollMinutes,omitempty" jsonschema_description:"How often the repository is fetched, 5 to 1440 minutes; 15 when omitted."`
	HealthWaitMinutes *int     `json:"healthWaitMinutes,omitempty" jsonschema_description:"How long a deploy waits for its containers to be healthy, 1 to 30 minutes; 3 when omitted."`
	AutoDeploy        bool     `json:"autoDeploy,omitempty" jsonschema_description:"Deploy new commits of the branch as they are fetched."`
}

// fields is in with the defaults of spec section 4 filled in.
func (in CreateInput) fields() fields {
	f := fields{
		URL: in.URL, Branch: in.Branch, Subdirectory: in.Subdirectory, ComposeFiles: slices.Clone(in.ComposeFiles),
		Profiles: slices.Clone(in.Profiles), Auth: in.Auth, KnownHosts: in.KnownHosts,
		PollMinutes: defaultPollMinutes, HealthWaitMinutes: defaultHealth, AutoDeploy: in.AutoDeploy,
	}
	if f.Branch == "" {
		f.Branch = defaultBranch
	}
	if len(f.ComposeFiles) == 0 {
		f.ComposeFiles = []string{defaultComposeFile}
	}
	if f.Profiles == nil {
		f.Profiles = []string{}
	}
	if f.Auth == "" {
		f.Auth = AuthNone
	}
	if in.PollMinutes != nil {
		f.PollMinutes = *in.PollMinutes
	}
	if in.HealthWaitMinutes != nil {
		f.HealthWaitMinutes = *in.HealthWaitMinutes
	}
	return f
}

// CreateOutput is the output of stacks.stack.create.
type CreateOutput struct {
	PublicKey string `json:"publicKey,omitempty" jsonschema_description:"The deploy key's public half, to add to the repository's deploy keys; empty unless auth is key."`
}

// EditInput is the input of stacks.stack.edit: a field left out keeps its
// value. It takes no secret.
type EditInput struct {
	Name              string    `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,39}$" jsonschema_description:"The stack to change."`
	URL               *string   `json:"repository,omitempty" jsonschema_description:"The repository; changing it clears the stack's trust and its HTTPS user and token."`
	Branch            *string   `json:"branch,omitempty" jsonschema_description:"The branch to deploy; changing it clears the stack's trust."`
	Subdirectory      *string   `json:"subdirectory,omitempty" jsonschema_description:"The directory of the Compose files; changing it clears the stack's trust."`
	ComposeFiles      *[]string `json:"composeFiles,omitempty" jsonschema_description:"One to four Compose files; changing them clears the stack's trust."`
	Profiles          *[]string `json:"profiles,omitempty" jsonschema_description:"The Compose profiles to turn on."`
	Auth              *string   `json:"auth,omitempty" jsonschema_description:"none, token or key."`
	KnownHosts        *string   `json:"knownHosts,omitempty" jsonschema_description:"The SSH server's known_hosts line; empty trusts the key the server shows on the first fetch."`
	PollMinutes       *int      `json:"pollMinutes,omitempty" jsonschema_description:"How often the repository is fetched, 5 to 1440 minutes."`
	HealthWaitMinutes *int      `json:"healthWaitMinutes,omitempty" jsonschema_description:"How long a deploy waits for its containers, 1 to 30 minutes."`
	AutoDeploy        *bool     `json:"autoDeploy,omitempty" jsonschema_description:"Deploy new commits of the branch as they are fetched."`
}

// EditOutput is the output of stacks.stack.edit.
type EditOutput struct {
	Cleared []string `json:"cleared" jsonschema_description:"What the change took away: trust, credentials."`
}

// NoInput is the input of a read that takes none.
type NoInput struct{}

// StackRow is one stack of stacks.stack.list. It holds no credential.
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
	Trusted           bool     `json:"trusted"`
	PublicKey         string   `json:"publicKey,omitempty" jsonschema_description:"The deploy key's public half."`
	HostKey           string   `json:"hostKey,omitempty" jsonschema_description:"How an SSH repository's host key is trusted: pinned, or on first use."`
	CreatedAt         string   `json:"createdAt"`
}

// StackList is the output of stacks.stack.list.
type StackList struct {
	Stacks []StackRow `json:"stacks"`
}

func (m module) stackActions() []core.ActionDef {
	change := func(verb, summary string, timeout time.Duration) core.ActionSpec {
		return core.ActionSpec{
			Name: ID + ".stack." + verb, Version: 1, Class: core.ClassCompensable, Side: core.SideAgent, Summary: summary,
			LockKeysFor: stackLockKeys, LockKeyPrefixes: []string{composeKeyPrefix, stackKeyPrefix},
			MinScope: core.ScopeAdmin, ApplyTimeout: timeout, LongRunning: timeout > 45*time.Second,
		}
	}
	undo := stackUndo{m: m}
	return append([]core.ActionDef{
		core.DefineMutating[CreateInput, CreateOutput](change("create", "Record a stack and create its directories and, for "+
			"deploy-key auth, its key; nothing is cloned. Installs git when the host has none.", createTimeout), create{m: m, stackUndo: undo}),
		core.DefineMutating[EditInput, EditOutput](change("edit", "Change a stack's repository, branch, files and settings; "+
			"the next fetch and deploy use them. A new repository, branch, subdirectory or file list clears the stack's trust.",
			editTimeout), edit{m: m, stackUndo: undo}),
		core.DefineRead[NoInput, StackList](core.ActionSpec{
			Name: ID + ".stack.list", Version: 1, Class: core.ClassRead, Side: core.SideAgent, MinScope: core.ScopeRead,
			Summary: "List this host's stacks with their repository, branch and settings.",
		}, list{}),
		m.fetchAction(),
		m.deployAction(),
	}, m.secretActions()...)
}

type create struct {
	m module
	stackUndo
}

// check validates in against the host and returns the record the stack
// would have, and whether git is still to install.
func (h create) check(ctx context.Context, env core.Env, in CreateInput) (record, bool, error) {
	if err := h.m.available(ctx, env); err != nil {
		return record{}, false, err
	}
	if err := checkName(in.Name); err != nil {
		return record{}, false, err
	}
	f := in.fields()
	if err := f.check(); err != nil {
		return record{}, false, err
	}
	if err := h.m.nameFree(ctx, env, in.Name); err != nil {
		return record{}, false, err
	}
	git, err := h.m.d.gitInstalled()
	if err != nil {
		return record{}, false, fmt.Errorf("stacks: look for %s: %w", platform.GitPath, err)
	}
	return record{Name: in.Name, fields: f}, !git, nil
}

// nameFree refuses a name another Compose project has: a stack's first
// deploy runs up --remove-orphans, which would remove that project's
// containers and reuse its volumes.
func (m module) nameFree(ctx context.Context, env core.Env, name string) error {
	taken := func(what string) error {
		return refuse(errcode.StacksNameTaken, "the name %s is taken: %s. A stack's first deploy would remove that project's "+
			"containers and reuse its volumes; choose another name", name, what)
	}
	q := env.DB.Read()
	var n int
	if err := q.QueryRowContext(ctx, "SELECT count(*) FROM stacks_stacks WHERE name = ?", name).Scan(&n); err != nil {
		return fmt.Errorf("stacks: look for stack %s: %w", name, err)
	}
	if n > 0 {
		return taken("stack " + name + " exists")
	}
	// The tree outlives an uninstall, so a directory of this name may hold
	// an earlier stack's data and .env. Create would write over its .env,
	// and what it removes when it fails would take the data along. Lstat
	// reads the entry itself, a link included, and makes nothing.
	dir := filepath.Join(m.d.treeDir, name)
	switch _, err := os.Lstat(dir); {
	case err == nil:
		return refuse(errcode.StacksNameTaken, "the name %s is taken: %s exists, left by an earlier stack or put there by hand, "+
			"and a new stack would take over what it holds. Move or remove it, or choose another name", name, dir)
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("stacks: look for %s: %w", dir, err)
	}
	// docker_projects is the docker module's table of the Compose projects
	// it ran. An agent runs every module's migrations, so it is there.
	if err := q.QueryRowContext(ctx, "SELECT count(*) FROM docker_projects WHERE name = ?", name).Scan(&n); err != nil {
		return fmt.Errorf("stacks: look for a recorded Compose project %s: %w", name, err)
	}
	if n > 0 {
		return taken("a Compose project of that name is recorded on this host")
	}
	label := dockerapi.Filters{"label": {projectLabel + "=" + name}}
	containers, err := m.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true, Filters: label})
	if err != nil {
		return fmt.Errorf("stacks: list the containers of project %s: %w", name, err)
	}
	volumes, err := m.d.docker.ListVolumes(ctx, label)
	if err != nil {
		return fmt.Errorf("stacks: list the volumes of project %s: %w", name, err)
	}
	networks, err := m.d.docker.ListNetworks(ctx, label)
	if err != nil {
		return fmt.Errorf("stacks: list the networks of project %s: %w", name, err)
	}
	for _, c := range []struct {
		n    int
		kind string
	}{{len(containers), "container"}, {len(volumes), "volume"}, {len(networks), "network"}} {
		if c.n > 0 {
			return taken(fmt.Sprintf("%d %s on this host carries that Compose project's label", c.n, plural(c.n, c.kind)))
		}
	}
	return nil
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}

func (h create) Plan(ctx context.Context, env core.Env, in CreateInput) (core.PlanOutcome, error) {
	r, gitMissing, err := h.check(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	dir := h.m.d.treeDir + "/" + r.Name
	from := "stack " + r.Name + " from " + r.URL + ", branch " + r.Branch + ", " + strings.Join(r.ComposeFiles, ", ")
	if r.Subdirectory != "" {
		from += " in " + r.Subdirectory
	}
	diff := []core.DiffLine{
		{Op: "+", Text: from},
		{Op: "+", Text: dir + "/" + repoDir + " for the checkout; nothing is cloned yet"},
		{Op: "+", Text: dir + "/" + dataDir + " for the stack's data"},
		{Op: "+", Text: dir + "/" + envFileName + ", which sets " + dataEnv},
	}
	if r.Auth == AuthKey {
		diff = append(diff, core.DiffLine{Op: "+", Text: "a new ed25519 deploy key; add its public half, shown when the change " +
			"completes, to the repository's deploy keys"})
	}
	if r.trustsOnFirstUse() {
		diff = append(diff, core.DiffLine{Op: " ", Text: hostKeyFirstUse + ": the first fetch accepts the key the server shows"})
	}
	if gitMissing {
		diff = append(diff, core.DiffLine{Op: "+", Text: "Installs git with apt-get: this host has no " + platform.GitPath})
	}
	diff = append(diff, core.DiffLine{Op: " ", Text: "an undo removes the stack while it was never deployed and its data directory is empty"})
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%t", doc(&r).State, gitMissing))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:])}, nil
}

func (h create) Apply(ctx context.Context, env core.Env, in CreateInput) (CreateOutput, error) {
	r, gitMissing, err := h.check(ctx, env, in)
	if err != nil {
		return CreateOutput{}, err
	}
	if gitMissing {
		if err := h.m.installGit(ctx, env); err != nil {
			return CreateOutput{}, err
		}
	}
	r.CreatedAt = env.Clock.Now().UTC().Format(timeFormat)
	var keyCT []byte
	public := ""
	if r.Auth == AuthKey {
		var private string
		if private, public, err = h.m.d.keyPair("darkpanel-stack-" + r.Name); err != nil {
			return CreateOutput{}, core.Definite(err)
		}
		if keyCT, err = env.Sealer.Seal(keyAD(r.Name), []byte(private)); err != nil {
			return CreateOutput{}, core.Definite(fmt.Errorf("stacks: seal the deploy key of %s: %w", r.Name, err))
		}
	}
	files, _ := json.Marshal(r.ComposeFiles)
	profiles, _ := json.Marshal(r.Profiles)
	after := doc(&r)
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource(r.Name), Local: true, InverseLocal: true, Before: doc(nil), After: &after,
	}, nil)
	if err != nil {
		return CreateOutput{}, err
	}
	// The record goes first: from here on a stack with this name exists, so
	// a create that is cut off can be undone by name.
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO stacks_stacks (name, url, branch, subdirectory, files_json, profiles_json, auth,
			known_hosts, poll_minutes, health_minutes, auto_deploy, key_ct, key_public, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, r.Name, r.URL, r.Branch, r.Subdirectory, string(files), string(profiles),
			r.Auth, r.KnownHosts, r.PollMinutes, r.HealthWaitMinutes, r.AutoDeploy, keyCT, public, r.CreatedAt)
		return err
	}); err != nil {
		return CreateOutput{}, fmt.Errorf("stacks: record stack %s: %w", r.Name, err)
	}
	if err := h.m.layout(env, r.Name); err != nil {
		if ctx.Err() == nil {
			if ferr := h.m.forget(ctx, env, r.Name); ferr != nil {
				return CreateOutput{}, fmt.Errorf("%w; and what it left of stack %s could not be removed: %w", err, r.Name, ferr)
			}
		}
		return CreateOutput{}, err
	}
	if err := env.Effects.Made(ctx, seq, resource(r.Name), after); err != nil {
		return CreateOutput{}, err
	}
	return CreateOutput{PublicKey: public}, nil
}

// installGit installs the distribution's git package, waiting for apt's
// lock first as the system module's installs do.
func (m module) installGit(ctx context.Context, env core.Env) error {
	failed := func(why string) error {
		return core.Definite(errcode.New(errcode.Unavailable, "git could not be installed, so no stack was created: "+why))
	}
	for _, args := range [][]string{platform.SystemAptCheckWait(), platform.SystemAptRun("install", platform.GitPackages)} {
		res, err := env.Exec.Run(ctx, core.Cmd{Path: aptGet, Args: args})
		if err != nil {
			return failed("apt-get did not run: " + err.Error())
		}
		if res.ExitCode != 0 {
			return failed(fmt.Sprintf("apt-get exited %d: %s", res.ExitCode, lastLine(slices.Concat(res.Stdout, res.Stderr))))
		}
	}
	switch ok, err := m.d.gitInstalled(); {
	case err != nil:
		return failed("look for " + platform.GitPath + ": " + err.Error())
	case !ok:
		return failed("apt-get installed the package git and " + platform.GitPath + " is still missing")
	}
	return nil
}

// lastLine is the last line of out that is not blank, cut to maxErrorLine.
func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	line := strings.TrimSpace(lines[len(lines)-1])
	if len(line) > maxErrorLine {
		line = strings.ToValidUTF8(line[:maxErrorLine], "")
	}
	return line
}

// layout creates a stack's directories and its .env file, which holds the
// stack's data directory alone until stacks.stack.set-secrets adds values.
func (m module) layout(env core.Env, name string) error {
	tree, err := env.Files.Tree(m.d.treeDir)
	if err != nil {
		return fmt.Errorf("stacks: open %s: %w", m.d.treeDir, err)
	}
	for _, dir := range []string{repoDir, dataDir} {
		if err := tree.MkdirAll(name+"/"+dir, 0o755); err != nil {
			return fmt.Errorf("stacks: create %s of %s: %w", dir, name, err)
		}
	}
	return m.writeEnv(tree, name, nil)
}

// writeEnv writes stack name's .env file from its env values; EncodeEnv
// is the only encoder of that file.
func (m module) writeEnv(tree core.TreeFiles, name string, values map[string]string) error {
	file, err := m.envFile(name, values)
	if err != nil {
		return err
	}
	if err := tree.WriteFile(name+"/"+envFileName, file, 0o600); err != nil {
		return fmt.Errorf("stacks: write %s of %s: %w", envFileName, name, err)
	}
	return nil
}

// forget removes stack name's directory and its rows.
func (m module) forget(ctx context.Context, env core.Env, name string) error {
	tree, err := env.Files.Tree(m.d.treeDir)
	if err != nil {
		return fmt.Errorf("stacks: open %s: %w", m.d.treeDir, err)
	}
	if err := tree.RemoveAll(name); err != nil {
		return fmt.Errorf("stacks: remove the directory of %s: %w", name, err)
	}
	return unrecord(ctx, env, name)
}

// unrecord deletes stack name's rows, the sealed deploy key, credentials
// and env values included.
func unrecord(ctx context.Context, env core.Env, name string) error {
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		for _, stmt := range []string{
			"DELETE FROM stacks_auto WHERE stack = ?", "DELETE FROM stacks_deploys WHERE stack = ?",
			"DELETE FROM stacks_fetch WHERE stack = ?", "DELETE FROM stacks_stacks WHERE name = ?",
		} {
			if _, err := tx.ExecContext(ctx, stmt, name); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("stacks: delete the record of %s: %w", name, err)
	}
	return nil
}

func (h create) Verify(ctx context.Context, env core.Env, in CreateInput, _ CreateOutput) error {
	r, err := loadRow(ctx, env.DB.Read(), in.Name)
	if err != nil {
		return err
	}
	if r == nil {
		return fmt.Errorf("stacks: stack %s is not recorded", in.Name)
	}
	tree, err := env.Files.Tree(h.m.d.treeDir)
	if err != nil {
		return fmt.Errorf("stacks: open %s: %w", h.m.d.treeDir, err)
	}
	for _, dir := range []string{repoDir, dataDir} {
		switch info, err := tree.Stat(in.Name + "/" + dir); {
		case err != nil:
			return fmt.Errorf("stacks: %s of %s: %w", dir, in.Name, err)
		case !info.IsDir():
			return fmt.Errorf("stacks: %s of %s is not a directory", dir, in.Name)
		}
	}
	switch info, err := tree.Stat(in.Name + "/" + envFileName); {
	case err != nil:
		return fmt.Errorf("stacks: %s of %s: %w", envFileName, in.Name, err)
	case info.Mode().Perm() != 0o600:
		return fmt.Errorf("stacks: %s of %s has mode %o, want 600", envFileName, in.Name, info.Mode().Perm())
	}
	return nil
}

// stackUndo is the Observe and Inverse of the stack actions: a stack's
// effect is its record, which the undo of an edit puts back and the undo of
// a create removes with the stack's directory.
type stackUndo struct{ m module }

func (u stackUndo) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	r, err := loadRow(ctx, env.DB.Read(), strings.TrimPrefix(e.Resource, effectPrefix))
	if err != nil {
		return core.Observation{}, err
	}
	var now *record
	if r != nil {
		now = &r.record
	}
	return core.Observation{Current: doc(now), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

func (u stackUndo) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	name := strings.TrimPrefix(e.Resource, effectPrefix)
	want, err := docRecord(e.Before)
	if err != nil {
		return core.InverseResult{}, core.Definite(fmt.Errorf("stacks: read the effect's prior state: %w", err))
	}
	if want == nil {
		// The check ran before the claim; under the stack's locks it holds.
		if err := u.m.undoRefusal(ctx, env, name); err != nil {
			return core.InverseResult{}, core.Definite(err)
		}
		return core.InverseResult{}, u.m.forget(ctx, env, name)
	}
	now, err := loadRow(ctx, env.DB.Read(), name)
	if err != nil {
		return core.InverseResult{}, err
	}
	if now == nil {
		return core.InverseResult{}, refuse(errcode.NotFound, "stack %s does not exist", name)
	}
	return core.InverseResult{}, u.m.setFields(ctx, env, *now, want.fields)
}

// UndoCheck refuses the undo of a create before the engine claims it, so a
// refused undo leaves the change, and the stack's lock keys, as they were.
func (h create) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	for _, e := range effects {
		if name, ok := strings.CutPrefix(e.Resource, effectPrefix); ok {
			if err := h.m.undoRefusal(ctx, env, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// undoRefusal refuses the undo of stack name's create once the stack holds
// something the undo would destroy: it was deployed, or its data directory
// has an entry. It only reads. No stack answers nil.
func (m module) undoRefusal(ctx context.Context, env core.Env, name string) error {
	now, err := loadRow(ctx, env.DB.Read(), name)
	if err != nil || now == nil {
		return err
	}
	var n int
	if err := env.DB.Read().QueryRowContext(ctx, "SELECT count(*) FROM stacks_deploys WHERE stack = ?", name).Scan(&n); err != nil {
		return fmt.Errorf("stacks: read the deploys of %s: %w", name, err)
	}
	if n > 0 {
		return refuse(errcode.StacksUndoRefused, "stack %s was deployed; delete it instead", name)
	}
	tree, err := env.Files.Tree(m.d.treeDir)
	if err != nil {
		return fmt.Errorf("stacks: open %s: %w", m.d.treeDir, err)
	}
	switch entries, err := tree.ReadDir(name + "/" + dataDir); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return fmt.Errorf("stacks: read the data directory of %s: %w", name, err)
	case len(entries) > 0:
		return refuse(errcode.StacksUndoRefused, "stack %s has files in its data directory; delete it instead", name)
	}
	return nil
}

// cleared is what moving stack now to next takes away. Trust and the HTTPS
// credentials were given for the repository at now.URL, and a trusted
// stack's branch, subdirectory and Compose files are what runs without the
// policy, so a move that changes them, an undo included, never keeps them.
func cleared(now row, next fields) (trust, credentials bool) {
	credentials = next.URL != now.URL
	trust = credentials || next.Branch != now.Branch || next.Subdirectory != now.Subdirectory ||
		!slices.Equal(next.ComposeFiles, now.ComposeFiles)
	return trust, credentials
}

// setFields writes next as stack now's fields and clears what cleared says.
func (m module) setFields(ctx context.Context, env core.Env, now row, next fields) error {
	trust, credentials := cleared(now, next)
	files, _ := json.Marshal(next.ComposeFiles)
	profiles, _ := json.Marshal(next.Profiles)
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE stacks_stacks SET url = ?, branch = ?, subdirectory = ?, files_json = ?, profiles_json = ?,
			auth = ?, known_hosts = ?, poll_minutes = ?, health_minutes = ?, auto_deploy = ?,
			trusted = CASE WHEN ? THEN 0 ELSE trusted END, https_ct = CASE WHEN ? THEN NULL ELSE https_ct END WHERE name = ?`,
			next.URL, next.Branch, next.Subdirectory, string(files), string(profiles), next.Auth, next.KnownHosts, next.PollMinutes,
			next.HealthWaitMinutes, next.AutoDeploy, trust, credentials, now.Name)
		return err
	}); err != nil {
		return fmt.Errorf("stacks: write stack %s: %w", now.Name, err)
	}
	return nil
}

type edit struct {
	m module
	stackUndo
}

// next is the stack in names as it is and the fields the edit gives it.
func (h edit) next(ctx context.Context, env core.Env, in EditInput) (row, fields, error) {
	if err := h.m.available(ctx, env); err != nil {
		return row{}, fields{}, err
	}
	if err := checkName(in.Name); err != nil {
		return row{}, fields{}, err
	}
	now, err := loadRow(ctx, env.DB.Read(), in.Name)
	if err != nil {
		return row{}, fields{}, err
	}
	if now == nil {
		return row{}, fields{}, refuse(errcode.NotFound, "stack %s does not exist", in.Name)
	}
	f := now.fields
	f.ComposeFiles, f.Profiles = slices.Clone(f.ComposeFiles), slices.Clone(f.Profiles)
	set(&f.URL, in.URL)
	set(&f.Branch, in.Branch)
	set(&f.Subdirectory, in.Subdirectory)
	set(&f.Auth, in.Auth)
	set(&f.KnownHosts, in.KnownHosts)
	set(&f.PollMinutes, in.PollMinutes)
	set(&f.HealthWaitMinutes, in.HealthWaitMinutes)
	set(&f.AutoDeploy, in.AutoDeploy)
	if in.ComposeFiles != nil {
		f.ComposeFiles = slices.Clone(*in.ComposeFiles)
	}
	if in.Profiles != nil {
		f.Profiles = append([]string{}, *in.Profiles...)
	}
	if err := f.check(); err != nil {
		return row{}, fields{}, err
	}
	switch {
	case string(doc(&record{Name: now.Name, fields: f, CreatedAt: now.CreatedAt}).State) == string(doc(&now.record).State):
		return row{}, fields{}, invalid("", "the input changes nothing of stack "+in.Name)
	case f.Auth == AuthKey && now.PublicKey == "":
		return row{}, fields{}, invalid("/auth", "stack "+in.Name+" has no deploy key; stacks.stack.rotate-key makes one")
	}
	return *now, f, nil
}

func set[T any](dst *T, src *T) {
	if src != nil {
		*dst = *src
	}
}

// clearedNames lists what an edit of now to next takes away that now has.
func clearedNames(now row, next fields) []string {
	trust, credentials := cleared(now, next)
	out := []string{}
	if trust && now.Trusted {
		out = append(out, "trust")
	}
	if credentials && now.HasCredentials {
		out = append(out, "credentials")
	}
	return out
}

func (h edit) Plan(ctx context.Context, env core.Env, in EditInput) (core.PlanOutcome, error) {
	now, next, err := h.next(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	var diff []core.DiffLine
	line := func(label, from, to string) {
		if from != to {
			diff = append(diff, core.DiffLine{Op: "-", Text: label + ": " + from}, core.DiffLine{Op: "+", Text: label + ": " + to})
		}
	}
	hostKey := func(f fields) string {
		switch {
		case f.KnownHosts != "":
			return "pinned to " + f.KnownHosts
		case f.trustsOnFirstUse():
			return hostKeyFirstUse
		}
		return "none"
	}
	line("repository", now.URL, next.URL)
	line("branch", now.Branch, next.Branch)
	line("subdirectory", orRoot(now.Subdirectory), orRoot(next.Subdirectory))
	line("Compose files", strings.Join(now.ComposeFiles, ", "), strings.Join(next.ComposeFiles, ", "))
	line("profiles", orNone(strings.Join(now.Profiles, ", ")), orNone(strings.Join(next.Profiles, ", ")))
	line("auth", now.Auth, next.Auth)
	line("host key", hostKey(now.fields), hostKey(next))
	line("poll interval", fmt.Sprintf("%d min", now.PollMinutes), fmt.Sprintf("%d min", next.PollMinutes))
	line("health wait", fmt.Sprintf("%d min", now.HealthWaitMinutes), fmt.Sprintf("%d min", next.HealthWaitMinutes))
	line("auto-deploy", onOff(now.AutoDeploy), onOff(next.AutoDeploy))
	names := clearedNames(now, next)
	if slices.Contains(names, "trust") {
		diff = append(diff, core.DiffLine{Op: "-", Text: "Clears the stack's trust (\"Trusted with root\"): what it would run changed, " +
			"so the untrusted stack policy applies again"})
	}
	if slices.Contains(names, "credentials") {
		diff = append(diff, core.DiffLine{Op: "-", Text: "Clears the stored HTTPS user and token: they were given for " + now.URL})
	}
	undo := "an undo puts the previous settings back"
	if len(names) > 0 {
		undo += ", but not what this change clears"
	}
	diff = append(diff, core.DiffLine{Op: " ", Text: undo})
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%t\x00%t", doc(&now.record).State, doc(&record{fields: next}).State,
		now.Trusted, now.HasCredentials))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:])}, nil
}

func orRoot(s string) string {
	if s == "" {
		return "the repository's root"
	}
	return s
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func (h edit) Apply(ctx context.Context, env core.Env, in EditInput) (EditOutput, error) {
	now, next, err := h.next(ctx, env, in)
	if err != nil {
		return EditOutput{}, err
	}
	after := doc(&record{Name: now.Name, fields: next, CreatedAt: now.CreatedAt})
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource(now.Name), Local: true, InverseLocal: true, Before: doc(&now.record), After: &after,
	}, nil)
	if err != nil {
		return EditOutput{}, err
	}
	if err := h.m.setFields(ctx, env, now, next); err != nil {
		return EditOutput{}, err
	}
	return EditOutput{Cleared: clearedNames(now, next)}, env.Effects.Made(ctx, seq, resource(now.Name), after)
}

func (h edit) Verify(ctx context.Context, env core.Env, in EditInput, _ EditOutput) error {
	r, err := loadRow(ctx, env.DB.Read(), in.Name)
	if err != nil {
		return err
	}
	if r == nil {
		return fmt.Errorf("stacks: stack %s is not recorded", in.Name)
	}
	want := r.fields
	set(&want.URL, in.URL)
	set(&want.Branch, in.Branch)
	set(&want.Subdirectory, in.Subdirectory)
	set(&want.Auth, in.Auth)
	set(&want.KnownHosts, in.KnownHosts)
	set(&want.PollMinutes, in.PollMinutes)
	set(&want.HealthWaitMinutes, in.HealthWaitMinutes)
	set(&want.AutoDeploy, in.AutoDeploy)
	if in.ComposeFiles != nil {
		want.ComposeFiles = *in.ComposeFiles
	}
	if in.Profiles != nil {
		want.Profiles = append([]string{}, *in.Profiles...)
	}
	if string(doc(&record{fields: want}).State) != string(doc(&record{fields: r.fields}).State) {
		return fmt.Errorf("stacks: stack %s differs from the change", in.Name)
	}
	return nil
}

type list struct{}

func (list) Read(ctx context.Context, env core.Env, _ NoInput) (StackList, error) {
	rows, err := env.DB.Read().QueryContext(ctx, "SELECT "+rowColumns+" FROM stacks_stacks ORDER BY name")
	if err != nil {
		return StackList{}, fmt.Errorf("stacks: list the stacks: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := StackList{Stacks: []StackRow{}}
	for rows.Next() {
		r, err := scanRow(rows.Scan)
		if err != nil {
			return StackList{}, fmt.Errorf("stacks: read a stack: %w", err)
		}
		s := StackRow{
			Name: r.Name, URL: r.URL, Branch: r.Branch, Subdirectory: r.Subdirectory, ComposeFiles: r.ComposeFiles, Profiles: r.Profiles,
			Auth: r.Auth, PollMinutes: r.PollMinutes, HealthWaitMinutes: r.HealthWaitMinutes, AutoDeploy: r.AutoDeploy,
			Trusted: r.Trusted, PublicKey: r.PublicKey, CreatedAt: r.CreatedAt,
		}
		switch {
		case r.KnownHosts != "":
			s.HostKey = hostKeyPinned
		case r.trustsOnFirstUse():
			s.HostKey = hostKeyFirstUse
		}
		out.Stacks = append(out.Stacks, s)
	}
	if err := rows.Err(); err != nil {
		return StackList{}, fmt.Errorf("stacks: list the stacks: %w", err)
	}
	return out, nil
}
