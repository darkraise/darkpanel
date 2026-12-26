# Darkpanel

[![CI](https://github.com/Darkraise/darkpanel/actions/workflows/ci.yml/badge.svg)](https://github.com/Darkraise/darkpanel/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Darkraise/darkpanel?include_prereleases)](https://github.com/Darkraise/darkpanel/releases)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Darkpanel is a single-binary fleet manager for owners of unmanaged Linux
servers. One controller, with a CLI and a web UI, manages the firewall, Docker,
Tailscale and the services you expose on each host, administers its services,
users, SSH and scheduled jobs, and every host updates itself from signed
releases with automatic rollback.

## Features

- **One binary, two roles.** `darkpanel serve` runs the controller; `darkpanel
  agent run` runs the agent on every host. Agents connect out to the controller
  over mutual TLS and open no listening port of their own.
- **Safe changes.** Every change shows a plan before it applies, lands in an
  audit log, and where it can, comes with an undo. An undo that could grant
  root, such as putting back a deleted job or a job's previous script, asks
  for a fresh authenticator code. A firewall change reverts by
  itself unless you confirm it, and is refused when it would cut your own
  access.
- **Modules.** [hostinfo](docs/user/modules/hostinfo.md), operating system
  packages, updates and reboots in [System](docs/user/modules/system.md), a UFW
  [firewall](docs/user/modules/firewall.md) that also decides who reaches the
  ports Docker publishes, whether Docker uses iptables or nftables,
  [Docker](docs/user/modules/docker.md), which it can also install and sign in
  to private registries,
  [Tailscale](docs/user/modules/tailscale.md) and its
  [tailnet](docs/user/modules/tailnet.md), [DERP](docs/user/modules/derp.md)
  relays, exposure through [Nginx Proxy Manager](docs/user/modules/npm.md)
  or [Cloudflare tunnels](docs/user/modules/cloudflare.md), the [DNS
  records](docs/user/modules/cloudflare.md#dns-records) of your domains at
  Cloudflare, where each change is checked for what else it would break and
  can be undone, and fleet-wide backups to
  [backup](docs/user/modules/backups.md) destinations on S3, B2 or SFTP,
  with scheduled backup plans on each host that also dump managed
  databases, apply their retention and check the repository weekly,
  restores of a snapshot or of chosen paths as a copy beside the live
  data or in place over files, volumes and managed databases, after a
  snapshot of what is overwritten and, for PostgreSQL, with the rights of the
  data's owners instead of the superuser's, and managed databases:
  PostgreSQL and MySQL
  [database](docs/user/modules/databases.md) instances in containers that
  you create, start, stop, update and remove from the panel, with their
  databases, users and grants; a failed image update restores the previous
  image. Git stacks: a [stack](docs/user/modules/stacks.md) records a Compose project
  that lives in a Git repository, with its checkout, data directory and
  deploy key on the host; a fetch through a locked-down git shows the
  commits waiting to deploy, a deploy checks an untrusted stack's Compose
  files on the checkout and puts the previous commit back when the new one
  does not run healthy, an update pulls the deployed commit's images and
  puts the previous images back on failure, an admin can trust a stack with
  root after a step-up, its env values and HTTPS token are stored
  sealed, the key can be rotated, and deleting a stack keeps its volumes and
  data unless you choose otherwise. Daily image update checks show which images
  have updates, and a Compose project, a stack or a database instance can
  be updated from the panel or automatically inside a daily window, with
  the previous images put back when the new ones do not run healthy.
- **Private networks.** Choose some hosts, and Darkpanel connects each to every
  other through encrypted [WireGuard networks](docs/user/modules/wireguard.md):
  it picks a free address range, opens the ports, sets the hosts up and keeps
  them that way, also one that comes back after a week. The page shows which
  connections stand, and what may be in the way of one that does not. Phones and
  laptops join with a QR code, and removing one cuts it off within seconds.
- **A control server of your own.** Run
  [Headscale](docs/user/modules/headscale.md) for Tailscale's clients, without a
  Tailscale account: one change starts it in a container on a host of yours and
  publishes it through Nginx Proxy Manager, or you put your own proxy before it.
  Hosts join in one step, laptops and phones with the code they show. The pages
  list every device and who owns it, hold the access policy, and say what is
  wrong when the server's name does not lead to it.
- **Host administration.** Start, stop and enable systemd
  [services](docs/user/modules/services.md) and read or follow their journal,
  with unit file text and Darkpanel's own service logs shown to admins only;
  manage login [users and SSH](docs/user/modules/users.md) keys and harden the
  SSH daemon behind a lockout guard and a revert timer; ban SSH attackers with
  [fail2ban](docs/user/modules/fail2ban.md); run [scheduled
  jobs](docs/user/modules/jobs.md) as systemd timers, from root-only scripts
  systemd hands to each job; and set kernel parameters
  and a swap file with [tuning](docs/user/modules/tuning.md).
- **Console.** Admins can open a root terminal and a file manager for a
  host's files in the browser with the [console](docs/user/modules/console.md).
  It is off until turned on per host, asks for an authenticator code, records
  every session and file change in the audit log, and root on the host can deny
  it and scheduled jobs together in a host policy file; the panel shows a
  change to it within seconds.
- **Signed updates.** A host updates one at a time, the controller's own host
  first, from releases whose minisign signature it verifies. Each update takes a
  backup, keeps the previous binary, and rolls back within two minutes when the
  new version fails its health check.
- **Private by default.** There is no default account. The web interface
  listens on loopback and on Tailscale addresses only, and sign-in needs a
  password and a TOTP code, or an [OIDC provider or Tailscale
  identity](docs/user/sign-in.md) linked to a user an admin added. Tailscale
  identity asks for the code once per device.
- **Members.** Admins invite [members](docs/user/users-and-roles.md) who see
  and act only on the host groups their grants name, as viewers or operators.
- **Metrics and alerts.** Each host's CPU, memory, disk, network and load are
  [charted](docs/user/metrics-and-alerts.md) for up to 90 days, and alert rules
  send [notifications](docs/user/notifications.md) to ntfy, Telegram, Discord,
  email or a webhook, as do failed changes and updates.
- **Monitors.** Any host of the fleet can [watch websites, ports, certificates
  and machines](docs/user/modules/monitors.md), every minute or as often as you
  choose. A message says that a target is down or that its certificate is about
  to end, and another that this is over; when the host that checks has lost its
  own connection, one message says so instead of one for each target. Darkpanel
  suggests the names it knows from its proxies, tunnels and relays, and shows
  the uptime and response times of up to 90 days.
- **Security check.** Once a day Darkpanel [checks each
  host](docs/user/modules/baseline.md) for what lets an attacker in or keeps a
  problem hidden: sign-in over SSH, accounts, updates, the firewall and open
  ports, Docker, files that root runs and kernel settings. Each finding says why
  it matters and what to do and leads to the page that repairs it, admins accept
  the ones that are fine, and new critical and high ones send a notification. It
  only reads, and what a check could not look at never counts as passed.
- **One look.** The web interface follows one
  [design language](docs/dev/design-language.md), Glass on
  darkraise-ui: status shows as dots, pills, gauges and charts that always
  carry their value as text, on screens from desktop down to phone width.
- **Open interfaces.** Every action is a CLI command and a REST route, with an
  [API reference](docs/api/README.md) and an OpenAPI description.

Supported hosts: Ubuntu 22.04, 24.04 and 26.04, and Debian 12 and 13, on amd64
and arm64.

## Status

Darkpanel is pre-1.0. The newest build is a release candidate, published as a
pre-release on the [Releases](https://github.com/Darkraise/darkpanel/releases)
page; it is the build the install command below installs. Use it on servers you
can rebuild, and expect changes before v1.0. See [CHANGELOG.md](CHANGELOG.md)
for what changed and [SECURITY.md](SECURITY.md) for the support policy.

## Quick start

On the server that will run the controller:

```sh
curl -fsSL https://github.com/Darkraise/darkpanel/releases/download/v1.0.0-rc.12/install.sh -o install.sh
sudo sh install.sh
```

The script asks whether the server is the controller or an agent, which version
to install and how agents reach the controller, shows the equivalent command
line, and installs once you confirm. It verifies the release's signature and
checksum before it installs anything. To read it first, see [Check install.sh
before you run it](docs/user/install.md#check-installsh-before-you-run-it).
The installer can also open the web UI on the server's own address over plain
HTTP; see [Open the web UI on a public
address](docs/user/install.md#open-the-web-ui-on-a-public-address).

Then create the first admin on that server. It asks for a password and shows a
QR code for an authenticator app:

```sh
sudo darkpanel user create --username admin
```

The web interface listens on the server's loopback address. From your own
machine, forward the port and open `http://127.0.0.1:8080`:

```sh
ssh -L 8080:127.0.0.1:8080 <host>
```

If another program holds port 8080 there, the installer says so before it changes
anything; [choose another port](docs/user/install.md#when-a-port-is-taken) with
`--web-port`.

Add each other server from the Hosts page, or with `darkpanel host create
--name <name>`, and run the same install command there as an agent with the
enrollment token it shows.

## Documentation

| Read | To |
|---|---|
| [User guide](docs/user/README.md) | install, administer and uninstall Darkpanel, and use each module |
| [Runbook](docs/runbook.md) | recover from a lockout, a failed update or a lost controller |
| [API reference](docs/api/README.md) | script against the REST API |
| [Versioning and compatibility](docs/versioning.md) | understand versions, channels and update rules |
| [Threat model](docs/security/threat-model.md) | see what Darkpanel defends against |
| [Architecture decisions](docs/adr/README.md) | learn why it is built this way |
| [Module guide](docs/dev/module-guide.md) | write a module |

## Build from source

You need Go 1.27.5, Node 24, pnpm 11.17.0 and GNU make.

```sh
make build
```

This builds the web UI, then static Linux binaries with the UI embedded:
`bin/darkpanel-linux-amd64` and `bin/darkpanel-linux-arm64`.
`bin/darkpanel-linux-amd64 version` prints the version a binary was built from.

## Contributing

Contributions are welcome. [CONTRIBUTING.md](CONTRIBUTING.md) explains the make
targets, how to run a development server and what a pull request needs,
including updating this README and the docs when a change alters what users
see or do. Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md).
Report a vulnerability as [SECURITY.md](SECURITY.md) describes, not in a public
issue.

## License

MIT; see [LICENSE](LICENSE).
