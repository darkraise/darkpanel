package stacks

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/docker/engine"
	"github.com/darkraise/darkpanel/internal/modules/docker/update"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	secretsEffectPrefix = ID + ".secrets:"
	keyEffectPrefix     = ID + ".key:"

	secretsTimeout = 30 * time.Second
	deleteTimeout  = 10 * time.Minute
	// stopTimeout is how long a container the Docker API stops may take
	// before the daemon kills it; it is Compose's own default.
	stopTimeout = 10 * time.Second

	maxHTTPSUserBytes  = 255
	maxHTTPSTokenBytes = 4096

	backupTimeFormat = "2006-01-02 15:04 UTC"
)

func envAD(name string) string   { return "stacks_stacks.env_ct." + name }
func httpsAD(name string) string { return "stacks_stacks.https_ct." + name }

// httpsCredentials are what an HTTPS repository is read with.
type httpsCredentials struct {
	User  string `json:"user"`
	Token string `json:"token"`
}

// secrets are a stack's env values and HTTPS credentials in the clear. It
// is what the sealed columns hold, and what a secrets effect keeps sealed for
// its undo.
type secrets struct {
	Env   map[string]string `json:"env"`
	HTTPS *httpsCredentials `json:"https"`
}

// stored is a stack's secrets with what tells one state of them from the
// next.
type stored struct {
	secrets
	url, tag string
}

// secretsDoc is the state of a secrets effect: which values a stack holds,
// never one of them. The repository is part of it because the credentials
// were given for that repository: once an edit moved the stack to another,
// the state no longer matches, so an undo cannot hand them to the new one.
type secretsDoc struct {
	Repository  string   `json:"repository"`
	EnvNames    []string `json:"envNames"`
	Credentials bool     `json:"credentials"`
	Tag         string   `json:"tag"`
}

func envNames(values map[string]string) []string {
	return append([]string{}, slices.Sorted(maps.Keys(values))...)
}

func (s *stored) doc() core.StateDoc {
	if s == nil {
		return core.StateDoc{State: json.RawMessage("null")}
	}
	b, _ := json.Marshal(secretsDoc{Repository: s.url, EnvNames: envNames(s.Env), Credentials: s.HTTPS != nil, Tag: s.tag})
	return core.StateDoc{State: b}
}

// loadSecrets opens stack name's secrets, nil when there is no such stack.
func loadSecrets(ctx context.Context, q querier, sealer core.Sealer, name string) (*stored, error) {
	s := stored{secrets: secrets{Env: map[string]string{}}}
	var envCT, httpsCT []byte
	err := q.QueryRowContext(ctx, "SELECT url, env_ct, https_ct, secrets_tag FROM stacks_stacks WHERE name = ?", name).
		Scan(&s.url, &envCT, &httpsCT, &s.tag)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("stacks: read the secrets of %s: %w", name, err)
	}
	if envCT != nil {
		plain, err := sealer.Open(envAD(name), envCT)
		if err == nil {
			err = json.Unmarshal(plain, &s.Env)
		}
		if err != nil {
			return nil, fmt.Errorf("stacks: open the env values of %s: %w", name, err)
		}
	}
	if httpsCT != nil {
		plain, err := sealer.Open(httpsAD(name), httpsCT)
		if err == nil {
			s.HTTPS = &httpsCredentials{}
			err = json.Unmarshal(plain, s.HTTPS)
		}
		if err != nil {
			return nil, fmt.Errorf("stacks: open the HTTPS credentials of %s: %w", name, err)
		}
	}
	return &s, nil
}

// storedEnv is stack name's env values.
func storedEnv(ctx context.Context, env core.Env, name string) (map[string]string, error) {
	s, err := loadSecrets(ctx, env.DB.Read(), env.Sealer, name)
	if err != nil || s == nil {
		return nil, err
	}
	return s.Env, nil
}

// storeSecrets seals s as stack name's secrets under tag and writes the
// stack's .env file. The file is written inside the transaction, so a
// write that fails leaves the record as it was.
func (m module) storeSecrets(ctx context.Context, env core.Env, name string, s secrets, tag string) error {
	var envCT, httpsCT []byte
	if len(s.Env) > 0 {
		plain, _ := json.Marshal(s.Env)
		var err error
		if envCT, err = env.Sealer.Seal(envAD(name), plain); err != nil {
			return core.Definite(fmt.Errorf("stacks: seal the env values of %s: %w", name, err))
		}
	}
	if s.HTTPS != nil {
		plain, _ := json.Marshal(s.HTTPS)
		var err error
		if httpsCT, err = env.Sealer.Seal(httpsAD(name), plain); err != nil {
			return core.Definite(fmt.Errorf("stacks: seal the HTTPS credentials of %s: %w", name, err))
		}
	}
	tree, err := env.Files.Tree(m.d.treeDir)
	if err != nil {
		return core.Definite(fmt.Errorf("stacks: open %s: %w", m.d.treeDir, err))
	}
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE stacks_stacks SET env_ct = ?, https_ct = ?, secrets_tag = ? WHERE name = ?",
			envCT, httpsCT, tag, name); err != nil {
			return err
		}
		return m.writeEnv(tree, name, s.Env)
	}); err != nil {
		return fmt.Errorf("stacks: write the secrets of %s: %w", name, err)
	}
	return nil
}

