-- The monitors module's controller tables, read and written only through internal/modules/monitors/controller. Times
-- are Unix seconds; hour and day count from 1970 in UTC. A reason is stored as its number in
-- internal/modules/monitors/check, 0 for none, beside what its words name: the status of the answer and the first fault
-- of the certificate.

-- n is the key of the other tables. It is never used again, so what a deleted monitor left behind belongs to nobody.
-- host_id is the host a monitor belongs to and place_id the one that checks it; both are NULL for none, which is also
-- what the deletion of the host leaves. rev rises with each edit of what is checked and at the end of a pause, so that a
-- result from before can be told and dropped.
CREATE TABLE monitors_monitors (
    n                INTEGER PRIMARY KEY AUTOINCREMENT,
    id               TEXT NOT NULL UNIQUE,
    name             TEXT NOT NULL UNIQUE COLLATE NOCASE,
    kind             TEXT NOT NULL CHECK (kind IN ('http', 'tcp', 'tls', 'ping')),
    target           TEXT NOT NULL,
    server_name      TEXT NOT NULL,
    expect_status    TEXT NOT NULL,
    expect_text      TEXT NOT NULL,
    no_redirects     INTEGER NOT NULL CHECK (no_redirects IN (0, 1)),
    accept_untrusted INTEGER NOT NULL CHECK (accept_untrusted IN (0, 1)),
    interval_s       INTEGER NOT NULL,
    timeout_s        INTEGER NOT NULL,
    down_after       INTEGER NOT NULL,
    up_after         INTEGER NOT NULL,
    cert_days        INTEGER NOT NULL, -- 0: by the lifetime of the certificate
    severity         TEXT NOT NULL CHECK (severity IN ('warning', 'critical')),
    host_id          TEXT REFERENCES core_hosts (id) ON DELETE SET NULL,
    place_id         TEXT REFERENCES core_hosts (id) ON DELETE SET NULL,
    rev              INTEGER NOT NULL DEFAULT 1,
    paused_at        INTEGER, -- NULL: not paused
    paused_until     INTEGER, -- NULL: until somebody resumes it
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL
) STRICT;
CREATE INDEX monitors_monitors_host ON monitors_monitors (host_id);
CREATE INDEX monitors_monitors_place ON monitors_monitors (place_id);

-- Where each monitor stands. The columns with a default are empty until a check fills them, and again once the monitor
-- starts over.
CREATE TABLE monitors_state (
    monitor          INTEGER PRIMARY KEY REFERENCES monitors_monitors (n) ON DELETE CASCADE,
    state            TEXT NOT NULL CHECK (state IN ('waiting', 'up', 'down', 'unmeasured', 'paused')),
    reason           INTEGER NOT NULL DEFAULT 0, -- why it is down or not measured
    detail_status    INTEGER NOT NULL DEFAULT 0,
    detail_fault     TEXT NOT NULL DEFAULT '',
    since            INTEGER NOT NULL,
    settled          TEXT NOT NULL DEFAULT '' CHECK (settled IN ('', 'up', 'down')), -- the last verdict, kept while nothing is measured
    alone            INTEGER NOT NULL DEFAULT 0 CHECK (alone IN (0, 1)), -- down, while no other monitor could tell whether its place is cut off
    checked_at       INTEGER NOT NULL DEFAULT 0, -- when the last check that brought a result began; 0: there is none
    counts_until     INTEGER NOT NULL DEFAULT 0, -- when that result is too old to count, or the wait for the first one too long
    code             INTEGER NOT NULL DEFAULT 0, -- the reason of that check, 0 when it passed
    ms               INTEGER NOT NULL DEFAULT 0,
    status           INTEGER NOT NULL DEFAULT 0,
    fault            TEXT NOT NULL DEFAULT '',
    answered         TEXT NOT NULL DEFAULT '', -- the network from which the target gave that result, '' when what lies between can be why it failed
    address          TEXT NOT NULL DEFAULT '', -- the IP address of the last passed check, else of the last one tried
    network          TEXT NOT NULL DEFAULT '', -- of that address
    ways             TEXT NOT NULL DEFAULT '', -- over which address family the last check with an address went: 4, 6, or 46 when neither got through
    final_host       TEXT NOT NULL DEFAULT '', -- where the last redirect led, when that is another host
    passed_at        INTEGER NOT NULL DEFAULT 0,
    miss             INTEGER NOT NULL DEFAULT 0, -- why the last check brought no result, 0 when it brought one
    failures         INTEGER NOT NULL DEFAULT 0, -- failed checks in a row
    successes        INTEGER NOT NULL DEFAULT 0, -- passed checks in a row
    first_at         INTEGER NOT NULL DEFAULT 0, -- when the first of that row began
    cert_from        INTEGER NOT NULL DEFAULT 0, -- the certificate that counts: the one that ends first
    cert_until       INTEGER NOT NULL DEFAULT 0, -- 0: none was seen
    cert_issuer      TEXT NOT NULL DEFAULT '',
    cert_faults      TEXT NOT NULL DEFAULT '', -- joined by commas
    cert_level       TEXT NOT NULL DEFAULT '' CHECK (cert_level IN ('', 'fine', 'warning', 'critical', 'ended')),
    cert_newer       INTEGER NOT NULL DEFAULT 0, -- the later end that the last check showed, 0: none
    cert_servers     TEXT NOT NULL DEFAULT ''  -- JSON: what each address of the name showed lately, as the type server says
) STRICT;

