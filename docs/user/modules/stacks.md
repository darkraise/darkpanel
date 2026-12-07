# Stacks

The `stacks` module keeps Compose projects that are deployed from a Git
repository. A stack is one Compose project with a checkout of its
repository, a data directory and an `.env` file, all in one directory on the
host. The module is enabled on every host by default and needs Docker Engine
and the Compose plugin: on a host whose Docker Engine does not answer, or
that lacks the plugin, it is unavailable, with the reason "Install Docker to
use stacks".

## Creating a stack

Creating a stack takes:

- **Name:** 1 to 40 lower case letters, digits and hyphens, starting with a
  letter or digit. It is the Compose project name. Names that start with
  `darkpanel` are Darkpanel's own and are refused.
- **Repository:** `https://host/path`, `ssh://user@host[:port]/path` or
  `user@host:path`. A URL that carries a user's password or an HTTPS user,
  and `file:`, `ext::`, `git://` and local paths, are refused.
- **Branch** (optional): `main` when left out.
- **Subdirectory** (optional): the directory of the repository that holds
  the Compose files; its root when left out.
- **Compose files** (optional): one to four paths relative to the
  subdirectory; `compose.yaml` when left out.
- **Profiles** (optional): the Compose profiles to turn on.
- **Auth:** `none`, `token` (an HTTPS user and token) or `key` (a deploy
  key). An SSH repository is read with the deploy key, so it takes `key`;
  `token` takes an `https://` repository.
- **Host key** (optional, SSH only): the server's `known_hosts` line. With
  it the host key is pinned from the first fetch. Without it the first
  fetch accepts the key the server shows, and the plan and the stack say
  "Host key trusted on first use".
- **Poll interval** (optional): 5 minutes to 24 hours; 15 minutes when left
  out.
- **Health wait** (optional): 1 to 30 minutes; 3 minutes when left out.
- **Auto-deploy** (optional): off when left out.

A create takes no secret. It clones nothing: it records the stack and makes,
for a stack named `shop`:

| What | Path |
|---|---|
| The checkout | `/var/lib/darkpanel-data/stacks/shop/repo` |
| The stack's data, mode 0755 | `/var/lib/darkpanel-data/stacks/shop/data` |
| The environment file, mode 0600 | `/var/lib/darkpanel-data/stacks/shop/.env` |

The `.env` file sets `DARKPANEL_STACK_DATA` to the data directory, so a
Compose file mounts one level below it, such as
`${DARKPANEL_STACK_DATA}/db:/var/lib/postgresql`.

For `key` auth the host generates an ed25519 deploy key. The private half is
sealed in the agent's database and never shown. The change's result holds
the public half: add it to the repository's deploy keys. The stack list
shows it again.

On a host without `/usr/bin/git` the create installs the distribution's
`git` package with `apt-get`, and its plan says so.

Uninstalling Darkpanel leaves the stacks' directories in place.

## Changing a stack

An edit changes the fields you give and keeps the others. It takes no
secret, and the next fetch and deploy use the new values.

- A new repository clears the stack's trust and its stored HTTPS user and
  token: both were given for the repository of before.
- A new branch, subdirectory or list of Compose files clears a trusted
  stack's trust.

The plan lists what the change clears. Setting auth to `key` needs a stack
that has a deploy key.

## Undo

The undo of a create removes the stack's record, its deploy key and its
directory while the stack was never deployed and its data directory is
empty. Otherwise it is refused with `stacks.undo_refused`, and the change
stays as it was.

The undo of an edit puts the previous settings back. It does not put back
trust or credentials: an undo that changes the repository, branch,
subdirectory or Compose files clears them as an edit does.

## Refusals

| Code | What it means |
|---|---|
| `stacks.name_taken` | Another stack, a Compose project recorded on the host, or a container, volume or network with that Compose project label already has the name. A stack's first deploy would remove that project's containers and reuse its volumes, so choose another name. The same answer comes when `/var/lib/darkpanel-data/stacks/<name>` already exists, for example after an uninstall: a new stack never takes over a directory, so move or remove it first. |
| `stacks.url_refused` | The repository is not an `https://` or SSH URL, or it carries credentials. |
| `stacks.undo_refused` | The stack was deployed, or its data directory holds files, so its creation is not undone. Delete the stack instead. |

## Actions

| Action | Command | Class | Needs | What it does |
|---|---|---|---|---|
| `stacks.stack.create` | `darkpanel stacks stack create` | Compensable | `admin` on the host | Records a stack and makes its directories and, for `key` auth, its deploy key. |
| `stacks.stack.edit` | `darkpanel stacks stack edit` | Compensable | `admin` on the host | Changes a stack's repository, branch, files and settings. |
| `stacks.stack.list` | `darkpanel stacks stack list` | Read | `read` on the host | Lists the host's stacks. It returns no key, token or env value. |