func newTag() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("stacks: secrets tag: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// SecretsInput is the input of stacks.stack.set-secrets, the one action a
// stack's secrets travel through. What it does not name is kept.
type SecretsInput struct {
	Name       string            `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,39}$" jsonschema_description:"The stack."`
	Env        map[string]string `json:"env,omitempty" secret:"true" jsonschema_description:"Env values to set, by name: letters, digits and underscores, not starting with DARKPANEL_. The stack's other values are kept. A value holds no single quote, newline or NUL byte and ends in no backslash."`
	RemoveEnv  []string          `json:"removeEnv,omitempty" jsonschema:"maxItems=200" jsonschema_description:"Names of env values to remove."`
	HTTPSUser  string            `json:"httpsUser,omitempty" secret:"true" jsonschema_description:"The user an HTTPS repository is read as; given with httpsToken."`
	HTTPSToken string            `json:"httpsToken,omitempty" secret:"true" jsonschema_description:"The token an HTTPS repository is read with; given with httpsUser."`
	ClearHTTPS bool              `json:"clearHttps,omitempty" jsonschema_description:"Remove the stored HTTPS user and token."`
}

// SecretsOutput is the output of stacks.stack.set-secrets: what the stack
// holds now, by name.
type SecretsOutput struct {
	EnvNames    []string `json:"envNames" jsonschema_description:"The names of the stack's env values."`
	Credentials bool     `json:"credentials" jsonschema_description:"Whether the stack holds an HTTPS user and token."`
}

// KeyInput is the input of stacks.stack.rotate-key.
type KeyInput struct {
	Name string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,39}$" jsonschema_description:"The stack."`
}

// KeyRotated is the output of stacks.stack.rotate-key.
type KeyRotated struct {
	PublicKey string `json:"publicKey" jsonschema_description:"The new deploy key's public half, to add to the repository's deploy keys."`
}

// DeleteInput is the input of stacks.stack.delete.
type DeleteInput struct {
	Name             string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,39}$" jsonschema_description:"The stack to delete."`
	RemoveContainers *bool  `json:"removeContainers,omitempty" jsonschema_description:"Stop and remove the stack's containers and networks; true when omitted."`
	DeleteVolumes    bool   `json:"deleteVolumes,omitempty" jsonschema_description:"Delete the volumes of the stack's Compose project."`
	DeleteData       bool   `json:"deleteData,omitempty" jsonschema_description:"Delete the stack's data: its data directory, and what else is in the stack's directory, such as what its containers wrote in the checkout."`
}

func (in DeleteInput) removeContainers() bool {
	return in.RemoveContainers == nil || *in.RemoveContainers
}

// Deleted is the output of stacks.stack.delete.
type Deleted struct {
	Name              string   `json:"name"`
	ContainersRemoved int      `json:"containersRemoved"`
	VolumesDeleted    []string `json:"volumesDeleted"`
	KeptVolumes       []string `json:"keptVolumes" jsonschema_description:"The volumes of the stack's Compose project that are still on the host."`
	KeptPaths         []string `json:"keptPaths" jsonschema_description:"What is still in the stack's directory on the host: its data directory, its checkout when a container or somebody on the host wrote in it, and what Darkpanel did not put there."`
}

func (m module) secretActions() []core.ActionDef {
	spec := func(verb, summary string, class core.Class, stepUp bool, timeout time.Duration) core.ActionSpec {
		return core.ActionSpec{
			Name: ID + ".stack." + verb, Version: 1, Class: class, Side: core.SideAgent, Summary: summary, StepUp: stepUp,
			LockKeysFor: stackLockKeys, LockKeyPrefixes: []string{composeKeyPrefix, stackKeyPrefix},
			MinScope: core.ScopeAdmin, ApplyTimeout: timeout, LongRunning: timeout > 45*time.Second,
		}
	}
	return []core.ActionDef{
		core.DefineMutating[SecretsInput, SecretsOutput](spec("set-secrets", "Set or remove a stack's env values and its HTTPS user and "+
			"token. They are stored sealed and written to the stack's .env file; no read returns them.",
			core.ClassCompensable, true, secretsTimeout), secretsSet{m: m}),
		core.DefineMutating[KeyInput, KeyRotated](spec("rotate-key", "Replace a stack's deploy key with a new one, or make its first; "+
			"the public half goes to the repository's deploy keys.", core.ClassCompensable, true, secretsTimeout), keyRotate{m: m}),
		core.DefineMutating[DeleteInput, Deleted](spec("delete", "Delete a stack: its containers, checkout, .env file, deploy key and "+
			"record. Volumes and what its containers wrote in its directory are kept unless chosen.", core.ClassIrreversible, false, deleteTimeout), remove{m: m}),
	}
}

// recorded is stack name's row, refused when there is none or the module is
// not available.
func (m module) recorded(ctx context.Context, env core.Env, name string) (row, error) {
	if err := m.available(ctx, env); err != nil {
		return row{}, err
	}
	if err := checkName(name); err != nil {
		return row{}, err
	}
	r, err := loadRow(ctx, env.DB.Read(), name)
	if err != nil {
		return row{}, err
	}
	if r == nil {
		return row{}, refuse(errcode.NotFound, "stack %s does not exist", name)
	}
	return *r, nil
}

type secretsSet struct{ m module }

func checkHTTPS(in SecretsInput) error {
	bad := func(s string, limit int) bool {
		return len(s) > limit || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
	}
	switch {
	case in.ClearHTTPS:
		return invalid("/clearHttps", "give a new HTTPS user and token, or clear the stored ones, not both")
	case in.HTTPSUser == "":
		return invalid("/httpsUser", "an HTTPS token is given with its user")
	case in.HTTPSToken == "":
		return invalid("/httpsToken", "an HTTPS user is given with its token")
	case bad(in.HTTPSUser, maxHTTPSUserBytes) || strings.Contains(in.HTTPSUser, ":"):
		return invalid("/httpsUser", "an HTTPS user is at most "+strconv.Itoa(maxHTTPSUserBytes)+" bytes and holds no colon and no control character")
	case bad(in.HTTPSToken, maxHTTPSTokenBytes):
		return invalid("/httpsToken", "an HTTPS token is at most "+strconv.Itoa(maxHTTPSTokenBytes)+" bytes and holds no control character")
	}
	return nil
}

