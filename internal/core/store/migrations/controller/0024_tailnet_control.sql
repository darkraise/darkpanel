-- The control server that the controller's host was signed in to when somebody
-- last signed in by Tailscale identity. The ids of tailnet users and devices
-- that are stored mean something in the network of that server only. Empty
-- until the first one is seen.

ALTER TABLE auth_settings ADD COLUMN tailscale_control TEXT NOT NULL DEFAULT '';
