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
	// pgRights begins a WITH. objects are what TableRights records: the schema
	// public (n), its relations (r, and S for sequences), what each role gives
	// others on those it makes later (d), and the relations of other schemas (o),
	// of which only the owner counts. pre and ref name one in a statement.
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
  UNION ALL SELECT 'd' || k.kind || m.oid, 0, m.oid, d.defaclacl, format('ALTER DEFAULT PRIVILEGES FOR ROLE %I IN SCHEMA public ', m.rolname), k.word
    FROM pg_roles m CROSS JOIN (VALUES ('r', 'TABLES'), ('S', 'SEQUENCES')) k(kind, word)
      LEFT JOIN pg_default_acl d ON d.defaclrole = m.oid AND d.defaclobjtype = k.kind::"char" AND d.defaclnamespace = to_regnamespace('public')
    WHERE to_regnamespace('public') IS NOT NULL),
rights AS (
  SELECT o.key, o.id, o.owner, a.grantee AS who, a.is_grantable AS opt, NULL::name AS col, a.privilege_type AS what
    FROM objects o LEFT JOIN LATERAL aclexplode(o.acl) a ON a.grantee <> o.owner
  UNION SELECT o.key, o.id, o.owner, a.grantee, a.is_grantable, t.attname, a.privilege_type
    FROM objects o JOIN pg_attribute t ON t.attrelid = o.id AND NOT t.attisdropped CROSS JOIN LATERAL aclexplode(t.attacl) a
    WHERE a.grantee <> o.owner AND o.key NOT LIKE 'o%'),
`
	// pgRecord are the rows of the record in :rows, which is hexadecimal and so
	// goes into a statement as it is. A row u is a role the record knows of: one
	// without other rows had no right. There is none when the database lacks the
	// schema public, which then comes back with the rights of the dump. A row m
	// says that a restore made the database, whose tables then go by the dump.
	pgRecord = `json_to_recordset(convert_from(decode(:'rows', 'hex'), getdatabaseencoding())::json)
    r(key text, id oid, owner oid, who oid, opt boolean, col name, what text)`
	// pgTableRightsNow answers the database and a record of the rights there, or,
	// while tables of an earlier record of that database are gone or were made
	// anew since, that one: a load that did not get to its end left them so. Of
	// it are the rights of the roles it knows, on those tables, the schema and
	// what is made later; a role made since has on those tables what their owner
	// gives on new ones. Tables that it does not name are left out: the load may
	// have made them.
	pgTableRightsNow = pgRights + `now AS (SELECT key, id, owner, who, NULLIF(opt, false) AS opt, col, string_agg(what, ',') AS what FROM rights GROUP BY 1, 2, 3, 4, 5, 6),
here AS (SELECT system_identifier || '.' || d.oid AS db FROM pg_control_system() CROSS JOIN pg_database d WHERE d.datname = current_database()),
early AS (SELECT r.* FROM ` + pgRecord + ` JOIN here ON here.db = :'of'),
made AS (SELECT EXISTS (SELECT FROM early WHERE key = 'm') AS anew),
known AS (SELECT who FROM early WHERE key = 'u'),
stale AS (SELECT DISTINCT e.key, e.id, e.owner FROM early e WHERE e.id <> 0 AND NOT EXISTS (SELECT FROM objects o WHERE o.key = e.key AND o.id = e.id)),
record AS (
  SELECT 'm' AS key, NULL::oid AS id, NULL::oid AS owner, NULL::oid AS who, NULL::boolean AS opt, NULL::name AS col, NULL AS what FROM made WHERE anew
  UNION ALL SELECT 'u', NULL, NULL, u.who, NULL, NULL, NULL FROM made CROSS JOIN (SELECT 0::oid UNION ALL SELECT oid FROM pg_roles) u(who)
    WHERE CASE WHEN anew THEN EXISTS (SELECT FROM now n WHERE n.id = 0 AND n.who = u.who AND u.who <> 0)
      ELSE to_regnamespace('public') IS NOT NULL OR EXISTS (SELECT FROM stale) END
  UNION ALL SELECT n.* FROM now n CROSS JOIN made WHERE (n.id <> 0 OR n.who IS NOT NULL) AND CASE
    WHEN anew THEN n.id = 0 AND n.who <> 0
    WHEN NOT EXISTS (SELECT FROM stale) THEN true
    WHEN n.id <> 0 THEN EXISTS (SELECT FROM early e WHERE e.key = n.key AND e.id = n.id)
    ELSE n.who NOT IN (SELECT who FROM known) OR n.key <> 'n' AND n.owner NOT IN (SELECT who FROM known) END
  UNION ALL SELECT e.key, COALESCE(o.id, e.id), e.owner, e.who, e.opt, e.col, e.what FROM early e LEFT JOIN objects o USING (key)
    WHERE EXISTS (SELECT FROM stale) AND (e.id = 0 OR e.key IN (SELECT key FROM stale))
  UNION ALL SELECT s.key, COALESCE(o.id, s.id), s.owner, n.who, n.opt, NULL, n.what FROM stale s LEFT JOIN objects o USING (key)
    JOIN now n ON n.key = 'd' || left(s.key, 1) || s.owner WHERE n.who NOT IN (SELECT who FROM known))
