-- Image update checks (M12 spec 5): the last check of each image reference
-- the host's containers and Compose projects use, written only by the
-- refreshing read docker.images.check. Times are fixed-width RFC 3339 UTC
-- text, '' when unset; projects_json is a JSON array of the projects whose
-- services used the reference at the check.
CREATE TABLE docker_image_checks (
    ref             TEXT PRIMARY KEY,
    status          TEXT NOT NULL CHECK (status IN ('current', 'update_available', 'pinned', 'local', 'unknown')),
    reason          TEXT NOT NULL DEFAULT '',
    local_digest    TEXT NOT NULL DEFAULT '',
    registry_digest TEXT NOT NULL DEFAULT '',
    checked_at      TEXT NOT NULL,
    retry_after     TEXT NOT NULL DEFAULT '',
    projects_json   TEXT NOT NULL DEFAULT '[]'
) STRICT;

-- When the last check pass ended; no row before the first.
CREATE TABLE docker_image_check_pass (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    at TEXT NOT NULL
) STRICT;
