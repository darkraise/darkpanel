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
| `autoDeploy` | boolean | no | Deploy new commits of the branch as they are fetched, once a person has tried a first deploy. |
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

## stacks.stack.delete v1

Delete a stack: its containers, checkout, .env file, deploy key and record. Volumes and what its containers wrote in its directory are kept unless chosen.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/stacks.stack.delete/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/stacks.stack.delete/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `deleteData` | boolean | no | Delete the stack's data: its data directory, and what else is in the stack's directory, such as what its containers wrote in the checkout. |
| `deleteVolumes` | boolean | no | Delete the volumes of the stack's Compose project. |
| `name` | string | yes | The stack to delete. |
| `removeContainers` | boolean | no | Stop and remove the stack's containers and networks; true when omitted. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `containersRemoved` | integer | yes |  |
| `keptPaths` | array of string | yes | What is still in the stack's directory on the host: its data directory, its checkout when a container or somebody on the host wrote in it, and what Darkpanel did not put there. |
| `keptVolumes` | array of string | yes | The volumes of the stack's Compose project that are still on the host. |
| `name` | string | yes |  |
| `volumesDeleted` | array of string | yes |  |

## stacks.stack.deploy v1

Deploy a commit of a stack's branch: check it out, pull its images and recreate its containers; when they do not run healthy, the previous commit and images are put back.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/stacks.stack.deploy/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/stacks.stack.deploy/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `commit` | string | yes | The full hash of the commit to deploy, such as the branch head the last fetch found. |
| `name` | string | yes | The stack to deploy. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `from` | string | yes | The commit the stack ran before, empty for its first deploy. |
| `name` | string | yes |  |
| `replaced` | string | no | The directory that holds what the deploy moved out of the way in the checkout, when there was anything. |
| `to` | string | yes | The commit the stack runs now. |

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
| `autoDeploy` | boolean | no | Deploy new commits of the branch as they are fetched, once a person has tried a first deploy. |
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

## stacks.stack.fetch v1

Fetch a stack's branch and cache its head and the commits after the deployed one; the checkout is left as it is.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/stacks.stack.fetch/v1/read` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | The stack's name. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `commits` | array of object | yes | Up to 50 commits after the deployed commit, newest first; none before the first deploy. |
| `commits[].author` | string | yes |  |
| `commits[].date` | string | yes |  |
| `commits[].hash` | string | yes |  |
| `commits[].subject` | string | yes |  |
| `deployed` | string | yes | The deployed commit, empty before the first deploy. |
| `fetchedAt` | string | yes | When the last fetch ran, success or not; empty before the first. |
| `head` | string | yes | The branch head at the last fetch that succeeded. |
| `hostKeyFingerprint` | string | no | The SHA256 fingerprint of the SSH server key the stack checks: the pasted one, or the one trusted on first use. |
| `name` | string | yes |  |
| `result` | string | yes | How the last fetch ended. Values: , ok, auth_failed, host_key_mismatch, timeout, unreachable. |

## stacks.stack.get v1

Read one stack: what the list shows, the commits it is behind, its last 20 deploys, its deploy key's public half, its host key fingerprint and the names of its env values.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/stacks.stack.get/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | The stack. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `auth` | string | yes |  |
| `auto` | object or null | yes |  |
| `autoDeploy` | boolean | yes |  |
| `autoDue` | boolean | yes | The branch head waits for an automatic deploy: auto-deploy is on, a person has tried a first deploy, and the head is new since the last automatic deploy and the last deploy by a person. When the plan of its automatic deploy was cut short, as by a time limit, it waits once more from the next fetch on, and when a registry refused the deploy, once a sign-in was made or accepted after it began. |
| `behind` | integer or null | yes |  |
| `branch` | string | yes |  |
| `commits` | array of object | yes | The commits behind counts, newest first, from the last fetch; at most 50, and empty when behind is null or 0. |
| `commits[].author` | string | yes |  |
| `commits[].date` | string | yes |  |
| `commits[].hash` | string | yes |  |
| `commits[].subject` | string | yes |  |
| `composeFiles` | array of string | yes |  |
| `containers` | integer or null | yes |  |
| `createdAt` | string | yes |  |
| `credentials` | boolean | yes | An HTTPS user and token are stored. |
| `deployed` | string | yes | The commit the stack runs, empty before its first deploy. |
| `deployedAt` | string | yes | When the stack started running that commit. |
| `deploys` | array of object | yes | The last 20 deploys, newest first. |
| `deploys[].actor` | string | yes |  |
| `deploys[].at` | string | yes |  |
| `deploys[].changeId` | string | yes |  |
| `deploys[].from` | string | yes | The commit before, empty for a first deploy. |
| `deploys[].result` | string | yes | Values: succeeded, failed, undone. |
| `deploys[].to` | string | yes |  |
| `envNames` | array of string | yes | The names of the stack's env values. |
| `fetchResult` | string | yes | Values: , ok, auth_failed, host_key_mismatch, timeout, unreachable. |
| `fetchedAt` | string | yes | When the last fetch ran, empty before the first. |
| `head` | string | yes | The branch head at the last fetch that succeeded, empty before the first. |
| `healthWaitMinutes` | integer | yes |  |
| `hostKey` | string | no | How an SSH repository's host key is trusted: pinned, or on first use. |
| `hostKeyFingerprint` | string | no | The SHA256 fingerprint of the SSH server key the stack checks. |
| `name` | string | yes |  |
| `pollMinutes` | integer | yes |  |
| `profiles` | array of string | yes |  |
| `publicKey` | string | no | The deploy key's public half. |
| `repository` | string | yes |  |
| `running` | integer or null | yes |  |
| `subdirectory` | string | yes |  |
| `trusted` | boolean | yes | The untrusted stack policy is off for the stack: its containers can hold root on the host. |

