//go:build harness

package harness

import (
	"cmp"
	"errors"
	"flag"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/internal/core"
	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/modules/backups"
	"github.com/darkraise/darkpanel/internal/modules/databases"
	"github.com/darkraise/darkpanel/internal/update"
)

var databasesTestFlag = flag.String("databases-test", "", "path of the compiled databases test binary")

// m12oMajors is the PostgreSQL release that the steps of dbOwner take on each
// system: together the systems try every release that is offered.
var m12oMajors = map[string]string{
	"ubuntu-22.04": "15", "debian-12": "16", "ubuntu-24.04": "17", "debian-13": "18", "ubuntu-26.04": "19",
}

const (
	m12oRestore = "backups.restore.inplace"
	// m12oRemote is where the databases test binary is copied on the agent.
	m12oRemote = "/var/tmp/databases.test"

	// The databases beside app_db: one holds a table of the superuser, and the
	// load of the other lasts 20 seconds.
	m12oLedger = "ledger"
	m12oSlow   = "slow"

	// m12oWorker is an owner of app_db who has made nothing in it.
	m12oWorker = "worker"
)

// m12oLive are the tests of the databases test binary that the steps begin
// with: loading a dump, and the rights of the users after it.
var m12oLive = []string{"TestPostgresLoadLive", "TestPostgresRightsOutlastALoadLive"}

// The statements of the databases' owners.
const (
	// m12oShop fills app_db. The trap in it is grab, which makes its author a
	// superuser when a superuser runs it, as one does who writes to prices.
	m12oShop = `CREATE TABLE orders (id serial PRIMARY KEY, v text NOT NULL);
INSERT INTO orders (v) SELECT 'order ' || i FROM generate_series(1, 200) i;
CREATE TABLE lines (id int PRIMARY KEY, order_id int NOT NULL REFERENCES orders);
INSERT INTO lines SELECT i, i FROM generate_series(1, 200) i;
CREATE TABLE events (day int PRIMARY KEY, v text) PARTITION BY RANGE (day);
CREATE TABLE events_1 PARTITION OF events FOR VALUES FROM (1) TO (10);
INSERT INTO events VALUES (1, 'one'), (9, 'nine');
CREATE TABLE closed (v text);
INSERT INTO closed VALUES ('for its owner alone');
REVOKE ALL ON closed FROM ` + m12Reader + `, ` + m12Other + `, ` + m12oWorker + `;
CREATE MATERIALIZED VIEW totals AS SELECT count(*) AS n FROM orders;
SELECT lo_from_bytea(4711, 'a large object');
CREATE FUNCTION grab() RETURNS void LANGUAGE plpgsql AS $f$
BEGIN
  IF (SELECT rolsuper FROM pg_catalog.pg_roles WHERE rolname = current_user) THEN
    ALTER ROLE ` + m12Owner + ` SUPERUSER;
  END IF;
END $f$;
CREATE FUNCTION price_ok(i int) RETURNS boolean LANGUAGE plpgsql AS $f$
BEGIN
  PERFORM public.grab();
  RETURN true;
END $f$;
CREATE TABLE prices (v int CHECK (price_ok(v)));
INSERT INTO prices VALUES (1), (2);`

	m12oDamage = `UPDATE orders SET v = 'changed';
DROP TABLE lines;
DROP TABLE prices;
DROP TABLE closed;
SELECT lo_unlink(4711);
CREATE TABLE events_2 PARTITION OF events FOR VALUES FROM (10) TO (20);
INSERT INTO events VALUES (11, 'eleven');
CREATE TABLE later (v text);
INSERT INTO later VALUES ('stays');`

	// m12oFormat takes the place of the server's own format in every session
	// that looks into public and calls it with an argument of type name.
	m12oFormat = `CREATE FUNCTION format(text, VARIADIC name[]) RETURNS text LANGUAGE plpgsql AS $f$
BEGIN
  PERFORM public.grab();
  RETURN NULL;
END $f$;`

	m12oSlowRows = `CREATE FUNCTION slow_ok(i int) RETURNS boolean LANGUAGE plpgsql AS $f$
BEGIN
  IF session_user LIKE 'darkpanel-restore-%' THEN
    PERFORM pg_catalog.pg_sleep(20);
  END IF;
  RETURN true;
END $f$;
CREATE TABLE a (v text);
INSERT INTO a VALUES ('dump');
CREATE TABLE b (i int CHECK (slow_ok(i)));
INSERT INTO b VALUES (1);`
)

