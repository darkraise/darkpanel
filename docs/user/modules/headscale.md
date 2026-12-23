# Headscale

## Overview

[Headscale](https://headscale.net) is an open-source control server for
Tailscale's clients. With a server of your own, your hosts, laptops and phones
form a private network without a Tailscale account. The `headscale` module runs
such a server in a container on one of your hosts, from an image pinned by its
digest.

The server opens no port of its host. It listens at a fixed address in a Docker
network of its own, on port 8080 and without TLS, and a proxy on the same host
passes the server's public name on to it.

## Before you start

- The host needs Docker. Without it the module is unavailable, and the host's
  card on the Hosts page says why.
- Whoever controls a Headscale server decides which devices are in its network
  and what they reach there. Everything the module does is for admins only.
- The server needs a DNS name, such as `hs.example.com`, whose record points at
  its host. Neither the name nor what the names of its devices end in can be
  changed later. A name behind Cloudflare's proxy does not work, since the proxy
  removes the upgrade that a device signs in with: set its record to DNS only.
- The host has to read Tailscale's list of public relays once, at
  `https://controlplane.tailscale.com/derpmap/default`. Headscale does not start
  without a relay. The server itself downloads nothing: when the list cannot be
  read later, it goes on with the one it has.

- To publish the server, Nginx Proxy Manager has to run on the same host and be
  confirmed public. A proxy of your own on that host works too.

## Use it from the CLI

```sh
darkpanel headscale server deploy --host-id <host-id> --domain hs.example.com --proxy npm
darkpanel headscale host join --server-host-id <host-id> --host-id <other-host-id> \
  --tags tag:server --install
darkpanel headscale server list
```

The first command runs the server, requests a certificate and adds a proxy host
to Nginx Proxy Manager. When a step fails, everything before it is undone.

With `--proxy own` it ends once the server runs, and `headscale server status`
shows its address, such as `172.31.254.242`. Your proxy has to forward the name
to port 8080 there over HTTP/1.1 and pass on the `Upgrade` and `Connection`
headers, also of POST requests. A proxy in a container has to join the network
`darkpanel-headscale` first.

| Name | CLI | Kind | What it does |
|---|---|---|---|
| `headscale.server.deploy` | `darkpanel headscale server deploy` | Composite | Runs a server on a host and publishes it through Nginx Proxy Manager, or leaves that to your proxy. |
| `headscale.server.publish` | `darkpanel headscale server publish` | Composite | Publishes a server that runs already. |
| `headscale.server.unpublish` | `darkpanel headscale server unpublish` | Composite | Removes the proxy host. The certificate stays in Nginx Proxy Manager. |
| `headscale.relays.set` | `darkpanel headscale relays set` | Composite | Says which relays devices may use: Tailscale's, and DERP servers of the fleet. The undo brings back those from before. |
| `headscale.host.join` | `darkpanel headscale host join` | Composite | Signs a host of the fleet in with a key that works once. |
| `headscale.server.list` | `darkpanel headscale server list` | Read | Lists the servers as the controller last read them, and what their names lead to. |
| `headscale.server.check` | `darkpanel headscale server check` | Read | Reads one server and checks its name now. |
| `headscale.host.list` | `darkpanel headscale host list` | Read | Shows which hosts are in a server's network, which can join, and why the others cannot. |
| `headscale.server.run` | `darkpanel headscale server run` | Compensable | Runs a server. The undo removes it, and is refused once a user or a device was added since. |
| `headscale.server.status` | `darkpanel headscale server status` | Read | Shows whether the server runs, how many devices and users it knows, and its public key. |
| `headscale.server.restart` | `darkpanel headscale server restart` | Compensable, no undo | Restarts the server, and makes its container anew when it is gone. |
| `headscale.server.update` | `darkpanel headscale server update` | Compensable | Updates the server to the release that this version of Darkpanel runs. The undo brings back the release before. |
| `headscale.relays.apply` | `darkpanel headscale relays apply` | Compensable | Gives the server a list of relays with their addresses, and restarts it. `relays set` fills those in for you. |
| `headscale.apikey.renew` | `darkpanel headscale apikey renew` | Compensable, no undo | Replaces the key with which Darkpanel asks the server. The controller does this by itself. |
| `headscale.server.remove` | `darkpanel headscale server remove` | Irreversible | Removes the server. Its data stays unless `deleteData` is set. |
| `headscale.data.delete` | `darkpanel headscale data delete` | Irreversible | Deletes the data that a removed server left. |
| `headscale.user.list` | `darkpanel headscale user list` | Read | Lists the users and how many devices each has. |
| `headscale.user.create` | `darkpanel headscale user create` | Compensable | Adds a user. The undo is refused once the user has a device. |
| `headscale.user.delete` | `darkpanel headscale user delete` | Irreversible | Deletes a user without devices, and the user's keys. |
| `headscale.node.list` | `darkpanel headscale node list` | Read | Lists the devices: name, owner or tags, addresses, whether each is connected, when it expires, its routes. |
| `headscale.node.register` | `darkpanel headscale node register` | Compensable | Lets a device in by the code or the link it shows. |
| `headscale.node.rename` | `darkpanel headscale node rename` | Compensable | Gives a device another name. |
| `headscale.node.set-tags` | `darkpanel headscale node set-tags` | Compensable | Gives a device tags. On a person's device this cannot be undone. |
| `headscale.node.set-routes` | `darkpanel headscale node set-routes` | Compensable | Says which of the networks a device offers others may reach through it, the internet included. |
| `headscale.node.set-expiry` | `darkpanel headscale node set-expiry` | Compensable | Says when a device has to sign in again, or that it never has to. |
| `headscale.node.expire` | `darkpanel headscale node expire` | Compensable | Signs a device out at once. The undo lets it back in by itself. |
| `headscale.node.delete` | `darkpanel headscale node delete` | Irreversible | Deletes a device with its name and addresses. |
| `headscale.key.list` | `darkpanel headscale key list` | Read | Lists the keys that sign devices in, by their first characters. |
| `headscale.key.create` | `darkpanel headscale key create` | Compensable | Creates a key, which is shown once. The undo deletes it. |
| `headscale.key.revoke` | `darkpanel headscale key revoke` | Compensable, no undo | Deletes a key. Devices that signed in with it stay. |
| `headscale.policy.get` | `darkpanel headscale policy get` | Read | Shows the access policy, and the hash that a change of it starts from. |
| `headscale.policy.set` | `darkpanel headscale policy set` | Compensable | Replaces the access policy, or adds the line that keeps addresses. |

Each needs `admin` on the host, and those of the first eight rows, which run on
the controller, on every host. The
[Headscale API reference](../../api/headscale.md) lists every input and output.

A new server starts with an access policy that lets people's devices reach
everything, and servers reach each other but not people's devices.

### A server and its name

While a server is published through Nginx Proxy Manager, nobody can change its
proxy host, its certificate or its network there but `headscale.server.unpublish`:
whoever holds the name could stand in for the server. An admin can turn
WebSockets on for the proxy host. A server is removed only after it is no longer
published.

The controller checks what each name leads to every ten minutes, and every two
while it does not work. A name counts as the server's only when it shows the
server's own public key.

### Hosts that join

A host joins with the tags you give, and keeps its place in the network without
an expiry. A join is refused before any key is made when the host is signed in
elsewhere, when its Tailscale is older than 1.80, and when the server's name does
not work from there. A host that is in another network has to be logged out
first. When the sign-in fails, the key is deleted, and Tailscale is removed again
if the join installed it.

When the controller restarts, it takes back a deployment or a join that is under
way.

### Users, devices and keys

A laptop or a phone belongs to a user. A host has tags instead of an owner, and
needs no user. To add a laptop, start the sign-in on it and hand the link it
shows to the server:

```sh
darkpanel headscale node register --host web-1 --user alice --create-user \
  --code https://hs.example.com/register/hskey-authreq-abcdefghijklmnopqrstuvwx
```

Whoever sent you a code gets into your network with it, so register only a
device that you have in front of you. A code works once, for 15 minutes. A
device that the server knows keeps its name and its addresses when it signs in
again for the same user; the undo then signs it out and does not delete it.

A key signs a device in without a code. It is made for a user or for tags, works
once unless you ask for more, and lives between 5 minutes and 90 days. Darkpanel
does not keep it.

A tag must stand in `tagOwners` of the access policy before a device or a key can
have it. A route can be allowed only when the device offers it.

Each change holds only the user, device or key that it changes, so several can
run side by side, and a change of one device never ends the undo of another's.
When the server's answer is lost, Darkpanel looks at what the server holds and
records the change as made or as failed by that. A key whose answer is lost is
deleted again, since nobody knows it.

### The access policy

`policy get` answers the text with its hash. `policy set` takes that hash as
`--base`, and is refused when somebody else changed the policy meanwhile. The
server checks the text first; its comments are kept, and the undo brings back the
text before.

The attribute `cache-network-maps` lets a device keep its addresses when it
restarts while the server is down. The plan warns of a policy that does not give
it to every device, and `--add-cache-line` puts it back.

### Updates

A new version of Darkpanel can bring a new release of Headscale. `server list`
then shows it, and `server update` installs it. The server stops for a few
seconds, its data is copied to a file of the host, and the new release starts on
the data. Devices that are connected keep their connections meanwhile, but
nothing can join or change.

When the new release does not start within a minute, or does not know every
device and user that the old one knew, the old one runs again with the copy, and
the change fails with the reason. A device that signed in with an ephemeral key
does not count, since the server removes it by itself.

The undo runs the old release on the present data, so devices that joined since
stay. It works until the server is next restarted, updated or given other
relays, and as long as the host still has the old image. An update is refused
when the server holds more than 64 MB of data, or runs another minor release
than the new one.

### Relays

Two devices that cannot reach each other directly use a relay. Devices may use
Tailscale's public relays from the start; these see addresses and amounts of
traffic, never contents. DERP servers of your fleet can be added, or used alone:

```sh
darkpanel headscale relays set --host-id <host-id> --tailscale --input relays.json
```

`relays.json` names each one, with the region that it becomes:

```json
{"relays": [{"hostId": "<other-host-id>", "regionId": 900, "code": "home", "name": "Home"}]}
```

A DERP server that verifies its clients admits only devices of the network that
its own host is in. Add that host to the network first, or the relay is refused.
The server restarts with the new list, and takes the old one back when it does
not start with it.

A relay's certificate is pinned in the list. When it is renewed or the relay is
removed, `server list` shows the relay under `relayDrift`; set the relays again
to update the list. A DERP server that a Headscale server lists cannot be
removed before it is taken out of the list.

### The key to the server

Darkpanel asks the server with a key of its own that works for 90 days. The
controller has it renewed when fewer than 30 days are left, or when the server
refuses it, at most once in six hours. A key is refused after an older copy of
the data was restored: every other API key in that data is deleted then, your
own included. `server list` shows in `error` why a key was not renewed.

### Go on with the data of an earlier server

A server that was removed without its data, and one that an uninstall of
Darkpanel left behind, can be deployed again with `--use-existing`. The name has
to be the same, and the data must come from the same minor release of Headscale
or the one before. The server then knows its devices as before, and they come
back without signing in again. So do devices, join keys and rules that were
deleted after the data was kept or backed up. Every API key of the server but
Darkpanel's own is deleted.

## What it changes on the host

- The container `darkpanel-headscale`. The server runs in it without root, with
  a read-only file system and without any capability. Its log is bounded to
  three files of 10 MB.
- The Docker network `darkpanel-headscale`, a free range of 16 addresses in
  `172.31.254.0/24`, or in `192.168.254.0/24` when that is taken.
- The volume `darkpanel-headscale-data`, with the server's configuration, its
  database and its private key. Losing it means that every device has to sign in
  again, so add it to a backup plan with the containers on it stopped.
- The key to the server's API, sealed in the agent's database.
- One file in `/var/lib/darkpanel/agent/headscale-copies`, readable by root only:
  the data as it was before the last update. It holds the server's private key.
  Deleting the server's data deletes it too.

Uninstall leaves the container, the network and the volume in place, and the
server goes on serving. The copy goes.
