# Architecture decision records

Decisions every Darkpanel epic builds on.
Check the files with `bash scripts/check-adrs.sh --complete`.

## Index

- [ADR 0001: Stack, layout and process model](0001-stack-and-layout.md)
- [ADR 0002: Module contract and compatibility](0002-module-contract.md)
- [ADR 0003: Controller–agent protocol, identity and
  enrollment](0003-agent-protocol.md)
- [ADR 0004: Change lifecycle, locking and recovery](0004-change-lifecycle.md)
- [ADR 0005: Storage, migrations, secrets and keys](0005-storage-and-secrets.md)
- [ADR 0006: API, listeners, authentication and CLI](0006-api-and-cli.md)
- [ADR 0007: Release, signing, update and rollback](0007-release-and-update.md);
  its approval-gated signing is superseded by ADR 0015
- [ADR 0008: Integration test harness](0008-test-harness.md)
- [ADR 0009: Host execution safety](0009-host-execution-safety.md)
- [ADR 0010: Web certificate authority](0010-web-certificate-authority.md)
- [ADR 0011: Actors, reserved CLI names and package
  layout](0011-actors-cli-names-and-layout.md)
- [ADR 0012: M2 contract and layout
  additions](0012-m2-contract-and-layout-additions.md)
- [ADR 0013: Go toolchain patch version](0013-go-toolchain-patch-version.md)
- [ADR 0014: v1 core extensions](0014-v1-core-extensions.md)
- [ADR 0015: Automatic release](0015-automatic-release.md)
- [ADR 0016: System module](0016-system-module.md); narrows ADR 0011's
  reserved names and ADR 0012's reservation of `system`
- [ADR 0017: Design language](0017-design-language.md)
- [ADR 0018: Roles, host groups and sign-in methods](0018-roles-host-groups-sign-in.md)
- [ADR 0019: Remembered tailnet devices](0019-remembered-tailnet-devices.md);
  amends ADR 0018's Tailscale identity decisions
- [ADR 0020: Host administration access](0020-host-administration-access.md);
  bounds the exceptions to ADR 0009 and extends ADR 0003 with duplex channels
- [ADR 0021: Data services](0021-data-services.md); adds pinned tool
  downloads, kept owned trees and the untrusted stack policy to ADR 0009
- [ADR 0022: Monitoring and audit](0022-monitoring-and-audit.md); adds agent
  reads without a route and classes the reads that came after ADR 0018
- [ADR 0023: Data services follow-up](0023-data-services-follow-up.md); adds to
  ADR 0021 how a host signs in to container registries and whose rights a
  restored PostgreSQL dump has
- [ADR 0024: Networking](0024-networking.md); adds locks on DNS names, the names
  in use, the address an agent dials, WireGuard networks that a service keeps on
  the hosts, and Headscale servers; amends ADR 0014 on calls to a local server,
  and ADR 0018 and ADR 0019 on Tailscale identities
