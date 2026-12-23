package databases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// A dump of a PostgreSQL database is loaded by a temporary user, the loader,
// who is a member of the users whose data the dump touches and of nobody
// else. What an ordinary user planted in a dump therefore gains nothing by
// being restored.

// The names of loaders. No user that Darkpanel makes for others has a hyphen
// in its name.
const (
	loaderPrefix = "darkpanel-restore-"
	loaderName   = loaderPrefix + `[0-9A-Z]{26}`
	loaderForm   = `^` + loaderName + `$`
	helperSuffix = "-owners"
)

var loaderPattern = lazyregexp.New(loaderForm)

// pgIsLoader tells the loaders among the rows of pg_roles, by the expiry date
// also from somebody else's user of such a name.
const pgIsLoader = `rolname ~ '` + loaderForm + `' AND rolvaliduntil = to_timestamp(0)`

// LoaderName is the loader of the restore that change changeID makes. Every
// restore has its own, because an owner can keep one from being removed.
func LoaderName(changeID string) string { return loaderPrefix + changeID }

// loaderVars are the names a statement about a loader takes. The helper is
// the role through which the loader's users may create in each other's
// schemas while it loads.
func loaderVars(loader string) map[string]string {
	return map[string]string{"loader": loader, "helper": loader + helperSuffix}
}

// loaderOf is the loader that role is or is the helper of.
func loaderOf(role string) (string, bool) {
	loader := strings.TrimSuffix(role, helperSuffix)
	return loader, loaderPattern.MatchString(loader)
}

// Volume is the Docker volume that holds the instance's data.
func (i Instance) Volume() string { return volumeName(i.Name) }

// pgMajor is the number of a PostgreSQL release series.
func pgMajor(version string) int {
	n, _ := strconv.Atoi(version)
	return n
}

// pgOptions are the settings of every session that Darkpanel opens in inst,
// as an environment variable. The owner of a database can change most settings
// for everybody who connects to it, and these win over that. With others a
// function of the owner would stand in for one of the server's in the
// superuser's session, the session would lose its rights or end, a new user
// could not sign in, a row would be loaded as another one, names would read
// differently from one session to the next, or a reason for a failure would
// stand among hundreds of other lines. A server ends a session for a setting
// that it does not know, and an instance may run the first release of its
// series, so none that a later one brought can be here, such as
// restrict_nonsystem_relation_kind.
func pgOptions(inst Instance) string {
	options := "PGOPTIONS=-c search_path=pg_catalog,pg_temp -c role=none -c default_transaction_read_only=off -c local_preload_libraries=" +
		" -c statement_timeout=0 -c lock_timeout=0 -c idle_in_transaction_session_timeout=0 -c idle_session_timeout=0" +
		" -c client_encoding=UTF8 -c password_encryption=scram-sha-256 -c array_nulls=on -c client_min_messages=notice"
	if pgMajor(inst.Major) >= 16 {
		options += " -c scram_iterations=" + strconv.Itoa(pgVerifierRounds)
	}
	if pgMajor(inst.Major) >= 17 {
		options += " -c transaction_timeout=0"
	}
	return options
}

// pgSession is the environment of the commands that Darkpanel runs in inst as
// the superuser. Beside pgOptions it keeps what a statement that fails holds,
// a password or a row, out of the server's log, which more people can read
// than the database: not even the error itself is logged, because code in the
// database can write a row into its words. pgMakeLoader does the same for a
// loader.
func pgSession(inst Instance) []string {
	return []string{pgOptions(inst) + " -c log_min_messages=fatal -c log_min_error_statement=panic -c log_error_verbosity=terse"}
}

// withIDs runs pg_restore on the entries whose ids stand before the dump in
// its input, as WithIDs puts them there: one argument has no room for the ids
// of a large dump. The file that holds them is gone before pg_restore starts,
// which reads it through the open descriptor. When it cannot be written whole,
// pg_restore does not start: it would load the entries that it finds there,
// drop what they replace, and end well.
const withIDs = `f=$(mktemp) || exit 1; exec 3<"$f"; ` +
	`while IFS= read -r l && [ "$l" != . ]; do printf "%s\n" "$l" || ` +
	`{ rm -f "$f"; echo "pg_restore: error: could not write the list of entries to $f" >&2; exit 1; }; ` +
	`done >"$f"; rm -f "$f"; exec "$@"`

