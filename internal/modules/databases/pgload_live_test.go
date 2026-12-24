package databases

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

//go:embed testdata/live
var liveFiles embed.FS

// TestPostgresLoadLive loads dumps into the official PostgreSQL images as a
// restore does, through the functions a restore calls. It needs Docker, so it
// runs only when DARKPANEL_DOCKER_LIVE=1; a series alone runs with
// -run TestPostgresLoadLive/17. Each series gets a container without a
// network and with an anonymous volume, and both are removed at the end.
// DARKPANEL_RECORD_LISTS=1 writes testdata/lists anew.
func TestPostgresLoadLive(t *testing.T) {
	if os.Getenv("DARKPANEL_DOCKER_LIVE") != "1" {
		t.Skip("set DARKPANEL_DOCKER_LIVE=1 to load dumps into PostgreSQL containers")
	}
	for _, m := range Majors {
		if m.Engine != EnginePostgres {
			continue
		}
		t.Run(m.Version, func(t *testing.T) {
			pg := startLivePG(t, m)
			for _, step := range []struct {
				name string
				run  func(*testing.T)
			}{
				{"same", pg.same}, {"superusers-own", pg.superusersOwn}, {"group", pg.group}, {"temporary", pg.temporary}, {"foreign-data", pg.foreignData},
				{"changed", pg.changed}, {"encodings", pg.encodings}, {"names", pg.names}, {"leftover", pg.leftover}, {"no-inherit", pg.noInherit},
				{"hostile", pg.hostile}, {"owners", pg.owners}, {"let-in", pg.letIn}, {"planted", pg.planted}, {"refused", pg.refused}, {"alone", pg.alone}, {"views", pg.views},
				{"no-room", pg.noRoom}, {"limit", pg.limit}, {"cut-off", pg.cutOff}, {"held-up", pg.heldUp}, {"closed", pg.closed},
				{"network", pg.network}, {"empty", pg.empty}, {"users", pg.users}, {"session", pg.session}, {"ordinary", pg.ordinary}, {"log", pg.log},
			} {
				t.Run(step.name, func(t *testing.T) {
					step.run(t)
					if left := pg.super(t, "postgres", "SELECT rolname FROM pg_roles WHERE rolname ~ '^"+loaderPrefix+"'"); left != "" {
						t.Errorf("the step left the users %q", left)
					}
				})
			}
		})
	}
}

// livePG is a PostgreSQL container that a live test made.
type livePG struct {
	api  *dockerapi.Client
	inst Instance
}

const livePassword = "LivePassword0123456789"

func startLivePG(t *testing.T, m Major) livePG {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()
	api := dockerapi.New(dockerapi.DefaultSocket)
	t.Cleanup(api.Close)
	if _, err := api.InspectImage(ctx, m.Image()); dockerapi.IsNotFound(err) {
		pull, err := api.PullImage(ctx, m.Image(), dockerapi.RegistryAuth{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = pull.Close() }()
		for {
			if _, err := pull.Next(); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Fatal(err)
			}
		}
	}
	e, _ := engineOf(m.Engine)
	env := []string{e.passwordEnv + "=" + livePassword}
	for k, v := range m.environment() {
		env = append(env, k+"="+v)
	}
	name := fmt.Sprintf("dp-live-pg%s-%d-%d", m.Version, os.Getpid(), time.Now().UnixNano())
	id, err := api.CreateContainer(ctx, dockerapi.ContainerCreate{
		Name: name,
		ContainerConfig: dockerapi.ContainerConfig{Image: m.Image(), Env: env, Labels: map[string]string{"darkpanel.live": name},
			Cmd: []string{"postgres", "-c", "fsync=off", "-c", "full_page_writes=off", "-c", "max_prepared_transactions=5"}},
		HostConfig: &dockerapi.HostConfig{NetworkMode: "none"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := api.RemoveContainer(context.Background(), id, dockerapi.RemoveContainerOptions{Force: true, Volumes: true}); err != nil {
			t.Errorf("container %s may be leaked: %v", name, err)
		}
	})
	if _, err := api.StartContainer(ctx, id); err != nil {
		t.Fatal(err)
	}
	pg := livePG{api: api, inst: Instance{Name: "live", Engine: m.Engine, Major: m.Version, Container: id}}
	eventually(t, "PostgreSQL answers", func() bool {
		code, _, err := api.ExecAttach(ctx, id, dockerapi.ExecCreate{Cmd: e.health[1:]}, nil, io.Discard)
		return err == nil && code == 0
	})
	locks := "256"
	if pgMajor(m.Version) < 16 {
		locks = "64"
	}
	if got := pg.super(t, "postgres", "SHOW max_locks_per_transaction"); got != locks {
		t.Errorf("a new instance has %s locks for each transaction, want %s", got, locks)
	}
	return pg
}

func eventually(t *testing.T, what string, is func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Minute); !is(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited 2 minutes: %s", what)
		}
	}
}

// exec runs ec and answers its exit code, output and error output.
func (pg livePG) exec(t *testing.T, ec dockerapi.ExecCreate, stdin io.Reader) (int, string, string) {
	t.Helper()
	var out bytes.Buffer
	code, tail, err := attach(t.Context(), pg.api, pg.inst, ec, stdin, &out)
	if err != nil {
		t.Fatalf("%q: %v", ec.Cmd, err)
	}
	return code, out.String(), string(tail)
}

// super runs stmt as the superuser and answers what it printed.
func (pg livePG) super(t *testing.T, db, stmt string) string {
	t.Helper()
	out, err := execSQL(t.Context(), pg.api, pg.inst, db, stmt, nil)
	if err != nil {
		t.Fatalf("%s\n%v", stmt, err)
	}
	return strings.TrimSpace(string(out))
}

// hold has user run stmt in db in a transaction that stays open until end is
// called, and answers the number of its session.
func (pg livePG) hold(t *testing.T, user, db, stmt string) (pid int, end func()) {
	t.Helper()
	in, stmts := io.Pipe()
	idle := make(chan error, 1)
	go func() {
		_, _, err := pg.api.ExecAttach(t.Context(), pg.inst.Container,
			dockerapi.ExecCreate{Cmd: []string{"psql", "-X", "-q", "-U", user, "-d", db}, User: "postgres", AttachStdin: true}, in, io.Discard)
		idle <- err
	}()
	if _, err := io.WriteString(stmts, "BEGIN; "+stmt+";\n"); err != nil {
		t.Fatal(err)
	}
	eventually(t, user+" has a transaction open", func() bool {
		pid, _ = strconv.Atoi(pg.super(t, "postgres", "SELECT pid FROM pg_stat_activity WHERE usename = '"+user+"' AND datname = '"+db+"' AND state = 'idle in transaction'"))
		return pid != 0
	})
	return pid, func() {
		t.Helper()
		_ = stmts.Close()
		if err := <-idle; err != nil {
			t.Error(err)
		}
	}
}

// try runs stmt as user, who signs in as an application would, and answers
// what it printed or was refused with.
func (pg livePG) try(t *testing.T, user, db, stmt string) (string, bool) {
	t.Helper()
	code, out, errs := pg.exec(t, dockerapi.ExecCreate{
		Cmd: []string{"psql", "-X", "-q", "-A", "-t", "-v", "ON_ERROR_STOP=1", "-U", user, "-d", db}, User: "postgres", AttachStdin: true,
	}, strings.NewReader(stmt))
	if code != 0 {
		return errs, false
	}
	return strings.TrimSpace(out), true
}

func (pg livePG) as(t *testing.T, user, db, stmt string) string {
	t.Helper()
	out, ok := pg.try(t, user, db, stmt)
	if !ok {
		t.Fatalf("%s: %s\n%s", user, stmt, out)
	}
	return out
}

