package backups

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/platform"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

var (
	// overShop restores the dump of pg1's shop in place, intoCopy into a new
	// database.
	overShop = RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "database"}
	intoCopy = RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "database", NewName: "shop_copy"}
	// asSuperuser is the same with the superuser's rights.
	asSuperuser = func(in RestoreInplaceInput) RestoreInplaceInput { in.Superuser = true; return in }
)

// newPGRig is a rig whose snapshot is the dump of the database shop of pg1.
func newPGRig(t *testing.T, change ...func(r *dbRig)) *dbRig {
	t.Helper()
	r := newDBRig(t)
	r.dumpSnapshot("pg1", "shop", "/pg1/shop.pgdump", true)
	for _, c := range change {
		c(r)
	}
	return r
}

// onPG is a change of the rig's PostgreSQL.
func onPG(change func(p *pgFake)) func(r *dbRig) {
	return func(r *dbRig) { r.inst.pg.set(change) }
}

// holding makes the dump hold entries, each a number, kind, schema, name and
// owner, with the ids 1, 2 and so on.
func holding(entries ...string) func(r *dbRig) {
	var b strings.Builder
	for i, e := range entries {
		number, rest, _ := strings.Cut(e, " ")
		fmt.Fprintf(&b, "%d; %s 16384 %s\n", i+1, number, rest)
	}
	return onPG(func(p *pgFake) { p.list = b.String() })
}

// lines are those of the plan of in, each after its sign.
func (r *dbRig) lines(in RestoreInplaceInput) []string {
	r.t.Helper()
	pv, err := r.planRestore("inplace", in)
	if err != nil {
		r.t.Fatalf("plan of %+v: %v", in, err)
	}
	out := make([]string, len(pv.Diff))
	for i, l := range pv.Diff {
		out[i] = l.Op + " " + l.Text
	}
	return out
}

// text is what the failed change says, whose code is wanted. What PostgreSQL
// says and the statement it speaks of, which name what a dump holds, may stand
// there only when the code keeps them for admins.
func (r *dbRig) text(in RestoreInplaceInput, code errcode.Code) (core.ChangeView, string) {
	r.t.Helper()
	cv, err := r.failed(in)
	e := errcode.From(err)
	if e.Code != code {
		r.t.Errorf("the restore failed with %s, want %s: %v", e.Code, code, err)
	}
	for _, words := range r.inst.pg.words() {
		if !e.Code.AdminDetail() && strings.Contains(e.Detail, words) {
			r.t.Errorf("everybody who reads the host reads %q: %s", words, e.Detail)
		}
	}
	return cv, e.Detail
}

// othersStay is the line about what a load in place replaces.
const othersStay = "  tables that the dump holds get its indexes, triggers, policies and other parts, and lose those made since; " +
	"tables, functions and other objects that it does not hold stay as they are"

// rightsStay is the line about who may use the tables that such a load makes.
const rightsStay = "  the users database shop has now keep their rights on the tables of its schema public, and get none back that they do not have now"

func TestPlanLoadsAsOwners(t *testing.T) {
	const from = "snapshot 00000000 of 2026-12-06T11:00:00Z"
	alone := holding("1259 TABLE public orders app")
	mine := onPG(func(p *pgFake) { p.facts.Owners = []string{"app"} })
	const pre = "+ a pre-restore snapshot of what is overwritten, kept 30 days, to restore back from"
	const wait = "  applications that use database shop wait until the load ends; stop them first: the load is given up when one of them holds it up for 2 minutes, or when both wait for each other"
	const early = "  applications that use database shop can open it before its data is there; stop them first: the load is given up when one of them holds it up for 2 minutes"
	for _, tt := range []struct {
		name   string
		in     RestoreInplaceInput
		change []func(r *dbRig)
		want   []string
	}{
		{"in place", overShop, nil, []string{
			"~ database shop of instance pg1 is overwritten with its state in " + from,
			"  users app and web load the dump, in one transaction: when a statement fails, nothing is changed",
			"  while it loads, code in the dump can use the rights of each of them: app, web",
			othersStay, rightsStay, wait, pre,
		}},
		{"in place, of one user", overShop, []func(*dbRig){alone, mine}, []string{
			"~ database shop of instance pg1 is overwritten with its state in " + from,
			"  user app loads the dump, in one transaction: when a statement fails, nothing is changed",
			othersStay, rightsStay, wait, pre,
		}},
		{"into a new database", intoCopy, nil, []string{
			"+ database shop_copy is created in instance pg1 and loaded from the dump of shop in " + from,
			"  database shop is not touched",
			"  users app and web load the dump, statement by statement: what fails is named, and the rest stays",
			"  while it loads, code in the dump can use the rights of each of them: app, web",
			"  it belongs to app, and web may open it and create in it; nobody else can: add a new user for it on the Databases tab",
		}},
		{"into a new database, of one user", intoCopy, []func(*dbRig){alone}, []string{
			"+ database shop_copy is created in instance pg1 and loaded from the dump of shop in " + from,
			"  database shop is not touched",
			"  user app loads the dump, statement by statement: what fails is named, and the rest stays",
			"  it belongs to app; nobody else can open it: add a new user for it on the Databases tab",
		}},
		{"a database the instance no longer has", overShop, []func(*dbRig){func(r *dbRig) { r.inst.names["darkpanel-db-pg1"] = []string{"other"} }}, []string{
			"+ database shop, which instance pg1 does not have, is created and loaded from " + from,
			"  users app and web load the dump, statement by statement: what fails is named, and the rest stays",
			"  while it loads, code in the dump can use the rights of each of them: app, web",
			"  it belongs to app, and web may open it and create in it; nobody else can: add a new user for it on the Databases tab", early,
		}},
		{"the same, with users who own nothing in it", overShop, []func(*dbRig){holding("1259 TABLE public orders app", "0 ACL - DATABASE shop app"), onPG(func(p *pgFake) {
			p.names = "REVOKE ALL ON DATABASE shop FROM PUBLIC;\nGRANT ALL ON DATABASE shop TO web;\nGRANT CONNECT ON DATABASE shop TO reader;\n"
			p.f.names["darkpanel-db-pg1"] = []string{"other"}
		})}, []string{
			"+ database shop, which instance pg1 does not have, is created and loaded from " + from,
			"  user app loads the dump, statement by statement: what fails is named, and the rest stays",
			"  it belongs to app, and web may open it and create in it, and reader may open it as before; nobody else can: add a new user for it on the Databases tab", early,
		}},
		{"the same of an unconfirmed dump, which needs a new name", RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "database", NewName: "shop"},
			[]func(*dbRig){func(r *dbRig) {
				r.inst.names["darkpanel-db-pg1"] = []string{"other"}
				r.exec(`DELETE FROM backups_runs`)
			}}, []string{
				"+ database shop is created in instance pg1 and loaded from the dump of shop in " + from,
				"  users app and web load the dump, statement by statement: what fails is named, and the rest stays",
				"  while it loads, code in the dump can use the rights of each of them: app, web",
				"  it belongs to app, and web may open it and create in it; nobody else can: add a new user for it on the Databases tab", early,
				"  this host has no record that the dump finished; if it was cut short, the new database holds only a part, and the change says so",
			}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newPGRig(t, tt.change...)
			got := r.lines(tt.in)
			if !slices.Equal(got, tt.want) {
				t.Errorf("the plan is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
			if did := r.inst.pg.done(false); len(did) != 0 || len(r.changing()) != 0 {
				t.Errorf("planning did %q and ran %q", did, r.changing())
			}
		})
	}
}

// Every line stands in its case and in no other: the plan of a case has the
// lines of the plain one and, beside or in place of some, its own.
func TestPlanLines(t *testing.T) {
	// The dump tells that worker could create in its database and reader open it.
	openedBefore := func(r *dbRig) {
		holding("1259 TABLE public orders app", "1259 TABLE public carts web", "0 ACL - DATABASE shop app")(r)
		r.inst.pg.set(func(p *pgFake) {
			p.names = "REVOKE CONNECT,TEMPORARY ON DATABASE shop FROM PUBLIC;\nGRANT ALL ON DATABASE shop TO worker;\nGRANT CONNECT ON DATABASE shop TO reader;\n"
			p.facts.Users = append(slices.Clone(p.facts.Users[:4]), databases.LoadUser{Name: "reader", Plain: true}, databases.LoadUser{Name: "worker", Plain: true})
		})
	}
	const letIn = `: to let %s in, run GRANT CONNECT, as the user page shows under "Letting users into a restored database"`
	size := func(bytes int64) func(r *dbRig) {
		return func(r *dbRig) { r.fake.snap["summary"] = map[string]any{"total_bytes_processed": bytes} }
	}
	free := func(bytes uint64) func(r *dbRig) {
		return func(r *dbRig) { r.hostFree = func(string) uint64 { return bytes } }
	}
	facts := func(change func(f *databases.LoadFacts)) func(r *dbRig) {
		return onPG(func(p *pgFake) { change(&p.facts) })
	}
	for _, tt := range []struct {
		name   string
		in     RestoreInplaceInput
		change []func(r *dbRig)
		want   []string // what the plan has beyond the plain one
		less   []string // what it lacks of that
	}{
		{"partitions go", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) {
			f.Partitions = map[string][]string{"public orders": {"public orders_dec22", "public orders_dec23"}}
		})}, []string{
			"- partitions that the dump does not hold are deleted with their rows, because it holds their table: public.orders_dec22, public.orders_dec23",
			othersStay + ", except these partitions",
		}, []string{othersStay}},
		{"a transaction is open", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) { f.Open = 1 })}, []string{"  1 transaction is open in database shop now"}, nil},
		{"transactions are open", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) { f.Open = 2 })}, []string{"  2 transactions are open in database shop now"}, nil},
		{"something stays", overShop, []func(*dbRig){
			holding("1259 TABLE public orders app", "1259 TABLE public carts web", "3079 EXTENSION - pgcrypto ", "2615 SCHEMA - sales app"),
			facts(func(f *databases.LoadFacts) {
				f.Extensions = append(f.Extensions, "pgcrypto")
				f.Schemas = append(f.Schemas, databases.LoadSchema{Name: "sales", Owner: "app"})
			}),
		}, []string{"  the database keeps what it has of these: extension pgcrypto, schema sales"}, nil},
		{"public is missing", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) { f.Schemas = f.Schemas[1:] })},
			[]string{"+ schema public, which database shop lacks, is made first and stays"}, nil},
		{"one right is left out", overShop, []func(*dbRig){holding("1259 TABLE public orders app", "1259 TABLE public carts web", "0 COMMENT - EXTENSION pgcrypto postgres")},
			[]string{"  1 right or comment is left out: it belongs to the superuser, or to users who own nothing here"}, nil},
		{"rights are left out", overShop, []func(*dbRig){
			holding("1259 TABLE public orders app", "1259 TABLE public carts web", "0 COMMENT - EXTENSION pgcrypto postgres", "826 DEFAULT ACL public DEFAULT PRIVILEGES FOR TABLES postgres"),
		}, []string{"  2 rights and comments are left out: they belong to the superuser, or to users who own nothing here"}, nil},
		{"a table that was made again", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) {
			f.Relations = map[string]databases.LoadRelation{"public orders": {Kind: "r", Owner: "app", OID: 99}, "public carts": {Kind: "r", Owner: "web"}}
		})}, []string{"  tables that were made again since the dump are closed again to the users to whom it closes them: public.orders"}, nil},
		{"an instance that is newer than the dump", overShop, []func(*dbRig){func(r *dbRig) {
			r.exec(`UPDATE databases_instances SET created_at = ? WHERE name = 'pg1'`, agentT0.Add(-time.Minute).Format(timeFormat))
		}}, []string{"  tables that were made again since the dump are closed again to the users to whom it closes them: public.carts, public.orders"}, nil},
		{"users whom the database does not let in", overShop, []func(*dbRig){openedBefore},
			[]string{"  reader and worker could open the database that was dumped and may not open database shop now" + fmt.Sprintf(letIn, "them")}, nil},
		{"users who could open it before, in a copy", intoCopy, []func(*dbRig){openedBefore}, []string{
			"  it belongs to app, and web and worker may open it and create in it; nobody else can: add a new user for it on the Databases tab",
			"  reader could open the database that was dumped and may not open database shop_copy" + fmt.Sprintf(letIn, "that user"),
		}, []string{"  it belongs to app, and web may open it and create in it; nobody else can: add a new user for it on the Databases tab"}},
		{"tables that the superuser owns now", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) {
			f.Users = append(f.Users, databases.LoadUser{Name: "dba"})
			f.Relations = map[string]databases.LoadRelation{"public orders": {Kind: "r", Owner: "postgres"}, "public carts": {Kind: "r", Owner: "dba"}}
		})}, []string{"~ tables that belong to dba and postgres now go to their owner in the dump: public.carts (web), public.orders (app)"}, nil},
		{"tables that another ordinary user owns now", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) {
			f.Relations = map[string]databases.LoadRelation{"public orders": {Kind: "r", Owner: "web"}, "public carts": {Kind: "r", Owner: "app"}}
		})}, nil, nil},
		{"the superuser owns something now", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) { f.Owners = append(f.Owners, "postgres") })},
			[]string{"  database shop holds objects of postgres now, so going back to its present state will need superuser rights"}, nil},
		{"PostgreSQL 15 and a user made with NOINHERIT", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) { f.NoInherit = []string{"reader", "web"} })},
			[]string{"  PostgreSQL 15 lets web not create where the others may, so the load can fail, or leave objects of that user with the database's owner: " +
				"to rule that out, run ALTER ROLE … INHERIT for it first"}, nil},
		{"locks above the sure number", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) { f.Sessions = 1 }), holding("1259 TABLE public orders app", "1259 TABLE public carts web",
			"1259 SEQUENCE public s1 app", "1259 SEQUENCE public s2 app", "1259 SEQUENCE public s3 app", "1259 SEQUENCE public s4 app", "1259 SEQUENCE public s5 app", "1259 SEQUENCE public s6 app")},
			[]string{`  the load takes about 100 locks and the instance is sure of 64; when they run out, nothing is changed. To be sure, raise max_locks_per_transaction to 128 first, as the user page shows under "Restoring large databases"`}, nil},
		{"too little room", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) { f.Bytes = 1844 << 20 }), free(1126 << 20)},
			[]string{"  the load needs about 3,380 MiB on the instance's disk, which has 1,126 MiB free; it is refused unless there is room by then"}, nil},
		{"room that may not do", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) { f.Bytes = 10 << 20 }), size(1800 << 20), free(4100 << 20)},
			[]string{"  the dump has 1,800 MiB and may need five times that on the instance's disk, which has 4,100 MiB free; the restore stops when less than 512 MiB are left there"}, nil},
		{"room that does", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) { f.Bytes = 10 << 20 }), size(1800 << 20), free(5*1800<<20 + loadReserve)}, nil, nil},
		{"little room for a database that is there", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) { f.Bytes = 1800 << 20 }), size(1800 << 20), free(1800<<20 + loadReserve)}, nil, nil},
		{"an earlier restore left its user", overShop, []func(*dbRig){facts(func(f *databases.LoadFacts) { f.Left = []string{oldLoader} })},
			[]string{"  the temporary user " + oldLoader + " of an earlier restore is removed first, if that works"}, nil},
		{"an unconfirmed dump", intoCopy, []func(*dbRig){func(r *dbRig) { r.exec(`DELETE FROM backups_runs`) }},
			[]string{"  this host has no record that the dump finished; if it was cut short, the new database holds only a part, and the change says so"}, nil},
		{"an extension its image does not offer", intoCopy, []func(*dbRig){holding("1259 TABLE public orders app", "1259 TABLE public carts web", "3079 EXTENSION - adminpack ")},
			[]string{"  the image of instance pg1 does not offer extension adminpack; what needs it will be missing"}, nil},
		{"the superuser's rights", asSuperuser(overShop), []func(*dbRig){holding("1259 TABLE public orders app", "1259 TABLE public carts web", "1259 TABLE public audit postgres")}, []string{
			"  the superuser loads the dump, in one transaction: when a statement fails, database shop is not changed",
			"~ every statement of the dump runs as the superuser of instance pg1: whoever made the dump, or owned something in the database, can take over the instance with its 2 databases and run programs in its container",
		}, []string{
			"  users app and web load the dump, in one transaction: when a statement fails, nothing is changed",
			"  while it loads, code in the dump can use the rights of each of them: app, web",
		}},
		{"the superuser's rights for a new database", asSuperuser(intoCopy), []func(*dbRig){holding("1259 TABLE public orders postgres")}, []string{
			"  the superuser loads the dump, statement by statement: what fails is named, and the rest stays",
			"~ every statement of the dump runs as the superuser of instance pg1: whoever made the dump, or owned something in the database, can take over the instance with its 2 databases and run programs in its container",
			"  it belongs to the superuser; nobody else can open it: add a new user for it on the Databases tab",
		}, []string{
			"  users app and web load the dump, statement by statement: what fails is named, and the rest stays",
			"  while it loads, code in the dump can use the rights of each of them: app, web",
			"  it belongs to app, and web may open it and create in it; nobody else can: add a new user for it on the Databases tab",
		}},
		{"the superuser's rights without need", asSuperuser(overShop), nil, []string{
			"  the superuser loads the dump, in one transaction: when a statement fails, database shop is not changed",
			"~ every statement of the dump runs as the superuser of instance pg1: whoever made the dump, or owned something in the database, can take over the instance with its 2 databases and run programs in its container",
			"  users app and web could load this dump without these rights",
		}, []string{
			"  users app and web load the dump, in one transaction: when a statement fails, nothing is changed",
			"  while it loads, code in the dump can use the rights of each of them: app, web",
		}},
		{"the superuser's rights after a refusal", asSuperuser(overShop), []func(*dbRig){func(r *dbRig) {
			r.exec(`INSERT INTO backups_restores (id, change_id, kind, snapshot, target, refused, created_at) VALUES ('C0', 'C0', 'database', ?, 'pg1/shop', 'permission denied', '')`, snapID(0))
		}}, []string{
			"  the superuser loads the dump, in one transaction: when a statement fails, database shop is not changed",
			"~ every statement of the dump runs as the superuser of instance pg1: whoever made the dump, or owned something in the database, can take over the instance with its 2 databases and run programs in its container",
		}, []string{
			"  users app and web load the dump, in one transaction: when a statement fails, nothing is changed",
			"  while it loads, code in the dump can use the rights of each of them: app, web",
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			plain := tt.in
			plain.Superuser = false
			was, is := newPGRig(t).lines(plain), newPGRig(t, tt.change...).lines(tt.in)
			more := slices.DeleteFunc(slices.Clone(is), func(l string) bool { return slices.Contains(was, l) })
			less := slices.DeleteFunc(slices.Clone(was), func(l string) bool { return slices.Contains(is, l) })
			if !slices.Equal(more, tt.want) || !slices.Equal(less, tt.less) {
				t.Errorf("beyond the plain plan it says\n%s\nand it lacks\n%s\nwant\n%s\nand to lack\n%s",
					strings.Join(more, "\n"), strings.Join(less, "\n"), strings.Join(tt.want, "\n"), strings.Join(tt.less, "\n"))
			}
		})
	}
}

