package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/modules/backups/controller"
	"github.com/darkraise/darkpanel/internal/platform"
)

// LockKey is the lock key of every repository and plan change on a host.
const LockKey = ID

const (
	timeFormat       = "2006-01-02T15:04:05.000000000Z"
	repoEffectPrefix = ID + ".repo:"
	attachTimeout    = 15 * time.Minute
)

// hostNamePattern is a host name as a repository location's last segment.
var hostNamePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// AttachInput is the input of backups.repo.attach, a step of
// backups.repo.init: the controller's secret step fills Password and Secret.
type AttachInput struct {
	Destination        string            `json:"destination"`
	DestinationName    string            `json:"destinationName"`
	Target             controller.Target `json:"target"`
	Location           string            `json:"location"`
	CredentialsVersion int               `json:"credentialsVersion" jsonschema:"minimum=1"`
	Existing           bool              `json:"existing,omitempty"`
	// ResticVersion is the restic version the init's plan named; a host
	// pinning another one refuses, so the recovery kit names the version
	// that made the repository.
	ResticVersion string `json:"resticVersion,omitempty"`
	Password      string `json:"password" secret:"true"`
	Secret        string `json:"secret" secret:"true"`
}

// Repo is a repository of this host as reads and attach answer it; it never
// holds a secret. Attachment is the id of the change that attached it.
type Repo struct {
	Destination        string    `json:"destination"`
	DestinationName    string    `json:"destinationName"`
	Kind               string    `json:"kind"`
	Location           string    `json:"location"`
	Attachment         string    `json:"attachment"`
	CredentialsVersion int       `json:"credentialsVersion"`
	ResticVersion      string    `json:"resticVersion"`
	CreatedAt          time.Time `json:"createdAt"`
}

// CheckInput is the input of backups.repo.check.
type CheckInput struct {
	Destination string            `json:"destination"`
	Target      controller.Target `json:"target"`
	Location    string            `json:"location"`
	Password    string            `json:"password" secret:"true"`
	Secrets     string            `json:"secrets" secret:"true"`
}

// CheckResult is the answer of backups.repo.check.
type CheckResult struct {
	Location string `json:"location"`
}

// RepoInput names a repository of this host by its destination.
type RepoInput struct {
	Destination string `json:"destination"`
}

func resticVersion() string { return platform.ToolPins["restic"].Version }

func passwordAD(dest string) string { return "backups_repos.password_ct." + dest }
func secretAD(dest string) string   { return "backups_repos.secret_ct." + dest }

// repoRow is a stored repository.
type repoRow struct {
	Destination, DestinationName, Location, Attachment string
	Target                                             controller.Target
	CredentialsVersion                                 int
	PasswordCT, SecretCT                               []byte
	CreatedAt                                          time.Time
}

func (r repoRow) view() Repo {
	return Repo{Destination: r.Destination, DestinationName: r.DestinationName, Kind: r.Target.Kind, Location: r.Location,
		Attachment: r.Attachment, CredentialsVersion: r.CredentialsVersion, ResticVersion: resticVersion(), CreatedAt: r.CreatedAt}
}

