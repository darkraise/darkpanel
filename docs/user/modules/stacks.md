# Stacks

## Overview

The `stacks` module keeps Compose projects that are deployed from a Git
repository. A stack is one Compose project with a checkout of its
repository, a data directory and an `.env` file, all in one directory on the
host. The module is enabled on every host by default and needs Docker Engine
and the Compose plugin: on a host whose Docker Engine does not answer, it is
unavailable, with the reason "Install Docker to use stacks", and on one that
lacks the plugin, with "Install the Docker Compose plugin to use stacks".

## Before you start

The host needs Docker Engine and the Compose plugin; git is installed from
the OS's packages when a stack is first created. Creating, changing, trusting
and deleting a stack needs `admin` on the host; fetching, deploying and
updating needs `operate`; the reads need `read`. `stacks.stack.set-secrets`,
`stacks.stack.rotate-key` and `stacks.stack.trust` need a step-up, and so
does the undo of `stacks.stack.untrust`.

## Use it in the web UI

Each host's **Stacks** tab lists its stacks with the commit deployed, the
commits waiting and the containers running. A stack's name opens a panel that
shows the commits it is behind, its last fetch, its deploy history, its
sign-in and host key, and the names of its env values. Everyone who may read
the host sees that; the deploy key's public half is shown from `operate` on.
When the list or the panel cannot be read again, it says why and has **Retry**,
and what it showed before stays below.

- **Deploy**, **Check now** and **Update** are in the row's menu and in the
  panel, and need `operate`.
- **Edit secrets**, **Rotate key**, **Trust** or **Untrust**, **Edit** and
  **Delete** are beside them and need `admin`.