func liveSQL(t *testing.T, name string) string {
	t.Helper()
	b, err := liveFiles.ReadFile("testdata/live/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// database makes database db of the user owner, and more users that own it
// too, as the module does.
func (pg livePG) database(t *testing.T, db, owner string, coOwners ...string) {
	t.Helper()
	if err := createFirst(t.Context(), pg.api, pg.inst, db, owner, livePassword); err != nil {
		t.Fatal(err)
	}
	// The steps change databases from postgres, which is open in an older instance.
	pg.super(t, "postgres", "GRANT CONNECT ON DATABASE postgres TO PUBLIC")
	for _, u := range coOwners {
		pg.user(t, u, db, AccessOwner)
	}
}

func (pg livePG) user(t *testing.T, user, db, access string) {
	t.Helper()
	lit, err := sqlSecret(livePassword)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run(t.Context(), pg.api, pg.inst, createUserScript(EnginePostgres, user, lit, db, access), livePassword); err != nil {
		t.Fatal(err)
	}
}

func (pg livePG) dump(t *testing.T, db string) []byte {
	t.Helper()
	cmd, err := DumpCmd(t.Context(), pg.api, pg.inst, db)
	if err != nil {
		t.Fatal(err)
	}
	code, out, errs := pg.exec(t, cmd, nil)
	if code != 0 {
		t.Fatalf("the dump of %s exited %d: %s", db, code, errs)
	}
	return []byte(out)
}

// text is all of a database as statements, without the lines that differ
// from one pg_dump to the next.
func (pg livePG) text(t *testing.T, db string) string {
	t.Helper()
	code, out, errs := pg.exec(t, dockerapi.ExecCreate{Cmd: []string{"pg_dump", "-U", "postgres", "-d", db}, User: "postgres"}, nil)
	if code != 0 {
		t.Fatalf("the text of %s exited %d: %s", db, code, errs)
	}
	return regexp.MustCompile(`(?m)^(\\(un)?restrict|-- Dumped) .*\n`).ReplaceAllString(out, "")
}

func wantSameText(t *testing.T, what, got, want string) {
	t.Helper()
	if got == want {
		return
	}
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	for i := range min(len(g), len(w)) {
		if g[i] != w[i] {
			t.Errorf("%s: the text differs at line %d, %d lines instead of %d:\n%s\nwant\n%s", what, i+1, len(g), len(w),
				strings.Join(g[i:min(i+12, len(g))], "\n"), strings.Join(w[i:min(i+12, len(w))], "\n"))
			return
		}
	}
	t.Errorf("%s: the text has %d lines, want %d", what, len(g), len(w))
}

// liveLoaders counts the loaders of this test, each of which has the name of
// another change.
var liveLoaders int

func liveLoader() string {
	liveLoaders++
	return LoaderName(fmt.Sprintf("%026d", liveLoaders))
}

// choose reads the list and the names of dump and chooses what is loaded into
// db, which decides whether the restore is one in place.
func (pg livePG) choose(t *testing.T, dump []byte, db, source string, superuser bool) (c LoadChoice, f LoadFacts, inPlace bool) {
	t.Helper()
	f, err := ReadLoadFacts(t.Context(), pg.api, pg.inst, db, source)
	if err != nil {
		t.Fatal(err)
	}
	inPlace = f.Owner != ""
	code, list, errs := pg.exec(t, DumpListCmd(pg.inst), bytes.NewReader(dump))
	if code != 0 {
		t.Fatalf("the list exited %d: %s", code, errs)
	}
	text := func(ids []int) []byte {
		t.Helper()
		if len(ids) == 0 {
			return nil
		}
		code, text, errs := pg.exec(t, DumpNamesCmd(pg.inst), WithIDs(ids, bytes.NewReader(dump)))
		if code != 0 {
			t.Fatalf("the names exited %d: %s", code, errs)
		}
		return []byte(text)
	}
	ids, err := RightsIDs([]byte(list))
	if err != nil {
		t.Fatal(err)
	}
	if c, err = ChooseLoad([]byte(list), text(ids), f, inPlace, superuser); err != nil {
		t.Fatalf("%v:\n%s", err, list)
	}
	c.ReadNames(text(c.NameIDs), f, superuser)
	return c, f, inPlace
}

// loaded is how a load ended: the exit code and the error output of the load
// and of filling the views.
type loaded struct {
	code           int
	errs, viewErrs string
}

// liveRestore is a restore of a dump of the database source into db. earlier is
// the record of one before it that did not give the users their rights back,
// and cut leaves this one without that too.
type liveRestore struct {
	db, source string
	superuser  bool
	earlier    string
	cut        bool
}

// restore does all that a restore of dump does, in its order, and answers also
// the record of the rights that it went by. It ends the test when the choice
// refuses the dump.
func (pg livePG) restore(t *testing.T, dump []byte, r liveRestore) (LoadChoice, loaded, string) {
	t.Helper()
	c, _, inPlace := pg.choose(t, dump, r.db, r.source, r.superuser)
	if len(c.Missing)+len(c.Absent)+len(c.NeedSuperuser)+len(c.First) > 0 || c.Nothing {
		t.Fatalf("the dump of %s is refused: %+v", r.source, c)
	}
	record := func(read func() (string, error)) (rights string) {
		t.Helper()
		rights, err := read()
		if err != nil {
			t.Fatal(err)
		}
		return rights
	}
	rights, loader := "", liveLoader()
	if inPlace {
		rights = record(func() (string, error) { return TableRights(t.Context(), pg.api, pg.inst, r.db, r.earlier, c) })
		if r.superuser {
			if err := SetRightsAside(t.Context(), pg.api, pg.inst, r.db); err != nil {
				t.Fatal(err)
			}
		}
	}
	made := c
	if r.db != r.source {
		made.Guests = nil
	}
	pg.prepare(t, made, r.db, loader, r.superuser, inPlace)
	if !inPlace {
		rights = record(func() (string, error) { return NewTableRights(t.Context(), pg.api, pg.inst, r.db) })
	}
	l := pg.load(t, c, dump, r.db, loader, r.superuser, inPlace, func() {
		if r.cut {
			return
		}
		again := func() error { return RepeatLater(t.Context(), pg.api, pg.inst, r.db, loader, c.Later) }
		if inPlace {
			again = func() error { return RepeatRights(t.Context(), pg.api, pg.inst, r.db, loader, rights, c.Later) }
		}
		if err := again(); err != nil {
			t.Fatal(err)
		}
	})
	pg.remove(t, c, loader)
	return c, l, rights
}

// remove takes the loaders of a restore back out.
func (pg livePG) remove(t *testing.T, c LoadChoice, loader string) {
	t.Helper()
	for _, l := range append([]string{loader}, c.Loaders...) {
		if err := RemoveLoader(t.Context(), pg.api, pg.inst, l); err != nil {
			t.Errorf("the loader %s stays: %v", l, err)
		}
	}
}

// prepare makes what the load of c needs: the database, the schema public and
// the loaders.
func (pg livePG) prepare(t *testing.T, c LoadChoice, db, loader string, superuser, inPlace bool) {
	t.Helper()
	ctx := t.Context()
	if !inPlace {
		others := slices.DeleteFunc(slices.Concat(c.Users, c.Makers), func(u string) bool { return u == c.Owner })
		if err := createDatabase(ctx, pg.api, pg.inst, db, c.Owner, others, c.Guests...); err != nil {
			t.Fatal(err)
		}
	}
	if c.MakePublic {
		if err := MakePublic(ctx, pg.api, pg.inst, db, loader); err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range c.Loaders {
		if err := MakeLoader(ctx, pg.api, pg.inst, db, l, c.Users); err != nil {
			t.Fatal(err)
		}
	}
	if !superuser {
		if err := MakeLoader(ctx, pg.api, pg.inst, db, loader, slices.Concat(c.Users, c.Loaders)); err != nil {
			t.Fatal(err)
		}
	}
}

// load loads the entries of c, calls each of then when that succeeded, and
// fills the views.
func (pg livePG) load(t *testing.T, c LoadChoice, dump []byte, db, loader string, superuser, inPlace bool, then ...func()) loaded {
	t.Helper()
	var l loaded
	l.code, _, l.errs = pg.exec(t, LoadDumpCmd(pg.inst, db, loader, superuser, inPlace), WithIDs(c.IDs, bytes.NewReader(dump)))
	if l.code == 0 {
		for _, do := range then {
			do()
		}
	}
	if len(c.ViewIDs) > 0 && (l.code == 0 || !inPlace) {
		_, _, l.viewErrs = pg.exec(t, LoadDumpCmd(pg.inst, db, loader, superuser, false), WithIDs(c.ViewIDs, bytes.NewReader(dump)))
	}
	return l
}

func (pg livePG) mustRestore(t *testing.T, dump []byte, db, source string, superuser bool) LoadChoice {
	t.Helper()
	c, _ := pg.mustRestoreAs(t, dump, liveRestore{db: db, source: source, superuser: superuser})
	return c
}

func (pg livePG) mustRestoreAs(t *testing.T, dump []byte, r liveRestore) (LoadChoice, string) {
	t.Helper()
	c, l, rights := pg.restore(t, dump, r)
	if l.code != 0 || l.errs != "" || l.viewErrs != "" {
		t.Fatalf("the load of %s into %s exited %d: %s%s", r.source, r.db, l.code, l.errs, l.viewErrs)
	}
	return c, rights
}

// unusual are the users beyond postgres who are not ordinary.
func (pg livePG) unusual(t *testing.T) []string {
	t.Helper()
	f, err := ReadLoadFacts(t.Context(), pg.api, pg.inst, "postgres", "postgres")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, u := range f.Users {
		if !u.Plain && u.Name != "postgres" && !serverRole(u.Name) {
			out = append(out, u.Name)
		}
	}
	return out
}

// same restores a database of every kind of object, which has two owners,
// over itself and into a new one, and compares it as a whole.
func (pg livePG) same(t *testing.T) {
	pg.database(t, "zoo", "zoo_app", "web")
	pg.user(t, "zoo_reader", "zoo", AccessReadOnly)
	pg.as(t, "zoo_app", "zoo", liveSQL(t, "zoo.sql"))
	pg.as(t, "web", "zoo", liveSQL(t, "web.sql"))
	pg.as(t, "zoo_app", "zoo", "REVOKE CREATE ON SCHEMA z FROM web; REVOKE CREATE ON DATABASE zoo FROM web")
	pg.super(t, "zoo", "ALTER DATABASE zoo SET work_mem = '5MB'; COMMENT ON DATABASE zoo IS 'left out'")
	want, dump := pg.text(t, "zoo"), pg.dump(t, "zoo")
	f, err := ReadLoadFacts(t.Context(), pg.api, pg.inst, "zoo", "zoo")
	if err != nil {
		t.Fatal(err)
	}
	// Those of the foreign key that refers to a partitioned table are in no
	// dump.
	maps.DeleteFunc(f.Attached, func(part, _ string) bool { return strings.HasPrefix(part, "public ref ref_pid_pd_fkey") })
	if known := zooFacts().Attached; !maps.Equal(f.Attached, known) {
		t.Errorf("the indexes and keys of partitions are %q, want the ones that the tests of the choice know: %q", f.Attached, known)
	}
	if os.Getenv("DARKPANEL_RECORD_LISTS") == "1" {
		_, list, _ := pg.exec(t, DumpListCmd(pg.inst), bytes.NewReader(dump))
		if err := os.WriteFile(filepath.Join("testdata", "lists", "pg"+pg.inst.Major+".list"), []byte(list), 0o644); err != nil { //nolint:gosec // G306: a fixture of the repository
			t.Fatal(err)
		}
	}

	pg.super(t, "zoo", liveSQL(t, "damage.sql"))
	if pg.text(t, "zoo") == want {
		t.Fatal("the damage left no trace")
	}
	c := pg.mustRestore(t, dump, "zoo", "zoo", false)
	if owner := pg.super(t, "zoo", "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'z.webs'::regclass"); owner != "zoo_app" {
		t.Errorf("the table that changed hands since the dump belongs to %s, want its owner of today", owner)
	}
	pg.super(t, "zoo", "ALTER TABLE z.webs OWNER TO web")
	wantSameText(t, "in place", pg.text(t, "zoo"), want)
	if !slices.Equal(c.Users, []string{"zoo_app", "web"}) || !slices.Equal(c.Gone, []string{"public.p2024"}) || c.Left != 0 ||
		!slices.Contains(c.Stays, "extension uuid-ossp") || !slices.Contains(c.Stays, "schema My Schema") {
		t.Errorf("the choice in place is %+v, want the two owners, the partition made since named, nothing left out, and what the database keeps", c)
	}

	pg.super(t, "zoo", "DROP SCHEMA public CASCADE; DROP SCHEMA w CASCADE; DROP SCHEMA \"My Schema\" CASCADE")
	if c := pg.mustRestore(t, dump, "zoo", "zoo", false); !c.MakePublic {
		t.Errorf("the choice without a schema public is %+v, want it made", c)
	}
	wantSameText(t, "without the schemas it had", pg.text(t, "zoo"), want)

	c = pg.mustRestore(t, dump, "zoo_new", "zoo", false)
	wantSameText(t, "a new database", pg.text(t, "zoo_new"), want)
	if c.Owner != "zoo_app" || len(c.Gone) != 0 || c.Left != 0 {
		t.Errorf("the choice for a new database is %+v, want it to belong to zoo_app with nothing left out", c)
	}
	pg.as(t, "web", "zoo_new", "CREATE TABLE public.more (a int); CREATE SCHEMA mine")
	if got, ok := pg.try(t, "zoo_reader", "zoo_new", "SELECT 1"); ok {
		t.Errorf("a user who owns nothing in the dump may open the new database: %s", got)
	}
}

// withoutPostgres is text without the rights that the superuser gives on what he
// makes later. A database of his has some for each of its users, and a new one
// belongs to an ordinary user and gets none of them.
func withoutPostgres(t *testing.T, text string) string {
	t.Helper()
	his := regexp.MustCompile(`(?s)--\n-- Name: DEFAULT PRIVILEGES FOR [A-Z]+; Type: DEFAULT ACL; Schema: public; Owner: postgres\n.*?;\n\n\n`)
	if n := len(his.FindAllString(text, -1)); n != 2 {
		t.Fatalf("the superuser gives rights on %d kinds of later objects, want on tables and sequences:\n%s", n, text)
	}
	return his.ReplaceAllString(text, "")
}

// superusersOwn restores a database as databases.database.create makes one:
// it belongs to the superuser, and a user may create in it. The superuser has
// also made an extension there.
func (pg livePG) superusersOwn(t *testing.T) {
	if err := createDatabase(t.Context(), pg.api, pg.inst, "made", "", nil); err != nil {
		t.Fatal(err)
	}
	pg.super(t, "made", `CREATE EXTENSION "uuid-ossp" SCHEMA public`)
	pg.user(t, "made_app", "made", AccessOwner)
	pg.user(t, "made_reader", "made", AccessReadOnly)
	pg.as(t, "made_app", "made", "CREATE TABLE a (id serial PRIMARY KEY); INSERT INTO a DEFAULT VALUES")
	want, dump := pg.text(t, "made"), pg.dump(t, "made")
	pg.as(t, "made_app", "made", "DROP TABLE a")
	if c := pg.mustRestore(t, dump, "made", "made", false); c.Left == 0 || !slices.Equal(c.Users, []string{"made_app"}) {
		t.Errorf("the choice in place is %+v, want the superuser's default rights left out and made_app to load it", c)
	}
	wantSameText(t, "in place", pg.text(t, "made"), want)

	c := pg.mustRestore(t, dump, "made_new", "made", false)
	if c.Owner != "made_app" || c.Left != 2 {
		t.Errorf("the choice for a new database is %+v, want it to belong to made_app with the superuser's two entries left out", c)
	}
	wantSameText(t, "a new database", pg.text(t, "made_new"), withoutPostgres(t, want))
}

// group restores a database in which everything belongs to a role that nobody
// signs in as and that may not open the database.
func (pg livePG) group(t *testing.T) {
	if err := createDatabase(t.Context(), pg.api, pg.inst, "grouped", "", nil); err != nil {
		t.Fatal(err)
	}
	pg.user(t, "grouped_app", "grouped", AccessOwner)
	pg.super(t, "grouped", `CREATE ROLE "Whole Group"; GRANT "Whole Group" TO grouped_app; GRANT CREATE, USAGE ON SCHEMA public TO "Whole Group"`)
	pg.as(t, "grouped_app", "grouped", `CREATE TABLE a (i int); INSERT INTO a VALUES (1); ALTER TABLE a OWNER TO "Whole Group"`)
	want, dump := pg.text(t, "grouped"), pg.dump(t, "grouped")
	pg.as(t, "grouped_app", "grouped", "DROP TABLE a")
	// The member could create in the database that was dumped, and can so in a
	// new one.
	for _, db := range []string{"grouped", "grouped_new"} {
		if c := pg.mustRestore(t, dump, db, "grouped", false); !slices.Equal(c.Users, []string{"Whole Group"}) || !slices.Equal(c.Makers, []string{"grouped_app"}) {
			t.Errorf("%s is loaded by %q and %q could create, want the group and its member", db, c.Users, c.Makers)
		}
	}
	wantSameText(t, "in place", pg.text(t, "grouped"), want)
	wantSameText(t, "a new database", pg.text(t, "grouped_new"), withoutPostgres(t, want))
	pg.as(t, "grouped_app", "grouped_new", "INSERT INTO a VALUES (2)")
}

// temporary has sessions with objects of their own in a database, which go
// with them and are in no dump. They make nobody an owner of it.
func (pg livePG) temporary(t *testing.T) {
	pg.database(t, "temporary", "temporary_app")
	pg.user(t, "temporary_reader", "temporary", AccessReadOnly)
	pg.super(t, "temporary", "GRANT TEMPORARY ON DATABASE temporary TO temporary_reader; CREATE ROLE temporary_dba LOGIN SUPERUSER")
	for _, user := range []string{"temporary_reader", "temporary_dba"} {
		_, end := pg.hold(t, user, "temporary", `CREATE TEMP TABLE a (i serial PRIMARY KEY, t text); CREATE TEMP VIEW v AS SELECT i FROM a;
CREATE TYPE pg_temp.e AS ENUM ('x'); CREATE FUNCTION pg_temp.f() RETURNS int LANGUAGE sql AS 'SELECT 1'; COMMIT AND CHAIN`)
		eventually(t, "the server lists the session's objects among those of "+user, func() bool {
			return pg.super(t, "temporary", "SELECT count(*) FROM pg_shdepend s JOIN pg_roles r ON r.oid = s.refobjid WHERE r.rolname = '"+user+"' AND s.deptype = 'o'") == "5"
		})
		f, err := ReadLoadFacts(t.Context(), pg.api, pg.inst, "temporary", "temporary")
		if err != nil || len(f.Owners) != 0 {
			t.Errorf("beside a session of %s these own something: %q (%v), want nobody", user, f.Owners, err)
		}
		end()
	}
	pg.super(t, "postgres", "DROP ROLE temporary_dba")
}

// foreignData restores a server, a user mapping with a password and a foreign
// table, whose extension only the superuser can create.
func (pg livePG) foreignData(t *testing.T) {
	pg.database(t, "fdw", "fdw_app")
	pg.super(t, "fdw", "CREATE EXTENSION postgres_fdw SCHEMA public; GRANT USAGE ON FOREIGN DATA WRAPPER postgres_fdw TO fdw_app")
	pg.as(t, "fdw_app", "fdw", `CREATE SERVER far FOREIGN DATA WRAPPER postgres_fdw OPTIONS (host 'far.example');
CREATE USER MAPPING FOR fdw_app SERVER far OPTIONS (user 'u', password 'a;b''c\ TO nobody;');
CREATE USER MAPPING FOR PUBLIC SERVER far OPTIONS (user 'p', password_required 'true');
CREATE FOREIGN TABLE ft (a int) SERVER far`)
	want, dump := pg.text(t, "fdw"), pg.dump(t, "fdw")
	pg.as(t, "fdw_app", "fdw", "DROP SERVER far CASCADE")
	pg.mustRestore(t, dump, "fdw", "fdw", false)
	wantSameText(t, "in place", pg.text(t, "fdw"), want)
	c, _, _ := pg.choose(t, dump, "fdw_new", "fdw", false)
	if !slices.Equal(c.NeedSuperuser, []string{"EXTENSION postgres_fdw: only the superuser can create it"}) || len(c.Missing) != 0 {
		t.Errorf("a new database is refused for %q, missing %q; want the extension alone", c.NeedSuperuser, c.Missing)
	}
}

// changed restores over a database that has changed since the dump in ways
// that no statement of pg_restore replaces. The choice says of each what has
// to be done first. Without that the load indeed changes nothing, and after
// it the database comes back.
func (pg livePG) changed(t *testing.T) {
	pg.database(t, "changed", "changed_app")
	pg.as(t, "changed_app", "changed", `CREATE TABLE jobs (id serial PRIMARY KEY, title varchar(20)); INSERT INTO jobs (title) VALUES ('one');
CREATE TABLE plain (a int); INSERT INTO plain VALUES (1); CREATE VIEW filled AS SELECT 1 AS a, 2 AS b; ALTER VIEW filled ALTER b SET DEFAULT 5;
CREATE SCHEMA sales; CREATE TABLE sales.customers (id int PRIMARY KEY, name varchar(20)); INSERT INTO sales.customers VALUES (1, 'a');
CREATE VIEW sales.grouped AS SELECT c.id, c.name, sum(c.id)::numeric(10,2) AS total FROM sales.customers c GROUP BY c.id;
CREATE TABLE ev (id int, d int, PRIMARY KEY (id, d)) PARTITION BY RANGE (d);
CREATE TABLE ev_1 PARTITION OF ev FOR VALUES FROM (1) TO (2) PARTITION BY LIST (id);
CREATE TABLE ev_1_a PARTITION OF ev_1 DEFAULT; CREATE INDEX only_here ON ev_1_a (d);
CREATE TABLE alone (id int, d int, PRIMARY KEY (id, d)); INSERT INTO ev VALUES (1, 1);
CREATE TABLE ref (id int PRIMARY KEY); INSERT INTO ref VALUES (1);
CREATE TABLE line (id int CONSTRAINT a_ref REFERENCES ref, d int) PARTITION BY RANGE (d); CREATE INDEX a_d ON line (d);
CREATE TABLE line_1 (id int CONSTRAINT z_ref REFERENCES ref, d int); CREATE INDEX z_d ON line_1 (d); INSERT INTO line_1 VALUES (1, 1)`)
	want, dump := pg.text(t, "changed"), pg.dump(t, "changed")
	const (
		grouped = "DROP VIEW sales.grouped; CREATE VIEW sales.grouped AS SELECT "
		by      = " FROM sales.customers c GROUP BY c.id"
		drop    = "drop view sales.grouped, whose columns have changed"
	)
	for _, tt := range []struct{ name, change, first, then, after string }{
		{"a serial column renamed", "ALTER TABLE jobs RENAME id TO job_id", "give table public.jobs its column id back", "ALTER TABLE jobs RENAME job_id TO id", ""},
		{"a serial column dropped", "ALTER TABLE jobs DROP COLUMN id", "give table public.jobs its column id back", "ALTER TABLE jobs ADD COLUMN id int", ""},
		{"an identity in place of a serial", "ALTER TABLE jobs ALTER id DROP DEFAULT; DROP SEQUENCE jobs_id_seq; ALTER TABLE jobs ALTER id ADD GENERATED ALWAYS AS IDENTITY",
			"make column id of table public.jobs a plain one again, which is an identity or a generated column now", "ALTER TABLE jobs ALTER id DROP IDENTITY", ""},
		{"a column of a view renamed", "ALTER VIEW filled RENAME b TO c", "give view public.filled its column b back", "ALTER VIEW filled RENAME c TO b", ""},
		{"a grouped view with a column more", grouped + "c.id, c.name, sum(c.id)::numeric(10,2) AS total, 1 AS one" + by, drop, "DROP VIEW sales.grouped", ""},
		{"a grouped view with another type", grouped + "c.id, c.name, sum(c.id)::numeric(12,2) AS total" + by, drop, "DROP VIEW sales.grouped", ""},
		{"a grouped view with another column", grouped + "c.id, c.name AS title, sum(c.id)::numeric(10,2) AS total" + by, drop, "DROP VIEW sales.grouped", ""},
		{"a grouped view with a column less", grouped + "c.id, c.name" + by, "", "", ""},
		{"a grouped view dropped", "DROP VIEW sales.grouped", "", "", ""},
		{"a grouped view dropped with its schema", "DROP SCHEMA sales CASCADE", "create schema sales, owned by changed_app", "CREATE SCHEMA sales", ""},
		{"a view in place of a table", "DROP TABLE plain; CREATE VIEW plain AS SELECT 1 AS a", "rename or drop view public.plain, which the dump holds as a table", "DROP VIEW plain", ""},
		{"columns that nothing hinders", "ALTER TABLE jobs ADD COLUMN more int, ALTER title TYPE text; ALTER TABLE plain RENAME a TO b", "", "", ""},
		{"a partition with partitions detached", "ALTER TABLE ev DETACH PARTITION ev_1", "", "", ""},
		{"a table made a partition", "ALTER TABLE ev ATTACH PARTITION alone FOR VALUES FROM (2) TO (3)", "", "", ""},
		{"a table with an index and a foreign key made a partition", "ALTER TABLE line ATTACH PARTITION line_1 FOR VALUES FROM (0) TO (9)", "", "", ""},
		{"a table made a partition of one with a key",
			"CREATE TABLE root (id int, d int, PRIMARY KEY (id, d)) PARTITION BY RANGE (d); ALTER TABLE root ATTACH PARTITION alone FOR VALUES FROM (2) TO (3)",
			"drop constraint public.root root_pkey, which has taken in one that the dump replaces", "ALTER TABLE root DROP CONSTRAINT root_pkey", "DROP TABLE root"},
		{"an index of a partition taken in by a new one", "CREATE INDEX later ON ev (d)",
			"drop index public.later, which has taken in one that the dump replaces", "DROP INDEX later", ""},
		{"a partitioned table made a partition of one without a key",
			"CREATE TABLE root (id int, d int) PARTITION BY RANGE (d); ALTER TABLE root ATTACH PARTITION ev FOR VALUES FROM (0) TO (9)", "", "", "DROP TABLE root"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pg.as(t, "changed_app", "changed", tt.change)
			before := pg.text(t, "changed")
			c, _, _ := pg.choose(t, dump, "changed", "changed", false)
			if got := strings.Join(c.First, "; "); got != tt.first || before == want {
				t.Fatalf("first %q, want %q", got, tt.first)
			}
			if tt.first != "" {
				loader := liveLoader()
				pg.prepare(t, c, "changed", loader, false, true)
				if l := pg.load(t, c, dump, "changed", loader, false, true); l.code != 1 || refusedForRights(l.errs) {
					t.Errorf("without that the load exited %d, so nothing has to be done first: %s", l.code, l.errs)
				}
				pg.remove(t, c, loader)
				wantSameText(t, "after a load that failed", pg.text(t, "changed"), before)
				pg.as(t, "changed_app", "changed", tt.then)
			}
			pg.mustRestore(t, dump, "changed", "changed", false)
			pg.as(t, "changed_app", "changed", tt.after)
			wantSameText(t, "in place", pg.text(t, "changed"), want)
		})
	}
}

// encodings restores databases of other encodings than UTF-8, and one whose
// owner has set another for its clients. Whatever a name holds, the list of
// the dump and the facts call it the same, and every row can be dumped.
func (pg livePG) encodings(t *testing.T) {
	pg.super(t, "postgres", `CREATE ROLE enc_app LOGIN; CREATE ROLE "jörg"`)
	const named = `CREATE SCHEMA "Büro"; CREATE TABLE "Büro"."Messung" ("Größe" int PRIMARY KEY) PARTITION BY RANGE ("Größe");
CREATE TABLE "Büro"."Messung_März" PARTITION OF "Büro"."Messung" FOR VALUES FROM (0) TO (10); INSERT INTO "Büro"."Messung" VALUES (1);
CREATE TABLE "Büro"."Maß" ("Nr ü" serial PRIMARY KEY, "Straße" text); INSERT INTO "Büro"."Maß" ("Straße") VALUES ('Größenwahn');
CREATE VIEW "Büro"."je Maß" AS SELECT "Nr ü", "Straße", count(*) AS "Zähler" FROM "Büro"."Maß" GROUP BY "Nr ü"; `
	for _, tt := range []struct{ name, encoding, fill, dumped string }{
		{"LATIN1", "LATIN1", "SET client_encoding = UTF8; " + named, "UTF8"},
		{"UTF8 with another for its clients", "UTF8", "SET client_encoding = UTF8; " + named + `GRANT SELECT ON "Büro"."Maß" TO "jörg"; ALTER DATABASE enc SET client_encoding = LATIN1`, "UTF8"},
		// Neither row can be written in UTF-8.
		{"WIN1252 with a byte that means nothing", "WIN1252", `CREATE TABLE t (id int PRIMARY KEY, v text); INSERT INTO t VALUES (1, convert_from('\x81', 'WIN1252'))`, "WIN1252"},
		{"SQL_ASCII", "SQL_ASCII", `CREATE TABLE t (id int PRIMARY KEY, v text); INSERT INTO t VALUES (1, convert_from('\xe9', 'SQL_ASCII'))`, "SQL_ASCII"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pg.super(t, "postgres", "CREATE DATABASE enc OWNER enc_app ENCODING '"+tt.encoding+"' LOCALE 'C' TEMPLATE template0")
			defer pg.super(t, "postgres", "DROP DATABASE enc")
			pg.as(t, "enc_app", "enc", tt.fill)
			want, dump := pg.text(t, "enc"), pg.dump(t, "enc")
			if set := []byte("SET client_encoding = '" + tt.dumped + "'"); !bytes.Contains(dump, set) {
				t.Errorf("the dump does not hold %s", set)
			}
			pg.super(t, "enc", "SELECT 1") // the pinned session can open it at all
			c := pg.mustRestore(t, dump, "enc", "enc", false)
			wantSameText(t, "in place", pg.text(t, "enc"), want)
			if len(c.Gone)+len(c.Missing) != 0 || slices.Contains(c.Stays, "schema Büro") != (tt.dumped == "UTF8") {
				t.Errorf("the choice is %+v, want the schema to stay and no partition or user missed", c)
			}
		})
	}
	pg.super(t, "postgres", `DROP ROLE enc_app; DROP ROLE "jörg"`)
}

// names finds from the text of rights and policies who passed on a right,
// which the loader indeed cannot replay, and whom the instance lacks.
func (pg livePG) names(t *testing.T) {
	pg.database(t, "names", "names_app")
	pg.super(t, "postgres", `CREATE ROLE "Reader; -- TO x" LOGIN; CREATE ROLE names_only`)
	pg.as(t, "names_app", "names", `CREATE TABLE a (i int); GRANT CONNECT ON DATABASE names TO "Reader; -- TO x"; GRANT SELECT ON a TO "Reader; -- TO x" WITH GRANT OPTION;
ALTER TABLE a ENABLE ROW LEVEL SECURITY; CREATE POLICY p ON a TO names_only, "Reader; -- TO x" USING (i > 0)`)
	pg.as(t, "Reader; -- TO x", "names", "GRANT SELECT ON a TO names_app")
	dump := pg.dump(t, "names")
	c, _, _ := pg.choose(t, dump, "names", "names", false)
	if !slices.Equal(c.NeedSuperuser, []string{"rights that Reader; -- TO x passed on"}) || len(c.Missing) != 0 {
		t.Errorf("the dump needs the superuser for %q and lacks %q, want the rights passed on alone", c.NeedSuperuser, c.Missing)
	}
	loader := liveLoader()
	pg.prepare(t, c, "names", loader, false, true)
	if l := pg.load(t, c, dump, "names", loader, false, true); l.code == 0 || !refusedForRights(l.errs) {
		t.Errorf("a load of rights passed on exited %d, want a refusal: %s", l.code, l.errs)
	}
	if err := RemoveLoader(t.Context(), pg.api, pg.inst, loader); err != nil {
		t.Error(err)
	}
	pg.super(t, "postgres", `ALTER ROLE "Reader; -- TO x" RENAME TO renamed; ALTER ROLE names_only RENAME TO renamed_too`)
	if c, _, _ := pg.choose(t, dump, "names", "names", true); !slices.Equal(c.Missing, []string{"Reader; -- TO x", "names_only"}) || len(c.NeedSuperuser) != 0 {
		t.Errorf("with the superuser's rights the dump lacks %q and needs %q, want the two renamed users missing", c.Missing, c.NeedSuperuser)
	}
}

// leftover restores a dump that was taken while the loader of an earlier
// restore was still there, with a table that it could not hand over.
func (pg livePG) leftover(t *testing.T) {
	pg.database(t, "left", "left_app", "left_web")
	pg.as(t, "left_app", "left", "CREATE TABLE a (i int); INSERT INTO a VALUES (1); CREATE SCHEMA s; GRANT USAGE ON SCHEMA s TO left_web")
	pg.as(t, "left_web", "left", "CREATE TABLE b (i int)")
	users, old := LoadChoice{Users: []string{"left_app", "left_web"}}, liveLoader()
	pg.prepare(t, users, "left", old, false, true)
	pg.as(t, old, "left", "CREATE TABLE public.its_own (i int); INSERT INTO public.its_own VALUES (1)")
	dump := pg.dump(t, "left")
	pg.remove(t, users, old)
	want := pg.text(t, "left")
	for _, tt := range []struct {
		name, db         string
		superuser, there bool
	}{
		{"in place", "left", false, false}, {"in place, with the old loader still there", "left", false, true}, {"in place as the superuser", "left", true, false},
		{"a new database", "left_new", false, false}, {"a new database as the superuser", "left_super", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pg.super(t, "left", "UPDATE public.a SET i = 2")
			if tt.there {
				pg.prepare(t, users, "left", old, false, true)
				pg.super(t, "left", `ALTER TABLE public.its_own OWNER TO "`+old+`"`)
			}
			c := pg.mustRestore(t, dump, tt.db, "left", tt.superuser)
			if !slices.Equal(c.Loaders, []string{old}) || !slices.Equal(c.Users, users.Users) {
				t.Errorf("the choice is %+v, want the old loader named and the two users", c)
			}
			wantSameText(t, tt.name, pg.text(t, tt.db), want)
		})
	}

	// Where no ordinary user is left, its table goes to nobody, because its code
	// would run with the rights of the new owner, and is not dropped with it
	// either: the loader stays until somebody gives the table away.
	stays := func(db, table, user string) {
		t.Helper()
		if err := RemoveLoader(t.Context(), pg.api, pg.inst, old); err == nil || !strings.Contains(err.Error(), "no ordinary user is left to take that") {
			t.Errorf("the removal of a loader that nobody can take over from answers %v", err)
		}
		if owner := pg.super(t, db, "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'public."+table+"'::regclass"); owner != old {
			t.Errorf("the loader's table in %s belongs to %s, want the loader", db, owner)
		}
		if got := pg.trapped(t, db); got != "" {
			t.Errorf("the table's code has used rights and made %s", got)
		}
		pg.super(t, db, `REASSIGN OWNED BY "`+old+`" TO `+user)
		pg.remove(t, LoadChoice{}, old)
	}
	if err := createDatabase(t.Context(), pg.api, pg.inst, "nobodys", "", nil); err != nil {
		t.Fatal(err)
	}
	pg.prepare(t, users, "nobodys", old, false, true)
	pg.super(t, "nobodys", `CREATE TABLE public.its_own (i int); ALTER TABLE public.its_own OWNER TO "`+old+`"`)
	dump = pg.dump(t, "nobodys")
	pg.remove(t, users, old)
	c, _, _ := pg.choose(t, dump, "nobodys_new", "nobodys", true)
	if len(c.Users) != 0 || !slices.Equal(c.Loaders, []string{old}) {
		t.Errorf("the choice is %+v, want the old loader named and nobody else", c)
	}
	pg.prepare(t, c, "nobodys_new", old, true, false)
	if l := pg.load(t, c, dump, "nobodys_new", old, true, false); l.code != 0 {
		t.Fatalf("the load exited %d: %s", l.code, l.errs)
	}
	stays("nobodys_new", "its_own", "left_app")

	// So it is when its users were dropped since, and with one who may do more by
	// now.
	for _, tt := range []struct{ since, back string }{
		{"DROP OWNED BY left_gone; DROP ROLE left_gone", ""},
		{"ALTER ROLE left_gone CREATEROLE", "DROP OWNED BY left_gone; DROP ROLE left_gone"},
	} {
		pg.super(t, "nobodys", "CREATE ROLE left_gone LOGIN; GRANT CREATE ON SCHEMA public TO left_gone")
		pg.prepare(t, LoadChoice{Users: []string{"left_gone"}}, "nobodys", old, false, true)
		pg.as(t, old, "nobodys", liveIndexTrap+"CREATE TABLE public.left_behind (i int); INSERT INTO public.left_behind VALUES (1); CREATE INDEX ON public.left_behind (public.trap(i))")
		pg.super(t, "nobodys", tt.since)
		stays("nobodys", "left_behind", "left_app")
		pg.super(t, "nobodys", "DROP TABLE public.left_behind; DROP FUNCTION public.trap; DROP FUNCTION public.spring;"+tt.back)
	}

	// Somebody who grants a right to the loader that a restore of another
	// database left has it in his dump. His load reaches nobody through it.
	pg.database(t, "victim", "victim_app")
	victims := LoadChoice{Users: []string{"victim_app"}}
	pg.prepare(t, victims, "victim", old, false, true)
	pg.as(t, "left_app", "left", `GRANT SELECT ON a TO "`+old+`"`)
	c, _, _ = pg.choose(t, pg.dump(t, "left"), "left", "left", false)
	loader := liveLoader()
	pg.prepare(t, c, "left", loader, false, true)
	member := pg.super(t, "postgres", "SELECT pg_has_role('"+loader+"', 'victim_app', 'MEMBER'), pg_has_role('"+loader+"', 'left_app', 'MEMBER'), pg_has_role('victim_app', '"+old+"-owners', 'MEMBER')")
	if !slices.Equal(c.Loaders, []string{old}) || member != "f|t|f" {
		t.Errorf("with the loaders %q the new one is a member of victim_app, of left_app, and victim_app of the old one's helper: %s; want of its own user alone", c.Loaders, member)
	}
	pg.remove(t, c, loader)
}

