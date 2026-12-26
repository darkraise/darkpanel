# Firewall

The `firewall` module manages UFW, Ubuntu and Debian's firewall, on a host.
It adds and removes rules, sets UFW's defaults and logging, keeps a snapshot
before every change, protects published Docker ports, and shows which of a
host's listening ports each kind of client can reach. Every change comes with
a safety net: the module predicts the result before it applies, refuses a
change that would cut your own access, and reverts the change by itself unless
you confirm it. The module runs in the agent on each host. Its page in the web
interface is `/hosts/<id>/firewall`, with the subpages `snapshots` and
`exposure`.

## Requirements

The host needs these, or the module reports itself unavailable with the
reason:

- UFW installed at `/usr/sbin/ufw`, version 0.35 or later. Darkpanel keeps its
  rules apart from yours with a tag in the rule comment, and comments need
  0.35. `sudo apt install ufw` installs it and does not turn the firewall on.
- The `iptables-save` and `iptables-restore` tools of the variant UFW uses,
  legacy or nft. The `ip6tables` tools are optional.
- When the kernel's `nf_tables` module is loaded, the `nft` command from the
  `nftables` package. Without it the host counts as an unsupported
  configuration, because Darkpanel cannot read every rule.

Without UFW, the Firewall tab says "UFW is not installed" and leads to the
**Packages** tab of the [System](system.md) page: install the package `ufw`
there. That does not turn UFW on. The tab says the same soon after somebody
removed UFW on the host.

The Docker integration needs more, which "Docker integration" below lists.
Commands for a host take `--host <host>`; you can leave it out when you have
one host.

## Actions and resources

Every action that changes the firewall is revertible: it is undone by the
revert timer unless you confirm it. When you apply a change on the command
line, `--yes` skips the `Apply? [y/N]` question. `--confirm` confirms the
change at once, and `--confirm-timeout` sets the seconds the change waits,
from 10 to 900; "Auto-revert" explains both.