func TestPlanNeedsSuperuser(t *testing.T) {
	entries := []string{"1259 TABLE public orders app", "3466 EVENT TRIGGER - audit_ddl postgres"}
	for i := range 24 {
		entries = append(entries, fmt.Sprintf("1259 TABLE public t%d%s postgres", i, strings.Repeat("x", 250*(i%2))))
	}
	for _, in := range []RestoreInplaceInput{overShop, intoCopy} {
		r := newPGRig(t, holding(entries...))
		_, err := r.planRestore("inplace", in)
		e := errcode.From(err)
		if err == nil || e.Code != errcode.BackupsSuperuserNeeded || e.Detail != "25 objects of this dump need the superuser's rights, so nothing was changed" {
			t.Fatalf("plan error %v, want %s that counts 25 objects", err, errcode.BackupsSuperuserNeeded)
		}
		if len(e.Fields) != 21 || e.Fields[0].Message != "EVENT TRIGGER audit_ddl: only the superuser can create it" || e.Fields[1].Message != "TABLE public.t0: belongs to postgres" ||
			len(e.Fields[2].Message) != maxToldText || e.Fields[20].Message != "and 5 more" || slices.ContainsFunc(e.Fields, func(f errcode.FieldError) bool { return f.Path != "/superuser" }) {
			t.Errorf("the refusal names %+v, want 20 items of at most %d bytes at /superuser and that there are 5 more", e.Fields, maxToldText)
		}
		var plans int
		if err := r.db.Read().QueryRow(`SELECT count(*) FROM core_plans`).Scan(&plans); err != nil || plans != 0 {
			t.Errorf("%d plans are stored (%v), want none", plans, err)
		}
		if did := r.inst.pg.done(false); len(did) != 0 || len(r.changing()) != 0 {
			t.Errorf("the refused plan did %q and ran %q", did, r.changing())
		}
		if len(r.lines(asSuperuser(in))) == 0 {
			t.Error("with superuser rights the plan is empty")
		}
	}
	r := newPGRig(t, holding("1259 TABLE public orders app", "1259 TABLE public audit postgres"))
	if _, err := r.planRestore("inplace", overShop); errcode.From(err).Detail != "1 object of this dump needs the superuser's rights, so nothing was changed" {
		t.Errorf("plan error %v, want one object", err)
	}
}

func TestPlanLoadRefused(t *testing.T) {
	const byHand = ": restore a copy and load it by hand, as the user page shows"
	table := "1259 TABLE public orders app"
	names := func(text string) func(r *dbRig) { return onPG(func(p *pgFake) { p.names = text }) }
	ends := func(stderr string) func(r *dbRig) { return onPG(func(p *pgFake) { p.listErr = stderr }) }
	gone := onPG(func(p *pgFake) {
		p.facts.Relations = map[string]databases.LoadRelation{"public orders": {Kind: "r", Columns: []string{"id"}}}
	})
	for _, tt := range []struct {
		name     string
		change   []func(r *dbRig)
		says     string // the whole text, in place
		new      string // the same for a new database, "" when that is not refused
		superNew bool   // with superuser rights a new database is refused with the same words
	}{
		{"an owner the instance lacks", []func(*dbRig){holding(table, "1259 TABLE public a bi")},
			"instance pg1 has no user bi, to whom the dump gives objects or rights: create it, or restore the instance's users and grants first", "=", true},
		{"users in rights and policies", []func(*dbRig){holding(table, "0 ACL public TABLE orders app", "3256 POLICY public orders p app"),
			names("GRANT SELECT ON TABLE public.orders TO bi;\nCREATE POLICY p ON public.orders TO old_reader USING (true);\n")},
			"instance pg1 has no user bi, old_reader, to whom the dump gives objects or rights: create them, or restore the instance's users and grants first", "=", true},
		{"an extension its image lacks", []func(*dbRig){holding(table, "3079 EXTENSION - adminpack ")},
			"the image of instance pg1 does not offer extension adminpack, which the dump needs: restore it into a new database, which then lacks only what needs the extension", "", false},
		{"a user and an extension", []func(*dbRig){holding(table, "1259 TABLE public a bi", "3079 EXTENSION - adminpack ")},
			"instance pg1 has no user bi, to whom the dump gives objects or rights: create it, or restore the instance's users and grants first; " +
				"the image of instance pg1 does not offer extension adminpack, which the dump needs: restore it into a new database, which then lacks only what needs the extension",
			"instance pg1 has no user bi, to whom the dump gives objects or rights: create it, or restore the instance's users and grants first", true},
		{"a newer release", []func(*dbRig){ends("pg_restore: error: unsupported version (1.99) in file header\n")},
			`the dump was written by a newer PostgreSQL than instance pg1 runs (17): restore a copy and load it into an instance of that release, as the user page shows under "Loading a dump by hand"`, "=", true},
		{"a dump that was cut short", []func(*dbRig){ends("pg_restore: error: could not read from input file: end of file\n"), onPG(func(p *pgFake) { p.reads = 1 << 20 })},
			"the dump cannot be read: it was cut short or is no dump of PostgreSQL; choose the snapshot before it", "=", true},
		{"a dump that pg_restore says nothing of", []func(*dbRig){ends("noise\n")},
			"the dump cannot be read: it was cut short or is no dump of PostgreSQL; choose the snapshot before it", "=", true},
		{"a list in another form", []func(*dbRig){onPG(func(p *pgFake) { p.list = "what is this\n" })}, "the list of this dump cannot be read" + byHand, "=", true},
		{"a list that is too long", []func(*dbRig){onPG(func(p *pgFake) { p.list += strings.Repeat("; comment\n", databases.MaxDumpText/10) })},
			"the list of this dump is longer than Darkpanel reads" + byHand, "=", true},
		{"rights and policies that are too long", []func(*dbRig){holding(table, "0 ACL public TABLE orders app"), names(strings.Repeat("-- comment\n", databases.MaxDumpText/10))},
			"the list of this dump is longer than Darkpanel reads" + byHand, "=", true},
		{"an owner that two users fit", []func(*dbRig){holding("1259 TABLE public a old web"), onPG(func(p *pgFake) {
			p.facts.Users = append(p.facts.Users, databases.LoadUser{Name: "old web", Plain: true})
		})}, "the list of this dump names an owner that two users fit" + byHand, "=", true},
		{"nothing but rights", []func(*dbRig){holding("0 ACL - SCHEMA public pg_database_owner", "826 DEFAULT ACL public DEFAULT PRIVILEGES FOR TABLES app")},
			"the dump holds no tables or other objects, so there is nothing to restore", "=", true},
		{"a database that has changed", []func(*dbRig){holding(table, "2604 DEFAULT public orders no app", "1259 VIEW public carts app"), gone, onPG(func(p *pgFake) {
			p.facts.Relations["public carts"] = databases.LoadRelation{Kind: "r"}
		})}, "database shop has to be changed before this dump can be loaded over it: give table public.orders its column no back; " +
			"rename or drop table public.carts, which the dump holds as a view. A restore into a new database needs none of this", "", false},
		{"no room for the ids in the container", []func(*dbRig){holding(table, "0 ACL public TABLE orders app"), onPG(func(p *pgFake) {
			p.fails["names"] = &failing{-1, "pg_restore: error: could not write the list of entries to /tmp/tmp.x\n"}
		})}, "the instance's pg_restore cannot read the rights that the dump gives: could not write the list of entries to /tmp/tmp.x", "=", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, c := range []struct {
				in   RestoreInplaceInput
				says string
			}{{overShop, tt.says}, {asSuperuser(overShop), tt.says}, {intoCopy, tt.new}, {asSuperuser(intoCopy), tt.new}} {
				if c.says == "=" {
					c.says = tt.says
				}
				r := newPGRig(t, tt.change...)
				_, err := r.planRestore("inplace", c.in)
				switch e := errcode.From(err); {
				case c.says == "" && err != nil:
					t.Errorf("%+v: %v, want no refusal", c.in, err)
				case c.says != "" && (err == nil || e.Code != errcode.BackupsLoadRefused || e.Detail != c.says):
					t.Errorf("%+v: %v\nwant %s that says\n%s", c.in, err, errcode.BackupsLoadRefused, c.says)
				}
				if did := r.inst.pg.done(false); len(did) != 0 || len(r.changing()) != 0 {
					t.Errorf("the plan did %q and ran %q", did, r.changing())
				}
			}
		})
	}
	// The connection limit does not hold the superuser.
	r := newPGRig(t, onPG(func(p *pgFake) { p.facts.Full = true }))
	if _, err := r.planRestore("inplace", overShop); errcode.From(err).Code != errcode.BackupsLoadRefused || !strings.Contains(err.Error(), "raise the connection limit") {
		t.Errorf("a database that lets nobody in: %v, want %s", err, errcode.BackupsLoadRefused)
	}
	r.lines(asSuperuser(overShop))
}