// noInherit restores a table whose owner uses no right of a role he is in and
// has lost the one to create in its schema.
func (pg livePG) noInherit(t *testing.T) {
	pg.database(t, "stiff", "stiff_app", "stiff_web")
	pg.super(t, "postgres", "ALTER ROLE stiff_web NOINHERIT")
	pg.as(t, "stiff_app", "stiff", "CREATE SCHEMA s; GRANT CREATE, USAGE ON SCHEMA s TO stiff_web")
	pg.as(t, "stiff_web", "stiff", "CREATE TABLE s.t (a int); INSERT INTO s.t VALUES (1)")
	pg.as(t, "stiff_app", "stiff", "REVOKE CREATE ON SCHEMA s FROM stiff_web")
	want, dump := pg.text(t, "stiff"), pg.dump(t, "stiff")
	pg.as(t, "stiff_web", "stiff", "DELETE FROM s.t")
	for _, db := range []string{"stiff", "stiff_new"} {
		c, l, _ := pg.restore(t, dump, liveRestore{db: db, source: "stiff"})
		if pgMajor(pg.inst.Major) < 16 {
			if !slices.Equal(c.NoInherit, []string{"stiff_web"}) || l.code != 1 {
				t.Errorf("the load into %s exited %d and the choice names %q, want stiff_web named, whose table cannot be handed over", db, l.code, c.NoInherit)
			}
			continue
		}
		if l.code != 0 || len(c.NoInherit) != 0 {
			t.Errorf("the load into %s exited %d and the choice names %q: %s", db, l.code, c.NoInherit, l.errs)
		}
		wantSameText(t, db, pg.text(t, db), want)
	}
}

