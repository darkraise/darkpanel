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

[ADR 0004](0004-change-lifecycle.md) closes the undo of a change once a later
one took one of its lock keys. [ADR 0018](0018-roles-host-groups-sign-in.md)
has every controller-side read declare the class of its host data.

## Decision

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
- **Controller reads.** ADR 0018 is accepted and not edited, so the classes of
  the reads that this record adds stand here.

| Action | Class | Reason |
|---|---|---|
| `cloudflare.zone.list` | fleet | The domains of the connected account are tied to no host. |
| `cloudflare.zone.get` | fleet | One of these domains, with the changes of its records. |
| `cloudflare.record.list` | fleet | The records name servers of the whole fleet, and their comments are not public. |
| `cloudflare.zone.export` | fleet | The same records as a file. |

## Alternatives considered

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
