-- undo_actor names who claimed the newest undo of a task change. The undo
-- runs in a task unit, which may start after the controller acknowledged
-- and deleted the undo's journal entry, so the unit reads its actor here.
ALTER TABLE core_changes ADD COLUMN undo_actor TEXT NOT NULL DEFAULT '';
