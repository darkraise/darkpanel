# Metrics and alerts

Every host records its CPU, memory, swap, load, disk use per local
filesystem and network traffic per interface. The host's page shows them as
charts, and alert rules turn them into notifications. The alerts of
[monitors](modules/monitors.md), which watch websites, ports, certificates and
machines, stand on the Alerts page as well.

## Metrics

The `metrics` module samples each host every 15 seconds and keeps the last
hour in memory. The controller collects 1-minute averages once a minute, so a
short outage of either side fills in afterwards. It keeps minutes for 7 days
and hourly averages for 90 days.

Open a host and scroll to Metrics. Choose a range of 1 hour, 24 hours, 7, 30
or 90 days. Each chart lists the latest, lowest and highest value of every
series below it. A disk chart draws the 8 fullest of up to 16 filesystems, and
a network chart the 4 busiest interfaces; the text below says when more exist.
Disks are measured on ext, XFS, Btrfs, ZFS and VFAT; network drives, such as NFS
and SMB, are not. The percentage is that of `df`: 100 % means that an ordinary
user can write no more, although ext4 still keeps 5 % for root.
A stretch with no samples is drawn as a gap, never as zero.

The section says why a chart is empty or stale: the first samples are still
coming, the host is offline, the module is off on the host, or the controller
has had no new samples since a time and gives the reason, such as an agent
clock more than 2 minutes off.

The module is on for every host. Turn it off for one host with
`darkpanel module disable --host-id <id> --module-id metrics`.
`darkpanel metrics history get --host-id <id> --range 24h` prints the same
series.

## Alert rules

A rule watches one metric on every host or on a host group, and fires when the
condition holds for its whole duration:

| Metric | Compares |
|---|---|
| cpu, memory, swap | the percent in use |
| disk | the percent in use of each local filesystem; network drives are not measured |
| load | the 1-minute load per CPU |
| offline | fires when the host has no connection |

A container, such as an LXC guest, usually sees the load of the whole machine
around it, which its neighbours raise as well, and the rule divides that by the
container's own CPUs. Watch the CPU of such a host in place of its load.

Two rules exist from the start: "Host offline" (5 minutes, critical) and "Disk
almost full" (above 90 % for 10 minutes, warning). Edit or delete them like
any other.

A rule for offline hosts also speaks for the
[monitors](modules/monitors.md#alerts-and-messages) that such a host checks:
while it covers the host, no message says that they get no results. Without such
a rule one does after about 10 minutes.

Create a rule with New rule on the Alerts page, or:

```sh
darkpanel metrics alert create --name "CPU busy" --metric cpu --comparator ">" \
  --threshold 85 --duration-min 15 --severity warning --target "*"
```

An alert resolves once its condition has not held for 2 minutes in a row. A
rule needs every minute of its window, so collected history never fires an
alert for a condition that already ended. Offline rules wait until the
controller has run longer than their duration, so a controller restart raises
none.

A rule that you change, turn off or delete starts from nothing: its alerts leave
the list at once and no message says that they ended. One whose condition still
holds fires again after the rule's duration.

## The Alerts page

Alerts lists the firing alerts first, with severity, host, alert, value and
since, then the alerts resolved in the last 24 hours, where one about an
offline host says how long it was away, and for admins the rules, each with a
switch that turns it on or off. A member sees only the alerts of its own hosts.
Alerts reach a phone or a chat through [Notifications](notifications.md).
Without a channel that takes them they show only here, and a line above the
rules says how many rules that concerns.

The alerts of monitors stand in the same lists. They need no rule, because each
monitor has settings of its own.

- One about a monitor, such as "shop is down", leads to that monitor. Its value
  is the reason, and its host the one that the monitor belongs to, or a dash.
- One about a host that checks, such as "web-1 reaches no address on the
  internet", says how many monitors are checked from there and leads to them.

A member sees those of the monitors that belong to its hosts, and those about
its hosts.
