package databases

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// A load makes the tables of a PostgreSQL dump anew, with the owners and the
// rights they had when it was taken, and gives those rights on the schema and
// on later tables again. TableRights and RepeatRights, before and after it, let
// the users of today have what they had, and no more.

const (
	// pgSetAside runs before a load as the superuser. Unlike a loader he may give
	// others rights on what he makes later, and a dump does not say of the tables
	// that he makes for it which of these were taken back. RepeatRights gives him
	// them again.
	pgSetAside = `BEGIN;
SELECT DISTINCT format('ALTER DEFAULT PRIVILEGES %sREVOKE ALL ON %s FROM %s', CASE WHEN a.defaclnamespace <> 0 THEN 'IN SCHEMA public ' END,
    CASE a.defaclobjtype WHEN 'S' THEN 'SEQUENCES' ELSE 'TABLES' END, COALESCE(quote_ident(r.rolname), 'PUBLIC'))
  FROM pg_default_acl a CROSS JOIN LATERAL aclexplode(a.defaclacl) x LEFT JOIN pg_roles r ON r.oid = x.grantee
  WHERE a.defaclrole = current_user::regrole AND a.defaclobjtype IN ('r', 'S') AND a.defaclnamespace IN (0, to_regnamespace('public')) AND x.grantee <> a.defaclrole \gexec
COMMIT;
`
	// pgRights begins a WITH. objects are what TableRights records: the schema
	// public (n), its relations (r, and S for sequences), what each role gives
	// others on those it makes later (d, and g in every schema), and the
	// relations of other schemas (o), of which only the owner counts. pre and ref
	// name one in a statement.
	// rights has a row for each right somebody but the owner has on one, and
	// one without a who for an object on which nobody has any. who is 0 for
	// PUBLIC.
	pgRights = `WITH objects AS (
  SELECT 'n' AS key, 0::oid AS id, nspowner AS owner, nspacl AS acl, '' AS pre, 'SCHEMA public' AS ref FROM pg_namespace WHERE nspname = 'public'
  UNION ALL SELECT CASE WHEN n.nspname <> 'public' THEN 'o' || format('%I.', n.nspname) WHEN c.relkind = 'S' THEN 'S' ELSE 'r' END || c.relname,
      c.oid, c.relowner, CASE n.nspname WHEN 'public' THEN c.relacl END, '',
      format('%s %I.%I', CASE c.relkind WHEN 'S' THEN 'SEQUENCE' ELSE 'TABLE' END, n.nspname, c.relname)
    FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
    WHERE c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S') AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
  UNION ALL SELECT s.letter || k.kind || m.oid, 0, m.oid, d.defaclacl, format('ALTER DEFAULT PRIVILEGES FOR ROLE %I ', m.rolname) || s.clause, k.word
    FROM pg_roles m CROSS JOIN (VALUES ('r', 'TABLES'), ('S', 'SEQUENCES')) k(kind, word)
      CROSS JOIN (VALUES ('d', 'IN SCHEMA public ', to_regnamespace('public')::oid), ('g', '', 0)) s(letter, clause, id)
      LEFT JOIN pg_default_acl d ON d.defaclrole = m.oid AND d.defaclobjtype = k.kind::"char" AND d.defaclnamespace = s.id
    WHERE s.id IS NOT NULL),
rights AS (
  SELECT o.key, o.id, o.owner, a.grantee AS who, a.is_grantable AS opt, NULL::name AS col, a.privilege_type AS what
    FROM objects o LEFT JOIN LATERAL aclexplode(o.acl) a ON a.grantee <> o.owner
  UNION SELECT o.key, o.id, o.owner, a.grantee, a.is_grantable, t.attname, a.privilege_type
    FROM objects o JOIN pg_attribute t ON t.attrelid = o.id AND NOT t.attisdropped CROSS JOIN LATERAL aclexplode(t.attacl) a
    WHERE a.grantee <> o.owner AND o.key NOT LIKE 'o%'),
`
	// pgRecordIn begins a script that reads a record, whose rows and pgRecordEnd
	// follow it. A row u is a role the record knows of: one without other rows had
	// no right. There is none when the database lacks the schema public, which
	// then comes back with the rights of the dump. A row k is a role that the dump
	// names, and PUBLIC. A row m says that a restore made the database, whose
	// tables then go by the dump. again is on the rows of a relation that was made
	// again since the dump.
	// The rows go through COPY, because the server and psql hold a value in a
	// statement several times: a record of 20 MB took 300 MB.
	pgRecordIn = `BEGIN;
CREATE TEMP TABLE recorded (key text, id oid, owner oid, who oid, opt boolean, col name, what text, again boolean) ON COMMIT DROP;
COPY recorded FROM stdin;
`
	pgRecordEnd = `\.
ANALYZE recorded;
`
	// pgTableRightsNow answers the database and the rows of a record of the rights
	// there, or, while tables of an earlier record of that database are gone or were made
	// anew since, that one: a load that did not get to its end left them so. Of
	// it are the rights of the roles it knows, on those tables, the schema and
	// what is made later; a role made since has on those tables what their owner
	// gives on new ones. Tables that it does not name are left out: the load may
	// have made them.
	pgTableRightsNow = `SELECT system_identifier || '.' || d.oid AS here FROM pg_control_system() CROSS JOIN pg_database d WHERE d.datname = current_database() \gset
\echo :here
COPY (` + pgRights + `now AS (SELECT key, id, owner, who, NULLIF(opt, false) AS opt, col, string_agg(what, ',') AS what,
    NULLIF(id = ANY (:'again'::oid[]), false) AS again FROM rights GROUP BY 1, 2, 3, 4, 5, 6),
early AS (SELECT * FROM recorded WHERE :'here' = :'of'),
made AS (SELECT EXISTS (SELECT FROM early WHERE key = 'm') AS anew),
known AS (SELECT who FROM early WHERE key = 'u'),
stale AS (SELECT DISTINCT e.key, e.id, e.owner, e.again FROM early e WHERE e.id <> 0 AND NOT EXISTS (SELECT FROM objects o WHERE o.key = e.key AND o.id = e.id)),
record AS (
  SELECT 'm' AS key, NULL::oid AS id, NULL::oid AS owner, NULL::oid AS who, NULL::boolean AS opt, NULL::name AS col, NULL AS what, NULL::boolean AS again FROM made WHERE anew
  UNION ALL SELECT 'k', NULL, NULL, k.who, NULL, NULL, NULL, NULL FROM (SELECT 0::oid UNION ALL SELECT oid FROM pg_roles
    WHERE encode(convert_to(rolname, 'UTF8'), 'hex') = ANY (string_to_array(:'known', ','))) k(who)
  UNION ALL SELECT 'u', NULL, NULL, u.who, NULL, NULL, NULL, NULL FROM made CROSS JOIN (SELECT 0::oid UNION ALL SELECT oid FROM pg_roles) u(who)
    WHERE CASE WHEN anew THEN EXISTS (SELECT FROM now n WHERE n.id = 0 AND n.who = u.who AND u.who <> 0)
      ELSE to_regnamespace('public') IS NOT NULL OR EXISTS (SELECT FROM stale) END
  UNION ALL SELECT n.* FROM now n LEFT JOIN (SELECT DISTINCT key, id FROM early WHERE id <> 0) e ON e.key = n.key AND e.id = n.id
    CROSS JOIN made WHERE (n.id <> 0 OR n.who IS NOT NULL) AND CASE
    WHEN anew THEN n.id = 0 AND n.who <> 0
    WHEN NOT EXISTS (SELECT FROM stale) THEN true
    WHEN n.id <> 0 THEN e.id IS NOT NULL
    ELSE n.who NOT IN (SELECT who FROM known) OR n.key <> 'n' AND n.owner NOT IN (SELECT who FROM known) END
  UNION ALL SELECT e.key, COALESCE(o.id, e.id), e.owner, e.who, e.opt, e.col, e.what, e.again FROM early e LEFT JOIN objects o USING (key)
    WHERE EXISTS (SELECT FROM stale) AND (e.id = 0 OR e.key IN (SELECT key FROM stale))
  UNION ALL SELECT s.key, COALESCE(o.id, s.id), s.owner, n.who, n.opt, NULL, n.what, s.again FROM stale s LEFT JOIN objects o USING (key)
    JOIN now n ON n.key IN ('d' || left(s.key, 1) || s.owner, 'g' || left(s.key, 1) || s.owner) WHERE n.who NOT IN (SELECT who FROM known))
SELECT * FROM record) TO STDOUT;
COMMIT;
`
	// pgRepeatRights runs after the load, with the record. was are its rights,
	// one in a row, want those that everybody but the owner is to have, and
	// owners whom each object is to belong to. An object that the record names is
	// as it was, but a relation stays with its owner in the dump unless the one
	// it had is an ordinary user: PostgreSQL runs the code of an index with the
	// rights of the table's owner, also by itself. A dump has no code that runs
	// with those of a schema's owner. One of a role that is gone counts as a new
	// one. fresh are the relations that the database lacked: on those a user has
	// no more than their owner gives on new ones, and one whom the dump names
	// no more than it gives him, because he was a user then and what it does not
	// give was closed to him. So it is with a relation that was made again since:
	// of the rights that somebody gives on new ones he has none there that the
	// dump does not give, unless he owned it. What the record does not know of a
	// role stays.
	// The rights are given in the order in which the roles were made, as they
	// stand on a table of a database whose users Darkpanel made.
	// A database can have hundreds of thousands of rights, and a server little
	// memory. Joins and groups go to the disk when they need more; IN, NOT IN
	// and EXCEPT do not, so they stand here only for what is small.
	pgRepeatRights = pgRights + `was AS (SELECT r.key, r.id, r.owner, r.who, COALESCE(r.opt, false) AS opt, r.col, w.what, COALESCE(r.again, false) AS again
  FROM recorded r LEFT JOIN LATERAL regexp_split_to_table(r.what, ',') w(what) ON true WHERE EXISTS (SELECT FROM pg_roles WHERE oid = r.owner)),
named AS (SELECT DISTINCT key, owner FROM was),
now AS (SELECT key, who, opt, col, what FROM rights WHERE who IS NOT NULL),
known AS (SELECT who FROM recorded WHERE key = 'k'),
gives AS (SELECT DISTINCT substr(key, 2, 1) AS kind, owner, who, opt, what FROM was WHERE key ~ '^[dg]' AND who IS NOT NULL),
fresh AS (SELECT o.key, o.owner FROM objects o WHERE o.id <> 0 AND NOT EXISTS (SELECT FROM named w WHERE w.key = o.key)),
opened AS (SELECT o.key, g.who, g.opt, g.what FROM fresh o JOIN gives g ON g.kind = left(o.key, 1) AND g.owner = o.owner),
ordinary AS (SELECT r.oid FROM pg_roles r WHERE r.oid IN (SELECT DISTINCT owner FROM was) AND NOT (` + pgIsLoader + `) AND ` + pgOrdinary + `),
owners AS (SELECT o.key, CASE WHEN w.owner IN (SELECT oid FROM ordinary) OR o.id = 0 THEN COALESCE(w.owner, o.owner) ELSE o.owner END AS owner
  FROM objects o LEFT JOIN named w USING (key)),
want AS (SELECT t.* FROM (
    SELECT w.key, w.who, w.opt, w.col, w.what FROM was w JOIN objects o USING (key)
      LEFT JOIN pg_attribute a ON a.attrelid = o.id AND a.attname = w.col AND NOT a.attisdropped
      LEFT JOIN (SELECT DISTINCT g.kind, g.who, g.what FROM gives g JOIN known USING (who)) g
        ON w.again AND w.col IS NULL AND w.who <> o.owner AND g.kind = left(w.key, 1) AND g.who = w.who AND g.what = w.what
      LEFT JOIN now n ON n.key = w.key AND n.who = w.who AND n.what = w.what AND n.col IS NULL
      WHERE (w.col IS NULL OR a.attname IS NOT NULL) AND (g.who IS NULL OR n.who IS NOT NULL)
    UNION SELECT n.* FROM now n WHERE NOT EXISTS (SELECT FROM fresh f WHERE f.key = n.key) AND NOT EXISTS (SELECT FROM recorded u WHERE u.key = 'u' AND u.who = n.who)
    UNION SELECT n.* FROM now n JOIN fresh f USING (key) WHERE NOT EXISTS (SELECT FROM opened d WHERE d.key = n.key AND d.who = n.who)
    UNION SELECT d.key, d.who, d.opt, NULL, d.what FROM opened d LEFT JOIN known k USING (who)
      LEFT JOIN now n ON n.key = d.key AND n.who = d.who AND n.what = d.what AND n.col IS NULL WHERE k.who IS NULL OR n.who IS NOT NULL) t
  JOIN owners k USING (key) WHERE t.who <> k.owner AND (t.who = 0 OR t.who IN (SELECT oid FROM pg_roles))),
differ AS (SELECT key FROM (SELECT * FROM now UNION ALL SELECT * FROM want) x GROUP BY key, who, opt, col, what HAVING count(*) = 1
  UNION SELECT key FROM owners k JOIN objects o USING (key) WHERE k.owner <> o.owner)
SELECT statement FROM (
  SELECT 1, 0::oid, format('ALTER %s OWNER TO %I', o.ref, r.rolname) FROM owners k JOIN objects o USING (key) JOIN pg_roles r ON r.oid = k.owner
    WHERE k.owner <> o.owner AND NOT EXISTS (SELECT FROM pg_depend p WHERE o.ref LIKE 'SEQUENCE %' AND p.classid = 'pg_class'::regclass AND p.objid = o.id
      AND p.refclassid = 'pg_class'::regclass AND p.refobjsubid <> 0) -- that of a column goes with its table
  UNION ALL SELECT 2, 0, format('%sREVOKE ALL ON %s FROM %s CASCADE', o.pre, o.ref, string_agg(DISTINCT quote_ident(COALESCE(r.rolname, 'public')), ', '))
    FROM differ JOIN objects o USING (key) JOIN owners k USING (key) JOIN now n USING (key) LEFT JOIN pg_roles r ON r.oid = n.who
    WHERE n.who <> k.owner GROUP BY o.key, o.pre, o.ref
  UNION ALL SELECT 3, r.oid, format('%sGRANT %s ON %s TO %I%s', o.pre, string_agg(w.what || COALESCE(' (' || quote_ident(w.col) || ')', ''), ', '), o.ref,
      COALESCE(r.rolname, 'public'), CASE WHEN w.opt THEN ' WITH GRANT OPTION' END)
    FROM differ JOIN objects o USING (key) JOIN want w USING (key) LEFT JOIN pg_roles r ON r.oid = w.who GROUP BY o.key, o.pre, o.ref, r.oid, r.rolname, w.opt
) s(step, who, statement) ORDER BY step, who, statement \gexec
COMMIT;
`
	// itsOwnRights is the row of a database that a restore made.
	itsOwnRights = "m\t\\N\t\\N\t\\N\t\\N\t\\N\t\\N\t\\N\n"
	// maxTableRights is the longest answer of pgTableRightsNow that is read,
	// that about some 50,000 tables with ten users.
	maxTableRights = 32 << 20
)

