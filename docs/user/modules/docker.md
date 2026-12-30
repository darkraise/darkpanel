# Docker

The `docker` module lists and controls the Docker Engine on a host: its
containers, images, networks and volumes, and the Compose projects that run
on it. It talks to the Engine through its socket and never runs the `docker`
program, except to read and run a Compose project. It runs in the agent on each
host. Its page in the web interface is `/hosts/<id>/docker`, with tabs for
containers, images, networks, volumes and projects, one for admins with the
host's [registry sign-ins](#registry-sign-ins), and a page for each
container with its logs, statistics, details and firewall exposure. A list that
cannot be read says why and has **Retry**; what it showed before stays below.
The lists are read again when a change on the host ends, and every 30 seconds
while you look at them.
While a host has no container or project, an admin finds a link to its
**Stacks** tab in their place, if its [stacks](stacks.md) module is on.

## Requirements

The host needs Docker Engine 25 or later: the socket `/var/run/docker.sock`
must exist, and the Engine API it reports must be `1.44` or later. Without
that, the module reports itself unavailable, and its actions fail with
`docker.engine_unavailable` and the reason, for example that the socket is
missing, that the daemon does not answer, or that the API is older than `1.44`.

A Docker that you have stopped stays stopped, although systemd waits at its
socket and would start it at the first question: what Darkpanel looks at by
itself leaves it alone. Opening the host's Docker page or its databases, or a
change that needs Docker, starts it again. So does opening the host's overview
where the module System is off or Docker is not the package `docker-ce`; elsewhere
its Docker tile says "Not running".

Compose actions also need the Docker Compose plugin, as do
[databases](databases.md) and [stacks](stacks.md); see "The Compose plugin"
below. "Compose" further down lists everything else they check.

Commands for a host take `--host <host>`; you can leave it out when you have
one host. The agent-side commands also take `--local`, which sends them to the
agent's socket on the host you are on, as root. `docker.container.reveal-env`
is the exception: it runs only through the controller.

### The Compose plugin

Docker's package `docker-compose-plugin` puts the plugin in
`/usr/libexec/docker/cli-plugins/docker-compose`. The Docker CLI looks for one
in these directories first, in this order, and runs the first it finds:

1. `/usr/local/lib/docker/cli-plugins`, where many guides put a copy by hand
2. `/usr/local/libexec/docker/cli-plugins`
3. `/usr/lib/docker/cli-plugins`

Darkpanel runs the same copy as `sudo docker compose` does, with the package
installed or without it. A copy put there by hand gets no updates with the
host's packages; `sudo docker compose version` shows which version runs.

Compose runs as root, so Darkpanel refuses a copy that somebody other than root
can change. The file that the CLI runs must be a regular, executable file, and
neither it nor a directory on its path may be a symlink, belong to anyone but
root, or be writable by its group or others. The same holds for the
directories of the list that are searched before it and hold no copy, and for
the directories above them. Only the group `staff` may write in `/usr/local` and
`/usr/local/lib`, as on hosts upgraded from Debian 11 or earlier. When a
file stands in its place, as after a `cp` to a directory that did not exist yet,
the Docker CLI finds no plugin at all, not even the package's.

When Compose cannot run, the host's overview says so on its Docker tile. The
**Projects** tab of the Docker page and the **Databases** and **Stacks** tabs
show the file or directory, what is wrong with it and the command that puts it
right, and the buttons that need Compose are disabled. `darkpanel docker engine
get` gives the same under `composeIssue`.

On a host without any plugin, the Databases and Stacks tabs show "Install the
Docker Compose plugin to use databases", or "to use stacks", with the command,
and nothing else. The commands are:

| What is wrong | Command |
|---|---|
| There is no plugin | `sudo apt-get install --reinstall docker-compose-plugin`. It also puts back a file that was deleted while the package stayed installed. An open page of the host notices the plugin within some seconds |
| A copy put there by hand is a symlink, belongs to somebody else or can be changed by others | `sudo rm <file>`; the package's copy is then used. Without the package's copy, also `sudo apt-get install --reinstall docker-compose-plugin` |
| The package's copy is | `sudo apt-get install --reinstall docker-compose-plugin` |
| A directory stands where the file belongs | `sudo rm -r <directory>` |
| A file stands where a directory belongs | `sudo rm <file>` |
| A directory belongs to somebody else, or can be changed by others | `sudo chown root <directory>`, or `sudo chmod go-w <directory>` |
| The file is not executable | `sudo chmod 755 <file>` |

To keep a copy of your own instead, install it again as root, with
`sudo install -m 755 <downloaded file> <file>`. Reload the page afterwards.

## Install, update and uninstall Docker Engine

The [system](system.md) module installs, updates and uninstalls Docker Engine
from Docker's own repository. When Docker is not installed, the Docker page
shows "Docker is not installed" with an Install button, and the System page's
Docker Engine tile offers the same.

### Install

Install runs `system.docker.install`, which needs the `admin` scope; everybody
else reads that an admin can install Docker there. It writes
Docker's repository files, `/usr/share/keyrings/docker-archive-keyring.gpg`
(holding Docker's signing key, fingerprint
`9DC8 5822 9FC7 DD38 854A E2D8 8D81 803C 0EBF CD88`) and
`/etc/apt/sources.list.d/docker.list`, then installs `docker-ce`,
`docker-ce-cli`, `containerd.io`, `docker-buildx-plugin` and
`docker-compose-plugin`. The Docker module becomes available without an agent
restart.

When the firewall module is enabled and UFW is active, the install also turns
on the firewall's Docker integration, so a port a container publishes stays
closed until a firewall rule opens it. That change has a 15-minute
confirmation window: choose Keep to keep the install, or Revert to undo it. If
you do neither, the whole install is undone, packages and repository files
included; the packages' configuration files stay. Undoing the install also
removes the host's sign-ins to container registries, passwords included.
Without the integration the install completes at once, and Uninstall removes
Docker again.

