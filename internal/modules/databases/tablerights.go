package databases

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// A load makes the tables of a PostgreSQL dump anew, with the rights they had
// when it was taken. TableRights and RepeatRights, before and after it, let
// the users of today keep theirs.

const (
	// pgOpenTables are the relations a load can make and pgOwnerGrant and
	// pgReadOnlyGrant give rights on.
	pgOpenTables = `pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = 'public' AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S')`
	// pgTableRightsNow answers what every user but a table's owner may do with
	// it. The answer is hexadecimal, which goes back into a statement as it is.
	pgTableRightsNow = `SELECT encode(convert_to(COALESCE(json_agg(json_build_object('name', c.relname, 'oid', c.oid::text, 'rights', (
    SELECT json_object_agg(who, what) FROM (SELECT r.rolname, string_agg(a.privilege_type, ', ')
      FROM aclexplode(c.relacl) a JOIN pg_roles r ON r.oid = a.grantee WHERE a.grantee <> c.relowner GROUP BY 1) g(who, what)))),
    '[]'::json)::text, getdatabaseencoding()), 'hex')
  FROM ` + pgOpenTables + `;
`
	// pgRepeatRights runs after the load, with that answer and with true or
	// false for a load made again in its two places. made are the relations
	// that the load made. One that replaced another gives everybody the rights
	// on that one. One the database lacked before is open to those who may use
	// what its owner makes later, unless the dump gives them a right on any
	// relation: they were users then, and what it does not give them was closed
	// to them.
	pgRepeatRights = `BEGIN;
WITH was AS (SELECT * FROM json_to_recordset(convert_from(decode('%s', 'hex'), getdatabaseencoding())::json) w(name text, oid oid, rights json)),
made AS (SELECT c.relname AS name, c.relkind AS kind, c.relowner AS owner, c.relacl AS acl, w.name IS NULL OR %t AS new, w.rights
  FROM ` + pgOpenTables + ` LEFT JOIN was w ON w.name = c.relname WHERE w.oid IS DISTINCT FROM c.oid)
SELECT format('GRANT %%s ON %%s public.%%I TO %%I', g.what, CASE m.kind WHEN 'S' THEN 'SEQUENCE' ELSE 'TABLE' END, m.name, g.who)
  FROM made m CROSS JOIN LATERAL (SELECT key, value FROM json_each_text(m.rights)
    UNION ALL SELECT r.rolname, string_agg(a.privilege_type, ', ')
      FROM pg_default_acl d CROSS JOIN LATERAL aclexplode(d.defaclacl) a JOIN pg_roles r ON r.oid = a.grantee
      WHERE m.new AND d.defaclrole = m.owner AND d.defaclnamespace = 'public'::regnamespace AND a.grantee <> m.owner
        AND d.defaclobjtype = CASE m.kind WHEN 'S' THEN 'S' ELSE 'r' END
        AND NOT EXISTS (SELECT FROM made o CROSS JOIN LATERAL aclexplode(o.acl) x WHERE x.grantee = a.grantee)
      GROUP BY 1) g(who, what) JOIN pg_roles u ON u.rolname = g.who \gexec
COMMIT;
`
	// maxTableRights is the longest answer of pgTableRightsNow that is read,
	// that about some 50,000 tables.
	maxTableRights = 32 << 20
)

// TableRights is what the users of database db of inst may do with its tables
// now, for RepeatRights. MySQL grants rights on a whole database, which a
// load leaves alone, so there it is empty.
func TableRights(ctx context.Context, api Execer, inst Instance, db string) (string, error) {
	if inst.Engine != EnginePostgres {
		return "", nil
	}
	answer, err := execUpTo(ctx, api, inst, maxTableRights+1, db, pgTableRightsNow, nil)
	if err != nil {
		return "", err
	}
	rights := strings.TrimSpace(string(answer))
	if len(answer) > maxTableRights || rights == "" || strings.Trim(rights, "0123456789abcdef") != "" {
		return "", fmt.Errorf("databases: read the rights on the tables of %s: %w", db, errors.New("the answer is cut or not hexadecimal"))
	}
	return rights, nil
}

// RepeatRights gives the users of db what rights, which TableRights answered
// before a load into it, says that they had, on the tables that the load made
// anew. With again, an earlier load was cut off, and what the users had on the
// tables it made is not known: those count as tables the database lacked.
func RepeatRights(ctx context.Context, api Execer, inst Instance, db, rights string, again bool) error {
	if rights == "" {
		return nil
	}
	_, err := execSQL(ctx, api, inst, db, fmt.Sprintf(pgRepeatRights, rights, again), nil)
	return err
}
