-- What a stack's containers were given of configs and secrets that the Compose
-- files hold as a value and not as a file: a JSON object of a keyed fingerprint
-- by service. Compose does not recreate a container when such a value changes.
-- A service that is missing here may run with another value.
ALTER TABLE stacks_stacks ADD COLUMN given_json TEXT NOT NULL DEFAULT '{}';
