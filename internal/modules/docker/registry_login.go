package docker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/docker/registryauth"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	// registryAskLimit is how long a registry has for each question of a plan.
	registryAskLimit = 15 * time.Second
	// registryFileWait is how long Verify gives a Compose run of another
	// process that writes the file.
	registryFileWait = 500 * time.Millisecond

	maxRegistryUser     = 255  // bytes
	maxRegistryPassword = 8192 // bytes
)

// RegistryLoginInput is docker.registry.login's input.
type RegistryLoginInput struct {
	Registry string `json:"registry" jsonschema:"minLength=1,maxLength=255" jsonschema_description:"The registry: what stands before the first slash of its images, such as ghcr.io or registry.example.com:5000, and docker.io for Docker Hub."`
	User     string `json:"user" jsonschema:"minLength=1,maxLength=255" jsonschema_description:"The registry's user. A name holds no colon."`
	Password string `json:"password" secret:"true" jsonschema:"minLength=1,maxLength=8192" jsonschema_description:"The user's password or token. It is stored sealed, and no read returns it."`
}

// RegistryLogin is docker.registry.login's output.
type RegistryLogin struct {
	Registry string `json:"registry"`
	User     string `json:"user"`
	State    string `json:"state" jsonschema:"enum=accepted,enum=unchecked" jsonschema_description:"accepted: the registry takes the sign-in. unchecked: it takes any password or did not say whether it looks at them, so a wrong one shows only at a pull."`
	Replaced bool   `json:"replaced" jsonschema_description:"The host had a sign-in to the registry before."`
}

func (k dk) registryLogin() core.ActionDef {
	return core.DefineMutating[RegistryLoginInput, RegistryLogin](core.ActionSpec{
		Name: ID + ".registry.login", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent,
		Summary: "Sign the host in to a container registry, or replace its sign-in there. The registry is asked first; " +
			"then every image pull and update check on the host uses the sign-in.",
		LockKeysFor: registryLockKeys, LockKeyPrefixes: []string{registryauth.LockPrefix},
		MinScope: core.ScopeAdmin, StepUp: true, AdminRecord: true,
		ApplyTimeout: 30 * time.Second, AnswerTimeout: 2*registryAskLimit + 5*time.Second,
	}, registryLoginHandler{k: k})
}

// registryLockKeys is docker.registry:<registry> of a sign-in's or a sign-out's
// input.
func registryLockKeys(input json.RawMessage) ([]string, error) {
	var in RegistryLogoutInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("docker: read the registry: %w", err)
	}
	registry, problem := registryauth.Normalize(in.Registry)
	if problem != "" {
		return nil, composeInvalid("/registry", problem)
	}
	return []string{registryauth.LockPrefix + registry}, nil
}

// registryLoginHandler stores a sign-in. Its plan asks the registry, twice
// where it cannot be known to look at passwords; its apply asks nobody.
type registryLoginHandler struct{ k dk }

var (
	_ core.Undoer      = registryLoginHandler{}
	_ core.UndoChecker = registryLoginHandler{}
)

// signIn is a sign-in that an input asks for, with what it takes the place of.
type signIn struct {
	registry, user, password string
	former                   *registryauth.Login // to the same registry, nil when there is none

	// What root wrote into the file, which goes with the host's first sign-in:
	// the registries of its entries, and the names of its other settings.
	byHand, settings []string
}

func (s signIn) auth() dockerapi.RegistryAuth {
	return dockerapi.RegistryAuth{Username: s.user, Password: s.password, ServerAddress: registryauth.Key(s.registry)}
}

// inField is e as a plan's refusal, beside the field at path.
func inField(path string, e *errcode.Error) error {
	e.Fields = []errcode.FieldError{{Path: path, Message: e.Detail}}
	return core.Definite(e)
}

// checkRegistryLogin returns the registry that in names, or what is wrong with
// each of in's fields.
func checkRegistryLogin(in RegistryLoginInput) (string, error) {
	var fields []errcode.FieldError
	refuse := func(path, msg string) { fields = append(fields, errcode.FieldError{Path: path, Message: msg}) }
	registry, problem := registryauth.Normalize(in.Registry)
	if problem != "" {
		refuse("/registry", problem)
	}
	switch {
	case strings.Contains(in.User, ":"):
		refuse("/user", "a user name holds no colon")
	case strings.ContainsFunc(in.User, unicode.IsControl):
		refuse("/user", "a user name is one line")
	case len(in.User) > maxRegistryUser:
		refuse("/user", fmt.Sprintf("a user name is at most %d bytes", maxRegistryUser))
	}
	switch {
	case strings.ContainsFunc(in.Password, unicode.IsControl):
		refuse("/password", "a password is one line; for a Google key use the user _json_key_base64")
	case len(in.Password) > maxRegistryPassword:
		refuse("/password", fmt.Sprintf("a password is at most %d bytes", maxRegistryPassword))
	}
	if len(fields) == 0 {
		return registry, nil
	}
	var all []string
	for _, f := range fields {
		all = append(all, f.Message)
	}
	return "", core.Definite(&errcode.Error{Code: errcode.InvalidInput, Detail: strings.Join(all, "; "), Fields: fields})
}