// hostName is the host name the repository was created under: its
// location's last segment.
func (r repoRow) hostName() string { return path.Base(r.Location) }

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// LostWithData names the repositories whose passwords go with the databases.
func (module) LostWithData(ctx context.Context, agent, controllerDB *sql.DB) ([]string, error) {
	var out []string
	if agent != nil {
		if err := eachText(ctx, agent, `SELECT location FROM backups_repos ORDER BY location`, func(at string) error {
			out = append(out, "delete this host's password of the backup repository "+at)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("backups: read the repositories: %w", err)
		}
	}
	if controllerDB != nil {
		hosts, err := controller.PasswordsOf(ctx, controllerDB)
		if err != nil {
			return out, err
		}
		if len(hosts) > 0 {
			out = append(out, "delete the controller's passwords of the backup repositories of "+strings.Join(hosts, ", "))
		}
	}
	if len(out) > 0 {
		out = append(out, "without its recovery kit or another copy of its password nobody can open a backup repository again: save the kits first, or use --keep-data")
	}
	return out, nil
}

func loadRepo(ctx context.Context, q querier, dest string) (repoRow, error) {
	var r repoRow
	var target, created string
	err := q.QueryRowContext(ctx, `SELECT destination_id, destination_name, location, attachment, target_json, credentials_version,
		password_ct, secret_ct, created_at FROM backups_repos WHERE destination_id = ?`, dest).
		Scan(&r.Destination, &r.DestinationName, &r.Location, &r.Attachment, &target, &r.CredentialsVersion, &r.PasswordCT, &r.SecretCT, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return repoRow{}, errcode.New(errcode.NotFound, "this host has no repository at destination "+dest)
	}
	if err != nil {
		return repoRow{}, fmt.Errorf("backups: read repository %s: %w", dest, err)
	}
	if err := json.Unmarshal([]byte(target), &r.Target); err != nil {
		return repoRow{}, fmt.Errorf("backups: read repository %s: %w", dest, err)
	}
	if r.CreatedAt, err = time.Parse(timeFormat, created); err != nil {
		return repoRow{}, fmt.Errorf("backups: read repository %s: %w", dest, err)
	}
	return r, nil
}

// planUsers are the plans that back up into the repository at dest.
func planUsers(ctx context.Context, q querier, dest string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT slug FROM backups_plans WHERE repo = ? ORDER BY slug`, dest)
	if err != nil {
		return nil, fmt.Errorf("backups: read the plans of repository %s: %w", dest, err)
	}
	defer func() { _ = rows.Close() }()
	var slugs []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		slugs = append(slugs, s)
	}
	return slugs, rows.Err()
}

func repoInUse(dest string, plans []string) error {
	return errcode.New(errcode.BackupsRepoInUse,
		fmt.Sprintf("the repository at destination %s is used by the plans %s", dest, strings.Join(plans, ", ")))
}

// checkTarget refuses a location that is not the target's location for a
// host name.
func checkTarget(t controller.Target, location string) error {
	if err := t.Check(); err != nil {
		return err
	}
	base := t.Base()
	if base == "" || !strings.HasPrefix(location, base+"/") || !hostNamePattern.MatchString(strings.TrimPrefix(location, base+"/")) {
		return errcode.New(errcode.InvalidInput, "the location is not a host's repository at the destination")
	}
	return nil
}

func repoActions() []core.ActionDef {
	return []core.ActionDef{
		core.DefineMutating[AttachInput, Repo](core.ActionSpec{
			Name: ID + ".repo.attach", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent, MinScope: core.ScopeAdmin, AdminRecord: true,
			LockKeys: []string{LockKey}, ApplyTimeout: attachTimeout, LongRunning: true,
			Summary: "Record a repository at a destination on this host, creating it with restic init unless it exists; a step of backups.repo.init.",
		}, repoAttach{}),
		core.DefineInternalRead[CheckInput, CheckResult](core.ActionSpec{
			Name: ID + ".repo.check", Version: 1, Side: core.SideAgent, MinScope: core.ScopeAdmin, AdminRecord: true,
			Summary: "Check that a password opens the repository at a location, with restic cat config; writes nothing.",
		}, repoCheck),
		core.DefineMutating[RepoInput, Repo](core.ActionSpec{
			Name: ID + ".repo.forget", Version: 1, Class: core.ClassIrreversible, Side: core.SideAgent, MinScope: core.ScopeAdmin, AdminRecord: true,
			LockKeys: []string{LockKey}, Planned: controller.ForgetPlanned, Sent: controller.ForgetSent,
			Summary: "Remove Darkpanel's record and secrets of a repository on this host; the repository's data is never deleted.",
		}, repoForget{}),
		core.DefineReveal[RepoInput, controller.RevealedKit](core.ActionSpec{
			Name: ID + ".repo.reveal", Version: 1, Side: core.SideAgent, MinScope: core.ScopeAdmin, AdminRecord: true, StepUp: true,
			Relay:   controller.RelayKit,
			Summary: "Show a repository's recovery kit: its location, password, restic version and restore command.",
		}, repoReveal),
		core.DefineMutating[CredentialsInput, Repo](core.ActionSpec{
			Name: ID + ".repo.credentials", Version: 1, Class: core.ClassCompensable, Side: core.SideAgent, MinScope: core.ScopeAdmin, AdminRecord: true,
			ForwardOnly: true, Converges: true, LockKeys: []string{LockKey},
			Summary: "Replace the destination credentials a repository on this host uses with a newer version; never undone.",
		}, repoCredentials{}),
		core.DefineRead[controller.NoInput, RepoList](core.ActionSpec{
			Name: ID + ".repo.list", Version: 1, Side: core.SideAgent, MinScope: core.ScopeRead,
			Summary: "List this host's backup repositories; their locations only for an admin of the host.",
		}, repoList{}),
	}
}

// opened are a stored repository's secrets.
func opened(env core.Env, r repoRow) (password, secret string, err error) {
	pw, err := env.Sealer.Open(passwordAD(r.Destination), r.PasswordCT)
	if err != nil {
		return "", "", fmt.Errorf("backups: open the password of repository %s: %w", r.Destination, err)
	}
	s, err := env.Sealer.Open(secretAD(r.Destination), r.SecretCT)
	if err != nil {
		return "", "", fmt.Errorf("backups: open the secret of repository %s: %w", r.Destination, err)
	}
	return string(pw), string(s), nil
}

type repoAttach struct{}

func (in AttachInput) check() error {
	var fs []errcode.FieldError
	if in.Destination == "" {
		fs = append(fs, errcode.FieldError{Path: "/destination", Message: "is required"})
	}
	if checkTarget(in.Target, in.Location) != nil {
		fs = append(fs, errcode.FieldError{Path: "/location", Message: "is not a host's repository at the destination"})
	}
	if in.Password == "" {
		fs = append(fs, errcode.FieldError{Path: "/password", Message: "is required"})
	}
	if in.Secret == "" {
		fs = append(fs, errcode.FieldError{Path: "/secret", Message: "is required"})
	}
	if len(fs) > 0 {
		return &errcode.Error{Code: errcode.InvalidInput, Detail: "the repository input is invalid", Fields: fs}
	}
	return nil
}

// attachOutsideInit refuses an attach that is not a step of
// backups.repo.init: only init holds the password on the controller once
// the host accepted it, so a direct attach would seal a password the
// controller never holds.
func attachOutsideInit(env core.Env) error {
	if env.Call.ParentAction != ID+".repo.init" {
		return errcode.New(errcode.Forbidden, ID+".repo.attach runs only as a step of "+ID+".repo.init")
	}
	return nil
}

func (repoAttach) Plan(ctx context.Context, env core.Env, in AttachInput) (core.PlanOutcome, error) {
	if err := attachOutsideInit(env); err != nil {
		return core.PlanOutcome{}, err
	}
	if err := in.check(); err != nil {
		return core.PlanOutcome{}, err
	}
	if _, err := loadRepo(ctx, env.DB.Read(), in.Destination); err == nil {
		return core.PlanOutcome{}, errcode.New(errcode.BackupsRepoExists, "this host already has a repository at "+in.DestinationName)
	} else if errcode.From(err).Code != errcode.NotFound {
		return core.PlanOutcome{}, err
	}
	how := "create it with restic init (restic " + resticVersion() + ")"
	if in.Existing {
		how = "use the existing repository there, opened with the held password"
	}
	return core.PlanOutcome{
		Diff: []core.DiffLine{
			{Op: "+", Text: "repository " + in.Location + " at " + in.DestinationName + ": " + how},
			{Op: " ", Text: "undone by forgetting the repository; its data stays at the destination"},
		},
		Guards: []core.Guard{}, StateHash: "no repository at " + in.Destination,
	}, nil
}

// openTimeout bounds a try to open the repository of a setup. restic repeats
// for 15 minutes what no repetition cures, such as a certificate that the host
// does not trust or a bucket that is not there. Tests shorten it.
var openTimeout = time.Minute

// retried is what restic prints before the reason of a call that it repeats.
var retried = lazyregexp.New(`(?m)^.* returned error, retrying after [^:\n]*: `)

// openRepo reads the repository's config, and with it whether the destination
// takes the credentials and the password opens the repository.
func openRepo(ctx context.Context, rc resticCtx, within time.Duration) error {
	octx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	_, err := resticRun(octx, rc, "cat", "config", "--no-lock")
	if err == nil || ctx.Err() != nil || octx.Err() == nil {
		return err
	}
	var cut *resticCut
	if errors.As(err, &cut) {
		return rc.exit(-1, retried.ReplaceAllString(cut.Stderr, ""))
	}
	return errcode.New(errcode.BackupsResticFailed, "it gave no answer within "+within.String())
}

func (repoAttach) Apply(ctx context.Context, env core.Env, in AttachInput) (Repo, error) {
	if err := attachOutsideInit(env); err != nil {
		return Repo{}, core.Definite(err)
	}
	if err := in.check(); err != nil {
		return Repo{}, core.Definite(err)
	}
	if in.ResticVersion != "" && in.ResticVersion != resticVersion() {
		return Repo{}, core.Definite(errcode.New(errcode.PlanStateChanged,
			"this host pins restic "+resticVersion()+", not the planned "+in.ResticVersion))
	}
	rc, err := newResticCtx(ctx, env, in.Target, in.Location, in.Password, in.Secret)
	if err != nil {
		return Repo{}, err
	}
	secrets := []string{in.Password, in.Secret, rc.env["AWS_ACCESS_KEY_ID"]}
	err = openRepo(ctx, rc, openTimeout)
	switch {
	case in.Existing && err == nil:
	case in.Existing && wrongPassword(err):
		return Repo{}, core.Definite(errcode.New(errcode.BackupsWrongPassword,
			"the password does not open the repository named "+path.Base(in.Location)+" at "+in.DestinationName))
	case in.Existing && noRepository(err):
		return Repo{}, core.Definite(errcode.New(errcode.NotFound, "there is no repository named "+path.Base(in.Location)+" at "+in.DestinationName))
	case err == nil || wrongPassword(err):
		return Repo{}, core.Definite(errcode.New(errcode.BackupsRepoExists, "a repository of this host already exists at "+in.DestinationName))
	case noRepository(err):
		if _, err := resticRun(ctx, rc, "init"); err != nil {
			return Repo{}, resticFailure("make the repository", err, secrets)
		}
	default:
		return Repo{}, resticFailure("open the destination", err, secrets)
	}
	r := repoRow{Destination: in.Destination, DestinationName: in.DestinationName, Location: in.Location, Attachment: env.ChangeID,
		Target: in.Target, CredentialsVersion: in.CredentialsVersion, CreatedAt: env.Clock.Now().UTC()}
	if r.PasswordCT, err = env.Sealer.Seal(passwordAD(r.Destination), []byte(in.Password)); err != nil {
		return Repo{}, fmt.Errorf("backups: seal the repository password: %w", err)
	}
	if r.SecretCT, err = env.Sealer.Seal(secretAD(r.Destination), []byte(in.Secret)); err != nil {
		return Repo{}, fmt.Errorf("backups: seal the destination secret: %w", err)
	}
	if err := storeRepo(ctx, env, r); err != nil {
		return Repo{}, err
	}
	if in.Existing {
		measure(ctx, env.DB, env.Clock, rc, r.Destination, secrets, attachMeasureTimeout)
	}
	return r.view(), nil
}

func (repoAttach) Verify(ctx context.Context, env core.Env, in AttachInput, _ Repo) error {
	r, err := loadRepo(ctx, env.DB.Read(), in.Destination)
	if err != nil {
		return err
	}
	if r.Location != in.Location {
		return fmt.Errorf("backups: repository %s records %s, not %s", in.Destination, r.Location, in.Location)
	}
	return nil
}

func (repoAttach) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	dest := strings.TrimPrefix(e.Resource, repoEffectPrefix)
	obs := core.Observation{Resource: e.Resource, Matches: 1, Exclusive: true}
	r, err := loadRepo(ctx, env.DB.Read(), dest)
	switch {
	case errcode.From(err).Code == errcode.NotFound:
		obs.Current = repoDoc(nil)
	case err != nil:
		return core.Observation{}, err
	default:
		obs.Current = repoDoc(&r)
	}
	return obs, nil
}

// Inverse forgets the attached repository, as backups.repo.forget does.
func (repoAttach) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	dest := strings.TrimPrefix(e.Resource, repoEffectPrefix)
	return core.InverseResult{}, env.DB.Write(ctx, func(tx *sql.Tx) error { return deleteRepo(ctx, tx, dest) })
}

// repoDoc is a repository's effect state: its record without secrets.
func repoDoc(r *repoRow) core.StateDoc {
	if r == nil {
		return core.StateDoc{State: json.RawMessage("null")}
	}
	b, _ := json.Marshal(map[string]any{"location": r.Location, "credentialsVersion": r.CredentialsVersion}) // always marshals
	return core.StateDoc{State: b}
}

// storeRepo records the effect of attaching r and stores it.
func storeRepo(ctx context.Context, env core.Env, r repoRow) error {
	after := repoDoc(&r)
	resource := repoEffectPrefix + r.Destination
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true,
		Before: repoDoc(nil), After: &after,
	}, nil)
	if err != nil {
		return err
	}
	target, err := json.Marshal(r.Target)
	if err != nil {
		return fmt.Errorf("backups: encode the repository target: %w", err)
	}
	err = env.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := loadRepo(ctx, tx, r.Destination); err == nil {
			return core.Definite(errcode.New(errcode.PlanStateChanged, "a repository at "+r.DestinationName+" appeared meanwhile"))
		} else if errcode.From(err).Code != errcode.NotFound {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO backups_repos (destination_id, destination_name, location, attachment, target_json,
			credentials_version, password_ct, secret_ct, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.Destination, r.DestinationName, r.Location, r.Attachment, string(target), r.CredentialsVersion, r.PasswordCT, r.SecretCT,
			r.CreatedAt.Format(timeFormat))
		if err != nil {
			return fmt.Errorf("backups: store the repository: %w", err)
		}
		return nil
	})
	if err != nil {
		if core.IsDefinite(err) {
			if serr := env.Effects.Skipped(ctx, seq); serr != nil {
				return errors.Join(err, serr)
			}
		}
		return err
	}
	return env.Effects.Made(ctx, seq, resource, after)
}

// deleteRepo removes the record and secrets of the repository at dest and
// keeps its attachment among the forgotten ones; it is refused while a plan
// uses it. A missing record is already forgotten.
func deleteRepo(ctx context.Context, tx *sql.Tx, dest string) error {
	plans, err := planUsers(ctx, tx, dest)
	if err != nil {
		return err
	}
	if len(plans) > 0 {
		return core.Definite(repoInUse(dest, plans))
	}
	for _, q := range []string{
		`INSERT INTO backups_repos_forgotten (attachment) SELECT attachment FROM backups_repos WHERE destination_id = ?`,
		`DELETE FROM backups_repos WHERE destination_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, dest); err != nil {
			return fmt.Errorf("backups: forget repository %s: %w", dest, err)
		}
	}
	return nil
}

