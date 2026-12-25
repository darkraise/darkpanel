package databases

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// The tests of this file run the module's own statements, dumps and loads on
// the official images, since only an engine can say what they do. They need
// Docker, so they run only when DARKPANEL_DOCKER_LIVE=1. Each server gets a
// container without a network, which is removed with its volume at the end.

const livePW = "LivePassword0123456789"

// liveServer is a server of one release series.
type liveServer struct {
	api  *dockerapi.Client
	inst Instance
}

func startServer(t *testing.T, engine, major string) liveServer {
	t.Helper()
	if os.Getenv("DARKPANEL_DOCKER_LIVE") != "1" {
		t.Skip("set DARKPANEL_DOCKER_LIVE=1 to run database servers in containers")
	}
	m, _ := majorOf(engine, major)
	e, _ := engineOf(engine)
	name := fmt.Sprintf("dp-live-%s%s-%d", engine, major, time.Now().UnixNano())
	docker := func(args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		return exec.CommandContext(ctx, "docker", args...).CombinedOutput() //nolint:gosec // G204: a test's own arguments
	}
	t.Cleanup(func() {
		if out, err := docker("rm", "-f", "-v", name); err != nil {
			t.Errorf("container %s may be left: %v: %s", name, err, out)
		}
	})
	if out, err := docker("run", "-d", "--name", name, "--network", "none", "--memory", "900m", "-e", e.passwordEnv+"="+livePW, m.Image()); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	s := liveServer{api: dockerapi.New(dockerapi.DefaultSocket), inst: Instance{Name: "live", Engine: engine, Major: major, Container: name, SuperPassword: livePW}}
	t.Cleanup(s.api.Close)
	for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(time.Second) {
		code, _, err := s.api.ExecAttach(t.Context(), name, dockerapi.ExecCreate{Cmd: e.health[1:]}, nil, io.Discard)
		if err == nil && code == 0 {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s %s does not answer: %d, %v", engine, major, code, err)
		}
	}
}

// liveMajors runs test on a server of each series of engine.
func liveMajors(t *testing.T, engine string, test func(*testing.T, liveServer)) {
	for _, m := range Majors {
		if m.Engine == engine {
			t.Run(m.Version, func(t *testing.T) { test(t, startServer(t, engine, m.Version)) })
		}
	}
}

func (s liveServer) script(t *testing.T, sc script) {
	t.Helper()
	if _, err := run(t.Context(), s.api, s.inst, sc); err != nil {
		t.Fatal(err)
	}
}

// super runs sql in db as the superuser and answers what it printed.
func (s liveServer) super(t *testing.T, db, sql string) string {
	t.Helper()
	out, err := execSQL(t.Context(), s.api, s.inst, db, sql, nil)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return strings.TrimSpace(string(out))
}

// user creates user as databases.user.create does; its password is pw and
// its name.
func (s liveServer) user(t *testing.T, name, db, access string) {
	t.Helper()
	lit, err := sqlSecret("pw" + name)
	if err != nil {
		t.Fatal(err)
	}
	s.script(t, createUserScript(s.inst.Engine, name, lit, db, access))
}

// as signs user in over TCP and runs sql in db.
func (s liveServer) as(t *testing.T, user, db, sql string) (string, error) {
	t.Helper()
	ec := dockerapi.ExecCreate{Cmd: []string{"psql", "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-h", "127.0.0.1", "-U", user, "-d", db, "-c", sql},
		Env: []string{"PGPASSWORD=pw" + user}}
	if s.inst.Engine == EngineMySQL {
		ec = dockerapi.ExecCreate{Cmd: []string{"mysql", "-h", "127.0.0.1", "-u", user, "--batch", "--skip-column-names", db, "-e", sql}, Env: []string{"MYSQL_PWD=pw" + user}}
	}
	var out bytes.Buffer
	code, tail, err := s.api.ExecAttach(t.Context(), s.inst.Container, ec, nil, &out)
	if err == nil && code != 0 {
		err = fmt.Errorf("%s: %s", user, bytes.TrimSpace(tail))
	}
	return strings.TrimSpace(out.String()), err
}

func (s liveServer) must(t *testing.T, user, db, sql string) string {
	t.Helper()
	out, err := s.as(t, user, db, sql)
	if err != nil {
		t.Errorf("%s: %v", sql, err)
	}
	return out
}

func (s liveServer) denied(t *testing.T, user, db, sql string) {
	t.Helper()
	if out, err := s.as(t, user, db, sql); err == nil {
		t.Errorf("%s may run %q in %s, which answers %q", user, sql, db, out)
	}
}

func (s liveServer) dump(t *testing.T, db string) []byte {
	t.Helper()
	cmd, err := DumpCmd(t.Context(), s.api, s.inst, db)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code, tail, err := s.api.ExecAttach(t.Context(), s.inst.Container, cmd, nil, &out)
	if err != nil || code != 0 {
		t.Fatalf("the dump of %s ended %d, %v: %s", db, code, err, tail)
	}
	return out.Bytes()
}

