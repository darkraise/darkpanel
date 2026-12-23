# Security check

## Overview

The `baseline` module looks at each host once a day, and when you ask for it,
and lists what lets an attacker in or keeps a problem hidden: sign-in over SSH,
accounts, updates, the firewall and open ports, Docker, files that root runs
and kernel settings. Each finding says what was read, what is expected, why it
matters and what to do. A check that could not be made reads unknown, never
passed.

The agent reads the host and judges nothing; the controller holds the rules and
keeps the last report of each host. The module is on for every host, since it
only reads. It changes nothing on a host.

## Before you start

- Everyone who may read a host sees its report. **Check now** needs `operate` on
  the host. Only admins accept findings and see the commands that a report
  gives for a repair.
- A host whose agent is older than this module is not checked until you update
  its agent.

## Use it in the web UI

**Security** in the navigation lists the hosts you may read, the worst first.
The **Security** tab of a host shows its last report and **Check now**. A finding
opens with what was read and what to do, and leads to the page that repairs it.

An admin can accept a finding that is fine on this host, with a reason and, if
you like, a last day. It then no longer counts as open. It is open again when it
changes, when it becomes more severe, after its last day, or when an admin
withdraws the acceptance.

A check that finds something new that is critical or high, or an accepted
finding of that severity open again, sends one message. An open port or a
container that is back within a week is not new. Tick **New security findings**
in a [notification channel](../notifications.md) that does not receive every
event.

## Use it from the CLI

Commands reach the controller with an API token, which [Create the first
admin](../first-admin.md#next-an-api-token-for-the-cli) explains how to
create. Each command below is the generated command of one action, and the
[baseline API reference](../../api/baseline.md) lists its input and output.

| Action | Command | What it does | Asks you |
|---|---|---|---|
| `baseline.report.list` | `darkpanel baseline report list` | Lists what the last check of each host found. | Nothing; it only reads. |
| `baseline.report.get` | `darkpanel baseline report get` | Shows the last report of a host. | Nothing; it only reads. |
| `baseline.report.check` | `darkpanel baseline report check` | Checks a host now. | Nothing; it only reads. |
| `baseline.finding.accept` | `darkpanel baseline finding accept` | Accepts a finding. It takes the fingerprint and severity that the report shows, so that nobody accepts what they have not seen. | Nothing. Take it back with `darkpanel baseline finding reopen`. |
| `baseline.finding.reopen` | `darkpanel baseline finding reopen` | Withdraws the acceptance of a finding. | Nothing. Take it back with `darkpanel baseline finding accept`. |
| `baseline.host.facts` | `darkpanel baseline host facts` | Shows an admin what the agent reads, before the rules judge it. | Nothing; it only reads. |

```sh
darkpanel baseline report get --host-id <id>
darkpanel baseline report check --host-id <id>
darkpanel baseline finding accept --host-id <id> --check ssh.password \
  --fingerprint <fingerprint> --severity high --until 2027-06-30 --reason "Reached through the VPN only"
darkpanel baseline host facts --host web-1
```

## What it changes on the host

Nothing: it writes no file, installs no package and starts no service. The
reports are in the controller's database, and those of a host go when you delete
the host. Turning the module off on a host stops its checks and keeps its last
report and what was accepted.

Docker is a special case. After `systemctl stop docker.service`, systemd still
waits at Docker's socket and starts Docker again for the first program that asks
it something. The check does not ask a stopped Docker for its containers, but to
find out who reaches the host's ports Darkpanel does ask it. Stop
`docker.socket` as well when Docker has to stay off.

## When something goes wrong

| Code | What it means here | What you do |
|---|---|---|
| `baseline.not_running` | The controller is starting or restoring a backup, so it checks no host. | Try again in a minute. |
| `baseline.finding_changed` | The finding has changed since you opened it. | Read the report again before you accept it. |
| `module.unavailable` | The host is not checked: the module is turned off there, its agent is too old, or the host is not enrolled or is revoked. The message says which. | Turn the module on, or update the agent. |
| `not_found` | You may not read a host of that id, or its report has no such finding. | Look for the finding in `darkpanel baseline report get`. |
| `request.invalid_input` | An input is invalid, such as an empty reason or a last day that has passed. | Read the message and correct the input. |