// next is the stack's secrets as they are and as in leaves them.
func (h secretsSet) next(ctx context.Context, env core.Env, in SecretsInput) (*stored, secrets, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return nil, secrets{}, err
	}
	now, err := loadSecrets(ctx, env.DB.Read(), env.Sealer, in.Name)
	if err != nil {
		return nil, secrets{}, err
	}
	if now == nil {
		return nil, secrets{}, refuse(errcode.NotFound, "stack %s does not exist", in.Name)
	}
	credentials := in.HTTPSUser != "" || in.HTTPSToken != ""
	if len(in.Env) == 0 && len(in.RemoveEnv) == 0 && !credentials && !in.ClearHTTPS {
		return nil, secrets{}, invalid("", "the input changes nothing of stack "+in.Name)
	}
	next := secrets{Env: maps.Clone(now.Env), HTTPS: now.HTTPS}
	for i, name := range in.RemoveEnv {
		at := "/removeEnv/" + strconv.Itoa(i)
		_, set := in.Env[name]
		_, has := next.Env[name]
		switch {
		case set:
			return nil, secrets{}, invalid(at, "an env value is set or removed, not both")
		case !has:
			return nil, secrets{}, invalid(at, "stack "+in.Name+" has no such env value, or the input removes it twice")
		}
		delete(next.Env, name)
	}
	maps.Copy(next.Env, in.Env)
	if err := checkEnv(next.Env); err != nil {
		return nil, secrets{}, err
	}
	switch {
	case credentials:
		if err := checkHTTPS(in); err != nil {
			return nil, secrets{}, err
		}
		if r.Auth != AuthToken {
			return nil, secrets{}, invalid("/httpsUser", "stack "+in.Name+" reads its repository with auth "+r.Auth+
				"; set auth to token with stacks.stack.edit first")
		}
		next.HTTPS = &httpsCredentials{User: in.HTTPSUser, Token: in.HTTPSToken}
	case in.ClearHTTPS && now.HTTPS == nil:
		return nil, secrets{}, invalid("/clearHttps", "stack "+in.Name+" holds no HTTPS user and token")
	case in.ClearHTTPS:
		next.HTTPS = nil
	}
	return now, next, nil
}

// Plan names the keys the change sets and removes. It never compares a
// value with the stored one: a plan that told "unchanged" from "changed"
// would let its reader test guesses of a value.
func (h secretsSet) Plan(ctx context.Context, env core.Env, in SecretsInput) (core.PlanOutcome, error) {
	now, _, err := h.next(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	var diff []core.DiffLine
	sets := envNames(in.Env)
	for _, name := range sets {
		diff = append(diff, core.DiffLine{Op: "+", Text: "sets the env value " + name})
	}
	for _, name := range in.RemoveEnv {
		diff = append(diff, core.DiffLine{Op: "-", Text: "removes the env value " + name})
	}
	switch {
	case in.ClearHTTPS:
		diff = append(diff, core.DiffLine{Op: "-", Text: "removes the stored HTTPS user and token"})
	case in.HTTPSUser != "":
		diff = append(diff, core.DiffLine{Op: "+", Text: "sets the HTTPS user and token " + now.url + " is read with"})
	}
	if len(sets)+len(in.RemoveEnv) > 0 {
		diff = append(diff, core.DiffLine{Op: " ", Text: "writes " + h.m.d.treeDir + "/" + in.Name + "/" + envFileName +
			"; the stack's containers see the values at the next deploy or update"})
	}
	diff = append(diff, core.DiffLine{Op: " ", Text: "an undo puts the previous values back"})
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%q\x00%q\x00%t\x00%t", now.doc().State, sets, in.RemoveEnv, in.HTTPSUser != "", in.ClearHTTPS))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:])}, nil
}

func (h secretsSet) Apply(ctx context.Context, env core.Env, in SecretsInput) (SecretsOutput, error) {
	now, next, err := h.next(ctx, env, in)
	if err != nil {
		return SecretsOutput{}, err
	}
	tag, err := newTag()
	if err != nil {
		return SecretsOutput{}, core.Definite(err)
	}
	// The previous values are the effect's secret, which the engine seals:
	// the journal itself holds names only.
	prev, _ := json.Marshal(now.secrets)
	after := (&stored{secrets: next, url: now.url, tag: tag}).doc()
	resource := secretsEffectPrefix + in.Name
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true, Before: now.doc(), After: &after,
	}, prev)
	if err != nil {
		return SecretsOutput{}, err
	}
	if err := h.m.storeSecrets(ctx, env, in.Name, next, tag); err != nil {
		if core.IsDefinite(err) {
			if serr := env.Effects.Skipped(ctx, seq); serr != nil {
				return SecretsOutput{}, errors.Join(err, serr)
			}
		}
		return SecretsOutput{}, err
	}
	return SecretsOutput{EnvNames: envNames(next.Env), Credentials: next.HTTPS != nil}, env.Effects.Made(ctx, seq, resource, after)
}

