-- The backups module's controller tables (M12 spec section 2), read and
-- written only through internal/modules/backups. Times are fixed-width
-- RFC 3339 UTC text, so they compare as text.

-- A fleet destination: fields_json holds its kind's settings that are not
-- secret, and secret_ct its secrets as one JSON object, sealed with
-- associated data "backups_destinations.secret_ct.<id>". secrets_tag is a
-- random value replaced whenever the secrets are, so an undo can tell
-- whether they changed since without holding them. Every update raises
-- credentials_version. public_key is an sftp destination's ed25519 key.
CREATE TABLE backups_destinations (
    id                  TEXT PRIMARY KEY,
    name                TEXT NOT NULL,
    kind                TEXT NOT NULL CHECK (kind IN ('s3', 'b2', 'sftp')),
    fields_json         TEXT NOT NULL,
    secret_ct           BLOB NOT NULL,
    secrets_tag         TEXT NOT NULL,
    credentials_version INTEGER NOT NULL CHECK (credentials_version >= 1),
    public_key          TEXT NOT NULL DEFAULT '',
    created_at          TEXT NOT NULL
) STRICT;
CREATE UNIQUE INDEX backups_destinations_name ON backups_destinations (name COLLATE NOCASE);

-- A host repository's password, held by the controller so a re-attach
-- needs no paste: sealed with associated data
-- "backups_repo_passwords.password_ct.<host id>.<destination id>".
-- pushed_version is the destination credentials version the host holds.
-- A row is kept when the host forgets the repository.
CREATE TABLE backups_repo_passwords (
    host_id        TEXT NOT NULL,
    destination_id TEXT NOT NULL REFERENCES backups_destinations (id),
    password_ct    BLOB NOT NULL,
    pushed_version INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (host_id, destination_id)
) STRICT;
CREATE INDEX backups_repo_passwords_destination ON backups_repo_passwords (destination_id);

-- What the controller service last read from each host: the last run
-- record id, whether the module was on, and the plans' overdue facts
-- (backups.run.list's plans), so a host that is offline after a
-- controller restart is still checked for overdue plans.
CREATE TABLE backups_run_cursor (
    host_id    TEXT PRIMARY KEY,
    cursor     TEXT NOT NULL,
    module     TEXT NOT NULL DEFAULT 'on' CHECK (module IN ('on', 'off')),
    plans_json TEXT NOT NULL DEFAULT '[]'
) STRICT;

-- The last backup.overdue event sent for each plan of each host: its dedupe
-- key and when it was sent. A plan's gap is notified once, and a host gets
-- at most one event per plan within the shortest grace, whatever it reports.
CREATE TABLE backups_overdue_sent (
    host_id    TEXT NOT NULL,
    plan       TEXT NOT NULL,
    dedupe_key TEXT NOT NULL,
    sent_at    TEXT NOT NULL,
    PRIMARY KEY (host_id, plan)
) STRICT;
