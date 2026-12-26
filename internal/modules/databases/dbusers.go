package databases

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const (
	sqlTimeout          = 2 * time.Minute
	databaseDropTimeout = 10 * time.Minute
	factsTimeout        = 20 * time.Second
	userPrefix          = ID + ".user:"
	identHelp           = "1 to 63 lower case letters, digits and underscores, starting with a letter or underscore"
)

// connectableName is a database name psql takes as its -d argument without
// reading it as a connection string. A database made outside Darkpanel may
// have any name.
const connectableName = `^[A-Za-z0-9_.-]{1,63}$`

var connectable = lazyregexp.New(connectableName)

// DatabaseInput names a database of an instance.
type DatabaseInput struct {
	Name     string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,30}$" jsonschema_description:"The instance's name."`
	Database string `json:"database" jsonschema:"pattern=^[a-z_][a-z0-9_]{0\\,62}$" jsonschema_description:"The database's name."`
}

// DatabaseRef is the output of databases.database.create and .drop.
type DatabaseRef struct {
	Name     string `json:"name"`
	Database string `json:"database"`
}

// UserInput names a user of an instance.
type UserInput struct {
	Name string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,30}$" jsonschema_description:"The instance's name."`
	User string `json:"user" jsonschema:"pattern=^[a-z_][a-z0-9_]{0\\,62}$" jsonschema_description:"The user's name."`
}

// UserCreateInput is the input of databases.user.create.
type UserCreateInput struct {
	Name     string `json:"name" jsonschema:"pattern=^[a-z0-9][a-z0-9-]{0\\,30}$" jsonschema_description:"The instance's name."`
	User     string `json:"user" jsonschema:"pattern=^[a-z_][a-z0-9_]{0\\,62}$" jsonschema_description:"The new user's name; its password is generated. A MySQL user name is at most 32 characters."`
	Database string `json:"database" jsonschema:"pattern=^[a-z_][a-z0-9_]{0\\,62}$" jsonschema_description:"The database the user is granted."`
	Access   string `json:"access" jsonschema:"enum=owner,enum=read-only" jsonschema_description:"owner may read, write and create in the database; read-only may only read it."`
}

// UserRef is the output of databases.user.drop.
type UserRef struct {
	Name string `json:"name"`
	User string `json:"user"`
}

// UserSecret is the output of databases.user.create and
// databases.user.reset-password. The password is stored nowhere and
// reaches the caller once.
type UserSecret struct {
	Name     string `json:"name"`
	User     string `json:"user"`
	Password string `json:"password" secret:"true" jsonschema_description:"The user's generated password."`
}

// SuperuserSecret is the output of databases.superuser.reveal.
type SuperuserSecret struct {
	User     string `json:"user" jsonschema_description:"The engine's superuser: postgres or root."`
	Password string `json:"password" secret:"true"`
}

func (m module) sqlActions() []core.ActionDef {
	spec := func(name, summary string, s core.ActionSpec) core.ActionSpec {
		s.Name, s.Summary, s.Version, s.Side, s.MinScope = ID+name, summary, 1, core.SideAgent, core.ScopeAdmin
		s.LockKeysFor, s.LockKeyPrefixes, s.LongRunning = instanceLockKeys, []string{lockKeyPrefix}, true
		if s.ApplyTimeout == 0 {
			s.ApplyTimeout = sqlTimeout
		}
		return s
	}
	return []core.ActionDef{
		core.DefineMutating[DatabaseInput, DatabaseRef](spec(".database.create", "Create a database in an instance, closed to every user "+
			"it is not granted to. It has no undo: databases.database.drop removes it.",
			core.ActionSpec{Class: core.ClassCompensable, ForwardOnly: true, Converges: true}), databaseCreate{m: m}),
		core.DefineMutating[DatabaseInput, DatabaseRef](spec(".database.drop", "Drop a database of an instance with everything in it.",
			core.ActionSpec{Class: core.ClassIrreversible, ApplyTimeout: databaseDropTimeout}), databaseDrop{m: m}),
		core.DefineMutating[UserCreateInput, UserSecret](spec(".user.create", "Create a user that owns a database or may only read it; "+
			"its generated password is in the completed change's output, taken once. The undo drops the user.",
			core.ActionSpec{Class: core.ClassCompensable, StepUp: true}), userCreate{m: m}),
		core.DefineMutating[UserInput, UserRef](spec(".user.drop", "Drop a user of an instance after taking back its grants. A PostgreSQL "+
			"user that owns anything, or has rights that Darkpanel did not give it, is refused, and so is a MySQL user with whose rights "+
			"a view, trigger, routine or event runs.", core.ActionSpec{Class: core.ClassIrreversible}), userDrop{m: m}),
		core.DefineMutating[UserInput, UserSecret](spec(".user.reset-password", "Replace a user's password with a generated one, which is "+
			"in the completed change's output, taken once. The old password stops working.",
			core.ActionSpec{Class: core.ClassCompensable, StepUp: true, ForwardOnly: true, Converges: true}), passwordReset{m: m}),
		core.DefineReveal[NameInput, SuperuserSecret](core.ActionSpec{
			Name: ID + ".superuser.reveal", Version: 1, Side: core.SideAgent, MinScope: core.ScopeAdmin, StepUp: true,
			Summary: "Reveal an instance's superuser name and password.",
		}, m.revealSuperuser),
	}
}