// splitRights is the database and the rows of a record. Each row has the tabs
// of its columns and ends its line, so none can end the rows in a script.
func splitRights(rights string) (of, rows string, err error) {
	of, rows, _ = strings.Cut(rights, "\n")
	if of == "" || strings.Trim(of, "0123456789.") != "" || rows != "" && !strings.HasSuffix(rows, "\n") {
		return "", "", errors.New("the answer is cut or not understood")
	}
	for row := range strings.Lines(rows) {
		if strings.Count(row, "\t") != 7 {
			return "", "", errors.New("the answer is not understood")
		}
	}
	return of, rows, nil
}

// TableRights is the record of what the users of database db of inst own and
// may do in its schema public now, for RepeatRights after the load of c. earlier,
// when set, is the one a load before went by that did not get to its end: what is
// missing since is taken from it. MySQL grants rights on a whole database, which
// a load leaves alone, so there the record is empty.
func TableRights(ctx context.Context, api Execer, inst Instance, db, earlier string, c LoadChoice) (string, error) {
	if inst.Engine != EnginePostgres {
		return "", nil
	}
	of, rows := "", ""
	if earlier != "" {
		var err error
		if of, rows, err = splitRights(earlier); err != nil {
			return "", fmt.Errorf("databases: read the earlier rights on the tables of %s: %w", db, err)
		}
	}
	known := make([]string, len(c.Known))
	for i, user := range c.Known {
		known[i] = hex.EncodeToString([]byte(user))
	}
	again := strings.Trim(strings.Join(strings.Fields(fmt.Sprint(c.Again)), ","), "[]")
	answer, err := execUpTo(ctx, api, inst, maxTableRights+1, db, pgRecordIn+rows+pgRecordEnd+`\set of '`+of+"'\n"+
		`\set known '`+strings.Join(known, ",")+"'\n"+`\set again '{`+again+"}'\n"+pgTableRightsNow, nil)
	if err != nil {
		return "", err
	}
	rights := string(answer)
	if _, _, err = splitRights(rights); err == nil && len(rights) > maxTableRights {
		err = errors.New("the answer is cut")
	}
	if err != nil {
		return "", fmt.Errorf("databases: read the rights on the tables of %s: %w", db, err)
	}
	return rights, nil
}

