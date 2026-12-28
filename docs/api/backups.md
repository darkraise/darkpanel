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
| `cannotForget` | array of string | no | Those of hosts that cannot forget their repository, because they are not enrolled or, by their own word, do not have it now. The next update still sends its credentials to one that says it has the repository again, unless the update names it in withhold. backups.destination.delete takes these hosts in giveUp. |
| `createdAt` | string (date-time) | yes |  |
| `credentialsVersion` | integer | yes |  |
| `credentialsWithheld` | array of string | no | Those of hosts that say they have a repository here but are sent no credentials, because no setup of it by an admin of the fleet stands: the controller knows of none, it was undone, the host was asked to forget the repository since, or an update named the host in withhold. If the host is to back up here, give the controller the password of its recovery kit with backups.repo.adopt: the host keeps its backup plans and is sent the credentials from then on. backups.destination.delete takes these hosts in giveUp. |
| `elsewhere` | array of string | no | Those of hosts that say their repository lies elsewhere than the controller has it: not at this location, as after the controller was restored from a backup older than a move of the destination, or not where an admin set it up. The controller goes by what an admin did. |
| `hosts` | array of string | yes |  |
| `id` | string | yes |  |
| `kind` | string | yes |  |
| `location` | string | yes |  |
| `name` | string | yes |  |
| `newerCredentials` | array of string | no | Those of hosts that say they hold newer credentials than the controller, as after it was restored from a backup. While one of them is enrolled and not in credentialsWithheld, the next update has to bring the current secret, or a new key pair for sftp, or name the host in withhold. |
| `outOfDate` | array of string | yes |  |
| `s3` | object or null | no |  |
| `settingUp` | array of string | no | Hosts with a setup of their repository here, or an adoption of its password, that can still complete. After that they are sent the credentials, unless an update names them in withhold before. A host that is set up here for the first time is not in hosts. |
| `sftp` | object or null | no |  |
| `withoutPassword` | array of string | no | Those of hosts whose repository password the controller does not hold. Once such a host is lost, only its recovery kit opens its backups. |

## backups.destination.delete v1