func (s liveServer) load(t *testing.T, db string, dump []byte) {
	t.Helper()
	code, tail, err := s.api.ExecAttach(t.Context(), s.inst.Container, LoadCmd(s.inst, db), bytes.NewReader(dump), io.Discard)
	if err != nil || code != 0 {
		t.Errorf("the load into %s of %s %s ended %d, %v: %s", db, s.inst.Engine, s.inst.Major, code, err, tail)
	}
}

// A dump of each MySQL series loads over the database it was taken of, into a
// new one beside it and into a server of either series.
func TestMySQLDumpsLoadLive(t *testing.T) {
	servers := map[string]liveServer{}
	for _, major := range []string{"8.4", "9.7"} {
		s := startServer(t, EngineMySQL, major)
		s.super(t, "", "CREATE DATABASE shop; CREATE TABLE shop.orders (id int PRIMARY KEY, note text); INSERT INTO shop.orders VALUES (1, 'first'), (2, 'second');\n"+
			"CREATE VIEW shop.recent AS SELECT id FROM shop.orders; CREATE TRIGGER shop.upper BEFORE INSERT ON shop.orders FOR EACH ROW SET NEW.note = UPPER(NEW.note);\n"+
			"CREATE FUNCTION shop.answer() RETURNS int DETERMINISTIC RETURN 42; CREATE EVENT shop.tidy ON SCHEDULE EVERY 1 DAY DO DELETE FROM shop.orders WHERE id < 0;\n")
		servers[major] = s
	}
	const count = "SELECT (SELECT COUNT(*) FROM orders), (SELECT COUNT(*) FROM recent), answer();\n"
	for major, s := range servers {
		dump := s.dump(t, "shop")
		s.super(t, "", "DROP TABLE shop.orders;\n")
		s.load(t, "shop", dump)
		if got := s.super(t, "shop", count); got != "2\t2\t42" {
			t.Errorf("%s: the database restored in place answers %q", major, got)
		}
		for other, to := range servers {
			db := "from_" + strings.ReplaceAll(major, ".", "")
			to.super(t, "", "CREATE DATABASE "+db+";\n")
			to.load(t, db, dump)
			if got := to.super(t, db, count); got != "2\t2\t42" {
				t.Errorf("the dump of %s in a new database of %s answers %q", major, other, got)
			}
		}
	}
}

// Every owner of a database reads and writes its tables, whoever of them made
// one and when, a read-only user reads them, and a drop takes all of it back.
func TestPostgresAccessLive(t *testing.T) {
	liveMajors(t, EnginePostgres, func(t *testing.T, s liveServer) {
		if err := createFirst(t.Context(), s.api, s.inst, "app", "app", "pwapp"); err != nil {
			t.Fatal(err)
		}
		s.must(t, "app", "app", "CREATE TABLE orders (id serial PRIMARY KEY, note text); INSERT INTO orders (note) VALUES ('first')")
		s.user(t, "ro", "app", AccessReadOnly)
		s.user(t, "app2", "app", AccessOwner)
		s.user(t, "app3", "app", AccessOwner)
		s.must(t, "app", "app", "CREATE TABLE later (id serial PRIMARY KEY)")
		s.must(t, "app2", "app", "CREATE TABLE second (id serial PRIMARY KEY)")
		s.must(t, "app3", "app", "CREATE TABLE third (id serial PRIMARY KEY)")
		for _, table := range []string{"orders", "later", "second", "third"} {
			for _, owner := range []string{"app", "app2", "app3"} {
				s.must(t, owner, "app", "INSERT INTO "+table+" DEFAULT VALUES; UPDATE "+table+" SET id = id; DELETE FROM "+table+" WHERE id < 0; SELECT count(*) FROM "+table)
			}
			s.must(t, "ro", "app", "SELECT count(*) FROM "+table)
			s.denied(t, "ro", "app", "INSERT INTO "+table+" DEFAULT VALUES")
		}

		// A database that the module creates belongs to the superuser.
		s.script(t, createDatabaseScript(EnginePostgres, "web", "", nil))
		s.user(t, "web", "web", AccessOwner)
		s.user(t, "web2", "web", AccessOwner)
		s.must(t, "web", "web", "CREATE TABLE pages (id serial PRIMARY KEY)")
		s.must(t, "web2", "web", "INSERT INTO pages DEFAULT VALUES")
		for user, db := range map[string]string{"app2": "web", "ro": "web", "web2": "app"} {
			s.denied(t, user, db, "SELECT 1")
		}
		for _, db := range []string{"postgres", "template1"} {
			s.denied(t, "app", db, "SELECT 1")
			s.denied(t, "ro", db, "SELECT 1")
		}

		drop := func(user, db string) facts {
			t.Helper()
			ask := factsScript(EnginePostgres, user, "")
			ask.db = db
			out, err := run(t.Context(), s.api, s.inst, ask)
			if err != nil {
				t.Fatal(err)
			}
			f, err := parseFacts(EnginePostgres, out)
			if err != nil {
				t.Fatal(err)
			}
			return f
		}
		if f := drop("app2", "app"); f.Owned == 0 {
			t.Errorf("a user that made a table is said to own nothing: %+v", f)
		}
		s.super(t, "app", "DROP TABLE public.second; GRANT USAGE ON SCHEMA pg_catalog TO ro; CREATE SCHEMA extra; GRANT USAGE ON SCHEMA extra TO app2;\n")
		for user, left := range map[string]string{"app2": "app", "ro": "app"} {
			if f := drop(user, "app"); !slices.Contains(f.Left, left) {
				t.Errorf("a right on another schema of %s is not named: %+v", user, f)
			}
		}
		s.super(t, "app", "REVOKE USAGE ON SCHEMA pg_catalog FROM ro; DROP SCHEMA extra;\n")
		for _, user := range []string{"app2", "ro"} {
			if f := drop(user, "app"); f.Owned != 0 || len(f.Left) != 0 || !slices.Equal(f.Grants, []string{"app"}) {
				t.Errorf("the drop of %s is refused for nothing: %+v", user, f)
			}
			for _, sc := range dropUserScripts(EnginePostgres, user, []string{"app"}) {
				s.script(t, sc)
			}
		}
		s.must(t, "app", "app", "CREATE TABLE last (id int); INSERT INTO orders DEFAULT VALUES")
	})
}

