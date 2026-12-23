package databases

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// The settings of the sessions that Darkpanel opens, those of a loader first
// and then the superuser's, by the first series that knows them all.
const (
	loaders15 = "PGOPTIONS=-c search_path=pg_catalog,pg_temp -c role=none -c default_transaction_read_only=off -c local_preload_libraries=" +
		" -c statement_timeout=0 -c lock_timeout=0 -c idle_in_transaction_session_timeout=0 -c idle_session_timeout=0" +
		" -c client_encoding=UTF8 -c password_encryption=scram-sha-256 -c array_nulls=on -c client_min_messages=notice"
	loaders16  = loaders15 + " -c scram_iterations=4096"
	loaders17  = loaders16 + " -c transaction_timeout=0"
	unlogged   = " -c log_min_messages=fatal -c log_min_error_statement=panic -c log_error_verbosity=terse"
	pinned15   = loaders15 + unlogged
	pinned16   = loaders16 + unlogged
	pinned17   = loaders17 + unlogged
	testLoader = "darkpanel-restore-01KD4Z0000000000000000000A"
)

func TestPgLoadCommands(t *testing.T) {
	const wrapper = `f=$(mktemp) || exit 1; exec 3<"$f"; while IFS= read -r l && [ "$l" != . ]; do ` +
		`printf "%s\n" "$l" || { rm -f "$f"; echo "pg_restore: error: could not write the list of entries to $f" >&2; exit 1; }; ` +
		`done >"$f"; rm -f "$f"; exec "$@"`
	if got := LoaderName("01KD4Z0000000000000000000A"); got != testLoader || !loaderPattern.MatchString(got) {
		t.Errorf("the loader is called %q, want %q", got, testLoader)
	}
	for major, theirs := range map[string]string{"15": loaders15, "16": loaders16, "17": loaders17, "18": loaders17, "19": loaders17} {
		inst := Instance{Name: "pg1", Engine: EnginePostgres, Major: major, Container: "darkpanel-db-pg1"}
		pinned := theirs + unlogged
		load := func(session string, args ...string) dockerapi.ExecCreate {
			return dockerapi.ExecCreate{User: "postgres", AttachStdin: true, Env: []string{session, "PGAPPNAME=" + testLoader},
				Cmd: append([]string{"sh", "-c", wrapper, "sh", "pg_restore", "-L", "/dev/fd/3"}, args...)}
		}
		for name, c := range map[string]struct{ got, want dockerapi.ExecCreate }{
			"the list": {DumpListCmd(inst), dockerapi.ExecCreate{User: "postgres", AttachStdin: true, Env: []string{pinned}, Cmd: []string{"pg_restore", "-l", "-C"}}},
			"the names": {DumpNamesCmd(inst), dockerapi.ExecCreate{User: "postgres", AttachStdin: true, Env: []string{pinned},
				Cmd: []string{"sh", "-c", wrapper, "sh", "pg_restore", "-L", "/dev/fd/3", "-C", "-f", "-"}}},
			"in place":                     {LoadDumpCmd(inst, "shop", testLoader, false, true), load(theirs, "--clean", "--if-exists", "--single-transaction", "-U", testLoader, "-d", "shop")},
			"into a new database":          {LoadDumpCmd(inst, "shop", testLoader, false, false), load(theirs, "-U", testLoader, "-d", "shop")},
			"in place as the superuser":    {LoadDumpCmd(inst, "-rf", testLoader, true, true), load(pinned, "--clean", "--if-exists", "--single-transaction", "-U", "postgres", "-d", "-rf")},
			"new, loaded by the superuser": {LoadDumpCmd(inst, "shop", testLoader, true, false), load(pinned, "-U", "postgres", "-d", "shop")},
		} {
			if !reflect.DeepEqual(c.got, c.want) {
				t.Errorf("%s of series %s is\n%+v\nwant\n%+v", name, major, c.got, c.want)
			}
		}
	}
	in, err := io.ReadAll(WithIDs([]int{12, 7, 300}, strings.NewReader("PGDMP\n.\n5\n")))
	if want := "12\n7\n300\n.\nPGDMP\n.\n5\n"; err != nil || string(in) != want {
		t.Errorf("the input is %q (%v), want the ids, a line with a dot and the dump: %q", in, err, want)
	}
	if in, _ := io.ReadAll(WithIDs(nil, strings.NewReader("x"))); string(in) != ".\nx" {
		t.Errorf("without ids the input is %q", in)
	}
	if got := (Instance{Name: "pg1"}).Volume(); got != "darkpanel-db-pg1-data" {
		t.Errorf("the volume is %q", got)
	}
}

