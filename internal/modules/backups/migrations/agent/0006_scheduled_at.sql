-- When a plan's schedule or random delay was last changed, by its creation
-- too. A due time from before that is one of the old schedule, so the plan
-- is due from then on. "" in a row from before this column.
ALTER TABLE backups_plans ADD COLUMN scheduled_at TEXT NOT NULL DEFAULT '';