func (h secretsSet) Verify(ctx context.Context, env core.Env, in SecretsInput, _ SecretsOutput) error {
	now, err := loadSecrets(ctx, env.DB.Read(), env.Sealer, in.Name)
	if err != nil {
		return err
	}
	if now == nil {
		return fmt.Errorf("stacks: stack %s is not recorded", in.Name)
	}
	want, err := h.m.envFile(in.Name, now.Env)
	if err != nil {
		return err
	}
	tree, err := env.Files.Tree(h.m.d.treeDir)
	if err != nil {
		return fmt.Errorf("stacks: open %s: %w", h.m.d.treeDir, err)
	}
	rel := in.Name + "/" + envFileName
	got, err := tree.ReadFile(rel)
	if err != nil {
		return fmt.Errorf("stacks: read %s of %s: %w", envFileName, in.Name, err)
	}
	info, err := tree.Stat(rel)
	switch {
	case err != nil:
		return fmt.Errorf("stacks: %s of %s: %w", envFileName, in.Name, err)
	case info.Mode().Perm() != 0o600:
		return fmt.Errorf("stacks: %s of %s has mode %o, want 600", envFileName, in.Name, info.Mode().Perm())
	case string(got) != string(want):
		return fmt.Errorf("stacks: %s of %s differs from the stack's env values", envFileName, in.Name)
	}
	return nil
}

func (h secretsSet) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	now, err := loadSecrets(ctx, env.DB.Read(), env.Sealer, strings.TrimPrefix(e.Resource, secretsEffectPrefix))
	if err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Current: now.doc(), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// Inverse puts back the values and the tag the change found, and writes the
// .env file from them.
func (h secretsSet) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	name := strings.TrimPrefix(e.Resource, secretsEffectPrefix)
	now, err := loadSecrets(ctx, env.DB.Read(), env.Sealer, name)
	if err != nil {
		return core.InverseResult{}, err
	}
	if now == nil {
		return core.InverseResult{}, refuse(errcode.NotFound, "stack %s does not exist", name)
	}
	var was secretsDoc
	if err := json.Unmarshal(e.Before.State, &was); err != nil || string(e.Before.State) == "null" {
		return core.InverseResult{}, core.Definite(fmt.Errorf("stacks: read the effect's prior state of %s", name))
	}
	// The engine refuses the undo of a change once a later one took the
	// stack's lock; this holds the rule where the credentials are written.
	if was.Repository != now.url {
		return core.InverseResult{}, refuse(errcode.StacksUndoRefused, "the repository of stack %s changed since; the secrets of the "+
			"earlier repository are not put back", name)
	}
	plain, err := env.Effects.Secret(ctx, e.Seq)
	if err != nil {
		return core.InverseResult{}, core.Definite(fmt.Errorf("stacks: read the effect's prior secrets of %s: %w", name, err))
	}
	var prev secrets
	if err := json.Unmarshal(plain, &prev); err != nil {
		return core.InverseResult{}, core.Definite(fmt.Errorf("stacks: read the effect's prior secrets of %s", name))
	}
	return core.InverseResult{}, h.m.storeSecrets(ctx, env, name, prev, was.Tag)
}

// keyDoc is the state of a key effect: the public half of the stack's deploy
// key, empty for a stack without one.
type keyDoc struct {
	PublicKey string `json:"publicKey"`
}

func keyState(r *row) core.StateDoc {
	if r == nil {
		return core.StateDoc{State: json.RawMessage("null")}
	}
	b, _ := json.Marshal(keyDoc{PublicKey: r.PublicKey})
	return core.StateDoc{State: b}
}

type keyRotate struct{ m module }

func (h keyRotate) Plan(ctx context.Context, env core.Env, in KeyInput) (core.PlanOutcome, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	var diff []core.DiffLine
	if r.PublicKey != "" {
		diff = append(diff, core.DiffLine{Op: "-", Text: "the stack's deploy key; remove its public half from the repository's deploy keys"})
	}
	diff = append(diff, core.DiffLine{Op: "+", Text: "a new ed25519 deploy key; add its public half, shown when the change completes, " +
		"to the repository's deploy keys"})
	switch {
	case r.Auth != AuthKey:
		diff = append(diff, core.DiffLine{Op: " ", Text: "stack " + in.Name + " reads its repository with auth " + r.Auth +
			": the key is not used until stacks.stack.edit sets an SSH repository with auth key"})
	case r.PublicKey != "":
		diff = append(diff, core.DiffLine{Op: " ", Text: "fetches fail until the repository has the new key"})
	}
	diff = append(diff, core.DiffLine{Op: " ", Text: "an undo puts the previous key back"})
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s", in.Name, r.PublicKey, r.Auth))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:])}, nil
}

// privateKey opens stack name's deploy key, nil for a stack without one.
func privateKey(ctx context.Context, env core.Env, name string) ([]byte, error) {
	var ct []byte
	if err := env.DB.Read().QueryRowContext(ctx, "SELECT key_ct FROM stacks_stacks WHERE name = ?", name).Scan(&ct); err != nil {
		return nil, fmt.Errorf("stacks: read the deploy key of %s: %w", name, err)
	}
	if ct == nil {
		return nil, nil
	}
	private, err := env.Sealer.Open(keyAD(name), ct)
	if err != nil {
		return nil, fmt.Errorf("stacks: open the deploy key of %s: %w", name, err)
	}
	return private, nil
}

// setKey seals private as stack name's deploy key with its public half; a
// nil private leaves the stack without a key.
func setKey(ctx context.Context, env core.Env, name string, private []byte, public string) error {
	var ct []byte
	if private != nil {
		var err error
		if ct, err = env.Sealer.Seal(keyAD(name), private); err != nil {
			return core.Definite(fmt.Errorf("stacks: seal the deploy key of %s: %w", name, err))
		}
	}
	if err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE stacks_stacks SET key_ct = ?, key_public = ? WHERE name = ?", ct, public, name)
		return err
	}); err != nil {
		return fmt.Errorf("stacks: write the deploy key of %s: %w", name, err)
	}
	return nil
}