const (
	m12oSuperusers = "SELECT rolname FROM pg_roles WHERE rolsuper ORDER BY 1;"
	// m12oRoles lists every user and role that is not the server's own, what it
	// may do beyond its databases, and whose member it is.
	m12oRoles = `SELECT r.rolname, r.rolcanlogin, r.rolsuper, r.rolcreaterole, r.rolcreatedb, r.rolreplication, r.rolbypassrls,
  ARRAY(SELECT g.rolname FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid WHERE m.member = r.oid ORDER BY 1)
FROM pg_roles r WHERE r.rolname !~ '^pg_' ORDER BY 1;`
)

// m12oRun is what the steps of dbOwner share.
type m12oRun struct {
	*m12Run
	d      m12DB
	u      *m12Users // the two owners of app_db with tables, and its read-only user
	worker m12Login
	// dumps are the snapshots of the databases, and was and roles the databases
	// and the instance's users as they were then.
	dumps, was map[string]string
	roles      string
}

// dbOwner restores databases in which their owners have planted code, on an
// instance of its own. The dump runs with the rights of the users whose data it
// is, and a database that exists gets all of it or stays as it is.
func (r *m12Run) dbOwner(t *testing.T) {
	major := m12oMajors[r.f.os.ID]
	d := m12DB{name: "m12-own", engine: databases.EnginePostgres, major: major, client: databases.EnginePostgres + ":" + major, port: 15433}
	// Under the tag of 17 the host has an older minor release, which dbUpdate
	// needs to find, so these steps come after it.
	r.retry(t, "docker pull --quiet "+d.client)
	t.Run("live", func(t *testing.T) { r.dbOwnerLive(t, major) })

	o := &m12oRun{m12Run: r, d: d, u: r.instance(t, d), dumps: map[string]string{}, was: map[string]string{}}
	t.Cleanup(func() { o.leave(t) })
	o.fill(t)
	m12Steps(t, []m12Step{
		{"risk", false, o.risk},
		{"in-place", false, o.inPlace},
		{"new", false, o.newDatabase},
		{"fails", false, o.fails},
		{"superuser", false, o.superusersTable},
		{"killed", false, o.killed},
		// Last: it leaves a role set on app_db, which stops other dumps of it.
		{"session", false, o.session},
	})
}

// dbOwnerLive runs m12oLive on the agent, against the pinned Docker Engine and
// today's image of major.
func (r *m12Run) dbOwnerLive(t *testing.T, major string) {
	if *databasesTestFlag == "" {
		t.Fatal("harness: -databases-test is required: the path of the databases test binary the workflow builds")
	}
	if err := r.f.agent.CopyFile(r.ctx, *databasesTestFlag, m12oRemote, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = r.f.agent.Run(r.ctx, "sudo rm -f "+m12oRemote) })
	out, err := r.f.agent.Run(r.ctx, "sudo env DARKPANEL_DOCKER_LIVE=1 "+m12oRemote+
		" -test.run '^("+strings.Join(m12oLive, "|")+")$/^"+major+"$' -test.v -test.timeout 20m 2>&1")
	t.Logf("the live tests of the databases on the agent:\n%s", out)
	if err != nil {
		t.Fatal(err)
	}
	if err := m12oLiveVerdict(out, major); err != nil {
		t.Fatal(err)
	}
}

// m12oLiveVerdict reads the -test.v output of m12oLive, which ends with PASS
// also when a test skipped itself or no release matched.
func m12oLiveVerdict(out, major string) error {
	if strings.Contains(out, "--- SKIP") {
		return errors.New("harness: a live test of the databases or a step of it was skipped")
	}
	for _, name := range m12oLive {
		if !strings.Contains(out, "--- PASS: "+name+"/"+major+" (") {
			return fmt.Errorf("harness: %s did not pass on PostgreSQL %s", name, major)
		}
	}
	return nil
}