func repoCheck(ctx context.Context, env core.Env, in CheckInput) (core.Revealed[CheckResult], error) {
	if err := checkTarget(in.Target, in.Location); err != nil {
		return core.Revealed[CheckResult]{}, err
	}
	if in.Password == "" || in.Secrets == "" {
		return core.Revealed[CheckResult]{}, errcode.New(errcode.InvalidInput, "the password and the destination's secret are required")
	}
	rc, err := newResticCtx(ctx, env, in.Target, in.Location, in.Password, in.Secrets)
	if err != nil {
		return core.Revealed[CheckResult]{}, err
	}
	err = openRepo(ctx, rc, openTimeout)
	switch {
	case err == nil:
	case wrongPassword(err):
		return core.Revealed[CheckResult]{}, errcode.New(errcode.BackupsWrongPassword,
			"the password does not open the repository named "+path.Base(in.Location)+" at the destination")
	case noRepository(err):
		return core.Revealed[CheckResult]{}, errcode.New(errcode.NotFound, "there is no repository named "+path.Base(in.Location)+" at the destination")
	default:
		return core.Revealed[CheckResult]{}, resticFailure("open the destination", err, []string{in.Password, in.Secrets, rc.env["AWS_ACCESS_KEY_ID"]})
	}
	return core.Revealed[CheckResult]{Identity: "password check of the repository " + in.Location,
		Value: CheckResult{Location: in.Location}}, nil
}