// pg_restore starts with the whole list or not at all: one that found a part
// of it would drop the tables on it, load none of the rest and end well.
func TestLoadWithoutRoomForItsList(t *testing.T) {
	dir := t.TempDir()
	// A file that takes nothing, as one on a full disk, in place of mktemp's.
	fake := "#!/bin/sh\nln -s \"$ROOM\" " + dir + "/ids && echo " + dir + "/ids\n"
	if err := os.WriteFile(filepath.Join(dir, "mktemp"), []byte(fake), 0o700); err != nil { //nolint:gosec // G306: a program has to be executable
		t.Fatal(err)
	}
	run := func(room string) (string, string, error) {
		cmd := exec.CommandContext(t.Context(), "sh", "-c", withIDs, "sh", "sh", "-c", "echo started; head -c 99 <&3; cat")
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "ROOM="+room)
		cmd.Stdin = WithIDs([]int{12, 7, 300}, strings.NewReader("PGDMP"))
		var out, errs strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errs
		err := cmd.Run()
		if _, left := os.Lstat(filepath.Join(dir, "ids")); left == nil {
			t.Error("the file with the ids stays")
			_ = os.Remove(filepath.Join(dir, "ids"))
		}
		return out.String(), errs.String(), err
	}
	list := filepath.Join(dir, "list")
	if err := os.WriteFile(list, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errs, err := run(list); err != nil || out != "started\n12\n7\n300\nPGDMP" {
		t.Errorf("with room the program reads %q (%v): %s", out, err, errs)
	}
	out, errs, err := run("/dev/full")
	if exit := new(exec.ExitError); !errors.As(err, &exit) || exit.ExitCode() != 1 || out != "" || !strings.Contains(errs, "pg_restore: error: could not write the list of entries") {
		t.Errorf("without room the program printed %q and ended with %v: %s\nwant it not started, exit status 1 and the reason", out, err, errs)
	}
}

// askedPG answers each statement by a text that it holds, and keeps the
// database, the names and the text of every one. ends, when set, is called
// during a statement that holds endsOn, whose caller then waits no longer.
type askedPG struct {
	answers map[string]string
	fails   string
	endsOn  string
	ends    func()
	asked   []askedStatement
}

type askedStatement struct {
	db, text string
	vars     []string
}

func (a *askedPG) ExecAttach(ctx context.Context, _ string, ec dockerapi.ExecCreate, stdin io.Reader, stdout io.Writer) (int, []byte, error) {
	if ctx.Err() != nil {
		return 0, nil, ctx.Err()
	}
	text, _ := io.ReadAll(stdin)
	s := askedStatement{text: string(text)}
	for i, arg := range ec.Cmd[:len(ec.Cmd)-1] {
		switch arg {
		case "-d":
			s.db = ec.Cmd[i+1]
		case "-v":
			s.vars = append(s.vars, ec.Cmd[i+1])
		}
	}
	s.vars = slices.DeleteFunc(s.vars, func(v string) bool { return v == "ON_ERROR_STOP=1" })
	a.asked = append(a.asked, s)
	if a.ends != nil && strings.Contains(s.text, a.endsOn) {
		a.ends()
		return 0, nil, ctx.Err()
	}
	if a.fails != "" && strings.Contains(s.db+" "+s.text, a.fails) {
		return 3, []byte("ERROR:  no"), nil
	}
	for on, answer := range a.answers {
		if strings.Contains(s.text, on) {
			_, _ = io.WriteString(stdout, answer+"\n")
		}
	}
	return 0, nil, nil
}

func (a *askedPG) databases() []string {
	var out []string
	for _, s := range a.asked {
		out = append(out, s.db)
	}
	return out
}

