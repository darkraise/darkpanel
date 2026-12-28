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

What a network does not do:

- **Pass packets on.** Two hosts are connected when one of them can reach the
  other directly. No host relays between two others, gives internet access, or
  leads to the networks behind it, those of its containers included. A host
  drops what a device or another host sends it for somebody else, even when it
  forwards packets for others. [Tailscale](tailscale.md) does all three.
- **Give names.** Hosts and devices reach a host at its address in the network.
- **Change its name or range.** Make a second network beside the first and move
  the hosts one by one.
- **Carry IPv6 inside.** Between two hosts the encrypted packets travel over
  IPv4 or IPv6.
- **Send alerts.** [Watch a host](#watch-a-host) says how to get one.

### Where the others reach a host

Each host of a network has one address at which the others look for it, or none.
It is enough when one of two hosts can reach the other. Darkpanel proposes the
address that fits best, and you can choose another one:

| Address | What it needs |
|---|---|
| Its own address, on one of its interfaces | A firewall that your provider has in front of the host must let the UDP port in. Darkpanel opens the port in the host's own firewall. |
| An address in a private network | The others are in that network too, such as servers in one data centre or behind one router. |
| Its router's or provider's address | The router or provider passes the UDP port on to this host. A provider that translates one public address to one server does so already. A router at home needs a port forward. |
| None | Nothing. The host connects to every host that has an address, but two hosts without one are never connected to each other. |

A host whose address changes sends a packet within 25 seconds, and every host
that it reaches answers to the new place. The page of the network then offers
the new address, so that whoever looks for the host first finds it as well.

### What is open inside a network

Two settings say what comes in through a network:

- **Hosts may reach every port of each other** is on in a new network.
- **Devices may reach every port of their hosts** is off in a new network.

Where a setting is off, only the ports that are open to everyone can be reached.
Some hosts let in more or less than the setting says. The page of the network
names each of them as an exception:

- A host whose firewall is off, or is none that Darkpanel manages, lets in
  whatever it lets in from anywhere else.
- Published container ports do not follow the settings. With the firewall's
  [Docker integration](firewall.md#docker-integration) on, its private sources
  decide, and by default these are all private addresses, those of your networks
  too. With it off, Docker lets everybody in. Where Docker keeps its rules in
  nftables, [UFW's default for routed
  traffic](firewall.md#ufws-default-for-routed-traffic) decides then.
- Rules of your own count as well.

Turning a setting off does not end a connection that stands.

The lower half of a range is for hosts and the upper half for devices, so one
firewall rule of your own can name either. To let the devices of the network
`office` with the range `10.83.7.0/24` in to one port only, leave the setting
off and allow that port on the interface `wg-office` from `10.83.7.128/25`.

### Limits

| What | At most |
|---|---|
| Networks | 20, and 8 on one host |
| Hosts in a network | 64 |
| Devices in a network | 100 |
| Hosts that one device reaches | 8 |

A `/24` has room for that. A `/27` holds 14 hosts and 14 devices.

## Before you start

- **Roles.** Only admins see and change networks, and an API token needs the
  scope `admin`. Whoever may read a host sees the firewall rules of its networks
  there, with their names and ranges, and an operator can delete these rules.
- **The hosts.** A host is enrolled and online, and its agent is up to date,
  when you add it. Its kernel needs WireGuard, which the kernels of all
  supported systems have.
- **Containers.** A host that is itself a container uses the kernel of the
  machine it runs on. WireGuard has to be loaded there: run `modprobe wireguard`
  on that machine and add `wireguard` to a file in its `/etc/modules-load.d`.
- **The host's own firewall.** Darkpanel opens the UDP port in UFW. Where UFW is
  missing, or set up in a way that Darkpanel cannot change, open the port
  yourself.
- **A provider's firewall.** Darkpanel cannot see or change one. Let UDP port
  51820 in there for every host that has an address, or the port that the
  network's page shows for the host.
- **A router at home.** Forward the UDP port to the host. Without a port forward
  choose "Nowhere: it only connects to others". Two hosts behind the same router
  reach each other at their private addresses.
- **Tailscale addresses.** They are refused as the address of a host, because
  their packets are too small for a second tunnel.
- **The way to the controller.** Let agents connect to the controller outside of
  the networks. [Agents that come through a
  network](#agents-that-come-through-a-network) says why.

## Use it in the web UI

**WireGuard** in the navigation lists the networks with their range, how many of
the connections between their hosts stand, and their state. Each host has a
**WireGuard** tab too. It shows the host's part in its networks and asks the
host what else it has:

- **Not part of a network here** lists networks that Darkpanel made and this
  controller does not know, such as those of another controller. **Remove**
  takes one off the host.
- **Other interfaces** lists the WireGuard interfaces that were made outside
  Darkpanel. It leaves them alone.

An admin turns the module off for a host with **Turn off WireGuard** below this
tab, or with `darkpanel module disable --host-id <id> --module-id wireguard`.
The host's networks go on as they are, and changes to them wait until the module
is on again.

### Networks

**Create network** asks for a name and the hosts. It asks every host first, for
10 seconds at most, and says below a host why it cannot join. For each host that
you tick, **Reached at** offers the addresses that Darkpanel found. Darkpanel
picks a free address range and the UDP port; tick **Choose the address range or
the port** to name them yourself. On a host where the port is taken, the network
uses the next free one.

The review names every host with its address, each firewall rule, and what may
surprise you: a firewall that is off, a host that runs Docker, and two hosts
that cannot reach each other. After **Apply** the page of the network opens, and
the hosts turn from "Setting up" to "Up to date" one by one.

Above the tables that page lists what needs a step, each with the button for it.
**Settings** changes the two settings of [what is
open](#what-is-open-inside-a-network) and the MTU, the largest packet inside the
tunnels. Darkpanel sets it to 80 less than the smallest MTU of the interfaces
that the hosts reach each other through, 1420 at most, and lowers it when a host
joins that needs less.

**Delete network** asks for the name, which is free again at once. Each host
then takes its interface down, one that is offline when it is back. Until it has
done so it stands under **Still to be removed** in the list of networks.

### Hosts

**Add host** offers the hosts that are online and not in the network. The menu
of a host has:

- **Change address**, for [where the others reach
  it](#where-the-others-reach-a-host). Devices that reach this host need the new
  address too, and the review names them.
- **Try again**, which tells the host its part again now. It ends the wait after
  a refusal, puts back the firewall rules that somebody deleted, and accepts the
  key that the host uses. The entry is there only when one of these is to be
  done.
- **Remove**, which takes the host out of the network. Devices that have no
  other host go with it.

Choose the name of a host to see its connections: to whom, since when, where the
other end is, and why one does not stand.

### Devices

1. Choose **Add device**, give the device a name and tick the hosts it reaches.
   A host needs an address for that. One with a private address is reached only
   from inside its network.
2. Review the change and apply it. The configuration of the device appears, with
   its private key. **It is shown once**, and Darkpanel keeps no copy.
3. Take it to the device:
   - On a phone or tablet, add a tunnel in the WireGuard app and scan the QR
     code.
   - On Windows and macOS, choose **Download** and import the file in the
     WireGuard app.
   - On Linux, install `wireguard-tools`, save the text as
     `/etc/wireguard/office.conf` so that only root can read it, and run
     `sudo wg-quick up office`.
4. Turn the tunnel on and open something on one of the hosts. The page says
   "Connected" about a minute later.

When the page says that the configuration did not arrive, the connection to the
controller broke after the device was added. Remove the device and add it again.

The device reaches its hosts at their addresses in the network. Nothing else
goes through the tunnel. A phone keeps one VPN on at a time, so attach it to all
hosts it needs in one network, and turn Tailscale off while you use it.

A device keeps the hosts it was added with. To give it another one, remove it
and add it again. When a host got a new key or address, the menu of the device
has **What to change** with the value to copy.

If you would rather keep the private key on the device, make the pair there,
tick **The device made its own key** and enter its public key. The configuration
then leaves the place of the private key for you to fill in.

**Remove** cuts the device off within seconds at every host that is online. The
undo of that change lets it in again with the configuration it has.

### Watch a host

Darkpanel sends no message when two hosts lose each other. To be told, add a
[monitor](monitors.md) of the kind `ping` for the host's address in the network,
and let another host of the network check it. A change that fails on a host
sends the [notification](../notifications.md) of a failed change. One that the
host refuses beforehand only shows on the page.

## Use it from the CLI

Commands reach the controller with an API token, which [Create the first
admin](../first-admin.md#next-an-api-token-for-the-cli) explains how to create.
Each action below has a generated command, and the [WireGuard API
reference](../../api/wireguard.md) lists its input and output. Every one needs
the scope `admin`.

| Action | Command | Class | What it does | To take it back |
|---|---|---|---|---|
| `wireguard.network.create` | `darkpanel wireguard network create` | Compensable | Makes a network between up to 64 hosts. | `network delete` |
| `wireguard.network.update` | `darkpanel wireguard network update` | Compensable | Changes what hosts and devices may reach, or the MTU. | `change undo` |
| `wireguard.network.delete` | `darkpanel wireguard network delete` | Irreversible | Deletes a network with its devices, after you typed its name. | It cannot be undone. |
| `wireguard.network.list` | `darkpanel wireguard network list` | Read | Lists the networks with their states, and what hosts still have to take down. | |
| `wireguard.network.get` | `darkpanel wireguard network get` | Read | Shows a network with its hosts, its devices and their connections. | |
| `wireguard.host.add` | `darkpanel wireguard host add` | Compensable | Adds a host to a network. | `host remove` |
| `wireguard.host.update` | `darkpanel wireguard host update` | Compensable | Changes where the others reach a host. | `change undo` |
| `wireguard.host.remove` | `darkpanel wireguard host remove` | Compensable | Takes a host out of a network, and the devices with it that have no other host. | `host add`, without these devices |
| `wireguard.host.sync` | `darkpanel wireguard host sync` | Compensable | Tells a host its part again now, as **Try again** does. | It cannot be undone. |
| `wireguard.host.clear` | `darkpanel wireguard host clear` | Compensable | Takes a network off a host that is no part of it here. It takes the id of the network, which `host get` shows. | It cannot be undone. |
| `wireguard.host.list` | `darkpanel wireguard host list` | Read | Asks the hosts whether they can join a network, and where the others may reach them. | |
| `wireguard.host.get` | `darkpanel wireguard host get` | Read | Shows the networks of a host, and the WireGuard interfaces it has beside them. | |
| `wireguard.device.add` | `darkpanel wireguard device add` | Compensable | Adds a device. The answer holds its configuration, once. | `device remove` |
| `wireguard.device.remove` | `darkpanel wireguard device remove` | Compensable | Takes a device out of a network. | `change undo` |
| `wireguard.host.check` | `darkpanel wireguard host check` | Read | The host says whether it can join a network. The controller asks this for a plan. | |
| `wireguard.host.status` | `darkpanel wireguard host status` | Read | The host says what it holds of its networks. The controller asks this every minute. | |
| `wireguard.interface.apply` | `darkpanel wireguard interface apply` | Compensable | The host sets its part of a network up. The controller sends this. | |
| `wireguard.interface.remove` | `darkpanel wireguard interface remove` | Compensable | The host takes a network down. The controller sends this. | |

The last four run on the host and take `--host <id or name>`, or `--local` as
root on the host itself, which works without the controller. Leave the last two
to the controller: it puts right within a minute what you change with them. The
others run on the controller and name a host with `--host-id`, as
`darkpanel host list` shows it.

```sh
darkpanel wireguard network create --input office.json
darkpanel wireguard network get --network office
darkpanel wireguard host list --network office
darkpanel wireguard host add --network office --host-id <host-id> --endpoint 203.0.113.7
darkpanel wireguard network update --network office --hosts-open=false
darkpanel wireguard device add --network office --name phone --hosts <host-id> --json
sudo darkpanel wireguard host status --local
```

The hosts of a new network are a list of objects, which has no flag. Give them
in a JSON document with `--input`, or with `--input -` on standard input.
`office.json` holds for instance:

```json
{"name": "office", "hosts": [{"hostId": "ID", "endpoint": "203.0.113.7"}, {"hostId": "ID", "endpoint": "none"}]}
```

With `--json`, `device add` answers the configuration in `output.config`.
Without it, the command prints the configuration in one line, with its line
breaks escaped.

| Setting | Default | Allowed |
|---|---|---|
| `name` of a network | none; it is required | 1 to 12 lower-case letters, digits and hyphens, starting with a letter and not ending with a hyphen |
| `range` | a `/24` that none of its hosts and no other network uses | a private IPv4 network from `/22` to `/27` |
| `port` | the lowest from 51820 that no other network uses | 1024 to 65535 |
| `hostsOpen`, `devicesOpen` | on, off | on or off |
| `mtu` | 80 less than the smallest MTU of the interfaces between the hosts | 1280 to 1420 |
| `endpoint` of a host | the first address that `host list` offers | `none`, or a public or private IP address with or without a port, such as `203.0.113.7:51820` or `[2001:db8::7]:51820`. No name, and no address inside a network. |
| `name` of a device | none; it is required | up to 31 lower-case letters, digits and hyphens, starting with a letter or digit |
| `hosts` of a device | none; it is required | the ids of 1 to 8 hosts of the network that have an address |
| `publicKey` | Darkpanel makes a pair | the 44 characters of the public key that the device made |

`change undo` stands for `darkpanel change undo <id>` with the id of the change.
After `network update` and `host update` it puts the former values back, unless
they were changed again since. After `device remove` it is refused when another
device got the name, address or key. The other changes are taken back by the
action that the table names.

## What it changes on the host

A host in the network `office` has:

| What | What it is for |
|---|---|
| The interface `wg-office` | The host's end of the network. |
| `/var/lib/darkpanel/agent/wireguard/office.json` | The host's record of the network, from which the interface is made. The private key in it is sealed with the agent's key and never leaves the host. |
| `/var/lib/darkpanel/agent/wireguard/office.seen.json` | Where the others were when the interface was last taken down, so that they are found again at once. It is there only until the interface is back. |
| `/etc/systemd/system/darkpanel-wg-office.service` | Brings the interface up at boot, before Docker and the agent, and takes it down at a stop. When it cannot, because something has the port for instance, it tries again every 20 seconds. |
| Up to three firewall rules named `WireGuard office` | See below. |
| A rule for `wg-office` in the `raw` table of iptables | Drops what comes out of the tunnel for anybody but this host. The unit sets it and takes it away. On a host without iptables there is none. When something has emptied the table, `sudo systemctl restart darkpanel-wg-office` brings it back. |

A host that is in no network has none of these. The module is on for every host,
and it changes nothing there until the host is in a network.

| Firewall rule | On which hosts |
|---|---|
| Allows the UDP port from everywhere | Those that have an address |
| Allows every port on `wg-office` from the lower half of the range | All, while hosts may reach every port of each other |
| Allows every port on `wg-office` from the upper half | Those with a device, while devices may reach every port of their hosts |

These rules take effect without waiting for a confirmation, because nobody is
there to give one when a host comes back at night. The [lockout
guard](firewall.md#the-lockout-guard) checks them as usual, and Darkpanel never
overrides it here. A rule that you delete on the Firewall page stays deleted:
the page of the network says so and offers to put it back. It says the same of a
rule that is there for IPv4 or IPv6 alone, as after you turned IPv6 on in UFW.
One that you change is replaced by the right one. A rule of yours that allows
the same is left alone, and stays when the network goes.

An interface that somebody changes or deletes by hand is put right within a
minute. When that keeps happening it is put right once an hour, and then less
and less often, down to once a day. The page then says that something on the host
undoes what Darkpanel sets up there, and when the next try is.

Only Docker and the agent wait for the interface at boot. So a container can
publish a port on the host's address in the network alone, such as
`10.83.7.1:5432:5432`. Anything else that needs the interface from the start,
such as a service that listens on this address or a mount that goes through it,
has to be told to: give the service `After=darkpanel-wg-office.service`, or the
line in `/etc/fstab` the option `x-systemd.after=darkpanel-wg-office.service`.

### Keys, and what happens to a host

A host makes its own private key, and only the public half leaves it. What
becomes of its networks and keys:

| What happens to the host | What follows |
|---|---|
| It is offline | The others go on. When it is back it is brought up to date within a minute. Until then it lets in the hosts and devices that were removed meanwhile. |
| It is revoked | The others drop it within a minute. It keeps its place, its address and its devices in the network. On the host itself the interface stays until Darkpanel is uninstalled there. |
| It is enrolled again, because it was revoked or rebuilt | It gets a new key and its old address in the network, and the others learn the key. The old key is never accepted again, nor is any other that it used before. Its devices need the new one, which **What to change** gives. |
| Its record is deleted | It leaves its networks, and the devices with it that have no other host. |
| Its disk is put back to an older image | It is brought up to date. If its key was replaced since, it makes a new one. |
| Its disk is copied to another machine | Enroll the copy as a host of its own. It then loses the networks of the original, and does not bring them up at a restart. Until you do, the copy runs as the original, and the two take each other's packets. |
| The module is turned off on it | Its networks go on as they are. Changes wait until it is on again, the removal of a host or a device too. |
| Darkpanel is uninstalled on it | Interface, unit, record and key go, and the firewall rules unless you choose to [keep them](../uninstall.md#module-options). With `--keep-data` the record stays, and the networks come back with the next installation. Connect to the host's own address for it: a session through the network ends in the middle. |

The key of the controller's own host stays when you run
`darkpanel host enroll-local`.

#### After a restore of the controller

After the controller is [restored from a
backup](../administration.md#backup-and-restore), the networks are again as they
were in the backup. Every host is brought in line with that within a minute after
the quarantine is released, and `quarantine list` reminds you of it before:

- **A device that was added since is cut off.** Add it again with the same
  hosts: tick **The device made its own key** and enter the public key that the
  WireGuard app shows. Nothing has to be changed on the device then. When you use
  the panel through such a device, have another way to it before the release.
- **A host that was added since drops out.** Add it again. It need not be removed
  first, and it keeps its key.
- **A host or device that was removed since is let in again,** a lost phone too.
  Look at the hosts and devices of each network and remove them once more.
- **A network that was made since stays on its hosts.** Their **WireGuard** tab
  lists it under **Not part of a network here**.
- **A host that has another key than the backup says** reads "Uses another key"
  for a day at most, and is then accepted. **Try again** accepts it now.

Add several hosts or devices in the order in which they were added the first
time: each then gets the address that it had. The address that the app of a
device shows tells the order: the lowest comes first.

## When something goes wrong

The page of a network says when it was read. The controller asks each host once
a minute.

### A host is not up to date

| State | What it means | What to do |
|---|---|---|
| Setting up | It has not taken the last change yet. | Wait some seconds. When the page says that something on the host undoes what Darkpanel sets up, find out what: a script, another tool that keeps the interfaces, or somebody. |
| Offline | Its agent is not connected. Its connections may still work. | Start the host or its agent. Changes reach it when it is back. |
| No answer | Its agent is connected, but for three minutes it has not said what it holds. The page gives the reason. Its connections may still work. | Look into the log of the agent on the host with `journalctl -u darkpanel-agent`. Restart the agent when it hangs. |
| Update its agent | The agent does not know WireGuard networks, or the controller does not support its version any more. | [Update](../administration.md#updates-and-rollouts) the host. |
| Turned off on this host | The module is off there. | Turn it on in the host's **WireGuard** tab. |
| Revoked | The others have dropped it. | [Enroll it again](../install.md#add-a-host), or remove it. |
| Refused | It did not take the change, or did not answer it within a minute. The page shows the reason and the next try, which is after an hour, then after two, and so on up to a day. | Remove the cause, then choose **Try again**. |
| Firewall refused | Its firewall did not take a rule, or did not give one up. Mostly the lockout guard found that a session would be cut off. | Read the reason, and change the rules on its Firewall page. Then choose **Try again**. |
| Uses another key | It uses a key that nobody asked for. After a day it is accepted, or it must not be used at all, and the page says which. | Choose **Try again** when you know why, as after a restore of the controller. Otherwise look at the host: somebody may have changed it. |

A host cannot join the network `office` while it has an interface `wg-office`
that is not part of it: one that somebody made by hand, or that of another
controller, which the host's **WireGuard** tab lists. Remove that one first.

### Two hosts are not connected

The connections of a host give the reason:

| Reason | What to do |
|---|---|
| "The firewall of web-2 does not let 51820/udp in" | Choose **Put it back** when the rule was deleted. Otherwise a rule of yours denies it: change that one. |
| "Nothing from web-1 arrives at web-2" | Let the port in at the firewall of web-2's provider, or forward it at its router. Then check the address of web-2. |
| "web-2 hears web-1, but its answers do not arrive" | Look for a firewall in front of web-1 that holds back UDP. |
| "10.0.0.5 is a private address of web-2" | web-1 is not in that network. Give web-2 an address that web-1 can reach. |
| "web-1 has no IPv6, and web-2 is reached at an IPv6 address" | Give web-2 an IPv4 address, or give web-1 an address. |
| "Neither host has an address the other can reach" | Give one of them an address, or use Tailscale, which can relay. |

Where the reason is that a host is offline or has not taken a change, see above.
A network of which no two hosts can reach each other reads "No connection
possible". When two hosts are connected but large transfers stall, a network
between them takes smaller packets than their interfaces say. Lower the MTU in
**Settings**.

### A device does not connect

"Last seen 3 h ago" is no fault: a device that sleeps sends nothing.

| State | What to do |
|---|---|
| Never connected | Turn the tunnel on and open something on one of its hosts. Then see to the UDP port, as between two hosts. A host with a private address is reached only from inside its network. |
| Needs a new key, needs a new address | Copy the value from **What to change** into the configuration on the device. |
| Cannot connect | The line below names the host, which is offline or whose firewall does not let the UDP port in. |

### A lost phone

Remove the device. Nothing has to be done on the phone: its key opens nothing
any more. The device stays in the table as "Removed" while a host still lets it
in, because that host cannot be told. The line below it names the host:

- **It is offline, or its agent does not answer or is too old.** When you still
  reach it in another way, such as SSH or the console of its provider, take the
  interface down there:

  ```sh
  sudo systemctl disable --now darkpanel-wg-office
  ```

  This ends all connections of the network `office` on that host, not only the
  phone's. When the agent is back, Darkpanel sets the interface up again,
  without the phone. If the unit was not running, the command leaves the
  interface: `sudo ip link delete wg-office` takes it down then.
- **WireGuard is turned off there.** Turn it on in the host's **WireGuard** tab.

A host that was revoked takes no more changes either. Take the interface down in
the same way, or uninstall Darkpanel there.

### Agents that come through a network

An agent connects to the controller at the address that its enrollment gave it.
When that is the controller's address in a network, or a name that leads there,
the page says "Reaches the controller through this network". Avoid it: when such
a network breaks, the agent is out of reach too, and nobody can repair the
network from the panel.

Darkpanel therefore refuses with `wireguard.agent_path` what would cut the agent
off: deleting the network, removing the agent's host or the controller's,
turning off that hosts may reach every port of each other, and another address
for the controller's host. No override exists. To get out of it, set the
controller's `--agent-advertise` to an address outside of the network, then
revoke the host and [enroll it again](../install.md#add-a-host).

Do so before you move the controller to another machine, too. The new machine
has a new key, and an agent that can come only through the network never learns
it.

### Error codes

| Code | What it means |
|---|---|
| `wireguard.unsupported` | The kernel of the host has no WireGuard, or the host is a container and the machine it runs on has not loaded it. See [Before you start](#before-you-start). After an update of the kernel, restart the host first. |
| `wireguard.range_in_use` | The range overlaps a network that a host uses, such as one of Docker, or another network of Darkpanel. Or it holds an address that a host has to go on reaching: its gateway, a DNS server, the controller, the client of an SSH session or another host. On the controller's host these are also the addresses of the agents and of your browser. Choose another range. |
| `wireguard.port_in_use` | Something else on the host has taken the UDP port, and the message names it where it can. Stop it and choose **Try again**. Or remove the host from the network and add it again: it then gets the next free port. |
| `wireguard.name_in_use` | There is a network or a device of this name. Or the host has an interface of this name that belongs to nobody or to another network, or still has to drop a deleted network of this name. |
| `wireguard.agent_path` | The change would cut an agent off from the controller. See [Agents that come through a network](#agents-that-come-through-a-network). |
| `wireguard.agents_unknown` | The controller is starting or stopping and cannot say which agents are connected to it, so nobody can tell whether the change would cut one off. Try again in a moment. |
| `wireguard.not_ready` | A host for the device has not made its key yet, or has no address that a device can reach. |
| `wireguard.limit_reached` | One of the [limits](#limits) is reached, or the range has no address left for another host or device. |
| `plan.guard_failed` | The guard `wireguard.lockout`: you use the panel through this network, and the change ends that. When you have another way to the panel, override it: with the tick in the review, or with `--override wireguard.lockout`. |
| `core.undo_conflict` | The network was changed again since, or a part of it is gone. Make a new change instead. |
| `request.invalid_input` | A field is not allowed, or several hosts cannot join. The answer names each of them. |
| `not_found` | There is no such network, or no such host or device in it. A device that is being removed already counts as gone. |
| `auth.forbidden` | You are not an admin, or the token has less than the scope `admin`. |
