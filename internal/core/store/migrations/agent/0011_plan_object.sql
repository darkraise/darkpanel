-- The name of what a change is about, as its plan read it, where its input may
-- hold an id alone: a container keeps its name in the records once it is gone.

ALTER TABLE core_plans ADD COLUMN object TEXT NOT NULL DEFAULT '';
