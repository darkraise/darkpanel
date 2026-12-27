package databases

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var (
	refDatabaseCreate = core.ActionRef{Name: "databases.database.create", Version: 1}
	refDatabaseDrop   = core.ActionRef{Name: "databases.database.drop", Version: 1}
	refUserCreate     = core.ActionRef{Name: "databases.user.create", Version: 1}
	refUserDrop       = core.ActionRef{Name: "databases.user.drop", Version: 1}
	refPasswordReset  = core.ActionRef{Name: "databases.user.reset-password", Version: 1}
	refReveal         = core.ActionRef{Name: "databases.superuser.reveal", Version: 1}
)

func isFacts(c execCall) bool {
	return strings.Contains(c.Stdin, "'grants'") || strings.Contains(c.Stdin, "'grantees'")
}

// answer makes the fake engines answer the module's question about a user
// and a database with f, and forgets the execs so far.
func (r *rig) answer(f facts) { r.answers(f, f) }

// answers is answer with before until a script changes the engine, and
// after from then on.
func (r *rig) answers(before, after facts) {
	r.t.Helper()
	b, err := json.Marshal(before)
	if err != nil {
		r.t.Fatal(err)
	}
	a, _ := json.Marshal(after)
	changed := false
	r.docker.edit(func() {
		r.docker.execs = nil
		r.docker.execOut = func(c execCall) string {
			if !isFacts(c) {
				changed = true
				return ""
			}
			doc := b
			if changed {
				doc = a
			}
			if c.Cmd[0] == "psql" {
				return string(doc) + "\n"
			}
			return strings.ToUpper(hex.EncodeToString(doc)) + "\n"
		}
	})
}

// changes are the scripts the module ran besides its questions, each as
// "<database it connected to>: <text>".
func (r *rig) changes() []string {
	r.t.Helper()
	var out []string
	r.docker.edit(func() {
		for _, c := range r.docker.execs {
			if isFacts(c) {
				continue
			}
			db := ""
			if i := slices.Index(c.Cmd, "-d"); i >= 0 {
				db = c.Cmd[i+1]
			}
			out = append(out, db+": "+c.Stdin)
		}
	})
	return out
}

func (r *rig) withInstances() {
	r.t.Helper()
	for _, in := range []CreateInput{pg1, my1} {
		if done := r.create(in); done.State != core.StateCompleted {
			r.t.Fatalf("create ended %s: %+v", done.State, done.Error)
		}
	}
}

func (r *rig) wantSpec(ref core.ActionRef, class core.Class, timeout time.Duration, stepUp, forwardOnly bool) core.ActionDef {
	r.t.Helper()
	def, ok := r.reg.Action(ref)
	if !ok {
		r.t.Fatalf("%s is not registered", ref.Name)
	}
	s := def.Spec
	if s.Class != class || s.Side != core.SideAgent || s.MinScope != core.ScopeAdmin || s.ApplyTimeout != timeout || !s.LongRunning ||
		s.StepUp != stepUp || s.ForwardOnly != forwardOnly || s.Converges != forwardOnly || s.Task || s.CompensatedBy != "" {
		r.t.Errorf("%s spec = %+v, want %s, admin, long-running %v, step-up %t, forward only %t", ref.Name, s, class, timeout, stepUp, forwardOnly)
	}
	return def
}

