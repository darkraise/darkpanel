-- The registries that refuse a host's sign-in and for which the
-- docker.imagecheck service has sent registry.sign_in_refused. A row goes when
-- the host no longer reports the registry, so each refusal is announced once,
-- across controller restarts too.
CREATE TABLE docker_registry_notices (
    host_id  TEXT NOT NULL,
    registry TEXT NOT NULL,
    sent_at  TEXT NOT NULL,
    PRIMARY KEY (host_id, registry)
) STRICT;
