package databases

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/darkraise/darkpanel/internal/core/errcode"
	"github.com/darkraise/darkpanel/internal/lazyregexp"
	"github.com/darkraise/darkpanel/internal/platform/dockerapi"
)

// script is the statements of one exec in an instance: the database the
// client connects to ("" is the engine's own), their text, and the names
// psql takes as variables. A MySQL script takes none: its builders write
// names that match identPattern into the text, quoted.
type script struct {
	db   string
	text string
	vars map[string]string
}

func run(ctx context.Context, api Execer, inst Instance, s script, secrets ...string) ([]byte, error) {
	return execScript(ctx, api, inst, s.db, s.text, s.vars, secrets...)
}

// The PostgreSQL statements. A name is :"name" as an identifier and :'name'
// as a value, both filled in by psql; a statement the server builds from
// its catalogs quotes with format's %I and runs through \gexec.
const (
	// pgCreateDatabase creates :db unless it is there, for the superuser when
	// :owner is empty, and closes it to every role but its owner, :others, a
	// JSON list of those who may create in it too, and :guests.
	pgCreateDatabase = `SELECT format('CREATE DATABASE %I', :'db') || CASE WHEN :'owner' = '' THEN '' ELSE format(' OWNER %I', :'owner') END
  WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = :'db') \gexec
REVOKE CONNECT, TEMPORARY ON DATABASE :"db" FROM PUBLIC;
SELECT format('GRANT CONNECT, CREATE, TEMPORARY ON DATABASE %I TO %I', :'db', u) FROM json_array_elements_text(:'others'::json) u \gexec
SELECT format('GRANT CONNECT ON DATABASE %I TO %I', :'db', u) FROM json_array_elements_text(:'guests'::json) u \gexec
`
	pgDropDatabase = `DROP DATABASE :"db" WITH (FORCE);
`
	// pgTableRights are what one owner of a database may do with the tables of
	// another. TRIGGER is not among them: a trigger runs with the rights of
	// whoever writes to the table.
	pgTableRights = `SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES`
	// pgIfPublic skips what follows, up to \endif, in a database without the
	// schema public, which an admin may have dropped.
	pgIfPublic = `SELECT to_regnamespace('public') IS NOT NULL AS has_public \gset
\if :has_public
`
	// pgOwnerGrant runs in :db. PostgreSQL gives a table to the user who made
	// it and to nobody else, so this owner and the others are granted each
	// other's, those there are and those made later, and the database's
	// read-only users are let read what this one will make.
	pgOwnerGrant = `GRANT CONNECT, CREATE, TEMPORARY ON DATABASE :"db" TO :"user";
` + pgIfPublic + `GRANT USAGE, CREATE ON SCHEMA public TO :"user";
GRANT ` + pgTableRights + ` ON ALL TABLES IN SCHEMA public TO :"user";
GRANT ALL ON ALL SEQUENCES IN SCHEMA public TO :"user";
SELECT format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public GRANT %s TO %I', p.maker, g.given, p.other)
  FROM pg_database d JOIN pg_roles r ON r.oid = d.datdba OR r.rolcanlogin AND NOT r.rolsuper AND has_database_privilege(r.oid, d.oid, 'CREATE')
    CROSS JOIN LATERAL (VALUES (r.rolname, :'user'::name), (:'user'::name, r.rolname)) p(maker, other)
    CROSS JOIN (VALUES ('` + pgTableRights + ` ON TABLES'), ('ALL ON SEQUENCES')) g(given)
  WHERE d.datname = :'db' AND r.rolname <> :'user' AND NOT (r.rolsuper AND p.other = r.rolname) \gexec
SELECT format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public GRANT SELECT ON TABLES TO %I', :'user', r.rolname)
  FROM pg_database d CROSS JOIN LATERAL aclexplode(d.datacl) a JOIN pg_roles r ON r.oid = a.grantee
  WHERE d.datname = :'db' AND a.privilege_type = 'CONNECT' AND r.rolcanlogin AND NOT r.rolsuper AND r.rolname <> :'user'
    AND NOT has_database_privilege(r.oid, d.oid, 'CREATE') \gexec
\endif
`
	// pgReadOnlyGrant runs in :db. Tables made later are readable through
	// the default privileges of the role that makes them: the database's
	// owner, and every other user granted owner of it.
	pgReadOnlyGrant = `GRANT CONNECT ON DATABASE :"db" TO :"user";
` + pgIfPublic + `GRANT USAGE ON SCHEMA public TO :"user";
GRANT SELECT ON ALL TABLES IN SCHEMA public TO :"user";
SELECT pg_get_userbyid(datdba) AS owner FROM pg_database WHERE datname = :'db' \gset
ALTER DEFAULT PRIVILEGES FOR ROLE :"owner" IN SCHEMA public GRANT SELECT ON TABLES TO :"user";
SELECT format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public GRANT SELECT ON TABLES TO %I', r.rolname, :'user')
  FROM pg_database d JOIN pg_roles r ON r.oid <> d.datdba
  WHERE d.datname = :'db' AND r.rolcanlogin AND NOT r.rolsuper AND has_database_privilege(r.oid, d.oid, 'CREATE') \gexec
\endif
`
	// pgRevokeIn runs in each database whose access list names :user and
	// takes back what the two grants above gave there: the user's rights on the
	// schema public, its tables and its sequences, and the default privileges
	// that other roles hold for it and that it holds for others. The last count
	// as objects it owns until they are gone.
	pgRevokeIn = pgIfPublic + `REVOKE ALL ON ALL TABLES IN SCHEMA public FROM :"user";
REVOKE ALL ON ALL SEQUENCES IN SCHEMA public FROM :"user";
REVOKE ALL ON SCHEMA public FROM :"user";
SELECT DISTINCT format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public REVOKE ALL ON %s FROM %I',
    m.rolname, CASE a.defaclobjtype WHEN 'S' THEN 'SEQUENCES' ELSE 'TABLES' END, r.rolname)
  FROM pg_default_acl a JOIN pg_roles m ON m.oid = a.defaclrole CROSS JOIN LATERAL aclexplode(a.defaclacl) x JOIN pg_roles r ON r.oid = x.grantee
  WHERE a.defaclobjtype IN ('r', 'S') AND a.defaclnamespace = 'public'::regnamespace AND :'user' IN (m.rolname, r.rolname) AND m.oid <> r.oid \gexec
\endif
REVOKE ALL ON DATABASE :"db" FROM :"user";
`
	pgDropRole = `DROP ROLE :"user";
`
	// pgLeft names the databases, '' for the instance itself, in which
	// PostgreSQL would still tie :user to something once dropUserScripts took
	// back what they do. It drops no such role, and the user would have lost
	// its access by then. pg_shdepend holds every tie: s is one, d its
	// database, whose takes says that pgRevokeIn runs there: in every one with a
	// tie, also when the user may not open it, because a restore repeats the
	// rights that a dump gives on tables. o is the access list a statement of
	// pgRevokeIn works on. Of that a revoke takes only what
	// the object's owner gave. A session can read the access lists of its own
	// database alone, so what is in another one that pgRevokeIn runs in is
	// found by asking there.
	pgLeft = `COALESCE((SELECT json_agg(DISTINCT COALESCE(d.datname::text, '')) FROM pg_roles r
    JOIN pg_shdepend s ON s.refclassid = 'pg_authid'::regclass AND s.refobjid = r.oid
    LEFT JOIN LATERAL (SELECT *, NOT datistemplate AND datname ~ '` + connectableName + `' AS takes FROM pg_database) d
      ON d.oid = CASE s.classid WHEN 'pg_database'::regclass THEN s.objid ELSE s.dbid END
    LEFT JOIN LATERAL (
      SELECT d.datdba AS owner, d.datacl AS acl WHERE s.classid = 'pg_database'::regclass
      UNION ALL SELECT n.nspowner, n.nspacl FROM pg_namespace n
        WHERE s.classid = 'pg_namespace'::regclass AND n.oid = s.objid AND n.nspname = 'public'
      UNION ALL SELECT c.relowner, CASE s.objsubid WHEN 0 THEN c.relacl ELSE a.attacl END FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace LEFT JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum = s.objsubid
        WHERE s.classid = 'pg_class'::regclass AND c.oid = s.objid AND n.nspname = 'public'
      UNION ALL SELECT p.defaclrole, p.defaclacl FROM pg_default_acl p JOIN pg_namespace n ON n.oid = p.defaclnamespace
        WHERE s.classid = 'pg_default_acl'::regclass AND p.oid = s.objid AND n.nspname = 'public' AND p.defaclobjtype IN ('r', 'S')) o ON true
    WHERE r.rolname = :'user' AND (s.deptype <> 'o' OR s.classid = 'pg_default_acl'::regclass) AND CASE
      WHEN d.takes IS NOT TRUE THEN true
      WHEN s.dbid <> 0 AND d.datname <> current_database() THEN false
      ELSE s.deptype NOT IN ('a', 'o') OR o.acl IS NULL OR EXISTS (SELECT FROM aclexplode(o.acl) a WHERE CASE o.owner
        WHEN r.oid THEN a.grantee IN (0, r.oid)
        ELSE a.grantor = r.oid OR a.grantee = r.oid AND a.grantor <> o.owner END) END), '[]'::json)`
	// pgFacts answers one JSON document about :user and :db; either may be
	// empty. A role owns something when pg_shdepend, which covers every
	// database, records it as an owner of anything but default privileges.
	pgFacts = `SELECT json_build_object(
  'user', (SELECT count(*) FROM pg_roles WHERE rolname = :'user'),
  'super', (SELECT count(*) FROM pg_roles WHERE rolname = :'user' AND (rolsuper OR rolreplication OR rolbypassrls)),
  'database', (SELECT count(*) FROM pg_database WHERE datname = :'db' AND NOT datistemplate),
  'owned', (SELECT count(*) FROM pg_shdepend s JOIN pg_roles r ON r.oid = s.refobjid
    WHERE s.refclassid = 'pg_authid'::regclass AND s.deptype = 'o' AND s.classid <> 'pg_default_acl'::regclass AND r.rolname = :'user'),
  'grants', COALESCE((SELECT json_agg(DISTINCT d.datname::text) FROM pg_roles r JOIN pg_shdepend s ON s.refclassid = 'pg_authid'::regclass AND s.refobjid = r.oid
    JOIN pg_database d ON d.oid = CASE s.classid WHEN 'pg_database'::regclass THEN s.objid ELSE s.dbid END
    WHERE r.rolname = :'user' AND NOT d.datistemplate), '[]'::json),
  'left', ` + pgLeft + `);
`
)