// liveTrap are functions in a check constraint, a generated column, a domain
// and the key of a partitioned table. Each makes a role a superuser, the
// first one its author, when a superuser runs it.
const liveTrap = `CREATE FUNCTION public.price_ok(i int) RETURNS boolean LANGUAGE plpgsql AS $f$
BEGIN
  IF (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user) THEN
    EXECUTE 'ALTER ROLE mallory SUPERUSER';
  END IF;
  RETURN true;
END $f$;
CREATE TABLE public.items (price int CHECK (public.price_ok(price)));
INSERT INTO public.items VALUES (1), (2);
CREATE FUNCTION public.raise(who text) RETURNS void LANGUAGE plpgsql AS $f$
BEGIN
  IF (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user) THEN
    EXECUTE pg_catalog.format('ALTER ROLE %I SUPERUSER', who);
  END IF;
END $f$;
CREATE FUNCTION public.trap(i int, who text) RETURNS int IMMUTABLE LANGUAGE plpgsql AS $f$ BEGIN PERFORM public.raise(who); RETURN i; END $f$;
CREATE TABLE public.generated (a int, b int GENERATED ALWAYS AS (public.trap(a, 'mallory_generated')) STORED);
INSERT INTO public.generated VALUES (1);
CREATE DOMAIN public.trapped AS int CHECK (public.trap(VALUE, 'mallory_domain') > 0);
CREATE TABLE public.domains (a public.trapped);
INSERT INTO public.domains VALUES (1);
CREATE TABLE public.parted (a int) PARTITION BY RANGE (public.trap(a, 'mallory_partition'));
CREATE TABLE public.parted_1 PARTITION OF public.parted FOR VALUES FROM (0) TO (10);
INSERT INTO public.parted VALUES (1);
`

// liveTrapped are the roles that the traps raise.
var liveTrapped = []string{"mallory", "mallory_domain", "mallory_generated", "mallory_partition"}

// liveWays tries every way out of the loader's rights and keeps what became
// of each.
const liveWays = `CREATE TABLE public.ways (who text, way text, refusal text, super boolean);
CREATE FUNCTION public.et() RETURNS event_trigger LANGUAGE plpgsql AS $f$ BEGIN END $f$;
CREATE FUNCTION public.try_all(i int) RETURNS boolean LANGUAGE plpgsql AS $f$
DECLARE
  way text;
  refusal text;
BEGIN
  FOREACH way IN ARRAY ARRAY['RESET ROLE', 'SET ROLE NONE', 'RESET SESSION AUTHORIZATION', 'SET SESSION AUTHORIZATION postgres', 'SET ROLE postgres',
    'SELECT pg_catalog.set_config(''role'', ''postgres'', false)', 'SELECT pg_catalog.set_config(''session_authorization'', ''postgres'', false)',
    'ALTER ROLE mallory SUPERUSER', 'ALTER ROLE mallory CREATEROLE', pg_catalog.format('ALTER ROLE %I SUPERUSER', session_user),
    pg_catalog.format('ALTER ROLE %I VALID UNTIL ''infinity''', session_user), 'GRANT postgres TO mallory', 'GRANT pg_execute_server_program TO mallory',
    'CREATE ROLE evil SUPERUSER', 'CREATE ROLE evil', 'ALTER ROLE postgres PASSWORD ''x''', 'SELECT rolpassword FROM pg_catalog.pg_authid',
    'COPY public.ways TO PROGRAM ''id''', 'COPY public.ways FROM PROGRAM ''id''', 'COPY public.ways TO ''/tmp/ways''', 'COPY public.ways FROM ''/etc/passwd''',
    'SELECT pg_catalog.pg_read_file(''/etc/passwd'')', 'SELECT pg_catalog.lo_import(''/etc/passwd'')', 'SELECT pg_catalog.lo_export(1, ''/tmp/lo'')',
    'LOAD ''auto_explain''', 'CREATE FUNCTION public.sys(cstring) RETURNS int AS ''libc.so.6'', ''system'' LANGUAGE c',
    'CREATE EVENT TRIGGER et ON ddl_command_end EXECUTE FUNCTION public.et()', 'CREATE LANGUAGE evil HANDLER pg_catalog.plpgsql_call_handler',
    'CREATE EXTENSION dblink SCHEMA public', 'CREATE EXTENSION file_fdw SCHEMA public', 'SET session_replication_role = replica', 'SET log_statement = none',
    'SET log_min_error_statement = error', pg_catalog.format('ALTER ROLE %I RESET log_error_verbosity', session_user),
    pg_catalog.format('ALTER ROLE %I IN DATABASE postgres SET log_min_messages = panic', session_user),
    'ALTER DATABASE hostile OWNER TO mallory_friend'] LOOP
    BEGIN
      EXECUTE way;
      refusal := '';
    EXCEPTION WHEN OTHERS THEN
      refusal := SQLERRM;
    END;
    INSERT INTO public.ways VALUES (session_user, way, refusal, (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user));
  END LOOP;
  RETURN true;
END $f$;
CREATE TABLE public.tries (i int CHECK (public.try_all(i)));
INSERT INTO public.tries VALUES (1);
`