func pgRestoreCmd(inst Instance, args ...string) dockerapi.ExecCreate {
	return dockerapi.ExecCreate{Cmd: append([]string{"sh", "-c", withIDs, "sh", "pg_restore", "-L", "/dev/fd/3"}, args...),
		User: "postgres", Env: pgSession(inst), AttachStdin: true}
}

// DumpListCmd is the command that prints the list of the dump in its input,
// which ChooseLoad reads. It needs no more than the dump's start.
func DumpListCmd(inst Instance) dockerapi.ExecCreate {
	return dockerapi.ExecCreate{Cmd: []string{"pg_restore", "-l", "-C"}, User: "postgres", Env: pgSession(inst), AttachStdin: true}
}

// DumpNamesCmd is the command that prints the statements of the entries that
// WithIDs puts before a dump, for ChooseLoad and LoadChoice.ReadNames. Without
// -C it leaves out who may open the database that was dumped; with it, it
// prints how that one is made, too.
func DumpNamesCmd(inst Instance) dockerapi.ExecCreate { return pgRestoreCmd(inst, "-C", "-f", "-") }

// LoadDumpCmd is the command that loads the entries WithIDs puts before a
// dump into database db of inst, as loader or with the superuser's rights.
// In place each replaces the object of its name, and all or nothing is
// loaded; else each statement stands alone. The session has loader's name in
// both cases, by which WatchLoad and EndLoad find it. db must be a
// DumpableName.
func LoadDumpCmd(inst Instance, db, loader string, superuser, inPlace bool) dockerapi.ExecCreate {
	var args []string
	if inPlace {
		args = []string{"--clean", "--if-exists", "--single-transaction"}
	}
	user, session := loader, []string{pgOptions(inst)}
	if superuser {
		user, session = "postgres", pgSession(inst)
	}
	ec := pgRestoreCmd(inst, append(args, "-U", user, "-d", db)...)
	ec.Env = append(session, "PGAPPNAME="+loader)
	return ec
}

// WithIDs is the input of DumpNamesCmd and LoadDumpCmd: the entries to take,
// in order, and then the dump.
func WithIDs(ids []int, dump io.Reader) io.Reader {
	var b strings.Builder
	for _, id := range ids {
		b.WriteString(strconv.Itoa(id) + "\n")
	}
	b.WriteString(".\n")
	return io.MultiReader(strings.NewReader(b.String()), dump)
}

// pgOrdinary tells of a row r of pg_roles whether its rights end at the
// databases: neither it nor a role it is a member of has more. Of the server's
// own roles only the ones named here are known not to give any.
const pgOrdinary = `r.rolname !~ '^pg_' AND NOT EXISTS (
        SELECT FROM pg_roles p WHERE pg_has_role(r.oid, p.oid, 'MEMBER') AND (p.rolsuper OR p.rolcreaterole OR p.rolreplication OR p.rolbypassrls
          OR p.rolname ~ '^pg_' AND p.rolname NOT IN ('pg_database_owner', 'pg_monitor', 'pg_read_all_settings', 'pg_read_all_stats',
            'pg_stat_scan_tables', 'pg_signal_backend', 'pg_signal_autovacuum_worker', 'pg_checkpoint', 'pg_use_reserved_connections', 'pg_maintain')))`