- [ADR 0025: Docker's nftables backend](0025-docker-nftables.md); adds a table
  of Darkpanel's own for published ports, and to ADR 0009 the check of what a
  program reads

## Format

Every ADR starts with `# ADR NNNN: <title>`, then a `**Requirements:**` line
naming the product-spec requirements it serves, then the sections Status,
Context, Decision, Alternatives considered and Consequences, in that order.

## Lifecycle

- `Proposed`: written, may still be corrected while its epic is open.
- `Accepted`: set when the epic that wrote it closes. From then on the ADR is
  not edited; a change needs a new ADR.
- `Superseded by ADR NNNN`: the newer ADR replaces it; the old file stays.

## Shared contracts

Every ADR uses these definitions and does not redefine them.

- **Names.** Action names are `<module>.<noun>.<verb>` in lower case, for
  example `firewall.rule.add`. Versions are positive integers written `v1`.
  Host ids and change ids are ULIDs. JSON fields are camelCase.
- **Schemas.** JSON Schema draft 2020-12, generated from Go types with
  `github.com/invopop/jsonschema`. The struct tag `secret:"true"` marks a field
  that is encrypted at rest wherever it is stored, including inside plan
  records and snapshots, is write-only through the API, and is redacted from
  logs, audit, diffs, events and errors.
- **Action classes.** Every action is exactly one of:
  - `read`: changes nothing.
  - `revertible`: stores a snapshot and arms a confirm-or-revert timer.
  - `compensable`: undone by a named compensating action; no timer. One may
    also require typed confirmation (`TypedConfirmation`), as
    `core.user.invite` does.
  - `irreversible`: cannot be undone (for example pruning volumes); requires
    typed confirmation.
- **Errors.** RFC 9457 problem details with a stable `code` field, from the
  registry in `internal/core/errcode`. ADR 0014 adds the codes of the v1
  modules (`firewall.*`, `docker.*`, `tailscale.*`, `tailnet.*`, `cloud.*`,
  `npm.*`, `cloudflare.*`, `derp.*`, `panel.*`) and the lifecycle codes
  `core.needs_repair`, `core.recovering`, `core.undo_conflict`,
  `core.change_busy`, `core.uninstalling`, `core.stream_limit`,
  `core.child_failed`, `core.deadline_exceeded` and `core.quarantined`.
- **Actors.** Audit actors are `user:<id>`, `token:<id>`, `agent:<host id>`,
  `local:root@<host id>` and `system:<job>`; ADR 0011 adds `anonymous` and
  `local:uid-<n>@<host id>`; ADR 0012 adds `system:rollout`,
  `system:update-schedule` and `local:root@unenrolled`; ADR 0014 adds
  `system:recovery`, `system:listen.cert`, `system:<task id>` for module
  background tasks and `system:<service name>` for controller services
  (`system:firewall.reconcile`, `system:tailnet.keysweep`,
  `system:cloudflare.hostnames`).
- **Version skew.** The controller is never older than its agents. It supports
  agents of the same and the previous minor version, is updated first, and
  drives agent updates up to its own version.

## Deferred decisions

- `darkpanel controller backup` and `restore` (ADR 0005) are built by the M8
  Production rollout and runbook epic.

## Traceability

Product-spec requirements that depend on these decisions, with the part of
each ADR's Decision section that serves them. `none` means the requirement is
decided by its own epic, not by an ADR.

| Requirement | ADRs (Decision part) |
|---|---|
| R1 | 0002 (module contract), 0003 (protocol), 0004 (change lifecycle), 0005 (storage and migrations), 0006 (API versioning), 0007 (release signing) |
| R5 | 0002 (manifest interface, compiled-in modules), 0014 (extension package and frozen call sites) |
| R6 | 0002 (compatibility rules) |
| R7 | 0002 (action declaration), 0006 (REST, CLI), 0011 (reserved CLI names) |
| R8 | 0005 (migrations) |
| R9 | 0002 (enablement and preflight) |
| R10 | 0004 (plan, apply ordering, compensable and irreversible actions), 0014 (effects journal and undo, composites, repair and release, module recovery handlers) |
| R11 | 0009 (commands, files), 0014 (host clients, owned paths and exec rules) |
| R12 | 0005 (secrets), 0006 (authentication boundary), 0014 (secret delivery) |
| R15, R16, R17 | 0006 (authentication boundary) |
| R18 | 0003 (journal delivery), 0004 (apply ordering, compensable and irreversible actions, controller-side actions), 0011 (actors) |
| R19 | none: a stored role field, decided by the identity epic |
| R20 | 0006 (listeners), 0010 (web authority) |
| R21 | 0008 (harness) |
| R22 | 0003 (identity, transport) |
| R23 | 0003 (enrollment, certificates and revocation) |
| R24 | 0002 (schema hashes), 0003 (hello), 0012 (schema hashes, agent routes) |
| R25 | 0003 (hello) |
| R26 | 0001 (process model), 0003 (transport), 0007 (update action) |
| R27 | 0003 (hello, liveness) |
| R28 | 0003 (journal delivery), 0004 (startup recovery), 0006 (local access) |
| R29 | 0007 (release hosting), 0012 (install script verification) |
| R30 | 0009 (files) |
| R31 | 0006 (local access), 0007 (rollback) |
| R32 | 0007 (signing, keys), 0015 (automatic release) |
| R33 | 0007 (update action, update transaction, rollback), 0012 (update lock, rollback claim, health rule) |
| R34 | 0005 (migrations, expand then contract, backups), 0007 (update transaction, stepping) |
| R35 | 0007 (trusted comment carries the channel; scheduling is decided by the self-update epic) |
| R36 | 0007 (order and rollouts) |
| R54 | 0014 (Compose exceptions) |
| R58 | 0014 (cloud plumbing) |
| R61 | 0014 (DERP as a signed artifact under systemd) |
| R69 | 0014 (cloud plumbing) |
| R70 | 0014 (`cloudflared` as a container) |
| R72 | 0014 (runtime listeners and trusted proxies) |
| R80 | 0012 (signature files, release index) |
