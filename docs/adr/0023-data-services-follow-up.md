# ADR 0023: Data services follow-up

**Requirements:** none

## Status

Proposed

## Context

This record closes two gaps that ADR 0021 left: images of private registries,
and the rights with which the dump of a database is loaded.

Darkpanel pulled and checked images without a sign-in, so private registries did
not work. Docker offers little to build on: the Engine takes a sign-in with each
request and keeps none, and Compose reads them from `config.json` in the
directory that `DOCKER_CONFIG` names, where they stand in plain text, or asks a
helper program. Compose already ran with such a directory of Darkpanel's, into
which each run of the docker module wrote `{}`.

Three facts shape the sign-ins. Tokens expire, and registries such as Docker Hub
and ghcr.io refuse even a public image to a request with a password that they no
longer take. Some servers take any password, so their yes says nothing. And the
Engine hands on a registry's answer as text, which differs by release and may
repeat the password.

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

For registry sign-ins:

- **The row decides, the file is a copy.** A host's sign-in to a registry is one
  sealed row in the agent's database, 20 at most. `config.json` is written from
  the rows after each change and before every Compose run that can pull. This
  happens inside a write transaction of the database, whose lock holds between
  the agent and its tasks, so no run brings back an entry that a sign-out has
  just removed. Without a row what root wrote there is left alone and goes on
  working until the first sign-in. A file without a sign-in names a registry that
  cannot exist, because the Docker CLI runs a credential helper that it finds on
  the host as soon as the file names none.
- **The passwords stand in plain text in a file that only root can read.**
  Compose takes them no other way except from a helper program, which would run
  as root.
- **The plan asks the registry, the apply does not.** A wrong password is told
  beside its field and makes no change. The registry has 15 seconds for a
  question and may be asked two, so the action's `AnswerTimeout` is 35 seconds:
  the engine plans once more before it takes its lock and holds up no other
  change meanwhile. The apply reads from the hash of its plan what the registry
  answered.
- **A yes counts only where the registry looks at passwords.** Docker Hub,
  ghcr.io, quay.io and registry.gitlab.com do. Every other registry is asked a
  second time, with a made-up user and password. If it takes those too, or does
  not say, the sign-in is stored as not checked.
- **A refused sign-in is set aside.** When a registry refuses an image, it is
  asked about the sign-in itself, and only that answer counts. If it refuses
  that, the entry leaves the file, and the request or the Compose run is made
  once more without it, so public images go on. The registry is asked again when
  something needs the sign-in, but after 15 minutes at the earliest, and by the
  daily check after 23 hours, because registries count wrong passwords. One
  message is sent until the registry takes a sign-in again. A run or a request
  is judged by the sign-in that it was made with, and is made once more when
  another one is stored by then. An automatic update or deploy that a registry
  refused gets another try once a sign-in became usable since it began.
- **One way for every pull.** `(*registryauth.Host).Ask` surrounds each request
  for an image and `update.Compose` each run of Compose. They turn what a
  registry says into an error in Darkpanel's own words and show nothing else of
  it.
- **No limit by stack.** Compose reads one file for the host. Whoever writes a
  stack or Compose file for a host can run every image that its sign-ins can
  read, and the form, the plan and the user page say so.
- **Compose runs without a home directory.** `HOME` was the directory of the
  file, and Compose puts it in place of a leading `~`, so a stack could name the
  file with the passwords. The check of an untrusted stack refuses such a path.
  Behind it, no home is set any more.
- **Signing in needs a step-up, and signing out is final.** So no API token can
  sign a host in. A sign-out asks for the registry's name. It ends the undo of
  the sign-ins before it with `lifecycle.CloseUndoWindow`, so that the engine
  erases the password that one of them replaced.
- **A lock of its own.** The key is `docker.registry:<registry>`. A pull holds
  the key `docker` for up to 30 minutes, and a sign-in changes no container.
- **The sign-ins go with Docker, not with its module.** Stacks and databases use
  them while the docker module is off. An uninstall of Docker through Darkpanel,
  or the undo of its install, removes them.

For the restore of a PostgreSQL database:

- **A PostgreSQL dump is loaded with the rights of its owners.** Each restore
  makes a temporary user, `darkpanel-restore-<change id>`. It is a member of
  the users who own something in the dump and, in place, of those who own
  something in the database now, and of nobody else. It has no password and an
  expiry date in the past, signs in on the container's own socket, and is
  removed after the load. The session never had other rights, so nothing in a
  dump leads back to any.
- **A table stays with its owner of today when he is an ordinary user.** Else
  it goes to its owner in the dump. A restore never gives one to a user with
  rights over the instance: the code in an index of the dump would run with
  them at the next `ANALYZE`, which PostgreSQL starts by itself.
- **A database that a restore makes opens to whom the dumped one was open.**
  Under another name it is closed to those who could only open that one, and the
  plan names them. Whoever could create there may do so again, but is no member
  of the temporary user while he owns nothing: the owner of a database gives
  that right to whom he likes, and his code would act as that user during the
  load.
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
  gives the users of the database the rights back that they had on its tables
  before the load, removes the temporary user and tells what the database holds.

## Alternatives considered

For registry sign-ins:

- **The file as the only store.** An older agent writes `{}` over it, root can
  edit it, and it cannot hold what a registry last answered.
- **Entries that exist only while Compose runs.** Runs overlap, the exec rule
  fixes one path, and root can open the sealed rows anyway.
- **Credential helpers.** They are programs that would run as root. So the
  short-lived passwords of Amazon ECR and Google are not renewed.
- **Sign-ins for the whole fleet, kept on the controller.** A host that is
  broken into would give away more than its own.
- **Sign-ins by path, such as `ghcr.io/acme`.** No part of Docker honours them.
- **Sending a refused sign-in on, or deleting it.** The first stops public
  images, and the second hides that a token expired.
- **Reading an answer by its status alone.** Docker 25 and 28 answer 500 to a
  wrong password, and the refusal of a proxy looks like that of a registry.
- **A sign-out with an undo.** It would keep one more sealed copy of the
  password, perhaps for ever.

For the restore of a PostgreSQL database:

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

For registry sign-ins:

- Root on a host can read the passwords of that host's sign-ins. The user page
  advises a token for each host that only reads.
- A password stays sealed in up to five older copies of the agent's database.
  Only revoking the token at its registry ends its use.
- Nobody can list or change the sign-ins while the docker module is off or
  Docker does not run.
- The first sign-in replaces what root wrote into `config.json` by hand; its
  plan names each entry and setting.
- A path that starts with `~` in an admin's Compose file is now read below the
  project's directory.
- The rules that read Docker's words have to follow its releases. An answer that
  they read wrong can set a good sign-in aside or hide an expired one.
  `TestDockerLiveRegistry` holds them to a real Engine.

For the restore of a PostgreSQL database:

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
