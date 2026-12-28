# Databases

## Overview

The `databases` module runs PostgreSQL and MySQL instances on a host. Each
instance is one Compose project Darkpanel generates from the official image,
with its data in a named Docker volume. The module is enabled on every host
by default and needs Docker Engine and the Compose plugin: on a host whose
Docker Engine does not answer, it is unavailable, with the reason "Install
Docker to use databases", and on one that lacks the plugin, with "Install the
Docker Compose plugin to use databases".

## Before you start

The host needs Docker Engine and the Compose plugin. Creating, removing and
changing instances, databases and users needs `admin` on the host; starting,
stopping, restarting and updating an instance needs `operate`; the reads need
`read`. `databases.user.create`, `databases.user.reset-password` and
`databases.superuser.reveal` need a step-up, and so does the undo of
`databases.instance.create`.

## Use it in the web UI

Each host's **Databases** tab lists its instances with their engine, state,
size, loopback port and last dump. An instance's name opens a panel that shows
how to reach it, its databases, its users with their access, and its automatic
update window. Everyone who may read the host sees all of that, and nobody sees
a password in it. When the list or the panel cannot be read again, it says why
and has **Retry**, and what it showed before stays below.

- **Add database instance** asks for the values under [Instances](#instances)
  and checks the names and the port as you type.
- **Stop**, **Restart** and **Update**, or **Start** for a stopped instance, are
  in the row's menu and need `operate`.
- **Automatic updates** and **Remove** are in the same menu and need `admin`.
- **Add database**, **Add user**, **Reset password** and **Drop** are in the
  instance's panel and need `admin`. They need a running instance.
- **Delete** on a kept data volume needs `admin`.

Every change shows its plan first. Removing an instance, dropping a database or
a user and deleting a kept volume also ask you to type the name.

A password is shown once, in a dialog of its own, when the change that made it
completes: the owner's with its connection string after a create, a user's after
**Add user** or **Reset password**. You may close the change's dialog while it
runs; stay on the tab, and the password opens there when it is ready. If you
leave the tab before that, use **Reset password** to get a new one. **Reveal
superuser password** in the panel shows the instance's superuser password again.
Adding a user, resetting a password and revealing ask for your authenticator
code.

On a host whose Docker does not answer, the tab says "Install Docker to use
databases" and offers nothing else. On a host without any [Compose
plugin](docker.md#the-compose-plugin), it says "Install the Docker Compose
plugin to use databases", with the command to run on the host. When there is one
that cannot run, such as one that somebody other than root could change, the tab
says so with the command that puts it right. Until then **Add database instance**, **Update**
and **Remove** are disabled, and so is **Start** of an instance without a
container; the instances run on. An instance without a container can be
removed all the same.

Darkpanel does not upgrade an instance from one major version to another. You
move its databases by hand to a new instance: see [Moving to a new major
version](#moving-to-a-new-major-version).

The image check (see [Docker](docker.md#image-updates)) reports a new image
of an instance's tag with the notification `image.update_available`, whose
severity is `info`. Automatic updates are off until an admin sets a window
with `databases.instance.autoupdate`.

### Instances

Creating an instance takes:

- **Name:** 1 to 31 lower case letters, digits and hyphens, starting with a
  letter or digit.
- **Engine and release series:** PostgreSQL 15, 16, 17, 18 or 19, or MySQL
  8.4 or 9.7 (the long-term support series). The instance runs the image
  `postgres:<series>` or `mysql:<series>` from Docker Hub, which is pulled with
  the host's [sign-in to it](docker.md#registry-sign-ins) when there is one.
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
`darkpanel-db-app`, port 5432 for PostgreSQL or 3306 for MySQL. On any other
network the name is unknown. In the application's Compose file, or in that of a
[stack](stacks.md), have its service join the network; the instance's panel and
the dialog with the connection string give the same lines to copy:

```text
services:
  app:  # the name of your service
    networks: [default, darkpanel-data]

networks:
  darkpanel-data:
    external: true
```

`default` keeps the service in reach of the others of its project. For
`docker run`, the option is `--network darkpanel-data`.

PostgreSQL is set up with `scram-sha-256` passwords, and a user connects only to the
databases it owns or was granted. A tool that opens the database `postgres` at
its start needs one of these named instead. The MySQL `root` user signs in only
inside the container.

An instance that Darkpanel 1.0.0-rc.6 or an older one made lets each of its
users into the databases `postgres` and `template1` too. They hold nothing of
yours unless somebody put it there. To close both, make sure that no application
opens one of them, then run this on the host:

```sh
docker exec darkpanel-db-<name> psql -U postgres -c 'REVOKE CONNECT, TEMPORARY ON DATABASE postgres, template1 FROM PUBLIC'
```

A new instance of PostgreSQL 16 or later starts with
`max_locks_per_transaction` at 256, so that a database with many tables can be
[restored in place](backups.md#restoring-large-databases). One of PostgreSQL 15,
and one that an older Darkpanel made, has the engine's own value.

### Passwords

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

`databases.superuser.reveal` returns the superuser's name and password to
an admin of the host. It needs a step-up code, so run it from the web UI.

### Start, stop and restart

`databases.instance.start`, `.stop` and `.restart` act on the instance's
container and need `operate` on the host. A stop gives the engine 30 seconds
to shut down. A stop takes a start back, and a start a stop: there is
no Undo button, you run the other one. A start of a running instance and a stop of
a stopped one are refused, and a restart cannot be undone.

A start or restart waits up to 75 seconds for the instance to report
healthy. It fails when the container stops, turns unhealthy or keeps
restarting, and names the command that shows the container's log. An engine
that is still starting after the wait, such as one recovering after a
crash, does not fail the change: its result says `health: starting`, and
the instance list shows when it is healthy.

When the container is gone but the instance's files are there, a start or
restart makes it again from the instance's `compose.yaml`.

### Updating an instance

`databases.instance.update` needs `operate` on the host. It pulls the image
of the instance's release series, such as `postgres:17`, and recreates the
container from it when the pull brought a newer image. The database
restarts and its connections drop; the data volume is kept. The update runs
as a task on the host for up to 30 minutes, so an agent restart does not
interrupt it. It is refused for an instance that is not running.

The update waits up to 3 minutes for the new container to report healthy.
When it does not, or the pull or the recreation fails, the update restores
the previous image before it reports the failure: it tags the image the
container ran before as the series tag again and recreates the container
from it. The change's error says whether the previous image runs again or
the rollback failed too, and has the end of the new container's log for admins
of the host, since that container is gone by then.

An undo does the same. It restores the image, not data the new version
wrote. When the previous image is no longer on the host, for example after
an image prune, the undo is refused with `docker.image_gone`: it changes
nothing, and the instance stays free for other changes and backups.

Image tags are host-wide. An update's pull and its rollback's re-tag move
the tag, such as `postgres:16`, for every Compose project on the host that
names it; the plan lists the other containers of the tag. Another project that
was not updated shows an update available and
picks up the moved tag at its next recreation.

The plan warns when no successful dump of the instance is younger than 24
hours.

`databases.instance.autoupdate` needs `admin` on the host. It sets the
daily window in which Darkpanel may update the instance's image by itself:
a start and an end as `HH:MM` on the host's clock, at least one hour apart.
An end before the start is on the next day, so `23:30` to `00:30` is one
hour. Leaving out both turns automatic updates off, which is the default.
The docker module's daily check finds the new images, so while that module is
off on the host no window is used, and the tab says so.
An automatic update restarts the database, as an update you run does. Each
new image is tried once by itself, whatever the result: an update that
failed, was refused or was cut off is not tried again until a newer image
comes, or, when Docker Hub refused the image, until somebody signed the host in
to it or it took the host's sign-in again. The undo restores the previous
setting, and `databases.instance.list` shows the window as
`update.autoUpdateStart` and `update.autoUpdateEnd`.

### Moving to a new major version

An update stays within the release series of the instance. To move to another
one, you make a second instance and copy the databases on the host. A restore
with [Backups](backups.md#restoring-in-place) does not do this while both exist:
it goes to the instance with the name of the one that the dump was taken of.
When the old one is gone and the new one has its name, **Restore** on the
snapshots of the dumps loads them.

1. Create an instance of the new series with the same first database and owner
   as the old one. Add its other databases, and its other users with the same
   names and access: tables, views and routines name them. Every user gets a
   new password.
2. Stop what writes to the old instance: what is written there after the copy
   is missing in the new one.
3. On the host, as root, copy each database. `<old>` and `<new>` are the names
   of the instances. For PostgreSQL:

```sh
docker exec darkpanel-db-<old> pg_dump -U postgres -Fc <database> |
  docker exec -i darkpanel-db-<new> pg_restore -U postgres --clean --if-exists -d <database>
```

   For MySQL:

```sh
docker exec darkpanel-db-<old> sh -c 'MYSQL_PWD=$MYSQL_ROOT_PASSWORD mysqldump --single-transaction --routines --triggers --events --set-gtid-purged=OFF <database>' |
  docker exec -i darkpanel-db-<new> sh -c 'MYSQL_PWD=$MYSQL_ROOT_PASSWORD mysql <database>'
```

   Neither prints anything when it goes well. An error of PostgreSQL that names
   a role means that the new instance lacks it: add that user, then copy the
   database again. `pg_restore -U postgres` runs every statement of the dump as
   the superuser of the new instance: see
   [Superuser rights](backups.md#superuser-rights).
4. Give the applications the new address, `darkpanel-db-<new>`, and the new
   passwords, and add the new instance to its backup plans.
5. [Remove](#removing-an-instance) the old instance once everything works.

When the old instance is gone already, [restore a copy](backups.md#restoring-a-copy)
of the newest dump of each database, and load the file it names in step 3. For
PostgreSQL:

```sh
docker exec -i darkpanel-db-<new> pg_restore -U postgres --clean --if-exists -d <database> < <file>
```

For MySQL:

```sh
docker exec -i darkpanel-db-<new> sh -c 'MYSQL_PWD=$MYSQL_ROOT_PASSWORD mysql <database>' < <file>
```

### Removing an instance

`databases.instance.remove` cannot be undone and asks you to type the
instance's name. It stops and removes the container, deletes the instance's
files and deletes Darkpanel's record of it, including its copy of the
superuser password.

- **The data volume is kept by default.** The result names it, and it is
  listed under [Kept volumes](#kept-volumes).
- **With "Also delete the data volume"** (`deleteVolume`), the volume and
  every database in it are deleted. The plan shows when a backup run last
  dumped the whole instance, or "never backed up".

The plans to stop or remove an instance and to drop a database name the running
containers on the `darkpanel-data` network, since one of them may be the
application that uses it. They do not know of an application that comes in by the
loopback port, nor which of several instances a container uses.

The plan names the backup plans that dump the instance. Take it out of them:
their runs end `partial`, or `failed` when they back up nothing else, as long as
they look for it.

The record is deleted last. When the volume cannot be deleted, for example
because another container uses it, the change fails and the instance stays
recorded without its container: run the removal again, or start the
instance to go on using it.

### Kept volumes

A data volume whose instance is gone, after a removal that kept it or an
undone create, blocks a new instance of the same name. The docker module
refuses to touch it, because it belongs to this module.
`databases.instance.list` lists these volumes under `keptVolumes`, and
`databases.volume.delete` deletes one. It cannot be undone, asks you to type
the volume's name, and is refused while an instance of that name exists.

Darkpanel no longer holds the superuser password of a kept volume, so
reading its data again is up to you. A PostgreSQL container of the same
release series on the volume lets `postgres` sign in from inside the
container without a password; MySQL asks for the `root` password, which
only the removed instance's `.env` file and record held.

### Reading instances

- `databases.instance.list` shows each instance's engine and release series,
  the image and engine version its container runs, the container's state
  and health, the loopback port, the last whole-instance dump, the
  automatic update window, and `dataBytes`: the size of its databases as the
  engine adds them up. That figure leaves out what the engine keeps beside
  the databases, such as write-ahead or binary logs, so the volume on disk
  is larger. It is `null` with a note while the instance is not running or
  the engine does not answer. The state is `missing` when the container is
  gone.
- `databases.instance.get` asks a running instance for its databases with
  their sizes and its users with what each may do in each database: `owner`
  or `read-only`. It also gives the host name and port other containers
  connect to. A PostgreSQL database that was not made through Darkpanel and
  still lets everyone connect lists every user as `read-only`. Two kinds of
  PostgreSQL users are marked, and Darkpanel neither drops them nor resets their
  passwords: "Superuser" (`role: superuser`), one somebody made beside
  `postgres`, which itself is not listed, and "Temporary, made by a restore"
  (`role: temporary`), one that a restore could not remove. The next restore
  into the instance removes it, or you do so
  [by hand](backups.md#removing-a-temporary-user-by-hand).

Neither read returns a password.

### Databases and users

These actions need a running instance and `admin` on the host.

- `databases.database.create` adds a database. On PostgreSQL it is closed to
  every user it was not granted to. It has no undo.
- `databases.database.drop` drops a database with everything in it. It
  cannot be undone and asks you to type the database's name; the plan shows
  the instance's last successful dump, whose databases the **Backups** tab
  can restore while its snapshots are kept, or "never backed up". On PostgreSQL
  it ends the sessions connected to the database. On MySQL it also takes
  back the grants on the dropped name, which a later database of the same
  name would otherwise inherit. A [restore](backups.md#restoring-in-place) of
  the database alone does not bring them back. They include a grant made by hand
  with an underscore left unescaped; the plan lists it, because such a grant is
  a pattern that may also cover other databases. The engine's own databases are
  refused with `databases.system_database`.
- `databases.user.create` adds a user with a generated password and one
  grant: `owner` of a database (read, write and create) or `read-only` on
  it. Both also reach the tables that the database's owners make later. On
  PostgreSQL the grant is for the tables of the schema `public`: every owner
  reads and writes those of the others, but only the user who made a table
  can alter or drop it. In a database whose schema `public` was dropped, the
  user gets in and has no right on the tables of its other schemas until you
  grant one. The password leaves Darkpanel as the owner's does at
  create: once, through `POST /api/v1/changes/{id}/output`, or printed by the
  CLI.
- `databases.user.reset-password` replaces a user's password with a
  generated one, shown once the same way. The old password stops working.
- `databases.user.drop` takes back the user's grants and drops it. It cannot
  be undone and asks you to type the user's name. Darkpanel never drops or
  reassigns what a user owns: a PostgreSQL user that owns anything is
  refused with `databases.user_owns_objects` until you drop those objects or
  give them to another role with `ALTER ... OWNER TO`. A MySQL user is refused
  with the same code while a view, trigger, routine or event runs with its
  rights, as one it made does unless it says `SQL SECURITY INVOKER`: without
  the user it would fail for everybody. The refusal names them. On PostgreSQL
  the drop takes back the user's rights on databases, on their schema `public`
  and on the tables there, also in a restored copy that the user cannot open: a
  user with other rights, such as `USAGE` on another schema, is refused with
  `databases.user_has_rights`, which names the databases, until you take them
  back. A user whose drop is refused keeps all
  its access.

`databases.user.create` and `databases.user.reset-password` need a step-up
code, so run them from the web UI. Names of databases and users are 1 to 63
lower case letters, digits and underscores; a MySQL user name is at most 32
characters. The engine's own accounts, and PostgreSQL superuser roles, are
not managed here.

On MySQL a grant names its database with each underscore escaped
(`` `app\_db` ``), because MySQL reads an underscore there as a wildcard:
the owner of `app_db` would otherwise also reach `appxdb`.

### Undo

Undoing a `databases.user.create` drops the user under the rules of
`databases.user.drop`, and needs a step-up code. While that would refuse the
user (`databases.user_owns_objects` or `databases.user_has_rights`), or the
instance is not running, the undo is
refused with the reason and nothing changes. Starting the instance is a later
change, which ends the undo: drop the user with `databases.user.drop` then.

Undoing a create stops and removes the container, the instance's files and
its record, and keeps the data volume; the plan says so. The undo needs a
step-up code, so run it from the web UI: the CLI's API token cannot give
one. While the kept volume exists, a new instance of the same name is
refused with `databases.volume_exists`.

Uninstalling Darkpanel leaves the instances, their files and their volumes
in place.

## Use it from the CLI

Commands reach the controller with an API token, which [Create the first
admin](../first-admin.md#next-an-api-token-for-the-cli) explains how to
create. Each action below has a generated command,
`darkpanel <module> <noun> <verb>`, and the
[databases API reference](../../api/databases.md) lists its input and output. `--host <id or name>` picks the host. An action that needs
a step-up cannot run with an API token, so it runs from the web UI.

| Name | CLI | Kind | Minimum scope | What it does |
|---|---|---|---|---|
| `databases.instance.create` | `darkpanel databases instance create` | Compensable | `admin` on the host | Creates an instance with its first database and owner. The undo removes it and keeps the data volume. |
| `databases.instance.start` | `darkpanel databases instance start` | Compensable, no undo | `operate` on the host | Starts an instance. A stop takes it back. |
| `databases.instance.stop` | `darkpanel databases instance stop` | Compensable, no undo | `operate` on the host | Stops an instance. A start takes it back. |
| `databases.instance.restart` | `darkpanel databases instance restart` | Compensable, no undo | `operate` on the host | Restarts an instance. |
| `databases.instance.update` | `darkpanel databases instance update` | Compensable | `operate` on the host | Pulls an instance's image and recreates its container from it. The undo restores the previous image. |
| `databases.instance.autoupdate` | `darkpanel databases instance autoupdate` | Compensable | `admin` on the host | Sets or turns off an instance's daily automatic update window. The undo restores the previous setting. |
| `databases.instance.remove` | `darkpanel databases instance remove` | Irreversible | `admin` on the host | Removes an instance and keeps its data volume unless told to delete it. |
| `databases.volume.delete` | `darkpanel databases volume delete` | Irreversible | `admin` on the host | Deletes the data volume a removed instance left behind. |
| `databases.database.create` | `darkpanel databases database create` | Compensable, no undo | `admin` on the host | Creates a database in an instance. |
| `databases.database.drop` | `darkpanel databases database drop` | Irreversible | `admin` on the host | Drops a database with everything in it. |
| `databases.user.create` | `darkpanel databases user create` | Compensable | `admin` on the host, step-up | Creates a user with a generated password and one grant. The undo drops it. |
| `databases.user.drop` | `darkpanel databases user drop` | Irreversible | `admin` on the host | Takes back a user's grants and drops it. |
| `databases.user.reset-password` | `darkpanel databases user reset-password` | Compensable, no undo | `admin` on the host, step-up | Replaces a user's password with a generated one. |
| `databases.superuser.reveal` | `darkpanel databases superuser reveal` | Read (reveal) | `admin` on the host, step-up | Returns the superuser's name and password. |
| `databases.instance.list` | `darkpanel databases instance list` | Read | `read` on the host | Lists the instances, the kept volumes, and the engines and majors a new instance can run. |
| `databases.instance.get` | `darkpanel databases instance get` | Read | `read` on the host | Reads a running instance's databases, users and grants. |

`--host <id or name>` picks the host.

## What it changes on the host

- One Compose project `darkpanel-db-<name>` per instance, with its files in
  `/var/lib/darkpanel-data/databases/<name>` and its data in the volume
  `darkpanel-db-<name>-data`.
- The owned bridge network `darkpanel-data`, which the instances join and
  other Compose projects may join as an external network.
- A port published on `127.0.0.1` only, never on another address.
- The superuser and owner passwords, sealed in the agent's database.

Uninstall leaves `/var/lib/darkpanel-data` and the data volumes in place and
says so.

## When something goes wrong

Each refusal answers with a code and changes nothing, except
`databases.engine_refused`, which can come after earlier statements of the
same change ran.

| Code | When |
|---|---|
| `module.unavailable` | The Docker Engine does not answer, or the host has no Compose plugin. |
| `docker.compose_unavailable` | Compose must not run on the host, or a run failed. For the first, the message names the file or directory and ends with the command that puts it right; see [The Compose plugin](docker.md#the-compose-plugin). |
| `databases.volume_exists` | The volume `darkpanel-db-<name>-data` exists. A new instance would start on its data without knowing its superuser password, so delete the kept volume (see [Kept volumes](#kept-volumes)) or choose another name. |
| `databases.system_database` | The database is one the engine needs to run, such as `postgres` or `mysql`. It cannot be dropped. |
| `databases.name_unsupported` | A backup could not dump a database, or a MySQL account, whose name has characters it does not take. Rename it; see [Backups](backups.md#runs). |
| `databases.user_owns_objects` | The PostgreSQL user owns tables or other objects: drop them or give them to another role with `ALTER ... OWNER TO`. Or views, triggers, routines or events run with the rights of the MySQL user: drop them or make them again with another `DEFINER`. Then drop the user. |
| `databases.user_has_rights` | The PostgreSQL user has a right that Darkpanel did not give it, has default privileges of its own, or a policy names it, and PostgreSQL drops no such user. The refusal names the databases. Take them back there with `REVOKE`, `ALTER DEFAULT PRIVILEGES` or `ALTER POLICY`, then drop the user. |
| `databases.engine_refused` | PostgreSQL or MySQL refused a statement of the change. The change's error gives the engine's own words to admins of the host; everyone else reads only that it refused. |
| `databases.not_ready` | The instance is not running: start it. Or it is paused: resume its container with `docker unpause`. Or it takes no connections now, as while it starts, stops or restarts: try again in a moment. |
| `not_found` | No instance, or no kept volume, has the name given. |
| `docker.registry_refused`, `docker.registry_unreachable` | Docker Hub refused the image, or gave no answer about it. The message says what to do; see [Registry sign-ins](docker.md#registry-sign-ins). |
| `docker.in_use` | A volume to delete is still used by a container, or another change of it is under way. |
| `docker.failed` | Docker refused a step of the change. Admins of the host read its own words, which can quote a container's command. |
| `docker.owned` | A network named `darkpanel-data` exists that Darkpanel did not create. |
| `invalid_input` | A field is out of range, the name or port is taken, or a container with the instance's name exists. |

When a create fails before its data volume exists, Darkpanel removes what it
made and the name is free again. When that is because the image could not be
pulled, the change's error says that Docker Hub refused it and what to do, or
names the `docker pull` that shows why. Once the volume exists, the instance is
kept with its files and record, because the volume's superuser password is
held only there; undo the change to remove it. The instance is also kept when
the create ran out of time or what it made could not be removed. The change's
error says so.
