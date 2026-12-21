-- The refused automatic deploy that the stacks.poll service last sent
-- stack.deploy_failed for, by the commit and the time the host recorded with
-- it, so a refusal is announced once, across controller restarts too.
CREATE TABLE stacks_refusals_sent (
    host_id     TEXT NOT NULL,
    stack       TEXT NOT NULL,
    commit_hash TEXT NOT NULL,
    refused_at  TEXT NOT NULL,
    PRIMARY KEY (host_id, stack)
) STRICT;
