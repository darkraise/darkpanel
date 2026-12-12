-- The stacks module's agent tables (M12 spec section 4), read and written
-- only through internal/modules/stacks. Times are fixed-width RFC 3339 UTC
-- text, so they compare as text.

-- A stack: one Compose project <name> deployed from a Git repository, with
-- its files under /var/lib/darkpanel-data/stacks/<name>. url holds no
-- credential. auth is none, token or key. known_hosts is the host key line
-- the operator pasted, empty when the key is trusted on first use, and
-- host_key the known_hosts line ssh recorded for the server's key on the
-- first fetch without one; later fetches check the server against it.
-- key_ct is the deploy key's OpenSSH private key, sealed with associated
-- data "stacks_stacks.key_ct.<name>", and key_public its authorized_keys
-- line. https_ct is the HTTPS user and token, sealed with associated data
-- "stacks_stacks.https_ct.<name>", and env_ct the env values of the stack's
-- .env file as a JSON object, sealed with associated data
-- "stacks_stacks.env_ct.<name>". secrets_tag changes whenever
-- stacks.stack.set-secrets writes the two, and an undo puts it back with
-- them. trusted turns the untrusted stack policy off for the stack.
CREATE TABLE stacks_stacks (
    name           TEXT PRIMARY KEY,
    url            TEXT NOT NULL,
    branch         TEXT NOT NULL,
    subdirectory   TEXT NOT NULL DEFAULT '',
    files_json     TEXT NOT NULL,
    profiles_json  TEXT NOT NULL DEFAULT '[]',
    auth           TEXT NOT NULL,
    known_hosts    TEXT NOT NULL DEFAULT '',
    host_key       TEXT NOT NULL DEFAULT '',
    poll_minutes   INTEGER NOT NULL,
    health_minutes INTEGER NOT NULL,
    auto_deploy    INTEGER NOT NULL DEFAULT 0,
    trusted        INTEGER NOT NULL DEFAULT 0,
    key_ct         BLOB,
    key_public     TEXT NOT NULL DEFAULT '',
    https_ct       BLOB,
    env_ct         BLOB,
    secrets_tag    TEXT NOT NULL DEFAULT '',
    created_at     TEXT NOT NULL
) STRICT;

-- What the last fetch of a stack found: the deployed commit, the branch
-- head, the commits between them as JSON, and the fetch's time and result
-- code (ok, auth_failed, host_key_mismatch, timeout, unreachable).
CREATE TABLE stacks_fetch (
    stack        TEXT PRIMARY KEY,
    deployed     TEXT NOT NULL DEFAULT '',
    head         TEXT NOT NULL DEFAULT '',
    commits_json TEXT NOT NULL DEFAULT '[]',
    fetched_at   TEXT NOT NULL DEFAULT '',
    result_code  TEXT NOT NULL DEFAULT ''
) STRICT;

-- A stack's deploys, the last 20 kept: who deployed which commit range and
-- how it ended.
CREATE TABLE stacks_deploys (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    stack       TEXT NOT NULL,
    change_id   TEXT NOT NULL,
    actor       TEXT NOT NULL,
    from_commit TEXT NOT NULL DEFAULT '',
    to_commit   TEXT NOT NULL,
    result      TEXT NOT NULL,
    at          TEXT NOT NULL
) STRICT;

CREATE INDEX stacks_deploys_stack ON stacks_deploys (stack, id);

-- The last automatic deploy of a stack: the commit it tried and how it
-- ended (succeeded, failed or refused).
CREATE TABLE stacks_auto (
    stack       TEXT PRIMARY KEY,
    commit_hash TEXT NOT NULL,
    result      TEXT NOT NULL,
    code        TEXT NOT NULL DEFAULT '',
    change_id   TEXT NOT NULL DEFAULT '',
    at          TEXT NOT NULL
) STRICT;
