# docker API

Back to the [API reference](README.md).

## docker.compose.down v1

Stop and remove the containers of a Compose project.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.compose.down/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.compose.down/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `profiles` | array of string | no |  |
| `project` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `containers` | array of object | yes |  |
| `containers[].id` | string | yes |  |
| `containers[].name` | string | yes |  |
| `containers[].running` | boolean | yes |  |
| `ended` | array of string | no | Up and restart: a sentence for each container that keeps restarting or has ended within seconds of its start; absent when there is none. |
| `project` | string | yes |  |

## docker.compose.pull v1

Pull the images of a Compose project.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.compose.pull/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.compose.pull/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `profiles` | array of string | no |  |
| `project` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `containers` | array of object | yes |  |
| `containers[].id` | string | yes |  |
| `containers[].name` | string | yes |  |
| `containers[].running` | boolean | yes |  |
| `ended` | array of string | no | Up and restart: a sentence for each container that keeps restarting or has ended within seconds of its start; absent when there is none. |
| `project` | string | yes |  |

## docker.compose.restart v1

Restart the containers of a Compose project.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.compose.restart/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.compose.restart/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `profiles` | array of string | no |  |
| `project` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `containers` | array of object | yes |  |
| `containers[].id` | string | yes |  |
| `containers[].name` | string | yes |  |
| `containers[].running` | boolean | yes |  |
| `ended` | array of string | no | Up and restart: a sentence for each container that keeps restarting or has ended within seconds of its start; absent when there is none. |
| `project` | string | yes |  |

## docker.compose.up v1

Create or recreate the containers of a Compose project.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.compose.up/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.compose.up/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `profiles` | array of string | no |  |
| `project` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `containers` | array of object | yes |  |
| `containers[].id` | string | yes |  |
| `containers[].name` | string | yes |  |
| `containers[].running` | boolean | yes |  |
| `ended` | array of string | no | Up and restart: a sentence for each container that keeps restarting or has ended within seconds of its start; absent when there is none. |
| `project` | string | yes |  |

## docker.compose.update v1

Pull the images of the services of a Compose project that run and recreate the containers whose image changed; when they do not run healthy, the images they ran are put back.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.compose.update/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.compose.update/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `autoDigest` | string | no | Set by an automatic update: the registry digests it updates to, recorded with its attempt. |
| `project` | string | yes | A recorded Compose project. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `changed` | array of string | yes | The services that run another image now. |
| `project` | string | yes |  |
| `services` | array of string | yes | The services the update acted on: those that ran, and the jobs whose end one of them waits for. |

## docker.container.inspect v1

Show a container's configuration and state.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/docker.container.inspect/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `container` | string | yes |  |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `cmd` | array of string | no |  |
| `created` | string (date-time) | yes |  |
| `entrypoint` | array of string | no |  |
| `env` | array of object | yes |  |
| `env[].name` | string | yes |  |
| `env[].value` | string | yes |  |
| `exitCode` | integer | yes |  |
| `finishedAt` | string | no |  |
| `health` | object or null | no |  |
| `id` | string | yes |  |
| `image` | string | yes |  |
| `imageId` | string | yes |  |
| `labels` | map of string | no |  |
| `mounts` | array of object | yes |  |
| `mounts[].destination` | string | yes |  |
| `mounts[].name` | string | no |  |
| `mounts[].rw` | boolean | yes |  |
| `mounts[].source` | string | yes |  |
| `mounts[].type` | string | yes |  |
| `name` | string | yes |  |
| `networkGone` | boolean | no | The container in networkOf no longer exists. This one, running or not, does not start again until it is made anew. |
| `networkLost` | boolean | no | The running container has no network now, because the one in networkOf stopped, started again or was removed since. A restart gives it the network again, unless that one was removed. |
| `networkOf` | string | no | The container whose network this one uses in place of its own: its name, or its short ID when it no longer exists. |
| `networks` | array of object | yes |  |
| `networks[].aliases` | array of string | no |  |
| `networks[].container` | string | yes |  |
| `networks[].endpointId` | string | no |  |
| `networks[].ipv4` | string | no |  |
| `networks[].ipv6` | string | no |  |
| `networks[].network` | string | yes |  |
| `networks[].networkId` | string | yes |  |
| `owner` | string | no |  |
| `ports` | array of object | yes |  |
| `ports[].ip` | string | no |  |
| `ports[].privatePort` | integer | yes |  |
| `ports[].proto` | string | yes |  |
| `ports[].publicPort` | integer | no |  |
| `project` | string | no |  |
| `restartPolicy` | string | no |  |
| `running` | boolean | yes |  |
| `service` | string | no |  |
| `startedAt` | string | no |  |
| `state` | string | yes |  |
| `unpublishedPorts` | array of object | no | Ports that the running container is set up to publish and that Docker does not publish. With no network in networks, the container has lost its own. |
| `unpublishedPorts[].ip` | string | no |  |
| `unpublishedPorts[].privatePort` | integer | yes |  |
| `unpublishedPorts[].proto` | string | yes |  |
| `unpublishedPorts[].publicPort` | integer | no |  |
| `user` | string | no |  |
| `workingDir` | string | no |  |