// Whoever owns a database can close it to connections. Its instance runs all
// the same.
func TestPlanInstanceRefuses(t *testing.T) {
	const closed = `psql: error: connection to server on socket "/var/run/postgresql/.s.PGSQL.5432" failed: FATAL:  database "shop" is not currently accepting connections`
	r := newPGRig(t, onPG(func(p *pgFake) { p.fails["facts shop"] = &failing{-1, closed} }))
	_, err := r.planRestore("inplace", overShop)
	if e := errcode.From(err); e.Code != errcode.DatabasesEngineRefused || e.Detail != "instance pg1 refused to answer about database shop, so nothing was restored: a statement in darkpanel-db-pg1 failed with exit status 3: "+closed {
		t.Errorf("a closed database: %v", err)
	}
	reset := errors.New("dockerapi: POST /exec/start: connection reset by peer")
	withRights := holding("1259 TABLE public orders app", "0 ACL public TABLE orders app")
	for name, tt := range map[string]struct {
		change func(r *dbRig)
		says   string // after what is said of each
	}{
		"an instance that is down":              {func(r *dbRig) { r.inst.down = errors.New("container darkpanel-db-pg1 is not running") }, "container darkpanel-db-pg1 is not running"},
		"one that goes while it reads the list": {onPG(func(p *pgFake) { p.breaks["list"] = reset }), "connection reset by peer"},
		"one that goes while it reads rights":   {onPG(func(p *pgFake) { p.breaks["names"] = reset }), "connection reset by peer"},
	} {
		_, err := newPGRig(t, withRights, tt.change).planRestore("inplace", overShop)
		if e := errcode.From(err); e.Code != errcode.Unavailable || !strings.HasPrefix(e.Detail, "database instance pg1 does not answer, so nothing was restored; start it and try again: ") ||
			!strings.HasSuffix(e.Detail, tt.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	r = newPGRig(t, onPG(func(p *pgFake) { p.listErr, p.listExit = "Killed\n", 137 }))
	if _, err := r.planRestore("inplace", overShop); errcode.From(err).Code != errcode.Unavailable || errcode.From(err).Detail != "pg_restore in darkpanel-db-pg1 exited 137" {
		t.Errorf("a pg_restore that was killed: %v", err)
	}
}

// A database of a name that Darkpanel gives to none can be restored over, and
// into a new one, but not made again.
func TestPlanNameThatIsGone(t *testing.T) {
	r := newDBRig(t)
	r.dumpSnapshot("pg1", "My.App", "/pg1/My.App.pgdump", true)
	_, err := r.planRestore("inplace", overShop)
	if e := errcode.From(err); err == nil || e.Code != errcode.InvalidInput || len(e.Fields) != 1 || e.Fields[0].Path != "/snapshot" {
		t.Errorf("a plan that makes My.App: %v, want it refused at /snapshot", err)
	}
	r.lines(intoCopy)
	r.inst.names["darkpanel-db-pg1"] = []string{"My.App"}
	r.lines(overShop)
}

func TestPlanSuperuserInput(t *testing.T) {
	for name, tt := range map[string]struct {
		in     RestoreInplaceInput
		change func(r *dbRig)
	}{
		"files":   {RestoreInplaceInput{Kind: "files"}, func(r *dbRig) { r.fake.snap = resticSnap(0, agentT0, "darkpanel", "plan:nightly", "kind:files") }},
		"volume":  {RestoreInplaceInput{Kind: "volume"}, func(r *dbRig) { r.volumeSnapshot(pgdataPath) }},
		"globals": {RestoreInplaceInput{Kind: "globals"}, func(r *dbRig) { r.dumpSnapshot("pg1", "", "/pg1/globals.sql", true) }},
		"MySQL":   {RestoreInplaceInput{Kind: "database"}, func(r *dbRig) { r.dumpSnapshot("my1", "shop", "/my1/shop.sql", true) }},
	} {
		r := newDBRig(t)
		tt.change(r)
		tt.in.Repo, tt.in.Snapshot, tt.in.Superuser = "D1", snapID(0), true
		_, err := r.planRestore("inplace", tt.in)
		if e := errcode.From(err); err == nil || e.Code != errcode.InvalidInput || len(e.Fields) != 1 || e.Fields[0].Path != "/superuser" || e.Fields[0].Message != onlyPostgres {
			t.Errorf("%s: %v, want invalid_input at /superuser", name, err)
		}
	}
}

// A dump of 400 MB is planned after its start was read. The rest is as far
// away as the destination.
func TestPlanReadsTheStart(t *testing.T) {
	var written, stopped atomic.Int64
	r := newPGRig(t, holding("1259 TABLE public orders app", "0 ACL public TABLE orders app"), onPG(func(p *pgFake) { p.reads = 1 << 20 }))
	r.fake.dump = func(cmd core.Cmd, stdout io.Writer) error {
		if want := []string{"dump", "--no-lock", snapID(0), "/pg1/shop.pgdump"}; !slices.Equal(resticArgs(cmd), want) {
			t.Errorf("restic %q, want %q", resticArgs(cmd), want)
		}
		chunk := make([]byte, 1<<20)
		for range 400 {
			n, err := stdout.Write(chunk)
			written.Add(int64(n))
			if err != nil {
				stopped.Add(1)
				return fmt.Errorf("platform: restic: %w", err)
			}
		}
		return nil
	}
	r.lines(overShop)
	if n := written.Load(); n < 1<<20 || n >= maxDumpHead || stopped.Load() != 1 {
		t.Errorf("%d bytes of the dump were read and restic was stopped %d times, want less than %d and once", n, stopped.Load(), maxDumpHead)
	}
	if got := r.inst.pg.done(true); !slices.Equal(got, []string{"exists shop", "facts shop", "list", "names", "names"}) {
		t.Errorf("the plan asked %q, want the rights read before the choice and what it takes after", got)
	}
	for _, reads := range []string{"list", "names"} {
		if has := r.inst.pg.budget[reads]; has <= 0 || has > dumpHeadTimeout {
			t.Errorf("the %s of a dump that does not come have %s, want at most %s", reads, has, dumpHeadTimeout)
		}
	}
	allowedByRules(t, r.fake.calls)

	// The list does not end within what a restore reads.
	r.inst.pg.set(func(p *pgFake) { p.reads = maxDumpHead + 1 })
	if _, err := r.planRestore("inplace", overShop); errcode.From(err).Code != errcode.BackupsLoadRefused || !strings.Contains(err.Error(), "longer than Darkpanel reads") {
		t.Errorf("a dump whose list does not end: %v, want %s", err, errcode.BackupsLoadRefused)
	}

	// Each new try would take as long.
	r.fake.dump = func(core.Cmd, io.Writer) error { return fmt.Errorf("platform: restic: %w", context.DeadlineExceeded) }
	if _, err := r.planRestore("inplace", overShop); errcode.From(err).Code != errcode.BackupsLoadRefused || errcode.From(err).Detail !=
		"the start of this dump, which holds its list, did not arrive from the destination within 2 minutes: restore a copy and load it by hand, as the user page shows" {
		t.Errorf("a dump from a destination that is too slow: %v, want %s", err, errcode.BackupsLoadRefused)
	}

	// What restic says counts, not what pg_restore makes of its silence.
	r.fake.dump = func(core.Cmd, io.Writer) error {
		return &platform.StreamExit{Code: 1, Stderr: "Fatal: pack file is damaged\n"}
	}
	if _, err := r.planRestore("inplace", overShop); !strings.Contains(err.Error(), "restic could not read the start of the dump: Fatal: pack file is damaged") {
		t.Errorf("a dump that restic cannot read: %v", err)
	}
}

// A dump that ends before pg_restore has all it needs for the list, as a small
// one does, is read to its end.
func TestPlanReadsASmallDump(t *testing.T) {
	r := newPGRig(t, onPG(func(p *pgFake) { p.reads = 1 << 20 }))
	r.lines(overShop)
}

// Whoever owns a database can mark it as a template, which hides it from the
// list that backups are made from.
func TestPlanTemplateExists(t *testing.T) {
	template := func(r *dbRig) {
		r.inst.names["darkpanel-db-pg1"] = []string{"other"}
		r.inst.pg.templates = []string{"shop"}
	}
	r := newPGRig(t, template)
	if _, out := r.restored(overShop); out.PreRestoreSnapshot != preRestoreID || !slices.Contains(r.inst.pg.done(false), "load shop as LOADER in place") {
		t.Errorf("output %+v after %q, want a pre-restore dump and a load in place", out, r.inst.pg.done(false))
	}
	r = newPGRig(t, template, func(r *dbRig) { r.exec(`DELETE FROM backups_runs`) })
	in := overShop
	in.NewName = "shop"
	if _, err := r.planRestore("inplace", in); errcode.From(err).Code != errcode.InvalidInput || !strings.Contains(err.Error(), "already has a database shop") {
		t.Errorf("a new database of that name: %v, want %s", err, errcode.InvalidInput)
	}
}

func TestRestoreSteps(t *testing.T) {
	withViews := []string{"1259 TABLE public orders app", "1259 TABLE public carts web", "0 TABLE DATA public orders app", "1259 MATERIALIZED VIEW public mv app",
		"0 MATERIALIZED VIEW DATA public mv app"}
	for _, tt := range []struct {
		name   string
		in     RestoreInplaceInput
		change []func(r *dbRig)
		want   []string
	}{
		{"in place", overShop, []func(*dbRig){holding(withViews...)}, []string{
			"exists shop", "facts shop", "list", "dump shop", "rights shop", `user LOADER of ["app","web"]`, "load shop as LOADER in place", "give back none in shop", "views shop", "remove LOADER"}},
		{"in place, without public", overShop, []func(*dbRig){onPG(func(p *pgFake) { p.facts.Schemas = p.facts.Schemas[1:] })}, []string{
			"exists shop", "facts shop", "list", "dump shop", "rights shop", "public shop", `user LOADER of ["app","web"]`, "load shop as LOADER in place", "give back none in shop", "remove LOADER"}},
		{"in place, with a user of an earlier restore", overShop, []func(*dbRig){onPG(func(p *pgFake) { p.facts.Left = []string{oldLoader} })}, []string{
			"exists shop", "facts shop", "list", "remove " + oldLoader, "dump shop", "rights shop", `user LOADER of ["app","web"]`, "load shop as LOADER in place", "give back none in shop", "remove LOADER"}},
		{"in place, with one that the dump names", overShop, []func(*dbRig){holding("1259 TABLE public orders app", "1259 TABLE public its_own "+oldLoader)}, []string{
			"exists shop", "facts shop", "list", "dump shop", "rights shop", `user ` + oldLoader + ` of ["app","web"]`, `user LOADER of ["app","web","` + oldLoader + `"]`, "load shop as LOADER in place",
			"give back none in shop", "remove LOADER", "remove " + oldLoader}},
		{"a database that is gone", overShop, []func(*dbRig){holding("1259 TABLE public orders app", "0 ACL - DATABASE shop app"), onPG(func(p *pgFake) {
			p.names = "REVOKE ALL ON DATABASE shop FROM PUBLIC;\nGRANT ALL ON DATABASE shop TO web;\nGRANT CONNECT ON DATABASE shop TO reader;\n" +
				"ALTER DEFAULT PRIVILEGES FOR ROLE web IN SCHEMA public GRANT SELECT,INSERT ON TABLES TO app;\nALTER DEFAULT PRIVILEGES FOR ROLE app IN SCHEMA public GRANT SELECT ON TABLES TO web;\n"
			p.f.names["darkpanel-db-pg1"] = []string{"other"}
		})}, []string{"exists shop", "facts shop", "list", "names", `create shop of app for ["web"], open to ["reader"]`, "rights shop", `user LOADER of ["app"]`, "load shop as LOADER",
			`later in shop: ALTER DEFAULT PRIVILEGES FOR ROLE "web" IN SCHEMA "public" GRANT SELECT , INSERT ON TABLES TO "app"`, "remove LOADER"}},
		{"into a new database", intoCopy, []func(*dbRig){holding(withViews...)}, []string{
			"exists shop_copy", "facts shop_copy", "list", `create shop_copy of app for ["web"]`, "rights shop_copy", `user LOADER of ["app","web"]`, "load shop_copy as LOADER", "views shop_copy", "remove LOADER"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newPGRig(t, tt.change...)
			var during string
			r.inst.pg.onDo = func(what string) {
				if strings.HasPrefix(what, "load ") {
					var superuser int
					if err := r.db.Read().QueryRow(`SELECT outcome || load_xid, superuser FROM backups_restores`).Scan(&during, &superuser); err != nil || superuser != 0 {
						t.Errorf("the record of the load: superuser %d, %v", superuser, err)
					}
				}
			}
			pv, err := r.planRestore("inplace", tt.in)
			if err != nil {
				t.Fatal(err)
			}
			r.inst.pg.set(func(p *pgFake) { p.did = nil })
			cv, err := r.eng.Apply(context.Background(), agentAdmin, pv.PlanID, core.ApplyOptions{Confirmation: pv.Confirmation})
			if err != nil {
				t.Fatal(err)
			}
			if cv = r.until(cv.ID, ended); cv.State != core.StateCompleted {
				t.Fatalf("change %s: %+v", cv.State, cv.Error)
			}
			// The engine plans again before the change begins.
			got := r.inst.pg.done(true)
			asks := func(what string) bool { return strings.HasPrefix(what, "exists ") }
			got = got[1+slices.IndexFunc(got, asks):]
			got = got[slices.IndexFunc(got, asks):]
			if !slices.Equal(got, tt.want) {
				t.Errorf("the restore did\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
			if during != restoreLoading {
				t.Errorf("during the load the record says %q, want %s", during, restoreLoading)
			}
			loader := databases.LoaderName(cv.ID)
			load := r.inst.pg.calls()[0]
			if load.user != loader || load.loader != loader || load.dump != "file /pg1/shop.pgdump" || load.readErr != nil {
				t.Errorf("the load is %+v, want one as %s of the whole dump", load, loader)
			}
			if views := r.inst.pg.calls()[1:]; len(views) == 1 {
				if v := views[0]; v.user != loader || v.inPlace || !slices.Equal(v.ids, []int{5}) || v.dump != "file" {
					t.Errorf("the views are filled by %+v, want the entry 5 from the start of the dump, which is 4 bytes long", v)
				}
				if !slices.Equal(load.ids, []int{1, 2, 3, 4}) {
					t.Errorf("the load takes %v, want all but the view's rows", load.ids)
				}
			}
			allowedByRules(t, r.fake.calls)
			if n := len(r.fake.held); r.fake.held[n-1] != true {
				t.Error("the dump was read without the host's backup lock")
			}
		})
	}
}

// A second attempt keeps the pre-restore dump of the first one: one taken now
// would hold the database as that attempt left it.
func TestRestoreAgain(t *testing.T) {
	r := newPGRig(t)
	id, release := r.waiting(overShop)
	first := strings.Repeat("cd", 32)
	r.exec(`INSERT INTO backups_restores (id, change_id, kind, snapshot, target, path, pre_restore_snapshot, outcome, created_at)
		VALUES (?, ?, 'database', ?, 'pg1/shop', '[]', ?, 'running', ?)`, id, id, snapID(0), first, agentT0.Format(timeFormat))
	release()
	if done := r.until(id, ended); done.State != core.StateCompleted {
		t.Fatalf("change %s: %+v", done.State, done.Error)
	}
	if got, want := r.inst.pg.done(false), []string{`user LOADER of ["app","web"]`, "load shop as LOADER in place", "give back none in shop", "remove LOADER"}; !slices.Equal(got, want) || len(r.fake.ran("backup")) != 0 {
		t.Errorf("the restore did %q and took %d snapshots, want %q and none", got, len(r.fake.ran("backup")), want)
	}
	if got, want := r.row(id), "database pg1/shop [] "+first+" succeeded"; got != want {
		t.Errorf("record %q, want %q", got, want)
	}
}

func TestRestoreAsSuperuser(t *testing.T) {
	for _, in := range []RestoreInplaceInput{overShop, intoCopy} {
		r := newPGRig(t, holding("1259 TABLE public orders app", "1259 TABLE public audit postgres"))
		cv, _ := r.restored(asSuperuser(in))
		for _, what := range r.inst.pg.done(false) {
			if strings.HasPrefix(what, "user ") || strings.HasPrefix(what, "remove ") {
				t.Errorf("a load as the superuser did %q", what)
			}
		}
		load := r.inst.pg.calls()[0]
		if load.user != "postgres" || load.loader != databases.LoaderName(cv.ID) || !slices.Equal(load.ids, []int{1, 2}) {
			t.Errorf("the load is %+v, want one of everything as postgres, under the name of the restore's user", load)
		}
		var superuser int
		if err := r.db.Read().QueryRow(`SELECT superuser FROM backups_restores WHERE id = ?`, cv.ID).Scan(&superuser); err != nil || superuser != 1 {
			t.Errorf("the record says superuser %d (%v), want 1", superuser, err)
		}
	}
	// A user of an earlier restore that the dump names is made all the same.
	r := newPGRig(t, holding("1259 TABLE public orders app", "1259 TABLE public its_own "+oldLoader))
	r.restored(asSuperuser(overShop))
	if got, want := r.inst.pg.done(false), []string{"dump shop", "user " + oldLoader + ` of ["app","web"]`, "set aside in shop", "load shop as postgres in place", "give back none in shop", "remove " + oldLoader}; !slices.Equal(got, want) {
		t.Errorf("the restore did %q, want %q", got, want)
	}
}

// What came after somebody confirmed the plan, while the restore waited for a
// backup run, refuses it before anything is changed. A database grows all the
// time.
func TestRestoreStateChanged(t *testing.T) {
	facts := func(change func(f *databases.LoadFacts)) func(p *pgFake) { return func(p *pgFake) { change(&p.facts) } }
	withExtension := holding("1259 TABLE public orders app", "1259 TABLE public carts web", "3079 EXTENSION - pgcrypto ")
	for _, tt := range []struct {
		name   string
		in     RestoreInplaceInput
		change func(p *pgFake)
		code   errcode.Code // "" for a restore that goes on
	}{
		{"an extension that the dump would have made", overShop, facts(func(f *databases.LoadFacts) { f.Extensions = append(f.Extensions, "pgcrypto") }), errcode.PlanStateChanged},
		{"a user who owns something", overShop, facts(func(f *databases.LoadFacts) { f.Owners = append(f.Owners, "reader") }), errcode.PlanStateChanged},
		{"a table's owner is not ordinary now", overShop, facts(func(f *databases.LoadFacts) {
			f.Users = append(slices.Clone(f.Users[:3]), databases.LoadUser{Name: "web"})
		}), errcode.PlanStateChanged},
		{"a partition", overShop, facts(func(f *databases.LoadFacts) {
			f.Partitions = map[string][]string{"public orders": {"public orders_new"}}
		}), errcode.PlanStateChanged},
		{"a schema", overShop, facts(func(f *databases.LoadFacts) { f.Schemas = f.Schemas[1:] }), errcode.PlanStateChanged},
		{"a database of the new name", intoCopy, func(p *pgFake) { p.f.names["darkpanel-db-pg1"] = []string{"other", "shop", "shop_copy"} }, errcode.InvalidInput},
		{"the database is gone", overShop, func(p *pgFake) { p.f.names["darkpanel-db-pg1"] = []string{"other"} }, errcode.PlanStateChanged},
		{"its owner is the superuser now", overShop, facts(func(f *databases.LoadFacts) { f.Owner = "postgres" }), errcode.PlanStateChanged},
		{"its connections are used up", overShop, facts(func(f *databases.LoadFacts) { f.Full = true }), errcode.BackupsLoadRefused},
		{"its size, sessions and the users of other restores", overShop, facts(func(f *databases.LoadFacts) {
			f.Bytes, f.Open, f.Left, f.LocksEach = 1<<30, 3, []string{oldLoader}, 128
		}), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newPGRig(t, withExtension)
			id, release := r.waiting(tt.in)
			r.inst.pg.set(tt.change)
			release()
			done := r.until(id, ended)
			if tt.code == "" {
				if done.State != core.StateCompleted {
					t.Errorf("change %s, %+v; want it completed", done.State, done.Error)
				}
				return
			}
			if done.State != core.StateFailed || done.Error == nil || done.Error.Code != string(tt.code) {
				t.Errorf("change %s, %+v; want it failed with %s", done.State, done.Error, tt.code)
			}
			if did := r.inst.pg.done(false); len(did) != 0 || len(r.changing()) != 0 || r.row(id) != "" {
				t.Errorf("the refused restore did %q, ran %q and recorded %q", did, r.changing(), r.row(id))
			}
		})
	}
}

// Whatever a load depends on is a part of the state that somebody confirmed,
// and nothing that changes by itself is.
func TestLoadState(t *testing.T) {
	state := func(change func(l *pgLoad)) string {
		l := pgLoad{inPlace: true, facts: databases.LoadFacts{Owner: "app"}, choice: databases.LoadChoice{
			Owner: "app", Users: []string{"app"}, IDs: []int{1, 2}, ViewIDs: []int{3}, Stays: []string{"schema s"}, Gone: []string{"public.p1"}, Left: 1}}
		change(&l)
		s, err := l.state()
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	was := state(func(*pgLoad) {})
	for name, change := range map[string]func(l *pgLoad){
		"whether the database is there": func(l *pgLoad) { l.inPlace = false },
		"the superuser's rights":        func(l *pgLoad) { l.superuser = true },
		"who owns the database":         func(l *pgLoad) { l.facts.Owner = "web" },
		"who owns a new one":            func(l *pgLoad) { l.choice.Owner = "web" },
		"the users":                     func(l *pgLoad) { l.choice.Users = []string{"app", "web"} },
		"who may create in a new one":   func(l *pgLoad) { l.choice.Makers = []string{"worker"} },
		"who may open a new one":        func(l *pgLoad) { l.choice.Guests = []string{"reader"} },
		"the order of the entries":      func(l *pgLoad) { l.choice.IDs = []int{2, 1} },
		"the views":                     func(l *pgLoad) { l.choice.ViewIDs = nil },
		"what stays":                    func(l *pgLoad) { l.choice.Stays = nil },
		"the partitions that go":        func(l *pgLoad) { l.choice.Gone = nil },
		"the tables that go back":       func(l *pgLoad) { l.choice.Back = []string{"public.orders (app)"} },
		"how many rights are left out":  func(l *pgLoad) { l.choice.Left = 2 },
		"a schema public that is made":  func(l *pgLoad) { l.choice.MakePublic = true },
	} {
		if state(change) == was {
			t.Errorf("a plan does not depend on %s", name)
		}
	}
	if state(func(l *pgLoad) {
		l.facts.Bytes, l.facts.Open, l.facts.LocksEach, l.facts.Left, l.choice.Locks, l.head, l.unneeded = 1, 2, 3, []string{oldLoader}, 4, []byte("x"), true
	}) != was {
		t.Error("a plan depends on what changes by itself")
	}
}

func TestRestoreNeedsRoom(t *testing.T) {
	for _, tt := range []struct {
		name string
		in   RestoreInplaceInput
		size int64
		free uint64
		gone bool
		says string
	}{
		{"for a database that is there", overShop, 1000, 1585 << 20, false, "the load needs about 1,586 MiB on the file system of instance pg1, which has 1,585 MiB free, so nothing was restored"},
		{"for its dump, when it is gone", overShop, 100 << 20, 1635 << 20, true, "the load needs about 1,636 MiB on the file system of instance pg1, which has 1,635 MiB free, so nothing was restored"},
		{"for a copy of it", intoCopy, 1000, 1585 << 20, false, "the load needs about 1,586 MiB on the file system of instance pg1, which has 1,585 MiB free, so nothing was restored"},
		{"when there is enough", overShop, 1000, 1586 << 20, false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newPGRig(t, func(r *dbRig) {
				r.fake.snap["summary"] = map[string]any{"total_bytes_processed": tt.size}
				if tt.gone {
					r.inst.names["darkpanel-db-pg1"] = []string{"other"}
				}
				r.hostFree = func(dir string) uint64 {
					if want := "/var/lib/docker/volumes/" + pg1Volume + "/_data"; dir != want {
						t.Errorf("the room of %s was asked for, want that of the instance's volume, %s", dir, want)
					}
					return tt.free
				}
			})
			if tt.says == "" {
				r.restored(tt.in)
				return
			}
			cv, msg := r.text(tt.in, errcode.BackupsNoSpace)
			if msg != tt.says {
				t.Errorf("the error says %q, want %q", msg, tt.says)
			}
			if did := r.inst.pg.done(false); len(did) != 0 || len(r.changing()) != 0 || r.row(cv.ID) != "" {
				t.Errorf("without room the restore did %q, ran %q and recorded %q", did, r.changing(), r.row(cv.ID))
			}
		})
	}
}

const (
	inPlaceLeft = "; database shop is as it was before; snapshot " // and the snapshot
	itsWayBack  = "snapshot abababababababababababababababababababababababababababababababab holds what was there before"
	outsideIt   = "; statements of the dump ran as the superuser and may have changed something outside it"
	elsewhere   = "; a restore into a new database lacks this and whatever depends on it, and names what fails"
	noRights    = ". To load it, restore it again with superuser rights. A restore into a new database needs none; it lacks this and whatever depends on it, and names what fails"
)

// stderr makes a load end with exit status 1 and stderr.
func stderr(text string) func(p *pgFake) {
	return func(p *pgFake) {
		p.load = func(context.Context, *pgCall) (int, string, error) { return 1, text, nil }
	}
}

func TestLoadFailsInPlace(t *testing.T) {
	const syntax = "pg_restore: error: could not execute query: ERROR:  no such thing\nCommand was: CREATE INDEX i ON public.a USING btree (b);\n"
	for _, tt := range []struct {
		in   RestoreInplaceInput
		says string
		did  []string
	}{
		{overShop, "no such thing (CREATE INDEX i ON public.a USING btree (b)); database shop is as it was before" + elsewhere + "; " + itsWayBack,
			[]string{"dump shop", `user LOADER of ["app","web"]`, "load shop as LOADER in place", "end 77", "remove LOADER"}},
		{asSuperuser(overShop), "no such thing (CREATE INDEX i ON public.a USING btree (b)); database shop is as it was before" + elsewhere +
			outsideIt + "; " + itsWayBack, []string{"dump shop", "set aside in shop", "load shop as postgres in place", "end 77", "give back none in shop"}},
	} {
		r := newPGRig(t, onPG(stderr(syntax)), onPG(func(p *pgFake) { p.watch = func() (string, []databases.Blocker) { return "77", nil } }))
		cv, msg := r.text(tt.in, errcode.DatabasesEngineRefused)
		if msg != tt.says {
			t.Errorf("the error says\n%s\nwant\n%s", msg, tt.says)
		}
		if got := r.inst.pg.done(false); !slices.Equal(got, tt.did) {
			t.Errorf("the restore did %q, want %q", got, tt.did)
		}
		if got, want := r.row(cv.ID), "database pg1/shop [] "+preRestoreID+" failed"; got != want {
			t.Errorf("record %q, want %q", got, want)
		}
	}
}

func TestLoadFailsNew(t *testing.T) {
	const made = `create shop_copy of app for ["web"]`
	const three = refusedC + ownerOfC + rowRefused
	for _, tt := range []struct {
		name    string
		in      RestoreInplaceInput
		objects int
		says    string
		did     []string
	}{
		{"what loaded stays", intoCopy, 3, "database shop_copy holds the dump except for: CREATE FUNCTION public.c(text) RETURNS integer: permission denied for language c; " +
			"the rows of table aa_orders: new row for relation …. To load that too, drop the database and restore it again with superuser rights",
			[]string{made, `user LOADER of ["app","web"]`, "load shop_copy as LOADER", "remove LOADER", "empty shop_copy"}},
		{"nothing loaded", intoCopy, 0, "permission denied for language c (CREATE FUNCTION public.c(text) RETURNS integer); database shop_copy was removed again",
			[]string{made, `user LOADER of ["app","web"]`, "load shop_copy as LOADER", "remove LOADER", "empty shop_copy", "drop shop_copy"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newPGRig(t, onPG(stderr(three+ignored(3))), onPG(func(p *pgFake) { p.objects["shop_copy"] = tt.objects }))
			cv, msg := r.text(tt.in, errcode.BackupsSuperuserNeeded)
			if msg != tt.says {
				t.Errorf("the error says\n%s\nwant\n%s", msg, tt.says)
			}
			if got := r.inst.pg.done(false); !slices.Equal(got, tt.did) {
				t.Errorf("the restore did %q, want %q", got, tt.did)
			}
			if got, want := r.row(cv.ID), "database pg1/shop_copy []  failed"; got != want {
				t.Errorf("record %q, want %q", got, want)
			}
		})
	}

	// Only pg_restore's own last line says that it went on to the end, and in
	// place it does not.
	r := newPGRig(t, onPG(stderr("pg_restore: error: could not execute query: ERROR:  x\n"+ignored(1))))
	if _, msg := r.text(overShop, errcode.DatabasesEngineRefused); !strings.HasPrefix(msg, "x; database shop is as it was before") {
		t.Errorf("the error says %q", msg)
	}

	// The first of many are told, and the rest counted.
	text := ""
	for i := range 40 {
		text += fmt.Sprintf("pg_restore: error: could not execute query: ERROR:  no\nCommand was: CREATE INDEX i%d;\n", i)
	}
	r = newPGRig(t, onPG(stderr(text+ignored(40))), onPG(func(p *pgFake) { p.objects["shop_copy"] = 1 }))
	if _, msg := r.text(intoCopy, errcode.DatabasesEngineRefused); msg != "database shop_copy holds the dump except for: CREATE INDEX i0: no; CREATE INDEX i1: no; CREATE INDEX i2: no; CREATE INDEX i3: no; "+
		"CREATE INDEX i4: no and 35 more" {
		t.Errorf("the error says %q", msg)
	}

	// The ones refused for want of rights come first.
	text = ""
	for i := range 6 {
		text += fmt.Sprintf("pg_restore: error: could not execute query: ERROR:  no\nCommand was: CREATE INDEX i%d;\n", i)
	}
	r = newPGRig(t, onPG(stderr(text+refusedC+strings.ReplaceAll(refusedC, "public.c", "public.d")+ignored(8))), onPG(func(p *pgFake) { p.objects["shop_copy"] = 1 }))
	if _, msg := r.text(intoCopy, errcode.BackupsSuperuserNeeded); !strings.HasPrefix(msg, "database shop_copy holds the dump except for: CREATE FUNCTION public.c(text) RETURNS integer: permission denied for language c; "+
		"CREATE FUNCTION public.d(text) RETURNS integer: permission denied for language c; CREATE INDEX i0: no; CREATE INDEX i1: no; CREATE INDEX i2: no and 3 more. ") {
		t.Errorf("the error says %q", msg)
	}
	// A failure without a statement stands alone.
	r = newPGRig(t, onPG(stderr("pg_restore: error: x\n"+ignored(1))), onPG(func(p *pgFake) { p.objects["shop_copy"] = 1 }))
	if _, msg := r.text(intoCopy, errcode.DatabasesEngineRefused); msg != "database shop_copy holds the dump except for: x" {
		t.Errorf("the error says %q", msg)
	}

	// Making the database fails, or what comes next.
	r = newPGRig(t, onPG(func(p *pgFake) { p.fails[made] = &failing{-1, "ERROR:  boom"} }))
	if _, msg := r.text(intoCopy, errcode.DatabasesEngineRefused); msg != "database shop_copy could not be created in instance pg1: a statement in darkpanel-db-pg1 failed with exit status 3: ERROR:  boom; nothing was restored" {
		t.Errorf("the error says %q", msg)
	}
	r = newPGRig(t, onPG(func(p *pgFake) { p.fails[`user LOADER of ["app","web"]`] = &failing{-1, "ERROR:  boom"} }))
	if _, msg := r.text(intoCopy, errcode.DatabasesEngineRefused); msg != "the temporary user who loads the dump could not be made: a statement in darkpanel-db-pg1 failed with exit status 3: ERROR:  boom; "+
		"database shop_copy was removed again" {
		t.Errorf("the error says %q", msg)
	}
	if tries := len(slices.DeleteFunc(r.inst.pg.done(false), func(what string) bool { return !strings.HasPrefix(what, "user ") })); tries != 1 {
		t.Errorf("a statement that fails by itself was tried %d times, want once", tries)
	}
	r = newPGRig(t, onPG(func(p *pgFake) { p.fails[`user LOADER of ["app","web"]`] = &failing{-1, "ERROR:  boom"} }))
	if _, msg := r.text(overShop, errcode.DatabasesEngineRefused); msg != "the temporary user who loads the dump could not be made: a statement in darkpanel-db-pg1 failed with exit status 3: ERROR:  boom"+
		inPlaceLeft+strings.TrimPrefix(itsWayBack, "snapshot ") {
		t.Errorf("the error says %q", msg)
	}

	// What a user who owns nothing in the dump gives on later tables is repeated
	// after the load, and what became of that is told beside the rest.
	works := []func(*dbRig){holding("1259 TABLE public orders app", "1259 TABLE public carts web", "0 ACL - DATABASE shop app"), onPG(func(p *pgFake) {
		p.names = "GRANT CREATE ON DATABASE shop TO worker;\nALTER DEFAULT PRIVILEGES FOR ROLE worker GRANT SELECT ON TABLES TO app;\n"
		p.facts.Users = append(slices.Clone(p.facts.Users), databases.LoadUser{Name: "worker", Plain: true})
		p.fails[`later in shop_copy: ALTER DEFAULT PRIVILEGES FOR ROLE "worker" GRANT SELECT ON TABLES TO "app"`] = &failing{-1, "ERROR:  boom"}
		p.objects["shop_copy"] = 3
	})}
	const closed = "tables that worker makes there later are closed to its other users: a statement in darkpanel-db-pg1 failed with exit status 3: ERROR:  boom"
	for says, more := range map[string][]func(*dbRig){
		"database shop_copy holds the whole dump, but " + closed:     nil,
		"database shop_copy holds the dump except for: x; " + closed: {onPG(stderr("pg_restore: error: x\n" + ignored(1)))},
	} {
		r := newPGRig(t, slices.Concat(works, more)...)
		if _, msg := r.text(intoCopy, errcode.DatabasesEngineRefused); msg != says+openLater {
			t.Errorf("the error says %q, want %q", msg, says+openLater)
		}
		if owed := r.tableRights(); owed == "" {
			t.Errorf("%s: the next restore does not know that a restore made the database", says)
		}
	}
}

// Another session can hold up the making of the restore's user as it holds up
// the load, and for as long.
func TestLoaderWaitsForLocks(t *testing.T) {
	const timeout = "ERROR:  canceling statement due to lock timeout"
	r := newPGRig(t, onPG(func(p *pgFake) { p.fails[`user LOADER of ["app","web"]`] = &failing{3, timeout} }))
	r.restored(overShop)

	r = newPGRig(t, onPG(func(p *pgFake) { p.fails[`user LOADER of ["app","web"]`] = &failing{-1, timeout} }))
	if _, msg := r.text(overShop, errcode.Unavailable); msg != "the temporary user who loads the dump could not be made: a session with an open transaction held that up for 2 minutes; end it and restore again"+
		inPlaceLeft+strings.TrimPrefix(itsWayBack, "snapshot ") {
		t.Errorf("the error says %q", msg)
	}
}

func TestLoadNeedsSuperuser(t *testing.T) {
	const words = "permission denied for language c (CREATE FUNCTION public.c(text) RETURNS integer)"
	list := func(r *dbRig, p core.Principal) string {
		t.Helper()
		env := r.env(p)
		env.Exec, env.Tools = r.fake, fakeTools{}
		out, err := snapshotList{}.Read(context.Background(), env, SnapshotListInput{Repo: "D1"})
		if err != nil || len(out.Snapshots) != 1 {
			t.Fatalf("the list is %+v, %v", out, err)
		}
		return out.Snapshots[0].SuperuserNeeded
	}
	r := newPGRig(t, onPG(stderr(refusedC)))
	_, msg := r.text(overShop, errcode.BackupsSuperuserNeeded)
	if want := "users app and web may not load this dump: " + words + "; database shop is as it was before" + noRights + "; " + itsWayBack; msg != want {
		t.Errorf("the error says\n%s\nwant\n%s", msg, want)
	}
	if got := list(r, agentAdmin); got != words {
		t.Errorf("the list of snapshots tells an admin %q, want %q", got, words)
	}
	for _, p := range []core.Principal{viewer, operator} {
		if got := list(r, p); got != "" {
			t.Errorf("the list of snapshots tells %s %q, want nothing", p.Actor, got)
		}
	}
	// A restore with superuser rights says nothing about one without.
	r.inst.pg.set(func(p *pgFake) { p.load = nil })
	r.restored(asSuperuser(overShop))
	if got := list(r, agentAdmin); got != words {
		t.Errorf("after a restore with superuser rights the list tells %q, want %q", got, words)
	}
	r.restored(overShop)
	if got := list(r, agentAdmin); got != "" {
		t.Errorf("after a restore without superuser rights the list tells %q, want nothing", got)
	}
	// Into a new database, what was refused alone is kept.
	r.inst.pg.set(func(p *pgFake) { stderr(rowRefused + refusedC + ownerOfC + ignored(3))(p); p.objects["shop_copy"] = 1 })
	r.text(intoCopy, errcode.BackupsSuperuserNeeded)
	if got, want := list(r, agentAdmin), "CREATE FUNCTION public.c(text) RETURNS integer: permission denied for language c"; got != want {
		t.Errorf("after a load into a new database the list tells %q, want %q", got, want)
	}

	// No secret stands in what is kept.
	r = newPGRig(t, onPG(stderr(strings.ReplaceAll(refusedC, "public.c(text)", "public."+dumpSuperPassword+"()"))))
	_, msg = r.text(overShop, errcode.BackupsSuperuserNeeded)
	if got := list(r, agentAdmin); got != "permission denied for language c (CREATE FUNCTION public.[redacted]() RETURNS integer)" || !strings.Contains(msg, got) {
		t.Errorf("the list tells %q and the error %q, want neither to hold the password", got, msg)
	}

	// None of these is PostgreSQL's own refusal of a definition.
	for name, tt := range map[string]struct {
		in   RestoreInplaceInput
		text string
	}{
		"rows":              {overShop, "pg_restore: error: COPY failed for table \"a\": ERROR:  permission denied for language c\n"},
		"code of the owner": {overShop, "pg_restore: error: could not execute query: ERROR:  permission denied for language c\nCONTEXT:  PL/pgSQL function f() line 1 at RAISE\nCommand was: CREATE INDEX i;\n"},
		"a view":            {overShop, "pg_restore: error: could not execute query: ERROR:  permission denied for language c\nCommand was: REFRESH MATERIALIZED VIEW public.mv;\n"},
		"the superuser":     {asSuperuser(overShop), refusedC},
	} {
		r := newPGRig(t, onPG(stderr(tt.text)))
		cv, msg := r.text(tt.in, errcode.DatabasesEngineRefused)
		var refused string
		if err := r.db.Read().QueryRow(`SELECT refused FROM backups_restores WHERE id = ?`, cv.ID).Scan(&refused); err != nil || refused != "" || strings.Contains(msg, "superuser rights") {
			t.Errorf("%s: recorded as refused %q (%v), and the error says %q; want no offer of superuser rights", name, refused, err, msg)
		}
	}
}

func TestLoadFailureTexts(t *testing.T) {
	query := func(words, statement string) string {
		return "pg_restore: error: could not execute query: ERROR:  " + words + "\nCommand was: " + statement + ";\n"
	}
	const back = "; " + itsWayBack
	const makeRoom = ": make room there, and restore again"
	const makeRoomNew = ": make room there, drop the database and restore again"
	for _, tt := range []struct {
		name, stderr string
		in           RestoreInplaceInput
		code         errcode.Code
		says         string
	}{
		{"locks", query("out of shared memory\nHINT:  You might need to increase \"max_locks_per_transaction\".", "DROP TABLE public.a"), overShop, errcode.Unavailable,
			`instance pg1 ran out of locks, so database shop is as it was before: raise max_locks_per_transaction to 128, as the user page shows under "Restoring large databases", ` +
				"or restore into a new database, which needs none of them" + back},
		{"a deadlock", query("deadlock detected\nDETAIL:  Process 1 waits", "DROP TABLE public.a"), overShop, errcode.Unavailable,
			"an application and the load waited for each other, so database shop is as it was before: stop the applications that use it and restore again" + back},
		{"dependent objects", dependsOn, overShop, errcode.DatabasesEngineRefused,
			`cannot drop table public.a because other objects depend on it: view public.newer depends on table public.a; view public."N ew" depends on view public.newer` +
				"; database shop is as it was before; drop them first, or restore into a new database" + back},
		{"a full disk", query("could not extend file \"base/1/2\": No space left on device", "CREATE INDEX i"), overShop, errcode.BackupsNoSpace,
			"the disk of instance pg1 filled, so database shop is as it was before" + makeRoom + back},
		{"a full disk, as the superuser", query("could not extend file \"base/1/2\": No space left on device", "CREATE INDEX i"), asSuperuser(overShop), errcode.BackupsNoSpace,
			"the disk of instance pg1 filled, so database shop is as it was before" + makeRoom + outsideIt + back},
		{"a full disk in a new database", query("could not extend file \"base/1/2\": No space left on device", "CREATE INDEX i") + ignored(1), intoCopy, errcode.BackupsNoSpace,
			"the disk of instance pg1 filled; database shop_copy holds the dump except for 1 statement" + makeRoomNew},
		{"a full disk in a new database, and what follows from it", query("could not extend file \"base/1/2\": No space left on device", "CREATE TABLE a") +
			query("relation \"a\" does not exist", "ALTER TABLE a OWNER TO app") + refusedC + ignored(3), intoCopy, errcode.BackupsNoSpace,
			"the disk of instance pg1 filled; database shop_copy holds the dump except for 2 statements" + makeRoomNew},
		{"a secret", query("no such "+dumpSuperPassword, "CREATE INDEX "+dumpSuperPassword), overShop, errcode.DatabasesEngineRefused,
			"no such [redacted] (CREATE INDEX [redacted]); database shop is as it was before" + elsewhere + back},
		{"a dump that ends early", "pg_restore: error: could not read from input file: end of file\n", overShop, errcode.DatabasesEngineRefused,
			"the dump was cut short; database shop is as it was before" + back},
		{"rows", rowRefused, overShop, errcode.DatabasesEngineRefused,
			"new row for relation … (the rows of table aa_orders); database shop is as it was before" + elsewhere + back},
		{"no word", "", overShop, errcode.DatabasesEngineRefused, "pg_restore in darkpanel-db-pg1 exited 1; database shop is as it was before" + back},
		{"the server is gone", "pg_restore: error: could not execute query: server closed the connection unexpectedly\nCommand was: CREATE INDEX i;\n", overShop, errcode.DatabasesEngineRefused,
			"server closed the connection unexpectedly (CREATE INDEX i); database shop is as it was before" + back},
		{"the server is gone in a new database", "pg_restore: error: could not execute query: server closed the connection unexpectedly\nCommand was: CREATE INDEX i;\n" +
			"pg_restore: error: could not execute query: no connection to the server\nCommand was: CREATE INDEX j;\n" + ignored(2), intoCopy, errcode.DatabasesEngineRefused,
			"server closed the connection unexpectedly (CREATE INDEX i); database shop_copy holds what was loaded until then"},
		{"a dump that ends early in a new database", "pg_restore: error: could not read from input file: end of file\n", intoCopy, errcode.DatabasesEngineRefused,
			"the dump was cut short; database shop_copy holds what could be read before the dump ended"},
		{"a full disk in a new database with nothing in it", query("could not extend file: No space left on device", "CREATE INDEX i") + ignored(1), RestoreInplaceInput{Repo: "D1", Snapshot: snapID(0), Kind: "database", NewName: "empty"},
			errcode.BackupsNoSpace, "the disk of instance pg1 filled; database empty was removed again"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newPGRig(t, onPG(stderr(tt.stderr)), onPG(func(p *pgFake) { p.objects["shop_copy"] = 1 }))
			if _, msg := r.text(tt.in, tt.code); msg != tt.says {
				t.Errorf("the error says\n%s\nwant\n%s", msg, tt.says)
			}
		})
	}
	// A server without room for its log stops, says nothing of a disk and does
	// not start again.
	for _, tt := range []struct {
		in       RestoreInplaceInput
		down     bool
		says     string
		overFull string // what a load that the restore ended says in place of it
	}{
		{overShop, false, "the disk of instance pg1 filled, so database shop is as it was before" + makeRoom + back, ""},
		{overShop, true, "the disk of instance pg1 filled, and the instance answers nobody until there is room, so database shop is as it was before" + makeRoom + back,
			"the disk of instance pg1 filled, and the instance answers nobody until there is room; it is not known whether the load ended: database shop is either as it was before or holds the whole dump" + back},
		{intoCopy, false, "the disk of instance pg1 filled; database shop_copy holds what was loaded until then" + makeRoomNew, ""},
		{intoCopy, true, "the disk of instance pg1 filled, and the instance answers nobody until there is room; database shop_copy holds what was loaded until then" + makeRoomNew,
			"the disk of instance pg1 filled, and the instance answers nobody until there is room; database shop_copy holds what was loaded until then" + makeRoomNew},
	} {
		full := func(p *pgFake) {
			p.objects["shop_copy"] = 1
			if tt.down {
				p.fails["end "] = &failing{-1, "the database system is starting up"}
			}
		}
		r := newPGRig(t, onPG(stderr("pg_restore: error: error returned by PQputCopyData: server closed the connection unexpectedly\n")), onPG(full))
		r.leaves(3 << 20)
		if _, msg := r.text(tt.in, errcode.BackupsNoSpace); msg != tt.says {
			t.Errorf("the error says\n%s\nwant\n%s", msg, tt.says)
		}
		if tt.overFull == "" {
			continue
		}
		// The restore ends the load, too late.
		r = newPGRig(t, onPG(full), onPG(func(p *pgFake) { p.load = forever }))
		r.leaves(3 << 20)
		if _, msg := r.text(tt.in, errcode.BackupsNoSpace); msg != tt.overFull {
			t.Errorf("the error of a load that was ended says\n%s\nwant\n%s", msg, tt.overFull)
		}
	}
}

// A statement that fails while the disk is nearly full is told all the same.
func TestLoadFailsBesideAFullDisk(t *testing.T) {
	for in, says := range map[*RestoreInplaceInput]string{&overShop: "no such thing (CREATE INDEX i); database shop is as it was before", &intoCopy: "no such thing (CREATE INDEX i); database shop_copy holds"} {
		r := newPGRig(t, onPG(stderr("pg_restore: error: could not execute query: ERROR:  no such thing\nCommand was: CREATE INDEX i;\n")), onPG(func(p *pgFake) { p.objects["shop_copy"] = 1 }))
		r.leaves(3 << 20)
		if _, msg := r.text(*in, errcode.DatabasesEngineRefused); !strings.HasPrefix(msg, says) {
			t.Errorf("the error says %q, want %q", msg, says)
		}
	}
}

// leaves makes the instance's disk have as much room at each look from the
// first load on as rooms say, the last one for good.
func (r *dbRig) leaves(rooms ...uint64) {
	var looks atomic.Int32
	r.hostFree = func(string) uint64 {
		if len(r.inst.pg.calls()) == 0 {
			return 100 << 30
		}
		return rooms[min(int(looks.Add(1)), len(rooms))-1]
	}
}

// A load never takes the last room of the instance's disk: PostgreSQL stops
// when it cannot write its log, and what the load has written keeps it from
// starting again.
func TestLoadLeavesRoom(t *testing.T) {
	const stopped = "the restore stopped when less than 512 MiB were left on the disk of instance pg1"
	const back = "; " + itsWayBack
	known := func(p *pgFake) {
		p.watch = func() (string, []databases.Blocker) { return "4242", nil }
		p.objects["shop_copy"] = 1
	}
	for _, tt := range []struct {
		in   RestoreInplaceInput
		says string
		did  []string
	}{
		{overShop, stopped + ", so database shop is as it was before: make room there, and restore again" + back, []string{"load shop as LOADER in place", "end 4242", "remove LOADER"}},
		{asSuperuser(overShop), stopped + ", so database shop is as it was before: make room there, and restore again" + outsideIt + back,
			[]string{"load shop as postgres in place", "end 4242", "give back none in shop"}},
		{intoCopy, stopped + "; database shop_copy holds what was loaded until then: make room there, drop the database and restore again",
			[]string{"end 4242", "remove LOADER", "empty shop_copy"}},
	} {
		r := newPGRig(t, onPG(known), onPG(func(p *pgFake) { p.load = forever }))
		r.leaves(4<<30, 513<<20, 512<<20, 512<<20-1, 4<<30)
		_, msg := r.text(tt.in, errcode.BackupsNoSpace)
		if msg != tt.says {
			t.Errorf("the error says\n%s\nwant\n%s", msg, tt.says)
		}
		if did := r.inst.pg.done(false); !slices.Equal(did[len(did)-3:], tt.did) {
			t.Errorf("the restore did %q, want the load ended and its user removed", did)
		}
	}

	views := holding("1259 TABLE public orders app", "1259 MATERIALIZED VIEW public mv app", "0 MATERIALIZED VIEW DATA public mv app")
	for _, tt := range []struct {
		in   RestoreInplaceInput
		says string
	}{
		{overShop, "database shop holds the whole dump, but its materialized views could not be filled: " + stopped + back},
		{intoCopy, "database shop_copy holds the whole dump, but its materialized views could not be filled: " + stopped},
	} {
		r := newPGRig(t, views, onPG(known), onPG(func(p *pgFake) { p.views = forever }))
		r.leaves(511 << 20)
		if _, msg := r.text(tt.in, errcode.BackupsNoSpace); msg != tt.says {
			t.Errorf("the error says\n%s\nwant\n%s", msg, tt.says)
		}
	}

	// A load that commits at the last moment took no more than there was, and
	// one that fails at it says itself why.
	r := newPGRig(t, onPG(known), onPG(func(p *pgFake) { p.load, p.ends = forever, "committed" }))
	r.leaves(511 << 20)
	r.restored(overShop)
	r = newPGRig(t, onPG(known), onPG(failsWhenEnded))
	r.leaves(511 << 20)
	if _, msg := r.text(overShop, errcode.DatabasesEngineRefused); !strings.HasPrefix(msg, "no such thing (CREATE INDEX i); database shop is as it was before") {
		t.Errorf("the error of a load that failed by itself says %q", msg)
	}
	// One that leaves just enough goes on.
	for _, in := range []RestoreInplaceInput{overShop, intoCopy} {
		var looks atomic.Int32
		r := newPGRig(t, onPG(func(p *pgFake) {
			p.load = func(ctx context.Context, _ *pgCall) (int, string, error) {
				return 0, "", waitFor(ctx, func() bool { return looks.Load() > 5 })
			}
		}))
		r.hostFree = func(string) uint64 {
			if len(r.inst.pg.calls()) == 0 {
				return 100 << 30
			}
			looks.Add(1)
			return 512 << 20
		}
		r.restored(in)
	}
}

// waitFor lets a load go on until is answers yes.
func waitFor(ctx context.Context, is func() bool) error {
	for !is() {
		select {
		case <-ctx.Done():
			return fmt.Errorf("dockerapi: POST /exec/start: %w", context.Cause(ctx))
		case <-time.After(time.Millisecond):
		}
	}
	return nil
}

// forever is a load that goes on until it is ended.
func forever(ctx context.Context, _ *pgCall) (int, string, error) {
	return 0, "", waitFor(ctx, func() bool { return false })
}

// failsWhenEnded makes the load fail by itself just as the restore ends it.
func failsWhenEnded(p *pgFake) {
	p.load = func(ctx context.Context, c *pgCall) (int, string, error) {
		_, _, _ = forever(ctx, c)
		return 1, "pg_restore: error: could not execute query: ERROR:  no such thing\nCommand was: CREATE INDEX i;\n", nil
	}
}

func TestLoadHeldUp(t *testing.T) {
	blocked := func(ends string, by ...databases.Blocker) func(p *pgFake) {
		return func(p *pgFake) {
			p.load, p.ends = forever, ends
			p.watch = func() (string, []databases.Blocker) { return "4242", by }
		}
	}
	const back = "; " + itsWayBack
	for _, tt := range []struct {
		name string
		by   databases.Blocker
		says string
	}{
		{"by a session", databases.Blocker{PID: 4711, User: "app"},
			"session 4711 of user app held the load up for 2 minutes, so database shop is as it was before: stop that application, or end its transaction, and restore again" + back},
		{"by a prepared transaction", databases.Blocker{User: "a prepared transaction"},
			"a prepared transaction held the load up for 2 minutes, so database shop is as it was before: commit it or roll it back, and restore again" + back},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newPGRig(t, onPG(blocked("aborted", tt.by)))
			cv, msg := r.text(overShop, errcode.Unavailable)
			if msg != tt.says {
				t.Errorf("the error says\n%s\nwant\n%s", msg, tt.says)
			}
			var xid string
			if err := r.db.Read().QueryRow(`SELECT load_xid FROM backups_restores WHERE id = ?`, cv.ID).Scan(&xid); err != nil || xid != "4242" {
				t.Errorf("the transaction on record is %q (%v), want 4242", xid, err)
			}
			if did := r.inst.pg.done(false); !slices.Equal(did[len(did)-3:], []string{"load shop as LOADER in place", "end 4242", "remove LOADER"}) {
				t.Errorf("the restore did %q, want the load ended and its user removed", did)
			}
		})
	}
	// Whoever waits for a lock has not committed, but only an answer tells that
	// the load has ended.
	by := databases.Blocker{PID: 4711, User: "app"}
	r := newPGRig(t, onPG(blocked("unknown", by)))
	if _, msg := r.text(overShop, errcode.Unavailable); !strings.HasPrefix(msg, "session 4711 of user app held the load up for 2 minutes, so database shop is as it was before: ") {
		t.Errorf("of a transaction that PostgreSQL does not know the error says %q", msg)
	}
	r = newPGRig(t, onPG(blocked("aborted", by)), onPG(func(p *pgFake) { p.fails["end 4242"] = &failing{-1, "the database system is starting up"} }))
	if _, msg := r.text(overShop, errcode.Unavailable); !strings.HasPrefix(msg, "session 4711 of user app held the load up for 2 minutes; it is not known whether the load ended: ") {
		t.Errorf("without an answer the error says %q", msg)
	}
	t.Run("and goes on at the last moment", func(t *testing.T) {
		r := newPGRig(t, onPG(blocked("committed", databases.Blocker{PID: 4711, User: "app"})))
		r.restored(overShop)
	})
	t.Run("and fails at the last moment", func(t *testing.T) {
		r := newPGRig(t, onPG(blocked("aborted", databases.Blocker{PID: 4711, User: "app"})), onPG(failsWhenEnded))
		if _, msg := r.text(overShop, errcode.DatabasesEngineRefused); !strings.HasPrefix(msg, "no such thing (CREATE INDEX i); database shop is as it was before") {
			t.Errorf("the error says %q, want what the load says itself", msg)
		}
	})
	t.Run("by several in turn", func(t *testing.T) {
		var looks atomic.Int32
		r := newPGRig(t, onPG(func(p *pgFake) {
			p.watch = func() (string, []databases.Blocker) {
				// Two that each stay for less than a minute and come back.
				return "4242", []databases.Blocker{{PID: 100 + int(looks.Add(1))/5%2, User: "app"}}
			}
			p.load = func(ctx context.Context, _ *pgCall) (int, string, error) {
				return 0, "", waitFor(ctx, func() bool { return looks.Load() > 40 })
			}
		}))
		r.restored(overShop)
	})
	t.Run("when its views are filled", func(t *testing.T) {
		r := newPGRig(t, holding("1259 TABLE public orders app", "1259 MATERIALIZED VIEW public mv app", "0 MATERIALIZED VIEW DATA public mv app"), onPG(func(p *pgFake) {
			p.views = forever
			p.watch = func() (string, []databases.Blocker) {
				if !slices.Contains(p.done(false), "views shop") {
					return "", nil // The load is over before anybody sees its transaction.
				}
				return "5151", []databases.Blocker{{PID: 4711, User: "app"}}
			}
		}))
		cv, msg := r.text(overShop, errcode.Unavailable)
		if want := "database shop holds the whole dump, but its materialized views could not be filled: session 4711 of user app held them up for 2 minutes" + back; msg != want {
			t.Errorf("the error says\n%s\nwant\n%s", msg, want)
		}
		var xid string
		if err := r.db.Read().QueryRow(`SELECT load_xid FROM backups_restores WHERE id = ?`, cv.ID).Scan(&xid); err != nil || xid != "" {
			t.Errorf("the transaction on record is %q (%v), want none: that of a view says nothing about the load", xid, err)
		}
		if did := r.inst.pg.done(false); !slices.Equal(did[len(did)-3:], []string{"views shop", "end 5151", "remove LOADER"}) {
			t.Errorf("the restore did %q, want what fills the views ended and its user removed", did)
		}
	})
	// Its owners can open a database that a restore makes as soon as it is
	// there.
	for _, tt := range []struct {
		by   databases.Blocker
		says string
	}{
		{databases.Blocker{PID: 4711, User: "web"},
			"session 4711 of user web held the load up for 2 minutes; database shop_copy holds what was loaded until then: stop that application, or end its transaction, drop the database and restore again"},
		{databases.Blocker{User: "a prepared transaction"},
			"a prepared transaction held the load up for 2 minutes; database shop_copy holds what was loaded until then: commit it or roll it back, drop the database and restore again"},
	} {
		t.Run("in a new database, by "+tt.by.User, func(t *testing.T) {
			r := newPGRig(t, onPG(blocked("aborted", tt.by)), onPG(func(p *pgFake) { p.objects["shop_copy"] = 1 }))
			cv, msg := r.text(intoCopy, errcode.Unavailable)
			if msg != tt.says {
				t.Errorf("the error says\n%s\nwant\n%s", msg, tt.says)
			}
			var xid string
			if err := r.db.Read().QueryRow(`SELECT load_xid FROM backups_restores WHERE id = ?`, cv.ID).Scan(&xid); err != nil || xid != "" {
				t.Errorf("the transaction on record is %q (%v), want none: each statement has its own", xid, err)
			}
			if did := r.inst.pg.done(false); !slices.Equal(did[len(did)-4:], []string{"load shop_copy as LOADER", "end 4242", "remove LOADER", "empty shop_copy"}) {
				t.Errorf("the restore did %q, want the load ended and its user removed", did)
			}
		})
	}
}