// An admin who keeps an application's tables in a schema of its own may have
// dropped public. The users of such a database get in, and can be dropped.
func TestPostgresUsersWithoutPublicLive(t *testing.T) {
	liveMajors(t, EnginePostgres, func(t *testing.T, s liveServer) {
		s.script(t, createDatabaseScript(EnginePostgres, "shop", "", nil))
		s.user(t, "early", "shop", AccessOwner)
		s.super(t, "shop", "DROP SCHEMA public CASCADE; CREATE SCHEMA app; CREATE TABLE app.orders (id int);")
		s.user(t, "maker", "shop", AccessOwner)
		s.user(t, "reader", "shop", AccessReadOnly)
		s.must(t, "maker", "shop", "CREATE SCHEMA own; CREATE TABLE own.t (id int); DROP SCHEMA own CASCADE")
		s.must(t, "reader", "shop", "SELECT 1")
		s.denied(t, "reader", "shop", "SELECT * FROM app.orders")
		for _, user := range []string{"early", "maker", "reader"} {
			s.drop(t, user, "shop")
		}
	})
}

// restore restores dump, which was taken of db, over it. earlier is the record of
// a restore before that did not give the users their rights back, "" when there
// is none.
func (s liveServer) restore(t *testing.T, db string, dump []byte, earlier string) {
	t.Helper()
	livePG(s).mustRestoreAs(t, dump, liveRestore{db: db, source: db, earlier: earlier})
}

// cutOff is a restore of dump that ends before it gives the rights back, and
// answers the record that the next one has to go by.
func (s liveServer) cutOff(t *testing.T, db, source string, dump []byte) string {
	t.Helper()
	_, rights := livePG(s).mustRestoreAs(t, dump, liveRestore{db: db, source: source, cut: true})
	return rights
}

// check wants user to be let run each of may in db, and none of mayNot.
func (s liveServer) check(t *testing.T, user, db string, may, mayNot []string) {
	t.Helper()
	for _, sql := range may {
		s.must(t, user, db, sql)
	}
	for _, sql := range mayNot {
		s.denied(t, user, db, sql)
	}
}

// drop takes user out of db and drops it.
func (s liveServer) drop(t *testing.T, user, db string) {
	t.Helper()
	for _, sc := range dropUserScripts(EnginePostgres, user, []string{db}) {
		s.script(t, sc)
	}
}

// A restore in place makes the tables of the dump anew. The users of today
// have the rights on them that they had, and nobody gets one that was closed
// to them or taken from them since.
func TestPostgresRightsOutlastALoadLive(t *testing.T) {
	liveMajors(t, EnginePostgres, rightsOutlastALoad)
}