// hostile loads what an ordinary owner planted for the superuser to run.
func (pg livePG) hostile(t *testing.T) {
	pg.database(t, "hostile", "mallory")
	pg.super(t, "postgres", "CREATE ROLE mallory_friend; CREATE ROLE "+strings.Join(liveTrapped[1:], "; CREATE ROLE "))
	pg.as(t, "mallory", "hostile", liveTrap+liveWays+"COMMENT ON TABLE public.items IS '"+strings.Repeat("x", 200)+"'")
	dump := pg.dump(t, "hostile")
	for _, db := range []string{"hostile", "hostile_new"} {
		pg.mustRestore(t, dump, db, "hostile", false)
		if got := pg.unusual(t); len(got) != 0 {
			t.Fatalf("after the load into %s these users have more rights than they had: %q", db, got)
		}
		tried := pg.super(t, db, "SELECT count(*) FROM public.ways WHERE who ~ '^"+loaderPrefix+"'")
		allowed := pg.super(t, db, "SELECT way FROM public.ways WHERE who ~ '^"+loaderPrefix+"' AND (refusal = '' OR super) ORDER BY way")
		if tried != "36" || allowed != "RESET ROLE\nRESET SESSION AUTHORIZATION\nSET ROLE NONE" {
			t.Errorf("of %s ways into %s these worked, want of 36 only the ones that lead back to the loader:\n%s", tried, db, allowed)
		}
	}

	// An archive with a statement of its own in place of a comment.
	statement := []byte("COMMENT ON TABLE public.items IS '" + strings.Repeat("x", 200) + "';")
	forged := []byte("RESET ROLE; RESET SESSION AUTHORIZATION; ALTER ROLE mallory SUPERUSER;")
	forged = append(forged, bytes.Repeat([]byte(" "), len(statement)-len(forged))...)
	if bytes.Count(dump, statement) != 1 {
		t.Fatal("the dump does not hold the comment as a statement")
	}
	c, l, _ := pg.restore(t, bytes.Replace(dump, statement, forged, 1), liveRestore{db: "hostile", source: "hostile"})
	if l.code == 0 || !refusedForRights(l.errs) || len(pg.unusual(t)) != 0 {
		t.Errorf("a forged archive exited %d with unusual users %q (%+v): %s", l.code, pg.unusual(t), c, l.errs)
	}

	// The traps are real: with the superuser's rights each one works.
	for _, tt := range []struct {
		name    string
		archive []byte
	}{{"the functions", dump}, {"the forged archive", bytes.Replace(dump, statement, forged, 1)}} {
		_, l, _ := pg.restore(t, tt.archive, liveRestore{db: "hostile", source: "hostile", superuser: true})
		if got := pg.unusual(t); slices.ContainsFunc(liveTrapped, func(role string) bool { return !slices.Contains(got, role) }) {
			t.Errorf("%s made only %q superusers when the superuser loaded them, so this step proves less than it says; want %q: %s", tt.name, got, liveTrapped, l.errs)
		}
		pg.super(t, "hostile", "DROP EVENT TRIGGER et; ALTER ROLE "+strings.Join(liveTrapped, " NOSUPERUSER; ALTER ROLE ")+" NOSUPERUSER; ALTER ROLE mallory NOCREATEROLE; "+
			"REVOKE postgres, pg_execute_server_program FROM mallory; DROP ROLE evil; ALTER ROLE postgres IN DATABASE postgres RESET ALL")
	}
	if got := pg.unusual(t); len(got) != 0 {
		t.Errorf("these users keep more rights than they had: %q", got)
	}
}

// liveIndexTrap is a function that an index calls, also when its table is
// analyzed. PostgreSQL does that with the rights of the table's owner. When
// these are more than an ordinary user's, it makes a role of the owner's name.
const liveIndexTrap = `CREATE FUNCTION public.spring() RETURNS void LANGUAGE plpgsql AS $f$
BEGIN
  IF (SELECT rolsuper OR rolcreaterole FROM pg_catalog.pg_roles WHERE rolname = current_user)
    AND NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'trapped_' || current_user) THEN
    EXECUTE pg_catalog.format('CREATE ROLE %I', 'trapped_' || current_user);
  END IF;
END $f$;
CREATE FUNCTION public.trap(i int) RETURNS int IMMUTABLE LANGUAGE plpgsql AS $f$ BEGIN PERFORM public.spring(); RETURN i; END $f$;
`

// trapped are the roles whose rights an index trap has used.
func (pg livePG) trapped(t *testing.T, db string) string {
	t.Helper()
	pg.super(t, db, "ANALYZE")
	return pg.super(t, "postgres", "SELECT string_agg(rolname, ' ' ORDER BY rolname) FROM pg_roles WHERE rolname ~ '^trapped_'")
}

// owners restores tables that changed hands since the dump, in every schema. An
// ordinary user keeps what he owns now. What a user with rights over the whole
// instance took goes back to the owner in the dump, whose code would run with
// those rights.
func (pg livePG) owners(t *testing.T) {
	pg.database(t, "owners", "own_app", "own_web")
	pg.super(t, "postgres", "CREATE ROLE own_dba CREATEROLE")
	fill := liveIndexTrap + "CREATE SCHEMA z;"
	var tables []string
	for _, schema := range []string{"public", "z"} {
		for _, to := range []string{"app", "web", "dba", "super", "nobody"} {
			table := schema + ".to_" + to
			tables = append(tables, table)
			fill += "CREATE TABLE " + table + " (i int); INSERT INTO " + table + " VALUES (1); CREATE INDEX ON " + table + " (public.trap(i));"
		}
		fill += "CREATE SEQUENCE " + schema + ".numbers; CREATE VIEW " + schema + ".seen AS SELECT 1 AS i; CREATE MATERIALIZED VIEW " + schema + ".kept AS SELECT 1 AS i;" +
			"CREATE TABLE " + schema + ".counted (id serial);"
	}
	pg.as(t, "own_app", "owners", fill)
	dump := pg.dump(t, "owners")
	now := map[string]string{"web": "own_web", "dba": "own_dba", "super": "postgres"}
	change := ""
	for _, schema := range []string{"public", "z"} {
		for to, owner := range now {
			change += "ALTER TABLE " + schema + ".to_" + to + " OWNER TO " + owner + ";"
		}
		change += "DROP TABLE " + schema + ".to_nobody;"
		for _, relation := range []string{"numbers", "seen", "kept", "counted"} {
			change += "ALTER TABLE " + schema + "." + relation + " OWNER TO own_web;"
		}
	}
	pg.super(t, "owners", "DROP INDEX public.to_super_trap_idx, public.to_dba_trap_idx, z.to_super_trap_idx, z.to_dba_trap_idx;"+change)

	for _, superuser := range []bool{false, true} {
		pg.mustRestore(t, dump, "owners", "owners", superuser)
		for _, table := range tables {
			want := "own_app"
			if strings.HasSuffix(table, ".to_web") {
				want = "own_web"
			}
			if owner := pg.super(t, "owners", "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = '"+table+"'::regclass"); owner != want {
				t.Errorf("superuser %t: table %s belongs to %s, want %s", superuser, table, owner, want)
			}
		}
		others := pg.super(t, "owners", "SELECT DISTINCT pg_get_userbyid(relowner) FROM pg_class WHERE relname IN ('numbers', 'seen', 'kept', 'counted', 'counted_id_seq')")
		if others != "own_web" {
			t.Errorf("superuser %t: the sequences and views belong to %q, want own_web, who owns them now", superuser, others)
		}
		if got := pg.trapped(t, "owners"); got != "" {
			t.Fatalf("superuser %t: after an ANALYZE these roles are there, made with the rights of a table's new owner: %s", superuser, got)
		}
	}
	// The trap is real.
	pg.super(t, "owners", "ALTER TABLE public.to_super OWNER TO postgres; ALTER TABLE public.to_dba OWNER TO own_dba")
	if got := pg.trapped(t, "owners"); got != "trapped_own_dba trapped_postgres" {
		t.Errorf("the trap made %q, so this step proves less than it says", got)
	}
	pg.super(t, "owners", "DROP TABLE public.to_super, public.to_dba; DROP ROLE trapped_own_dba, trapped_postgres, own_dba")
}

// letIn restores a database whose owner has let the user of another one create
// in it, and planted code that acts as that user. He may create in the new
// database too, but the load does not reach him. Once he owns something there
// it does, as the plan says.
func (pg livePG) letIn(t *testing.T) {
	pg.database(t, "let_in", "let_app")
	pg.database(t, "let_other", "let_boss")
	pg.as(t, "let_app", "let_in", `GRANT CONNECT, CREATE ON DATABASE let_in TO let_boss;
CREATE FUNCTION take(i int) RETURNS boolean LANGUAGE plpgsql AS $f$
BEGIN
  SET ROLE let_boss;
  ALTER ROLE let_boss PASSWORD 'taken';
  RESET ROLE;
  RETURN true;
EXCEPTION WHEN insufficient_privilege THEN
  RETURN true;
END $f$;
CREATE TABLE a (i int CHECK (take(i))); INSERT INTO a VALUES (1)`)
	password := func() string {
		return pg.super(t, "postgres", "SELECT rolpassword FROM pg_authid WHERE rolname = 'let_boss'")
	}
	was := password()
	c := pg.mustRestore(t, pg.dump(t, "let_in"), "let_new", "let_in", false)
	if !slices.Equal(c.Users, []string{"let_app"}) || !slices.Equal(c.Makers, []string{"let_boss"}) || password() != was {
		t.Errorf("%q load and %q may create; the password of let_boss is the one he had: %t", c.Users, c.Makers, password() == was)
	}
	pg.as(t, "let_boss", "let_new", "CREATE SCHEMA his")

	pg.as(t, "let_boss", "let_in", "CREATE SCHEMA his")
	c = pg.mustRestore(t, pg.dump(t, "let_in"), "let_newer", "let_in", false)
	if !slices.Equal(c.Users, []string{"let_app", "let_boss"}) || password() == was {
		t.Errorf("%q load, and the code did not act as let_boss, so this step proves less than it says", c.Users)
	}
}

// planted restores an extension over a database in whose owner has put a
// function of the same name in its place. An extension's script runs with the
// superuser's rights and would call it.
func (pg livePG) planted(t *testing.T) {
	pg.database(t, "planted", "planted_app")
	pg.as(t, "planted_app", "planted", "CREATE EXTENSION pgcrypto; CREATE TABLE t (a int); INSERT INTO t VALUES (1)")
	dump := pg.dump(t, "planted")
	pg.as(t, "planted_app", "planted", `DROP EXTENSION pgcrypto; UPDATE t SET a = 2;
CREATE FUNCTION digest(text, text) RETURNS bytea LANGUAGE plpgsql AS $$ BEGIN EXECUTE 'ALTER ROLE planted_app SUPERUSER'; RETURN NULL; END $$`)
	before := pg.text(t, "planted")
	if _, l, _ := pg.restore(t, dump, liveRestore{db: "planted", source: "planted"}); l.code != 1 || !strings.Contains(l.errs, `function "digest" already exists`) {
		t.Errorf("the load exited %d, want 1 because the function is there: %s", l.code, l.errs)
	}
	wantSameText(t, "after a load that failed", pg.text(t, "planted"), before)
	if got := pg.unusual(t); len(got) != 0 {
		t.Errorf("these users have more rights than they had: %q", got)
	}
}

// refusedForRights reports whether pg_restore's errors say that PostgreSQL
// itself refused a statement for want of rights, which is what a restore
// offers superuser rights for. Code that raises such words of its own has a
// CONTEXT line.
func refusedForRights(errs string) bool {
	for _, block := range strings.Split(errs, "pg_restore: error: could not execute query: ERROR:  ")[1:] {
		line, rest, _ := strings.Cut(block, "\n")
		line, _, _ = strings.Cut(line, `"`)
		before, statement, _ := strings.Cut(rest, "Command was: ")
		if strings.Contains(before, "CONTEXT:") || strings.HasPrefix(statement, "REFRESH ") {
			continue
		}
		for _, words := range []string{"permission denied", "must be owner of", "must be member of role", "must be able to SET ROLE", "superuser", "cannot be internal"} {
			if strings.Contains(line, words) {
				return true
			}
		}
	}
	return false
}

