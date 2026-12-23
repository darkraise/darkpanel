# ADR 0021: Data services

**Requirements:** none

## Status

Accepted

## Context

The data service modules (`backups`, `databases`, `stacks`) and the docker
module's image update checks keep data that matters more than Darkpanel
itself: backups of every host, database files, and Compose projects deployed
from Git. They need things no earlier module needed. restic is not packaged
at a usable version on every supported OS. Backup runs must go on while the
agent is down or updating. Databases and stacks write nested directory trees
that must outlive `darkpanel uninstall`. Background checks fetch from remote
places on a timer. Several actions must lock one Compose project whose name
only the input carries. A stack runs a configuration that someone outside
Darkpanel wrote. And two services change hosts with no person at the
keyboard.

ADR 0009 keeps every module inside declared programs and declared paths, and
ADR 0020 bounds the host administration modules' exceptions to it. This
record states what the data services add to those fences, and the bound of
each addition.

## Decision

- **Pinned tool downloads.** `platform.Tools` pins restic: one version and,
  for amd64 and arm64, the release asset, its SHA-256 from upstream's signed
  `SHA256SUMS` and the SHA-256 of the decompressed binary.
  `Tools.Ensure(ctx, "restic")` downloads the asset from the upstream release
  under a file lock, checks both sums and installs the binary at
  `/var/lib/darkpanel/tools/restic-<version>`, mode 0755 owner root. A
  mismatch is `tools.checksum_mismatch` and leaves nothing behind; a failed
  download is `tools.download_failed`, with no fallback to an older version.
  Ensure runs before every restic call, so a Darkpanel update that moves the
  pin moves every host's restic at its next use. The exec allowlist names
  that one path.
- **Owned trees.** A new owned-path kind `tree` declares a root directory
  whose nested files the module writes through `Files.Tree(root)`: every open
  resolves below the root without following a symlink, writes are a temporary
  file and a rename, and removal never follows a symlink. A tree with `Keep`
  is host data: uninstall leaves it in place and says so. The kept trees are
  `/var/lib/darkpanel-data/restores`, `/var/lib/darkpanel-data/databases` and
  `/var/lib/darkpanel-data/stacks`. Allowlisted programs (restic, git,
  Compose) write below a tree only at paths the exec rule pins to it.
- **Backup runs outside the agent.** Each backup plan has its own systemd
  service and timer, whose service runs `darkpanel agent backup run <slug>`.
  The command runs as root, opens the agent database with the agent's sealer,
  reads the plan, repository and secrets from it, runs restic itself and
  writes its run record there. A timer that fires while the agent is down
  still backs up. Nothing secret is on an argument vector.
- **What a backup run removes.** Every snapshot of a run has a tag
  `series:<id>`, made from the id of the change that created the plan and the
  names of what the snapshot holds. A run lets restic forget only in the series
  it added to, and only under its own host's id. Two hosts can use one
  repository, a deleted plan's name can be used again, and a source can be gone
  for a while or leave the plan: none of these may cost the snapshots of
  another host, plan or set of sources. Those stay until an admin removes them
  with restic. A snapshot that lacks files restic could not read is tagged
  `incomplete` as well and counts by itself.
- **Refreshing reads.** Background checks (`stacks.stack.fetch`,
  `docker.images.check`) are reads that may write their module's own cache
  tables. They need `operate`, never enter the change history and take no
  lock key; plain reads serve the cache.
- **Compose project lock key.** Every action that runs Compose on one project
  holds `compose:<project>`. `ActionSpec.LockKeysFor` computes lock keys from
  the input at plan; the engine stores them on the plan and the change, and
  apply, undo, repair and recovery take them beside the static keys. The
  registry requires the prefixes such keys may carry (`compose:`, `stacks:`)
  and plan refuses any other key. A backup run, which is no change, takes
  `compose:<project>` as a lock row with owner `backup-run:<slug>` while it
  stops a project's containers or dumps a managed instance; the run, its
  finish command and the agent release such rows. A key held by a restore in
  place that waits for the run is borrowed from it and given back. An update
  meets such a row with `lock.held` at its plan, which a rollout waits out, and
  so it does the lock of a change that ends by itself: one that is applying,
  undoing or recovering. The lock of a revertible change, or of one in
  `needs_repair`, needs a person and still fails the host with
  `update.unconfirmed_changes`. Actions on a single container or volume hold no
  project's key. While a run or a restore in place has the host's backup lock,
  they are refused with `backups.busy` for the volume and the containers that
  its stop-state file names. A container started outside Darkpanel shows in its
  start time, and then the run ends partial and the restore fails.
- **An image update changes images alone.** `docker.compose.update` runs
  Compose on the services that run, by name, without the services they depend
  on and with the number of containers each has
  (`up -d --no-build --no-deps --scale=<service>=<n> -- <service>`), and
  refuses what an `up` would change beside the image. It needs `operate` and
  runs unattended, while `docker.compose.up`, which applies the project's
  files, needs `admin` and a typed name. Before it starts it records what the
  files declare, as a hash, so that its undo can tell an edited project from
  one whose update was cut off.
