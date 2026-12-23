# Cloudflare

## Overview

The `cloudflare` module works with one Cloudflare account. It publishes services
of your hosts through Cloudflare tunnels, and it shows and changes the
[DNS records](#dns-records) of your domains.

The tunnels are remotely managed: the controller keeps a tunnel's configuration
at Cloudflare, not in a file on a host. The module creates tunnels, runs a
connector container for each tunnel on a host, and publishes public hostnames
through them. No inbound port opens on any host, because each connector dials
out to Cloudflare.

Darkpanel names the tunnels it creates `darkpanel-<change id>`. The connector of
a tunnel runs as the container `darkpanel-cloudflared-<tunnel id>`, from a
cloudflared image pinned by its digest. It reads its token from a file that is
mounted into the container, never from its environment or its command line. The
token is write-only: you give it to Darkpanel when you connect the account, and
no API call and no page shows it again.

## Before you start

- A Cloudflare account, and its account ID: 32 lower-case hexadecimal digits.
- An API token for that account with these permissions, as the Cloudflare
  dashboard names them:
  - **Cloudflare Tunnel: Edit** on the account.
  - **Zone Read** on the zones you will use.
  - **DNS: Edit** on the zones you will use.

  The token is at most 512 bytes and holds no space or control character.
- Docker on each host that runs a connector.

Connecting probes what the token can read, which are the tunnels of the account
and its zones, and reports each of those capabilities as `ok` or `missing`. It
reports the two write capabilities, `tunnels.write` and `dns.write`, as
`unverified`, because a probe would have to write. Each becomes `ok` with the
first write of its kind, and `missing` when Cloudflare refuses a write because
the token lacks the permission. `dns.write` then names the domain, as in
`not for example.org`, and only a write in that domain makes it `ok` again.

Cloudflare offers no protection against two clients that change one tunnel at
once, so you must not edit a tunnel that Darkpanel created in the Cloudflare
dashboard or with another client. Darkpanel keeps a hash of the configuration it
last wrote. When it finds a different configuration before a write, it reports
drift with `cloud.conflict` and writes nothing, until you accept that
configuration with `cloudflare tunnel adopt`. A check every 5 minutes looks for
drift in the tunnels that have hostnames, and for the health of each hostname.
The Tunnels and Hostnames pages show the result.

This protects you only from changes made before Darkpanel reads. A write that
another client makes between Darkpanel's read and its own write is overwritten
without trace. The DNS record delete and the configuration write are
read-then-write checks, not compare-and-swap, and the window is one API round
trip. The plans of `cloudflare hostname add` and `remove` say so.

## Use it in the web UI

The page is `/cloudflare`. Five links at its top open its pages.

- **Account**: a form for the **Account ID** and the **API token**, with the
  permissions the token needs listed above the **Connect** button. The token
  field is cleared when the dialog closes. Once an account is connected, the page
  shows its ID, when it was connected and the **Token capabilities**. A
  **Disconnect** button and an **Abandon pending cleanup** checkbox end the
  connection.
- **Tunnels**: a table of each tunnel's name, status, connections, number of
  hostnames, **Configuration** (**In sync**, or **Changed outside Darkpanel**)
  and creation time. **Create tunnel** adds one. A row has **Delete**, and
  **Accept configuration** while the tunnel has drifted.
- **Connectors**: choose a host, and the page lists the connectors on it with
  their container and state, and a **Stop** button for each. **Deploy
  connector** runs a connector for a tunnel, or for a new tunnel it creates
  first.
- **Hostnames**: a table of each hostname, tunnel, service, state, health and
  last check, with a **Remove** button. The state is the step of an add or a
  removal that the hostname has reached, and **active** when it is done. The
  health is **ok**, **rule missing**, **record missing**, **record changed** or
  **unknown**. **Add hostname** takes the tunnel, the hostname, the service,
  and a checkbox that turns off the verification of the origin's TLS
  certificate.
- **DNS**: a table of the domains that the token may read, with their state and
  who answers for them. A domain leads to its records. [DNS
  records](#dns-records) explains the pages.

The page of a container in the docker module has an **Expose via tunnel**
action. It asks for the tunnel, the network, the port and the hostname.

## Use it from the CLI

Commands reach the controller with an API token, which [Create the first
admin](../first-admin.md#next-an-api-token-for-the-cli) explains how to create. Each
command below is the generated command of one action, and the [Cloudflare API
reference](../../api/cloudflare.md) lists its input and output.

A compensable action asks nothing, and you can undo it with
`darkpanel change undo <id>` unless its row says otherwise. An irreversible
action asks you to type a phrase, which the last column names; `--confirmation`
gives it on the command line. A composite runs several actions in order and
cannot be undone with `change undo`. When a step of an adding composite fails,
the engine undoes the finished steps in reverse. When a step of a removing
composite fails, you repair it with `darkpanel change repair <id>`, which
repeats the steps.

| Action | Command | What it does | Asks you |
|---|---|---|---|
| `cloudflare.account.connect` | `darkpanel cloudflare account connect` | Connects the Cloudflare account with an API token. | Nothing. Undo deletes the stored account, unless cleanup is pending. |
| `cloudflare.account.disconnect` | `darkpanel cloudflare account disconnect` | Disconnects the Cloudflare account and deletes the stored token. | You type the account ID. |
| `cloudflare.account.get` | `darkpanel cloudflare account get` | Shows the connected Cloudflare account. | Nothing; it only reads. |
| `cloudflare.tunnel.create` | `darkpanel cloudflare tunnel create` | Creates a remotely managed Cloudflare tunnel. | Nothing. Undo deletes the row and then the tunnel, each only while nothing uses it. |
| `cloudflare.tunnel.delete` | `darkpanel cloudflare tunnel delete` | Deletes a managed Cloudflare tunnel. | You type the tunnel's name. |
| `cloudflare.tunnel.list` | `darkpanel cloudflare tunnel list` | Lists the managed Cloudflare tunnels. | Nothing; it only reads. |
| `cloudflare.tunnel.adopt` | `darkpanel cloudflare tunnel adopt` | Accepts a Cloudflare tunnel's current configuration as expected. | Nothing. Undo restores the earlier hash and drift mark. |
| `cloudflare.hostname.add` | `darkpanel cloudflare hostname add` | Routes a public hostname to a service through a managed Cloudflare tunnel. | Nothing. Undo with `change undo`. |
| `cloudflare.hostname.remove` | `darkpanel cloudflare hostname remove` | Removes a public hostname's DNS record and ingress rule. | Nothing. `change undo` does not apply; `cloudflare.hostname.add` puts a hostname back. |
| `cloudflare.hostname.list` | `darkpanel cloudflare hostname list` | Lists the public hostnames of the managed Cloudflare tunnels. | Nothing; it only reads. |
| `cloudflare.zone.list` | `darkpanel cloudflare zone list` | Lists the domains the token may read, and whether their records can be changed here. | Nothing; it only reads. |
| `cloudflare.zone.get` | `darkpanel cloudflare zone get` | Shows one domain: its name servers, how many records it holds and may hold, DNSSEC, and the 10 newest changes of its records made here, those of tunnel host names included. | Nothing; it only reads. |
| `cloudflare.zone.export` | `darkpanel cloudflare zone export` | Reads the DNS records of a domain as a BIND zone file, without the SOA record and the domain's own NS records. With `--json` the field `text` is that file; without it the command prints the file in one line, with its line breaks and tabs escaped. | Nothing; it only reads. |
| `cloudflare.record.list` | `darkpanel cloudflare record list` | Lists the DNS records of a domain, up to 5,000, and says which of them cannot be changed here and why. | Nothing; it only reads. |
| `cloudflare.record.create` | `darkpanel cloudflare record create` | Adds a DNS record of the kind A, AAAA, CNAME, MX, TXT, SRV, CAA or NS to a domain. | Nothing. Undo deletes the record. |
| `cloudflare.record.update` | `darkpanel cloudflare record update` | Changes the value, name, TTL, proxy or comment of a DNS record of one of these kinds. What you leave out stays as it is, but switching the proxy on also sets the TTL to automatic. | Nothing. Undo writes the old values back. |
| `cloudflare.record.delete` | `darkpanel cloudflare record delete` | Deletes a DNS record of any kind. | Nothing. Undo creates the record again, with a new ID. |
| `cloudflare.connector.run` | `darkpanel cloudflare connector run` | Runs the cloudflared connector of a tunnel in a Darkpanel-owned container on this host. | Nothing. Undo with `change undo`. |
| `cloudflare.connector.stop` | `darkpanel cloudflare connector stop` | Stops the cloudflared connector of a tunnel and removes its container, token file and record from this host. | Nothing. `change undo` does not apply; `cloudflare.connector.run` runs a connector again. |
| `cloudflare.connector.list` | `darkpanel cloudflare connector list` | Lists the Cloudflare tunnel connectors of this host and the state of their containers. | Nothing; it only reads. |
| `cloudflare.network.attach` | `darkpanel cloudflare network attach` | Joins the tunnel's connector to a Docker network and records the claimant that needs it. | Nothing. Undo with `change undo`. |
| `cloudflare.network.detach` | `darkpanel cloudflare network detach` | Releases a claimant's network claims on the tunnel's connector. | Nothing. Undo with `change undo`. |
| `cloudflare.connector.deploy` | `darkpanel cloudflare connector deploy` | Runs a tunnel's connector on a host, creating the tunnel first when none is named. | Nothing. |
| `cloudflare.expose.container` | `darkpanel cloudflare expose container` | Attaches a tunnel's connector to a container's network and routes a hostname of the tunnel to the container. | Nothing. |
| `cloudflare.expose.remove` | `darkpanel cloudflare expose remove` | Removes an exposed container's hostname and the network claims of its exposure. | Nothing. |

An action that runs on one host takes `--host <id or name>`; you can leave it
out when you have only one host. These are the agent-side actions: `connector
run`, `connector stop`, `connector list`, `network attach` and `network detach`.
An action whose input names `hostId` takes `--host-id` and runs on the
controller: `connector deploy`, `expose container` and `expose remove`. The
others run on the controller and take no host. `--yes` skips the
`Apply? [y/N]` question. `--local` sends an agent-side command to the agent
socket of the host you are on, as root, when the controller cannot be reached.
On the controller, `--tunnel` takes a tunnel's ID or its name. The agent-side
commands take the tunnel's ID, which is a lower-case UUID.

The API token is a secret, so `account connect` has no flag for it. It reads the
token without echo on a terminal, or one line from standard input:

```sh
darkpanel cloudflare account connect --account-id <account-id> < <token-file>
darkpanel cloudflare connector deploy --host-id <host-id>
darkpanel cloudflare hostname add --tunnel <tunnel> --hostname app.example.com \
  --service http://203.0.113.10:8080
darkpanel cloudflare expose container --host-id <host-id> --tunnel <tunnel> \
  --container web --network app --port 8080 --hostname web.example.com
```

### Connect and disconnect

A second `account connect` while an account is connected is refused with
`request.invalid_input`. To use another token, disconnect first.

A permission that the token lacks needs no other token. Add it to the token in
the Cloudflare dashboard, where its value stays the same, and try again.

`account disconnect` is irreversible and deletes the stored token. It leaves the
tunnels, the hostnames and the connectors in place, but while no account is
connected every change that needs Cloudflare refuses with `cloud.not_connected`.
It refuses with `cloud.cleanup_pending` while Darkpanel still has a cleanup
pending on the account, and lists each item: a hostname that is not in the phase
`active`, which means an add or a removal is in progress, a change of a DNS
record that is in progress, and an unresolved effect of a Cloudflare change.
Finish them first, or give them up with `--abandon-cleanup`.

### Tunnels and connectors

`tunnel delete` refuses with `cloud.conflict` while hostnames are routed through
the tunnel, in any phase, and while connectors are connected to Cloudflare.
Remove the hostnames and stop the connectors first. It then deletes the tunnel
at Cloudflare, and Darkpanel's record of it.

`connector deploy` creates a tunnel when you name none, reads the tunnel's token
inside the controller, and runs the connector on the host with it. No command
shows the token. `connector run` takes the token as a secret, from a terminal or
standard input, and refuses a connector already deployed for the tunnel and a
container of the connector's name that already exists. The connector container
restarts unless it is stopped.

`connector stop` removes the container, its token file and its record. It
refuses with `docker.in_use` while an exposure still has the connector attached
to a network, and with `docker.owned` for a container of that name that the
module did not label. Remove the exposures with `expose remove`, or release a
claim whose hostname is already gone with `network detach`.

### Public hostnames

`hostname add` takes a hostname and a service.

- The hostname is lower case: letters, digits, hyphens and dots, at most 253
  characters, with at least two labels of 1 to 63 characters that neither start
  nor end with a hyphen.
- The service is `http_status:` and a code from 100 to 599, or an `http`,
  `https`, `tcp` or `ssh` URL with a host and a port. It has no user, path,
  query or fragment. `--no-tlsverify` turns off the check of the origin's
  certificate.

It refuses with `request.invalid_input` a hostname that Darkpanel already
manages, a hostname that no zone of the account holds, a hostname that the
tunnel already has a rule for, and a hostname for which its zone already has a
DNS record. It checks for drift first.

A new hostname takes its name out of the wildcard record that answers it, such
as `*.example.com`, and puts it behind Cloudflare's proxy. So the add refuses
with `cloudflare.record_locked` a hostname that agents dial, that a DERP server
or a [Headscale](headscale.md) server has, or that the panel is exposed at, and
one that would take the address away from such a name below it. It also refuses
while it cannot read which names are in use. A name that only offline hosts dial
can be taken, and the plan says so. It also names the hosts whose agents do not
say which address they dial. The [panel exposure](panel.md) shows no such lines,
so it refuses a name of offline hosts as well.

The add then inserts the rule before the catch-all `http_status:404` that every
tunnel configuration ends with, and creates a proxied CNAME to
`<tunnel id>.cfargotunnel.com`, with the comment `darkpanel:<change id>`.
`hostname remove` deletes only the record and the rule that Darkpanel recorded.
It refuses with `cloud.conflict` when the record no longer matches what Darkpanel
made, its name included, when the hostname is still being added, and when the
tunnel's configuration has drifted. Change such a record back or delete it at
Cloudflare, then remove the hostname again.

While a hostname is added or removed, no DNS record of that name changes, and
the other way round: the second change is refused with `lock.held`. Darkpanel
writes one DNS record at a time. A change that has waited 10 seconds for another
one ends with `lock.held` too, and has written nothing.

### Expose a container

`expose container` attaches the connector of the tunnel to the container's
network, then adds a hostname whose service is `http://<container>:<port>`.
Unlike the Nginx Proxy Manager route, it requests no certificate.

The connector must run on the host you name; otherwise the change refuses with
`cloudflare.connector_missing`. That code also means that the connector's
container does not exist. The connector reaches the container by name, so the
container must be on the network you name, and that network must be a
user-defined bridge network. The default `bridge` network, `host`, `none` and
networks of other drivers do not qualify. Otherwise the change refuses with
`cloudflare.unsupported_target`: connect the container to a user-defined network
first. Attachments are claim based, as for [Nginx Proxy Manager](npm.md):
removing one exposure never detaches a network that another exposure uses.

A Headscale server cannot be reached through a tunnel, which removes the upgrade
that its devices sign in with. So the change also refuses with
`cloudflare.unsupported_target` its container, `darkpanel-headscale`, and a
hostname whose service leads to it by name or by address. [Publish
it](headscale.md#deploy-a-server) through Nginx Proxy Manager instead.

`cloudflare.reserved` refuses a hostname whose service is an address in the panel
network `172.31.255.0/24`, or a name that resolves into it, or a name whose
lookup fails for another reason than "not found", because then the controller
cannot tell. Only the [panel exposure](panel.md) may add such a hostname, and
only it may remove one whose service is an address in that network.

## DNS records

Darkpanel shows every DNS record of the domains that the token may read, and
adds, changes and deletes them one at a time. Each change has a plan that says
what else it would affect, and an undo. Nothing is kept here: every page and
every command asks Cloudflare.

Only admins see the pages and change records. An API token of an admin reads the
records with the scope `read` as well, their comments included. What a record
answers is public, but its comment is not, so keep secrets out of comments.

Darkpanel does not import or scan records, change several at once, add or delete
a domain, change DNSSEC, or follow an address that changes.

### The pages

**DNS** lists the domains. Choose one to see its records.

- **Find records** searches the names, the values and the comments. An
  international name is found as you write it, such as `bücher`. **Type** shows
  the records of one kind.
- **Add record** asks for a record of the kind A, AAAA, CNAME, MX, TXT, SRV, CAA
  or NS. **Name** is the part before the domain; `@` or nothing stands for the
  domain itself. **Use a host's address** fills in the public address of a host
  that is online, if the host has one of its own.
- The menu of a row has **Details**, **Edit** and **Delete**. Records of other
  kinds than these eight can be deleted, but not edited. To change the kind of a
  record, delete it and add a new one.
- **Recent changes** lists the 10 newest changes of the domain that were made in
  Darkpanel. **View change** opens one, and there you can undo it.
- **Download a copy** saves the records as a BIND zone file, without the SOA
  record and the domain's own NS records. Take one before you change much: an
  undo brings back one record, not a whole domain.
- **Refresh** reads again. The page says when it last did. It reads by itself
  when it opens and when a change of the Cloudflare module or of the panel
  exposure has ended, but it does not notice what else is changed meanwhile, at
  Cloudflare or in Darkpanel.

The records of a domain can be changed only while Cloudflare alone answers for
it. They are shown only until Cloudflare's name servers are set at your
registrar, after the domain has moved away, and when another provider answers
for it or it is a copy of another server. The page says which of these it is. A
domain that is paused at Cloudflare can be changed, but all its records answer
as DNS only until you resume it there, so the addresses of its servers are
public.

### The commands

`record list` prints the ID of each record. `record update` and `record delete`
take it, with the full name that the record has now: a name that is not the
record's is refused, so a mistyped ID does no harm. What you do not give to
`record update` stays as it is, and `--new-name` renames the record.

```sh
darkpanel cloudflare record list --zone example.com --name www.example.com
darkpanel cloudflare record create --zone example.com --type A \
  --name www.example.com --content 203.0.113.10 --proxied
darkpanel cloudflare record create --zone example.com --type TXT \
  --name example.com --content "v=spf1 include:_spf.example.net ~all"
darkpanel cloudflare record update --zone example.com --record <record-id> \
  --name www.example.com --content 203.0.113.11
darkpanel cloudflare record update --zone example.com --record <record-id> \
  --name www.example.com --proxied=false --override cloudflare.origin
darkpanel cloudflare record delete --zone example.com --record <record-id> \
  --name www.example.com
```

The commands take full names, and an international one in Punycode, such as
`xn--bcher-kva.example.com`. The form in the web UI converts it by itself.

### Texts, TTLs and comments

- The text of a TXT record is typed plain or in quotation marks: `v=spf1 -all`
  and `"v=spf1 -all"` store the same. A text that begins with a quotation mark
  is read as quoted strings, so `"a" "b"` are two of them; write `\"` for a
  quotation mark inside one. Darkpanel splits a long text every 255 characters,
  because DNS allows no longer string.
- The TTL is automatic, or 60 to 86400 seconds. On the command line `--ttl 1`
  stands for automatic. A proxied record always has the automatic one.
- A comment holds up to 100 characters. Darkpanel ends the comment of a record
  that it adds with the mark `darkpanel:<change id>`, unless yours is longer
  than 63 characters. You see the mark at Cloudflare and not in Darkpanel. Leave
  it there: by it Darkpanel finds the record when Cloudflare's answer was lost.

### What a change checks

For the plan, and once more just before the write, Darkpanel reads the whole
domain and compares what its names answer before and after the change. What the
change would harm besides its own record fails a guard. Then nothing is written
until you override the guard: with the tick **Override** in the review, or with
`--override` and the guard's ID on the command line.

| Guard | It fails when |
|---|---|
| `cloudflare.mail` | Mail is affected: a name loses its last MX record, the host that an MX or SRV record points to gets another address or gets behind the proxy, an SPF, DKIM or DMARC record changes, or a name would have two SPF records. |
| `cloudflare.names` | Other names are affected: the domain itself or `www` stops answering, a wildcard or a delegation changes, a CNAME loses its target, or a name that Darkpanel uses gets or loses one of several addresses. |
| `cloudflare.certificates` | The CAA records would no longer allow Let's Encrypt, where Nginx Proxy Manager and DERP servers get their certificates. |
| `cloudflare.origin` | An address that is hidden behind the proxy becomes public. An undo cannot hide it again. |

Other effects are lines of the plan and stop nothing, such as how long resolvers
keep the old answer. When you change or delete an address or a CNAME in the web
UI, the page also asks the hosts that are online whether their Nginx Proxy
Manager serves the name, and says so beside the plan. The CLI does not ask.

### Records that are locked

A lock beside the name of a record marks one that cannot be changed here. It
says why. A change is refused with `cloudflare.record_locked`, and no override
helps:

- Cloudflare manages some records itself, such as those of Email Routing.
- The record of a tunnel hostname is changed on the **Hostnames** page, and that
  of the panel's own tunnel with the [panel exposure](panel.md).
- Something in Darkpanel needs the name: the panel is exposed at it, connected
  agents dial it, a DERP server has a Let's Encrypt certificate for it, or it
  leads to a [Headscale](headscale.md) server that this controller made. A
  change that would leave such a name none of its addresses is refused, also
  when they come from a wildcard or a CNAME. So is one that puts a name of
  agents, of a DERP server or of a Headscale server behind the proxy, which
  passes neither the traffic of the first two nor the upgrade that devices of
  the last sign in with. The TTL and the comment of such a record can be
  changed.

When all the hosts that dial a name are offline, or a Headscale server's name
does not lead to it, nobody can be cut off, and the guard `cloudflare.names`
fails instead. An agent of an older version does not say which address it dials.
The plan then names its host: update that agent first, or make sure that the
name is not the one it dials.

While the controller cannot read which names are in use, it changes no record.
The page says so, and the controller's log says why.

### Give a name in use another address

1. Add a record of the same name and kind with the new address.
2. Check that the new address answers as the old one does.
3. Delete the record with the old address.

Both changes fail the guard `cloudflare.names`, because the name answers with
another address from then on; override it. The name that agents dial gets
another address in the same way, while the controller answers at both. Beside a
CNAME record there is no room for an address, so change that record at
Cloudflare. For a name that only a wildcard answers, first add the record of the
wildcard under the name itself.

### Move the controller to another server

An agent dials the address that its enrollment token gave it. When that is a
name, the name has to lead to the new server, and the old controller refuses to
change it while an agent that dials it is connected.

1. [Restore the controller](../../runbook.md#restore-from-backup) on the new
   server.
2. [Release its quarantine](../administration.md#settle-the-restore-quarantine).
   Until then it refuses every change with `core.quarantined`.
3. Change the record there. No agent that dials the name reaches this controller
   yet, so the guard `cloudflare.names` fails instead, and you can override it.
   The agents connect by themselves once the name gives them the new address.

A quarantined record that names an agent can be settled only while that agent is
connected. If there is one, change the DNS record at Cloudflare before you
release the quarantine, so that the agents can connect.

### Undo a change

The page of a change and `darkpanel change undo <id>` take it back: the added
record is deleted, the old values are written back, or the deleted record is
created again, with a new ID at Cloudflare.

An undo is refused, and the change stays as it was, when:

- the record is gone or was changed since, here or at Cloudflare
  (`cloud.conflict`), or a later change of another record took the same name
  (`core.undo_conflict`);
- the old record no longer fits: another record excludes it (`cloud.conflict`),
  or the domain is full (`cloudflare.record_quota`);
- something that came after the change needs the record as it is now, such as an
  MX record that points to it (`cloud.conflict`). The message names the button
  that makes the same change with a guard you can override;
- a name in use would lose its address, or the token may no longer change the
  records of the domain (`cloudflare.record_locked`);
- Cloudflare does not answer.

What the change itself affected when you made it does not stand in the way. You
can take back a domain's first MX record right after you added it, for example.
Nor does a later edit that changed nothing: it writes nothing at Cloudflare.

### When Cloudflare's answer is lost

An addition or an edit whose answer is missing is never sent again. Darkpanel
looks for the record instead, and in most cases finds out what happened. If not,
the change ends in `needs_repair` and only its names stay locked, so the other
names of the domain can still be changed. The row `cloud.uncertain_outcome`
[below](#when-something-goes-wrong) says what to do. Until then an update of the
controller's host is refused, as for every change that needs repair.

### Limits

- A domain with more than 5,000 records is shown up to that number, and none of
  its records can be changed here.
- The pages and commands that read from Cloudflare send at most 600 requests in
  5 minutes, half of what Cloudflare allows. Opening a domain takes 5. Changes
  and undos do not count.
- A change that somebody makes at Cloudflare between the last check and the
  write is not noticed.
- Tags, CNAME flattening and other settings of a paid plan cannot be set here. A
  change keeps them, and the undo of a deletion puts them back.
- An account can switch proxying off for all its domains. The token cannot read
  that, so their records still read **Proxied**.

## What it changes on the host

- The connector container `darkpanel-cloudflared-<tunnel id>`, with the label
  `darkpanel.module=cloudflare` and a restart policy of `unless-stopped`. It
  joins the Docker networks of the exposures that need it.
- One token file for each connector in
  `/var/lib/darkpanel/agent/cloudflare-tokens`, named `<tunnel id>.token`, mode
  0400, owned by the user and group of the image. The container mounts it
  read-only.
- Records in the agent's database: each connector, with a sealed copy of its
  token, and the network claims.

At Cloudflare, outside the host, the module creates the tunnels, the ingress
rules of their configuration and the CNAME records of the hostnames. A change of
a DNS record is written at Cloudflare only and touches no host.

`sudo darkpanel uninstall` removes the token directory, as the host's ownership
manifest lists it. It does not remove Docker objects, so the connector containers
outlive it, and they are leftovers. Stop each connector with `cloudflare
connector stop` first. Uninstall does not touch the tunnels and records at
Cloudflare either; delete the hostnames and tunnels with the commands above
before you uninstall.

## When something goes wrong

| Code | What it means here | What you do |
|---|---|---|
| `cloud.not_connected` | No Cloudflare account is connected. | Connect one with `cloudflare account connect`. |
| `cloud.auth_failed` | Cloudflare rejected the token: it answered 401, or its error 9109 for an invalid token. | Disconnect, then connect again with a valid token. |
| `cloud.permission_missing` | Cloudflare answered 403: the token lacks a permission this change needs. | Add the permission to the token at Cloudflare, where its value stays the same, or disconnect and connect with a token that has it. |
| `cloud.rate_limited` | Cloudflare was asked too often and refuses for a while: it answered 429, or its error 971. Or Darkpanel itself has sent 600 requests in 5 minutes to read domains, records and tunnels: that is half of what Cloudflare allows, and the other half stays free for changes and for you. | Wait 5 minutes, then try again. If a change needs repair, run `darkpanel change repair <id>` then instead. |
| `cloud.unavailable` | Cloudflare could not be reached or answered with an error, for a read or a delete, after retries. | Try again later. |
| `cloud.conflict` | The state at Cloudflare is not what Darkpanel expects: a tunnel's configuration changed outside Darkpanel; a tunnel you delete still has hostnames or connectors; a record or rule that an undo or a removal would change was changed by someone else; the undo of a DNS change would hit something that came after it; or Cloudflare answered 409 or 412. | Read the message. For drift, check the configuration at Cloudflare, then accept it with `cloudflare tunnel adopt`. |
| `cloud.uncertain_outcome` | A write failed in a way that leaves its result unknown: it may still have committed. | Wait for the commit window of 10 minutes, then run `darkpanel change effects <id>` and `darkpanel change resolve`, and end the change with `darkpanel change repair <id>`. For a DNS record, `reconcile` takes the change back, and `accept` keeps what is there now. Only `accept` is left once somebody else has changed the record, or made a deleted one again with other values: `reconcile` would undo their work. |
| `cloud.cleanup_pending` | Darkpanel still has cleanup pending on the account. The refusal lists each item. | Finish the items, or add `--abandon-cleanup` to give them up. |
| `cloudflare.record_locked` | A DNS record cannot be changed here, or a hostname cannot be taken: Cloudflare or something in Darkpanel depends on it, the domain cannot be changed here, or the token may not write to it. | Read the message. It names who needs the record or the hostname, and what helps. |
| `cloudflare.record_quota` | The domain holds as many DNS records as its Cloudflare plan allows, so a record cannot be added, nor a deletion undone. | Delete records that nobody needs, or change the domain's plan at Cloudflare. |
| `cloudflare.reserved` | The service of a hostname is in the panel network, and the change is not the panel exposure's. | Use the panel exposure, or another service. |
| `cloudflare.unsupported_target` | The network is not a user-defined bridge network, or the container is not on it. Or the target is a Headscale server, whose devices cannot sign in through a tunnel. | Connect the container to a user-defined network. Publish a Headscale server through Nginx Proxy Manager. |
| `cloudflare.connector_missing` | No connector of the tunnel is deployed on the host, or its container does not exist. For the panel exposure, it also means that the container is not the module's or is not running. | Run `cloudflare connector deploy` for that host. |
| `lock.held` | Another change holds the hostname or the name of the DNS record, or another DNS record was still being written after 10 seconds. | Try again when that change has ended. |
| `request.invalid_input` | An input is wrong: for example the account ID, the token, a hostname, a service, or a second account. | The message names the field. Correct it. |
| `docker.in_use` | An exposure still has the connector attached to a network. | Remove the exposure first. |