// prepare checks in and reads what it takes the place of.
func (h registryLoginHandler) prepare(ctx context.Context, env core.Env, in RegistryLoginInput) (signIn, error) {
	registry, err := checkRegistryLogin(in)
	if err != nil {
		return signIn{}, err
	}
	s, host := signIn{registry: registry, user: in.User, password: in.Password}, h.k.signIns(env)
	if err := host.CheckDir(ctx); err != nil {
		return signIn{}, err
	}
	stored, err := host.List(ctx)
	if err != nil {
		return signIn{}, err
	}
	if s.former, err = host.Get(ctx, registry); err != nil {
		return signIn{}, err
	}
	switch {
	case s.former == nil && len(stored) >= registryauth.Max:
		return signIn{}, registryauth.ErrFull
	case len(stored) == 0:
		s.byHand, s.settings, err = host.ByHand(ctx)
	}
	return s, err
}

// verdict is what a registry that takes a sign-in makes of a made-up one, which
// tells whether it looks at passwords.
type verdict string

const (
	looked   verdict = "refuses a made-up sign-in"
	takesAny verdict = "takes a made-up sign-in"
	silent   verdict = "does not say"
)

// state is the state of a sign-in that its registry answered with v.
func (v verdict) state() string {
	if v == looked {
		return registryauth.Accepted
	}
	return registryauth.Unchecked
}

// ask has the registry look at the sign-in, and then at a made-up one unless it
// is known to look at every password.
func (h registryLoginHandler) ask(ctx context.Context, env core.Env, s signIn) (verdict, error) {
	asked := time.Now()
	if err := h.question(ctx, s.auth()); err != nil {
		name := registryauth.Name(s.registry)
		answer, _ := dockerapi.ClassifyRegistry(err)
		switch {
		case ctx.Err() != nil:
			return "", ctx.Err()
		case errors.Is(err, dockerapi.ErrUnavailable):
			return "", engineError("engine", "", err)
		case answer == dockerapi.AnswerRefused:
			return "", inField("/password", errcode.New(errcode.DockerRegistryRefused,
				name+" refused this user with this password or token. An account with two-factor sign-in needs a token."))
		// The Engine too gives a registry 15 s, so either wait may end first.
		case answer == dockerapi.AnswerNoConnection && time.Since(asked) > registryAskLimit-time.Second:
			return "", inField("/registry", errcode.New(errcode.DockerRegistryUnreachable,
				fmt.Sprintf("%s did not answer within %d s", name, registryAskLimit/time.Second)))
		}
		return "", inField("/registry", h.k.signIns(env).Unanswered(s.registry, s.auth(), err))
	}
	if registryauth.Strict(s.registry) {
		return looked, nil
	}
	madeUp := s
	madeUp.user, madeUp.password = randomHex(16), randomHex(16)
	err := h.question(ctx, madeUp.auth())
	if err == nil {
		return takesAny, nil
	}
	switch answer, _ := dockerapi.ClassifyRegistry(err); answer {
	case dockerapi.AnswerRefused, dockerapi.AnswerLockedOut:
		return looked, nil
	}
	return silent, nil
}

// question has the registry of auth say whether it takes auth. Each has a limit
// of its own: a registry that needs long for the first needs as long again.
func (h registryLoginHandler) question(ctx context.Context, auth dockerapi.RegistryAuth) error {
	ctx, cancel := context.WithTimeout(ctx, registryAskLimit)
	defer cancel()
	return h.k.d.docker.CheckAuth(ctx, auth)
}

// randomHex is n random hex digits, n even.
func randomHex(n int) string {
	b := make([]byte, n/2)
	_, _ = rand.Read(b) // it never fails
	return hex.EncodeToString(b)
}

