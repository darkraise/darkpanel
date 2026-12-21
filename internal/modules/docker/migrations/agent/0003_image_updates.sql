-- The IDs of the images the host had for the reference when its registry
-- answered, a JSON array; '[]' for a row of an earlier check. An image that
-- is not among them came to the host after that answer.
ALTER TABLE docker_image_checks ADD COLUMN images_json TEXT NOT NULL DEFAULT '[]';

-- An automatic update records its attempt as 'started' before it changes
-- anything, so one that is cut off leaves its digests attempted. The table
-- is rebuilt, since SQLite alters no CHECK.
CREATE TABLE docker_auto_attempts_new (
    project   TEXT PRIMARY KEY,
    digest    TEXT NOT NULL,
    change_id TEXT NOT NULL DEFAULT '',
    result    TEXT NOT NULL CHECK (result IN ('started', 'succeeded', 'failed', 'refused')),
    code      TEXT NOT NULL DEFAULT '',
    at        TEXT NOT NULL
) STRICT;

INSERT INTO docker_auto_attempts_new (project, digest, change_id, result, code, at)
    SELECT project, digest, change_id, result, code, at FROM docker_auto_attempts;

DROP TABLE docker_auto_attempts;

ALTER TABLE docker_auto_attempts_new RENAME TO docker_auto_attempts;