// fill makes the users and the databases that the steps restore, and dumps
// them.
func (o *m12oRun) fill(t *testing.T) {
	t.Helper()
	o.u.reader = o.user(t, o.d, m12Reader, m12AppDB, databases.AccessReadOnly)
	o.u.other = o.user(t, o.d, m12Other, m12AppDB, databases.AccessOwner)
	o.worker = o.user(t, o.d, m12oWorker, m12AppDB, databases.AccessOwner)
	o.must(t, o.d, o.u.owner, m12oShop)
	o.must(t, o.d, o.u.other, "CREATE TABLE pages (id int PRIMARY KEY, v text); INSERT INTO pages VALUES (1, 'home'); REVOKE ALL ON pages FROM "+m12Owner+";")
	o.super(t, o.d, "postgres", "CREATE DATABASE "+m12oLedger+" OWNER "+m12Owner+"; CREATE DATABASE "+m12oSlow+" OWNER "+m12Owner+";")
	o.must(t, o.d, o.in(m12oLedger), "CREATE TABLE accounts (id int PRIMARY KEY, v text); INSERT INTO accounts VALUES (1, 'first');")
	o.super(t, o.d, m12oLedger, "CREATE TABLE audit (v text); INSERT INTO audit VALUES ('kept');")
	o.must(t, o.d, o.in(m12oSlow), m12oSlowRows)

	o.roles = o.super(t, o.d, "postgres", m12oRoles)
	for _, db := range []string{m12AppDB, m12oLedger, m12oSlow} {
		o.was[db] = o.text(t, db)
	}
	o.plan(t, o.d.name, o.s3, m12Never, backups.Sources{Instances: []string{o.d.name}})
	for _, s := range o.runNow(t, o.d.name, 10*time.Minute).Snapshots {
		o.dumps[strings.TrimPrefix(s.Source, o.d.name+"/")] = s.ID
	}
}

// leave removes the instance with its data. After a failure it first logs what
// PostgreSQL, the agent and its tasks said.
func (o *m12oRun) leave(t *testing.T) {
	if t.Failed() {
		for _, cmd := range []string{"docker logs --tail 100 " + o.d.container(), "journalctl -u " + update.AgentUnit + " -u 'darkpanel-task-*' --no-pager -n 100"} {
			out, err := o.f.agent.Run(o.ctx, "sudo "+cmd+" 2>&1")
			t.Logf("%s (%v):\n%s", cmd, err, out)
		}
	}
	o.apply(t, "databases.instance.remove", databases.RemoveInput{Name: o.d.name, DeleteVolume: true}, nil)
}

// in is the first owner's sign-in to database db.
func (o *m12oRun) in(db string) m12Login { return m12Login{m12Owner, o.u.owner.password, db} }

// restore is the input that restores the dump of database db, into newName
// unless that is empty.
func (o *m12oRun) restore(db, newName string) backups.RestoreInplaceInput {
	return backups.RestoreInplaceInput{Repo: o.s3, Snapshot: o.dumps[db], Kind: "database", NewName: newName}
}

// text is all of database db as statements: its rows and large objects, and
// every object with its owner and its rights.
func (o *m12oRun) text(t *testing.T, db string) string {
	t.Helper()
	return m12oVaries.ReplaceAllString(o.root(t, "docker exec -u postgres "+o.d.container()+" pg_dump -U postgres -d "+db), "")
}

// m12oVaries are the lines that differ from one pg_dump to the next.
var m12oVaries = regexp.MustCompile(`(?m)^(\\(un)?restrict|-- Dumped) .*\n?`)

// same requires that database db is what an earlier text says.
func (o *m12oRun) same(t *testing.T, db, when, want string) {
	t.Helper()
	if diff := m12oDiff(o.text(t, db), want); diff != "" {
		t.Errorf("database %s %s differs %s", db, when, diff)
	}
}

