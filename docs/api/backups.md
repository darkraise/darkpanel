# backups API

Back to the [API reference](README.md).

## backups.destination.create v1

Add a fleet backup destination: an S3 or B2 bucket, or an SFTP server; its secrets are write-only.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/backups.destination.create/v1/plan` |
| apply | `POST /api/v1/actions/backups.destination.create/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `b2` | object | no | The settings of a b2 destination. |
| `b2.applicationKey` | string | no | The application key; write-only, required on create, and an update keeps a stored one it omits. Secret. |
| `b2.bucket` | string | yes | The bucket: 6 to 50 letters, digits or hyphens. |
| `b2.keyId` | string | yes | The application key's id. |
| `b2.prefix` | string | no | A path inside the bucket; the host repositories lie below it. |
| `b2.region` | string | yes | The bucket's region, such as us-west-004. |
| `kind` | string | yes | The destination kind. Values: s3, b2, sftp. |
| `name` | string | yes | The name: 1 to 48 letters, digits, spaces, dots, underscores or hyphens, starting with a letter or digit. |
| `s3` | object | no | The settings of an s3 destination. |
| `s3.accessKeyId` | string | yes | The access key id. |
| `s3.bucket` | string | yes | The bucket: 3 to 63 lower case letters, digits, dots or hyphens. |
| `s3.endpoint` | string | yes | The S3 endpoint, an https URL of a host and optional port. |
| `s3.prefix` | string | no | A path inside the bucket; the host repositories lie below it. |
| `s3.region` | string | no | The bucket's region, when the provider needs one. |
| `s3.secretKey` | string | no | The secret access key; write-only, required on create, and an update keeps a stored one it omits. Secret. |
| `sftp` | object | no | The settings of an sftp destination. |
| `sftp.basePath` | string | yes | An absolute, clean path; the host repositories lie below it. |
| `sftp.host` | string | yes | The server's host name or IP address. |
| `sftp.knownHosts` | string | yes | The server's known_hosts line, naming the host (as [host]:port off port 22). |
| `sftp.port` | integer | no | The SSH port; 22 when omitted. |
| `sftp.user` | string | yes | The user to sign in as. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `b2` | object or null | no |  |
| `createdAt` | string (date-time) | yes |  |
| `credentialsVersion` | integer | yes |  |
| `hosts` | array of string | yes |  |
| `id` | string | yes |  |
| `kind` | string | yes |  |
| `location` | string | yes |  |
| `name` | string | yes |  |
| `s3` | object or null | no |  |
| `sftp` | object or null | no |  |

## backups.destination.delete v1

Delete a backup destination no host repository uses; the confirmation phrase is its name.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/backups.destination.delete/v1/plan` |
| apply | `POST /api/v1/actions/backups.destination.delete/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes | The destination's id. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `b2` | object or null | no |  |
| `createdAt` | string (date-time) | yes |  |
| `credentialsVersion` | integer | yes |  |
| `hosts` | array of string | yes |  |
| `id` | string | yes |  |
| `kind` | string | yes |  |
| `location` | string | yes |  |
| `name` | string | yes |  |
| `s3` | object or null | no |  |
| `sftp` | object or null | no |  |

## backups.destination.list v1

List the backup destinations with their locations and the hosts using them; secrets are never returned.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/backups.destination.list/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `destinations` | array of object | yes |  |
| `destinations[].b2` | object or null | no |  |
| `destinations[].createdAt` | string (date-time) | yes |  |
| `destinations[].credentialsVersion` | integer | yes |  |
| `destinations[].hosts` | array of string | yes |  |
| `destinations[].id` | string | yes |  |
| `destinations[].kind` | string | yes |  |
| `destinations[].location` | string | yes |  |
| `destinations[].name` | string | yes |  |
| `destinations[].s3` | object or null | no |  |
| `destinations[].sftp` | object or null | no |  |

## backups.destination.names v1

List the backup destinations' ids, names and kinds, for an admin of any host to pick one.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/backups.destination.names/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `destinations` | array of object | yes |  |
| `destinations[].credentialsVersion` | integer | yes |  |
| `destinations[].id` | string | yes |  |
| `destinations[].kind` | string | yes |  |
| `destinations[].name` | string | yes |  |

## backups.destination.update v1

Change a backup destination; omitted secrets are kept, and its location stays while a host repository uses it.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/backups.destination.update/v1/plan` |
| apply | `POST /api/v1/actions/backups.destination.update/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `b2` | object | no | The settings of a b2 destination. |
| `b2.applicationKey` | string | no | The application key; write-only, required on create, and an update keeps a stored one it omits. Secret. |
| `b2.bucket` | string | yes | The bucket: 6 to 50 letters, digits or hyphens. |
| `b2.keyId` | string | yes | The application key's id. |
| `b2.prefix` | string | no | A path inside the bucket; the host repositories lie below it. |
| `b2.region` | string | yes | The bucket's region, such as us-west-004. |
| `id` | string | yes | The destination's id. |
| `kind` | string | yes | The destination kind. Values: s3, b2, sftp. |
| `name` | string | yes | The name, as backups.destination.create takes it. |
| `newKeyPair` | boolean | no | Make a new key pair for an sftp destination; its public key replaces the old one on the server. |
| `s3` | object | no | The settings of an s3 destination. |
| `s3.accessKeyId` | string | yes | The access key id. |
| `s3.bucket` | string | yes | The bucket: 3 to 63 lower case letters, digits, dots or hyphens. |
| `s3.endpoint` | string | yes | The S3 endpoint, an https URL of a host and optional port. |
| `s3.prefix` | string | no | A path inside the bucket; the host repositories lie below it. |
| `s3.region` | string | no | The bucket's region, when the provider needs one. |
| `s3.secretKey` | string | no | The secret access key; write-only, required on create, and an update keeps a stored one it omits. Secret. |
| `sftp` | object | no | The settings of an sftp destination. |
| `sftp.basePath` | string | yes | An absolute, clean path; the host repositories lie below it. |
| `sftp.host` | string | yes | The server's host name or IP address. |
| `sftp.knownHosts` | string | yes | The server's known_hosts line, naming the host (as [host]:port off port 22). |
| `sftp.port` | integer | no | The SSH port; 22 when omitted. |
| `sftp.user` | string | yes | The user to sign in as. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `b2` | object or null | no |  |
| `createdAt` | string (date-time) | yes |  |
| `credentialsVersion` | integer | yes |  |
| `hosts` | array of string | yes |  |
| `id` | string | yes |  |
| `kind` | string | yes |  |
| `location` | string | yes |  |
| `name` | string | yes |  |
| `s3` | object or null | no |  |
| `sftp` | object or null | no |  |
