# Security check

## Overview

The `baseline` module looks at each host once a day, and when you ask for it,
and lists what lets an attacker in or keeps a problem hidden. Each finding says
what was read, what is expected, why it matters and what to do, and leads to
the page that repairs it. The web UI calls the module **Security**.

The agent reads the host and judges nothing; the controller holds the rules and
keeps the last report of each host. The module is on for every host, since it
only reads. It changes nothing on a host.

The rules are 43 checks:

| Group | Checks |
|---|---|
| SSH | Root sign-in with a password, Password sign-in over SSH, Brake on password guessing, Old SSH encryption, Weak SSH keys, Risky SSH options |
| Accounts | Accounts without a password, Second root accounts, Old password storage, Root without a password |
| Updates | End of support, Security updates, Automatic security updates, Restart due, Unsigned package sources, Package lists, Packages without support, Updates of other vendors |
| Firewall and ports | Firewall, Services that often have no login, Internal services open to everybody, Open ports without a rule |
| Docker | Docker's API on the network, Containers with Docker's socket, Containers with the host's rights |
| Files and services | Files that root runs, Password and key files, Programs that start as root, Old unencrypted services, AppArmor, Clock |
| Kernel | Forwarding without rules, Random memory layout, Kernel programs of ordinary users, Traps in shared folders, Memory dumps of root's programs, Route changes from neighbours, Check of sender addresses, Floods of half-open connections, Kernel messages for everybody, Reading other programs' memory, Kernel addresses, User namespaces |

A check has a finding for each account, port, container, file or setting that
fails it, and each finding is critical, high, medium or low. A check without a
finding passed, or it does not apply to the host, such as those of Docker where
Docker does not run. On a host that is a container, the checks of the kernel do
not apply, since it is that of the machine around it; those of the network
settings do, because a container has its own. One that could not be made, or only in part, reads unknown
and says why. Unknown never counts as passed. What sshd, Docker, apt or dpkg said when it refused to answer can
quote its files, so it is in the agent's log (`journalctl -u darkpanel-agent`) and not in the report.

There is no score. Hosts are not comparable, and accepting findings would raise
it.

### When a host is checked

A host is checked for the first time as soon as its agent is connected, and
then once a day at a time of its own. A time that passed while the controller
was down is made up. Four hosts are checked at the same time, and a check takes
4 minutes at most.

When a check fails as a whole, the last report stays and says so, and the next
try comes an hour later. A host that is offline is checked as soon as it is
connected. A restart of the controller cuts a check off and leaves nothing of
it: a daily one is made up, and one that you asked for has to be started again.

A report older than 48 hours is marked **Old report** and never says that nothing
is open. On the tab of a host, the number of critical or high findings stands in
its place while any is open.

### How long something may wait

| What | When it counts |
|---|---|
| A security update that waits | Low at once, medium after 2 days, high after 7 days. |
| A security update that waited when Darkpanel first looked | Like one that has waited for 2 days, or for 7 where automatic updates do not run, because nobody knows its age. |
| Automatic security updates | When no run ended well for their interval and 2 days more. |
| Package lists | Medium when they are more than 3 days old, high when the list of the security archive is more than 7 days old by its own date. On the first day after a start, lists from before it are medium: a new host begins with those of its image, and apt reads them once a day. |
| A restart that is due | Medium at once, high after 14 days. |
| An update of another vendor, such as Docker | Medium 30 days after Darkpanel first saw it. |
| The end of a release | Low in the 180 days before its last day, critical after it. |

## Before you start

- **Roles.** Everyone who may read a host sees its report, and for an accepted
  finding the reason and who accepted it. **Check now** needs `operate` on the
  host. Only admins accept findings and see the commands that a report gives for
  a repair.
- **Older agents.** A host whose agent is older than this module is not checked
  until you update its agent.
