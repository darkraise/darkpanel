-- Which hosts have a repository at a destination, which of their passwords the
-- controller has to keep, and which hosts are sent the destination's
-- credentials. password_ct is NULL when only the host has the password, as
-- after the controller was restored from a backup older than the repository:
-- such a row stands only while the host lists the repository. location is where
-- the repository lies, and so the place a held password belongs to: it ends in
-- the name the host had when the repository was made. It is '' while that is not
-- known. attachment names a repository as its host does, by the change there
-- that attached it, '' while the controller knows of none. state is
--   attached:  the host has the repository, as far as the controller knows;
--   missing:   the host lacks it but never said that it gave it up, so it may
--              need the password: it has yet to attach the repository, was
--              rebuilt, or was put back to an older image of its disk;
--   forgotten: the host said that it gave that attachment up. Deleting the
--              destination takes such a password along.
-- set_up_by is the change by which an admin of the fleet set the repository up
-- or gave the controller its password, '' when there was none or the host gave
-- the repository up since. Only those changes write it. The setup stands while
-- that change is completed and backups_given_up has nothing newer, and only a
-- host whose setup stands is sent credentials: they open the repositories of
-- every host at the destination, and a host can say anything.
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
    set_up_by      TEXT NOT NULL DEFAULT '',
    revision       INTEGER NOT NULL DEFAULT 1,
    CHECK (password_ct IS NOT NULL OR state = 'attached'),
    CHECK (set_up_by = '' OR password_ct IS NOT NULL AND state != 'forgotten'),
    PRIMARY KEY (host_id, destination_id)
) STRICT;
-- core_plan_index does not say which repository a host was asked to forget, so
-- a host that was asked to forget one counts as set up nowhere.
INSERT INTO backups_repo_passwords_new (host_id, destination_id, password_ct, pushed_version, host_name, set_up_by)
    SELECT p.host_id, p.destination_id, p.password_ct, p.pushed_version, coalesce(h.name, ''),
        coalesce((SELECT max(c.id) FROM core_changes c
            WHERE c.action IN ('backups.repo.init', 'backups.repo.adopt') AND c.state = 'completed'
                AND c.input_json ->> '$.hostId' = p.host_id AND c.input_json ->> '$.destination' = p.destination_id
                AND NOT EXISTS (SELECT 1 FROM core_plan_index i
                    WHERE i.host_id = p.host_id AND i.action = 'backups.repo.forget' AND i.applied = 1)), '')
    FROM backups_repo_passwords p LEFT JOIN core_hosts h ON h.id = p.host_id;
DROP TABLE backups_repo_passwords;
ALTER TABLE backups_repo_passwords_new RENAME TO backups_repo_passwords;
CREATE INDEX backups_repo_passwords_destination ON backups_repo_passwords (destination_id);
-- The plans by which a host was asked, through the controller, to forget its
-- repository, which ends its setup whatever the host says of it. origin is the
-- plan. at is the newest change the controller had when it was sent, '' as long
-- as it was not, or again once the host refused it. A setup that is no newer is
-- over, also one that had not completed yet. version is the destination's
-- credentials version when the plan was sent. Once that has risen, a refusal
-- comes too late.
CREATE TABLE backups_given_up (
    origin         TEXT NOT NULL,
    host_id        TEXT NOT NULL,
    destination_id TEXT NOT NULL,
    at             TEXT NOT NULL DEFAULT '',
    version        INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (origin, host_id)
) STRICT;
CREATE INDEX backups_given_up_repo ON backups_given_up (destination_id, host_id);
-- restored_version is the credentials version a destination had when the
-- controller was restored from a backup, until an update brings a secret, and 0
-- otherwise. The numbers after it are given a second time, so a host that lists
-- one this controller did not send it holds a newer secret, even when the
-- destination has the same number by now.
ALTER TABLE backups_destinations ADD COLUMN restored_version INTEGER NOT NULL DEFAULT 0;
