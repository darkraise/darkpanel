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