// plan is what a plan answers for s with its registry's verdict. Its hash
// covers every line and which sign-in s replaces, by its tag. Neither says
// whether the password is the stored one: a plan would test guesses.
func (s signIn) plan(v verdict) core.PlanOutcome {
	name := registryauth.Name(s.registry)
	var diff []core.DiffLine
	line := func(op, text string) { diff = append(diff, core.DiffLine{Op: op, Text: text}) }
	replaces := ""
	if s.former != nil {
		replaces = s.former.Tag
		line("-", "the sign-in of "+s.former.Username+" to "+name)
	}
	for _, r := range s.byHand {
		line("-", "the entry for "+registryauth.Name(r)+" that was made by hand in config.json")
	}
	for _, setting := range s.settings {
		line("-", "the setting "+setting+" that was made by hand in config.json")
	}
	added := "the sign-in of " + s.user + " to " + name
	if v == looked {
		added += ", which " + name + " just accepted"
	}
	line("+", added)
	switch v {
	case takesAny:
		line(" ", name+" takes any password, so this one is not checked; a wrong one shows at the first pull")
	case silent:
		line(" ", name+" did not say whether it looks at passwords, so this one counts as not checked; a wrong one shows at the first pull")
	}
	line(" ", "every pull on this host uses it: images, Compose projects, Git stacks, databases, Darkpanel's own containers and update checks")
	line(" ", "whoever writes a stack or Compose file for this host, an untrusted Git stack included, can then run every image this account can read")
	line(" ", "the password is stored sealed, and readable by root in "+dockerConfigDir+"/config.json")
	switch {
	case s.registry == registryauth.Hub:
		line(" ", "Docker Hub counts the pulls and checks of all hosts with this account together")
	case s.user == "AWS" && ofAmazon(s.registry):
		line(" ", "this password lasts 12 hours, and Darkpanel does not renew it")
	case s.user == "oauth2accesstoken":
		line(" ", "this password lasts 60 minutes, and Darkpanel does not renew it")
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%s\x00%q", replaces, diff))
	return core.PlanOutcome{Diff: diff, StateHash: hex.EncodeToString(sum[:])}
}

// ofAmazon reports whether registry is one of Amazon ECR's, the public one and
// those of China included.
func ofAmazon(registry string) bool {
	host, _, _ := strings.Cut(registry, ":")
	return slices.ContainsFunc([]string{".amazonaws.com", ".amazonaws.com.cn", ".on.aws", "public.ecr.aws", "ecr-public.aws.com"},
		func(end string) bool { return strings.HasSuffix(host, end) })
}

func (h registryLoginHandler) Plan(ctx context.Context, env core.Env, in RegistryLoginInput) (core.PlanOutcome, error) {
	s, err := h.prepare(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	v, err := h.ask(ctx, env, s)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	return s.plan(v), nil
}

// planned is the state in which the plan of env's change found s. The hash of
// the plan covers it, and an apply has it from nowhere else: it asks no
// registry.
func (s signIn) planned(ctx context.Context, env core.Env) (string, error) {
	var hash string
	if err := env.DB.Read().QueryRowContext(ctx, "SELECT p.state_hash FROM core_changes c JOIN core_plans p ON p.id = c.plan_id WHERE c.id = ?",
		env.ChangeID).Scan(&hash); err != nil {
		return "", fmt.Errorf("docker: read the plan of change %s: %w", env.ChangeID, err)
	}
	for _, v := range []verdict{looked, takesAny, silent} {
		if s.plan(v).StateHash == hash {
			return v.state(), nil
		}
	}
	return "", refuse(errcode.PlanStateChanged, "the sign-ins of this host changed since the plan was made; plan again")
}

func (h registryLoginHandler) Apply(ctx context.Context, env core.Env, in RegistryLoginInput) (RegistryLogin, error) {
	s, err := h.prepare(ctx, env, in)
	if err != nil {
		return RegistryLogin{}, err
	}
	state, err := s.planned(ctx, env)
	if err != nil {
		return RegistryLogin{}, err
	}
	now := env.Clock.Now()
	l := registryauth.Login{Registry: s.registry, Username: s.user, Password: s.password, Tag: randomHex(32), State: state,
		SetAt: now, StateAt: now, AskedAt: now, UsableSince: now}
	before, after := signInDoc(s.former), signInDoc(&l)
	var former []byte
	if string(before.State) != "null" {
		former, _ = json.Marshal(s.former) //nolint:gosec // G117: what the undo puts back is the effect's secret, which the engine seals
	}
	resource, host := registryauth.LockPrefix+s.registry, h.k.signIns(env)
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true, Before: before, After: &after,
	}, former)
	if err != nil {
		return RegistryLogin{}, err
	}
	if err = host.Put(ctx, l); err == nil {
		err = host.Sync(ctx)
	}
	if err != nil {
		if back := host.TakeBack(ctx, l, s.former); back != nil {
			return RegistryLogin{}, errors.Join(err, back)
		}
		return RegistryLogin{}, errors.Join(err, env.Effects.Skipped(ctx, seq))
	}
	return RegistryLogin{Registry: s.registry, User: s.user, State: state, Replaced: s.former != nil}, env.Effects.Made(ctx, seq, resource, after)
}

