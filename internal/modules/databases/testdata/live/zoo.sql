-- One of every kind of object that a database's ordinary owner can make, as far
-- as PostgreSQL 15 to 19 all know it. The owner runs this.
CREATE SCHEMA z;
COMMENT ON SCHEMA z IS 'zoo';
CREATE EXTENSION btree_gist WITH SCHEMA z;
CREATE EXTENSION hstore;
CREATE EXTENSION citext;
CREATE EXTENSION "uuid-ossp";

CREATE TYPE z.comp AS (a int, b text);
CREATE TYPE z.en AS ENUM ('x', 'y');
CREATE TYPE z.fr AS RANGE (subtype = float8);
CREATE DOMAIN z.pos AS int CHECK (VALUE > 0) DEFAULT 1;
CREATE COLLATION z.c1 (provider = icu, locale = 'de');
CREATE FUNCTION z.sfunc(int, int) RETURNS int LANGUAGE sql IMMUTABLE AS 'SELECT $1 + $2';
CREATE AGGREGATE z.mysum(int) (SFUNC = z.sfunc, STYPE = int, INITCOND = '0');
CREATE OPERATOR z.|+| (LEFTARG = int, RIGHTARG = int, FUNCTION = z.sfunc);
CREATE FUNCTION z.c2t(z.comp) RETURNS text LANGUAGE sql IMMUTABLE AS 'SELECT ($1).b';
CREATE CAST (z.comp AS text) WITH FUNCTION z.c2t(z.comp);
CREATE CONVERSION z.conv FOR 'LATIN1' TO 'UTF8' FROM iso8859_1_to_utf8;
CREATE TEXT SEARCH DICTIONARY z.sd (TEMPLATE = simple);
CREATE TEXT SEARCH CONFIGURATION z.sc (COPY = simple);
ALTER TEXT SEARCH CONFIGURATION z.sc ALTER MAPPING FOR word WITH z.sd;
CREATE PROCEDURE z.pr(i int) LANGUAGE plpgsql SECURITY DEFINER AS $$ BEGIN COMMIT; END $$;
CREATE SEQUENCE z.freeseq START 7;

CREATE TABLE z.t (
  id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, n z.pos, c z.comp, e z.en DEFAULT 'x', h hstore, ci citext,
  u uuid DEFAULT uuid_nil(), g int GENERATED ALWAYS AS (n * 2) STORED, r tstzrange, EXCLUDE USING gist (r WITH &&)
) WITH (fillfactor = 70);
INSERT INTO z.t (n, c, h, ci, r)
  SELECT i, ROW(i, 'q'::text)::z.comp, 'a=>1'::hstore, 'Hi'::citext,
    tstzrange('2026-01-01'::timestamptz + i * interval '1 h', '2026-01-01'::timestamptz + i * interval '1 h' + interval '10 min')
  FROM generate_series(1, 30) i;
ALTER TABLE z.t ADD CONSTRAINT nn CHECK (n < 1000) NOT VALID;
ALTER TABLE z.t CLUSTER ON t_pkey;
ALTER TABLE z.t REPLICA IDENTITY FULL;
CREATE STATISTICS z.st ON id, n FROM z.t;
CREATE TABLE z.parent (a int);
CREATE TABLE z.child (b int) INHERITS (z.parent);
INSERT INTO z.child VALUES (1, 2);
CREATE UNLOGGED TABLE z.ul (a int);
INSERT INTO z.ul VALUES (1);
CREATE TABLE z.a1 (id int PRIMARY KEY, b int);
CREATE TABLE z.b1 (id int PRIMARY KEY, a int REFERENCES z.a1);
ALTER TABLE z.a1 ADD FOREIGN KEY (b) REFERENCES z.b1 DEFERRABLE INITIALLY DEFERRED;
CREATE VIEW z.vw WITH (security_barrier) AS SELECT id, n FROM z.t;
CREATE VIEW z.vw2 WITH (security_invoker) AS SELECT * FROM z.vw;
CREATE FUNCTION z.vtrg() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
CREATE TRIGGER vt INSTEAD OF INSERT ON z.vw FOR EACH ROW EXECUTE FUNCTION z.vtrg();
CREATE RULE ru AS ON DELETE TO z.parent DO INSTEAD NOTHING;
CREATE MATERIALIZED VIEW z.mv AS SELECT count(*) FROM z.t;
CREATE UNIQUE INDEX mvi ON z.mv (count);

-- Partitions of two levels, with keys that belong to those of their table.
CREATE TABLE p (id int, d date, t text, PRIMARY KEY (id, d), UNIQUE (d, t, id)) PARTITION BY RANGE (d);
CREATE INDEX ON p (t);
CREATE TABLE p0 PARTITION OF p FOR VALUES FROM ('2020-01-01') TO ('2020-01-02');
CREATE TABLE p1 PARTITION OF p DEFAULT;
CREATE TABLE p2 PARTITION OF p FOR VALUES FROM ('2022-01-01') TO ('2023-01-01') PARTITION BY LIST (id);
CREATE TABLE p2a PARTITION OF p2 FOR VALUES IN (5);
CREATE TABLE p2b PARTITION OF p2 DEFAULT;
INSERT INTO p VALUES (1, '2020-01-01', 'a'), (2, '2021-01-01', 'b'), (5, '2022-05-05', 'c'), (6, '2022-05-05', 'd');
CREATE TABLE ref (id int PRIMARY KEY, pid int, pd date, FOREIGN KEY (pid, pd) REFERENCES p (id, d));
INSERT INTO ref VALUES (1, 5, '2022-05-05');
CREATE FUNCTION tf() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NEW; END $$;
CREATE TRIGGER tr BEFORE INSERT ON p FOR EACH ROW EXECUTE FUNCTION tf();

