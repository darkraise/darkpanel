-- The publication of a Headscale server is a third owner of reserved objects. SQLite cannot change a CHECK, so the
-- table is made anew with its rows.
CREATE TABLE npm_reserved_new (
    kind      TEXT NOT NULL CHECK (kind IN ('proxy_host', 'access_list', 'certificate')),
    object_id INTEGER NOT NULL,
    owner     TEXT NOT NULL CHECK (owner IN ('npm.admin.expose', 'panel.exposure.add', 'headscale.server.publish')),
    exposure  TEXT NOT NULL,
    change_id TEXT NOT NULL,
    PRIMARY KEY (kind, object_id)
) STRICT;

INSERT INTO npm_reserved_new (kind, object_id, owner, exposure, change_id)
    SELECT kind, object_id, owner, exposure, change_id FROM npm_reserved;

DROP TABLE npm_reserved;

ALTER TABLE npm_reserved_new RENAME TO npm_reserved;
