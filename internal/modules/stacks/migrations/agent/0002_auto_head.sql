-- When a fetch first found the branch head it holds, as fixed-width RFC 3339
-- UTC text with nanoseconds, the format of core_plans.created_at. A deploy by
-- a person marks the head as seen only when it was known when the plan was
-- made, so a commit pushed after the plan is still deployed. Empty for a
-- head found before this column existed.
--
-- stacks_auto.result also takes two values that 0001 does not name: started,
-- written when an automatic deploy's task starts, and seen, the head a deploy
-- by a person found, which no automatic deploy tries.
ALTER TABLE stacks_fetch ADD COLUMN head_at TEXT NOT NULL DEFAULT '';