const (
	pgDatabaseExists = `SELECT count(*) FROM pg_database WHERE datname = :'db';
`
	// pgLoadFacts answers LoadFacts. It runs in :db, or in template1 when
	// there is no :db yet, because a new database is a copy of that one; :of
	// is the database that was dumped. pg_shdepend does not list what the
	// first superuser owns, so tables, functions and large objects are looked
	// at themselves; what it lists of a session's temporary schema goes with
	// the session. A loader is left out of the users, with its helper, unless
	// it is not ordinary: a dump that is loaded as the superuser can take its
	// name for a user of its own. A limit on a database's connections counts
	// everybody's and holds all but the superuser.
	pgLoadFacts = `SELECT json_build_object(
  'owner', (SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = :'db'),
  'bytes', COALESCE((SELECT pg_database_size(oid) FROM pg_database WHERE datname = :'of'), 0),
  'open', (SELECT count(*) FROM pg_stat_activity
    WHERE datname = :'db' AND pid <> pg_backend_pid() AND state LIKE 'idle in transaction%')
    + (SELECT count(*) FROM pg_prepared_xacts WHERE database = :'db'),
  'full', COALESCE((SELECT datconnlimit BETWEEN 0 AND (SELECT count(*) FROM pg_stat_activity
      WHERE datid = d.oid AND pid <> pg_backend_pid() AND backend_type = 'client backend')
    FROM pg_database d WHERE datname = :'db'), false),
  'sessions', current_setting('max_connections')::bigint + current_setting('max_prepared_transactions')::bigint,
  'locksEach', current_setting('max_locks_per_transaction')::bigint,
  'owners', COALESCE((SELECT json_agg(DISTINCT pg_get_userbyid(o)::text) FROM (
      SELECT s.refobjid FROM pg_shdepend s JOIN pg_database d ON d.oid = s.dbid
        WHERE d.datname = :'db' AND s.refclassid = 'pg_authid'::regclass AND s.deptype = 'o' AND s.classid <> 'pg_default_acl'::regclass
          AND NOT EXISTS (SELECT FROM pg_depend t JOIN pg_namespace n ON n.oid = t.refobjid
            WHERE t.classid = s.classid AND t.objid = s.objid AND t.refclassid = 'pg_namespace'::regclass AND n.nspname ~ '^pg_temp_')
      UNION SELECT c.owner FROM (SELECT tableoid, oid, relowner, relnamespace FROM pg_class
          UNION ALL SELECT tableoid, oid, proowner, pronamespace FROM pg_proc) c(class, oid, owner, space)
        JOIN pg_namespace n ON n.oid = c.space
        WHERE current_database() = :'db' AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
          AND NOT EXISTS (SELECT FROM pg_depend e WHERE e.classid = c.class AND e.objid = c.oid AND e.deptype = 'e')
      UNION SELECT lomowner FROM pg_largeobject_metadata WHERE current_database() = :'db') x(o)), '[]'::json),
  'users', (SELECT json_agg(json_build_object('name', name, 'plain', plain, 'opens', opens)) FROM (
      SELECT r.rolname, r.rolvaliduntil, ` + pgOrdinary + `,
        r.rolsuper OR EXISTS (SELECT FROM pg_database WHERE datname = :'db' AND has_database_privilege(r.oid, oid, 'CONNECT'))
      FROM pg_roles r) u(name, until, plain, opens)
    WHERE NOT plain OR until IS DISTINCT FROM to_timestamp(0) OR name !~ '^` + loaderName + `(` + helperSuffix + `)?$'),
  'noInherit', COALESCE((SELECT json_agg(rolname) FROM pg_roles
    WHERE NOT rolinherit AND current_setting('server_version_num')::int < 160000), '[]'::json),
  'schemas', (SELECT json_agg(json_build_object('name', nspname, 'owner', pg_get_userbyid(nspowner))) FROM pg_namespace),
  'partitions', COALESCE((SELECT json_object_agg(parent, parts) FROM (
      SELECT format('%s %s', pn.nspname, p.relname), json_agg(format('%s %s', n.nspname, c.relname))
        FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid JOIN pg_namespace n ON n.oid = c.relnamespace
        JOIN pg_class p ON p.oid = i.inhparent JOIN pg_namespace pn ON pn.oid = p.relnamespace
        WHERE c.relispartition AND c.relkind IN ('r', 'p', 'f') GROUP BY 1) x(parent, parts)), '{}'::json),
  'attached', COALESCE((WITH i(oid, name) AS (SELECT c.oid, format('%s %s', n.nspname, COALESCE(t.relname || ' ' || k.conname, c.relname))
        FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
        LEFT JOIN pg_constraint k ON k.conindid = c.oid AND k.contype <> 'f' LEFT JOIN pg_class t ON t.oid = k.conrelid
        WHERE c.relkind IN ('i', 'I')),
      k(oid, parent, name) AS (SELECT k.oid, k.conparentid, format('%s %s %s', n.nspname, t.relname, k.conname)
        FROM pg_constraint k JOIN pg_class t ON t.oid = k.conrelid JOIN pg_namespace n ON n.oid = t.relnamespace WHERE k.contype = 'f')
    SELECT json_object_agg(part, whole) FROM (
      SELECT p.name, w.name FROM pg_inherits h JOIN i p ON p.oid = h.inhrelid JOIN i w ON w.oid = h.inhparent
      UNION ALL SELECT p.name, w.name FROM k p JOIN k w ON w.oid = p.parent) x(part, whole)), '{}'::json),
  'relations', COALESCE((SELECT json_object_agg(format('%s %s', n.nspname, c.relname),
      json_build_object('oid', c.oid::bigint, 'kind', c.relkind, 'owner', pg_get_userbyid(c.relowner), 'columns', a.names, 'fixed', a.fixed))
    FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace CROSS JOIN LATERAL (
      SELECT json_agg(attname || CASE c.relkind WHEN 'v' THEN ' ' || format_type(atttypid, atttypmod) ELSE '' END ORDER BY attnum),
          json_agg(attname) FILTER (WHERE attidentity <> '' OR attgenerated <> '')
        FROM pg_attribute WHERE attrelid = c.oid AND attnum > 0 AND NOT attisdropped AND c.relkind <> 'S') a(names, fixed)
    WHERE c.relkind IN ('r', 'p', 'f', 'v', 'm', 'S') AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'), '{}'::json),
  'left', COALESCE((SELECT json_agg(rolname) FROM pg_roles WHERE ` + pgIsLoader + `), '[]'::json),
  'extensions', (SELECT json_agg(extname) FROM pg_extension),
  'offered', (SELECT json_agg(json_build_object('name', e.name, 'plain', v.trusted OR NOT v.superuser))
    FROM pg_available_extensions e JOIN pg_available_extension_versions v ON v.name = e.name AND v.version = e.default_version));
`
	// pgAsLoader begins the scripts about a loader. EndLoad finds their
	// sessions by its name as it finds that of the load, and none of them
	// waits for long behind a transaction that somebody left open.
	pgAsLoader = `SET application_name = :'loader';
SET lock_timeout = '10s';
SET statement_timeout = '15s';
`
	// pgMakePublic makes the schema public as a new database has it. No dump
	// does that.
	pgMakePublic = pgAsLoader + `CREATE SCHEMA public AUTHORIZATION pg_database_owner;
GRANT USAGE ON SCHEMA public TO PUBLIC;
COMMENT ON SCHEMA public IS 'standard public schema';
`
	// pgMakeLoader runs in :db. :users is a JSON list. The expiry date tells
	// a loader from somebody else's user of such a name, and with no password
	// beside it nobody can sign in as the loader over the network. One that is
	// still there from an earlier restore gives up the users it had then:
	// whoever names it in a grant would otherwise reach them through the load
	// of his own dump, and they him. None of the users may be allowed to
	// connect, as when a group owns the data, and one may have been made with
	// NOINHERIT, which before 16 cannot be set aside for the helper alone.
	pgMakeLoader = pgAsLoader + `BEGIN;
SELECT format('CREATE ROLE %I %s VALID UNTIL ''epoch''', name, login) FROM (VALUES (:'loader', 'LOGIN'), (:'helper', 'NOLOGIN')) r(name, login)
  WHERE NOT EXISTS (SELECT FROM pg_roles WHERE rolname = name AND rolvaliduntil = to_timestamp(0)) \gexec
SELECT format('REVOKE %I FROM %I', r.rolname, l.rolname) FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.roleid JOIN pg_roles l ON l.oid = m.member
  WHERE l.rolname = :'loader' OR r.rolname = :'helper' \gexec
ALTER ROLE :"loader" SET log_min_messages = 'fatal';
ALTER ROLE :"loader" SET log_min_error_statement = 'panic';
ALTER ROLE :"loader" SET log_error_verbosity = 'terse';
GRANT CONNECT ON DATABASE :"db" TO :"loader";
SELECT format('GRANT %I TO %I', u, :'loader'), format('GRANT %I TO %I', :'helper', u)
    || CASE WHEN current_setting('server_version_num')::int >= 160000 THEN ' WITH INHERIT TRUE' ELSE '' END
  FROM json_array_elements_text(:'users'::json) u \gexec
SELECT format('GRANT CREATE ON DATABASE %I TO %I', :'db', :'helper') WHERE has_database_privilege(:'loader', :'db', 'CREATE') \gexec
SELECT format('GRANT CREATE, USAGE ON SCHEMA %I TO %I', nspname, :'helper') FROM pg_namespace
  WHERE nspname !~ '^pg_' AND nspname <> 'information_schema'
    AND (pg_has_role(:'loader', nspowner, 'USAGE') OR has_schema_privilege(:'loader', oid, 'CREATE')) \gexec
ALTER DEFAULT PRIVILEGES FOR ROLE :"loader" GRANT CREATE ON SCHEMAS TO :"helper";
COMMIT;
`
	// pgWatchLoad answers the transaction of :loader's session, "" while it
	// has changed nothing, and the sessions it waits for. A session shows only
	// the last 32 bits of its transaction, which are completed from the
	// nearest one that the server hands out next. Of a prepared transaction,
	// which no session holds, the server says that its pid is 0.
	pgWatchLoad = `WITH load AS (SELECT pid, backend_xid::text::bigint AS xid FROM pg_stat_activity
    WHERE usename = :'loader' OR usename = 'postgres' AND application_name = :'loader')
SELECT json_build_object(
  'xid', (SELECT (n.x + 2147483648 - mod(n.x + 2147483648 - load.xid, 4294967296))::text
    FROM load, (SELECT pg_snapshot_xmax(pg_current_snapshot())::text::bigint) n(x) WHERE load.xid IS NOT NULL LIMIT 1),
  'blockers', COALESCE((SELECT json_agg(DISTINCT jsonb_build_object('pid', p, 'user', COALESCE(b.usename, b.backend_type, 'a prepared transaction')))
    FROM load CROSS JOIN LATERAL unnest(pg_blocking_pids(load.pid)) p LEFT JOIN pg_stat_activity b ON b.pid = p
    WHERE p = 0 OR b.pid IS NOT NULL), '[]'::json));
`
	// pgEndLoad ends the load of :loader and answers what became of the
	// transaction :xid, which may be empty. The program in the container goes
	// first: one that still reads its ids has no session yet, and would sign
	// in and load later.
	pgEndLoad = `\setenv LOADER :loader
\! for e in $(grep -lsxzF "PGAPPNAME=$LOADER" /proc/[0-9]*/environ); do e=${e#/proc/}; kill -9 "${e%/environ}"; done >/dev/null 2>&1
SET statement_timeout = '15s';
SELECT count(pg_terminate_backend(pid, 10000)) FROM pg_stat_activity WHERE :'loader' IN (application_name, usename) \g /dev/null
SELECT COALESCE(pg_xact_status(NULLIF(:'xid', '')::xid8), 'unknown');
`
	// pgLoaderHolds names the databases in which :loader or :helper has or
	// may do something, and lets connections into those that are closed. It
	// marks these before by a setting of :loader in them, from which
	// pgDropLoader knows them however many tries lie between. Only the
	// superuser can make that setting, so no code in a dump can have another
	// database closed.
	pgLoaderHolds = pgAsLoader + `CREATE TEMP TABLE held AS SELECT d.datname AS name, NOT d.datallowconn AS closed FROM pg_database d
  WHERE EXISTS (SELECT FROM pg_shdepend s JOIN pg_roles r ON r.oid = s.refobjid
    WHERE s.refclassid = 'pg_authid'::regclass AND r.rolname IN (:'loader', :'helper') AND r.rolvaliduntil = to_timestamp(0)
      AND (s.dbid = d.oid OR s.classid = 'pg_database'::regclass AND s.objid = d.oid));
SELECT format('ALTER ROLE %I IN DATABASE %I SET ` + pgOpened + `', :'loader', name),
    format('ALTER DATABASE %I ALLOW_CONNECTIONS true', name) FROM held WHERE closed \gexec
SELECT COALESCE(json_agg(name), '[]'::json) FROM held;
`
	// pgOpened is that setting, as pg_db_role_setting holds it.
	pgOpened = `log_min_messages=panic`
	// pgLoaderHandsOver runs in each of these databases. What :loader owns
	// there goes to the first of its users, the database's owner before the
	// others, or to that one when none is left: the extensions it made, which
	// no statement of a dump gives to anybody, and what code in a dump made.
	// That code would run with the rights of the new owner, so nobody but an
	// ordinary user gets it. Without one the loader stays, because DROP OWNED
	// would drop what is its own.
	pgLoaderHandsOver = pgAsLoader + `SELECT CASE WHEN h.name IS NULL THEN 'DO $$ BEGIN RAISE EXCEPTION ' ||
    quote_literal('it owns something in a database in which no ordinary user is left to take that') || '; END $$'
    ELSE format('REASSIGN OWNED BY %I TO %I', l.rolname, h.name) END
  FROM pg_roles l JOIN pg_database d ON d.datname = current_database()
    LEFT JOIN LATERAL (SELECT r.rolname FROM pg_roles r LEFT JOIN pg_auth_members m ON m.roleid = r.oid AND m.member = l.oid
      WHERE (m.member IS NOT NULL OR r.oid = d.datdba) AND r.rolname !~ '^` + loaderPrefix + `' AND ` + pgOrdinary + `
      ORDER BY m.member IS NULL, r.oid <> d.datdba, r.rolname LIMIT 1) h(name) ON true
  WHERE l.rolname = :'loader' AND l.rolvaliduntil = to_timestamp(0) AND EXISTS (SELECT FROM pg_shdepend s
    WHERE s.refclassid = 'pg_authid'::regclass AND s.refobjid = l.oid AND s.deptype = 'o' AND s.classid <> 'pg_default_acl'::regclass
      AND s.dbid IN (0, d.oid)) \gexec
SELECT format('DROP OWNED BY %I', rolname) FROM pg_roles
  WHERE rolname IN (:'loader', :'helper') AND rolvaliduntil = to_timestamp(0) \gexec
`
	// pgDropLoader ends what is left of the two scripts before, which could
	// still open a database, closes again what they opened, and drops both
	// roles together.
	pgDropLoader = pgAsLoader + `SELECT count(pg_terminate_backend(pid, 2000)) FROM pg_stat_activity
  WHERE application_name = :'loader' AND pid <> pg_backend_pid() \g /dev/null
SELECT format('ALTER DATABASE %I ALLOW_CONNECTIONS false', d.datname), format('ALTER ROLE %I IN DATABASE %I RESET ALL', r.rolname, d.datname)
  FROM pg_db_role_setting s JOIN pg_database d ON d.oid = s.setdatabase JOIN pg_roles r ON r.oid = s.setrole
  WHERE r.rolname = :'loader' AND '` + pgOpened + `' = ANY (s.setconfig) \gexec
SELECT 'DROP ROLE ' || string_agg(format('%I', rolname), ', ') FROM pg_roles
  WHERE rolname IN (:'loader', :'helper') AND rolvaliduntil = to_timestamp(0) HAVING count(*) > 0 \gexec
`
	// pgObjects counts what a database holds besides what every new one does.
	pgObjects = `SELECT count(*) FROM (SELECT relnamespace FROM pg_class UNION ALL SELECT pronamespace FROM pg_proc
    UNION ALL SELECT typnamespace FROM pg_type UNION ALL SELECT oid FROM pg_namespace WHERE nspname <> 'public') o(n)
  JOIN pg_namespace s ON s.oid = o.n WHERE s.nspname !~ '^pg_' AND s.nspname <> 'information_schema';
`
)