func TestLoadOutcome(t *testing.T) {
	const back = "; " + itsWayBack
	broke := errors.New("dockerapi: POST /exec/start: connection reset by peer")
	// breaks is a load whose connection breaks once its transaction is known.
	breaks := func(xid, ends string) func(p *pgFake) {
		return func(p *pgFake) {
			p.ends = ends
			p.watch = func() (string, []databases.Blocker) { return xid, nil }
			p.load = func(ctx context.Context, _ *pgCall) (int, string, error) {
				if err := waitFor(ctx, func() bool {
					p.mu.Lock()
					defer p.mu.Unlock()
					return slices.Contains(p.did, "watch")
				}); err != nil {
					return 0, "", err
				}
				return 0, "", broke
			}
		}
	}
	silent := func(p *pgFake) { p.fails["end 77"] = &failing{-1, "the database system is starting up"} }
	const cause = "dockerapi: POST /exec/start: connection reset by peer"
	for _, tt := range []struct {
		name   string
		in     RestoreInplaceInput
		change []func(p *pgFake)
		code   errcode.Code
		says   string
	}{
		{"rolled back", overShop, []func(*pgFake){breaks("77", "aborted")}, errcode.Unavailable,
			"pg_restore in darkpanel-db-pg1 did not take the dump: " + cause + "; database shop is as it was before" + back},
		{"committed", overShop, []func(*pgFake){breaks("77", "committed")}, errcode.Unavailable,
			"database shop holds the whole dump, but the connection to the load broke: " + cause + back},
		{"nobody knows", overShop, []func(*pgFake){breaks("", "unknown")}, errcode.Unavailable,
			"pg_restore in darkpanel-db-pg1 did not take the dump: " + cause + "; it is not known whether the load ended: database shop is either as it was before or holds the whole dump" + back},
		{"no answer", overShop, []func(*pgFake){breaks("77", "aborted"), silent}, errcode.Unavailable,
			"pg_restore in darkpanel-db-pg1 did not take the dump: " + cause + "; it is not known whether the load ended: database shop is either as it was before or holds the whole dump" + back},
		{"in a new database", intoCopy, []func(*pgFake){func(p *pgFake) {
			p.load = func(context.Context, *pgCall) (int, string, error) { return 0, "", broke }
		}}, errcode.Unavailable, "pg_restore in darkpanel-db-pg1 did not take the dump: " + cause + "; database shop_copy holds what was loaded until then"},
		{"an exit status and no answer", overShop, []func(*pgFake){stderr("pg_restore: error: boom\n"), func(p *pgFake) {
			p.fails["end "] = &failing{-1, "the database system is starting up"}
		}}, errcode.DatabasesEngineRefused, "boom; database shop is as it was before" + back},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newPGRig(t, onPG(func(p *pgFake) { p.objects["shop_copy"] = 1 }))
			for _, change := range tt.change {
				r.inst.pg.set(change)
			}
			if _, msg := r.text(tt.in, tt.code); msg != tt.says {
				t.Errorf("the error says\n%s\nwant\n%s", msg, tt.says)
			}
			if did := r.inst.pg.done(false); !slices.Contains(did, "remove LOADER") {
				t.Errorf("the restore did %q, want its user removed", did)
			}
		})
	}

	// What a restore leaves in the instance goes away also when the time of its
	// task is over.
	t.Run("the time is over", func(t *testing.T) {
		r := newPGRig(t)
		ctx, over := context.WithCancel(context.Background())
		defer over()
		r.tasks.run = func(id, op string, attempt int) {
			of := context.Background()
			if op == core.TaskOpApply {
				of = ctx
			}
			if err := r.proc.RunTask(of, id, op, attempt); err != nil {
				t.Errorf("RunTask %s: %v", op, err)
			}
		}
		r.inst.pg.set(func(p *pgFake) {
			p.watch = func() (string, []databases.Blocker) { return "77", nil }
			p.load = func(ctx context.Context, _ *pgCall) (int, string, error) {
				over()
				return 0, "", waitFor(ctx, func() bool { return false })
			}
		})
		cv, msg := r.text(overShop, errcode.Unavailable)
		if want := "pg_restore in darkpanel-db-pg1 did not take the dump: dockerapi: POST /exec/start: context canceled; database shop is as it was before" + back; msg != want {
			t.Errorf("the error says\n%s\nwant\n%s", msg, want)
		}
		if did := r.inst.pg.done(false); !slices.Equal(did[len(did)-2:], []string{"end 77", "remove LOADER"}) || !strings.HasSuffix(r.row(cv.ID), " failed") {
			t.Errorf("the restore did %q and recorded %q, want the load ended and its user removed", did, r.row(cv.ID))
		}
	})

	// restic fails at the end, or before.
	damaged := &platform.StreamExit{Code: 1, Stderr: "Fatal: pack file is damaged\n"}
	for _, tt := range []struct {
		name string
		in   RestoreInplaceInput
		load func(ctx context.Context, c *pgCall) (int, string, error)
		says string
	}{
		{"after all of it was there", overShop, func(_ context.Context, c *pgCall) (int, string, error) {
			return 0, "", fmt.Errorf("dockerapi: exec attach: stdin: %w", c.readErr)
		}, "database shop holds the whole dump, but restic reported: Fatal: pack file is damaged" + back},
		{"in the middle", overShop, nil, "restic could not read the dump out of the snapshot: Fatal: pack file is damaged; database shop is as it was before" + back},
		{"in the middle, into a new database", intoCopy, nil,
			"restic could not read the dump out of the snapshot: Fatal: pack file is damaged; database shop_copy holds what could be read before the dump ended"},
	} {
		t.Run("restic fails "+tt.name, func(t *testing.T) {
			r := newPGRig(t, onPG(func(p *pgFake) { p.load = tt.load; p.objects["shop_copy"] = 1 }))
			r.fake.dump = func(cmd core.Cmd, stdout io.Writer) error {
				_, _ = io.WriteString(stdout, "half a du")
				if slices.Contains(cmd.Args, "--no-lock") {
					return nil
				}
				return damaged
			}
			if _, msg := r.text(tt.in, errcode.BackupsResticFailed); msg != tt.says {
				t.Errorf("the error says\n%s\nwant\n%s", msg, tt.says)
			}
			if load := r.inst.pg.calls()[0]; load.dump != "half a du" {
				t.Errorf("the load read %q, want the half restic wrote", load.dump)
			}
		})
	}
	// What restic says of a load that has gone counts for nothing.
	endless := func(_ core.Cmd, stdout io.Writer) error {
		for {
			if _, err := stdout.Write(make([]byte, 1<<20)); err != nil {
				return fmt.Errorf("platform: restic: %w", err)
			}
		}
	}
	t.Run("restic still writes when a statement fails", func(t *testing.T) {
		r := newPGRig(t, onPG(stderr("pg_restore: error: could not execute query: ERROR:  no such thing\nCommand was: DROP TABLE a;\n")), onPG(func(p *pgFake) { p.leaves = true }))
		r.fake.dump = endless
		if _, msg := r.text(overShop, errcode.DatabasesEngineRefused); !strings.HasPrefix(msg, "no such thing (DROP TABLE a); database shop is as it was before") {
			t.Errorf("the error says %q", msg)
		}
	})
	t.Run("restic is stopped with the task", func(t *testing.T) {
		r := newPGRig(t)
		ctx, over := context.WithCancel(context.Background())
		defer over()
		r.tasks.run = func(id, op string, attempt int) {
			of := context.Background()
			if op == core.TaskOpApply {
				of = ctx
			}
			if err := r.proc.RunTask(of, id, op, attempt); err != nil {
				t.Errorf("RunTask %s: %v", op, err)
			}
		}
		r.fake.dump = func(cmd core.Cmd, stdout io.Writer) error {
			if slices.Contains(cmd.Args, "--no-lock") {
				return endless(cmd, stdout)
			}
			<-ctx.Done()
			return fmt.Errorf("platform: restic: %w", ctx.Err())
		}
		r.inst.pg.set(func(p *pgFake) {
			p.leaves = true
			p.load = func(ctx context.Context, c *pgCall) (int, string, error) { over(); return forever(ctx, c) }
		})
		if _, msg := r.text(overShop, errcode.Unavailable); !strings.HasPrefix(msg, "pg_restore in darkpanel-db-pg1 did not take the dump: ") {
			t.Errorf("the error says %q", msg)
		}
	})
	t.Run("restic still writes when the load has all it needs", func(t *testing.T) {
		r := newPGRig(t, onPG(func(p *pgFake) {
			p.load = func(context.Context, *pgCall) (int, string, error) {
				return 0, "", fmt.Errorf("dockerapi: exec attach: stdin: %w", dockerapi.ErrInputLeft)
			}
		}))
		r.restored(overShop)
	})
}