Delete a backup destination no host repository uses, with the repository passwords still held for it; the confirmation phrase is its name.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/backups.destination.delete/v1/plan` |
| apply | `POST /api/v1/actions/backups.destination.delete/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `giveUp` | array of string | no | Hosts from the destination's cannotForget or credentialsWithheld to give up, by name or id: their repository passwords are deleted too, though they may still need them. |
| `id` | string | yes | The destination's id. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `b2` | object or null | no |  |
| `cannotForget` | array of string | no | Those of hosts that cannot forget their repository, because they are not enrolled or, by their own word, do not have it now. The next update still sends its credentials to one that says it has the repository again, unless the update names it in withhold. backups.destination.delete takes these hosts in giveUp. |
| `createdAt` | string (date-time) | yes |  |
| `credentialsVersion` | integer | yes |  |
| `credentialsWithheld` | array of string | no | Those of hosts that say they have a repository here but are sent no credentials, because no setup of it by an admin of the fleet stands: the controller knows of none, it was undone, the host was asked to forget the repository since, or an update named the host in withhold. If the host is to back up here, give the controller the password of its recovery kit with backups.repo.adopt: the host keeps its backup plans and is sent the credentials from then on. backups.destination.delete takes these hosts in giveUp. |
| `elsewhere` | array of string | no | Those of hosts that say their repository lies elsewhere than the controller has it: not at this location, as after the controller was restored from a backup older than a move of the destination, or not where an admin set it up. The controller goes by what an admin did. |
| `hosts` | array of string | yes |  |
| `id` | string | yes |  |
| `kind` | string | yes |  |
| `location` | string | yes |  |
| `name` | string | yes |  |
| `newerCredentials` | array of string | no | Those of hosts that say they hold newer credentials than the controller, as after it was restored from a backup. While one of them is enrolled and not in credentialsWithheld, the next update has to bring the current secret, or a new key pair for sftp, or name the host in withhold. |
| `outOfDate` | array of string | yes |  |
| `s3` | object or null | no |  |
| `settingUp` | array of string | no | Hosts with a setup of their repository here, or an adoption of its password, that can still complete. After that they are sent the credentials, unless an update names them in withhold before. A host that is set up here for the first time is not in hosts. |
| `sftp` | object or null | no |  |
| `withoutPassword` | array of string | no | Those of hosts whose repository password the controller does not hold. Once such a host is lost, only its recovery kit opens its backups. |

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
| `destinations[].cannotForget` | array of string | no | Those of hosts that cannot forget their repository, because they are not enrolled or, by their own word, do not have it now. The next update still sends its credentials to one that says it has the repository again, unless the update names it in withhold. backups.destination.delete takes these hosts in giveUp. |
| `destinations[].createdAt` | string (date-time) | yes |  |
| `destinations[].credentialsVersion` | integer | yes |  |
| `destinations[].credentialsWithheld` | array of string | no | Those of hosts that say they have a repository here but are sent no credentials, because no setup of it by an admin of the fleet stands: the controller knows of none, it was undone, the host was asked to forget the repository since, or an update named the host in withhold. If the host is to back up here, give the controller the password of its recovery kit with backups.repo.adopt: the host keeps its backup plans and is sent the credentials from then on. backups.destination.delete takes these hosts in giveUp. |
| `destinations[].elsewhere` | array of string | no | Those of hosts that say their repository lies elsewhere than the controller has it: not at this location, as after the controller was restored from a backup older than a move of the destination, or not where an admin set it up. The controller goes by what an admin did. |
| `destinations[].hosts` | array of string | yes |  |
| `destinations[].id` | string | yes |  |
| `destinations[].kind` | string | yes |  |
| `destinations[].location` | string | yes |  |
| `destinations[].name` | string | yes |  |
| `destinations[].newerCredentials` | array of string | no | Those of hosts that say they hold newer credentials than the controller, as after it was restored from a backup. While one of them is enrolled and not in credentialsWithheld, the next update has to bring the current secret, or a new key pair for sftp, or name the host in withhold. |
| `destinations[].outOfDate` | array of string | yes |  |
| `destinations[].s3` | object or null | no |  |
| `destinations[].settingUp` | array of string | no | Hosts with a setup of their repository here, or an adoption of its password, that can still complete. After that they are sent the credentials, unless an update names them in withhold before. A host that is set up here for the first time is not in hosts. |
| `destinations[].sftp` | object or null | no |  |
| `destinations[].withoutPassword` | array of string | no | Those of hosts whose repository password the controller does not hold. Once such a host is lost, only its recovery kit opens its backups. |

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

Check from a host that restic reaches a backup destination; the host is given its credentials for that, and nothing changes.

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

Change a backup destination; omitted secrets are kept, and its location stays while the controller holds the password of a repository there.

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
| `withhold` | array of string | no | Hosts of the destination to send no credentials from this update on, until an admin sets their repository up there again; the host is not asked, and an undo does not change it. For a host that is not to have the new credentials but does not forget its repository, or says that it has none. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `b2` | object or null | no |  |
| `cannotForget` | array of string | no | Those of hosts that cannot forget their repository, because they are not enrolled or, by their own word, do not have it now. The next update still sends its credentials to one that says it has the repository again, unless the update names it in withhold. backups.destination.delete takes these hosts in giveUp. |
| `createdAt` | string (date-time) | yes |  |
| `credentialsVersion` | integer | yes |  |
| `credentialsWithheld` | array of string | no | Those of hosts that say they have a repository here but are sent no credentials, because no setup of it by an admin of the fleet stands: the controller knows of none, it was undone, the host was asked to forget the repository since, or an update named the host in withhold. If the host is to back up here, give the controller the password of its recovery kit with backups.repo.adopt: the host keeps its backup plans and is sent the credentials from then on. backups.destination.delete takes these hosts in giveUp. |
| `elsewhere` | array of string | no | Those of hosts that say their repository lies elsewhere than the controller has it: not at this location, as after the controller was restored from a backup older than a move of the destination, or not where an admin set it up. The controller goes by what an admin did. |
| `hosts` | array of string | yes |  |
| `id` | string | yes |  |
| `kind` | string | yes |  |
| `location` | string | yes |  |
| `name` | string | yes |  |
| `newerCredentials` | array of string | no | Those of hosts that say they hold newer credentials than the controller, as after it was restored from a backup. While one of them is enrolled and not in credentialsWithheld, the next update has to bring the current secret, or a new key pair for sftp, or name the host in withhold. |
| `outOfDate` | array of string | yes |  |
| `s3` | object or null | no |  |
| `settingUp` | array of string | no | Hosts with a setup of their repository here, or an adoption of its password, that can still complete. After that they are sent the credentials, unless an update names them in withhold before. A host that is set up here for the first time is not in hosts. |
| `sftp` | object or null | no |  |
| `withoutPassword` | array of string | no | Those of hosts whose repository password the controller does not hold. Once such a host is lost, only its recovery kit opens its backups. |

