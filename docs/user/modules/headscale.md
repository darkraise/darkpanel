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

## Use it from the CLI

```sh
darkpanel headscale server run --host web-1 --domain hs.example.com
darkpanel headscale server status --host web-1
```

The first command answers the server's address, such as `172.31.254.242`. Your
proxy has to forward the name to port 8080 there over HTTP/1.1 and pass on the
`Upgrade` and `Connection` headers, also of POST requests. A proxy in a
container has to join the network `darkpanel-headscale` first.

| Name | CLI | Kind | What it does |
|---|---|---|---|
| `headscale.server.run` | `darkpanel headscale server run` | Compensable | Runs a server. The undo removes it, and is refused once a user or a device was added since. |
| `headscale.server.status` | `darkpanel headscale server status` | Read | Shows whether the server runs, how many devices and users it knows, and its public key. |
| `headscale.server.restart` | `darkpanel headscale server restart` | Compensable, no undo | Restarts the server, and makes its container anew when it is gone. |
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

Each needs `admin` on the host. The
[Headscale API reference](../../api/headscale.md) lists every input and output.

A new server starts with an access policy that lets people's devices reach
everything, and servers reach each other but not people's devices.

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

Uninstall leaves the container, the network and the volume in place, and the
server goes on serving.
