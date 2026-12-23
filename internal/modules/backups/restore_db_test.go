package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/coretest"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/core/lifecycle"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// dbRig is an in-place rig whose host has the instances pg1 (PostgreSQL)
// and my1 (MySQL) behind a dumpFake, each with the databases shop and
// other. Creating a database is recorded among the fake's execs as
// "create-database <name>".
type dbRig struct {
	*inplaceRig
	inst      *dumpFake
	createErr error
}

func newDBRig(t *testing.T) *dbRig {
	t.Helper()
	r := &dbRig{inplaceRig: newInplaceRig(t)}
	r.inst = r.useDumps("pg1", databases.EnginePostgres, "my1", databases.EngineMySQL)
	for _, c := range []string{"darkpanel-db-pg1", "darkpanel-db-my1"} {
		r.inst.names[c] = []string{"other", "shop"}
	}
	oldExecer, oldCreate := instanceExecer, createDatabase
	instanceExecer = func(*dockerapi.Client) databases.Execer { return r.inst }
	createDatabase = func(_ context.Context, _ core.Env, inst databases.Instance, name string) error {
		r.inst.mu.Lock()
		defer r.inst.mu.Unlock()
		r.inst.execs = append(r.inst.execs, dumpExec{container: inst.Container, cmd: []string{"create-database", name}})
		return r.createErr
	}
	t.Cleanup(func() { instanceExecer, createDatabase = oldExecer, oldCreate })
	return r
}

// dumpSnapshot makes the rig's snapshot the dump of file in instance, which
// a run record names as succeeded when named; db is "" for the globals.
func (r *dbRig) dumpSnapshot(instance, db, file string, named bool) {
	r.t.Helper()
	tags := []string{"darkpanel", "plan:nightly", "run", "kind:db", "instance:" + instance}
	if db != "" {
		tags = append(tags, "db:"+db)
	}
	r.fake.snap = resticSnap(0, agentT0.Add(-time.Hour), tags...)
	r.fake.snap["paths"] = []string{file}
	if named {
		r.addRuns("nightly", agentT0.Add(-2*time.Hour), 1, snapID(0))
	}
}

// programs are the programs the instance's execs ran, in order, without
// the statements that list databases or accounts.
func (r *dbRig) programs() []string {
	r.inst.mu.Lock()
	defer r.inst.mu.Unlock()
	var out []string
	for _, e := range r.inst.execs {
		if (e.cmd[0] == "psql" || e.cmd[0] == "mysql") && (strings.Contains(e.in, "SELECT") || strings.Contains(e.in, "SHOW")) {
			continue
		}
		out = append(out, e.cmd[0])
	}
	return out
}

func (r *dbRig) ran(program string) []dumpExec { return r.inst.ran(program) }

