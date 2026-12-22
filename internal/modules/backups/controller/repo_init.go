package controller

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/ext"
	"github.com/darkraise/darkpanel/internal/platform"
)

// The repository actions the controller runs: backups.repo.init with its
// controller steps backups.repo.secret and backups.repo.store, and
// backups.repo.adopt. The host step backups.repo.attach and the host read
// backups.repo.check are declared by the agent side (internal/modules/backups).

// RepoLockKey is the controller lock key of the repository actions.
const RepoLockKey = moduleID

const (
	adoptTimeout  = 5 * time.Minute
	passwordBytes = 32
)

var (
	refInit   = core.ActionRef{Name: moduleID + ".repo.init", Version: 1}
	refSecret = core.ActionRef{Name: moduleID + ".repo.secret", Version: 1}
	refStore  = core.ActionRef{Name: moduleID + ".repo.store", Version: 1}
	refAttach = core.ActionRef{Name: moduleID + ".repo.attach", Version: 1}
	refCheck  = core.ActionRef{Name: moduleID + ".repo.check", Version: 1}
)

// repoHostPattern is a host name a repository location can end in; the
// agent checks the same rule.
var repoHostPattern = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`) })

// dispatch is the controller's dispatcher, through which backups.repo.adopt
// checks a pasted password on the host. The module's controller
// contribution sets it: modules.All builds a new module value on every
// call, so the registry's actions and the contribution share no instance.
var dispatch struct {
	sync.Mutex
	d ext.Dispatcher
}

// UseDispatcher sets the dispatcher backups.repo.adopt calls.
func UseDispatcher(d ext.Dispatcher) {
	dispatch.Lock()
	defer dispatch.Unlock()
	dispatch.d = d
}

func dispatcher() (ext.Dispatcher, error) {
	dispatch.Lock()
	defer dispatch.Unlock()
	if dispatch.d == nil {
		return nil, errors.New("backups: the controller dispatcher is not set")
	}
	return dispatch.d, nil
}

// InitInput is the input of backups.repo.init.
type InitInput struct {
	HostID      string `json:"hostId"`
	Destination string `json:"destination"`
	// Existing uses the repository already at the host's location, opened
	// with the password the controller holds, instead of creating one.
	Existing bool `json:"existing,omitempty"`
}

// AdoptInput is the input of backups.repo.adopt: a recovery kit's password and
// its location. Without one the repository is where the controller has it.
type AdoptInput struct {
	HostID      string `json:"hostId"`
	Destination string `json:"destination"`
	Password    string `json:"password" secret:"true"`
	Location    string `json:"location,omitempty"`
}

// RepoRef names a host's repository at a destination.
type RepoRef struct {
	HostID      string `json:"hostId"`
	Destination string `json:"destination"`
	Location    string `json:"location"`
}

// Stored is the output of backups.repo.store. New says the step held a
// password the controller did not hold before.
type Stored struct {
	RepoRef
	New bool `json:"new"`
}

// SecretInput is the input of backups.repo.secret.
type SecretInput struct {
	HostID      string `json:"hostId"`
	Destination string `json:"destination"`
}

// RepoSecrets are what a host needs to open its repository: the
// repository password and the destination's secret.
type RepoSecrets struct {
	Password string `json:"password" secret:"true"`
	Secret   string `json:"secret" secret:"true"`
}

// StoreInput is the input of backups.repo.store. Attachment is the host's
// change that attached the repository.
type StoreInput struct {
	HostID             string `json:"hostId"`
	Destination        string `json:"destination"`
	Location           string `json:"location"`
	Attachment         string `json:"attachment"`
	CredentialsVersion int    `json:"credentialsVersion" jsonschema:"minimum=1"`
	Password           string `json:"password" secret:"true"`
}

func repoInitActions() []core.ActionDef {
	return []core.ActionDef{
		core.DefineComposite[InitInput, Kit](core.ActionSpec{
			Name: refInit.Name, Version: 1, Unwind: core.UnwindReverse, CompositeUndo: true, MinScope: core.ScopeAdmin, AdminRecord: true,
			Summary: "Create a host's backup repository at a destination, or use the one there; the completed change's output is the recovery kit, taken once.",
		}, initComposer{}),
		core.DefineInternalRead[SecretInput, RepoSecrets](core.ActionSpec{
			Name: refSecret.Name, Version: 1, Side: core.SideController, MinScope: core.ScopeAdmin, AdminRecord: true,
			Summary: "Read the repository password the controller holds for a host and destination, or a new one, and the destination's secret.",
		}, repoSecret),
		core.DefineMutating[StoreInput, Stored](core.ActionSpec{
			Name: refStore.Name, Version: 1, Class: core.ClassCompensable, Side: core.SideController, MinScope: core.ScopeAdmin, AdminRecord: true,
			LockKeys: []string{RepoLockKey},
			Summary:  "Hold a host repository's password on the controller once the host accepted it; a step of backups.repo.init only.",
		}, repoStore{}),
		core.DefineMutating[AdoptInput, RepoRef](core.ActionSpec{
			Name: moduleID + ".repo.adopt", Version: 1, Class: core.ClassCompensable, Side: core.SideController,
			MinScope: core.ScopeAdmin, AdminRecord: true, StepUp: true, ForwardOnly: true, Converges: true, LockKeys: []string{RepoLockKey},
			ApplyTimeout: adoptTimeout, LongRunning: true,
			Summary: "Hold a recovery kit's password for a host's existing repository once the host opened it, in place of a held one that fails; the host is given the destination's credentials, and one that does not have the repository then needs an init with the existing one.",
		}, repoAdopt{}),
	}
}

// hostRepo is a host's repository at a destination as the controller
// computes it: the destination and the location. That ends in the host's name,
// or in the one it had when the repository was made, if an admin set one up: a
// repository stays where it is, and a held password with it. Where the host
// says it is does not count.
type hostRepo struct {
	dest     row
	hostName string
	location string
	setUp    bool // an admin's setup of it stands
}

// invalidRepo refuses the field at path of a repository action's input.
func invalidRepo(path, msg string) error {
	return &errcode.Error{Code: errcode.InvalidInput, Detail: "the repository input is invalid",
		Fields: []errcode.FieldError{{Path: path, Message: msg}}}
}

func loadHostRepo(ctx context.Context, q querier, hostID, destID string) (hostRepo, error) {
	if hostID == "" {
		return hostRepo{}, invalidRepo("/hostId", "is required")
	}
	d, err := load(ctx, q, destID)
	if err != nil {
		return hostRepo{}, err
	}
	hr := hostRepo{dest: d}
	var location string
	err = q.QueryRowContext(ctx, `SELECT h.name, coalesce(p.location, ''), coalesce(`+stands+`, 0) FROM core_hosts h
		LEFT JOIN backups_repo_passwords p ON p.host_id = h.id AND p.destination_id = ? WHERE h.id = ?`, d.ID, hostID).
		Scan(&hr.hostName, &location, &hr.setUp)
	target := d.target()
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return hostRepo{}, errcode.New(errcode.NotFound, "no host "+hostID)
	case err != nil:
		return hostRepo{}, fmt.Errorf("backups: read host %s: %w", hostID, err)
	case target.holds(location):
		hr.location = target.Location(path.Base(location))
	case !repoHostPattern().MatchString(hr.hostName):
		return hostRepo{}, errcode.New(errcode.InvalidInput, "the host name "+hr.hostName+" cannot end a repository location")
	default:
		hr.location = target.Location(hr.hostName)
	}
	return hr, nil
}

func passwordAD(hostID, destID string) string {
	return "backups_repo_passwords.password_ct." + hostID + "." + destID
}

// heldPassword is the repository password the controller holds for the
// host and destination, if any.
func heldPassword(ctx context.Context, q querier, sealer core.Sealer, hostID, destID string) (string, bool, error) {
	var ct []byte
	err := q.QueryRowContext(ctx, `SELECT password_ct FROM backups_repo_passwords
		WHERE host_id = ? AND destination_id = ? AND password_ct IS NOT NULL`, hostID, destID).Scan(&ct)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("backups: read the repository password of %s at %s: %w", hostID, destID, err)
	}
	pw, err := sealer.Open(passwordAD(hostID, destID), ct)
	if err != nil {
		return "", false, fmt.Errorf("backups: open the repository password of %s at %s: %w", hostID, destID, err)
	}
	return string(pw), true, nil
}

// holdPassword stores password for the host and destination, whose host has the
// credentials version sent, and says whether the controller did not hold it
// before. A different one already held answers plan.state_changed, unless
// replace is set.
func holdPassword(ctx context.Context, tx *sql.Tx, sealer core.Sealer, hostID, destID, password string, sent int, replace bool) (bool, error) {
	held, ok, err := heldPassword(ctx, tx, sealer, hostID, destID)
	versions := `offered_version = max(offered_version, ?1), pushed_version = max(pushed_version, ?1)`
	switch {
	case err != nil:
		return false, err
	case ok && held != password && !replace:
		return false, core.Definite(errcode.New(errcode.PlanStateChanged,
			"the controller came to hold another password for this repository meanwhile"))
	case ok && held == password:
		_, err := tx.ExecContext(ctx, `UPDATE backups_repo_passwords SET `+versions+` WHERE host_id = ?2 AND destination_id = ?3`, sent, hostID, destID)
		return false, err
	}
	ct, err := sealer.Seal(passwordAD(hostID, destID), []byte(password))
	if err != nil {
		return false, fmt.Errorf("backups: seal the repository password: %w", err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO backups_repo_passwords (offered_version, pushed_version, host_id, destination_id, password_ct, host_name, state)
		VALUES (?1, ?1, ?2, ?3, ?4, coalesce((SELECT name FROM core_hosts WHERE id = ?2), ''), ?5)
		ON CONFLICT DO UPDATE SET password_ct = excluded.password_ct, `+versions+`, revision = revision + 1`, sent, hostID, destID, ct, repoMissing)
	if err != nil {
		return false, fmt.Errorf("backups: store the repository password: %w", err)
	}
	return true, nil
}

