# ADR 0024: Networking

**Requirements:** none

## Status

Proposed

## Context

Darkpanel adds, changes and deletes the DNS records of the domains in the
connected Cloudflare account. Such a record belongs to no module. A person,
another tool or Cloudflare itself can change it at any time, and the panel, the
agents and the DERP servers can depend on it: one wrong change can cut off the
panel, and its undo with it. So far no module could see under which names the
others are reached, and the controller did not know which address an agent
dials.

Darkpanel also connects hosts of the fleet with each other, and with phones and
laptops, through WireGuard. Such a network lies on many machines at once, and
each has to know the key and the address of every other. Hosts are offline for
weeks, are rebuilt, put back to older images, copied or broken into, and nobody
is there to confirm a change when one comes back at night. The way of an agent
to the controller, or of an admin to the panel, can lead through the network
that is changed. And the lockout guard took every WireGuard interface, whoever
made it, for one on which any address may come in. On many hosts it therefore
refused every change of the firewall while such an interface was up.

And Darkpanel runs Headscale, a control server of one's own for Tailscale's
clients. Such a server decides for every device that has signed in who is in the
network, what it reaches and, where Tailscale SSH is on, who gets a shell. A
host of the fleet that signs in there gives it that power. The server needs a
public name, because phones sign in over the internet, and whoever holds the
name can stand in for the server. Until now every agent took it for granted that
its host is in a network of Tailscale, and the controller took what `tailscaled`
says about a person for Tailscale's own word.

[ADR 0004](0004-change-lifecycle.md) closes the undo of a change once a later
one took one of its lock keys. [ADR 0018](0018-roles-host-groups-sign-in.md) has
every controller-side read declare the class of its host data. [ADR
0014](0014-v1-core-extensions.md) says how a call to a local daemon settles
whose answer is lost.

## Decision

For the DNS records:

- **A lock for each name, not for each domain.** A change of a record holds the
  key `cloudflare.dns:<full name>`, and a renaming that of both names.
  `cloudflare.hostname.add` and `cloudflare.hostname.remove` hold it beside
  their own. With a key for the domain, any later change in it would close the
  undo of all earlier ones, and would keep an exposure from being unwound whose
  step added a hostname. A write whose answer is lost keeps its keys for at
  least ten minutes, and would block the whole domain.
- **One record change at a time.** Two changes that are harmless alone can
  together take the last address of a name, although their locks are on
  different names. A gate in the controller's memory therefore lets one change
  at a time check the domain and write: the applies, undos and recoveries of
  records and of tunnel hostnames, whatever their domain is. A change that
  waited 10 seconds ends with `lock.held` and has written nothing.
- **Names in use.** A module that others reach under a public name implements
  `core.NameUser` and answers its names from its own tables, without asking a
  host or a provider. The controller adds the names that its agents dial and the
  one it advertises to new ones, and gives them all to its actions as
  `core.Env.Names`. Each says who uses it, whether its users can pass
  Cloudflare's proxy, whether anybody needs it now, and what helps. A change
  that would take all addresses from such a name, or put one that is reached
  directly behind the proxy, is refused without an override, because the undo
  would need what the change cut off. For a name that nobody reaches now a guard
  fails instead: a wrong address has to be corrected there. When a source of
  names cannot be read, no record is changed.
- **The greeting says what the agent dials.** `core.AgentHello` and the `Hello`
  of the wire carry `controllerAddress`, the host and port that the agent dials.
  The controller stores it with the agent's version, and `core.host.list`
  answers it to admins of the host. An older agent leaves it out. Its host is
  then named in every plan that changes what a name answers, because that name
  can be the one it dials.
- **What an undo may hit.** An apply stores the harms that its own undo would
  do. An undo that would do another one is refused: that harm comes from
  something that was added later, and a person has to weigh it in a change of
  its own, where the guard can be overridden. The stored harms do not hold an
  undo up. The undo of a first MX record or of a changed SPF text fails a guard
  by its nature, and it is needed most there.

For the WireGuard networks:

- **The controller holds what is wanted, and a service brings the hosts to it.**
  An action writes rows and is done. The service `wireguard.sync` then gives
  each host its whole part of a network as one planned change: at once when the
  host is there, otherwise when it is back. No host waits for another. A network
  that is deleted frees its name at once, and what a host still has to take down
  is a row of its own.
- **The answer of the host is the truth.** Every minute each host says which
  settings it holds, how its interface is and which key it uses, and only that
  decides whether it is behind. The controller keeps no "delivered" that it
  relies on, so a host that was rebuilt, put back or copied is found without
  anybody saying so.
- **The agent's changes have no undo.** The changes of the controller are
  undone, or answered by their opposite, and the hosts follow. What an undo on
  one host put back would be overwritten in the next pass.