// leftRights are the restores with rights on record, each with them.
func (r *dbRig) leftRights() []string {
	r.t.Helper()
	rows, err := r.db.Read().Query(`SELECT id || ' ' || rights FROM backups_restores WHERE rights != '' ORDER BY id`)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			r.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// failed applies backups.restore.inplace and returns the change that
// failed and its error.
func (r *dbRig) failed(in RestoreInplaceInput) (core.ChangeView, error) {
	r.t.Helper()
	cv, err := r.act("inplace", in)
	if err == nil || cv.State == core.StateCompleted {
		r.t.Fatalf("backups.restore.inplace %+v: %s, want a failure", in, cv.State)
	}
	return cv, err
}

type engineCase struct{ instance, container, ext, dump, load string }

var engineCases = []engineCase{
	{"pg1", "darkpanel-db-pg1", "pgdump", "pg_dump", "pg_restore"},
	{"my1", "darkpanel-db-my1", "sql", "mysqldump", "mysql"},
}

func TestRestoreDatabaseInPlace(t *testing.T) {
	id := snapID(0)
	ctx := context.Background()

	for _, c := range engineCases {
		t.Run(c.instance, func(t *testing.T) {
			r := newDBRig(t)
			file := "/" + c.instance + "/shop." + c.ext
			r.dumpSnapshot(c.instance, "shop", file, true)
			in := RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "database"}
			pv, err := r.planRestore("inplace", in)
			if err != nil {
				t.Fatal(err)
			}
			if pv.Confirmation != "nightly" {
				t.Errorf("the plan asks for the phrase %q, want the plan slug nightly", pv.Confirmation)
			}
			if !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool {
				return strings.Contains(l.Text, "does not hold") && strings.Contains(l.Text, "stay")
			}) {
				t.Errorf("the plan %+v does not say that objects absent from the dump stay", pv.Diff)
			}
			if got := append(r.changing(), r.programs()...); len(got) != 0 || len(r.fake.ran("dump")) != 0 {
				t.Fatalf("planning ran %q", got)
			}

			cv, out := r.restored(in)
			keys, err := lifecycle.ChangeLockKeys(ctx, r.db, cv.ID)
			if err != nil || !slices.Contains(keys, "compose:"+c.container) {
				t.Errorf("the change holds %q (%v), want compose:%s among them", keys, err, c.container)
			}
			backups, dumps := r.fake.ran("backup"), r.fake.ran("dump")
			if len(backups) != 1 || len(dumps) != 1 || len(r.fake.ran("restore")) != 0 {
				t.Fatalf("restic ran %q and %d dumps, want one backup and one dump", r.changing(), len(dumps))
			}
			b := backups[0].Args
			wantTags := "darkpanel,pre-restore,restore-of:nightly,kind:db,instance:" + c.instance + ",db:shop"
			if tags := values(b, "--tag"); !slices.Equal(tags, []string{wantTags}) || strings.Contains(strings.Join(b, " "), "plan:") {
				t.Errorf("the pre-restore dump is tagged %q, want %q and no plan: tag", tags, wantTags)
			}
			if name, _ := optionValue(b, "--stdin-filename"); name != file[1:] || !slices.Contains(b, "--stdin") {
				t.Errorf("the pre-restore dump is stored as %q, want %q from restic's input", name, file[1:])
			}
			if host, _ := optionValue(b, "--host"); host != runHost {
				t.Errorf("the pre-restore dump has --host %q, want this host's id", host)
			}
			if !slices.Equal(r.fake.inputs, []string{"dump of shop"}) {
				t.Errorf("restic stored %q, want what the dump command of shop printed", r.fake.inputs)
			}
			if got, want := resticArgs(dumps[0]), []string{"dump", id, file}; !slices.Equal(got, want) {
				t.Errorf("restic %q, want %q", got, want)
			}
			inst, err := databases.LoadInstance(ctx, r.db, coretest.Sealer{}, c.instance)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := r.programs(), []string{c.dump, c.load}; !slices.Equal(got, want) {
				t.Fatalf("the instance ran %q, want the pre-restore dump and then the load: %q", got, want)
			}
			loads := r.ran(c.load)
			load := loads[len(loads)-1]
			want := databases.LoadCmd(inst, "shop")
			if !slices.Equal(load.cmd, want.Cmd) || !slices.Equal(load.env, want.Env) || load.container != c.container || load.in != "file "+file {
				t.Errorf("the load is %+v, want %q in %s reading what restic dump printed", load, want.Cmd, c.container)
			}
			if n := len(r.fake.held); n < 3 || slices.Contains(r.fake.held[n-3:], false) {
				t.Errorf("host lock held at the restic calls: %v, want it at the task's snapshots, backup and dump", r.fake.held)
			}
			allowedByRules(t, r.fake.calls)
			if out.Snapshot != id || out.Kind != "database" || !slices.Equal(out.Targets, []string{c.instance + "/shop"}) || out.PreRestoreSnapshot != preRestoreID {
				t.Errorf("output %+v, want the pre-restore dump %s of %s/shop", out, preRestoreID, c.instance)
			}
			if got, want := r.row(cv.ID), "database "+c.instance+"/shop [] "+preRestoreID+" succeeded"; got != want {
				t.Errorf("record %q, want %q", got, want)
			}
		})
	}

	// start plans and applies a restore of pg1's shop; before changes the
	// rig first.
	start := func(t *testing.T, before func(r *dbRig)) (*dbRig, RestoreInplaceInput) {
		r := newDBRig(t)
		r.dumpSnapshot("pg1", "shop", "/pg1/shop.pgdump", true)
		if before != nil {
			before(r)
		}
		return r, RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "database"}
	}

	// The load makes the tables anew, so what the users of today may do with
	// them is read before it and repeated after it.
	repeats := func(e dumpExec) bool {
		return e.cmd[0] == "psql" && slices.Contains(e.cmd, "shop") && strings.Contains(e.in, `\set rows '5b7b7d5d'`) && strings.Contains(e.in, "REVOKE")
	}
	t.Run("the users of today keep their rights", func(t *testing.T) {
		r, in := start(t, func(r *dbRig) { r.inst.rights = "7.8:5b7b7d5d" })
		pv, err := r.planRestore("inplace", in)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, "keep their rights") }) {
			t.Errorf("the plan %+v does not say that the database's users keep their rights", pv.Diff)
		}
		r.restored(in)
		at := func(what func(dumpExec) bool) int {
			r.inst.mu.Lock()
			defer r.inst.mu.Unlock()
			return slices.IndexFunc(r.inst.execs, what)
		}
		read := at(func(e dumpExec) bool { return slices.Contains(e.cmd, "shop") && strings.Contains(e.in, rightsQuestion) })
		load, repeated := at(func(e dumpExec) bool { return loads(e.cmd) }), at(repeats)
		if read < 0 || load < read || repeated < load {
			t.Errorf("the rights were read at %d, the dump loaded at %d and the rights repeated at %d; want them in this order", read, load, repeated)
		}
	})

	t.Run("rights that cannot be read or repeated fail the restore", func(t *testing.T) {
		r, in := start(t, func(r *dbRig) { r.inst.failOn = rightsQuestion })
		cv, err := r.failed(in)
		if msg := err.Error(); !strings.Contains(msg, "nothing was restored") || !strings.Contains(msg, "statement boom") || strings.Contains(msg, dumpSuperPassword) {
			t.Errorf("error %q, want one that says why nothing was restored, without the password", msg)
		}
		if len(r.ran("pg_restore")) != 0 || r.row(cv.ID) != "" {
			t.Errorf("the load ran %d times, record %q; want neither", len(r.ran("pg_restore")), r.row(cv.ID))
		}
		r, in = start(t, func(r *dbRig) { r.inst.failOn = "GRANT %s ON" })
		if _, err := r.failed(in); !strings.Contains(err.Error(), "the dump was loaded") || !strings.Contains(err.Error(), preRestoreID) {
			t.Errorf("error %q, want one that says that the dump was loaded and names the way back", err)
		}
	})

	t.Run("a load that fails fails the restore", func(t *testing.T) {
		r, in := start(t, func(r *dbRig) { r.inst.fail["load"], r.inst.rights = 3, "7.8:5b7b7d5d" })
		cv, err := r.failed(in)
		if !slices.ContainsFunc(r.ran("psql"), repeats) {
			t.Error("the users of the tables that the load made did not get their rights back")
		}
		msg := err.Error()
		if !strings.Contains(msg, "pg_restore") || !strings.Contains(msg, "exited 3") || !strings.Contains(msg, "partly restored") || !strings.Contains(msg, preRestoreID) {
			t.Errorf("error %q, want the load's exit, what may be partly restored and the pre-restore dump", msg)
		}
		if strings.Contains(msg, dumpSuperPassword) {
			t.Errorf("error %q holds the superuser password", msg)
		}
		if got, want := r.row(cv.ID), "database pg1/shop [] "+preRestoreID+" failed"; got != want {
			t.Errorf("record %q, want %q", got, want)
		}
		// The load may have left tables out, whose rights the next restore needs.
		if got := r.leftRights(); !slices.Equal(got, []string{cv.ID + " 7.8:5b7b7d5d"}) {
			t.Errorf("left on record: %q, want the rights read after the load", got)
		}
		r.inst.fail["load"] = 0
		cv, _ = r.restored(in)
		if got := r.leftRights(); len(got) != 0 {
			t.Errorf("left on record after a restore that got to its end: %q", got)
		}
	})

	// The engine starts a restore once: what a reboot cut off is followed by
	// another change.
	t.Run("a restore after one that was cut off goes by the rights from before it", func(t *testing.T) {
		for name, tc := range map[string]struct {
			target string
			at     time.Time
			asks   string
		}{
			"of the database": {"pg1/shop", agentT0.Add(-time.Hour), `\set of '3.4'` + "\n" + `\set rows '5b227b7d225d'`},
			"of another":      {"pg1/other", agentT0.Add(-time.Hour), `\set of ''` + "\n" + `\set rows '5b5d'`},
			"long ago":        {"pg1/shop", agentT0.Add(-31 * 24 * time.Hour), `\set of ''` + "\n" + `\set rows '5b5d'`},
		} {
			t.Run(name, func(t *testing.T) {
				r, in := start(t, nil)
				r.exec(`INSERT INTO backups_restores (id, change_id, kind, snapshot, target, pre_restore_snapshot, outcome, created_at, rights)
					VALUES ('C0', 'C0', 'database', ?, ?, ?, 'running', ?, '3.4:5b227b7d225d')`, id, tc.target, preRestoreID, tc.at.Format(timeFormat))
				r.restored(in)
				if !slices.ContainsFunc(r.ran("psql"), func(e dumpExec) bool {
					return strings.Contains(e.in, rightsQuestion) && strings.Contains(e.in, tc.asks)
				}) {
					t.Errorf("the rights were not asked for with %q", tc.asks)
				}
				if got := r.leftRights(); tc.target == "pg1/shop" && len(got) != 0 {
					t.Errorf("left on record: %q, want nothing", got)
				}
			})
		}
	})

	t.Run("a dump restic cuts short fails the restore though the load exits 0", func(t *testing.T) {
		r, in := start(t, func(r *dbRig) {
			// pg_restore exits 0 on the start of a dump (PostgreSQL 17).
			r.inst.cutIsEOF = true
			r.fake.dump = func(_ core.Cmd, stdout io.Writer) error {
				_, _ = io.WriteString(stdout, "half a du")
				return &platform.StreamExit{Code: 1, Stderr: "Fatal: pack file is damaged\n"}
			}
		})
		cv, err := r.failed(in)
		if msg := err.Error(); !strings.Contains(msg, "pack file is damaged") || !strings.Contains(msg, "partly restored") || !strings.Contains(msg, preRestoreID) {
			t.Errorf("error %q, want restic's failure, what may be partly restored and the pre-restore dump", msg)
		}
		if got := r.row(cv.ID); !strings.HasSuffix(got, " failed") {
			t.Errorf("record %q, want it failed", got)
		}
		if loads := r.ran("pg_restore"); len(loads) != 1 || loads[0].in != "half a du" {
			t.Errorf("the load read %+v, want the half restic wrote", loads)
		}
	})

	t.Run("a load that ends before its input names the engine's error", func(t *testing.T) {
		r, in := start(t, func(r *dbRig) { r.inst.earlyExit = true })
		_, err := r.failed(in)
		msg := err.Error()
		if !strings.Contains(msg, "ERROR 1064 (42000) at line 3 of [redacted]: syntax error near") || !strings.Contains(msg, "partly restored") || strings.Contains(msg, dumpSuperPassword) {
			t.Errorf("error %q, want the engine's own line with the password redacted", msg)
		}
		if strings.Contains(msg, "hunter2") || strings.Contains(msg, "noise") {
			t.Errorf("error %q holds what the engine quoted of the dump, or a line that names no error", msg)
		}
	})

	t.Run("a load's error shows no row of the dump", func(t *testing.T) {
		r, in := start(t, func(r *dbRig) {
			r.inst.fail["load"] = 1
			r.inst.loadTail = "pg_restore: error: COPY failed for table \"users\": ERROR:  invalid input syntax for type integer: \"row-hunter2\"\n" +
				"CONTEXT:  COPY users, line 1, column id: \"row-hunter2\"\npg_restore: warning: errors ignored on restore: 1\n"
		})
		_, err := r.failed(in)
		msg := err.Error()
		if !strings.Contains(msg, "exited 1") || !strings.Contains(msg, "pg_restore: error: COPY failed for table …") {
			t.Errorf("error %q, want pg_restore's own error line up to what it quotes", msg)
		}
		if strings.Contains(msg, "hunter2") || strings.Contains(msg, "users") || strings.Contains(msg, "CONTEXT") || strings.Contains(msg, "errors ignored") {
			t.Errorf("error %q holds a row of the dump, a name it quotes or a line that names no error", msg)
		}
	})

	t.Run("a load names the roles the instance lacks", func(t *testing.T) {
		r, in := start(t, func(r *dbRig) {
			r.inst.fail["load"] = 1
			missing := func(role, command string) string {
				return "pg_restore: while PROCESSING TOC:\npg_restore: from TOC entry 215; 1259 16386 TABLE users app\n" +
					"pg_restore: error: could not execute query: ERROR:  role \"" + role + "\" does not exist\nCommand was: " + command + "\n"
			}
			r.inst.loadTail = missing("app", "ALTER TABLE public.users OWNER TO app;") + missing("app", "ALTER TABLE public.orders OWNER TO app;") +
				missing("row hunter2", "SELECT 1;") + missing("reader", "GRANT SELECT ON TABLE public.users TO reader;") +
				"pg_restore: warning: errors ignored on restore: 4\n"
		})
		_, err := r.failed(in)
		msg := err.Error()
		if !strings.Contains(msg, "exited 1") || !strings.Contains(msg, "has no role app, reader") || !strings.Contains(msg, "create them") {
			t.Errorf("error %q, want both roles named once and what to do", msg)
		}
		if strings.Contains(msg, "hunter2") || strings.Contains(msg, "TABLE") {
			t.Errorf("error %q holds a name that is no role's, or a statement", msg)
		}
	})

	t.Run("the plan says whose rights the dump runs with", func(t *testing.T) {
		r, in := start(t, nil)
		pv, err := r.planRestore("inplace", in)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, "superuser") }) {
			t.Errorf("the plan %+v does not say that the dump's statements run as the superuser", pv.Diff)
		}
	})

	t.Run("a pre-restore dump that fails restores nothing", func(t *testing.T) {
		r, in := start(t, func(r *dbRig) { r.inst.fail["shop"] = 1 })
		cv, err := r.failed(in)
		if msg := err.Error(); !strings.Contains(msg, "nothing was restored") || !strings.Contains(msg, "pg_dump: error: boom") || strings.Contains(msg, dumpSuperPassword) ||
			errcode.From(err).Code != errcode.DatabasesEngineRefused {
			t.Errorf("error %q, want one that says nothing was restored and what pg_dump said, without the password, under the code that keeps that for admins", msg)
		}
		if len(r.fake.ran("dump")) != 0 || len(r.ran("pg_restore")) != 0 || r.row(cv.ID) != "" {
			t.Errorf("restic dump ran %d times, the load %d times, record %q: want nothing after the failed dump",
				len(r.fake.ran("dump")), len(r.ran("pg_restore")), r.row(cv.ID))
		}
	})

	t.Run("a database the instance no longer has is created and loaded", func(t *testing.T) {
		r, in := start(t, func(r *dbRig) { r.inst.names["darkpanel-db-pg1"] = []string{"other"} })
		pv, err := r.planRestore("inplace", in)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool { return l.Op == "+" && strings.Contains(l.Text, "is created") }) {
			t.Errorf("the plan %+v does not say that the database is created", pv.Diff)
		}
		cv, out := r.restored(in)
		if got, want := r.programs(), []string{"create-database", "pg_restore"}; !slices.Equal(got, want) {
			t.Errorf("the instance ran %q, want %q", got, want)
		}
		if len(r.fake.ran("backup")) != 0 || out.PreRestoreSnapshot != "" {
			t.Errorf("a pre-restore dump %q was taken of a database that does not exist", out.PreRestoreSnapshot)
		}
		if got, want := r.row(cv.ID), "database pg1/shop []  succeeded"; got != want {
			t.Errorf("record %q, want %q", got, want)
		}
	})

	t.Run("a later attempt keeps the first pre-restore dump", func(t *testing.T) {
		r, in := start(t, func(r *dbRig) { r.inst.rights = "7.8:5b7b7d5d" })
		first := strings.Repeat("cd", 32)
		pv, err := r.planRestore("inplace", in)
		if err != nil {
			t.Fatal(err)
		}
		release, err := HostLock(ctx, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		cv, err := r.eng.Apply(ctx, agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
		if err == nil {
			err = r.db.Write(ctx, func(tx *sql.Tx) error {
				_, err := tx.Exec(`INSERT INTO backups_restores (id, change_id, kind, snapshot, target, path, pre_restore_snapshot, outcome, created_at, rights)
					VALUES (?, ?, 'database', ?, 'pg1/shop', '[]', ?, 'running', ?, '7.8:5b317d5d')`, cv.ID, cv.ID, id, first, agentT0.Format(timeFormat))
				return err
			})
		}
		release()
		if err != nil {
			t.Fatal(err)
		}
		if done := r.until(cv.ID, func(v core.ChangeView) bool { return v.State != core.StateApplying }); done.State != core.StateCompleted {
			t.Fatalf("change %s: %+v", done.State, done.Error)
		}
		if len(r.fake.ran("backup")) != 0 || !slices.Equal(r.programs(), []string{"pg_restore"}) {
			t.Errorf("restic backup ran %d times and the instance ran %q, want only the load", len(r.fake.ran("backup")), r.programs())
		}
		if !slices.ContainsFunc(r.ran("psql"), func(e dumpExec) bool { return strings.Contains(e.in, `\set rows '5b317d5d'`) }) || !slices.ContainsFunc(r.ran("psql"), repeats) {
			t.Error("the rights that the first attempt's load took along are not given again")
		}
		if got, want := r.row(cv.ID), "database pg1/shop [] "+first+" succeeded"; got != want {
			t.Errorf("record %q, want %q", got, want)
		}
	})

	t.Run("refusals", func(t *testing.T) {
		for name, tc := range map[string]struct {
			before func(r *dbRig)
			in     RestoreInplaceInput
			code   errcode.Code
			says   string
		}{
			"a dump that was cut short": {
				before: func(r *dbRig) {
					r.exec(`DELETE FROM backups_runs`)
					r.begin("D1", "nightly", "pg1", "shop", agentT0.Add(-time.Hour))
				},
				code: errcode.NotFound, says: "no backup run",
			},
			"chosen paths": {in: RestoreInplaceInput{Paths: []string{"/srv/a"}}, code: errcode.InvalidInput, says: "whole"},
			"the globals as a database": {
				before: func(r *dbRig) { r.dumpSnapshot("pg1", "", "/pg1/globals.sql", false) },
				code:   errcode.InvalidInput, says: "globals",
			},
			"an instance this host does not have": {
				before: func(r *dbRig) { r.dumpSnapshot("gone", "shop", "/gone/shop.pgdump", false) },
				code:   errcode.NotFound, says: "gone",
			},
			"a dump of the other engine": {
				before: func(r *dbRig) { r.dumpSnapshot("pg1", "shop", "/pg1/shop.sql", false) },
				code:   errcode.InvalidInput, says: "/pg1/shop.pgdump",
			},
			"a database name no dump command takes": {
				before: func(r *dbRig) { r.dumpSnapshot("pg1", "a b", "/pg1/a b.pgdump", false) },
				code:   errcode.InvalidInput, says: "not understood",
			},
			"an instance that does not answer": {
				before: func(r *dbRig) { r.inst.down = errors.New("container darkpanel-db-pg1 is not running") },
				code:   errcode.Unavailable, says: "not running",
			},
			"an instance that refuses to list its databases": {
				before: func(r *dbRig) { r.inst.failOn = "pg_database" },
				code:   errcode.DatabasesEngineRefused, says: "statement boom",
			},
			"a files snapshot": {
				before: func(r *dbRig) {
					r.fake.snap = resticSnap(0, agentT0.Add(-time.Hour), "darkpanel", "plan:nightly", "kind:files")
				},
				code: errcode.InvalidInput, says: "kind",
			},
		} {
			t.Run(name, func(t *testing.T) {
				r, in := start(t, tc.before)
				in.Paths = tc.in.Paths
				_, err := r.planRestore("inplace", in)
				if e := errcode.From(err); err == nil || e.Code != tc.code || !strings.Contains(e.Detail, tc.says) {
					t.Fatalf("plan error %v, want %s that says %q", err, tc.code, tc.says)
				}
				if got := append(r.changing(), r.programs()...); len(got) != 0 {
					t.Errorf("the refused plan ran %q", got)
				}
			})
		}
	})
}

func TestEngineError(t *testing.T) {
	for _, c := range []struct {
		name, stderr string
		secrets      []string
		want         string
		named        bool
	}{
		{name: "a quoted row", stderr: "ERROR:  invalid input syntax for type integer: \"row-hunter2\"\n", want: "ERROR:  invalid input syntax for type integer: …", named: true},
		{name: "quotes escaped inside the excerpt", stderr: `ERROR 1064 (42000) at line 3: near 'a\'row-hunter2\'b' at line 1` + "\n", want: "ERROR 1064 (42000) at line 3: near …", named: true},
		{name: "text after a closed quote", stderr: "pg_restore: error: could not execute query: ERROR:  relation `t` has row-hunter2\n", want: "pg_restore: error: could not execute query: ERROR:  relation …", named: true},
		{name: "a secret that holds a quote", stderr: "ERROR: boom pa'ss-hunter2 here\n", secrets: []string{"pa'ss-hunter2"}, want: "ERROR: boom [redacted] here", named: true},
		{name: "a secret before the quote", stderr: "ERROR: boom s3cret near 'x'\n", secrets: []string{"s3cret"}, want: "ERROR: boom [redacted] near …", named: true},
		{name: "the first error line only", stderr: "mysql: [Warning] noise\nERROR 1: first\nERROR 2: second\n", want: "ERROR 1: first", named: true},
		{name: "no error line", stderr: "CONTEXT:  COPY users, line 1: \"row-hunter2\"\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, named := engineError([]byte(c.stderr), c.secrets)
			if got != c.want || named != c.named {
				t.Errorf("engineError = %q, %v; want %q, %v", got, named, c.want, c.named)
			}
		})
	}
}