func (h keyRotate) Apply(ctx context.Context, env core.Env, in KeyInput) (KeyRotated, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return KeyRotated{}, err
	}
	prev, err := privateKey(ctx, env, in.Name)
	if err != nil {
		return KeyRotated{}, core.Definite(err)
	}
	private, public, err := h.m.d.keyPair("darkpanel-stack-" + in.Name)
	if err != nil {
		return KeyRotated{}, core.Definite(err)
	}
	next := r
	next.PublicKey = public
	after := keyState(&next)
	resource := keyEffectPrefix + in.Name
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true, Before: keyState(&r), After: &after,
	}, prev)
	if err != nil {
		return KeyRotated{}, err
	}
	if err := setKey(ctx, env, in.Name, []byte(private), public); err != nil {
		if core.IsDefinite(err) {
			if serr := env.Effects.Skipped(ctx, seq); serr != nil {
				return KeyRotated{}, errors.Join(err, serr)
			}
		}
		return KeyRotated{}, err
	}
	return KeyRotated{PublicKey: public}, env.Effects.Made(ctx, seq, resource, after)
}

func (h keyRotate) Verify(ctx context.Context, env core.Env, in KeyInput, out KeyRotated) error {
	r, err := loadRow(ctx, env.DB.Read(), in.Name)
	switch {
	case err != nil:
		return err
	case r == nil:
		return fmt.Errorf("stacks: stack %s is not recorded", in.Name)
	case r.PublicKey != out.PublicKey:
		return fmt.Errorf("stacks: stack %s does not show the new deploy key", in.Name)
	}
	return nil
}

func (h keyRotate) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	r, err := loadRow(ctx, env.DB.Read(), strings.TrimPrefix(e.Resource, keyEffectPrefix))
	if err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Current: keyState(r), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// undoRefusal refuses the undo of a rotation that made stack name's first
// key once the stack reads its repository with it: an SSH stack without a
// key could never fetch. It only reads.
func (h keyRotate) undoRefusal(ctx context.Context, env core.Env, e core.Effect) (*row, keyDoc, error) {
	name := strings.TrimPrefix(e.Resource, keyEffectPrefix)
	var was keyDoc
	if err := json.Unmarshal(e.Before.State, &was); err != nil || string(e.Before.State) == "null" {
		return nil, keyDoc{}, core.Definite(fmt.Errorf("stacks: read the effect's prior state of %s", name))
	}
	r, err := loadRow(ctx, env.DB.Read(), name)
	if err != nil || r == nil {
		return r, was, err
	}
	if was.PublicKey == "" && r.Auth == AuthKey {
		return r, was, refuse(errcode.StacksUndoRefused, "stack %s reads its repository with the deploy key this change made; "+
			"rotate the key again instead", name)
	}
	return r, was, nil
}

// UndoCheck refuses such an undo before the engine claims it.
func (h keyRotate) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	for _, e := range effects {
		if strings.HasPrefix(e.Resource, keyEffectPrefix) {
			if _, _, err := h.undoRefusal(ctx, env, e); err != nil {
				return err
			}
		}
	}
	return nil
}

func (h keyRotate) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	name := strings.TrimPrefix(e.Resource, keyEffectPrefix)
	r, was, err := h.undoRefusal(ctx, env, e)
	switch {
	case err != nil:
		return core.InverseResult{}, err
	case r == nil:
		return core.InverseResult{}, refuse(errcode.NotFound, "stack %s does not exist", name)
	case was.PublicKey == "":
		return core.InverseResult{}, setKey(ctx, env, name, nil, "")
	}
	prev, err := env.Effects.Secret(ctx, e.Seq)
	if err != nil || len(prev) == 0 {
		return core.InverseResult{}, core.Definite(fmt.Errorf("stacks: read the effect's prior deploy key of %s", name))
	}
	return core.InverseResult{}, setKey(ctx, env, name, prev, was.PublicKey)
}

// project is stack r's Compose project as the exec allowlist takes it: the
// checkout's subdirectory as the project directory, the stack's Compose
// files in it, its .env file and its profiles.
func (m module) project(r row) update.Project {
	dir := m.d.treeDir + "/" + r.Name
	work := dir + "/" + repoDir
	if r.Subdirectory != "" {
		work += "/" + r.Subdirectory
	}
	p := update.Project{Name: r.Name, Dir: work, EnvFiles: []string{dir + "/" + envFileName}, Profiles: r.Profiles, RemoveOrphans: true,
		MaxMemory: maxRunMemory}
	for _, f := range r.ComposeFiles {
		p.Files = append(p.Files, work+"/"+f)
	}
	return p
}

func projectFilter(name string) dockerapi.Filters {
	return dockerapi.Filters{"label": {projectLabel + "=" + name}}
}

func dockerFailure(verb, what string, err error) error {
	return engine.Failed("Docker could not "+verb+" "+what, err)
}

