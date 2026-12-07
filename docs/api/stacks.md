# stacks API

Back to the [API reference](README.md).

## stacks.stack.create v1

Record a stack and create its directories and, for deploy-key auth, its key; nothing is cloned. Installs git when the host has none.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/stacks.stack.create/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/stacks.stack.create/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `auth` | string | no | How the repository is read: none, token (an HTTPS user and token) or key (a deploy key the host generates); none when omitted. Values: none, token, key. |
| `autoDeploy` | boolean | no | Deploy new commits of the branch as they are fetched. |
| `branch` | string | no | The branch to deploy; main when omitted. |
| `composeFiles` | array of string | no | One to four Compose files, relative to the subdirectory; compose.yaml when omitted. |
| `healthWaitMinutes` | integer | no | How long a deploy waits for its containers to be healthy, 1 to 30 minutes; 3 when omitted. |
| `knownHosts` | string | no | The SSH server's known_hosts line; without it the first fetch trusts the key the server shows. |
| `name` | string | yes | The stack's name, which is its Compose project name: lower case letters, digits and hyphens. |
| `pollMinutes` | integer | no | How often the repository is fetched, 5 to 1440 minutes; 15 when omitted. |
| `profiles` | array of string | no | The Compose profiles to turn on. |
| `repository` | string | yes | The repository: https://host/path, ssh://user@host[:port]/path or user@host:path, without credentials. |
| `subdirectory` | string | no | The directory of the repository the Compose files are in; its root when omitted. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `publicKey` | string | no | The deploy key's public half, to add to the repository's deploy keys; empty unless auth is key. |

## stacks.stack.edit v1

Change a stack's repository, branch, files and settings; the next fetch and deploy use them. A new repository, branch, subdirectory or file list clears the stack's trust.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/stacks.stack.edit/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/stacks.stack.edit/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `auth` | string | no | none, token or key. |
| `autoDeploy` | boolean | no | Deploy new commits of the branch as they are fetched. |
| `branch` | string | no | The branch to deploy; changing it clears the stack's trust. |
| `composeFiles` | array of string | no | One to four Compose files; changing them clears the stack's trust. |
| `healthWaitMinutes` | integer | no | How long a deploy waits for its containers, 1 to 30 minutes. |
| `knownHosts` | string | no | The SSH server's known_hosts line; empty trusts the key the server shows on the first fetch. |
| `name` | string | yes | The stack to change. |
| `pollMinutes` | integer | no | How often the repository is fetched, 5 to 1440 minutes. |
| `profiles` | array of string | no | The Compose profiles to turn on. |
| `repository` | string | no | The repository; changing it clears the stack's trust and its HTTPS user and token. |
| `subdirectory` | string | no | The directory of the Compose files; changing it clears the stack's trust. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `cleared` | array of string | yes | What the change took away: trust, credentials. |

## stacks.stack.list v1

List this host's stacks with their repository, branch and settings.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/stacks.stack.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `stacks` | array of object | yes |  |
| `stacks[].auth` | string | yes |  |
| `stacks[].autoDeploy` | boolean | yes |  |
| `stacks[].branch` | string | yes |  |
| `stacks[].composeFiles` | array of string | yes |  |
| `stacks[].createdAt` | string | yes |  |
| `stacks[].healthWaitMinutes` | integer | yes |  |
| `stacks[].hostKey` | string | no | How an SSH repository's host key is trusted: pinned, or on first use. |
| `stacks[].name` | string | yes |  |
| `stacks[].pollMinutes` | integer | yes |  |
| `stacks[].profiles` | array of string | yes |  |
| `stacks[].publicKey` | string | no | The deploy key's public half. |
| `stacks[].repository` | string | yes |  |
| `stacks[].subdirectory` | string | yes |  |
| `stacks[].trusted` | boolean | yes |  |