func TestRestoreIntoNewName(t *testing.T) {
	id := snapID(0)
	for _, c := range engineCases {
		t.Run(c.instance, func(t *testing.T) {
			r := newDBRig(t)
			file := "/" + c.instance + "/shop." + c.ext
			r.dumpSnapshot(c.instance, "shop", file, true)
			in := RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "database", NewName: "shop_copy"}
			pv, err := r.planRestore("inplace", in)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, "shop is not touched") }) {
				t.Errorf("the plan %+v does not say that the original database is left alone", pv.Diff)
			}
			access := map[string]string{"pg1": "closed to every user", "my1": "match its name"}[c.instance]
			if !slices.ContainsFunc(pv.Diff, func(l core.DiffLine) bool { return strings.Contains(l.Text, access) }) {
				t.Errorf("the plan %+v does not say who has access to the new database (%q)", pv.Diff, access)
			}
			cv, out := r.restored(in)
			if got, want := r.programs(), []string{"create-database", c.load}; !slices.Equal(got, want) {
				t.Fatalf("the instance ran %q, want %q", got, want)
			}
			if created := r.ran("create-database"); !slices.Equal(created[0].cmd, []string{"create-database", "shop_copy"}) || created[0].container != c.container {
				t.Errorf("created %+v, want shop_copy in %s", created[0], c.container)
			}
			inst, err := databases.LoadInstance(context.Background(), r.db, coretest.Sealer{}, c.instance)
			if err != nil {
				t.Fatal(err)
			}
			loads := r.ran(c.load)
			if load := loads[len(loads)-1]; !slices.Equal(load.cmd, databases.LoadCmd(inst, "shop_copy").Cmd) || load.in != "file "+file {
				t.Errorf("the load is %+v, want %q reading the dump", load, databases.LoadCmd(inst, "shop_copy").Cmd)
			}
			r.inst.mu.Lock()
			for _, e := range r.inst.execs {
				for _, a := range e.cmd {
					if a == "shop" || strings.HasSuffix(a, "=shop") {
						t.Errorf("%q names the original database", e.cmd)
					}
				}
				if strings.Contains(e.in, "shop;") || strings.Contains(e.in, "`shop`") || strings.Contains(e.in, `"shop"`) {
					t.Errorf("the statement %q names the original database", e.in)
				}
			}
			r.inst.mu.Unlock()
			if len(r.fake.ran("backup")) != 0 || out.PreRestoreSnapshot != "" {
				t.Errorf("a pre-restore dump %q was taken for a restore into a new name", out.PreRestoreSnapshot)
			}
			if !slices.Equal(out.Targets, []string{c.instance + "/shop_copy"}) {
				t.Errorf("targets %q, want the new database", out.Targets)
			}
			if got, want := r.row(cv.ID), "database "+c.instance+"/shop_copy []  succeeded"; got != want {
				t.Errorf("record %q, want %q", got, want)
			}
		})
	}

	t.Run("a database that cannot be created loads nothing", func(t *testing.T) {
		r := newDBRig(t)
		r.dumpSnapshot("pg1", "shop", "/pg1/shop.pgdump", true)
		r.createErr = errcode.New(errcode.Unavailable, "a statement in darkpanel-db-pg1 failed with exit status 3: permission denied")
		_, err := r.failed(RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "database", NewName: "shop_copy"})
		if !strings.Contains(err.Error(), "permission denied") || len(r.ran("pg_restore")) != 0 || len(r.fake.ran("dump")) != 0 {
			t.Errorf("error %v after %d loads, want the create's failure and no load", err, len(r.ran("pg_restore")))
		}
	})

	t.Run("refusals", func(t *testing.T) {
		for name, tc := range map[string]struct {
			in   RestoreInplaceInput
			says string
		}{
			"a name a database has":           {RestoreInplaceInput{Kind: "database", NewName: "other"}, "already has"},
			"the name of the dumped database": {RestoreInplaceInput{Kind: "database", NewName: "shop"}, "in place"},
			"a name the engine keeps":         {RestoreInplaceInput{Kind: "database", NewName: "pg_copy"}, "keeps for itself"},
			"a name with a capital":           {RestoreInplaceInput{Kind: "database", NewName: "Shop2"}, ""},
			"a new name for files":            {RestoreInplaceInput{Kind: "files", NewName: "shop_copy"}, "database"},
			"a new name for the globals":      {RestoreInplaceInput{Kind: "globals", NewName: "shop_copy"}, "database"},
		} {
			t.Run(name, func(t *testing.T) {
				r := newDBRig(t)
				r.dumpSnapshot("pg1", "shop", "/pg1/shop.pgdump", true)
				tc.in.Repo, tc.in.Snapshot = "D1", id
				_, err := r.planRestore("inplace", tc.in)
				if e := errcode.From(err); err == nil || e.Code != errcode.InvalidInput || !strings.Contains(e.Detail+e.Error(), tc.says) {
					t.Fatalf("plan error %v, want invalid_input that says %q", err, tc.says)
				}
				if got := append(r.changing(), r.programs()...); len(got) != 0 {
					t.Errorf("the refused plan ran %q", got)
				}
			})
		}
	})
}