## backups.plan.create v1

Create a backup plan: its record, a service that runs it and a timer that starts it.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/backups.plan.create/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/backups.plan.create/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `excludes` | array of string | no | restic exclude patterns, at most 50. |
| `randomDelaySeconds` | integer | no | Delay each run by up to this many seconds, at most 6 hours; when omitted 1 hour, 10 minutes for a schedule of each hour or of several hours of a day, and none for one that runs several times an hour. |
| `repo` | string | yes | The destination id of the host's repository the plan backs up into. |
| `retention` | object | no | Snapshots to keep; daily 7, weekly 4 and monthly 6 when omitted. |
| `retention.daily` | integer | no |  |
| `retention.hourly` | integer | no |  |
| `retention.last` | integer | no |  |
| `retention.monthly` | integer | no |  |
| `retention.weekly` | integer | no |  |
| `retention.yearly` | integer | no |  |
| `schedule` | string | no | A systemd calendar expression; daily when omitted. |
| `slug` | string | yes | The plan's name: lower case letters, digits and hyphens. |
| `sources` | object | yes |  |
| `sources.instances` | array of string | no | Managed database instances; every database of each is dumped. |
| `sources.paths` | array of string | no | Absolute, clean paths on the host. |
| `sources.volumes` | array of object | no | Docker volumes, by name. |
| `sources.volumes[].name` | string | yes |  |
| `sources.volumes[].stopContainers` | boolean | no | Stop the containers that mount the volume while it is read. |
| `timeoutSeconds` | integer | no | How long a run may take, 10 minutes to 24 hours; 6 hours when omitted. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `slug` | string | yes |  |

## backups.plan.delete v1

Delete a backup plan and its units; its snapshots stay in the repository.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/backups.plan.delete/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/backups.plan.delete/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `slug` | string | yes | The plan's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `slug` | string | yes |  |

## backups.plan.disable v1

Stop a backup plan's timer and keep it off at boot.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/backups.plan.disable/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/backups.plan.disable/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `slug` | string | yes | The plan's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `slug` | string | yes |  |

## backups.plan.enable v1

Start a backup plan's timer and start it at boot.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/backups.plan.enable/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/backups.plan.enable/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `slug` | string | yes | The plan's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `slug` | string | yes |  |

## backups.plan.list v1

List this host's backup plans: schedule, next run, last run and whether one runs now.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/backups.plan.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `plans` | array of object | yes |  |
| `plans[].createdAt` | string | yes |  |
| `plans[].enabled` | boolean | yes |  |
| `plans[].excludes` | array of string | yes |  |
| `plans[].lastRunAt` | string | no |  |
| `plans[].lastRunState` | string | no | Values: succeeded, partial, failed, skipped. |
| `plans[].nextRun` | string | no |  |
| `plans[].randomDelaySeconds` | integer | yes |  |
| `plans[].repo` | string | yes |  |
| `plans[].retention` | object | yes |  |
| `plans[].retention.daily` | integer | no |  |
| `plans[].retention.hourly` | integer | no |  |
| `plans[].retention.last` | integer | no |  |
| `plans[].retention.monthly` | integer | no |  |
| `plans[].retention.weekly` | integer | no |  |
| `plans[].retention.yearly` | integer | no |  |
| `plans[].running` | boolean | yes |  |
| `plans[].schedule` | string | yes |  |
| `plans[].scheduleText` | string | yes | The schedule and its random delay in words. |
| `plans[].slug` | string | yes |  |
| `plans[].sources` | object | yes |  |
| `plans[].sources.instances` | array of string | no | Managed database instances; every database of each is dumped. |
| `plans[].sources.paths` | array of string | no | Absolute, clean paths on the host. |
| `plans[].sources.volumes` | array of object | no | Docker volumes, by name. |
| `plans[].sources.volumes[].name` | string | yes |  |
| `plans[].sources.volumes[].stopContainers` | boolean | no | Stop the containers that mount the volume while it is read. |
| `plans[].timeoutSeconds` | integer | yes |  |
| `timeZone` | string | no | The host's time zone, such as Europe/Berlin, in which systemd reads a schedule that names none; left out when it is not known. |