func TestReadLoadFacts(t *testing.T) {
	const doc = `{"owner":"app","bytes":7340032,"open":2,"full":true,"sessions":100,"locksEach":64,"owners":["app","postgres"],` +
		`"users":[{"name":"app","plain":true,"opens":false},{"name":"postgres","plain":false,"opens":true}],"noInherit":["app"],"schemas":[{"name":"public","owner":"pg_database_owner"}],` +
		`"partitions":{"public ev":["public ev_1"]},"attached":{"public ev_1_i":"public ev_i"},"relations":{"public v":{"oid":4294967295,"kind":"v","owner":"app","columns":["id integer"],"fixed":null},` +
		`"public t":{"oid":16386,"kind":"r","owner":"postgres","columns":["id","n"],"fixed":["id"]}},` +
		`"left":["` + testLoader + `"],"extensions":null,"offered":[{"name":"hstore","plain":true}]}`
	want := LoadFacts{Owner: "app", Bytes: 7340032, Open: 2, Full: true, Sessions: 100, LocksEach: 64, Owners: []string{"app", "postgres"},
		Users: []LoadUser{{"app", true, false}, {"postgres", false, true}}, NoInherit: []string{"app"}, Schemas: []LoadSchema{{"public", "pg_database_owner"}},
		Partitions: map[string][]string{"public ev": {"public ev_1"}}, Attached: map[string]string{"public ev_1_i": "public ev_i"}, Left: []string{testLoader}, Offered: []LoadName{{"hstore", true}},
		Relations: map[string]LoadRelation{"public v": {OID: 4294967295, Kind: "v", Owner: "app", Columns: []string{"id integer"}},
			"public t": {OID: 16386, Kind: "r", Owner: "postgres", Columns: []string{"id", "n"}, Fixed: []string{"id"}}}}
	for exists, in := range map[string]string{"1": "shop_copy", "0": "template1"} {
		pg := &askedPG{answers: map[string]string{"SELECT count(*) FROM pg_database": exists, "json_build_object": doc}}
		got, err := ReadLoadFacts(t.Context(), pg, dumpPG, "shop_copy", "shop")
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("the facts are %+v (%v), want %+v", got, err, want)
		}
		if dbs := pg.databases(); !slices.Equal(dbs, []string{"postgres", in}) || !slices.Equal(pg.asked[1].vars, []string{"db=shop_copy", "of=shop"}) {
			t.Errorf("with %s database of the name they are asked in %q with %q, want in %s", exists, dbs, pg.asked[1].vars, in)
		}
	}
	const unread = "did not answer about its users and databases: the answer is "
	for answer, want := range map[string]string{
		"": unread + "not the JSON document", "NOTICE": unread + "not the JSON document", doc[:200]: unread + "not the JSON document",
		`{"owner":"` + strings.Repeat("a", maxLoadFacts) + `"}`: unread + "longer than",
	} {
		pg := &askedPG{answers: map[string]string{"SELECT count(*) FROM pg_database": "1", "json_build_object": answer}}
		if _, err := ReadLoadFacts(t.Context(), pg, dumpPG, "shop", "shop"); errcode.From(err).Code != errcode.Unavailable || !strings.Contains(err.Error(), want) {
			t.Errorf("an answer of %d bytes gives %v, want %s and %q", len(answer), err, errcode.Unavailable, want)
		}
	}
	long := `{"owner":"` + strings.Repeat("a", maxLoadFacts-13) + `"}` // and the line feed
	pg := &askedPG{answers: map[string]string{"SELECT count(*) FROM pg_database": "1", "json_build_object": long}}
	if f, err := ReadLoadFacts(t.Context(), pg, dumpPG, "shop", "shop"); err != nil || len(f.Owner) != maxLoadFacts-13 {
		t.Errorf("an answer of the longest length is refused: %v", err)
	}
	for _, fails := range []string{"SELECT count(*)", "json_build_object"} {
		if _, err := ReadLoadFacts(t.Context(), &askedPG{fails: fails}, dumpPG, "shop", "shop"); errcode.From(err).Code != errcode.DatabasesEngineRefused {
			t.Errorf("a statement that fails answers %v, want %s", err, errcode.DatabasesEngineRefused)
		}
	}
}

