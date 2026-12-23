-- Whose rights the load of a PostgreSQL dump had: 1 for the superuser's, 0 for
-- those of the users who own what the dump holds. load_xid is the transaction
-- of a load over a database that exists, once it is known: PostgreSQL can say
-- later whether that was committed. refused is what of the dump PostgreSQL
-- refused for want of rights, '' for nothing; the list of snapshots shows it
-- to admins until a later restore without the superuser's rights succeeds.
ALTER TABLE backups_restores ADD COLUMN superuser INTEGER NOT NULL DEFAULT 0;
ALTER TABLE backups_restores ADD COLUMN load_xid TEXT NOT NULL DEFAULT '';
ALTER TABLE backups_restores ADD COLUMN refused TEXT NOT NULL DEFAULT '';