// checkIdent refuses value as the name of a database or user an action
// creates or changes: outside identPattern, or one the engine keeps.
func checkIdent(engine, path, value string, reserved []string) error {
	switch {
	case !identPattern.MatchString(value):
		return invalid(path, identHelp)
	case slices.Contains(reserved, value), engine == EnginePostgres && strings.HasPrefix(value, "pg_"):
		return invalid(path, value+" is a name "+engine+" keeps for itself")
	}
	return nil
}

func checkUser(engine, user string) error {
	if err := checkIdent(engine, "/user", user, reservedOwners[engine]); err != nil {
		return err
	}
	if engine == EngineMySQL && len(user) > mysqlUserChars {
		return invalid("/user", "a MySQL user name is at most "+strconv.Itoa(mysqlUserChars)+" characters")
	}
	return nil
}

func stateHash(parts ...any) string {
	sum := sha256.Sum256(fmt.Appendf(nil, strings.Repeat("%v\x00", len(parts)), parts...))
	return hex.EncodeToString(sum[:])
}

// errStopped is the cause of ask's refusal of an instance that is not running.
var errStopped = errors.New("databases: the instance is not running")

// ask returns r's instance ready for statements and what its engine says
// about user and db, either of which may be empty. It only reads, so its
// refusals are Definite.
func (m module) ask(ctx context.Context, env core.Env, r *record, user, db string) (Instance, facts, error) {
	container := projectName(r.Name)
	c, err := m.d.docker.InspectContainer(ctx, container)
	switch {
	case err != nil && !dockerapi.IsNotFound(err):
		return Instance{}, facts{}, core.Definite(dockerFailure("inspect", "container", container, err))
	case err != nil, !c.State.Running:
		return Instance{}, facts{}, core.Definite(errcode.Wrap(errcode.DatabasesNotReady, errStopped, "instance "+r.Name+" is not running; start it first"))
	}
	inst, err := LoadInstance(ctx, env.DB, env.Sealer, r.Name)
	if err != nil {
		return Instance{}, facts{}, core.Definite(err)
	}
	f, err := m.answer(ctx, inst, factsScript(inst.Engine, user, db))
	if err != nil {
		return Instance{}, facts{}, err
	}
	return inst, f, nil
}

// answer is what the facts script s prints in inst.
func (m module) answer(ctx context.Context, inst Instance, s script) (facts, error) {
	ctx, cancel := context.WithTimeout(ctx, factsTimeout)
	defer cancel()
	out, err := run(ctx, m.d.docker, inst, s)
	if err != nil {
		return facts{}, core.Definite(err)
	}
	f, err := parseFacts(inst.Engine, out)
	if err != nil {
		return facts{}, refuse(errcode.Unavailable, "instance %s did not answer about its users and databases: %v", inst.Name, err)
	}
	return f, nil
}

func createDatabase(ctx context.Context, api Execer, inst Instance, db, owner string, coOwners []string, guests ...string) error {
	_, err := run(ctx, api, inst, createDatabaseScript(inst.Engine, db, owner, coOwners, guests...))
	return err
}