## docker.container.logs v1

Read the last lines of a container's logs.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/docker.container.logs/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `container` | string | yes |  |
| `since` | string | no |  |
| `tail` | integer | no |  |
| `timestamps` | boolean | no |  |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `lines` | array of object | yes |  |
| `lines[].stream` | string | yes |  |
| `lines[].text` | string | yes |  |

## docker.container.remove v1

Remove a container.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.container.remove/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.container.remove/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `container` | string | yes |  |
| `force` | boolean | no |  |
| `volumes` | boolean | no |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes |  |
| `name` | string | yes |  |

## docker.container.restart v1

Restart a container.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.container.restart/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.container.restart/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `container` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes |  |
| `name` | string | yes |  |
| `running` | boolean | yes |  |

## docker.container.reveal-env v1

Reveal a container's environment values.

| Operation | Request |
|---|---|
| reveal | `POST /api/v1/hosts/{host}/actions/docker.container.reveal-env/v1/reveal` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `container` | string | yes |  |

### Output

Returned in the `value` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `env` | array of object | yes | Secret. |
| `env[].name` | string | yes |  |
| `env[].value` | string | yes |  |

## docker.container.start v1

Start a container.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.container.start/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.container.start/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `container` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes |  |
| `name` | string | yes |  |
| `running` | boolean | yes |  |

## docker.container.stop v1

Stop a container.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.container.stop/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.container.stop/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `container` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes |  |
| `name` | string | yes |  |
| `running` | boolean | yes |  |

## docker.containers

Read docker.containers

| Operation | Request |
|---|---|
| read | `GET /api/v1/hosts/{host}/resources/docker/containers` |

Minimum scope: `read`.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `containers` | array of object | yes |  |
| `containers[].created` | string (date-time) | yes |  |
| `containers[].health` | string | no | What the container's healthcheck says: starting, healthy or unhealthy. Absent without a healthcheck, and while the container does not run. |
| `containers[].id` | string | yes |  |
| `containers[].image` | string | yes |  |
| `containers[].imageId` | string | yes |  |
| `containers[].labels` | map of string | no |  |
| `containers[].name` | string | yes |  |
| `containers[].owner` | string | no |  |
| `containers[].ports` | array of object | yes |  |
| `containers[].ports[].ip` | string | no |  |
| `containers[].ports[].privatePort` | integer | yes |  |
| `containers[].ports[].proto` | string | yes |  |
| `containers[].ports[].publicPort` | integer | no |  |
| `containers[].project` | string | no |  |
| `containers[].service` | string | no |  |
| `containers[].state` | string | yes |  |
| `containers[].status` | string | yes |  |
| `containers[].usage` | object or null | no |  |

## docker.engine

Read docker.engine

| Operation | Request |
|---|---|
| read | `GET /api/v1/hosts/{host}/resources/docker/engine` |

Minimum scope: `read`.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `apiVersion` | string | no |  |
| `arch` | string | no |  |
| `available` | boolean | yes |  |
| `composeIssue` | object or null | no |  |
| `containers` | integer | yes |  |
| `images` | integer | yes |  |
| `os` | string | no |  |
| `reason` | string | no |  |
| `running` | integer | yes |  |
| `version` | string | no |  |