func TestWatchAndEndLoad(t *testing.T) {
	pg := &askedPG{answers: map[string]string{"pg_blocking_pids": `{"xid" : "4294968042", "blockers" : [{"pid": 4711, "user": "app"}]}`}}
	xid, blockers, err := WatchLoad(t.Context(), pg, dumpPG, testLoader)
	if err != nil || xid != "4294968042" || !slices.Equal(blockers, []Blocker{{PID: 4711, User: "app"}}) {
		t.Errorf("the load has the transaction %q and waits for %+v (%v)", xid, blockers, err)
	}
	pg.answers = map[string]string{"pg_blocking_pids": `{"xid" : null, "blockers" : []}`}
	if xid, blockers, err := WatchLoad(t.Context(), pg, dumpPG, testLoader); err != nil || xid != "" || len(blockers) != 0 {
		t.Errorf("before its first change the load has %q and waits for %+v (%v)", xid, blockers, err)
	}
	pg.answers = nil
	if _, _, err := WatchLoad(t.Context(), pg, dumpPG, testLoader); errcode.From(err).Code != errcode.Unavailable {
		t.Errorf("no answer gives %v, want %s", err, errcode.Unavailable)
	}

	for answer, known := range map[string]bool{"committed": true, "aborted": true, "unknown": true, "in progress": false, "": false} {
		pg := &askedPG{answers: map[string]string{"pg_xact_status": answer}}
		state, err := EndLoad(t.Context(), pg, dumpPG, testLoader, "745")
		if known && (state != answer || err != nil) || !known && (state != "" || errcode.From(err).Code != errcode.Unavailable) {
			t.Errorf("the answer %q gives %q, %v", answer, state, err)
		}
		if want := []string{"loader=" + testLoader, "xid=745"}; !slices.Equal(pg.asked[0].vars, want) {
			t.Errorf("the load is ended by %q, want %q", pg.asked[0].vars, want)
		}
	}
}