// CreateDatabase creates database name in inst unless it is there. On
// PostgreSQL it belongs to owner, or to the superuser when that is "", is
// open to coOwners, who may create in it too, and to guests, and closed to
// everybody else.
func CreateDatabase(ctx context.Context, api Execer, inst Instance, name, owner string, coOwners []string, guests ...string) error {
	if err := checkIdent(inst.Engine, "/database", name, reservedDatabases[inst.Engine]); err != nil {
		return err
	}
	return createDatabase(ctx, api, inst, name, owner, coOwners, guests...)
}

// databaseCreate has no undo: removing a database is databases.database.drop
// with its typed name, never a click on Undo.
type databaseCreate struct{ m module }

func (h databaseCreate) check(ctx context.Context, env core.Env, in DatabaseInput) (Instance, facts, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return Instance{}, facts{}, err
	}
	if err := checkIdent(r.Engine, "/database", in.Database, reservedDatabases[r.Engine]); err != nil {
		return Instance{}, facts{}, err
	}
	return h.m.ask(ctx, env, r, "", in.Database)
}

func (h databaseCreate) Plan(ctx context.Context, env core.Env, in DatabaseInput) (core.PlanOutcome, error) {
	inst, f, err := h.check(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	out := core.PlanOutcome{StateHash: stateHash(in.Name, in.Database, f.Database)}
	if f.Database > 0 {
		return out, nil
	}
	out.Diff = []core.DiffLine{{Op: "+", Text: "database " + in.Database + " in instance " + in.Name}}
	if inst.Engine == EnginePostgres {
		out.Diff = append(out.Diff, core.DiffLine{Op: " ", Text: "only users granted the database can connect to it"})
	}
	out.Diff = append(out.Diff, core.DiffLine{Op: " ", Text: "no undo: " + ID + ".database.drop removes it"})
	return out, nil
}

func (h databaseCreate) Apply(ctx context.Context, env core.Env, in DatabaseInput) (DatabaseRef, error) {
	inst, _, err := h.check(ctx, env, in)
	if err != nil {
		return DatabaseRef{}, err
	}
	if err := createDatabase(ctx, h.m.d.docker, inst, in.Database, "", nil); err != nil {
		return DatabaseRef{}, err
	}
	return DatabaseRef(in), nil
}

func (h databaseCreate) Verify(ctx context.Context, env core.Env, in DatabaseInput, _ DatabaseRef) error {
	_, f, err := h.check(ctx, env, in)
	if err != nil {
		return err
	}
	if f.Database == 0 {
		return fmt.Errorf("databases: instance %s has no database %s after its create", in.Name, in.Database)
	}
	return nil
}

type databaseDrop struct{ m module }

// dropTarget is a database to drop with the MySQL users whose grant on its
// name goes with it: grantees hold it in the escaped form Darkpanel writes,
// wildcards in the unescaped form of a grant made by hand.
type dropTarget struct {
	inst                Instance
	grantees, wildcards []string
}

// check returns what the drop acts on. A grantee Darkpanel could not have
// named is left alone.
func (h databaseDrop) check(ctx context.Context, env core.Env, in DatabaseInput) (dropTarget, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return dropTarget{}, err
	}
	switch {
	case !identPattern.MatchString(in.Database):
		return dropTarget{}, invalid("/database", identHelp)
	case slices.Contains(reservedDatabases[r.Engine], in.Database), r.Engine == EnginePostgres && strings.HasPrefix(in.Database, "pg_"):
		return dropTarget{}, refuse(errcode.DatabasesSystemDatabase, "%s is a database %s needs to run; it cannot be dropped", in.Database, r.Engine)
	}
	inst, f, err := h.m.ask(ctx, env, r, "", in.Database)
	if err != nil {
		return dropTarget{}, err
	}
	if f.Database == 0 {
		return dropTarget{}, refuse(errcode.NotFound, "instance %s has no database %s", in.Name, in.Database)
	}
	named := func(users []string) []string {
		return slices.DeleteFunc(slices.Sorted(slices.Values(users)), func(u string) bool { return checkUser(r.Engine, u) != nil })
	}
	t := dropTarget{inst: inst, grantees: named(f.Grantees)}
	if strings.Contains(in.Database, "_") {
		t.wildcards = named(f.Wildcards)
	}
	return t, nil
}