// destinationSecret is the secret a host needs to reach destination r.
func destinationSecret(sealer core.Sealer, r row) (string, error) {
	s, err := open(sealer, r)
	if err != nil {
		return "", err
	}
	key := map[string]string{KindS3: SecretS3Key, KindB2: SecretB2Key, KindSFTP: SecretSSHKey}[r.Kind]
	if s[key] == "" {
		return "", fmt.Errorf("backups: destination %s holds no %s", r.ID, key)
	}
	return s[key], nil
}

// newPassword is a 32-byte random repository password, base64url.
func newPassword() (string, error) {
	b := make([]byte, passwordBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("backups: generate a repository password: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// initComposer runs backups.repo.init: the secret step reads the password
// the controller holds or a new one, the host step attaches the repository,
// and the store step holds the password only after the host accepted it,
// so a failed init stores nothing and leaves backups.repo.adopt open.
type initComposer struct{}

func (initComposer) Steps(ctx context.Context, env core.Env, in InitInput) ([]core.Step, error) {
	hr, err := loadHostRepo(ctx, env.DB.Read(), in.HostID, in.Destination)
	if err != nil {
		return nil, err
	}
	attach := map[string]any{
		"destination": hr.dest.ID, "destinationName": hr.dest.Name, "target": hr.dest.target(), "location": hr.location,
		"credentialsVersion": hr.dest.Version, "existing": in.Existing, "resticVersion": platform.ToolPins["restic"].Version,
	}
	store := map[string]any{"hostId": in.HostID, "destination": hr.dest.ID, "location": hr.location,
		"credentialsVersion": hr.dest.Version}
	// The engine reads "${" anywhere in a template as a reference, so a
	// stored setting holding it could pull a secret into a field that is
	// not secret.
	for _, m := range []map[string]any{attach, store} {
		raw, err := json.Marshal(m)
		if err != nil {
			return nil, fmt.Errorf("backups: encode a step input: %w", err)
		}
		if strings.Contains(string(raw), "${") {
			return nil, errcode.New(errcode.InvalidInput, "the destination's settings hold the text ${, which a step input cannot carry")
		}
	}
	const password = "${steps.secret.output.password}" //nolint:gosec // G101: a reference to the secret step's output
	attach["password"], attach["secret"] = password, "${steps.secret.output.secret}"
	store["password"], store["attachment"] = password, "${steps.attach.output.attachment}"
	steps := []core.Step{
		{ID: "secret", Action: refSecret, Input: nil},
		{ID: "attach", Host: in.HostID, Action: refAttach, After: []string{"secret"}},
		{ID: "store", Action: refStore, After: []string{"attach"}},
	}
	for i, m := range []map[string]any{{"hostId": in.HostID, "destination": hr.dest.ID}, attach, store} {
		if steps[i].Input, err = json.Marshal(m); err != nil {
			return nil, fmt.Errorf("backups: encode a step input: %w", err)
		}
	}
	return steps, nil
}

// Output is the recovery kit. The step outputs it receives are redacted,
// so the password comes from the controller's own sealed row, which the
// store step wrote. An init that reused a password the controller already
// held leaves it out: the output is taken without step-up, and reading a
// held password again is backups.repo.reveal, which needs it.
func (initComposer) Output(ctx context.Context, env core.Env, _ InitInput, steps map[string]json.RawMessage) (Kit, error) {
	var stored Stored
	if err := json.Unmarshal(steps["store"], &stored); err != nil {
		return Kit{}, fmt.Errorf("backups: decode the init's store output: %w", err)
	}
	if stored.HostID == "" {
		return Kit{}, fmt.Errorf("backups: the init's store output %s names no host", steps["store"])
	}
	var attached struct {
		Location      string `json:"location"`
		ResticVersion string `json:"resticVersion"`
	}
	if err := json.Unmarshal(steps["attach"], &attached); err != nil {
		return Kit{}, fmt.Errorf("backups: decode the init's attach output: %w", err)
	}
	if attached.Location == "" {
		return Kit{}, fmt.Errorf("backups: the init's attach output %s names no location", steps["attach"])
	}
	pw, ok, err := heldPassword(ctx, env.DB.Read(), env.Sealer, stored.HostID, stored.Destination)
	if err != nil {
		return Kit{}, err
	}
	if !ok {
		return Kit{}, fmt.Errorf("backups: the controller holds no password for %s at %s", stored.HostID, stored.Destination)
	}
	d, err := load(ctx, env.DB.Read(), stored.Destination)
	if err != nil {
		return Kit{}, err
	}
	if !stored.New {
		pw = ""
	}
	return KitOf(d.target(), attached.Location, pw, attached.ResticVersion), nil
}

func repoSecret(ctx context.Context, env core.Env, in SecretInput) (core.Revealed[RepoSecrets], error) {
	hr, err := loadHostRepo(ctx, env.DB.Read(), in.HostID, in.Destination)
	if err != nil {
		return core.Revealed[RepoSecrets]{}, err
	}
	secret, err := destinationSecret(env.Sealer, hr.dest)
	if err != nil {
		return core.Revealed[RepoSecrets]{}, err
	}
	pw, ok, err := heldPassword(ctx, env.DB.Read(), env.Sealer, in.HostID, hr.dest.ID)
	if err == nil && !ok {
		pw, err = newPassword()
	}
	if err != nil {
		return core.Revealed[RepoSecrets]{}, err
	}
	return core.Revealed[RepoSecrets]{Identity: "repository secrets of " + hr.location,
		Value: RepoSecrets{Password: pw, Secret: secret}}, nil
}

// repoStore is backups.repo.store. It journals no effect: undoing an init
// keeps the password, as backups.repo.forget does (spec 2.2), so a later
// re-attach needs no paste, and undoing this step changes nothing.
type repoStore struct{}

func storeOutsideInit(env core.Env) error {
	if env.Call.ParentAction != refInit.Name {
		return errcode.New(errcode.Forbidden, refStore.Name+" runs only as a step of "+refInit.Name)
	}
	return nil
}

func (in StoreInput) check(env core.Env) error {
	if err := storeOutsideInit(env); err != nil {
		return err
	}
	if in.Password == "" {
		return invalidRepo("/password", "is required")
	}
	if in.Attachment == "" || len(in.Attachment) > maxAttachment {
		return errcode.New(errcode.InvalidInput,
			fmt.Sprintf("the host did not answer with the id of the change that attached the repository, of 1 to %d characters", maxAttachment))
	}
	return nil
}

func (repoStore) Plan(ctx context.Context, env core.Env, in StoreInput) (core.PlanOutcome, error) {
	if err := in.check(env); err != nil {
		return core.PlanOutcome{}, err
	}
	if _, err := loadHostRepo(ctx, env.DB.Read(), in.HostID, in.Destination); err != nil {
		return core.PlanOutcome{}, err
	}
	was, err := recorded(ctx, env.DB.Read(), in.HostID, in.Destination)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	return core.PlanOutcome{
		Diff:   []core.DiffLine{{Op: "+", Text: "the controller holds the password of the repository " + in.Location}},
		Guards: []core.Guard{}, StateHash: "repository password of " + in.HostID + " at " + in.Destination + ", " + was,
	}, nil
}

// recorded is what the controller has recorded of the repository of hostID at
// destination destID, all of which the store step writes over.
func recorded(ctx context.Context, q querier, hostID, destID string) (string, error) {
	var held bool
	var location, attachment, state, setUpBy string
	err := q.QueryRowContext(ctx, `SELECT password_ct IS NOT NULL, location, attachment, state, set_up_by FROM backups_repo_passwords
		WHERE host_id = ? AND destination_id = ?`, hostID, destID).Scan(&held, &location, &attachment, &state, &setUpBy)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "none recorded", nil
	case err != nil:
		return "", fmt.Errorf("backups: read the repository of %s at %s: %w", hostID, destID, err)
	}
	return fmt.Sprintf("held %t at %q, %s as %q, set up by %q", held, location, state, attachment, setUpBy), nil
}

func (repoStore) Apply(ctx context.Context, env core.Env, in StoreInput) (Stored, error) {
	if err := in.check(env); err != nil {
		return Stored{}, core.Definite(err)
	}
	var created bool
	err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		hr, err := loadHostRepo(ctx, tx, in.HostID, in.Destination)
		if err != nil {
			return core.Definite(err)
		}
		if !strings.HasPrefix(in.Location, hr.dest.location()+"/") {
			return core.Definite(errcode.New(errcode.PlanStateChanged, "destination "+hr.dest.Name+" moved since the repository was planned"))
		}
		created, err = holdPassword(ctx, tx, env.Sealer, in.HostID, in.Destination, in.Password, in.CredentialsVersion, false)
		if err != nil {
			return err
		}
		return setRepo(ctx, tx, in.HostID, in.Destination, in.Location, in.Attachment, env.Call.ParentChangeID)
	})
	return Stored{RepoRef: RepoRef{HostID: in.HostID, Destination: in.Destination, Location: in.Location}, New: created}, err
}