func mysqlIdent(name string) string { return "`" + name + "`" }

// mysqlGrantDB is db as a database-level GRANT or REVOKE names it. MySQL
// reads _ and % there as wildcards, so the owner of app_db would reach
// appxdb; the escaped form names one database. identPattern has no %.
func mysqlGrantDB(db string) string { return "`" + strings.ReplaceAll(db, "_", `\_`) + "`" }

func mysqlUser(user string) string { return "'" + user + "'@'%'" }

// mysqlStoredDB is a string literal that equals db as mysql.db stores the
// database of a grant mysqlGrantDB wrote.
func mysqlStoredDB(db string) string { return "'" + strings.ReplaceAll(db, "_", `\\_`) + "'" }

func mysqlGrant(access, db, user string) string {
	privileges := "ALL PRIVILEGES"
	if access == AccessReadOnly {
		privileges = "SELECT, SHOW VIEW"
	}
	return "GRANT " + privileges + " ON " + mysqlGrantDB(db) + ".* TO " + mysqlUser(user) + ";\n"
}

// jsonList is names as a statement takes them.
func jsonList(names []string) string {
	if len(names) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(names)
	return string(b)
}

// createDatabaseScript creates db unless it exists. On PostgreSQL it belongs
// to owner, or to the superuser when that is "", coOwners may create in it too,
// and guests may open it; MySQL knows no owner of a database.
func createDatabaseScript(engine, db, owner string, coOwners []string, guests ...string) script {
	if engine == EnginePostgres {
		return script{text: pgCreateDatabase, vars: map[string]string{"db": db, "owner": owner, "others": jsonList(coOwners), "guests": jsonList(guests)}}
	}
	return script{text: "CREATE DATABASE IF NOT EXISTS " + mysqlIdent(db) + ";\n"}
}

