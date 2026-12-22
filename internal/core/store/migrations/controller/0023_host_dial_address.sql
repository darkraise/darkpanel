-- The host:port at which a host's agent dials this controller, as its last
-- Hello said it. NULL from an enrollment until the first Hello after it, and
-- for an agent that does not say it, as one of an earlier version does not.

ALTER TABLE core_hosts ADD COLUMN controller_address TEXT;