// tableRights is what the records of the restores say that the users have to get
// back.
func (r *dbRig) tableRights() (rights string) {
	r.t.Helper()
	if err := r.db.Read().QueryRow(`SELECT COALESCE(group_concat(rights, ''), 'none') FROM backups_restores`).Scan(&rights); err != nil {
		r.t.Error(err)
	}
	return rights
}

// A load in place makes the tables anew, with the rights of the dump. What the
// users of today may do with them is read before it, and given back after one
// that is committed or may be.
func TestUsersKeepTheirRights(t *testing.T) {
	const load, given = "load shop as LOADER in place", "give back some in shop"
	const back = "; " + itsWayBack
	has := onPG(func(p *pgFake) { p.rights = someRights })
	r := newPGRig(t, has)
	var during string
	r.inst.pg.onDo = func(what string) {
		if strings.HasPrefix(what, "load ") {
			during = r.tableRights()
		}
	}
	r.restored(overShop)
	if did := r.inst.pg.done(false); !slices.Equal(did[len(did)-3:], []string{load, given, "remove LOADER"}) {
		t.Errorf("the restore did %q, want the rights given back as soon as the load has ended", did)
	}
	if after := r.tableRights(); during != someRights || after != "" {
		t.Errorf("the record holds the rights %q during the load and %q after it, want them only until the users have them", during, after)
	}

	// One error that passes, such as of an application that holds a table, keeps
	// nobody's rights.
	r = newPGRig(t, has, onPG(func(p *pgFake) { p.fails[given] = &failing{20, "ERROR:  tuple concurrently updated"} }))
	r.restored(overShop)
	if owed := r.tableRights(); owed != "" {
		t.Errorf("after 20 tries that failed the record holds the rights %q", owed)
	}

	broke := errors.New("connection reset by peer")
	ends := func(state string) func(p *pgFake) {
		return func(p *pgFake) {
			p.ends = state
			p.load = func(context.Context, *pgCall) (int, string, error) { return 0, "", broke }
			p.watch = func() (string, []databases.Blocker) { return "77", nil }
		}
	}
	refuses := func(p *pgFake) { p.fails[given] = &failing{-1, "ERROR:  boom"} }
	const why = "a statement in darkpanel-db-pg1 failed with exit status 3: ERROR:  boom"
	const cut, broken = "pg_restore in darkpanel-db-pg1 did not take the dump: connection reset by peer; ", "the connection to the load broke: connection reset by peer"
	const eitherWay = "it is not known whether the load ended: database shop is either as it was before or holds the whole dump"
	for _, tt := range []struct {
		name   string
		change []func(p *pgFake)
		given  bool
		owed   string // what stays on record
		code   errcode.Code
		says   string
	}{
		{"a load that is rolled back", []func(*pgFake){ends("aborted")}, false, "", errcode.Unavailable, cut + "database shop is as it was before" + back},
		{"a statement that fails", []func(*pgFake){stderr("pg_restore: error: boom\n")}, false, "", errcode.DatabasesEngineRefused, "boom; database shop is as it was before" + back},
		{"a load that is committed", []func(*pgFake){ends("committed")}, true, "", errcode.Unavailable, "database shop holds the whole dump, but " + broken + back},
		{"a load that nobody knows of", []func(*pgFake){ends("unknown")}, true, "", errcode.Unavailable, cut + eitherWay + back},
		{"a load that nobody knows of, and no rights", []func(*pgFake){ends("unknown"), refuses}, true, someRights, errcode.Unavailable,
			cut + eitherWay + ", without the rights that its users had on its tables" + giveAgain + back},
		{"no rights", []func(*pgFake){refuses}, true, someRights, errcode.DatabasesEngineRefused,
			"database shop holds the whole dump, but " + noRightsBack + ": " + why + giveAgain + back},
		{"a broken load and no rights", []func(*pgFake){ends("committed"), refuses}, true, someRights, errcode.DatabasesEngineRefused,
			"database shop holds the whole dump, but " + noRightsBack + ": " + why + "; " + broken + giveAgain + back},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newPGRig(t, has)
			for _, change := range tt.change {
				r.inst.pg.set(change)
			}
			if _, msg := r.text(overShop, tt.code); msg != tt.says {
				t.Errorf("the error says\n%s\nwant\n%s", msg, tt.says)
			}
			if did := r.inst.pg.done(false); slices.Contains(did, given) != tt.given || !slices.Contains(did, "remove LOADER") {
				t.Errorf("the restore did %q; want the rights given back: %t", did, tt.given)
			}
			if owed := r.tableRights(); owed != tt.owed {
				t.Errorf("the record holds the rights %q, want %q", owed, tt.owed)
			}
		})
	}

	// A load as the superuser sets aside what he gives on later tables, which a
	// load that is rolled back does not bring back.
	t.Run("also those that a load as the superuser sets aside", func(t *testing.T) {
		const given, aside = "give back some in shop", "set aside in shop"
		for _, tt := range []struct {
			name   string
			change func(p *pgFake)
			loads  bool
			owed   string
			says   string
		}{
			{"rolled back", stderr("pg_restore: error: boom\n"), true, "", "boom; database shop is as it was before" + outsideIt + back},
			{"rolled back, and not given back", func(p *pgFake) { stderr("pg_restore: error: boom\n")(p); refuses(p) }, true, someRights,
				"boom; database shop is as it was before, without the rights that its users had on later tables" + giveAgain + outsideIt + back},
			{"not set aside", func(p *pgFake) { p.fails[aside] = &failing{-1, "ERROR:  boom"} }, false, "",
				"the rights that the superuser gives on later tables could not be set aside: " + why + "; database shop is as it was before" + back},
		} {
			t.Run(tt.name, func(t *testing.T) {
				r := newPGRig(t, has, onPG(tt.change))
				if _, msg := r.text(asSuperuser(overShop), errcode.DatabasesEngineRefused); msg != tt.says {
					t.Errorf("the error says\n%s\nwant\n%s", msg, tt.says)
				}
				did := r.inst.pg.done(false)
				if !slices.Contains(did, aside) || slices.Contains(did, "load shop as postgres in place") != tt.loads || did[len(did)-1] != given {
					t.Errorf("the restore did %q, want the rights given back last", did)
				}
				if owed := r.tableRights(); owed != tt.owed {
					t.Errorf("the record holds the rights %q, want %q", owed, tt.owed)
				}
			})
		}
	})
	t.Run("unless they cannot be read", func(t *testing.T) {
		r := newPGRig(t, onPG(func(p *pgFake) { p.fails["rights shop"] = &failing{-1, "ERROR:  boom"} }))
		cv, msg := r.text(overShop, errcode.DatabasesEngineRefused)
		if want := "what the users of database shop may do with its tables could not be read, so nothing was restored: " + why; msg != want {
			t.Errorf("the error says\n%s\nwant\n%s", msg, want)
		}
		if did := r.inst.pg.done(false); !slices.Equal(did, []string{"dump shop"}) || r.row(cv.ID) != "" {
			t.Errorf("the restore did %q and recorded %q, want no more than the dump", did, r.row(cv.ID))
		}
	})
	// A dump gives the rights last. One that was not read to its end leaves
	// tables without them, and the next restore over that database must not take
	// this for what its users have.
	t.Run("in a new database they are those of the dump", func(t *testing.T) {
		itsOwn := "7.8\nm" + strings.Repeat("\t\\N", 7) + "\n"
		broken := onPG(func(p *pgFake) {
			p.load = func(context.Context, *pgCall) (int, string, error) { return 0, "", broke }
			p.objects["shop_copy"] = 1
		})
		for _, tt := range []struct {
			name   string
			change []func(r *dbRig)
			owed   string
		}{
			{"a whole one", nil, ""},
			{"one that lacks a statement", []func(*dbRig){onPG(stderr(refusedC + ignored(1)))}, ""},
			{"one that broke off", []func(*dbRig){broken}, itsOwn},
		} {
			t.Run(tt.name, func(t *testing.T) {
				r := newPGRig(t, append(tt.change, has)...)
				if tt.change == nil {
					r.restored(intoCopy)
				} else if cv, _ := r.act("inplace", intoCopy); cv.State != core.StateFailed {
					t.Fatalf("the restore ended %s", cv.State)
				}
				if did := r.inst.pg.done(false); slices.ContainsFunc(did, func(what string) bool { return strings.HasPrefix(what, "give back ") }) {
					t.Errorf("the restore did %q", did)
				}
				if owed := r.tableRights(); owed != tt.owed {
					t.Errorf("the record holds the rights %q, want %q", owed, tt.owed)
				}
			})
		}
	})
}

