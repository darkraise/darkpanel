# Uninstall Darkpanel

`darkpanel uninstall` removes Darkpanel from the host you run it on. Run it on
every host you want to clear, the controller's host included. Removing a host
from the fleet is a separate step on the controller; see
[Administer Darkpanel](administration.md).

## What uninstall does

```sh
sudo darkpanel uninstall
```

The command must run as root. It first prints its plan, one numbered step at a
time, with every file, directory, unit and user that it will remove, as the
host's ownership manifest lists them. Then it asks `Proceed? [y/N]`. Answer
`y` to go on.

The steps run in this order:

1. `barrier` makes the agent refuse new changes. It refuses to start while an
   update runs; see [Unfinished changes](#unfinished-changes).
2. `services` stops and disables the Darkpanel services and the units of
   modules.
3. `agent lock` makes sure that no agent is running.
4. `modules` runs the uninstall step of each module that has one.
5. `marked blocks` removes the blocks that Darkpanel added to files that other
   software owns.
6. `files` removes the files and directories that Darkpanel created.
7. `units` removes the systemd unit files and reloads systemd.
8. `binary` removes `/usr/local/lib/darkpanel` and the link
   `/usr/local/bin/darkpanel`.
9. `data` removes `/etc/darkpanel` and `/var/lib/darkpanel`, with the
   `darkpanel` user when `darkpanel system install` created it, or keeps them
   with `--keep-data`. A `darkpanel` user that existed before the install is
   kept.

It prints one line for each finished step. If a step fails, the command stops
and names the steps that did not run. Run `sudo darkpanel uninstall` again
after you fix the cause: a new plan picks up where the last one stopped.

If you answer anything but `y` or `yes`, the command removes nothing and exits
with status 3. Without a terminal, the command cannot ask, so it refuses with
status 3 unless you give `--yes`.

## Flags

- `--keep-data` keeps the databases, backups, update records, keys, agent
  credentials and users, so a later install finds them.
- `--yes` uninstalls without asking `Proceed? [y/N]`.
- `--module-option <module>.<key>=<value>` sets an option of a module's
  uninstall step. You can repeat it. The next section lists the options.
- `--stop-tasks` stops the task units of unfinished changes, instead of
  refusing to uninstall while one is active.
- `--abort` clears the uninstall barrier of an uninstall that stopped before it
  stopped the services, so the agent accepts changes again. It takes none of
  `--stop-tasks`, `--keep-data` and `--module-option`.

## Module options

A module can offer a choice for what its uninstall step leaves on the host.
Give a choice as `--module-option <module>.<key>=<value>`. The plan that the
command prints lists every option with its default, and a module you name no
option for uses its default.

The `firewall` module has the option `rules`:

- `firewall.rules=remove` is the default. It deletes the rules that Darkpanel
  added and keeps the manual ones.
- `firewall.rules=keep` leaves every rule as it is.
- `firewall.rules=baseline` restores the firewall as it was before Darkpanel's
  first change.

With any of the three, the uninstall also finishes the Docker cleanups that an
earlier change left, and removes what the Docker integration put in place: the
block and the chains, Darkpanel's nftables table for Docker with its file and
its unit, and the line in `/etc/docker/daemon.json` that keeps Docker on
iptables. If a foreign rule sits in the `DOCKER-USER` chain of a host where the
integration left something, the cleanup refuses it and the uninstall fails once
the rules work is done. Remove that rule and run the uninstall again. Where
Docker uses nftables such a rule stops nothing. On a host without UFW, the
uninstall leaves the rules as they are.

The `tailscale` module has the option `package`:

- `tailscale.package=keep` is the default. It leaves the `tailscale` package
  installed.
- `tailscale.package=remove` removes the `tailscale` package, but only if
  Darkpanel installed it.

For example, to restore the original firewall and remove a Tailscale package
that Darkpanel installed:

```sh
sudo darkpanel uninstall --module-option firewall.rules=baseline --module-option tailscale.package=remove
```

The command refuses a module, a key or a value that no module declares before
it removes anything.

## What uninstall leaves on the host

A few empty things stay, which do nothing: the Docker network `darkpanel-data` when
there was a database, and the time stamps of the backup timers,
`/var/lib/systemd/timers/stamp-darkpanel-backup-*`. `sudo docker network rm
darkpanel-data` takes the network away once no container of yours is on it.

Removing a file Darkpanel wrote for another program changes what that program
does. The plan names each effect after the file:

- Removing `/etc/ssh/sshd_config.d/00-darkpanel.conf`:
  sshd falls back to its other files and defaults, which often turns password
  sign-in back on.
- Removing `/etc/fail2ban/jail.d/zz-darkpanel.local`:
  fail2ban falls back to its package defaults. The `fail2ban` package stays
  installed.
- Removing `/etc/sysctl.d/99-zz-darkpanel.conf`:
  kernel parameters fall back to their boot values at the next boot; the live
  values stay until then.
- Removing `/etc/ufw/darkpanel-docker.nft`:
  Docker's published ports are open to everyone while Docker uses iptables; while
  it uses nftables UFW's default for routed traffic decides about them, and a
  default that Darkpanel changed goes back to allow.

The last of these matters where Docker [keeps its firewall rules in
nftables](modules/firewall.md#dockers-firewall-backend). UFW comes with the
default `deny`, and then **containers have no connections after the uninstall**
and their published ports are closed. The step `modules` says so when it runs.
This gives them back:

```sh
sudo ufw default allow routed
```

It also opens every published port to everyone, and lets through whatever else
the host forwards. Where Docker uses iptables, the uninstall opens published
ports itself, because nothing stands before Docker's rules any more.

When the host has Darkpanel's swap file, a `swap` step runs `swapoff` on
`/darkpanel.swap` before the file and its `/etc/fstab` line go. Before any
step, the uninstall refuses while the swapped memory exceeds
available memory less 256 MiB; free memory and run it again.

The data services keep their data. `/var/lib/darkpanel-data`, with restored
backup copies, managed database files and stacks, stays in place and the
uninstall says so, as do the Docker volumes of managed databases and stacks
and the backups at their destinations. The backup units, restic and its cache
go with the rest.

The passwords of the backup repositories go too, on the controller's host also
those that the controller holds for every other host. The plan names them.
Nobody can open a repository without its password, so save the
[recovery kits](modules/backups.md#host-repositories) first, that of this host
above all: **Reveal recovery kit** in the menu of the repository's card shows
it. Or uninstall with `--keep-data`.

A [Headscale](modules/headscale.md) server runs on, with its container, its
network and its volume, and so does the Nginx Proxy Manager that serves its
name: its devices would lose their network otherwise. Only the key with which
Darkpanel asks it goes, and the copy of its data from before the last update.
After a later install, [deploy it
again](modules/headscale.md#go-on-with-the-data-of-an-earlier-server) with its
data. A host stays in the network it is signed in to.

Scheduled jobs go with the rest: the uninstall stops and disables every job
timer, then removes the job units, their scripts and their directory.

The host's part in its [WireGuard networks](modules/wireguard.md) goes as well:
the uninstall takes the interfaces down and removes their units, their records
with the private keys, and their firewall rules, as the option `rules` above
says. An SSH session that comes through such a network ends in the middle of the
uninstall, so connect to the host's own address for it. Afterwards remove the
host from its networks, or revoke it, so that the others drop it. With
`--keep-data` the records stay, and the networks come back after a later
install.

The login users, their authorized keys and their passwords stay, with their
home directories and `sudo` membership: they are the host's data, not
Darkpanel's. So do the services you started or enabled and the files you
changed in the console. Lock or delete the accounts you no longer need before
you uninstall, with [Users and SSH](modules/users.md).

## Keep your data

With `--keep-data`, the uninstall removes the services, units and binary, but
keeps `/var/lib/darkpanel`, `/etc/darkpanel` and the system users that
Darkpanel created. That includes the databases, the backups, the update
records, the keys and the agent credentials. It also clears the uninstall
barrier, so a later install finds the data and accepts changes.

It includes the passwords of the host's sign-ins to container registries, which
root can read in `/var/lib/darkpanel/agent/docker-config/config.json`. If they
should not stay on the host, remove the sign-ins in its **Docker** tab before you
uninstall, and revoke the tokens at their registries: older copies of the agent's
database still hold them, sealed, with their key on the same host. See
[Registry sign-ins](modules/docker.md#registry-sign-ins).

Without `--keep-data`, the data and the keys are removed. Take a backup of the
controller first if you may need its data again; see
[Administer Darkpanel](administration.md).

## Unfinished changes

A change that is still running holds a task unit. Without `--stop-tasks`, the
uninstall refuses to go on while a change is unfinished or a task unit is
active, and names the units. Wait for them to finish, or run:

```sh
sudo darkpanel uninstall --stop-tasks
```

This sets the barrier first, so no new task starts, and then stops every active
task unit.

A backup run counts as a task here. One that is stopped first starts again the
containers it had stopped, and the uninstall waits up to three and a half
minutes for that.

A restore in place that is stopped leaves its target partly restored; the
pre-restore snapshot in the repository has what was there before. The uninstall
waits up to two minutes for it to end. Then the step `modules` starts again the
containers it had stopped. When one does not start, the uninstall stops there
and names it. Start it, or remove the file that the message names to leave it
down, and run the uninstall again.

An update that is still running holds the update reservation. With or without
`--stop-tasks`, the uninstall refuses to start while it does, names the update
operation, and changes nothing. Wait for the update to finish, or roll it back
with `sudo darkpanel update rollback --local`. If the update already finished
but its reservation was left behind, `sudo darkpanel update recover` clears it.

## Abort an uninstall

If an uninstall stopped before it stopped the services, for example because
you interrupted it, the barrier is still set and the agent refuses new
changes. Clear it:

```sh
sudo darkpanel uninstall --abort
```

The agent accepts changes again. The abort is audited as this host's local root
user. Once the uninstall has stopped the services, there is nothing to abort,
and the command says so. Run the uninstall again to finish it.