SELECT here.db || ':' || encode(convert_to((SELECT json_agg(json_strip_nulls(to_json(record))) FROM record)::text, getdatabaseencoding()), 'hex') FROM here;
`
	// pgRepeatRights runs after the load, with the record. was are its rights,
	// one in a row, want those that everybody but the owner is to have, and
	// owners whom each object is to belong to. An object that the record names is
	// as it was, but a relation stays with its owner in the dump unless the one
	// it had is an ordinary user: PostgreSQL runs the code of an index with the
	// rights of the table's owner, also by itself. A dump has no code that runs
	// with those of a schema's owner. One of a role that is gone counts as a new
	// one. fresh are the relations that the database lacked: on those a user has
	// no more than their owner gives on new ones, and nothing when the dump
	// closes one to him. It does so to those who had a right on any table then.
	// What the record does not know of a role stays.
	pgRepeatRights = `BEGIN;
` + pgRights + `record AS (SELECT * FROM ` + pgRecord + `),
was AS (SELECT r.key, r.id, r.owner, r.who, COALESCE(r.opt, false) AS opt, r.col, w.what
  FROM record r LEFT JOIN LATERAL regexp_split_to_table(r.what, ',') w(what) ON true WHERE EXISTS (SELECT FROM pg_roles WHERE oid = r.owner)),
now AS (SELECT key, who, opt, col, what FROM rights WHERE who IS NOT NULL),
made AS (SELECT * FROM objects o WHERE id <> 0 AND NOT EXISTS (SELECT FROM was w WHERE w.key = o.key AND w.id = o.id)),
fresh AS (SELECT * FROM made o WHERE NOT EXISTS (SELECT FROM was w WHERE w.key = o.key)),
knew AS (SELECT n.who FROM now n JOIN made USING (key) UNION SELECT owner FROM made),
opened AS (SELECT o.key, w.who, w.opt, w.what FROM fresh o JOIN was w ON w.key = 'd' || left(o.key, 1) || o.owner),
ordinary AS (SELECT r.oid FROM pg_roles r WHERE r.oid IN (SELECT owner FROM was) AND NOT (` + pgIsLoader + `) AND ` + pgOrdinary + `),
owners AS (SELECT o.key, CASE WHEN w.owner IN (SELECT oid FROM ordinary) OR o.id = 0 THEN COALESCE(w.owner, o.owner) ELSE o.owner END AS owner
  FROM objects o LEFT JOIN (SELECT DISTINCT key, owner FROM was) w USING (key)),
want AS (SELECT t.* FROM (
    SELECT w.key, w.who, w.opt, w.col, w.what FROM was w JOIN objects o USING (key)
      WHERE w.col IS NULL OR EXISTS (SELECT FROM pg_attribute a WHERE a.attrelid = o.id AND a.attname = w.col AND NOT a.attisdropped)
    UNION SELECT n.* FROM now n WHERE n.key NOT IN (SELECT key FROM fresh) AND n.who NOT IN (SELECT who FROM record WHERE key = 'u')
    UNION SELECT n.* FROM now n WHERE n.key IN (SELECT key FROM fresh) AND NOT EXISTS (SELECT FROM opened d WHERE d.key = n.key AND d.who = n.who)
    UNION SELECT d.key, d.who, d.opt, NULL, d.what FROM opened d WHERE d.who NOT IN (SELECT who FROM knew)
      OR EXISTS (SELECT FROM now n WHERE n.key = d.key AND n.who = d.who AND n.what = d.what AND n.col IS NULL)) t
  JOIN owners k USING (key) WHERE t.who <> k.owner AND (t.who = 0 OR EXISTS (SELECT FROM pg_roles WHERE oid = t.who))),
