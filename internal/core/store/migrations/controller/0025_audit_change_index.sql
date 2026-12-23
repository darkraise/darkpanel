-- A change that is on no record is looked for in the audit log, which nothing
-- deletes. Without an index each such look read all of it.

CREATE INDEX core_audit_change_id ON core_audit (change_id) WHERE change_id IS NOT NULL;
