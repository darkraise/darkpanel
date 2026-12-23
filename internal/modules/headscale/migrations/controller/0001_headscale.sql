-- What the controller last read of each host with a Headscale server or with the data of one. The service
-- headscale.servers reads all of it again within a minute, so losing the table loses nothing. It holds no key.
CREATE TABLE headscale_servers (
    host_id           TEXT PRIMARY KEY REFERENCES core_hosts (id) ON DELETE CASCADE,
    domain            TEXT NOT NULL DEFAULT '', -- '' when the host has only the data of a server
    base_domain       TEXT NOT NULL DEFAULT '',
    address           TEXT NOT NULL DEFAULT '',
    proxy             TEXT NOT NULL DEFAULT '',
    phase             TEXT NOT NULL DEFAULT '',
    container         TEXT NOT NULL DEFAULT '',
    busy              TEXT NOT NULL DEFAULT '',
    healthy           INTEGER NOT NULL DEFAULT 0 CHECK (healthy IN (0, 1)),
    server_key        TEXT NOT NULL DEFAULT '',
    version           TEXT NOT NULL DEFAULT '',
    update_available  TEXT NOT NULL DEFAULT '',
    key_state         TEXT NOT NULL DEFAULT '',
    key_expires_at    TEXT NOT NULL DEFAULT '',
    renew_tried_at    TEXT NOT NULL DEFAULT '',
    renew_error       TEXT NOT NULL DEFAULT '', -- why the host has no other API key after that
    nodes             INTEGER,
    nodes_online      INTEGER,
    cache_line        INTEGER CHECK (cache_line IN (0, 1)),
    relays            TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(relays)),
    relay_drift       TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(relay_drift)),
    kept_domain       TEXT NOT NULL DEFAULT '',
    recorded          INTEGER NOT NULL DEFAULT 0 CHECK (recorded IN (0, 1)),
    public_state      TEXT NOT NULL DEFAULT 'unknown',
    public_detail     TEXT NOT NULL DEFAULT '',
    public_checked_at TEXT NOT NULL DEFAULT '',
    checked_at        TEXT NOT NULL,           -- when the reading began that the row holds
    error             TEXT NOT NULL DEFAULT '' -- why the host could not be read since
) STRICT;