- **The agent writes to netlink itself.** `internal/platform/wg` makes, changes
  and reads the interfaces with `golang.org/x/sys` alone. The host needs no
  package, no program is started and no library was added. Whether a kernel can
  do it is read from files, because asking the kernel would make it load the
  module, which a container shares with others.
- **One file on the host.** The record holds the settings, the sealed private
  key and the id of the host it was made for. It is written before the interface
  is made. A unit makes the interface from it at boot, before Docker and the
  agent, without a network and without a database. A copied machine finds that
  the record is not its own and leaves it alone.
- **Keys.** A host makes its key in the change that sets its interface up, and
  answers the public half. The controller makes the pair of a device, answers
  the private half once and stores it nowhere. A key that was replaced is never
  taken again, and a host that was revoked gets a new one when it is enrolled
  again. A key that a host uses unasked is taken over after a day or when an
  admin says so. The audit log names every key that was taken over unasked and
  every one that a host was told to replace.
- **One address for each host, or none.** It is enough when one of two hosts
  reaches the other. Darkpanel proposes the address, an admin chooses, and when
  the others reach a host elsewhere the page offers that place. The kernel
  itself follows a peer to where its packets come from. So the agent names it
  the address of a peer only when the peer is new, when an admin changed the
  address, or after three minutes of silence: in a trial, a wrong address that
  was named again cut a working pair for 15 seconds. A normal stop saves where
  the peers were. Without that a host that only connects out came back after two
  minutes, and with it at once.
- **Ports, ranges and packets.** The UDP port is opened only on a host that has
  an address. A host where the port is taken gets the next free one, since many
  have a WireGuard of their own on 51820. The lower half of a range is for hosts
  and the upper half for devices, so one firewall rule can name either. A
  network has one MTU, 80 less than the smallest of the interfaces through which
  its hosts reach each other.
- **Devices have their hosts as peers.** A device is attached to up to eight
  hosts and reaches each directly, so no host passes anything on for it. One
  rule in the raw table, which the unit of the network sets and takes away,
  holds a host to that. In a trial UFW let the pings of a device through a host
  that forwards, and the rules of Docker before version 28 let it reach
  published ports at a container's own address. Hosts send each other a packet
  every 25 seconds, which keeps the firewalls between them open and makes three
  minutes of silence a fault. A device sends none, because that would only cost
  its battery.
- **What is open at first.** In a new network the hosts reach every port of each
  other, and devices do not: hosts are joined to work together, and a phone gets
  lost.
- **Only a host that answers can be added.** The plan asks it whether its
  kernel, the range and the port fit, and remembers a good answer for ten
  minutes, for the plan that the engine makes again at the apply. The engine
  tells a handler that it plans again, so that a plan which a person makes asks
  anew. The agent checks everything once more before it changes anything.
- **Who has to go goes first.** A pass first takes peers away, then sets up the
  hosts whose keys the others wait for, then does the rest. An action ends the
  pass that runs, and the next one begins at once. Taking away a peer that was
  removed never waits, and a host that refuses its settings as a whole gets that
  part alone. After any other refusal a host is asked again after an hour,
  doubling to a day. The interface and the firewall rules wait apart.
- **No host holds up the others.** A pass waits three seconds for an answer and
  ten for a change. A host that is slower goes on by itself, is left alone
  meanwhile, and has the service come back at its end. A change that takes more
  than a minute counts as refused.
- **A host that lies or breaks what it is given is put right less and less
  often,** after an hour, doubling to a day: when it needs a new key again and
  again, when it has a peer again that it had let go of, and when it says again
  that it holds a network that it dropped. The wait for a key holds for whatever
  else is wanted. Otherwise two such hosts would end each other's wait, and
  change all others in every pass.
- **Firewall rules without a person to confirm them.** A network has up to three
  rules on a host, with ids made from the network and the kind. The service
  applies them with `firewall.rules.apply` and confirms at once, as the
  firewall's own background task does: they only allow something, or take back
  what the network allowed. The lockout guard runs, and the service never
  overrides it. A rule that a person deleted is not put back unasked.
- **The guard knows WireGuard.** The lockout guard and the exposure view read
  the peers of every WireGuard interface, whoever made it. An address that no
  peer may use is not looked for on it. A session that comes through the tunnel
  is checked there alone, and the UDP port below it is protected as well.
- **Ways that stay open.** A change that would cut an agent off from the
  controller is refused without an override, by the controller and once more by
  the host, which looks at its live connection. One that ends the admin's own
  way to the panel fails the guard `wireguard.lockout`, which can be overridden.
  An undo asks for no override, so it is refused then and points to the change.
