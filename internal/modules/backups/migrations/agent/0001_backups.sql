-- The backups module's agent tables (M12 spec section 2), read and written
-- only through internal/modules/backups. Times are fixed-width RFC 3339 UTC
-- text, so they compare as text.

-- A repository of this host at a fleet destination. location is recorded at
-- creation, so a later host rename does not move it. target_json is the
-- destination's kind and settings that are not secret. password_ct and
-- secret_ct are the repository password and the destination's secret,
-- sealed with associated data "backups_repos.password_ct.<destination id>"
-- and "backups_repos.secret_ct.<destination id>". size_read is when the
-- size was last asked for.
CREATE TABLE backups_repos (
    destination_id      TEXT PRIMARY KEY,
    destination_name    TEXT NOT NULL,
    location            TEXT NOT NULL,
    target_json         TEXT NOT NULL,
    credentials_version INTEGER NOT NULL,
    password_ct         BLOB NOT NULL,
    secret_ct           BLOB NOT NULL,
    size_bytes          INTEGER NOT NULL DEFAULT 0,
    size_read           TEXT NOT NULL DEFAULT '',
    snapshot_count      INTEGER NOT NULL DEFAULT 0,
    last_check          TEXT NOT NULL DEFAULT '',
    created_at          TEXT NOT NULL
) STRICT;

-- A backup plan and its units.
CREATE TABLE backups_plans (
    slug           TEXT PRIMARY KEY,
    repo           TEXT NOT NULL REFERENCES backups_repos (destination_id),
    sources_json   TEXT NOT NULL,
    excludes_json  TEXT NOT NULL DEFAULT '[]',
    schedule       TEXT NOT NULL,
    random_delay   TEXT NOT NULL DEFAULT '',
    retention_json TEXT NOT NULL,
    timeout_s      INTEGER NOT NULL,
    enabled        INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    created_at     TEXT NOT NULL,
    last_prune     TEXT NOT NULL DEFAULT '',
    last_check     TEXT NOT NULL DEFAULT '',
    was_active     INTEGER NOT NULL DEFAULT 0 CHECK (was_active IN (0, 1))
) STRICT;

-- A run of a plan. snapshots_json is the run record's snapshots; cause is
-- at most 300 bytes and redacted.
CREATE TABLE backups_runs (
    id             TEXT PRIMARY KEY,
    plan           TEXT NOT NULL,
    started_at     TEXT NOT NULL,
    ended_at       TEXT NOT NULL DEFAULT '',
    state          TEXT NOT NULL CHECK (state IN ('succeeded', 'partial', 'failed', 'skipped')),
    snapshots_json TEXT NOT NULL DEFAULT '[]',
    error_code     TEXT NOT NULL DEFAULT '',
    cause          TEXT NOT NULL DEFAULT '',
    next_due       TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX backups_runs_plan ON backups_runs (plan, started_at);

-- The database snapshots whose dump a run finished, with the destination
-- id of their repository. A row outlives its run record, which is trimmed,
-- and the repository's own row, so one forgotten and attached again still
-- has its dumps confirmed; it goes once the repository no longer holds the
-- snapshot.
CREATE TABLE backups_dumps (
    snapshot TEXT PRIMARY KEY,
    repo     TEXT NOT NULL
) STRICT;
CREATE INDEX backups_dumps_repo ON backups_dumps (repo);

-- A restore and its outcome.
CREATE TABLE backups_restores (
    id                  TEXT PRIMARY KEY,
    change_id           TEXT NOT NULL,
    kind                TEXT NOT NULL,
    snapshot            TEXT NOT NULL,
    target              TEXT NOT NULL,
    path                TEXT NOT NULL DEFAULT '',
    size_bytes          INTEGER NOT NULL DEFAULT 0,
    pre_restore_snapshot TEXT NOT NULL DEFAULT '',
    outcome             TEXT NOT NULL DEFAULT '',
    created_at          TEXT NOT NULL
) STRICT;
