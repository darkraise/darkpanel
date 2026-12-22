-- Which hosts have a repository at a destination, and which of their
-- passwords the controller has to keep. password_ct is NULL when only the
-- host has the password, as after the controller was restored from a backup
-- older than the repository: such a row stands only while the host lists the
-- repository, and no credentials are sent for it. location is where the
-- repository lies, and so the place a held password belongs to: it ends in the
-- name the host had when the repository was made. It is '' while that is not
-- known. attachment names a repository as its host does, by the change there
-- that attached it, '' while the controller knows of none. state is
--   attached:  the host has the repository, as far as the controller knows;
--   missing:   the host lacks it but never said that it gave it up, so it may
--              need the password: it has yet to attach the repository, was
--              rebuilt, or was put back to an older image of its disk;
--   forgotten: the host said that it gave that attachment up. Deleting the
--              destination takes such a password along.
-- host_version is the destination credentials version the host last said it
-- holds, 0 while that is not known. It is above the destination's after the
-- controller was restored from a backup. revision rises with every change of
-- the password, the attachment or the state, so a repository list asked for
-- before one is not applied after it. host_name is the host's name, for when
-- its record is gone.
CREATE TABLE backups_repo_passwords_new (
    host_id        TEXT NOT NULL,
    destination_id TEXT NOT NULL REFERENCES backups_destinations (id),
    password_ct    BLOB,
    pushed_version INTEGER NOT NULL DEFAULT 0,
    host_version   INTEGER NOT NULL DEFAULT 0,
    host_name      TEXT NOT NULL DEFAULT '',
    location       TEXT NOT NULL DEFAULT '',
    attachment     TEXT NOT NULL DEFAULT '',
    state          TEXT NOT NULL DEFAULT 'attached' CHECK (state IN ('attached', 'missing', 'forgotten')),
    revision       INTEGER NOT NULL DEFAULT 1,
    CHECK (password_ct IS NOT NULL OR state = 'attached'),
    PRIMARY KEY (host_id, destination_id)
) STRICT;
INSERT INTO backups_repo_passwords_new (host_id, destination_id, password_ct, pushed_version, host_name)
    SELECT p.host_id, p.destination_id, p.password_ct, p.pushed_version, coalesce(h.name, '')
    FROM backups_repo_passwords p LEFT JOIN core_hosts h ON h.id = p.host_id;
DROP TABLE backups_repo_passwords;
ALTER TABLE backups_repo_passwords_new RENAME TO backups_repo_passwords;
CREATE INDEX backups_repo_passwords_destination ON backups_repo_passwords (destination_id);
-- restored_version is the credentials version a destination had when the
-- controller was restored from a backup, until an update brings a secret, and 0
-- otherwise. The numbers after it are given a second time, so a host that lists
-- one this controller did not send it holds a newer secret, even when the
-- destination has the same number by now.
ALTER TABLE backups_destinations ADD COLUMN restored_version INTEGER NOT NULL DEFAULT 0;