func (h databaseDrop) Plan(ctx context.Context, env core.Env, in DatabaseInput) (core.PlanOutcome, error) {
	t, err := h.check(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	dumped, err := lastDump(ctx, env.DB.Read(), in.Name)
	if err != nil {
		return core.PlanOutcome{}, core.Definite(err)
	}
	diff := []core.DiffLine{{Op: "-", Text: "database " + in.Database + " of instance " + in.Name + " and everything in it; this change cannot be undone"}}
	if len(t.grantees) > 0 {
		diff = append(diff, core.DiffLine{Op: "-", Text: "the grants on it of " + strings.Join(t.grantees, ", ")})
	}
	if len(t.wildcards) > 0 {
		diff = append(diff, core.DiffLine{Op: "-", Text: "the grants on the pattern " + in.Database + " of " + strings.Join(t.wildcards, ", ") +
			"; MySQL reads each _ in it as any character, so they also cover other databases"})
	}
	diff = append(append(diff, dumpLine(dumped)), h.m.neighborLines(ctx)...)
	return core.PlanOutcome{Diff: diff, StateHash: stateHash(in.Name, in.Database, dumped, t.grantees, t.wildcards), Confirmation: in.Database}, nil
}

func (h databaseDrop) Apply(ctx context.Context, env core.Env, in DatabaseInput) (DatabaseRef, error) {
	t, err := h.check(ctx, env, in)
	if err != nil {
		return DatabaseRef{}, err
	}
	if _, err := run(ctx, h.m.d.docker, t.inst, dropDatabaseScript(t.inst.Engine, in.Database, t.grantees, t.wildcards)); err != nil {
		return DatabaseRef{}, err
	}
	return DatabaseRef(in), nil
}

func (h databaseDrop) Verify(ctx context.Context, env core.Env, in DatabaseInput, _ DatabaseRef) error {
	switch _, err := h.check(ctx, env, in); {
	case errcode.From(err).Code == errcode.NotFound:
		return nil
	case err != nil:
		return err
	}
	return fmt.Errorf("databases: instance %s still has database %s after its drop", in.Name, in.Database)
}

func userResource(instance, user string) string { return userPrefix + instance + "/" + user }

// userDoc is the state document of a user's effect: its name, or null for
// no such user.
func userDoc(user string, exists bool) core.StateDoc {
	if !exists {
		return core.StateDoc{State: json.RawMessage("null")}
	}
	b, _ := json.Marshal(map[string]string{"user": user})
	return core.StateDoc{State: b}
}

// userOf reads an effect's resource back into its instance's record and
// the user.
func (m module) userOf(ctx context.Context, env core.Env, resource string) (*record, string, error) {
	name, user, ok := strings.Cut(strings.TrimPrefix(resource, userPrefix), "/")
	if !ok || !namePattern.MatchString(name) {
		return nil, "", fmt.Errorf("databases: the effect %q names no user of an instance", resource)
	}
	r, err := m.recorded(ctx, env, name)
	if err != nil {
		return nil, "", err
	}
	if err := checkUser(r.Engine, user); err != nil {
		return nil, "", err
	}
	return r, user, nil
}

type userCreate struct{ m module }

func (h userCreate) check(ctx context.Context, env core.Env, in UserCreateInput) (Instance, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return Instance{}, err
	}
	if err := checkUser(r.Engine, in.User); err != nil {
		return Instance{}, err
	}
	if err := checkIdent(r.Engine, "/database", in.Database, reservedDatabases[r.Engine]); err != nil {
		return Instance{}, err
	}
	if in.Access != AccessOwner && in.Access != AccessReadOnly {
		return Instance{}, invalid("/access", "the access is owner or read-only")
	}
	inst, f, err := h.m.ask(ctx, env, r, in.User, in.Database)
	switch {
	case err != nil:
		return Instance{}, err
	case f.User > 0:
		return Instance{}, invalid("/user", "instance "+in.Name+" already has a user "+in.User)
	case f.Database == 0:
		return Instance{}, refuse(errcode.NotFound, "instance %s has no database %s", in.Name, in.Database)
	}
	return inst, nil
}