// What a restore owes the users of a database is what the next one goes by,
// until they have it.
func TestRestoreGoesByWhatIsOwed(t *testing.T) {
	const theirs = "3.4\ntheirs\t\t\t\t\t\t\t\n"
	owes := func(target string, ago time.Duration) func(r *dbRig) {
		return func(r *dbRig) {
			r.exec(`INSERT INTO backups_restores (id, change_id, kind, snapshot, target, outcome, created_at, rights) VALUES ('C0', 'C0', 'database', ?, ?, 'failed', ?, ?)`,
				snapID(0), target, agentT0.Add(-ago).Format(timeFormat), theirs)
		}
	}
	fails := onPG(stderr("pg_restore: error: boom\n"))
	for _, tt := range []struct {
		name  string
		owes  func(r *dbRig)
		fails bool
		asks  string
		owed  string
	}{
		{"of the database", owes("pg1/shop", time.Hour), false, "rights shop after 3.4: theirs", ""},
		{"of the database, when it is rolled back", owes("pg1/shop", time.Hour), true, "rights shop after 3.4: theirs", theirs},
		{"of another", owes("pg1/other", time.Hour), false, "rights shop", theirs},
		{"long ago", owes("pg1/shop", 31*24*time.Hour), false, "rights shop", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newPGRig(t, tt.owes)
			if tt.fails {
				fails(r)
				_, _ = r.failed(overShop)
			} else {
				r.restored(overShop)
			}
			if did := r.inst.pg.done(true); !slices.Contains(did, tt.asks) {
				t.Errorf("the restore did %q, want %q", did, tt.asks)
			}
			if owed := r.tableRights(); owed != tt.owed {
				t.Errorf("the records hold the rights %q, want %q", owed, tt.owed)
			}
		})
	}
}