- **Admins only, and no code.** Every read and change needs `admin`: a peer
  names another host and its address, which a member with a grant on one host
  must not see. No change asks for an authenticator code, because no secret is
  typed, and adding a device to a tailnet asks for none either.

For Headscale:

- **The server is a root of trust.** Whoever controls it has a say over every
  host that joined. Every read and every change of the module therefore needs
  `admin`, and so does `tailscale.node.login` when its input names a control
  server. No change asks for an authenticator code, because no secret is typed,
  and adding a device to a tailnet asks for none either.
- **A container without privileges, and one volume.** The server runs as an
  ordinary user with a read-only file system and no capability. The volume holds
  its configuration and all its data. So an uninstall of Darkpanel breaks
  nothing, one source of a backup plan is complete, and a restored volume can be
  deployed on another host.
- **A fixed address and no port.** The server has an address of its own in a
  Docker network that only its proxy joins. A proxy that forwards to a name
  would go on with the old address after a restart. On a port of the host any
  local user could listen while the server is stopped, as every backup run stops
  it, and would be sent the key to its API. The agent sends that key only after
  it has found its own container at the address.
- **A name counts with the server's public key.** The controller asks the public
  name every ten minutes, and a host asks it before it signs in there. All
  Headscale servers answer alike, so only the key tells this one from another
  that the name was led to.
- **What publishes the server is reserved.** An operator can change the proxy
  hosts of a host, and could lead the name to a server of their own: every host
  that joined afterwards would be in that one's network. Only
  `headscale.server.unpublish`, which needs `admin`, takes away the proxy host,
  its certificate and its place on the server's network.
- **Hosts join only servers that this controller made.** An agent says which
  server runs on its host, and one that was broken into could name another. The
  controller adds hosts only to a server that it deployed or published itself.
- **The kind of a key decides where it goes.** A host keeps the name of the
  server that it last tried to sign in to. Without a server in the input, a key
  of Tailscale always goes to Tailscale, and one of Headscale is refused where
  the host names no server.
- **Only Tailscale says who somebody is.** Whoever runs another control server
  gives its users any login. Sign-in by Tailscale identity therefore works only
  while the controller's host is connected to Tailscale's own server; the name in
  its preferences alone says where it is about to go. When that host moves
  to another one, the linked ids of all users and all remembered devices are
  forgotten, since each server gives out ids of its own. This amends ADR 0018
  and [ADR 0019](0019-remembered-tailnet-devices.md).
- **Calls to the server settle themselves.** Under ADR 0014 the effect of a call
  to a local daemon whose answer is lost stays in doubt for two minutes, with
  its locks held, and then waits for a person. The server finishes a call within
  milliseconds, also when the caller is gone, and what it holds shows what
  became of the call. So these effects are `Local`: the handler reads the server
  again and records what it finds. A key whose answer is lost is deleted,
  because nobody knows it. A policy whose answer is lost is taken back before
  the change ends as failed. The server changes a device and the policy before
  it stores the change, and goes by one that it then refuses, as while its disk
  is full, until it restarts. So a refusal of these is taken back the same way.
  This amends ADR 0014.
- **What a change replaced stays with the change.** The undo of a change of the
  relays or the policy needs the text from before. The journal of effects erases
  what is sealed there minutes after a later change of the same thing, which can
  be undone too. So the module keeps that text in a table of its own.
- **A lock for each object.** A change holds the user, the device or the key
  that it changes. Only what stops the server holds
  `container:darkpanel-headscale`, and a backup run that stops it holds the same
  key. With one key for the whole server, adding a device would close the undo
  of an update.
- **A failed update restores the copy, its undo does not.** The releases of one
  minor version read each other's data. The undo therefore runs the old release
  on the present data, and nothing is lost that joined since.
- **Darkpanel renews its own key.** The key to the API lives 90 days and is made
  inside the container. That needs no older key, so one that has ended or is
  refused repairs itself. The controller's service `headscale.servers` has it
  renewed, at most once in six hours. A renewal fails while a key that has to go
  is still there, and the next one deletes that before it makes another.

For every feature:

- **Controller reads.** ADR 0018 is accepted and not edited, so the classes of
  the reads that this record adds stand here.

| Action | Class | Reason |
|---|---|---|
| `cloudflare.zone.list` | fleet | The domains of the connected account are tied to no host. |
| `cloudflare.zone.get` | fleet | One of these domains, with the changes of its records. |
| `cloudflare.record.list` | fleet | The records name servers of the whole fleet, and their comments are not public. |
| `cloudflare.zone.export` | fleet | The same records as a file. |
| `wireguard.network.list` | fleet | The networks, with the states of hosts in all of them. |
| `wireguard.network.get` | fleet | Every host of a network with its addresses, and who reaches whom. |
| `wireguard.host.list` | fleet | Asks every enrolled host for its addresses. |
| `wireguard.host.get` | fleet | The networks of one host, whose peers are other hosts. |
| `headscale.server.list` | fleet | The servers of every host, with what their names lead to. |
| `headscale.server.check` | fleet | One server, whose devices are hosts of the whole fleet. |
| `headscale.host.list` | fleet | Asks every enrolled host which network it is in. |

