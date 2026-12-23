# WireGuard networks

## Overview

[WireGuard](https://www.wireguard.com) is an encrypted tunnel that is part of
the Linux kernel. The `wireguard` module makes private networks of it between
your hosts. A network has a name and an address range. Each of its hosts gets an
address of that range and a direct, encrypted connection to every other host. A
phone or laptop can join a network too, and then reaches the hosts you attach it
to.

The controller keeps which hosts and devices belong to a network and brings each
host in line with that: at once when the host is connected, otherwise when it
comes back. The connections themselves do not need the controller and go on
while it is away.

The agent sets the interfaces up itself, so the host needs no package. It leaves
a WireGuard interface that you made yourself alone.

There is no page for networks yet. An admin makes and changes them on the command
line, where the hosts are given by the ids that `darkpanel host list` shows:

```sh
echo '{"name": "office", "hosts": [{"hostId": "ID"}, {"hostId": "ID"}]}' |
  darkpanel wireguard network create --input -
darkpanel wireguard network get --network office
```

The module is on for every host, and it changes nothing there until the host is
in a network.

## What it changes on the host

A host in the network `office` has:

| What | What it is for |
|---|---|
| The interface `wg-office` | The host's end of the network. |
| `/var/lib/darkpanel/agent/wireguard/office.json` | The host's record of the network, from which the interface is made. The private key in it is sealed with the agent's key and never leaves the host. |
| `/var/lib/darkpanel/agent/wireguard/office.seen.json` | Where the others were when the interface was last taken down, so that they are found again at once. It is there only until the interface is back. |
| `/etc/systemd/system/darkpanel-wg-office.service` | Brings the interface up at boot, before Docker and the agent, and takes it down at a stop. |
| Firewall rules named `WireGuard office` | Let the others in to the host's UDP port, and hosts or devices in to every port where the network says so. One that you delete on the Firewall page stays deleted. |

A host that is in no network has none of these.

Only Docker and the agent wait for the interface at boot. Anything else that
needs it from the start, such as a service that listens on the host's address in
the network or a mount that goes through it, has to be told to: give the service
`After=darkpanel-wg-office.service`, or the line in `/etc/fstab` the option
`x-systemd.after=darkpanel-wg-office.service`.