func TestMakeAndRemoveLoader(t *testing.T) {
	pg := &askedPG{}
	if err := MakePublic(t.Context(), pg, dumpPG, "shop", testLoader); err != nil || !slices.Equal(pg.databases(), []string{"shop"}) {
		t.Errorf("public is made in %q (%v), want in shop", pg.databases(), err)
	}
	if err := MakeLoader(t.Context(), pg, dumpPG, "shop", testLoader, []string{"app", `o"dd <user>`}); err != nil {
		t.Fatal(err)
	}
	wantVars := []string{"db=shop", "helper=" + testLoader + "-owners", "loader=" + testLoader, `users=["app","o\"dd \u003cuser\u003e"]`}
	if s := pg.asked[1]; s.db != "shop" || !slices.Equal(s.vars, wantVars) || !strings.HasPrefix(s.text, pgAsLoader+"BEGIN;") || !strings.HasSuffix(s.text, "COMMIT;\n") {
		t.Errorf("the loader is made in %s with %q, want in one transaction in shop with %q", s.db, s.vars, wantVars)
	}
	// The loader may not set these for itself.
	wantInOrder(t, pg.asked[1].text, `CREATE ROLE`, `ALTER ROLE :"loader" SET log_min_messages = 'fatal';`, `ALTER ROLE :"loader" SET log_min_error_statement = 'panic';`,
		`ALTER ROLE :"loader" SET log_error_verbosity = 'terse';`, "COMMIT;")

	const held = `["shop","a b'c\\d options=-crole=x"]`
	removes := []string{"postgres", "shop", `dbname='a b\'c\\d options=-crole=x'`, "postgres"}
	remove := &askedPG{answers: map[string]string{"CREATE TEMP TABLE held": held}}
	if err := RemoveLoader(t.Context(), remove, dumpPG, testLoader); err != nil {
		t.Fatal(err)
	}
	// A name that psql would read as options of the connection is quoted.
	if !slices.Equal(remove.databases(), removes) {
		t.Errorf("the loader is removed in %q, want %q", remove.databases(), removes)
	}
	// None of these waits for long behind somebody's open transaction, and
	// EndLoad finds each by its name.
	const limits = "SET application_name = :'loader';\nSET lock_timeout = '10s';\nSET statement_timeout = '15s';\n"
	for _, s := range slices.Concat(pg.asked, remove.asked) {
		if !strings.HasPrefix(s.text, limits) || !slices.Contains(s.vars, "loader="+testLoader) {
			t.Errorf("a script about the loader begins without its name and limits, with %q:\n%s", s.vars, s.text)
		}
	}

	// A database that cannot be cleared does not keep the others, nor the one
	// that was opened open.
	pg = &askedPG{answers: remove.answers, fails: "shop SET application_name"}
	if err := RemoveLoader(t.Context(), pg, dumpPG, testLoader); errcode.From(err).Code != errcode.DatabasesEngineRefused || !slices.Equal(pg.databases(), removes) {
		t.Errorf("a removal that fails in one database answers %v after statements in %q, want the refusal after all 4", err, pg.databases())
	}
	for _, fails := range []string{"CREATE TEMP TABLE held", "DROP ROLE"} {
		pg = &askedPG{answers: remove.answers, fails: fails}
		if err := RemoveLoader(t.Context(), pg, dumpPG, testLoader); errcode.From(err).Code != errcode.DatabasesEngineRefused {
			t.Errorf("when %s fails the removal answers %v", fails, err)
		}
	}
	// What the first statement opened is closed again however the removal
	// ends, also when its time is over.
	closes := func(name string, pg *askedPG, err error) {
		t.Helper()
		if last := pg.asked[len(pg.asked)-1]; err == nil || last.db != "postgres" || !strings.Contains(last.text, "ALLOW_CONNECTIONS false") {
			t.Errorf("%s: the removal answers %v and ends with a statement in %s, want an error and the databases closed again:\n%s", name, err, last.db, last.text)
		}
	}
	pg = &askedPG{answers: map[string]string{"CREATE TEMP TABLE held": "not json"}}
	err := RemoveLoader(t.Context(), pg, dumpPG, testLoader)
	if closes("an unreadable answer", pg, err); errcode.From(err).Code != errcode.Unavailable || len(pg.asked) != 2 {
		t.Errorf("an unreadable answer gives %v after %d statements", err, len(pg.asked))
	}
	for _, during := range []string{"CREATE TEMP TABLE held", "REASSIGN OWNED"} {
		ctx, cancel := context.WithCancel(t.Context())
		pg = &askedPG{answers: remove.answers, endsOn: during, ends: cancel}
		err := RemoveLoader(ctx, pg, dumpPG, testLoader)
		if closes("a caller who gave up", pg, err); !errors.Is(err, context.Canceled) {
			t.Errorf("a removal whose caller gave up answers %v", err)
		}
	}

	for _, name := range []string{"", "app", "postgres", "darkpanel-restore", testLoader + "-owners", strings.ToLower(testLoader), "x" + testLoader, testLoader + "\n"} {
		pg := &askedPG{}
		if err := RemoveLoader(t.Context(), pg, dumpPG, name); err == nil || len(pg.asked) != 0 {
			t.Errorf("the removal of %q answers %v after %d statements, want a refusal before any", name, err, len(pg.asked))
		}
	}
}