## docker.image.prune v1

Remove the dangling images no container uses.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.image.prune/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.image.prune/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `images` | array of object | yes |  |
| `images[].id` | string | yes |  |
| `images[].size` | integer | yes |  |
| `images[].tags` | array of string | yes |  |
| `reclaimed` | integer | yes |  |

## docker.image.pull v1

Pull an image from its registry.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.image.pull/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.image.pull/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `image` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `digests` | array of string | yes |  |
| `id` | string | yes |  |
| `image` | string | yes |  |

## docker.image.remove v1

Remove an image or one of its tags.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.image.remove/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.image.remove/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `force` | boolean | no |  |
| `image` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `deleted` | array of string | yes |  |
| `untagged` | array of string | yes |  |

## docker.images

Read docker.images

| Operation | Request |
|---|---|
| read | `GET /api/v1/hosts/{host}/resources/docker/images` |

Minimum scope: `read`.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `images` | array of object | yes |  |
| `images[].containers` | array of string | yes |  |
| `images[].created` | string (date-time) | yes |  |
| `images[].dangling` | boolean | yes |  |
| `images[].digests` | array of string | yes |  |
| `images[].id` | string | yes |  |
| `images[].size` | integer | yes |  |
| `images[].tags` | array of string | yes |  |

## docker.images.check v1

Check every image reference the host's containers and Compose projects use against its registry and cache the answers; creates no change.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/docker.images.check/v1/read` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `force` | boolean | no | Ask the registry for every reference now, as Check now does; without it a reference asks at most once a day or when the sign-in to its registry changed, and a rate-limited one waits 6 hours, or 15 minutes when its registry has locked the host out after too many wrong sign-ins. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `checkedAt` | string | yes | When the last check ended; empty before the first. |
| `containers` | array of object | yes | Each container, running or stopped, ordered by name. |
| `containers[].name` | string | yes |  |
| `containers[].project` | string | no | The Compose project the container belongs to. |
| `containers[].ref` | string | yes | The container's image reference; empty when it names its image by ID only, and that ID when Docker cannot read the container. |
| `containers[].status` | string | yes | Whether the container runs the image the registry has for its reference, whatever image the host's tag names now; empty when the last check did not see the reference. Values: , current, update_available, pinned, local, unknown. |
| `containers[].updatable` | boolean | yes | An action can update the container: it belongs to a Compose project its owner updates. A container started outside Compose or by docker compose run is reported only, and so is one of a service whose pull policy is never or build, and one of a service that does not run, which docker.compose.update leaves as it is. |
| `containers[].update` | boolean | yes | The container has an update available. |
| `projects` | array of object | yes | Each recorded Compose project, ordered by name. |
| `projects[].digest` | string | yes | The registry digests of the project's references with an update available, sorted and joined by commas; empty when none. |
| `projects[].lastAttempt` | object or null | yes |  |
| `projects[].owner` | string | yes | The module whose action updates the project. Values: docker, stacks, databases. |
| `projects[].project` | string | yes |  |
| `projects[].target` | string | yes | What the owner's update action names: the project, the stack or the database instance. |
| `projects[].updateAvailable` | boolean | yes | A container of the project runs another image than the registry has for its reference; one that the owner's update leaves as it is does not count. |
| `projects[].updateDue` | boolean | yes | An automatic update is due: the window is open, an update is available that the last automatic attempt was not made for, the project runs, and no change or backup run holds it. An attempt that a registry refused no longer counts once a sign-in was made or accepted after it began. |
| `projects[].windowEnd` | string | yes | The end of that window, on the next day when before the start; empty when off. |
| `projects[].windowOpen` | boolean | yes | The project's automatic update window is open now on the host's clock. |
| `projects[].windowStart` | string | yes | The start of the project's daily automatic update window, HH:MM on the host's clock; empty when off. |
| `references` | array of object | yes | Each image reference the last check found in use, ordered by reference. |
| `references[].checkedAt` | string | yes | When the registry was last asked, or a pinned or local image last checked; empty before the first time. |
| `references[].containers` | array of string | yes | The containers that use the reference. |
| `references[].due` | boolean | no | The time in retryAfter has come by the host's clock: the check that the controller starts within seconds asks about the reference. |
| `references[].localDigest` | string | no | The digest of the image that status describes: of the containers' images, an outdated one first. |
| `references[].projects` | array of string | yes | The Compose projects whose services use the reference. |
| `references[].reason` | string | no | Why the status is unknown. Values: , needs registry sign-in, registry sign-in refused, registry sign-in lacks access, not found, rate limited, unreachable, Docker cannot read the image, Docker cannot read the container. |
| `references[].ref` | string | yes | The reference in Docker's familiar form, with its tag; the image ID for the containers Docker cannot read. |
| `references[].registry` | string | yes | The registry of the reference, as docker.registry.list names it; empty for an image ID. |
| `references[].registryDigest` | string | no | The digest the registry served for the reference. |
| `references[].retryAfter` | string | no | When the reference is asked again ahead of its daily check: after a rate limit, or since the sign-in to its registry changed. |
| `references[].status` | string | yes | update_available when a container of the reference runs another image than the registry has; without a container, when the host's tag names another one. Values: current, update_available, pinned, local, unknown. |
| `refusedSignIns` | array of string | yes | The registries that refuse the sign-in stored on the host, sorted. Nothing uses such a sign-in until its registry takes it again. |
| `retryDue` | boolean | no | The wait of a rate-limited reference is over on the host's clock, or the sign-in to a reference's registry changed, so the next check asks that registry again. |