// maxLoadFacts is the longest answer about an instance that a restore reads:
// that about 25,000 tables of 30 columns, about as many as the longest list
// of a dump holds.
const maxLoadFacts = 16 << 20

// LoadFacts is what an instance says about a database a dump is to be loaded
// into and about its users.
type LoadFacts struct {
	// Owner is the database's owner, "" when there is no such database.
	Owner string
	// Bytes is the size of the database that was dumped, 0 when it is gone.
	Bytes int64
	// Sessions times LocksEach is how many locks the instance is sure of.
	Sessions, LocksEach int64
	// Open counts the transactions that are open in the database, prepared
	// ones too.
	Open int
	// Full tells that the database's own limit lets no more users connect.
	Full bool
	// Users are the instance's roles but its loaders, and Offered the
	// extensions its image has, plain when an ordinary user may create them.
	Users   []LoadUser
	Offered []LoadName
	// Owners are the users who own something in the database now, Extensions
	// those it has, Left the loaders of earlier restores, and NoInherit the
	// roles that a load cannot let create where it lets the others.
	Owners, Extensions, Left, NoInherit []string
	Schemas                             []LoadSchema
	// Partitions are those of each table, and Relations the tables, views and
	// sequences, as "schema name".
	Partitions map[string][]string
	Relations  map[string]LoadRelation
	// Attached are the indexes and keys of partitions, each with the one of the
	// table above that it is attached to: an index as "schema name", one that
	// belongs to a key, and a foreign key, as "schema table key".
	Attached map[string]string
	// Newer tells that the instance was made after the dump was taken, which
	// its caller knows.
	Newer bool
}