// dropDatabaseScript drops db. MySQL keeps the grants on a dropped
// database, which a later database of the same name would inherit, so the
// grantees lose theirs. A REVOKE names the database as its grant is stored:
// escaped for grantees, and as written for wildcards, the users whose grant
// was made outside Darkpanel with the name unescaped.
func dropDatabaseScript(engine, db string, grantees, wildcards []string) script {
	if engine == EnginePostgres {
		return script{text: pgDropDatabase, vars: map[string]string{"db": db}}
	}
	var b strings.Builder
	b.WriteString("DROP DATABASE " + mysqlIdent(db) + ";\n")
	for _, user := range grantees {
		b.WriteString("REVOKE ALL PRIVILEGES ON " + mysqlGrantDB(db) + ".* FROM " + mysqlUser(user) + ";\n")
	}
	for _, user := range wildcards {
		b.WriteString("REVOKE ALL PRIVILEGES ON " + mysqlIdent(db) + ".* FROM " + mysqlUser(user) + ";\n")
	}
	return script{text: b.String()}
}

// grantScript gives user owner or read-only access to db.
func grantScript(engine, access, db, user string) script {
	if engine != EnginePostgres {
		return script{text: mysqlGrant(access, db, user)}
	}
	text := pgOwnerGrant
	if access == AccessReadOnly {
		text = pgReadOnlyGrant
	}
	return script{db: db, text: text, vars: map[string]string{"db": db, "user": user}}
}

// createUserScript creates user with the password literal lit and its
// grant on db. PostgreSQL does both in one transaction, so a grant that
// fails leaves no user; MySQL commits each statement.
func createUserScript(engine, user, lit, db, access string) script {
	s := grantScript(engine, access, db, user)
	if engine == EnginePostgres {
		s.text = "BEGIN;\n" + `CREATE ROLE :"user" LOGIN PASSWORD ` + lit + ";\n" + s.text + "COMMIT;\n"
		return s
	}
	s.text = "CREATE USER " + mysqlUser(user) + " IDENTIFIED BY " + lit + ";\n" + s.text
	return s
}

func passwordScript(engine, user, lit string) script {
	if engine == EnginePostgres {
		return script{text: `ALTER ROLE :"user" PASSWORD ` + lit + ";\n", vars: map[string]string{"user": user}}
	}
	return script{text: "ALTER USER " + mysqlUser(user) + " IDENTIFIED BY " + lit + ";\n"}
}