func TestViewsNotFilled(t *testing.T) {
	const failed = "pg_restore: error: could not execute query: ERROR:  permission denied for table secrets\nCommand was: REFRESH MATERIALIZED VIEW public.bare;\n\n\n" +
		"pg_restore: error: could not execute query: ERROR:  division by zero\nCommand was: REFRESH MATERIALIZED VIEW public.\"My V\";\n\n\n"
	views := holding("1259 TABLE public orders app", "1259 MATERIALIZED VIEW public bare app", "1259 MATERIALIZED VIEW public My V app", "1259 MATERIALIZED VIEW public gone app",
		"0 MATERIALIZED VIEW DATA public bare app", "0 MATERIALIZED VIEW DATA public My V app", "0 MATERIALIZED VIEW DATA public gone app")
	answer := func(code int, stderr string, err error) func(r *dbRig) {
		return onPG(func(p *pgFake) {
			p.views = func(context.Context, *pgCall) (int, string, error) { return code, stderr, err }
			p.objects["shop_copy"] = 1
		})
	}
	for _, in := range []RestoreInplaceInput{overShop, intoCopy} {
		r := newPGRig(t, views, answer(1, failed+ignored(2), nil))
		cv, out := r.restored(in)
		if want := []string{"public.bare", `public."My V"`}; !slices.Equal(out.ViewsNotFilled, want) || !strings.HasSuffix(r.row(cv.ID), " succeeded") {
			t.Errorf("the views without rows are %q and the record %q, want %q and a success", out.ViewsNotFilled, r.row(cv.ID), want)
		}
	}
	if _, out := newPGRig(t, views).restored(overShop); len(out.ViewsNotFilled) != 0 {
		t.Errorf("views that were filled are named: %q", out.ViewsNotFilled)
	}
	r := newPGRig(t, views, answer(0, "", errors.New("connection reset by peer")))
	if _, msg := r.text(overShop, errcode.Unavailable); msg != "database shop holds the whole dump, but its materialized views could not be filled: "+
		"pg_restore in darkpanel-db-pg1 did not take the dump: connection reset by peer; "+itsWayBack {
		t.Errorf("the error says %q", msg)
	}
	// They are told also when the restore then fails because of something else,
	// and so is what kept the others from being filled.
	const without = `; without rows are the materialized views public.bare, public."My V"`
	const gone = "pg_restore: error: could not execute query: server closed the connection unexpectedly\nCommand was: REFRESH MATERIALIZED VIEW public.bare;\n"
	onlyBare := strings.Split(failed, "\n\n\n")[0] + "\n"
	damaged := func(r *dbRig) {
		r.fake.dump = func(cmd core.Cmd, stdout io.Writer) error {
			_, _ = io.WriteString(stdout, "half a du")
			if slices.Contains(cmd.Args, "--no-lock") {
				return nil
			}
			return &platform.StreamExit{Code: 1, Stderr: "Fatal: pack file is damaged\n"}
		}
		r.inst.pg.set(func(p *pgFake) {
			p.load = func(_ context.Context, c *pgCall) (int, string, error) {
				return 0, "", fmt.Errorf("dockerapi: exec attach: stdin: %w", c.readErr)
			}
		})
	}
	stays := onPG(func(p *pgFake) { p.fails["remove LOADER"] = &failing{-1, "FATAL:  the database system is starting up"} })
	broken := answer(0, onlyBare, errors.New("connection reset by peer"))
	for _, tt := range []struct {
		name   string
		in     RestoreInplaceInput
		change []func(r *dbRig)
		code   errcode.Code
		says   string
	}{
		{"its user stays", overShop, []func(*dbRig){answer(1, failed+ignored(2), nil), stays}, errcode.DatabasesEngineRefused,
			"the dump was loaded into pg1/shop, but the temporary user LOADER could not be removed: a statement in darkpanel-db-pg1 failed with exit status 3: FATAL:  the database system is starting up; " +
				"the next restore into this instance tries again, and the user page shows how to do it by hand" + without + "; " + itsWayBack},
		{"a user gained rights", asSuperuser(intoCopy), []func(*dbRig){answer(1, failed+ignored(2), nil), raising("app")}, errcode.Unavailable,
			"the dump was loaded into pg1/shop_copy, and user app " + danger + without},
		{"restic fails after the dump", overShop, []func(*dbRig){answer(1, failed+ignored(2), nil), damaged}, errcode.BackupsResticFailed,
			"database shop holds the whole dump, but restic reported: Fatal: pack file is damaged" + without + "; " + itsWayBack},
		{"restic fails and the server stops", overShop, []func(*dbRig){answer(1, gone, nil), damaged}, errcode.DatabasesEngineRefused,
			"database shop holds the whole dump, but restic reported: Fatal: pack file is damaged; its materialized views could not be filled: " +
				"server closed the connection unexpectedly (REFRESH MATERIALIZED VIEW public.bare); without rows are the materialized views public.bare; " + itsWayBack},
		{"a new database lacks more, and the connection breaks", intoCopy, []func(*dbRig){onPG(stderr(rowRefused + ignored(1))), broken}, errcode.DatabasesEngineRefused,
			"database shop_copy holds the dump except for: the rows of table aa_orders: new row for relation …; its materialized views could not be filled: " +
				"pg_restore in darkpanel-db-pg1 did not take the dump: connection reset by peer; without rows are the materialized views public.bare"},
		{"the disk fills, and the server stops", intoCopy, []func(*dbRig){onPG(stderr("pg_restore: error: could not execute query: ERROR:  could not extend file: No space left on device\nCommand was: CREATE INDEX i;\n" + ignored(1))), answer(1, gone, nil)},
			errcode.BackupsNoSpace, "the disk of instance pg1 filled; database shop_copy holds the dump except for 1 statement, and its materialized views could not be filled: " +
				"make room there, drop the database and restore again; without rows are the materialized views public.bare"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, msg := newPGRig(t, append([]func(*dbRig){views}, tt.change...)...).text(tt.in, tt.code); unnamed(msg) != tt.says {
				t.Errorf("the error says\n%s\nwant\n%s", unnamed(msg), tt.says)
			}
		})
	}
	// In a database that lacks more than that, they are told with the rest.
	r = newPGRig(t, views, onPG(stderr(rowRefused+ignored(1))), answer(1, failed+"pg_restore: error: could not execute query: ERROR:  relation \"public.gone\" does not exist\n"+
		"Command was: REFRESH MATERIALIZED VIEW public.gone;\n"+ignored(3), nil))
	if _, msg := r.text(intoCopy, errcode.DatabasesEngineRefused); msg != "database shop_copy holds the dump except for: the rows of table aa_orders: new row for relation …; "+
		`without rows are the materialized views public.bare, public."My V"` {
		t.Errorf("the error says %q", msg)
	}
}

