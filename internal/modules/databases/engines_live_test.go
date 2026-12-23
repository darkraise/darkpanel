package databases

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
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

func (s liveServer) dump(t *testing.T, db string) []byte {
	t.Helper()
	var out bytes.Buffer
	code, tail, err := s.api.ExecAttach(t.Context(), s.inst.Container, DumpCmd(s.inst, db), nil, &out)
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
