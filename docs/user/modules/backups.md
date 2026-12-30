# Backups

## Overview

The `backups` module manages restic backups of the fleet's hosts at
fleet-wide destinations. An admin defines each destination
once on the controller; its credentials are sealed in the controller's
database and never shown again. The module is enabled on every host by
default and does nothing until an admin adds a destination.

## Before you start

Destinations are fleet-wide, and only an admin creates, changes, tests, lists
or deletes one. Repositories, plans and restores need an admin too; running a
plan now needs `operate` on the host, and every read of a host needs `read`.
`backups.repo.reveal`, `backups.repo.adopt` and `backups.restore.inplace` need a
step-up: a fresh authenticator code in the last 15 minutes.

Where the backups go is for admins only. Below `admin`, `backups.repo.list`
names a repository's destination and its kind but not the location, and the
changes and audit entries of destinations and repositories say who did what,
when, and how it ended, with `[redacted]` in place of their output, the
states of their effects and their input.

restic is not installed from the OS's packages. Darkpanel downloads the
pinned release from restic's GitHub releases on first use, checks it against
the pinned SHA-256 sums and keeps it in `/var/lib/darkpanel/tools`, so the
host needs outbound HTTPS to `github.com`. An SFTP destination needs the
host's `ssh` client.

## Use it in the web UI

Destinations live on the controller's backup destinations page. Each host's
**Backups** tab holds its repositories, plans, runs, snapshots and restored
copies. When one of these cannot be read again, it says why and has **Retry**,
and what it showed before stays below. A secret, such as a destination's key or
a repository's recovery kit, is shown once in its own dialog and never again in
a list.

### Destinations

A destination is where the hosts' repositories live. It is one of three
kinds:

| Kind | Settings | Secret |
|---|---|---|
| `s3` | An `https://` endpoint, a bucket, an optional prefix and region, and an access key id | The secret access key |
| `b2` | A Backblaze B2 bucket, an optional prefix, the bucket's region (such as `us-west-004`) and an application key id | The application key |
| `sftp` | A host name or IP address, a port (22 by default), a user, an absolute base path and the server's `known_hosts` line | An ed25519 key pair Darkpanel makes |

B2 runs through Backblaze's S3-compatible endpoint of the bucket's region.
For an `sftp` destination, Darkpanel answers the public key to add to the
server's `authorized_keys`; an update with `newKeyPair` makes a new pair. The page
shows the key once the change is done, and later under **Edit**. When a set-up
fails since the server refuses the key, the dialog shows it again.
The `known_hosts` line must name the destination's host, as `[host]:port`
off port 22.

The IPv6 address of an `sftp` destination goes in without brackets or a zone.
Darkpanel keeps it in its short form, such as `2001:db8::1`, which the
`known_hosts` line must name too: `ssh` looks for that form only. The location
is then a URL, such as `sftp://backup@[2001:db8::1]//srv/backups`, whose second
slash begins the base path. In a shell, put it in quotes, as the recovery kit's
command does.

Secrets are write-only: no read or answer holds them, and an update that
leaves a secret out keeps the stored one. Every update raises the
destination's credentials version.

After an update, or its undo, the controller sends the new credentials to
every online host whose repository at the destination an admin set up, as a
`backups.repo.credentials` change by `system:backup-credentials`. Such a
change is never undone, and applying it again changes nothing. A host that
was offline keeps the older version, and `backups.destination.list` names it
under `outOfDate` ("Credentials out of date"), until the controller reaches
it. A host whose disk was put back to an older image is sent them again. When
an online host does not take them, the controller tries again: each
minute while another change holds the host's backup lock key, and after an
hour when it failed otherwise. A recovery kit names the access key or the SFTP
user the destination had when it was shown: after you change one, reveal each
host's kit again and save it.

After the controller was restored from a backup, it sends no host the
credentials of a destination until you update the destination or set the host up
there again. The backup does not know whose repository was given up after it was
taken, so read the plan of that update: it names the hosts that are sent the
credentials from then on. Leave out a host that is not to have them: on the
page, close the plan and withhold the credentials from the host in the form, and
on the command line name it in `withhold`, both as below.

When the backup is older than a destination's last change, the hosts hold newer
credentials than the controller. They keep these, and `backups.destination.list`
names them under `newerCredentials`. The next update of the destination has to
bring the current credentials, or it would send the hosts the old ones: it is
refused without the secret key or the application key, and so is an undo. The
update that brings them cannot be undone later either, since that would put the
old ones back. Only a host that is sent them holds a change up like this, not
one that is revoked, under `credentialsWithheld` or named in `withhold`: the
update's plan merely says that it claims newer credentials. The key of an SFTP
destination cannot be entered, since Darkpanel makes it. Make a new pair
instead, and add its public key, which the answer shows, to the server at once:
the hosts' backups fail until then. The destination's form asks for the secret,
or has **Make a new key pair** to tick; once saved, the page shows the new public
key.

```sh
darkpanel backups destination update --id <id> --new-key-pair --input box.json
```

`box.json` holds the destination's settings:

```json
{"name": "box", "kind": "sftp", "sftp": {"host": "box.example.com", "user": "backup",
  "basePath": "/srv/backups", "knownHosts": "box.example.com ssh-ed25519 AAAA..."}}
```

Do the same again if a host that was offline until then appears under
`newerCredentials`.

`backups.repo.list` on a host reports the version the host holds, and
what the whole repository holds at the destination: the number of its
snapshots, of every plan, counted after each run and after an existing
repository is attached, and the space they take, worked out at most once a
day. A number that cannot be read stays as it was and fails no run.

`backups.destination.test` checks a destination from a host you pick:
restic opens a new path below the destination with its credentials, and the
answer is `reachable`, `unauthorised`, `host_key_mismatch` or `unreachable`,
with restic's message when it is not reachable. It writes nothing. restic
tries again for a while when a server refuses a key, so the answer to a wrong
S3 key can take 20 seconds. The first test from a host downloads restic to it,
which can take minutes on a slow connection: the test waits up to 10 minutes
for that. For the test the host is given the destination's credentials, as by a
setup: pick one that may have them. A host that is sent none since its
repository there was given up is refused with `backups.withheld`.

A destination's kind, endpoint, bucket, prefix, region, host, port and base
path stay as they are while the controller holds the password of a repository
there, also of one its host has forgotten: add another destination for a new
location. Its credentials stay editable.

Whoever holds a destination's credentials can delete the repositories of every
host there. The controller therefore sends them only to a host whose repository
an admin set up, or whose password an admin gave the controller, and
only until that repository is given up: the host was asked to forget it, its
setup was undone, or an update of the destination named the host in `withhold`.
From then on the host is sent nothing, whatever it says of itself, until an
admin sets it up again or gives the controller the password anew. So when you no
longer trust a host, forget its repository or revoke the host first, and change
the credentials after that.

A forget runs on the host. When the host refuses it, nothing was given up, and
the host is sent the next credentials as before. It is not when the destination
was updated before the host answered: the plan of that update left the host out,
and it stays so. When the forget failed or its answer is lost, the host counts as
asked and is sent nothing, although it may still have its repository. If it is to
keep that, enter the repository's password, as below; otherwise repeat the
forget. A host that says that it has no repository cannot be asked to forget
one, but would be sent the credentials once it says that it has it again. To end
that without the host, leave it out of an update of the destination. On the
page, choose **Withhold the credentials from a host** at the end of the
destination's form and tick the host. The form has that line while there is a
host to leave out. On the command line, name the host in `withhold`:

```sh
darkpanel backups destination update --id <id> --withhold <host> --input offsite.json
```

An undo of that update does not send the host anything either, and a setup of
the host that was running then hands it nothing more: set it up anew if you want
it back.

The plan of an update says which hosts at the destination are not sent the
credentials. It also names a host with a setup that can still complete, as
`backups.destination.list` does under `settingUp`: that host is sent them once it
does, unless you name it in `withhold`. When any of this changes before the
update is stored, the update is refused: plan it again.

A host can have a repository without being sent the credentials:

- It has again, or still, what it was asked to give up, as when its disk was put
  back to an older image.
- The controller does not know the repository: it was set up after the backup
  the controller was restored from, its machine was added again under a new
  record, or its setup was abandoned half way.
- Whoever controls the host makes it say so.

