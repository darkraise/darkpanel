package databases

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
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
	create := createDatabaseScript(EnginePostgres, "app_db", "", nil)
	wantInOrder(t, create.text, "CREATE DATABASE", `REVOKE CONNECT, TEMPORARY ON DATABASE :"db" FROM PUBLIC;`,
		`GRANT CONNECT, CREATE, TEMPORARY ON DATABASE %I TO %I', :'db', u) FROM json_array_elements_text(:'others'::json)`,
		`GRANT CONNECT ON DATABASE %I TO %I', :'db', u) FROM json_array_elements_text(:'guests'::json)`)
	if want := map[string]string{"db": "app_db", "owner": "", "others": "[]", "guests": "[]"}; !maps.Equal(create.vars, want) {
		t.Errorf("a database of the superuser is created with %v, want %v", create.vars, want)
	}
	owned := createDatabaseScript(EnginePostgres, "app_db", "app", []string{"web", `o"dd`}, "reader").vars
	if want := map[string]string{"db": "app_db", "owner": "app", "others": `["web","o\"dd"]`, "guests": `["reader"]`}; !maps.Equal(owned, want) {
		t.Errorf("a database of app is created with %v, want %v", owned, want)
	}
	owner := grantScript(EnginePostgres, AccessOwner, "app_db", "u")
	wantInOrder(t, owner.text,
		`GRANT CONNECT, CREATE, TEMPORARY ON DATABASE :"db" TO :"user";`,
		`GRANT USAGE, CREATE ON SCHEMA public TO :"user";`,
		`GRANT SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES ON ALL TABLES IN SCHEMA public TO :"user";`,
		`GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO :"user";`)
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
		{createDatabaseScript(EngineMySQL, "app_db", "", nil).text, "CREATE DATABASE IF NOT EXISTS `app_db`;\n"},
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
		if err := CreateDatabase(context.Background(), r.docker, inst, name, "", nil); errcode.From(err).Code != errcode.InvalidInput {
			t.Errorf("CreateDatabase(%q): %v, want %s", name, err, errcode.InvalidInput)
		}
	}
}

// execFunc is an Execer that answers each exec from its command and input.
type execFunc func(ec dockerapi.ExecCreate, stdin string) (out string, exit int, stderr string)

func (f execFunc) ExecAttach(_ context.Context, _ string, ec dockerapi.ExecCreate, stdin io.Reader, stdout io.Writer) (int, []byte, error) {
	var in []byte
	if stdin != nil {
		in, _ = io.ReadAll(stdin)
	}
	out, exit, stderr := f(ec, string(in))
	_, _ = io.WriteString(stdout, out)
	return exit, []byte(stderr), nil
}

var (
	dumpPG = Instance{Name: "pg1", Engine: EnginePostgres, Major: "17", Container: "darkpanel-db-pg1"}
	dumpMy = Instance{Name: "my1", Engine: EngineMySQL, Major: "8.4", Container: "darkpanel-db-my1", SuperPassword: "s3cretPW"}
)

func hexLines(names ...string) string {
	var b strings.Builder
	for _, n := range names {
		b.WriteString(strings.ToUpper(hex.EncodeToString([]byte(n))) + "\n")
	}
	return b.String()
}

