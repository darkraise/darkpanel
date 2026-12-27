# Install Darkpanel

Darkpanel has two roles. The controller runs the web interface, the API and the
database, and one controller manages many hosts. An agent runs on every managed
host, including the controller's own, and carries out the controller's
changes. You install the controller first, then add the other hosts.

## Before you start

You need:

- A host running Ubuntu 22.04, 24.04 or 26.04, or Debian 12 or 13, on x86_64
  or aarch64. `install.sh` stops on any other system.
- Root access. Run the installer with `sudo`.
- These tools on the host: `openssl`, `sha256sum`, `tar`, `base64`, `od`, and
  either `curl` or `wget`. `install.sh` names the first one it cannot find.
- On the controller's host, the TCP ports 8080 and 7443 of the loopback
  address. When another program holds 8080, [choose another
  port](#when-a-port-is-taken) for the web interface.

## Install the controller

Run `install.sh` from the latest release on the controller's host. Until a
stable v1.0.0 is published, `releases/latest` has no release, so use the
release candidate's address from [Install a release
candidate](#install-a-release-candidate). With no
options it asks for the role, the version and the address agents connect to,
and for a controller whether to open the web UI on a public address, shows
the equivalent command line, and installs once you confirm:

```sh
curl -fsSL https://github.com/Darkraise/darkpanel/releases/latest/download/install.sh -o install.sh
sudo sh install.sh
```

Download the script before you run it. Piped into `sudo sh`, its questions
cannot read your keys where sudo runs commands in a terminal of its own, as it
does by default on Debian and Ubuntu, and `install.sh` stops with that advice.

To install without questions, download it and pass the options:

```sh
curl -fsSL https://github.com/Darkraise/darkpanel/releases/latest/download/install.sh -o install.sh
sudo sh install.sh --role controller --agent-advertise <address agents reach>:7443
```

`--agent-advertise` is the address that enrollment tokens tell new agents to
connect to. Use a name or an IP address that every host you add can reach. It opens
nothing by itself: the controller takes agents on loopback and on the host's Tailscale
address. When the others reach this host at another address, such as one of your local
network, add `--agent-listen <that IP address>:7443`, or they cannot be enrolled. That
goes for each command below too. The installer asks for this when you run it with
questions.

`install.sh` accepts these options:

- `--role controller` or `--role agent` is required. It chooses what to install
  on this host.
- `--version X.Y.Z` installs that version. Without it, `install.sh` reads the
  release index and installs the newest stable release.
- `--base-url URL` downloads from a mirror instead of the release site. The URL
  must start with `https://` or `http://`. A mirror needs no trust of its own,
  because `install.sh` installs a release only when a key it carries signed
  that release's `checksums.txt`.
- `--agent-listen <ip>:<port>` adds an address of this host for the agent
  listener. Repeat it for more than one address.
- `--agent-advertise <host>:<port>` sets the address enrollment tokens carry
  when a request names none.
- `--web-port <port>` serves the web interface on another port of the loopback
  address than 8080, from 1024 to 65535. Without it, a host that has a
  controller keeps its port. See [When a port is
  taken](#when-a-port-is-taken).
- `--web-listen http://<ip>:<port>` adds a plain-HTTP or HTTPS web listener on
  an address of this host (`https://<ip>:<port>` for HTTPS). Repeat it for
  more than one address. See [Open the web UI on a public
  address](#open-the-web-ui-on-a-public-address).
- `--token-file <token-file>` reads the enrollment token or bootstrap bundle of
  an agent from a file. See the section on adding a host.

`--agent-listen`, `--agent-advertise`, `--web-port` and `--web-listen` are for
the controller role only, and `--token-file` is for the agent role only.
`install.sh` refuses a command line that mixes them.

## Install a release candidate

`releases/latest` points only at stable releases. To install a release
candidate or a beta, take `install.sh` from that release's tag. The questions
offer the newest pre-release. Without them, name the version:

```sh
curl -fsSL https://github.com/Darkraise/darkpanel/releases/download/v1.0.0-rc.12/install.sh -o install.sh
sudo sh install.sh
curl -fsSL https://github.com/Darkraise/darkpanel/releases/download/v1.0.0-rc.12/install.sh | sudo sh -s -- --role controller --version 1.0.0-rc.12 --agent-advertise <address agents reach>:7443
```

Hosts start on the `stable` update channel. Set a host's channel to `beta` on
its Overview tab for it to take the next release candidate automatically.
[Versioning and compatibility](../versioning.md) explains the channels.

## What the installer does

`install.sh` does these steps in order, and stops at the first one that fails:

1. It downloads the release and the signature files for `checksums.txt`.
2. It verifies a minisign signature of `checksums.txt` with OpenSSL against the
   release keys embedded in `install.sh`. The signature must name exactly the
   version being installed.
3. It checks the tarball against the SHA-256 in `checksums.txt`.
4. For the controller role it checks with the new binary that the controller can
   listen on its addresses. When another program holds one, it stops here and
   has changed nothing.
5. It installs the binary under `/usr/local/lib/darkpanel/` and points
   `/usr/local/bin/darkpanel` at it.
6. It runs `darkpanel system install` for the role.

`darkpanel system install` creates the `darkpanel` user, the data and key
directories and the systemd units. For the controller role it then starts
`darkpanel-controller.service`, enrolls the host's own agent and starts
`darkpanel-agent.service`. The controller runs as `darkpanel` and the agent
runs as root. When the controller does not come up, the command ends with the
last lines of its log. You can run `install.sh` or `sudo darkpanel system
install` again at any time: it finishes or repairs an install. Repeat
`--agent-listen`, `--agent-advertise` and `--web-listen` when you do, because a
rerun without them removes them. The port of `--web-port` stays.

On Debian 12 systemd logs `Unknown key 'RestartMode' in section [Service],
ignoring` for both units, and on Ubuntu 22.04 `Unknown key name 'RestartMode' in
section 'Service', ignoring`. It is harmless: the key keeps a restart from
counting as a failure on systemd 254 and later, and older versions do that
without it.

The installed host looks like this:

- The controller keeps its database under `/var/lib/darkpanel/controller/` and
  the agent keeps its database under `/var/lib/darkpanel/agent/`.
- The role keys and the agent's credentials are under `/etc/darkpanel/`.
- The agent listener is always bound on `127.0.0.1:7443` and on port 7443 of
  each Tailscale address of the host. Each `--agent-listen` adds one address.
  The options are written to
  `/etc/systemd/system/darkpanel-controller.service.d/10-agent.conf`.
- The web interface is served over HTTP on `127.0.0.1:8080` and `[::1]:8080`,
  or the port of `--web-port`, and over HTTPS on port 8443 of each Tailscale
  address.

## When a port is taken

The installer stops before it changes anything when another program holds an
address that the controller needs, and names the address and the program:

```text
darkpanel: install: nothing was changed, because the controller could not listen here:
    127.0.0.1:8080 is in use by docker-proxy (process 812): choose another port for the web UI with --web-port 8081
```

Run the same command again with that option. Without options, `install.sh` asks
for the port itself and offers the next free one:

```sh
sudo sh install.sh --role controller --web-port 8081 --agent-advertise <address agents reach>:7443
```

The `darkpanel` CLI on the controller's host finds the port by itself. Later runs
of the installer and updates keep it, and `--web-port 8080` goes back.

Port 7443, and on a host with Tailscale port 8443 of its Tailscale address,
cannot be changed: stop the other program, or move it to another port.

To only check a host, run `sudo darkpanel system install --role controller
--check` with the options you want to use. It changes nothing.

A version whose `darkpanel system install --help` does not list `--web-port`
still starts on your port after a rollback, but `install.sh` refuses to install
such a version on this host. After such a rollback, do not run that version's
`darkpanel system install`: it goes back to port 8080 and forgets yours. To
repair the install, run a newer `install.sh` with `--web-port <port>`.

## Check install.sh before you run it

`install.sh` is listed in the release's signed `checksums.txt`, like the
tarballs. To check it before you run it as root, verify the signature with
[minisign](https://jedisct1.github.io/minisign/), using a release public key and
its key id from `internal/update/trustedkeys/production.go` in the source, and
then the checksum:

```sh
base=https://github.com/Darkraise/darkpanel/releases/latest/download
curl -fsSLO "$base/checksums.txt"
curl -fsSLO "$base/checksums.txt.<key id>.minisig"
minisign -V -P <public key> -m checksums.txt -x checksums.txt.<key id>.minisig
sha256sum --check --ignore-missing checksums.txt
```

The trusted comment that minisign prints names the version and the channel.
Check that they are the release you meant to install: an older release's
`checksums.txt` is signed too, and it verifies together with that release's
older `install.sh`.

The release workflow also attests every file, so
`gh attestation verify install.sh --repo darkraise/darkpanel` is a second check.

## Add a host

Create the host on the Hosts page of the web interface with "Add host", or with
the CLI:

```sh
darkpanel host create --name <name>
```

The answer shows an enrollment token once. The token lasts one hour and works
once. On the new host, download `install.sh` as above and run:

```sh
sudo sh install.sh --role agent
```

`install.sh` asks for the token on the terminal without showing it. To give it
the token from a file instead, write the token to a file that root owns with
mode 0600, and pass its path:

```sh
sudo sh install.sh --role agent --token-file <token-file>
```

The agent connects out to the controller and opens no listening port.

To have a host join your tailnet before it enrolls, create it with
`darkpanel host create --name <name> --tailnet-join --tags <tag>`. The answer
is a bootstrap bundle in place of a plain token, and `--token-file` accepts a
bundle as well. The module pages for `tailnet` and `tailscale` explain the
tailnet side.

If a host is revoked, or its credentials are lost, enroll it again:

1. Run `darkpanel host revoke` for a host that is still enrolled. This closes
   its session and refuses its certificate.
2. Run `darkpanel host token` to issue the revoked host a new token.
3. On the host, run `sudo darkpanel agent enroll`. It reads the token from
   `--token-file`, from a hidden prompt on the terminal, or from standard
   input. A running agent uses the new credentials from its next connection
   attempt and needs no restart.

If saved agent credentials already exist on a host, `install.sh --role agent`
installs without asking for a token. Rerun it with `--token-file` when the
credentials were revoked.

## Reach the web interface

The loopback listener is only reachable from the controller's host. From
another machine, forward the port over SSH and open `http://127.0.0.1:8080` in
your browser. If you installed with `--web-port`, use that port in place of each
8080:

```sh
ssh -L 8080:127.0.0.1:8080 <host>
```

On a host with Tailscale, the HTTPS listener on port 8443 of its Tailscale
address presents a certificate from the controller's own web root. To trust it,
print the web root and its SHA-256 fingerprint on the controller's host:

```sh
sudo darkpanel controller web-ca
```

Import the PEM block into your browser's or your system's trusted roots. To
make the CLI verify the HTTPS listener against it, put the fingerprint in
`~/.config/darkpanel/cli.json`, which must have mode 0600:

```json
{"url": "https://100.64.0.1:8443", "caFingerprint": "<fingerprint>"}
```

To replace these web listeners, add `--listen` to the `darkpanel serve` command
of `darkpanel-controller.service` in a systemd drop-in. You can repeat it, and
each value is `loopback`, `tailscale`, `https://<ip>:<port>` or
`http://<ip>:<port>`. While such a drop-in is there, the options of
`system install` have no effect. The installer says so, and names the listeners
that the drop-in gives. It cannot read ones that come from a variable, such as
`--listen ${WEB}`: it then says that they are unknown and checks only port 7443,
and the `darkpanel` CLI on that host needs `DARKPANEL_URL`. For another loopback
port you need no drop-in: remove it and use `--web-port`.

## When an address or port is missing

A listener whose address or port is not free, such as an address that comes
late at boot or that DHCP changed, does not stop the controller. The other
listeners, monitors and alerts run, the missing listener is tried again every 10
seconds, and the footer and the log name it until it works. This holds for the
web listeners and for the ones agents connect to. When the address changed for
good, run `sudo darkpanel system install` again with the new `--agent-listen`,
`--agent-advertise` or `--web-listen`; an agent on another host that was
enrolled at the old address needs the new one too.

A service that fails five times within a minute for another reason is started
again after a minute, then after longer pauses of at most eight minutes. To end
that, stop it with `sudo systemctl disable --now darkpanel-controller.service`,
or `darkpanel-agent.service`. An installation made before this version gets this
with the next `sudo darkpanel system install`; an update alone does not change
the units. Until then start such a service yourself with
`sudo systemctl start`.

## Open the web UI on a public address

The installer's wizard asks whether to open the web UI on this server's address,
over plain HTTP, by default on the same port as on loopback or the next one that
is free on that address. Plain HTTP is not encrypted: passwords, session
cookies, enrollment tokens, bootstrap bundles, API tokens and tailnet auth keys
cross the network in cleartext. Sign in and create those secrets over Tailscale
or an SSH tunnel instead whenever you can.

Open the port in the host's firewall and in any cloud security group in front
of it. The address must be one of this host's own addresses: behind NAT, give
the server's private address and forward the port. The port must be 1024 or
higher: the controller runs as the `darkpanel` user, which cannot bind a lower
port, so `system install` refuses one. The `darkpanel` CLI refuses to send a
token over plain HTTP to a host other than loopback.

To add the listener to an existing controller, read its current flags first:

```sh
systemctl cat darkpanel-controller
```

Then rerun `system install`, repeating its `--agent-listen` and
`--agent-advertise` flags:

```sh
sudo darkpanel system install --role controller --web-listen http://<ip>:8080
```

Before you roll back to, or install, a version whose
`darkpanel system install --help` does not list `--web-listen`, rerun
`sudo darkpanel system install --role controller` without `--web-listen`:
those versions refuse a plain-HTTP listener on an address other than loopback
and the controller would not start.

## Next step

You cannot sign in yet, because a new install has no account. Continue with
[Create the first admin](first-admin.md).
