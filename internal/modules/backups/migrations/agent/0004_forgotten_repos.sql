-- Which repositories this host gave up. attachment is the id of the change
-- that attached a repository. backups.repo.forget, or the undo of a setup,
-- moves it to backups_repos_forgotten. That a repository is missing from
-- backups_repos says nothing: a rebuilt host lacks it too, and so does one
-- put back to an older image. A repository attached again has another
-- attachment, so an old row here says nothing about that one.
ALTER TABLE backups_repos ADD COLUMN attachment TEXT NOT NULL DEFAULT '';
UPDATE backups_repos SET attachment = lower(hex(randomblob(16)));
CREATE TABLE backups_repos_forgotten (
    attachment TEXT PRIMARY KEY
) STRICT;
