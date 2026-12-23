# Headscale

## Overview

[Headscale](https://headscale.net) is an open-source control server for
Tailscale's clients. With a server of your own, your hosts, laptops and phones
form a private network without a Tailscale account. The `headscale` module is
the part of Darkpanel for running such a server in a container on one of your
hosts.

The module is on for every host, and it changes nothing there until you deploy
a server.

## What you can do

These actions work from the command line and through the API.

- `headscale.server.deploy` runs a server on a host. Nginx Proxy Manager on the
  same host publishes it with a certificate, or a proxy of yours on that host
  does.
- `headscale.server.publish` hands a server that runs behind your own proxy to
  Nginx Proxy Manager, and `headscale.server.unpublish` takes it back. Nobody
  else can change what publishes the server there, because whoever holds its
  name could stand in for it.
- `headscale.host.join` signs a host of the fleet in with a key that works once.
  It refuses a host that is in another network, and one on which the server's
  name does not work. When it fails, the host is as it was before.
- `headscale.server.list` shows the servers and what their names lead to, which
  the controller checks every ten minutes. `headscale.server.check` looks now,
  and `headscale.host.list` shows which hosts are in a server's network and
  which can join.
- `headscale.server.status` asks the server's own host, and
  `headscale.server.restart` starts the server again. It makes the container
  anew when that is gone.
- `headscale.server.remove` removes a server that is no longer published, and
  keeps its data unless you ask otherwise. `headscale.data.delete` deletes the
  data later.

## Before you start

- The host needs Docker. Without it the module is unavailable, and the host's
  card on the Hosts page says why.
- Whoever controls a Headscale server decides which devices are in its network
  and what they reach there. Everything the module does is for admins only.