func (h userCreate) Plan(ctx context.Context, env core.Env, in UserCreateInput) (core.PlanOutcome, error) {
	inst, err := h.check(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{{Op: "+", Text: "user " + in.User + " in instance " + in.Name + "; its generated password is shown once, when the change completes"}}
	switch {
	case in.Access == AccessReadOnly:
		diff = append(diff, core.DiffLine{Op: "+", Text: "read-only on database " + in.Database})
	case inst.Engine == EnginePostgres:
		diff = append(diff,
			core.DiffLine{Op: "+", Text: "owner of database " + in.Database + ": in its schema public it may read and write every table, and create others"},
			core.DiffLine{Op: " ", Text: "the database's other users get the rights they have there now on what it creates; only the user who made a table can alter or drop it"})
	default:
		diff = append(diff, core.DiffLine{Op: "+", Text: "owner of database " + in.Database + ": it may read, write and create there"})
	}
	undo := "an undo drops the user; it is refused once the user owns anything or has other rights"
	if inst.Engine == EngineMySQL {
		undo = "an undo drops the user; it is refused once a view, trigger, routine or event runs with its rights"
	}
	diff = append(diff, core.DiffLine{Op: " ", Text: undo})
	return core.PlanOutcome{StateHash: stateHash(in.Name, in.User, in.Database, in.Access), Diff: diff}, nil
}

func (h userCreate) Apply(ctx context.Context, env core.Env, in UserCreateInput) (UserSecret, error) {
	inst, err := h.check(ctx, env, in)
	if err != nil {
		return UserSecret{}, err
	}
	password, lit, err := h.m.generate()
	if err != nil {
		return UserSecret{}, err
	}
	resource, after := userResource(in.Name, in.User), userDoc(in.User, true)
	seq, err := env.Effects.Intend(ctx, core.Effect{
		Kind: core.EffectModify, Resource: resource, Local: true, InverseLocal: true, Before: userDoc(in.User, false), After: &after,
	}, nil)
	if err != nil {
		return UserSecret{}, err
	}
	if _, err := run(ctx, h.m.d.docker, inst, createUserScript(inst.Engine, in.User, lit, in.Database, in.Access), password); err != nil {
		return UserSecret{}, err
	}
	if err := env.Effects.Made(ctx, seq, resource, after); err != nil {
		return UserSecret{}, err
	}
	return UserSecret{Name: in.Name, User: in.User, Password: password}, nil
}

// generate returns a new password and its SQL literal.
func (m module) generate() (password, lit string, err error) {
	if password, err = m.d.password(); err == nil {
		lit, err = sqlSecret(password)
	}
	return password, lit, core.Definite(err)
}

func (h userCreate) Verify(ctx context.Context, env core.Env, in UserCreateInput, _ UserSecret) error {
	return h.m.verifyUser(ctx, env, in.Name, in.User, true)
}

// verifyUser fails unless the user exists as want says.
func (m module) verifyUser(ctx context.Context, env core.Env, name, user string, want bool) error {
	r, err := m.recorded(ctx, env, name)
	if err != nil {
		return err
	}
	_, f, err := m.ask(ctx, env, r, user, "")
	if err != nil {
		return err
	}
	if (f.User > 0) != want {
		return fmt.Errorf("databases: user %s of instance %s exists is %t, want %t", user, name, f.User > 0, want)
	}
	return nil
}

func (h userCreate) Observe(ctx context.Context, env core.Env, e core.Effect) (core.Observation, error) {
	r, user, err := h.m.userOf(ctx, env, e.Resource)
	if err != nil {
		return core.Observation{}, err
	}
	_, f, err := h.m.ask(ctx, env, r, user, "")
	if err != nil {
		return core.Observation{}, err
	}
	return core.Observation{Current: userDoc(user, f.User > 0), Resource: e.Resource, Matches: 1, Exclusive: true}, nil
}

// UndoCheck refuses the undo of a create that databases.user.drop would
// refuse, before the engine claims it. So it does for a user that is gone,
// which the engine would find to be a conflict.
func (h userCreate) UndoCheck(ctx context.Context, env core.Env, effects []core.Effect) error {
	for _, e := range effects {
		if e.State == core.EffectSkipped || e.State == core.EffectUndone {
			continue
		}
		r, user, err := h.m.userOf(ctx, env, e.Resource)
		if err != nil {
			return err
		}
		switch _, _, err := h.m.droppable(ctx, env, r, user); {
		case errors.Is(err, errStopped):
			// A start is a later change on the instance.
			return refuse(errcode.DatabasesNotReady, "instance %s is not running, and once it was started this change can no longer be undone; "+
				"start it, then drop user %s with databases.user.drop", r.Name, user)
		case err != nil:
			return err
		}
	}
	return nil
}

// Inverse undoes a create as databases.user.drop drops a user, under the
// same rule.
func (h userCreate) Inverse(ctx context.Context, env core.Env, e core.Effect) (core.InverseResult, error) {
	r, user, err := h.m.userOf(ctx, env, e.Resource)
	if err != nil {
		return core.InverseResult{}, err
	}
	if err := h.m.dropUser(ctx, env, r, user); errcode.From(err).Code != errcode.NotFound {
		return core.InverseResult{}, err
	}
	return core.InverseResult{}, nil
}

// droppable returns what a drop of user needs, or the refusal: no such
// user, a role Darkpanel does not manage, one that owns objects or whose
// rights stored objects run with, or one that has rights the drop would leave.
// Nothing is taken from a user that cannot be dropped afterwards.
func (m module) droppable(ctx context.Context, env core.Env, r *record, user string) (Instance, []string, error) {
	inst, f, err := m.ask(ctx, env, r, user, "")
	switch {
	case err != nil:
		return Instance{}, nil, err
	case f.User == 0:
		return Instance{}, nil, refuse(errcode.NotFound, "instance %s has no user %s", r.Name, user)
	case f.Super > 0:
		return Instance{}, nil, invalid("/user", user+" is a superuser, replication or bypass-RLS role, which Darkpanel does not manage")
	case f.Owned > 0:
		return Instance{}, nil, refuse(errcode.DatabasesUserOwnsObjects, "user %s owns %d objects in instance %s; drop them or give them "+
			"to another role with ALTER ... OWNER TO, then run this again", user, f.Owned, r.Name)
	case len(f.Defined) > 0:
		return Instance{}, nil, refuse(errcode.DatabasesUserOwnsObjects, "%s of instance %s run with the rights of user %s and would fail for "+
			"everybody without it; drop them or make them again with another DEFINER, then run this again", firstNamed(f.Defined), r.Name, user)
	}
	grants := slices.DeleteFunc(slices.Sorted(slices.Values(f.Grants)), func(db string) bool { return !connectable.MatchString(db) })
	left := f.Left
	for _, db := range grants {
		s := factsScript(inst.Engine, user, "")
		s.db = db
		in, err := m.answer(ctx, inst, s)
		if err != nil {
			return Instance{}, nil, err
		}
		left = append(left, in.Left...)
	}
	if len(left) > 0 {
		return Instance{}, nil, refuse(errcode.DatabasesUserHasRights, "user %s has rights or default privileges in instance %s "+
			"that a drop would leave (%s), and PostgreSQL drops no such user; take them back with REVOKE, then run this again", user, r.Name, places(left))
	}
	return inst, grants, nil
}

// maxObjects is how many objects a refusal names.
const maxObjects = 10

// firstNamed is names in order, cut to maxObjects and a count of the rest.
func firstNamed(names []string) string {
	list := slices.Sorted(slices.Values(names))
	if more := len(list) - maxObjects; more > 0 {
		list = append(list[:maxObjects], fmt.Sprintf("and %d more", more))
	}
	return strings.Join(list, ", ")
}

// places names the databases of facts.Left, each once.
func places(left []string) string {
	var out []string
	for _, db := range slices.Compact(slices.Sorted(slices.Values(left))) {
		switch {
		case db == "":
			out = append(out, "the instance itself")
		case connectable.MatchString(db):
			out = append(out, "database "+db)
		default:
			out = append(out, fmt.Sprintf("database %q", db))
		}
	}
	return strings.Join(out, ", ")
}

// dropUser takes back the grants in the databases in which user has any, then
// drops it. It never drops or reassigns what the user owns.
func (m module) dropUser(ctx context.Context, env core.Env, r *record, user string) error {
	inst, grants, err := m.droppable(ctx, env, r, user)
	if err != nil {
		return err
	}
	for _, s := range dropUserScripts(inst.Engine, user, grants) {
		if _, err := run(ctx, m.d.docker, inst, s); err != nil {
			return err
		}
	}
	return nil
}

type userDrop struct{ m module }

func (h userDrop) target(ctx context.Context, env core.Env, in UserInput) (*record, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return nil, err
	}
	return r, checkUser(r.Engine, in.User)
}

