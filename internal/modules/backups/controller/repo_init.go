package controller

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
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

// repoLockPrefix begins the lock keys of one host's repository at one
// destination: an adoption waits for its host, and holds up no other. There are
// two, for what a setup does before the host is asked and after: a step that
// failed would close the undo window of an earlier one with the same key.
const repoLockPrefix = moduleID + ".repo:"

func repoLock(hostID, destID string) (before, after string) {
	key := repoLockPrefix + hostID + "." + destID
	return key + ".setup", key
}

func storeLockKeys(input json.RawMessage) ([]string, error) {
	var in StoreInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("backups: read which repository to lock: %w", err)
	}
	before, after := repoLock(in.HostID, in.Destination)
	if in.Keep {
		return []string{before}, nil
	}
	return []string{after}, nil
}

func adoptLockKeys(input json.RawMessage) ([]string, error) {
	var in AdoptInput
	if err := json.Unmarshal(input, &in); err != nil {
		return nil, fmt.Errorf("backups: read which repository to lock: %w", err)
	}
	before, after := repoLock(in.HostID, in.Destination)
	return []string{before, after}, nil
}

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
	refAdopt  = core.ActionRef{Name: moduleID + ".repo.adopt", Version: 1}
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

// Stored is the output of backups.repo.store. New says that nobody was shown
// the password the step held.
type Stored struct {
	RepoRef
	New bool `json:"new"`
}

// SecretInput is the input of backups.repo.secret. Existing asks for the
// password of a repository that is there. CredentialsVersion is the one the
// setup is planned for. GivenUp is givenUp of then: with it in a step's input, a
// setup planned before its repository was given up has to be planned again.
type SecretInput struct {
	HostID             string `json:"hostId"`
	Destination        string `json:"destination"`
	Existing           bool   `json:"existing,omitempty"`
	CredentialsVersion int    `json:"credentialsVersion" jsonschema:"minimum=1"`
	GivenUp            string `json:"givenUp,omitempty"`
}

// RepoSecrets are what a host needs to open its repository: the
// repository password and the destination's secret.
type RepoSecrets struct {
	Password string `json:"password" secret:"true"`
	Secret   string `json:"secret" secret:"true"`
}