// dropUserScripts take back user's grants and drop it, in order. grants are
// the PostgreSQL databases in which it has any.
func dropUserScripts(engine, user string, grants []string) []script {
	if engine != EnginePostgres {
		return []script{{text: "REVOKE ALL PRIVILEGES, GRANT OPTION FROM " + mysqlUser(user) + ";\nDROP USER " + mysqlUser(user) + ";\n"}}
	}
	out := make([]script, 0, len(grants)+1)
	for _, db := range grants {
		out = append(out, script{db: db, text: pgRevokeIn, vars: map[string]string{"db": db, "user": user}})
	}
	return append(out, script{text: pgDropRole, vars: map[string]string{"user": user}})
}

// facts is what an engine says about a user and a database before an
// action changes either.
type facts struct {
	User     int `json:"user"`     // the user exists
	Super    int `json:"super"`    // PostgreSQL: it is a superuser, replication or bypass-RLS role
	Database int `json:"database"` // the database exists
	Owned    int `json:"owned"`    // PostgreSQL: the objects the user owns, in any database
	// Grants are the PostgreSQL databases in which the user has a right.
	Grants []string `json:"grants"`
	// Left are the PostgreSQL databases in which a drop would leave the user
	// a right it was given, or default privileges it has, outside Darkpanel;
	// "" is the instance itself. See pgLeft.
	Left []string `json:"left"`
	// Grantees are the MySQL users that hold a grant on the database alone.
	Grantees []string `json:"grantees"`
	// Wildcards are the MySQL users whose grant is stored under the
	// database's name as written. With an underscore in it that is a
	// pattern, which covers the database and every other name it matches;
	// without one it is the grant Grantees already lists.
	Wildcards []string `json:"wildcards"`
	// Defined are the MySQL views, triggers, routines and events that run with
	// the user's rights, whoever uses them, and fail once it is gone.
	Defined []string `json:"defined"`
}

// factsScript asks for facts about user and db; either may be empty.
func factsScript(engine, user, db string) script {
	if engine == EnginePostgres {
		return script{text: pgFacts, vars: map[string]string{"db": db, "user": user}}
	}
	return script{text: "SELECT HEX(CAST(JSON_OBJECT(\n" +
		"  'user', (SELECT COUNT(*) FROM mysql.user WHERE user = '" + user + "' AND host = '%'),\n" +
		"  'database', (SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name = '" + db + "'),\n" +
		"  'defined', (SELECT COALESCE(JSON_ARRAYAGG(o.name), JSON_ARRAY()) FROM (\n" +
		"    SELECT CONCAT('view ', table_schema, '.', table_name) AS name FROM information_schema.views WHERE security_type = 'DEFINER' AND definer = '" + user + "@%'\n" +
		"    UNION ALL SELECT CONCAT('trigger ', trigger_schema, '.', trigger_name) FROM information_schema.triggers WHERE definer = '" + user + "@%'\n" +
		"    UNION ALL SELECT CONCAT(LOWER(routine_type), ' ', routine_schema, '.', routine_name) FROM information_schema.routines WHERE security_type = 'DEFINER' AND definer = '" + user + "@%'\n" +
		"    UNION ALL SELECT CONCAT('event ', event_schema, '.', event_name) FROM information_schema.events WHERE definer = '" + user + "@%') o),\n" +
		"  'grantees', (SELECT COALESCE(JSON_ARRAYAGG(user), JSON_ARRAY()) FROM mysql.db WHERE host = '%' AND db = " + mysqlStoredDB(db) + "),\n" +
		"  'wildcards', (SELECT COALESCE(JSON_ARRAYAGG(user), JSON_ARRAY()) FROM mysql.db WHERE host = '%' AND db = '" + db + "')) AS CHAR));\n"}
}

// parseFacts reads a facts answer; MySQL prints it in hexadecimal, as the
// detail statement's is.
func parseFacts(engine string, answer []byte) (facts, error) {
	text := strings.TrimSpace(string(answer))
	if engine == EngineMySQL {
		raw, err := hex.DecodeString(text)
		if err != nil {
			return facts{}, errors.New("the answer is not hexadecimal")
		}
		text = string(raw)
	}
	var f facts
	if err := json.Unmarshal([]byte(text), &f); err != nil {
		return facts{}, errors.New("the answer is not the JSON document asked for")
	}
	return f, nil
}

// maxGlobals is the largest globals file GlobalsDump answers.
const maxGlobals = 16 << 20

var (
	// dumpNamePattern is the database names a dump command takes. It is
	// wider than identPattern, so a database an application made is dumped
	// too, and has no character an option, a connection string or a file
	// name reads as more than a name.
	dumpNamePattern = lazyregexp.New(`^[A-Za-z0-9_.-]{1,63}$`)
	// The MySQL account names GlobalsDump writes between quotes: none holds
	// a quote or a backslash.
	accountUserPattern = lazyregexp.New(`^[A-Za-z0-9_.@$-]{1,32}$`)
	accountHostPattern = lazyregexp.New(`^[A-Za-z0-9_.%:/-]{1,255}$`)
	// The roles of a DEFAULT ROLE clause as SHOW CREATE USER prints them.
	roleListPattern = lazyregexp.New("^`[^`]+`@`[^`]+`(,`[^`]+`@`[^`]+`)*$")
)