## docker.images.updates v1

Show the last image update check: each reference's status, digests and users, and each project's and container's update state.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/docker.images.updates/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `checkedAt` | string | yes | When the last check ended; empty before the first. |
| `containers` | array of object | yes | Each container, running or stopped, ordered by name. |
| `containers[].name` | string | yes |  |
| `containers[].project` | string | no | The Compose project the container belongs to. |
| `containers[].ref` | string | yes | The container's image reference; empty when it names its image by ID only, and that ID when Docker cannot read the container. |
| `containers[].status` | string | yes | Whether the container runs the image the registry has for its reference, whatever image the host's tag names now; empty when the last check did not see the reference. Values: , current, update_available, pinned, local, unknown. |
| `containers[].updatable` | boolean | yes | An action can update the container: it belongs to a Compose project its owner updates. A container started outside Compose or by docker compose run is reported only, and so is one of a service whose pull policy is never or build, and one of a service that does not run, which docker.compose.update leaves as it is. |
| `containers[].update` | boolean | yes | The container has an update available. |
| `projects` | array of object | yes | Each recorded Compose project, ordered by name. |
| `projects[].digest` | string | yes | The registry digests of the project's references with an update available, sorted and joined by commas; empty when none. |
| `projects[].lastAttempt` | object or null | yes |  |
| `projects[].owner` | string | yes | The module whose action updates the project. Values: docker, stacks, databases. |
| `projects[].project` | string | yes |  |
| `projects[].target` | string | yes | What the owner's update action names: the project, the stack or the database instance. |
| `projects[].updateAvailable` | boolean | yes | A container of the project runs another image than the registry has for its reference; one that the owner's update leaves as it is does not count. |
| `projects[].updateDue` | boolean | yes | An automatic update is due: the window is open, an update is available that the last automatic attempt was not made for, the project runs, and no change or backup run holds it. An attempt that a registry refused no longer counts once a sign-in was made or accepted after it began. |
| `projects[].windowEnd` | string | yes | The end of that window, on the next day when before the start; empty when off. |
| `projects[].windowOpen` | boolean | yes | The project's automatic update window is open now on the host's clock. |
| `projects[].windowStart` | string | yes | The start of the project's daily automatic update window, HH:MM on the host's clock; empty when off. |
| `references` | array of object | yes | Each image reference the last check found in use, ordered by reference. |
| `references[].checkedAt` | string | yes | When the registry was last asked, or a pinned or local image last checked; empty before the first time. |
| `references[].containers` | array of string | yes | The containers that use the reference. |
| `references[].due` | boolean | no | The time in retryAfter has come by the host's clock: the check that the controller starts within seconds asks about the reference. |
| `references[].localDigest` | string | no | The digest of the image that status describes: of the containers' images, an outdated one first. |
| `references[].projects` | array of string | yes | The Compose projects whose services use the reference. |
| `references[].reason` | string | no | Why the status is unknown. Values: , needs registry sign-in, registry sign-in refused, registry sign-in lacks access, not found, rate limited, unreachable, Docker cannot read the image, Docker cannot read the container. |
| `references[].ref` | string | yes | The reference in Docker's familiar form, with its tag; the image ID for the containers Docker cannot read. |
| `references[].registry` | string | yes | The registry of the reference, as docker.registry.list names it; empty for an image ID. |
| `references[].registryDigest` | string | no | The digest the registry served for the reference. |
| `references[].retryAfter` | string | no | When the reference is asked again ahead of its daily check: after a rate limit, or since the sign-in to its registry changed. |
| `references[].status` | string | yes | update_available when a container of the reference runs another image than the registry has; without a container, when the host's tag names another one. Values: current, update_available, pinned, local, unknown. |
| `refusedSignIns` | array of string | yes | The registries that refuse the sign-in stored on the host, sorted. Nothing uses such a sign-in until its registry takes it again. |
| `retryDue` | boolean | no | The wait of a rate-limited reference is over on the host's clock, or the sign-in to a reference's registry changed, so the next check asks that registry again. |