func TestRestoreGlobals(t *testing.T) {
	id := snapID(0)
	resets := map[string]string{
		"pg1": "ALTER ROLE postgres PASSWORD 'SCRAM-SHA-256$4096:",
		"my1": "ALTER USER 'root'@'localhost' IDENTIFIED BY '" + dumpSuperPassword + "';",
	}
	client := map[string]string{"pg1": "psql", "my1": "mysql"}

	for _, c := range engineCases {
		t.Run(c.instance, func(t *testing.T) {
			r := newDBRig(t)
			file := "/" + c.instance + "/globals.sql"
			r.dumpSnapshot(c.instance, "", file, true)
			in := RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "globals"}
			pv, err := r.planRestore("inplace", in)
			if err != nil {
				t.Fatal(err)
			}
			if pv.Confirmation != "nightly" || len(r.changing()) != 0 || len(r.programs()) != 0 {
				t.Fatalf("the plan asks for %q and ran %q %q, want the plan slug and nothing run", pv.Confirmation, r.changing(), r.programs())
			}
			cv, out := r.restored(in)

			backups := r.fake.ran("backup")
			if len(backups) != 1 {
				t.Fatalf("restic backup ran %d times, want the pre-restore dump of the users and grants", len(backups))
			}
			wantTags := "darkpanel,pre-restore,restore-of:nightly,kind:db,instance:" + c.instance
			if tags := values(backups[0].Args, "--tag"); !slices.Equal(tags, []string{wantTags}) {
				t.Errorf("the pre-restore dump is tagged %q, want %q", tags, wantTags)
			}
			if name, _ := optionValue(backups[0].Args, "--stdin-filename"); name != file[1:] {
				t.Errorf("the pre-restore dump is stored as %q, want %q", name, file[1:])
			}
			if dumps := r.fake.ran("dump"); len(dumps) != 1 || !slices.Equal(resticArgs(dumps[0]), []string{"dump", id, file}) {
				t.Errorf("restic dump ran %d times, want once for %s", len(dumps), file)
			}

			var load, reset *dumpExec
			r.inst.mu.Lock()
			for i, e := range r.inst.execs {
				switch {
				case strings.Contains(e.in, "file "+file):
					load = &r.inst.execs[i]
				case strings.Contains(e.in, resets[c.instance]):
					if load == nil {
						t.Errorf("the superuser's password was set before the globals ran")
					}
					reset = &r.inst.execs[i]
				}
			}
			r.inst.mu.Unlock()
			if load == nil || reset == nil {
				t.Fatalf("the instance ran %q, want the globals file and then %q", r.programs(), resets[c.instance])
			}
			if load.cmd[0] != client[c.instance] || strings.Contains(strings.Join(load.cmd, " "), "ON_ERROR_STOP") || load.container != c.container {
				t.Errorf("the globals ran through %q in %s, want %s without ON_ERROR_STOP in %s", load.cmd, load.container, client[c.instance], c.container)
			}
			for _, e := range []*dumpExec{load, reset} {
				if strings.Contains(strings.Join(e.cmd, " "), dumpSuperPassword) {
					t.Errorf("%q names the superuser password", e.cmd)
				}
				if c.instance == "pg1" && strings.Contains(e.in, dumpSuperPassword) {
					t.Errorf("%q reads the superuser password %q, want only a verifier of it", e.cmd, e.in)
				}
			}
			if out.Kind != "globals" || !slices.Equal(out.Targets, []string{c.instance + " globals"}) || out.PreRestoreSnapshot != preRestoreID {
				t.Errorf("output %+v, want the globals of %s and the pre-restore dump", out, c.instance)
			}
			if got, want := r.row(cv.ID), "globals "+c.instance+" globals [] "+preRestoreID+" succeeded"; got != want {
				t.Errorf("record %q, want %q", got, want)
			}
			if strings.Contains(string(cv.Output), dumpSuperPassword) {
				t.Errorf("the change's output holds the superuser password: %s", cv.Output)
			}
			allowedByRules(t, r.fake.calls)
		})
	}

	t.Run("a globals file restic cannot read runs no statement", func(t *testing.T) {
		r := newDBRig(t)
		r.dumpSnapshot("pg1", "", "/pg1/globals.sql", true)
		r.fake.dump = func(_ core.Cmd, stdout io.Writer) error {
			_, _ = io.WriteString(stdout, "CREATE ROLE half")
			return &platform.StreamExit{Code: 1, Stderr: "Fatal: pack file is damaged\n"}
		}
		cv, err := r.failed(RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "globals"})
		if !strings.Contains(err.Error(), "nothing was restored") || len(r.programs()) != 0 || len(r.fake.ran("backup")) != 0 || r.row(cv.ID) != "" {
			t.Errorf("error %v, the instance ran %q, record %q: want nothing run or recorded", err, r.programs(), r.row(cv.ID))
		}
	})

	t.Run("a postgres statement that fails fails the restore", func(t *testing.T) {
		r := newDBRig(t)
		r.dumpSnapshot("pg1", "", "/pg1/globals.sql", true)
		r.inst.tails = map[string]string{"file /pg1/globals.sql": "ERROR:  role \"app\" already exists\nERROR:  role \"ghost\" does not exist\n"}
		cv, err := r.failed(RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "globals"})
		if msg := err.Error(); !strings.Contains(msg, `role "ghost" does not exist`) || !strings.Contains(msg, preRestoreID) ||
			errcode.From(err).Code != errcode.DatabasesEngineRefused {
			t.Errorf("error %q, want the statement's error, under the code that keeps it for admins, and the pre-restore dump", msg)
		}
		if got := r.row(cv.ID); !strings.HasSuffix(got, " failed") {
			t.Errorf("record %q, want it failed", got)
		}
	})

	t.Run("a password that is not set back fails the restore", func(t *testing.T) {
		r := newDBRig(t)
		r.dumpSnapshot("my1", "", "/my1/globals.sql", true)
		r.inst.failOn = "ALTER USER 'root'"
		cv, err := r.failed(RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "globals"})
		if msg := err.Error(); !strings.Contains(msg, "password") || strings.Contains(msg, dumpSuperPassword) || !strings.Contains(msg, preRestoreID) {
			t.Errorf("error %q, want one about the superuser's password, without it, naming the pre-restore dump", msg)
		}
		if got := r.row(cv.ID); !strings.HasSuffix(got, " failed") {
			t.Errorf("record %q, want it failed", got)
		}
	})

	t.Run("a database dump as the globals", func(t *testing.T) {
		r := newDBRig(t)
		r.dumpSnapshot("pg1", "shop", "/pg1/shop.pgdump", true)
		_, err := r.planRestore("inplace", RestoreInplaceInput{Repo: "D1", Snapshot: id, Kind: "globals"})
		if e := errcode.From(err); err == nil || e.Code != errcode.InvalidInput || !strings.Contains(e.Detail, "database") {
			t.Fatalf("plan error %v, want invalid_input that says the snapshot is a database's", err)
		}
	})
}

