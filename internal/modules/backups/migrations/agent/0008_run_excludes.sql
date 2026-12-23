-- The exclude patterns a run left out of its snapshots, a JSON list, since the
-- plan can have others by now: a run is no copy of a path that they took.
ALTER TABLE backups_runs ADD COLUMN excludes_json TEXT NOT NULL DEFAULT '[]';