// StoreInput is the input of backups.repo.store. Keep is for before the host is
// told the password. Afterwards Attachment is the host's change that attached
// the repository.
type StoreInput struct {
	HostID             string `json:"hostId"`
	Destination        string `json:"destination"`
	Location           string `json:"location"`
	Keep               bool   `json:"keep,omitempty"`
	Attachment         string `json:"attachment,omitempty"`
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
			Summary: "Read the repository password the controller keeps for a host and destination, or a new one, and the destination's secret.",
		}, repoSecret),
		core.DefineMutating[StoreInput, Stored](core.ActionSpec{
			Name: refStore.Name, Version: 1, Class: core.ClassCompensable, Side: core.SideController, MinScope: core.ScopeAdmin, AdminRecord: true,
			LockKeysFor: storeLockKeys, LockKeyPrefixes: []string{repoLockPrefix},
			Summary: "Keep a host repository's password on the controller, and hold it once the host accepted it; a step of backups.repo.init only.",
		}, repoStore{}),
		core.DefineMutating[AdoptInput, RepoRef](core.ActionSpec{
			Name: refAdopt.Name, Version: 1, Class: core.ClassCompensable, Side: core.SideController,
			MinScope: core.ScopeAdmin, AdminRecord: true, StepUp: true, ForwardOnly: true, Converges: true,
			LockKeysFor: adoptLockKeys, LockKeyPrefixes: []string{repoLockPrefix},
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

// repoAt is the repository of host hostID that a change was planned for at
// location, unless its destination has been moved from there or deleted since.
func repoAt(ctx context.Context, tx *sql.Tx, hostID, destID, location string) (hostRepo, error) {
	hr, err := loadHostRepo(ctx, tx, hostID, destID)
	if err == nil && !hr.dest.target().holds(location) {
		err = errcode.New(errcode.PlanStateChanged, "destination "+hr.dest.Name+" moved since the repository was planned")
	}
	if err != nil {
		return hostRepo{}, core.Definite(err)
	}
	return hr, nil
}

// goesOn refuses the next step of change, a setup of hr on host hostID, when the
// repository was given up after it began. The setup would not stand, and until
// it ends each step may hand the host a secret.
func (hr hostRepo) goesOn(ctx context.Context, q querier, change, hostID string) error {
	var over bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM backups_given_up WHERE host_id = ? AND destination_id = ? AND at >= ?)`,
		hostID, hr.dest.ID, change).Scan(&over); err != nil {
		return fmt.Errorf("backups: read whether %s gave its repository up: %w", hostID, err)
	}
	if over {
		return errcode.New(errcode.PlanStateChanged, "after this setup began, "+hr.hostName+" was asked to forget its repository at destination "+hr.dest.Name+
			", or an update of the destination left the host out; if it is to back up there, set the repository up again")
	}
	return nil
}

func passwordAD(hostID, destID string) string {
	return "backups_repo_passwords.password_ct." + hostID + "." + destID
}

func spareAD(hostID, destID string) string {
	return "backups_spare_passwords.password_ct." + hostID + "." + destID
}

// kept is a password that may open a host's repository: the one the controller
// holds for it, or a spare one.
type kept struct {
	password string
	held     bool
	used     bool  // it was held once, so somebody may have been shown it
	row      int64 // of a spare one
	offered  int   // the credentials version the controller sent the host with it
}

// keptPasswords are the passwords the controller keeps for the host and
// destination: first the one it holds, then the one made for a setup that did
// not complete, then those that were replaced, the latest first.
func keptPasswords(ctx context.Context, q querier, sealer core.Sealer, hostID, destID string) ([]kept, error) {
	bad := func(err error) ([]kept, error) {
		return nil, fmt.Errorf("backups: read the repository passwords of %s at %s: %w", hostID, destID, err)
	}
	rows, err := q.QueryContext(ctx, `SELECT password_ct, 1 AS held, 1 AS used, 0 AS id, offered_version FROM backups_repo_passwords
			WHERE host_id = ?1 AND destination_id = ?2 AND password_ct IS NOT NULL
		UNION ALL SELECT password_ct, 0, used, rowid, offered_version FROM backups_spare_passwords WHERE host_id = ?1 AND destination_id = ?2
		ORDER BY held DESC, used, id DESC`, hostID, destID)
	if err != nil {
		return bad(err)
	}
	defer func() { _ = rows.Close() }()
	var out []kept
	for rows.Next() {
		var k kept
		var ct []byte
		if err := rows.Scan(&ct, &k.held, &k.used, &k.row, &k.offered); err != nil {
			return bad(err)
		}
		ad := spareAD(hostID, destID)
		if k.held {
			ad = passwordAD(hostID, destID)
		}
		plain, err := sealer.Open(ad, ct)
		if err != nil {
			return bad(err)
		}
		k.password = string(plain)
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		return bad(err)
	}
	return out, nil
}

// heldPassword is the repository password the controller holds for the
// host and destination, if any.
func heldPassword(ctx context.Context, q querier, sealer core.Sealer, hostID, destID string) (string, bool, error) {
	all, err := keptPasswords(ctx, q, sealer, hostID, destID)
	if err != nil || len(all) == 0 || !all[0].held {
		return "", false, err
	}
	return all[0].password, true, nil
}

// keepPassword adds password to the spare ones of the host and destination.
func keepPassword(ctx context.Context, tx *sql.Tx, sealer core.Sealer, hostID, destID, password string, used bool) error {
	ct, err := sealer.Seal(spareAD(hostID, destID), []byte(password))
	if err != nil {
		return fmt.Errorf("backups: seal the repository password: %w", err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO backups_spare_passwords (host_id, destination_id, host_name, password_ct, used)
		VALUES (?1, ?2, coalesce((SELECT name FROM core_hosts WHERE id = ?1), ''), ?3, ?4)`, hostID, destID, ct, used)
	if err != nil {
		return fmt.Errorf("backups: keep the repository password: %w", err)
	}
	return nil
}