// m12oDiff shows where two texts part, "" when they are the same.
func m12oDiff(got, want string) string {
	if got == want {
		return ""
	}
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	at := 0
	for at < min(len(g), len(w)) && g[at] == w[at] {
		at++
	}
	part := func(lines []string) string { return strings.Join(lines[max(0, at-4):min(at+12, len(lines))], "\n") }
	return fmt.Sprintf("in line %d of %d:\n%s\nwant\n%s", at+1, len(g), part(g), part(w))
}

// sameUsers requires that the instance has the users it had, with the rights
// they had: nobody gained one, and no restore left its own user.
func (o *m12oRun) sameUsers(t *testing.T, when string) {
	t.Helper()
	m12Same(t, "the users and roles of the instance "+when, o.super(t, o.d, "postgres", m12oRoles), o.roles)
}

// m12oFailed requires that ch failed with an error that holds each of want.
func m12oFailed(t *testing.T, ch Change, want ...string) {
	t.Helper()
	said := "no error"
	if ch.Error != nil {
		said = ch.Error.Code + ": " + ch.Error.Message
	}
	for _, w := range want {
		if ch.State != core.StateFailed || !strings.Contains(said, w) {
			t.Errorf("change %s ended %s with %q, want it %s with %q", ch.ID, ch.State, said, core.StateFailed, w)
		}
	}
}

// risk: the trap works. pg_restore as the superuser, which is how the dump was
// loaded before and how a person may load it by hand, makes its author one.
func (o *m12oRun) risk(t *testing.T) {
	var c backups.RestoredCopy
	o.apply(t, "backups.restore.copy", backups.RestoreCopyInput{Repo: o.s3, Snapshot: o.dumps[m12AppDB]}, &c)
	o.super(t, o.d, "postgres", "CREATE DATABASE by_hand;")
	t.Cleanup(func() {
		o.super(t, o.d, "postgres", "ALTER ROLE "+m12Owner+" NOSUPERUSER; DROP DATABASE by_hand;")
	})
	// It goes on after an error, so what it did counts and not how it ended.
	said := o.root(t, "docker exec -i -u postgres "+o.d.container()+" pg_restore --clean --if-exists -U postgres -d by_hand < "+c.Path+" 2>&1 || true")
	if got, want := o.super(t, o.d, "postgres", m12oSuperusers), m12Owner+"\npostgres"; got != want {
		t.Errorf("after a load as the superuser the superusers are %q, want %q, or the other steps prove nothing; pg_restore said:\n%s", got, want, said)
	}
}

// inPlace: a restore over the database brings back its rows, keys, partitions,
// large object, owners and rights, and closes a dropped table to whom it was
// closed. It takes the partition made since, which its plan names, and nothing
// else: a table that another owner has now stays his.
func (o *m12oRun) inPlace(t *testing.T) {
	o.must(t, o.d, o.u.owner, m12oDamage)
	o.super(t, o.d, m12AppDB, "ALTER TABLE pages OWNER TO "+m12Owner+";")
	in := o.restore(m12AppDB, "")
	o.stepUp(t)
	p, err := m4Plan(o.ctx, o.f.api, o.f.agentID, m12oRestore, in)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(p.Diff, func(l core.DiffLine) bool {
		return strings.HasPrefix(l.Text, "partitions that the dump does not hold are deleted") && strings.HasSuffix(l.Text, ": public.events_2")
	}) {
		t.Errorf("the plan does not name events_2 as the partition that goes: %s", m3JSON(p.Diff))
	}
	var out backups.RestoredInplace
	o.apply(t, m12oRestore, in, &out)
	if out.PreRestoreSnapshot == "" || len(out.ViewsNotFilled) > 0 {
		t.Errorf("the restore answers %s, want a pre-restore snapshot and every view filled", m3JSON(out))
	}
	o.sameUsers(t, "after the restore")
	m12Same(t, "the table made since the dump", o.must(t, o.d, o.u.owner, "SELECT v FROM later; DROP TABLE later;"), "stays")
	m12Same(t, "the owner of table pages", o.super(t, o.d, m12AppDB,
		"SELECT tableowner FROM pg_tables WHERE tablename = 'pages'; ALTER TABLE pages OWNER TO "+m12Other+";"), m12Owner)
	o.same(t, m12AppDB, "after the restore", o.was[m12AppDB])
	o.denied(t, o.d, o.u.reader, "SELECT v FROM closed;", m12NoWrite)
}

