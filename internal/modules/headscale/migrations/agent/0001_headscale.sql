-- The headscale module's agent tables, read and written only through
-- internal/modules/headscale. Times are fixed-width RFC 3339 UTC text, so they
-- compare as text.

-- The one Headscale server of this host. relays is a JSON array of the DERP
-- servers of the fleet that its devices use, and relays_from when the list of
-- Tailscale's public relays was read, null when they use none of those.
-- api_key_ct is the key to the server's API, sealed with associated data
-- "headscale_server.api_key_ct.1"; old_key_prefix names the key before it while
-- that is not deleted, and is '*' while every other key of the server has to be.
-- failure is why the last deployment, update or change of the relays failed,
-- until that was told. made_network and made_volume say that the change
-- change_id made these, not an earlier server, and found_ran that the container
-- of an earlier server ran when that change began to take it away.
CREATE TABLE headscale_server (
    id                 INTEGER PRIMARY KEY CHECK (id = 1),
    domain             TEXT NOT NULL,
    base_domain        TEXT NOT NULL,
    subnet             TEXT NOT NULL,
    address            TEXT NOT NULL,
    image              TEXT NOT NULL,
    container_id       TEXT NOT NULL,
    relays             TEXT NOT NULL,
    relays_from        TEXT,
    api_key_ct         BLOB,
    api_key_prefix     TEXT NOT NULL,
    api_key_expires_at TEXT NOT NULL,
    old_key_prefix     TEXT NOT NULL,
    phase              TEXT NOT NULL CHECK (phase IN ('creating', 'ready', 'updating')),
    failure            TEXT NOT NULL,
    made_network       INTEGER NOT NULL CHECK (made_network IN (0, 1)),
    made_volume        INTEGER NOT NULL CHECK (made_volume IN (0, 1)),
    found_ran          INTEGER NOT NULL CHECK (found_ran IN (0, 1)),
    change_id          TEXT NOT NULL,
    created_at         TEXT NOT NULL,
    updated_at         TEXT NOT NULL
) STRICT;

-- One row per headscale.server.update change: its transaction on this host.
-- copy is the file with the server's data from before the update, and nodes and
-- users how many of them the server knew then, without the devices that go by
-- themselves.
CREATE TABLE headscale_updates (
    change_id  TEXT PRIMARY KEY,
    from_image TEXT NOT NULL,
    to_image   TEXT NOT NULL,
    copy       TEXT NOT NULL DEFAULT '',
    sha256     TEXT NOT NULL DEFAULT '',
    nodes      INTEGER NOT NULL DEFAULT 0,
    users      INTEGER NOT NULL DEFAULT 0,
    phase      TEXT NOT NULL CHECK (phase IN ('recorded', 'stopped', 'copied', 'starting', 'done', 'rolled_back', 'failed')),
    updated_at TEXT NOT NULL
) STRICT;

-- What a change of the relays or of the access policy replaced, for its undo:
-- the file with Tailscale's relays and when its list was read, as a JSON
-- object, or the text of the policy. The journal of the effects cannot hold
-- it: it erases what is sealed there when the change fails, and also some
-- minutes after a later change of the same thing, which can be undone itself.
CREATE TABLE headscale_replaced (
    change_id TEXT PRIMARY KEY,
    content   TEXT NOT NULL
) STRICT;
