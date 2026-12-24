# Headscale

## Overview

[Headscale](https://headscale.net) is an open-source control server for
Tailscale's clients. With a server of your own, your hosts, laptops and phones
form a private network without a Tailscale account. The `headscale` module runs
such a server in a container on one of your hosts, publishes it under a name of
yours, and signs the other hosts in to it. You let laptops and phones in, decide
who reaches what, and update the server in the web UI or from the command line.

A **device** is whatever has signed in to the server: a host of your fleet, a
laptop or a phone. The server tells each device who else is in the network,
under which address and name, and what may reach it. It carries none of their
traffic: devices connect to each other directly, or through a relay where that
fails. So their connections go on [while the server is
down](#while-the-server-is-down).

What the module does not do:

- **Manage a server that somebody else deployed.** A host can join such a server
  with a key, on its [Tailscale](tailscale.md#login-and-logout) tab.
- **Change the server's name later**, or what the names of its devices end in.
  Every device stores both. Another name takes another server.
- **Move a host from one network to another.** A host is in one network at a
  time: log it out of the first one, then add it to the other.
- **Run two servers on one host**, or use a proxy on another host. The server
  can be reached on its own host only.
- **Relay traffic.** Devices use Tailscale's public relays, or [DERP
  servers](derp.md) of yours.
- **Replace all that Tailscale has.** Funnel, `tailscale cert` and roles for
  users need Tailscale's own server.
- **Send alerts.** Let a [monitor](monitors.md#suggested-websites) watch
  `https://hs.example.com/health`, which **Suggest monitors** offers.

## Before you start

- The host needs Docker. Without it the module is unavailable, and the host's
  card on the Hosts page says why.
- Whoever controls a Headscale server decides who is in its network, what they
  reach there and, where Tailscale SSH is on, who gets a shell. Choose a host
  that you trust as much as the controller's own, which the form proposes.
  Everything the module does is for admins only.
- The server needs a DNS name, such as `hs.example.com`, whose record points at
  its host. Let's Encrypt issues no certificate before that record exists.
- The name has to lead straight to the host. Cloudflare's proxy and its tunnels
  remove the upgrade that a device signs in with: set the record to DNS only.
- A proxy on the same host has to serve the name over HTTPS: either [Nginx Proxy
  Manager](npm.md), deployed by Darkpanel and confirmed public, or [a proxy of
  your own](#a-proxy-of-your-own). It needs the ports 80 and 443. The server
  opens none.
- The host has to read Tailscale's list of public relays once, at
  `https://controlplane.tailscale.com/derpmap/default`. Headscale does not start
  without a relay. The server itself downloads nothing: when the list cannot be
  read later, it goes on with the one it has.
- Devices need Tailscale 1.80 or later. With 1.104 or later they also keep their
  addresses when they restart while the server is down.

### A proxy of your own

The server listens at a fixed address in a Docker network of its own, on port
8080 and without TLS. Its page and `headscale server status` show the address;
the examples here use `172.31.254.242`. Programs on the server's host reach it
there, and no other machine does. The proxy has to

- serve the server's name over HTTPS on port 443, with a valid certificate;
- forward every request to `http://172.31.254.242:8080` over HTTP/1.1;
- pass on the `Upgrade` and `Connection` headers, also of `POST` requests;
- ask for no password, since Tailscale's apps cannot answer.

An example for nginx, as a file in `/etc/nginx/conf.d`:

```nginx
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 443 ssl;
    server_name hs.example.com;

    ssl_certificate     /etc/letsencrypt/live/hs.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/hs.example.com/privkey.pem;

    location / {
        proxy_pass http://172.31.254.242:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_buffering off;
    }
}
```

Caddy passes the headers on and requests the certificate by itself:

```text
hs.example.com {
	reverse_proxy 172.31.254.242:8080
}
```

Both examples also work in a container, once that has joined the server's
network. The network exists as soon as the server runs. In a Compose file:

```text
services:
  proxy:
    networks: [default, headscale]

networks:
  headscale:
    name: darkpanel-headscale
    external: true
```

The server cannot be removed while another container is on its network, so take
the proxy off it first.

## Use it in the web UI

**Headscale** under Network lists the servers of the fleet with their host,
state, devices and version. Only admins see it.

### Deploy a server

1. Press **Deploy server** and choose the host. One that cannot run a server is
   disabled and says why.
2. Enter the **Server name**. Under **Publish through** choose **Nginx Proxy
   Manager on this host** or **My own proxy on this host**. The names of devices
   end in `tailnet.internal`, unless you tick **Change the ending of device
   names**.
3. **Review change** shows what is made on the host and where the server's name
   leads. **Apply** begins.

Through Nginx Proxy Manager the change runs the server, joins the proxy to its
network, requests a certificate and adds the proxy host. The certificate comes
that late because Let's Encrypt issues only five for the same name in seven
days. When a step fails, the dialog says why, what was made before is taken
back, and the form still has what you typed. With your own proxy the change ends
once the server runs, and the server's page says what the proxy has to do.

When the controller restarts in the middle, it takes back a deployment that is
under way, unless the last step had begun already. It does the same with a host
that is just being added. Do it again afterwards.

### Look at a server

The page of a server shows its address, host, version, devices and relays.
Whatever is wrong stands there with a button that helps. [What the states
mean](#what-the-states-mean) lists it all.

The controller reads each server once a minute. What its name leads to is
checked every ten minutes, every two while the name does not work, and when you
press **Check now**. A name counts as the server's only when it shows the
server's own public key: another Headscale server would look the same otherwise.

The menu beside **Add host** and **Add device** restarts, updates or removes the
server, sets its [relays](#relays) and renews [Darkpanel's key to
it](#the-key-to-the-server). A server behind a proxy of your own also offers
**Publish through Nginx Proxy Manager**.

### Add a host

Press **Add host** on the server's page, or **Join hs.example.com** on the
**Tailscale** tab of a host that is signed out. Choose the host and its tags;
`tag:server` is ticked. Darkpanel installs Tailscale where it is missing, makes
a key that works once and for one hour, and signs the host in with it. The
dialog then shows the host's name and address in the network. The host's sign-in
does not expire.

A host that cannot join is disabled with the reason, such as **Offline** or **In
another network**. The review refuses a host whose Tailscale is older than 1.80,
and one from which the server's name does not work or leads to another server.
All this is found before a key is made. When the sign-in itself fails, the key
is deleted, Tailscale is removed again if the join installed it, and the host is
as it was before.

A host whose sign-in in another network has ended can be added as well. The
dialog says so, because extending its key there no longer brings it back then.

The controller adds hosts only to a server that it deployed or published itself,
because a host that was broken into could name a server of somebody else. The
list marks any other one with **Not deployed by this controller**, and its page
has no **Add host**: one that `headscale server run` made, or one from before
the controller was replaced or restored from an older backup. Publish such a
server through Nginx Proxy Manager if it is not yet, or remove it without its
data and [deploy it again with them](#go-on-with-the-data-of-an-earlier-server).
Its devices come back by themselves. Until then its name is neither among the
suggested monitors nor protected on the [DNS records](cloudflare.md#dns-records)
page.

Think twice about three hosts:

- **The controller's host.** Once it is in a Headscale network, nobody can [sign
  in to Darkpanel by Tailscale identity](../sign-in.md#tailscale-identity), and
  a new host cannot [join the tailnet while it is
  enrolled](tailnet.md#join-a-host-to-the-tailnet).
- **The server's own host.** It may join, but Headscale's authors do not support
  a server that is a member of its own network. Routes, relays and names may
  misbehave on that host.
- **A host with Tailscale SSH on.** From then on the access policy of this
  network decides who gets a shell there.

The dialog says so before such a host joins. It also names a Tailscale older
than 1.104, which loses its addresses when it restarts while the server is down.

A host that is not in the fleet yet is enrolled first and added after that.

### Add a laptop or phone

Press **Add device** and follow its three steps:

1. Install Tailscale on the device and sign in at the address of your server, as
   the table below shows.
2. The device opens a page of your server, or prints its address. Copy that
   address, or the code in it that begins with `hskey-authreq-`, and paste it
   into the dialog.
3. Choose whose device it is, or **New user**.

Only add a device that you have in front of you: whoever sent you a code gets
into your network with it. A code works once, for 15 minutes.

| Device | How to sign in at your server |
|---|---|
| Linux | `sudo tailscale login --login-server https://hs.example.com` |
| Windows | `tailscale login --login-server https://hs.example.com` in PowerShell. The app has no field for the address. |
| macOS | The same command in the Terminal. An app that is in another network already can do it too: the icon in the menu bar, **Settings**, **Accounts**, the arrow at the lower left, the address, **Add account**. |
| iPhone, iPad | The profile icon at the top right, **Log in** or the name of the user, the menu at the top right, **Use a custom coordination server**, the address, **Log in**. |
| Android | The profile icon at the top right, **Log in** or the name of the user, the menu at the top right, **Use an alternate server**, the address, **Log in**. |
| Apple TV | Before you sign in with the app: **Settings** of the Apple TV, **Apps**, **Tailscale**, and **URL** under **Alternate coordination server URL**. Then sign in with the app. |

On a computer `tailscale login` adds this network beside the one that the device
is in, and `tailscale switch` changes between the two.
`tailscale up --login-server` is refused there while another network is
connected.

The menus are those of 2026-12-23. [Tailscale's own
page](https://tailscale.com/docs/how-to/set-up-custom-coordination-server) keeps
up with the apps, and says how to take a server out of them again.

### Manage devices, users, keys and the policy

- **Devices** lists every device with its owner or tags, its addresses, whether
  it is connected, when it has to sign in again and its routes. The menu of a
  row renames it, sets tags, routes and expiry, signs it out or deletes it.
- **Users** lists who owns laptops and phones. Hosts need no user.
- **Keys** lists the keys that sign devices in. **Create key** shows the new key
  once, with the whole command for a computer.
- **Policy** is an editor for the access policy. **Review changes** has the
  server check the text and shows the difference.

Before you sign out or delete a device, let it expire, change the policy or
remove the server, the page says which hosts Darkpanel last reached through this
network. If it still does, such a host goes offline in Darkpanel when it loses
the network, and has to be signed in again on the host itself. When the
controller's own host leaves the network, that is so for all of them.

What you type in the policy stays while you look at other pages, until you save
or discard it or sign out. Your browser asks before it closes the page meanwhile.
When somebody else saves another policy, **Review mine against it** shows how
yours differs from that one, and **Load it** takes theirs in place of yours.

[Look after the network](#look-after-the-network) says what these changes do.

## Use it from the CLI

Commands reach the controller with an API token of an admin, which [Create the
first admin](../first-admin.md#next-an-api-token-for-the-cli) explains how to
create. The [Headscale API reference](../../api/headscale.md) lists the input
and output of each command.

```sh
darkpanel headscale server deploy --host-id <host-id> --domain hs.example.com --proxy npm
darkpanel headscale server list
darkpanel headscale host list --host-id <host-id>
darkpanel headscale host join --server-host-id <host-id> --host-id <other-host-id> \
  --tags tag:server --install
```

With `--proxy own` the first command ends once the server runs. `host list`
shows which hosts are in the network, which can join, and what to know before
one does.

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
| `headscale.server.run` | `darkpanel headscale server run` | Compensable | Runs a server and publishes nothing. The undo removes it, and is refused once a user or a device was added since, or the server was published. |
| `headscale.server.status` | `darkpanel headscale server status` | Read | Shows whether the server runs, how many devices and users it knows, and its public key. |
| `headscale.server.restart` | `darkpanel headscale server restart` | Compensable, no undo | Restarts the server, and makes its container anew when it is gone. |
| `headscale.server.update` | `darkpanel headscale server update` | Compensable | Updates the server to the release that this version of Darkpanel runs. The undo brings back the release before. |
| `headscale.relays.apply` | `darkpanel headscale relays apply` | Compensable | Gives the server a list of relays with their addresses, and restarts it. `relays set` fills those in for you. |
| `headscale.apikey.renew` | `darkpanel headscale apikey renew` | Compensable, no undo | Replaces the key with which Darkpanel asks the server. The controller does this by itself. |
| `headscale.server.remove` | `darkpanel headscale server remove` | Irreversible | Removes the server. Its data stays unless `deleteData` is set. You type the server's name. |
| `headscale.data.delete` | `darkpanel headscale data delete` | Irreversible | Deletes the data that a removed server left. You type `darkpanel-headscale-data`. |
| `headscale.user.list` | `darkpanel headscale user list` | Read | Lists the users and how many devices each has. |
| `headscale.user.create` | `darkpanel headscale user create` | Compensable | Adds a user. The undo is refused once the user has a device. |
| `headscale.user.delete` | `darkpanel headscale user delete` | Irreversible | Deletes a user without devices, and the user's keys. You type the user's name. |
| `headscale.node.list` | `darkpanel headscale node list` | Read | Lists the devices: name, owner or tags, addresses, whether each is connected, when it expires, its routes. |
| `headscale.node.register` | `darkpanel headscale node register` | Compensable | Lets a device in by the code or the link it shows. |
| `headscale.node.rename` | `darkpanel headscale node rename` | Compensable | Gives a device another name. |
| `headscale.node.set-tags` | `darkpanel headscale node set-tags` | Compensable | Gives a device tags. On a person's device this cannot be undone. |
| `headscale.node.set-routes` | `darkpanel headscale node set-routes` | Compensable | Says which of the networks a device offers others may reach through it, the internet included. |
| `headscale.node.set-expiry` | `darkpanel headscale node set-expiry` | Compensable | Says when a device has to sign in again, or that it never has to. |
| `headscale.node.expire` | `darkpanel headscale node expire` | Compensable | Signs a device out at once. You type its name. The undo [lets it back in](#users-devices-and-keys). |
| `headscale.node.delete` | `darkpanel headscale node delete` | Irreversible | Deletes a device with its name and addresses. You type its name. |
| `headscale.key.list` | `darkpanel headscale key list` | Read | Lists the keys that sign devices in, by their first characters. |
| `headscale.key.create` | `darkpanel headscale key create` | Compensable | Creates a key, which is shown once. The undo deletes it. |
| `headscale.key.revoke` | `darkpanel headscale key revoke` | Compensable, no undo | Deletes a key. Devices that signed in with it stay. |
| `headscale.policy.get` | `darkpanel headscale policy get` | Read | Shows the access policy, and the hash that a change of it starts from. |
| `headscale.policy.set` | `darkpanel headscale policy set` | Compensable | Replaces the access policy, or adds the line that keeps addresses. |

Each needs the scope `admin`. Those of the first eight rows run on the
controller and take the ids of hosts, which `darkpanel host list` shows. The
others run on the server's host: give it with `--host <id or name>`, or leave
that out when you have one host. `--local` sends them to the agent's socket on
the host you are on, as root, when the controller cannot be reached.

A compensable change can be undone with `darkpanel change undo <id>`, unless its
row says otherwise. An irreversible one asks you to type the phrase that its row
names; `--confirmation` gives it on the command line. When a step of a composite
fails, the finished steps are undone. Only `server unpublish` goes on instead:
`darkpanel change repair <id>` repeats what failed.

### Let a device in

A device that signs in shows a link to your server. Hand it over with the user
it shall belong to:

```sh
darkpanel headscale node register --host web-1 --user alice --create-user \
  --code https://hs.example.com/register/hskey-authreq-abcdefghijklmnopqrstuvwx
```

Or create a key first, which the command shows once, and sign the device in with
it:

```sh
darkpanel headscale key create --host web-1 --user alice --expires-in-seconds 3600
sudo tailscale login --login-server https://hs.example.com --auth-key <key>
```

### Change a device

`node list` shows the id of each device, which the other commands take:

```sh
darkpanel headscale node list --host web-1
darkpanel headscale node set-routes --host web-1 --node 3 --routes 10.0.0.0/24
darkpanel headscale node expire --host web-1 --node 3
```

`node set-expiry` has no flag for its time. `null` in its place means never:

```sh
echo '{"node":"3","expires":"2027-03-01T00:00:00Z"}' |
  darkpanel headscale node set-expiry --host web-1 --yes --input -
```

The commands do not warn you before you cut Darkpanel off from a host. Before
you sign out or delete a device, let it expire, narrow the policy or remove the
server, look for the note `agentOverTailnet` in `darkpanel headscale host list`.
It marks a host that last reached the controller through this network. If it
still does, it goes offline in Darkpanel until it is signed in again on the host
itself. All the marked hosts do when the device is the controller's own host,
which has the note `controller`. When `unread` there is not empty, the server
did not list its devices, and an offline host may lack the note.

### Change the policy

`policy set` takes the hash of the policy that you started from, and is refused
when somebody else changed the policy meanwhile:

```sh
darkpanel headscale policy get --host web-1 --json | jq -r .text > policy.hujson
darkpanel headscale policy get --host web-1 --json | jq -r .hash
darkpanel headscale policy set --host web-1 --base <hash> --text "$(cat policy.hujson)"
darkpanel headscale policy set --host web-1 --base <hash> --add-cache-line
```

## Look after the network

### Names and addresses

A device gets an address from `100.64.0.0/10` and one from
`fd7a:115c:a1e0::/48`, and a name such as `web-2.tailnet.internal`. When the
name is taken, the server puts a suffix on it. All of this stays when the device
signs out and in again. For every other name a device goes on asking its usual
name servers.

Darkpanel opens no port on the hosts that join. Two devices that cannot reach
each other directly use a relay. For a direct connection open the UDP port 41641
of one of them, on its [Firewall](firewall.md) tab or in its router.

### Users, devices and keys

[Add a laptop or phone](#add-a-laptop-or-phone) shows how a device signs in. A
laptop or a phone belongs to a user. A host has tags in place of an owner, and
needs no user. A device that belongs to a user can be given tags too, but then
it belongs to nobody: only signing it in again gives it back, so this has no
undo.

A key signs a device in without a code. It is made for a user or for tags, works
once unless you ask for more, and lives between 5 minutes and 90 days. Darkpanel
does not keep it.

A tag must stand in `tagOwners` of the access policy before a device or a key
can have it. A route can be allowed only when the device offers it.

Signing in again is needed only where you set an expiry. A device that you sign
out keeps its name and its addresses, and is back by itself within seconds when
you undo that. If Tailscale restarted on it meanwhile, or somebody tried to sign
it in again, it is back once Tailscale restarts on it after the undo. One that
you delete is a new device when it comes back. A device that signs in again with
a code for the same user is known as before; the undo of that signs it out and
does not delete it.

Each change holds only the user, device or key that it changes, so several can
run side by side, and a change of one device never ends the undo of another's.
When the server's answer is lost, Darkpanel looks at what the server holds and
records the change as made or as failed by that. A key whose answer is lost is
deleted again, since nobody knows it, and the policy from before is put back.

The server can go by a change of a device or of the policy although it refuses
it, as while its disk is full. It forgets that when it restarts. Darkpanel puts
back what was there before, so a device whose sign-out failed is still signed
in. Where that fails too, the change says so: restart the server then.

### The access policy

The policy is HuJSON: JSON with comments and commas at the end of a list. A new
server starts with one that lets people's devices reach everything, and servers
reach each other but not people's devices. So somebody who breaks into a server
does not reach your laptop. A user is written with an `@`, such as `alice@`.

The server checks a text before it is stored, and comments are kept. A change
applies to connected devices at once.

The attribute `cache-network-maps` lets a device keep its addresses, and what it
knows of the others, when it restarts while the server is down. The first policy
gives it to every device. A policy without it is accepted with a warning, and
**Add the line** or `--add-cache-line` puts it back.

### While the server is down

- Connections between devices go on.
- A device that restarts keeps its addresses when its policy has the line above
  and its Tailscale is 1.104 or later. Otherwise it has none until the server
  answers. It goes by the access rules that it stored last, which are at most an
  hour old. To have every device store narrower rules at once, restart the
  server after you changed the policy.
- Nobody can join, and nothing can be changed.
- `tailscaled` may warn "You are logged out. The last login error was: ...". The
  device is still signed in.

Devices are back by themselves within ten seconds once the server answers. A
restart of the server takes about two seconds.

### Relays

Two devices that cannot reach each other directly use a relay. Devices may use
Tailscale's public relays from the start; these see addresses and amounts of
traffic, never contents. **Relays** in the server's menu adds [DERP
servers](derp.md#relays-of-a-headscale-network) of your fleet, beside
Tailscale's or in their place. On the command line they stand in a file, each
with the region that it becomes for the devices:

```json
{"relays": [{"hostId": "<relay-host-id>", "regionId": 900, "code": "home", "name": "Home"}]}
```

```sh
darkpanel headscale relays set --host-id <host-id> --tailscale --input relays.json
```

A DERP server that verifies its clients admits only devices of the network that
its own host is in. Add that host to the network first, or the relay is refused.
The server restarts with the new list, and takes the old one back when it does
not start with it.

A relay's name, address and certificate stand in the list. When the certificate
is renewed or the relay is gone, the server's page says so and offers **Update
the relay list**; `server list` shows it under `relayDrift`. A DERP server
cannot be removed while a Headscale server lists it.

### Updates

A new version of Darkpanel can bring a new release of Headscale. The list then
shows it as available, and **Update** in the server's menu installs it. The
server stops for a few seconds, its data is copied to a file of the host, and
the new release starts on the data. Connections between devices go on meanwhile.

When the new release does not start within a minute, or does not know every
device and user that the old one knew, the old one runs again with the copy, and
the change fails with the reason. A device that signed in with an ephemeral key
does not count, since the server removes it by itself.

The undo runs the old release on the present data, so devices that joined since
stay. It works until the server is next restarted, updated or given other
relays, and as long as the host still has the old image. An update is refused
when the server holds more than 64 MB of data, or runs another minor release
than the new one. It fails before it changes anything when the directory `data`
in the server's volume has a link or anything else that is no plain file: the
copy could not be put back. The server makes no such thing, so find out where
it came from before you delete it.

### The key to the server

Darkpanel asks the server with a key of its own that works for 90 days and never
leaves the server's host. The controller has it renewed when fewer than 30 days
are left, or when the server refuses it, at most once in six hours. When that
fails, the page and `error` in `server list` say why. **Renew key** does it now.
A key is refused after an older copy of the data was restored: every other API
key in that data is then deleted, your own included.

A renewal that cannot delete a key that has to go fails and says so. Until the
next one has deleted it, `headscale server status` shows the key as `expiring`,
and the controller tries again by itself.

### Back up the server

Everything the server knows is in the Docker volume `darkpanel-headscale-data`.
Without it every device has to sign in again. So add the volume to a [backup
plan](backups.md#plans) of the server's host, with **Stop containers while
reading** on: a copy of a database that is in use is worthless. A run stops the
server for as long as restic reads, which is seconds.

### Bring a server back

- **The container is gone, the data is there.** Press **Start** on the server's
  page. The server comes back at its old address.
- **The data has to go back to an earlier state.** Restore a snapshot of the
  volume in place on the host's **Backups** tab, which stops the server
  meanwhile and starts it again. Then press **Restart**: the snapshot also
  brought back the relays and settings of its time, and a restart writes the
  present ones. The server's page says so until then.
- **The data is gone too.** Create the volume `darkpanel-headscale-data` on the
  host's **Docker** tab, restore its newest snapshot in place on the **Backups**
  tab, then press **Start**. A restore in place needs a volume that exists.
- **The host is gone.** Give its record a new machine, as the
  [runbook](../../runbook.md#restoring-a-host-from-its-backups) explains, so
  that the machine finds the backups. Deploy Nginx Proxy Manager there and point
  the server's DNS record at it. Create and restore the volume as above, then
  deploy the server with [its data](#go-on-with-the-data-of-an-earlier-server).

A host with another name finds only the backups that were taken under its own
name. To have it take over, fill the volume there by hand. You need the recovery
kit of the lost host, and restic as [Without
Darkpanel](../../runbook.md#without-darkpanel) sets it up. Run as root:

```sh
docker volume create darkpanel-headscale-data
restic -r <location> snapshots --tag volume:darkpanel-headscale-data
restic -r <location> restore <snapshot-id> --target /restore
cp -a /restore/var/lib/docker/volumes/darkpanel-headscale-data/_data/. \
  /var/lib/docker/volumes/darkpanel-headscale-data/_data/
```

Then revoke and delete the lost host in Darkpanel, because the server's name
still belongs to it, and deploy the server on the new host with its data.

A server that was brought back knows what it knew when the backup was taken. A
device that joined later has to sign in again. A device, a key or a rule that
was deleted later is back, so look at all three.

### Go on with the data of an earlier server

A server that was removed without its data, and one that an uninstall of
Darkpanel left behind, can be deployed again with **Use the data of
hs.example.com** or `--use-existing`. The name has to be the same, and the data
must come from the same minor release of Headscale or the one before. The server
then knows its devices as before, and they come back without signing in again.
So do devices, join keys and rules that were deleted after the data was kept or
backed up. Devices go on with the relays that the server had, and the plan names
them. Every API key of the server but Darkpanel's own is deleted.

After an uninstall the old Nginx Proxy Manager still runs and forwards to the
server, which keeps its address. So choose **My own proxy on this host** then.

### Remove a server

**Remove** takes two changes for a server behind Nginx Proxy Manager. The first
ends its publication and leaves the certificate for the next time. The second
removes the server and asks for its name. Behind a proxy of your own there is
only the second. The data stays unless you tick **Also delete the data**; the
plan says when it was last backed up. It cannot be deleted while another
container uses its volume.

The plan names the devices that lose their network. Log your hosts out while the
server still runs, or afterwards on the **Tailscale** tab of each: a host can
leave a server that is gone.

### When strangers use up the sign-ins

Anybody who knows the server's name can begin to sign a device in. The server
keeps 1,024 of these that wait for an admin, each for 15 minutes, and refuses
more. Somebody who keeps all of them taken does not get into your network, but
meanwhile no device can be added by its code. Everything else goes on: devices
that are signed in notice nothing, and a key needs no such place. So hosts can
be added as always, and for a laptop or a phone create a key of its user under
**Keys**. On a computer run the command that the page shows with it; on Android
choose **Use an auth key** in the menu where you entered the server's address.

### Move a fleet from Tailscale

A host is in one network at a time, so it leaves the old one before it joins the
new one. Move the hosts one by one, and begin with one that you can also reach
without either network.

1. Look at how the hosts reach the controller. `darkpanel host list` shows the
   address that each agent dials. An agent that dials the controller's Tailscale
   address is cut off when one of the two changes networks. First set the
   controller's `--agent-advertise` to an address outside the tailnet, revoke
   such a host and enroll its agent again, with the commands that [Sign-in
   methods](../sign-in.md#upgrading) shows for the opposite case.
2. Make sure that everybody can sign in with a password and code or through
   OIDC, and that you can open the web UI without Tailscale. Sign-in by
   Tailscale identity ends when the controller's host moves.
3. Deploy the server and add your own laptop to it.
4. For each host, press **Log out** on its **Tailscale** tab, then **Join
   hs.example.com**. The guard `tailscale.link` refuses the first while your way
   to the host, or the agent's to the controller, leads through the old network,
   and while Tailscale SSH is on.
5. Every host gets another address and another name. Change what holds the old
   ones: firewall rules, monitors, DNS records and the settings of your
   services.
6. Write the access policy anew. Headscale has no roles, so `autogroup:admin`
   and the like are refused, as is any section that it does not know, such as
   `derpMap`.
7. Take your DERP servers out of the old network with `derp region remove`, and
   add them under **Relays** once their hosts have joined.
8. Delete the old devices on the [Tailnet](tailnet.md#devices) page. Tailscale
   goes on listing them as offline until then.

The way back is the same with the networks exchanged.

## What it changes on the host

- The container `darkpanel-headscale`, from one release of the image
  `ghcr.io/juanfont/headscale`, pinned by its digest. The server runs in it
  without root, with a read-only file system and without any capability. Its log
  is bounded to three files of 10 MB.
- The Docker network `darkpanel-headscale`, a free range of 16 addresses in
  `172.31.254.0/24`, or in `192.168.254.0/24` when that is taken. No port of the
  host is used and no firewall rule is made.
- The volume `darkpanel-headscale-data`, with the server's configuration, its
  database and its private key.
- The key to the server's API, sealed in the agent's database.
- One file in `/var/lib/darkpanel/agent/headscale-copies`, readable by root
  only: the data as it was before the last update. It holds the server's private
  key. Deleting the server's data deletes it too, also when somebody deleted the
  volume by hand and only this file is left.
- In Nginx Proxy Manager, when it publishes the server: a certificate, a proxy
  host and a place on the server's network. Only `headscale.server.unpublish`
  takes the proxy host and that place away, since whoever holds the name could
  stand in for the server. An admin can turn WebSockets on there.
- On a host that joins: its sign-in, and the `tailscale` package when it was
  missing.

Uninstall leaves the container, the network and the volume in place, and the
server goes on serving. The copy and the key go. A host that is signed in to a
Headscale server stays in its network.

## When something goes wrong

### What the states mean

The pages say in a word or two how a server is. In the answers of `server list`
and `server check` the states of its name stand in `public.state`.

| State | What it means | What to do |
|---|---|---|
| Running | The server answers on its host, and its name leads to it. | Nothing. |
| Being set up, Updating | A change of the server is under way, and no other can begin. | Wait. If that change was cut off for good, **Remove** clears a server that was being set up, and **Restart** brings back one that was being updated. |
| Stopped for a backup, Stopped for a restore | A run or a restore reads or writes the server's volume. | Nothing. It starts again by itself. |
| Stopped | The container does not run. | **Start**. |
| Fails to start | The container ends again and again. The page shows the last line of its log. | Read that line, then **Start**. |
| Does not answer | The container runs, but its host does not reach it. | **Restart**. Look whether the host's firewall blocks outgoing connections. |
| Container gone | Somebody removed the container. The data is there. | **Start** makes it anew. |
| Data gone | The volume is gone as well. | [Bring the server back](#bring-a-server-back), or remove it and deploy it again. |
| Key not accepted | The server refuses Darkpanel's key, as after an older copy of its data was restored. | Nothing: it is renewed by itself. **Renew key** does it now. |
| Host offline | The page shows what was last known, with its time. Signed-in devices go on. | Bring the host back. |
| Turned off | The module is off on this host. The server runs on, but Darkpanel does not look after it. | **Enable**. |
| Docker does not answer | The server cannot be read. | Look at the host's **Docker** tab. |
| Name not checked yet (`unknown`) | Nobody has looked yet what the name leads to. | **Check now**. |
| Name does not resolve (`dns`) | The name has no address. | Add a DNS record that points at the server's host. |
| Nothing answers (`unreachable`) | Nothing answers at the name on port 443. | Look whether the proxy runs, whether port 443 is open, and where the record points. |
| Certificate not valid (`certificate`) | It has ended, is for another name, is not trusted, or the proxy has none for this name. | Renew it in the proxy. For Nginx Proxy Manager the page leads to the host's certificates. |
| WebSockets are off, Upgrade header lost (`upgrade`) | The proxy drops the upgrade that a device signs in with, so nobody can sign in. | **Turn on WebSockets**, or have [your proxy](#a-proxy-of-your-own) pass on the two headers. |
| Proxy does not reach it (`proxy`) | The proxy answers with 502, 503 or 504. | Look at the address it forwards to. |
| Another server answers, Another program answers (`other`) | The name leads to a Headscale server with another public key, or to something else. | Point the DNS record at the server's host. |
| Behind Cloudflare (`cloudflare`) | Cloudflare's proxy is in between. | Set the DNS record to DNS only. |
| Not published (`unpublished`) | Nginx Proxy Manager has no proxy host for the name, as after somebody deleted it there. | **Publish**. |
| Proxy host turned off (`unpublished`) | Its proxy host is turned off in Nginx Proxy Manager. | Turn it on in the pages of Nginx Proxy Manager. |
| Kept data | The host has the data of a server that was removed. | **Use it** or **Delete data**. |

While a Cloudflare account is connected, the page also leads to the [DNS
records](cloudflare.md#dns-records) of the name. While the name works, nobody
can take its last address away there, or switch Cloudflare's proxy on for it.

More can stand on the page. "Devices that restart while this server is down lose
their addresses": press **Add the line**. "Relay ... changed" or "no longer
exists": press **Update the relay list**. "The server runs with other relays or
settings than Darkpanel gave it": press **Restart**. "The API key was not
renewed", "The controller could not read this server the last time" and "The
server runs, but could not be read in full" come with the reason. The first has
**Renew key**, the others have **Check now**, which says so when it finds nothing
out either. "An older API key could not be deleted" means that Darkpanel's own
key is good and one from before still works too: **Delete it now** tries again at
once.

### Error codes

| Code | What it means here | What you do |
|---|---|---|
| `headscale.not_deployed` | The host runs no Headscale server. | Deploy one, or name the server's host. |
| `headscale.already_deployed` | The host already runs a server, or a deployment there was cut off. | Remove that server first, or choose another host. |
| `headscale.data_exists` | The volume `darkpanel-headscale-data` exists. The message says whose data it holds, or why it cannot be used. | Go on with the data, or delete it with `headscale data delete`. |
| `headscale.data_missing` | The server's volume is gone. | [Bring the server back](#bring-a-server-back). |
| `headscale.not_ready` | The server does not answer. The message says why: it is being set up or updated, stopped for a backup, or its container does not run. | Wait, or repair what the message names. |
| `headscale.relays_unreachable` | The host cannot read Tailscale's list of relays, and has none from before. | Let the host reach `controlplane.tailscale.com` once, then deploy again. |
| `headscale.name_proxied` | The server's name answers through Cloudflare's proxy. | Set its DNS record to DNS only, then deploy again. |
| `headscale.name_taken` | Another host serves this name, Nginx Proxy Manager has a proxy host for it already, or another user or device has the name. | Remove what the message names, or choose another name. A lost host has to be deleted from the fleet first. |
| `headscale.in_use` | Something still needs it: a user has devices, another container uses the server's network or its volume, the server is published or runs on the data that you delete, somebody was added since a deployment that you undo, or a server lists the DERP server as a relay. | Do first what the message says. |
| `headscale.code_unknown` | The code was used, is older than 15 minutes or was never shown. | Start the sign-in on the device again and take the new code. |
| `headscale.policy_changed` | Somebody changed the policy since you opened it. | Read it again and repeat your change. |
| `headscale.policy_invalid` | The server refuses the policy. The message holds its reason. | Correct the text. |
| `headscale.refused` | The server refused the change for a reason that Darkpanel does not know. The message holds it. | Read the message. |
| `tailscale.other_network` | The host is signed in to another server, or to an earlier one of this name. | Log it out on its Tailscale tab, then add it. |
| `tailscale.control_unreachable` | From this host the server's name does not work, or leads to another server. The message says how. | Repair what it names; the table above says what each state means. |
| `tailscale.login_failed` | The host did not sign in. The message holds the last error of `tailscaled`. | The host is as it was. Repair the cause and add it again. |
| `tailscale.client_too_old` | Tailscale on the host is older than 1.80. | Update it on the host's Tailscale tab. |
| `npm.not_public` | Nginx Proxy Manager is not deployed on the host, or nobody confirmed that it can be reached from the internet. | [Deploy and confirm it](npm.md#before-you-start), or use a proxy of your own. |
| `npm.certificate_failed` | Let's Encrypt did not issue the certificate. Nothing is left of the deployment. | Point the DNS record at this host and make port 80 reachable from the internet, then try again. |
| `docker.in_use` | A container or a network has the server's name, but Darkpanel did not make it, or this host has no free range of addresses. | Remove or rename what the message names. |
| `docker.registry_refused`, `docker.registry_unreachable` | GitHub's registry `ghcr.io` refused the image, or gave no answer about it. | The message says what to do; see [Registry sign-ins](docker.md#registry-sign-ins). |
| `docker.image_gone` | An update cannot be undone, because the host no longer has the old image. | Pull the image that the message names, then undo the update. |
| `module.unavailable` | The host has no Docker, the module is off there, or its agent is too old. | Install Docker, turn the module on, or update the agent. |
| `core.undo_conflict` | What the change left is gone or was changed since, or the device belongs to somebody else now. | Make the change you need instead of the undo. |
