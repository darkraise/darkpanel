-- The host's sign-ins to container registries, one for each registry, read
-- and written only through internal/modules/docker/registryauth. password_ct
-- is sealed with the associated data docker_registry_logins.password_ct.<registry>.
-- Times are fixed-width RFC 3339 UTC text.
CREATE TABLE docker_registry_logins (
    registry     TEXT PRIMARY KEY,   -- 'docker.io', 'ghcr.io', 'registry.example.com:5000'
    username     TEXT NOT NULL,
    password_ct  BLOB NOT NULL,
    tag          TEXT NOT NULL,      -- new with every sign-in
    set_at       TEXT NOT NULL,
    state        TEXT NOT NULL CHECK (state IN ('accepted', 'unchecked', 'refused')),
    state_at     TEXT NOT NULL,      -- the registry's last verdict, or the last use that worked
    asked_at     TEXT NOT NULL,      -- the last question to the registry, whatever came of it
    usable_since TEXT NOT NULL       -- the sign-in, or when a refused one was accepted again
) STRICT;