func TestUserDropRules(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.withInstances()
	r.wantSpec(refUserDrop, core.ClassIrreversible, 2*time.Minute, false, false)
	r.answer(facts{User: 1})
	r.wantKey(refUserDrop, UserInput{Name: "pg1", User: "reader"}, "reader", "compose:darkpanel-db-pg1")

	wantDrop := []string{
		"app: " + pgRevokeIn, "reports: " + pgRevokeIn, "postgres: " + `DROP ROLE :"user";` + "\n",
	}
	wantInOrder(t, pgRevokeIn, `REVOKE ALL ON ALL TABLES IN SCHEMA public FROM :"user";`, `REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM :"user";`,
		`REVOKE ALL ON SCHEMA public FROM :"user";`, "ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public REVOKE ALL ON %s FROM %I",
		`REVOKE ALL ON DATABASE :"db" FROM :"user";`)
	noOwned := func(scripts []string) {
		t.Helper()
		for _, s := range scripts {
			if up := strings.ToUpper(s); strings.Contains(up, "DROP OWNED") || strings.Contains(up, "REASSIGN OWNED") {
				t.Errorf("a script reassigns or drops what the user owns: %s", s)
			}
		}
	}

	r.answers(facts{User: 1, Grants: []string{"reports", "app", "host=evil"}}, facts{})
	pv, err := r.planOf(refUserDrop, UserInput{Name: "pg1", User: "reader"})
	if err != nil || pv.Confirmation != "reader" {
		t.Fatalf("plan = %+v, %v; want the typed phrase reader", pv, err)
	}
	if _, err := r.do(refUserDrop, UserInput{Name: "pg1", User: "reader"}, "pg1"); err == nil {
		t.Error("a drop with the wrong phrase was applied")
	}
	if got := r.changes(); len(got) != 0 {
		t.Fatalf("a plan or a refused apply changed the engine: %q", got)
	}
	r.completed(refUserDrop, UserInput{Name: "pg1", User: "reader"}, "reader")
	got := r.changes()
	if !slices.Equal(got, wantDrop) {
		t.Errorf("drop ran\n%q\nwant\n%q", got, wantDrop)
	}
	noOwned(got)
	for _, c := range r.docker.execs {
		if !isFacts(c) && !slices.Contains(c.Cmd, "user=reader") {
			t.Errorf("a drop script does not take the user as a variable: %q", c.Cmd)
		}
		if strings.Contains(c.Stdin, "reader") {
			t.Errorf("a script names the user in its text: %s", c.Stdin)
		}
	}

	// A role that owns anything is refused, and nothing is revoked.
	r.answer(facts{User: 1, Owned: 2, Grants: []string{"app"}})
	_, err = r.planOf(refUserDrop, UserInput{Name: "pg1", User: "app_owner"})
	wantRefusal(t, err, errcode.DatabasesUserOwnsObjects, "")
	r.answer(facts{})
	if _, err := r.planOf(refUserDrop, UserInput{Name: "pg1", User: "ghost"}); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("drop of a user that does not exist: %v, want %s", err, errcode.NotFound)
	}
	r.answer(facts{User: 1, Super: 1})
	if _, err := r.planOf(refUserDrop, UserInput{Name: "pg1", User: "dba"}); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("drop of a superuser role: %v, want %s", err, errcode.InvalidInput)
	}
	if got := r.changes(); len(got) != 0 {
		t.Errorf("a refused drop changed the engine: %q", got)
	}

	// A MySQL user with whose rights stored objects run is refused too: they
	// would fail for everybody who uses them.
	many := []string{"view shop.recent", "trigger shop.touch"}
	for i := range maxObjects {
		many = append(many, fmt.Sprintf("function shop.f%d", i))
	}
	r.answer(facts{User: 1, Defined: many})
	_, err = r.planOf(refUserDrop, UserInput{Name: "my1", User: "dev"})
	wantRefusal(t, err, errcode.DatabasesUserOwnsObjects, "")
	if msg := errcode.From(err).Detail; !strings.Contains(msg, "function shop.f0, function shop.f1") || !strings.Contains(msg, "and 2 more of instance my1") {
		t.Errorf("the refusal %q does not name the first %d objects and count the rest", msg, maxObjects)
	}
	if got := r.changes(); len(got) != 0 {
		t.Errorf("a refused drop changed the engine: %q", got)
	}

	r.answers(facts{User: 1}, facts{})
	r.completed(refUserDrop, UserInput{Name: "my1", User: "reader"}, "reader")
	if got, want := r.changes(), []string{": REVOKE ALL PRIVILEGES, GRANT OPTION FROM 'reader'@'%';\nDROP USER 'reader'@'%';\n"}; !slices.Equal(got, want) {
		t.Errorf("the MySQL drop ran %q, want %q", got, want)
	}

	// The undo of user.create is the same drop under the same rule.
	create := r.wantSpec(refUserCreate, core.ClassCompensable, 2*time.Minute, true, false)
	if create.Handler.Inverse == nil || create.Handler.Observe == nil || !create.UndoNeedsStepUp() {
		t.Error("user.create has no undo handler, or its undo needs no step-up")
	}
	r.answers(facts{Database: 1}, facts{User: 1, Database: 1})
	made := r.completed(refUserCreate, UserCreateInput{Name: "pg1", User: "reader", Database: "app", Access: AccessReadOnly}, "")
	r.answers(facts{User: 1, Database: 1, Grants: []string{"app", "reports"}}, facts{Database: 1})
	if _, err := r.engine.Undo(ctx, rigAdmin, made.ID, nil); err != nil {
		t.Fatal(err)
	}
	if v := r.settled(made.ID, core.StateUndoing); v.State != core.StateReverted {
		t.Fatalf("the undo ended %s: %+v", v.State, v.Error)
	}
	got = r.changes()
	if !slices.Equal(got, wantDrop) {
		t.Errorf("the undo ran\n%q\nwant the drop's\n%q", got, wantDrop)
	}
	noOwned(got)

	// An undo of a user that owns objects takes nothing from it: it is
	// refused before it starts, and by the inverse too.
	r.answers(facts{Database: 1}, facts{User: 1, Database: 1})
	made = r.completed(refUserCreate, UserCreateInput{Name: "pg1", User: "writer", Database: "app", Access: AccessOwner}, "")
	r.answer(facts{User: 1, Database: 1, Owned: 1, Grants: []string{"app"}})
	_, err = create.Handler.Inverse(ctx, r.cfg.Base, core.Effect{Resource: "databases.user:pg1/writer"})
	wantRefusal(t, err, errcode.DatabasesUserOwnsObjects, "")
	if !core.IsDefinite(err) {
		t.Errorf("the inverse's refusal %v does not say it changed nothing", err)
	}
	// refused undoes the create and fails unless it answers code, and why,
	// before it starts: the change stays completed and the instance free.
	refused := func(when string, code errcode.Code, why ...string) {
		t.Helper()
		_, err := r.engine.Undo(ctx, rigAdmin, made.ID, nil)
		if got := errcode.From(err); err == nil || got.Code != code || slices.ContainsFunc(why, func(s string) bool { return !strings.Contains(got.Detail, s) }) ||
			strings.Contains(got.Detail, "start it first") {
			t.Errorf("the undo of a user %s answered %v, want %s with %q", when, err, code, why)
		}
		if v := r.settled(made.ID, core.StateUndoing); v.State != core.StateCompleted {
			t.Errorf("the undo of a user %s left the change %s: %+v", when, v.State, v.Error)
		}
		const run = "backup-run:nightly"
		if ok, err := lifecycle.HoldLockKey(ctx, r.db, "compose:darkpanel-db-pg1", run); err != nil || !ok {
			t.Errorf("a backup run cannot take the instance after the undo of a user %s: %t, %v", when, ok, err)
		}
		if err := lifecycle.ReleaseLockOwner(ctx, r.db, run); err != nil {
			t.Fatal(err)
		}
	}
	refused("that owns objects", errcode.DatabasesUserOwnsObjects)
	if got := r.changes(); len(got) != 0 {
		t.Errorf("the refused undo changed the engine: %q", got)
	}
	r.answer(facts{Database: 1})
	refused("that was dropped by hand", errcode.NotFound)
	running := r.docker.container("darkpanel-db-pg1")
	stopped := running
	stopped.State = dockerapi.ContainerState{Status: "exited"}
	r.docker.edit(func() { r.docker.containers["darkpanel-db-pg1"] = stopped })
	// A start through Darkpanel would close the undo.
	refused("of a stopped instance", errcode.DatabasesNotReady, "is not running", "databases.user.drop")
	r.docker.edit(func() { r.docker.containers["darkpanel-db-pg1"] = running })
	r.answers(facts{User: 1, Database: 1, Grants: []string{"app"}}, facts{Database: 1})
	if _, err := r.engine.Undo(ctx, rigAdmin, made.ID, nil); err != nil {
		t.Fatal(err)
	}
	if v := r.settled(made.ID, core.StateUndoing); v.State != core.StateReverted {
		t.Errorf("with its objects gone the undo of the user ended %s: %+v", v.State, v.Error)
	}
}