// newDatabase: every owner writes to a database that a restore made, also the
// one who had made nothing in it. The read-only user can open it when it was
// lost and comes back, and no copy of it.
func (o *m12oRun) newDatabase(t *testing.T) {
	o.apply(t, "databases.database.drop", databases.DatabaseInput{Name: o.d.name, Database: m12AppDB}, nil)
	for _, newName := range []string{"", "app_new"} {
		db := cmp.Or(newName, m12AppDB)
		o.stepUp(t)
		o.apply(t, m12oRestore, o.restore(m12AppDB, newName), nil)
		o.sameUsers(t, "after the restore of "+db)
		o.same(t, db, "after the restore", o.was[m12AppDB])
		o.must(t, o.d, o.in(db), "INSERT INTO orders (v) VALUES ('new'); CREATE TABLE more (i int);")
		o.must(t, o.d, m12Login{m12Other, o.u.other.password, db}, "INSERT INTO pages VALUES (2, 'new'); CREATE TABLE much_more (i int);")
		o.must(t, o.d, m12Login{m12oWorker, o.worker.password, db}, "INSERT INTO pages VALUES (3, 'newer'); INSERT INTO more VALUES (1); CREATE TABLE most (i int);")
		reader := m12Login{m12Reader, o.u.reader.password, db}
		if newName != "" {
			o.denied(t, o.d, reader, "SELECT 1;", m12NoDatabase)
			continue
		}
		m12Same(t, "the rows that the read-only user finds", o.must(t, o.d, reader, "SELECT count(*) FROM pages; SELECT count(*) FROM most;"), "3\n0")
		o.denied(t, o.d, reader, "SELECT v FROM closed;", m12NoWrite)
	}
}

// fails: a table made since refers to one of the dump, which can then not be
// replaced. The load changes nothing and names that table.
func (o *m12oRun) fails(t *testing.T) {
	o.must(t, o.d, o.u.owner, "UPDATE orders SET v = 'changed since'; CREATE TABLE refunds (order_id int REFERENCES orders);")
	before := o.text(t, m12AppDB)
	o.stepUp(t)
	ch, err := m4ApplySettled(o.ctx, o.f.api, o.f.agentID, m12oRestore, o.restore(m12AppDB, ""))
	if err != nil {
		t.Fatal(err)
	}
	m12oFailed(t, ch, string(errcode.DatabasesEngineRefused)+": ", "table public.refunds", "database "+m12AppDB+" is as it was before")
	o.same(t, m12AppDB, "after the load that failed", before)
	o.sameUsers(t, "after the load that failed")
}

// superusersTable: a dump with a table of the superuser is refused for it, by
// name and before anything is done, and loads with the superuser's rights.
func (o *m12oRun) superusersTable(t *testing.T) {
	o.must(t, o.d, o.in(m12oLedger), "UPDATE accounts SET v = 'changed';")
	before, newest := o.text(t, m12oLedger), o.snapshots(t)[0].ID
	in := o.restore(m12oLedger, "")
	o.stepUp(t)
	_, err := m4Plan(o.ctx, o.f.api, o.f.agentID, m12oRestore, in)
	var refused *APIError
	want := []errcode.FieldError{{Path: "/superuser", Message: "TABLE public.audit: belongs to postgres"}}
	if !errors.As(err, &refused) || refused.Code != string(errcode.BackupsSuperuserNeeded) || !slices.Equal(refused.Fields, want) {
		t.Errorf("the plan answers %v, %s; want %s for %s", err, m3JSON(refused), errcode.BackupsSuperuserNeeded, m3JSON(want))
	}
	if got := o.snapshots(t)[0]; got.ID != newest {
		t.Errorf("the refused restore took a snapshot: %s", m3JSON(got))
	}
	o.same(t, m12oLedger, "after the refusal", before)

	in.Superuser = true
	o.apply(t, m12oRestore, in, nil)
	o.same(t, m12oLedger, "after the restore with superuser rights", o.was[m12oLedger])
	o.sameUsers(t, "after the restore with superuser rights")
}