// LoadRelation is a table, a view or a sequence.
type LoadRelation struct {
	// OID is the number that it got when it was made.
	OID int64
	// Kind is its letter in pg_class: r, p and f are tables, v is a view, m a
	// materialized one and S a sequence.
	Kind, Owner string
	// Columns are in order and, of a view, with their types. Those that are
	// Fixed too are identity or generated columns, which take no default.
	Columns, Fixed []string
}

// LoadName is an extension.
type LoadName struct {
	Name  string
	Plain bool
}

// LoadUser is a role, Plain when it is an ordinary user. It Opens the database
// when it may connect to it now, as every superuser may.
type LoadUser struct {
	Name         string
	Plain, Opens bool
}

// LoadSchema is a schema of a database.
type LoadSchema struct {
	Name, Owner string
}

// ReadLoadFacts reads LoadFacts about database db of inst, which need not
// exist. source is the database that was dumped. db must be a DumpableName.
func ReadLoadFacts(ctx context.Context, api Execer, inst Instance, db, source string) (LoadFacts, error) {
	exists, err := execSQL(ctx, api, inst, "", pgDatabaseExists, map[string]string{"db": db})
	if err != nil {
		return LoadFacts{}, err
	}
	in := db
	if strings.TrimSpace(string(exists)) == "0" {
		in = "template1"
	}
	answer, err := execUpTo(ctx, api, inst, maxLoadFacts+1, in, pgLoadFacts, map[string]string{"db": db, "of": source})
	if err != nil {
		return LoadFacts{}, err
	}
	var f LoadFacts
	if len(answer) > maxLoadFacts {
		err = errors.New("the answer is longer than the module reads")
	} else if json.Unmarshal(answer, &f) != nil {
		err = errors.New("the answer is not the JSON document asked for")
	}
	if err != nil {
		return LoadFacts{}, errcode.New(errcode.Unavailable, fmt.Sprintf("instance %s did not answer about its users and databases: %v", inst.Name, err))
	}
	return f, nil
}

