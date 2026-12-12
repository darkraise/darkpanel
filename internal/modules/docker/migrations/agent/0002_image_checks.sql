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

-- Automatic updates (M12 spec 5, "Auto-update"), read and written only
-- through internal/modules/docker/autoupdate: each Compose project's daily
-- window, HH:MM on the host clock, and its last automatic attempt. A
-- database instance's window lives in its own record instead.
CREATE TABLE docker_autoupdate (
    project TEXT PRIMARY KEY,
    start   TEXT NOT NULL,
    end     TEXT NOT NULL
) STRICT;

CREATE TABLE docker_auto_attempts (
    project   TEXT PRIMARY KEY,
    digest    TEXT NOT NULL,
    change_id TEXT NOT NULL DEFAULT '',
    result    TEXT NOT NULL CHECK (result IN ('succeeded', 'failed', 'refused')),
    code      TEXT NOT NULL DEFAULT '',
    at        TEXT NOT NULL
) STRICT;