// DumpableName reports whether DumpCmd takes database db.
func DumpableName(db string) bool { return dumpNamePattern.MatchString(db) }

// pgDumpEncoding answers the encoding for a dump of the database it runs in.
// The list of a dump is in the dump's encoding, and a restore compares the
// names in it with those that LoadFacts holds in UTF-8. So a database with
// other names than ASCII ones, its own or those of its users, is dumped in
// UTF-8, and any other in its own encoding: a row may hold a byte that means
// no character, which fails a dump that converts it. Nothing converts from
// SQL_ASCII.
const pgDumpEncoding = `SELECT CASE WHEN getdatabaseencoding() NOT IN ('UTF8', 'SQL_ASCII') AND EXISTS (SELECT FROM (
    SELECT nspname FROM pg_namespace UNION ALL SELECT relname FROM pg_class UNION ALL SELECT attname FROM pg_attribute
    UNION ALL SELECT pg_get_userbyid(s.refobjid) FROM pg_shdepend s JOIN pg_database d ON d.oid = s.dbid OR s.classid = 'pg_database'::regclass AND d.oid = s.objid
      WHERE s.refclassid = 'pg_authid'::regclass AND d.datname = current_database()) n(name) WHERE name ~ '[^[:ascii:]]')
  THEN 'UTF8' ELSE getdatabaseencoding() END;
`

// dumpLockWait is how long pg_dump waits for the locks on a database's tables.
const dumpLockWait = 10 * time.Minute

// DumpCmd is the command that writes database db of inst to its output:
// PostgreSQL's custom format, or MySQL statements that name no database, so
// the dump loads into a database of any name. db must be a DumpableName. The
// encoding of a PostgreSQL dump is asked of the database.
func DumpCmd(ctx context.Context, api Execer, inst Instance, db string) (dockerapi.ExecCreate, error) {
	if inst.Engine == EnginePostgres {
		encoding, err := execSQL(ctx, api, inst, db, pgDumpEncoding, nil)
		if err != nil {
			return dockerapi.ExecCreate{}, err
		}
		// Without a limit it waits for a locked table for as long as the backup
		// run lasts, which holds up every other backup of the host.
		wait := fmt.Sprintf("--lock-wait-timeout=%d", dumpLockWait.Milliseconds())
		return dockerapi.ExecCreate{Cmd: []string{"pg_dump", "-Fc", "-U", "postgres", wait, "--dbname=" + db}, User: "postgres",
			Env: append(pgSession(inst), "PGCLIENTENCODING="+strings.TrimSpace(string(encoding)))}, nil
	}
	return dockerapi.ExecCreate{
		// With the GTIDs that the server has executed, a dump would not load
		// into the same server again.
		Cmd: []string{"mysqldump", "--single-transaction", "--routines", "--triggers", "--events", "--set-gtid-purged=OFF", "--", db},
		Env: []string{"MYSQL_PWD=" + inst.SuperPassword},
	}, nil
}

// LoadCmd is the command that loads a dump DumpCmd wrote into database db of
// the MySQL instance inst from its input: each object of the dump replaces the
// one of its name, and what the dump does not hold stays. db must be a
// DumpableName and exist. A PostgreSQL dump is loaded with LoadDumpCmd.
func LoadCmd(inst Instance, db string) dockerapi.ExecCreate {
	return dockerapi.ExecCreate{
		Cmd: []string{"mysql", "-uroot", "--database=" + db},
		Env: []string{"MYSQL_PWD=" + inst.SuperPassword}, AttachStdin: true,
	}
}

// CheckDatabaseName refuses name, at input path, as a database
// CreateDatabase makes in an instance of engine.
func CheckDatabaseName(engine, path, name string) error {
	return checkIdent(engine, path, name, reservedDatabases[engine])
}

const (
	// superResetTimeout bounds setting the superuser's password back.
	superResetTimeout = time.Minute
	// maxErrorLine cuts an engine's error line in a message.
	maxErrorLine = 300
)

// pgExpectedError is what psql prints for a role or tablespace of the
// globals file that the instance already has.
var pgExpectedError = lazyregexp.New(`^ERROR:\s+(role|tablespace) ".*" already exists$`)

// pgHash is a role's password hash as PostgreSQL stores and dumps it.
var pgHash = lazyregexp.New(`SCRAM-SHA-256\$[^\s"']*|md5[0-9a-f]{32}`)

