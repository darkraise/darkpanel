-- Which held repository passwords a host may still need. forgotten marks one
-- whose host no longer lists its repository; deleting the destination then
-- takes it along. agent_epoch is the journal epoch of the agent database that
-- was last known to have the repository, '' while none was: only that
-- database can have forgotten it, so the password of a host that has yet to
-- attach its repository, or was enrolled again on a new machine, stays in
-- use. revision rises with every change of the two, so a repository list
-- asked for before one is not applied after it. host_name is the host's name,
-- for when its record is gone.
ALTER TABLE backups_repo_passwords ADD COLUMN host_name TEXT NOT NULL DEFAULT '';
ALTER TABLE backups_repo_passwords ADD COLUMN agent_epoch TEXT NOT NULL DEFAULT '';
ALTER TABLE backups_repo_passwords ADD COLUMN forgotten INTEGER NOT NULL DEFAULT 0 CHECK (forgotten IN (0, 1));
ALTER TABLE backups_repo_passwords ADD COLUMN revision INTEGER NOT NULL DEFAULT 1;
UPDATE backups_repo_passwords SET host_name = coalesce((SELECT name FROM core_hosts WHERE id = host_id), '');