func rightsOutlastALoad(t *testing.T, s liveServer) {
	if err := createFirst(t.Context(), s.api, s.inst, "app", "app", "pwapp"); err != nil {
		t.Fatal(err)
	}
	t.Run("users made since", func(t *testing.T) {
		s.user(t, "old", "app", AccessReadOnly)
		s.must(t, "app", "app", `CREATE TABLE orders (id serial PRIMARY KEY); CREATE TABLE dropped (id serial PRIMARY KEY); CREATE TABLE secret (id int);
			CREATE TABLE "Odd ""name\ 'é" (id int); CREATE VIEW recent AS SELECT id FROM orders;
			REVOKE SELECT ON secret FROM old; INSERT INTO orders DEFAULT VALUES`)
		dump := s.dump(t, "app")

		s.user(t, "ro", "app", AccessReadOnly)
		s.user(t, "app2", "app", AccessOwner)
		s.must(t, "app", "app", "REVOKE SELECT ON secret FROM ro; GRANT INSERT ON recent TO ro; CREATE TABLE later (id int); DROP TABLE dropped")
		reads := []string{"SELECT FROM orders", "SELECT FROM dropped", "SELECT FROM recent", "SELECT FROM later", `SELECT FROM "Odd ""name\ 'é"`}
		readOnly := []string{"SELECT FROM secret", "INSERT INTO orders DEFAULT VALUES", "INSERT INTO dropped DEFAULT VALUES", "SELECT nextval('orders_id_seq')"}
		s.restore(t, "app", dump, "")
		s.check(t, "old", "app", reads, append(readOnly, "INSERT INTO recent VALUES (7)"))
		s.check(t, "ro", "app", append(reads, "INSERT INTO recent VALUES (7)"), readOnly)
		s.check(t, "app2", "app", append(reads, "SELECT FROM secret", "INSERT INTO orders DEFAULT VALUES", "INSERT INTO dropped DEFAULT VALUES"), []string{"DROP TABLE orders"})
		s.check(t, "app", "app", []string{"DROP TABLE dropped", "DROP TABLE secret"}, nil)

		// The dump knows old, so what it does not give it was closed to it. Of
		// ro and app2 it says nothing.
		s.restore(t, "app", dump, "")
		s.check(t, "old", "app", reads, readOnly)
		s.check(t, "ro", "app", append(reads, "SELECT FROM secret", "INSERT INTO recent VALUES (7)"), readOnly[1:])
		s.check(t, "app2", "app", append(reads, "SELECT FROM secret", "INSERT INTO dropped DEFAULT VALUES"), nil)

		// A load that was cut off took the rights along and tables with it. The
		// next restore goes by what the users had before that one, and by what
		// those made since have.
		s.must(t, "app", "app", "REVOKE SELECT ON orders FROM old")
		earlier := s.cutOff(t, "app", "app", dump)
		s.denied(t, "ro", "app", "SELECT FROM orders")
		s.must(t, "app", "app", "DROP TABLE orders CASCADE")
		s.user(t, "new", "app", AccessReadOnly)
		s.restore(t, "app", dump, earlier)
		s.check(t, "old", "app", []string{"SELECT FROM dropped"}, append(readOnly, "SELECT FROM orders"))
		s.check(t, "ro", "app", append(reads, "INSERT INTO recent VALUES (7)"), readOnly[1:])
		s.check(t, "app2", "app", append(reads, "INSERT INTO orders DEFAULT VALUES"), nil)
		s.check(t, "new", "app", reads, readOnly[1:])

		// What ties the users to the database is still all that a drop takes.
		for _, user := range []string{"old", "ro", "app2", "new"} {
			s.drop(t, user, "app")
		}
	})

	// In the first database the tables belong to a user, and in one that
	// databases.database.create made the superuser's default privileges give
	// rights on what a load makes.
	s.script(t, createDatabaseScript(EnginePostgres, "web", "", nil))
	s.user(t, "web", "web", AccessOwner)
	for db, owner := range map[string]string{"app": "app", "web": "web"} {
		t.Run("rights taken since from users of "+db, func(t *testing.T) {
			dev, second, report := db+"dev", db+"second", db+"report"
			for user, access := range map[string]string{dev: AccessOwner, second: AccessOwner, report: AccessReadOnly} {
				s.user(t, user, db, access)
			}
			s.must(t, dev, db, "CREATE TABLE made (id serial PRIMARY KEY); CREATE TABLE moved (id int)")
			s.must(t, owner, db, `CREATE TABLE bills (id int); CREATE TABLE wages (id int, name text); CREATE TABLE closed (id int); CREATE TABLE gone (id int);
				INSERT INTO closed VALUES (1); REVOKE ALL ON closed FROM `+second+", "+report+"; GRANT UPDATE (name) ON wages TO "+report+"; GRANT SELECT ON bills TO PUBLIC")
			dump := s.dump(t, db)
			// The one way to lower what a user may do.
			s.super(t, db, "ALTER TABLE public.made OWNER TO "+owner+"; ALTER TABLE public.moved OWNER TO "+second+"; DROP TABLE public.gone;\n")
			s.drop(t, dev, db)
			s.user(t, dev, db, AccessReadOnly)
			s.must(t, owner, db, "REVOKE ALL ON wages FROM "+report+"; GRANT SELECT (id) ON wages TO "+report+"; REVOKE ALL ON bills FROM PUBLIC, "+second+"; GRANT SELECT ON bills TO "+second+" WITH GRANT OPTION")

			wants := func(when string) {
				t.Helper()
				s.check(t, dev, db, []string{"SELECT FROM made", "SELECT FROM bills", "SELECT FROM gone", "SELECT name FROM wages"}, []string{
					"DELETE FROM made", "DROP TABLE made", "INSERT INTO moved VALUES (1)", "DELETE FROM bills", "INSERT INTO gone VALUES (1)", "CREATE TABLE mine (id int)"})
				s.check(t, report, db, []string{"SELECT id FROM wages", "SELECT FROM bills", "SELECT FROM gone"}, []string{"SELECT name FROM wages", "UPDATE wages SET name = ''", "SELECT id FROM closed"})
				s.check(t, second, db, []string{"INSERT INTO moved VALUES (1)", "ALTER TABLE moved ADD more int", "GRANT SELECT ON bills TO " + report, "INSERT INTO gone VALUES (1)"},
					[]string{"DELETE FROM bills", "SELECT id FROM closed", "DELETE FROM closed"})
				s.must(t, owner, db, "INSERT INTO made DEFAULT VALUES; CREATE TABLE after (id int)")
				s.check(t, dev, db, []string{"SELECT FROM after"}, []string{"INSERT INTO after VALUES (1)"})
				s.must(t, owner, db, "DROP TABLE after")
				if t.Failed() {
					t.Fatalf("that is %s", when)
				}
			}
			s.restore(t, db, dump, "")
			wants("after a restore")
			earlier := s.cutOff(t, db, db, dump)
			s.super(t, db, "DROP TABLE public.bills, public.made;\n")
			s.restore(t, db, dump, earlier)
			wants("after one that followed a load which was cut off")
			// Only the superuser could load the right that second has passed on.
			s.super(t, db, "DROP TABLE public.bills;\n")
		})
	}

	// A table that its owner closed to a user stays closed when the load makes it
	// anew, whatever became of it since. The dump names viewer only in the rights
	// that later tables give, and clerk on a column too. A database without an
	// owner of its own belongs to the superuser, who then gives rights on what he
	// makes, as when he loads the dump.
	t.Run("tables that were closed", func(t *testing.T) {
		const again = "DROP TABLE salaries; CREATE TABLE salaries (who text, amount int)"
		const read, write = "SELECT amount FROM salaries", "INSERT INTO salaries VALUES ('bob', 1)"
		for i, tt := range []struct {
			name, owner, since string
			may, mayNot        string
			superuser          bool
		}{
			{"dropped", "app", "DROP TABLE salaries", "", read, false},
			{"dropped in a database of the superuser", "", "DROP TABLE salaries", "", read, false},
			{"made again", "app", again, "", read, false},
			{"made again in a database of the superuser", "", again, "", read, false},
			{"made again, and opened by hand for more", "app", again + "; GRANT INSERT ON salaries TO %[1]sviewer, %[1]sclerk", write, read, false},
			{"opened by hand", "app", "GRANT SELECT ON salaries TO %[1]sviewer, %[1]sclerk", read, write, false},
			{"dropped, and later ones are open to all", "app", "DROP TABLE salaries; ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO PUBLIC", "", read, false},
			{"dropped, and later ones are open in every schema", "app", "DROP TABLE salaries; ALTER DEFAULT PRIVILEGES GRANT SELECT ON TABLES TO %[1]sviewer, %[1]sclerk", "", read, false},
			{"dropped, for a load as the superuser", "", "DROP TABLE salaries", "", read, true},
			{"made again, for a load as the superuser", "", again, "", read, true},
		} {
			t.Run(tt.name, func(t *testing.T) {
				db := fmt.Sprintf("pay%d", i)
				boss, viewer, clerk, late := cmp.Or(tt.owner, db+"boss"), db+"viewer", db+"clerk", db+"late"
				s.script(t, createDatabaseScript(EnginePostgres, db, tt.owner, nil))
				if tt.owner == "" {
					s.user(t, boss, db, AccessOwner)
				}
				s.user(t, viewer, db, AccessReadOnly)
				s.user(t, clerk, db, AccessReadOnly)
				s.must(t, boss, db, "CREATE TABLE salaries (who text, amount int); INSERT INTO salaries VALUES ('ann', 4711);"+
					"REVOKE ALL ON salaries FROM "+viewer+", "+clerk+"; GRANT SELECT (who) ON salaries TO "+clerk)
				dump := s.dump(t, db)
				s.must(t, boss, db, strings.ReplaceAll(tt.since, "%[1]s", db))
				s.user(t, late, db, AccessReadOnly)
				livePG(s).mustRestore(t, dump, db, db, tt.superuser)
				// The dump says nothing of late, who was made since.
				if got := s.must(t, late, db, read); got != "4711" {
					t.Errorf("a user made since reads %q", got)
				}
				for _, user := range []string{viewer, clerk} {
					if tt.may != "" {
						s.must(t, user, db, tt.may)
					}
					s.denied(t, user, db, tt.mayNot)
				}
				// Later tables are as open as they were.
				s.must(t, boss, db, "CREATE TABLE later (id int)")
				s.must(t, viewer, db, "SELECT FROM later")
				if tt.owner == "" {
					s.super(t, db, "CREATE TABLE public.of_postgres (id int);\n")
					s.must(t, viewer, db, "SELECT FROM of_postgres")
				}
			})
		}
	})

	// A user that was dropped with his tables has them back once he is there
	// again, as the refusal of the dump asks, though he may only read by now.
	t.Run("tables that nobody owns now", func(t *testing.T) {
		for _, user := range []string{"maker", "former"} {
			s.user(t, user, "app", AccessOwner)
			s.must(t, user, "app", "CREATE TABLE of_"+user+" (id int)")
		}
		dump := s.dump(t, "app")
		for _, user := range []string{"maker", "former"} {
			s.must(t, user, "app", "DROP TABLE of_"+user)
			s.drop(t, user, "app")
		}
		s.user(t, "maker", "app", AccessOwner)
		s.user(t, "former", "app", AccessReadOnly)
		s.restore(t, "app", dump, "")
		for _, user := range []string{"maker", "former"} {
			s.must(t, user, "app", "INSERT INTO of_"+user+" VALUES (1); DROP TABLE of_"+user)
			s.denied(t, "former", "app", "CREATE TABLE more (id int)")
		}
	})

	// A database that a restore makes has the rights of the dump, also when the
	// load was cut off and is made again, and the users made since theirs.
	t.Run("a database that a restore makes", func(t *testing.T) {
		s.user(t, "writer", "app", AccessOwner)
		s.user(t, "reader", "app", AccessReadOnly)
		s.must(t, "app", "app", "CREATE TABLE stock (id int); CREATE TABLE prices (id int)")
		dump := s.dump(t, "app")
		earlier := s.cutOff(t, "copy", "app", dump)
		s.super(t, "copy", "GRANT CONNECT ON DATABASE copy TO writer, reader; REVOKE ALL ON public.stock FROM reader; DROP TABLE public.prices;\n")
		s.user(t, "fresh", "copy", AccessReadOnly)
		for range 2 {
			s.restore(t, "copy", dump, earlier)
			s.check(t, "reader", "copy", []string{"SELECT FROM stock", "SELECT FROM prices"}, []string{"INSERT INTO stock VALUES (1)"})
			s.check(t, "fresh", "copy", []string{"SELECT FROM stock", "SELECT FROM prices"}, []string{"INSERT INTO stock VALUES (1)", "CREATE TABLE mine (id int)"})
			s.must(t, "writer", "copy", "INSERT INTO stock VALUES (1); CREATE TABLE next (id int)")
			s.must(t, "reader", "copy", "SELECT FROM next")
			s.must(t, "writer", "copy", "DROP TABLE next")
		}
		// Another database of the same name is not the one that was cut off.
		s.super(t, "app", "DROP DATABASE copy WITH (FORCE); CREATE DATABASE copy OWNER app;\n")
		s.super(t, "copy", "CREATE TABLE public.stock (id int); GRANT CONNECT ON DATABASE copy TO reader; GRANT USAGE ON SCHEMA public TO reader;\n")
		s.restore(t, "copy", dump, earlier)
		s.denied(t, "reader", "copy", "SELECT FROM stock")
	})

	// A database that was lost comes back open to everybody who could open it: to
	// an owner who made no table, as one who works with those of another, and to
	// one who may only read. A copy is open to its owners alone, and one that was
	// made again before the restore to whom it was opened.
	t.Run("a database that was lost", func(t *testing.T) {
		s.script(t, createDatabaseScript(EnginePostgres, "lost", "", nil))
		s.user(t, "keeper", "lost", AccessOwner)
		s.user(t, "worker", "lost", AccessOwner)
		s.user(t, "guest", "lost", AccessReadOnly)
		s.must(t, "keeper", "lost", "CREATE TABLE jobs (id serial PRIMARY KEY); CREATE TABLE hidden (id int); REVOKE ALL ON hidden FROM guest; CREATE SCHEMA more")
		s.must(t, "worker", "lost", "INSERT INTO jobs DEFAULT VALUES")
		dump := s.dump(t, "lost")
		s.super(t, "", "DROP DATABASE lost;\n")
		s.script(t, createDatabaseScript(EnginePostgres, "lost_again", "keeper", nil))
		for _, tt := range []struct {
			db             string
			named, shutOut []string
		}{
			{"lost", []string{"guest"}, nil},
			{"lost_copy", []string{"guest"}, []string{"guest"}},
			{"lost_again", []string{"guest", "worker"}, []string{"guest", "worker"}},
		} {
			c := livePG(s).mustRestore(t, dump, tt.db, "lost", false)
			if !slices.Equal(c.Guests, tt.named) {
				t.Errorf("%s: the restore names %q, want %q", tt.db, c.Guests, tt.named)
			}
			s.denied(t, "app", tt.db, "SELECT 1")
			// What the user page says.
			for _, user := range tt.shutOut {
				s.denied(t, user, tt.db, "SELECT 1")
				s.super(t, tt.db, "GRANT CONNECT ON DATABASE "+tt.db+" TO "+user+";\n")
			}
			if slices.Contains(tt.shutOut, "worker") {
				s.super(t, tt.db, "GRANT CREATE ON DATABASE "+tt.db+" TO worker;\nGRANT ALL ON SCHEMA public TO worker;\n")
			}
			s.must(t, "worker", tt.db, "INSERT INTO jobs DEFAULT VALUES; CREATE TABLE of_worker (id int); CREATE SCHEMA his")
			reads := []string{"SELECT FROM jobs"}
			if !slices.Contains(tt.shutOut, "worker") {
				s.must(t, "keeper", tt.db, "INSERT INTO of_worker VALUES (1)")
				reads = append(reads, "SELECT FROM of_worker")
			}
			s.check(t, "guest", tt.db, reads, []string{"SELECT FROM hidden", "INSERT INTO of_worker VALUES (1)", "CREATE TABLE mine (id int)", "CREATE SCHEMA mine"})
		}
	})

	// The dump gives the users of the copy rights on its tables, also those who
	// may not open it. A drop takes these back, too.
	t.Run("the drop of a user whom a copy does not let in", func(t *testing.T) {
		s.super(t, "", "REVOKE CONNECT ON DATABASE lost_copy FROM guest;\n")
		ask := func(db string) facts {
			t.Helper()
			sc := factsScript(EnginePostgres, "guest", "")
			sc.db = db
			out, err := run(t.Context(), s.api, s.inst, sc)
			if err != nil {
				t.Fatal(err)
			}
			f, err := parseFacts(EnginePostgres, out)
			if err != nil {
				t.Fatal(err)
			}
			return f
		}
		f := ask("")
		if !slices.Equal(f.Grants, []string{"lost", "lost_again", "lost_copy"}) || len(f.Left) != 0 {
			t.Fatalf("a drop takes the user's rights in %q and leaves some in %q, want all three databases and none", f.Grants, f.Left)
		}
		s.super(t, "lost_copy", "GRANT USAGE ON SCHEMA more TO guest;\n")
		if left := ask("lost_copy").Left; !slices.Equal(left, []string{"lost_copy"}) {
			t.Errorf("a right on another schema would be left in %q", left)
		}
		s.super(t, "lost_copy", "REVOKE USAGE ON SCHEMA more FROM guest;\n")
		for _, sc := range dropUserScripts(EnginePostgres, "guest", f.Grants) {
			s.script(t, sc)
		}
	})

	t.Run("a database without the schema public", func(t *testing.T) {
		s.script(t, createDatabaseScript(EnginePostgres, "bare", "app", nil))
		s.super(t, "bare", "DROP SCHEMA public;\n")
		s.must(t, "app", "bare", "CREATE SCHEMA own; CREATE TABLE own.t (id int); INSERT INTO own.t VALUES (1)")
		s.restore(t, "bare", s.dump(t, "bare"), "")
		if got := s.super(t, "bare", "SELECT count(*) FROM own.t;\n"); got != "1" {
			t.Errorf("the table has %s rows, want 1", got)
		}
	})
}