## docker.network.connect v1

Connect a container to a network.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.network.connect/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.network.connect/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `aliases` | array of string | no |  |
| `container` | string | yes |  |
| `ipv4` | string | no |  |
| `ipv6` | string | no |  |
| `network` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `aliases` | array of string | no |  |
| `container` | string | yes |  |
| `endpointId` | string | no |  |
| `ipv4` | string | no |  |
| `ipv6` | string | no |  |
| `network` | string | yes |  |
| `networkId` | string | yes |  |

## docker.network.create v1

Create a network.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.network.create/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.network.create/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `attachable` | boolean | no |  |
| `driver` | string | no |  |
| `gateway` | string | no |  |
| `internal` | boolean | no |  |
| `ipv6` | boolean | no |  |
| `labels` | map of string | no | Secret. |
| `name` | string | yes |  |
| `subnet` | string | no |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes |  |
| `name` | string | yes |  |

## docker.network.disconnect v1

Disconnect a container from a network.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.network.disconnect/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.network.disconnect/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `container` | string | yes |  |
| `force` | boolean | no |  |
| `network` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `aliases` | array of string | no |  |
| `container` | string | yes |  |
| `endpointId` | string | no |  |
| `ipv4` | string | no |  |
| `ipv6` | string | no |  |
| `network` | string | yes |  |
| `networkId` | string | yes |  |

## docker.network.remove v1

Remove a network.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.network.remove/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.network.remove/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `network` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes |  |
| `name` | string | yes |  |

## docker.networks

Read docker.networks

| Operation | Request |
|---|---|
| read | `GET /api/v1/hosts/{host}/resources/docker/networks` |

Minimum scope: `read`.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `networks` | array of object | yes |  |
| `networks[].containers` | array of string | yes |  |
| `networks[].created` | string (date-time) | yes |  |
| `networks[].driver` | string | yes |  |
| `networks[].id` | string | yes |  |
| `networks[].internal` | boolean | yes |  |
| `networks[].ipv6` | boolean | yes |  |
| `networks[].name` | string | yes |  |
| `networks[].owner` | string | no |  |
| `networks[].scope` | string | yes |  |
| `networks[].subnets` | array of string | yes |  |

## docker.project.autoupdate v1

Set or turn off the daily window in which a Compose project's images are updated automatically when an update is available.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.project.autoupdate/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.project.autoupdate/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `end` | string | no | The end of the daily window, at least one hour after the start; an end before the start is on the next day. |
| `project` | string | yes | A recorded Compose project, or a stack's project. |
| `start` | string | no | The start of the daily window, HH:MM on the host's clock. Leave out start and end to turn automatic updates off. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `end` | string | yes |  |
| `project` | string | yes |  |
| `start` | string | yes |  |

