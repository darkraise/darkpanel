-- Input-computed lock keys (M12 spec 1.6): the keys an action's LockKeysFor
-- computed at plan and its Plan resolved from host state, stored as a JSON
-- array on the plan and on its change, so apply, undo, repair and recovery
-- take the same set beside the action's static keys. Existing rows keep
-- NULL, which reads as no computed key.

ALTER TABLE core_plans ADD COLUMN lock_keys TEXT;   -- JSON array ["<key>", ...]
ALTER TABLE core_changes ADD COLUMN lock_keys TEXT; -- JSON array ["<key>", ...]