// The objects of stack name's Compose project. Each label is checked again
// here: a daemon that ignored the filter would hand over every object on
// the host, and what these lists name is stopped and removed.
func (m module) projectContainers(ctx context.Context, name string) ([]string, error) {
	list, err := m.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true, Filters: projectFilter(name)})
	if err != nil {
		return nil, dockerFailure("list", "the containers of project "+name, err)
	}
	ids := []string{}
	for _, c := range list {
		if c.Labels[projectLabel] == name {
			ids = append(ids, c.ID)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// unnamedLines are the plan's lines about the volumes without a name that the
// containers of stack name use. They carry no label of the project, so a delete
// leaves them, and once the containers are gone nothing tells whose they were.
func (m module) unnamedLines(ctx context.Context, name string) ([]core.DiffLine, error) {
	list, err := m.d.docker.ListContainers(ctx, dockerapi.ListContainersOptions{All: true, Filters: projectFilter(name)})
	if err != nil {
		return nil, dockerFailure("list", "the containers of project "+name, err)
	}
	var lines []core.DiffLine
	for _, c := range list {
		if c.Labels[projectLabel] != name {
			continue
		}
		container := c.ID
		if len(c.Names) > 0 {
			container = strings.TrimPrefix(c.Names[0], "/")
		}
		for _, m := range c.Mounts {
			if m.Unnamed() {
				lines = append(lines, core.DiffLine{Op: " ", Text: "the unnamed volume " + m.Name + " stays on the host: container " + container +
					" keeps " + cut(m.Destination) + " in it"})
			}
		}
	}
	slices.SortFunc(lines, func(a, b core.DiffLine) int { return strings.Compare(a.Text, b.Text) })
	return lines, nil
}

func (m module) projectVolumes(ctx context.Context, name string) ([]string, error) {
	list, err := m.d.docker.ListVolumes(ctx, projectFilter(name))
	if err != nil {
		return nil, dockerFailure("list", "the volumes of project "+name, err)
	}
	names := []string{}
	for _, v := range list {
		if v.Labels[projectLabel] == name {
			names = append(names, v.Name)
		}
	}
	slices.Sort(names)
	return names, nil
}

func (m module) projectNetworks(ctx context.Context, name string) ([]string, error) {
	list, err := m.d.docker.ListNetworks(ctx, projectFilter(name))
	if err != nil {
		return nil, dockerFailure("list", "the networks of project "+name, err)
	}
	ids := []string{}
	for _, n := range list {
		if n.Labels[projectLabel] == name {
			ids = append(ids, n.ID)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// checkedOut reports whether every Compose file of p is in the checkout.
// They are not when the stack was never deployed, or when an edit named
// other files since the last deploy.
func checkedOut(tree core.TreeFiles, treeDir string, p update.Project) (bool, error) {
	for _, f := range p.Files {
		switch info, err := tree.Stat(strings.TrimPrefix(f, treeDir+"/")); {
		case errors.Is(err, fs.ErrNotExist):
			return false, nil
		case err != nil:
			return false, fmt.Errorf("stacks: look for %s: %w", f, err)
		case !info.Mode().IsRegular():
			return false, nil
		}
	}
	return true, nil
}

// down runs docker compose down on stack st, on an untrusted one only once
// the policy passed its files: nothing has checked those that an edit names
// anew, or that a deploy checked out before it was cut off.
func (m module) down(ctx context.Context, env core.Env, st stackCtx) error {
	if !st.trusted {
		if _, err := checkFiles(ctx, st); err != nil {
			return err
		}
	}
	return update.Down(ctx, m.updateDeps(env), st.project)
}

// takeDown stops and removes the containers of stack st's Compose project and
// answers how many it found. Compose does it first, with the project's
// networks, while the stack's Compose files are checked out, and whatever it
// answers the removal goes on: the policy may refuse the files, it fails on
// files that no longer resolve, leaves the containers of services its files
// no longer name, and without the files has nothing to read. The containers
// that still carry the project's label afterwards are stopped and removed
// through the Docker API, which reads no file; only that can fail the
// removal. Volumes are never touched.
func (m module) takeDown(ctx context.Context, env core.Env, st stackCtx) (int, error) {
	containers, err := m.projectContainers(ctx, st.name)
	if err != nil {
		return 0, err
	}
	found := len(containers)
	if found > 0 {
		ok, err := checkedOut(st.tree, m.d.treeDir, st.project)
		if err != nil {
			return 0, err
		}
		if ok {
			if err := m.down(ctx, env, st); err != nil {
				if ctx.Err() != nil {
					return 0, err
				}
				env.Log.Warn("stacks: docker compose down was refused or failed; removing the project's containers through the Docker API",
					"stack", st.name, "error", err)
			}
			if containers, err = m.projectContainers(ctx, st.name); err != nil {
				return 0, err
			}
		}
	}
	d := m.d.docker
	for _, id := range containers {
		if _, err := d.StopContainer(ctx, id, stopTimeout); err != nil && !dockerapi.IsNotFound(err) {
			return 0, dockerFailure("stop", "container "+id+" of stack "+st.name, err)
		}
		if err := d.RemoveContainer(ctx, id, dockerapi.RemoveContainerOptions{Force: true}); err != nil && !dockerapi.IsNotFound(err) {
			return 0, dockerFailure("remove", "container "+id+" of stack "+st.name, err)
		}
	}
	return found, nil
}

// removeNetworks removes the networks that takeDown left of stack name's
// Compose project.
func (m module) removeNetworks(ctx context.Context, name string) error {
	networks, err := m.projectNetworks(ctx, name)
	if err != nil {
		return err
	}
	for _, id := range networks {
		if err := m.d.docker.RemoveNetwork(ctx, id); err != nil && !dockerapi.IsNotFound(err) {
			return dockerFailure("remove", "network "+id+" of stack "+name, err)
		}
	}
	return nil
}

// deleteVolumes removes the volumes of stack name's Compose project.
func (m module) deleteVolumes(ctx context.Context, name string) ([]string, error) {
	volumes, err := m.projectVolumes(ctx, name)
	if err != nil {
		return nil, err
	}
	for _, v := range volumes {
		if err := m.d.docker.RemoveVolume(ctx, v, false); err != nil && !dockerapi.IsNotFound(err) {
			return nil, dockerFailure("remove", "volume "+v+" of stack "+name+"; a container outside the stack may use it", err)
		}
	}
	return volumes, nil
}

// remove deletes a stack. It cannot be undone: the checkout, the sealed
// secrets and whatever data was chosen are gone.
type remove struct{ m module }

func (h remove) target(ctx context.Context, env core.Env, in DeleteInput) (row, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return row{}, err
	}
	if !in.removeContainers() && (in.DeleteVolumes || in.DeleteData) {
		return row{}, invalid("/removeContainers", "volumes and the data directory are deleted only with the containers that use them")
	}
	return r, nil
}

// backupLine is the plan line that tells what deleting what would lose.
func backupLine(ctx context.Context, env core.Env, what string, paths, volumes []string) (core.DiffLine, error) {
	text := "never backed up"
	last, ok, err := backups.LastCovering(ctx, env.DB, paths, volumes)
	if err != nil {
		return core.DiffLine{}, err
	}
	if ok {
		text = last.At.UTC().Format(backupTimeFormat)
		if len(last.Except) > 0 {
			text += ", without what its plan leaves out: " + strings.Join(last.Except, ", ")
		}
		text += "; what it holds can be restored on the Backups tab while its snapshot is kept"
	}
	return core.DiffLine{Op: " ", Text: "last successful backup of " + what + ": " + text}, nil
}

func (h remove) Plan(ctx context.Context, env core.Env, in DeleteInput) (core.PlanOutcome, error) {
	r, err := h.target(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	containers, err := h.m.projectContainers(ctx, in.Name)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	volumes, err := h.m.projectVolumes(ctx, in.Name)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	st, err := h.m.checkoutCtx(env, r)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	others, err := h.m.othersIn(st)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	dir := h.m.d.treeDir + "/" + in.Name
	data, repo, written := dir+"/"+dataDir, dir+"/"+repoDir, st.written(ctx, env.DB.Read())
	files := repo + " and " + dir + "/" + envFileName
	if written != "" && !in.DeleteData {
		files = dir + "/" + envFileName
	}
	diff := []core.DiffLine{
		{Op: "-", Text: "stack " + in.Name + " from " + r.URL + ": its record, its deploy key and its stored secrets"},
		{Op: "-", Text: files},
	}
	count := fmt.Sprintf("%d %s of project %s", len(containers), plural(len(containers), "container"), in.Name)
	switch {
	case len(containers) == 0:
	case in.removeContainers():
		diff = append(diff, core.DiffLine{Op: "-", Text: count + ", stopped and removed with the project's networks"})
	default:
		diff = append(diff, core.DiffLine{Op: " ", Text: count + " keep running; Darkpanel no longer manages them, and the name " +
			in.Name + " stays taken while they are there"})
	}
	switch {
	case len(volumes) == 0:
	case in.DeleteVolumes:
		for _, v := range volumes {
			line, err := backupLine(ctx, env, "volume "+v, nil, []string{v})
			if err != nil {
				return core.PlanOutcome{}, err
			}
			diff = append(diff, core.DiffLine{Op: "-", Text: "volume " + v + " and everything in it; this change cannot be undone"}, line)
		}
	default:
		diff = append(diff, core.DiffLine{Op: " ", Text: fmt.Sprintf("%d %s kept: %s; the name %s stays taken while they are there",
			len(volumes), plural(len(volumes), "volume"), strings.Join(volumes, ", "), in.Name)})
	}
	if in.removeContainers() {
		unnamed, err := h.m.unnamedLines(ctx, in.Name)
		if err != nil {
			return core.PlanOutcome{}, err
		}
		diff = append(diff, unnamed...)
	}
	if !in.DeleteData {
		diff = append(diff, core.DiffLine{Op: " ", Text: data + " is kept unless it is empty; the name " + in.Name +
			" stays taken until what is kept is moved or removed"})
		for _, other := range others {
			diff = append(diff, core.DiffLine{Op: " ", Text: plainName(other) + " is kept too"})
		}
	} else {
		for _, p := range append([]string{data}, others...) {
			line, err := backupLine(ctx, env, plainName(p), []string{p}, nil)
			if err != nil {
				return core.PlanOutcome{}, err
			}
			diff = append(diff, core.DiffLine{Op: "-", Text: plainName(p) + " and everything in it; this change cannot be undone"}, line)
		}
	}
	// What containers write changes while the plan is read, so only whether
	// they wrote at all is part of the state.
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%t\x00%t\x00%t\x00%q\x00%q\x00%+v\x00%t", doc(&r.record).State, in.removeContainers(),
		in.DeleteVolumes, in.DeleteData, containers, volumes, diff, written != ""))
	if written != "" && !in.DeleteData {
		diff = append(diff, core.DiffLine{Op: " ", Text: repo + " is kept too: " + written})
	} else if written != "" {
		line, err := backupLine(ctx, env, repo, []string{repo}, nil)
		if err != nil {
			return core.PlanOutcome{}, err
		}
		diff = append(diff, core.DiffLine{Op: "-", Text: repo + " cannot be restored from git alone: " + written}, line)
	}
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:]), Confirmation: in.Name}, nil
}