func (repoStore) Verify(ctx context.Context, env core.Env, in StoreInput, _ Stored) error {
	return verifyHeld(ctx, env, in.HostID, in.Destination, in.Password)
}

// Observe and Inverse are never called: the store journals no effect.
func (repoStore) Observe(_ context.Context, _ core.Env, e core.Effect) (core.Observation, error) {
	return core.Observation{Resource: e.Resource}, nil
}

func (repoStore) Inverse(context.Context, core.Env, core.Effect) (core.InverseResult, error) {
	return core.InverseResult{}, nil
}

func verifyHeld(ctx context.Context, env core.Env, hostID, destID, password string) error {
	held, ok, err := heldPassword(ctx, env.DB.Read(), env.Sealer, hostID, destID)
	switch {
	case err != nil:
		return err
	case !ok || held != password:
		return fmt.Errorf("backups: the controller does not hold the password of %s at %s", hostID, destID)
	}
	return nil
}

// repoAdopt is backups.repo.adopt: the core refuses a secret field in a
// composite's input, so the pasted password is checked on the host through
// the dispatcher and held only when the host opened the repository with it.
type repoAdopt struct{}

// adoption is the repository an adopt is for.
type adoption struct {
	hostRepo
	attached   bool // the host has the repository, as attachment
	attachment string
	recorded   string // where the controller had it, or looks for it
	// replaces says that the controller holds another password, which the
	// pasted one takes the place of.
	replaces bool
	givenUp  string // when the host was last told to give it up
}