type repoForget struct{}

func (repoForget) Plan(ctx context.Context, env core.Env, in RepoInput) (core.PlanOutcome, error) {
	r, err := loadRepo(ctx, env.DB.Read(), in.Destination)
	if errcode.From(err).Code == errcode.NotFound {
		return core.PlanOutcome{}, errcode.New(errcode.NotFound, "this host has no repository at destination "+in.Destination+" to forget; "+
			"to send the host none of the destination's credentials from now on all the same, name it in withhold of backups.destination.update")
	}
	if err != nil {
		return core.PlanOutcome{}, err
	}
	plans, err := planUsers(ctx, env.DB.Read(), in.Destination)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	if len(plans) > 0 {
		return core.PlanOutcome{}, repoInUse(in.Destination, plans)
	}
	return core.PlanOutcome{
		Diff: []core.DiffLine{
			{Op: "-", Text: "Darkpanel's record and secrets of the repository " + r.Location},
			{Op: " ", Text: "the repository's data at " + r.DestinationName + " is never deleted"},
			{Op: " ", Text: "the controller keeps the password it holds for it; if it holds none, save the recovery kit first"},
		},
		Guards: []core.Guard{}, StateHash: "repository " + r.Location + " attached by " + r.Attachment, Confirmation: r.hostName(),
	}, nil
}

