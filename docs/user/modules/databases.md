# Databases

The `databases` module runs PostgreSQL and MySQL instances on a host. Each
instance is one Compose project Darkpanel generates from the official image,
with its data in a named Docker volume. The module is enabled on every host
by default and needs Docker: on a host whose Docker Engine does not answer
it is unavailable, with the reason "Install Docker to use databases".

## Instances

Creating an instance takes:

- **Name:** 1 to 31 lower case letters, digits and hyphens, starting with a
  letter or digit.
- **Engine and release series:** PostgreSQL 15, 16, 17, 18 or 19, or MySQL
  8.4 or 9.7 (the long-term support series). The instance runs the image
  `postgres:<series>` or `mysql:<series>`.
- **First database and its owner:** each 1 to 63 lower case letters, digits
  and underscores, starting with a letter or underscore; a MySQL user name
  is at most 32 characters. Names the engine keeps for itself, such as
  `postgres`, `root` or `mysql`, are refused.
- **Loopback port** (optional): 1024 to 65535. The instance is published on
  that port of `127.0.0.1` and on no other address. A port another instance
  has, or one in use on the host, is refused.
- **Memory limit** (optional): 256 MiB to 64 GiB.

For an instance named `app`, the create makes:

| What | Name |
|---|---|
| Compose project and container | `darkpanel-db-app` |
| Data volume | `darkpanel-db-app-data` |
| Files | `/var/lib/darkpanel-data/databases/app/compose.yaml` and `.env` |
| Network | `darkpanel-data`, created when missing and shared by all instances |

The container restarts unless stopped and has a healthcheck. The create
waits up to 3 minutes for it to report healthy, then creates the first
database and its owner. The whole change may take up to 15 minutes.

A container on the `darkpanel-data` network reaches the instance at
`darkpanel-db-app`, port 5432 for PostgreSQL or 3306 for MySQL. PostgreSQL
is set up with `scram-sha-256` passwords, and a user connects only to the
databases it owns or was granted. The MySQL `root` user signs in only inside
the container.

## Passwords

The create generates two passwords of 32 letters and digits:

- **The superuser's** (`postgres` or `root`). Darkpanel keeps it sealed in
  the agent's database and in the instance's `.env` file, which only root
  can read.
- **The owner's.** Darkpanel does not store it. The completed change records
  the connection string and the password redacted; the full values are
  returned once, to the person who applied the change, by
  `POST /api/v1/changes/{id}/output`. A value nobody took is dropped after
  24 hours. `darkpanel databases instance create` takes the values itself
  when the change completes and prints them once; with `--local` it is
  refused, because the agent's socket cannot give the values out.

No plan, diff, journal entry, audit row or log line holds either password.

## Refusals

| Code | When |
|---|---|
| `module.unavailable` | The Docker Engine does not answer. |
| `databases.volume_exists` | The volume `darkpanel-db-<name>-data` exists. A new instance would start on its data without knowing its superuser password, so delete the volume or choose another name. |
| `docker.owned` | A network named `darkpanel-data` exists that Darkpanel did not create. |
| `invalid_input` | A field is out of range, the name or port is taken, or a container with the instance's name exists. |

When a create fails before its data volume exists, Darkpanel removes what it
made and the name is free again. Once the volume exists, the instance is
kept with its files and record, because the volume's superuser password is
held only there; undo the change to remove it.

## Undo

Undoing a create stops and removes the container, the instance's files and
its record, and keeps the data volume; the plan says so. The undo needs a
step-up code, so run it from the web UI: the CLI's API token cannot give
one. While the kept volume exists, a new instance of the same name is
refused with `databases.volume_exists`.

Uninstalling Darkpanel leaves the instances, their files and their volumes
in place.

## Actions

| Name | CLI | Kind | Minimum scope | What it does |
|---|---|---|---|---|
| `databases.instance.create` | `darkpanel databases instance create` | Compensable | `admin` on the host | Creates an instance with its first database and owner. The undo removes it and keeps the data volume. |

`--host <id or name>` picks the host.