## backups.plan.run v1

Run a backup plan now.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/backups.plan.run/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/backups.plan.run/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `slug` | string | yes | The plan's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `slug` | string | yes |  |

## backups.plan.update v1

Change a backup plan's sources, schedule, retention or limits; what is left out stays as it is.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/backups.plan.update/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/backups.plan.update/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `excludes` | array of string | no | All its restic exclude patterns from now on, at most 50. |
| `randomDelaySeconds` | integer | no | Delay each run by up to this many seconds, at most 6 hours. |
| `repo` | string | no | The destination id of the host's repository the plan backs up into from now on. Its snapshots so far stay in the one before. |
| `retention` | object | no | All the snapshots to keep from now on; a period left out here keeps none. The next run removes what this no longer keeps. |
| `retention.daily` | integer | no |  |
| `retention.hourly` | integer | no |  |
| `retention.last` | integer | no |  |
| `retention.monthly` | integer | no |  |
| `retention.weekly` | integer | no |  |
| `retention.yearly` | integer | no |  |
| `schedule` | string | no | A systemd calendar expression. |
| `slug` | string | yes | The plan to change. |
| `sources` | object | no | All that the plan backs up from now on. The snapshots of what it no longer backs up together stay in the repository. |
| `sources.instances` | array of string | no | Managed database instances; every database of each is dumped. |
| `sources.paths` | array of string | no | Absolute, clean paths on the host. |
| `sources.volumes` | array of object | no | Docker volumes, by name. |
| `sources.volumes[].name` | string | yes |  |
| `sources.volumes[].stopContainers` | boolean | no | Stop the containers that mount the volume while it is read. |
| `timeoutSeconds` | integer | no | How long a run may take, 10 minutes to 24 hours. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `slug` | string | yes |  |

## backups.repo.adopt v1

Hold a recovery kit's password for a host's existing repository once the host opened it, in place of a held one that fails; the host is given the destination's credentials, and one that does not have the repository then needs an init with the existing one.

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
| `location` | string | no |  |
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
| `attachment` | string | yes |  |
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
| `attachment` | string | yes |  |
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
| `attachment` | string | yes |  |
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
| `caution` | string | no | What of the kit only the host vouches for; absent when the controller does. |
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
| `forgotten` | array of string | no | The attachments of the repositories this host gave up, by backups.repo.forget or the undo of a setup. |
| `repos` | array of object | yes |  |
| `repos[].attachment` | string | no | The id of the change that attached the repository. |
| `repos[].createdAt` | string (date-time) | yes |  |
| `repos[].credentialsVersion` | integer | yes |  |
| `repos[].destination` | string | yes |  |
| `repos[].destinationName` | string | yes |  |
| `repos[].kind` | string | yes |  |
| `repos[].lastCheck` | string (date-time) or null | no |  |
| `repos[].location` | string | no |  |
| `repos[].size` | integer | yes | The bytes the whole repository takes at the destination, read at most once a day; 0 until it is read. |
| `repos[].snapshots` | integer | yes | The Darkpanel snapshots in the whole repository after the last run or attach. |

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
| `caution` | string | no | What of the kit only the host vouches for; absent when the controller does. |
| `location` | string | yes |  |
| `password` | string | yes | Secret. |
| `resticVersion` | string | yes |  |
| `restoreCommand` | string | yes |  |
| `target` | object | yes | The destination's settings that are not secret: what it takes to add it again. |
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

## backups.repo.store v1