- **The `darkpanel-data` network.** Managed database containers join the
  owned bridge network `darkpanel-data` and publish their port on
  `127.0.0.1` only. It is the one owned network others may join: a Compose
  project may declare it as external, and `docker.network.connect` and
  `.disconnect` accept it for containers no module owns. Removing or
  reconfiguring it stays refused.
- **The untrusted stack policy.** Before a deploy, update, undo or delete has
  Compose start or remove anything, the stack's configuration is checked
  twice, raw and as Compose resolves it, against an allowlist: no privileged
  containers, host namespaces, added capabilities, devices or binds outside
  the stack's own directory. Compose reads the files as the raw check wrote
  them back, never as they were committed. A violation is
  `stacks.restricted`, naming the file, service and key and never a value; a
  delete and the undo of a first deploy then remove the containers without
  Compose. `stacks.stack.trust` lifts the policy, under step-up:
  whoever can write to a trusted stack's repository holds root on the host,
  and the web UI says so ("Trusted with root"). Untrusting restores the
  policy; its undo needs step-up too.
- **Memory limits of programs.** A call of an allowlisted program may bound the
  memory of each of its processes (`core.Cmd.MaxMemory`); the runner starts it
  through util-linux's `prlimit`. git and `docker compose config` run under one
  on a stack's repository, trusted or not, because a few hundred bytes there
  can ask for all the memory of the host within seconds.
- **Repository passwords and the recovery kit.** The controller generates
  each host repository's password, holds it sealed, and pushes it with the
  destination's credentials to the host, which holds its own sealed copy. The
  first initialisation shows a recovery kit once: location, password and an
  upstream restic command that restores without Darkpanel.
  `backups.repo.reveal` shows the password again under step-up. The kit's
  command runs as root on another machine, so the controller makes it and checks
  what it takes from the host's answer, through `ActionSpec.Relay`. What differs
  from its own record is shown all the same, and marked as the host's word: after
  a restore from an older backup it is the host that is right. Adopting an
  existing repository takes its pasted password through `backups.repo.adopt`,
  under step-up, because `ActionSpec.StepUp` is static. A password is kept from
  before a host is told it, and kept when another takes its place, until the
  destination is deleted: only the host says whether one opens the repository.
- **Who is sent a destination's credentials.** Every host at a destination
  shares them, so the controller sends them only to a host whose repository a
  fleet admin set up or adopted there, until that repository is given up. A
  host's list of its repositories never brings this back, and a test of the
  destination, which hands them out as well, is refused from such a host. That a
  host was asked to forget one the controller keeps itself, through
  `ActionSpec.Planned` and `ActionSpec.Sent`, because a host that is no longer
  trusted need not say so. The host's refusal counts only as long as the
  credentials did not change, and its word that the forget failed not at all: it
  can be another one a moment later. The ids of the controller's changes tell
  whether it was asked before or after a setup began. An update of the
  destination can end a setup without asking the host at all. A backup of the
  controller says nothing of what was given up after it was taken, so a restored
  controller sends nothing until an admin updates the destination.
- **Automatic changes.** Two controller services change hosts with no person
  acting: the stacks poller deploys new commits of a stack with automatic
  deploy on as `system:auto-deploy`, and the image check service updates
  projects inside their automatic update window as `system:auto-update`.
  Their changes go through plan and apply like any other, appear in the
  audit under those actors, and announce their own failures
  (`stack.deploy_failed`, `image.auto_update_failed`) rather than
  `change.failed`. When such a change could not be rolled back either and
  needs repair, `change.failed` is sent as well.

## Alternatives considered

- Distribution restic packages: rejected. Several supported releases ship a
  version without `restore --delete`, and versions would differ by host.
- Running backups inside the agent process: rejected. A backup would stop
  whenever the agent restarts or updates, and a long backup would hold agent
  resources.
- Retention by the plan's name, or by the paths that restic records: rejected.
  A name is used again, on another host too, and the recorded path of a source
  behind a symbolic link changes with the link.
- Plain `managed-dir` declarations for database and stack data: rejected.
  They hold flat files only, and uninstall would delete data an operator
  keeps.
- Background checks as changes: rejected. Every poll would fill the change
  history and contend for project locks.
- Running stacks as written, with no policy: rejected. Anyone who can push
  to a repository would hold root on every host deploying it without an
  admin ever saying so.
- Keeping repository passwords only on the host: rejected. Losing the host
  would lose the backups made to protect it.

## Consequences

- Hosts download restic from upstream on first use and after each pin move;
  a host that cannot reach the release URL cannot back up until it can.
- `darkpanel uninstall` leaves `/var/lib/darkpanel-data` in place, with the
  data volumes of managed databases and the stacks' volumes.
- An admin who trusts a stack hands root on that host to the repository's
  writers; the audit records who trusted it.
- One destination credential per host can delete the repositories of other
  hosts at the same destination; the threat model recommends provider-side
  object lock.
- Automatic changes may run at night with no one watching; their failures
  roll back and notify.