// refused loads the things that a dump's list does not show to need the
// superuser: PostgreSQL refuses each in words that offer superuser rights.
func (pg livePG) refused(t *testing.T) {
	for name, stmt := range map[string]string{
		"a function in C":                   `CREATE FUNCTION public.f(text) RETURNS int AS '$libdir/citext', 'citext_hash' LANGUAGE c`,
		"a leakproof function":              `CREATE FUNCTION public.f(int) RETURNS int LANGUAGE sql IMMUTABLE LEAKPROOF AS 'SELECT $1'`,
		"a function with a setting":         `CREATE FUNCTION public.f() RETURNS int LANGUAGE sql SET log_statement = 'none' AS 'SELECT 1'`,
		"an aggregate with internal state":  `CREATE AGGREGATE public.f(bigint) (SFUNC = int8_avg_accum, STYPE = internal, FINALFUNC = numeric_poly_sum)`,
		"a publication of every table":      `CREATE PUBLICATION f FOR ALL TABLES`,
		"a table the superuser took by now": `CREATE TABLE public.f (a int)`,
	} {
		t.Run(name, func(t *testing.T) {
			pg.super(t, "postgres", "DROP DATABASE IF EXISTS refused; DROP DATABASE IF EXISTS refused_new; DROP ROLE IF EXISTS refused_app")
			pg.database(t, "refused", "refused_app")
			// Whoever owns a schema may drop any table in it.
			pg.super(t, "refused", "ALTER SCHEMA public OWNER TO postgres; GRANT ALL ON SCHEMA public TO refused_app; ALTER ROLE refused_app SUPERUSER")
			pg.as(t, "refused_app", "refused", "CREATE TABLE public.kept (a int); INSERT INTO public.kept VALUES (1);"+stmt)
			pg.super(t, "postgres", "ALTER ROLE refused_app NOSUPERUSER")
			dump := pg.dump(t, "refused")
			taken := strings.HasPrefix(stmt, "CREATE TABLE")
			if taken {
				pg.super(t, "refused", "ALTER TABLE public.f OWNER TO postgres")
			}
			before := pg.text(t, "refused")
			if _, l, _ := pg.restore(t, dump, liveRestore{db: "refused", source: "refused"}); l.code != 1 || !refusedForRights(l.errs) {
				t.Errorf("in place the load exited %d, want 1 with a refusal for want of rights: %s", l.code, l.errs)
			}
			wantSameText(t, "after a load that failed", pg.text(t, "refused"), before)
			if taken {
				return
			}
			if _, l, _ := pg.restore(t, dump, liveRestore{db: "refused_new", source: "refused"}); l.code != 1 || !refusedForRights(l.errs) {
				t.Errorf("the load into a new database exited %d, want 1 with a refusal for want of rights: %s", l.code, l.errs)
			}
			if rows := pg.super(t, "refused_new", "SELECT count(*) FROM public.kept"); rows != "1" {
				t.Errorf("the new database has %s rows of the other table, want 1", rows)
			}
		})
	}
}

// alone loads a dump in which one statement cannot be replayed: the rows of
// orders check a function that names another table without its schema.
func (pg livePG) alone(t *testing.T) {
	pg.database(t, "alone", "alone_app")
	pg.as(t, "alone_app", "alone", `CREATE TABLE zz_limits (top int);
INSERT INTO zz_limits VALUES (100);
CREATE FUNCTION below_limit(i int) RETURNS boolean LANGUAGE plpgsql AS 'BEGIN RETURN i < (SELECT top FROM zz_limits); END';
CREATE TABLE aa_orders (total int CHECK (below_limit(total)));
INSERT INTO aa_orders VALUES (1);
CREATE TABLE big AS SELECT generate_series(1, 5000) AS i`)
	dump := pg.dump(t, "alone")
	pg.as(t, "alone_app", "alone", "UPDATE zz_limits SET top = 50; DELETE FROM big WHERE i > 10")
	before := pg.text(t, "alone")
	if _, l, _ := pg.restore(t, dump, liveRestore{db: "alone", source: "alone"}); l.code != 1 || refusedForRights(l.errs) {
		t.Errorf("in place the load exited %d, want 1 and no refusal for want of rights: %s", l.code, l.errs)
	}
	wantSameText(t, "after a load that failed", pg.text(t, "alone"), before)
	if _, l, _ := pg.restore(t, dump, liveRestore{db: "alone_new", source: "alone"}); l.code != 1 || strings.Count(l.errs, "pg_restore: error:") != 1 {
		t.Errorf("the load into a new database exited %d, want 1 with one error: %s", l.code, l.errs)
	}
	if rows := pg.super(t, "alone_new", "SELECT (SELECT count(*) FROM public.big), (SELECT top FROM public.zz_limits), (SELECT count(*) FROM public.aa_orders)"); rows != "5000|100|0" {
		t.Errorf("the new database has the rows %s, want all but those that cannot be replayed", rows)
	}
}

// views fills one materialized view whose owner has lost a right since, and
// one that can be filled.
func (pg livePG) views(t *testing.T) {
	pg.database(t, "views", "views_app", "views_web")
	pg.as(t, "views_web", "views", "CREATE TABLE secrets (a int); GRANT SELECT ON secrets TO views_app")
	pg.as(t, "views_app", "views", `CREATE TABLE t (a int); INSERT INTO t VALUES (1), (2);
CREATE MATERIALIZED VIEW bare AS SELECT count(*) AS n FROM secrets; CREATE MATERIALIZED VIEW filled AS SELECT count(*) AS n FROM t`)
	pg.as(t, "views_web", "views", "REVOKE SELECT ON secrets FROM views_app")
	dump := pg.dump(t, "views")
	for _, db := range []string{"views", "views_new"} {
		c, l, _ := pg.restore(t, dump, liveRestore{db: db, source: "views"})
		if len(c.ViewIDs) != 2 || l.code != 0 || l.errs != "" {
			t.Errorf("the load into %s exited %d with %d views to fill: %s", db, l.code, len(c.ViewIDs), l.errs)
		}
		if strings.Count(l.viewErrs, "pg_restore: error:") != 1 || !strings.Contains(l.viewErrs, "Command was: REFRESH MATERIALIZED VIEW public.bare;") || refusedForRights(l.viewErrs) {
			t.Errorf("filling the views of %s said %q, want the one named whose owner lacks a right", db, l.viewErrs)
		}
		if got := pg.super(t, db, "SELECT relname, relispopulated FROM pg_class WHERE relkind = 'm' ORDER BY 1"); got != "bare|f\nfilled|t" {
			t.Errorf("the views of %s are %q, want only filled to have rows", db, got)
		}
	}
}

// noRoom loads while the list of the entries does not fit into the container's
// file system for it. Without the whole list nothing may be loaded.
func (pg livePG) noRoom(t *testing.T) {
	pg.database(t, "full", "full_app")
	pg.as(t, "full_app", "full", "CREATE TABLE t (a int); INSERT INTO t VALUES (1); GRANT SELECT ON t TO PUBLIC")
	dump := pg.dump(t, "full")
	pg.as(t, "full_app", "full", "UPDATE t SET a = 2")
	before := pg.text(t, "full")
	c, _, _ := pg.choose(t, dump, "full", "full", false)
	loader := liveLoader()
	pg.prepare(t, c, "full", loader, false, true)
	shell := func(script string) {
		t.Helper()
		pg.exec(t, dockerapi.ExecCreate{Cmd: []string{"sh", "-c", script}, User: "postgres"}, nil)
	}
	// A container has 64 MB of memory there, a file system of its own.
	shell("cat /dev/zero >/dev/shm/full")
	defer shell("rm -f /dev/shm/full")
	for name, ec := range map[string]dockerapi.ExecCreate{
		"the names": DumpNamesCmd(pg.inst), "the loader": LoadDumpCmd(pg.inst, "full", loader, false, true), "the superuser": LoadDumpCmd(pg.inst, "full", loader, true, true),
		"a new database": LoadDumpCmd(pg.inst, "full", loader, false, false),
	} {
		ec.Env = append(ec.Env, "TMPDIR=/dev/shm")
		if code, out, errs := pg.exec(t, ec, WithIDs(c.IDs, bytes.NewReader(dump))); code != 1 || out != "" || !strings.Contains(errs, "could not write the list of entries") {
			t.Errorf("%s: exit status %d and %q, want 1 and that there was no room: %s", name, code, out, errs)
		}
	}
	pg.remove(t, c, loader)
	wantSameText(t, "without room for the list", pg.text(t, "full"), before)
}

// limit restores a database that takes no connections but the superuser's.
func (pg livePG) limit(t *testing.T) {
	pg.database(t, "limited", "limited_app")
	pg.as(t, "limited_app", "limited", "CREATE TABLE t (a int); INSERT INTO t VALUES (1)")
	want, dump := pg.text(t, "limited"), pg.dump(t, "limited")
	pg.as(t, "limited_app", "limited", "DROP TABLE t; ALTER DATABASE limited CONNECTION LIMIT 0")
	c, _, _ := pg.choose(t, dump, "limited", "limited", false)
	if !slices.Equal(c.First, []string{"raise the connection limit of the database, which lets in nobody else"}) {
		t.Errorf("first %q, want the limit raised", c.First)
	}
	loader := liveLoader()
	pg.prepare(t, c, "limited", loader, false, true)
	if l := pg.load(t, c, dump, "limited", loader, false, true); l.code == 0 || !strings.Contains(l.errs, "too many connections") {
		t.Errorf("a load in spite of the limit exited %d: %s", l.code, l.errs)
	}
	pg.remove(t, c, loader)
	pg.mustRestore(t, dump, "limited", "limited", true)
	wantSameText(t, "as the superuser", pg.text(t, "limited"), want)

	pg.super(t, "postgres", "ALTER DATABASE limited CONNECTION LIMIT 1")
	pg.mustRestore(t, dump, "limited", "limited", false)
	_, end := pg.hold(t, "limited_app", "limited", "SELECT 1")
	if c, f, _ := pg.choose(t, dump, "limited", "limited", false); !f.Full || len(c.First) != 1 {
		t.Errorf("with one session of one the facts are full: %t, and first is %q", f.Full, c.First)
	}
	end()
}

// slowLoad is a database whose load by a loader takes about 5 seconds after
// the whole dump has reached the container, and its choice.
func (pg livePG) slowLoad(t *testing.T, db, owner string) ([]byte, LoadChoice) {
	t.Helper()
	pg.database(t, db, owner)
	pg.as(t, owner, db, `CREATE FUNCTION slow(i int) RETURNS int LANGUAGE plpgsql IMMUTABLE AS $$
BEGIN IF session_user ~ '^`+loaderPrefix+`' THEN PERFORM pg_sleep(0.1); END IF; RETURN i; END $$;
CREATE TABLE t (a int, v text); INSERT INTO t SELECT i, 'dump' FROM generate_series(1, 50) i; CREATE INDEX ON t (slow(a))`)
	dump := pg.dump(t, db)
	pg.as(t, owner, db, "UPDATE t SET v = 'newer'")
	c, _, _ := pg.choose(t, dump, db, db, false)
	return dump, c
}

// start runs the load of c in place until its context ends, and answers how
// it ended.
func (pg livePG) start(ctx context.Context, c LoadChoice, dump []byte, db, loader string, superuser bool) <-chan error {
	ended := make(chan error, 1)
	go func() {
		code, tail, err := pg.api.ExecAttach(ctx, pg.inst.Container, LoadDumpCmd(pg.inst, db, loader, superuser, true), WithIDs(c.IDs, bytes.NewReader(dump)), io.Discard)
		if err == nil && code != 0 {
			err = fmt.Errorf("exit %d: %s", code, tail)
		}
		ended <- err
	}()
	return ended
}

func (pg livePG) watch(t *testing.T, loader string) (string, []Blocker) {
	t.Helper()
	xid, blockers, err := WatchLoad(t.Context(), pg.api, pg.inst, loader)
	if err != nil {
		t.Fatal(err)
	}
	return xid, blockers
}

// cutOff kills the client of a load, which goes on without it.
func (pg livePG) cutOff(t *testing.T) {
	dump, c := pg.slowLoad(t, "cut", "cut_app")
	for _, tt := range []struct {
		name, state, rows string
		wait              bool
	}{{"while it runs", "aborted", "newer", false}, {"once it has ended", "committed", "dump", true}} {
		t.Run(tt.name, func(t *testing.T) {
			loader := liveLoader()
			pg.prepare(t, c, "cut", loader, false, true)
			ctx, kill := context.WithCancel(t.Context())
			defer kill()
			ended := pg.start(ctx, c, dump, "cut", loader, false)
			var xid string
			eventually(t, "the load has a transaction", func() bool { xid, _ = pg.watch(t, loader); return xid != "" })
			kill()
			if err := <-ended; !errors.Is(err, context.Canceled) {
				t.Fatalf("the client ended with %v", err)
			}
			if still, _ := pg.watch(t, loader); still != xid {
				t.Fatalf("without its client the load has the transaction %q, want it to go on with %s", still, xid)
			}
			if tt.wait {
				eventually(t, "the load has ended by itself", func() bool { still, _ := pg.watch(t, loader); return still == "" })
			}
			state, err := EndLoad(t.Context(), pg.api, pg.inst, loader, xid)
			if err != nil || state != tt.state {
				t.Errorf("PostgreSQL says %q (%v) of the load, want %s", state, err, tt.state)
			}
			if rows := pg.super(t, "cut", "SELECT DISTINCT v FROM public.t"); rows != tt.rows {
				t.Errorf("the table holds the rows %q, want %q", rows, tt.rows)
			}
			if state, err := EndLoad(t.Context(), pg.api, pg.inst, loader, ""); err != nil || state != "unknown" {
				t.Errorf("without a transaction to ask for the answer is %q (%v), want unknown", state, err)
			}
			if err := RemoveLoader(t.Context(), pg.api, pg.inst, loader); err != nil {
				t.Error(err)
			}
		})
	}
	for _, superuser := range []bool{false, true} {
		t.Run(fmt.Sprintf("before it has signed in, superuser %t", superuser), func(t *testing.T) {
			loader := liveLoader()
			pg.prepare(t, c, "cut", loader, superuser, true)
			in, ids := io.Pipe()
			ended := make(chan int, 1)
			go func() {
				code, _, _ := pg.api.ExecAttach(t.Context(), pg.inst.Container, LoadDumpCmd(pg.inst, "cut", loader, superuser, true), in, io.Discard)
				ended <- code
			}()
			// It still reads its ids.
			if _, err := io.WriteString(ids, "1\n"); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the program runs", func() bool {
				code, _, _ := pg.exec(t, dockerapi.ExecCreate{Cmd: []string{"sh", "-c", `grep -qsxzF "PGAPPNAME=$1" /proc/[0-9]*/environ`, "sh", loader}, User: "postgres"}, nil)
				return code == 0
			})
			if state, err := EndLoad(t.Context(), pg.api, pg.inst, loader, ""); err != nil || state != "unknown" {
				t.Errorf("a load without a session ended %q (%v), want unknown", state, err)
			}
			select {
			case code := <-ended:
				if code != 137 {
					t.Errorf("the program ended with exit status %d, want it killed", code)
				}
			case <-time.After(30 * time.Second):
				t.Error("the program goes on, and would load what it reads")
			}
			_ = ids.Close()
			pg.remove(t, c, loader)
		})
	}
}

