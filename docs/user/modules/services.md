# Services and journal

## Overview

The `services` module shows a host's systemd units and its journal, and
starts, stops, restarts, reloads, enables and disables services, sockets and
timers. It talks to systemd over D-Bus and reads the journal with
`journalctl`. Mounts, paths and targets are listed but never changed, and
powering the host off or rebooting it stays with `system.host.reboot` on the
[System](system.md) tab.

The module is on for every host. Reading units and the journal needs the
`read` scope, except Darkpanel's own service logs, which need `admin`; starting, stopping, restarting and reloading need `operate`;
enabling and disabling need `admin`. Some units need more, as "Units that are
refused or guarded" describes.

## Before you start

- Nothing to install: every supported host runs systemd and its journal.
- A member sees this tab only for the hosts their grants name, and on the
  controller's own host only as a viewer.

## Use it in the web UI

The **Services** tab of a host lists its services with their **Unit**,
**Description**, **State** and **At boot** columns, a hundred at a time: first
those that failed, then those that run. The header counts the failed units of
every type. **Type** shows the timers, the sockets or **All units** instead,
**State** only the units in one state, and **Search units** filters by name or
description. Beside them stands how many of all units that leaves, and the
address of the page keeps all three. An operator sees an
actions menu on each row with what fits the unit's state: **Start**, or
**Stop**, **Restart** and **Reload**; an admin also sees **Enable** or
**Disable**. What can never work on a unit is disabled there with its reason,
such as **Enable** on a static unit. Every change opens the change dialog with
its plan. A unit whose change needs its name typed asks for it there. The plan
of a stop names the running sockets, timers and paths that start the unit again.

**View logs** opens the journal of that unit beside the list, as does the same
button in the dialog of a change after which the unit failed. **Journal** at the top opens
that of the whole host, with a field for a **Unit**. Both filter by
**Priority** (at most the priority you pick, or **Every priority**)
and **Since** (**Last 15 minutes**, **Last hour**, **Last day** or **Any
time**). With **Follow** on, it starts with the last 100 lines that match, adds
new ones as they arrive, and keeps the last 2000 in view. When the stream
drops, it shows **Reconnecting…** and goes on after the last line it has. When
more lines come at once than the page can take, it says so and stops until you
press **Reconnect**. Where lines may be missing after that, a note stands
between the lines. With **Follow** off, it shows the last 1000 lines that match,
and says when there are more.

The menu of Darkpanel's own units has **View logs** alone and says "Darkpanel
manages its own units".

## Use it from the CLI

Commands reach the controller with an API token, which [Create the first
admin](../first-admin.md#next-an-api-token-for-the-cli) explains how to
create. Each command below is the generated command of one action, and the
[services API reference](../../api/services.md) lists its input and output.
`--host <id or name>` picks the host.

| Action | Command | What it does | Asks you |
|---|---|---|---|
| `services.unit.list` | `darkpanel services unit list` | Lists the services, sockets, timers, mounts, paths and targets with their state; `--type` and `--state` filter. | Nothing; it only reads. |
| `services.unit.get` | `darkpanel services unit get` | Shows one unit: state, memory, tasks, restarts, start time, drop-in paths and, for an admin, the unit file text up to 64 KiB, since a unit can hold secrets. | Nothing; it only reads. |
| `services.journal.query` | `darkpanel services journal query` | Reads a page of journal entries by unit, priority, time range and message text. | Nothing; it only reads. |
| `services.journal-follow` | `darkpanel services journal-follow` | Follows the journal with the same filters, starting with the last `--lines` entries (100 by default, at most 500). | Nothing; it only reads. |
| `services.unit.start` | `darkpanel services unit start` | Starts a service, socket or timer. | Nothing. `change undo` cannot reverse it; stop it with `services.unit.stop`. |
| `services.unit.stop` | `darkpanel services unit stop` | Stops a service, socket or timer. | Nothing. `change undo` cannot reverse it; start it with `services.unit.start`. |
| `services.unit.restart` | `darkpanel services unit restart` | Restarts a service, socket or timer. | Nothing; a restart cannot be undone. |
| `services.unit.reload` | `darkpanel services unit reload` | Reloads the configuration of a unit that runs. | Nothing; a reload cannot be undone. |
| `services.unit.enable` | `darkpanel services unit enable` | Enables a unit at boot. | Nothing. `change undo` cannot reverse it; disable it with `services.unit.disable`. |
| `services.unit.disable` | `darkpanel services unit disable` | Disables a unit at boot. | Nothing. `change undo` cannot reverse it; enable it with `services.unit.enable`. |

```sh
darkpanel services unit list --host web-1 --type service --state failed
darkpanel services unit restart --host web-1 --unit nginx.service
darkpanel services unit restart --host web-1 --unit ssh.service --confirmation ssh.service
darkpanel services journal query --host web-1 --unit nginx.service --priority 3 --substring timeout
darkpanel services journal-follow --host web-1 --unit nginx.service --lines 50 --follow
```

`journal query` prints a line for each entry, the oldest first: its time in your
time zone, its unit and process, or `systemd` for what systemd itself says, and its message. `--json` has the entries as the
API gives them, the newest first, with the time in microseconds since the epoch.

`--since` and `--until` take epoch seconds. A message filter matches case
insensitively and literally, never as a pattern. A journal query runs at most
10 seconds; a page ends at 1000 entries or 2 MiB of entries, with `more` set
and a `cursor` that `--cursor` takes for the next page. A message longer than
8 KiB is cut and marked `truncated`. Of an entry longer than 1 MiB, more can be
missing: the unit, the priority or the whole message, and the time can be that
of the entry next to it. Only admins read one without its unit.

A host runs at most 8 journal followers at once; one more is refused with
`core.stream_limit`. A follow ends with `overflow` when its reader stays more
than 256 entries behind for five seconds.

The logs of Darkpanel's own services (`darkpanel-agent.service`,
`darkpanel-controller.service`, `darkpanel-update-recover.service`,
`darkpanel-rollback.service`, `darkpanel-restart.service` and every
`darkpanel-task-*.service`, `darkpanel-update-*.service` and `darkpanel-rollback-*.service`) need the
`admin` scope. Below it, a query or follow naming one of them is refused with
`auth.forbidden`, and any other query or follow leaves their entries out; a
follow's first `--lines` entries can then be fewer, as older entries do not
take their place. A job's own unit, `darkpanel-job-*.service`, stays
readable at `read` scope.