| Name | Command | Kind | Minimum scope | What it does |
|---|---|---|---|---|
| `firewall.status` | `darkpanel firewall status get` | Read | `read` | Shows the configured and loaded state, every rule with its origin, and whether UFW is active, in sync and supported. |
| `firewall.rule.add` | `darkpanel firewall rule add` | Revertible | `operate` | Adds one rule. |
| `firewall.rule.delete` | `darkpanel firewall rule delete` | Revertible | `operate` | Deletes one rule by id. |
| `firewall.rules.apply` | `darkpanel firewall rules apply` | Revertible | `operate` | Adds up to 256 rules and deletes up to 256 in one change. |
| `firewall.state.enable` | `darkpanel firewall state enable` | Revertible | `operate` | Turns UFW on. |
| `firewall.state.disable` | `darkpanel firewall state disable` | Revertible | `operate` | Turns UFW off. |
| `firewall.state.repair` | `darkpanel firewall state repair` | Revertible | `operate` | Brings UFW's loaded state to what its configuration describes, or repairs a change whose revert failed. |
| `firewall.defaults.set` | `darkpanel firewall defaults set` | Revertible | `operate` | Sets the default policies for incoming, outgoing and routed traffic. |
| `firewall.logging.set` | `darkpanel firewall logging set` | Revertible | `operate` | Sets UFW's logging level. |
| `firewall.snapshots` | `darkpanel firewall snapshots get` | Read | `read` | Lists the snapshots, newest first. |
| `firewall.snapshot.compare` | `darkpanel firewall snapshot compare` | Read | `read` | Compares two snapshots, or one with the host now. |
| `firewall.snapshot.restore` | `darkpanel firewall snapshot restore` | Revertible | `operate` | Restores a snapshot. |
| `firewall.docker` | `darkpanel firewall docker get` | Read | `read` | Shows what the Docker integration sees, which [firewall backend](#dockers-firewall-backend) Docker uses, whether the integration is on and healthy, and its container rules. |
| `firewall.docker.enable` | `darkpanel firewall docker enable` | Revertible | `operate` | Turns the Docker integration on. With `pinBackend` it also keeps Docker on iptables. |
| `firewall.docker.disable` | `darkpanel firewall docker disable` | Revertible | `operate` | Turns the Docker integration off and removes what it put in place. |
| `firewall.docker.repair` | `darkpanel firewall docker repair` | Revertible | `operate` | Writes and loads the integration's rules again, and restarts UFW when the differences reach outside Darkpanel's own. With `pinBackend` it only keeps Docker on iptables, with `gateOnly` it only loads Darkpanel's table for nftables. |
| `firewall.docker.set-sources` | `darkpanel firewall docker set-sources` | Revertible | `operate` | Sets the private sources and the forward exemptions. |
| `firewall.container.allow` | `darkpanel firewall container allow` | Revertible | `operate` | Allows a source to a published container port. |
| `firewall.container.deny` | `darkpanel firewall container deny` | Revertible | `operate` | Denies a source range on an allowed container port. |
| `firewall.container.remove` | `darkpanel firewall container remove` | Revertible | `operate` | Removes an allowance or a deny. |
| `firewall.containers.apply` | `darkpanel firewall containers apply` | Revertible | `operate` | Applies a list of container allowances, denies and removals in one change. |
| `firewall.exposure` | `darkpanel firewall exposure get` | Read | `read` | Lists every listening port with who can reach it. |

## How it works

UFW has two states, and Darkpanel reads both:

- The configured state is what UFW's files say: `/etc/ufw/ufw.conf`,
  `/etc/default/ufw`, the rules in `/etc/ufw/user.rules` and `user6.rules`, and
  the framework files `before*.rules` and `after*.rules`.
- The loaded state is what the kernel is running, read with `iptables-save`
  and `ip6tables-save`, plus the live values of the sysctl keys that UFW
  applies.

A host is in sync when the loaded state is the one UFW would produce from the
configured state. The status shows `inSync`, and lists the chains that differ
when it is false.

Two conditions limit what you can change:

- A host with an unsupported configuration refuses every change with
  `firewall.unsupported_configuration`. That includes an executable
  `before.init` or `after.init` script in `/etc/ufw`, `MANAGE_BUILTINS=yes`,
  rules in the other iptables variant, an nftables table that Darkpanel does not
  know, and sysctl settings that affect filtering outside the keys Darkpanel
  knows. The status names the reason. Of nftables tables Darkpanel knows its
  own, those that Docker writes (`docker-bridges` and `docker-overlay`) and the
  one of [fail2ban](fail2ban.md).
- A host that is out of sync fails the lockout guard for every change, and the
  failure cannot be overridden. The exception is a repair
  (`firewall.state.repair` or `firewall.docker.repair`) when the difference is
  in UFW's and Darkpanel's own chains. A repair plans from the loaded state, so
  it brings the host back in sync. Darkpanel's table for Docker counts here too:
  when the loaded one is not what its file says, the status lists it as the
  table `darkpanel_docker` of the family `inet`.

## Rules

A rule has these fields:

- `action`: `allow`, `deny`, `limit` or `reject`. `limit` applies to incoming
  rules only.
- `direction`: `in`, `out` or `route` for forwarded traffic.
- `proto`: `tcp`, `udp`, `any`, or `ah`, `esp`, `gre`, `ipv6` or `igmp`. The
  last five take no ports, and `ipv6` and `igmp` need family `v4`.
- `from` and `to`: `any`, an address or a CIDR, each with an optional
  `fromPort` or `toPort`: a port, a range `a:b`, or a comma list of at most 15
  multiport slots. Ranges and lists need `tcp` or `udp`.
- `inIface` and `outIface`: an interface name, `inIface` for incoming and
  routed rules and `outIface` for outgoing and routed rules.
- `family`: `v4`, `v6` or `both`. `both` is valid only when `from` and `to`
  are `any`. The form on the page takes the family from the address you type.
- `log`: `off`, `log` or `log-all`.
- `comment`: up to 64 characters from letters, digits, space and `:._/-`.

Darkpanel writes each rule through `ufw`, never into a file directly (only [many
container rules at once](#container-policy) are an exception), and tags it with
the comment `darkpanel:<id>`, followed by your comment. A rule without the tag
is a manual rule. The rules table shows each rule's origin as a badge,
`darkpanel` or `manual`.

Rules with the comment `WireGuard <network>` belong to a [WireGuard
network](wireguard.md#what-it-changes-on-the-host). Darkpanel adds and deletes
them with the network, without waiting for a confirmation. One that you delete
stays deleted, and the page of the network offers to put it back. A manual rule
that allows the same is left alone.

To add a rule, put it in a file:

```json
{"rule": {"action": "allow", "direction": "in", "proto": "tcp", "from": "any", "to": "any", "toPort": "443", "family": "both"}}
```

and run:

```sh
darkpanel firewall rule add --host <host> --input rule.json
```

Changing or deleting a manual rule needs your consent. Without it the plan
fails with `firewall.manual_required` and lists the manual rules the change
would touch. Add `--manual` to give the consent. The same applies to any change
that removes manual rules as a side effect, such as a UFW start with
`IPV6=no`, which discards IPv6 rules.

A manual rule that the model cannot express, such as one that uses a protocol
or option outside the list above, appears read-only with its raw tuple.
Darkpanel keeps it through every operation and counts it when it checks your
access.

UFW keeps one rule for the same traffic. A new rule that differs from an existing
one only in its action, logging or comment, such as a `deny` for a port that a
rule allows, would take its place. Darkpanel refuses it with
`request.invalid_input` and names the rule. Delete that one first, in a change
of its own, then add yours.

UFW goes by the first rule that matches a packet, and a new rule comes last. A
`deny` for one address therefore does nothing about a port that a rule before it
allows to everyone, and a `limit` nothing about one that an `allow` before it
lets in without a limit. The plan says so and names that rule. There are two
ways to put yours first:

- Delete the other rule, then add yours and the other one again, in this order,
  with one `firewall.rules.apply`. The deletion has to be a change of its own,
  because a batch adds its rules before it deletes any.
- Where that would cut your own access, as with the rule for SSH, put yours in
  front on the host, for example with
  `sudo ufw insert 1 deny from 192.0.2.7 to any port 22 proto tcp`. It is a
  manual rule then.

Neither is right where the rule before yours belongs to a
[container rule](#container-policy). To close a container's port to some
addresses, use `firewall.container.deny`.

An incoming rule does not decide about a port that Docker publishes, not even one
for every port: Docker sends such packets on to the container, and they never
reach UFW's incoming rules. The plan of a new rule names the published ports it
fits, with the container, and says what decides about them instead:

- While the [Docker integration](#docker-integration) is off, the port is open to
  everyone. Turn the integration on to filter it. Where Docker uses nftables,
  UFW's rules for routed traffic decide.
- While it is on, the [container rules](#container-policy) and the private
  sources decide.

A port that `docker-proxy` serves is an exception, for example over IPv6 on a
network without IPv6: there the rule does decide. A line of the plan then says
that it means the other family alone.

`firewall.rule.add` adds one rule, `firewall.rule.delete` removes one by its
id as the status lists it, and `firewall.rules.apply` adds and deletes a batch
as one change with one label.

A rule with the comment `ctr <id>` belongs to a [container rule](#container-policy),
which would draw it again. `firewall.rule.delete` and `firewall.rules.apply`
refuse to delete it with `request.invalid_input` and name the container rule to
remove. The button **Delete** of such a row in the rules table removes the
container rule, with every other rule drawn for it.

## Settings

- `firewall.state.enable` and `firewall.state.disable` turn UFW on and off.
  Turning it off while the Docker integration is on also removes the
  integration's chains, or its table where Docker uses nftables. Docker alone
  decides then, and published ports are open to everyone. UFW leaves the
  `FORWARD` policy at `ACCEPT`, so a host that forwards traffic does so for
  everyone, also when Docker had set `DROP`. `sudo iptables -P FORWARD DROP`
  brings that back.
- `firewall.state.repair` reloads UFW so the loaded state matches the
  configuration, and loads Darkpanel's table for Docker from its file when the
  two differ. You also use it to repair a change whose revert failed, as
  "Auto-revert" describes.
- `firewall.defaults.set` sets the default policies for incoming, outgoing and
  routed traffic to `ACCEPT`, `DROP` or `REJECT`. You can set one or all.
  Changing a default policy restarts UFW briefly. While the Docker integration
  is on and Docker uses nftables, routed traffic cannot be set to `ACCEPT`; see
  [UFW's default for routed traffic](#ufws-default-for-routed-traffic).
- `firewall.logging.set` sets the logging level to `off`, `low`, `medium`,
  `high` or `full`.

## The lockout guard

Before a change, the plan predicts the loaded state that the change leads to.
It then checks each flow you depend on against that state:

- SSH: a new connection from the address of each SSH session that is open now.
- On the controller's host, the request you are making to the web interface,
  whether it arrives directly or through an exposure such as Nginx Proxy
  Manager or a tunnel.
- On the controller's host, the connections of the agents to the agent
  listener, and each listening port of the controller process (the direct
  web interface, the runtime listener and the agent listener), reached from
  an internet address, or for the runtime listener from the proxy
  container, whether or not a client is connected now. Each connection the
  controller has accepted is checked too. This is what keeps a change made
  with `--local` on that host from cutting the web interface or the agent
  links.
- On an agent's host, the agent's outbound connection to the controller.
- Tailscale's own outbound traffic, when tailscaled runs.
- The UDP port of a WireGuard interface, when one of these sessions comes or
  leaves through its tunnel.

A flow passes only if it passes on every interface it could arrive on. When a
flow would be dropped, rejected or cannot be decided, the plan fails the guard
`firewall.lockout` with the code `plan.guard_failed` and names the flow.

On a WireGuard interface, whoever made it, only the addresses that its peers may
use can arrive. The guard asks about no others there, and checks a session that
comes through the tunnel on that interface alone. A listener at an address that
only such interfaces have is checked for their peers alone. A session whose
tunnel or address is gone protects nothing any more. When the guard cannot read
the peers, it takes every address for one that could arrive.

The guard knows only the flows above. The plan of a change that turns UFW or the
Docker integration on or off, or sets the integration's sources, also names the
listening ports that close or open for other hosts, such as `port 8000/tcp
(caddy) closes`, and the address family where only one changes. Add a rule first
for each port that is to stay open. The plan of turning UFW on also names the
published ports of containers that stay open to everyone, because Docker lets
them in past UFW; the [Docker integration](#docker-integration) filters them.

You can override the guard when you know better, for example when you reach
the host another way. On the command line, add `--override firewall.lockout`.
In the web interface, tick the checkbox in the change dialog. You cannot
override it on a host with an unsupported configuration, or on one that is out
of sync, because the prediction is not reliable there.

Tailscale SSH sessions are not firewall flows. The Tailscale module's guard
`tailscale.link` covers them.

After the apply, the module compares the loaded state with the prediction. A
difference fails the change with `firewall.prediction_mismatch` and reverts
it.

## Auto-revert

Every change stays pending until you confirm it. If you do not confirm within
the timeout, the agent reverts it. The default is 60 seconds, and
`--confirm-timeout` sets 10 to 900 seconds. The timer starts before the change
applies, so a hung apply or a restart of the agent still ends in a revert.

- On the command line, `--confirm` confirms the change as soon as it has
  applied. Without it, the change stays pending until its deadline. Run
  `darkpanel change confirm <id>` to keep it, or `darkpanel change revert <id>`
  to undo it now.
- In the web interface, the change dialog shows a countdown with Confirm and
  Revert buttons, and a field for the timeout.

A revert restores the snapshot taken before the change when nothing else
touched UFW in between. When someone edited UFW meanwhile, it undoes only the
change's own effects and leaves the other edits. If a revert cannot undo the
change completely and the host as it stands would cut a flow you depend on, the
module restores the whole snapshot even over those edits, because keeping you
connected comes first.

Two things can stay after a revert. While the Docker integration is on and Docker
uses nftables, Darkpanel's table for Docker stays loaded, with the container
rules from before the change. Without it a source that a rule denies would reach
its port after the next start of the host.

The revert of `firewall.state.enable` also sets the `FORWARD` policy back to
`DROP` where it was that before, as Docker sets it. The other thing that stays is
the kernel setting `accept_redirects`: UFW turns it off when it starts, as
`/etc/ufw/sysctl.conf` says, and it stays off until the next start of the host.

When a revert cannot finish, the change becomes `needs_repair`. Run
`darkpanel change repair <id>`; it plans `firewall.state.repair`. Its option
`outcome` is `restore`, the default, which returns the host to the snapshot,
or `keep`, which brings the host to the state the change intended. The change
page asks when the repair adds or removes manual rules, or stops traffic that the
host forwards for others. On the command line give
`--input '{"manual": true}'` to agree.

A change that waits to be confirmed or repaired holds the firewall. Until it has
ended no other change starts, and [the reconcile task](#the-reconcile-task) does
nothing.

## Snapshots

The module takes one snapshot before every change. A snapshot holds UFW's state
files, the Docker integration's container rules and settings, the integration
flag and, where there is one, Darkpanel's table for Docker. The first change on
a host also pins a snapshot called the baseline, which is never pruned. Besides
the baseline, the module keeps the newest 50 snapshots of changes you made and
the newest 10 of changes the `firewall.reconcile` task made, plus any that an
unconfirmed change or a change that needs repair still refers to.

- `firewall.snapshots` lists them. The web page `snapshots` shows the list.
- `firewall.snapshot.compare` shows what differs between two snapshots, or
  between one and the host now, as a plan lists changes.
- `firewall.snapshot.restore` restores one by `id`. Its plan lists every
  manual rule the restore would add or remove, and you need `--manual` to give
  your consent. A restore is revertible like any other change.

A snapshot also fits a host whose Docker has changed its firewall backend since:
the restore brings the container rules back and writes them the way the present
backend needs them. Where that is nftables and the integration is on afterwards,
a default of `ACCEPT` for routed traffic in the snapshot becomes `DROP`, and the
plan says so. The line that [keeps Docker on iptables](#keep-docker-on-iptables)
is not part of a snapshot. A restore leaves it alone, unless the integration is
off afterwards: then it goes. The repair of a change with `restore` goes by the
present backend in the same way.

While Docker does not answer, nobody can tell what the snapshot's container rules
come to. On a host with nftables the restore then loads Darkpanel's table as the
snapshot holds it, and the plan says so. The table follows the containers of today
once Docker answers. A snapshot without a table, from before Docker used
nftables, is refused until then with `firewall.unsupported_integration`.

## Docker integration

UFW alone does not protect ports that Docker publishes. Docker adds its own
rules ahead of UFW's, so a published port is open to the internet whatever your
UFW rules say. The Docker integration closes that gap: it writes a marked
block into `/etc/ufw/after.rules` and `after6.rules`, and the block sends
traffic for published ports through a gate that your rules govern.

Docker can also keep its rules in nftables. UFW then decides: its default for
routed traffic closes every published port and cuts the containers off, or opens
all ports, and each `ufw route` rule of yours makes an exception. The integration
puts the same gate into a table of its own there. [Docker's firewall
backend](#dockers-firewall-backend) describes what differs.

### What the integration needs

The status `firewall.docker` reports whether the host qualifies. UFW's default
incoming policy has to be `DROP` or `REJECT`. This holds for as long as the
integration is on, and the module refuses a change that would set it to
`ACCEPT`. The rest depends on the backend that Docker uses.

With iptables, Docker's default:

- Docker is version 28.0 or later.
- Docker's chains and UFW's chains are in the same iptables variant.
- Docker's protection of published ports in the `raw` table is loaded.

With nftables:

- Docker is version 29.10.0 or later, and not part of a Swarm.
- Docker has written its rules. The setting `"iptables": false` switches them
  off with either backend.
- No other rule uses the packet mark `0x1000000`, by which UFW knows what the
  integration lets through.
- No bridge of another program has a name that begins with `br-`, as Docker's do,
  and holds other characters than letters, digits, `_`, `-` and `.`.
- UFW's default for routed traffic is `DROP` or `REJECT`. Turning the
  integration on sees to that.

Otherwise the integration reports why and refuses to enable with
`firewall.unsupported_integration`. When an integration that is on is no longer
supported, and Docker uses nftables, Darkpanel still keeps its table loaded,
because it only closes ports, and changes nothing else. These reasons are about
nftables:

| Reason | What to do |
|---|---|
| `Docker <version> uses its nftables backend, which Darkpanel supports from Docker 29.10.0: update Docker, or set "firewall-backend" to "iptables" in <file> and restart Docker` | One of the two. |
| `Docker Swarm is on, which Darkpanel does not support with Docker's nftables backend` | [Go back to iptables](#go-back-to-iptables), or leave the Swarm. |
| `Docker's firewall rules are switched off ("iptables": false in <file>)` | Take the setting out and restart Docker. |
| `UFW's iptables variant is not known` | `iptables --version` has to end in `(nf_tables)` or `(legacy)`. Install the `iptables` package of your distribution. |
| `install the nftables package so Darkpanel can read every rule` | Run `sudo apt install nftables`. |
| `the packet mark 0x1000000 is used by a rule that is not Darkpanel's: <rule>` | Give that rule another mark. Docker's option `bridge-accept-fwmark` makes such a rule too. |
| `interface "<name>" is not Docker's, and Darkpanel's table would take it for Docker's: its name has other characters than letters, digits, '_', '-' and '.'` | Give that bridge another name. |

A Docker network that the integration cannot protect, such as one with a routed
gateway mode, is listed as unprotected and makes the integration `degraded`.

### How it decides

- Established traffic, and traffic that enters from a Docker bridge, passes.
- Traffic from the `privateSources` ranges passes. The defaults are the
  private IPv4 ranges, `100.64.0.0/10` for Tailscale, `fc00::/7` and
  `fe80::/10`. You can change the list, with at most 32 entries. The hosts and
  devices of a [WireGuard network](wireguard.md#what-is-open-inside-a-network)
  have private addresses too, so they reach every published port.
- Any other new connection to a published port passes only if a binding allows
  it, and only for the sources that binding allows. A published port with no
  binding is closed.
- A new connection that is forwarded to a Docker bridge or to a private
  destination without having been translated for a published port is denied.

A binding is one published port: a container name or a Compose
`project/service`, a host address (all by default), a host port and a protocol.
Each binding has its own policy, so two host ports of the same container port
never share one. Bindings that name one and the same host port, such as by container
name and by Compose service, or for every host address and for one, decide together:
whom one of them denies stays out, and whom any of the others allows gets in. The
container policy lives in the module, not in your UFW files, and the module draws the
matching rules for the containers that exist now.

This is the same with both backends, but for four differences that [How it works
with nftables](#how-it-works-with-nftables) names.

### Turning it on and off

`firewall.docker.enable` writes the integration's rules and loads them live. It
refuses when:

- Docker uses iptables, and `DOCKER-USER` holds rules that are not Docker's own
  `-j RETURN` or the block's. The refusal is `firewall.docker_user_in_use` and
  lists the rules. Remove them, or run `firewall.docker.repair` with
  `discardForeign` and `manual` set, which lists each rule it discards.
  Darkpanel never discards a foreign rule by itself. It knows its own rules in the
  chain also after `ufw reset` and after you have removed UFW and installed it again,
  which take the integration's block out of UFW's files and leave it in the kernel.
- The host has a `DNAT` port forward that is not Docker's and no forward
  exemption covers it, because the integration's gate would catch that traffic.
  The refusal is `firewall.unsupported_integration`. `firewall.docker` lists a
  proposed exemption for each such rule in `foreignForwards`. Add them with
  `firewall.docker.set-sources`, then enable again.
- Docker uses nftables, and other traffic that the host forwards would stop. The
  refusal is `firewall.manual_required`; [UFW's default for routed
  traffic](#ufws-default-for-routed-traffic) says what to do.

Where Docker uses nftables, a `ufw route allow` of yours may open a container's
port until then. The plan names each port that closes, or that stays open only to
those whom your container rules allow.

`firewall.docker.disable` removes the rules again, also while Docker does not
answer. With iptables it removes the block and then cleans up the chains it
loaded, because deleting the block from the files does not unload them. In
`DOCKER-USER` a `-j RETURN` stays, which decides nothing. The
cleanup also runs when you turn UFW off while the integration is on, restore a
snapshot taken without the integration, and uninstall. It refuses with
`firewall.docker_user_in_use` if a foreign rule sits in `DOCKER-USER`. A revert
is never refused for that reason; it puts the foreign rules back where they
were. With nftables Darkpanel's table goes as well, with its file and its unit,
and rules in `DOCKER-USER` hold nothing up.

What becomes of published ports then depends on the backend. With iptables they
are open to everyone again, because Docker's rules come before UFW's. With
nftables UFW's default for routed traffic decides about all of them, and the
plan says which it is:

- Published ports close, and containers lose their connections until the
  integration is on again. This is the usual case, because UFW comes with
  `DROP`.
- Published ports are open again to every address that UFW does not deny. That
  is so when the default is `ACCEPT`, or goes back to it because turning the
  integration on had changed it.

Where they close, a `ufw route allow` of yours that fits a container's port opens
it from then on, and so does a `ufw allow` for a port that `docker-proxy` serves.
The plan names these ports, and those of which it cannot tell.

The integration stays switched on when you turn UFW off with
`firewall.state.disable`. Turning UFW on again writes the rules before UFW
starts.

`firewall.docker.repair` writes the integration's rules anew, loads them live,
and restarts UFW when the differences reach outside Darkpanel's own. The status
shows the integration's health: `off`, `ok`, `degraded`, `broken` or
`unsupported`, with the issues. [What the Docker card
says](#what-the-docker-card-says) lists those of a host with nftables. Run
`firewall.docker.repair` when an issue is marked `repairable`; the card then has
the button **Repair**. Of its inputs `discardForeign`, `pinBackend` and
`gateOnly` it takes one at a time, and refuses two with `request.invalid_input`.
While UFW is off and Docker uses iptables, `discardForeign` leaves the foreign rules
in the kernel, and Darkpanel does not turn UFW on beside them. They go when you run
`sudo ufw enable`, or with the next start of the host. The plan says so.

### Sources and exemptions

`firewall.docker.set-sources` changes either or both lists:

- `privateSources`: the ranges whose traffic reaches every published port,
  whatever the bindings say. No entry may be wider than `/8` for IPv4 or `/7`
  for IPv6, so `0.0.0.0/0` and `::/0` are refused. The form also takes a plain
  address and writes it as a range.
- `forwardExemptions`: the port forwards that are not Docker's, which the
  gate should let through. Each names the pre-translation address and port,
  the translated address and port and the protocol, and optionally the
  interface. A destination inside a Docker network's subnet is refused with
  `firewall.unsupported_integration`.

With the same code it refuses both while UFW is off and the kernel still has
Darkpanel's rules for Docker with iptables, as after `ufw reset` or `ufw disable` by
hand. Turn UFW on first.

For the same reason Darkpanel refuses every other change that leaves UFW off beside
those rules and needs others: a repair or a container rule after a network with a bridge
name of its own came or went, and a snapshot with other sources or networks that was
taken while UFW was off. The refusal says what to do first in Darkpanel: turn UFW on, or
off, or on and off again.

### Container policy

- `firewall.container.allow` allows a binding, optionally only for the source
  range `from`, such as `192.0.2.0/24`, or `192.0.2.7/32` for one address. The
  container need not exist yet. The plan says when no running
  container publishes the port, and which ports it publishes instead.
- `firewall.container.deny` denies a source range on a binding that is
  allowed. It wins over every allowance of the binding, whichever came first. For
  the very range that is allowed as well, UFW has one place, and the rules table
  shows the deny alone. To let the address in again, remove the deny: the plan of
  an allowance that a deny keeps out names it. A deny inside a `privateSources`
  range is refused, because it could never match.
- `firewall.container.remove` removes an allowance or a deny by its id, as
  `firewall.docker` lists it. This also works while Docker does not answer: the
  rules in UFW go at once, and what Darkpanel keeps for Docker beside them
  follows once Docker runs again. A deny outlives the allowance that it narrows:
  UFW has no rule for it then, so the rules table does not show it, and it applies
  again with the next allowance of the port. The plan names each deny that stays,
  with the id to remove it by, and a rule of your own that lets the denied address in
  until then, such as `ufw allow 8080/tcp` for a port that `docker-proxy` serves. While another binding opens the same port, such a deny
  goes on to count.
- `firewall.containers.apply` applies a list of these operations in one change.
  An empty list realizes the stored rules again against the current
  containers.

**Delete** in the rules table removes the container rule behind a row. The Docker card
lists the container rules that have no row there, each with **Delete**: a deny whose
allowance is gone, one whose place a rule of yours has, one that waits for a container
or a port that does not exist yet, those that Darkpanel's own table realizes where
Docker uses nftables, and all of them while the integration is off.

The forms **Allow** and **Deny** under **Actions** on a container's page in the
Docker module are the first two actions. They take a plain address as well, for
which they write the range. They are disabled, with the reason beside
them, when Docker is unavailable or the integration is not supported, when the
container publishes no port, and, for Deny, when it has no allowed binding yet.

A binding served by `docker-proxy` for an address family where the container
has no address, such as IPv6 on an IPv4-only network, never crosses `FORWARD`.
UFW's incoming rules govern it like a service on the host, and the allowance
is a tagged `ufw allow in` rule. While UFW is off, such a port is open to
everyone, with or without a rule and with both of Docker's backends. A plain rule
of yours for the same port, such as `ufw allow 8080/tcp` or a `deny`, stands in
the place of that one. Allowing the port is then refused with
`request.invalid_input`, which names the rule: delete it first. So is turning the
integration on while an allowance of the port is stored.

Such a rule that you add later with `ufw` itself takes the place of Darkpanel's.
Darkpanel never deletes or moves it, and the rules for all other ports still follow
the containers. What counts then depends on the two rules:

| Your rule | In the place of | Who gets in |
|---|---|---|
| `allow` | an allowance | As before. Whom a container rule denies stays out: Darkpanel puts its deny in front of your rule. |
| `deny` or `reject` | a deny | As before. Darkpanel puts its allowances of the port behind your rule. |
| `allow` or `limit` | a deny | Those whom your rule allows, although the container rule denies them. |
| `deny` or `reject` | an allowance | Your rule keeps out those whom it names, where `docker-proxy` serves the port. |

So `ufw deny 8080/tcp` does not close a container's port: over IPv4 the port is usually
forwarded, and the allowance still lets everybody in. To close it, remove the allowance.
The issues, the plans and the log name the family that a rule of yours decides about.

In all cases but the first the health is `degraded` at least, and an issue names the
container rule that is not in effect and yours. Delete your rule to have Darkpanel's
back within 5 minutes, or at once with `firewall.containers.apply` and an empty list.
After a `ufw` command that adds or deletes such a rule, a denied address can get in
until the reconcile task has put the rules in order. The health is `broken` for that
time, 5 minutes at most, and **Repair** does it at once.

A rule of yours that lets in more than the one port, protocol or source, such as
`ufw allow 8080` without a protocol, `ufw allow 8000:8100/tcp` or one for an application
or an interface, has a place of its own in UFW: Darkpanel puts a container's deny in front
of it, so the denied address stays out even where you typed the rule to let it in.

For what is forwarded to a container only the last row matters: Darkpanel refuses a
denied address before UFW's routed rules are asked. Plans name your rule as well, and
the agent's log does once.

A change that adds or removes more than 20 rules for containers, such as after a
restart of many projects, does not call `ufw` for each. It writes them into
`/etc/ufw/user.rules` and `user6.rules` at once and loads these files as `ufw`
does. Your own rules in them stay as they are, and a `ufw` command that you type
meanwhile waits until this is done.

### Docker's firewall backend

Docker writes the firewall rules of its networks itself. It uses iptables,
unless it is told to keep them in nftables. It can do that since version 29.0,
and calls it experimental. The integration protects published ports with both,
and Darkpanel never moves a host from one to the other.

The Docker card on the firewall page says which one is in use. In the output of
`darkpanel firewall docker get` the object `backend` has it as `strategy`, the
one that Docker's next start will use as `next`, and the file that names it as
`setIn`.

With nftables the card also says who gets in to published ports, which `backend`
has as `published`. Darkpanel follows a packet to each of them through the loaded
rules:

| `published` | Who gets in |
|---|---|
| `darkpanel` | Those whom your container rules allow. |
| `past` | Others as well at the ports in `openPorts`, for example while UFW is off, or because a `ufw allow` of yours opens a port that `docker-proxy` serves. |
| `closed` | Nobody: UFW closes them all. |
| `some` | Nobody but at the ports in `openPorts`, which rules of UFW open. |
| `open` | Everyone. |
| `unknown` | It cannot be told of the ports in `unsurePorts`, because a rule there cannot be evaluated. Without a list Docker did not answer. |

#### How it works with nftables

In nftables a packet has to pass everybody's rules, so what Docker lets in can
still be stopped by UFW. Darkpanel therefore has a table of its own there,
`inet darkpanel_docker`. It looks at every packet that the host forwards, before
UFW and Docker do. It drops what your container rules do not allow, and gives
the rest the packet mark `0x1000000`. One line in `/etc/ufw/after.rules`, and
its counterpart in `after6.rules`, has UFW let marked packets through:

```text
-A ufw-after-forward -m mark --mark 0x1000000/0x1000000 -j ACCEPT
```

The unit `darkpanel-docker-gate.service` loads the table from
`/etc/ufw/darkpanel-docker.nft` at boot, before Docker starts. Darkpanel
rewrites all of these, so change nothing in them.

If the table or the line is missing, published ports are closed and containers
have no connections, but for what a `ufw route allow` of yours lets through. A
restart of Docker or a reboot opens nothing else. A reload of UFW opens the
host's own ports for a moment, as it does without Docker, and with them those
that `docker-proxy` serves. What is forwarded to containers stays filtered.

Four things differ from iptables:

- Turning the integration off, or uninstalling Darkpanel, can cut containers off
  instead of opening their ports, as [Turning it on and
  off](#turning-it-on-and-off) says.
- A manual `ufw route deny` or `ufw route reject` that fits a container's port
  closes it for those whom the rule names, whatever Darkpanel allows. With
  iptables it does so only if it stands before Darkpanel's own rule for the
  port, as one does that you made before you allowed the port, and never for
  `privateSources`. A manual `ufw route allow` that fits
  one opens it as long as Darkpanel's table is not loaded: before you turn the
  integration on, and after you turn it off. With the table, and with iptables,
  it opens none. The card and the exposure page name both kinds of rules.
- A new Docker network whose bridge you named yourself
  (`com.docker.network.bridge.name`) has no connections until the reconcile task
  has seen it, which its creation starts. While the agent is down, that waits
  until the agent is back. A network with Docker's own bridge name works at
  once.
- Machines behind a bridge that has a name like Docker's, `br-` and something,
  but is not Docker's follow UFW's rules for routed traffic. A new one counts as
  Docker's until the reconcile task has seen it, for 5 minutes at most. With
  iptables it always does.

Rules in `DOCKER-USER` do nothing with nftables. Those from before stay loaded
until the next start of the host and then stop working, so turn them into
container rules. fail2ban's bans act on the host's own ports, not on those of
containers, with both backends.

Two commands need care:

- `ufw disable`, typed on the host, leaves Darkpanel's table loaded. What is
  forwarded to containers stays filtered. All other ports of the host are open,
  and so are published ports that `docker-proxy` serves: over IPv6 those of every
  container on a network without IPv6, which is Docker's default, also without a
  rule. That is so with iptables, too, until the next start of the host. When you
  turn UFW off through Darkpanel its rules go, and Docker alone decides.
- `nft flush ruleset`, and a stop or restart of `nftables.service`, take away
  the rules of UFW, Docker and Darkpanel at once. Every port of the host is then
  open, and `docker-proxy` serves every published one. Run
  `firewall.state.repair`, and restart Docker, which does not complete its own
  rules otherwise. The reconcile task puts Darkpanel's table back within 5
  minutes, but that closes nothing before UFW's rules are back.

#### Keep Docker on iptables

Docker has announced that nftables becomes its default. Unless the backend is
named, such an update moves the host at Docker's next start. Containers then
have no connections until the agent has changed Darkpanel's rules, up to a
minute, and if the host does not forward packets by itself, Docker does not
start again after a reboot. One line in `/etc/docker/daemon.json` keeps Docker
where it is:

```json
{"firewall-backend": "iptables"}
```

Darkpanel writes it when you ask for it, and never by itself:

- With the box **Keep Docker on iptables**, beside **Enable integration** and in
  the dialog that [installs Docker](docker.md#install). It is checked at first.
- With the button **Keep iptables** on the Docker card, where the integration is
  on already.
- With `pinBackend` on the command line, in one of these two commands. The
  second is what the button does. It changes this line and no rule, and also
  works on a host that is out of sync or not supported.

```sh
darkpanel firewall docker enable --host <host> --pin-backend
darkpanel firewall docker repair --host <host> --pin-backend
```

Docker keeps running and is not restarted, because the line names what it uses
anyway. The rest of the file stays as it is, byte for byte. Like every change of
the firewall this one is undone unless you confirm it.

Darkpanel does not write the line when:

- Docker is older than 29.0. It would not start with it.
- A backend is named already, in the file or on Docker's command line, also with
  an empty value.
- Docker reads another file than `/etc/docker/daemon.json`, or none.
- The file is a symbolic link, starts with a byte order mark, names a key twice
  or is not one JSON object.
- Darkpanel does not write there: `/etc/docker` is a symbolic link, is not root's
  or can be written by others, or the file system is read-only.
- Docker refuses the file as it is, or there is no `dockerd` in `/usr/bin` or
  `/usr/sbin` to ask.
  `sudo dockerd --validate --config-file=/etc/docker/daemon.json` says what is
  wrong.

Turning the integration on then goes ahead without it, and the plan says why.
After an install of Docker the dialog says it at the end. Should the write fail
after that, for example on a full disk, the integration is on without the line,
and the card offers **Keep iptables** again.
`firewall.docker.repair` refuses with `firewall.unsupported_integration` and
`Docker's backend cannot be kept in /etc/docker/daemon.json: <reason>`.

The line goes again when you turn the integration off, restore a snapshot
without it or uninstall Darkpanel, if it is Darkpanel's and still says
`iptables`. One that you wrote yourself stays.

**Do not name the backend on Docker's command line as well.** Docker does not
start when both the file and `--firewall-backend` name one, not even the same. The
card says so before Docker's next start.

**Take the line out before you go back to a Docker older than 29.0**, which does
not start with it. Turn the integration off first, or delete the line by hand.

#### UFW's default for routed traffic

With nftables this default is what keeps published ports closed while
Darkpanel's table is missing. The integration therefore needs `DROP` or `REJECT`
there, which the `ufw` command calls `deny` and `reject`. Turning it on changes
`ACCEPT` to `DROP`, and so does a repair that you start. While it is on,
`firewall.defaults.set` refuses `ACCEPT` for routed traffic with
`firewall.unsupported_integration`.

UFW comes with `DROP`, so on most hosts nothing changes. A host that forwards
for others may live on `ACCEPT`, for example a VPN server or one with virtual
machines. The plan looks for what would stop between the host's networks, and
from them to the internet and back. It names each, with the rule that keeps it
where there is one:

```text
traffic forwarded from wg0 to eth0 stops; ufw route allow in on wg0 out on eth0 keeps it
```

Such a change is refused with `firewall.manual_required` until you agree with
`--manual`, or with **Change it anyway** on the page. To keep the traffic, add
the rules first. You need one for each direction in which connections are
opened; answers pass by themselves:

```sh
sudo ufw route allow in on wg0 out on eth0
```

`firewall.rule.add` adds the same rule with the direction `route`, `inIface` and
`outIface`. The plan checks 16 interfaces at most and names those it left out.
It does not ask about [WireGuard networks](wireguard.md) that Darkpanel keeps,
because nothing is forwarded there.

While UFW is off, nothing stops yet. The plan then names what stops once UFW is
on, and asks all the same. It asks again when you turn UFW on and the
integration has set the default.

Turning the integration off, and uninstalling Darkpanel, put `ACCEPT` back if
turning it on had changed it and the default is still `DROP`. Once you have set
the default for routed traffic with `firewall.defaults.set`, it is yours and
stays.

#### Change to nftables

You need not change: Docker calls this backend experimental. **How to change the
backend** on the Docker card shows the same steps, with the commands that this
host needs, and says when it should not be done.

Do not change a host when one of these is true:

- UFW or the integration is off. Without both, Darkpanel does not protect
  published ports after the change.
- Docker is older than 29.10.0 or part of a Swarm.
- Another program has an nftables table on the host. That goes for one that you
  made yourself, too, as Docker's documentation recommends in place of
  `DOCKER-USER`. Darkpanel changes nothing in UFW beside such a table: after the
  change every published port would be closed, and containers would have no
  connections. Use container rules instead.

The steps:

1. Turn forwarding on, now and at boot. With iptables Docker does that itself.
   With nftables it does not start without it, and networks that it cannot bring
   back then stay without connections until you remove and create them again.

   ```sh
   echo 'net.ipv4.ip_forward = 1' | sudo tee -a /etc/sysctl.d/60-docker-forwarding.conf
   sudo sysctl -p /etc/sysctl.d/60-docker-forwarding.conf
   ```

   If a Docker network has IPv6, the file needs these lines, in this order:

   ```text
   net.ipv6.conf.eth0.accept_ra = 2
   net.ipv4.ip_forward = 1
   net.ipv6.conf.default.forwarding = 1
   net.ipv6.conf.all.forwarding = 1
   ```

   The first is for a host that learned its own IPv6 route from a router:
   `ip -6 route show default` then says `proto ra`. A host that forwards drops
   this route at once and learns no new one, unless `accept_ra` is 2. Write the
   interface of that route in place of `eth0`, and slashes when its name has a
   dot: `net/ipv6/conf/eth0.100/accept_ra = 2`.

   At boot the last file wins, in the order of the names, and UFW's own
   `/etc/ufw/sysctl.conf` comes after them all. If one that comes after
   `60-docker-forwarding.conf` turns forwarding off, for example
   `/etc/sysctl.d/99-sysctl.conf`, the page names it. Change it there: the
   command does not help against it.
2. Set `"firewall-backend"` to `"nftables"` in `/etc/docker/daemon.json`, then
   check the file:

   ```sh
   sudo dockerd --validate --config-file=/etc/docker/daemon.json
   ```

   Where the option `--firewall-backend` stands in Docker's unit file or a
   drop-in, change it there and run `sudo systemctl daemon-reload` instead. The
   card names the file. Set it in one place only: Docker does not start when
   both name a backend, not even the same one. If Docker is started with
   `--config-file`, it does not read `/etc/docker/daemon.json`; the guide on the
   page then names the file that it reads.
3. Wait until the page says **Prepared for nftables**. The agent has then loaded
   Darkpanel's table and turned on the unit that loads it at boot, at most 5
   minutes after step 2. **Prepare now** does it at once, and so does
   `darkpanel firewall docker repair --host <host> --gate-only`: with `gateOnly`
   the repair does this and changes nothing else. If the page says instead that
   this host should not use nftables yet, do not go on: it names the reasons, and
   [how to call it off](#stop-half-way).

   **Do not restart the host before that.** An address that one of your rules
   denies could reach its port from Docker's start until the agent has run.
4. Restart Docker with `sudo systemctl restart docker`. Its containers restart
   too, unless `live-restore` is on, and have no connections for up to a minute.
5. The page says **Docker uses nftables**, and within a minute that Darkpanel's
   rules decide who reaches published ports. The agent changes them by itself. If
   it does not come to that, the issues on the card say why. Look at the
   [exposure page](#exposure) once.

A host that somebody has changed before Darkpanel supported this gets its rules
the same way, after the agent's update, if the integration is on. Where UFW's
default for routed traffic is `ACCEPT`, run `firewall.docker.repair` once,
because the agent does not change that by itself.

Docker 29.10.2 has a fault of its own with nftables. After a restart of the host
it can try to add a rule that is there already, and then leaves that container
down; `sudo journalctl -b -u docker` says `rule exists`. It was seen on Ubuntu
22.04, after the containers had taken longer to stop than the 15 seconds that
Docker gives them. Look at your containers after a restart of the host.
`"shutdown-timeout": 60` in `/etc/docker/daemon.json` gives them more time, and
with iptables it does not happen.

#### Stop half way

After step 2 the next start of Docker makes the move, and so does a restart of
the host. To stay on iptables, take `"firewall-backend"` out of the file again
and check the file. Docker need not restart. The card then says again what keeps
Docker on iptables, or offers **Keep iptables**, and the agent removes its table
within 5 minutes.

If Docker does not start after step 4, `sudo journalctl -u docker -n 20` says
why. The card names the two causes that Darkpanel can see: IPv4 forwarding is
off, or `"firewall-backend"` is set twice. **How to change the backend** then
leads back to iptables, which the next section describes too.

#### Go back to iptables

1. Set `"firewall-backend"` to `"iptables"` in the file that names it, and check
   the file as in step 2 above.
2. Restart Docker with `sudo systemctl restart docker`. Containers have no
   connections for up to a minute.
3. The page says **Docker uses iptables**. The agent has put the block back and
   removed its table. Until then the table decides as before.

While UFW or the integration is off, nothing protects published ports with
iptables: they are open to everyone after the change. The card says so as soon as
iptables is named for Docker's next start.

### The reconcile task

The background task `firewall.reconcile` keeps the integration in step with the
containers. It wakes on Docker events, such as a container start or die or a
network change, when a firewall change has ended, and every 5 minutes. While a
change waits to be confirmed or repaired it does nothing. It recomputes the rules from the stored
container policy and the current containers, and applies the difference as
`firewall.containers.apply` or `firewall.docker.repair`, as the actor
`system:firewall.reconcile`. With iptables it leaves the rules alone while
`DOCKER-USER` holds a foreign rule. Docker objects labelled `darkpanel.module`
belong to other Darkpanel modules, and the firewall never touches them.

When Docker's backend has changed, the task changes Darkpanel's rules to the new
one, in both directions. While Docker does not answer, or the host is not
supported or out of sync, it only keeps Darkpanel's table for nftables as it
should be. It never changes UFW's default for routed traffic, writes nothing
into Docker's settings and overrides no guard.

A Docker that you have stopped stays stopped. systemd waits at its socket and
starts it for the first program that connects, so neither this task nor the
Firewall page asks it anything. The page says `Docker is stopped`, and the task
goes on once Docker runs again.

After `ufw reset`, or a new installation of UFW, UFW is off and its rules are gone.
What Darkpanel has in the kernel for Docker with iptables stays until the next start of
the host, and closes the ports that are forwarded to containers to everyone but the
private sources, also where a container rule allows them. Add your own rules again, the
one for SSH first, and turn UFW on in Darkpanel. Until then the integration's sources
and exemptions cannot be changed. Once you have confirmed that, this task
brings the container rules back, and it does so within 5 minutes after `ufw enable` by
hand.

## Exposure

`firewall.exposure` lists one row for each listening port: protocol, address,
port and family. A published Docker port appears as its container's binding,
even when `docker-proxy` holds the socket. For each row, the verdict is shown
for each class of source:

- `internet`: addresses outside every one of these `private` ranges.
- `private`: one entry per `privateSources` range, and for IPv6 always one for
  `fe80::/10`, also when your list leaves it out.
- `tailnet`: Tailscale's addresses, arriving on `tailscale0`. The verdict is
  the host firewall's only. The row says "host firewall; tailnet policy not
  evaluated", because the tailnet's own access rules can block traffic earlier.
  When Tailscale's shields-up is on, the class is `closed`.
- `localhost`.

The verdict is one of:

- `open`: every source in the class gets through.
- `partial`: some do. The row lists the allowed sources and the rule that
  decides each.
- `closed`: none do, and the host refuses the connection. A port bound to
  loopback only, or hidden by Tailscale's shields-up, is `closed` as well.
- `filtered`: none do, and the host drops the traffic instead of refusing it,
  so a scanner gets no answer.
- `unknown`: the module cannot decide, for example when a rule matches on
  something it cannot evaluate, when `nft` does not list Docker's tables, when a
  new version of Docker writes them in a way that Darkpanel does not know, or when
  the host has no address of the family that the class could connect to. A note
  names what it is.

The range `fe80::/10` is that of the machines on the host's own network link. They
reach a port at the link-local address that nearly every interface has, also on a
host without any other IPv6 address.

Each class also names the rule that decides it: a UFW rule with its tag, a line
of a framework file, a Docker or tailscaled chain, a line of the block, or
"bound to loopback". Where Docker uses nftables, `[Darkpanel Docker table]` and
`[Docker nftables]` stand behind the rules of the two tables. The exposure page
can show only TCP or UDP, only IPv4 or IPv6, and only the ports the internet can
reach. A host with an unsupported configuration has no rows, and the page says
why. The page of a container then says that who reaches its ports is unknown.

On a WireGuard interface only the addresses that its peers may use count. So a
port that is open to everyone stays `open` when a network comes up. One that
only the hosts of a network may reach is `partial` in the class `private`, with
their half of the range and the interface, such as `10.83.7.0/25 on wg-office`.

A verdict covers the whole class, so one banned address already makes an open
port `partial`, and a rate limit makes it `unknown`. The exposure page then adds
"an address that no rule names is let in" where that is so. In the output of
`darkpanel firewall exposure get`, the class `internet` has a `stranger` for it:
what happens to the first connection of an address that no rule names. It comes
in by an interface that a default route leaves through, so a rule that trusts a
VPN or an inner network does not count. The [security check](baseline.md) goes
by it too.

- `open`: it is let in at a public address of the host.
- `inside`: it is let in at a private address that a default route leaves
  from. The router or the provider in front of the host decides who gets that
  far.
- `refused`: it is not let in.
- `unreachable`: the port is bound to a loopback, shared (`100.64.0.0/10`),
  unique-local or link-local address, or to a private one that no default route
  leaves from. A port bound to every address is `unreachable` when the host has
  no address of that family, or only private ones that no default route leaves
  from.
- `unknown`: a rule cannot be evaluated, and `note` names it.

`origin` says where the rule that decides about a stranger comes from:

| Origin | Meaning |
|---|---|
| `policy` | A default policy, also where UFW writes it into chains of its own. |
| `ufw` | A UFW rule. |
| `ufw-framework` | A line of UFW's framework files. |
| `darkpanel` | The Docker integration: a container rule, or its denial of everything else. |
| `docker` | Docker's own chains. |
| `tailscale` | A chain of tailscaled. |
| `other` | A rule made by hand or by another program. |

The rest of the output is about the host as a whole:

- `defaults`: for IPv4 and IPv6, what happens to a stranger at a port that no
  rule names (`in`), and to a packet that the host would forward (`forward`).
- `ufw`: `on`, `off`, or `not loaded` when UFW is turned on but its chains are
  not in the kernel, for example because something flushed them.
- `unsupported`: why the rules cannot be judged. Because a packet has to pass
  every chain, `defaults` then still says `refused` where one drops by default
  and lets in only the sources, ports, protocols and inner interfaces that its
  rules name. Everything else is `unknown`.
- `dockerUnavailable`: why Docker did not answer, or that it is stopped and was
  not asked, because that would start it. Its published ports are then missing
  from the rows.

## Break-glass

These commands run as root on the host itself, through the agent's socket, so
they work when the controller or your network does not.

Roll back the newest firewall change, other than those the reconcile task
made:

```sh
sudo darkpanel firewall rollback --local
```

A pending change is reverted. A confirmed change is undone by restoring the
snapshot taken before it, and the restore is confirmed as soon as it verifies.
`--change <id>` rolls back a specific change, and `--yes` skips the question.

Restore a snapshot by its id. `firewall.snapshots` lists the ids:

```sh
sudo darkpanel firewall snapshots get --local
sudo darkpanel firewall snapshot restore --local --id <id> --confirm
```

If UFW and the kernel are out of step and nothing else works, repair them:

```sh
sudo darkpanel firewall state repair --local
```

## Uninstall

The module declares one uninstall option, `rules`, which decides what happens
to your rules when you uninstall Darkpanel. Give it with `--module-option`:

- `--module-option firewall.rules=remove`, the default, deletes every rule
  Darkpanel tagged. Manual rules stay.
- `--module-option firewall.rules=keep` leaves every rule in place, tags
  included.
- `--module-option firewall.rules=baseline` restores the baseline snapshot,
  which is the firewall as it was before Darkpanel's first change. It logs
  each manual rule it adds or removes. A host with no baseline, because
  Darkpanel never changed its firewall, is left as it is.

In every case the cleanup of the Docker integration's chains runs. If a
foreign rule is in `DOCKER-USER`, the uninstall stops after the rules work with
`firewall.docker_user_in_use`; remove the rule and run the uninstall again.

Where Docker uses nftables, a rule in `DOCKER-USER` stops nothing. Darkpanel's
table goes with its file and its unit, UFW's default for routed traffic goes
back to `ACCEPT` if the integration had changed it, and the line that keeps
Docker on iptables goes with either backend. Published ports are then open or
closed as UFW's default says, and the uninstall prints which, with the ports that
a rule of UFW keeps open. If it closes them, containers have no connections until you run `sudo ufw default allow routed`,
which opens published ports to everyone.

Where Docker uses iptables, its published ports are open to everyone after the
uninstall. That is so as well on a host that was [prepared for
nftables](#change-to-nftables), until Docker is restarted.

### Remove it by hand

When the uninstall cannot run, for example because the agent's data is gone,
these commands take Darkpanel's table for Docker away:

```sh
sudo systemctl disable --now darkpanel-docker-gate.service
sudo nft delete table inet darkpanel_docker
sudo rm /etc/systemd/system/darkpanel-docker-gate.service /etc/ufw/darkpanel-docker.nft
sudo systemctl daemon-reload
```

A host whose Docker uses iptables only has it when it was prepared for a change.
Then:

1. In `/etc/ufw/after.rules` and `/etc/ufw/after6.rules` delete everything from
   `# BEGIN DARKPANEL docker` to `# END DARKPANEL docker`, these two lines
   included, and run `sudo ufw reload`. The chains that the block loaded for
   iptables stay until the next start of the host.
2. Delete `"firewall-backend": "iptables"` from `/etc/docker/daemon.json`,
   unless Docker is to stay there.
3. Delete the rules whose comment begins with `darkpanel:`;
   `sudo ufw status numbered` lists them.
4. If Docker uses nftables, choose UFW's default for routed traffic: with
   `sudo ufw default allow routed` published ports are open to everyone, and
   with `deny` they are closed, unless a rule of UFW opens one, and containers
   have no connections.

## Troubleshooting

| Code | Cause | What to do |
|---|---|---|
| `plan.guard_failed` | A guard failed. For the firewall this is `firewall.lockout`: the change would drop a flow you depend on, or the host is out of sync. | Read the flow the plan names. Change the rule so it keeps the flow, or override the guard with `--override firewall.lockout` when you have another way in. On an out-of-sync host, repair it first. |
| `firewall.manual_required` | The change would add, change or remove manual rules, or other forwarded traffic stops because UFW's default for routed traffic is set to deny or begins to act. | Check the manual rules or the traffic that the message lists, then repeat with `--manual`. [UFW's default for routed traffic](#ufws-default-for-routed-traffic) says how to keep the traffic. |
| `firewall.unsupported_configuration` | The host or the configuration the change leads to is outside what Darkpanel can predict. | Fix what the message names, for example remove `before.init`, or install `nftables`, and try again. This is not overridable. |
| `firewall.unsupported_integration` | The Docker integration is not supported on this host, or the change would break its invariants. | Read the reason in `firewall.docker`. It names the Docker version, the backend, the iptables variant, the incoming policy or the network involved. The next table has the messages that are about Docker's backend. |
| `firewall.docker_user_in_use` | `DOCKER-USER` holds rules that the integration does not own. | Remove the rules, or run `firewall.docker.repair` with `discardForeign` and `manual` set and check the rules the plan lists. |
| `firewall.prediction_mismatch` | After the apply, the loaded state differed from the prediction. The change was reverted. | Look at the change's output for the differing chains. If the host is out of sync, run `darkpanel firewall state repair`. |
| `plan.state_changed` | UFW's files, the loaded rules, Docker's tables or Docker's settings changed between the plan and the apply. | Plan again and look at the new plan. |

| Message | What it means |
|---|---|
| `the Docker integration is not supported on this host: <reasons>` | [What the integration needs](#what-the-integration-needs) explains the reasons. |
| `the Docker integration needs UFW's default for routed traffic to be deny or reject while Docker uses its nftables backend` | `firewall.defaults.set` cannot set it to `ACCEPT` there. Allow the traffic that you want to forward with routed rules, or turn the integration off first. |
| `Docker's backend cannot be kept in /etc/docker/daemon.json: <reason>` | [Keep Docker on iptables](#keep-docker-on-iptables) lists the reasons. |
| `there is nothing to prepare: Docker uses iptables, and its next start does not use nftables` | `gateOnly` is for a host that is about to change, or has. Do step 2 of [Change to nftables](#change-to-nftables) first. |
| `there is nothing to prepare: UFW is off` | Darkpanel loads its table only beside UFW. Turn UFW on first. |
| `the Docker integration is off, so there is nothing to repair` | `firewall.docker.repair` works for an integration that is on. Turn it on with `firewall.docker.enable`. |
| `install the nftables package: without the program nft neither Docker nor Darkpanel can use nftables` | Run `sudo apt install nftables`, then try again. |
| `UFW's default for routed traffic changes to deny, and this traffic stops: <from> to <to>; set manual: true to go on` | See [UFW's default for routed traffic](#ufws-default-for-routed-traffic). |
| `the Docker integration has set UFW's default for routed traffic to deny, and this traffic stops: <from> to <to>; set manual: true to go on` | You are turning UFW on. See [UFW's default for routed traffic](#ufws-default-for-routed-traffic). |
| `the snapshot cannot come back while the integration is on and Docker is unavailable: <reason>` | Docker uses nftables, or will at its next start, and the snapshot is from before that. Start Docker, then restore the snapshot. |
| `Darkpanel's table for Docker differs after the change: chain <name>` | The change was reverted. Something else writes to the table `inet darkpanel_docker`, or the change is one to report. |
| `load Darkpanel's table for Docker: <first line of nft>` | The program `nft` did not take the table, and says why. Nothing is loaded half: the table from before stays, and the change is undone. An error about the kernel can mean that the host still runs a kernel from before an update: restart it. |
| `Darkpanel's table for Docker would be larger than 2 MiB` | There are too many container rules for one table. Allow or deny ranges in place of single addresses. |

### What the Docker card says

These issues appear where Docker uses nftables, and some of them where its next
start will. That of a backend which is set twice, and those about a container rule,
appear on every host. That of a file without the block is for iptables.
Those about a container rule say whether it is IPv4 or IPv6 that they are about.
**Repair** settles those marked so. For the others the card shows the command, or
this table says what to do. On a host with something that Darkpanel cannot judge,
such as the nftables table of another program, every repair is refused. The card
then names that in place of **Repair**, and `repairBlocked` has it in the output
of `darkpanel firewall docker get`.

| Issue | What it means | What to do |
|---|---|---|
| `Darkpanel's table for Docker is not loaded.` | Published ports are closed and containers have no connections, but for what a `ufw route allow` of yours lets through. If UFW lets routed traffic pass, published ports are open instead. | Repair |
| `Darkpanel's table for Docker differs from the stored rules.` | Something changed the table, or a container has a new address. The issue names the chain. | Repair |
| `UFW lacks the rule for traffic that Darkpanel's table allows (IPv4).` | The line in `after.rules`, or `after6.rules` for IPv6, is missing, for example after `ufw reset`. Containers have no connections. | Repair |
| `/etc/ufw/after.rules holds no Darkpanel Docker block` | The block is gone from UFW's file, or from `after6.rules` for IPv6, for example after `ufw reset` or a new installation of UFW. Until the next start of the host the rules in the kernel still keep published ports closed, those of your container rules too. | Repair, or wait up to 5 minutes |
| `UFW lacks the rule for replies to containers (IPv4).` | `/etc/ufw/before.rules` does not accept established forwarded traffic, so answers do not arrive. | Put UFW's own line back, `-A ufw-before-forward -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT`, or in `before6.rules` the one for `ufw6-before-forward`. Then `sudo ufw reload` |
| `Docker's nftables rules are incomplete.` | Something removed a part of Docker's tables. The issue names it. | `sudo systemctl restart docker` |
| `IPv4 forwarding is off.` | Containers have no connections, and Docker does not start again. | `sudo sysctl -w net.ipv4.ip_forward=1`, and step 1 of [Change to nftables](#change-to-nftables) for the next boot |
| `IPv6 forwarding is off.` | The same for IPv6. Docker loses its networks with IPv6 at its next start. | Step 1 of [Change to nftables](#change-to-nftables) |
| `IPv4 forwarding is not turned on at boot.` | After the next start of the host Docker does not start. | Step 1 of [Change to nftables](#change-to-nftables), or change the file that the issue names |
| `IPv6 forwarding is not turned on at boot.` | After the next start of the host Docker loses its networks with IPv6. | Step 1 of [Change to nftables](#change-to-nftables), or change the file that the issue names |
| `eth0 loses its IPv6 route when forwarding is turned on.` | The host learned the route from a router, and the kernel drops it when the host forwards. | The line with `accept_ra` in step 1 of [Change to nftables](#change-to-nftables), before forwarding goes on |
| `UFW lets routed traffic pass by default.` | If Darkpanel's table fails to load, published ports are open. | Repair, which sets the default to `DROP`; see [UFW's default for routed traffic](#ufws-default-for-routed-traffic) |
| `Darkpanel's table is not loaded at boot: its unit is missing or off.` | After the next start of the host published ports are as without the table until the agent runs. Where Docker is about to start with nftables, do not restart the host before this is settled. | Repair, or **Prepare now** |
| `Docker does not start again: "firewall-backend" is set twice.` | It stands in the file and on Docker's command line. | Take it out of one of the two files that the issue names. Darkpanel's own line also goes when you turn the integration off |
| `Docker writes no firewall rules after its next start.` | `"iptables": false` stands in the file that the issue names. Docker still has its rules. Without them containers have no connections, and the integration is not supported. | Take the setting out before you restart Docker |
| `Docker starts with nftables next, and Darkpanel's table is not loaded.` | After a restart of the host an address that a rule denies could reach its port. | **Prepare now**, or wait up to 5 minutes. Do not restart the host before |
| `nftables.service is running.` | Stopping or restarting this unit clears every firewall rule of the host, and it starts at each boot. | `sudo systemctl disable nftables`, which does not stop it. The issue then goes |
| `DOCKER-USER holds rules that stop working at the next start.` | They are left from iptables. | Turn them into container rules |
| `Docker's tables have parts that Darkpanel does not know.` | Docker is newer than what this Darkpanel can read. Your container rules still decide, but who reaches a published port is shown as `unknown`. | Update Darkpanel |
| `Docker's tables could not be read.` | `nft` failed, took too long or listed more than 8 MiB. The rest is as in the row above. | `sudo nft list table ip docker-bridges` shows what is wrong. The issue goes once the agent can read the tables |
| `Container rule <id> is not in effect over IPv6: <rule> has its place in UFW.` | You added a rule for the same traffic with `ufw`, and UFW keeps one. The issue says whether yours denies the same, allows whom the container rule denies, or denies whom it allows, and whether the container rule still counts over the other family. | Delete your rule, or remove the container rule if yours is to count. See [Container policy](#container-policy) |
| `Container rule <id> is not in effect over IPv6: <rule> has its place in UFW, too far behind.` | Your rule denies the same as the container rule, but a rule in front of it lets the address in. The issue names that one. | Repair. If the rule in front is yours too, delete one of the two |
| `Container rule <id> is not in effect over IPv6: <rule> stands in front of it in UFW.` | Your rule allows the port, alone or with others, and the container's deny comes too late. | Repair |
| `Container rule <id> is not in effect over IPv6: UFW does not have it.` | Somebody deleted the deny with `ufw`, and an allowance of the port is still there. | Repair, or wait up to 5 minutes |
| `IPV6=no in /etc/default/ufw: UFW drops the IPv6 traffic of Docker network <name>` | UFW does not handle IPv6 and drops it. | Set `IPV6=yes` there and run `sudo ufw reload`, or make the network without IPv6 |
| `UFW is off.` | Darkpanel's rules still filter what is forwarded to containers: with nftables as long as its table is loaded, with iptables until the next start of the host. Published ports that `docker-proxy` serves are open to everyone, and without those rules all of them are. | Turn UFW on |