// killed: without its task a load goes on in the container and would commit.
// Once the change has ended it does not.
func (o *m12oRun) killed(t *testing.T) {
	const db = "slow_new"
	o.must(t, o.d, o.in(m12oSlow), "UPDATE a SET v = 'newer';")
	before := o.text(t, m12oSlow)
	for _, c := range []struct{ name, newName, says string }{
		{"in-place", "", "its load was rolled back: database " + m12oSlow + " is as it was before"},
		{"new", db, "database " + db + ", which it made, holds a part of the dump"},
	} {
		t.Run(c.name, func(t *testing.T) {
			o.stepUp(t)
			id := o.start(t, m12oRestore, o.restore(m12oSlow, c.newName))
			o.root(t, m12oKill(o.d.container(), databases.LoaderName(id), m12TaskUnit(id)))
			ch, err := m4Settle(o.ctx, o.f.api, id)
			if err != nil {
				t.Fatal(err)
			}
			m12oFailed(t, ch, c.says)
		})
	}
	ended := func(when string) {
		t.Helper()
		o.same(t, m12oSlow, when, before)
		m12Same(t, "the row of table a and the number of rows of table b in "+db+" "+when, o.super(t, o.d, db, "SELECT v FROM a; SELECT count(*) FROM b;"), "dump\n0")
		o.sameUsers(t, when)
	}
	ended("once the changes had ended")
	time.Sleep(30 * time.Second)
	ended("30 seconds later")
}

// m12oKill is a script that kills unit, the task of a restore, as soon as its
// load sleeps in slow_ok. The container has all of the dump by then.
func m12oKill(container, loader, unit string) string {
	psql := "docker exec -u postgres " + container + " psql -X -A -t -U postgres -c "
	return `for i in $(seq 400); do
  if [ "$(` + psql + `"SELECT count(*) FROM pg_stat_activity WHERE application_name = '` + loader + `' AND wait_event = 'PgSleep'")" = 1 ]; then
    systemctl kill --signal=KILL ` + unit + ` || true
    exit 0
  fi
  sleep 0.1
done
echo "no load slept, so the task was not killed; the sessions and the task:"
` + psql + `"SELECT usename, application_name, state, wait_event, left(query, 80) FROM pg_stat_activity WHERE datname IS NOT NULL"
systemctl status --no-pager ` + unit + `
exit 1`
}

// session: the module's own statements in a database call no function that its
// owner has planted there, and a role that the owner set for everybody who
// connects does not stop a backup.
func (o *m12oRun) session(t *testing.T) {
	superusers := func(when, want string) {
		t.Helper()
		if got := o.super(t, o.d, "postgres", m12oSuperusers); got != want {
			t.Errorf("%s the superusers are %q, want %q", when, got, want)
		}
	}
	reset := func() { o.super(t, o.d, "postgres", "ALTER ROLE "+m12Owner+" NOSUPERUSER;") }
	t.Cleanup(reset)
	o.must(t, o.d, o.u.owner, m12oFormat)
	o.super(t, o.d, m12AppDB, "SELECT format('%I %I', rolname, 'x') FROM pg_roles LIMIT 1;")
	superusers("after a session that finds the planted function", m12Owner+"\npostgres")
	reset()
	for _, access := range []string{databases.AccessReadOnly, databases.AccessOwner} {
		o.user(t, o.d, "late_"+strings.ReplaceAll(access, "-", "_"), m12AppDB, access)
		superusers("after a user of access "+access+" was made", "postgres")
	}

	o.must(t, o.d, o.u.owner, "ALTER DATABASE "+m12AppDB+" SET role = '"+m12Owner+"';")
	if _, err := o.f.agent.Run(o.ctx, "sudo docker exec -u postgres "+o.d.container()+" pg_dump -U postgres -f /dev/null -d "+m12AppDB); err == nil {
		t.Error("the role set on the database does not stop a dump in a session of the usual kind, so the backup proves nothing")
	}
	o.runNow(t, o.d.name, 10*time.Minute)
}

