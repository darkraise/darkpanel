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

Each needs `admin` on the host. The
[Headscale API reference](../../api/headscale.md) lists every input and output.

A new server starts with an access policy that lets people's devices reach
everything, and servers reach each other but not people's devices.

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