// TestUserWithOtherRights: PostgreSQL drops no user that has a right the drop
// does not take back, and by then the user would have lost its access. A
// session sees the rights of its own database alone, so each granted database
// is asked, and nothing is revoked when one of them names a right.
func TestUserWithOtherRights(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.withInstances()
	r.answers(facts{Database: 1}, facts{User: 1, Database: 1})
	made := r.completed(refUserCreate, UserCreateInput{Name: "pg1", User: "reader", Database: "app", Access: AccessReadOnly}, "")
	for name, tc := range map[string]struct {
		left map[string][]string // by the database the question is asked in
		want string
	}{
		"in a granted database":     {map[string][]string{"reports": {"reports"}}, "(database reports)"},
		"in databases it may not":   {map[string][]string{"postgres": {"other", ""}, "app": {"app"}}, "(the instance itself, database app, database other)"},
		"in a database of odd name": {map[string][]string{"postgres": {"host=evil\n"}}, `(database "host=evil\n")`},
	} {
		t.Run(name, func(t *testing.T) {
			r.docker.edit(func() {
				r.docker.execs = nil
				r.docker.execOut = func(c execCall) string {
					b, _ := json.Marshal(facts{User: 1, Grants: []string{"app", "reports"}, Left: tc.left[c.Cmd[slices.Index(c.Cmd, "-d")+1]]})
					return string(b)
				}
			})
			_, drop := r.planOf(refUserDrop, UserInput{Name: "pg1", User: "reader"})
			_, undo := r.engine.Undo(ctx, rigAdmin, made.ID, nil)
			for _, err := range []error{drop, undo} {
				if e := errcode.From(err); err == nil || e.Code != errcode.DatabasesUserHasRights || !strings.Contains(e.Detail, "user reader") || !strings.Contains(e.Detail, tc.want) {
					t.Errorf("answered %v, want %s with %s", err, errcode.DatabasesUserHasRights, tc.want)
				}
			}
			if got := r.changes(); len(got) != 0 {
				t.Errorf("a refused drop took from the user: %q", got)
			}
			if v := r.settled(made.ID, core.StateUndoing); v.State != core.StateCompleted {
				t.Errorf("the refused undo left the change %s: %+v", v.State, v.Error)
			}
		})
	}
}

