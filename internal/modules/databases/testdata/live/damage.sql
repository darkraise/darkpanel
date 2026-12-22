-- What happened to the database since the dump. The superuser runs this, for
-- its owner but for the last two statements.
SET search_path = public;
SET ROLE zoo_app;
ALTER TABLE z.t DISABLE ROW LEVEL SECURITY;
DROP PUBLICATION zp;
DELETE FROM z.t WHERE id > 5;
DROP VIEW z.vw CASCADE;
REVOKE SELECT (id, n) ON z.t FROM zoo_reader;
SELECT lo_unlink(4711);
DROP FUNCTION z.c2t(z.comp) CASCADE;
DROP TEXT SEARCH CONFIGURATION z.sc;
TRUNCATE z.a1 CASCADE;
CREATE TABLE p2024 PARTITION OF p FOR VALUES FROM ('2024-01-01') TO ('2025-01-01');
INSERT INTO p VALUES (9, '2024-05-05', 'since');
RESET ROLE;
UPDATE w.x SET a = 'two';
ALTER TABLE z.webs OWNER TO zoo_app;
