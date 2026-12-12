-- The registry digest of each host's image reference that the
-- docker.imagecheck service last sent image.update_available for, so a
-- digest is announced once, across controller restarts too.
CREATE TABLE docker_image_notices (
    host_id TEXT NOT NULL,
    ref     TEXT NOT NULL,
    digest  TEXT NOT NULL,
    sent_at TEXT NOT NULL,
    PRIMARY KEY (host_id, ref)
) STRICT;