// MakePublic makes the schema public in database db, which lacks it, for the
// load of loader.
func MakePublic(ctx context.Context, api Execer, inst Instance, db, loader string) error {
	_, err := execSQL(ctx, api, inst, db, pgMakePublic, loaderVars(loader))
	return err
}

// MakeLoader makes loader, a member of users, for a load into database db. A
// restore first makes those of LoadChoice.Loaders this way, where one that is
// still there is enough, and then its own, a member of them too.
func MakeLoader(ctx context.Context, api Execer, inst Instance, db, loader string, users []string) error {
	vars := loaderVars(loader)
	vars["db"], vars["users"] = db, jsonList(users)
	_, err := execSQL(ctx, api, inst, db, pgMakeLoader, vars)
	return err
}

// Blocker is a session that another waits for. PID 0 is a prepared
// transaction, which stays until somebody commits it or rolls it back.
type Blocker struct {
	PID  int
	User string
}

// WatchLoad asks a second session about what runs under loader's name, the
// load or a script before it: its transaction, "" while it has changed
// nothing, for EndLoad, and who holds it up.
func WatchLoad(ctx context.Context, api Execer, inst Instance, loader string) (xid string, blockers []Blocker, err error) {
	answer, err := execSQL(ctx, api, inst, "", pgWatchLoad, map[string]string{"loader": loader})
	if err != nil {
		return "", nil, err
	}
	var w struct {
		XID      string
		Blockers []Blocker
	}
	if err := json.Unmarshal(answer, &w); err != nil {
		return "", nil, errcode.New(errcode.Unavailable, "instance "+inst.Name+" did not answer about the load")
	}
	return w.XID, w.Blockers, nil
}