func (h registryLoginHandler) Verify(ctx context.Context, env core.Env, in RegistryLoginInput, _ RegistryLogin) error {
	registry, err := checkRegistryLogin(in)
	if err != nil {
		return err
	}
	host := h.k.signIns(env)
	l, err := host.Get(ctx, registry)
	if err != nil {
		return err
	}
	if l == nil || l.Username != in.User || l.Password != in.Password {
		return fmt.Errorf("docker: the sign-in to %s is not stored", registry)
	}
	if err = host.InSync(ctx); err != nil {
		select {
		case <-ctx.Done():
		case <-time.After(registryFileWait):
		}
		err = host.InSync(ctx)
	}
	return err
}

// signInState is the state of a sign-in's effect: whose sign-in it is, and
// which one.
type signInState struct {
	Registry string `json:"registry"`
	User     string `json:"user"`
	Tag      string `json:"tag"`
}

// signInDoc is l's state. An unreadable sign-in is none: nobody can use it or
// put it back.
func signInDoc(l *registryauth.Login) core.StateDoc {
	if l == nil || l.State == registryauth.Unreadable {
		return core.StateDoc{State: json.RawMessage("null")}
	}
	b, _ := json.Marshal(signInState{l.Registry, l.Username, l.Tag})
	return core.StateDoc{State: b}
}

func (h registryLoginHandler) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	l, err := h.k.signIns(env).Get(ctx, strings.TrimPrefix(e.Resource, registryauth.LockPrefix))
	if err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Current: signInDoc(l), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// formerSignIn is the sign-in that the change of e replaced, nil when there was
// none.
func formerSignIn(ctx context.Context, env core.Env, e core.Effect) (*registryauth.Login, error) {
	if string(e.Before.State) == "null" {
		return nil, nil
	}
	var l registryauth.Login
	b, err := env.Effects.Secret(ctx, e.Seq)
	if err == nil {
		err = json.Unmarshal(b, &l)
	}
	if err != nil {
		return nil, core.Definite(errcode.Wrap(errcode.UndoConflict, err, "the sign-in that this change replaced is no longer kept; sign in again instead"))
	}
	return &l, nil
}

// UndoCheck refuses the undo of a sign-in that is no longer there, and of one
// whose former the engine has erased: it does so once another change took the
// registry's lock, and the undo of that change opens this one's again. Without
// a refusal the undo would stop half-way and keep the lock, and nobody could
// sign in to the registry or out of it.
func (h registryLoginHandler) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	for _, e := range effects {
		if e.State != core.EffectMade {
			continue
		}
		obs, err := h.Observe(ctx, env, e)
		if err != nil {
			return err
		}
		var now, made signInState
		if err := errors.Join(json.Unmarshal(obs.Current.State, &now), json.Unmarshal(e.Post.State, &made)); err != nil {
			return fmt.Errorf("docker: read the state of %s: %w", e.Resource, err)
		}
		if now.Tag != made.Tag {
			return refuse(errcode.UndoConflict, "the sign-in to %s is no longer the one that this change made", registryauth.Name(made.Registry))
		}
		if _, err := formerSignIn(ctx, env, e); err != nil {
			return err
		}
	}
	return nil
}

// Inverse puts the former sign-in back, without a question to its registry, or
// removes a first one. The row decides: when only the file cannot be written,
// the next Compose run does it.
func (h registryLoginHandler) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	host := h.k.signIns(env)
	former, err := formerSignIn(ctx, env, e)
	if err != nil {
		return core.InverseResult{}, err
	}
	if former == nil {
		return core.InverseResult{}, host.Remove(ctx, strings.TrimPrefix(e.Resource, registryauth.LockPrefix))
	}
	if former.State != registryauth.Refused {
		former.UsableSince = env.Clock.Now()
	}
	if err := host.Put(ctx, *former); err != nil {
		return core.InverseResult{}, err
	}
	if err := host.Sync(ctx); err != nil {
		env.Log.Warn("docker: the registry sign-ins could not be written for Compose", "error", err)
	}
	return core.InverseResult{}, nil
}
