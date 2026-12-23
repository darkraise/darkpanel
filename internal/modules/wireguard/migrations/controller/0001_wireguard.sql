-- The wireguard module's controller tables, read and written only through internal/modules/wireguard/controller: what
-- the networks shall be, and what their hosts said last. Times are Unix seconds, 0 for none. No column holds a secret.

-- last_host and last_device are the addresses given last in each half of the range: the next ones come after them.
CREATE TABLE wireguard_networks (
    id           TEXT PRIMARY KEY, -- a ULID
    name         TEXT NOT NULL UNIQUE,
    range        TEXT NOT NULL UNIQUE,
    port         INTEGER NOT NULL,
    mtu          INTEGER NOT NULL,
    hosts_open   INTEGER NOT NULL CHECK (hosts_open IN (0, 1)),
    devices_open INTEGER NOT NULL CHECK (devices_open IN (0, 1)),
    last_host    TEXT NOT NULL DEFAULT '',
    last_device  TEXT NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
) STRICT;

-- What a host did not take is {"code", "detail", "count", "retryAt"}, '' for nothing: why, how often in a row, and when it
-- is told again. push_error is about its interface and rules_error about its firewall rules. key_error counts the keys that
-- it had to make although the others knew a good one, and cut_error the peers that it had again after it had let go of them.
-- Without a code it took the change, and somebody undid it.
-- observed is what the host said about this network when it last answered, at observed_at.
CREATE TABLE wireguard_members (
    network_id     TEXT NOT NULL REFERENCES wireguard_networks (id) ON DELETE CASCADE,
    host_id        TEXT NOT NULL REFERENCES core_hosts (id) ON DELETE CASCADE,
    address        TEXT NOT NULL,
    port           INTEGER NOT NULL,
    endpoint       TEXT NOT NULL, -- '' for a host that only connects to the others
    endpoint_since INTEGER NOT NULL,
    public_key     TEXT, -- NULL until the host has answered one
    key_since      INTEGER NOT NULL DEFAULT 0,
    renew_from     TEXT, -- the key that the host has to replace
    retired        TEXT NOT NULL DEFAULT '[]', -- the last 16 keys it had before
    confirmed      TEXT NOT NULL DEFAULT '', -- the revision that the host confirmed last
    tried          TEXT NOT NULL DEFAULT '', -- the one that it was sent last
    rules_placed   TEXT NOT NULL DEFAULT '[]', -- the kinds of firewall rules that have been in place
    push_error     TEXT NOT NULL DEFAULT '',
    rules_error    TEXT NOT NULL DEFAULT '',
    key_error      TEXT NOT NULL DEFAULT '',
    cut_error      TEXT NOT NULL DEFAULT '',
    pushed_at      INTEGER NOT NULL DEFAULT 0,
    observed       TEXT NOT NULL DEFAULT '' CHECK (length(observed) <= 65536),
    observed_at    INTEGER NOT NULL DEFAULT 0,
    created_at     INTEGER NOT NULL,
    PRIMARY KEY (network_id, host_id),
    UNIQUE (network_id, address),
    UNIQUE (network_id, public_key)
) STRICT;
CREATE INDEX wireguard_members_host ON wireguard_members (host_id);

-- removed_at is set while a host may still let the device in.
CREATE TABLE wireguard_devices (
    network_id TEXT NOT NULL REFERENCES wireguard_networks (id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    address    TEXT NOT NULL,
    public_key TEXT NOT NULL,
    removed_at INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (network_id, name),
    UNIQUE (network_id, address),
    UNIQUE (network_id, public_key)
) STRICT;

-- seen_at is when the last session of the device with the host began, which a restart of the host forgets.
CREATE TABLE wireguard_device_hosts (
    network_id TEXT NOT NULL,
    name       TEXT NOT NULL,
    host_id    TEXT NOT NULL,
    seen_at    INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (network_id, name, host_id),
    FOREIGN KEY (network_id, name) REFERENCES wireguard_devices (network_id, name) ON DELETE CASCADE,
    FOREIGN KEY (network_id, host_id) REFERENCES wireguard_members (network_id, host_id) ON DELETE CASCADE
) STRICT;
CREATE INDEX wireguard_device_hosts_member ON wireguard_device_hosts (network_id, host_id);

-- A device goes with its last host, also when that host is deleted from the fleet.
CREATE TRIGGER wireguard_device_without_host AFTER DELETE ON wireguard_device_hosts
WHEN NOT EXISTS (SELECT 1 FROM wireguard_device_hosts h WHERE h.network_id = OLD.network_id AND h.name = OLD.name)
BEGIN
    DELETE FROM wireguard_devices WHERE network_id = OLD.network_id AND name = OLD.name;
END;

-- What a host still has to take down of a network that it is not in any more.
CREATE TABLE wireguard_removals (
    host_id    TEXT NOT NULL REFERENCES core_hosts (id) ON DELETE CASCADE,
    network_id TEXT NOT NULL,
    name       TEXT NOT NULL,
    keys       TEXT NOT NULL DEFAULT '[]', -- that it had there, for when it is added again before it has dropped it
    error      TEXT NOT NULL DEFAULT '', -- as push_error
    created_at INTEGER NOT NULL,
    PRIMARY KEY (host_id, network_id)
) STRICT;
