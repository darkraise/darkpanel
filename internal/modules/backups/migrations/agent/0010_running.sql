-- The runs that have begun and have no record yet, one for each plan. A run
-- writes the row at its start, and it goes with the run's record. One that
-- stays is of a run that was killed or lost its host's power: it is recorded
-- as failed once the plan's unit has ended.
CREATE TABLE backups_running (
    plan       TEXT PRIMARY KEY,
    started_at TEXT NOT NULL
) STRICT;