// TestUserCreateRepair: an undo that PostgreSQL refused after all says why.
// Dropping the user by hand is a way out: the repair finds the user gone, and
// once an admin agreed it ends the change.
func TestUserCreateRepair(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.withInstances()
	r.answers(facts{Database: 1}, facts{User: 1, Database: 1})
	made := r.completed(refUserCreate, UserCreateInput{Name: "pg1", User: "writer", Database: "app", Access: AccessOwner}, "")
	r.answer(facts{User: 1, Database: 1, Grants: []string{"app"}})
	const words = `ERROR:  role "writer" cannot be dropped because some objects depend on it`
	r.docker.edit(func() {
		r.docker.execFails = func(c execCall) bool { return strings.Contains(c.Stdin, "DROP ROLE") }
		r.docker.execStderr = words
	})
	if _, err := r.engine.Undo(ctx, rigAdmin, made.ID, nil); err != nil {
		t.Fatal(err)
	}
	v := r.settled(made.ID, core.StateUndoing)
	if v.State != core.StateNeedsRepair || v.Error == nil || v.Error.Cause != string(errcode.DatabasesEngineRefused) || !strings.Contains(v.Error.Message, words) {
		t.Fatalf("the undo ended %s: %+v; want needs_repair with the engine's reason, under the code that keeps it for admins", v.State, v.Error)
	}
	r.docker.edit(func() { r.docker.execFails, r.docker.execStderr = nil, "" })
	r.answer(facts{Database: 1})
	repaired := func(state string) {
		t.Helper()
		if _, err := r.engine.Repair(ctx, rigAdmin, made.ID, core.RepairRequest{}); err != nil {
			t.Fatalf("Repair: %v", err)
		}
		if v := r.settled(made.ID, core.StateUndoing); v.State != state {
			t.Fatalf("the repair ended %s: %+v, want %s", v.State, v.Error, state)
		}
	}
	repaired(core.StateNeedsRepair)
	if _, err := r.engine.Resolve(ctx, rigAdmin, made.ID, 1, core.ResolveRequest{Resolution: core.ResolutionReconcile}); err != nil {
		t.Fatal(err)
	}
	repaired(core.StateReverted)
	if ok, err := lifecycle.HoldLockKey(ctx, r.db, "compose:darkpanel-db-pg1", "backup-run:nightly"); err != nil || !ok {
		t.Errorf("the instance is not free after the repair: %t, %v", ok, err)
	}
}