Keep a host repository's password on the controller, and hold it once the host accepted it; a step of backups.repo.init only.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/backups.repo.store/v1/plan` |
| apply | `POST /api/v1/actions/backups.repo.store/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `attachment` | string | no |  |
| `credentialsVersion` | integer | yes |  |
| `destination` | string | yes |  |
| `hostId` | string | yes |  |
| `keep` | boolean | no |  |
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

## backups.restore.copy v1

Restore a snapshot, or chosen paths of it, into a new directory under /var/lib/darkpanel-data/restores; a database snapshot is restored as its dump file.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/backups.restore.copy/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/backups.restore.copy/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `paths` | array of string | no | The files and directories to restore, absolute; the whole snapshot when empty. |
| `repo` | string | yes | The destination id of the host's repository. |
| `snapshot` | string | yes | The snapshot's id. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `createdAt` | string (date-time) | yes |  |
| `id` | string | yes | The restore's id, which backups.restore.delete asks for as its phrase. |
| `path` | string | yes |  |
| `paths` | array of string | yes | The paths that were chosen; empty for the whole snapshot. |
| `size` | integer | yes | The bytes of the files restored, as restic counted them before the restore. |
| `snapshot` | string | yes |  |

## backups.restore.delete v1

Delete a restored copy and its directory.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/backups.restore.delete/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/backups.restore.delete/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes | The restore's id. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `createdAt` | string (date-time) | yes |  |
| `id` | string | yes | The restore's id, which backups.restore.delete asks for as its phrase. |
| `path` | string | yes |  |
| `paths` | array of string | yes | The paths that were chosen; empty for the whole snapshot. |
| `size` | integer | yes | The bytes of the files restored, as restic counted them before the restore. |
| `snapshot` | string | yes |  |

## backups.restore.inplace v1

Restore a snapshot over what it was taken of: files at their paths, a Docker volume, whose containers are stopped meanwhile, a database of a managed instance, or an instance's users and grants. A snapshot of the targets is taken first. A database's dump can instead be loaded into a new database.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/backups.restore.inplace/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/backups.restore.inplace/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `kind` | string | yes | What the snapshot holds, and so what is overwritten: files at their paths, a Docker volume, a database of a managed instance, or an instance's users and grants (globals). Values: files, volume, database, globals. |
| `newName` | string | no | Kind database: create a database of this name in the instance and load the dump into it, leaving the database it was taken of untouched; restored in place when omitted. An unconfirmed dump needs it, and it may then be the name of the dumped database, which the instance must not have. |
| `paths` | array of string | no | Kind files: the files and directories to restore, absolute; every path of the snapshot when empty. |
| `repo` | string | yes | The destination id of the host's repository. |
| `snapshot` | string | yes | The snapshot's id. |
| `superuser` | boolean | no | Kind database, PostgreSQL only: run the dump with the superuser's rights instead of those of the users who own what it holds. Whoever made the dump or owned something in the database can then take over the whole instance. Needed only for a dump that is refused with backups.superuser_needed. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `kind` | string | yes | Values: files, volume, database, globals. |
| `noGrants` | string | no | Kind database, MySQL only: that no grant is for the database, so that only users with rights on all databases get in, and how to give one; absent when there is one. |
| `preRestoreSnapshot` | string | no | The snapshot taken of the targets before they were overwritten, to restore back from; absent when no target existed and for a database loaded into a new name. |
| `snapshot` | string | yes |  |
| `targets` | array of string | yes | What was overwritten: the paths, the volume's mount point, \<instance\>/\<database\>, or \<instance\> globals. |
| `viewsNotFilled` | array of string | no | Kind database, PostgreSQL only: the materialized views that were restored without their rows, because their query failed. |

## backups.restore.list v1

List the copies restored side by side that are still on this host.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/backups.restore.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `restores` | array of object | yes |  |
| `restores[].createdAt` | string (date-time) | yes |  |
| `restores[].id` | string | yes | The restore's id, which backups.restore.delete asks for as its phrase. |
| `restores[].path` | string | yes |  |
| `restores[].paths` | array of string | yes | The paths that were chosen; empty for the whole snapshot. |
| `restores[].size` | integer | yes | The bytes of the files restored, as restic counted them before the restore. |
| `restores[].snapshot` | string | yes |  |

## backups.run.list v1

List this host's backup runs, oldest first, with each plan's last success.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/backups.run.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `plan` | string | no | Only this plan's runs. |
| `since` | string | no | Only runs recorded after this run id: the cursor of an earlier answer. |
| `state` | string | no | Only runs that ended in this state. Values: succeeded, partial, failed, skipped. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `cursor` | string | yes | The id of the last run recorded; pass it as since to read only newer runs. |
| `module` | string | yes | Values: on, off. |
| `plans` | array of object | yes |  |
| `plans[].created` | string | yes |  |
| `plans[].enabled` | boolean | yes |  |
| `plans[].enabledAt` | string | yes |  |
| `plans[].lastSuccess` | string | yes |  |
| `plans[].nextDue` | string | yes |  |
| `plans[].slug` | string | yes |  |
| `plans[].timeout` | integer | yes |  |
| `runs` | array of object | yes |  |
| `runs[].cause` | string | no | Why the run failed, secrets redacted, at most 300 bytes. What a database engine said, here or in a snapshot's cause, is shown to admins of the host; others read that it refused. |
| `runs[].end` | string | yes |  |
| `runs[].errorCode` | string | no |  |
| `runs[].id` | string | yes |  |
| `runs[].nextDue` | string | no |  |
| `runs[].plan` | string | yes |  |
| `runs[].snapshots` | array of object | yes |  |
| `runs[].snapshots[].bytesAdded` | integer | yes |  |
| `runs[].snapshots[].cause` | string | no |  |
| `runs[].snapshots[].errorCode` | string | no |  |
| `runs[].snapshots[].files` | integer | yes |  |
| `runs[].snapshots[].id` | string | no |  |
| `runs[].snapshots[].incomplete` | boolean | no | restic could not read all of the source, so the snapshot lacks files, or a container used the volume meanwhile. |
| `runs[].snapshots[].kind` | string | yes | Values: files, volume, db. |
| `runs[].snapshots[].source` | string | yes |  |
| `runs[].snapshots[].state` | string | yes | Values: succeeded, partial, failed. |
| `runs[].start` | string | yes |  |
| `runs[].state` | string | yes | Values: succeeded, partial, failed, skipped. |

## backups.schedule.check v1

Check a backup schedule and show its next three runs, before any random delay.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/backups.schedule.check/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `schedule` | string | yes | A systemd calendar expression. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `defaultDelaySeconds` | integer or null | no |  |
| `next` | array of string | yes |  |
| `timeZone` | string | no | The host's time zone, in which systemd reads an expression that names none; left out when it is not known. |

## backups.snapshot.list v1

List a repository's snapshots, newest first, 200 a page.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/backups.snapshot.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `cursor` | string | no | The cursor of the page before; empty for the newest snapshots. |
| `repo` | string | yes | The destination id of the host's repository. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `cursor` | string | no | Pass it to read the next page; absent on the last one. |
| `snapshots` | array of object | yes |  |
| `snapshots[].id` | string | yes |  |
| `snapshots[].incomplete` | boolean | no | restic could not read every file when the snapshot was taken, so it lacks some, or a container used the volume meanwhile. |
| `snapshots[].kind` | string | yes | Values: files, volume, db. |
| `snapshots[].otherHost` | boolean | no | Taken by another host that uses the repository, or by this one before it was enrolled anew. |
| `snapshots[].plan` | string | no |  |
| `snapshots[].preRestoreOf` | string | no |  |
| `snapshots[].size` | integer | yes | The bytes the snapshot holds. |
| `snapshots[].source` | string | yes | What was backed up: paths and volumes, a volume, or instance/database. |
| `snapshots[].superuserNeeded` | string | no | A dump of a PostgreSQL database: what PostgreSQL refused, for want of rights, in the newest restore of it that ran without superuser rights. Filled for admins of the host only. |
| `snapshots[].time` | string (date-time) | yes |  |
| `snapshots[].unconfirmed` | boolean | no | A database dump that no record of this host confirms as complete, such as one from before the host was rebuilt or put back to an older image: it is restored only as a copy or into a new database. |

## backups.snapshot.ls v1

List one directory of a snapshot, 2000 entries a page.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/backups.snapshot.ls/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `cursor` | string | no | The cursor of the page before. |
| `path` | string | no | The directory to list, absolute; / when empty. |
| `repo` | string | yes | The destination id of the host's repository. |
| `snapshot` | string | yes | The snapshot's id. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `cursor` | string | no | Pass it to read the next page; absent on the last one. |
| `entries` | array of object | yes |  |
| `entries[].mtime` | string (date-time) | yes |  |
| `entries[].name` | string | yes |  |
| `entries[].size` | integer | yes |  |
| `entries[].type` | string | yes | file, dir, symlink or another of restic's node types. |
| `path` | string | yes |  |
