-- Which held repository passwords a host may still need. attachment names a
-- repository as its host does, by the change there that attached it, '' while
-- the controller knows of none. state is
--   attached:  the host has the repository, as far as the controller knows;
--   missing:   the host lacks it but never said that it gave it up, so it may
--              need the password: it has yet to attach the repository, was
--              rebuilt, or was put back to an older image of its disk;
--   forgotten: the host said that it gave that attachment up. Deleting the
--              destination takes such a password along.
-- revision rises with every change of the two, so a repository list asked for
-- before one is not applied after it. host_name is the host's name, for when
-- its record is gone.
ALTER TABLE backups_repo_passwords ADD COLUMN host_name TEXT NOT NULL DEFAULT '';
ALTER TABLE backups_repo_passwords ADD COLUMN attachment TEXT NOT NULL DEFAULT '';
ALTER TABLE backups_repo_passwords ADD COLUMN state TEXT NOT NULL DEFAULT 'attached'
    CHECK (state IN ('attached', 'missing', 'forgotten'));
ALTER TABLE backups_repo_passwords ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
UPDATE backups_repo_passwords SET host_name = coalesce((SELECT name FROM core_hosts WHERE id = host_id), '');
