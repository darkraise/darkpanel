-- What tells a plan from an earlier one of its name: the id of the change that
-- created it. The tag by which the keep rules know a plan's own snapshots is
-- made from it, so those of a deleted plan are not counted for the plan that
-- takes its name. The undo of a deletion brings the id back.
ALTER TABLE backups_plans ADD COLUMN id TEXT NOT NULL DEFAULT '';
UPDATE backups_plans SET id = lower(hex(randomblob(16)));