The controller finds such a repository within a minute while the host is
online. The host then uses the destination like any other, except that no
update and no undo waits for it, and `backups.destination.list` names it under
`credentialsWithheld`. When the controller does not hold the repository's
password, it names the host under `withoutPassword` as well, and an admin
reads "Password not held by Darkpanel" on the repository's card, on the host's
**Backups** tab: should that host be lost, only the recovery kit opens its
backups. Reveal the kit there and keep it outside Darkpanel.

To have a host you know to back up there sent the credentials again, set its
repository up again. The host's **Backups** tab shows an admin "No new
credentials" at the repository. Press **Set up again** on its card and paste the
password from the recovery kit; while the host is online, **Reveal recovery
kit** in the card's menu shows it. Enter the location too when the kit names
another one than the form. Darkpanel asks for an authenticator code, and the
host checks the password with `restic cat config`. From then on the controller
holds the password and sends the host the credentials. The repository and the
plans that use it stay. Through the API this is `backups.repo.adopt`. It is
refused while the repository is not at the destination: if the destination was
moved, move it there again first. Revoke any other host.

`backups.destination.list` names a host under `elsewhere` when the host says
that its repository lies at another place than the controller has it. After the
controller was restored from a backup, a destination that was moved since is
back at its old place. The repository's card then says
"Not where Darkpanel expects it" and shows both places: move the destination to
the one the host has. In any other case find out why the host says so. A
repository that is at the destination, but not under the name an admin set it up
with, has "Under another name" on its card. The controller itself goes by where
an admin set the repository up, and a later setup looks there. To put that
right, end that setup first, unless the host is under `credentialsWithheld`
already: withhold the credentials from the host, as above. Then set the
repository up again, with the password and the location that the recovery kit
names.

The **Backup destinations** page tells this under a destination's hosts, the
worst first, with a link wherever there is something to do:
"Repository of ... is elsewhere" (`elsewhere`), "No new credentials for ..."
(`credentialsWithheld`), "Newer credentials on ..." (`newerCredentials`) and
"Credentials out of date on ..." (`outOfDate`). It names a host under what to
settle first, and none that is not enrolled.

A destination can be deleted once no host uses it. Forget the repository on
each host first; the controller notices within a minute or two while the host
is online, and an open destinations page shows it at most a minute later.

Only a forget frees a destination. A host that lacks its repository without
having forgotten it still counts, since it may need the password the controller
holds to attach the repository again: a host that was rebuilt, one whose disk
was put back to an older image, or one that has yet to attach a repository
whose password you pasted. So does a host that forgot its repository when a
later setup there was neither completed nor undone, and a revoked host, which
can be enrolled again under its record. After the controller was restored from a
backup, a host that had forgotten its repository counts again until it has said
so once more.
`backups.destination.list` names all these hosts under `cannotForget`. One that
has only just forgotten its repository is among them until the controller has
asked it again, which takes a minute at most: a delete refused before that says
to try again then. Free the destination from any other in one of two ways:

- Attach the repository on the host again, then forget it there.
- When the host will never need the password again, give it up: put its name or id
  in `giveUp` when you delete the destination, as in
  `darkpanel backups destination delete --id <id> --give-up <host>`. A host
  that is gone for good has to be revoked first.

A host under `credentialsWithheld` can be given up in the same way, although it
says that it has its repository there. On the page, **Delete** is offered once
every host left can be given up, and gives them up by name. The confirmation
names the hosts whose backups only a recovery kit opens afterwards.

A host whose record is deleted no longer counts. That gives up its backups at
every destination, unless you have their recovery kits.

Deleting the destination also deletes the repository passwords the controller
still holds for it, and those it keeps besides: the ones you replaced, and the
ones it made for setups that did not complete. The plan names their hosts:
afterwards only their recovery kits open those backups, and nothing brings a
deleted password back.

### Host repositories

**Set up a repository** on the Backups tab asks for a destination and shows
where a new repository goes. When the controller holds the password of a
repository the host had there, the dialog says that its place and password are
used. Only an admin has the button. It stays while there is a destination at
which the host has no repository.