// holdPassword makes password the one held for the host and destination, whose
// host has the credentials version sent, and says whether it is new: nobody was
// shown it. The one held before becomes a spare one. Unless replace is set it
// gives way only to a spare one, and to any other it answers plan.state_changed.
func holdPassword(ctx context.Context, tx *sql.Tx, sealer core.Sealer, hostID, destID, password string, sent int, replace bool) (bool, error) {
	all, err := keptPasswords(ctx, tx, sealer, hostID, destID)
	if err != nil {
		return false, err
	}
	versions := `offered_version = max(offered_version, ?1), pushed_version = max(pushed_version, ?1)`
	offered := sent
	for _, k := range all {
		offered = max(offered, k.offered)
	}
	fresh := true
	if at := slices.IndexFunc(all, func(k kept) bool { return k.password == password }); at >= 0 {
		if all[at].held {
			_, err := tx.ExecContext(ctx, `UPDATE backups_repo_passwords SET `+versions+` WHERE host_id = ?2 AND destination_id = ?3`, sent, hostID, destID)
			return false, err
		}
		fresh, replace = !all[at].used, true
		if _, err := tx.ExecContext(ctx, `DELETE FROM backups_spare_passwords WHERE rowid = ?`, all[at].row); err != nil {
			return false, fmt.Errorf("backups: store the repository password: %w", err)
		}
	}
	if len(all) > 0 && all[0].held {
		if !replace {
			return false, core.Definite(errcode.New(errcode.PlanStateChanged,
				"the controller came to hold another password for this repository meanwhile"))
		}
		if err := keepPassword(ctx, tx, sealer, hostID, destID, all[0].password, true); err != nil {
			return false, err
		}
	}
	ct, err := sealer.Seal(passwordAD(hostID, destID), []byte(password))
	if err != nil {
		return false, fmt.Errorf("backups: seal the repository password: %w", err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO backups_repo_passwords (offered_version, pushed_version, host_id, destination_id, password_ct, host_name, state)
		VALUES (?6, ?1, ?2, ?3, ?4, coalesce((SELECT name FROM core_hosts WHERE id = ?2), ''), ?5)
		ON CONFLICT DO UPDATE SET password_ct = excluded.password_ct, `+versions+`, revision = revision + 1`, sent, hostID, destID, ct, repoMissing, offered)
	if err != nil {
		return false, fmt.Errorf("backups: store the repository password: %w", err)
	}
	return fresh, nil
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

// initComposer runs backups.repo.init: the secret step reads a password the
// controller keeps or makes one, the keep step keeps it, the host step attaches
// the repository, and the store step holds the password once the host accepted
// it. The host may have made the repository although a later step or its answer
// failed: the password is kept then, for another init to use the existing one.
type initComposer struct{}

func (initComposer) Steps(ctx context.Context, env core.Env, in InitInput) ([]core.Step, error) {
	hr, err := loadHostRepo(ctx, env.DB.Read(), in.HostID, in.Destination)
	if err != nil {
		return nil, err
	}
	if in.Existing {
		all, err := keptPasswords(ctx, env.DB.Read(), env.Sealer, in.HostID, hr.dest.ID)
		if err != nil {
			return nil, err
		}
		if len(all) == 0 {
			return nil, errcode.New(errcode.BackupsWrongPassword, "the controller keeps no password for a repository of "+hr.hostName+" at destination "+
				hr.dest.Name+"; give it the one of the recovery kit first, with backups.repo.adopt")
		}
	}
	by, err := givenUp(ctx, env.DB.Read(), in.HostID, hr.dest.ID)
	if err != nil {
		return nil, err
	}
	secret := map[string]any{"hostId": in.HostID, "destination": hr.dest.ID, "existing": in.Existing,
		"credentialsVersion": hr.dest.Version, "givenUp": by}
	attach := map[string]any{
		"destination": hr.dest.ID, "destinationName": hr.dest.Name, "target": hr.dest.target(), "location": hr.location,
		"credentialsVersion": hr.dest.Version, "existing": in.Existing, "resticVersion": platform.ToolPins["restic"].Version,
	}
	store := map[string]any{"hostId": in.HostID, "destination": hr.dest.ID, "location": hr.location,
		"credentialsVersion": hr.dest.Version}
	keep := maps.Clone(store)
	keep["keep"] = true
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
	keep["password"], store["password"], store["attachment"] = password, password, "${steps.attach.output.attachment}"
	take := "takes the password the controller keeps for the repository, or makes one, and reads the credentials of destination " + hr.dest.Name
	how := "creates an encrypted repository at " + hr.location + " with restic " + platform.ToolPins["restic"].Version
	if in.Existing {
		take = "takes the password the controller keeps for the repository, and reads the credentials of destination " + hr.dest.Name
		how = "opens the repository that is at " + hr.location + " already"
	}
	steps := []core.Step{
		{ID: "secret", Action: refSecret, Says: take},
		{ID: "keep", Action: refStore, After: []string{"secret"}, Says: "keeps the password sealed on the controller, also if the setup fails"},
		{ID: "attach", Host: in.HostID, Action: refAttach, After: []string{"keep"},
			Says: "hands the password and the credentials to host " + hr.hostName + ", which keeps them sealed and " + how},
		{ID: "store", Action: refStore, After: []string{"attach"}, Says: "records on the controller that the password is the one of this repository; then the recovery kit is shown"},
	}
	for i, m := range []map[string]any{secret, keep, attach, store} {
		if steps[i].Input, err = json.Marshal(m); err != nil {
			return nil, fmt.Errorf("backups: encode a step input: %w", err)
		}
	}
	return steps, nil
}

// Output is the recovery kit, for which nothing the host answered is used: its
// restore command is run as root wherever the backups are restored. The step
// outputs it receives are redacted, so the password comes from the controller's
// own sealed row, which the store step wrote. An init that reused a password
// somebody may have been shown leaves it out: the output is taken without
// step-up, and reading a held password again is backups.repo.reveal, which needs
// it.
func (initComposer) Output(ctx context.Context, env core.Env, in InitInput, steps map[string]json.RawMessage) (Kit, error) {
	var stored Stored
	if err := json.Unmarshal(steps["store"], &stored); err != nil {
		return Kit{}, fmt.Errorf("backups: decode the init's store output: %w", err)
	}
	if stored.HostID == "" {
		return Kit{}, fmt.Errorf("backups: the init's store output %s names no host", steps["store"])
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
	// The destination may have another user than when the step ran.
	target := d.target()
	kit := KitOf(target, target.Location(path.Base(stored.Location)), pw, platform.ToolPins["restic"].Version)
	if in.Existing && stored.New {
		kit.Caution = "Only the host says that this password, made for a setup that did not complete, opens the repository that was there." + keepOlder
	}
	return kit, nil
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
	setup, err := unfinished(ctx, env.DB.Read())
	switch {
	case err != nil:
		return core.Revealed[RepoSecrets]{}, err
	case !setup.at(in.HostID, hr.dest.ID):
		return core.Revealed[RepoSecrets]{}, errcode.New(errcode.Forbidden, refSecret.Name+" runs only as a step of "+refInit.Name)
	}
	// Asked once the secret is read: an update that left the host out by then is
	// seen, and one that is stored later has another secret.
	if err := hr.goesOn(ctx, env.DB.Read(), setup.Change, in.HostID); err != nil {
		return core.Revealed[RepoSecrets]{}, err
	}
	// The attach step has the settings that belong to the secret from the plan.
	if hr.dest.Version != in.CredentialsVersion {
		return core.Revealed[RepoSecrets]{}, errcode.New(errcode.PlanStateChanged,
			"destination "+hr.dest.Name+" changed since this setup was planned; set the repository up again")
	}
	pw, err := setupPassword(ctx, env, in, hr, secret)
	if err != nil {
		return core.Revealed[RepoSecrets]{}, err
	}
	return core.Revealed[RepoSecrets]{Identity: "repository secrets of " + hr.location,
		Value: RepoSecrets{Password: pw, Secret: secret}}, nil
}

// setupPassword is the password for a setup of hr: the first the controller
// keeps, or a new one. When it keeps several, an existing repository may open
// with any of them, so the host is asked. That none opens it, or that there is
// none, is for the attach step to say.
func setupPassword(ctx context.Context, env core.Env, in SecretInput, hr hostRepo, secret string) (string, error) {
	all, err := keptPasswords(ctx, env.DB.Read(), env.Sealer, in.HostID, hr.dest.ID)
	switch {
	case err != nil:
		return "", err
	case len(all) == 0:
		return newPassword()
	case len(all) == 1 || !in.Existing:
		return all[0].password, nil
	}
	for _, k := range all {
		err := opens(ctx, env, in.HostID, hr.dest, hr.location, k.password, secret)
		if err == nil {
			return k.password, nil
		}
		if code := errcode.From(err).Code; code != errcode.BackupsWrongPassword && code != errcode.NotFound {
			return "", err
		}
	}
	return all[0].password, nil
}

// opens asks host hostID whether password opens the repository at location, at
// destination d with its secret.
func opens(ctx context.Context, env core.Env, hostID string, d row, location, password, secret string) error {
	disp, err := dispatcher()
	if err != nil {
		return err
	}
	check, err := json.Marshal(map[string]any{"destination": d.ID, "target": d.target(), "location": location,
		"password": password, "secrets": secret})
	if err != nil {
		return fmt.Errorf("backups: encode the check: %w", err)
	}
	_, err = disp.ReadInternal(ctx, env.Principal, hostID, refCheck, check)
	return err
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
	if !in.Keep && (in.Attachment == "" || len(in.Attachment) > maxAttachment) {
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
	text := "the controller holds the password of the repository " + in.Location
	if in.Keep {
		text = "the controller keeps the password for the repository " + in.Location + ", also if the setup fails"
	}
	return core.PlanOutcome{
		Diff:   []core.DiffLine{{Op: "+", Text: text}},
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
	var fresh bool
	err := env.DB.Write(ctx, func(tx *sql.Tx) error {
		hr, err := repoAt(ctx, tx, in.HostID, in.Destination, in.Location)
		if err != nil {
			return err
		}
		if in.Keep {
			// The next step hands the host the secret.
			if err := hr.goesOn(ctx, tx, env.Call.ParentChangeID, in.HostID); err != nil {
				return core.Definite(err)
			}
			return keepForSetup(ctx, tx, env.Sealer, in)
		}
		fresh, err = holdPassword(ctx, tx, env.Sealer, in.HostID, in.Destination, in.Password, in.CredentialsVersion, false)
		if err != nil {
			return err
		}
		return setRepo(ctx, tx, in.HostID, in.Destination, in.Location, in.Attachment, env.Call.ParentChangeID)
	})
	return Stored{RepoRef: RepoRef{HostID: in.HostID, Destination: in.Destination, Location: in.Location}, New: fresh}, err
}

// keepForSetup records what the host is about to be sent: a password the
// controller does not keep yet, and the destination's credentials.
func keepForSetup(ctx context.Context, tx *sql.Tx, sealer core.Sealer, in StoreInput) error {
	all, err := keptPasswords(ctx, tx, sealer, in.HostID, in.Destination)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(all, func(k kept) bool { return k.password == in.Password }) {
		if err := keepPassword(ctx, tx, sealer, in.HostID, in.Destination, in.Password, false); err != nil {
			return err
		}
	}
	for _, q := range []string{offered,
		`UPDATE backups_spare_passwords SET offered_version = max(offered_version, ?) WHERE host_id = ? AND destination_id = ?`} {
		if _, err := tx.ExecContext(ctx, q, in.CredentialsVersion, in.HostID, in.Destination); err != nil {
			return fmt.Errorf("backups: record the credentials version of %s: %w", in.HostID, err)
		}
	}
	return nil
}

func (repoStore) Verify(ctx context.Context, env core.Env, in StoreInput, _ Stored) error {
	if !in.Keep {
		return verifyHeld(ctx, env, in.HostID, in.Destination, in.Password)
	}
	all, err := keptPasswords(ctx, env.DB.Read(), env.Sealer, in.HostID, in.Destination)
	if err == nil && !slices.ContainsFunc(all, func(k kept) bool { return k.password == in.Password }) {
		err = fmt.Errorf("backups: the controller does not keep the password of %s at %s", in.HostID, in.Destination)
	}
	return err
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
	givenUp  string
	others   []string // the other hosts that have the repository
}

// hash is the state hash of a plan made for a, of host hostID.
func (a adoption) hash(hostID string) string {
	return fmt.Sprintf("password of %s at %s: repository %s, recorded at %s, attached %t as %q, set up %t, given up by %q, replaces %t, also of %q",
		hostID, a.dest.ID, a.location, a.recorded, a.attached, a.attachment, a.setUp, a.givenUp, a.replaces, a.others)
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
	if s, err := unfinished(ctx, q); err != nil {
		return adoption{}, err
	} else if s.at(in.HostID, hr.dest.ID) {
		return adoption{}, s.refusal(ctx, q, errcode.LockHeld, hr.dest.Name)
	}
	held, ok, err := heldPassword(ctx, q, env.Sealer, in.HostID, hr.dest.ID)
	if err != nil {
		return adoption{}, err
	}
	a.replaces = ok && held != in.Password
	if a.givenUp, err = givenUp(ctx, q, in.HostID, hr.dest.ID); err != nil {
		return adoption{}, err
	}
	if a.others, err = othersAt(ctx, q, in.HostID, hr.dest.ID, a.location); err != nil {
		return adoption{}, err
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
	if len(a.others) > 0 {
		diff = append(diff, core.DiffLine{Op: "~", Text: "the repository also holds the backups of " + strings.Join(a.others, ", ") + ": whoever controls " + a.hostName +
			" can then read and delete them, and the other way round; the runs of a host remove only its own snapshots"})
	}
	if a.replaces {
		diff = append(diff, core.DiffLine{Op: " ", Text: "the password the controller holds for it now is kept too: a setup that uses the existing repository tries both"})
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
	secret, err := destinationSecret(env.Sealer, a.dest)
	if err != nil {
		return RepoRef{}, core.Definite(err)
	}
	if err := opens(ctx, env, in.HostID, a.dest, a.location, in.Password, secret); err != nil {
		return RepoRef{}, core.Definite(err)
	}
	err = env.DB.Write(ctx, func(tx *sql.Tx) error {
		if _, err := repoAt(ctx, tx, in.HostID, a.dest.ID, a.location); err != nil {
			return err
		}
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