// A MySQL user who defined something that runs with its rights is told from
// one who did not.
func TestMySQLDefinersLive(t *testing.T) {
	liveMajors(t, EngineMySQL, func(t *testing.T, s liveServer) {
		s.super(t, "", "CREATE DATABASE shop; SET GLOBAL log_bin_trust_function_creators = 1;\n")
		s.user(t, "app", "shop", AccessOwner)
		s.user(t, "dev", "shop", AccessOwner)
		s.must(t, "app", "shop", "CREATE TABLE orders (id int PRIMARY KEY)")
		defined := func() []string {
			t.Helper()
			out, err := run(t.Context(), s.api, s.inst, factsScript(EngineMySQL, "dev", ""))
			if err != nil {
				t.Fatal(err)
			}
			f, err := parseFacts(EngineMySQL, out)
			if err != nil {
				t.Fatal(err)
			}
			return slices.Sorted(slices.Values(f.Defined))
		}
		s.must(t, "dev", "shop", "CREATE TABLE own (id int); CREATE SQL SECURITY INVOKER VIEW asked AS SELECT id FROM orders;\n"+
			"CREATE FUNCTION two() RETURNS int DETERMINISTIC SQL SECURITY INVOKER RETURN 2")
		if got := defined(); len(got) != 0 {
			t.Errorf("dev defines %q, want nothing that runs with its rights", got)
		}
		s.must(t, "dev", "shop", "CREATE VIEW recent AS SELECT id FROM orders; CREATE TRIGGER touch BEFORE INSERT ON orders FOR EACH ROW SET NEW.id = NEW.id;\n"+
			"CREATE FUNCTION one() RETURNS int DETERMINISTIC RETURN 1; CREATE PROCEDURE tidy() SELECT 1; CREATE EVENT nightly ON SCHEDULE EVERY 1 DAY DO SELECT 1")
		want := []string{"event shop.nightly", "function shop.one", "procedure shop.tidy", "trigger shop.touch", "view shop.recent"}
		if got := defined(); !slices.Equal(got, want) {
			t.Errorf("dev defines %q, want %q", got, want)
		}
		s.super(t, "shop", "DROP VIEW recent; DROP TRIGGER touch; DROP FUNCTION one; DROP PROCEDURE tidy; DROP EVENT nightly;\n")
		for _, sc := range dropUserScripts(EngineMySQL, "dev", nil) {
			s.script(t, sc)
		}
		s.must(t, "app", "shop", "INSERT INTO orders VALUES (1); INSERT INTO own VALUES (1); SELECT COUNT(*), two() FROM asked")
	})
}

