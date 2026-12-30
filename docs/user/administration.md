# Administer Darkpanel

This page lists what the controller itself does: users, API tokens, hosts,
modules on a host, the audit log, updates, and backup and restore. Every
action here has a CLI command, which is the action name without its `core`
prefix: `core.audit.list` is `darkpanel audit list`. The
[API reference](../api/README.md) describes the same actions for scripts.

## How actions work

- Every action has a minimum scope. A token or a session needs that scope or a
  higher one. `read` can only look, `operate` can change a host, and `admin`
  can change everything.
- An action that changes something shows a plan first, and the CLI asks
  `Apply? [y/N]`. `--yes` answers that question.
- A read action changes nothing.
- A compensable action can be undone by another action, which the entry names.
- An irreversible action cannot be undone. It also asks you to type a
  confirmation phrase, such as a host name, which `--confirmation <phrase>`
  gives on the command line.
- A few actions are served only on the controller socket, to root on the
  controller's host. They are marked below and work when the web interface and
  the API do not.

Commands name a host by its id or its name, in `--host` as well as in flags such
as `--host-id` and `--hosts`. `darkpanel host list` shows both.

A command that changes something names its change on standard error and waits until
it has ended, also while the host or the controller starts again. Ctrl-C ends the
waiting, with status 130, and not the change. The command says how the change
ended, and so does its exit status:

| Status | Meaning |
|---|---|
| 0 | The change is completed or confirmed, or it waits for you to confirm it. |
| 1 | The request was refused, such as for a wrong value, a name that is taken, or a lock that another change holds: nothing was applied, and the message has the reason and its code. Or the change ended in any other way, such as `failed` or `needs_repair`, or its end is not known. That is so when nobody has answered for 10 minutes: the change may still run, and the command says how to look at it. It is so too when the answer to the apply was lost, as by a controller that stops: the command says that it does not know whether the plan was applied. Look at `darkpanel change list` before you run it again, or the change can run twice. |
| 2 | The command line is wrong. |
| 3 | Nothing was applied: a guard failed, or you did not agree. |
| 4 | The sign-in or the token was refused. |

`darkpanel change undo`, `repair`, `confirm` and `revert` wait too. Their
status is 0 when the change is undone, repaired, confirmed or reverted.

## Users

The first admin is created on the controller's host, as
[Create the first admin](first-admin.md) describes. These actions are all
served only on the controller socket and need the `admin` scope, except the
list, which needs `read`.

- `core.user.create`: `sudo darkpanel user create --username <name>` creates a
  pending admin user, asks for its password, and shows its TOTP secret once.
  Add `--role member` for a member, which starts with no grants. Undo it with
  `core.user.delete`.
- `core.user.activate`: `sudo darkpanel user activate --username <name>`
  activates a pending user with a code from its authenticator. Undo it with
  `core.user.reset-totp`.
- `core.user.list`: `sudo darkpanel user list` lists the users.
- `core.user.reset-password`: `sudo darkpanel user reset-password --username <name>`
  sets a new password, ends the user's sessions and revokes its API tokens. It
  cannot be undone. It refuses a user that never enrolled, which has never
  seen its code secret: an admin gives it a new link over the API with
  `core.user.renew-invite` (below), or you reset its code with
  `core.user.reset-totp` first.
- `core.user.reset-totp`: `sudo darkpanel user reset-totp --username <name>`
  gives the user a new TOTP secret and returns it to pending, which ends its
  sessions. It cannot be undone.
- `core.user.delete`: `sudo darkpanel user delete --username <name>` deletes a
  user with its sessions and API tokens, and refuses to delete the last active
  admin (`user.last_admin`). It cannot be undone.

These actions work over the API and need an admin. Each one is undone by the
action named after it, with the previous value.

- `core.user.invite`: `darkpanel user invite` creates a pending user, an
  `admin` or a `member` with grants, and returns a one-time enrollment link
  valid 72 hours. Undo it with `core.user.cancel-invite`.
- `core.user.renew-invite`: gives an invited user that never enrolled a new
  link; the old one stops working. It also renews the unused link of an invite
  that an OIDC sign-in activated, so a leaked link can be ended. Undo it with
  `core.user.renew-invite`.
- `core.user.cancel-invite`: removes an invited user that never enrolled.
  Undo it with `core.user.invite`.
