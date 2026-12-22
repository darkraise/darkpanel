-- The database dumps of plans' runs that have begun and are not known to
-- have ended. A run writes the row before it starts restic for a dump, and
-- removes it when the dump finished, when restic wrote no snapshot, or when
-- the snapshot of a stream that was cut was forgotten. A row that stays is
-- of a dump that was cut short, by the death of its run for instance: the
-- plan's next run forgets the snapshot it left. That is the first one of its
-- plan, instance and database with a time from began_at to before
-- window_end, since restic stamps a snapshot when it starts. db is '' for an
-- instance's users and grants.
CREATE TABLE backups_dumps_begun (
    id         INTEGER PRIMARY KEY,
    plan       TEXT NOT NULL,
    repo       TEXT NOT NULL,
    instance   TEXT NOT NULL,
    db         TEXT NOT NULL,
    began_at   TEXT NOT NULL,
    window_end TEXT NOT NULL
) STRICT;
