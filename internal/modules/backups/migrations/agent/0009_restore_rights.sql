-- What the users of a PostgreSQL database own and may do there, as the databases
-- module writes it, while a restore in place of its dump has not got to its end:
-- the load makes the tables anew. The next restore of that database goes by it.
ALTER TABLE backups_restores ADD COLUMN rights TEXT NOT NULL DEFAULT '';
