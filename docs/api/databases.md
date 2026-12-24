# databases API

Back to the [API reference](README.md).

## databases.database.create v1

Create a database in an instance, closed to every user it is not granted to. It has no undo: databases.database.drop removes it.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/databases.database.create/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/databases.database.create/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `database` | string | yes | The database's name. |
| `name` | string | yes | The instance's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `database` | string | yes |  |
| `name` | string | yes |  |

## databases.database.drop v1

Drop a database of an instance with everything in it.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/databases.database.drop/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/databases.database.drop/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `database` | string | yes | The database's name. |
| `name` | string | yes | The instance's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `database` | string | yes |  |
| `name` | string | yes |  |

## databases.instance.autoupdate v1

Set or turn off the daily window in which a database instance's image is updated automatically.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/databases.instance.autoupdate/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/databases.instance.autoupdate/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `end` | string | no | The end of the daily window, at least one hour after the start; an end before the start is on the next day. |
| `name` | string | yes | The instance's name. |
| `start` | string | no | The start of the daily window, HH:MM on the host's clock. Leave out start and end to turn automatic updates off. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `end` | string | yes |  |
| `name` | string | yes |  |
| `start` | string | yes |  |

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
| `users[].role` | string | no | What sets the user apart: superuser, or temporary for one that a restore made and that the next restore into the instance removes. Absent for an ordinary user. Values: superuser, temporary. |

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
| `composeIssue` | object | no | Why no instance can be created, updated or removed on this host; absent when they can. |
| `composeIssue.command` | string | no | The command that puts it right, for a shell on the host. |
| `composeIssue.reason` | string | yes | What keeps Compose from running as root on this host. |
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
| `offered` | array of object | yes | The engines and majors databases.instance.create accepts, oldest first for each engine. |
| `offered[].engine` | string | yes |  |
| `offered[].major` | string | yes |  |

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

## databases.instance.update v1

Pull a database instance's image and recreate its container from it; when the new container is not healthy, the previous image is restored.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/databases.instance.update/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/databases.instance.update/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `autoDigest` | string | no | Set by an automatic update: the registry digests it updates to, recorded with its attempt. |
| `name` | string | yes | The instance's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `from` | string | yes | The ID of the image the container ran before. |
| `image` | string | yes | The image reference that was pulled, such as postgres:17. |
| `name` | string | yes |  |
| `to` | string | yes | The ID of the image the container runs now; the same as from when the pull brought nothing newer. |

## databases.superuser.reveal v1

Reveal an instance's superuser name and password.

| Operation | Request |
|---|---|
| reveal | `POST /api/v1/hosts/{host}/actions/databases.superuser.reveal/v1/reveal` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | The instance's name. |

### Output

Returned in the `value` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `password` | string | yes | Secret. |
| `user` | string | yes | The engine's superuser: postgres or root. |

## databases.user.create v1

Create a user that owns a database or may only read it; its generated password is in the completed change's output, taken once. The undo drops the user.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/databases.user.create/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/databases.user.create/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `access` | string | yes | owner may read, write and create in the database; read-only may only read it. Values: owner, read-only. |
| `database` | string | yes | The database the user is granted. |
| `name` | string | yes | The instance's name. |
| `user` | string | yes | The new user's name; its password is generated. A MySQL user name is at most 32 characters. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes |  |
| `password` | string | yes | The user's generated password. Secret. |
| `user` | string | yes |  |

## databases.user.drop v1

Drop a user of an instance after taking back its grants. A PostgreSQL user that owns anything, or has rights that Darkpanel did not give it, is refused, and so is a MySQL user with whose rights a view, trigger, routine or event runs.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/databases.user.drop/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/databases.user.drop/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | The instance's name. |
| `user` | string | yes | The user's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes |  |
| `user` | string | yes |  |

## databases.user.reset-password v1

Replace a user's password with a generated one, which is in the completed change's output, taken once. The old password stops working.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/databases.user.reset-password/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/databases.user.reset-password/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | The instance's name. |
| `user` | string | yes | The user's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes |  |
| `password` | string | yes | The user's generated password. Secret. |
| `user` | string | yes |  |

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