func (h userDrop) Plan(ctx context.Context, env core.Env, in UserInput) (core.PlanOutcome, error) {
	r, err := h.target(ctx, env, in)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	_, grants, err := h.m.droppable(ctx, env, r, in.User)
	if err != nil {
		return core.PlanOutcome{}, err
	}
	diff := []core.DiffLine{{Op: "-", Text: "user " + in.User + " of instance " + in.Name + "; whatever signs in as it stops working"}}
	for _, db := range grants {
		diff = append(diff, core.DiffLine{Op: "-", Text: "its access to database " + db})
	}
	return core.PlanOutcome{Diff: diff, StateHash: stateHash(in.Name, in.User, grants), Confirmation: in.User}, nil
}

func (h userDrop) Apply(ctx context.Context, env core.Env, in UserInput) (UserRef, error) {
	r, err := h.target(ctx, env, in)
	if err != nil {
		return UserRef{}, err
	}
	if err := h.m.dropUser(ctx, env, r, in.User); err != nil {
		return UserRef{}, err
	}
	return UserRef(in), nil
}

func (h userDrop) Verify(ctx context.Context, env core.Env, in UserInput, _ UserRef) error {
	return h.m.verifyUser(ctx, env, in.Name, in.User, false)
}

// passwordReset has no undo: the old password is stored nowhere.
type passwordReset struct{ m module }