// The rows of a record go into a script as they are, so nothing that could end
// them there is taken for one.
func TestTableRights(t *testing.T) {
	const row = "rorders\t16390\t16384\t16385\t\\N\t\\N\tSELECT\t\\N\n"
	const rights = "745.5\nu\t\\N\t\\N\t0\t\\N\t\\N\t\\N\t\\N\n" + row
	c := LoadChoice{Known: []string{"app", "Jörg's"}, Again: []int64{16390, 4294967295}}
	for _, tt := range []struct{ earlier, of, rows string }{{"", "", ""}, {rights, "745.5", strings.TrimPrefix(rights, "745.5\n")}} {
		pg := &askedPG{answers: map[string]string{"pg_control_system": strings.TrimSuffix(rights, "\n")}}
		got, err := TableRights(t.Context(), pg, dumpPG, "shop", tt.earlier, c)
		if err != nil || got != rights {
			t.Fatalf("the record is %q (%v), want %q", got, err, rights)
		}
		wantInOrder(t, pg.asked[0].text, "BEGIN;", "COPY recorded FROM stdin;\n"+tt.rows+"\\.\n", `\set of '`+tt.of+"'",
			`\set known '617070,4ac3b672672773'`, `\set again '{16390,4294967295}'`, "COMMIT;")
	}
	pg := &askedPG{}
	if err := RepeatRights(t.Context(), pg, dumpPG, "shop", testLoader, rights, []string{"AFTER 1"}); err != nil || !strings.HasPrefix(pg.asked[0].text, "SET application_name = :'loader';\nSET lock_timeout = '10s';\nBEGIN;") ||
		!slices.Equal(pg.asked[0].vars, []string{"loader=" + testLoader}) || !strings.Contains(pg.asked[0].text, "FROM stdin;\nu\t") || !strings.Contains(pg.asked[0].text, row+"\\.\n") || strings.Contains(pg.asked[0].text, "AFTER 1") {
		t.Errorf("the rights are repeated with %q (%v)", pg.asked, err)
	}
	if err := RepeatRights(t.Context(), pg, dumpPG, "shop", testLoader, "", nil); err != nil || len(pg.asked) != 1 {
		t.Errorf("nothing to repeat answers %v after %d statements", err, len(pg.asked))
	}

	pg = &askedPG{answers: map[string]string{"pg_control_system": strings.TrimSuffix(rights, "\n")}}
	if got, err := NewTableRights(t.Context(), pg, dumpPG, "shop"); err != nil || got != "745.5\nm"+strings.Repeat("\t\\N", 7)+"\n" {
		t.Errorf("a database that a restore made has the record %q (%v)", got, err)
	} else if err := RepeatRights(t.Context(), pg, dumpPG, "shop", testLoader, got+row, []string{"AFTER 1", "AFTER 2"}); err != nil ||
		!strings.HasSuffix(pg.asked[len(pg.asked)-1].text, "COMMIT;\nBEGIN;\nAFTER 1;\nAFTER 2;\nCOMMIT;\n") {
		t.Errorf("the rights of such a database are repeated with %q (%v)", pg.asked[len(pg.asked)-1].text, err)
	}

	for name, bad := range map[string]string{
		"no database": "\n" + row, "another line": "745.5\nERROR\n", "the end of the rows": "745.5\n" + row + "\\.\nDROP ROLE app;\n", "a cut row": "745.5\n" + row[:20],
		"what psql sets": "7'\n" + row, "a longer one than is read": "745.5\n" + strings.Repeat(row, maxTableRights/len(row)+1),
	} {
		pg := &askedPG{answers: map[string]string{"pg_control_system": strings.TrimSuffix(bad, "\n")}}
		if name == "a cut row" {
			pg.answers["pg_control_system"] = "745.5"
		} else if got, err := TableRights(t.Context(), pg, dumpPG, "shop", "", c); err == nil {
			t.Errorf("%s: the record is %.80q, want an error", name, got)
		}
		pg.asked = nil
		if name != "a longer one than is read" {
			if err := RepeatRights(t.Context(), pg, dumpPG, "shop", testLoader, bad, nil); err == nil || len(pg.asked) != 0 {
				t.Errorf("%s: it is repeated with %q", name, pg.asked)
			}
			if _, err := TableRights(t.Context(), pg, dumpPG, "shop", bad, c); err == nil || len(pg.asked) != 0 {
				t.Errorf("%s: it is taken for an earlier record in %q", name, pg.asked)
			}
		}
	}
}

func TestDropEmptyDatabase(t *testing.T) {
	for count, drops := range map[string]bool{"0": true, "1": false, "": false} {
		pg := &askedPG{answers: map[string]string{"SELECT count(*) FROM (": count}}
		dropped, err := DropEmptyDatabase(t.Context(), pg, dumpPG, "shop")
		want := []string{"shop"}
		if drops {
			want = append(want, "postgres")
		}
		if err != nil || dropped != drops || !slices.Equal(pg.databases(), want) {
			t.Errorf("with %q objects: dropped %t (%v) by statements in %q, want %t and %q", count, dropped, err, pg.databases(), drops, want)
		}
		if drops && (strings.Contains(pg.asked[1].text, "FORCE") || !strings.Contains(pg.asked[1].text, `DROP DATABASE :"db"`)) {
			t.Errorf("the database is dropped with %q", pg.asked[1].text)
		}
	}
	pg := &askedPG{answers: map[string]string{"SELECT count(*) FROM (": "0"}, fails: "DROP DATABASE"}
	if dropped, err := DropEmptyDatabase(t.Context(), pg, dumpPG, "shop"); dropped || err == nil {
		t.Errorf("a drop that fails answers %t, %v", dropped, err)
	}

}
