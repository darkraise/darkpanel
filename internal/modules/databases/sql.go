package databases

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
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
	// pgCreateDatabase creates :db unless it is there, and closes it to
	// every role it was not granted to.
	pgCreateDatabase = `SELECT 'CREATE DATABASE ' || quote_ident(:'db') WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = :'db') \gexec
REVOKE CONNECT, TEMPORARY ON DATABASE :"db" FROM PUBLIC;
`
	pgDropDatabase = `DROP DATABASE :"db" WITH (FORCE);
`
	// pgOwnerGrant runs in :db. Its last statement lets the database's
	// read-only users read the tables the new owner will make.
	pgOwnerGrant = `GRANT CONNECT, CREATE, TEMPORARY ON DATABASE :"db" TO :"user";
GRANT USAGE, CREATE ON SCHEMA public TO :"user";
SELECT format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public GRANT SELECT ON TABLES TO %I', :'user', r.rolname)
  FROM pg_database d CROSS JOIN LATERAL aclexplode(d.datacl) a JOIN pg_roles r ON r.oid = a.grantee
  WHERE d.datname = :'db' AND a.privilege_type = 'CONNECT' AND r.rolcanlogin AND NOT r.rolsuper AND r.rolname <> :'user'
    AND NOT has_database_privilege(r.oid, d.oid, 'CREATE') \gexec
`
	// pgReadOnlyGrant runs in :db. Tables made later are readable through
	// the default privileges of the role that makes them: the database's
	// owner, and every other user granted owner of it.
	pgReadOnlyGrant = `GRANT CONNECT ON DATABASE :"db" TO :"user";
GRANT USAGE ON SCHEMA public TO :"user";
GRANT SELECT ON ALL TABLES IN SCHEMA public TO :"user";
SELECT pg_get_userbyid(datdba) AS owner FROM pg_database WHERE datname = :'db' \gset
ALTER DEFAULT PRIVILEGES FOR ROLE :"owner" IN SCHEMA public GRANT SELECT ON TABLES TO :"user";
SELECT format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public GRANT SELECT ON TABLES TO %I', r.rolname, :'user')
  FROM pg_database d JOIN pg_roles r ON r.oid <> d.datdba
  WHERE d.datname = :'db' AND r.rolcanlogin AND NOT r.rolsuper AND has_database_privilege(r.oid, d.oid, 'CREATE') \gexec
`
	// pgRevokeIn runs in each database whose access list names :user and
	// takes back what the two grants above gave there: the user's own
	// rights, the default privileges other roles hold for it, and the
	// default privileges it holds for others, which count as objects it
	// owns until they are gone.
	pgRevokeIn = `REVOKE SELECT ON ALL TABLES IN SCHEMA public FROM :"user";
REVOKE ALL ON SCHEMA public FROM :"user";
SELECT DISTINCT format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public REVOKE SELECT ON TABLES FROM %I', pg_get_userbyid(a.defaclrole), :'user')
  FROM pg_default_acl a CROSS JOIN LATERAL aclexplode(a.defaclacl) x JOIN pg_roles r ON r.oid = x.grantee
  WHERE a.defaclobjtype = 'r' AND a.defaclnamespace = 'public'::regnamespace AND r.rolname = :'user' AND a.defaclrole <> r.oid \gexec
SELECT DISTINCT format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public REVOKE SELECT ON TABLES FROM %I', :'user', r.rolname)
  FROM pg_default_acl a CROSS JOIN LATERAL aclexplode(a.defaclacl) x JOIN pg_roles r ON r.oid = x.grantee
  WHERE a.defaclobjtype = 'r' AND a.defaclnamespace = 'public'::regnamespace AND pg_get_userbyid(a.defaclrole) = :'user' AND a.defaclrole <> r.oid \gexec
REVOKE ALL ON DATABASE :"db" FROM :"user";
`
	pgDropRole = `DROP ROLE :"user";
`
	// pgFacts answers one JSON document about :user and :db; either may be
	// empty. A role owns something when pg_shdepend, which covers every
	// database, records it as an owner of anything but default privileges.
	pgFacts = `SELECT json_build_object(
  'user', (SELECT count(*) FROM pg_roles WHERE rolname = :'user'),
  'super', (SELECT count(*) FROM pg_roles WHERE rolname = :'user' AND (rolsuper OR rolreplication OR rolbypassrls)),
  'database', (SELECT count(*) FROM pg_database WHERE datname = :'db' AND NOT datistemplate),
  'owned', (SELECT count(*) FROM pg_shdepend s JOIN pg_roles r ON r.oid = s.refobjid
    WHERE s.refclassid = 'pg_authid'::regclass AND s.deptype = 'o' AND s.classid <> 'pg_default_acl'::regclass AND r.rolname = :'user'),
  'grants', COALESCE((SELECT json_agg(DISTINCT d.datname::text) FROM pg_database d CROSS JOIN LATERAL aclexplode(d.datacl) a
    JOIN pg_roles r ON r.oid = a.grantee WHERE r.rolname = :'user' AND NOT d.datistemplate), '[]'::json));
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

// createDatabaseScript creates db unless it exists.
func createDatabaseScript(engine, db string) script {
	if engine == EnginePostgres {
		return script{text: pgCreateDatabase, vars: map[string]string{"db": db}}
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
// the PostgreSQL databases whose access list names it.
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
	// Grants are the PostgreSQL databases whose access list names the user.
	Grants []string `json:"grants"`
	// Grantees are the MySQL users that hold a grant on the database alone.
	Grantees []string `json:"grantees"`
	// Wildcards are the MySQL users whose grant is stored under the
	// database's name as written. With an underscore in it that is a
	// pattern, which covers the database and every other name it matches;
	// without one it is the grant Grantees already lists.
	Wildcards []string `json:"wildcards"`
}

// factsScript asks for facts about user and db; either may be empty.
func factsScript(engine, user, db string) script {
	if engine == EnginePostgres {
		return script{text: pgFacts, vars: map[string]string{"db": db, "user": user}}
	}
	return script{text: "SELECT HEX(CAST(JSON_OBJECT(\n" +
		"  'user', (SELECT COUNT(*) FROM mysql.user WHERE user = '" + user + "' AND host = '%'),\n" +
		"  'database', (SELECT COUNT(*) FROM information_schema.schemata WHERE schema_name = '" + db + "'),\n" +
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