// A dump that was cut short is no source of a copy either: restic keeps its
// snapshot until a run forgets it.
func TestCopyRefusesCutDump(t *testing.T) {
	r := newDBRig(t)
	r.begin("D1", "nightly", "pg1", "shop", agentT0.Add(-time.Hour-time.Second))
	r.dumpSnapshot("pg1", "shop", "/pg1/shop.pgdump", false)
	_, err := r.act("copy", RestoreCopyInput{Repo: "D1", Snapshot: snapID(0)})
	if e := errcode.From(err); err == nil || e.Code != errcode.NotFound || !strings.Contains(e.Detail, "no backup run") {
		t.Fatalf("error %v, want not_found that says no backup run recorded the dump", err)
	}
	if len(r.fake.ran("restore")) != 0 {
		t.Errorf("restic restore ran for a dump that was cut short")
	}
	allowedByRules(t, r.fake.calls)
	r.addRuns("nightly", agentT0.Add(-2*time.Hour), 1, snapID(0))
	if _, err := r.act("copy", RestoreCopyInput{Repo: "D1", Snapshot: snapID(0)}); err != nil {
		t.Fatalf("a copy of a dump a run names as succeeded: %v", err)
	}
}

// Of two dumps in the window of one that was cut short only the first is the
// cut one, as in the snapshot list.
func TestCopyTakesTheDumpAfterACutOne(t *testing.T) {
	r := newDBRig(t)
	r.begin("D1", "nightly", "pg1", "shop", agentT0.Add(-time.Hour-20*time.Second))
	r.dumpSnapshot("pg1", "shop", "/pg1/shop.pgdump", false)
	r.fake.others = []map[string]any{resticSnap(1, agentT0.Add(-time.Hour-10*time.Second), "darkpanel", "plan:nightly", "kind:db", "instance:pg1", "db:shop")}
	if _, err := r.act("copy", RestoreCopyInput{Repo: "D1", Snapshot: snapID(0)}); err != nil {
		t.Errorf("a copy of the second dump in the window: %v", err)
	}
	r.fake.snap, r.fake.others[0] = r.fake.others[0], r.fake.snap
	if _, err := r.act("copy", RestoreCopyInput{Repo: "D1", Snapshot: snapID(1)}); errcode.From(err).Code != errcode.NotFound {
		t.Errorf("a copy of the first dump in the window: %v, want %s", err, errcode.NotFound)
	}
	allowedByRules(t, r.fake.calls)
}