func TestSecretsShownOnce(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.withInstances()
	const pwCreate, pwReset, pwMy = "Pw000000000000000000000000000005", "Pw000000000000000000000000000006", "Pw000000000000000000000000000007"

	// shown applies ref and checks the password's one way out.
	shown := func(ref core.ActionRef, in any, want string) []string {
		t.Helper()
		def := r.wantSpec(ref, core.ClassCompensable, 2*time.Minute, true, ref == refPasswordReset)
		if f, ok := def.OutputType.FieldByName("Password"); !ok || f.Tag.Get("secret") != "true" {
			t.Errorf("%s: the output's password is not marked secret", ref.Name)
		}
		pv, err := r.planOf(ref, in)
		if err != nil {
			t.Fatalf("%s: plan: %v", ref.Name, err)
		}
		var diff []string
		for _, l := range pv.Diff {
			diff = append(diff, l.Text)
		}
		v, err := r.engine.Apply(ctx, rigAdmin, pv.PlanID, core.ApplyOptions{})
		if err != nil || v.State != core.StateApplying || v.Output != nil {
			t.Fatalf("%s: apply answered %s with output %s, %v; want the applying change with none", ref.Name, v.State, v.Output, err)
		}
		done := r.settled(v.ID, core.StateApplying)
		if done.State != core.StateCompleted {
			t.Fatalf("%s ended %s: %+v", ref.Name, done.State, done.Error)
		}
		if len(want) != 32 || strings.Contains(string(done.Output), want) || !strings.Contains(string(done.Output), `"password":"[redacted]"`) {
			t.Errorf("%s: recorded output = %s, want the password redacted", ref.Name, done.Output)
		}
		if _, err := r.engine.TakeOutput(ctx, rigOther, done.ID); errcode.From(err).Code != errcode.ChangeNotFound {
			t.Errorf("%s: take by another principal: %v, want %s", ref.Name, err, errcode.ChangeNotFound)
		}
		r.wantNowhere(want, append(diff, string(done.Output))...)
		var out UserSecret
		raw, err := r.engine.TakeOutput(ctx, rigAdmin, done.ID)
		if err != nil || json.Unmarshal(raw, &out) != nil || out.Password != want {
			t.Errorf("%s: take = %s, %v; want the password %s", ref.Name, raw, err, want)
		}
		if _, err := r.engine.TakeOutput(ctx, rigAdmin, done.ID); errcode.From(err).Code != errcode.ChangeNotFound {
			t.Errorf("%s: a second take: %v, want %s", ref.Name, err, errcode.ChangeNotFound)
		}
		r.wantNowhere(want)
		_ = filepath.WalkDir(r.treeDir, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				if b, _ := os.ReadFile(p); strings.Contains(string(b), want) { //nolint:gosec // G304: the test's temporary tree
					t.Errorf("%s holds the password", p)
				}
			}
			return nil
		})
		return r.changes()
	}

	r.answers(facts{Database: 1}, facts{User: 1, Database: 1})
	got := shown(refUserCreate, UserCreateInput{Name: "pg1", User: "reader", Database: "app", Access: AccessReadOnly}, pwCreate)
	want := "app: " + pgUnlogged + "BEGIN;\n" + `CREATE ROLE :"user" LOGIN PASSWORD '` + pwCreate + "';\n" + pgReadOnlyGrant + "COMMIT;\n"
	if !slices.Equal(got, []string{want}) {
		t.Errorf("user.create ran\n%q\nwant\n%q", got, want)
	}
	r.answer(facts{User: 1, Database: 1})
	if _, err := r.planOf(refUserCreate, UserCreateInput{Name: "pg1", User: "reader", Database: "app", Access: AccessOwner}); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("create of a user that exists: %v, want %s", err, errcode.InvalidInput)
	}
	r.answer(facts{})
	if _, err := r.planOf(refUserCreate, UserCreateInput{Name: "pg1", User: "reader", Database: "nope", Access: AccessOwner}); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("create of a user on a database that does not exist: %v, want %s", err, errcode.NotFound)
	}

	r.answer(facts{User: 1})
	got = shown(refPasswordReset, UserInput{Name: "pg1", User: "reader"}, pwReset)
	if want := "postgres: " + pgUnlogged + `ALTER ROLE :"user" PASSWORD '` + pwReset + "';\n"; !slices.Equal(got, []string{want}) {
		t.Errorf("password.reset ran %q, want %q", got, want)
	}
	r.answer(facts{})
	if _, err := r.planOf(refPasswordReset, UserInput{Name: "pg1", User: "ghost"}); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("reset of a user that does not exist: %v, want %s", err, errcode.NotFound)
	}
	r.answer(facts{User: 1, Super: 1})
	if _, err := r.planOf(refPasswordReset, UserInput{Name: "pg1", User: "dba"}); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("reset of a superuser role: %v, want %s", err, errcode.InvalidInput)
	}

	r.answers(facts{Database: 1}, facts{User: 1, Database: 1})
	got = shown(refUserCreate, UserCreateInput{Name: "my1", User: "app_rw", Database: "app_db", Access: AccessOwner}, pwMy)
	if want := ": CREATE USER 'app_rw'@'%' IDENTIFIED BY '" + pwMy + "';\nGRANT ALL PRIVILEGES ON `app\\_db`.* TO 'app_rw'@'%';\n"; !slices.Equal(got, []string{want}) {
		t.Errorf("the MySQL user.create ran %q, want %q", got, want)
	}

	// A statement that fails does not give the password to the change's error.
	r.answer(facts{User: 1})
	r.docker.edit(func() {
		r.docker.execStderr = "ERROR at line 1: ALTER USER 'app_rw'@'%' IDENTIFIED BY 'Pw000000000000000000000000000008'"
	})
	r.docker.edit(func() { r.docker.execFails = func(c execCall) bool { return !isFacts(c) } })
	pv, err := r.planOf(refPasswordReset, UserInput{Name: "my1", User: "app_rw"})
	if err != nil {
		t.Fatal(err)
	}
	v, err := r.engine.Apply(ctx, rigAdmin, pv.PlanID, core.ApplyOptions{})
	if err != nil {
		t.Fatal(err)
	}
	failed := r.settled(v.ID, core.StateApplying)
	if failed.State == core.StateCompleted || failed.Error == nil || strings.Contains(failed.Error.Message, "Pw0000") {
		t.Errorf("a failed reset ended %s with %+v, want a failure without the password", failed.State, failed.Error)
	}
	r.wantNowhere("Pw000000000000000000000000000008")
	r.docker.edit(func() { r.docker.execFails, r.docker.execStderr = nil, "" })

	// The superuser password is revealed, under step-up, to a host admin.
	def, ok := r.reg.Action(refReveal)
	if !ok {
		t.Fatal("databases.superuser.reveal is not registered")
	}
	if s := def.Spec; s.Class != core.ClassRead || !s.Reveal || !s.StepUp || s.MinScope != core.ScopeAdmin || s.Side != core.SideAgent {
		t.Errorf("superuser.reveal spec = %+v, want a reveal read with step-up for admins", s)
	}
	for name, user := range map[string]string{"pg1": "postgres", "my1": "root"} {
		in, _ := json.Marshal(NameInput{Name: name})
		raw, err := r.engine.Reveal(ctx, rigAdmin, refReveal, in)
		var out SuperuserSecret
		wantPw := map[string]string{"pg1": rigSuper, "my1": "Pw000000000000000000000000000003"}[name]
		if err != nil || json.Unmarshal(raw, &out) != nil || out.User != user || out.Password != wantPw {
			t.Errorf("reveal %s = %s, %v; want %s with its password", name, raw, err, user)
		}
		if _, err := r.engine.Reveal(ctx, rigViewer, refReveal, in); err == nil {
			t.Errorf("reveal %s answered a viewer", name)
		}
	}
	in, _ := json.Marshal(NameInput{Name: "nope"})
	if _, err := r.engine.Reveal(ctx, rigAdmin, refReveal, in); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("reveal of an unknown instance: %v, want %s", err, errcode.NotFound)
	}
}