differ AS (SELECT key FROM (TABLE now EXCEPT TABLE want) x UNION SELECT key FROM (TABLE want EXCEPT TABLE now) x
  UNION SELECT key FROM owners k JOIN objects o USING (key) WHERE k.owner <> o.owner)
SELECT statement FROM (
  SELECT 1, format('ALTER %s OWNER TO %I', o.ref, r.rolname) FROM owners k JOIN objects o USING (key) JOIN pg_roles r ON r.oid = k.owner
    WHERE k.owner <> o.owner AND NOT EXISTS (SELECT FROM pg_depend p WHERE o.ref LIKE 'SEQUENCE %' AND p.classid = 'pg_class'::regclass AND p.objid = o.id
      AND p.refclassid = 'pg_class'::regclass AND p.refobjsubid <> 0) -- that of a column goes with its table
  UNION ALL SELECT 2, format('%sREVOKE ALL ON %s FROM %s CASCADE', o.pre, o.ref, string_agg(DISTINCT quote_ident(COALESCE(r.rolname, 'public')), ', '))
    FROM differ JOIN objects o USING (key) JOIN owners k USING (key) JOIN now n USING (key) LEFT JOIN pg_roles r ON r.oid = n.who
    WHERE n.who <> k.owner GROUP BY o.key, o.pre, o.ref
  UNION ALL SELECT 3, format('%sGRANT %s ON %s TO %I%s', o.pre, string_agg(w.what || COALESCE(' (' || quote_ident(w.col) || ')', ''), ', '), o.ref,
      COALESCE(r.rolname, 'public'), CASE WHEN w.opt THEN ' WITH GRANT OPTION' END)
    FROM differ JOIN objects o USING (key) JOIN want w USING (key) LEFT JOIN pg_roles r ON r.oid = w.who GROUP BY o.key, o.pre, o.ref, r.rolname, w.opt
) s(step, statement) ORDER BY step, statement \gexec
COMMIT;
`
	// maxTableRights is the longest answer of pgTableRightsNow that is read,
	// that about some 50,000 tables.
	maxTableRights = 32 << 20
)

// splitRights is the database and the rows of a record.
func splitRights(rights string) (of, rows string, err error) {
	of, rows, _ = strings.Cut(rights, ":")
	if of == "" || rows == "" || strings.Trim(of, "0123456789.") != "" || strings.Trim(rows, "0123456789abcdef") != "" {
		return "", "", errors.New("the answer is cut or not understood")
	}
	return of, rows, nil
}

// TableRights is the record of what the users of database db of inst own and
// may do in its schema public now, for RepeatRights. earlier, when set, is the
// one a load before went by that did not get to its end: what is missing since
// is taken from it. MySQL grants rights on a whole database, which a load leaves
// alone, so there the record is empty.
func TableRights(ctx context.Context, api Execer, inst Instance, db, earlier string) (string, error) {
	if inst.Engine != EnginePostgres {
		return "", nil
	}
	of, rows := "", hex.EncodeToString([]byte("[]"))
	if earlier != "" {
		var err error
		if of, rows, err = splitRights(earlier); err != nil {
			return "", fmt.Errorf("databases: read the earlier rights on the tables of %s: %w", db, err)
		}
	}
	answer, err := execUpTo(ctx, api, inst, maxTableRights+1, db, `\set of '`+of+"'\n"+`\set rows '`+rows+"'\n"+pgTableRightsNow, nil)
	if err != nil {
		return "", err
	}
	rights := strings.TrimSpace(string(answer))
	if _, _, err = splitRights(rights); err == nil && len(answer) > maxTableRights {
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
	rights, err := TableRights(ctx, api, inst, db, "")
	if err != nil || rights == "" {
		return "", err
	}
	of, _, err := splitRights(rights)
	return of + ":" + hex.EncodeToString([]byte(`[{"key":"m"}]`)), err
}

// RepeatRights gives the users of db, after a load into it, what rights, the
// answer of TableRights before it, says that they had.
func RepeatRights(ctx context.Context, api Execer, inst Instance, db, rights string) error {
	if rights == "" {
		return nil
	}
	_, rows, err := splitRights(rights)
	if err != nil {
		return fmt.Errorf("databases: repeat the rights on the tables of %s: %w", db, err)
	}
	_, err = execSQL(ctx, api, inst, db, `\set rows '`+rows+"'\n"+pgRepeatRights, nil)
	return err
}