When the install turns the integration on, its dialog also has the box **Keep
Docker on iptables**, checked at first. It writes one line into
`/etc/docker/daemon.json`, so that no later update of Docker moves the host to
[Docker's other firewall backend](firewall.md#dockers-firewall-backend). On the
command line that is `pinBackend`, which needs `firewallIntegration`:

```sh
darkpanel system docker install --host-id <host-id> --firewall-integration --pin-backend
```

On a host with an `/etc/docker/daemon.json` from before that names nftables, the
integration can stop other traffic that the host forwards. The install is then
undone, and its message names that traffic. **Retry** has the box **Let other
forwarded traffic stop** for it, and the command line `--manual`. To keep the
traffic, add the rules that the message names first.

The install is refused with:

- `system.docker_present` when Docker Engine or the distribution's Docker
  packages are installed; see "Replace distro Docker" below;
- `system.docker_repo_conflict` when one of the two repository files exists
  with other content, or another source already offers Docker's packages;
- `system.docker_keyring` when the keyring Darkpanel carries does not hold
  Docker's key;
- `system.firewall_flag_mismatch` when the firewall changed between the plan
  and the apply; reload the page and install again.

### Update

When Docker's repository offers newer packages, the Docker Engine tile shows
Update available. Update runs `system.docker.engine-update`, which upgrades
the installed Docker packages and asks you to type the host's name.

A new version can bring another default for Docker's firewall backend. While the
firewall's Docker integration is on and nothing names a backend, the plan has
this line, which [Keep Docker on iptables](firewall.md#keep-docker-on-iptables)
explains:

```text
Docker may change its firewall backend with this update. To stay on iptables, choose "Keep iptables" on the Firewall page first
```

Where something is in the way of that button, the line gives the reason instead.

### Uninstall

Uninstall runs `system.docker.uninstall` and asks you to type the host's
name. It removes the Docker packages, keeping their configuration in
`/etc/docker`, and the repository files Darkpanel wrote. The host's sign-ins to
container registries go with them, passwords included; the plan names the
registries. The copies that the agent keeps of its database from before its
last updates may still hold the passwords, sealed: to end the use of one,
revoke it at its registry. Containers, images and volumes stay in
`/var/lib/docker` and `/var/lib/containerd`, unless you choose to delete the
data: then you type `purge docker on <host>`, and both directories are
deleted. A `data-root` set in `/etc/docker/daemon.json` is left alone.

The uninstall is refused with:

- `system.firewall_integration_on` while the firewall's Docker integration is
  on: turn it off first with `firewall.docker.disable`;
- `system.firewall_pending` while a firewall change awaits its confirmation or
  needs a repair: keep, revert or repair it first;
- `system.change_pending` while any other change on the host has not ended, such
  as the deploy of a stack, or a backup run has containers stopped or dumps a
  database: wait for it, and settle a change that waits for you;
- `system.docker_labelled` while a container belongs to another Darkpanel
  module, such as Nginx Proxy Manager, a Git stack or a database instance:
  remove it on that module's page first. The message names a container's stack;
- `system.purge_refused` for a purge when the Docker daemon does not answer,
  so nothing can be counted, or when a data directory is a symbolic link or a
  mount point.

The undo of an installation removes Docker too, so all of these but the last
refuse it as well, and the installation stays as it is.

Turning the integration off has its effect at once. Published ports are open to
everyone until Docker is removed, or, where Docker keeps its firewall rules in
nftables, usually close, and containers lose their connections.

### Replace distro Docker

Darkpanel installs only Docker's own packages. When the distribution's Docker
packages are installed (`docker.io`, `docker-doc`, `docker-compose`,
`docker-compose-v2`, `podman-docker`, `containerd` or `runc`), the Docker page
names them and links to this section, and the install is refused while they
are installed. Debian 12's `docker.io` 20.10 is also older
than the Engine 25 the Docker module needs. Replace them by hand:

1. Note the containers you run and how you start them, for example their
   Compose files, and back up the volumes you need. Removing the
   distribution's packages keeps `/var/lib/docker`, but Docker Engine may not
   read data an old version wrote.
2. Stop and remove the containers.
3. Remove the distribution's packages. Name only the ones the Docker page
   lists:

   ```sh
   sudo apt-get remove docker.io docker-compose containerd runc
   ```

4. Install Docker from the Docker page, then start your containers again.

## Actions and resources

Changing actions are of two kinds. A compensable action can be undone with
`darkpanel change undo <id>`, and the table says what the undo does. An
irreversible action cannot be undone, and its plan asks you to type a
confirmation phrase, which the table names; `--confirmation <phrase>` gives it
on the command line. For both, `--yes` skips the `Apply? [y/N]` question. None
of the Docker actions has a revert timer.

| Name | Command | Kind | Minimum scope | What it does |
|---|---|---|---|---|
| `docker.engine` | `darkpanel docker engine get` | Read | `read` | Shows whether the Engine answers, its version and API version, the counts of containers and images, and what keeps Compose from running. |
| `docker.containers` | `darkpanel docker containers get` | Read | `read` | Lists containers with their state, published ports and usage. |
| `docker.images` | `darkpanel docker images get` | Read | `read` | Lists images with their tags, size and the containers that use them. |
| `docker.networks` | `darkpanel docker networks get` | Read | `read` | Lists networks with their subnets and containers. |
| `docker.volumes` | `darkpanel docker volumes get` | Read | `read` | Lists volumes with the containers that use them. |
| `docker.projects` | `darkpanel docker projects get` | Read | `read` | Lists the Compose projects Darkpanel has seen. |
| `docker.images.check` | `darkpanel docker images check` | Read | `operate` | Checks each image the host's containers and Compose projects use against its registry and keeps the answers. With `--force` (Check now) it asks the registry for every image; otherwise at most once a day per image, again when the sign-in to its registry changed, and 6 hours after a registry's rate limit. Creates no change. |
| `docker.images.updates` | `darkpanel docker images updates` | Read | `read` | Shows the last image check held against the images the containers run now: the status of each image, container and project (current, update available, pinned, local or unknown with its reason), and each project's automatic update window and last automatic attempt. |
| `docker.project.autoupdate` | `darkpanel docker project autoupdate` | Undone by an inverse | `admin` | Sets or turns off a Compose project's daily window for automatic image updates, at least 1 hour, on the host's clock. Undo restores the previous window. |
| `docker.registry.login` | `darkpanel docker registry login` | Undone by an inverse | `admin`, with a step-up | Signs the host in to a container registry with a user and a password or token, once the registry took them. Every image pull and update check on the host then uses the sign-in. An API token cannot give the step-up, so the action runs from the web UI, or as root on the host with `--local`. Undo puts back the sign-in the host had before, or removes the new one. It needs the step-up too, runs from the web UI, and works also while the Docker module is off. |
| `docker.registry.logout` | `darkpanel docker registry logout` | Irreversible | `admin` | Deletes the host's sign-in to a registry. You type the registry's name. |
| `docker.registry.list` | `darkpanel docker registry list` | Read | `admin` | Lists the host's sign-ins, without their passwords, and what each registry last answered. |
| `docker.container.inspect` | `darkpanel docker container inspect` | Read | `read` | Shows a container's configuration and state, with environment values hidden. |
| `docker.container.logs` | `darkpanel docker container logs` | Read | `read` | Reads the last lines of a container's logs. |
| `docker.container.reveal-env` | `darkpanel docker container reveal-env` | Read | `admin` | Returns a container's environment values once. |
| `docker.container.start` | `darkpanel docker container start` | Undone by an inverse | `operate` | Starts a container, and restarts the running ones that use its network. Undo stops it, only if it was stopped before. |
| `docker.container.stop` | `darkpanel docker container stop` | Undone by an inverse | `operate` | Stops a container. Undo starts it, only if it was running before. |
| `docker.container.restart` | `darkpanel docker container restart` | Undone by an inverse | `operate` | Restarts a container, and after it the running ones that use its network. Undo starts it if the restart left it stopped; the restart itself is not reversed. |
| `docker.container.remove` | `darkpanel docker container remove` | Irreversible | `operate` | Removes a container. You type its name. |
| `docker.image.pull` | `darkpanel docker image pull` | Undone by an inverse | `operate` | Pulls an image from its registry. It ends when the registry does not answer for a minute, or when nothing arrives for two. Undo does nothing: a pulled or re-pointed tag stays. |
| `docker.image.remove` | `darkpanel docker image remove` | Irreversible | `operate` | Removes an image or one of its tags. You type the image reference. |
| `docker.image.prune` | `darkpanel docker image prune` | Irreversible | `operate` | Removes the dangling images no container uses. You type `prune`. |
| `docker.network.create` | `darkpanel docker network create` | Undone by an inverse | `operate` | Creates a network. A `bridge` takes no subnet in which the host has an address, a route or a gateway: the host would lose that network. Undo removes it, if no container uses it. |
| `docker.network.connect` | `darkpanel docker network connect` | Undone by an inverse | `operate` | Connects a container to a network. Undo disconnects it, only if this change connected it. |
| `docker.network.disconnect` | `darkpanel docker network disconnect` | Undone by an inverse | `operate` | Disconnects a container from a network. Undo reconnects it with its old endpoint settings, only if this change disconnected it. |
| `docker.network.remove` | `darkpanel docker network remove` | Irreversible | `operate` | Removes a network. You type its name. |
| `docker.volume.create` | `darkpanel docker volume create` | Undone by an inverse | `operate` | Creates a volume. Undo removes it, if no container uses it and it is empty; remove one with data in it with `docker.volume.remove`. |
| `docker.volume.remove` | `darkpanel docker volume remove` | Irreversible | `operate` | Removes a volume and the data in it. You type its name. |
| `docker.compose.up` | `darkpanel docker compose up` | Irreversible | `admin` | Creates or recreates the containers of a project. The plan names each service that it changes, starts, or gives another number of containers. You type the project name. |
| `docker.compose.down` | `darkpanel docker compose down` | Irreversible | `admin` | Stops and removes the containers of a project. You type the project name. |
| `docker.compose.pull` | `darkpanel docker compose pull` | Undone by an inverse | `admin` | Pulls the images of a project. Undo does nothing. |
| `docker.compose.restart` | `darkpanel docker compose restart` | Undone by an inverse | `admin` | Restarts the containers of a project. Undo starts the ones that were running before and that the restart left stopped. |
| `docker.compose.update` | `darkpanel docker compose update` | Undone by an inverse | `operate` | Pulls the images of the services of a project that run and recreates the containers whose image changed; when they do not run healthy, puts the images back. Undo tags the images the services ran again and recreates the containers from them. |

On the command line the lists of containers, images, networks, volumes and
projects are tables with the columns that tell most, and with IDs cut to the 12
digits that every action takes. `--json` prints everything.

An undo is refused with `core.undo_conflict` once a later change of Docker on the
host was made, whatever that one was about: the message names it, and the page
links to it, as it does when a change is refused since another one runs. Undo that one
first, or make the change you need instead, such as removing the network.

An undo reads the record of what the change did and acts only on effects that
happened. If someone changed the object since, for example by starting a
container you stopped, the undo does not reverse that later change. Nor does it remove
a network or volume that you created and that a container uses by now. It is refused
with `core.undo_conflict`, names the object, and changes and holds nothing. The undo
of a stop is refused the same way with `docker.not_possible` when the container can
never start again.

When Docker refuses a change, for example because another program has the port
that a container publishes, the change fails and holds nothing back. A common
reason comes in Darkpanel's words with the code `docker.not_possible`. Any other
has the code `docker.failed` and Docker's own words, which only admins of the
host see, because they can quote a command line or a file. A restart stops the container first, so one
that cannot start again is stopped afterwards, and the message says so. With the
code `docker.failed` only admins read that; everybody sees the container's state on
its page. Only
when Docker's answer is lost, as when its service stops in between, does the
change end in `needs_repair` and hold Docker's other changes on the host. Two
minutes later, run `darkpanel change resolve <id> reconcile --effect 1`, which
compares the object with what the change did, and then undo the change.

An undo that Docker refuses ends in `needs_repair` too, and holds the other
changes as well: the undo of a restart, for example, starts the container, which
fails while its port is taken. Remove the reason and undo the change again, or
give it up with `darkpanel change release <id> --reason <why>`, which leaves everything
as it is.

## Containers, images, networks and volumes

The tabs of the web page show the resources. The containers tab starts, stops,
restarts and removes a container. An **Update available** there leads to the
container's project in **Projects**, which has the **Update** button. One that runs and fails its health check is
marked `unhealthy`, and its project counts it. One that Docker starts again and
again is shown as `restarting`: **Stop** ends the loop. The container's name opens
its page, which has **Restart** and **Stop**, or **Start**, for a container that no
other module owns, and shows:

- why its health check fails: how often in a row, the exit code of the last check
  and what it printed, with the values of its environment of eight characters or
  more masked;
- the ports it is set up to publish and that Docker does not publish. Such a container
  that shows no network has lost its own, which a restart does not bring back:
  connect it to the network again, or run `up` on its project. Otherwise another
  program may have had one of the ports as the container started: free the port,
  then stop and start the container. Nothing is said of a container without a
  network of its own, or on networks where Docker publishes nothing, such as an
  internal one;
- its details, from `docker.container.inspect`: state, image, command, working
  directory, user, restart policy, environment names, labels, published ports,
  mounts and networks, or the container whose network it uses, and whether it
  has lost that one or that one is gone. One that runs with the restart policy
  `no`, as `docker run` sets without `--restart`, stays down after a restart of
  the host. The page says so; `docker update --restart unless-stopped <name>` on
  the host changes it. Docker refuses this for a container made with `--rm`:
  start it anew without that option. For a service of a Compose project, set
  `restart: unless-stopped` in the Compose file and run `up`; for a
  [stack](stacks.md), commit that to its repository and deploy it;
- its logs, with a follow option. The page keeps the last 1000 lines and says so
  when there were more. `docker.container.logs` reads the last
  lines: `tail` from 1 to 5000, 200 by default, `since` as an RFC 3339 time, and
  `timestamps`. Following uses the stream command
  `darkpanel docker logs --container <name> --follow`, with the same `since` and
  `tail`;
- its statistics, CPU and memory, from the stream
  `darkpanel docker stats --container <name> --follow`;
- its firewall exposure, which "Exposure in container views" describes.

A container can use the network of another one: `network_mode: service:vpn` in a
Compose file, or `docker run --network container:vpn`. When that one stops, both
have no network, and the one that uses it gets the new network only when it starts
again itself, although Docker shows it as running all the time. So:

- a start or restart of a container restarts the running ones that use its network
  after it, and then those that use the network of one of these, each with 10 seconds
  to stop, also one that was made with more. `docker.compose.restart` does so for
  those that Compose leaves without a network, also outside the project, with the
  time that each was made with. An up does so when it starts a stopped container
  again. The plan names each. When one does not start again, the change fails and
  names it and those that run without a network now. A start or restart of a
  container has 45 seconds in all. When a long chain of containers that are slow to
  stop needs more, it fails and names the container that you restart then;
- Compose does not know which of two services comes first when one names the
  other's container, as `network_mode: container:vpn` does, and its restart can
  leave that one stopped. `docker.compose.restart` then restarts what Compose left,
  the container that gives the network first, and one that a `depends_on` with
  `restart: true` names before the one that depends on it. It does not wait until
  that one is healthy. When one does not start again, those that wait for it are
  left as they are, and the change fails and names each container that is stopped
  now;
- a stop names them. They have no network until both have started again, as a
  start of the stopped container in Darkpanel or the undo of the stop does. It also
  names one that a backup keeps stopped, which cannot start again meanwhile;
- a container cannot start while the one whose network it uses is stopped. Its start
  and restart are refused, and so is an undo that would start it: start the other one
  first. The plan of an up or a restart of its project warns of it;
- Docker knows the other container by its ID, or by its name when that one did not
  exist yet as the container was made, as when Compose makes both and no `depends_on`
  says which comes first. By the name, it finds the new one once the other is
  recreated: an up or an update makes those of the project anew and restarts those
  outside. By the ID, a container that uses its network does not start again until it
  is made anew once the other is recreated or removed.
  An up or an update does that for the services it acts on, also for one whose
  file names the container and not the service, and when the other container was
  recreated outside Darkpanel before. The plans of an up, a down, an update and a
  removal name the others, which you make anew yourself. The page of a container
  that lost its network so says it, its start and restart are refused, and the plan
  of its stop or of a restart of its project warns of it.

A paused container is not restarted, and its line in the plan says so.

`docker.container.remove` takes `force` to remove a running container and
`volumes` to remove its anonymous volumes. The pull of an image can take long, and
until it has ended other Docker changes on the host are refused with
`lock.held`. Its progress is the stream `darkpanel docker pull --change-id <id> --follow`.

`docker.image.prune` lists in its plan exactly the images it will remove and
the bytes it will reclaim, and the apply removes exactly that list. Only
dangling images are removed.

## Secrets

`docker.container.inspect` shows each environment variable's name and replaces
its value with `[redacted]`, for every container. It also replaces every
element of the command and every argument of the entrypoint after its first
element, and the value of every label other than the ones Compose and
Darkpanel set, with `[redacted]`.

`docker.container.reveal-env` returns the values. It needs the `admin` scope,
delivers them once, as secrets are delivered, and records who asked in the
audit log. It refuses with `docker.owned` the containers that belong to a
Darkpanel module, those of a Git stack or a database instance included, because
they hold credentials the module manages. It runs only through the controller,
so `--local` does not work with it.

The logs of Nginx Proxy Manager and of the Cloudflare connector are filtered:
the secrets Darkpanel manages for them are removed from the lines. Any other
log, that of a Git stack or a database instance included, is shown as the
program wrote it.

## Guards

Three refusals protect objects from a careless change:

- `docker.in_use`: removing a network or a volume that a container uses fails
  at the plan and names the containers.
- `backups.busy`: a container that a backup run or a restore in place keeps
  stopped cannot be started, stopped, restarted or removed until the run or the
  restore has ended, nor can any other container of the volume it works on, and
  that volume cannot be removed. The message names the backup plan or the
  restore. The undo of such a change is refused the same way and can be tried
  again later. So is a change that restarts such a container because it uses the
  network of another one.
- `docker.owned`: a change to an object that carries the label
  `darkpanel.module` is refused. Another Darkpanel module, such as the
  firewall, the reverse proxy or the tunnel connector, created it and manages
  it. Use that module's pages to change it. The firewall never touches such
  objects either.

## Compose

A Compose project is a directory with Compose files that run several
containers together. The module runs four Compose commands on a project:

- `docker.compose.up` creates or recreates the containers.
- `docker.compose.down` stops and removes them. Volumes stay. Where a container
  keeps files in a volume without a name, which Docker makes for a path that the
  image declares and the project's files do not mount, the next `up` starts with
  a new one, without these files. The plan names each such volume with its container and path: give
  it a name in the project's files and copy its files over.
- `docker.compose.pull` pulls the images.
- `docker.compose.restart` restarts the containers.

All four need the `admin` scope and are long-running: the change is accepted at
once and you follow it as it progresses. Compose files are your own, and
Darkpanel never writes them. Running one runs it as root, and the plan says so:
"runs the project's Compose file as root". `up` and `down` ask you to type the
project name.

The plan of `up` names each service without a container, and each whose
configuration changed since its container was made, be it in the Compose files,
in an `env_file` or in the project's `.env`. It also names each service whose
`pull_policy` lets Compose pull an image that the host has, such as `always` or
`daily`: its containers are recreated when the registry has another one. When
only stopped containers start again, such as a job that has ended, or nothing
changes, it says that no container is recreated. It names no value, and says
"perhaps" when Compose does not answer in time. Containers that use the network,
processes, IPC or volumes of a service it names are recreated too, also when they
name its container. Make such a container outside the project anew yourself, unless
the plan says that it is restarted.

A new container has what the project's files declare and nothing else. So for each
service whose containers are recreated, the plan names what they have now and the
files do not give them: published ports, mounts, networks, and limits of memory, CPU
and processes. Read these lines before you type the name: a directory that is no
longer mounted leaves the application without its data, although the data stays on the
host. A network that somebody connected a container to by hand, also with
`docker.network.connect`, is among them; add it to the Compose file as an external
network to keep it. A container that no service of the files is for stays as it is.

The plan of `down` names the containers it removes and those that stay. Compose
leaves a container of a service that has a profile, unless you give that profile, and
one of a service that the files no longer declare, and one that `docker compose run` made,
together with the networks they use. The change completes all the same. Run `down`
again with the profile, or remove the container by itself. A `restart` leaves the same
containers as they are, and its plan names them.

Compose itself never notices when the value of a config or secret changes that the
files give with `content` or `environment`: a container keeps the one it was made
with. So once one of the project's files changed since the last `up` that
Darkpanel ran, or when it ran none yet, `up` makes the running containers of each
service with such a value anew, and the plan names them. One that does not run, such
as a job that has ended, gets the value when `up` starts it. The rest of the
project comes up first, so an `up` that fails before that leaves these containers as
they were, unless it waited for one of them or for one that depends on them, and the
next one makes them anew. When the project's files
`include` others, which Darkpanel does not compare, a change of those alone does
not reach such a container. The plan then names each service that is given a
config or secret by its value: a container that is made anew gets the value those
files have then.

Every Compose action takes `project`, the project's name, and an optional list
of Compose profiles, `profiles`. When you give the list, it replaces the
project's stored one.

### Projects

Darkpanel finds projects from the labels Compose puts on containers, such as
`com.docker.compose.project`, and from the directory, files and environment
files those labels name. When you start a project without `--env-file`, Compose
reads the file `.env` in the project's directory and no label says so. Darkpanel
counts that file as one of the project's files too.

The directory and files are those of the container that Compose made last, so
Darkpanel follows you: start the project on the host in another directory, with an
override file, or with more or fewer `-f`, and the next plan uses what you used. When
Darkpanel's own last `up` had others, the plan says which. It also names each
container that was made with other files than the plan uses, such as one that no
override changed, and an override file that lies beside the Compose file and that the
plan does not use. Compose writes the directory and files on a container only when
it makes one. So after you moved a project, or took one of its files away, run
`docker compose -p <name> up -d --force-recreate` in its directory once, with each `-f`
that you start it with. Without `-p`, Compose takes the name of the directory: in a
renamed one it starts a second project, whose volumes are empty. A plain `up -d` leaves
a container that did not change with the old directory and files. A tool that recreates containers by
itself, such as Watchtower, gives them the labels they had, which can bring an older list
of files back. When a container was made with more files than the plan uses, the plan says
so; the same command brings them back. The labels of an image do not count, so
nobody who makes an image can lead Darkpanel to other files.

A job that you run from a second file in the project's directory, such as
`docker compose -f backup.yml up`, has the name of the project too. Give it a project
name of its own with `-p`. Without one, Darkpanel stays with the project's own files,
also when you give the job's file after them, as in `-f compose.yaml -f backup.yml`, and
when a `down` has left the job alone. The plan names the job's container and says that
it stays. Only at the first look, while the project itself has no container, Darkpanel
can take the job's file for the project's: `docker compose up -d --force-recreate` with
the project's own puts it right.

When you change to other files in the same directory altogether, Darkpanel follows once
Compose has recreated a container of a service that both have, or once each service
that both have runs from the new ones.

Darkpanel records each project, so it stays in the list after `down` has removed
its containers, with the directory and files it had last. When you moved a project
while it was down, start it once in its new directory with
`docker compose -p <name> up -d --force-recreate` yourself.

A project leaves the list once its Compose files are deleted too, and
comes back with them; a new stack can have its name then. The project of a stack
leaves the list when the stack is deleted. A project that Darkpanel has never
seen, and that has no container on the host now, cannot be run: start it once
with Compose yourself.

Compose profiles are not stored in the labels. Each project has a `profile`
list of its own that you set, empty by default. Every run passes it as
`--profile`, and the plan shows it. The projects tab has a Profiles field. The
list `projects` also shows the config hash, and whether the project's files, its
environment files included, changed since the last `up` in Darkpanel, which the plan
shows too. That stays so when you applied them on the host yourself, until the next `up`
here, whose plan then says that no service changes. The other commands do not give the containers what the files say now, so
after a `restart` or a `pull` the files stay marked as changed. A file that one
of them names in `include` is not compared. Versions up to
1.0.0-rc.5 kept no record of a `.env` that no label names, so a change of that
file alone shows only after the next run.

A project whose files Darkpanel would refuse, for the reasons below, says so on
its card, with what to do.

### What a project must satisfy

Compose runs as root and reads files that someone can edit, so the module
checks before it plans and again before it applies. It refuses with
`docker.compose_unavailable` and the reason when:

- the project's directory or any of its files, the `.env` that Compose reads
  included, is not an absolute, clean path, is missing, is not a regular file or
  directory, or has a symlink in its path;
- any component of the path is writable by its group or others, other than a
  root-owned sticky directory such as `/tmp`;
- a file or an ancestor is owned by anyone other than root and the owner of the
  project directory;
- the Docker configuration directory
  `/var/lib/darkpanel/agent/docker-config`, when it exists, is a symlink, is
  not a directory or is not owned by root; or its `config.json` sets
  `credsStore`, `credHelpers` or `cliPluginsExtraDirs`; or it holds a
  `cli-plugins` entry;
- the Compose plugin is missing or cannot run, or somebody other than root can
  change the copy that the Docker CLI runs; see [The Compose plugin](#the-compose-plugin);
- `docker compose config` fails, which includes a remote `include` or `extends`
  from Git or OCI, because Darkpanel turns both remote loaders off, and an
  `env_file` that does not exist or cannot be read. The message names that file
  and its service, unless its path in the Compose file holds a variable;
- a service has a `provider` key, which would make Compose run a program on the
  host;
- the resolved configuration has a key that Compose's documented schema does
  not list, at the top level, in a service, or in a network, volume, config
  or secret. Keys that start with `x-` are accepted. The `models` key, at
  the top level and in a service, is refused too although the schema lists
  it, because it hands work to a program on the host;
- a service has a build section and its image is not present locally. Only
  `docker.compose.up` and `docker.compose.update` refuse this, because they make
  containers and always run with `--no-build`: Compose never starts a build.

It refuses with `docker.owned` when the project is named `darkpanel` or starts
with it; when a service, network or volume in its configuration sets the
`darkpanel.module` label itself; when its configuration names a container,
network or volume that carries that label; or when one of its current
containers carries it.

Compose runs without a home directory. A path in a Compose file that starts with
`~` leads to a directory called `~` in the project's directory, and to nobody's
home: write the whole path instead. A project that was started with such a path
by hand or by Darkpanel 1.0.0-rc.5 or older has another configuration here, so
`docker.compose.update` refuses it until `docker.compose.up` has run.

Those older versions took `/var/lib/darkpanel/agent/docker-config` for the home
directory: `~/data` is `/var/lib/darkpanel/agent/docker-config/data` there, and an
uninstall deletes it. `docker.compose.up` now starts the project with an empty
directory in its place. So run `docker.compose.down` first, move the files, write
their new place into the Compose file as a whole path, and then run
`docker.compose.up`.

`docker.compose.up`, `docker.compose.pull` and `docker.compose.update` use the
host's [registry sign-ins](#registry-sign-ins). When a registry refuses an image,
the run fails with `docker.registry_refused`, and the message names the registry,
the services and what to do. A sign-in that its registry no longer takes keeps no
public image away: Darkpanel puts it aside and runs Compose once more without it.

When a run fails because a port is taken, a container that another one waits for
is not healthy, or Docker has no subnet left for a network, the message says so. When
the registry does not have an image, which a typing error in its tag can cause, the
message names the service.
For any other reason, it ends with a command that shows why. Run it on the host as root, with what stands before `docker` in it:
`HOME= DOCKER_CONFIG=/var/lib/darkpanel/agent/docker-config` gives Compose the
host's sign-ins and no home directory, as Darkpanel does. With root's own it could
fail for another reason, or not at all.

### Image updates

Once a day the controller runs `docker.images.check` on each host. When the
registry holds a newer image for a tag a container or project uses, it sends
the notification `image.update_available`, of severity `info`, once per new
digest and at most 200 a day for one host; a later check announces the rest.
A project, stack or database instance with an automatic update window
is then updated inside that window as `system:auto-update`; a failed
automatic update puts the previous images back and sends
`image.auto_update_failed`, which says why as far as the error's code tells,
whether it was put back to what was there before, and which change it was.
Projects take no window until an admin sets one.
While the docker module is off on a host, nothing there is checked and no
window is used, those of its stacks and database instances included.

In the host's **Docker** tab, **Containers** and **Projects** say when the
images were last checked and how each one stands. The filter above the list
keeps those with an update, or, as **Could not check**, those whose state is
unknown and those that the registry does not have or keeps private. **Find a
container** keeps those whose name, project or image has the text you type.

| The tab says | What it means |
|---|---|
| Current | The container runs the image the registry has for its tag. |
| Update available | The registry has another image for the tag. |
| Pinned | The image is named by its digest or ID, so there is no newer one to look for. |
| Built locally | The host built the image itself. |
| Not found, or private | The registry has no such image, as when the host built it, or gives it only to a user, and this host has no sign-in to the registry that Darkpanel can read. A registry answers both the same. |
| Unknown: registry sign-in refused | The registry no longer takes the host's sign-in, so nothing uses it. |
| Unknown: registry sign-in lacks access | The registry takes the host's sign-in, but does not give it this image. The token may lack the permission, or there is no such image. |
| Unknown: not found | The registry has no such image or tag. |
| Unknown: rate limited | The registry takes no more requests for now. The tab says when it is asked again. |
| Unknown: unreachable | The registry did not answer. |
| Unknown: Docker cannot read the image | Docker on the host fails to show the image, so no registry is asked for it. The agent's log has Docker's answer; pulling the image again can mend it. |
| Unknown: Docker cannot read the container | Docker on the host fails to show the container, so which image it was made from is not known. The agent's log has Docker's answer; making the container anew can mend it. |
| Not checked | The last check did not see the image, for example because the container is newer. |

- **Check now** needs `operate`. It asks every registry again and can take
  5 minutes. A check that is cut off or needs longer keeps the answers it has,
  but does not count as the last check. A host that was never checked says
  "Not checked yet".
- **Sign in again** and **Replace the sign-in** stand below an image that its
  registry keeps back, and **Sign in** behind the info button of one that is not
  found, or private. They are for admins and open the form of a
  [registry sign-in](#registry-sign-ins). Afterwards "Checking again" stands
  there until the registry was asked, which takes about half a minute. In
  **Projects** such a state begins with the registry's name instead of "Unknown".
- **Update** needs `operate` and is in **Projects**, on a project with an update.
  Above the plan, the dialog names each service that gets a new image. A
  container outside Compose has no **Update**: pull the image, remove the
  container and start it again with the options of your `docker run`.
- **Automatic updates** shows a project's daily window, whether it is open now,
  and how the last automatic update went, with its error code and a link to its
  change. **Change** needs `admin` and sets a window of at least one hour, or
  turns it off. A database's window is set in the **Databases** tab.
- **Last change by Darkpanel** is when an **Up**, **Down**, **Pull**, **Restart**
  or **Update** last went through, or was undone. **View change** beside it leads to
  that change, which has **Undo** when it can be undone.
- The project of a Git stack or a database names it with a link, and has none of
  **Up**, **Down**, **Pull** and **Restart**: its own tab manages it. Nor has any
  other project whose name starts with `darkpanel`, which the agent refuses.

A container is current when it runs the image the registry has for its tag,
whatever image the host's tag names. So a container that still runs an older
image shows an update available after another project's update or a
`docker pull` moved the tag, and an update or its undo shows at once, without
a new check. A container that `docker compose run` left behind, and one of a
service that does not run, or that has a profile which the project does not have in
Darkpanel, shows its state but does not count for its project, because an update does
not recreate it.

An image the host built itself is `local`, and no registry is asked for it. So is
that of a service with a `build` section and no `image`, by the project's Compose
files, when it has the name that Compose gives such an image and Darkpanel can
read all of these files. One of a service with a `build` section and an `image` is
`local` when the registry does not have it or keeps it back. For any other, under Docker's containerd image store, Darkpanel can tell such an image only
when Docker reports where it came from. That needs Docker API 1.53 or later,
and even then Docker reports nothing for some local builds. Darkpanel then
asks the registry for the image's name as for any other. That usually shows
as `unknown`, but when the registry has an image of the same name it shows
as an update available, and an update pulls that image in place of yours.
Give a service with such an image `pull_policy: never`.

A registry that answered with a rate limit is asked again after 6 hours, and one
that has locked the host or its user out after too many wrong sign-ins after 15
minutes.

`docker.compose.update` updates the images of a recorded project with its
stored profiles. It needs the `operate` scope and runs for up to 30 minutes.
It acts on the services that run, and on each job that one of them waits for
to complete (`service_completed_successfully`), which runs again. It records
the image each of these runs, pulls, runs `up -d --no-build` for them alone
and waits up to 3 minutes for their containers to report healthy or, without a
healthcheck, to have run for 10 seconds. When they do not, it tags the
recorded images again and runs `up` again before it reports the failure. That
makes the containers anew, and the log of the one that failed is gone with it.
So the change's error keeps the end of that log, up to 20 lines, and what the
last health check answered. Only admins of the host read them, because a program
can write a password to its log. A
recreated container loses its writable layer and the networks somebody
connected it to by hand, and the plan says so, with the image each service
runs. A container that uses the network, processes, IPC or volumes of another
service's container, such as one behind a VPN container, is recreated with it.

Until an update has ended, its wait for healthy containers and a rollback
included, every other Docker change on the host is refused with `lock.held`, one
of another project too. One change at a time is what makes an undo possible: it
goes by what Docker had before and after. An update that fails its health check
holds the others for the whole 3 minutes, because a container that is unhealthy
now can still get healthy. Try again when it has ended.

An update pulls an image also when the service's `pull_policy` says to pull only
one that is missing. These keep the image that the host has under their name,
and the plan says so:

- a service with `pull_policy: never` or `build`. Its container can show an
  update available, which does not count for the project;
- a service whose image came from no registry, such as one built on the host.

A service that has a `build` section and an image of a registry gets the
registry's, and keeps what it has when the registry has none. When an update
would pull no image at all, it is refused with `docker.compose_unavailable`. The
rollback and the undo pull nothing that is still on the host, also for a service
with `pull_policy: always`.

An update changes images alone. A service that does not run or is paused, one
with `scale: 0`, and a container of a service that the files no longer declare
stay as they are, and the plan names them. When the container of such a service
uses the network, processes or IPC of one that is updated, it cannot start again
once that one is recreated; the plan names it, and `docker.compose.up` makes it
anew. A service that was scaled by hand, or
whose number of replicas was edited since, keeps the containers it has. An
update does not count as a run of the project's files: those that changed since
the last `up` stay marked as changed. While no service of the project runs, the
update is refused with `docker.compose_unavailable`: start the project first.

The update applies no configuration you have not reviewed. It refuses with
`docker.compose_config_changed`, and names the first reason, when:

- a service's configuration, as Compose hashes it from the project's files with
  the values of its env files and label files, differs from the one its
  container runs with;
- a network, volume, config or secret of a service is another one than the
  files declare now, or a network has another definition;
- a config or secret has its value in the project's files or in a variable, and
  Darkpanel has no record of an `up` of the files as they are now: they or the
  project's `.env` changed since, it never ran one, or a version up to
  1.0.0-rc.5 did, which kept no record of that `.env`. Docker keeps nothing that
  tells whether the value is still the same;
- a service does not run that another one needs: because it uses its network,
  processes or IPC, or waits for it to be healthy;
- a job to run again has no container, for example after a prune;
- the containers of one service run two images.

Run `docker.compose.up` first, whose plan names what it changes. For two kinds of
service nothing tells whether the container runs what the files declare: one
with `use_api_socket`, and one that is given a config or secret by its value
while the project's files `include` others. Their project is refused with
`docker.compose_unavailable`, and the message ends with the two commands that
update it on the host. Both start with
`HOME= DOCKER_CONFIG=/var/lib/darkpanel/agent/docker-config`, or Docker would look
for sign-ins in root's home and not find those that Darkpanel
[keeps for it](#where-the-password-is-kept). The update refuses with
`docker.owned` a project named `darkpanel` or starting with it, which includes
database instances, and a project in the stacks directory
`/var/lib/darkpanel-data/stacks`, which `stacks.stack.update` updates.

The undo restores the images, not data the new version wrote, and starts the
services that were updated. Services that ran two images of one tag each get
their own back. When the project's files changed since the update, the undo
makes the checks of an update first: put the files back as they were. When a
check fails, when somebody gave a service another image by hand
(`core.undo_conflict`), or when a recorded image is no longer on the host, for
example after an image prune (`docker.image_gone`), the undo is refused with
the reason: it changes nothing, and the project stays free for other changes.
A container outside the project that uses the network of one in it, and that did not
start again after the update, stays stopped after the undo: start it yourself.

An update that a reboot or a kill cuts off while Compose replaces containers
ends in `needs_repair` and holds the project. `darkpanel change effects <id>`
shows the images the services are on now, and which of them do not run. Run
`darkpanel change resolve <id> reconcile --effect 1`, then
`darkpanel change undo <id>`, which puts back what each service ran and starts
it. An update cut off earlier has changed nothing but the tags it pulled.

Image tags are host-wide. An update's pull and its rollback's re-tag move
the tag, such as `nginx:1.27`, for every Compose project on the host that
names it. Another project that was not updated shows an update available and
picks up the moved tag at its next recreation.

With a window set by `docker.project.autoupdate`, the controller updates the
project inside the window once the daily check finds an update, as a change
by `system:auto-update`. A Git stack's project is updated with
`stacks.stack.update` and a database instance with
`databases.instance.update`. The window is read on the host's clock in the
time zone the host has at that moment.

Nobody reads the plan of an automatic update, so the plan that sets the window
names the containers outside the project that use the network of one in it, such as
a VPN. An update that makes that one anew can leave them running without a network,
and neither its result nor a notification says so. Keep such containers in one
project with it, or leave its window off and update it yourself.

Each project gets one automatic attempt per new image, whatever its result: a
refused plan counts, and so does an update that was cut off, which shows as
`started`. An attempt that a registry refused, with `docker.registry_refused`,
counts no more once somebody signed the host in or a registry took its sign-in
again. While another change or a backup run holds the project, or a container
outside it that would restart after the update, the update waits; it runs once
they are free, if the window is still open. The projects of a host that are
neither stacks nor databases are updated one after another: on a host with many
of them, make their windows long enough for all. A failed automatic update is
rolled back and sends one `image.auto_update_failed` notification; after any
other failure the next attempt waits for a newer image than those of the last
one. When the rollback fails too, the change needs repair and `change.failed`
is sent as well.

## Registry sign-ins

Public images need no sign-in. For private ones an admin signs the host in to
their registry once, with a user and a password or token. From then on everything
that Darkpanel pulls on the host uses the sign-in, and so does every image update
check: Compose projects, Git [stacks](stacks.md), [database](databases.md)
instances, `docker.image.pull`, and the containers of
[Nginx Proxy Manager](npm.md), [Headscale](headscale.md) and
[Cloudflare tunnels](cloudflare.md). A host keeps one sign-in for each registry,
20 at most, and no other host gets them.

Whoever writes a stack or Compose file for the host can run every image that its
sign-ins can read, and the writer of an untrusted Git stack is no exception.
Nothing limits a sign-in to one stack. So give each host a token of its own that
only reads, and only what this host needs. Somebody who breaks into the host gets
no more than that, and you can revoke this token without touching other hosts.

### Signing in

**Sign in to a registry**, in the tab **Registries**, asks for:

- **Registry:** what stands before the first slash of the image's name, such as
  `ghcr.io` or `registry.example.com:5000`, and `docker.io` for Docker Hub. A path
  such as `ghcr.io/acme` is refused: Docker takes one sign-in for the whole
  registry. It finds one only under the very name that stands in the image, so
  write `ghcr.io/acme/app` there and not `ghcr.io:443/acme/app`.
- **User** and **Password or token**. The password goes to the registry you
  named. The form says which one that is, and asks whether you mean another when
  the name looks like that of a well-known registry, as `ghrc.io`, `ghcr.com` and
  `ghcr.io.example` look like `ghcr.io`.

Darkpanel asks for your own authenticator code first, not the registry's. Then
Docker on the host asks the registry, which can take up to 30 seconds, and once
more when you apply the change. When the registry refuses the password, the form
says so and nothing is stored. After a sign-in, the images of that registry are
checked again within about half a minute.

The same form opens from an image that its registry keeps back, under
**Containers** and **Projects**. It says who chose the image, because whoever
writes the repository of a stack can name a registry of their own there to get a
password. So it leaves the field **Registry** empty when the host is not signed in
to that registry and it is no well-known one. Type its name only if you know whose
it is.

When a change fails with `docker.registry_refused`, an admin finds the link
**Registry sign-ins** below the error.

An API token cannot give the authenticator code, so on the command line only root
on the host can sign in. The command asks for the password, or reads it as one
line from standard input:

```sh
sudo darkpanel docker registry login --local --registry ghcr.io --user acme-bot
```

What to enter for the large registries:

| Registry | User | Password or token |
|---|---|---|
| Docker Hub, `docker.io` | Your Docker ID | An access token with the permission "Repo Read-only". The default, "Repo Public Read-only", reads public images only. |
| GitHub, `ghcr.io` | Your GitHub user name | A personal access token (classic) with the scope `read:packages`. |
| GitLab, `registry.gitlab.com` or your own | Your user name, or that of a deploy token | A token with the scope `read_registry`. |
| Google Artifact Registry, such as `europe-west1-docker.pkg.dev` | `_json_key_base64` | The key file of a service account with the role Artifact Registry Reader, in base64 on one line, as `base64 -w0 key.json` prints it. |

An account with two-factor sign-in needs a token everywhere: its password is
refused.

Some passwords run out soon. The one of Amazon ECR, for the user `AWS`, lasts 12
hours, and a Google access token, for the user `oauth2accesstoken`, 60 minutes.
Darkpanel does not renew them: that takes a helper program with access to your
cloud account, and Darkpanel runs none as root. For Google, use the key of a
service account as above. Amazon ECR has no password that lasts. Keep a copy of
its images in another registry, or let root sign the host in again before the 12
hours are over, for instance from a [scheduled job](jobs.md) on a host that has
the AWS command line set up:

```sh
aws ecr get-login-password --region <region> |
  darkpanel docker registry login --local --yes --user AWS \
    --registry <account>.dkr.ecr.<region>.amazonaws.com
```

### What the registry answered

The tab says of each sign-in what its registry last answered:

| Last answer | What it means |
|---|---|
| Accepted | The registry took the sign-in, at the time that stands there. |
| Not checked | The registry takes any password, or did not say whether it looks at them. A wrong one shows only when an image is pulled. At such a registry an update check can fail with the right password too. |
| Refused | The registry no longer takes the sign-in, for instance because the token ran out. Nothing uses it. |
| Unreadable | The agent cannot open the stored password. Nothing uses it: sign in again. |

To tell the first two apart, Darkpanel asks the registry a second time, with a
made-up user and password, when you ask for the plan and once more when you apply
it. Such a try can show in the registry's own log. Docker Hub, `ghcr.io`,
`quay.io` and `registry.gitlab.com` look at every password and are never asked
that.

When a registry refuses an image, Darkpanel asks it about the sign-in itself. One
that the registry no longer takes is put aside: public images are pulled and
checked without it, and private ones are neither checked nor updated. The
notification `registry.sign_in_refused`, of severity `warning`, is sent once, and
again only after the registry took a sign-in in between. It counts among the 200
messages a day that [Image updates](#image-updates) names.

Darkpanel asks about a refused sign-in again when something needs it, but seldom,
because a registry such as Docker Hub locks an account out after too many wrong
tries: **Check now**, a pull or a Compose run asks at most once in 15 minutes, and
the daily check once in 23 hours. One that the registry takes again is used at
once. When you sign in anew, the registry is always asked.

### Limits of Docker Hub

Docker Hub limits the pulls of each 6 hours. As of 2026-12-23,
[Docker's page](https://docs.docker.com/docker-hub/usage/) names 100 for an IPv4
address, or an IPv6 /64 network, without a sign-in, 200 for a free account and no
limit for a paid one. Each check of an image counts as one pull, because Docker
reads the image's manifest for it. All hosts that are signed in with one account
share its limit.

### Certificates, plain HTTP and proxies

Docker on the host talks to the registry, not Darkpanel, so Docker has to trust
it and to reach it:

- **A certificate of your own CA:** put the CA's certificate into
  `/etc/docker/certs.d/<registry>/ca.crt` on the host, with the port in the
  directory's name if the registry has one, as in `registry.example.com:5000`.
- **A registry without TLS:** name it under `insecure-registries` in
  `/etc/docker/daemon.json` and reload Docker. Everybody on the way to it can then
  read the password.
- **An outgoing proxy:** Docker uses the one that its own service is set up with.
  When the proxy or a firewall refuses the request, the message says so, and what
  is known of the sign-in stays as it is.

### Where the password is kept

The agent stores the password sealed. No page, command, log or message shows it
again, and only admins see the tab and the user names. Compose reads sign-ins from
a file alone, so those in use also stand in
`/var/lib/darkpanel/agent/docker-config/config.json`, which only root can read. No
backup holds them: when you rebuild a host, sign it in again.

While no sign-in is stored, an entry that root made in that file by hand goes on
working for Compose projects, stacks and databases, and Darkpanel leaves the file
alone. The first sign-in replaces the whole file, and its plan names each entry
and setting that goes. Sign in to those registries here as well. The file of
`docker login` in root's home is neither read nor changed.

A file without any sign-in names the registry `none.invalid`, which cannot exist.
Without an entry Docker would look for a credential helper on the host and run it
as root, and one that needs a desktop session, such as
`docker-credential-secretservice`, makes every pull fail.

### Signing out

**Remove** deletes a sign-in for good and asks you to type the registry's name.
Running containers keep running. Private images of the registry can then not be
pulled, checked or updated, and public ones are pulled without an account.

Revoke the token at its registry too. The agent keeps up to five copies of its
database from before its last updates. A password that was stored then is still in
them, sealed, and the host has the key that opens it. Only revoking the token ends
its use everywhere.

### Without Docker or its module

While the docker module is off, stacks and databases go on using the sign-ins, but
no image is checked. Nobody can list, replace or remove a sign-in then, nor while
Docker does not run or is older than the module needs: turn the module on, or
start Docker, first. Only the undo of a sign-in still works.

Uninstalling Docker with Darkpanel removes the sign-ins. When somebody removed
Docker by hand, they stay on the host until Docker is installed again or
Darkpanel is uninstalled: revoke their tokens at the registries.

## Exposure in container views

The container page shows the rows of the firewall module's `firewall.exposure`
for the container's published ports, so you see who can reach each one. Other
modules can add buttons to the page, and the firewall adds Allow and Deny.
Those plan `firewall.container.allow` and `firewall.container.deny` directly
for the container, with the firewall's own diff, guards and revert countdown.
They are disabled with the reason when the firewall module or its Docker
integration is not available. The firewall page describes the integration.
It lets private addresses in to every published port unless you change its
private sources, and those of a [WireGuard
network](wireguard.md#what-is-open-inside-a-network) are private too.

## Troubleshooting

| Code | Cause | What to do |
|---|---|---|
| `docker.engine_unavailable` | The Docker socket is missing, the daemon does not answer, or its API is older than `1.44`. | Install or start Docker Engine 25 or later. The message says which of the three it is. |
| `docker.not_possible` | Docker could not do what was asked, for the reason in the message, such as a port that is already in use on the host. | Remove the reason and try again. For a port, stop the program or container that uses it (`ss -ltnp` on the host names it), or publish another one. |
| `docker.container_log` | No error of its own. It stands in the text of a failed update or deploy where only an admin of the host reads the end of a container's log. | Ask an admin of the host. |
| `docker.failed` | Docker refused the change or could not finish it. An admin of the host reads Docker's own words in the message; everyone else reads only that it refused. | Remove the reason and try again. |
| `core.undo_conflict` | A later change was made, or what the change was about was changed or removed since, or a container uses the network or volume that it created: the message names it. | Make the change you need instead of the undo. |
| `docker.in_use` | The network or volume you are removing is used by a container. | Remove or disconnect the containers the message names first. |
| `backups.busy` | A backup run or a restore in place keeps the container stopped, or works on its volume or the volume you are removing. | Wait until it has ended; it starts the containers again itself. The message names the [backup plan or the restore](backups.md#runs). |
| `docker.owned` | The object or project belongs to a Darkpanel module, or a Compose project is named `darkpanel*`. | Change it through the module that owns it. Rename a project of your own that starts with `darkpanel`. `docker.container.reveal-env` shows no value of such a container: set a stack's values with `stacks.stack.set-secrets`, and read a database's superuser password with `databases.superuser.reveal`. |
| `docker.compose_unavailable` | Compose cannot run the project, or the module refuses it. The message gives the reason, or the command that shows it. | Fix the reason in "What a project must satisfy" and plan again. A message about the Compose plugin ends with the command to run on the host. |
| `docker.compose_config_changed` | An image update, or its undo, would change more than the images: the message names what the project's files declare otherwise than its containers have it, or a service that is missing. | Run `docker.compose.up`, whose plan names what it changes, then update again. For an undo, put the project's files back as they were when it was updated. |
| `docker.image_gone` | An image that an undo puts back is no longer on the host. | Pull it again by its digest, or leave the update as it is. |
| `docker.registry_refused` | The registry refused the user and password of a sign-in, or an image: it asks for a sign-in, no longer takes the one stored on the host, or does not give it this image. A registry answers the same for an image that it does not have. | Check the image's name. Then sign the host in, or replace its sign-in, as the message says; see [Registry sign-ins](#registry-sign-ins). |
| `docker.registry_unreachable` | Docker got no answer that says whether the registry takes the sign-in or has the image. The message names the reason: no such address, no answer, a proxy or firewall, a certificate, plain HTTP, a limit, or an account that is locked out for some minutes. | Follow the message; see "Certificates, plain HTTP and proxies". Such an answer changes no stored sign-in. |
| `docker.registry_invalid` | What answered under this name is not a container registry, or it cannot read the sign-in. | Use the name that stands in the image's reference. |
| `docker.pull_failed` | Docker on the host could not take the image: the disk is full, the image is not made for this host's platform, or the message names another failure of the host. The registry is not the cause. | Follow the message; with neither of the two, the agent's log has Docker's answer. |
