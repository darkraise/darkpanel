package databases

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
)

// wantInOrder fails unless text holds every part, each after the one before.
func wantInOrder(t *testing.T, text string, parts ...string) {
	t.Helper()
	at := 0
	for _, p := range parts {
		i := strings.Index(text[at:], p)
		if i < 0 {
			t.Fatalf("the script lacks %q after offset %d:\n%s", p, at, text)
		}
		at += i + len(p)
	}
}

func TestGrantStatements(t *testing.T) {
	// PostgreSQL: the statements of spec 3, with every name a psql variable.
	create := createDatabaseScript(EnginePostgres, "app_db")
	wantInOrder(t, create.text, "CREATE DATABASE", `REVOKE CONNECT, TEMPORARY ON DATABASE :"db" FROM PUBLIC;`)
	owner := grantScript(EnginePostgres, AccessOwner, "app_db", "u")
	wantInOrder(t, owner.text,
		`GRANT CONNECT, CREATE, TEMPORARY ON DATABASE :"db" TO :"user";`,
		`GRANT USAGE, CREATE ON SCHEMA public TO :"user";`)
	reader := grantScript(EnginePostgres, AccessReadOnly, "app_db", "u")
	wantInOrder(t, reader.text,
		`GRANT CONNECT ON DATABASE :"db" TO :"user";`,
		`GRANT USAGE ON SCHEMA public TO :"user";`,
		`GRANT SELECT ON ALL TABLES IN SCHEMA public TO :"user";`,
		`ALTER DEFAULT PRIVILEGES FOR ROLE :"owner" IN SCHEMA public GRANT SELECT ON TABLES TO :"user";`)
	for line := range strings.Lines(reader.text) {
		if strings.HasPrefix(line, "GRANT") && (strings.Contains(line, "CREATE") || strings.Contains(line, "TEMPORARY")) {
			t.Errorf("the read-only grant gives more than reading: %s", line)
		}
	}
	for name, s := range map[string]script{"create": create, "owner": owner, "read-only": reader} {
		// The in-database grants run in the database they are about.
		if wantDB := map[string]string{"create": "", "owner": "app_db", "read-only": "app_db"}[name]; s.db != wantDB {
			t.Errorf("%s connects to %q, want %q", name, s.db, wantDB)
		}
		if strings.Contains(s.text, "app_db") || s.vars["db"] != "app_db" {
			t.Errorf("%s names the database outside its variable (vars %v):\n%s", name, s.vars, s.text)
		}
		if name != "create" && s.vars["user"] != "u" {
			t.Errorf("%s passes the user as %v", name, s.vars)
		}
	}

	// MySQL: a database-level grant escapes the underscore, which MySQL
	// otherwise reads as a wildcard; every other statement keeps the name.
	for _, c := range []struct{ got, want string }{
		{grantScript(EngineMySQL, AccessOwner, "app_db", "u").text, "GRANT ALL PRIVILEGES ON `app\\_db`.* TO 'u'@'%';\n"},
		{grantScript(EngineMySQL, AccessReadOnly, "app_db", "u").text, "GRANT SELECT, SHOW VIEW ON `app\\_db`.* TO 'u'@'%';\n"},
		{grantScript(EngineMySQL, AccessOwner, "_a_b_", "u_1").text, "GRANT ALL PRIVILEGES ON `\\_a\\_b\\_`.* TO 'u_1'@'%';\n"},
		{grantScript(EngineMySQL, AccessOwner, "shop", "u").text, "GRANT ALL PRIVILEGES ON `shop`.* TO 'u'@'%';\n"},
		{createDatabaseScript(EngineMySQL, "app_db").text, "CREATE DATABASE IF NOT EXISTS `app_db`;\n"},
		{dropDatabaseScript(EngineMySQL, "app_db", []string{"u", "v_w"}, []string{"old"}).text, "DROP DATABASE `app_db`;\n" +
			"REVOKE ALL PRIVILEGES ON `app\\_db`.* FROM 'u'@'%';\nREVOKE ALL PRIVILEGES ON `app\\_db`.* FROM 'v_w'@'%';\n" +
			"REVOKE ALL PRIVILEGES ON `app_db`.* FROM 'old'@'%';\n"},
		{createUserScript(EngineMySQL, "u", "'pw'", "app_db", AccessReadOnly).text,
			"CREATE USER 'u'@'%' IDENTIFIED BY 'pw';\nGRANT SELECT, SHOW VIEW ON `app\\_db`.* TO 'u'@'%';\n"},
	} {
		if c.got != c.want {
			t.Errorf("MySQL statement = %q, want %q", c.got, c.want)
		}
	}
	if s := grantScript(EngineMySQL, AccessOwner, "app_db", "u"); len(s.vars) != 0 || s.db != "" {
		t.Errorf("a MySQL grant takes variables %v or a database %q", s.vars, s.db)
	}

	// Through the exec: the names are psql's -v variables and nowhere else.
	d := newFakeDocker()
	inst := instanceOf("pg1", EnginePostgres, "16", "", "")
	if _, err := run(context.Background(), d, inst, reader); err != nil {
		t.Fatal(err)
	}
	cmd := d.execs[0].Cmd
	if !slices.Equal(cmd[len(cmd)-6:], []string{"-d", "app_db", "-v", "db=app_db", "-v", "user=u"}) {
		t.Errorf("psql runs as %q, want the database and the two names as variables", cmd)
	}
	if strings.Contains(d.execs[0].Stdin, "app_db") {
		t.Errorf("the statement text names the database: %s", d.execs[0].Stdin)
	}
}