const danger = "gained rights over the whole instance meanwhile, such as a superuser's. Unless you wanted that, treat the instance as taken over: make a new one and restore into it"

// raising makes the load give users rights over the whole instance.
func raising(users ...string) func(r *dbRig) {
	return func(r *dbRig) {
		r.inst.pg.onDo = func(what string) {
			if !strings.HasPrefix(what, "load ") {
				return
			}
			r.inst.pg.set(func(p *pgFake) {
				p.facts.Users = slices.Clone(p.facts.Users)
				for _, name := range users {
					p.facts.Users = slices.DeleteFunc(p.facts.Users, func(u databases.LoadUser) bool { return u.Name == name })
					p.facts.Users = append(p.facts.Users, databases.LoadUser{Name: name})
				}
			})
		}
	}
}

func TestUsersWhoGainedRights(t *testing.T) {
	r := newPGRig(t, raising("app"))
	cv, msg := r.text(asSuperuser(overShop), errcode.Unavailable)
	if msg != "the dump was loaded into pg1/shop, and user app "+danger+"; "+itsWayBack || !strings.HasSuffix(r.row(cv.ID), " failed") {
		t.Errorf("the error says %q and the record %q", msg, r.row(cv.ID))
	}
	r = newPGRig(t, raising("web", "evil"))
	if _, msg := r.text(asSuperuser(intoCopy), errcode.Unavailable); msg != "the dump was loaded into pg1/shop_copy, and users evil and web "+danger {
		t.Errorf("the error says %q", msg)
	}
	// A name like that of a restore's user hides nobody.
	r = newPGRig(t, raising(oldLoader))
	if _, msg := r.text(asSuperuser(overShop), errcode.Unavailable); msg != "the dump was loaded into pg1/shop, and user "+oldLoader+" "+danger+"; "+itsWayBack {
		t.Errorf("the error says %q", msg)
	}
	// Statements act outside a transaction that is rolled back, too.
	r = newPGRig(t, raising("app"), onPG(stderr("pg_restore: error: boom\n")))
	if _, msg := r.text(asSuperuser(overShop), errcode.DatabasesEngineRefused); msg != "boom; database shop is as it was before"+outsideIt+"; user app "+danger+"; "+itsWayBack {
		t.Errorf("the error says %q", msg)
	}
	// Nobody gained anything, or the restore had no such rights to give.
	newPGRig(t).restored(asSuperuser(overShop))
	r = newPGRig(t, raising("reader"))
	r.restored(overShop)
	r = newPGRig(t, onPG(func(p *pgFake) {
		p.fails["facts postgres"] = &failing{-1, "FATAL:  the database system is in recovery mode"}
	}))
	if _, msg := r.text(asSuperuser(overShop), errcode.Unavailable); !strings.Contains(msg, "whether a user gained rights meanwhile is not known") {
		t.Errorf("the error says %q, want that the check could not be made", msg)
	}
}

func TestLoaderRemoval(t *testing.T) {
	const starting = "FATAL:  the database system is starting up"
	stays := func(loader, cause string) string {
		return "the temporary user " + loader + " could not be removed: a statement in darkpanel-db-pg1 failed with exit status 3: " + cause +
			"; the next restore into this instance tries again, and the user page shows how to do it by hand"
	}
	t.Run("is tried until the instance answers", func(t *testing.T) {
		r := newPGRig(t, onPG(func(p *pgFake) { p.fails["remove LOADER"] = &failing{20, starting} }))
		began := r.clock.Now()
		r.restored(overShop)
		if took := r.clock.Now().Sub(began); took < 20*tidyEvery {
			t.Errorf("20 tries that failed took %s, want %s between two", took, tidyEvery)
		}
	})
	t.Run("has its own time after views that took long", func(t *testing.T) {
		views := holding("1259 TABLE public orders app", "1259 MATERIALIZED VIEW public mv app", "0 MATERIALIZED VIEW DATA public mv app")
		for _, in := range []RestoreInplaceInput{overShop, intoCopy} {
			var r *dbRig
			r = newPGRig(t, views, onPG(func(p *pgFake) {
				p.fails["remove LOADER"] = &failing{20, starting}
				p.views = func(context.Context, *pgCall) (int, string, error) {
					r.clock.Advance(2 * tidyLimit)
					return 0, "", nil
				}
			}))
			r.restored(in)
		}
	})
	t.Run("fails the restore when it does not work", func(t *testing.T) {
		r := newPGRig(t, onPG(func(p *pgFake) { p.fails["remove LOADER"] = &failing{-1, starting} }))
		cv, msg := r.text(overShop, errcode.DatabasesEngineRefused)
		if want := "the dump was loaded into pg1/shop, but " + stays(databases.LoaderName(cv.ID), starting) + "; " + itsWayBack; msg != want {
			t.Errorf("the error says\n%s\nwant\n%s", msg, want)
		}
		tries := len(slices.DeleteFunc(r.inst.pg.done(false), func(what string) bool { return what != "remove LOADER" }))
		// The clock of the test goes on by more than what a pause needs.
		if most := int(tidyLimit / tidyEvery); tries < most/2 || tries > most {
			t.Errorf("the removal was tried %d times, want up to %d", tries, most)
		}
	})
	t.Run("is told beside a load that failed", func(t *testing.T) {
		r := newPGRig(t, onPG(stderr(refusedC)), onPG(func(p *pgFake) { p.fails["remove LOADER"] = &failing{-1, starting} }))
		cv, msg := r.text(overShop, errcode.BackupsSuperuserNeeded)
		if !strings.Contains(msg, noRights+"; "+stays(databases.LoaderName(cv.ID), starting)) {
			t.Errorf("the error says %q, want both", msg)
		}
		// What PostgreSQL says is for admins, whom this code does not keep it for.
		r = newPGRig(t, onPG(stderr("pg_restore: error: could not execute query: ERROR:  could not extend file \"base/1/2\": No space left on device\n")), onPG(func(p *pgFake) { p.fails["remove LOADER"] = &failing{-1, starting} }))
		if _, msg := r.text(overShop, errcode.BackupsNoSpace); strings.Contains(msg, "starting up") || !strings.Contains(msg, "could not be removed; the next restore") {
			t.Errorf("the error says %q, want that the user stays without PostgreSQL's words", msg)
		}
	})
	t.Run("tells of the first one that stays", func(t *testing.T) {
		r := newPGRig(t, holding("1259 TABLE public orders app", "1259 TABLE public its_own "+oldLoader), onPG(func(p *pgFake) {
			p.fails["remove LOADER"], p.fails["remove "+oldLoader] = &failing{-1, starting}, &failing{-1, starting}
		}))
		cv, msg := r.text(overShop, errcode.DatabasesEngineRefused)
		if !strings.HasPrefix(msg, "the dump was loaded into pg1/shop, but "+stays(databases.LoaderName(cv.ID), starting)) || strings.Contains(msg, oldLoader) {
			t.Errorf("the error says %q, want its own user named", msg)
		}
	})
	t.Run("tells why when that is not PostgreSQL's", func(t *testing.T) {
		r := newPGRig(t, onPG(stderr("pg_restore: error: could not execute query: ERROR:  could not extend file \"base/1/2\": No space left on device\n")))
		r.inst.pg.onDo = func(what string) {
			if strings.HasPrefix(what, "held by ") {
				r.inst.mu.Lock()
				r.inst.down = errors.New("connection refused")
				r.inst.mu.Unlock()
			}
		}
		if _, msg := r.text(overShop, errcode.BackupsNoSpace); !strings.Contains(msg, "could not be removed: databases: run a statement in darkpanel-db-pg1: connection refused; the next restore") {
			t.Errorf("the error says %q, want why the user stays", msg)
		}
	})
	t.Run("of an earlier restore fails nothing", func(t *testing.T) {
		r := newPGRig(t, onPG(func(p *pgFake) {
			p.facts.Left = []string{oldLoader}
			p.fails["remove "+oldLoader] = &failing{-1, starting}
		}))
		r.restored(overShop)
		tries := len(slices.DeleteFunc(r.inst.pg.done(false), func(what string) bool { return what != "remove "+oldLoader }))
		if tries != 1 {
			t.Errorf("the user of an earlier restore was tried %d times, want once", tries)
		}
		if has := r.inst.pg.budget["held by "+oldLoader]; has <= 0 || has > leftLimit {
			t.Errorf("its removal has %s, want at most %s", has, leftLimit)
		}
	})
}

func TestLoadTexts(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1,000", 13000: "13,000", 1234567: "1,234,567"} {
		if got := thousands(n); got != want {
			t.Errorf("thousands(%d) = %q, want %q", n, got, want)
		}
	}
	names := make([]string, 12)
	for i := range names {
		names[i] = "u" + strconv.Itoa(i)
	}
	for n, want := range map[int]string{1: "u0", 2: "u0 and u1", 3: "u0, u1 and u2", 10: "u0, u1, u2, u3, u4, u5, u6, u7, u8 and u9", 12: "u0, u1, u2, u3, u4, u5, u6, u7, u8, u9 and 2 more"} {
		if got := together(names[:n]); got != want {
			t.Errorf("together(%d names) = %q, want %q", n, got, want)
		}
	}
	for _, tt := range []struct{ locks, sessions, each, want int64 }{{9200, 100, 64, 128}, {6401, 100, 64, 128}, {13000, 100, 64, 256}, {100, 100, 128, 256}, {12801, 100, 128, 256}} {
		if got := locksFor(tt.locks, databases.LoadFacts{Sessions: tt.sessions, LocksEach: tt.each}); got != tt.want {
			t.Errorf("locksFor(%d) with %d for each of %d = %d, want %d", tt.locks, tt.each, tt.sessions, got, tt.want)
		}
	}
}
