package backups

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

const dumpSuperPassword = "sup3rSecretPW"

type dumpExec struct {
	container string
	cmd, env  []string
	// in is what a load command or a statement's client read.
	in string
}

// dumpFake is the instance containers of a run: it answers the listing,
// dump and globals commands and records each exec. A dump prints
// "dump of <db>" and then exits with fail[db]; a load command reads its
// input and exits with fail["load"]; a statement that holds failOn exits 1;
// down fails every exec, as an instance that is not running does; with
// cutIsEOF an input that ends in an error reads as its end, which is what a
// command in a container sees of a stream that was cut.
type dumpFake struct {
	mu       sync.Mutex
	execs    []dumpExec
	names    map[string][]string
	fail     map[string]int
	during   func(db string)
	failOn   string
	down     error
	cutIsEOF bool
	// refuses, when set, tells whether the engine takes no connection yet.
	refuses func() bool
	// earlyExit makes a load command end before it read its input, as one
	// that fails on its first statements does; tails prints a statement's
	// stderr, by a text its input holds, though it exits 0.
	earlyExit bool
	tails     map[string]string
	// loadTail is what a load command prints on stderr, when set.
	loadTail string
	// enough makes a load command exit with fail["load"] once it read the
	// first bytes of its input.
	enough bool
	// onLoad runs when a load of a MySQL dump begins.
	onLoad func()
	// ungranted has MySQL answer that no account has a grant on a database.
	ungranted bool
	// pg is what a restore of a PostgreSQL database asks and runs.
	pg *pgFake
}

// loads reports whether cmd is a command that loads a MySQL dump.
func loads(cmd []string) bool {
	return cmd[0] == "mysql" && slices.ContainsFunc(cmd, func(a string) bool { return strings.HasPrefix(a, "--database=") })
}

func (f *dumpFake) ExecAttach(ctx context.Context, container string, ec dockerapi.ExecCreate, stdin io.Reader, stdout io.Writer) (int, []byte, error) {
	if ctx.Err() != nil {
		return 0, nil, fmt.Errorf("dockerapi: POST /containers/%s/exec: %w", container, context.Cause(ctx))
	}
	// An owner's settings of a database may change nothing of these sessions.
	if ec.User == "postgres" && !slices.ContainsFunc(ec.Env, func(e string) bool { return strings.HasPrefix(e, "PGOPTIONS=") && strings.Contains(e, " role=none ") }) {
		return 0, nil, fmt.Errorf("dumpFake: %q is not pinned: %q", ec.Cmd, ec.Env)
	}
	var in []byte
	var inErr error
	f.mu.Lock()
	early, enough, down, failOn := f.earlyExit && loads(ec.Cmd), f.enough && loads(ec.Cmd), f.down, f.failOn
	starts := f.refuses != nil && f.refuses()
	f.mu.Unlock()
	if ec.User == "postgres" && f.pg != nil && down == nil && !starts {
		from, refused := stdin, false
		if ec.Cmd[0] == "psql" {
			raw, _ := io.ReadAll(stdin)
			from, stdin = bytes.NewReader(raw), bytes.NewReader(raw)
			refused = failOn != "" && bytes.Contains(raw, []byte(failOn))
		}
		if !refused {
			if a := f.pg.exec(ctx, ec, from, stdout); a != nil {
				return a.code, a.tail, a.err
			}
		}
	}
	if f.onLoad != nil && loads(ec.Cmd) {
		f.onLoad()
	}
	if early {
		return 0, []byte("mysql: [Warning] noise\nERROR 1064 (42000) at line 3 of " + dumpSuperPassword + ": syntax error near 'row hunter2' at line 1\n"),
			errors.New("dockerapi: exec attach: stdin: write: broken pipe")
	}
	if enough {
		_, _ = io.ReadFull(stdin, make([]byte, 4))
		return f.fail["load"], []byte(f.loadTail), fmt.Errorf("dockerapi: exec attach: stdin: %w", dockerapi.ErrInputLeft)
	}
	if stdin != nil {
		in, inErr = io.ReadAll(stdin)
	}
	f.mu.Lock()
	f.execs = append(f.execs, dumpExec{container: container, cmd: ec.Cmd, env: ec.Env, in: string(in)})
	loadTail := f.loadTail
	if f.cutIsEOF {
		inErr = nil
	}
	f.mu.Unlock()
	switch {
	case down != nil:
		return 0, nil, down
	case starts:
		return 2, []byte("connection to server on socket \"/var/run/postgresql/.s.PGSQL.5432\" failed: No such file or directory\n"), nil
	case inErr != nil:
		return 0, nil, inErr
	case loads(ec.Cmd):
		if loadTail != "" {
			return f.fail["load"], []byte(loadTail), nil
		}
		return f.fail["load"], []byte("ERROR: relation boom " + dumpSuperPassword + "\n"), nil
	case f.tail(string(in)) != "":
		return 0, []byte(f.tail(string(in))), nil
	case failOn != "" && strings.Contains(string(in), failOn):
		return 1, []byte("ERROR: statement boom " + dumpSuperPassword + "\n"), nil
	}
	switch ec.Cmd[0] {
	case "psql", "mysql":
		if strings.Contains(string(in), "mysql.user") {
			return 0, nil, nil
		}
		if strings.Contains(string(in), "mysql.db ") {
			count := "1\n"
			if f.ungranted {
				count = "0\n"
			}
			_, _ = io.WriteString(stdout, count)
			return 0, nil, nil
		}
		if strings.Contains(string(in), "getdatabaseencoding()") {
			_, _ = io.WriteString(stdout, "LATIN1\n")
			return 0, nil, nil
		}
		for _, n := range f.names[container] {
			_, _ = io.WriteString(stdout, strings.ToUpper(hex.EncodeToString([]byte(n)))+"\n")
		}
	case "pg_dump", "mysqldump":
		db := strings.TrimPrefix(ec.Cmd[len(ec.Cmd)-1], "--dbname=")
		if f.during != nil {
			f.during(db)
		}
		if _, err := io.WriteString(stdout, "dump of "+db); err != nil {
			if ctx.Err() != nil {
				err = context.Cause(ctx)
			}
			return 0, nil, fmt.Errorf("dockerapi: POST /exec/start: %w", err)
		}
		if code := f.fail[db]; code != 0 {
			return code, []byte("pg_dump: error: boom " + dumpSuperPassword + "\n"), nil
		}
	case "pg_dumpall":
		_, _ = io.WriteString(stdout, "globals of "+container)
	}
	return 0, nil, nil
}