func (h passwordReset) check(ctx context.Context, env core.Env, in UserInput) (Instance, error) {
	r, err := h.m.recorded(ctx, env, in.Name)
	if err != nil {
		return Instance{}, err
	}
	if err := checkUser(r.Engine, in.User); err != nil {
		return Instance{}, err
	}
	inst, f, err := h.m.ask(ctx, env, r, in.User, "")
	switch {
	case err != nil:
		return Instance{}, err
	case f.User == 0:
		return Instance{}, refuse(errcode.NotFound, "instance %s has no user %s", in.Name, in.User)
	case f.Super > 0:
		return Instance{}, invalid("/user", in.User+" is a superuser, replication or bypass-RLS role, which Darkpanel does not manage")
	}
	return inst, nil
}

func (h passwordReset) Plan(ctx context.Context, env core.Env, in UserInput) (core.PlanOutcome, error) {
	if _, err := h.check(ctx, env, in); err != nil {
		return core.PlanOutcome{}, err
	}
	return core.PlanOutcome{StateHash: stateHash(in.Name, in.User), Diff: []core.DiffLine{
		{Op: "~", Text: "password of user " + in.User + " in instance " + in.Name + ": a generated one, shown once when the change completes"},
		{Op: " ", Text: "the old password stops working; whatever signs in with it needs the new one"},
	}}, nil
}

func (h passwordReset) Apply(ctx context.Context, env core.Env, in UserInput) (UserSecret, error) {
	inst, err := h.check(ctx, env, in)
	if err != nil {
		return UserSecret{}, err
	}
	password, lit, err := h.m.generate()
	if err != nil {
		return UserSecret{}, err
	}
	if _, err := run(ctx, h.m.d.docker, inst, passwordScript(inst.Engine, in.User, lit), password); err != nil {
		return UserSecret{}, err
	}
	return UserSecret{Name: in.Name, User: in.User, Password: password}, nil
}

func (h passwordReset) Verify(ctx context.Context, env core.Env, in UserInput, _ UserSecret) error {
	return h.m.verifyUser(ctx, env, in.Name, in.User, true)
}

func (m module) revealSuperuser(ctx context.Context, env core.Env, in NameInput) (core.Revealed[SuperuserSecret], error) {
	if err := core.RequireScope(env, core.ScopeAdmin); err != nil {
		return core.Revealed[SuperuserSecret]{}, err
	}
	if !namePattern.MatchString(in.Name) {
		return core.Revealed[SuperuserSecret]{}, invalid("/name", "an instance name is 1 to 31 lower case letters, digits and hyphens, and starts with a letter or digit")
	}
	inst, err := LoadInstance(ctx, env.DB, env.Sealer, in.Name)
	if err != nil {
		return core.Revealed[SuperuserSecret]{}, err
	}
	user := "postgres"
	if inst.Engine == EngineMySQL {
		user = "root"
	}
	return core.Revealed[SuperuserSecret]{
		Identity: "superuser password of database instance " + in.Name,
		Value:    SuperuserSecret{User: user, Password: inst.SuperPassword},
	}, nil
}