// hash is the state hash of a plan made for a, of host hostID.
func (a adoption) hash(hostID string) string {
	return fmt.Sprintf("password of %s at %s: repository %s, recorded at %s, attached %t as %q, set up %t, given up at %q, replaces %t",
		hostID, a.dest.ID, a.location, a.recorded, a.attached, a.attachment, a.setUp, a.givenUp, a.replaces)
}

// check refuses while the host has the repository as an admin set it up, with
// a password the controller holds. It asks the host, since the controller
// learns only a while later that a host no longer has a repository. Where the
// repository is the admin says, from its kit, or the controller: what the host
// says of that is not recorded, but the admin has to settle the difference.
func (repoAdopt) check(ctx context.Context, env core.Env, in AdoptInput) (adoption, error) {
	q := env.DB.Read()
	hr, err := loadHostRepo(ctx, q, in.HostID, in.Destination)
	if err != nil {
		return adoption{}, err
	}
	if in.Password == "" {
		return adoption{}, invalidRepo("/password", "is required")
	}
	target := hr.dest.target()
	a := adoption{hostRepo: hr, recorded: hr.location}
	if in.Location != "" {
		if !target.holds(in.Location) {
			return adoption{}, invalidRepo("/location", "is not a host's repository at destination "+hr.dest.Name)
		}
		a.location = target.Location(path.Base(in.Location))
	}
	held, ok, err := heldPassword(ctx, q, env.Sealer, in.HostID, hr.dest.ID)
	if err != nil {
		return adoption{}, err
	}
	a.replaces = ok && held != in.Password
	if err := q.QueryRowContext(ctx, `SELECT coalesce(max(at), '') FROM backups_given_up WHERE host_id = ? AND destination_id = ?`,
		in.HostID, hr.dest.ID).Scan(&a.givenUp); err != nil {
		return adoption{}, fmt.Errorf("backups: read whether %s gave its repository up: %w", in.HostID, err)
	}
	d, err := dispatcher()
	if err != nil {
		return adoption{}, err
	}
	// The engine plans again at apply, and every other change waits for that.
	rctx, cancel := context.WithTimeout(ctx, watchTimeout)
	defer cancel()
	raw, err := d.Read(rctx, env.Principal, in.HostID, refRepoList, json.RawMessage(`{}`))
	if err != nil {
		return adoption{}, err
	}
	list, err := readRepoList(raw)
	if err != nil {
		return adoption{}, fmt.Errorf("backups: read the repositories of %s: %w", in.HostID, err)
	}
	for _, r := range list.Repos {
		if r.Destination != hr.dest.ID {
			continue
		}
		a.attached, a.attachment = true, r.Attachment
		switch {
		case a.setUp:
			return adoption{}, invalidRepo("/password", "the controller already holds this repository's password; to replace it, forget the repository on "+
				hr.hostName+" first")
		case !target.holds(r.Location):
			return adoption{}, errcode.New(errcode.PlanStateChanged, "the repository of "+hr.hostName+" is not where destination "+
				hr.dest.Name+" is; if the destination was moved after the backup this controller was restored from, move it there again first")
		case path.Base(r.Location) != path.Base(a.location):
			then := "enter the password and the location that its recovery kit names"
			if in.Location != "" {
				then = "to use the one at this location, forget that one on the host first"
			}
			return adoption{}, invalidRepo("/location", fmt.Sprintf("%s says that its repository is the one named %s, not %s; %s",
				hr.hostName, path.Base(r.Location), path.Base(a.location), then))
		}
	}
	return a, nil
}

