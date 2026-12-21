-- When a plan's timer was last turned on: by its creation, by enabling it,
-- by an undo or by the module coming back on. A plan turned on again is due
-- from then, not from its last success before the pause. "" in a row from
-- before this column.
ALTER TABLE backups_plans ADD COLUMN enabled_at TEXT NOT NULL DEFAULT '';