- `core.user.set-role`: makes a user an `admin` or a `member`, and refuses to
  demote the last active admin. A member keeps its grants while it is an
  admin. Undo it with `core.user.set-role`.
- `core.user.set-grants`: replaces a member's grants, each `viewer` or
  `operator` on every host (`*`) or on a host group. Undo it with
  `core.user.set-grants`.
- `core.user.set-identity`: sets the email an OIDC sign-in matches and the
  tailnet login a Tailscale sign-in matches. Changing one ends that method's
  link, so the next sign-in links the account again. Undo it with
  `core.user.set-identity`.
- `core.user.disable`: refuses a user's sessions, tokens and sign-ins until
  `core.user.enable`, and refuses the last active admin. Undo it with
  `core.user.enable`.
- `core.user.enable`: lets a disabled user sign in again. Undo it with
  `core.user.disable`.
- `core.user.directory`: `darkpanel user directory` lists every user with its
  role, grants, email, tailnet login, whether it is disabled and the sign-in
  methods it has. An admin's `read` token can run it.

[Recover from a lockout](lockout-recovery.md) uses these commands when nobody
can sign in.

## Host groups

A host group names a set of hosts that member grants, alert rules and
notification routes target. A host may sit in several groups. These actions
need an admin; each one is undone by the action named after it.

- `core.group.create`: `darkpanel group create --name <name>` creates an empty
  group. Names are 1 to 48 letters from A to Z, digits, spaces, dots, underscores or
  hyphens and are unique without regard to case. Undo it with
  `core.group.delete`.
- `core.group.rename`: renames a group. Undo it with `core.group.rename`.
- `core.group.set-members`: replaces a group's hosts. Undo it with
  `core.group.set-members`.
- `core.group.delete`: deletes a group, its hosts stay. It is refused with
  `group.in_use`, naming each grant, alert rule and notification route that
  targets the group, until none does. It cannot be undone.
- `core.group.list`: `darkpanel group list` lists the groups with their hosts
  and how many grants target each.

## API tokens

A token belongs to the user who created it. Its scope is `read`, `operate` or
`admin`, and it expires after 90 days unless you set `expiresInDays`, from 1 to
365. The CLI reads a token from `DARKPANEL_TOKEN`.

A token never does more than its user: a member's `operate` token reads, but
cannot change, a host the member only views. A member creates and revokes its
own tokens from a signed-in session, with the `read` or `operate` scope; its
tokens cannot create or revoke tokens.

- `core.token.create`: `darkpanel token create --name <name> --scope <scope>`
  needs `admin`, or a member's signed-in session. It creates a token and
  shows it once. Undo it with
  `core.token.revoke`.
- `core.token.list`: `darkpanel token list` needs `read`. It lists your tokens,
  newest first, revoked and expired ones included until they are purged.
- `core.token.revoke`: `darkpanel token revoke --id <id>` needs `admin`, or a
  member's signed-in session. It revokes one of your tokens, and it cannot be
  undone.

## Remembered devices

A device is remembered once its user types their code after Continue as from
it; from then on Continue as from that device signs in without a code, unless
the Tailscale method requires the code every time.

- `core.tailnetdevice.list`: `darkpanel tailnetdevice list` lists your
  remembered devices, most recently used first. Any user may run it, from a
  session or a token.
- `core.tailnetdevice.forget`: `darkpanel tailnetdevice forget --stable-id <id>`
  needs `admin`, or a member's signed-in session. It forgets one of your
  devices, so its next Continue as asks the code; sessions it opened stay
  signed in. The confirmation phrase is the stable id, and it cannot be undone.
- `core.user.list-tailnet-devices`: `darkpanel user list-tailnet-devices --username <name>`
  needs `admin`. It lists a user's remembered devices.
- `core.user.forget-tailnet-device`: `darkpanel user forget-tailnet-device --username <name> --stable-id <id>`
  needs `admin`. It forgets one of a user's devices, and it cannot be undone.

## Hosts

A host is pending until its agent enrolls, then enrolled, and revoked after
`core.host.revoke`. [Install Darkpanel](install.md) shows how to add one.

