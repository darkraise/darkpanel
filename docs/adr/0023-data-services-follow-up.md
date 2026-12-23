# ADR 0023: Data services follow-up

**Requirements:** none

## Status

Proposed

## Context

ADR 0021 lets a backup run dump the databases of a managed instance, and a
restore load a dump back, over its database or into a new one. The dump of a
PostgreSQL database was loaded as the instance's superuser. PostgreSQL runs
code of a database while it loads it: a check constraint, a generated column or
a domain can call a function that an ordinary user wrote. A user who owned a
database could so become superuser of the instance, and run programs in its
container, as soon as an admin restored that database.

Two more things went wrong with these loads. Each statement committed by
itself, so a dump that names a missing user left a mix of old and new tables in
a database that people work in. And the owner of a database can set most
session settings for everybody who connects to it (`ALTER DATABASE ... SET`),
Darkpanel's own superuser sessions included.

## Decision

- **A PostgreSQL dump is loaded with the rights of its owners.** Each restore
  makes a temporary user, `darkpanel-restore-<change id>`. It is a member of
  the users who own something in the dump and, in place, of those who own
  something in the database now, and of nobody else. It has no password and an
  expiry date in the past, signs in on the container's own socket, and is
  removed after the load. The session never had other rights, so nothing in a
  dump leads back to any.
- **Superuser rights are an input, never a fallback.** What the list of the
  dump shows to need them is refused in the plan. An admin who sets `superuser`
  reads in the plan what that allows.
- **One transaction over what exists, statement by statement into what is
  new.** A load in place brings the whole dump or changes nothing. A new
  database has nothing to damage and perhaps the last copy to save: it keeps
  what can be loaded, and the change fails with a list of the rest.
- **Every PostgreSQL session of Darkpanel pins its settings** in `PGOPTIONS`,
  which wins over those of a database and of a user.
- **The engine says how a load ended.** `pg_restore` goes on in the container
  when its client is gone, and commits. A load whose end the task did not see
  is ended in the instance, and PostgreSQL then says what became of its
  transaction. When the task itself was killed, a recovery handler does this,
  removes the temporary user and tells what the database holds.

## Alternatives considered

- **Loading as the owner of the database.** A dump with objects of two users
  does not load that way. Its tables would also get the owner's default rights:
  one that its owner had closed to a user was open to that user again after the
  restore.
- **`pg_restore --role` in a session of the superuser.** A `RESET ROLE` in the
  dump leads back to the superuser.
- **Asking the admin whom to load as.** The dump names the owner of every
  object, so an answer can only be wrong.
- **Falling back to the superuser when a load is refused.** An owner can bring
  the refusal about.
- **One transaction for a new database as well.** After the loss of a host, one
  statement that cannot be replayed would bring back nothing at all.
- **Reading the archive in Go.** Its format changes between releases, and the
  instance's own `pg_restore` prints the list.

## Consequences

- The restore of an ordinary database asks for nothing new, and code that its
  owner left in it gains nothing.
- A dump that holds objects of the superuser needs a second decision of the
  admin, or has to be put right in the database first.
- The owners of one database can act as each other while it loads, and code in
  a database still runs with the rights of whoever uses it. Users who do not
  trust each other need instances of their own.
- A load in place holds a lock for every object it replaces, and applications
  wait for it. New instances from PostgreSQL 16 on allow more locks for that,
  and a load that one session holds up for 2 minutes is given up.
- Dumps of MySQL and the users and grants of an instance are loaded as the
  superuser as before. Nobody else can create users, and what the owner of a
  MySQL database leaves in it runs with that owner's rights.