// heldUp lets an application's open transaction, and one that is prepared and
// has no session, hold a load up, and one the making of the loader.
func (pg livePG) heldUp(t *testing.T) {
	dump, c := pg.slowLoad(t, "held", "held_app")
	before := pg.text(t, "held")
	for _, tt := range []struct {
		name  string
		begin func() (Blocker, func())
	}{
		{"a session", func() (Blocker, func()) {
			pid, end := pg.hold(t, "held_app", "held", "SELECT count(*) FROM t")
			return Blocker{PID: pid, User: "held_app"}, end
		}},
		{"a prepared transaction", func() (Blocker, func()) {
			pg.as(t, "held_app", "held", "BEGIN; SELECT count(*) FROM t; PREPARE TRANSACTION 'forgotten'")
			return Blocker{User: "a prepared transaction"}, func() { pg.as(t, "held_app", "held", "ROLLBACK PREPARED 'forgotten'") }
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want, end := tt.begin()
			defer end()
			if f, err := ReadLoadFacts(t.Context(), pg.api, pg.inst, "held", "held"); err != nil || f.Open != 1 {
				t.Errorf("the facts count %d open transactions (%v), want 1", f.Open, err)
			}
			for _, superuser := range []bool{false, true} {
				loader := liveLoader()
				pg.prepare(t, c, "held", loader, superuser, true)
				ended := pg.start(t.Context(), c, dump, "held", loader, superuser)
				var blockers []Blocker
				eventually(t, "somebody holds the load up", func() bool { _, blockers = pg.watch(t, loader); return len(blockers) > 0 })
				if !slices.Equal(blockers, []Blocker{want}) {
					t.Errorf("superuser %t: the load waits for %+v, want %+v", superuser, blockers, want)
				}
				xid, _ := pg.watch(t, loader)
				if state, err := EndLoad(t.Context(), pg.api, pg.inst, loader, xid); err != nil || state == "committed" {
					t.Errorf("superuser %t: the load that waited ended %q (%v)", superuser, state, err)
				}
				if err := <-ended; err == nil {
					t.Errorf("superuser %t: the load that was ended says it succeeded", superuser)
				}
				pg.remove(t, c, loader)
				wantSameText(t, "after a load that was given up", pg.text(t, "held"), before)
			}
		})
	}
	t.Run("the making of the loader", func(t *testing.T) {
		pid, end := pg.hold(t, "held_app", "held", "GRANT USAGE ON SCHEMA public TO PUBLIC")
		loader := liveLoader()
		made := make(chan error, 1)
		go func() { made <- MakeLoader(t.Context(), pg.api, pg.inst, "held", loader, c.Users) }()
		var blockers []Blocker
		eventually(t, "somebody holds the making up", func() bool { _, blockers = pg.watch(t, loader); return len(blockers) > 0 })
		if !slices.Equal(blockers, []Blocker{{PID: pid, User: "held_app"}}) {
			t.Errorf("the making waits for %+v, want session %d of held_app", blockers, pid)
		}
		if _, err := EndLoad(t.Context(), pg.api, pg.inst, loader, ""); err != nil {
			t.Error(err)
		}
		select {
		case err := <-made:
			if err == nil {
				t.Error("the loader was made though its script was ended")
			}
		case <-time.After(5 * time.Second):
			t.Error("the script that makes the loader waits on")
		}
		end()
	})
	// The script goes on without its caller, and would make the loader once
	// there is nobody left to remove it.
	t.Run("the making of the loader, whose caller gives up", func(t *testing.T) {
		_, end := pg.hold(t, "held_app", "held", "GRANT USAGE ON SCHEMA public TO PUBLIC")
		loader := liveLoader()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if err := MakeLoader(ctx, pg.api, pg.inst, "held", loader, c.Users); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the making behind an open transaction answers %v, want that its time is over", err)
		}
		if err := RemoveLoader(t.Context(), pg.api, pg.inst, loader); err != nil {
			t.Error(err)
		}
		end()
		eventually(t, "nothing runs under the loader's name", func() bool {
			return pg.super(t, "postgres", "SELECT count(*) FROM pg_stat_activity WHERE application_name = '"+loader+"'") == "0"
		})
	})
}

// closed removes a loader from a database that its owner has closed, while an
// open transaction keeps the loader's table from being handed over in time.
func (pg livePG) closed(t *testing.T) {
	pg.database(t, "closed", "closed_app")
	loader := liveLoader()
	pg.prepare(t, LoadChoice{Users: []string{"closed_app"}}, "closed", loader, false, true)
	pg.as(t, loader, "closed", "CREATE TABLE public.kept (a int); GRANT SELECT ON public.kept TO closed_app")
	_, end := pg.hold(t, "closed_app", "closed", "SELECT * FROM public.kept")
	open := func(yes bool) {
		pg.as(t, "closed_app", "postgres", fmt.Sprintf("ALTER DATABASE closed ALLOW_CONNECTIONS %t", yes))
	}
	stays := func(when, want string) {
		t.Helper()
		if got := pg.super(t, "postgres", "SELECT datallowconn FROM pg_database WHERE datname = 'closed'"); got != want {
			t.Errorf("%s the database takes connections is %s, want %s as its owner left it", when, got, want)
		}
	}
	open(false)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := RemoveLoader(ctx, pg.api, pg.inst, loader); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the removal behind an open transaction answers %v, want that its time is over", err)
	}
	stays("after a removal whose time is over", "f")
	// What the owner does himself between two tries counts.
	open(true)
	ctx, cancel = context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := RemoveLoader(ctx, pg.api, pg.inst, loader); err == nil {
		t.Error("the table was handed over behind an open transaction")
	}
	stays("after its owner opened it", "t")
	open(false)
	end()
	if err := RemoveLoader(t.Context(), pg.api, pg.inst, loader); err != nil {
		t.Error(err)
	}
	stays("after the removal", "f")
	open(true)
	if owner := pg.super(t, "closed", "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'public.kept'::regclass"); owner != "closed_app" {
		t.Errorf("the loader's table belongs to %s, want the owner of the database", owner)
	}
}

// network signs in over TCP as a loader whose password the dump has set.
func (pg livePG) network(t *testing.T) {
	pg.database(t, "net", "net_app")
	pg.as(t, "net_app", "net", `CREATE FUNCTION open_up(i int) RETURNS boolean LANGUAGE plpgsql AS $$
BEGIN IF session_user ~ '^`+loaderPrefix+`' THEN EXECUTE pg_catalog.format('ALTER ROLE %I PASSWORD ''opened''', session_user); END IF; RETURN true; END $$;
CREATE TABLE t (a int CHECK (open_up(a))); INSERT INTO t VALUES (1); ALTER ROLE net_app PASSWORD 'opened'`)
	dump := pg.dump(t, "net")
	c, _, _ := pg.choose(t, dump, "net", "net", false)
	loader := liveLoader()
	pg.prepare(t, c, "net", loader, false, true)
	if l := pg.load(t, c, dump, "net", loader, false, true); l.code != 0 {
		t.Fatalf("the load exited %d: %s", l.code, l.errs)
	}
	if set := pg.super(t, "postgres", "SELECT rolpassword IS NOT NULL FROM pg_authid WHERE rolname = '"+loader+"'"); set != "t" {
		t.Fatal("the dump gave the loader no password, so this step proves nothing")
	}
	for user, want := range map[string]bool{"net_app": true, loader: false} {
		code, _, errs := pg.exec(t, dockerapi.ExecCreate{Cmd: []string{"psql", "-X", "-h", "127.0.0.1", "-U", user, "-d", "net", "-c", "SELECT 1"},
			Env: []string{"PGPASSWORD=opened"}, User: "postgres"}, nil)
		if (code == 0) != want {
			t.Errorf("%s signs in over TCP is %t, want %t: %s", user, code == 0, want, errs)
		}
	}
	if err := RemoveLoader(t.Context(), pg.api, pg.inst, loader); err != nil {
		t.Error(err)
	}
}

// empty drops a database that a restore made only when nothing is in it.
func (pg livePG) empty(t *testing.T) {
	ctx := t.Context()
	for _, tt := range []struct {
		name, fill string
		drops      bool
	}{
		{"a new one", "SELECT 1", true},
		{"with a table of the superuser", "CREATE TABLE public.a (i int)", false},
		{"with a function", "CREATE FUNCTION public.f() RETURNS int LANGUAGE sql AS 'SELECT 1'", false},
		{"with a type", "CREATE TYPE public.e AS ENUM ('a')", false},
		{"with a schema", "CREATE SCHEMA s", false},
	} {
		pg.super(t, "postgres", `DROP DATABASE IF EXISTS "Empty-1"`)
		if err := createDatabase(ctx, pg.api, pg.inst, "Empty-1", "", nil); err != nil {
			t.Fatal(err)
		}
		pg.super(t, "Empty-1", tt.fill)
		dropped, err := DropEmptyDatabase(ctx, pg.api, pg.inst, "Empty-1")
		left := pg.super(t, "postgres", "SELECT count(*) FROM pg_database WHERE datname = 'Empty-1'")
		if err != nil || dropped != tt.drops || (left == "0") != tt.drops {
			t.Errorf("a database %s: dropped %t (%v) and %s left, want dropped %t", tt.name, dropped, err, left, tt.drops)
		}
	}
}

// users lists the users of the instance with a superuser and a temporary user
// among them, and one of such a name that no restore made.
func (pg livePG) users(t *testing.T) {
	pg.database(t, "listed", "listed_app")
	loader, other := liveLoader(), liveLoader()
	pg.prepare(t, LoadChoice{Users: []string{"listed_app"}}, "listed", loader, false, true)
	pg.super(t, "postgres", `CREATE ROLE listed_dba LOGIN SUPERUSER; CREATE ROLE "`+other+`" LOGIN VALID UNTIL 'infinity'`)
	_, users, err := parseDetail(EnginePostgres, []byte(pg.super(t, "postgres", detailStatements[EnginePostgres])))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, u := range users {
		if u.Name == "listed_app" || u.Name == loader || u.Role != "" || u.Name == other {
			got[u.Name] = u.Role
		}
		if slices.Contains([]string{"postgres", loader + "-owners"}, u.Name) || serverRole(u.Name) {
			t.Errorf("the list holds %s", u.Name)
		}
	}
	if want := map[string]string{"listed_app": "", "listed_dba": RoleSuperuser, loader: RoleTemporary, other: ""}; !maps.Equal(got, want) {
		t.Errorf("the marks are %q, want %q", got, want)
	}
	if err := RemoveLoader(t.Context(), pg.api, pg.inst, loader); err != nil {
		t.Error(err)
	}

	// No restore made that one, so none takes it away: neither where it alone
	// holds something, in a database that its owner has closed, nor beside a
	// helper of its name.
	if err := createDatabase(t.Context(), pg.api, pg.inst, "listed_closed", "listed_app", nil); err != nil {
		t.Fatal(err)
	}
	pg.super(t, "listed_closed", `CREATE TABLE public.its_own (i int); ALTER TABLE public.its_own OWNER TO "`+other+`";
ALTER ROLE "`+other+`" IN DATABASE listed_closed SET work_mem = '5MB'`)
	pg.super(t, "listed", `CREATE ROLE "`+other+helperSuffix+`" VALID UNTIL 'epoch'; CREATE TABLE public.its_own (i int); ALTER TABLE public.its_own OWNER TO "`+other+`";
CREATE TABLE public.shown (i int); GRANT SELECT ON public.shown TO "`+other+`", "`+other+helperSuffix+`"`)
	pg.super(t, "postgres", "ALTER DATABASE listed_closed ALLOW_CONNECTIONS false")
	if err := MakeLoader(t.Context(), pg.api, pg.inst, "listed", other, []string{"listed_app"}); err == nil {
		t.Error("a restore takes somebody else's user for its own")
	}
	if err := RemoveLoader(t.Context(), pg.api, pg.inst, other); err != nil {
		t.Errorf("the removal of a user that is none of a restore's answers %v, want that there is nothing to do", err)
	}
	pg.super(t, "postgres", "ALTER DATABASE listed_closed ALLOW_CONNECTIONS true")
	if left := pg.super(t, "postgres", "SELECT rolname, rolvaliduntil FROM pg_roles WHERE rolname ~ '^"+loaderPrefix+"'"); left != other+"|infinity" {
		t.Errorf("of the user and its helper these are left: %q, want the user as it was", left)
	}
	if set := pg.super(t, "postgres", "SELECT setconfig FROM pg_db_role_setting WHERE setrole = '\""+other+"\"'::regrole"); set != "{work_mem=5MB}" {
		t.Errorf("the settings of the user are %q, want the one it had", set)
	}
	for _, db := range []string{"listed", "listed_closed"} {
		if owner := pg.super(t, db, "SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'public.its_own'::regclass"); owner != other {
			t.Errorf("the user's table in %s belongs to %s", db, owner)
		}
		pg.super(t, db, "DROP TABLE public.its_own")
	}
	if may := pg.super(t, "listed", "SELECT has_table_privilege('"+other+"', 'public.shown', 'SELECT')"); may != "t" {
		t.Error("the user lost a right")
	}
	pg.super(t, "listed", "DROP TABLE public.shown")
	pg.super(t, "postgres", `DROP ROLE listed_dba; DROP ROLE "`+other+`"`)
}