### Units that are refused or guarded

Start and restart are refused with `services.protected` and
"Use Reboot on the System tab" for units that power the host off, reboot it, suspend it or leave
the running system: `systemd-poweroff`, `systemd-reboot`, `systemd-halt`,
`systemd-kexec`, `systemd-soft-reboot`, `systemd-suspend`,
`systemd-hibernate`, `systemd-hybrid-sleep`, `systemd-suspend-then-hibernate`,
`systemd-exit`, `systemd-storagetm`, `system-update-cleanup`, `rescue`,
`emergency` and `debug-shell`. The same holds for any unit whose `Requires=` or
`Wants=` names `sleep.target`, `shutdown.target`, `umount.target` or
`final.target`, any unit with `RefuseManualStart=yes` or `AllowIsolate=yes`,
and a timer or socket that triggers such a unit. A unit whose `SuccessAction`
is not `none` is refused start, restart and stop. Names are compared on every
name of the unit, so an alias does not get around the rule.

Every `darkpanel*` unit is refused with "Darkpanel manages its own units":
jobs change through the [Jobs](jobs.md) tab, the agent and controller through
updates. `dbus.service` and `dbus.socket` are refused stop, restart and
disable, because the agent talks to systemd through them.

These need more than the action's own scope:

- Units another Darkpanel module manages (`ssh.service`, `ssh.socket`,
  `sshd.service`, `tailscaled.service`, `docker.service`, `ufw.service`,
  `fail2ban.service`) and the firewall loaders (`nftables.service`,
  `netfilter-persistent.service`, `firewalld.service`): every action needs
  admin and the unit name typed as `--confirmation`. The guard
  `services.module_change` refuses while the managing module has a change
  applying or awaiting confirmation. A stop or restart of Docker also waits for
  every other change that works with containers, such as the deploy of a stack or
  the restore of a database, and for a backup that stopped containers or dumps a
  database.
- A unit whose `FailureAction`, `JobTimeoutAction` or `StartLimitAction` is not
  `none`: admin and the unit name typed.
- The network units `networking`, `systemd-networkd`, `NetworkManager` and
  `systemd-resolved`: stop and disable are refused by the guard
  `services.network_stack`, because the agent reaches the controller through
  the network stack; restart needs the unit name typed.
- `tailscaled.service`: while the agent's own link to the controller runs over
  the Tailscale interface, stop and restart are refused by the guard
  `services.tailnet_link`, and disable plans with a warning that it takes
  effect at the next boot.
- `systemd-journald.service`: stop, restart and disable need the unit name
  typed.

None of these guards can be overridden.

## What it changes on the host

Nothing of its own: it writes no file and creates no unit. A change starts,
stops, reloads, enables or disables the unit you named, through systemd, and
`darkpanel uninstall` has nothing of this module to remove.

## When something goes wrong

| Code | What it means here | What you do |
|---|---|---|
| `services.unit_failed` | systemd did what was asked and the unit failed, such as a service whose command ended with an error within a second of the start, also when systemd starts it again (`Restart=`). After a reload: the service did not take its new configuration and goes on with the old one. | Open **View logs** of the unit; its last lines say why. |
| `services.still_running` | systemd needs longer than the 45 seconds that a change waits, such as for a service that takes its time to stop (`TimeoutStopSec` allows 90 seconds by default). systemd goes on with it. | Look at the unit's state again a little later. |
| `services.not_possible` | systemd refused the change for a reason that the message names, such as a unit that knows no reload, or one that needs a masked unit. | Do what the message says, on the host. |
| `services.refused` | systemd refused the change for another reason. Admins of the host read its own words; everybody else reads that it refused. | Do what the message says, on the host. |
| `services.protected` | The unit is one of the refused units above, or it is not a service, socket or timer. The message says why. | Use the System tab to reboot or power off, or change the unit by hand on the host if you must. |
| `plan.guard_failed` | A guard refused: `services.network_stack`, `services.tailnet_link` or `services.module_change`. | Wait for the other module's change to finish, or reach the host another way first. |
| `plan.confirmation_required` | The unit needs its name typed, and `--confirmation` was missing or named something else. | Type the unit name exactly. |
| `request.invalid_input` | The unit name or a filter is invalid, the name is that of a template, such as `app@.service`, or the unit is masked, which leaves only **Stop** possible. | Correct the input; of a template, name an instance, such as `app@web.service`. Unmask a masked unit on the host with `systemctl unmask <unit>`. |
| `auth.forbidden` | The journal query or follow names one of Darkpanel's own services, whose logs need admin scope. | Ask an admin, or read another unit. |
| `not_found` | No unit of that name is loaded on the host. | Check the name with `services unit list`. |
| `lock.held` | Another change of a unit on this host has not ended; the message names it. | Try again when it has ended. |
| `core.deadline_exceeded` | A journal query found nothing in its 10 seconds. | Name a unit or a shorter time, and search again. |
| `core.stream_limit` | Eight journal followers already run on the host. | Close a journal panel or a `journal-follow` command. |