// NewTableRights is the record of database db of inst, which a restore has just
// made: its tables are to get the rights that the dump has of them.
func NewTableRights(ctx context.Context, api Execer, inst Instance, db string) (string, error) {
	rights, err := TableRights(ctx, api, inst, db, "", LoadChoice{})
	if err != nil || rights == "" {
		return "", err
	}
	of, _, err := splitRights(rights)
	return of + "\n" + itsOwnRights, err
}

// SetRightsAside takes from everybody the rights that database db gives on what
// the superuser makes later, for a load as him. RepeatRights gives them back,
// from what TableRights answered before.
func SetRightsAside(ctx context.Context, api Execer, inst Instance, db string) error {
	_, err := execSQL(ctx, api, inst, db, pgSetAside, nil)
	return err
}

// RepeatLater runs LoadChoice.Later in db, a database that the restore has made,
// after loader's load into it.
func RepeatLater(ctx context.Context, api Execer, inst Instance, db, loader string, later []string) error {
	if len(later) == 0 {
		return nil
	}
	_, err := execSQL(ctx, api, inst, db, pgAsLoader+laterScript(later), map[string]string{"loader": loader})
	return err
}

func laterScript(later []string) string {
	return "BEGIN;\n" + strings.Join(later, ";\n") + ";\nCOMMIT;\n"
}

// RepeatRights gives the users of db, after loader's load into it, what rights,
// the answer of TableRights before it, says that they had. It is one
// transaction, which another try can repeat, and does not wait for long behind
// somebody else's. EndLoad and RemoveLoader end one whose caller has gone. later
// is LoadChoice.Later, for a database that a restore made before.
func RepeatRights(ctx context.Context, api Execer, inst Instance, db, loader, rights string, later []string) error {
	if rights == "" {
		return nil
	}
	_, rows, err := splitRights(rights)
	if err != nil {
		return fmt.Errorf("databases: repeat the rights on the tables of %s: %w", db, err)
	}
	const limits = "SET application_name = :'loader';\nSET lock_timeout = '10s';\n"
	text := limits + pgRecordIn + rows + pgRecordEnd + pgRepeatRights
	if len(later) > 0 && (strings.HasPrefix(rows, itsOwnRights) || strings.Contains(rows, "\n"+itsOwnRights)) {
		text += laterScript(later)
	}
	_, err = execSQL(ctx, api, inst, db, text, map[string]string{"loader": loader})
	return err
}