func TestNamesRefusedBeforeStatements(t *testing.T) {
	r := newRig(t)
	for _, in := range []CreateInput{pg1, my1} {
		if done := r.create(in); done.State != core.StateCompleted {
			t.Fatalf("create ended %s: %+v", done.State, done.Error)
		}
	}
	r.answer(facts{User: 1, Database: 1})
	bad := []string{"a;drop", "A", strings.Repeat("a", 64), "x'y", "", "a b", "a`b", `a\b`, "é"}
	for _, instance := range []string{"pg1", "my1"} {
		for _, name := range bad {
			for ref, in := range map[core.ActionRef]any{
				refDatabaseCreate: DatabaseInput{Name: instance, Database: name},
				refDatabaseDrop:   DatabaseInput{Name: instance, Database: name},
				refUserDrop:       UserInput{Name: instance, User: name},
				refPasswordReset:  UserInput{Name: instance, User: name},
			} {
				if _, err := r.planOf(ref, in); errcode.From(err).Code != errcode.InvalidInput {
					t.Errorf("%s on %s with the name %q: %v, want %s", ref.Name, instance, name, err, errcode.InvalidInput)
				}
			}
			for _, in := range []UserCreateInput{
				{Name: instance, User: name, Database: "app", Access: AccessOwner},
				{Name: instance, User: "u", Database: name, Access: AccessOwner},
			} {
				if _, err := r.planOf(refUserCreate, in); errcode.From(err).Code != errcode.InvalidInput {
					t.Errorf("user.create on %s with %+v: %v, want %s", instance, in, err, errcode.InvalidInput)
				}
			}
		}
	}
	if _, err := r.planOf(refUserCreate, UserCreateInput{Name: "pg1", User: "u", Database: "app", Access: "superuser"}); errcode.From(err).Code != errcode.InvalidInput {
		t.Errorf("user.create with an unknown access: %v", err)
	}

	// The engine's own databases and accounts.
	for instance, names := range map[string][]string{
		"pg1": {"postgres", "template0", "template1"},
		"my1": {"mysql", "sys", "information_schema", "performance_schema"},
	} {
		for _, name := range names {
			_, err := r.planOf(refDatabaseDrop, DatabaseInput{Name: instance, Database: name})
			wantRefusal(t, err, errcode.DatabasesSystemDatabase, "")
			if _, err := r.planOf(refDatabaseCreate, DatabaseInput{Name: instance, Database: name}); errcode.From(err).Code != errcode.InvalidInput {
				t.Errorf("create of the system database %s: %v", name, err)
			}
		}
	}
	for instance, names := range map[string][]string{"pg1": {"postgres", "pg_monitor"}, "my1": {"root", strings.Repeat("u", 33)}} {
		for _, name := range names {
			for ref, in := range map[core.ActionRef]any{
				refUserDrop: UserInput{Name: instance, User: name}, refPasswordReset: UserInput{Name: instance, User: name},
				refUserCreate: UserCreateInput{Name: instance, User: name, Database: "app", Access: AccessOwner},
			} {
				if _, err := r.planOf(ref, in); errcode.From(err).Code != errcode.InvalidInput {
					t.Errorf("%s on the account %s: %v, want %s", ref.Name, name, err, errcode.InvalidInput)
				}
			}
		}
	}
	if got := r.docker.execs; len(got) != 0 {
		t.Errorf("a refused name reached the engine: %+v", got)
	}
	// The exported helper refuses the same names.
	inst := instanceOf("pg1", EnginePostgres, "16", "", "")
	for _, name := range append(bad, "postgres", "pg_x") {
		if err := CreateDatabase(context.Background(), core.Env{}, inst, name); errcode.From(err).Code != errcode.InvalidInput {
			t.Errorf("CreateDatabase(%q): %v, want %s", name, err, errcode.InvalidInput)
		}
	}
}