-- One row for each check of the last 24 hours. There is no foreign key: a cascade would read the whole table.
CREATE TABLE monitors_results (
    at      INTEGER NOT NULL,
    monitor INTEGER NOT NULL,
    code    INTEGER NOT NULL, -- the reason, 0 for a passed check
    ms      INTEGER NOT NULL,
    PRIMARY KEY (at, monitor)
) STRICT, WITHOUT ROWID;

-- The ms columns count passed checks only and are NULL in an hour without one.
CREATE TABLE monitors_hours (
    monitor INTEGER NOT NULL REFERENCES monitors_monitors (n) ON DELETE CASCADE,
    hour    INTEGER NOT NULL,
    checks  INTEGER NOT NULL,
    failed  INTEGER NOT NULL,
    ms_avg  INTEGER,
    ms_min  INTEGER,
    ms_max  INTEGER,
    PRIMARY KEY (monitor, hour)
) STRICT, WITHOUT ROWID;

CREATE TABLE monitors_days (
    monitor      INTEGER NOT NULL REFERENCES monitors_monitors (n) ON DELETE CASCADE,
    day          INTEGER NOT NULL,
    up_s         INTEGER NOT NULL,
    down_s       INTEGER NOT NULL,
    unmeasured_s INTEGER NOT NULL,
    paused_s     INTEGER NOT NULL,
    PRIMARY KEY (monitor, day)
) STRICT, WITHOUT ROWID;

-- The state each monitor was in from at on, until its next row. For the reason timeout, which has no answer, status holds
-- how many seconds the check waited: the setting may have changed since.
CREATE TABLE monitors_changes (
    monitor INTEGER NOT NULL REFERENCES monitors_monitors (n) ON DELETE CASCADE,
    at      INTEGER NOT NULL,
    state   TEXT NOT NULL CHECK (state IN ('waiting', 'up', 'down', 'unmeasured', 'paused')),
    reason  INTEGER NOT NULL DEFAULT 0,
    status  INTEGER NOT NULL DEFAULT 0,
    fault   TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (monitor, at)
) STRICT, WITHOUT ROWID;

-- An alert is about a monitor, whose id is ref, or about a place, whose host id is ref; ref is '' for the monitors that
-- no host checks. It goes with what it is about, so an alert about a monitor names no place: it outlives its host.
-- told is the state that its last message told, '' before the first one. severity and host_id are those of that message:
-- the end of an alert has to reach the channels that got its beginning.
CREATE TABLE monitors_alerts (
    kind     TEXT NOT NULL CHECK (kind IN ('down', 'certificate', 'cut_off', 'no_result')),
    ref      TEXT NOT NULL,
    monitor  INTEGER REFERENCES monitors_monitors (n) ON DELETE CASCADE,
    place_id TEXT REFERENCES core_hosts (id) ON DELETE CASCADE,
    host_id  TEXT REFERENCES core_hosts (id) ON DELETE SET NULL,
    state    TEXT NOT NULL CHECK (state IN ('firing', 'resolved')),
    told     TEXT NOT NULL CHECK (told IN ('', 'firing', 'resolved')),
    severity TEXT NOT NULL CHECK (severity IN ('warning', 'critical')),
    -- What the title says beside the kind. down: the fault of the certificate when that is why. certificate: warning,
    -- critical or ended, the last step that needs no message any more. cut_off: the name of the scope's reason, such as
    -- cut_public.
    level    TEXT NOT NULL,
    detail   TEXT NOT NULL,
    since    INTEGER NOT NULL, -- when what state says began
    fired_at INTEGER NOT NULL, -- when it began to fire, which since says no longer once it is resolved
    PRIMARY KEY (kind, ref),
    CHECK (monitor IS NULL OR place_id IS NULL)
) STRICT;

-- What keeps a host from checking. cuts maps the reason of each scope it is cut off from, such as cut_public, to
-- {"since", "found", "answered"}: when that began, when it was noticed, and whether one of the monitors behind it has
-- answered again.
CREATE TABLE monitors_places (
    host_id       TEXT PRIMARY KEY REFERENCES core_hosts (id) ON DELETE CASCADE,
    cuts          TEXT NOT NULL DEFAULT '{}',
    problem       INTEGER NOT NULL DEFAULT 0, -- the number of a reason
    problem_since INTEGER NOT NULL DEFAULT 0  -- when it began, whatever it says while problem is 0
) STRICT;
