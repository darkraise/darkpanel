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
| `outOfDate` | array of string | yes |  |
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
| `outOfDate` | array of string | yes |  |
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
| `destinations[].outOfDate` | array of string | yes |  |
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

## backups.destination.test v1

Check from a host that restic reaches a backup destination with its credentials; changes nothing.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/backups.destination.test/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `destination` | string | yes | The destination's id. |
| `hostId` | string | yes | The host restic reaches the destination from. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `detail` | string | no | restic's message when the destination is not reachable, at most 300 bytes. |
| `result` | string | yes | reachable \| unauthorised \| host_key_mismatch \| unreachable. Values: reachable, unauthorised, host_key_mismatch, unreachable. |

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
| `outOfDate` | array of string | yes |  |
| `s3` | object or null | no |  |
| `sftp` | object or null | no |  |

## backups.repo.adopt v1

Hold a recovery kit's password for a host's existing repository once the host opened it; then init with the existing repository.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/backups.repo.adopt/v1/plan` |
| apply | `POST /api/v1/actions/backups.repo.adopt/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `destination` | string | yes |  |
| `hostId` | string | yes |  |
| `password` | string | yes | Secret. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `destination` | string | yes |  |
| `hostId` | string | yes |  |
| `location` | string | yes |  |

## backups.repo.attach v1

Record a repository at a destination on this host, creating it with restic init unless it exists; a step of backups.repo.init.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/backups.repo.attach/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/backups.repo.attach/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `credentialsVersion` | integer | yes |  |
| `destination` | string | yes |  |
| `destinationName` | string | yes |  |
| `existing` | boolean | no |  |
| `location` | string | yes |  |
| `password` | string | yes | Secret. |
| `resticVersion` | string | no |  |
| `secret` | string | yes | Secret. |
| `target` | object | yes |  |
| `target.accessKeyId` | string | no |  |
| `target.basePath` | string | no |  |
| `target.bucket` | string | no |  |
| `target.endpoint` | string | no |  |
| `target.host` | string | no |  |
| `target.keyId` | string | no |  |
| `target.kind` | string | yes | Values: s3, b2, sftp. |
| `target.knownHosts` | string | no |  |
| `target.port` | integer | no |  |
| `target.prefix` | string | no |  |
| `target.region` | string | no |  |
| `target.user` | string | no |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `createdAt` | string (date-time) | yes |  |
| `credentialsVersion` | integer | yes |  |
| `destination` | string | yes |  |
| `destinationName` | string | yes |  |
| `kind` | string | yes |  |
| `location` | string | yes |  |
| `resticVersion` | string | yes |  |

## backups.repo.credentials v1

Replace the destination credentials a repository on this host uses with a newer version; never undone.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/backups.repo.credentials/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/backups.repo.credentials/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `credentialsVersion` | integer | yes |  |
| `destination` | string | yes |  |
| `secret` | string | yes | Secret. |
| `target` | object | yes |  |
| `target.accessKeyId` | string | no |  |
| `target.basePath` | string | no |  |
| `target.bucket` | string | no |  |
| `target.endpoint` | string | no |  |
| `target.host` | string | no |  |
| `target.keyId` | string | no |  |
| `target.kind` | string | yes | Values: s3, b2, sftp. |
| `target.knownHosts` | string | no |  |
| `target.port` | integer | no |  |
| `target.prefix` | string | no |  |
| `target.region` | string | no |  |
| `target.user` | string | no |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `createdAt` | string (date-time) | yes |  |
| `credentialsVersion` | integer | yes |  |
| `destination` | string | yes |  |
| `destinationName` | string | yes |  |
| `kind` | string | yes |  |
| `location` | string | yes |  |
| `resticVersion` | string | yes |  |

## backups.repo.forget v1

Remove Darkpanel's record and secrets of a repository on this host; the repository's data is never deleted.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/backups.repo.forget/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/backups.repo.forget/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `destination` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `createdAt` | string (date-time) | yes |  |
| `credentialsVersion` | integer | yes |  |
| `destination` | string | yes |  |
| `destinationName` | string | yes |  |
| `kind` | string | yes |  |
| `location` | string | yes |  |
| `resticVersion` | string | yes |  |

## backups.repo.init v1

Create a host's backup repository at a destination, or use the one there; the completed change's output is the recovery kit, taken once.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/backups.repo.init/v1/plan` |
| apply | `POST /api/v1/actions/backups.repo.init/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `destination` | string | yes |  |
| `existing` | boolean | no |  |
| `hostId` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `alsoNeeded` | string | yes |  |
| `location` | string | yes |  |
| `password` | string | yes | Secret. |
| `resticVersion` | string | yes |  |
| `restoreCommand` | string | yes |  |

## backups.repo.list v1

List this host's backup repositories; their locations only for an admin of the host.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/backups.repo.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `repos` | array of object | yes |  |
| `repos[].createdAt` | string (date-time) | yes |  |
| `repos[].credentialsVersion` | integer | yes |  |
| `repos[].destination` | string | yes |  |
| `repos[].destinationName` | string | yes |  |
| `repos[].kind` | string | yes |  |
| `repos[].lastCheck` | string (date-time) or null | no |  |
| `repos[].location` | string | no |  |
| `repos[].size` | integer | yes |  |
| `repos[].snapshots` | integer | yes |  |

## backups.repo.reveal v1

Show a repository's recovery kit: its location, password, restic version and restore command.

| Operation | Request |
|---|---|
| reveal | `POST /api/v1/hosts/{host}/actions/backups.repo.reveal/v1/reveal` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `destination` | string | yes |  |

### Output

Returned in the `value` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `alsoNeeded` | string | yes |  |
| `location` | string | yes |  |
| `password` | string | yes | Secret. |
| `resticVersion` | string | yes |  |
| `restoreCommand` | string | yes |  |

## backups.repo.store v1

Hold a host repository's password on the controller once the host accepted it; a step of backups.repo.init only.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/backups.repo.store/v1/plan` |
| apply | `POST /api/v1/actions/backups.repo.store/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `credentialsVersion` | integer | yes |  |
| `destination` | string | yes |  |
| `hostId` | string | yes |  |
| `location` | string | yes |  |
| `password` | string | yes | Secret. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `destination` | string | yes |  |
| `hostId` | string | yes |  |
| `location` | string | yes |  |
| `new` | boolean | yes |  |