It runs `backups.repo.init`, which makes the host's repository at
`<destination location>/<host name>`; renaming the host later does not move
it. The controller generates the repository's password, holds it sealed and
sends it with the destination's credentials to the host, which seals its own
copy and runs `restic init`. The result is the **recovery kit**, shown once:
the location, the password, the restic version, a one-line restore command
and what else a restore needs, the provider's credentials for S3 and B2 or
SSH access to the SFTP path, with its port when that is not 22. Put the
password in place of `<password>` in the command and keep the quotes around it,
so that the shell reads nothing in it. The command restores one snapshot: the
newest of files that a backup plan took, never what a restore in place
overwrote. Each plan has files snapshots of its own, and volumes and database
dumps have theirs: the kit says how to list them and restore another, and the
[runbook](../../runbook.md#restoring-a-host-from-its-backups) goes through them
all. Copy the kit or download it as
`<host>-recovery-kit.txt`, and keep it outside Darkpanel. When you close the
dialog while the repository is still being made, the kit opens once it is
ready, as long as you stay on the tab; after that, "Reveal recovery kit" in the
repository's menu shows it. Each host has one repository per destination; a repository already at the location answers
`backups.repo_exists` and changes nothing.

The controller keeps the new password from before the host is told it. When a
setup fails after the host made the repository, set it up again with the
existing one: the kit then shows the password, and says that only the host
vouches for it.

The host tries for a minute to open the destination. A setup fails after that
with the reason restic gave, such as a certificate that the host does not trust
or a bucket that does not exist.

The controller runs one setup at a time, and each waits for its host. Nothing
bounds how long that takes, so a host that has gone silent holds up the setups
of the others and the delete of its destination. Give such a setup up with
**Release** on the page of its change, or with
`darkpanel change release <id> --reason <why>`: the others go on at once. What the
host still does is not stopped: until it ends, which can take 15 minutes from
its start, other changes of that host's backups are refused with `lock.held`. The tab where the setup was started says that it
was given up, and shows no kit. A setup also waits for a host that was revoked,
and goes on once the host is enrolled again. The setup of a host that was deleted
ends by itself.

An undo of a setup makes the host forget the repository. It is refused, and
changes nothing, after a later change of the host's backups, such as new
credentials that were sent to it, a new backup plan or **Run now**: forget the
repository instead.

When a repository is already there, the dialog offers "Use the existing
repository". The controller re-sends the password it still holds, and the kit
then says that the password is unchanged instead of showing it. When it holds
none, or one that no longer opens the repository, the dialog asks for the
password from the recovery kit: `backups.repo.adopt` takes it under a step-up
and checks it on the host with `restic cat config` before storing it, and a
second change then uses the repository. A password the controller held before is
kept too, since only the host says which one opens the repository: a setup with
the existing repository tries both. The history keeps the attempts that failed
before. A repository stays under the name its host had when it was made: once
the controller holds its password, it is found there. When the machine was
renamed, or added again under another name, before the controller held the
password, nothing is at its new place, and a setup would make a new repository
there. Choose **Use an existing repository with its recovery kit** in the dialog
instead, and enter the location from the kit beside the password. The controller
goes by that and by its own record, never by where the host says that the
repository is.
The old snapshots are then restorable again. The repository holds no plans:
create the backup plans again, after you have restored what you need.

A second host can use the repository of another one in this way, for instance to
restore something of it there. The change that takes the password names the
hosts that have the repository already. The backup plans of the two leave each
other's snapshots alone, also when they have the same name. Both hosts hold the
password, though, so whoever controls one of them can read and delete the
backups of the other, and whoever may read one in Darkpanel sees the snapshots
of both, those of the other host marked. The one-line command of the recovery
kit restores the newest files of either host: list the snapshots then, and take
one by its id. To move files from one host to another without that, restore a
copy and copy it over.

`backups.repo.reveal` shows the recovery kit again, under a step-up, while
the host is online. The host answers its password, the repository's name and the
restic version; the controller makes the rest, since a kit is pasted into a root
shell somewhere else, and compares the answer with what it has on record. When it
holds no password for the repository or another one, has the repository or the
destination at another place or does not have the destination at all, as after it
was restored from an older backup, only the host vouches for the kit, and the kit
says so: keep any older one, and list the snapshots with this one before you rely
on it. An answer that holds anything else than a kit is refused with
`backups.kit_refused`. For a repository that was given up, the kit names the
destination's settings as the host has them, not those of now.

`backups.repo.forget` removes Darkpanel's record and secrets of a repository
on the host. Its confirmation phrase is the repository's name at the destination,
which is the name the host had when it was set up. The data there is never
deleted, and the controller keeps its sealed password until the destination is
deleted, so attaching the repository again needs no paste. When the controller
does not hold the password (see [Destinations](#destinations)), only the recovery
kit opens the repository afterwards. The host is sent none of the destination's later credentials until an
admin sets the repository up again (see [Destinations](#destinations) for a host
that does not forget it). It is refused with
`backups.repo_in_use` while a plan uses the repository.
`backups.repo.secret`, `backups.repo.attach` and `backups.repo.store` are the
steps of `backups.repo.init`; none runs on its own.

### Plans

A plan backs up sources on one host into one of its repositories on a
schedule. **Add plan** and **Edit** in a plan's menu open its form, where a
path or an exclude pattern takes a line of its own. The form shows the
schedule's next three runs, or why the host cannot read it, and names the
running containers that use a volume with the stop switch on; one that does not
run is neither stopped nor started. The review, and that of **Run now**, names
every container a run would stop now, the one that keeps it from reading the
volume (see [Runs](#runs)), or that the volume is gone. A plan's name cannot change. The form shows the
random delay but does not set it; the API and the CLI do. Its settings:

- **Sources:** absolute paths, Docker volumes by name (each with "Stop
  containers while reading", off by default) and managed database
  instances. The volumes in use come first. A volume without a name is listed by the
  first 12 of its 64 digits, with the containers that use it, and those that no
  container uses only once you ask for them; `docker.compose.down` followed by an up gives the container another
  one, so name the volume in the project's files before you back it up. A path equal to or below `/proc`, `/sys`, `/dev`, `/run`,
  `/etc/darkpanel` or `/var/lib/darkpanel` is refused with
  `backups.source_refused`, and so is one equal to or below
  `/var/cache/darkpanel-restic` or `/var/lib/darkpanel-data/restores`, which
  every run leaves out: to back up a restored copy, copy its files elsewhere
  first. The check is by path component, so `/var/lib/darkpanel-data` is
  allowed. On a host where one of them lies behind a symbolic link, such as a
  `/var` that links to a data disk, the directory on that disk is refused as
  well. A [Git stack](stacks.md) keeps its data in
  `/var/lib/darkpanel-data/stacks/<name>/data` and in its volumes.
  A path that holds the files of a running database, as a container's bind mount
  does, is read while the database writes there: the run reads `succeeded`, and
  the copy may still not start. Have the database write a dump into a file and
  back that up, or stop its container for the time of the run. The same holds
  for a volume whose "Stop containers while reading" is off: turn it on for the
  volume of a database. The review, and that of **Run now**, names the running
  containers that can write to the paths and to such a volume. It asks nothing of
  a Docker that you have stopped, and does not start it; only a run that saves a
  volume or a database does.
- **Excludes:** up to 50 restic exclude patterns. One that begins with `/`
  names something in a source, by the path the plan gives the source or by
  the one where it really is; a volume's path is its mount point. On a host
  whose `/srv` links to a data disk, `/srv/cache` and `/*/cache` leave the
  cache on that disk out of the source `/srv`. A symbolic link inside a source
  is stored as a link, and no exclude is followed through it, so whoever can
  put one there takes nothing out of the backup. What another source of the
  plan holds too stays, unless the pattern names it there as well. A pattern
  that covers a whole source, as `/var/lib/docker` covers every volume, is
  refused, because runs would back up nothing of that source and still read
  `succeeded`. Name only parts of the source, or bring it back in a later
  line: `!/var/lib/docker/volumes/shop/_data` for the volume `shop`.
  `/srv/*` followed by `!/srv/keep` leaves out all of `/srv` but that
  directory.
- **Schedule:** a systemd calendar expression, `daily` by default, checked
  and read in the host's time zone as that of a
  [scheduled job](jobs.md#fields), whose web form too takes the five fields of
  cron, and a random delay of up to 6 hours. By default it is 1 hour,
  10 minutes for a schedule of every hour or of several hours of a day, and none
  for one that runs several times an hour, such as `*:0/15`.
- **Retention:** snapshots to keep per period (last, hourly, daily, weekly,
  monthly, yearly); daily 7, weekly 4 and monthly 6 by default. They count what
  this plan stored of the sources it has now: see
  [Which snapshots a run removes](#which-snapshots-a-run-removes).
- **Timeout:** 10 minutes to 24 hours, 6 hours by default, counted from when
  the run has the host's backup lock. A run that takes longer reads nothing
  more, starts again the containers it stopped and ends `partial`, or
  `failed` when it had stored nothing, with `core.deadline_exceeded`.

An edit changes the settings you give and leaves the others as they are, so the
API and the CLI need only the name and what is to change. The plan of the change
lists each setting that differs, as it is and as it will be. Look at the
retention there: when a period keeps fewer than before, the next run removes the
snapshots beyond it, and the undo of the edit does not bring those back. The
plan also names the snapshots that no run removes any more, because the plan no
longer backs up the same sources together or uses another repository.

Each plan is two systemd units: `darkpanel-backup-<plan>.service`, which runs
`darkpanel agent backup run <plan>` at low CPU and I/O priority, and
`darkpanel-backup-<plan>.timer`, which starts it on the schedule and catches
up a run missed while the host was off. Deleting a plan removes its units, with
what systemd remembers of its last run, and leaves its snapshots in the repository, where no run removes them any more, not
even that of a new plan with its name. While the module is off on a host,
every plan timer is stopped; turning it on starts again the ones that ran.
When a change of a plan fails or is cut off, its record may already be the
new one while its units are not: undo the change, which puts both back.

### Runs

A run takes the host's backup lock first, so runs and restores on one host
never overlap; a run that waits an hour for it is recorded `skipped`. A
restore in place that waits for a run does not hold it up: it changes nothing
before it has the lock, and lends the run the keys of the projects and
instances it holds. The run backs up the paths and the volumes without "Stop
containers while reading" in one snapshot tagged `darkpanel`, `plan:<plan>`,
`run`, `kind:files` and `series:<id>`, with the host's id as restic's host, so
renaming the host never splits retention. Every snapshot of a run has the tag
`run`, and none that a restore takes. The snapshots of one series count together
in the plan's retention.
Every run leaves out `/proc`, `/sys`, `/dev`, `/run`, `/etc/darkpanel`,
`/var/lib/darkpanel`, `/var/cache/darkpanel-restic` and
`/var/lib/darkpanel-data/restores`, also where a symbolic link on the host
leads them; a directory mounted a second time elsewhere is not recognised.
restic reads each source with its
symbolic links resolved, and a path or volume whose data lies in one of the
refused paths, through a link or a bind, fails with
`backups.source_refused`; the other sources are still backed up.

restic locks a repository while it works on it. When a run or restore is
killed, by a power cut for instance, its lock stays behind, and the next run
or restore on the host removes it with `restic unlock` before it starts. So
does a run that goes on after restic was ended in the middle of a snapshot, as
it is when a database's dump fails or when the host runs out of memory. If
the process number in the lock belongs to another program by then, the lock
is left alone until it is 30 minutes old, because restic would send that
program a signal; until then a run can end `partial`, and a restore can
fail.

Another host with the same repository has it to itself while it removes unneeded
data or checks it, at most once in 7 days for each of the two. Every step of a
run, and the pre-restore snapshot of a restore in place, waits up to 30 minutes
for that. The containers of a volume with "Stop containers while reading" run
meanwhile: they are stopped once the repository is free. When the other host
takes it in just that moment, the run starts them again after a minute, waits
once more and reads the volume then; a restore in place fails, having changed
nothing.

When restic cannot read every file, the snapshot lacks those files. It is then
tagged `incomplete` too, the run ends `partial`, and its record names a file and
the reason. This happens when a file goes away while restic reads its directory,
as on a busy system, and when a disk fails. The snapshot of a volume that a
container used meanwhile is tagged so as well. A run sets the tag right after the
snapshot, or once the volume's containers run again.

A volume with "Stop containers while reading" gets a snapshot of its own,
tagged `kind:volume` and `volume:<name>`. The run stops the running containers
that mount the volume, and with them those that use the network, processes or
IPC of one of them, as the clients of a VPN container do
(`network_mode: service:vpn`), which its stop would cut off. It first takes the
lock key of the volume's own Compose project and of each with a container that
mounts the volume or goes down, and that of each such container which a module of
Darkpanel made, as for a [Headscale](headscale.md) server. So no change runs on
those meanwhile; a key a change holds is asked for again for 10 minutes, after
which that volume fails with `backups.busy`. The run lists the containers in
`/var/lib/darkpanel/backups/<plan>.stopped`, stops them (60 s each), takes the
snapshot and starts them again, those that others need first. Until then
Darkpanel refuses, with `backups.busy`, to start, stop, restart or remove one of
them or another container of the volume, and to remove the volume. A volume with
a container that does not stop is not read. If the run is killed, or a container
does not go down or will not start again, the unit's stop step
(`darkpanel agent backup finish <plan>`) starts the listed containers, one
that Docker is still stopping once it is down, and frees the keys. The agent
does the same at start and on each read of the run list for a run whose unit
has ended. The cause of the run names each container that is not back yet, and
why. Until every container is back, the projects stay locked and the
plan's other stop-marked volumes are not read.

A run stops no container that a stop and a start would not leave as it was: one
started with `docker run --rm`, which Docker removes with its own data once it
stops; a paused one; one of a Swarm service; and one that uses the network,
processes or IPC of a container that does not run, or is linked to it, and so
would not start again. While such a container would have to go down, the volume
is not read: it fails with `docker.in_use`, and the cause names the container.

A container can still be started on the host itself, with Docker or Compose, and
Docker may start one when its daemon restarts. A run therefore looks at the
volume's containers once they have stopped, and again after the snapshot. When
one of them runs, or has run since, a volume that restic has not read yet is
left out, and one that it has read is `partial` with `docker.in_use`; the cause
names the container. The volume is `partial` as well when somebody removed a
container that the run was to start again. A container that was made, ran and was
removed between two looks is not noticed, nor is one that reaches the volume's
directory through a path of the host.

A managed database instance is dumped database by database, each dump
streamed into a snapshot of its own tagged `kind:db`, `instance:<name>` and
`db:<database>`: PostgreSQL in `pg_dump`'s custom format as
`<instance>/<database>.pgdump`, MySQL as statements that name no database
(`<instance>/<database>.sql`), so a dump restores into a database of any
name. Every database is dumped, those an application created too; PostgreSQL
includes `postgres`, and MySQL leaves out its own system databases. A
database whose name has a character other than letters, digits, `_`, `.` and
`-`, or more than 63 of them, is not dumped: that source fails with
`databases.name_unsupported` and the run ends `partial`. One more snapshot
per instance, `<instance>/globals.sql`, holds what the database dumps leave
out: PostgreSQL's roles, or MySQL's accounts and grants except `root` and
the `mysql.*` accounts. The run holds the instance's lock key while it dumps
it, so no update recreates the container meanwhile; a key a change holds is
asked for again for 10 minutes, after which the instance fails with
`backups.busy`. When the container was started a moment ago, as by a run that
stopped it to read its volume, the dumps wait until its health check has passed,
for 3 minutes at most. While a session holds an exclusive lock on a table, as
`VACUUM FULL` does, `pg_dump` waits for it for 10 minutes; then the dump of that
database fails with `databases.engine_refused`, for a "statement timeout". A
dump that fails leaves no snapshot of that database, and the instance's "last
dump" time moves only when every database and the globals were stored.

A volume that binds a host directory is read at that directory. A volume
Docker mounts from a device or a network share is refused with
`backups.source_refused`, since it is mounted only while a container uses it;
back up its files with a path source instead.

Each run is recorded `succeeded`, `partial` (some sources failed),
`failed` or `skipped`, with its snapshots, the files and bytes each added,
and for a failure an error code and a cause of at most 300 bytes. In the
causes of runs and the errors of restores, `[redacted]` stands for every
secret and for whatever tells where the repository is, since readers below
`admin` see them too; an admin finds the location on the repository's card.
What a database engine said when it refused a dump or a statement can quote the
data, and what Docker said a container's command, so only admins of the host
read it there; others read that it refused.
When an SFTP server does not let the host in, the cause is what `ssh` says, such
as `ssh: Permission denied (publickey).` while the server lacks the
destination's public key. A cause that ends in `packet too long` means that the
server let the host in, but the account there has no shell, or one that prints a
text at the sign-in. One that ends in `ssh command exited: exit status 255` means
that the connection broke in the middle of the work; when an SFTP server falls
silent, the host gives it up after 5 minutes.

A run first opens the repository. When that does not work within 3 minutes, as with a
key that the server refuses, the run is `failed` with what the server said, and the
sources are not tried. A destination that is full is noticed only when a source is
written: restic tries again for 15 minutes with each.

An S3 or B2 server that takes connections and no longer answers can hold a run for
much longer, at most until the plan's **Timeout**, and the containers that the run
stopped stay down for as long. `sudo systemctl stop darkpanel-backup-<plan>.service`
on the host ends the run and starts them again. Give a plan that stops containers a
timeout no longer than they may be down.

A run that was killed, ran out of memory or lost its host's power is `failed`
with `backups.interrupted`. After a power cut or a crash of the host it is
recorded when the host is up again, and that is its end in the list. The last
200 runs of each plan are kept. A run refuses to start while the module is off
on the host.

After its snapshots a run applies the plan's retention to the repository.
It first forgets the database snapshot that a dump cut short left behind, so
that one never takes the place of a good dump in the keep rules. A run notes
each dump before it starts it, so after a kill or a power cut the next run
knows which one was cut; a dump that this host merely has no record of stays.
restic then forgets the plan's snapshots beyond the keep rules, as
[Which snapshots a run removes](#which-snapshots-a-run-removes) explains, and
the snapshots that restores on this host took of their targets once they are 30
days old. At most once in 7 days for each repository, whichever of its plans
runs, the run then removes the data no snapshot needs any more (a prune) and
checks the repository's structure, without reading the data back. When one of
these steps fails, the run ends `partial` with that error, after that of a
source that failed as well, and the rest waits for the next run.

Each run record also holds when the plan is next due: the first time on its
schedule after the plan's last success, or after the plan was last turned on
or its schedule last changed when that is later, plus the random delay. A run
whose next due time cannot be worked out also ends `partial`. The plan keeps
the due time it had by this schedule; when it had none yet, the agent works it
out once it can.

The controller reads each online host's new runs once a minute and sends a
`backup.failed` notification (critical) for each run that ended `failed` or
`partial`. It sends one `backup.overdue` notification (warning) when a plan
has had no success by its next due time plus a grace of 6 hours, or of the
plan's timeout plus 1 hour when that is longer; a plan that never succeeded
counts from its creation, and the runs of a deleted plan that had its name
do not count. A plan turned on again after a pause counts from then, also
when the module was turned off and on, and so does one whose schedule or
random delay was changed. One created, turned on or changed while the host's
clock was ahead counts from its first run after the clock was set right. A
host that went offline keeps being checked from its last answer. The next
notification for that plan comes only after a new gap, which a success opens
or the plan being turned on again. A disabled plan, or a plan on a host with
the module off, is never overdue. When a host comes back online, the
controller also sends it the destination credentials that changed while it was
away, unless it is sent none any more (see [Destinations](#destinations)).

### Which snapshots a run removes

The keep rules of a plan remove only snapshots that this plan took on this host
of the same sources, and only after a run stored a new one of them. They count
each of these by itself:

- the plan's paths together with its volumes that are read without a stop, which
  one snapshot holds;
- each volume with "Stop containers while reading";
- each database of an instance, and the instance's users and grants.

Adding or removing a path, or a volume that is read without a stop, begins a new
count. Another order of the paths, other excludes, another schedule and the like
do not, and neither does a path that has become a link to another disk. The undo
of an edit goes on with the count from before it.

When a path or a volume is not there at a run, the snapshot of the rest counts
apart. So does one of a path or a volume that is an empty directory, as a mount
point is without its disk, and so does one that is `incomplete`. A disk that is
gone for a while, or that has errors, therefore never pushes out the good copies
of its files. Give such a disk's mount point, or a directory on it, as a path of
its own: when it is mounted somewhere below a path of the plan, a run without
the disk stores the rest and cannot tell.

### Snapshots that no run removes

These stay in the repository until you remove them, and take room there:

- the snapshots of a plan that was deleted, also when a new plan has its name;
- those a plan took before its paths or volumes changed, and those of a volume
  or an instance that left it;
- the last dumps of a database that its instance no longer has;
- those in the repository that a plan used before you gave it another one;
- those a host took before it was rebuilt or enrolled under a new record.

Darkpanel has no action that deletes a snapshot. Remove them with restic: open
the repository as [Without Darkpanel](../../runbook.md#without-darkpanel) shows,
list what the plans of a name took, and give the ids that you no longer need.

```sh
restic -r <location> snapshots --tag plan:<plan>
restic -r <location> forget <snapshot-id> <snapshot-id>
```

The snapshots that still count have the same `series:<id>` tag as the plan's
newest of that kind. The next weekly prune of a run frees the room.

### Snapshots

The snapshot list of a repository shows what restic holds there, newest
first: when each snapshot was taken, the plan that took it, whether
it holds files, a volume or a database, its source and its size. **Show** narrows
the list to one plan or one source, among the snapshots read so far. A snapshot
a restore took of its target before overwriting it is marked with the plan
it belongs to. Those that another host at the same repository took are marked
"Other host". So are this host's own from before it was enrolled under a new
record, since a snapshot has the id of its host's record. The plan of a restore
in place names that id.

A snapshot that lacks files, because restic could not read them, is listed as
"Incomplete", and so is one of a volume that a container used while restic read
it, whose files may not fit together. It restores what it has. The plan of the restore says so, with the
reason that the run recorded on this host, and what becomes of the missing
files: a copy lacks them, a restore of files in place leaves those on the host
as they are, and a restore of a volume deletes them there, so that only the
pre-restore snapshot has them. Look first whether an older snapshot is complete.

What a dump that was cut short left is never listed. A run
records each dump as finished when that dump ends, not when the run does:
the finished dumps of a run that is still going, or that was killed, can be
restored like any other. A dump recorded as finished stays listed as long as
the repository holds it, also when its run is no longer among the plan's
last 200 recorded runs. Any other database snapshot, such as one from before
the host was rebuilt or put back to an older image, is listed as unconfirmed
("Not confirmed complete"), since nothing on the host tells whether its dump
finished. An image taken in the middle of a dump holds that dump as running:
when the host is put back to it, the plan's next run takes the dump for one
that was cut and forgets it, and no other.

Browsing a snapshot lists one directory at a time, and begins at the first one that
holds more than the way to the next. Both reads ask restic
without locking the repository, so they work while a backup runs, and give up
after 2 minutes.

### Restoring a snapshot

Press **Restore** on a snapshot of the **Backups** tab. While you browse one,
press **Restore** beside a file or a folder, or **Restore this folder**, which
fill in the path. The dialog opens on **Restore a copy**. A database can also go
**into a new database**, which you name and which changes no other one. **Restore
in place** says what it overwrites first. For files, name the paths to restore,
one on each line, or leave the field empty for the whole snapshot. **Review
change** shows the plan; a path or a name the host refuses is marked at its field.
While the restore runs you can close the dialog: it goes on, and a message tells
how it ended while the tab is open. A page of a snapshot opened by its address
does not know what the snapshot holds, so it offers a copy only.

### Restoring a copy

A restore of a copy puts a snapshot, or the files and directories you choose
from it, into a new directory under `/var/lib/darkpanel-data/restores`,
named after the restore's id, and touches nothing else on the host. A
database snapshot is restored as its dump file. The directory is readable
by root only. The restore runs in its own unit, so it goes on while the
agent restarts or updates, for at most 24 hours.

A restore takes the host's backup lock. While a backup runs, the plan of the
restore says so, and the restore waits up to 1 hour for it; after that it
fails with `backups.busy`, having changed nothing. Before it writes
anything, the restore asks restic how large the copy is and fails with
`backups.no_space` when that is more than the free space under the restores
directory less 1 GiB.

A path you choose must be in the snapshot, and its name must hold none of
`*`, `?`, `[` and `\`, which restic reads as a pattern: choose the directory
that holds such a file instead. A restore of any other choice is refused,
having changed nothing.

A restore that is cut off, by a power cut for instance, fails and leaves what
it had written in its directory, which is not listed as a restored copy. Undo
the restore to delete it; once a later restore has started, use
`backups.restore.delete` with the id of the failed change instead.

Restored copies are listed under the snapshots with their snapshot, path, size
and time. For an admin the path opens the copy in the files of the
[console](console.md), on a host where that is on. Undoing the restore deletes the copy; so does **Delete** in that
list, which asks for the restore's id as its confirmation phrase. Uninstalling Darkpanel leaves the
copies in place.

### Restoring in place

A restore in place overwrites what a snapshot was taken of. It cannot be
undone, so it asks for a fresh authenticator code before it shows its plan and
for the backup plan's name as its confirmation phrase, or for the name of the new
database when it makes one. It first takes a
pre-restore snapshot of what it is about to overwrite. The result names that snapshot; restore it
in place to go back. It is then the newest one of its source in the list, marked
**Pre-restore**, and holds what you replaced: to restore a backup, pick one that
names a plan. The dialog and the plan of a restore say when the chosen one is a
pre-restore snapshot. A run forgets these after 30 days. When the pre-restore
snapshot fails or misses files, nothing is restored.

Before that, and before it stops a container, a restore of files or of a volume
works out the room it needs on each file system, in blocks of 4 KiB: what every
file grows by, and one block for every directory the host lacks. When a file
system has less free, the restore fails with `backups.no_space`, having changed
nothing. A file that shrinks, or that the restore of a volume deletes, makes no
room for the others: restic writes them in no fixed order and deletes last. A
sparse file that has changed, such as a disk image, needs the room of its full
size, because restic fills its holes. Below a directory that is a symbolic link
on the host now, every file needs its full room: restic puts a directory in the
link's place. On a file system that compresses, files count with their
uncompressed size.

A restore also fails, having changed nothing, when the host has a FIFO, a
socket or a device where the snapshot has a file: restic would wait at a FIFO
for ever, and end half done at a socket. The error names them. Remove them,
then restore again. A volume is looked at once more when its containers have
stopped. When a restore stands still all the same, as at a FIFO that somebody
made while it ran, run `sudo systemctl stop 'darkpanel-task-<change id>-*'` on
the host, which kills restic after at most 90 seconds and fails the change, and
then open the runs of a plan, on which the agent starts the volume's containers
again.

A symbolic link on the host where the snapshot has a directory is replaced by
that directory, as after you moved `/srv/media` to a bigger disk and left a link
in its place. What the link leads to stays as it is, and the pre-restore
snapshot holds only the link. restic does not put a link in the place of a
directory that is not empty: to go back, remove that directory first, then
restore the pre-restore snapshot. When the mount point of a volume is itself a
link, the restore and its pre-restore snapshot go to where that leads.

- **Files:** the paths you choose, or every path of the snapshot, are
  written back where they were, with the owner and mode they had. Files and
  directories that the snapshot does not hold stay as they are. The
  directories above a restored path, which the plan names, also get the
  owner, mode and times they had when the snapshot was taken: set their
  rights again if you have changed them since. A path in or below `/proc`, `/sys`,
  `/dev`, `/run`, `/etc/darkpanel` or `/var/lib/darkpanel`, or where one of
  them leads through a symbolic link, is refused with
  `backups.source_refused`, and so is a path below a symbolic link on the
  host, which restic would replace by a directory. A path above one of
  those directories, such as `/etc`, is restored only when the snapshot
  holds nothing in them, which is so for every snapshot a backup plan took
  while they were where they are now. No container is stopped: the plan names
  the running ones that can write to the paths, as those of a volume that was
  read without the stop. Stop one that keeps files open there, as a database
  does, before you apply, and start it again afterwards.
  The data directory of a Git stack is
  restored after the stack was created again and before its first deploy; see
  [Bringing a stack back](stacks.md#bringing-a-stack-back).
- **Volume:** the snapshot of a volume read with "Stop containers while
  reading" replaces the volume's contents: files that the snapshot does not
  hold are deleted. The volume's own directory gets the owner, mode and time
  it had as well, so that a container which does not run as root can write to
  a volume that was made anew; an access control list of that one directory
  is not restored.

  A volume that no longer exists has to be there first, or the restore is
  refused: create one with its name on the Docker page under **Volumes**, or with
  `darkpanel docker volume create`, or bring up the Compose project that declares
  it, and then restore again.

  The running containers that use the volume, and those that use the network,
  processes or IPC of one of them, are stopped for the restore and started again
  afterwards, also when the restore fails. When one does not stop, nothing is
  restored. One that goes down late or will not start is started by the agent
  later, as after a run, or by `darkpanel uninstall` before it removes the
  agent's files. One that reaches the volume's directory through a path of the
  host is not stopped; the plan names it. The restore is refused with
  `docker.in_use` for a container that a run would not stop either (see
  [Runs](#runs)), and it holds the Compose projects, the containers and the
  volume as a run does. When another project, or another container that a module
  of Darkpanel made, has begun to use the volume since the plan, the restore
  fails with `plan.state_changed`, having changed nothing.

  The restore looks at the volume's containers right before it replaces the
  first file, and once more after the last. When one runs, or has run since they
  were stopped, the change fails with `docker.in_use` and names it. In the first
  case nothing was replaced. In the second, keep that container down and restore
  again, or restore the pre-restore snapshot that the error names. The change
  also fails, with the volume restored, when somebody removed a container that
  it was to start again.

  A volume that is a host directory holding Darkpanel's or the system's state is
  refused. So is the data volume of a managed database instance when the
  instance was created after the snapshot was taken: the old data has the
  superuser password of the instance before it, which would lock Darkpanel
  out. Restore the dumps of its databases instead, or a copy of the
  snapshot.
- **Database:** the dump of a database is loaded back into that database
  of its instance, which must be running, after a pre-restore dump of the
  database as it is. The restore waits for an instance that is starting, as a
  run does. The tables of the dump replace those of the same name,
  which lose what was added to them since, such as indexes and triggers.
  Tables, functions and other objects that the dump does not hold stay as
  they are. A database the instance no longer has is created and loaded, with
  no pre-restore dump. With a new name, the restore creates a database of that
  name and loads the dump into it, leaving the original untouched and
  taking no pre-restore dump; the name must be one no database of the
  instance has. In MySQL, users whose grants name the new database or match
  its name have access to it at once, so check its grants afterwards.

  A dump of MySQL holds no grants. When none in the instance is for the
  database, the plan and the result say so. That is the case after
  `databases.database.drop`, which takes the grants on the database back: the
  data is restored, but an application without rights on all databases is refused
  with `Access denied` or `SELECT command denied`, and a view or procedure that
  runs with its rights fails. To give the grants back, restore the
  snapshot `<instance> globals` of the same backup run in place, which gives
  every user the grants it had then. For a database with a new name, add a user in
  the **Databases** tab or write the `GRANT` yourself.

  The restore holds the instance's lock, so no update or other change of the
  instance runs meanwhile. It fails when restic cannot read the whole dump or
  the load reports an error. [Restoring a PostgreSQL
  database](#restoring-a-postgresql-database) says whose rights a PostgreSQL
  dump is loaded with, and what it needs.
- **Users and grants (globals):** the users, roles and grants a run stored
  beside an instance's databases are loaded back, after a pre-restore dump
  of those the instance has now. PostgreSQL creates the roles it lacks and
  gives each role of the snapshot its attributes, memberships and password
  from it. MySQL creates the accounts it lacks and gives the snapshot's
  grants; an account that exists keeps its password. Users and grants that
  the snapshot does not hold stay. The superuser's password stays the one
  Darkpanel holds. A PostgreSQL role that exists only reports an error; any
  other statement that fails fails the restore, after the rest ran.

A dump is loaded over existing data only when a backup run or a restore of
this host recorded it as complete. An unconfirmed dump never is, since a
MySQL dump that was cut short can load without an error. Restore it as a
copy, or with **Restore into a new database** give a name that no database of
the instance has, which may be the dump's own name, and check the data before
you use it. A PostgreSQL dump that was cut short fails that restore, which
keeps what there was of it; one of MySQL may not.
Unconfirmed users and grants are restored only as a copy: its `globals.sql`
lists the roles a PostgreSQL dump needs, which you create before you restore
the database.

A restore of files, of a volume or of a MySQL database that fails part-way
says so and names the pre-restore snapshot: what it had reached is restored,
the rest is as it was. Like a restore of a copy, every restore in place takes
the host's backup lock and runs in its own unit for at most 24 hours.

### Restoring a PostgreSQL database

A dump is loaded with the rights of the users whose data it is, and with no
more. For each restore Darkpanel makes a temporary user,
`darkpanel-restore-<change id>`, and removes it after the load. It is a member
of the users who own something in the dump and, in place, of those who own
something in the database now. The plan names them. The temporary user has no
password and cannot sign in over the network. So code that an ordinary user
left in a database, such as a function in a check constraint, gains nothing by
a restore. While the dump loads, it can use the rights of all users in the
plan: give users who do not trust each other instances of their own.

- **In place** the dump is loaded in one transaction: when a statement fails,
  the database is as it was before, and the error names the statement.
  Extensions and schemas that the database has are kept. A partitioned table
  that the dump holds loses the partitions it got since, with their rows; the
  plan names them. Something that depends on a table of the dump and was made
  since, such as a view, stops the load: drop it first, or restore into a new
  database.
- **Into a new database** the dump is loaded statement by statement. What can
  be loaded stays, and the change fails with a list of what could not. The
  database belongs to the owner of the one that was dumped or, when that was
  the superuser, to the user who owns most of the dump. The others who own
  something in the dump, or could create in its database, can open the new one
  and create in it. When it is the lost database that comes back under its
  name, everybody else who could open it can do so again. A copy under another
  name is closed to them, and [you let them
  in](#letting-users-into-a-restored-database).

**Owners.** In a database that is there, a table stays with the user who owns
it now, also when the dump names another. A table that belongs to `postgres`
now, or to a user with rights over the whole instance, goes to its owner in the
dump instead, and the plan names it: PostgreSQL runs code of a table, such as
the function of an index, with the rights of the table's owner, also by itself.
Functions and other objects belong to their owner in the dump.

**Rights.** In a database that is there, the rights on the schema `public`, its
tables and their columns are afterwards what they are now: users made since the
dump keep theirs, and nobody gets one back that was taken from them since. On a
table that the database lacks now, a user made since the dump gets what he
would get on a new one, and a user whom the dump names what it gives him, but no
more than on a new one. So a table that its owner had closed to a user stays
closed. That also holds for a table that was dropped and made again since, as
by an application that sets up its schema anew: what every new table gives does
not count there, only what was given on that table beyond it. The plan names
these tables. Rights on other schemas are those of the dump.

When the rights cannot be given back within 3 minutes, for instance because an
application holds a table, the change fails and says so. The tables then have
the owners and the rights of the dump: users made since cannot open them, and
who has lost a right since has it again. Stop the application and restore the
same snapshot once more. Darkpanel keeps for 30 days what the users had before
the first restore, and the next one of that database gives it back. What you
grant by hand on these tables until then does not last.

**What the instance needs.** The dump names the users who own its tables or
have rights on them. When the instance lacks one, the restore is refused with
`backups.load_refused`, which names them: create them on the **Databases** tab,
or restore the instance's users and grants first. On a host you rebuilt, create
them with `databases.user.create`, then restore into a name no database has. An
extension that the instance's image does not offer refuses a restore in place;
a new database then lacks only what needs it. Sometimes the database has to be
changed before a dump can be loaded over it, as when a table has lost a column
that the dump's statements name. The refusal then says what to change.

**Applications** that use the database wait until the load ends, and one of
them can hold it up: stop them first, also when the database is gone, since its
owners can open it as soon as it is made anew. When one session holds the load
up for 2 minutes, the load is given up and the error names the session. In
place nothing is changed then.

**Room.** The new tables stand beside the old ones until the load ends. A
restore needs as much room on the instance's disk as the database has now, or
as the dump has when that is more, and 1.5 GiB on top. With less it fails with
`backups.no_space`, having changed nothing. A dump is compressed and can need
several times its size. For a database that is gone or smaller than its dump,
the plan therefore warns when there is less than five times that. When less
than 512 MiB are left, the load is ended: in place the database is as it was
before, a new one holds a part of the dump. When the disk fills all the same,
the instance answers nobody until there is room.

**Materialized views** are filled after the load, each with the rights of its
owner. Until its turn comes, a query on one fails with "has not been
populated". One whose query fails, for instance because its owner lacks a right
on a table it reads, stays empty, and the result names it. A session that holds
this up for 2 minutes ends it as well. Fill a view that stayed empty with
`REFRESH MATERIALIZED VIEW` once the reason is gone.

The plan reads the start of the dump, which takes a while on a slow
destination. When it does not arrive within 2 minutes, the restore is refused:
[load the dump by hand](#loading-a-dump-by-hand). When the users or the
database have changed since the plan, the restore fails with
`plan.state_changed`, having changed nothing: plan it again.

When a restore is cut off, as by a power cut, Darkpanel ends its load and asks
PostgreSQL what became of it. The change then says whether the database is as it
was before or holds the whole dump. A new database holds a part of the dump:
drop it before you use its name again.

### Letting users into a restored database

The plan names the users who could open the database that was dumped, but may
not open the one it is loaded into: a copy under another name, or a database
that you made again on a rebuilt host. When the latter holds nothing you need,
drop it and plan the restore again: a database that the restore itself makes
under its old name is open to all of them, with the rights they had.

Otherwise the restore gives them the rights that they have in the dump on
tables which the database lacks, and leaves it to you to let them in. **Add
user** on the **Databases** tab is for new names only. For a user who is there
already, run this on the host, with your names in place of `shop-db`,
`shop_copy` and `reader`:

```sh
sudo docker exec darkpanel-db-shop-db psql -U postgres -d shop_copy \
  -c 'GRANT CONNECT ON DATABASE shop_copy TO reader'
```

One who is to make tables there as well needs two more rights:

```sh
sudo docker exec darkpanel-db-shop-db psql -U postgres -d shop_copy \
  -c 'GRANT CREATE ON DATABASE shop_copy TO worker' \
  -c 'GRANT ALL ON SCHEMA public TO worker'
```

Put a name that is not all lower case letters, digits and underscores in double
quotes.

### Superuser rights

Some dumps hold what only the instance's superuser may load: a table that
belongs to `postgres`, an extension such as `pg_stat_statements`, an event
trigger. Such a dump is refused with `backups.superuser_needed` before anything
is changed, and the dialog lists what needs these rights. A few things, such as
a function in C, show only during the load, which then fails with the same
code. In both cases the dialog offers **Restore with superuser rights**, after a
failed load each time you restore that snapshot.

Every statement of the dump then runs as the superuser. Whoever made the dump,
or could change the database before it was dumped, can take over the instance
with all its databases that way, and run programs in its container. Tick the
box only when you trust all of them, and do not go by the list:

- It names what needs the rights, not code that somebody planted.
- An owner of the database can cause the refusal on purpose, to lead you to
  this choice.
- After the load Darkpanel looks whether a user gained rights over the whole
  instance meanwhile. If so, the change fails and names that user: unless you
  wanted that, treat the instance as taken over, make a new one and restore
  into it. When it finds none, that is no proof that nobody took it over.

While you still have the database there is a better way: drop the objects in
the list or give them to one of the database's users with `ALTER ... OWNER TO`,
back the database up again and restore that snapshot.

The users and grants of an instance and the dumps of MySQL are always loaded as
the superuser. Nobody else can create users, and what the owner of a MySQL
database leaves in it, such as a trigger, runs with that owner's rights and not
with those of whoever restores it.

### Restoring large databases

In place PostgreSQL holds a lock for every table, index and other object it
replaces until the load ends. It is sure of `max_locks_per_transaction` times
the sum of `max_connections` and `max_prepared_transactions` locks. When a dump
may need more, the plan says so and names the value to set; when they run out,
the load fails and nothing is changed. Set the value on the host, with the name
of the instance in place of `shop-db`:

```sh
sudo docker exec darkpanel-db-shop-db psql -U postgres \
  -c 'ALTER SYSTEM SET max_locks_per_transaction = 512'
```

Then press **Restart** in the instance's menu on the **Databases** tab: the
setting takes effect when the instance starts. A restore into a new database
needs none of this.

### Loading a dump by hand

Darkpanel does not load a dump of a newer PostgreSQL release than the
instance's, one whose list is too long or cannot be read, and one whose start
takes too long to arrive. Load it yourself:

1. Restore a copy of the snapshot. The list of restored copies shows the path of
   the dump.
2. On the **Databases** tab, add a database for it, and the users who own its
   tables. For a dump of a newer release use an instance of that release.
3. Load the dump on the host, with your names and that path:

```sh
sudo sh -c 'docker exec -i darkpanel-db-shop-db pg_restore -U postgres -d shop_copy \
  < /var/lib/darkpanel-data/restores/<restore id>/shop-db/shop.pgdump'
```

`-U postgres` runs every statement of the dump as the instance's superuser, so
all that [Superuser rights](#superuser-rights) warns of holds here too. The
safest place for such a dump is an instance that holds nothing else.
`pg_restore` goes on after an error and says at the end how many there were.

The database belongs to the superuser. Give it to the user who works in it:

```sh
sudo docker exec darkpanel-db-shop-db psql -U postgres \
  -c 'ALTER DATABASE shop_copy OWNER TO shop'
```

### Removing a temporary user by hand

When the temporary user of a restore could not be removed, the change says so,
the **Databases** tab marks it "Temporary, made by a restore", and the next
restore into the instance tries again. What it owns goes to one of the users
who loaded the dump. When none of them is left, it stays until you remove it.

To do that, take it out of each database in which it holds something. `DROP
ROLE` names those as long as there are any. `shop` stands for the database and
`app` for one of the users that the plan of the restore named, or for another
user who works in the database when they are gone. Never name `postgres` there,
also when the database belongs to it: code in the dump can have made a table for
the temporary user, and PostgreSQL would run the functions of its indexes as the
superuser.

```sh
sudo docker exec darkpanel-db-shop-db psql -U postgres -d shop \
  -c 'REASSIGN OWNED BY "darkpanel-restore-<change id>" TO app' \
  -c 'DROP OWNED BY "darkpanel-restore-<change id>"' \
  -c 'DROP OWNED BY "darkpanel-restore-<change id>-owners"'
sudo docker exec darkpanel-db-shop-db psql -U postgres \
  -c 'DROP ROLE "darkpanel-restore-<change id>", "darkpanel-restore-<change id>-owners"'
```

## Use it from the CLI

Commands reach the controller with an API token, which [Create the first
admin](../first-admin.md#next-an-api-token-for-the-cli) explains how to
create. Each action below has a generated command,
`darkpanel <module> <noun> <verb>`, and the
[backups API reference](../../api/backups.md) lists its input and output. `--host <id or name>` picks the host. An action that needs
a step-up cannot run with an API token, so it runs from the web UI.

| Name | Kind | Minimum scope | What it does |
|---|---|---|---|
| `backups.destination.create` | Compensable | `admin` on every host | Adds a destination. The undo deletes it, unless the controller holds a repository password for it. |
| `backups.destination.update` | Compensable | `admin` on every host | Changes a destination. `withhold` names hosts that are sent no credentials from then on, whatever they say, until an admin sets their repository up again. The undo restores the previous settings and secrets as a new credentials version. |
| `backups.destination.delete` | Irreversible | `admin` on every host | Deletes a destination no host repository uses, with the repository passwords the controller still holds for it. `giveUp` names hosts that cannot forget their repository and will not need its password, and hosts whose word alone says that they have one. The confirmation phrase is its name. |
| `backups.destination.list` | Read | `admin` on every host | Lists the destinations with their locations and the hosts using them. It marks the hosts with older credentials, those with newer ones than a restored controller, those that are sent none because no admin set their repository up, those that say theirs lies elsewhere, those that cannot forget it, and those whose repository password the controller does not hold. |
| `backups.destination.names` | Read | `admin` on any host | Lists each destination's id, name, kind and credentials version, without its settings. |
| `backups.destination.test` | Read | `admin` on every host | Gives a host the destination's credentials and checks that restic reaches it from there. |
| `backups.repo.init` | Composite | `admin` on every host | Makes the host's repository at a destination and shows its recovery kit once. Its steps are `backups.repo.secret` (the controller's password), `backups.repo.store` (its sealed copy, before the host is told it), `backups.repo.attach` (the host's `restic init`) and `backups.repo.store` again (that the host has it). The undo removes Darkpanel's record and secrets; the data stays. |
| `backups.repo.adopt` | Compensable, never undone | `admin` on every host, with a step-up | Gives the controller the recovery kit's password of an existing repository, after `restic cat config` accepts it on the host, and with `location` where the kit says that the repository is. The plan names the other hosts that have the repository. The host is sent the destination's credentials from then on. Another password the controller held is kept beside it. Refused while the host has the repository as an admin set it up. |
| `backups.repo.forget` | Irreversible | `admin` on the host | Removes Darkpanel's record and secrets of a repository on the host; the data at the destination stays. The confirmation phrase is the repository's name at the destination. |
| `backups.repo.reveal` | Read | `admin` on the host, with a step-up | Shows a repository's recovery kit again. |
| `backups.repo.list` | Read | `read` on the host | Lists the host's repositories: destination name and kind, credentials version, size, snapshots and last check; the location for an admin of the host only. It also says which repositories the host forgot, for the controller. |
| `backups.repo.credentials` | Compensable, never undone | `admin` on the host | Replaces the credentials a host's repository uses with a newer version; the controller applies it. |
| `backups.plan.create` | Compensable | `admin` on the host | Adds a plan and its units and starts its timer. The undo deletes it. |
| `backups.plan.update` | Compensable | `admin` on the host | Changes the settings of a plan that it is given. The undo restores the previous settings and units, but no snapshot that a run removed meanwhile. |
| `backups.plan.delete` | Compensable | `admin` on the host | Deletes a plan and its units; refused while it runs. Its snapshots stay, and no run removes them any more. The undo puts the plan back, and its retention counts them again. |
| `backups.plan.enable`, `backups.plan.disable` | Compensable | `admin` on the host | Starts or stops a plan's timer; each is the other's undo. |
| `backups.plan.run` | Compensable, never undone | `operate` on the host | Runs a plan now; refused with `backups.running` while it runs. |
| `backups.plan.list` | Read | `read` on the host | Lists the plans: schedule in words, next run, last run's state and whether one runs now. |
| `backups.schedule.check` | Read | `admin` on the host | Checks a plan's schedule and shows its next three runs, before any random delay. |
| `backups.run.list` | Read | `read` on the host | Lists the runs, oldest first, by plan, state and after a cursor, with each plan's last success and whether the module is on. |
| `backups.snapshot.list` | Read | `read` on the host | Lists a repository's snapshots, newest first, 200 a page: id, time, plan, kind, source, size, and whether another host took it, whether it lacks files that restic could not read and whether a database dump is unconfirmed. An admin of the host also reads what PostgreSQL refused for want of superuser rights when the snapshot was restored last. |
| `backups.snapshot.ls` | Read | `read` on the host | Lists one directory of a snapshot, 2000 entries a page: name, type, size and modification time. |
| `backups.restore.copy` | Compensable | `admin` on the host | Restores a snapshot, or chosen paths of it, into a new directory under `/var/lib/darkpanel-data/restores`. The undo deletes the copy. |
| `backups.restore.inplace` | Irreversible | `admin` on the host, with a fresh authenticator code | Restores a snapshot of files, a volume, a database or an instance's users and grants over what it was taken of, after a pre-restore snapshot, or loads a database's dump into a new database. `superuser` loads a PostgreSQL dump with the superuser's rights. The confirmation phrase is the plan's name, or the name of the new database. |
| `backups.restore.delete` | Irreversible | `admin` on the host | Deletes a restored copy, or what a restore that was cut off left. The confirmation phrase is the restore's id. |
| `backups.restore.list` | Read | `read` on the host | Lists the restored copies on the host: id, snapshot, chosen paths, path, size and time. |

Destination changes run on the controller. A later destination change ends
the undo of an earlier one.

## What it changes on the host

- `/var/lib/darkpanel/tools/restic-<version>`, the pinned restic, and
  `/var/cache/darkpanel-restic`, its cache; uninstall removes both.
- One `darkpanel-backup-<plan>.service` and `.timer` in `/etc/systemd/system`
  per plan; the service runs `darkpanel agent backup run <plan>`.
- `/var/lib/darkpanel/backups`, the stop-state files of runs and restores.
- `/var/lib/darkpanel-data/restores/<restore id>`, each restored copy.
  Uninstall leaves `/var/lib/darkpanel-data` in place and says so.
- The repository's password and the destination's credentials, sealed in the
  agent's database; nothing secret is on a command line.

## When something goes wrong

| Code | What it means and what to do |
|---|---|
| `backups.repo_exists` | A repository is already at the host's location. Use the existing repository, with its recovery kit's password if the controller holds none. |
| `backups.repo_in_use` | A plan uses the repository. Delete or move the plan first. |
| `backups.wrong_password` | restic refused the password, or the controller keeps none for the repository that is there. Paste the recovery kit's password of this repository. |
| `backups.running` | The plan is running. Wait for the run to end. |
| `backups.busy` | Another backup or restore held the host's backup lock for an hour: the run is skipped and saves nothing. Or a change held a project or instance for 10 minutes: the run is partial and lacks it. The next run tries again. |
| `backups.interrupted` | The run ended before it finished: it was killed, the host ran out of memory or lost its power. Snapshots that it had finished are in the repository. Run the plan again; when it was short of memory, free some first. |
| `docker.in_use` | A container would have to be stopped to read or restore a volume, and a stop and a start would not leave it as it was; the message says why. Stop it yourself, or start it another way than with `--rm`. Or a container of the volume ran while it was read or restored: keep it down until the run or the restore has ended, then run or restore again. |
| `backups.no_space` | The destination is full, when a run says so; make room there and run the plan again. Or the host's disk lacks room for a restored copy, for what a restore in place adds, or for the load of a database, which is also ended when less than 512 MiB are left. The message says what is left of the database. Free space or restore fewer paths. |
| `backups.superuser_needed` | The dump holds something that the database's own users may not load. Nothing was changed in place; a new database holds the rest. See [Superuser rights](#superuser-rights). |
| `backups.load_refused` | The dump cannot be loaded as asked, and nothing was changed: the instance lacks users or an extension that it names, the database has to be changed first, or the dump cannot be read. The message says what to do. |
| `backups.destination_in_use` | A host uses the destination, or a repository is being set up there: forget the repositories on the hosts it names first, or give up a host that cannot, or release the setup. A new location is refused as long as the controller holds the password of a repository there: add another destination instead. An undo is refused while a host that is sent the credentials holds newer ones than the controller, and when it would bring back those of the backup the controller was restored from. See [Destinations](#destinations). |
| `backups.restic_failed` | restic failed for another reason, which the message ends with: the destination refuses the key, does not answer or is damaged. Check it from the host with **Test** on the destination. |
| `backups.kit_refused` | What the host answered is no recovery kit, for the reason the message gives, so it is not shown. Use the kit you kept, and find out what is wrong with the host. |
| `backups.withheld` | The host is sent no credentials of the destination since its repository there was given up, and a test would give it the current ones. Test from another host, or set the repository up again. |
| `backups.source_refused` | A source lies inside Darkpanel's own directories or does not exist. Pick another path. |
| `backups.ssh_missing` | The host has no `ssh` client for an SFTP destination. Install `openssh-client`. |
| `docker.failed` | Docker refused a step, such as the stop or the start of a container that uses the volume. An admin of the host reads Docker's own words, which can quote a container's command. Remove the reason, and look whether the containers run again. |
| `databases.engine_refused` | PostgreSQL or MySQL refused the dump, or a statement of the restore. An admin of the host reads the engine's own words in the run's cause or the change's error, and there what became of the database. |
| `tools.checksum_mismatch`, `tools.download_failed` | The pinned restic did not download or did not match its sums; nothing was installed. Check the host's outbound HTTPS and try again. |

When a host is gone, do not delete its record in Darkpanel: the
[runbook](../../runbook.md#restoring-a-host-from-its-backups) attaches its
repositories to a new machine under that record, and restores them with the
recovery kit where that is not possible.