func TestDatabaseCreateNoUndo(t *testing.T) {
	ctx := context.Background()
	r := newRig(t)
	r.withInstances()
	create := r.wantSpec(refDatabaseCreate, core.ClassCompensable, 2*time.Minute, false, true)
	if create.Handler.Inverse != nil {
		t.Error("database.create has an undo handler")
	}
	r.wantSpec(refDatabaseDrop, core.ClassIrreversible, 10*time.Minute, false, false)
	r.answer(facts{})
	r.wantKey(refDatabaseCreate, DatabaseInput{Name: "my1", Database: "reports"}, "", "compose:darkpanel-db-my1")

	r.answers(facts{}, facts{Database: 1})
	pv, err := r.planOf(refDatabaseCreate, DatabaseInput{Name: "pg1", Database: "reports"})
	if err != nil || !hasLine(pv.Diff, "+", "database reports") {
		t.Fatalf("plan = %+v, %v; want the new database", pv.Diff, err)
	}
	done := r.completed(refDatabaseCreate, DatabaseInput{Name: "pg1", Database: "reports"}, "")
	if got, want := r.changes(), []string{"postgres: " + pgCreateDatabase}; !slices.Equal(got, want) {
		t.Errorf("database.create ran %q, want %q", got, want)
	}
	if c := r.docker.execs[len(r.docker.execs)-1].Cmd; !slices.Contains(c, "db=reports") {
		t.Errorf("the database is not a psql variable: %q", c)
	}
	if _, err := r.engine.Undo(ctx, rigAdmin, done.ID, nil); err == nil {
		t.Error("database.create offered an undo")
	}
	// It converges: with the database there the plan is empty.
	r.answer(facts{Database: 1})
	if pv, err := r.planOf(refDatabaseCreate, DatabaseInput{Name: "pg1", Database: "reports"}); err != nil || len(pv.Diff) != 0 {
		t.Errorf("plan over an existing database = %+v, %v; want an empty diff", pv.Diff, err)
	}
	r.answers(facts{}, facts{Database: 1})
	r.completed(refDatabaseCreate, DatabaseInput{Name: "my1", Database: "app_db"}, "")
	if got, want := r.changes(), []string{": CREATE DATABASE IF NOT EXISTS `app_db`;\n"}; !slices.Equal(got, want) {
		t.Errorf("the MySQL database.create ran %q, want %q", got, want)
	}

	// The exported helper runs the same statement on the daemon it is given,
	// for the owners it is given.
	r.answer(facts{})
	inst, err := LoadInstance(ctx, r.db, coretest.Sealer{}, "pg1")
	if err != nil {
		t.Fatal(err)
	}
	if err := CreateDatabase(ctx, r.docker, inst, "restored", "app", []string{"web"}); err != nil {
		t.Fatal(err)
	}
	if got, want := r.changes(), []string{"postgres: " + pgCreateDatabase}; !slices.Equal(got, want) {
		t.Errorf("CreateDatabase ran %q, want %q", got, want)
	}
	if c := r.docker.execs[len(r.docker.execs)-1].Cmd; !slices.Contains(c, "db=restored") || !slices.Contains(c, "owner=app") || !slices.Contains(c, `others=["web"]`) {
		t.Errorf("CreateDatabase ran %q, want the database restored of app, which web may use too", c)
	}

	// The drop names what would be lost and when it was last dumped.
	r.answer(facts{Database: 1})
	pv, err = r.planOf(refDatabaseDrop, DatabaseInput{Name: "pg1", Database: "reports"})
	if err != nil || pv.Confirmation != "reports" || !hasLine(pv.Diff, "-", "database reports") ||
		!hasLine(pv.Diff, core.DiffWarning, "last successful dump: never backed up") {
		t.Fatalf("drop plan = %+v, %v; want the typed phrase reports and never backed up", pv, err)
	}
	if err := r.db.Write(ctx, func(tx *sql.Tx) error { return RecordDump(ctx, tx, "pg1", rigT0) }); err != nil {
		t.Fatal(err)
	}
	if pv, err := r.planOf(refDatabaseDrop, DatabaseInput{Name: "pg1", Database: "reports"}); err != nil ||
		!hasLine(pv.Diff, " ", "last successful dump: 2026-12-07 12:00 UTC; what it holds can be restored on the Backups tab while its snapshot is kept") || hasLine(pv.Diff, "-", "cannot be restored") {
		t.Errorf("drop plan after a dump = %+v, %v", pv.Diff, err)
	}
	if _, err := r.do(refDatabaseDrop, DatabaseInput{Name: "pg1", Database: "reports"}, "pg1"); err == nil {
		t.Error("a drop with the wrong phrase was applied")
	}
	r.answers(facts{Database: 1}, facts{})
	r.completed(refDatabaseDrop, DatabaseInput{Name: "pg1", Database: "reports"}, "reports")
	if got, want := r.changes(), []string{"postgres: " + `DROP DATABASE :"db" WITH (FORCE);` + "\n"}; !slices.Equal(got, want) {
		t.Errorf("database.drop ran %q, want %q", got, want)
	}
	r.answer(facts{})
	if _, err := r.planOf(refDatabaseDrop, DatabaseInput{Name: "pg1", Database: "ghost"}); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("drop of a database that does not exist: %v, want %s", err, errcode.NotFound)
	}

	// MySQL keeps a dropped database's grants, so the drop revokes them.
	r.answers(facts{Database: 1, Grantees: []string{"shop_owner", "odd name", "root"}, Wildcards: []string{"shop_owner"}}, facts{})
	r.completed(refDatabaseDrop, DatabaseInput{Name: "my1", Database: "shop"}, "shop")
	if got, want := r.changes(), []string{": DROP DATABASE `shop`;\nREVOKE ALL PRIVILEGES ON `shop`.* FROM 'shop_owner'@'%';\n"}; !slices.Equal(got, want) {
		t.Errorf("the MySQL database.drop ran %q, want %q", got, want)
	}

	// A grant made by hand under the unescaped name is a pattern MySQL stores
	// as written; the plan names it and the drop revokes it in that form.
	r.answers(facts{Database: 1, Grantees: []string{"app_rw"}, Wildcards: []string{"legacy", "x'y"}}, facts{})
	pv, err = r.planOf(refDatabaseDrop, DatabaseInput{Name: "my1", Database: "app_db"})
	if err != nil || !hasLine(pv.Diff, "-", "the grants on it of app_rw") || !hasLine(pv.Diff, "-", "the pattern app_db of legacy", "other databases") {
		t.Fatalf("drop plan = %+v, %v; want the grantee and the wildcard grant", pv.Diff, err)
	}
	r.completed(refDatabaseDrop, DatabaseInput{Name: "my1", Database: "app_db"}, "app_db")
	if got, want := r.changes(), []string{": DROP DATABASE `app_db`;\nREVOKE ALL PRIVILEGES ON `app\\_db`.* FROM 'app_rw'@'%';\n" +
		"REVOKE ALL PRIVILEGES ON `app_db`.* FROM 'legacy'@'%';\n"}; !slices.Equal(got, want) {
		t.Errorf("the MySQL drop of app_db ran %q, want %q", got, want)
	}
	if q := r.docker.execs[0].Stdin; !strings.Contains(q, `db = 'app\\_db'`) || !strings.Contains(q, "db = 'app_db'") {
		t.Errorf("the question asks for one stored form only: %s", q)
	}

	// A stopped instance answers nothing.
	r.completed(refStop, NameInput{Name: "pg1"}, "")
	if _, err := r.planOf(refDatabaseCreate, DatabaseInput{Name: "pg1", Database: "later"}); errcode.From(err).Code != errcode.DatabasesNotReady {
		t.Errorf("database.create on a stopped instance: %v, want %s", err, errcode.DatabasesNotReady)
	}
}