func (h repoAdopt) Plan(ctx context.Context, env core.Env, in AdoptInput) (core.PlanOutcome, error) {
	a, err := h.check(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{{Op: " ", Text: "check the pasted password on " + a.hostName + " with restic cat config at " + a.location}}
	if a.location != a.recorded {
		diff = append(diff, core.DiffLine{Op: "-", Text: "the controller looks for the repository at " + a.recorded})
	}
	if a.replaces {
		diff = append(diff, core.DiffLine{Op: "-", Text: "the password the controller holds for it now; keep that one while it still opens the repository"})
	}
	return core.PlanOutcome{
		Diff: append(diff, core.DiffLine{Op: "+", Text: "the controller holds the pasted password of the repository " + a.location},
			core.DiffLine{Op: "+", Text: a.hostName + " is given the credentials of destination " + a.dest.Name + ", now and whenever they change"}),
		Guards: []core.Guard{}, StateHash: a.hash(in.HostID),
	}, nil
}

func (h repoAdopt) Apply(ctx context.Context, env core.Env, in AdoptInput) (RepoRef, error) {
	a, err := h.check(ctx, env, in)
	if err != nil {
		return RepoRef{}, core.Definite(err)
	}
	// The host can answer otherwise than it did when the engine asked.
	planned, err := plannedHash(ctx, env.DB.Read(), env.ChangeID)
	if err != nil {
		return RepoRef{}, core.Definite(err)
	}
	if a.hash(in.HostID) != planned {
		return RepoRef{}, core.Definite(errcode.New(errcode.PlanStateChanged,
			"the repository of "+a.hostName+" at destination "+a.dest.Name+" changed since the plan was made; plan again"))
	}
	d, err := dispatcher()
	if err != nil {
		return RepoRef{}, core.Definite(err)
	}
	secret, err := destinationSecret(env.Sealer, a.dest)
	if err != nil {
		return RepoRef{}, core.Definite(err)
	}
	check, err := json.Marshal(map[string]any{"destination": a.dest.ID, "target": a.dest.target(), "location": a.location,
		"password": in.Password, "secrets": secret})
	if err != nil {
		return RepoRef{}, core.Definite(fmt.Errorf("backups: encode the check: %w", err))
	}
	if _, err := d.ReadInternal(ctx, env.Principal, in.HostID, refCheck, check); err != nil {
		return RepoRef{}, core.Definite(err)
	}
	err = env.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := holdPassword(ctx, tx, env.Sealer, in.HostID, a.dest.ID, in.Password, 0, a.replaces); err != nil {
			return err
		}
		return setRepo(ctx, tx, in.HostID, a.dest.ID, a.location, a.attachment, env.ChangeID)
	})
	return RepoRef{HostID: in.HostID, Destination: a.dest.ID, Location: a.location}, err
}

func (repoAdopt) Verify(ctx context.Context, env core.Env, in AdoptInput, _ RepoRef) error {
	return verifyHeld(ctx, env, in.HostID, in.Destination, in.Password)
}
