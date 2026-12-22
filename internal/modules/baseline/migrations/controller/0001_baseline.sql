-- The security check's tables, read and written only through
-- internal/modules/baseline. Times are fixed-width RFC 3339 UTC text with
-- whole seconds (2026-12-22T04:12:00Z), so they compare as text, and '' when
-- unset. A host's rows go with the host.

-- The last check of each host. outcomes_json holds what each check came to:
-- its id, outcome, reason, what was read, and how many findings there were
-- beyond those stored. updates_at is when the waiting updates were last read.
-- attempt_at, attempt_code and attempt_text are the last check when it failed
-- as a whole, and empty after a good one; the rest is that of the last good
-- one.
CREATE TABLE baseline_reports (
    host_id       TEXT PRIMARY KEY REFERENCES core_hosts (id) ON DELETE CASCADE,
    rule_set      INTEGER NOT NULL DEFAULT 0,
    checked_at    TEXT NOT NULL DEFAULT '',
    took_ms       INTEGER NOT NULL DEFAULT 0,
    outcomes_json TEXT NOT NULL DEFAULT '[]',
    updates_at    TEXT NOT NULL DEFAULT '',
    attempt_at    TEXT NOT NULL DEFAULT '',
    attempt_code  TEXT NOT NULL DEFAULT '',
    attempt_text  TEXT NOT NULL DEFAULT ''
) STRICT;

-- What fails a check on a host. object says what a finding is about, '' for
-- the host as a whole. fingerprint stands for its value; data_json holds the
-- value, what was read, and what the texts and the remedy are written from.
-- seen_at is the last check that saw it. high_at and critical_at are the last
-- check at which it was at least that severe, so that only a worse one is
-- told. gone_at is set on a finding that is gone and remembered for a while,
-- so that its return is no news.
CREATE TABLE baseline_findings (
    host_id     TEXT NOT NULL REFERENCES core_hosts (id) ON DELETE CASCADE,
    check_id    TEXT NOT NULL,
    object      TEXT NOT NULL,
    severity    TEXT NOT NULL CHECK (severity IN ('critical', 'high', 'medium', 'low')),
    fingerprint TEXT NOT NULL,
    data_json   TEXT NOT NULL,
    first_seen  TEXT NOT NULL,
    seen_at     TEXT NOT NULL,
    high_at     TEXT NOT NULL DEFAULT '',
    critical_at TEXT NOT NULL DEFAULT '',
    gone_at     TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (host_id, check_id, object)
) STRICT;

-- An admin's decision to live with a finding, with the fingerprint, severity
-- and value of that moment: it ends when the finding changes or becomes more
-- severe. until is its last day in UTC (2027-01-31), '' for no end. by_user
-- and by_actor are who decided. seen_at is the last check that saw the
-- finding. end_told is 1 once the end was told.
CREATE TABLE baseline_acceptances (
    host_id      TEXT NOT NULL REFERENCES core_hosts (id) ON DELETE CASCADE,
    check_id     TEXT NOT NULL,
    object       TEXT NOT NULL,
    fingerprint  TEXT NOT NULL,
    severity     TEXT NOT NULL CHECK (severity IN ('critical', 'high', 'medium', 'low')),
    value        TEXT NOT NULL,
    reason       TEXT NOT NULL,
    until        TEXT NOT NULL DEFAULT '',
    by_user      TEXT NOT NULL DEFAULT '',
    by_actor     TEXT NOT NULL,
    at           TEXT NOT NULL,
    seen_at      TEXT NOT NULL,
    ended_at     TEXT NOT NULL DEFAULT '',
    ended_reason TEXT NOT NULL DEFAULT '' CHECK (ended_reason IN ('', 'changed', 'worse', 'expired', 'withdrawn')),
    end_told     INTEGER NOT NULL DEFAULT 0 CHECK (end_told IN (0, 1)),
    PRIMARY KEY (host_id, check_id, object)
) STRICT;

-- Since when an update waits that fixes a hole or comes from another vendor
-- than the distribution. installed is the version that waits for it. assumed
-- is 1 for one that waited before anybody looked, whose first_seen is a
-- guess.
CREATE TABLE baseline_updates (
    host_id    TEXT NOT NULL REFERENCES core_hosts (id) ON DELETE CASCADE,
    package    TEXT NOT NULL,
    installed  TEXT NOT NULL,
    first_seen TEXT NOT NULL,
    assumed    INTEGER NOT NULL DEFAULT 0 CHECK (assumed IN (0, 1)),
    PRIMARY KEY (host_id, package)
) STRICT;