// A pre-restore dump of an instance's users and grants has no db: tag and
// no run record: the list names it as a run names a globals snapshot.
func TestSnapshotListPreRestoreGlobals(t *testing.T) {
	r := newSnapRig(t)
	ctx := context.Background()
	raw, err := json.Marshal([]map[string]any{
		resticSnap(0, agentT0.Add(-time.Hour), "darkpanel", "pre-restore", "restore-of:nightly", "kind:db", "instance:main"),
		resticSnap(1, agentT0.Add(-2*time.Hour), "darkpanel", "pre-restore", "restore-of:nightly", "kind:db", "instance:main", "db:shop"),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.fake.out = func(core.Cmd) (string, error) { return string(raw) + "\n", nil }
	if err := r.db.Write(ctx, func(tx *sql.Tx) error {
		for i, target := range []string{"main globals", "main/shop"} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO backups_restores (id, change_id, kind, snapshot, target, pre_restore_snapshot, created_at)
				VALUES (?, ?, 'globals', ?, ?, ?, ?)`, target, target, snapID(9), target, snapID(i), agentT0.Format(timeFormat)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	list := r.list("").Snapshots
	if len(list) != 2 || list[0].Source != "main globals" || list[1].Source != "main/shop" || list[0].PreRestoreOf != "nightly" {
		t.Errorf("listed %+v, want the globals dump as \"main globals\" and the database's as main/shop", list)
	}
}

// A restore into an instance waits like a dump: the run it waited for may have
// started the instance's container a moment ago.
func TestRestoreWaitsForAStartingEngine(t *testing.T) {
	for _, kind := range []string{"database", "globals"} {
		t.Run(kind, func(t *testing.T) {
			r := newDBRig(t)
			in := RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: kind}
			if kind == "database" {
				r.dumpSnapshot("pg1", "shop", "/pg1/shop.pgdump", true)
			} else {
				r.dumpSnapshot("pg1", "", "/pg1/globals.sql", true)
			}
			id, release := r.waiting(in)
			starting(r.clock, r.docker, r.inst, 20*time.Second)
			release()
			if done := r.until(id, func(v core.ChangeView) bool { return v.State != core.StateApplying }); done.State != core.StateCompleted {
				t.Errorf("the restore ends %s: %+v", done.State, done.Error)
			}
		})
	}
}