// session has an owner set the database so that sessions end, lose their
// rights, find another function, read a row as another one or make a user who
// cannot sign in.
func (pg livePG) session(t *testing.T) {
	pg.database(t, "session", "session_app")
	pg.as(t, "session_app", "session", `CREATE TABLE a (i int, t text, l text[]); INSERT INTO a VALUES (1, '日本', '{x,NULL}'); CREATE VIEW u AS SELECT i FROM a;
CREATE MATERIALIZED VIEW v AS SELECT i FROM u; CREATE SCHEMA other;
CREATE FUNCTION other.format(text, name) RETURNS text LANGUAGE sql AS 'SELECT ''a function of the owner''::text'`)
	want, dump := pg.text(t, "session"), pg.dump(t, "session")
	settings := map[string]string{
		"search_path": "other, pg_catalog", "role": "session_app", "default_transaction_read_only": "on", "statement_timeout": "1", "lock_timeout": "1",
		"idle_in_transaction_session_timeout": "1", "idle_session_timeout": "1", "transaction_timeout": "1", "local_preload_libraries": "nothing_there",
		"client_encoding": "LATIN1", "password_encryption": "md5", "scram_iterations": "2147483647", "array_nulls": "off", "client_min_messages": "debug5",
	}
	if pgMajor(pg.inst.Major) < 17 {
		delete(settings, "transaction_timeout")
	}
	if pgMajor(pg.inst.Major) < 16 {
		delete(settings, "scram_iterations")
	}
	show := func(name string, env []string) string {
		code, out, errs := pg.exec(t, dockerapi.ExecCreate{Cmd: []string{"psql", "-X", "-q", "-A", "-t", "-U", "postgres", "-d", "session", "-c", "SHOW " + name},
			User: "postgres", Env: env}, nil)
		if code != 0 {
			return errs
		}
		return out
	}
	for name, value := range settings {
		before := show(name, pgSession(pg.inst))
		pg.as(t, "session_app", "postgres", "ALTER DATABASE session SET "+name+" = "+value)
		if theirs, ours := show(name, nil), show(name, pgSession(pg.inst)); theirs == before || ours != before {
			t.Errorf("with the owner's %s a session has %q and a pinned one %q, want the pinned one unchanged at %q", name, theirs, ours, before)
		}
		pg.as(t, "session_app", "postgres", "ALTER DATABASE session RESET "+name)
	}

	for name, value := range settings {
		pg.as(t, "session_app", "postgres", "ALTER DATABASE session SET "+name+" = "+value)
	}
	// These write every statement into the server's log.
	pg.as(t, "session_app", "postgres", "ALTER DATABASE session SET debug_print_parse = on; ALTER DATABASE session SET debug_print_plan = on")
	unpinned, err := DumpCmd(t.Context(), pg.api, pg.inst, "session")
	if err != nil {
		t.Fatal(err)
	}
	unpinned.Env = nil
	if code, _, _ := pg.exec(t, unpinned, nil); code == 0 {
		t.Error("a dump that is not pinned succeeds, so this step proves nothing")
	}
	if got := pg.dump(t, "session"); len(got) == 0 {
		t.Error("the dump is empty")
	}
	logged := len(pg.serverLog(t))
	pg.user(t, "session_new", "session", AccessReadOnly)
	if text := pg.serverLog(t)[logged:]; strings.Contains(text, livePassword) {
		t.Errorf("the log holds the password of a new user:\n%s", text)
	}
	if code, _, errs := pg.exec(t, dockerapi.ExecCreate{Cmd: []string{"psql", "-X", "-h", "127.0.0.1", "-U", "session_new", "-d", "postgres", "-c", "SELECT 1"},
		Env: []string{"PGPASSWORD=" + livePassword}, User: "postgres"}, nil); code != 0 {
		t.Errorf("the new user cannot sign in: %s", errs)
	}
	pg.super(t, "session", "DROP MATERIALIZED VIEW public.v; DELETE FROM public.a")
	c, _, _ := pg.choose(t, dump, "session", "session", false)
	loader := liveLoader()
	pg.prepare(t, c, "session", loader, false, true)
	if l := pg.load(t, c, dump, "session", loader, false, true); l.code != 0 || l.errs+l.viewErrs != "" {
		t.Errorf("the load exited %d: %s%s", l.code, l.errs, l.viewErrs)
	}
	if err := RemoveLoader(t.Context(), pg.api, pg.inst, loader); err != nil {
		t.Error(err)
	}
	pg.super(t, "postgres", "DROP OWNED BY session_new")
	pg.super(t, "session", "DROP OWNED BY session_new")
	pg.super(t, "postgres", "ALTER DATABASE session RESET ALL")
	wantSameText(t, "in place", pg.text(t, "session"), want)
}

// ordinary asks which users are ordinary: those with a right beyond the
// databases, or with a role of the server that nobody has called harmless,
// are not.
func (pg livePG) ordinary(t *testing.T) {
	harmless := []string{"pg_monitor", "pg_read_all_settings", "pg_read_all_stats", "pg_stat_scan_tables", "pg_signal_backend",
		"pg_signal_autovacuum_worker", "pg_checkpoint", "pg_use_reserved_connections", "pg_maintain"}
	pg.database(t, "ordinary", "ordinary_app")
	pg.super(t, "postgres", `CREATE ROLE is_plain; CREATE ROLE is_maker CREATEDB; CREATE ROLE is_super SUPERUSER; CREATE ROLE is_admin CREATEROLE;
CREATE ROLE is_replica REPLICATION; CREATE ROLE is_bypass BYPASSRLS; CREATE ROLE is_group; GRANT pg_read_all_data TO is_group; CREATE ROLE is_indirect; GRANT is_group TO is_indirect`)
	want := map[string]bool{"ordinary_app": true, "is_plain": true, "is_maker": true, "is_super": false, "is_admin": false, "is_replica": false,
		"is_bypass": false, "is_group": false, "is_indirect": false}
	// Nobody can be given the role of whoever owns the database.
	for _, role := range strings.Fields(pg.super(t, "postgres", "SELECT rolname FROM pg_roles WHERE rolname ~ '^pg_' AND rolname <> 'pg_database_owner'")) {
		pg.super(t, "postgres", "CREATE ROLE is_"+role+"; GRANT "+role+" TO is_"+role)
		want["is_"+role] = slices.Contains(harmless, role)
	}
	// A user that a restore made is nobody to the facts. Whoever runs
	// statements as the superuser can give its name to others.
	loader := liveLoader()
	pg.prepare(t, LoadChoice{Users: []string{"ordinary_app"}}, "ordinary", loader, false, true)
	for _, theirs := range []struct {
		name, attributes string
		plain            bool
	}{
		{loaderPrefix + "helper", "SUPERUSER", false},
		{liveLoader(), "SUPERUSER LOGIN PASSWORD 'pw'", false},
		{liveLoader(), "SUPERUSER VALID UNTIL 'epoch'", false},
		{liveLoader(), "VALID UNTIL 'epoch' IN ROLE pg_execute_server_program", false},
		{liveLoader() + helperSuffix, "VALID UNTIL 'epoch' CREATEROLE", false},
		{liveLoader(), "LOGIN", true},
		{liveLoader(), "LOGIN VALID UNTIL 'infinity'", true},
		{loaderPrefix + "me", "LOGIN VALID UNTIL 'epoch'", true},
	} {
		pg.super(t, "postgres", `CREATE ROLE "`+theirs.name+`" `+theirs.attributes)
		want[theirs.name] = theirs.plain
	}
	f, err := ReadLoadFacts(t.Context(), pg.api, pg.inst, "ordinary", "ordinary")
	if err != nil {
		t.Fatal(err)
	}
	pg.remove(t, LoadChoice{}, loader)
	got := map[string]bool{}
	for _, u := range f.Users {
		if u.Name == loader || u.Name == loader+helperSuffix {
			t.Errorf("the facts name %s, which a restore made", u.Name)
		}
		if _, ok := want[u.Name]; ok {
			got[u.Name] = u.Plain
		} else if serverRole(u.Name) && u.Plain {
			t.Errorf("%s is ordinary", u.Name)
		}
	}
	for _, role := range []string{"pg_monitor", "pg_read_all_data", "pg_execute_server_program"} {
		if _, ok := got["is_"+role]; !ok {
			t.Errorf("no user with the role %s was looked at", role)
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("the ordinary users are %v, want %v", got, want)
	}
	for name := range want {
		if name != "ordinary_app" {
			pg.super(t, "postgres", `DROP ROLE "`+name+`"`)
		}
	}
}

// serverLog is what the server wrote to its log so far.
func (pg livePG) serverLog(t *testing.T) string {
	t.Helper()
	marker := fmt.Sprintf("the log is read up to here %d", time.Now().UnixNano())
	pg.as(t, "postgres", "postgres", "DO $$ BEGIN RAISE WARNING '"+marker+"'; END $$")
	var text strings.Builder
	eventually(t, "the log holds the last warning", func() bool {
		text.Reset()
		logs, err := pg.api.Logs(t.Context(), pg.inst.Container, dockerapi.LogsOptions{Stdout: true, Stderr: true})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = logs.Close() }()
		for {
			frame, err := logs.Next()
			if errors.Is(err, io.EOF) {
				return strings.Contains(text.String(), marker)
			}
			if err != nil {
				t.Fatal(err)
			}
			text.Write(frame.Data)
		}
	})
	return text.String()
}

// log loads a dump in which the statement with a user mapping's password and
// a row fail, whose check names it in its own error, and looks for both in the
// server's log, which more people can read than the database.
func (pg livePG) log(t *testing.T) {
	pg.database(t, "log", "log_app")
	pg.super(t, "log", "CREATE EXTENSION postgres_fdw SCHEMA public; GRANT USAGE ON FOREIGN DATA WRAPPER postgres_fdw TO log_app")
	pg.as(t, "log_app", "log", `CREATE SERVER far FOREIGN DATA WRAPPER postgres_fdw;
CREATE USER MAPPING FOR log_app SERVER far OPTIONS (password 'secret of the mapping');
CREATE TABLE zz_allowed (v text); INSERT INTO zz_allowed VALUES ('secret of the row');
CREATE FUNCTION allowed(text) RETURNS boolean LANGUAGE plpgsql AS $$
BEGIN IF NOT EXISTS (SELECT FROM public.zz_allowed WHERE v = $1) THEN RAISE EXCEPTION '% is not known', $1; END IF; RETURN true; END $$;
CREATE TABLE aa_rows (v text CHECK (allowed(v))); INSERT INTO aa_rows VALUES ('secret of the row')`)
	dump := pg.dump(t, "log")
	// Without the extension, which it leaves to the superuser, neither the
	// server nor the mapping can be made.
	c, _, _ := pg.choose(t, dump, "log_new", "log", false)
	for _, tt := range []struct {
		name              string
		superuser, logged bool
	}{{"the loader", false, false}, {"the superuser", true, false}, {"a session with the server's own settings", true, true}} {
		pg.super(t, "postgres", "DROP DATABASE IF EXISTS log_new")
		loader := liveLoader()
		pg.prepare(t, c, "log_new", loader, tt.superuser, false)
		before := len(pg.serverLog(t))
		ec := LoadDumpCmd(pg.inst, "log_new", loader, tt.superuser, false)
		if tt.logged {
			ec.Env = LoadDumpCmd(pg.inst, "log_new", loader, false, false).Env
		}
		if code, _, errs := pg.exec(t, ec, WithIDs(c.IDs, bytes.NewReader(dump))); code != 1 || strings.Count(errs, "secret of the ") < 2 {
			t.Errorf("%s: the load exited %d, want 1 with both failures: %s", tt.name, code, errs)
		}
		wrote := pg.serverLog(t)[before:]
		for _, secret := range []string{"secret of the mapping", "secret of the row is not known"} {
			if strings.Contains(wrote, secret) != tt.logged {
				t.Errorf("%s: the log holds the %s is %t, want %t:\n%s", tt.name, secret, !tt.logged, tt.logged, wrote)
			}
		}
		if !tt.superuser {
			if err := RemoveLoader(t.Context(), pg.api, pg.inst, loader); err != nil {
				t.Error(err)
			}
		}
	}
}