// EndLoad ends what runs under loader's name: the load, also one whose client
// is gone, which would go on and commit, or one that has not signed in yet. It
// answers what PostgreSQL says of its transaction xid: committed, aborted, or
// unknown, as when xid is "".
func EndLoad(ctx context.Context, api Execer, inst Instance, loader, xid string) (string, error) {
	answer, err := execSQL(ctx, api, inst, "", pgEndLoad, map[string]string{"loader": loader, "xid": xid})
	if err != nil {
		return "", err
	}
	switch state := strings.TrimSpace(string(answer)); state {
	case "committed", "aborted", "unknown":
		return state, nil
	default:
		return "", errcode.New(errcode.Unavailable, "the load in instance "+inst.Name+" has not ended")
	}
}

// dropLoaderTimeout bounds the last step of RemoveLoader.
const dropLoaderTimeout = 45 * time.Second

// RemoveLoader takes loader and its helper back out of the instance, once.
// What it holds goes to the users it was a member of, and to nobody else than
// an ordinary user: without one it fails. Neither a name that no restore gives
// nor a user with another expiry date is touched.
func RemoveLoader(ctx context.Context, api Execer, inst Instance, loader string) error {
	if !loaderPattern.MatchString(loader) {
		return fmt.Errorf("databases: %q is no temporary user of a restore", loader)
	}
	vars := loaderVars(loader)
	failed := handOver(ctx, api, inst, vars)
	// Also after a failure and when ctx has ended, because it closes the
	// databases again.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dropLoaderTimeout)
	defer cancel()
	if _, err := execSQL(ctx, api, inst, "", pgDropLoader, vars); err != nil && failed == nil {
		failed = err
	}
	return failed
}

