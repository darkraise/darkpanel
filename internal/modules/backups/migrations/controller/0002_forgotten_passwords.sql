-- Which hosts have a repository at a destination, which of their passwords the
-- controller has to keep, and which hosts are sent the destination's
-- credentials. What an admin's change recorded and what the host last said of
-- itself stand in columns of their own, since a host can say anything.
--
-- A change by an admin wrote these:
--   password_ct is NULL when only the host has the password, as after the
--     controller was restored from a backup older than the repository. Such a
--     row stands only while the host lists the repository.
--   location is the place the held password belongs to. It ends in the name
--     the host had when the repository was made.
--   set_up_by is the change by which an admin of the fleet set the repository
--     up or gave the controller its password, '' when none did or the host
--     gave the repository up since. The setup stands while that change is
--     completed and backups_given_up has nothing newer. Only a host whose
--     setup stands is sent credentials, which open the repositories of every
--     host at the destination, and only it holds up a change of the
--     destination.
--   from_backup says that set_up_by comes from the backup the controller was
--     restored from, which does not know whether the repository was given up
--     after it was taken. Nothing is sent to the host then until an admin
--     changes the destination or sets the repository up again.
--   offered_version is the newest credentials version the controller sent the
--     host, pushed_version the newest it knows to have arrived.
-- The host said these, '' and 0 while it did not:
--   attachment is the host's change that attached the repository. The setup
--     records it too, from the host's answer.
--   host_location is where the repository lies, and host_version the
--     credentials version it holds. That is above the destination's after the
--     controller was restored from a backup.
--   state is
--     attached:  the host has the repository, as far as the controller knows;
--     missing:   the host lacks it but never said that it gave it up, so it
--                may need the password: it has yet to attach the repository,
--                was rebuilt, or was put back to an older image of its disk;
--     forgotten: the host said that it gave that attachment up. Deleting the
--                destination takes such a password along.
--
-- revision rises with every change of the password, the attachment or the
-- state, so a repository list asked for before one is not applied after it.
-- host_name is the host's name, for when its record is gone.
CREATE TABLE backups_repo_passwords_new (
    host_id        TEXT NOT NULL,
    destination_id TEXT NOT NULL REFERENCES backups_destinations (id),
    host_name      TEXT NOT NULL DEFAULT '',
    password_ct    BLOB,
    location       TEXT NOT NULL DEFAULT '',
    set_up_by      TEXT NOT NULL DEFAULT '',
    from_backup    INTEGER NOT NULL DEFAULT 0 CHECK (from_backup IN (0, 1)),
    offered_version INTEGER NOT NULL DEFAULT 0,
    pushed_version INTEGER NOT NULL DEFAULT 0,
    attachment     TEXT NOT NULL DEFAULT '',
    host_location  TEXT NOT NULL DEFAULT '',
    host_version   INTEGER NOT NULL DEFAULT 0,
    state          TEXT NOT NULL DEFAULT 'attached' CHECK (state IN ('attached', 'missing', 'forgotten')),
    revision       INTEGER NOT NULL DEFAULT 1,
    CHECK (password_ct IS NOT NULL OR state = 'attached' AND location = '' AND set_up_by = ''),
    CHECK (set_up_by = '' OR state != 'forgotten'),
    PRIMARY KEY (host_id, destination_id)
) STRICT;
-- core_plan_index does not say which repository a host was asked to forget, so
-- a host that was asked to forget one counts as set up nowhere.
INSERT INTO backups_repo_passwords_new (host_id, destination_id, password_ct, offered_version, pushed_version, host_name, set_up_by)
    SELECT p.host_id, p.destination_id, p.password_ct, p.pushed_version, p.pushed_version, coalesce(h.name, ''),
        coalesce((SELECT max(c.id) FROM core_changes c
            WHERE c.action IN ('backups.repo.init', 'backups.repo.adopt') AND c.state = 'completed'
                AND c.input_json ->> '$.hostId' = p.host_id AND c.input_json ->> '$.destination' = p.destination_id
                AND NOT EXISTS (SELECT 1 FROM core_plan_index i
                    WHERE i.host_id = p.host_id AND i.action = 'backups.repo.forget' AND i.applied = 1)), '')
    FROM backups_repo_passwords p LEFT JOIN core_hosts h ON h.id = p.host_id;
DROP TABLE backups_repo_passwords;
ALTER TABLE backups_repo_passwords_new RENAME TO backups_repo_passwords;
CREATE INDEX backups_repo_passwords_destination ON backups_repo_passwords (destination_id);
-- What ends a setup whatever the host says of it: a plan by which the host was
-- asked, through the controller, to forget its repository, or a change of the
-- destination that withheld the credentials from the host. origin is the plan or
-- the change. at is the newest change the controller had then, '' as long as the
-- plan was not sent, or again once the host refused it. A setup that is no newer
-- is over, also one that had not completed yet. version is the destination's
-- credentials version when a plan was sent, the first time if it was sent again
-- since. Once that has risen, a refusal comes too late.
CREATE TABLE backups_given_up (
    origin         TEXT NOT NULL,
    host_id        TEXT NOT NULL,
    destination_id TEXT NOT NULL,
    at             TEXT NOT NULL DEFAULT '',
    version        INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (origin, host_id)
) STRICT;
CREATE INDEX backups_given_up_repo ON backups_given_up (destination_id, host_id);
-- Other passwords a host's repository may open with. One with used 0 was made
-- for a setup and is kept from before the host is told it, since the host may
-- have made the repository although the setup failed. Nobody was shown it. One
-- with used 1 was held until an admin gave the controller another.
-- offered_version is that of backups_repo_passwords, for a setup of a repository
-- that has no row there yet; the row takes it over.
CREATE TABLE backups_spare_passwords (
    host_id        TEXT NOT NULL,
    destination_id TEXT NOT NULL REFERENCES backups_destinations (id),
    host_name      TEXT NOT NULL DEFAULT '',
    password_ct    BLOB NOT NULL,
    used           INTEGER NOT NULL CHECK (used IN (0, 1)),
    offered_version INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX backups_spare_passwords_repo ON backups_spare_passwords (destination_id, host_id);
-- restored_version is the credentials version a destination had when the
-- controller was restored from a backup, until an update brings a secret, and 0
-- otherwise. The numbers after it are given a second time, so a host that lists
-- one this controller did not send it holds a newer secret, even when the
-- destination has the same number by now.
ALTER TABLE backups_destinations ADD COLUMN restored_version INTEGER NOT NULL DEFAULT 0;