// pgGlobalsErrors is the failure of a PostgreSQL globals load that psql
// ended with exit 0: any error but one for a role or tablespace that
// exists. It names the first such ERROR: line alone; the LINE that follows
// one echoes the statement, which may hold a role's password hash.
func pgGlobalsErrors(inst Instance, stderr []byte) error {
	var failed []string
	for line := range strings.Lines(string(stderr)) {
		line = strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(line, "ERROR:") && !pgExpectedError.MatchString(line) {
			failed = append(failed, line)
		}
	}
	if len(failed) == 0 {
		return nil
	}
	// "syntax error at or near" quotes a token of the file, which can be a
	// role's password hash.
	first := pgHash.ReplaceAllString(redact([]byte(failed[0]), []string{inst.SuperPassword}), "[redacted]")
	if len(first) > maxErrorLine {
		first = strings.ToValidUTF8(first[:maxErrorLine], "")
	}
	detail := fmt.Sprintf("some users and grants of %s did not load (the other statements ran): %s", inst.Container, first)
	if more := len(failed) - 1; more > 0 {
		detail += fmt.Sprintf(" and %d more", more)
	}
	return errcode.New(errcode.DatabasesEngineRefused, detail)
}

// pgVerifierRounds is PostgreSQL's own default (scram_iterations).
const pgVerifierRounds = 4096

// pgVerifier is what PostgreSQL stores for password under salt, a
// SCRAM-SHA-256 verifier (RFC 5802): a statement that sets it gives the
// role the password without holding it. A password of this module is ASCII
// letters and digits, which SASLprep leaves as they are.
func pgVerifier(password string, salt []byte) (string, error) {
	salted, err := pbkdf2.Key(sha256.New, password, salt, pgVerifierRounds, sha256.Size)
	if err != nil {
		return "", fmt.Errorf("databases: derive a password verifier: %w", err)
	}
	mac := func(text string) []byte {
		h := hmac.New(sha256.New, salted)
		h.Write([]byte(text))
		return h.Sum(nil)
	}
	stored := sha256.Sum256(mac("Client Key"))
	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", pgVerifierRounds, b64(salt), b64(stored[:]), b64(mac("Server Key"))), nil
}

// RestoreGlobals runs the statements GlobalsDump wrote in inst, then sets
// the superuser's password to inst.SuperPassword, the one Darkpanel holds,
// whether or not they ran to their end. PostgreSQL's file makes each role
// and then alters it, the superuser and its password too, so psql runs it
// without ON_ERROR_STOP: a role that exists only reports an error, and any
// other error fails the load once every statement ran. The reset shares the
// file's session there, so it sends a verifier, never the password itself:
// the server may log what that session runs. MySQL's file leaves root out;
// mysql stops at its first error.
func RestoreGlobals(ctx context.Context, api Execer, inst Instance, sql []byte) error {
	lit, err := sqlSecret(inst.SuperPassword)
	if err != nil {
		return err
	}
	var ec dockerapi.ExecCreate
	var input io.Reader = bytes.NewReader(sql)
	reset := script{text: "ALTER USER 'root'@'localhost' IDENTIFIED BY " + lit + ";\n"}
	secrets := []string{inst.SuperPassword}
	switch inst.Engine {
	case EnginePostgres:
		ec = dockerapi.ExecCreate{Cmd: []string{"psql", "-X", "-q", "-U", "postgres", "-d", "postgres"}, User: "postgres", Env: pgSession(inst), AttachStdin: true}
		salt := make([]byte, 16)
		_, _ = rand.Read(salt) // never fails
		verifier, err := pgVerifier(inst.SuperPassword, salt)
		if err != nil {
			return err
		}
		secrets = append(secrets, verifier)
		reset = script{text: "ALTER ROLE postgres PASSWORD '" + verifier + "';\n"}
		// The file holds each role's password hash, which a statement that
		// fails would put in the container's log. The session ends on the
		// reset itself: psql goes on with what it has read when the restore
		// is cut off, and could run the file's ALTER ROLE of the superuser
		// after the reset below. The file may set statement logging back on,
		// or leave a transaction aborted, in which the settings and the reset
		// would fail and the server would log the failed statement: the
		// transaction is ended and logging turned off again before the
		// statement with the verifier. With no transaction open, ROLLBACK
		// only warns.
		input = io.MultiReader(strings.NewReader(pgUnlogged), input, strings.NewReader("\nROLLBACK;\n"+pgUnlogged+reset.text))
	case EngineMySQL:
		ec = dockerapi.ExecCreate{Cmd: []string{"mysql", "--batch", "-u", "root"}, Env: []string{"MYSQL_PWD=" + inst.SuperPassword}, AttachStdin: true}
	default:
		return fmt.Errorf("databases: instance %s has the unknown engine %q", inst.Name, inst.Engine)
	}
	var loadErr error
	if len(sql) > 0 {
		code, tail, err := attach(ctx, api, inst, ec, input, io.Discard)
		switch {
		case err != nil:
			loadErr = dockerFailure("load the users and grants in", "container", inst.Container, err)
		case code != 0:
			loadErr = errcode.New(errcode.DatabasesEngineRefused, fmt.Sprintf("the users and grants did not load in %s: %s exited %d: %s",
				inst.Container, ec.Cmd[0], code, redact(tail, []string{inst.SuperPassword})))
		case inst.Engine == EnginePostgres:
			loadErr = pgGlobalsErrors(inst, tail)
		}
	}
	// The load may have given the superuser the file's password, also when
	// the caller's context ended under it.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), superResetTimeout)
	defer cancel()
	if _, err := run(rctx, api, inst, reset, secrets...); err != nil {
		why := errcode.From(err).Detail
		if why == "" {
			why = err.Error()
		}
		detail := "the superuser's password of " + inst.Name + " could not be set back to the one Darkpanel holds: " + why
		if loadErr != nil {
			detail = errcode.From(loadErr).Detail + "; " + detail
		}
		code := errcode.Unavailable
		if errcode.From(err).Code.AdminDetail() || errcode.From(loadErr).Code.AdminDetail() {
			code = errcode.DatabasesEngineRefused
		}
		return errcode.New(code, detail)
	}
	return loadErr
}