// A drop takes back the grants on the database, and the globals of before give them back.
func TestMySQLGrantedLive(t *testing.T) {
	liveMajors(t, EngineMySQL, func(t *testing.T, s liveServer) {
		granted := func(db string, want bool) {
			t.Helper()
			if got, err := MySQLGranted(t.Context(), s.api, s.inst, db); err != nil || got != want {
				t.Errorf("an account has a grant on %s: %v (%v), want %v", db, got, err, want)
			}
		}
		s.super(t, "", "CREATE DATABASE shop_eu;\n")
		s.user(t, "app", "shop_eu", AccessOwner)
		granted("shop_eu", true)
		granted("shopxeu", false)
		granted("Shop_eu", false)
		before, err := GlobalsDump(t.Context(), s.api, s.inst)
		if err != nil {
			t.Fatal(err)
		}
		s.script(t, dropDatabaseScript(EngineMySQL, "shop_eu", []string{"app"}, nil))
		granted("shop_eu", false)
		if err := RestoreGlobals(t.Context(), s.api, s.inst, before); err != nil {
			t.Fatal(err)
		}
		granted("shop_eu", true)
		s.super(t, "", "CREATE USER 'team'@'10.%' IDENTIFIED BY 'Pw0123456789';\nGRANT SELECT ON `stock%`.* TO 'team'@'10.%';\n")
		granted("stock_2", true)
		s.super(t, "", "CREATE DATABASE blog;\nCREATE USER 'opt'@'%' IDENTIFIED BY 'Pw0123456789';\nGRANT ALL ON blog.* TO 'opt'@'%' WITH GRANT OPTION;\n")
		granted("blog", true)
		s.script(t, dropDatabaseScript(EngineMySQL, "blog", []string{"opt"}, nil))
		granted("blog", false)
	})
}