- **Add stack** needs `admin` and leads through three steps, each with a plan
  of its own:
  1. **The repository:** the values under [Creating a stack](#creating-a-stack).
     The sign-in follows the kind of URL you type.
  2. **Its secrets:** env values and, for the sign-in "HTTPS user and token",
     that pair, which the first fetch needs. **Skip** goes on without env
     values. Saving asks for your authenticator code.
  3. **The first deploy:** for the sign-in "Deploy key (SSH)" the dialog shows
     the key to add to the Git host, and **Check now**, then **Try again**,
     fetches until the Git host accepts it. Any other stack is fetched by
     itself. When the repository cannot be read, **Edit repository** corrects its
     address, branch or sign-in and then fetches again. The first deploy's plan opens
     once a fetch succeeded.

You can stop after any step with **Later** or Escape: the stack stays, and its
panel has what is left to do. Nothing runs before you start the first deploy,
with "Deploy new commits automatically" on too.

A stack whose repository is reached over SSH without a pasted host key line
says "Host key trusted on first use". A trusted stack shows
"Trusted with root". On a host whose Docker does not answer, the tab says
"Install Docker to use stacks" and offers nothing else. On a host without any
[Compose plugin](docker.md#the-compose-plugin), it says "Install the Docker
Compose plugin to use stacks", with the command to run on the host. When there
is one that cannot run, such as one that somebody other than root could change,
the tab says so with the command that puts it right. Until then **Add stack**,
**Deploy** and **Update** are disabled; the stacks run on.

A stack with automatic deploy on is deployed by the controller when a fetch
finds a new commit, as `system:auto-deploy`; the change, its audit row and its
undo are like any other. A failed automatic deploy rolls back and sends
`stack.deploy_failed`, which says why as far as the error's code tells, whether
the stack was put back to what was there before, and which change it was;
[Automatic deploys](#automatic-deploys) says when one runs.

### Creating a stack

Creating a stack takes:

- **Name:** 1 to 40 lower case letters, digits and hyphens, starting with a
  letter or digit. It is the Compose project name. Names that start with
  `darkpanel` are Darkpanel's own and are refused.
- **Repository:** `https://host/path`, `ssh://user@host[:port]/path` or
  `user@host:path`. A URL that carries a user's password or an HTTPS user,
  and `file:`, `ext::`, `git://` and local paths, are refused.
- **Branch:** `main` unless you name another.
- **Directory** (optional): the directory of the repository that holds
  the Compose files; its root when left out.
- **Compose files:** one to four paths relative to the directory;
  `compose.yaml` unless you name others. Relative paths in these files start
  from the directory as well, wherever in it the file is. Darkpanel builds no
  images, so each service names one with `image:`; a service with a `build:`
  section is refused, in a trusted stack only while its image is not on the
  host. Where such a service names an image that is not on the host, the plan
  says that the deploy fails unless a registry has it.
- **Sign-in:** "None (public repository)", "HTTPS user and token" or "Deploy
  key (SSH)"; `none`, `token` and `key` in the CLI and the API, which call it
  `auth`. An SSH repository is read with the deploy key, so it takes `key`;
  `token` takes an `https://` repository.
- **Host key line** (optional, SSH only): the server's `known_hosts` line. With
  it the host key is pinned from the first fetch. Without it the first
  fetch accepts the key the server shows, and the plan and the stack say
  "Host key trusted on first use". The line names the repository's server, as
  `host` or, on another port than 22, `[host]:port`; a line for another server
  is refused.
- **Check every (minutes):** how often the repository is fetched, 5 minutes to
  24 hours; 15 minutes unless you say otherwise.
- **Wait for health (minutes):** how long a deploy waits for its containers, 1
  to 30 minutes; 3 minutes unless you say otherwise.
- **Deploy new commits automatically:** off unless you turn it on.
- **Profiles** (optional): the Compose profiles to turn on. Only the CLI and the
  API take them.

A create takes no secret. It clones nothing: it records the stack and makes,
for a stack named `shop`:

| What | Path |
|---|---|
| The checkout | `/var/lib/darkpanel-data/stacks/shop/repo` |
| The stack's data, mode 0755 | `/var/lib/darkpanel-data/stacks/shop/data` |
| The environment file, mode 0600 | `/var/lib/darkpanel-data/stacks/shop/.env` |

The `.env` file sets `DARKPANEL_STACK_DATA` to the data directory, so a
Compose file mounts one level below it, such as
`${DARKPANEL_STACK_DATA}/db:/var/lib/postgresql`. Keep there what containers
write, and not in the checkout (see [What containers write in the
checkout](#what-containers-write-in-the-checkout)).

For `key` auth the host generates an ed25519 deploy key. The private half is
sealed in the agent's database and never shown. The change's result holds
the public half: add it to the repository's deploy keys.
`stacks.stack.get` shows it again.

On a host without `/usr/bin/git` the create installs the distribution's
`git` package with `apt-get`, and its plan says so.

Uninstalling Darkpanel leaves the stacks' directories in place.

### Changing a stack

An edit changes the fields you give and keeps the others. It takes no
secret, and the next fetch and deploy use the new values.

- A new repository clears the stack's trust and its stored HTTPS user and
  token: both were given for the repository of before.
- A new branch, directory or list of Compose files clears a trusted
  stack's trust.
- A new repository or branch forgets what the last fetch found; the
  controller fetches the stack again within a minute.
- A stack with a host key line moves to another SSH server only together with
  that server's line, or with an empty one (`knownHosts`, in the CLI and the
  API), which trusts the key the next fetch finds.

The plan lists the trust and credentials the change clears. Changing the sign-in
to "Deploy key (SSH)" needs a stack that has a deploy key: **Rotate key** makes
the first one.

### Secrets

`stacks.stack.set-secrets` is the one action a stack's secrets travel
through, and it needs a step-up. It sets and removes env values and sets or
clears the HTTPS user and token; what it does not name is kept. In the web UI it
is **Edit secrets**: saved values show masked, a value you type replaces the
saved one, and a name you remove goes when you save.

- **Env values:** up to 200 pairs, 64 KiB of names and values together. A
  name is letters, digits and underscores and does not start with a digit;
  names that start with `DARKPANEL_` are Darkpanel's own. The values are
  written to the stack's `.env` file (mode 0600), one `NAME='value'` line
  each, beside `DARKPANEL_STACK_DATA`. The single quotes make Compose take a
  value as it is written, with no interpolation: `$`, `#`, `"` and spaces
  are kept. A value that holds a single quote, a newline or a NUL byte, or
  ends in a backslash, cannot be written that way and is refused with
  `stacks.env_unencodable`. They take the place of `${NAME}` in the Compose
  files and reach a container only through its environment there, as in
  `environment: DB_PASSWORD: ${DB_PASSWORD}`. A service with `env_file: .env` reads
  a file of the repository instead, and a deploy without that file is refused.
  Containers see new values at the next deploy or
  update, an automatic one included unless they change [the name of an
  image](#updating). That goes for a config or secret with
  `environment` or `content` too, whose value Compose itself does not compare:
  Darkpanel makes the running containers of such a service anew when the value changed,
  after the other services are up, and the plan says so. It keeps a keyed fingerprint of the values for this. A
  stack that a version up to 1.0.0-rc.6 deployed has none yet, so these
  containers are made anew once.
- **HTTPS user and token:** given together, for a stack whose sign-in is
  "HTTPS user and token".

The values are stored sealed on the host. No read, plan or error returns
one: a plan names the keys it sets and removes, and it reads the same
whether or not a value equals the stored one. Two things show a value to
everybody who can read the host, as Docker does: an image name that a Compose
file builds from it, such as `image: shop:${TAG}`, and what a program writes to
its log. Keep secrets out of both.

### Deploy key

`stacks.stack.rotate-key` replaces a stack's deploy key with a new ed25519
key and returns its public half, which you add to the repository's deploy
keys; it needs a step-up. Fetches fail until the repository has the new key.
In the web UI, **Rotate key** then shows the new key, and **Check now** tells
whether the Git host accepts it. On a stack without a key it makes the first
one. That is how a stack that reads over HTTPS moves to an SSH repository:
rotate the key, add it to the repository, then edit the stack to the SSH URL
with the sign-in "Deploy key (SSH)".

### Fetching

`stacks.stack.fetch`, **Check now** in the web UI, reads a stack's branch from
its repository and needs `operate` on the host. The first fetch clones the repository into the
checkout without checking any file out; later fetches bring the branch up to
date. A fetch never changes the checkout's files, so what runs stays as it
was, and it makes no change in the change history.

A fetch answers, and the stack keeps until the next one:

- the deployed commit and the branch head;
- up to 50 commits after the deployed commit, newest first, each with its
  hash, subject, author and date;
- when the fetch ran and how it ended: `ok`, `auth_failed`,
  `host_key_mismatch`, `timeout` or `unreachable`;
- for an SSH repository, the fingerprint of the server key the stack checks.

A fetch that fails keeps the head and commits of the last one that
succeeded. One that could not run git, as on a host without the SSH client,
is kept as `unreachable`. A fetch has 5 minutes, and one that needs longer is
kept as `timeout`. While a deploy or another fetch of the same stack is running
git, a fetch answers what the stack keeps without calling git.

git runs without the host's or a user's git configuration, without hooks,
symlinks, submodules or redirects, and only over HTTPS and SSH. The HTTPS
token travels in git's environment, never on its command line, and is sent
only to the stack's repository URL. ssh uses the deploy key and the stack's
host key alone, without the host's ssh configuration. With a pasted host key
line, the server must show that key from the first fetch on. Without one,
the first fetch accepts the key the server shows and keeps it, and every
later fetch requires the same key; after an edit to a repository on another
server, the first fetch to that server accepts its key the same way. An SSH
repository needs `/usr/bin/ssh` on the host: without it a fetch is refused
with `stacks.ssh_missing`.

### Deploying

`stacks.stack.deploy` runs one commit of a stack's branch, named by its full
hash, such as the head the last fetch found. It needs `operate` on the host,
runs in a unit of its own and has 30 minutes. While a deploy or another change of a
stack runs that was not started on your page, the page says so above the list, with a
link to the change.

The plan fetches the branch, then previews the commit without touching what
runs: it shows the commits between the deployed commit and this one, and the
services that are added, removed or changed, naming each service and the
keys that changed, never a value. A service that is the same in both commits is
named too when an env value it uses, or a setting of the stack, changed since its
containers were made: the deploy makes them anew. The plan says "perhaps" when it
cannot tell. It takes the stored env values, as the deploy
does, and not the `.env` file on the host. For an untrusted stack it previews the
untrusted stack policy on the commit and lists the data directories the
deploy creates. The preview reads the commit as `git archive` writes it,
which applies the repository's `.gitattributes`; a Compose file the archive
leaves out is named in the plan. A commit that holds a symbolic link is
refused, for a trusted stack too; a link the archive leaves out is checked out
as a plain file that holds its target. A plan made while a fetch or a deploy
of the same stack is running waits up to 10 seconds for it to end, and is then
refused with `core.change_busy`.

A variable that the Compose files use without a default and that has no value is
an empty text for the containers. Compose only warns of it, and a database may set
itself up without the password for good. The plan names each such variable, never a
value: cancel, enter it under **Edit secrets** and plan again. It names those that
the stack's Compose files write as `${NAME}`, or as a whole value, `$NAME`. A `$`
inside a word, as in a password, is not named: Compose takes it for a variable too,
so write `$$` for it. Nor is one in a file that the Compose files read, as by
`include`, `extends` or `env_file`: the plan says that there is one, and
`docker compose config` in a clone of the repository names it.

The plan compares with what the containers run. It says so when a service runs
another image than the deployed commit names, as after a changed env value, and
when one has no container. The deploy pulls the images, so a service that the plan
calls unchanged gets a new one when its tag moved in the registry. Before an image
of a database changes, take a [backup](backups.md#plans): a rollback and an undo put the images back, not the data, and a database
that a newer version converted may not start with the old image. Then restore the
backup after the undo.

The plan compares what the files declare, so it does not follow a shared network,
such as that of a VPN. Compose makes each service of the stack that uses the network
of another one anew along with that one, though the plan may call it unchanged.
A container outside the stack that uses the network of one in it runs on without a
network after that one was made anew, and neither this plan nor that of an update
names it: [restart it or make it anew](docker.md#containers-images-networks-and-volumes)
yourself.

The deploy then records the image each service runs, checks the commit out,
writes the `.env` file from the stored values, and, for an untrusted stack,
checks the policy again on the checkout, which is what runs: the Compose
files, then `docker compose config`, then the resolved configuration. A
refusal checks the previous commit out again and ends the change with
`stacks.restricted`; nothing is pulled or started. The Compose files that
passed are written back to the checkout in a plain form, without comments,
anchors and merges and with absolute paths, so that Compose reads exactly what
was checked; the next deploy starts from the committed files again. Each data
directory a writable bind mounts is created as a directory owned by root, and
a deploy whose data directory entry is anything but a directory, a symlink
included, is refused the same way. The deploy pulls the images, runs
`docker compose up -d --no-build --remove-orphans` and waits up to the
stack's health wait for every container to report healthy or, when it has no
healthcheck, to have run for 10 seconds; a container that exited 0 under
restart policy `no` or `on-failure` counts as done.

Images of a private registry are pulled with the sign-in that an admin made for the
host in its **Docker** tab; see [Registry sign-ins](docker.md#registry-sign-ins).
It is not limited to one stack: whoever can write to a stack's repository can run
every image that the host's sign-ins can read, also when the stack is untrusted.

When the containers do not get there, the deploy puts the previous commit and
the images the services ran back before it reports the failure. The change's
error keeps the end of the log of the container that failed, for admins of the
host, since that container is gone by then. A failed first deploy, which removes
its containers again, does so too. The images are the
recorded images also where a tag has moved since, or where the image name comes
from an env value that you changed, such as `image: shop:${TAG}`. They start on the
directories and volumes that the services wrote to before, also where the same value
names those, as `./v${TAG}:/data` does. A service that had no container gets none. All
else that the files take from an env value, such as a variable of the container, has
the value of now. The value itself
stays as you saved it, so put the old one back under **Edit secrets**: the next
deploy, or update by a person, starts what it names. A first
deploy that fails runs `docker compose down`, which keeps volumes and the
data directory. No step cleans the checkout or the data directory.

Every deploy and every undo of one adds a row to the stack's history, which
keeps the last 20: who, the commit range, and `succeeded`, `failed` or
`undone`. The deployed commit is the one the newest row leaves running.

### What containers write in the checkout

The containers of a [trusted](#trust) stack can write in the checkout, through
a bind of `./db` or of a file of the repository, and so can you. A deploy
loses none of it:

- What the commit has no file for stays where it is.
- What the commit would replace, such as a file of the repository that a
  container changed, or one that somebody staged or committed there, is moved
  first, and the plan names it. It goes to `replaced/<change id>` in the stack's
  directory, and the change's result names that directory.
- A deploy that fails, and an undo, move it back. What was changed in the
  checkout since the deploy goes to `replaced/<change id>-undone`.

A deploy that a reboot or a kill cuts off after that ends in `needs_repair` and
holds the stack: the containers that ran would go on with the files of the new
commit, and what was moved is not where they look for it. Run
`darkpanel change resolve <id> reconcile --effect 1`, then
`darkpanel change undo <id>`, which puts the files, the commit and the images
back. A first deploy that is cut off only fails, since nothing ran before.

While `repo/.git/index.lock` is there, a deploy is refused with
`core.change_busy`: another git runs in the checkout, or one was killed there.
Remove the file when none runs. An automatic deploy that finds it there twice in
a row stops, and `stack.deploy_failed` is sent.

A container that the deploy does not make anew goes on with the file or
directory it had, wherever it was moved to. Darkpanel removes nothing from
`replaced` before the stack is deleted with its data, so remove what you no
longer need. A bind below `${DARKPANEL_STACK_DATA}` spares you all of this: no
deploy touches the data directory.

### Automatic deploys

With auto-deploy on, the controller fetches the stack at its poll interval and
deploys the head of its branch when the branch moved. It always deploys the
newest commit the last fetch found, whoever ran that fetch.

- **The first deploy is yours:** a stack nobody has deployed yet waits for a
  person, so that no container starts before you entered the stack's secrets.
  Your first try is enough, also when it fails: later commits are deployed
  automatically.
- **One try for each commit:** a commit whose automatic deploy failed, was cut
  off, or whose plan was refused is not tried again. The stack shows
  "Auto-deploy stopped at `<short hash>`" with the error code, and
  `stack.deploy_failed` is sent once. After one that was cut off, later commits
  wait too, until somebody has
  [undone it](#what-containers-write-in-the-checkout). A deploy that could not
  start, because another change or a fetch of the stack was running or the host
  went offline, is tried again.
- **A registry that refused an image:** a commit whose deploy ended with
  `docker.registry_refused` is tried again once somebody
  [signed the host in](docker.md#registry-sign-ins) to a registry, or a registry
  took the host's sign-in again.
- **A plan that was cut short:** a plan that ran out of time, or whose git or
  Compose was killed, may only have met a busy host. It is made once more after
  the next fetch, and counts as refused when that one is cut short as well.
- **After a deploy by a person:** a deploy you start clears that state, and the
  stack stays at what you deployed, whichever commit it is and also when your
  deploy fails, until the branch moves. A newer commit that no fetch had found
  when you asked for the plan is deployed automatically.
- **Turned on later:** when the last fetch found a commit newer than your last
  deploy, it is deployed within a minute.

### Updating

`stacks.stack.update` pulls the images of the commit a stack runs and
recreates the containers whose image changed; the checkout stays at that
commit. It needs `operate` on the host, runs in a unit of its own and has 30
minutes. It is the only way a stack's images are updated, by a person or
automatically: the docker module refuses its own update for a stack's
project. An automatic update needs a window, set for the project in the
**Docker** tab, and the docker module on: its daily check finds the new
images. While that module is off, no window is used, and the **Stacks** tab
says so. Deploys of new commits go on.

An automatic update brings a newer image of the name that a service runs, never
another name, and leaves the service on its directories and volumes. When the
configuration names another image, directory or volume, as after an undo or a
changed env value, it is refused with `docker.compose_config_changed`: deploy or
update the stack yourself.

The plan names the deployed commit and each service, and for an untrusted
stack previews the policy on the checkout, with the stored env values as the
update has them. It also names, as a deploy's plan does, each service whose
containers were made before an env value it uses, or a setting of the stack,
changed: the update makes them anew, whether the image changed or not. The
update records the image each
service runs, writes the `.env` file from the stored values, checks the
policy on the checkout of an untrusted stack, pulls the images that
[an update of a project](docker.md#image-updates) pulls, which the plan says for
each service, and runs
`docker compose up -d --no-build --remove-orphans`, then waits as a deploy
does. When the containers do not run healthy, it tags the recorded images
again and starts them before it reports the failure, with the end of the failed
container's log as after a deploy. That puts no data back, as
[after a deploy](#deploying). A stack never deployed
is refused, and so is one whose checkout holds another commit than the
deployed one, as a failed rollback can leave it: deploy a commit to set it
again. An update adds no row to the deploy history.

### Trust

An untrusted stack runs only what the untrusted stack policy allows. The
files its Compose files name, such as an `env_file` or an `include`, have to
lie in the repository. The obsolete top-level `version`, and keys that start
with `x-` at the top level or in a service, are allowed: Compose runs nothing
for them. YAML tags, such as `!reset` and `!override`, are refused: keep a key
out of the first Compose file instead of taking it back in the second. The label
`darkpanel.module` marks the containers, networks and volumes of Darkpanel's own
modules, which the **Docker** tab does not change. An untrusted stack cannot set
it: its containers get it empty, whatever its files or images say.
`stacks.stack.trust` turns the policy off for one stack, shown as "Trusted
with root": its deploys, updates, rollbacks and undos then run its Compose
files as they are, so its containers can hold root on the host. Trust needs
`admin` on the host and a step-up. `stacks.stack.untrust` turns the policy
on again for the next deploy or update; the containers that run keep their
configuration until then. A new repository, branch, subdirectory or list of
Compose files clears the trust.

### Limits

A repository can ask git and Compose for more than a host has, on purpose or by
mistake, so they have limits. For every stack, trusted or not:

- a plan has 2 minutes;
- resolving the Compose files, which plans and deploys do, has 1 minute, for an
  untrusted stack together with the check of the files before it;
- `docker compose config`, which resolves them, has 512 MiB of memory and 4 MiB
  of output;
- git has 512 MiB of memory to unpack a commit, and 2 GiB for a fetch.

Each memory limit is 16 MiB higher for every CPU of the host. What meets a
limit is refused with a message that says which, nothing that runs changes, and
an automatic deploy stops at that commit. A limit of time stops it only when
[two plans in a row](#automatic-deploys) meet it, and an automatic update whose
plan meets one is planned again after an hour, while its window is open. Known
to get there are a file that includes itself, services that depend on one
another in very many ways, wide ranges of ports, values of an env file that
repeat one another, and a repository of very many files.

The Compose files of an untrusted stack are refused with `stacks.restricted`
before Compose reads them when

- a file includes itself, directly or through the files it includes;
- there are more than 500 of them to read, where a file counts each time it is
  included, or includes nest more than 20 deep;
- one is larger than 1 MiB or nests values more than 100 levels deep, or
  together they are larger than 4 MiB or hold more than 100,000 values. YAML
  aliases count as what they stand for.

Long lists and names are cut: a plan has at most 500 lines about services and
500 data directories, a refusal names 50 keys, and a commit's subject and author
have 300 bytes. A list that is cut says how many entries are missing.

### Reading stacks

`stacks.stack.list` needs `read` on the host and shows, per stack: the
repository, branch and settings, the deployed commit and when it started
running, the branch head and how many commits of the branch follow the deployed
one at the last fetch (unknown after a deploy of a commit that fetch did not
list, until the next fetch), whether auto-deploy is on, whether the head waits
for an automatic deploy, whether the stack is trusted, its containers and how
many run, when the last fetch ran and how it ended, and the last automatic
deploy with its commit, result and code. The result is `started` while the
deploy runs, then `succeeded` or `failed`, or `refused` when its plan was. The
web shows "Auto-deploy stopped at `<short hash>`" from that when it failed or was
refused. There is no last automatic deploy after a deploy by a person, nor while
a plan that was cut short waits to be made once more.

`stacks.stack.get` shows one stack: the same, the commits it is behind as the
last fetch found them, at most 50, its last 20 deploys, the public half of its
deploy key, the fingerprint of the SSH server key it checks, the
names of its env values and whether an HTTPS user and token are stored.
Neither read returns a value, a token or a private key.

### Deleting a stack

`stacks.stack.delete` cannot be undone and asks you to type the stack's
name. It removes the stack's record, `.env` file, deploy key, stored secrets
and checkout, and takes these options:

- **Stop and remove containers** (on by default): the containers and
  networks of the stack's Compose project are stopped and removed. `docker
  compose down` does it first, for an untrusted stack only when the policy
  allows the Compose files that are checked out; Darkpanel removes itself what
  that leaves. Turned off, they keep running and Darkpanel no longer manages
  them.
- **Delete volumes** (off by default): the volumes of the stack's Compose
  project are deleted. A volume without a name, which Docker makes for a path that
  an image declares and the Compose files do not mount, stays on the host in any
  case; the plan names it with its container and path.
- **Delete the stack's data** (off by default): the stack's directory is
  deleted with everything in it: the `data` directory, what containers wrote
  in the checkout, and what deploys moved to `replaced`.

Volumes and data are deleted only together with the containers. With either
chosen, the plan shows when a backup run last took a successful snapshot of
each volume and each directory that is lost, or "never backed up". A run whose
excludes left all of a directory out does not count, and the excludes that can
have left parts out are named.

Without the data chosen, all of that stays in
`/var/lib/darkpanel-data/stacks/<name>`: the data directory unless it is empty,
`replaced`, anything else that Darkpanel did not put there, and the whole
checkout when it holds something that the repository has not, which the plan
names, or when git cannot tell. The change's result lists what stayed. The name stays
taken until you move or remove the directory, as it does while volumes or
containers of the project are left.

While a fetch of the stack is running, a delete waits for it to end, up to 5
minutes, and so does the undo of its create.

### Bringing a stack back

A stack's commits are in its repository. Its data is not: [back
up](backups.md#plans) its data directory,
`/var/lib/darkpanel-data/stacks/<name>/data`, and its volumes. Darkpanel keeps
its settings, env values and deploy key on the host alone, and so it does the
host's [registry sign-ins](docker.md#registry-sign-ins). No backup holds the env
values, and Darkpanel never shows them again: keep the passwords in a password
manager as well. On a host that you
rebuilt, or after you deleted the stack, go in this order:

1. [Create](#creating-a-stack) the stack again under its old name, with its env
   values and its HTTPS user and token, and add its new deploy key to the
   repository. Use the same passwords as before: a restored database keeps its
   own. Do not deploy it yet: leave the dialog with **Later**.
2. [Restore the snapshot](backups.md#restoring-in-place) of its data directory
   in place.
3. On a rebuilt host, [sign in](docker.md#signing-in) again to the registries of
   the stack's private images. Without that the deploy fails.
4. Deploy the stack. Its containers start with the data they had.
5. Restore the snapshots of its volumes in place. The first deploy made the
   volumes, and the restore stops the containers that use them and replaces
   what is in them.

What the containers of a trusted stack [wrote in the
checkout](#what-containers-write-in-the-checkout) is restored in step 2 too,
once **Check now** has cloned the repository. A file that the repository has as
well is moved to `replaced` by the deploy: stop the containers and copy it back
from there.

A data directory that is restored before the stack is created holds the name,
and so does the directory that a deleted stack left: the create answers
`stacks.name_taken`. Move the directory away, create the stack, and move what
its `data` holds into the new data directory in place of step 2.

### Undo

The undo of a create removes the stack's record, its deploy key and its
directory while the stack was never deployed and its data directory is
empty. Otherwise it is refused with `stacks.undo_refused`, and the change
stays as it was.

The undo of an edit puts the previous settings back. It does not put back
trust or credentials: an undo that changes the repository, branch,
subdirectory or Compose files clears them as an edit does.

The undo of `stacks.stack.set-secrets` puts the previous values back and
writes the `.env` file from them. The undo of `stacks.stack.rotate-key` puts
the previous key back; when the rotation made the stack's first key and the
stack now reads its repository with it, the undo is refused with
`stacks.undo_refused`. The undo of a deploy does what a failed deploy does:
it checks the previous commit out, moves back [what the deploy
moved](#what-containers-write-in-the-checkout), checks the policy for an
untrusted stack,
puts the images the services ran back and starts them, or for a first deploy
removes the containers as a delete does. The undo of an update puts the
images the services ran back at the same commit, after the policy check for
an untrusted stack. Both start the images that ran before on the directories and
volumes that they wrote to, whatever the files and the env values name now, as [a
failed deploy](#deploying) does. What is in them stays as it is now: restore the
backup from before the change after the undo. A change made with 1.0.0-rc.11 or
older holds no directories, so its undo takes those that the env values name now.

Both are refused when an image the services ran is no longer on the host, for example
after an image prune (`docker.image_gone`), when the policy refuses what they
would run, when a data directory it mounts is a file or a link
(`stacks.restricted`), or when a changed value names another directory and the one
of before is gone, or another path in the container (`stacks.undo_refused`). For an
untrusted stack this comes before anything starts and leaves the stack as it is. For
a trusted one only a missing image does; the rest stops the undo, which then needs
[repair](#when-an-undo-fails). The undo of a trust checks the policy again, and the
undo of an untrust trusts the stack again and needs a step-up. A change is
undone only while no later change of the same stack followed it.

### When an undo fails

When a rollback or an undo itself fails, as when a database does not start with
the old image, the change ends in `needs_repair` and holds the stack. On the
change's page, under **Effects**, an admin settles what is open:

1. **Preview effect 1**, then **Accept as it is**, which keeps what is there now.
2. **Repair**, which ends the change and frees the stack.
3. Deploy the commit that you want.

Take **Reconcile** in place of **Accept as it is** only after you removed the cause,
such as by restoring the data. It compares the commit and the images with those from
before. When they are not back, **Repair** runs the undo again. When they are,
**Repair** starts nothing: start a container that stopped on the **Docker** tab.

An undo that fails again, or that was refused after it began, leaves nothing to
settle: remove the cause and press **Repair**, or press **Release**, which frees the
stack as it is.

## Use it from the CLI

Commands reach the controller with an API token, which [Create the first
admin](../first-admin.md#next-an-api-token-for-the-cli) explains how to
create. Each action below has a generated command,
`darkpanel <module> <noun> <verb>`, and the
[stacks API reference](../../api/stacks.md) lists its input and output. `--host <id or name>` picks the host. An action that needs
a step-up cannot run with an API token, so it runs from the web UI.

| Action | Command | Class | Needs | What it does |
|---|---|---|---|---|
| `stacks.stack.create` | `darkpanel stacks stack create` | Compensable | `admin` on the host | Records a stack and makes its directories and, for `key` auth, its deploy key. |
| `stacks.stack.edit` | `darkpanel stacks stack edit` | Compensable | `admin` on the host | Changes a stack's repository, branch, files and settings. |
| `stacks.stack.set-secrets` | `darkpanel stacks stack set-secrets` | Compensable | `admin` on the host, with a step-up | Sets and removes a stack's env values and its HTTPS user and token. |
| `stacks.stack.rotate-key` | `darkpanel stacks stack rotate-key` | Compensable | `admin` on the host, with a step-up | Replaces a stack's deploy key, or makes its first. |
| `stacks.stack.delete` | `darkpanel stacks stack delete` | Irreversible | `admin` on the host | Deletes a stack; its volumes and its data are kept unless chosen. |
| `stacks.stack.fetch` | `darkpanel stacks stack fetch` | Read | `operate` on the host | Fetches a stack's branch and keeps its head and the commits waiting to deploy. |
| `stacks.stack.deploy` | `darkpanel stacks stack deploy` | Compensable | `operate` on the host | Deploys a commit of a stack's branch and puts the previous commit back when its containers do not run healthy. |
| `stacks.stack.update` | `darkpanel stacks stack update` | Compensable | `operate` on the host | Pulls the images of a stack's deployed commit and puts the previous images back when its containers do not run healthy. |
| `stacks.stack.trust` | `darkpanel stacks stack trust` | Compensable | `admin` on the host, with a step-up | Turns the untrusted stack policy off for a stack. |
| `stacks.stack.untrust` | `darkpanel stacks stack untrust` | Compensable | `admin` on the host | Turns the untrusted stack policy on again for a stack. |
| `stacks.stack.list` | `darkpanel stacks stack list` | Read | `read` on the host | Lists the host's stacks. It returns no key, token or env value. |
| `stacks.stack.get` | `darkpanel stacks stack get` | Read | `read` on the host | Reads one stack with the commits it is behind, its deploy history, deploy key and env value names. It returns no token or env value. |

## What it changes on the host

- `/var/lib/darkpanel-data/stacks/<name>`, holding the checkout in `repo`, the
  data directory `data` (passed to Compose as `DARKPANEL_STACK_DATA`), the
  `.env` file of mode 600, what deploys moved out of the checkout in
  `replaced` and, while a deploy is planned or its undo is checked before it
  starts, `plan-<id>`. The Compose files in the checkout of an
  untrusted stack are the ones Darkpanel wrote when it checked them.
- The Compose project `<name>`, its containers, networks and volumes.
- The deploy key, the HTTPS token and the env values, sealed in the agent's
  database; the `.env` file is written from them at deploy.

Deleting a stack keeps its volumes, its data directory and what its containers
wrote in the checkout unless chosen.
Uninstall leaves `/var/lib/darkpanel-data` in place and says so.

## When something goes wrong

An untrusted stack whose configuration breaks the policy answers
`stacks.restricted`, naming the file, service and key and never a value, in
one sentence and, for a plan, as one field error each; an admin can trust the
stack to lift it, except for a `build:` section, whose image has to come from a
registry. Each refusal changes nothing.

| Code | What it means |
|---|---|
| `stacks.name_taken` | Another stack, a Compose project recorded on the host, or a container, volume or network with that Compose project label already has the name. A stack's first deploy would remove that project's containers and reuse its volumes, so choose another name. The same answer comes when `/var/lib/darkpanel-data/stacks/<name>` already exists, for example after an uninstall: a new stack never takes over a directory, so move or remove it first ([Bringing a stack back](#bringing-a-stack-back) says how to keep its data). |
| `stacks.url_refused` | The repository is not an `https://` or SSH URL, it carries credentials, or its host is neither a host name nor an IP address in its usual form. |
| `stacks.undo_refused` | The stack was deployed, or its data directory holds files, so its creation is not undone; delete the stack instead. Or the stack reads its repository with the deploy key the change made; rotate the key again instead. Or the stack runs another commit than the update that is undone; deploy the commit you want instead. Or an env value or a setting that changed since moved the path of a service's data, or names another directory while the one of before is gone; see [Undo](#undo). |
| `stacks.ssh_missing` | The stack's repository is an SSH URL and the host has no `/usr/bin/ssh`. Install the distribution's `openssh-client` package. |
| `stacks.restricted` | The stack is untrusted and its Compose files use a key the untrusted stack policy refuses. The refusal names each file or service and key, never a value. Or a file or a link stands where one of its data directories goes; move it away. |
| `docker.compose_unavailable` | A Compose file is not valid YAML; the message names the file and about which line. Or a service of a trusted stack has a `build:` section and its image is not on the host. Or `docker compose config`, `pull` or `up` failed, or resolving the Compose files met one of the [limits](#limits) or was killed, as happens on a host that runs out of memory. The message says which, or how to see why: for a commit that is no longer checked out, in a clone of the repository. For the `up` of such a commit it names a common reason, such as a port that is taken. What Compose printed of any other one can hold env values, so it is not shown: start the commit on another machine to see it. Or somebody other than root could change the host's [Compose plugin](docker.md#the-compose-plugin); the message then ends with the command that puts it right. |
| `docker.compose_config_changed` | An automatic update found that the stack's configuration names another image than a service runs, or another directory or volume than it writes to. Deploy or update the stack yourself; see [Updating](#updating). |
| `docker.registry_refused`, `docker.registry_unreachable` | A registry refused an image of the stack, or gave no answer about it. The message names the registry, the services and what to do; see [Registry sign-ins](docker.md#registry-sign-ins). |
| `stacks.env_unencodable` | An env value holds a single quote, a newline or a NUL byte, or ends in a backslash, so the `.env` file cannot carry it. The refusal names the key, never the value. |
