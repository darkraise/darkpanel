-- The name of what a change is about, as its plan read it, where its input may
-- hold an id alone. A host sends it with its journal, so core_audit has it too:
-- NULL where there is none, and in every entry of an older agent.

ALTER TABLE core_plans ADD COLUMN object TEXT NOT NULL DEFAULT '';
ALTER TABLE core_audit ADD COLUMN object TEXT;
