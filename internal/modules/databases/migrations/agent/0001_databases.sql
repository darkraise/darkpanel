-- The databases module's agent tables (M12 spec section 3), read and written
-- only through internal/modules/databases. Times are fixed-width RFC 3339
-- UTC text, so they compare as text.

-- A managed database instance: one Compose project darkpanel-db-<name> with
-- its files under /var/lib/darkpanel-data/databases/<name>. loopback_port
-- and memory_mib are 0 when unset. super_password_ct is the engine's
-- superuser password, sealed with associated data
-- "databases_instances.super_password_ct.<name>"; no other database password
-- is stored. The auto-update window is two HH:MM times, both empty when off.
CREATE TABLE databases_instances (
    name              TEXT PRIMARY KEY,
    engine            TEXT NOT NULL,
    major             TEXT NOT NULL,
    loopback_port     INTEGER NOT NULL DEFAULT 0,
    memory_mib        INTEGER NOT NULL DEFAULT 0,
    super_password_ct BLOB NOT NULL,
    auto_update_start TEXT NOT NULL DEFAULT '',
    auto_update_end   TEXT NOT NULL DEFAULT '',
    created_at        TEXT NOT NULL
) STRICT;

-- When each instance was last dumped whole by a backup run that succeeded.
CREATE TABLE databases_dumps (
    instance TEXT PRIMARY KEY,
    at       TEXT NOT NULL
) STRICT;