## Alternatives considered

For the DNS records:

- One lock for each domain: rejected for the reasons above. The gate keeps what
  that lock was for.
- A table of the records that Darkpanel made: rejected. An admin may change
  every record, so nothing is decided by who made it, and each edit at
  Cloudflare would leave the table wrong. The change journal says which record a
  change made.
- The `cloudflare` module reading the tables of other modules: rejected. Each of
  their migrations could break it, and ADR 0002 keeps a module out of what
  another one owns.
- An override for a name in use: rejected. Without the panel's own name the
  admin may reach neither the panel nor the undo, and without the name that
  agents dial the whole fleet is offline.
- An undo that asks every guard, or none: rejected. Every guard would refuse the
  undo of a first MX record, and none would let an undo take the address from a
  mail server that was added since.

For the WireGuard networks:

- One composite change over all hosts of a network: rejected. It would wait for
  every host that is offline, and it may hold one step that reverts by itself,
  which has to be the last.
- A version for each host that the controller counts as delivered: rejected. It
  would still say so after the host was rebuilt or put back.
- `wg` and `wg-quick`, or the library `wgctrl`: rejected. The programs need a
  package on every host, and a file of `wg-quick` can hold commands that run as
  root. The library would be a new dependency for a handful of messages.
- Preshared keys: rejected. The controller would then hold secrets of every
  network. They help only against somebody who records today and has a quantum
  computer later.
- One host for each device: rejected. A phone keeps one VPN on at a time, so a
  device for three servers would be three devices, switched by hand.
- Passing packets on, between hosts or to the networks behind them: rejected. It
  needs forwarding and address translation, which no action of the firewall
  switches on, and Tailscale does it.
- Asking a person to confirm the firewall rules of each host: rejected. A host
  that comes back at night would be left with a closed port.

For Headscale:

- Forwarding to the container's name, or to a port on the loopback address:
  rejected for the reasons above.
- The Debian package: rejected. It starts the server while it is installed, has
  no repository to update from, and deletes the data when it is purged.
- The configuration in a directory of Darkpanel, mounted into the container:
  rejected. An uninstall would delete what the running server uses.
- The beta 0.30, which speaks Tailscale's own API: rejected until it is
  released, because it can still change.
- An authenticator code for keys and new devices: rejected. It would also keep
  API tokens from making them.
- The list of devices for viewers of the server's host: rejected. It names
  people's devices.
- Restoring the copy when an update is undone: rejected. It would forget every
  device that joined since.
- Tailscale's list of relays, downloaded by the server itself: rejected. It ends
  at once when it cannot read the list, so every restart would depend on
  Tailscale. The agent writes the list to a file, and an old list is better than
  none.
- A change of the access policy that reverts by itself unless it is confirmed:
  rejected. It could not be undone after that. The web UI names the hosts that
  the controller last reached through the network instead.

## Consequences

- An older change of a domain can still be undone after later changes of other
  names in it.
- Changes of records wait for each other, in all domains, for as long as one
  takes to check and to write.
- A module whose server gets a public name has to implement `core.NameUser`.
  Without it a change of a DNS record can cut that server off unnoticed.
- The controller knows what an agent dials only after the agent was updated and
  has connected again.
- A compromised host can claim a name that is not its own and so refuse changes
  of its record until the host is revoked.
- Whoever has the controller decides who is in a WireGuard network.
- A host that is offline, or has the module off, goes on letting in a host or
  device that was removed. The pages name it until it has answered without the
  key.
- A controller restored from a backup lets in again who was removed since, cuts
  off who was added since, and does not know the networks that were made since.
  The release of the quarantine and the user guide say what to look at.
- The name and the range of a WireGuard network never change.
- Root on the host of a Headscale server, and whoever controls the Nginx Proxy
  Manager in front of it, has a say over every host that joined. The form for a
  new server therefore proposes the controller's own host.
- A Headscale server keeps its name and the ending of its devices' names for
  good, because every device stores them.
- A controller that was replaced, or restored from an older backup, adds no
  hosts to its servers until they were deployed again on their data.
- A new minor release of Headscale needs work in Darkpanel first, because an
  update refuses to go from one to the next.
- While the controller's host is in a network of Headscale, nobody signs in by
  Tailscale identity, and a new host cannot join a tailnet while it is enrolled.