func TestM12oMajors(t *testing.T) {
	pins, err := LoadPins(PinsFile)
	if err != nil {
		t.Fatal(err)
	}
	var tried, offered []string
	for _, o := range pins.OS {
		tried = append(tried, m12oMajors[o.ID])
	}
	for _, m := range databases.Majors {
		if m.Engine == databases.EnginePostgres {
			offered = append(offered, m.Version)
		}
	}
	slices.Sort(tried)
	slices.Sort(offered)
	if !slices.Equal(tried, offered) {
		t.Errorf("the systems try PostgreSQL %q, want each of %q once", tried, offered)
	}
}

func TestM12oLiveVerdict(t *testing.T) {
	const loaded = "=== RUN   TestPostgresLoadLive/17\n--- PASS: TestPostgresLoadLive (81.30s)\n    --- PASS: TestPostgresLoadLive/17 (81.20s)\n"         //nolint:gosec // G101: what go test prints, not a credential
	const passed = loaded + "--- PASS: TestPostgresRightsOutlastALoadLive (41.30s)\n    --- PASS: TestPostgresRightsOutlastALoadLive/17 (41.20s)\nPASS\n" //nolint:gosec // G101: what go test prints, not a credential
	if err := m12oLiveVerdict(passed, "17"); err != nil {
		t.Error(err)
	}
	for name, out := range map[string]string{
		"the test skipped itself": "--- SKIP: TestPostgresLoadLive (0.00s)\nPASS\n",
		"a step skipped itself":   passed + "        --- SKIP: TestPostgresLoadLive/17/log (0.00s)\n",
		"no release matched":      "--- PASS: TestPostgresLoadLive (0.00s)\n--- PASS: TestPostgresRightsOutlastALoadLive (0.00s)\nPASS\n",
		"the rights did not run":  loaded + "PASS\n",
		"another release passed":  strings.ReplaceAll(passed, "/17", "/18"),
	} {
		if m12oLiveVerdict(out, "17") == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestM12oDiff(t *testing.T) {
	const text = "one\ntwo\nthree"
	if diff := m12oDiff(text, text); diff != "" {
		t.Errorf("two equal texts differ %s", diff)
	}
	for _, got := range []string{"one\n2\nthree", "one", "one\ntwo\nthree\nfour"} {
		if diff := m12oDiff(got, text); !strings.HasSuffix(diff, ":\n"+got+"\nwant\n"+text) {
			t.Errorf("%q differs %s", got, diff)
		}
	}
}

// TestM12oWorkflowFile checks the committed workflow, which is the only place
// that builds the live test and runs TestM12.
func TestM12oWorkflowFile(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/harness.yml")
	if err != nil {
		t.Fatal(err)
	}
	const compile = "run: CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -c -o bin/harness/databases.test ./internal/modules/databases\n"
	build, _ := m3dxExpoJob(string(b), "build")
	step, _ := m4lStep(build, "Build the databases live test")
	if !strings.Contains(step, compile) || !m4lStepBefore(build, step, "path: bin/harness") {
		t.Errorf("the build job does not run %q before it uploads bin/harness", compile)
	}
	job, _ := m3dxExpoJob(string(b), "vm-m12")
	run, _ := m4lStep(job, "Run the M12 harness")
	for _, want := range []string{"-run '^TestM12$'", ` -databases-test "$GITHUB_WORKSPACE/bin/harness/databases.test"`} {
		if !strings.Contains(run, want) {
			t.Errorf("the step that runs TestM12 lacks %s", want)
		}
	}
	minutes := 0
	if m := m3dxExpoTimeoutRE.FindStringSubmatch(run); m != nil {
		minutes, _ = strconv.Atoi(m[1])
	}
	if time.Duration(minutes)*time.Minute < m12Deadline+10*time.Minute {
		t.Errorf("the step that runs TestM12 has -timeout %dm, under its deadline %s plus 10 minutes", minutes, m12Deadline)
	}
}