// Apply takes the containers down, then the volumes when asked, then the
// stack's files, and forgets the stack last: while any of it may be left,
// the record is too, and the delete can be run again.
func (h remove) Apply(ctx context.Context, env core.Env, in DeleteInput) (Deleted, error) {
	r, err := h.target(ctx, env, in)
	if err != nil {
		return Deleted{}, err
	}
	st, err := h.m.checkoutCtx(env, r)
	if err != nil {
		return Deleted{}, err
	}
	unlock, err := h.m.lockRemoval(ctx, in.Name)
	if err != nil {
		return Deleted{}, core.Definite(err)
	}
	defer unlock()
	out := Deleted{Name: in.Name, VolumesDeleted: []string{}}
	if in.removeContainers() {
		if out.ContainersRemoved, err = h.m.takeDown(ctx, env, st); err != nil {
			return Deleted{}, err
		}
		if err := h.m.removeNetworks(ctx, in.Name); err != nil {
			return Deleted{}, err
		}
	}
	if in.DeleteVolumes {
		if out.VolumesDeleted, err = h.m.deleteVolumes(ctx, in.Name); err != nil {
			return Deleted{}, err
		}
	}
	if out.KeptVolumes, err = h.m.projectVolumes(ctx, in.Name); err != nil {
		return Deleted{}, err
	}
	if out.KeptPaths, err = h.m.removeFiles(ctx, env.DB.Read(), st, in); err != nil {
		return Deleted{}, err
	}
	if err := unrecord(ctx, env, in.Name); err != nil {
		return Deleted{}, err
	}
	return out, nil
}