- **Accept what is fine.** Some findings are right for a host, see [Known false
  alarms](#known-false-alarms). Accept them with a reason, so that the next new
  one stands out.

## Use it in the web UI

**Security** in the navigation lists the hosts you may read, the worst first.
The **Security** tab of a host shows its last report: the open findings, those
that were accepted, and the checks that are unknown, passed or do not apply.
**Check now** checks the host at once, or as soon as the checks of other hosts
leave room.

A finding opens with what was read, what is expected, why it matters and what to
do. A button leads to the page that repairs it; where no page does, an admin
sees the commands. Its dates are those of UTC, which can be a day off from the
calendar of the host. After a repair the finding stays until the next check. One
that the last check could not look at again stays open for up to 7 days, marked
**Not confirmed**.

### Accept a finding

An admin can accept a finding with a reason and, if you like, a last day, from
tomorrow to five years ahead. It then no longer counts as open and sends no
message. It is open again:

- when what was found changes, such as a second account beside the one you
  accepted;
- when it becomes more severe;
- after its last day, which ends at midnight UTC;
- when an admin withdraws the acceptance.

The report then says which of these it was. An acceptance also holds when its
finding goes away and comes back; it is forgotten 90 days after the finding was
last seen.

### Messages

A check that finds something new that is critical or high sends one message to
your [notification channels](../notifications.md), and so does an accepted
finding of that severity that is open again. The message names the host and
counts the findings. It never says what they are, because it passes through
other services; the Security tab shows them. The first message about a host
counts every critical and high finding of its first check.

A finding that becomes critical or high is new as well. A container or an open
port that is back within 7 days is not, and neither is a finding that a check
could not look at for a while. A channel that does not receive every event needs
**New security findings** ticked.

## Use it from the CLI

Commands reach the controller with an API token, which [Create the first
admin](../first-admin.md#next-an-api-token-for-the-cli) explains how to
create. Each command below is the generated command of one action, and the
[baseline API reference](../../api/baseline.md) lists its input and output.

| Action | Command | Needs | What it does |
|---|---|---|---|
| `baseline.report.list` | `darkpanel baseline report list` | `read` | Lists what the last check of each host found. |
| `baseline.report.get` | `darkpanel baseline report get` | `read` on the host | Shows the last report of a host. |
| `baseline.report.check` | `darkpanel baseline report check` | `operate` on the host | Checks a host now. It answers at once; the report says when the check is done. |
| `baseline.finding.accept` | `darkpanel baseline finding accept` | `admin` | Accepts a finding, or changes the reason and the last day of one that is accepted. |
| `baseline.finding.reopen` | `darkpanel baseline finding reopen` | `admin` | Withdraws the acceptance of a finding. |
| `baseline.host.facts` | `darkpanel baseline host facts` | `admin` | Shows what the agent reads, before the rules judge it. |

```sh
darkpanel baseline report get --host-id <id>
darkpanel baseline report check --host-id <id>
darkpanel baseline finding accept --host-id <id> --check ssh.password \
  --fingerprint <fingerprint> --severity high --until 2027-06-30 --reason "Reached through the VPN only"
darkpanel baseline finding reopen --host-id <id> --check ssh.password
darkpanel baseline host facts --host web-1
```

`finding accept` takes the check, the object, the fingerprint and the severity
as the report shows them, so that nobody accepts what they have not seen. A
finding about the host as a whole has no object. Accepting and reopening take
each other back, and the audit log names who did either.

## What it changes on the host

Nothing: it writes no file, installs no package and starts no service. apt
renews its own cache under `/var/cache/apt` when it is asked for the waiting
updates, as it does for the page Updates. The reports are in the controller's
database, and those of a host go when you delete the host.

An admin turns the module off for a host with **Turn off Security** below its
**Security** tab, or with
`darkpanel module disable --host-id <id> --module-id baseline`. That stops its
checks and keeps its last report and what was accepted.

Docker is a special case. After `systemctl stop docker.service`, systemd still
waits at Docker's socket and starts Docker again for the first program that asks
it something. So the check asks a stopped Docker nothing, and what needs its
answer, such as the ports that containers publish, reads unknown. Other parts of
Darkpanel do ask it: the pages of Docker, and modules that follow what Docker
does, such as Firewall. Stop `docker.socket` as well when Docker has to stay off.

### What it reads

- The system and its version, how long it has run, and whether it is a
  container.
- sshd's settings, asked for a connection from the internet, and the type and
  length of its host keys.
- The accounts with their groups, whether each has a login shell and how its
  password is stored; type, length and fingerprint of the RSA and DSA keys that sign in
  to them; the sudo rules that allow every command as root.
- apt's sources and settings, the waiting updates, and whether the packages that
  the rules name are installed.
- The open ports with the program or container behind each, what the firewall
  lets in, and fail2ban's jails.
- The running containers with their images, mounts and rights.
- Who owns and who can change the files that root runs and those that hold
  passwords and keys.
- Which programs start as root whoever calls them. The search goes through
  `/usr`, `/etc`, `/opt`, `/srv`, `/tmp`, `/var/tmp` and `/dev/shm`, and three
  levels deep into `/home` and `/root`. It ends after 30 seconds, and the check
  then names the folders it did not finish.
- Kernel settings, AppArmor, and whether something sets the clock.

### What never leaves the host

- Password hashes: only the name of the method that made one is sent.
- The commands of sudo rules, and the arguments with which a unit starts its
  program, except the path of a script.
- Environment variables and commands of containers.
- The addresses of package sources, which can hold a password.
- SSH keys themselves, sshd's start options, and settings of sshd that hold free
  text.

The private host keys and the token of Ubuntu Pro are never opened.

## Known false alarms

Accept these where they fit, with the reason:

- **Programs that manage Docker**, such as Portainer, Traefik and Watchtower,
  need its socket.
- **A firewall of your provider** in front of the host is not seen, so a port
  that it closes reads as open.
- **A public name server or message broker** is there to be open.
- **Another tool that installs updates** makes Darkpanel miss the automatic
  ones.
- **Live patches** repair a running kernel, and the restart stays due.
- **A router** forwards on purpose.
- **Network boot** needs TFTP.
- **chrony without `rtcsync`** sets the clock and does not tell the kernel.

A fresh host has findings too. The firewall is one until UFW is on, security
updates that are newer than the image wait, and Debian lets programs read each
other's memory, which is low.

## What it does not see

A check that passes says what it looked at. It cannot tell you about:

- what a script or a line of a cron file starts in turn;
- programs that start as root in other folders, such as `/var/www`, deeper in a
  home, or on a disk that is mounted below one of the folders it searches;
- sudo rules that come from LDAP;
- the settings of a second SSH server;
- a firewall of your provider in front of the host;
- addresses that a router forwards. A host that has only private addresses does
  not know who gets as far as it, so its open ports count one step less and read
  "to everyone who can reach this host";
- files on network drives, and files inside images and containers;
- known holes in a version of a program. Debian and Ubuntu repair old versions,
  so the check goes by the updates that wait;
- a host that lies. A report is the host's own word, and whoever is root there
  can make it look healthy.

It proves no compliance with CIS, STIG or another standard.

## When something goes wrong

| Code | What it means here | What you do |
|---|---|---|
| `baseline.not_running` | The controller is starting or restoring a backup, so it checks no host. | Try again in a minute. |
| `baseline.finding_changed` | The finding has changed since you opened it. | Read the report again before you accept it. |
| `module.unavailable` | The host is not checked: the module is turned off there, its agent is too old, or the host is not enrolled or is revoked. The message says which. | Turn the module on, or update the agent. |
| `not_found` | You may not read a host of that id, or its report has no such finding. | Look for the finding in `darkpanel baseline report get`. |
| `request.invalid_input` | An input is invalid, such as an empty reason or a last day that has passed. | Read the message and correct the input. |