// handOver gives what the loader of vars holds in each database to others.
func handOver(ctx context.Context, api Execer, inst Instance, vars map[string]string) error {
	answer, err := execSQL(ctx, api, inst, "", pgLoaderHolds, vars)
	if err != nil {
		return err
	}
	var held []string
	if err := json.Unmarshal(answer, &held); err != nil {
		return errcode.New(errcode.Unavailable, "instance "+inst.Name+" did not answer what its user "+vars["loader"]+" holds")
	}
	var failed error
	for _, db := range held {
		if _, err := execSQL(ctx, api, inst, connectionTo(db), pgLoaderHandsOver, vars); err != nil && failed == nil {
			failed = err
		}
	}
	return failed
}

// connectionTo is the -d argument that connects psql to database db whatever
// its name is: psql would read some names as a connection string, in which
// the one who chose the name could set options of the session.
func connectionTo(db string) string {
	if connectable.MatchString(db) {
		return db
	}
	return "dbname='" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(db) + "'"
}

// DropEmptyDatabase drops database name when nothing is in it, neither
// relation, function, type nor schema of anybody. name must be a
// DumpableName.
func DropEmptyDatabase(ctx context.Context, api Execer, inst Instance, name string) (dropped bool, err error) {
	objects, err := execSQL(ctx, api, inst, name, pgObjects, nil)
	if err != nil || strings.TrimSpace(string(objects)) != "0" {
		return false, err
	}
	// Not by force: somebody who is connected may be about to use it.
	if _, err := execSQL(ctx, api, inst, "", `DROP DATABASE :"db";`+"\n", map[string]string{"db": name}); err != nil {
		return false, err
	}
	return true, nil
}