## docker.projects

Read docker.projects

| Operation | Request |
|---|---|
| read | `GET /api/v1/hosts/{host}/resources/docker/projects` |

Minimum scope: `read`.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `projects` | array of object | yes |  |
| `projects[].configHash` | string | yes |  |
| `projects[].containers` | array of string | yes |  |
| `projects[].directory` | string | yes |  |
| `projects[].envFiles` | array of string | yes |  |
| `projects[].files` | array of string | yes |  |
| `projects[].filesIssue` | string | no | Why no Compose action runs the project's files, and what to do; absent when nothing is wrong with them, and for a project of a Git stack or a database. |
| `projects[].firstSeen` | string (date-time) | yes |  |
| `projects[].hashChanged` | boolean | yes |  |
| `projects[].lastChange` | string | no | The id of the change that lastRun is about. |
| `projects[].lastRun` | string (date-time) or null | no |  |
| `projects[].name` | string | yes |  |
| `projects[].profiles` | array of string | yes |  |
| `projects[].running` | integer | yes |  |
| `projects[].unhealthy` | integer | no | How many of the running containers fail their healthcheck. |

## docker.registry.list v1

List the host's sign-ins to container registries, without their passwords. No registry is asked.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/docker.registry.list/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `registries` | array of object | yes | The host's sign-ins, ordered by registry; at most 20. |
| `registries[].registry` | string | yes | The registry as its images name it; docker.io for Docker Hub. |
| `registries[].setAt` | string | yes | When the host was signed in. |
| `registries[].state` | string | yes | accepted: the registry takes the sign-in. unchecked: the registry takes any password or did not say whether it looks at them, so a wrong one shows only at a pull. refused: the registry no longer takes it, and nothing uses it until it does again. unreadable: the agent cannot open the stored password, so nothing uses it. Values: accepted, unchecked, refused, unreadable. |
| `registries[].stateAt` | string | yes | When the registry last said so, or the sign-in was last used with success. |
| `registries[].user` | string | yes |  |

## docker.registry.login v1

Sign the host in to a container registry, or replace its sign-in there. The registry is asked first; then every image pull and update check on the host uses the sign-in.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.registry.login/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.registry.login/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `password` | string | yes | The user's password or token. It is stored sealed, and no read returns it. Secret. |
| `registry` | string | yes | The registry: what stands before the first slash of its images, such as ghcr.io or registry.example.com:5000, and docker.io for Docker Hub. |
| `user` | string | yes | The registry's user. A name holds no colon. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `registry` | string | yes |  |
| `replaced` | boolean | yes | The host had a sign-in to the registry before. |
| `state` | string | yes | accepted: the registry takes the sign-in. unchecked: it takes any password or did not say whether it looks at them, so a wrong one shows only at a pull. Values: accepted, unchecked. |
| `user` | string | yes |  |

## docker.registry.logout v1

Sign the host out of a container registry for good: the stored user and password are deleted. Containers and images stay.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.registry.logout/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.registry.logout/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `registry` | string | yes | The registry of a stored sign-in, as docker.registry.list names it. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `registry` | string | yes |  |
| `user` | string | yes | Whose sign-in was deleted. |

## docker.volume.create v1

Create a volume.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.volume.create/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.volume.create/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `driver` | string | no |  |
| `labels` | map of string | no | Secret. |
| `name` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes |  |
| `name` | string | yes |  |

## docker.volume.remove v1

Remove a volume and the data in it.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/docker.volume.remove/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/docker.volume.remove/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `volume` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes |  |
| `name` | string | yes |  |

## docker.volumes

Read docker.volumes

| Operation | Request |
|---|---|
| read | `GET /api/v1/hosts/{host}/resources/docker/volumes` |

Minimum scope: `read`.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `volumes` | array of object | yes |  |
| `volumes[].containers` | array of string | yes |  |
| `volumes[].created` | string (date-time) | yes |  |
| `volumes[].driver` | string | yes |  |
| `volumes[].labels` | map of string | no |  |
| `volumes[].mountpoint` | string | yes |  |
| `volumes[].name` | string | yes |  |
| `volumes[].owner` | string | no |  |