func (f *dumpFake) tail(in string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for on, text := range f.tails {
		if strings.Contains(in, on) {
			return text
		}
	}
	return ""
}

func (f *dumpFake) ran(program string) []dumpExec {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []dumpExec
	for _, e := range f.execs {
		if e.cmd[0] == program {
			out = append(out, e)
		}
	}
	return out
}

// useDumps records the instances, given as name and engine pairs, and
// points the run's dumps at a dumpFake.
func (r *runRig) useDumps(pairs ...string) *dumpFake {
	r.t.Helper()
	ctx := context.Background()
	for i := 0; i+1 < len(pairs); i += 2 {
		name, engine := pairs[i], pairs[i+1]
		major := map[string]string{databases.EnginePostgres: "17", databases.EngineMySQL: "8.4"}[engine]
		ct, err := coretest.Sealer{}.Seal("databases_instances.super_password_ct."+name, []byte(dumpSuperPassword))
		if err != nil {
			r.t.Fatal(err)
		}
		if err := r.db.Write(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO databases_instances (name, engine, major, super_password_ct, created_at)
				VALUES (?, ?, ?, ?, ?)`, name, engine, major, ct, agentT0.Format(timeFormat))
			return err
		}); err != nil {
			r.t.Fatal(err)
		}
	}
	f := &dumpFake{names: map[string][]string{}, fail: map[string]int{}}
	f.pg = newPGFake(f)
	r.deps.Dumps = f
	return f
}

func snapshotN(n int) string { return fmt.Sprintf("%064x", n) }

// numberSnapshots makes the n-th restic backup answer snapshot n.
func (r *runRig) numberSnapshots() {
	n := 0
	r.pipe.backup = func(_ core.Cmd, stdout io.Writer) error {
		n++
		_, err := io.WriteString(stdout, `{"message_type":"summary","total_files_processed":1,"data_added":512,"snapshot_id":"`+snapshotN(n)+`"}`+"\n")
		return err
	}
}

// dumpTimes are the instances databases_dumps records, with their times.
func (r *runRig) dumpTimes() map[string]time.Time {
	r.t.Helper()
	rows, err := r.db.Read().Query(`SELECT instance, at FROM databases_dumps`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string]time.Time{}
	for rows.Next() {
		var name, at string
		if err := rows.Scan(&name, &at); err != nil {
			r.t.Fatal(err)
		}
		when, err := time.Parse(timeFormat, at)
		if err != nil {
			r.t.Fatal(err)
		}
		out[name] = when
	}
	return out
}

func instancePlan(slug string, instances ...string) PlanInput {
	in := validPlan(slug)
	in.Sources = Sources{Instances: instances}
	return in
}

// allowedByRules fails unless the production exec rules take every restic
// vector; the cancelled context keeps the runner from starting anything.
func allowedByRules(t *testing.T, calls []core.Cmd) {
	t.Helper()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range calls {
		err := platform.NewRunner(platform.ProductionRules()).Pipe(cancelled, c, strings.NewReader(""), io.Discard)
		if err == nil || strings.Contains(err.Error(), "not allowed") || strings.Contains(err.Error(), "allowlist") {
			t.Errorf("restic %q under the production rules: %v", c.Args, err)
		}
	}
}

func TestDumpPipesIntoRestic(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres, "my1", databases.EngineMySQL)
	d.names["darkpanel-db-pg1"] = []string{"shop", "My.App-1"}
	d.names["darkpanel-db-my1"] = []string{"shop"}
	r.apply("create", instancePlan("a", "pg1", "my1"))
	var held [][]string
	d.during = func(string) { held = append(held, r.lockRows()) }
	r.numberSnapshots()

	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	pg1, my1 := r.row("a").series("db", "pg1"), r.row("a").series("db", "my1")
	want := []struct{ source, file, tags, input string }{
		{"pg1/My.App-1", "pg1/My.App-1.pgdump", "darkpanel,plan:a,run,kind:db,instance:pg1,db:My.App-1," + pg1, "dump of My.App-1"},
		{"pg1/shop", "pg1/shop.pgdump", "darkpanel,plan:a,run,kind:db,instance:pg1,db:shop," + pg1, "dump of shop"},
		{"pg1 globals", "pg1/globals.sql", "darkpanel,plan:a,run,kind:db,instance:pg1," + pg1, "globals of darkpanel-db-pg1"},
		{"my1/shop", "my1/shop.sql", "darkpanel,plan:a,run,kind:db,instance:my1,db:shop," + my1, "dump of shop"},
		{"my1 globals", "my1/globals.sql", "darkpanel,plan:a,run,kind:db,instance:my1," + my1, "-- no accounts besides root and MySQL's own\n"},
	}
	if rec.State != RunSucceeded || len(rec.Snapshots) != len(want) || len(r.pipe.inputs) != len(want) || len(r.pipe.ran("backup")) != len(want) {
		t.Fatalf("record %+v with %d restic inputs in %d calls, want %d succeeded snapshots", rec, len(r.pipe.inputs), len(r.pipe.calls), len(want))
	}
	for i, w := range want {
		if got, wantSnap := rec.Snapshots[i], (SnapshotRun{ID: snapshotN(i + 1), Kind: "db", Source: w.source, Files: 1, BytesAdded: 512, State: RunSucceeded}); got != wantSnap {
			t.Errorf("snapshot %d is %+v, want %+v", i, got, wantSnap)
		}
		in, args := r.pipe.inputs[i], r.pipe.ran("backup")[i].Args
		if in.data != w.input || in.err != nil {
			t.Errorf("restic read %q, %v for %s; want %q to its end", in.data, in.err, w.source, w.input)
		}
		if args[0] != "backup" || !slices.Contains(args, "--json") || !slices.Contains(args, "--stdin") ||
			!slices.Equal(values(args, "--stdin-filename"), []string{w.file}) || !slices.Equal(values(args, "--tag"), []string{w.tags}) ||
			!slices.Equal(values(args, "--host"), []string{runHost}) || len(values(args, "--exclude")) != 0 || len(operands(args)) != 0 {
			t.Errorf("restic call for %s is %q, want backup --stdin of %s tagged %s", w.source, args, w.file, w.tags)
		}
	}
	allowedByRules(t, r.pipe.ran("backup"))

	// The instance's key is a lock row of the run while its databases are
	// dumped, and of nothing afterwards.
	wantHeld := [][]string{
		{"compose:darkpanel-db-pg1 backup-run:a"}, {"compose:darkpanel-db-pg1 backup-run:a"}, {"compose:darkpanel-db-my1 backup-run:a"},
	}
	if !slices.EqualFunc(held, wantHeld, slices.Equal[[]string]) {
		t.Errorf("lock rows during the dumps %q, want %q", held, wantHeld)
	}
	if rows := r.lockRows(); len(rows) != 0 {
		t.Errorf("lock rows after the run %q, want none", rows)
	}

	dumps := d.ran("pg_dump")
	if len(dumps) != 2 || dumps[0].container != "darkpanel-db-pg1" || !slices.Contains(dumps[0].env, "PGCLIENTENCODING=LATIN1") ||
		!slices.Equal(dumps[0].cmd, []string{"pg_dump", "-Fc", "-U", "postgres", "--lock-wait-timeout=600000", "--dbname=My.App-1"}) {
		t.Errorf("pg_dump ran as %+v, want it in the encoding that the database named", dumps)
	}
	my := d.ran("mysqldump")
	if len(my) != 1 || my[0].container != "darkpanel-db-my1" || !slices.Equal(my[0].env, []string{"MYSQL_PWD=" + dumpSuperPassword}) ||
		!slices.Equal(my[0].cmd, []string{"mysqldump", "--single-transaction", "--routines", "--triggers", "--events", "--set-gtid-purged=OFF", "--", "shop"}) {
		t.Errorf("mysqldump ran as %+v", my)
	}
	if len(d.ran("pg_dumpall")) != 1 {
		t.Errorf("pg_dumpall ran %d times, want once", len(d.ran("pg_dumpall")))
	}

	times := r.dumpTimes()
	if now := r.clock.Now(); len(times) != 2 || !times["pg1"].Equal(now) || !times["my1"].Equal(now) {
		t.Errorf("recorded dumps %v, want pg1 and my1 at %s", times, now)
	}
}

// What an engine says can quote the data it holds: below admin of the host a
// run's record says only that the engine refused. What restic says is shown.
func TestEngineWordsInARunAreForAdmins(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"logs"}
	d.fail["logs"] = 1
	r.apply("create", instancePlan("a", "pg1"))
	r.apply("create", validPlan("b"))
	r.numberSnapshots()
	dumped := r.mustRun("a")
	r.pipe.backup = func(core.Cmd, io.Writer) error {
		return &platform.StreamExit{Code: 1, Stderr: "Fatal: pack file is damaged"}
	}
	r.mustRun("b")
	if s := dumped.Snapshots[0]; dumped.State != RunPartial || s.State != RunFailed || s.ErrorCode != string(errcode.DatabasesEngineRefused) || !strings.Contains(s.Cause, "pg_dump: error: boom") {
		t.Fatalf("record %+v, want the dump of logs failed with pg_dump's words, under %s", dumped, errcode.DatabasesEngineRefused)
	}
	on := func(s core.Scope) core.Principal {
		return core.Principal{Actor: "user:u2", UserID: "u2", Scope: s, Source: "test", Access: core.Access{Hosts: map[string]core.Scope{runHost: s}}}
	}
	for _, c := range []struct {
		name  string
		p     core.Principal
		shown bool
	}{{"admin", agentAdmin, true}, {"admin of the host", on(core.ScopeAdmin), true}, {"operator", on(core.ScopeOperate), false}, {"viewer", on(core.ScopeRead), false}} {
		t.Run(c.name, func(t *testing.T) {
			raw, err := r.engine.Read(context.Background(), c.p, core.ActionRef{Name: ID + ".run.list", Version: 1}, json.RawMessage(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			var l RunList
			if err := json.Unmarshal(raw, &l); err != nil || len(l.Runs) != 2 {
				t.Fatalf("%d runs (%v), want 2", len(l.Runs), err)
			}
			got, want := l.Runs[0], dumped
			if !c.shown {
				title := errcode.DatabasesEngineRefused.Title()
				want.Cause, want.Snapshots = title, slices.Clone(want.Snapshots)
				want.Snapshots[0].Cause = title
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("run.list shows\n%+v, want\n%+v", got, want)
			}
			if b := l.Runs[1]; !strings.Contains(b.Cause, "pack file is damaged") || !strings.Contains(b.Snapshots[0].Cause, "pack file is damaged") {
				t.Errorf("run.list shows %+v, want what restic said", b)
			}
		})
	}
}

func TestDumpFailureForgets(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"logs", "shop"}
	d.fail["logs"] = 1
	r.apply("create", instancePlan("a", "pg1"))
	r.numberSnapshots()
	// The forgets by id; retention's own forget names none.
	var forgets []core.Cmd
	r.pipe.run = func(cmd core.Cmd) (core.CmdResult, error) {
		if cmd.Args[0] == "forget" && len(operands(cmd.Args)) > 0 {
			forgets = append(forgets, cmd)
		}
		return core.CmdResult{}, nil
	}

	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != RunPartial || len(rec.Snapshots) != 3 {
		t.Fatalf("record %+v, want partial with three snapshots", rec)
	}
	failed := rec.Snapshots[0]
	if failed.Source != "pg1/logs" || failed.State != RunFailed || failed.ID != "" || failed.ErrorCode == "" ||
		!strings.Contains(failed.Cause, "boom") || strings.Contains(failed.Cause, dumpSuperPassword) {
		t.Errorf("the failed dump is recorded as %+v, want pg1/logs failed with pg_dump's message, no id and no password", failed)
	}
	for i, source := range []string{"pg1/shop", "pg1 globals"} {
		if s := rec.Snapshots[i+1]; s.Source != source || s.State != RunSucceeded || s.ID != snapshotN(i+2) {
			t.Errorf("snapshot %d is %+v, want %s succeeded", i+1, s, source)
		}
	}
	// restic never saw the cut stream end as a complete one.
	if in := r.pipe.inputs[0]; in.err == nil {
		t.Errorf("restic read the failed dump (%q) to a clean end", in.data)
	}
	// The snapshot restic wrote from it all the same is forgotten.
	if len(forgets) != 1 || forgets[0].Args[0] != "forget" || !slices.Equal(operands(forgets[0].Args), []string{snapshotN(1)}) ||
		!slices.Equal(values(forgets[0].Args, "--retry-lock"), []string{"30m"}) || forgets[0].Env["RESTIC_PASSWORD"] != repoPassword {
		t.Fatalf("restic forget calls %+v, want one of %s", forgets, snapshotN(1))
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := platform.NewRunner(platform.ProductionRules()).Run(cancelled, forgets[0]); err == nil ||
		strings.Contains(err.Error(), "not allowed") || strings.Contains(err.Error(), "allowlist") {
		t.Errorf("restic %q under the production rules: %v", forgets[0].Args, err)
	}
	if times := r.dumpTimes(); len(times) != 0 {
		t.Errorf("recorded dumps %v, want none: pg1 was not dumped whole", times)
	}
	if rows := r.lockRows(); len(rows) != 0 {
		t.Errorf("lock rows after the run %q, want none", rows)
	}

	// A forget that fails is said in the cause.
	r.numberSnapshots()
	r.pipe.run = func(core.Cmd) (core.CmdResult, error) {
		return core.CmdResult{ExitCode: 1, Stderr: []byte("Fatal: unable to create lock")}, nil
	}
	rec, err = Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if c := rec.Snapshots[0].Cause; !strings.Contains(c, "boom") || !strings.Contains(c, "unable to create lock") {
		t.Errorf("cause %q, want the dump's failure and the forget's", c)
	}
}

func TestDumpError(t *testing.T) {
	for name, tt := range map[string]struct{ stderr, want string }{
		"a table that cannot be read": {`pg_dump: error: Dumping the contents of table "b" failed: PQgetResult() failed.
pg_dump: detail: Error message from server: ERROR:  could not open file "base/16385/16386": No such file or directory
HINT:  See the log.
pg_dump: detail: Command was: COPY public.b (id, t) TO stdout;
`, `pg_dump: detail: Error message from server: ERROR:  could not open file "base/16385/16386": No such file or directory`},
		"a statement of many lines": {`pg_dump: error: query failed: ERROR:  permission denied for table b
pg_dump: detail: Query was: SELECT 'error'
FROM b
`, "pg_dump: error: query failed: ERROR:  permission denied for table b"},
		"a table that stays locked": {`pg_dump: error: query failed: ERROR:  canceling statement due to statement timeout
pg_dump: detail: Query was: LOCK TABLE public.b IN ACCESS SHARE MODE
`, "pg_dump: error: query failed: ERROR:  canceling statement due to statement timeout"},
		"PostgreSQL 13": {`pg_dump: error: Error message from server: ERROR:  invalid page in block 0
pg_dump: error: The command was: COPY public.b (id) TO stdout;
`, "pg_dump: error: Error message from server: ERROR:  invalid page in block 0"},
		"mysqldump":        {"mysqldump: [Warning] noise\nmysqldump: Error 2013: Lost connection\n", "mysqldump: Error 2013: Lost connection"},
		"no error by name": {"noise\nmysqldump: Couldn't execute 'show tables'\n", "mysqldump: Couldn't execute 'show tables'"},
		"nothing":          {"", ""},
	} {
		if got := dumpError([]byte(tt.stderr)); got != tt.want {
			t.Errorf("%s: %q, want %q", name, got, tt.want)
		}
	}
}

// A database that does not say in which encoding to dump it is not dumped,
// and the others are.
func TestDumpWithoutAnEncoding(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	d.failOn = "getdatabaseencoding()"
	r.apply("create", instancePlan("a", "pg1"))
	r.numberSnapshots()
	rec := r.mustRun("a")
	if len(rec.Snapshots) != 2 || rec.State != RunPartial || rec.Snapshots[1].State != RunSucceeded {
		t.Fatalf("record %+v, want partial with the globals stored", rec)
	}
	if s := rec.Snapshots[0]; s.State != RunFailed || s.ErrorCode != string(errcode.DatabasesEngineRefused) || !strings.Contains(s.Cause, "statement boom") || strings.Contains(s.Cause, dumpSuperPassword) {
		t.Errorf("the dump of shop is recorded as %+v, want it failed with what the engine said and without the password", s)
	}
	if len(d.ran("pg_dump")) != 0 || r.pipe.inputs[0].err == nil {
		t.Errorf("pg_dump ran %d times and restic read %+v, want no dump and no clean end", len(d.ran("pg_dump")), r.pipe.inputs[0])
	}
}

func TestDumpResticFailure(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	r.apply("create", instancePlan("a", "pg1"))
	r.pipe.backup = func(core.Cmd, io.Writer) error {
		return &platform.StreamExit{Path: platform.ResticPath(), Code: 1, Stderr: "Fatal: unable to open repository: " + repoSecret}
	}
	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != RunFailed || len(rec.Snapshots) != 2 {
		t.Fatalf("record %+v, want failed with two snapshots", rec)
	}
	for _, s := range rec.Snapshots {
		if s.State != RunFailed || s.ID != "" || !strings.Contains(s.Cause, "unable to open repository") || strings.Contains(s.Cause, repoSecret) {
			t.Errorf("snapshot %+v, want failed with restic's message redacted", s)
		}
	}
	// restic wrote no snapshot, so there is none to forget.
	for _, c := range r.pipe.ran("forget") {
		if len(operands(c.Args)) > 0 {
			t.Errorf("unexpected restic %q", c.Args)
		}
	}
	if times := r.dumpTimes(); len(times) != 0 {
		t.Errorf("recorded dumps %v, want none", times)
	}

	// A restic that ends cleanly without a summary took no snapshot either.
	r.pipe.backup = func(core.Cmd, io.Writer) error { return nil }
	rec, err = Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != RunFailed || rec.Snapshots[0].State != RunFailed || !strings.Contains(rec.Snapshots[0].Cause, "summary") {
		t.Errorf("record %+v, want failed for the missing summary", rec)
	}
}

func TestUnsupportedName(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop", "bad name"}
	r.apply("create", instancePlan("a", "pg1"))
	r.numberSnapshots()

	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != RunPartial || len(rec.Snapshots) != 3 {
		t.Fatalf("record %+v, want partial with three snapshots", rec)
	}
	bad := rec.Snapshots[0]
	if bad.Kind != "db" || bad.Source != "pg1/bad name" || bad.State != RunFailed || bad.ID != "" ||
		bad.ErrorCode != string(errcode.DatabasesNameUnsupported) || !strings.Contains(bad.Cause, "bad name") {
		t.Errorf("the unsupported database is recorded as %+v, want pg1/bad name failed with databases.name_unsupported", bad)
	}
	if rec.Snapshots[1].Source != "pg1/shop" || rec.Snapshots[1].State != RunSucceeded || rec.Snapshots[2].State != RunSucceeded {
		t.Errorf("the other snapshots are %+v, want shop and the globals succeeded", rec.Snapshots[1:])
	}
	if dumps := d.ran("pg_dump"); len(dumps) != 1 || dumps[0].cmd[len(dumps[0].cmd)-1] != "--dbname=shop" {
		t.Errorf("pg_dump ran as %+v, want shop alone", dumps)
	}
	if n := len(r.pipe.ran("backup")); n != 2 {
		t.Errorf("restic backup ran %d times, want twice: shop and the globals", n)
	}
	if times := r.dumpTimes(); len(times) != 0 {
		t.Errorf("recorded dumps %v, want none: one database was not dumped", times)
	}
}

func TestDumpWaitsForLock(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	r.apply("create", instancePlan("a", "pg1"))
	const change = "01JCHANGEAAAAAAAAAAAAAAAAA"
	r.holdLock("compose:darkpanel-db-pg1", change)
	start := r.clock.Now()

	type result struct {
		rec RunRecord
		err error
	}
	done := make(chan result, 1)
	go func() {
		rec, err := Run(context.Background(), r.deps, "a")
		done <- result{rec, err}
	}()
	var res result
wait:
	for {
		select {
		case res = <-done:
			break wait
		default:
		}
		if r.clock.Now().Sub(start) > 11*time.Minute {
			t.Fatal("the run still waits for the instance's key after 11 minutes")
		}
		if r.clock.Pending() > 0 {
			r.clock.Advance(5 * time.Second)
		} else {
			time.Sleep(time.Millisecond)
		}
	}
	if res.err != nil {
		t.Fatal(res.err)
	}
	if waited := r.clock.Now().Sub(start); waited < 10*time.Minute || waited > 10*time.Minute+5*time.Second {
		t.Errorf("gave up after %s, want 10 minutes", waited)
	}
	s := res.rec.Snapshots
	if res.rec.State != RunFailed || len(s) != 1 || s[0].Kind != "db" || s[0].Source != "pg1" || s[0].ErrorCode != string(errcode.BackupsBusy) {
		t.Errorf("record %+v, want pg1 failed busy", res.rec)
	}
	if len(d.execs) != 0 || len(r.pipe.ran("backup")) != 0 {
		t.Errorf("%d execs and %d restic backups while a change held the instance, want none", len(d.execs), len(r.pipe.ran("backup")))
	}
	if got := r.lockRows(); !slices.Equal(got, []string{"compose:darkpanel-db-pg1 " + change}) {
		t.Errorf("lock rows %q, want only the change's", got)
	}
}

// starting makes the container of pg1 one that was started now, whose engine
// takes no connection before it has run for takes.
func starting(clock core.Clock, d *stopDocker, dumps *dumpFake, takes time.Duration) {
	ready := clock.Now().Add(takes)
	dumps.refuses = func() bool { return clock.Now().Before(ready) }
	d.health = func(id string) string {
		switch {
		case id != "darkpanel-db-pg1":
			return ""
		case dumps.refuses():
			return "starting"
		}
		return "healthy"
	}
}

// An engine takes connections some time after its container was started, which
// the run itself does for the instance's volume, or the run before it. The
// dumps wait for its health check, and begin all the same when that says
// nothing for long.
func TestDumpWaitsForAStartingEngine(t *testing.T) {
	both := instancePlan("a", "pg1")
	both.Sources.Volumes = []VolumeSource{{Name: pg1Volume, StopContainers: true}}
	for name, tt := range map[string]struct {
		plan          PlanInput
		takes, waited time.Duration
		down          bool
		state         string
	}{
		"that this run started":       {both, 20 * time.Second, 20 * time.Second, false, RunSucceeded},
		"that the run before started": {instancePlan("a", "pg1"), 20 * time.Second, 20 * time.Second, false, RunSucceeded},
		"that is ready":               {instancePlan("a", "pg1"), 0, 0, false, RunSucceeded},
		"that never is":               {instancePlan("a", "pg1"), time.Hour, 3 * time.Minute, false, RunFailed},
		"that was stopped meanwhile":  {instancePlan("a", "pg1"), time.Hour, 0, true, RunFailed},
	} {
		t.Run(name, func(t *testing.T) {
			rigVolumes[pg1Volume] = true
			defer delete(rigVolumes, pg1Volume)
			r := newRunRig(t)
			d, dumps := r.useStopDocker(), r.useDumps("pg1", databases.EnginePostgres)
			d.has(dockerContainer("darkpanel-db-pg1", "darkpanel-db-pg1", pg1Volume))
			dumps.names["darkpanel-db-pg1"] = []string{"shop"}
			r.apply("create", tt.plan)
			if tt.down {
				d.stop("darkpanel-db-pg1")
			}
			starting(r.clock, d, dumps, tt.takes)
			rec, waited := r.runWaiting("a")
			if rec.State != tt.state || waited < tt.waited || waited > tt.waited+5*time.Second {
				t.Errorf("the run waited %s and is recorded %+v, want %s after %s", waited, rec, tt.state, tt.waited)
			}
			if rows := r.lockRows(); len(rows) != 0 {
				t.Errorf("lock rows after the run %q", rows)
			}
		})
	}
}

// A volume whose containers did not start again keeps its rows for finish;
// the dumps after it must not release them.
func TestDumpKeepsStopRows(t *testing.T) {
	r := newRunRig(t)
	sd := r.useStopDocker()
	sd.failStart["c2"] = true
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	in := stopPlan("a")
	in.Sources.Instances = []string{"pg1"}
	r.apply("create", in)
	r.numberSnapshots()

	rec, err := Run(context.Background(), r.deps, "a")
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Snapshots) != 3 || rec.Snapshots[1].Source != "pg1/shop" || rec.Snapshots[1].State != RunSucceeded {
		t.Fatalf("record %+v, want the volume then pg1's dumps", rec)
	}
	if _, left := r.stopFile("a.stopped"); !left {
		t.Fatal("the stop-state file is gone, so this test checks nothing")
	}
	if got := r.lockRows(); !slices.Contains(got, "compose:shop backup-run:a") {
		t.Errorf("lock rows %q, want the stopped project's row kept for finish", got)
	}
}

// TestRunPastItsTimeoutDuringADump: the timeout cuts the dump that is under
// way and those after it, which the record says of each, and nothing of the
// instance stays held or on record as begun.
func TestRunPastItsTimeoutDuringADump(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"logs", "shop", "web"}
	r.apply("create", instancePlan("a", "pg1"))
	r.exec(`UPDATE backups_plans SET timeout_s = 2`)
	r.numberSnapshots()
	r.pipe.hangs = func(cmd core.Cmd) bool {
		return slices.Contains(values(cmd.Args, "--stdin-filename"), "pg1/shop.pgdump")
	}
	rec := r.mustRun("a")
	if rec.State != RunPartial || rec.ErrorCode != string(errcode.DeadlineExceeded) || rec.Cause != timedOut || len(rec.Snapshots) != 4 {
		t.Fatalf("record %+v, want partial for the timeout with four snapshots", rec)
	}
	if s := rec.Snapshots[0]; s.Source != "pg1/logs" || s.State != RunSucceeded {
		t.Errorf("snapshot %+v, want the dump that was done succeeded", s)
	}
	for i, source := range []string{"pg1/shop", "pg1/web", "pg1 globals"} {
		if s := rec.Snapshots[i+1]; s.Source != source || s.State != RunFailed || s.ErrorCode != string(errcode.DeadlineExceeded) || s.Cause != timedOut {
			t.Errorf("snapshot %+v, want %s failed because %s", s, source, timedOut)
		}
	}
	if rows, begun, times := r.lockRows(), r.begunRows(), r.dumpTimes(); len(rows) != 0 || len(begun) != 0 || len(times) != 0 {
		t.Errorf("lock rows %q, dumps begun %q and dump times %v after the run, want none", rows, begun, times)
	}
}

// TestLongDumpReleasesItsKey: the time for releasing an instance's key
// begins once it is dumped, however long that took.
func TestLongDumpReleasesItsKey(t *testing.T) {
	r := newRunRig(t)
	d := r.useDumps("pg1", databases.EnginePostgres)
	d.names["darkpanel-db-pg1"] = []string{"shop"}
	r.apply("create", instancePlan("a", "pg1"))
	const limit = 100 * time.Millisecond
	shorten(t, &putBackTimeout, limit)
	d.during = func(string) { time.Sleep(2 * limit) }
	if rec := r.mustRun("a"); rec.State != RunSucceeded {
		t.Fatalf("record %+v, want succeeded", rec)
	}
	if rows := r.lockRows(); len(rows) != 0 {
		t.Errorf("lock rows after the run %q, want none", rows)
	}
}
