# databases API

Back to the [API reference](README.md).

## databases.instance.create v1

Create a database instance with its first database and owner; the owner's password is in the completed change's output, taken once.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/databases.instance.create/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/databases.instance.create/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `database` | string | yes | The first database. |
| `engine` | string | yes | The database engine. Values: postgres, mysql. |
| `loopbackPort` | integer | no | Publish the instance on this port of 127.0.0.1; not published when omitted. |
| `major` | string | yes | The engine's release series, such as 17 or 8.4. |
| `memoryMiB` | integer | no | The container's memory limit in MiB, 256 to 65536; unlimited when omitted. |
| `name` | string | yes | The instance's name: lower case letters, digits and hyphens. |
| `owner` | string | yes | The user that owns the first database; its password is generated. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `connectionString` | string | yes | How a container on the darkpanel-data network connects as the owner. Secret. |
| `password` | string | yes | The owner's generated password. Secret. |

## databases.instance.get v1

Read a running instance's databases with their sizes, its users with their grants, and the host name and port other containers connect to.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/databases.instance.get/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | The instance's name. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `databases` | array of object | yes |  |
| `databases[].bytes` | integer | yes |  |
| `databases[].name` | string | yes |  |
| `engine` | string | yes |  |
| `host` | string | yes | The instance's host name on the darkpanel-data network. |
| `name` | string | yes |  |
| `port` | integer | yes | The engine's port on that network. |
| `users` | array of object | yes |  |
| `users[].grants` | array of object | yes |  |
| `users[].grants[].access` | string | yes | Values: owner, read-only. |
| `users[].grants[].database` | string | yes |  |
| `users[].name` | string | yes |  |

## databases.instance.list v1

List this host's database instances with their state, size, last dump and update setting, and the data volumes removed instances left behind.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/databases.instance.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `instances` | array of object | yes |  |
| `instances[].createdAt` | string | yes |  |
| `instances[].dataBytes` | integer or null | yes |  |
| `instances[].dataBytesNote` | string | no | Why dataBytes is null. |
| `instances[].engine` | string | yes |  |
| `instances[].health` | string | yes | The healthcheck's result: starting, healthy or unhealthy; empty while the instance is not running. |
| `instances[].image` | string | yes | The image reference the container was made from; empty without a container. |
| `instances[].lastDump` | string | yes | When a backup run last dumped the whole instance; empty for never. |
| `instances[].loopbackPort` | integer | no | The port of 127.0.0.1 the instance is published on. |
| `instances[].major` | string | yes |  |
| `instances[].name` | string | yes |  |
| `instances[].state` | string | yes | The container's state, such as running or exited, or missing without a container. |
| `instances[].update` | object | yes |  |
| `instances[].update.autoUpdateEnd` | string | yes |  |
| `instances[].update.autoUpdateStart` | string | yes | The start of the daily automatic update window, HH:MM on the host's clock; empty when off. |
| `instances[].version` | string | yes | The engine version of the image the container runs; empty when the image names none. |
| `keptVolumes` | array of object | yes | Data volumes whose instance is gone. Each blocks a new instance of its name until databases.volume.delete deletes it. |
| `keptVolumes[].createdAt` | string | yes |  |
| `keptVolumes[].instance` | string | yes | The instance name the volume blocks. |
| `keptVolumes[].name` | string | yes |  |

## databases.instance.remove v1

Remove a database instance: its container, files and record. The data volume is kept unless deleteVolume is set.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/databases.instance.remove/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/databases.instance.remove/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `deleteVolume` | boolean | no | Also delete the data volume and every database in it. The volume is kept when omitted. |
| `name` | string | yes | The instance's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `keptVolume` | string | no | The data volume the removal left in place. |
| `name` | string | yes |  |
| `volumeDeleted` | boolean | yes |  |

## databases.instance.restart v1

Restart a database instance.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/databases.instance.restart/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/databases.instance.restart/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | The instance's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `health` | string | no | The healthcheck's result: healthy, or starting when the instance was still starting when the action stopped waiting. |
| `name` | string | yes |  |
| `state` | string | yes | The container's state, such as running or exited. |

## databases.instance.start v1

Start a database instance.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/databases.instance.start/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/databases.instance.start/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | The instance's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `health` | string | no | The healthcheck's result: healthy, or starting when the instance was still starting when the action stopped waiting. |
| `name` | string | yes |  |
| `state` | string | yes | The container's state, such as running or exited. |

## databases.instance.stop v1

Stop a database instance.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/databases.instance.stop/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/databases.instance.stop/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | The instance's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `health` | string | no | The healthcheck's result: healthy, or starting when the instance was still starting when the action stopped waiting. |
| `name` | string | yes |  |
| `state` | string | yes | The container's state, such as running or exited. |

## databases.volume.delete v1

Delete the data volume a removed database instance left behind, with every database in it.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/databases.volume.delete/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/databases.volume.delete/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `volume` | string | yes | The volume's name, as databases.instance.list gives it under keptVolumes. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `volume` | string | yes |  |