// madeHere reports whether the entry name of a stack's directory is one that
// Darkpanel makes and that goes with the stack: .env, the files of a plan, and
// what a write of .env leaves when it is cut off.
func madeHere(name string) bool {
	return name == envFileName || strings.HasPrefix(name, planDirPrefix) || strings.HasPrefix(name, "."+envFileName+".darkpanel-")
}

// othersIn are the paths in the directory of stack st beside its data
// directory, its checkout and what madeHere says: what deploys moved out of
// the checkout, and what a bind of ../something made.
func (m module) othersIn(st stackCtx) ([]string, error) {
	entries, err := st.tree.ReadDir(st.name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("stacks: read the directory of %s: %w", st.name, err)
	}
	var out []string
	for _, e := range entries {
		if name := e.Name(); name != dataDir && name != repoDir && !madeHere(name) {
			out = append(out, m.d.treeDir+"/"+st.name+"/"+name)
		}
	}
	return out, nil
}

// removeFiles removes what Darkpanel and git made in the directory of stack
// st, and everything in it when the data goes too. kept are the paths that are
// left. A data directory that is empty once the containers are gone holds
// nothing to keep, and with nothing left the stack's directory goes, so the
// name is free again.
func (m module) removeFiles(ctx context.Context, q querier, st stackCtx, in DeleteInput) (kept []string, err error) {
	kept = []string{}
	if in.DeleteData {
		if err := st.tree.RemoveAll(st.name); err != nil {
			return nil, fmt.Errorf("stacks: remove the directory of %s: %w", st.name, err)
		}
		return kept, nil
	}
	entries, err := st.tree.ReadDir(st.name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return kept, nil
	case err != nil:
		return nil, fmt.Errorf("stacks: read the directory of %s: %w", st.name, err)
	}
	for _, e := range entries {
		name := e.Name()
		rel, goes := st.name+"/"+name, madeHere(name)
		switch name {
		case repoDir:
			goes = st.written(ctx, q) == ""
		case dataDir:
			held, err := st.tree.ReadDir(rel)
			goes = err == nil && len(held) == 0 && in.removeContainers()
		}
		if !goes {
			kept = append(kept, m.d.treeDir+"/"+rel)
		} else if err := st.tree.RemoveAll(rel); err != nil {
			return nil, fmt.Errorf("stacks: remove %s of %s: %w", name, st.name, err)
		}
	}
	if len(kept) == 0 {
		if err := st.tree.Remove(st.name); err != nil {
			return nil, fmt.Errorf("stacks: remove the directory of %s: %w", st.name, err)
		}
	}
	return kept, nil
}

// Verify takes the word of out for a checkout that was kept. Recovery has none,
// and with the record of the deploys gone nothing tells what was written there.
func (h remove) Verify(ctx context.Context, env core.Env, in DeleteInput, out Deleted) error {
	r, err := loadRow(ctx, env.DB.Read(), in.Name)
	if err != nil {
		return err
	}
	if r != nil {
		return fmt.Errorf("stacks: stack %s is still recorded", in.Name)
	}
	for kind, list := range map[string]func(context.Context, string) ([]string, error){
		"containers": h.m.projectContainers, "volumes": h.m.projectVolumes,
	} {
		if kind == "containers" && !in.removeContainers() || kind == "volumes" && !in.DeleteVolumes {
			continue
		}
		left, err := list(ctx, in.Name)
		if err != nil {
			return err
		}
		if len(left) > 0 {
			return fmt.Errorf("stacks: %d %s of project %s are still there", len(left), kind, in.Name)
		}
	}
	st, err := h.m.checkoutCtx(env, row{record: record{Name: in.Name}})
	if err != nil {
		return err
	}
	gone := []string{in.Name + "/" + envFileName}
	switch {
	case in.DeleteData:
		gone = append(gone, in.Name)
	case out.Name != "" && !slices.Contains(out.KeptPaths, h.m.d.treeDir+"/"+in.Name+"/"+repoDir):
		gone = append(gone, in.Name+"/"+repoDir)
	}
	for _, rel := range gone {
		switch _, err := st.tree.Stat(rel); {
		case err == nil:
			return fmt.Errorf("stacks: %s/%s is still there", h.m.d.treeDir, rel)
		case !errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("stacks: look for %s/%s: %w", h.m.d.treeDir, rel, err)
		}
	}
	return nil
}