-- What needs a key stands behind it in the list of a dump: its comment, and
-- the views and the function that are grouped by it. These keys come before
-- those of the partitions.
CREATE TABLE customers (id int PRIMARY KEY, name varchar(20));
COMMENT ON CONSTRAINT customers_pkey ON customers IS 'commented';
INSERT INTO customers VALUES (1, 'one'), (2, 'two');
CREATE MATERIALIZED VIEW per_customer AS SELECT c.id, c.name, count(*) FROM customers c GROUP BY c.id;
CREATE VIEW by_customer AS SELECT c.id, c.name, count(*) FROM customers c GROUP BY c.id;
CREATE VIEW over_that AS SELECT name FROM by_customer;
CREATE FUNCTION customers_from(first int) RETURNS TABLE (id int, name varchar, n bigint) LANGUAGE sql
  BEGIN ATOMIC SELECT c.id, c.name, count(*) FROM customers c WHERE c.id >= first GROUP BY c.id; END;

-- Schemas whose names are the last words of a kind of entry.
CREATE SCHEMA "DATA";
CREATE TABLE "DATA".customers (id serial PRIMARY KEY);
INSERT INTO "DATA".customers DEFAULT VALUES;
CREATE SCHEMA "SET";
CREATE SEQUENCE "SET".numbers START 5;
CREATE SCHEMA "ATTACH";
CREATE TABLE "ATTACH".customers (a int);
CREATE INDEX customers_a ON "ATTACH".customers (a);

-- Names that a statement has to quote and that the list of a dump does not.
CREATE SCHEMA "My Schema";
COMMENT ON SCHEMA "My Schema" IS 'quoted where a comment names it';
CREATE TABLE "My Schema"."My Table" ("a b" int PRIMARY KEY);
COMMENT ON TABLE "My Schema"."My Table" IS 'x; -- TO "y"';
CREATE TABLE "My Schema"."By Day" ("a day" date PRIMARY KEY) PARTITION BY RANGE ("a day");
CREATE TABLE "My Schema"."By Day 1" PARTITION OF "My Schema"."By Day" DEFAULT;
INSERT INTO "My Schema"."By Day" VALUES ('2026-01-01');
CREATE TABLE "line
break;--TO" (a int);
INSERT INTO "line
break;--TO" VALUES (3);

ALTER TABLE z.t ENABLE ROW LEVEL SECURITY;
CREATE POLICY pp ON z.t FOR SELECT TO zoo_reader USING (n > 3);
CREATE TABLE forced (id int, who text);
INSERT INTO forced VALUES (1, 'a'), (2, 'zoo_app');
ALTER TABLE forced ENABLE ROW LEVEL SECURITY;
ALTER TABLE forced FORCE ROW LEVEL SECURITY;
CREATE POLICY own ON forced USING (who = current_user);
CREATE PUBLICATION zp FOR TABLE z.t (id, n) WHERE (id > 3), p;

GRANT USAGE ON SCHEMA z TO zoo_reader;
GRANT SELECT (id, n), UPDATE (n) ON z.t TO zoo_reader;
GRANT SELECT ON p TO zoo_reader WITH GRANT OPTION;
GRANT SELECT ON "My Schema"."My Table" TO zoo_reader;
REVOKE EXECUTE ON FUNCTION z.sfunc(int, int) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION z.sfunc(int, int) TO zoo_reader, pg_monitor;
GRANT USAGE ON SEQUENCE z.freeseq TO zoo_reader;
GRANT USAGE ON TYPE z.en TO zoo_reader;
ALTER DEFAULT PRIVILEGES IN SCHEMA z GRANT SELECT ON TABLES TO zoo_reader;
ALTER DEFAULT PRIVILEGES REVOKE EXECUTE ON FUNCTIONS FROM PUBLIC;
-- A table that its owner closed to the read-only user, who would get it back
-- from the default rights if the owner alone loaded the dump.
CREATE TABLE hidden (a int);
REVOKE SELECT ON hidden FROM zoo_reader;

SELECT lo_from_bytea(4711, 'blob');
COMMENT ON LARGE OBJECT 4711 IS 'lob';
GRANT SELECT ON LARGE OBJECT 4711 TO zoo_reader;
SELECT count(lo_from_bytea(0, 'x')) FROM generate_series(1, 300);
COMMENT ON COLUMN z.t.n IS 'number';
COMMENT ON CONSTRAINT t_pkey ON z.t IS 'pk';
COMMENT ON SCHEMA public IS 'mine now';

-- web may create in z for as long as its table there takes.
GRANT CREATE, USAGE ON SCHEMA z TO web;
