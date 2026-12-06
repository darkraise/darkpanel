# Backups

The `backups` module manages restic backups of the fleet's hosts at
fleet-wide destinations. An admin defines each destination
once on the controller; its credentials are sealed in the controller's
database and never shown again. The module is enabled on every host by
default and does nothing until an admin adds a destination.

## Destinations

A destination is where the hosts' repositories live. It is one of three
kinds:

| Kind | Settings | Secret |
|---|---|---|
| `s3` | An `https://` endpoint, a bucket, an optional prefix and region, and an access key id | The secret access key |
| `b2` | A Backblaze B2 bucket, an optional prefix, the bucket's region (such as `us-west-004`) and an application key id | The application key |
| `sftp` | A host name or IP address, a port (22 by default), a user, an absolute base path and the server's `known_hosts` line | An ed25519 key pair Darkpanel makes |

B2 runs through Backblaze's S3-compatible endpoint of the bucket's region.
For an `sftp` destination, Darkpanel answers the public key to add to the
server's `authorized_keys`; an update with `newKeyPair` makes a new pair.
The `known_hosts` line must name the destination's host, as `[host]:port`
off port 22.

Secrets are write-only: no read or answer holds them, and an update that
leaves a secret out keeps the stored one. Every update raises the
destination's credentials version.

While a host repository uses a destination, its kind, endpoint, bucket,
prefix, region, host, port and base path stay as they are, and it cannot be
deleted; its credentials stay editable.

## Actions

| Name | Kind | Minimum scope | What it does |
|---|---|---|---|
| `backups.destination.create` | Compensable | `admin` on every host | Adds a destination. The undo deletes it. |
| `backups.destination.update` | Compensable | `admin` on every host | Changes a destination. The undo restores the previous settings and secrets as a new credentials version. |
| `backups.destination.delete` | Irreversible | `admin` on every host | Deletes a destination no host repository uses. The confirmation phrase is its name. |
| `backups.destination.list` | Read | `admin` on every host | Lists the destinations with their locations and the hosts using them. |
| `backups.destination.names` | Read | `admin` on any host | Lists each destination's id, name, kind and credentials version, so a host admin can pick one. |

Destination changes run on the controller. A later destination change ends
the undo of an earlier one.