## stacks.stack.list v1

List this host's stacks: repository, branch, deployed commit, commits behind, trust, running containers, the last fetch and the last automatic deploy.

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
| `composeIssue` | object | no | Why no stack can be deployed or updated on this host; absent when they can. |
| `composeIssue.command` | string | no | The command that puts it right, for a shell on the host. |
| `composeIssue.reason` | string | yes | What keeps Compose from running as root on this host. |
| `stacks` | array of object | yes |  |
| `stacks[].auth` | string | yes |  |
| `stacks[].auto` | object or null | yes |  |
| `stacks[].autoDeploy` | boolean | yes |  |
| `stacks[].autoDue` | boolean | yes | The branch head waits for an automatic deploy: auto-deploy is on, a person has tried a first deploy, and the head is new since the last automatic deploy and the last deploy by a person. When the plan of its automatic deploy was cut short, as by a time limit, it waits once more from the next fetch on, and when a registry refused the deploy, once a sign-in was made or accepted after it began. |
| `stacks[].behind` | integer or null | yes |  |
| `stacks[].branch` | string | yes |  |
| `stacks[].composeFiles` | array of string | yes |  |
| `stacks[].containers` | integer or null | yes |  |
| `stacks[].createdAt` | string | yes |  |
| `stacks[].deployed` | string | yes | The commit the stack runs, empty before its first deploy. |
| `stacks[].deployedAt` | string | yes | When the stack started running that commit. |
| `stacks[].fetchResult` | string | yes | Values: , ok, auth_failed, host_key_mismatch, timeout, unreachable. |
| `stacks[].fetchedAt` | string | yes | When the last fetch ran, empty before the first. |
| `stacks[].head` | string | yes | The branch head at the last fetch that succeeded, empty before the first. |
| `stacks[].healthWaitMinutes` | integer | yes |  |
| `stacks[].hostKey` | string | no | How an SSH repository's host key is trusted: pinned, or on first use. |
| `stacks[].name` | string | yes |  |
| `stacks[].pollMinutes` | integer | yes |  |
| `stacks[].profiles` | array of string | yes |  |
| `stacks[].repository` | string | yes |  |
| `stacks[].running` | integer or null | yes |  |
| `stacks[].subdirectory` | string | yes |  |
| `stacks[].trusted` | boolean | yes | The untrusted stack policy is off for the stack: its containers can hold root on the host. |

## stacks.stack.rotate-key v1

Replace a stack's deploy key with a new one, or make its first; the public half goes to the repository's deploy keys.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/stacks.stack.rotate-key/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/stacks.stack.rotate-key/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | The stack. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `publicKey` | string | yes | The new deploy key's public half, to add to the repository's deploy keys. |

## stacks.stack.set-secrets v1

Set or remove a stack's env values and its HTTPS user and token. They are stored sealed and written to the stack's .env file; no read returns them.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/stacks.stack.set-secrets/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/stacks.stack.set-secrets/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `clearHttps` | boolean | no | Remove the stored HTTPS user and token. |
| `env` | map of string | no | Env values to set, by name: letters, digits and underscores, not starting with DARKPANEL_. The stack's other values are kept. A value holds no single quote, newline or NUL byte and ends in no backslash. Secret. |
| `httpsToken` | string | no | The token an HTTPS repository is read with; given with httpsUser. Secret. |
| `httpsUser` | string | no | The user an HTTPS repository is read as; given with httpsToken. Secret. |
| `name` | string | yes | The stack. |
| `removeEnv` | array of string | no | Names of env values to remove. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `credentials` | boolean | yes | Whether the stack holds an HTTPS user and token. |
| `envNames` | array of string | yes | The names of the stack's env values. |

## stacks.stack.trust v1

Trust a stack with root: its deploys and updates no longer check the untrusted stack policy, so its containers can hold root on the host.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/stacks.stack.trust/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/stacks.stack.trust/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | The stack. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes |  |
| `trusted` | boolean | yes |  |

## stacks.stack.untrust v1

Stop trusting a stack: its next deploy or update checks the untrusted stack policy again.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/stacks.stack.untrust/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/stacks.stack.untrust/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | The stack. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes |  |
| `trusted` | boolean | yes |  |

## stacks.stack.update v1

Pull the images of a stack's deployed commit and recreate the containers whose image changed; when they do not run healthy, the images they ran are put back.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/stacks.stack.update/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/stacks.stack.update/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `autoDigest` | string | no | Set by an automatic update: the registry digests it updates to, recorded with its attempt. |
| `name` | string | yes | The stack whose images to pull. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `changed` | array of string | yes | The services that run another image now. |
| `commit` | string | yes | The deployed commit, which the update leaves as it is. |
| `name` | string | yes |  |