- `core.host.create`: `darkpanel host create --name <name>` needs `admin`. It
  creates a pending host and shows its one-hour enrollment token once. Add
  `--tailnet-join --tags <tag>` to get a bootstrap bundle that joins the host to
  the tailnet first. Undo it with `core.host.delete`.
- `core.host.list`: `darkpanel host list` needs `read`. It lists the hosts with
  the state of every module on each. An admin of a host also sees at which
  address its agent dials the controller. The command prints a short table;
  `--json` adds the modules, and `darkpanel module list` shows those of one
  host.
- `core.host.token`: `darkpanel host token --host-id <id>` needs `admin`. It
  issues a pending or revoked host, other than the local one, a new one-hour
  token that replaces any earlier one. It cannot be undone.
- `core.host.revoke`: `darkpanel host revoke --host-id <id>` needs `admin`. It
  revokes the host's agent certificates and its enrollment token and closes its
  live session. It cannot be undone.
- `core.host.delete`: `darkpanel host delete --host-id <id>` needs `admin`. It
  deletes a pending or revoked host, other than the local one. It cannot be
  undone. Any backup repository password the controller holds for the host can
  no longer be used then, not even by a new record of the same name: without
  their recovery kits, its backups cannot be opened. When only the machine is
  gone, keep the record and give it a new machine, as the
  [runbook](../runbook.md#restoring-a-host-from-its-backups) explains.
- `core.host.enroll-local`: `sudo darkpanel host enroll-local` needs `admin` and
  is served only on the controller socket. It revokes the local host's agent
  credentials and issues a new enrollment token for `127.0.0.1:7443`. Use it
  when the controller's own agent lost its credentials. It cannot be undone.
- `core.host.update-policy`: `darkpanel host update-policy --host-id <id> --channel <channel>`
  needs `admin`. It sets the release channel the host follows, `stable` or
  `beta`, and its weekly two-hour update window in UTC, or none for updates on
  demand only. Undo it by setting the old policy.

A [Headscale](modules/headscale.md) server on a host that is revoked or deleted
runs on, and its devices keep their network. The plan of `core.host.revoke` says
that Darkpanel no longer looks after the server until the host is enrolled again.
The plan of `core.host.delete` says that Darkpanel forgets it, and its name is
free for another host from then on. A host that is in such a network stays in it,
whatever happens to its record here: delete its device on the server's page, or
log it out on the host.

[Monitors](modules/monitors.md#changing-monitors) outlive their hosts. The plan
of `core.host.revoke` names those that the host checks: they are not measured
until it is enrolled again or you choose another host to check them. The plan of
`core.host.delete` names them too, because they then need another host, and it
names those that belong to the host: they stay and belong to none.

A host that is revoked or deleted drops out of its [WireGuard
networks](modules/wireguard.md#keys-and-what-happens-to-a-host). The plan of
`core.host.revoke` names each network and the devices that no longer reach the
host: the others drop it within a minute. It keeps its place there, and gets a
new key when it is enrolled again. The plan of `core.host.delete` names the
networks it leaves, and the devices that go with it because they have no other
host.

In the web, the Hosts page lists every host with its status, platform, memory
and what needs attention: security updates, critical and high findings of the
security check, unhealthy containers, failed backups and jobs, firing alerts, a
security check that never ran and a Docker that does not run. Each leads to the
page that deals with it. What could not be asked is named, with **Retry**, and
only a host without either says "Nothing needs attention". It also marks
pending, revoked and unsupported hosts. A host's Overview tab begins with the
same list, shows the version of its agent and holds its removal actions: "New
enrollment token" and "Delete host" on a pending or revoked host, and "Revoke
host" on any host not yet revoked. The local host shows none of them.

## Modules on a host

A module is enabled per host. A disabled module's actions and resources answer
`module.unavailable` on that host. So do those of a module that lacks something
on the host, such as a package. Once you have installed it, no more is needed:
an open page of the host notices within some seconds, and a command asks the
host again.

- `core.module.list`: `darkpanel module list --host-id <id>` needs `read`. It
  lists the state of every compiled-in module on the host.
- `core.module.enable`: `darkpanel module enable --host-id <id> --module-id <module>`
  needs `admin`. It enables the module on the host and runs its preflight checks
  there again. Undo it with `core.module.disable`.
- `core.module.disable`: `darkpanel module disable --host-id <id> --module-id <module>`
  needs `admin`. It disables the module on the host. Undo it with
  `core.module.enable`.

## Changes

What you apply becomes a change. A host keeps its own changes, and the
controller keeps those it makes itself. These commands reach all that you may
see.

- `darkpanel change list` lists them, newest first, with what each was about,
  such as a project or a container. A change that an older agent made has no such
  name. `--state <state>` shows
  those in one state, `--host <host>` those of one host, and `--before <id>`
  those before the last one shown. The list says when it lacks changes of a
  host: the host did not answer as it should, or it has many changes that the
  controller did not send it. Of those, one host fills at most half of the list,
  so they never push out the changes of other hosts. `--host` shows them, or why
  the host does not answer.
- `darkpanel change show <id>` shows one. The error `change.ambiguous` means that
  more than one host calls the change its own: one of them is a copy of the
  other, or not to be trusted. The controller's log names them. Revoke the one
  that is wrong, and the change is the other's. A confirm, a revert, an undo or
  another act on a change gets this error too when the change is found on another
  host than a moment before, and then changes nothing.
- `darkpanel change undo <id>` takes a change back, and so does **Undo** on its
  page. Not every action has such an undo: where it has none, the page shows no
  **Undo**, and the command says so. A change that failed and put everything back
  has none either: its page says "Nothing left to undo", and the command refuses and leaves the change as it is.
  The command names the action that takes the change back, when there is one. A change with a revert timer is reverted before it is
  confirmed; after that its action has to be run again with the old values.

## Audit log

- `core.audit.list`: `darkpanel audit list` needs `read`. It lists audit log
  entries, newest first, and you can filter them by `--actor`, `--host-id` or
  `--action`, or name one change with `--change-id`. Secret fields are redacted when an entry is recorded. Below
  `admin`, the whole input reads `[redacted]` for an action that records what
  only admins may read, such as where backups go or what a monitor checks. The
  command leaves out some columns, which `--json` prints.

In the web, the Audit log page says in words what was done, day by day, and
narrows the log to a host, a user and an action. **On host** leaves out what the
controller did itself, such as adding a host. Each entry names the user or token,
the host and the object, and shows what is behind a name when you point at it.
Where an action knows its object only by an id, the page looks up the name. That
of a deleted object comes from its deletion, where it had to be typed in. A
container has the name it had at the time, with its short id behind it, since
one that is made anew takes the same name. An
object without a name keeps its id, and somebody whose account is gone reads "a
deleted user". Of a list, such as the hosts of a
rollout, it shows the first three. The rest of an input is only in the command's
list. An entry leads to its change, except for what root did with `sudo darkpanel
user` on the controller's host: the web and the API do not show those changes.

The log keeps the order in which the controller received its entries. The time
of an entry comes from the clock of its host, so the entries of a host that was
offline, or whose clock is wrong, can show times that do not fit that order.

When the disk of a host is put back to an older image, the host's own record of
its changes goes back with it. The controller notices at the first entry the
host makes afterwards. It then adds an entry `core.journal.put-back` with the
error `journal.put_back` for the host, and keeps what the host sent before as
well as what it sends from then on.

Nothing deletes entries of the log, so it takes at most 64 MiB from one host at
once and 4 MiB an hour after that. A host in use comes near neither. When one
does write more, its row on the Hosts page says "Journal ingestion failing" with
this reason, and its newest entries come late; the host keeps up to 10,000 of
them until then. Look at what it wrote: a host that was broken into can write
any number of entries.

## Updates and rollouts

A host updates to a signed release on its channel. A pre-release, such as
1.3.0-rc.1, is only on the channel `beta`. The
[versioning page](../versioning.md) explains the rules: an update moves at most
one minor version at a time, a new binary that fails its health check is rolled
back automatically, and the controller supports agents of its own minor version
and the one before. A rollout updates hosts one at a time, the controller's own
host first, and stops at the first failure.

An update is not rolled back because the web UI or a listener for agents on
other hosts cannot take its address or port. If a page or a host stays away after
an update, `sudo journalctl -u darkpanel-controller` names the address.

A host's update is refused with `lock.held` while something runs there that
ends by itself: a backup run that dumps a database or has containers stopped,
or a change that is being applied or undone, such as an image update or a
restore. A rollout waits for it and then goes on, as it waits for a host that
is offline, and the host's row on the Rollouts page says what it waits for.
The wait has no limit of its own, and a restore may take 24 hours. Until then
the hosts after this one wait too, no other rollout can start, and an update
window that passes is not made up for; an update that a window started may
begin after the window closed. "Cancel rollout" ends the wait and leaves the
host at its version. A change that needs a person, to confirm or to repair it,
is not waited for: it fails the host with `update.unconfirmed_changes`, and
the rollout stops.

A host that is connected but does not answer is asked for 10 minutes, and its
row says so. Then it fails with `host.no_answer`, and the rollout stops. If the
host was sent its update before that, the update may still run. The rollout then
stops as well, but it stays "Draining" until the host says how the update ended.
"Cancel rollout" ends that too, with "Cancel without waiting for the host that
is updating". A host that cannot read the list of releases fails at once with
`update.index_unavailable`, and its row says what is in the way.

An update restarts the host's agent, and on the controller's host the
controller too. Each ends within 10 seconds, whatever it waits for, so a host, a
Git server, a registry or a backup destination that is slow or does not answer
holds up no update and causes no rollback. A request to the controller has 2
seconds to end. A page or a command that still waits then gets "Unavailable"
(`unavailable`): ask again a moment later. A web page that stays open over an update
loads itself again when it needs a part that the new version does not have. "This page
could not be loaded" means that the controller did not answer: choose Reload once it
runs. A page that is open says "No connection to the controller" once that has
been gone for 10 seconds; what it shows is then of before that time. A fifth open tab
of one user gets no live updates and says so. It asks every few seconds only for a
change that it shows running, so that one ends there too. What else is under way when
they stop:

- A change on a host goes on there. Applying its plan again shows the change and
  does nothing twice. A command that is run again makes a plan of its own: look at
  `darkpanel change list` first, which shows the change when it began.
- A change that the controller makes itself, such as enabling a module, that of a
  monitor, or one of a DNS record or at Tailscale, has 5 seconds to end. Then it is
  cut off, and its record says that the controller stopped. Either it failed with
  `unavailable`, and you plan it again, or it waits for its repair, since the
  provider may have carried it out.
- A change of several steps, such as the setup of a repository, is undone or waits
  for its repair if a step was still to come.
- A fetch of a stack that was due, and an automatic deploy or image update that had
  not started, follow within a minute. So does a host's daily image check when only
  its agent restarts. When the controller does, the check follows the next day, or
  when you press "Check now".
- [Monitors](modules/monitors.md) are not checked while the controller is away, and
  none goes down in the two minutes after it is back. A
  [security check](modules/baseline.md) that was due meanwhile is made up.
- Terminals and file transfers end.

- `core.update.apply`: `darkpanel update apply --host <host> --version <version> --channel <channel>`
  needs `operate`. It updates one host to a signed release. The change
  completes before the services restart, and `core.update.status` follows the
  update. Undo it with `core.update.rollback`.
- `core.update.rollback`: `darkpanel update rollback --host <host>` needs
  `operate`. It puts back the binary that the last update replaced. `--force`
  rolls back although an enrolled agent runs a newer version. It cannot be
  undone.
- `core.update.rollout`: `darkpanel update rollout --hosts <id> --version <version> --channel stable`
  needs `admin`. It updates the listed hosts in turn. A plan that lists a host
  on this or a newer version is refused. Undo it with
  `core.update.rollout-cancel`.
- `core.update.rollout-cancel`: `darkpanel update rollout-cancel --rollout-id <id>`
  needs `admin`. It stops a rollout, so that no further host is updated.
  `--force` marks it cancelled at once, without waiting for a running update to
  finish. It cannot be undone.
- `core.update.rollouts`: `darkpanel update rollouts` needs `read`. It lists
  rollouts with their hosts, newest first.
- `core.update.status`: `darkpanel update status --host <host>` needs `read`. It
  lists the host's update and rollback transactions, newest first.

In the web, a host's Overview tab offers "Change policy", whose plan shows the
stored policy beside the new one, and on an enrolled host "Update agent", which
updates that one host as a rollout. For an agent older than the controller the
form starts with the controller's version. The tab also shows the host's
update history while the host is online. The Rollouts page lists every rollout
with its hosts, starts one with "Start rollout" and stops a running one with
"Cancel rollout". It refreshes every 5 seconds while a rollout is in progress.

A controller with a public web listener (`--web-listen`) cannot run a version
whose `darkpanel system install --help` does not list `--web-listen`: those
versions refuse a plain-HTTP listener on an address other than loopback.
Before you roll it back to, or install, such a version, rerun
`sudo darkpanel system install --role controller` without `--web-listen`; see
[Open the web UI on a public
address](install.md#open-the-web-ui-on-a-public-address).

## Backup and restore

A backup holds the controller's database and its key, in one file that is
encrypted with a passphrase. These commands are written by hand and run on the
controller's host as root, over the controller socket.

### Back up the controller

```sh
sudo darkpanel controller backup --out <file>
```

The command asks for the passphrase twice, without showing it. To read it from
a file instead, pass `--passphrase-file <file>`; the file must be owned by root
and have mode 0600. `--out` names the backup file, which must not exist yet.
Keep the passphrase: the file cannot be opened without it. Only one backup runs
at a time.

The passphrase is stretched with argon2id, by default with 3 passes, 64 MiB of
memory and a parallelism of 4. To change them, use `--argon2-t` for the passes
(1 to 10), `--argon2-m` for the memory in KiB (65536 to 1048576) and
`--argon2-p` for the parallelism (1 to 16).

### Restore the controller

Restore into a host on which you ran `sudo darkpanel system install --role controller`.
Stop `darkpanel-controller.service` and `darkpanel-agent.service` first. Restore
refuses to run while either is active. Then run:

```sh
sudo darkpanel controller restore --in <file>
```

It asks for the passphrase, or reads `--passphrase-file`. It checks the whole
file and the restored database before it replaces anything. When it
finishes, it prints when the backup was taken and tells you to start both
services.

If a restore is cut short, for example by a power loss, start the controller
or run this to finish it or to roll it back:

```sh
sudo darkpanel controller restore --recover
```

`--recover` takes no other flag, and the controller service runs it before
every start, so the controller never starts on an unfinished restore.

When you move the controller to another machine this way, first look for agents
that [come through a WireGuard
network](modules/wireguard.md#agents-that-come-through-a-network), and give them
another address of the controller. The new machine has a new key in the network,
which they could not learn any more.

### Settle the restore quarantine

A backup records work that was unfinished when it was taken. That work is
history, not an instruction. A restored controller therefore starts in
quarantine: it does not resume or replay unfinished changes, cloud operations
and rollouts, it closes its runtime listeners and marks its exposures as
needing repair, and it suspends the automatic update scheduler and the other
background sources. Logins and reads work. Changes to users and tokens, and applying any
action, are refused with `core.quarantined` until you release the quarantine.

Work through it on the controller's host, as root:

```sh
sudo darkpanel controller quarantine list
sudo darkpanel controller quarantine resolve <record> done
sudo darkpanel controller quarantine enroll-token <host>
sudo darkpanel controller quarantine release
```

- `darkpanel controller quarantine list` shows whether the quarantine is
  active, which records it holds, and what to look at after the release.
- `darkpanel controller quarantine resolve <record> <done|never|repair>` settles
  a record by what happened to its work. `done` means the work finished and
  `never` means it was never applied, and both release the record's locks.
  `repair` keeps the locks and leaves the record to `darkpanel change repair`
  after the release. The controller checks with the agents first, and refuses
  `done` and `never` while the work may still be running or an agent the record
  names is not connected.
- `darkpanel controller quarantine enroll-token <host>` issues a one-hour,
  single-use token to enroll a host that is already in the restored database.
- `darkpanel controller quarantine release` ends the quarantine and starts the
  suspended sources. It is refused while records are unresolved. With
  `--keep-unresolved`, it releases anyway, leaves those records quarantined
  with their locks, and prints every lock that stays held and by which record.

Every `quarantine` command accepts `--json`, which prints the raw answer.

To bring agents back after a restore, see
[Re-enroll agents](../runbook.md#re-enroll-agents).

Your [WireGuard networks](modules/wireguard.md#after-a-restore-of-the-controller)
go back to the backup as well, within a minute after the release. A device that
was added since is cut off, so do not rely on one for the way to the panel. A
host or device that was removed since is let in again, a lost phone too. `list`
and `release` name the networks to look at.