func (repoForget) Apply(ctx context.Context, env core.Env, in RepoInput) (Repo, error) {
	var out Repo
	err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		r, err := loadRepo(ctx, tx, in.Destination)
		if err != nil {
			return core.Definite(err)
		}
		out = r.view()
		return deleteRepo(ctx, tx, in.Destination)
	})
	return out, err
}

func (repoForget) Verify(ctx context.Context, env core.Env, in RepoInput, _ Repo) error {
	_, err := loadRepo(ctx, env.DB.Read(), in.Destination)
	switch {
	case errcode.From(err).Code == errcode.NotFound:
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf("backups: repository %s is still recorded", in.Destination)
}

func repoReveal(ctx context.Context, env core.Env, in RepoInput) (core.Revealed[controller.RevealedKit], error) {
	r, err := loadRepo(ctx, env.DB.Read(), in.Destination)
	if err != nil {
		return core.Revealed[controller.RevealedKit]{}, err
	}
	pw, _, err := opened(env, r)
	if err != nil {
		return core.Revealed[controller.RevealedKit]{}, err
	}
	return core.Revealed[controller.RevealedKit]{Identity: "recovery kit of the repository " + r.Location,
		Value: controller.RevealedKit{Kit: controller.KitOf(r.Target, r.Location, pw, resticVersion()), Target: r.Target}}, nil
}

// CredentialsInput is the input of backups.repo.credentials: a
// destination's current settings and secret, which the controller pushes
// after the destination changed.
type CredentialsInput struct {
	Destination        string            `json:"destination"`
	Target             controller.Target `json:"target"`
	CredentialsVersion int               `json:"credentialsVersion" jsonschema:"minimum=1"`
	Secret             string            `json:"secret" secret:"true"`
}

// sameLocation reports whether a and b name one place: the settings that
// stay fixed while a repository uses a destination. An sftp user is not
// one of them, though the location names it.
func sameLocation(a, b controller.Target) bool {
	return a.Kind == b.Kind && a.Endpoint == b.Endpoint && a.Bucket == b.Bucket && a.Prefix == b.Prefix &&
		a.Region == b.Region && a.Host == b.Host && a.Port == b.Port && a.BasePath == b.BasePath
}

// repoCredentials is backups.repo.credentials. It journals no effect: it is
// never reversed, so no undo puts old credentials back under a new
// version, and applying it again converges.
type repoCredentials struct{}

// credentialsFor checks in against the stored repository r and says
// whether r already holds exactly these credentials.
func credentialsFor(env core.Env, r repoRow, in CredentialsInput) (bool, error) {
	if in.Secret == "" {
		return false, errcode.New(errcode.InvalidInput, "the destination's secret is required")
	}
	if err := in.Target.Check(); err != nil {
		return false, err
	}
	if !sameLocation(in.Target, r.Target) {
		return false, errcode.New(errcode.PlanStateChanged, "the destination is no longer where this host's repository was made")
	}
	if in.CredentialsVersion < r.CredentialsVersion {
		return false, errcode.New(errcode.PlanStateChanged,
			fmt.Sprintf("this host holds credentials version %d, newer than %d", r.CredentialsVersion, in.CredentialsVersion))
	}
	if in.CredentialsVersion > r.CredentialsVersion || in.Target != r.Target {
		return false, nil
	}
	_, secret, err := opened(env, r)
	return err == nil && secret == in.Secret, err
}

// credentialsByOthers refuses a push by anyone but the controller's
// pusher: a caller-chosen secret at a high version would refuse every
// later real push.
func credentialsByOthers(env core.Env) error {
	if env.Principal.Actor != core.ActorBackupCredentials {
		return errcode.New(errcode.Forbidden, ID+".repo.credentials is applied only by "+core.ActorBackupCredentials)
	}
	return nil
}

func (repoCredentials) Plan(ctx context.Context, env core.Env, in CredentialsInput) (core.PlanOutcome, error) {
	if err := credentialsByOthers(env); err != nil {
		return core.PlanOutcome{}, err
	}
	r, err := loadRepo(ctx, env.DB.Read(), in.Destination)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	same, err := credentialsFor(env, r, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{}
	if !same {
		diff = append(diff,
			core.DiffLine{Op: "-", Text: fmt.Sprintf("credentials version %d of %s for the repository %s", r.CredentialsVersion, r.DestinationName, r.Location)},
			core.DiffLine{Op: "+", Text: fmt.Sprintf("credentials version %d of %s", in.CredentialsVersion, r.DestinationName)})
	}
	return core.PlanOutcome{Diff: diff, Guards: []core.Guard{},
		StateHash: fmt.Sprintf("repository %s credentials %d", r.Location, r.CredentialsVersion)}, nil
}

func (repoCredentials) Apply(ctx context.Context, env core.Env, in CredentialsInput) (Repo, error) {
	if err := credentialsByOthers(env); err != nil {
		return Repo{}, core.Definite(err)
	}
	ct, err := env.Sealer.Seal(secretAD(in.Destination), []byte(in.Secret))
	if err != nil {
		return Repo{}, fmt.Errorf("backups: seal the destination secret: %w", err)
	}
	target, err := json.Marshal(in.Target)
	if err != nil {
		return Repo{}, fmt.Errorf("backups: encode the repository target: %w", err)
	}
	var out Repo
	err = env.DB.Write(ctx, func(tx *sql.Tx) error {
		r, err := loadRepo(ctx, tx, in.Destination)
		if err != nil {
			return core.Definite(err)
		}
		if _, err := credentialsFor(env, r, in); err != nil {
			return core.Definite(err)
		}
		// The place stays, but the location of an sftp repository names the
		// user, whom the recovery kit tells to sign in as.
		r.Target, r.Location, r.CredentialsVersion = in.Target, in.Target.Location(r.hostName()), in.CredentialsVersion
		if _, err := tx.ExecContext(ctx, `UPDATE backups_repos SET target_json = ?, location = ?, credentials_version = ?, secret_ct = ?
			WHERE destination_id = ?`, string(target), r.Location, r.CredentialsVersion, ct, in.Destination); err != nil {
			return fmt.Errorf("backups: store the credentials of repository %s: %w", in.Destination, err)
		}
		out = r.view()
		return nil
	})
	return out, err
}

// Verify accepts a newer version pushed meanwhile.
func (repoCredentials) Verify(ctx context.Context, env core.Env, in CredentialsInput, _ Repo) error {
	r, err := loadRepo(ctx, env.DB.Read(), in.Destination)
	if err != nil {
		return err
	}
	if r.CredentialsVersion > in.CredentialsVersion {
		return nil
	}
	same, err := credentialsFor(env, r, in)
	if err != nil {
		return err
	}
	if !same {
		return fmt.Errorf("backups: repository %s does not hold credentials version %d", in.Destination, in.CredentialsVersion)
	}
	return nil
}

// RepoListEntry is one repository in backups.repo.list/v1.
type RepoListEntry struct {
	Destination     string `json:"destination"`
	DestinationName string `json:"destinationName"`
	Kind            string `json:"kind"`
	// Location is returned to an admin of the host only.
	Location   string `json:"location,omitempty"`
	Attachment string `json:"attachment,omitempty" jsonschema_description:"The id of the change that attached the repository."`
	// CredentialsVersion is the destination credentials version this host
	// holds; the destination's own is in backups.destination.names.
	CredentialsVersion int        `json:"credentialsVersion"`
	Size               int64      `json:"size" jsonschema_description:"The bytes the whole repository takes at the destination, read at most once a day; 0 until it is read."`
	Snapshots          int        `json:"snapshots" jsonschema_description:"The Darkpanel snapshots in the whole repository after the last run or attach."`
	LastCheck          *time.Time `json:"lastCheck,omitempty" jsonschema:"nullable"`
	CreatedAt          time.Time  `json:"createdAt"`
}

// RepoList is the output of backups.repo.list/v1. The controller keeps the
// password of a repository until Forgotten names its attachment: one that is
// only missing from Repos may be needed again.
type RepoList struct {
	Repos     []RepoListEntry `json:"repos"`
	Forgotten []string        `json:"forgotten,omitempty" jsonschema_description:"The attachments of the repositories this host gave up, by backups.repo.forget or the undo of a setup."`
}

type repoList struct{}

func (repoList) Read(ctx context.Context, env core.Env, _ controller.NoInput) (RepoList, error) {
	admin := env.Principal.HostAccess().On(env.HostID).Allows(core.ScopeAdmin)
	rows, err := env.DB.Read().QueryContext(ctx, `SELECT destination_id, destination_name, location, attachment, target_json,
		credentials_version, size_bytes, snapshot_count, last_check, created_at FROM backups_repos
		ORDER BY destination_name COLLATE NOCASE, destination_id`)
	if err != nil {
		return RepoList{}, fmt.Errorf("backups: read the repositories: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := RepoList{Repos: []RepoListEntry{}}
	for rows.Next() {
		var e RepoListEntry
		var target, lastCheck, created string
		if err := rows.Scan(&e.Destination, &e.DestinationName, &e.Location, &e.Attachment, &target, &e.CredentialsVersion, &e.Size,
			&e.Snapshots, &lastCheck, &created); err != nil {
			return RepoList{}, fmt.Errorf("backups: read the repositories: %w", err)
		}
		var t controller.Target
		if err := json.Unmarshal([]byte(target), &t); err != nil {
			return RepoList{}, fmt.Errorf("backups: read repository %s: %w", e.Destination, err)
		}
		e.Kind = t.Kind
		if !admin {
			e.Location = ""
		}
		if e.CreatedAt, err = time.Parse(timeFormat, created); err != nil {
			return RepoList{}, fmt.Errorf("backups: read repository %s: %w", e.Destination, err)
		}
		if lastCheck != "" {
			at, err := time.Parse(timeFormat, lastCheck)
			if err != nil {
				return RepoList{}, fmt.Errorf("backups: read repository %s: %w", e.Destination, err)
			}
			e.LastCheck = &at
		}
		out.Repos = append(out.Repos, e)
	}
	if err := rows.Err(); err != nil {
		return RepoList{}, fmt.Errorf("backups: read the repositories: %w", err)
	}
	out.Forgotten, err = forgottenRepos(ctx, env.DB.Read())
	return out, err
}

// forgottenRepos are the attachments this host gave up, oldest first.
func forgottenRepos(ctx context.Context, q querier) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT attachment FROM backups_repos_forgotten ORDER BY rowid`)
	if err != nil {
		return nil, fmt.Errorf("backups: read the forgotten repositories: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, fmt.Errorf("backups: read the forgotten repositories: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