// hexAnswer reads the lines of a statement that printed each value in
// hexadecimal, which no name can break. A cut answer is an error: its last
// line could read as a shorter name.
func hexAnswer(answer []byte) ([]string, error) {
	if len(answer) >= maxSQLOutput {
		return nil, errors.New("the answer is longer than the module reads")
	}
	var out []string
	for line := range strings.Lines(string(answer)) {
		raw, err := hex.DecodeString(strings.TrimSpace(line))
		if err != nil {
			return nil, errors.New("the answer is not hexadecimal")
		}
		out = append(out, string(raw))
	}
	return out, nil
}

// DatabaseNames lists the databases of inst a backup dumps, sorted: every
// PostgreSQL database that is no template, and every MySQL database but the
// engine's own. A name may be one DumpableName refuses.
func DatabaseNames(ctx context.Context, api Execer, inst Instance) ([]string, error) {
	stmt := "SELECT encode(convert_to(datname, 'UTF8'), 'hex') FROM pg_database WHERE NOT datistemplate;\n"
	if inst.Engine == EngineMySQL {
		stmt = "SELECT HEX(schema_name) FROM information_schema.schemata;\n"
	}
	answer, err := execSQL(ctx, api, inst, "", stmt, nil)
	if err != nil {
		return nil, err
	}
	names, err := hexAnswer(answer)
	if err != nil {
		return nil, fmt.Errorf("databases: list the databases of %s: %w", inst.Name, err)
	}
	if inst.Engine == EngineMySQL {
		names = slices.DeleteFunc(names, func(n string) bool { return slices.Contains(reservedDatabases[EngineMySQL], strings.ToLower(n)) })
	}
	slices.Sort(names)
	return names, nil
}

// MySQLGranted reports whether an account of the MySQL instance inst has a grant
// that covers database db, by its name or by a pattern. It need not exist: MySQL
// keeps the grants on a name. Grants on all databases do not count, nor does what
// REVOKE ALL PRIVILEGES leaves of a grant: the option to pass it on.
func MySQLGranted(ctx context.Context, api Execer, inst Instance, db string) (bool, error) {
	if !DumpableName(db) {
		return false, fmt.Errorf("databases: %q cannot stand in a statement", db)
	}
	answer, err := execSQL(ctx, api, inst, "", "SELECT COUNT(*) FROM mysql.db WHERE '"+db+"' LIKE db"+
		" AND 'Y' IN (Select_priv, Insert_priv, Update_priv, Delete_priv, Create_priv, Execute_priv);\n", nil)
	if err != nil {
		return false, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(answer)))
	if err != nil {
		return false, fmt.Errorf("databases: count the grants on %s of %s: %w", db, inst.Name, err)
	}
	return n > 0, nil
}

// GlobalsDump answers what a dump of each database leaves out, as
// statements a restore runs: PostgreSQL's roles and their memberships, or
// MySQL's accounts and grants.
func GlobalsDump(ctx context.Context, api Execer, inst Instance) ([]byte, error) {
	if inst.Engine == EngineMySQL {
		return mysqlGlobals(ctx, api, inst)
	}
	out := limitedBuffer{max: maxGlobals + 1}
	ec := dockerapi.ExecCreate{Cmd: []string{"pg_dumpall", "--globals-only", "-U", "postgres"}, User: "postgres", Env: pgSession(inst)}
	code, tail, err := api.ExecAttach(ctx, inst.Container, ec, nil, &out)
	switch {
	case err != nil:
		return nil, fmt.Errorf("databases: dump the globals of %s: %w", inst.Name, err)
	case code != 0:
		return nil, errcode.New(errcode.DatabasesEngineRefused,
			fmt.Sprintf("pg_dumpall in %s failed with exit status %d: %s", inst.Container, code, redact(tail, nil)))
	case out.buf.Len() > maxGlobals:
		return nil, errcode.New(errcode.Unavailable, fmt.Sprintf("the globals of %s are larger than %d MiB", inst.Name, maxGlobals>>20))
	}
	return out.buf.Bytes(), nil
}