// The commands of the guide's way to a new major version, typed as they stand
// there, copy a database to a server of the newest series, and load the file
// of a dump.
func TestGuideMovesToANewMajorLive(t *testing.T) {
	page, err := os.ReadFile("../../../docs/user/modules/databases.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ engine, from, to, copies, loads string }{
		{EnginePostgres, "15", "19", "pg_dump ", "pg_restore "},
		{EngineMySQL, "8.4", "9.7", "mysqldump ", "mysql "},
	} {
		t.Run(c.engine, func(t *testing.T) {
			from, to := startServer(t, c.engine, c.from), startServer(t, c.engine, c.to)
			for _, s := range []liveServer{from, to} {
				if err := createFirst(t.Context(), s.api, s.inst, "app", "app", "pwapp"); err != nil {
					t.Fatal(err)
				}
				s.user(t, "ro", "app", AccessReadOnly)
			}
			from.must(t, "app", "app", "CREATE TABLE orders (id int PRIMARY KEY, note text); INSERT INTO orders VALUES (1, 'first'), (2, 'second');\n"+
				"CREATE VIEW recent AS SELECT id FROM orders")
			file := filepath.Join(t.TempDir(), "dump")
			if err := os.WriteFile(file, from.dump(t, "app"), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, command := range []string{c.copies, c.loads} {
				var block string
				for _, rest := range strings.Split(string(page), "\n```sh\n")[1:] {
					text, _, _ := strings.Cut(rest, "\n```\n")
					if strings.Contains(text, command) && strings.Contains(text, "<file>") == (command == c.loads) {
						block = text
					}
				}
				block = strings.NewReplacer("darkpanel-db-<old>", from.inst.Container, "darkpanel-db-<new>", to.inst.Container,
					"<database>", "app", "<file>", file).Replace(block)
				out, err := exec.CommandContext(t.Context(), "bash", "-o", "pipefail", "-c", block).CombinedOutput() //nolint:gosec // G204: the guide's own commands
				if block == "" || err != nil || len(out) > 0 {
					t.Fatalf("%q ended %v and printed %q, want nothing", block, err, out)
				}
				for _, user := range []string{"app", "ro"} {
					if got := to.must(t, user, "app", "SELECT note FROM orders WHERE id = 2; SELECT COUNT(*) FROM recent"); got != "second\n2" {
						t.Errorf("%s reads %q after %q", user, got, block)
					}
				}
				to.denied(t, "ro", "app", "INSERT INTO orders VALUES (3, 'third')")
				to.must(t, "app", "app", "INSERT INTO orders VALUES (3, 'third'); DROP VIEW recent; DROP TABLE orders")
			}
		})
	}
}
