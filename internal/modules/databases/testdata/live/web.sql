-- The second owner's part of the database.
CREATE SCHEMA w;
CREATE TABLE w.x (a text PRIMARY KEY);
INSERT INTO w.x VALUES ('one');
CREATE TABLE z.webs (a int);
CREATE TABLE public.visits (id bigserial PRIMARY KEY, at timestamptz DEFAULT '2026-01-01');
INSERT INTO public.visits DEFAULT VALUES;
-- Who gets a publication must be allowed to create in the database.
CREATE PUBLICATION web_pub FOR TABLE w.x;