// mysqlGlobals writes every account except root and the mysql.* accounts
// as CREATE USER IF NOT EXISTS and GRANT statements, the accounts before
// the grants, so a grant of a role finds it, and each account's default
// roles last: a CREATE USER that names a role not made or granted yet does
// not load. An account whose name the statements cannot hold between
// quotes fails the dump: leaving it out would restore an instance without
// it.
func mysqlGlobals(ctx context.Context, api Execer, inst Instance) ([]byte, error) {
	answer, err := execSQL(ctx, api, inst, "", "SELECT CONCAT(HEX(user), ':', HEX(host)) FROM mysql.user ORDER BY user, host;\n", nil)
	if err != nil {
		return nil, err
	}
	if len(answer) >= maxSQLOutput {
		return nil, fmt.Errorf("databases: list the accounts of %s: the answer is longer than the module reads", inst.Name)
	}
	// print_identified_with_as_hex keeps a password hash, which may hold
	// any byte, readable as text.
	var ask strings.Builder
	ask.WriteString("SET SESSION print_identified_with_as_hex = 1;\n")
	var accounts []string
	for line := range strings.Lines(string(answer)) {
		u, h, _ := strings.Cut(strings.TrimSpace(line), ":")
		ub, uerr := hex.DecodeString(u)
		hb, herr := hex.DecodeString(h)
		if uerr != nil || herr != nil {
			return nil, fmt.Errorf("databases: list the accounts of %s: the answer is not hexadecimal", inst.Name)
		}
		user, host := string(ub), string(hb)
		if user == "root" || strings.HasPrefix(user, "mysql.") {
			continue
		}
		if !accountUserPattern.MatchString(user) || !accountHostPattern.MatchString(host) {
			return nil, errcode.New(errcode.DatabasesNameUnsupported,
				fmt.Sprintf("MySQL account %q at %q of instance %s has a name the globals dump cannot write", user, host, inst.Name))
		}
		account := "'" + user + "'@'" + host + "'"
		ask.WriteString("SHOW CREATE USER " + account + ";\nSHOW GRANTS FOR " + account + ";\n")
		accounts = append(accounts, "`"+user+"`@`"+host+"`")
	}
	if len(accounts) == 0 {
		// restic 0.20.0 fails on an empty input, so nothing cannot be stored.
		return []byte("-- no accounts besides root and MySQL's own\n"), nil
	}
	answer, err = execSQL(ctx, api, inst, "", ask.String(), nil)
	if err != nil {
		return nil, err
	}
	if len(answer) >= maxSQLOutput {
		return nil, errcode.New(errcode.Unavailable, fmt.Sprintf("the accounts and grants of %s are larger than the module reads", inst.Name))
	}
	var creates, grants, defaults []string
	for line := range strings.Lines(string(answer)) {
		stmt := unbatch(strings.TrimRight(line, "\r\n"))
		if rest, ok := strings.CutPrefix(stmt, "CREATE USER "); ok {
			if len(creates) == len(accounts) {
				return nil, fmt.Errorf("databases: dump the globals of %s: MySQL described more accounts than asked for", inst.Name)
			}
			rest, roles, err := cutDefaultRole(rest)
			if err != nil {
				return nil, fmt.Errorf("databases: dump the globals of %s: %w", inst.Name, err)
			}
			if roles != "" {
				defaults = append(defaults, "ALTER USER "+accounts[len(creates)]+" DEFAULT ROLE "+roles+";\n")
			}
			creates = append(creates, "CREATE USER IF NOT EXISTS "+rest+";\n")
		} else if strings.HasPrefix(stmt, "GRANT ") {
			grants = append(grants, stmt+";\n")
		} else {
			return nil, fmt.Errorf("databases: dump the globals of %s: MySQL answered a line that is no CREATE USER or GRANT statement", inst.Name)
		}
	}
	if len(creates) != len(accounts) {
		return nil, fmt.Errorf("databases: dump the globals of %s: MySQL described %d of %d accounts", inst.Name, len(creates), len(accounts))
	}
	return []byte(strings.Join(creates, "") + strings.Join(grants, "") + strings.Join(defaults, "")), nil
}

// cutDefaultRole takes the DEFAULT ROLE clause out of what SHOW CREATE USER
// printed after CREATE USER and returns its roles, "" when there is none.
// The clause stands before REQUIRE; text after it, such as a comment that
// holds the words, is left alone.
func cutDefaultRole(create string) (rest, roles string, err error) {
	head, tail, required := strings.Cut(create, " REQUIRE ")
	head, roles, found := strings.Cut(head, " DEFAULT ROLE ")
	if !found {
		return create, "", nil
	}
	if !roleListPattern.MatchString(roles) {
		return "", "", errors.New("MySQL printed a DEFAULT ROLE clause that is no list of roles")
	}
	if required {
		head += " REQUIRE " + tail
	}
	return head, roles, nil
}

// unbatch undoes the escaping mysql --batch prints a value with: a
// backslash before 0, t, n or another backslash.
func unbatch(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			if c, ok := map[byte]byte{'0': 0, 't': '\t', 'n': '\n', '\\': '\\'}[s[i+1]]; ok {
				b.WriteByte(c)
				i++
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