func TestDumpCommands(t *testing.T) {
	ctx := t.Context()
	for _, db := range []string{"shop", "My.App-1", "-rf", "_x"} {
		// What the database says of its encoding wins over the pinned one.
		api := &askedPG{answers: map[string]string{"getdatabaseencoding()": "LATIN1"}}
		pg, err := DumpCmd(ctx, api, dumpPG, db)
		if want := []string{"pg_dump", "-Fc", "-U", "postgres", "--lock-wait-timeout=600000", "--dbname=" + db}; err != nil || !slices.Equal(pg.Cmd, want) ||
			pg.User != "postgres" || pg.AttachStdin || !slices.Equal(pg.Env, []string{pinned17, "PGCLIENTENCODING=LATIN1"}) || !slices.Equal(api.databases(), []string{db}) {
			t.Errorf("PostgreSQL dump of %q is %+v (%v), want %q as postgres without input, in the encoding that the database answers", db, pg, err, want)
		}
		my, err := DumpCmd(ctx, nil, dumpMy, db)
		want := []string{"mysqldump", "--single-transaction", "--routines", "--triggers", "--events", "--set-gtid-purged=OFF", "--", db}
		if err != nil || !slices.Equal(my.Cmd, want) || !slices.Equal(my.Env, []string{"MYSQL_PWD=s3cretPW"}) || my.AttachStdin {
			t.Errorf("MySQL dump of %q is %+v (%v), want %q with the password in the environment", db, my, err, want)
		}
		if slices.Contains(my.Cmd, "--databases") || strings.Contains(strings.Join(my.Cmd, " "), "s3cretPW") {
			t.Errorf("MySQL dump of %q names --databases or the password: %q", db, my.Cmd)
		}
	}
	if _, err := DumpCmd(ctx, &askedPG{fails: "getdatabaseencoding()"}, dumpPG, "shop"); errcode.From(err).Code != errcode.DatabasesEngineRefused {
		t.Errorf("a database that does not answer gives %v, want %s", err, errcode.DatabasesEngineRefused)
	}
	for name, want := range map[string]bool{
		"shop": true, "My.App-1": true, "_x": true, "-": true, strings.Repeat("a", 63): true,
		"": false, "bad name": false, strings.Repeat("a", 64): false, "a/b": false, "a;b": false, "a=b": false, "ä": false, "a\n": false,
	} {
		if got := DumpableName(name); got != want {
			t.Errorf("DumpableName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestDumpDatabaseNames(t *testing.T) {
	ctx := context.Background()
	var asked []string
	pg := execFunc(func(ec dockerapi.ExecCreate, stdin string) (string, int, string) {
		asked = append(asked, ec.Cmd[0]+" "+stdin)
		return hexLines("shop", "postgres", "bad name", "a\nb"), 0, ""
	})
	got, err := DatabaseNames(ctx, pg, dumpPG)
	if err != nil || !slices.Equal(got, []string{"a\nb", "bad name", "postgres", "shop"}) {
		t.Errorf("PostgreSQL databases %q, %v; want every database that is no template, sorted", got, err)
	}
	if len(asked) != 1 || !strings.HasPrefix(asked[0], "psql ") || !strings.Contains(asked[0], "NOT datistemplate") {
		t.Errorf("PostgreSQL was asked %q", asked)
	}
	my := execFunc(func(dockerapi.ExecCreate, string) (string, int, string) {
		return hexLines("information_schema", "My.App-1", "mysql", "performance_schema", "shop", "sys"), 0, ""
	})
	if got, err := DatabaseNames(ctx, my, dumpMy); err != nil || !slices.Equal(got, []string{"My.App-1", "shop"}) {
		t.Errorf("MySQL databases %q, %v; want the two that are not the engine's own", got, err)
	}
	// An answer that cannot be read is an error, never a shorter list.
	for name, answer := range map[string]string{"not hexadecimal": hexLines("shop") + "zz\n", "cut off": strings.Repeat("A", maxSQLOutput)} {
		bad := execFunc(func(dockerapi.ExecCreate, string) (string, int, string) { return answer, 0, "" })
		if got, err := DatabaseNames(ctx, bad, dumpPG); err == nil {
			t.Errorf("%s: an unreadable answer listed %d databases without an error", name, len(got))
		}
	}
	failing := execFunc(func(dockerapi.ExecCreate, string) (string, int, string) { return "", 2, "psql: error: s3cretPW" })
	if _, err := DatabaseNames(ctx, failing, dumpMy); err == nil || strings.Contains(err.Error(), "s3cretPW") {
		t.Errorf("a failed listing answered %v, want an error without the password", err)
	}
}

func TestDumpGlobalsPostgres(t *testing.T) {
	ctx := context.Background()
	var cmds []dockerapi.ExecCreate
	api := execFunc(func(ec dockerapi.ExecCreate, _ string) (string, int, string) {
		cmds = append(cmds, ec)
		return "CREATE ROLE app;\nALTER ROLE app WITH LOGIN PASSWORD 'SCRAM-SHA-256$4096:x';\n", 0, ""
	})
	got, err := GlobalsDump(ctx, api, dumpPG)
	if err != nil || !strings.Contains(string(got), "CREATE ROLE app;") {
		t.Fatalf("globals %q, %v", got, err)
	}
	if want := []string{"pg_dumpall", "--globals-only", "-U", "postgres"}; len(cmds) != 1 || !slices.Equal(cmds[0].Cmd, want) || cmds[0].User != "postgres" {
		t.Errorf("globals ran %+v, want %q as postgres", cmds, want)
	}
	failing := execFunc(func(dockerapi.ExecCreate, string) (string, int, string) {
		return "CREATE ROLE app;\n", 1, "pg_dumpall: error: connection failed"
	})
	if got, err := GlobalsDump(ctx, failing, dumpPG); errcode.From(err).Code != errcode.DatabasesEngineRefused || got != nil ||
		!strings.Contains(errcode.From(err).Detail, "connection failed") {
		t.Errorf("a pg_dumpall that exits 1 answered %q, %v; want its error and no globals", got, err)
	}
	huge := execFunc(func(dockerapi.ExecCreate, string) (string, int, string) {
		return strings.Repeat("x", maxGlobals+1), 0, ""
	})
	if got, err := GlobalsDump(ctx, huge, dumpPG); err == nil {
		t.Errorf("globals past the limit answered %d bytes without an error", len(got))
	}
}

func TestMySQLGlobals(t *testing.T) {
	ctx := context.Background()
	create := map[string]string{
		"'app'@'%'":               "CREATE USER `app`@`%` IDENTIFIED WITH 'caching_sha2_password' AS 0x24412430303524AB REQUIRE NONE PASSWORD EXPIRE DEFAULT ACCOUNT UNLOCK",
		"'root'@'%'":              "CREATE USER `root`@`%` IDENTIFIED WITH 'caching_sha2_password' AS 0x2441243030352401 REQUIRE NONE",
		"'root'@'localhost'":      "CREATE USER `root`@`localhost` IDENTIFIED WITH 'caching_sha2_password' AS 0x2441243030352402 REQUIRE NONE",
		"'mysql.sys'@'localhost'": "CREATE USER `mysql.sys`@`localhost` IDENTIFIED WITH 'caching_sha2_password' AS 0x2441243030352403 ACCOUNT LOCK",
	}
	// mysql --batch prints a backslash doubled: the grant is on `app\_db`.
	grants := map[string]string{
		"'app'@'%'":               "GRANT USAGE ON *.* TO `app`@`%`\nGRANT ALL PRIVILEGES ON `app\\\\_db`.* TO `app`@`%`\n",
		"'root'@'%'":              "GRANT ALL PRIVILEGES ON *.* TO `root`@`%` WITH GRANT OPTION\n",
		"'root'@'localhost'":      "GRANT ALL PRIVILEGES ON *.* TO `root`@`localhost` WITH GRANT OPTION\n",
		"'mysql.sys'@'localhost'": "GRANT USAGE ON *.* TO `mysql.sys`@`localhost`\n",
	}
	accounts := [][2]string{{"app", "%"}, {"mysql.sys", "localhost"}, {"root", "%"}, {"root", "localhost"}}
	var scripts []string
	api := execFunc(func(ec dockerapi.ExecCreate, stdin string) (string, int, string) {
		if !slices.Equal(ec.Env, []string{"MYSQL_PWD=s3cretPW"}) || strings.Contains(strings.Join(ec.Cmd, " "), "s3cretPW") {
			t.Errorf("exec %+v, want the password in the environment only", ec)
		}
		scripts = append(scripts, stdin)
		if strings.Contains(stdin, "mysql.user") {
			var b strings.Builder
			for _, a := range accounts {
				b.WriteString(strings.ToUpper(hex.EncodeToString([]byte(a[0]))) + ":" + strings.ToUpper(hex.EncodeToString([]byte(a[1]))) + "\n")
			}
			return b.String(), 0, ""
		}
		var b strings.Builder
		for line := range strings.Lines(stdin) {
			line = strings.TrimSuffix(strings.TrimSpace(line), ";")
			if a, ok := strings.CutPrefix(line, "SHOW CREATE USER "); ok {
				b.WriteString(create[a] + "\n")
			}
			if a, ok := strings.CutPrefix(line, "SHOW GRANTS FOR "); ok {
				b.WriteString(grants[a])
			}
		}
		return b.String(), 0, ""
	})
	got, err := GlobalsDump(ctx, api, dumpMy)
	if err != nil {
		t.Fatal(err)
	}
	want := "CREATE USER IF NOT EXISTS `app`@`%` IDENTIFIED WITH 'caching_sha2_password' AS 0x24412430303524AB REQUIRE NONE PASSWORD EXPIRE DEFAULT ACCOUNT UNLOCK;\n" +
		"GRANT USAGE ON *.* TO `app`@`%`;\n" +
		"GRANT ALL PRIVILEGES ON `app\\_db`.* TO `app`@`%`;\n"
	if string(got) != want {
		t.Errorf("globals:\n%s\nwant:\n%s", got, want)
	}
	if len(scripts) != 2 || !strings.HasPrefix(scripts[1], "SET SESSION print_identified_with_as_hex = 1;\n") ||
		strings.Contains(scripts[1], "root") || strings.Contains(scripts[1], "mysql.sys") {
		t.Errorf("the statements asked were %q, want the accounts then app's alone, hashes in hexadecimal", scripts)
	}

	// An account whose name cannot be written safely fails the globals;
	// it is never left out.
	accounts = append(accounts, [2]string{"o'brien", "%"})
	if got, err := GlobalsDump(ctx, api, dumpMy); errcode.From(err).Code != errcode.DatabasesNameUnsupported || got != nil {
		t.Errorf("an account with a quote in its name answered %q, %v; want databases.name_unsupported", got, err)
	}
	accounts = accounts[:4]

	// An answer with a line that is neither statement, or with fewer
	// accounts than asked for, is an error.
	create["'app'@'%'"] = "ERROR 1141 (42000): There is no such grant"
	if got, err := GlobalsDump(ctx, api, dumpMy); err == nil {
		t.Errorf("an unexpected line answered %q without an error", got)
	}
}

// Once its last user is dropped, an instance has no account but root and
// MySQL's own. Its dump is stored too, by a restic that fails on an empty
// input.
func TestMySQLGlobalsWithoutAccounts(t *testing.T) {
	api := execFunc(func(_ dockerapi.ExecCreate, stdin string) (string, int, string) {
		if !strings.Contains(stdin, "mysql.user") {
			t.Errorf("asked %q, want the list of accounts alone", stdin)
		}
		return "6D7973716C2E737973:6C6F63616C686F7374\n726F6F74:6C6F63616C686F7374\n", 0, ""
	})
	got, err := GlobalsDump(context.Background(), api, dumpMy)
	if err != nil || !strings.HasPrefix(string(got), "-- ") || strings.Index(string(got), "\n") != len(got)-1 {
		t.Errorf("the globals of an instance without accounts are %q, %v; want one line that is a comment", got, err)
	}
}

// A default role is set after the grants: a CREATE USER that names a role
// not made or granted yet does not load, and the client stops there.
func TestMySQLGlobalsDefaultRole(t *testing.T) {
	ctx := context.Background()
	appCreate := "CREATE USER `app`@`%` IDENTIFIED WITH 'caching_sha2_password' AS 0x2441 DEFAULT ROLE `readers`@`%`,`writers`@`%` REQUIRE NONE ACCOUNT UNLOCK ATTRIBUTE '{\"comment\": \"x DEFAULT ROLE y\"}'"
	answer := func(create string) execFunc {
		return func(_ dockerapi.ExecCreate, stdin string) (string, int, string) {
			if strings.Contains(stdin, "mysql.user") {
				return "617070:25\n72656164657273:25\n", 0, ""
			}
			return create + "\n" +
				"GRANT USAGE ON *.* TO `app`@`%`\nGRANT `readers`@`%`,`writers`@`%` TO `app`@`%`\n" +
				"CREATE USER `readers`@`%` IDENTIFIED WITH 'caching_sha2_password' REQUIRE NONE ACCOUNT LOCK ATTRIBUTE '{\"comment\": \"no DEFAULT ROLE `a`@`b` REQUIRE here\"}'\n" +
				"GRANT USAGE ON *.* TO `readers`@`%`\n", 0, ""
		}
	}
	got, err := GlobalsDump(ctx, answer(appCreate), dumpMy)
	if err != nil {
		t.Fatal(err)
	}
	want := "CREATE USER IF NOT EXISTS `app`@`%` IDENTIFIED WITH 'caching_sha2_password' AS 0x2441 REQUIRE NONE ACCOUNT UNLOCK ATTRIBUTE '{\"comment\": \"x DEFAULT ROLE y\"}';\n" +
		"CREATE USER IF NOT EXISTS `readers`@`%` IDENTIFIED WITH 'caching_sha2_password' REQUIRE NONE ACCOUNT LOCK ATTRIBUTE '{\"comment\": \"no DEFAULT ROLE `a`@`b` REQUIRE here\"}';\n" +
		"GRANT USAGE ON *.* TO `app`@`%`;\n" +
		"GRANT `readers`@`%`,`writers`@`%` TO `app`@`%`;\n" +
		"GRANT USAGE ON *.* TO `readers`@`%`;\n" +
		"ALTER USER `app`@`%` DEFAULT ROLE `readers`@`%`,`writers`@`%`;\n"
	if string(got) != want {
		t.Errorf("globals:\n%s\nwant:\n%s", got, want)
	}
	// A clause the module cannot read fails the dump; it is never written
	// as it came or dropped.
	bad := strings.Replace(appCreate, "`readers`@`%`,`writers`@`%`", "ALL", 1)
	if got, err := GlobalsDump(ctx, answer(bad), dumpMy); err == nil {
		t.Errorf("a default role clause that is no list of roles answered %q without an error", got)
	}
}

func TestLoadCommands(t *testing.T) {
	for _, db := range []string{"shop", "My.App-1", "-rf", "_x"} {
		my := LoadCmd(dumpMy, db)
		if want := []string{"mysql", "-uroot", "--database=" + db}; !slices.Equal(my.Cmd, want) ||
			!slices.Equal(my.Env, []string{"MYSQL_PWD=s3cretPW"}) || !my.AttachStdin {
			t.Errorf("MySQL load into %q is %+v, want %q with the password in the environment", db, my, want)
		}
		if strings.Contains(strings.Join(my.Cmd, " "), "s3cretPW") {
			t.Errorf("MySQL load into %q names the password: %q", db, my.Cmd)
		}
	}
	for name, engine := range map[string]string{"shop_copy": EnginePostgres, "_x": EngineMySQL} {
		if err := CheckDatabaseName(engine, "/newName", name); err != nil {
			t.Errorf("CheckDatabaseName(%s, %q) = %v, want it taken", engine, name, err)
		}
	}
	for name, engine := range map[string]string{"postgres": EnginePostgres, "pg_x": EnginePostgres, "mysql": EngineMySQL, "Shop": EngineMySQL, "a-b": EnginePostgres} {
		err := CheckDatabaseName(engine, "/newName", name)
		if e := errcode.From(err); err == nil || e.Code != errcode.InvalidInput || len(e.Fields) != 1 || e.Fields[0].Path != "/newName" {
			t.Errorf("CheckDatabaseName(%s, %q) = %v, want invalid_input at /newName", engine, name, err)
		}
	}
}

// endsEarly is an instance whose commands end before their input does.
type endsEarly struct {
	exit   int
	stderr string
}

func (e endsEarly) ExecAttach(_ context.Context, _ string, _ dockerapi.ExecCreate, _ io.Reader, stdout io.Writer) (int, []byte, error) {
	_, _ = io.WriteString(stdout, "answer\n")
	return e.exit, []byte(e.stderr), fmt.Errorf("dockerapi: exec attach: stdin: %w", dockerapi.ErrInputLeft)
}

// A client that cannot sign in ends before it read its statements: what it
// said and its exit status count, not the input it left.
func TestCommandThatEndsEarlyIsJudgedByItsExit(t *testing.T) {
	ctx := context.Background()
	pg := dumpPG
	pg.SuperPassword = "s3cretPW"
	refused := endsEarly{2, "psql: error: FATAL:  the database system is starting up"}
	for name, run := range map[string]func(api Execer) error{
		"a statement":       func(api Execer) error { _, err := execSQL(ctx, api, pg, "", "SELECT 1;\n", nil); return err },
		"the globals":       func(api Execer) error { return RestoreGlobals(ctx, api, pg, []byte("CREATE ROLE a;\n")) },
		"the MySQL globals": func(api Execer) error { return RestoreGlobals(ctx, api, dumpMy, []byte("CREATE USER a;\n")) },
	} {
		if err := run(refused); errcode.From(err).Code != errcode.DatabasesEngineRefused || !strings.Contains(err.Error(), "starting up") {
			t.Errorf("%s answered %v, want %s with what the client said", name, err, errcode.DatabasesEngineRefused)
		}
		if err := run(endsEarly{}); err != nil {
			t.Errorf("%s that ended with exit status 0 answered %v", name, err)
		}
	}
}

// The owner of a database can change most settings for everybody who connects
// to it, and can put a function or an operator beside the server's own, which
// wins where it fits a call better. Every command that reaches PostgreSQL
// therefore brings its own settings. fakeDocker holds the module's actions and
// reads to that, whichever a test runs.
func TestEverySessionIsPinned(t *testing.T) {
	ctx := t.Context()
	for major, pinned := range map[string]string{"15": pinned15, "16": pinned16, "17": pinned17, "18": pinned17, "19": pinned17} {
		pg := dumpPG
		pg.Major, pg.SuperPassword = major, "s3cretPW"
		var ran []dockerapi.ExecCreate
		api := execFunc(func(ec dockerapi.ExecCreate, _ string) (string, int, string) {
			ran = append(ran, ec)
			return "", 0, ""
		})
		dump, err := DumpCmd(ctx, api, pg, "app")
		if err != nil || len(ran) != 1 {
			t.Fatalf("the dump command asks %d questions (%v), want one", len(ran), err)
		}
		ran = append(ran, dump, DumpListCmd(pg), DumpNamesCmd(pg), LoadDumpCmd(pg, "app", testLoader, true, true))
		commands := len(ran)
		if _, err := execSQL(ctx, api, pg, "app", "SELECT 1;\n", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := GlobalsDump(ctx, api, pg); err != nil {
			t.Fatal(err)
		}
		if err := RestoreGlobals(ctx, api, pg, []byte("CREATE ROLE a;\n")); err != nil {
			t.Fatal(err)
		}
		if len(ran) != commands+4 {
			t.Fatalf("%d sessions ran, want one for the statement, one for the dump of the globals and two for their load", len(ran)-commands)
		}
		for _, ec := range ran {
			if ec.User != "postgres" || !slices.Contains(ec.Env, pinned) {
				t.Errorf("series %s: %q runs as %s with the environment %q, want %q", major, ec.Cmd, ec.User, ec.Env, pinned)
			}
		}
	}
}

// globalsExecs records the execs of a RestoreGlobals call.
type globalsExecs struct {
	cmds   [][]string
	inputs []string
	envs   [][]string
	exit   map[int]int
	// stderr is what an exec, by its number, prints in place of MySQL's
	// error line.
	stderr map[int]string
}

func (g *globalsExecs) run(ec dockerapi.ExecCreate, stdin string) (string, int, string) {
	g.cmds, g.inputs, g.envs = append(g.cmds, ec.Cmd), append(g.inputs, stdin), append(g.envs, ec.Env)
	n := len(g.cmds) - 1
	if text, ok := g.stderr[n]; ok {
		return "", g.exit[n], text
	}
	return "", g.exit[n], "ERROR 1396 (HY000): boom s3cretPW"
}

// cancelledLoad is an instance whose globals load ends the caller's context.
type cancelledLoad struct {
	cancel context.CancelFunc
	live   []bool
}

func (c *cancelledLoad) ExecAttach(ctx context.Context, _ string, _ dockerapi.ExecCreate, stdin io.Reader, _ io.Writer) (int, []byte, error) {
	_, _ = io.ReadAll(stdin)
	c.live = append(c.live, ctx.Err() == nil)
	if len(c.live) == 1 {
		c.cancel()
		return 0, nil, context.Canceled
	}
	return 0, nil, nil
}

func TestRestoreGlobals(t *testing.T) {
	ctx := context.Background()
	pg := dumpPG
	pg.SuperPassword = "s3cretPW"

	t.Run("postgres", func(t *testing.T) {
		g := &globalsExecs{}
		file := "CREATE ROLE app;\nALTER ROLE postgres WITH SUPERUSER PASSWORD 'SCRAM-SHA-256$old';\n"
		if err := RestoreGlobals(ctx, execFunc(g.run), pg, []byte(file)); err != nil {
			t.Fatal(err)
		}
		if len(g.cmds) != 2 {
			t.Fatalf("execs %q, want the globals and then the password", g.cmds)
		}
		load := g.cmds[0]
		if load[0] != "psql" || !slices.Contains(load, "postgres") || strings.Contains(strings.Join(load, " "), "ON_ERROR_STOP") {
			t.Errorf("the globals run through %q, want psql as postgres without ON_ERROR_STOP", load)
		}
		// The session sets the sealed password itself as its last statement:
		// one that is cut loose from the restore still ends on it.
		// The file may have turned statement logging back on, or left a
		// transaction aborted, in which every later statement fails and is
		// logged: the session ends the transaction and turns logging off
		// again before the statement that holds the password.
		// It sets a verifier of the password, which the file's last statement
		// could otherwise make the server log.
		_, verifier, _ := strings.Cut(strings.TrimSuffix(g.inputs[1], "';\n"), "ALTER ROLE postgres PASSWORD '")
		salt, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(strings.Split(verifier+"$", "$")[1], "4096:"))
		if err != nil || len(salt) != 16 {
			t.Fatalf("the second exec read %q, want a SCRAM-SHA-256 verifier with a salt of 16 bytes", g.inputs[1])
		}
		if want, err := pgVerifier("s3cretPW", salt); err != nil || verifier != want {
			t.Errorf("the verifier is %q, want %q of the superuser's password (%v)", verifier, want, err)
		}
		reset := "ALTER ROLE postgres PASSWORD '" + verifier + "';\n"
		if !strings.Contains(g.inputs[0], file) || !strings.HasSuffix(g.inputs[0], "\nROLLBACK;\n"+pgUnlogged+reset) {
			t.Errorf("psql read %q, want the globals file, then a rollback, logging turned off again and the superuser's password", g.inputs[0])
		}
		if !strings.HasSuffix(g.inputs[1], reset) || !strings.Contains(strings.Join(g.cmds[1], " "), "ON_ERROR_STOP=1") {
			t.Errorf("the second exec %q read %q, want the superuser's password set back, stopping at an error", g.cmds[1], g.inputs[1])
		}
		for i, in := range g.inputs {
			if !strings.HasPrefix(in, pgUnlogged) {
				t.Errorf("exec %d does not turn statement logging off first: %q", i, in)
			}
			if strings.Contains(strings.Join(g.cmds[i], " ")+in, "s3cretPW") {
				t.Errorf("exec %d names the password: %q reads %q", i, g.cmds[i], in)
			}
		}
	})

	t.Run("mysql", func(t *testing.T) {
		g := &globalsExecs{}
		file := "CREATE USER IF NOT EXISTS `app`@`%`;\nGRANT SELECT ON *.* TO `app`@`%`;\n"
		if err := RestoreGlobals(ctx, execFunc(g.run), dumpMy, []byte(file)); err != nil {
			t.Fatal(err)
		}
		if len(g.cmds) != 2 || g.cmds[0][0] != "mysql" || g.inputs[0] != file {
			t.Fatalf("execs %q read %q, want the globals through mysql and then the password", g.cmds, g.inputs)
		}
		if g.inputs[1] != "ALTER USER 'root'@'localhost' IDENTIFIED BY 's3cretPW';\n" {
			t.Errorf("the second exec read %q, want root's password set back", g.inputs[1])
		}
		for i := range g.cmds {
			if !slices.Equal(g.envs[i], []string{"MYSQL_PWD=s3cretPW"}) || strings.Contains(strings.Join(g.cmds[i], " "), "s3cretPW") {
				t.Errorf("exec %d: %q with %q, want the password in the environment only", i, g.cmds[i], g.envs[i])
			}
		}
	})

	t.Run("an empty file still sets the password back", func(t *testing.T) {
		g := &globalsExecs{}
		if err := RestoreGlobals(ctx, execFunc(g.run), dumpMy, nil); err != nil {
			t.Fatal(err)
		}
		if len(g.cmds) != 1 || !strings.HasPrefix(g.inputs[0], "ALTER USER 'root'@'localhost'") {
			t.Errorf("execs %q read %q, want only the password", g.cmds, g.inputs)
		}
	})

	exists := "ERROR:  role \"app\" already exists\nERROR:  role \"postgres\" already exists\nERROR:  tablespace \"fast\" already exists\n"

	t.Run("postgres roles and tablespaces that exist are no failure", func(t *testing.T) {
		g := &globalsExecs{stderr: map[int]string{0: exists}}
		if err := RestoreGlobals(ctx, execFunc(g.run), pg, []byte("CREATE ROLE app;\n")); err != nil {
			t.Fatalf("err %v, want none for roles that exist", err)
		}
	})

	t.Run("another postgres error fails the load though psql exits 0", func(t *testing.T) {
		g := &globalsExecs{stderr: map[int]string{0: exists + "ERROR:  role \"ghost\" does not exist s3cretPW\n" +
			"LINE 1: ALTER ROLE ghost PASSWORD 'SCRAM-SHA-256$x'\nERROR:  permission denied\n"}}
		err := RestoreGlobals(ctx, execFunc(g.run), pg, []byte("ALTER ROLE ghost PASSWORD 'SCRAM-SHA-256$x';\n"))
		e := errcode.From(err)
		if err == nil || e.Code != errcode.DatabasesEngineRefused || !strings.Contains(e.Detail, `role "ghost" does not exist`) || !strings.Contains(e.Detail, "1 more") {
			t.Fatalf("err %v, want %s that names the ghost line and one more", err, errcode.DatabasesEngineRefused)
		}
		if strings.Contains(e.Detail, "SCRAM") || strings.Contains(e.Detail, "LINE") || strings.Contains(e.Detail, "s3cretPW") || strings.Contains(e.Detail, "already exists") {
			t.Errorf("detail %q holds the statement's text, the password or an expected error", e.Detail)
		}
		if len(g.cmds) != 2 || !strings.Contains(g.inputs[1], "ALTER ROLE postgres PASSWORD") {
			t.Errorf("execs %q, want the password set back after the failed load", g.cmds)
		}
	})

	t.Run("a password hash psql quotes is not shown", func(t *testing.T) {
		md5 := "md5" + strings.Repeat("0a", 16)
		g := &globalsExecs{stderr: map[int]string{0: "ERROR:  syntax error at or near \"SCRAM-SHA-256$4096:c2FsdA==$abc:def\"\n"}}
		err := RestoreGlobals(ctx, execFunc(g.run), pg, []byte("x;\n"))
		if d := errcode.From(err).Detail; err == nil || !strings.Contains(d, "syntax error at or near") || strings.Contains(d, "c2FsdA") {
			t.Errorf("err %v, want the error named without the hash", err)
		}
		g = &globalsExecs{stderr: map[int]string{0: "ERROR:  syntax error at or near \"" + md5 + "\"\n"}}
		err = RestoreGlobals(ctx, execFunc(g.run), pg, []byte("x;\n"))
		if d := errcode.From(err).Detail; err == nil || strings.Contains(d, md5) {
			t.Errorf("err %v, want the error named without the hash", err)
		}
	})

	t.Run("the password is set back though the load ended the context", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		defer cancel()
		c := &cancelledLoad{cancel: cancel}
		if err := RestoreGlobals(cctx, c, pg, []byte("CREATE ROLE app;\n")); err == nil {
			t.Fatal("no error for a load that was cancelled")
		}
		if !slices.Equal(c.live, []bool{true, true}) {
			t.Errorf("contexts live at the execs: %v, want the reset on one that has not ended", c.live)
		}
	})

	t.Run("a failed load is an error, and the password is still set back", func(t *testing.T) {
		g := &globalsExecs{exit: map[int]int{0: 1}}
		err := RestoreGlobals(ctx, execFunc(g.run), dumpMy, []byte("GRANT x;\n"))
		if e := errcode.From(err); err == nil || e.Code != errcode.DatabasesEngineRefused || strings.Contains(err.Error(), "s3cretPW") {
			t.Fatalf("err %v, want %s without the password", err, errcode.DatabasesEngineRefused)
		}
		if len(g.cmds) != 2 {
			t.Errorf("execs %q, want the password set back after the failed load", g.cmds)
		}
	})

	t.Run("a password that cannot be set back is an error", func(t *testing.T) {
		g := &globalsExecs{exit: map[int]int{1: 1}}
		err := RestoreGlobals(ctx, execFunc(g.run), dumpMy, []byte("GRANT x;\n"))
		if err == nil || !strings.Contains(err.Error(), "password") || strings.Contains(err.Error(), "s3cretPW") ||
			errcode.From(err).Code != errcode.DatabasesEngineRefused {
			t.Fatalf("err %v, want %s that names the superuser's password and does not hold it", err, errcode.DatabasesEngineRefused)
		}
	})

	t.Run("a password that is not letters and digits runs nothing", func(t *testing.T) {
		g := &globalsExecs{}
		odd := dumpMy
		odd.SuperPassword = "a'b"
		if err := RestoreGlobals(ctx, execFunc(g.run), odd, []byte("GRANT x;\n")); err == nil || len(g.cmds) != 0 {
			t.Fatalf("err %v after %d execs, want a refusal before any", err, len(g.cmds))
		}
	})
}

// The exchange of RFC 7677 section 3 for the password "pencil" proves both
// keys of the verifier.
func TestPgVerifier(t *testing.T) {
	decode := func(s string) []byte {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	mac := func(key []byte) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte("n=user,r=rOprNGfwEbeRWgbNEkqO,r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0,s=W22ZaJ0SNY7soEsUEjb6gQ==,i=4096," +
			"c=biws,r=rOprNGfwEbeRWgbNEkqO%hvYDpWUa2RaTCAfuxFIlj)hNlF$k0"))
		return h.Sum(nil)
	}
	got, err := pgVerifier("pencil", decode("W22ZaJ0SNY7soEsUEjb6gQ=="))
	if err != nil {
		t.Fatal(err)
	}
	head, keys, _ := strings.Cut(strings.TrimPrefix(got, "SCRAM-SHA-256$"), "$")
	stored, server, ok := strings.Cut(keys, ":")
	if !ok || head != "4096:W22ZaJ0SNY7soEsUEjb6gQ==" || !strings.HasPrefix(got, "SCRAM-SHA-256$") {
		t.Fatalf("verifier %q, want SCRAM-SHA-256$4096:<salt>$<stored key>:<server key>", got)
	}
	if sig := mac(decode(server)); !bytes.Equal(sig, decode("6rriTRBi23WpRR/wtup+mMhUZUn/dB5nLTJRsjl95G4=")) {
		t.Errorf("the server key signs %x, not the exchange's signature", sig)
	}
	clientKey := mac(decode(stored))
	for i, b := range decode("dHzbZapWIk4jUhN+Ute9ytag9zjfMHgsqmmiz7AndVQ=") {
		clientKey[i] ^= b
	}
	if sum := sha256.Sum256(clientKey); !bytes.Equal(sum[:], decode(stored)) {
		t.Error("the stored key does not take the exchange's client proof")
	}
}

// An engine that lets nobody in refused no statement.
func TestStatementWhileTheEngineIsNotReady(t *testing.T) {
	pg := Instance{Name: "pg1", Engine: EnginePostgres, Major: "17", Container: "darkpanel-db-pg1"}
	my := Instance{Name: "my1", Engine: EngineMySQL, Major: "8.4", Container: "darkpanel-db-my1", SuperPassword: rigSuper}
	const socket = `psql: error: connection to server on socket "/var/run/postgresql/.s.PGSQL.5432" failed: `
	for _, c := range []struct {
		inst   Instance
		stderr string
		want   errcode.Code
	}{
		{pg, socket + "FATAL:  the database system is shutting down\n", errcode.DatabasesNotReady},
		{pg, socket + "FATAL:  the database system is starting up\n", errcode.DatabasesNotReady},
		{pg, socket + "No such file or directory\n\tIs the server running locally and accepting connections on that socket?\n", errcode.DatabasesNotReady},
		{pg, socket + "FATAL:  database \"x\" does not exist\n", errcode.DatabasesEngineRefused},
		{pg, "ERROR:  the database system is odd\n", errcode.DatabasesEngineRefused},
		{my, "ERROR 2002 (HY000): Can't connect to local MySQL server through socket '/var/run/mysqld/mysqld.sock' (2)\n", errcode.DatabasesNotReady},
		{my, "ERROR 1064 (42000) at line 1: You have an error in your SQL syntax\n", errcode.DatabasesEngineRefused},
	} {
		d := newFakeDocker()
		d.execExit, d.execStderr = 2, c.stderr
		_, err := execSQL(t.Context(), d, c.inst, "", "SELECT 1;", nil)
		if e := errcode.From(err); e.Code != c.want || c.want == errcode.DatabasesNotReady && !strings.Contains(e.Detail, "instance "+c.inst.Name+" takes no connections now") {
			t.Errorf("%q: %v, want %s", c.stderr, err, c.want)
		}
	}
}

// Docker starts nothing in a container that does not run, and no wait helps there.
func TestStatementInAContainerThatDoesNotRun(t *testing.T) {
	inst := Instance{Name: "pg1", Engine: EnginePostgres, Major: "17", Container: "darkpanel-db-pg1"}
	for message, want := range map[string]string{
		"container 0123 is not running":                                     "instance pg1 is not running; start it",
		"container 0123 is paused, unpause the container before exec":       "instance pg1 is paused; resume its container with docker unpause on the host",
		"Container 0123 is restarting, wait until the container is running": "instance pg1 takes no connections now, as its container restarts; try again in a moment",
	} {
		d := conflictExec{message}
		_, err := execSQL(t.Context(), d, inst, "", "SELECT 1;", nil)
		if e := errcode.From(err); e.Code != errcode.DatabasesNotReady || e.Detail != want {
			t.Errorf("%q: %v, want %q", message, err, want)
		}
	}
}

// conflictExec is an Engine that refuses every exec with its message.
type conflictExec struct{ message string }

func (d conflictExec) ExecAttach(context.Context, string, dockerapi.ExecCreate, io.Reader, io.Writer) (int, []byte, error) {
	return 0, nil, &dockerapi.APIError{StatusCode: http.StatusConflict, Message: d.message}
}
