# ADR 0025: Docker's nftables backend

**Requirements:** none

## Status

Proposed

## Context

Docker writes the firewall rules of its networks itself. By default it uses
iptables, and since version 29.0 it can keep them in nftables instead. Docker
calls that experimental and has announced that it becomes the default. An
ordinary update of its packages can then move a host.

Darkpanel protects published ports in the chain `DOCKER-USER`, which exists in
iptables alone. In nftables an accept ends one chain and not the way of the
packet, while a drop is final wherever it stands. UFW, which Docker's rules pass
by in iptables, therefore decides about every packet of a container there: its
default for routed traffic closes all published ports and cuts the containers
off, or opens every port. Docker's tables also made the whole host an
unsupported configuration, so that Darkpanel changed nothing in its firewall any
more.

[ADR 0009](0009-host-execution-safety.md) lets the agent run listed programs
with listed arguments. What a program reads was not checked, and `nft` could
only list.

## Decision

- **One policy, written in two ways.** The driver that Docker reports chooses.
  With iptables the block in `DOCKER-USER` stays as it was. With nftables
  Darkpanel has a table of its own, `inet darkpanel_docker`, with the same rules
  in the same order. The container rules, the facts about Docker and the actions
  are shared, and a few functions ask for the backend. When Docker does not
  answer, the rules in the kernel tell which one is in use.
- **The table can only close.** Its one base chain looks at every forwarded
  packet at priority -10, before UFW and Docker, which both use 0, so that
  nothing depends on which of the two started last. It drops what the policy
  refuses and marks what it lets through. One line in UFW's rules lets marked
  packets pass. When the table or the line is missing, every published port is
  closed. The line stands in `ufw-after-forward`, behind the admin's own routed
  rules, so that a denial made by hand still counts.
- **The mark** is the bit `0x1000000`, which Tailscale, Kubernetes, WireGuard
  and Docker's overlay networks leave alone. The table clears it on every
  forwarded packet first. A host on which another rule uses it behind the table
  is not supported.
- **UFW has to deny routed traffic.** With allow, a missing table would open
  every port. Turning the integration on therefore changes allow to deny on
  nftables, and turning it off puts allow back unless somebody has set the
  default since. When other forwarded traffic would stop, the plan names it and
  asks for a confirmation of its own.
- **Loaded before it is needed.** The table is also loaded, and nothing else
  changed, when Docker's next start will use nftables, and on a host that is not
  supported with nftables. A unit loads it at boot, before Docker. Otherwise a
  source that a rule denies could reach its port between Docker's start and the
  agent's first pass.
- **The rules follow a switch by themselves.** After somebody has changed the
  backend, the background pass changes Darkpanel's own rules, in both
  directions. That the integration is on is the consent to it. The pass never
  changes the default for routed traffic and overrides no guard.
- **An undo opens nothing.** A restored snapshot and a repair write the rules for
  the backend that Docker uses by then. The undo of a change leaves the table
  loaded while the integration is on and Docker uses nftables, also when there was
  none before the change.
- **Darkpanel moves no host.** No action and no update changes the backend. The
  page and the user guide say how it is done by hand, and the page shows the
  commands that the host needs.
- **Staying on iptables is asked for.** On request Darkpanel writes
  `"firewall-backend": "iptables"` into `/etc/docker/daemon.json`, so that no
  update of Docker switches the host. It edits the file as text: one line goes
  in or out, and every other byte stays. Docker checks the file before and
  after, and keeps running. The background pass never writes the line, a request
  without the new input does what it always did, and no snapshot brings the line
  back. A Docker older than 29.0 does not start with it, so there it is not
  written.
- **Verdicts describe what is loaded.** The lockout guard and the exposure view
  walk Docker's tables and Darkpanel's own as `nft` prints them. A rule in
  Docker's tables that Darkpanel cannot read makes the exposure of a published
  port unknown. It does not make the host unsupported, and the guard leaves it
  out before a change and after it alike: Darkpanel never changes those tables,
  so the rule acts the same both times.
- **What a program reads is checked.** `ExecRule.Stdin` looks at the input
  before the program starts, and a rule that has such a check cannot be used
  with an input that is not known beforehand. `nft` may load one text, the one
  that replaces or removes this table. So `flush ruleset` cannot be sent, not
  even by a fault in Darkpanel.
- **Many rules in one load.** When more than 20 of Darkpanel's rules for
  containers come or go in one change, Darkpanel writes them into UFW's two rule
  files and loads these as `ufw` does. A call of `ufw` for each takes 0.2
  seconds, and a change has 45.
- **From Docker 29.10.0, without Swarm.** Older versions add rules twice and
  leave some behind. A service of a Swarm shows no container behind its port.

## Alternatives considered

- Only keeping hosts on iptables, and refusing nftables as before: rejected. A
  host that somebody has switched would have no managed firewall at all, and
  iptables will leave Docker one day.
- The block in chains of UFW: rejected. `ufw reload` empties them, and every
  published port was open for about 0.7 seconds at each reload.
- Routed rules of UFW for each container: rejected. They cannot name the port of
  the host, change with every address of a container, and stay open when the
  table is missing. For the same reason they are not kept as a second layer.
- Docker's option `bridge-accept-fwmark`: rejected. Marked traffic would reach
  ports that no container publishes.
- Rules in Docker's own tables, or a load through `/etc/nftables.conf`:
  rejected. Docker empties its tables at every start, and the file of the
  distributions begins with `flush ruleset`.
- A mark on the connection instead of the packet: rejected. It would outlive the
  rule that set it.
- Refusing a host whose Docker writes rules that Darkpanel cannot read:
  rejected. Docker says that its rules change between releases. The rules could
  then not follow a container to its new address, and its port would stay
  closed.
- An action that moves a host to the other backend: rejected while Docker calls
  nftables experimental.
- Keeping every host on iptables unasked: rejected. Nothing changes by itself in
  a file of another program.

## Consequences

- Turning the integration off or taking Darkpanel off the host can cut
  containers off on nftables, where on iptables it opens their ports. The plan
  of the one and the output of the other say which of the two happens.
- A new network whose bridge has a name of its own has no connections until the
  next pass, which Docker's event starts. Machines behind a bridge `br-*` that
  is not Docker's follow UFW's routed rules.
- Rules in `DOCKER-USER` do nothing on nftables. A routed denial made by hand
  always closes a container's port there; on iptables it does so only where it
  stands before Darkpanel's rule for the port.
- The table sees forwarded packets alone. What `docker-proxy` serves follows
  UFW's incoming rules, so Darkpanel says that its rules decide only after it has
  followed a packet to each published port.
- A table of another program still makes the host an unsupported configuration,
  also the one that Docker's documentation recommends in place of `DOCKER-USER`.
- After a new release of Docker the exposure of published ports can be unknown
  until Darkpanel is updated. Who gets in does not depend on it.
- An agent from before this decision refuses every change of the firewall on a
  host that has the table. The user guide names the commands that remove it.
- Three things would change this decision: Docker makes nftables its default, no
  longer calls it experimental, or removes iptables. Then keeping hosts on
  iptables ends, and new hosts start on nftables.
