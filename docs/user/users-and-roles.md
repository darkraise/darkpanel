# Users and roles

Darkpanel has two roles. An admin can do everything on every host and change
the panel's own settings. A member sees and acts only on the hosts its grants
name. This page explains how to give someone access; the commands themselves
are listed in [Administer Darkpanel](administration.md#users).

## Roles and grants

A member's grants each give one of two roles on a target:

- `viewer` lets the member read the hosts: their pages, changes, audit
  entries, rollouts, alerts and metrics. What some changes recorded is shown to
  admins only: where backups go, what a monitor checks, a DNS record, the users
  and devices of a Headscale server, the hosts and devices of a WireGuard
  network, and the registry sign-ins of a host. A viewer also reads the
  logs of the hosts' containers and services, except those of Darkpanel's own
  services. An application may write passwords or data there, and PostgreSQL
  logs statements that failed, so make a viewer only of who may read them.
- `operator` adds the everyday changes on the hosts, such as firewall rules,
  packages, services and containers. It can also:
  - run a [backup plan](modules/backups.md);
  - start, stop, restart and update a [database instance](modules/databases.md);
  - fetch, deploy and update a [stack](modules/stacks.md);
  - check for image updates;
  - check a [monitor](modules/monitors.md) before its time;
  - check the [security of a host](modules/baseline.md) before its time;
  - update a [Compose project](modules/docker.md).

Every other change to backups, databases, stacks and Compose projects needs an
admin: to create, change or delete them, to restore a backup, and to turn on
automatic updates. The same holds for a host's own [users](modules/users.md)
and [jobs](modules/jobs.md), for stored secrets, for
[registry sign-ins](modules/docker.md#registry-sign-ins),
[monitors](modules/monitors.md), [DNS records](modules/cloudflare.md#dns-records),
[Headscale servers](modules/headscale.md) and
[WireGuard networks](modules/wireguard.md), and to accept a finding of the
security check. The [API reference](../api/README.md) names the scope of every
action: `read` is what a viewer has, and `operate` what an operator has.

The target is a host group, or `*` for every host, including hosts enrolled
later. When several grants cover a host, the highest role applies. On the
controller's own host a member is never more than a viewer, because that host
holds the panel's database and keys. Its pages say so to members. With one host
alone, the role `operator` therefore gives no more than `viewer`.

A member whose grants cover no host yet can sign in, but reads "No hosts yet"
on the pages about hosts, and the command line says "you have access to no host
yet; an admin can give it". Give such a member the host group it needs, not all
hosts.

In the audit log and on the page of a change a member reads its own name and
the names of its own API tokens. Another person is "another user", because only
admins see who the users are. A token that is not in its list, also one of its
own that expired or was revoked more than 30 days ago, is "an API token".

A host that no grant covers does not exist for the member: Darkpanel answers
"not found", as it does for a host id that is not there, so a member cannot
learn other hosts' names or ids. Fleet-wide pages, such as Network and the
admin settings, are hidden from members.

When something is refused or fails, everybody who may see it reads why. Only
the words of some programs, such as those of a database engine, can quote data
or a password. Admins read them; everybody else reads what kind of failure it
was, and asks an admin for the rest.

Grant changes apply to the member's next request, and an open live view ends
within 30 seconds once its host is no longer visible.

## Host groups

A host group is a named set of hosts. Grants, alert rules and notification
channels target groups, so you name a set once and use it everywhere. A host
can sit in several groups. Create groups on the Host groups page under
Settings, or with `darkpanel group create --name <name>`. A group that a grant,
an alert rule or a channel still names cannot be deleted; the refusal lists
each one.

## Invite a user

1. Open Settings, then Users, and press Invite user.
2. Enter a username and choose Member or Admin. For a member, tick the groups
   it may use and a role for each, or choose a role on all hosts.
3. Optionally enter the email an OIDC sign-in should match and the tailnet
   login a Tailscale sign-in should match ([Sign-in methods](sign-in.md)).
4. Review the plan and apply it. For an admin, type the username to confirm.
   Darkpanel shows the enrollment link once, with the date it expires, 72 hours
   later. Copy it and send it to the user. The link starts with the address you
   opened the panel at. One at `127.0.0.1` or `localhost` opens only on a
   computer with an [SSH tunnel](install.md#reach-the-web-interface) to the same
   port: for anyone else, put an address that they can reach in its place, such
   as one from [Panel exposure](modules/panel.md) or Tailscale.

The user opens the link, sets a password, scans the authenticator QR code and
enters a code, and is then signed in. A used or expired link says "This link
has expired. Ask an admin for a new one." When the page is loaded again before the
setup has ended, it shows a new QR code, and an entry made from the earlier one no
longer works. Use New enrollment link on the user's
row menu for a new one; the old link stops working. The row menu also offers
New enrollment link for an active user without a password of its own, such as
one that only Tailscale sign-in activated before remembered devices.

An invited user always enrolls through the link: Tailscale sign-in never
activates an invite.

From the CLI, `darkpanel user invite --username <name> --role member` invites
a user. With `--role admin` it asks you to type the username, or takes
`--confirmation <name>`.
Give its grants in the `--input` JSON:

```json
{"username": "noor", "role": "member", "grants": [{"role": "operator", "target": "<group id>"}]}
```

## Change a user's access

The row menu on the Users page changes a user's role, access and sign-in
links, and disables or enables the user. A disabled user cannot sign in by
any method, and its sessions and API tokens stop working until it is enabled
again. Darkpanel refuses to demote, disable or delete the last active admin.

To delete the account of somebody who left, disable it, and then run
`sudo darkpanel user delete --username <name>` on the controller's host. The web
page cannot do it, and it cannot be undone. An invite that nobody used yet is
cancelled in the row menu instead.

Remembered devices in the row menu lists the devices the user's Continue as
remembers, and Forget makes a device ask for the code again
([Remembered devices](sign-in.md#remembered-devices)). Changing the user's
tailnet login forgets all of them.

## API tokens of a member

A member creates its own API tokens on the API tokens page, with the `read` or
`operate` scope. A token never does more than its user: a member's `operate`
token can read, but not change, a host the member only views, and it loses
access as soon as its user does. Such a change is refused with "you need the
role operator on this host": ask an admin for the role, not for another token.
