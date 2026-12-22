-- When the repository was last pruned, taken from its plans. A run prunes
-- and checks at most once every 7 days what it backs up into, whichever plan
-- it runs, so both marks are the repository's. The plans' own last_prune and
-- last_check are not read any more; they stay for the binary before this
-- one, which a rollback runs on this schema.
ALTER TABLE backups_repos ADD COLUMN last_prune TEXT NOT NULL DEFAULT '';
UPDATE backups_repos SET last_prune = COALESCE((SELECT MAX(p.last_prune) FROM backups_plans p
    WHERE p.repo = backups_repos.destination_id), '');
