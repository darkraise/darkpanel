# headscale API

Back to the [API reference](README.md).

## headscale.apikey.renew v1

Make another API key for Darkpanel at the Headscale server of this host when the present one ends soon or is refused.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.apikey.renew/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.apikey.renew/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `force` | boolean | no | Renew a key that is accepted and has more than 30 days left too. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `expires` | string (date-time) | yes | When the key that Darkpanel holds now expires. |
| `renewed` | boolean | yes | Whether there is a new key; false when the one before was still good. |

## headscale.data.delete v1

Delete the data that a removed Headscale server left on this host.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.data.delete/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.data.delete/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `volume` | string | yes | The volume that is gone. |

## headscale.host.join v1

Sign a host of the fleet in to a Headscale server with a key that works once.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/headscale.host.join/v1/plan` |
| apply | `POST /api/v1/actions/headscale.host.join/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostId` | string | yes | Id of the host to sign in. |
| `install` | boolean | no | Install Tailscale first. |
| `serverHostId` | string | yes | Id of the host that runs the server. |
| `tags` | array of string | yes | The tags it gets, each tag:\<name\> and in the policy's tagOwners. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `addresses` | array of string | yes | Its addresses in the network, IPv4 first. |
| `dnsName` | string | yes | The host's name in the network. |

## headscale.host.list v1

Show where each enrolled host stands towards the Headscale server of a host, and what to know before it joins or leaves.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/headscale.host.list/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostId` | string | yes | Id of the host that runs the server. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `hosts` | array of object | yes | The enrolled hosts by name. |
| `hosts[].hostId` | string | yes | Id of the host. |
| `hosts[].name` | string | yes | The host's name. |
| `hosts[].node` | string | yes | Its device's id at this server; empty when it has not joined. |
| `hosts[].notes` | array of string | yes | What to know before it joins or leaves. ssh: Tailscale SSH is on, so the server's policy decides who gets a shell; controller: the controller runs there; serverHost: the server itself runs there; client: its Tailscale is older than 1.104 and loses its addresses when it restarts while the server is down; expired: its sign-in at another server ended and could still be renewed there, until it joins; agentOverTailnet: its agent last reached the controller through this network. |
| `hosts[].server` | string | yes | The control server it is signed in to, or was when its sign-in ended there; empty when it is logged out or was not asked. |
| `hosts[].state` | string | yes | joined: it is in this network; ready: it can join; missing: Tailscale is not installed; elsewhere: it is signed in to another server, or to an earlier one of this name; starting: Tailscale is still starting; old: its agent does not know the module; off: the Tailscale module is turned off there. Values: joined, ready, missing, elsewhere, starting, offline, old, off. |
| `unread` | string | yes | Why the server's devices could not be listed, empty when they could. Until then no host has its device's id here, and one that does not answer may lack the note agentOverTailnet. |

## headscale.key.create v1

Create a key that signs a device in, for a user or with tags. The key is in the completed change's output, taken once.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.key.create/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.key.create/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `ephemeral` | boolean | no | Remove a device that signed in with it once it has been offline for 30 minutes. |
| `expiresInSeconds` | integer | yes | How long it works: 5 minutes to 90 days. |
| `forHost` | string | no | Id of the host of the fleet that signs in with it, so that keys for several hosts can be made side by side. |
| `reusable` | boolean | no | Let it work more than once. |
| `tags` | array of string | no | The tags of the devices it signs in, each tag:\<name\> and in the policy's tagOwners. Give these or a user. |
| `user` | string | no | The name of the user whose devices it signs in. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `createdAt` | string (date-time) | yes | When it was made. |
| `ephemeral` | boolean | yes | Whether a device that signed in with it is removed when it goes offline. |
| `expires` | string (date-time) | yes | When it stops working. |
| `id` | string | yes | The key's id. |
| `key` | string | yes | The key itself, which is told this once. Secret. |
| `prefix` | string | yes | Its first characters. |
| `reusable` | boolean | yes | Whether it works more than once. |
| `tags` | array of string | yes | The tags of the devices it signs in; empty for a key of a user. |
| `used` | boolean | yes | Whether a device has signed in with it. |
| `user` | string | yes | The name of the user whose devices it signs in; empty for a key with tags. |

## headscale.key.list v1

List the keys that sign devices in, without what they are.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/headscale.key.list/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `keys` | array of object | yes | The keys, the newest first. |
| `keys[].createdAt` | string (date-time) | yes | When it was made. |
| `keys[].ephemeral` | boolean | yes | Whether a device that signed in with it is removed when it goes offline. |
| `keys[].expires` | string (date-time) | yes | When it stops working. |
| `keys[].id` | string | yes | The key's id. |
| `keys[].prefix` | string | yes | Its first characters. |
| `keys[].reusable` | boolean | yes | Whether it works more than once. |
| `keys[].tags` | array of string | yes | The tags of the devices it signs in; empty for a key of a user. |
| `keys[].used` | boolean | yes | Whether a device has signed in with it. |
| `keys[].user` | string | yes | The name of the user whose devices it signs in; empty for a key with tags. |
| `truncated` | boolean | yes | Whether there are more than the 1,000 listed. |

## headscale.key.revoke v1

Revoke a key. Devices that signed in with it stay.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.key.revoke/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.key.revoke/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `key` | string | yes | The key's id. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes | The id of the key, which the server no longer knows. |

## headscale.node.delete v1

Delete a device, which signs it out and forgets its name and addresses.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.node.delete/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.node.delete/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `node` | string | yes | The device's id. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `addresses` | array of string | yes | Its addresses in the network, IPv4 first. |
| `createdAt` | string (date-time) | yes | When it first signed in. |
| `exitNode` | object | yes | Whether other devices may reach the internet through it. |
| `exitNode.approved` | boolean | yes | Whether an admin allowed it. |
| `exitNode.offered` | boolean | yes | Whether the device offers it. |
| `expires` | string (date-time) or null | yes |  |
| `hostname` | string | yes | The name it gives itself. |
| `id` | string | yes | The device's id. |
| `lastSeen` | string (date-time) or null | yes |  |
| `name` | string | yes | Its name in the network. |
| `nodeKey` | string | yes | Its public key, which changes when it signs in again. |
| `online` | boolean | yes | Whether it is connected to the server. |
| `routes` | array of object | yes | The networks it offers a way to or is allowed to, without the internet as a whole. |
| `routes[].approved` | boolean | yes | Whether an admin allowed it. |
| `routes[].prefix` | string | yes | The network, such as 10.0.0.0/24. |
| `routes[].serving` | boolean | yes | Whether other devices use this device for it now. |
| `tags` | array of string | yes | Its tags; empty for a device that belongs to a user. |
| `user` | string | yes | The name of the user it belongs to; empty for a device with tags. |

## headscale.node.expire v1

Sign a device out at once. The undo lets it back in by itself, or once Tailscale restarts on it.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.node.expire/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.node.expire/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `node` | string | yes | The device's id. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `addresses` | array of string | yes | Its addresses in the network, IPv4 first. |
| `createdAt` | string (date-time) | yes | When it first signed in. |
| `exitNode` | object | yes | Whether other devices may reach the internet through it. |
| `exitNode.approved` | boolean | yes | Whether an admin allowed it. |
| `exitNode.offered` | boolean | yes | Whether the device offers it. |
| `expires` | string (date-time) or null | yes |  |
| `hostname` | string | yes | The name it gives itself. |
| `id` | string | yes | The device's id. |
| `lastSeen` | string (date-time) or null | yes |  |
| `name` | string | yes | Its name in the network. |
| `nodeKey` | string | yes | Its public key, which changes when it signs in again. |
| `online` | boolean | yes | Whether it is connected to the server. |
| `routes` | array of object | yes | The networks it offers a way to or is allowed to, without the internet as a whole. |
| `routes[].approved` | boolean | yes | Whether an admin allowed it. |
| `routes[].prefix` | string | yes | The network, such as 10.0.0.0/24. |
| `routes[].serving` | boolean | yes | Whether other devices use this device for it now. |
| `tags` | array of string | yes | Its tags; empty for a device that belongs to a user. |
| `user` | string | yes | The name of the user it belongs to; empty for a device with tags. |

## headscale.node.list v1

List the devices in the network of this host's Headscale server.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/headscale.node.list/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `nodes` | array of object | yes | The devices by name. |
| `nodes[].addresses` | array of string | yes | Its addresses in the network, IPv4 first. |
| `nodes[].createdAt` | string (date-time) | yes | When it first signed in. |
| `nodes[].exitNode` | object | yes | Whether other devices may reach the internet through it. |
| `nodes[].exitNode.approved` | boolean | yes | Whether an admin allowed it. |
| `nodes[].exitNode.offered` | boolean | yes | Whether the device offers it. |
| `nodes[].expires` | string (date-time) or null | yes |  |
| `nodes[].hostname` | string | yes | The name it gives itself. |
| `nodes[].id` | string | yes | The device's id. |
| `nodes[].lastSeen` | string (date-time) or null | yes |  |
| `nodes[].name` | string | yes | Its name in the network. |
| `nodes[].nodeKey` | string | yes | Its public key, which changes when it signs in again. |
| `nodes[].online` | boolean | yes | Whether it is connected to the server. |
| `nodes[].routes` | array of object | yes | The networks it offers a way to or is allowed to, without the internet as a whole. |
| `nodes[].routes[].approved` | boolean | yes | Whether an admin allowed it. |
| `nodes[].routes[].prefix` | string | yes | The network, such as 10.0.0.0/24. |
| `nodes[].routes[].serving` | boolean | yes | Whether other devices use this device for it now. |
| `nodes[].tags` | array of string | yes | Its tags; empty for a device that belongs to a user. |
| `nodes[].user` | string | yes | The name of the user it belongs to; empty for a device with tags. |
| `truncated` | boolean | yes | Whether there are more than the 1,000 listed. |

## headscale.node.register v1

Let a device in that waits for it, by the code or the link it shows.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.node.register/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.node.register/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `code` | string | yes | The code that the device shows, or the whole link. |
| `createUser` | boolean | no | Add the user first. |
| `user` | string | yes | The name of the user it shall belong to. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `addresses` | array of string | yes | Its addresses in the network, IPv4 first. |
| `again` | boolean | yes | Whether the server knew the device before. It keeps its name and its addresses then. |
| `createdAt` | string (date-time) | yes | When it first signed in. |
| `exitNode` | object | yes | Whether other devices may reach the internet through it. |
| `exitNode.approved` | boolean | yes | Whether an admin allowed it. |
| `exitNode.offered` | boolean | yes | Whether the device offers it. |
| `expires` | string (date-time) or null | yes |  |
| `hostname` | string | yes | The name it gives itself. |
| `id` | string | yes | The device's id. |
| `lastSeen` | string (date-time) or null | yes |  |
| `name` | string | yes | Its name in the network. |
| `nodeKey` | string | yes | Its public key, which changes when it signs in again. |
| `online` | boolean | yes | Whether it is connected to the server. |
| `routes` | array of object | yes | The networks it offers a way to or is allowed to, without the internet as a whole. |
| `routes[].approved` | boolean | yes | Whether an admin allowed it. |
| `routes[].prefix` | string | yes | The network, such as 10.0.0.0/24. |
| `routes[].serving` | boolean | yes | Whether other devices use this device for it now. |
| `tags` | array of string | yes | Its tags; empty for a device that belongs to a user. |
| `user` | string | yes | The name of the user it belongs to; empty for a device with tags. |

## headscale.node.rename v1

Give a device another name in the network.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.node.rename/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.node.rename/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | Its new name: lower-case letters, digits and hyphens, at most 63. |
| `node` | string | yes | The device's id. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `addresses` | array of string | yes | Its addresses in the network, IPv4 first. |
| `createdAt` | string (date-time) | yes | When it first signed in. |
| `exitNode` | object | yes | Whether other devices may reach the internet through it. |
| `exitNode.approved` | boolean | yes | Whether an admin allowed it. |
| `exitNode.offered` | boolean | yes | Whether the device offers it. |
| `expires` | string (date-time) or null | yes |  |
| `hostname` | string | yes | The name it gives itself. |
| `id` | string | yes | The device's id. |
| `lastSeen` | string (date-time) or null | yes |  |
| `name` | string | yes | Its name in the network. |
| `nodeKey` | string | yes | Its public key, which changes when it signs in again. |
| `online` | boolean | yes | Whether it is connected to the server. |
| `routes` | array of object | yes | The networks it offers a way to or is allowed to, without the internet as a whole. |
| `routes[].approved` | boolean | yes | Whether an admin allowed it. |
| `routes[].prefix` | string | yes | The network, such as 10.0.0.0/24. |
| `routes[].serving` | boolean | yes | Whether other devices use this device for it now. |
| `tags` | array of string | yes | Its tags; empty for a device that belongs to a user. |
| `user` | string | yes | The name of the user it belongs to; empty for a device with tags. |

## headscale.node.set-expiry v1

Say when a device has to sign in again.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.node.set-expiry/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.node.set-expiry/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `expires` | string (date-time) or null | yes |  |
| `node` | string | yes | The device's id. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `addresses` | array of string | yes | Its addresses in the network, IPv4 first. |
| `createdAt` | string (date-time) | yes | When it first signed in. |
| `exitNode` | object | yes | Whether other devices may reach the internet through it. |
| `exitNode.approved` | boolean | yes | Whether an admin allowed it. |
| `exitNode.offered` | boolean | yes | Whether the device offers it. |
| `expires` | string (date-time) or null | yes |  |
| `hostname` | string | yes | The name it gives itself. |
| `id` | string | yes | The device's id. |
| `lastSeen` | string (date-time) or null | yes |  |
| `name` | string | yes | Its name in the network. |
| `nodeKey` | string | yes | Its public key, which changes when it signs in again. |
| `online` | boolean | yes | Whether it is connected to the server. |
| `routes` | array of object | yes | The networks it offers a way to or is allowed to, without the internet as a whole. |
| `routes[].approved` | boolean | yes | Whether an admin allowed it. |
| `routes[].prefix` | string | yes | The network, such as 10.0.0.0/24. |
| `routes[].serving` | boolean | yes | Whether other devices use this device for it now. |
| `tags` | array of string | yes | Its tags; empty for a device that belongs to a user. |
| `user` | string | yes | The name of the user it belongs to; empty for a device with tags. |

## headscale.node.set-routes v1

Say which networks a device may offer a way to, the internet included.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.node.set-routes/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.node.set-routes/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `node` | string | yes | The device's id. |
| `routes` | array of string | yes | All networks it may offer a way to, such as 10.0.0.0/24; empty for none. 0.0.0.0/0 and ::/0 go together and stand for the internet. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `addresses` | array of string | yes | Its addresses in the network, IPv4 first. |
| `createdAt` | string (date-time) | yes | When it first signed in. |
| `exitNode` | object | yes | Whether other devices may reach the internet through it. |
| `exitNode.approved` | boolean | yes | Whether an admin allowed it. |
| `exitNode.offered` | boolean | yes | Whether the device offers it. |
| `expires` | string (date-time) or null | yes |  |
| `hostname` | string | yes | The name it gives itself. |
| `id` | string | yes | The device's id. |
| `lastSeen` | string (date-time) or null | yes |  |
| `name` | string | yes | Its name in the network. |
| `nodeKey` | string | yes | Its public key, which changes when it signs in again. |
| `online` | boolean | yes | Whether it is connected to the server. |
| `routes` | array of object | yes | The networks it offers a way to or is allowed to, without the internet as a whole. |
| `routes[].approved` | boolean | yes | Whether an admin allowed it. |
| `routes[].prefix` | string | yes | The network, such as 10.0.0.0/24. |
| `routes[].serving` | boolean | yes | Whether other devices use this device for it now. |
| `tags` | array of string | yes | Its tags; empty for a device that belongs to a user. |
| `user` | string | yes | The name of the user it belongs to; empty for a device with tags. |

## headscale.node.set-tags v1

Give a device tags in place of its owner or of other tags.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.node.set-tags/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.node.set-tags/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `node` | string | yes | The device's id. |
| `tags` | array of string | yes | All tags it shall have, each tag:\<name\> and in the policy's tagOwners. A device of a user no longer belongs to the user then. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `addresses` | array of string | yes | Its addresses in the network, IPv4 first. |
| `createdAt` | string (date-time) | yes | When it first signed in. |
| `exitNode` | object | yes | Whether other devices may reach the internet through it. |
| `exitNode.approved` | boolean | yes | Whether an admin allowed it. |
| `exitNode.offered` | boolean | yes | Whether the device offers it. |
| `expires` | string (date-time) or null | yes |  |
| `hostname` | string | yes | The name it gives itself. |
| `id` | string | yes | The device's id. |
| `lastSeen` | string (date-time) or null | yes |  |
| `name` | string | yes | Its name in the network. |
| `nodeKey` | string | yes | Its public key, which changes when it signs in again. |
| `online` | boolean | yes | Whether it is connected to the server. |
| `routes` | array of object | yes | The networks it offers a way to or is allowed to, without the internet as a whole. |
| `routes[].approved` | boolean | yes | Whether an admin allowed it. |
| `routes[].prefix` | string | yes | The network, such as 10.0.0.0/24. |
| `routes[].serving` | boolean | yes | Whether other devices use this device for it now. |
| `tags` | array of string | yes | Its tags; empty for a device that belongs to a user. |
| `user` | string | yes | The name of the user it belongs to; empty for a device with tags. |

## headscale.policy.get v1

Show the access policy of the Headscale server of this host.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/headscale.policy.get/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `cacheLine` | boolean | yes | Whether it lets a device keep its addresses when it restarts while the server is down. |
| `hash` | string | yes | Stands for this text; headscale.policy.set takes it as base. |
| `tags` | array of string | yes | The tags a device can have: the names in its tagOwners. |
| `text` | string | yes | The access policy, as HuJSON. |
| `updatedAt` | string (date-time) | yes | When it was stored. |

## headscale.policy.set v1

Replace the access policy of the Headscale server of this host, or add the line that lets devices keep their addresses while it is down.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.policy.set/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.policy.set/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `addCacheLine` | boolean | no | Add the line to the present policy that lets a device keep its addresses when it restarts while the server is down. |
| `base` | string | yes | The hash of the policy that the change starts from. The change is refused when the server holds another one. |
| `text` | string | no | The new policy, as HuJSON of at most 256 KiB. Give this or addCacheLine. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `cacheLine` | boolean | yes | Whether it lets a device keep its addresses when it restarts while the server is down. |
| `hash` | string | yes | Stands for this text; headscale.policy.set takes it as base. |
| `tags` | array of string | yes | The tags a device can have: the names in its tagOwners. |
| `text` | string | yes | The access policy, as HuJSON. |
| `updatedAt` | string (date-time) | yes | When it was stored. |

## headscale.relays.apply v1

Set which relays the devices of this host's Headscale server may use, and restart the server.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.relays.apply/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.relays.apply/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `relays` | array of object | yes | The DERP servers of the fleet they may use. Without Tailscale's relays at least one. |
| `relays[].certName` | string | no | The pin of its certificate, sha256-raw: and 64 hexadecimal digits, when no authority signed it. |
| `relays[].code` | string | yes | The code of its region, such as home. |
| `relays[].hostId` | string | yes | Id of the host that runs the relay. |
| `relays[].hostName` | string | yes | The relay's DNS name, or its public IP address. |
| `relays[].ipv4` | string | no | Its IPv4 address, when devices are not to look the name up. |
| `relays[].ipv6` | string | no | Its IPv6 address, when devices are not to look the name up. |
| `relays[].name` | string | yes | The name of its region. |
| `relays[].regionId` | integer | yes | The id of its region, 900 to 999. |
| `tailscale` | boolean | yes | Whether devices may use Tailscale's public relays. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `relays` | array of object | yes | The DERP servers of the fleet that devices use now. |
| `relays[].certName` | string | no | The pin of its certificate, sha256-raw: and 64 hexadecimal digits, when no authority signed it. |
| `relays[].code` | string | yes | The code of its region, such as home. |
| `relays[].hostId` | string | yes | Id of the host that runs the relay. |
| `relays[].hostName` | string | yes | The relay's DNS name, or its public IP address. |
| `relays[].ipv4` | string | no | Its IPv4 address, when devices are not to look the name up. |
| `relays[].ipv6` | string | no | Its IPv6 address, when devices are not to look the name up. |
| `relays[].name` | string | yes | The name of its region. |
| `relays[].regionId` | integer | yes | The id of its region, 900 to 999. |
| `relaysFrom` | string (date-time) or null | yes |  |

## headscale.relays.set v1

Set which relays the devices of a Headscale server may use: Tailscale's, and DERP servers of the fleet.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/headscale.relays.set/v1/plan` |
| apply | `POST /api/v1/actions/headscale.relays.set/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostId` | string | yes | Id of the host that runs the server. |
| `relays` | array of object | yes | The DERP servers of the fleet they may use. Without Tailscale's relays at least one. |
| `relays[].code` | string | yes | The code of its region, such as home. |
| `relays[].hostId` | string | yes | Id of the host that runs the relay. |
| `relays[].name` | string | yes | The name of its region. |
| `relays[].regionId` | integer | yes | The id of its region, 900 to 999. |
| `tailscale` | boolean | yes | Whether devices may use Tailscale's public relays. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `relays` | array of object | yes | The DERP servers of the fleet that devices use now. |
| `relays[].certName` | string | no | The pin of its certificate, sha256-raw: and 64 hexadecimal digits, when no authority signed it. |
| `relays[].code` | string | yes | The code of its region, such as home. |
| `relays[].hostId` | string | yes | Id of the host that runs the relay. |
| `relays[].hostName` | string | yes | The relay's DNS name, or its public IP address. |
| `relays[].ipv4` | string | no | Its IPv4 address, when devices are not to look the name up. |
| `relays[].ipv6` | string | no | Its IPv6 address, when devices are not to look the name up. |
| `relays[].name` | string | yes | The name of its region. |
| `relays[].regionId` | integer | yes | The id of its region, 900 to 999. |
| `relaysFrom` | string (date-time) or null | yes |  |

## headscale.server.check v1

Read the Headscale server of a host now, and check what its name leads to.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/headscale.server.check/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostId` | string | yes | Id of the host that runs the server. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `address` | string | yes | The address on its host where the server listens, at port 8080. |
| `baseDomain` | string | yes | What the names of its devices end in. |
| `busy` | string | yes | What the server is stopped for; empty when it is not. Values: , backup, restore. |
| `cacheLine` | boolean or null | yes |  |
| `checkedAt` | string (date-time) or null | yes |  |
| `container` | string | yes | restarting: it ends again and again; missing: it is gone, though nobody removed the server. Values: , running, stopped, restarting, missing. |
| `deployed` | boolean | yes | Whether the host runs a Headscale server. Without one the facts about it are empty. |
| `domain` | string | yes | The server's name. |
| `error` | string | yes | Why the host could not be read the last time; empty when it could. |
| `healthy` | boolean | yes | Whether the server answers on its host. |
| `host` | string | yes | The host's name. |
| `hostId` | string | yes | Id of the host. |
| `keptDomain` | string | yes | The name of the server whose data the host kept; empty without any. |
| `key` | string | yes | The API key that Darkpanel holds and renews by itself. expiring: a renewal is due, since it ends soon or an older key is still to be deleted; unknown: the server does not answer. Values: , ok, expiring, refused, unknown. |
| `keyExpires` | string (date-time) or null | yes |  |
| `nodes` | integer or null | yes |  |
| `nodesOnline` | integer or null | yes |  |
| `off` | boolean | yes | Whether the module is turned off there. The server runs on then, and Darkpanel does not look after it. |
| `online` | boolean | yes | Whether the host is connected now. The facts of one that is not are the last ones known. |
| `phase` | string | yes | creating: it is being set up; updating: it is being updated. Values: , creating, ready, updating. |
| `proxy` | string | yes | npm: Darkpanel publishes it through Nginx Proxy Manager; own: a proxy of yours does. Values: , npm, own. |
| `public` | object | yes | What the server's name leads to, seen from the controller. |
| `public.checkedAt` | string (date-time) or null | yes |  |
| `public.detail` | string | yes | More about it, such as: the certificate expired on 3 Dec 2026. |
| `public.state` | string | yes | unknown: not checked yet; dns: the name does not resolve; unreachable: nothing answers; certificate: it is not valid; upgrade: the proxy drops the upgrade that a device signs in with; proxy: the proxy does not reach the server; other: another program or another server answers; cloudflare: Cloudflare's proxy is in between; unpublished: Nginx Proxy Manager has no proxy host for it, or one that is turned off. Values: unknown, ok, dns, unreachable, certificate, upgrade, proxy, other, cloudflare, unpublished. |
| `recorded` | boolean | yes | Whether this controller deployed or published the server. |
| `relayDrift` | array of object | yes | The relays in the server's list that are no longer what it says. |
| `relayDrift[].name` | string | yes | The relay's name in the list. |
| `relayDrift[].state` | string | yes | changed: it has another name or certificate now, and devices refuse it; gone: it no longer exists. Values: changed, gone. |
| `relays` | array of object | yes | The DERP servers of the fleet that its devices use. |
| `relays[].certName` | string | no | The pin of its certificate, sha256-raw: and 64 hexadecimal digits, when no authority signed it. |
| `relays[].code` | string | yes | The code of its region, such as home. |
| `relays[].hostId` | string | yes | Id of the host that runs the relay. |
| `relays[].hostName` | string | yes | The relay's DNS name, or its public IP address. |
| `relays[].ipv4` | string | no | Its IPv4 address, when devices are not to look the name up. |
| `relays[].ipv6` | string | no | Its IPv6 address, when devices are not to look the name up. |
| `relays[].name` | string | yes | The name of its region. |
| `relays[].regionId` | integer | yes | The id of its region, 900 to 999. |
| `serverKey` | string | yes | The server's public key. A name leads to this server only when it shows this key. |
| `updateAvailable` | string | yes | The release that an update would bring; empty when there is none. |
| `url` | string | yes | Where devices sign in, such as https://hs.example.com. |
| `version` | string | yes | The release of Headscale it runs, such as 0.29.9. |

## headscale.server.deploy v1

Deploy a Headscale server on a host and publish it through Nginx Proxy Manager there or a proxy of yours.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/headscale.server.deploy/v1/plan` |
| apply | `POST /api/v1/actions/headscale.server.deploy/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `baseDomain` | string | no | What the names of its devices end in; tailnet.internal when absent. It cannot be changed later. |
| `domain` | string | yes | The server's name, a lower-case DNS name whose record points at this host. It cannot be changed later. |
| `hostId` | string | yes | Id of the host to run the server on. Whoever controls it controls the network of every host that joins. |
| `proxy` | string | yes | npm: publish it through Nginx Proxy Manager on this host; own: a proxy of yours on this host will. Values: npm, own. |
| `useExisting` | boolean | no | Take over the data that an earlier server of this name left, with its devices, keys, policy and relays. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `url` | string | yes | Where devices sign in. |

## headscale.server.list v1

List the Headscale servers of the fleet as the controller last read them, and what their names lead to.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/headscale.server.list/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `servers` | array of object | yes | The hosts with a Headscale server or the data of one, by name. |
| `servers[].address` | string | yes | The address on its host where the server listens, at port 8080. |
| `servers[].baseDomain` | string | yes | What the names of its devices end in. |
| `servers[].busy` | string | yes | What the server is stopped for; empty when it is not. Values: , backup, restore. |
| `servers[].cacheLine` | boolean or null | yes |  |
| `servers[].checkedAt` | string (date-time) or null | yes |  |
| `servers[].container` | string | yes | restarting: it ends again and again; missing: it is gone, though nobody removed the server. Values: , running, stopped, restarting, missing. |
| `servers[].deployed` | boolean | yes | Whether the host runs a Headscale server. Without one the facts about it are empty. |
| `servers[].domain` | string | yes | The server's name. |
| `servers[].error` | string | yes | Why the host could not be read the last time; empty when it could. |
| `servers[].healthy` | boolean | yes | Whether the server answers on its host. |
| `servers[].host` | string | yes | The host's name. |
| `servers[].hostId` | string | yes | Id of the host. |
| `servers[].keptDomain` | string | yes | The name of the server whose data the host kept; empty without any. |
| `servers[].key` | string | yes | The API key that Darkpanel holds and renews by itself. expiring: a renewal is due, since it ends soon or an older key is still to be deleted; unknown: the server does not answer. Values: , ok, expiring, refused, unknown. |
| `servers[].keyExpires` | string (date-time) or null | yes |  |
| `servers[].nodes` | integer or null | yes |  |
| `servers[].nodesOnline` | integer or null | yes |  |
| `servers[].off` | boolean | yes | Whether the module is turned off there. The server runs on then, and Darkpanel does not look after it. |
| `servers[].online` | boolean | yes | Whether the host is connected now. The facts of one that is not are the last ones known. |
| `servers[].phase` | string | yes | creating: it is being set up; updating: it is being updated. Values: , creating, ready, updating. |
| `servers[].proxy` | string | yes | npm: Darkpanel publishes it through Nginx Proxy Manager; own: a proxy of yours does. Values: , npm, own. |
| `servers[].public` | object | yes | What the server's name leads to, seen from the controller. |
| `servers[].public.checkedAt` | string (date-time) or null | yes |  |
| `servers[].public.detail` | string | yes | More about it, such as: the certificate expired on 3 Dec 2026. |
| `servers[].public.state` | string | yes | unknown: not checked yet; dns: the name does not resolve; unreachable: nothing answers; certificate: it is not valid; upgrade: the proxy drops the upgrade that a device signs in with; proxy: the proxy does not reach the server; other: another program or another server answers; cloudflare: Cloudflare's proxy is in between; unpublished: Nginx Proxy Manager has no proxy host for it, or one that is turned off. Values: unknown, ok, dns, unreachable, certificate, upgrade, proxy, other, cloudflare, unpublished. |
| `servers[].recorded` | boolean | yes | Whether this controller deployed or published the server. |
| `servers[].relayDrift` | array of object | yes | The relays in the server's list that are no longer what it says. |
| `servers[].relayDrift[].name` | string | yes | The relay's name in the list. |
| `servers[].relayDrift[].state` | string | yes | changed: it has another name or certificate now, and devices refuse it; gone: it no longer exists. Values: changed, gone. |
| `servers[].relays` | array of object | yes | The DERP servers of the fleet that its devices use. |
| `servers[].relays[].certName` | string | no | The pin of its certificate, sha256-raw: and 64 hexadecimal digits, when no authority signed it. |
| `servers[].relays[].code` | string | yes | The code of its region, such as home. |
| `servers[].relays[].hostId` | string | yes | Id of the host that runs the relay. |
| `servers[].relays[].hostName` | string | yes | The relay's DNS name, or its public IP address. |
| `servers[].relays[].ipv4` | string | no | Its IPv4 address, when devices are not to look the name up. |
| `servers[].relays[].ipv6` | string | no | Its IPv6 address, when devices are not to look the name up. |
| `servers[].relays[].name` | string | yes | The name of its region. |
| `servers[].relays[].regionId` | integer | yes | The id of its region, 900 to 999. |
| `servers[].serverKey` | string | yes | The server's public key. A name leads to this server only when it shows this key. |
| `servers[].updateAvailable` | string | yes | The release that an update would bring; empty when there is none. |
| `servers[].url` | string | yes | Where devices sign in, such as https://hs.example.com. |
| `servers[].version` | string | yes | The release of Headscale it runs, such as 0.29.9. |

## headscale.server.publish v1

Publish the Headscale server of a host through Nginx Proxy Manager there.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/headscale.server.publish/v1/plan` |
| apply | `POST /api/v1/actions/headscale.server.publish/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostId` | string | yes | Id of the host that runs the server. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `url` | string | yes | Where devices sign in. |

## headscale.server.remove v1

Remove the Headscale server of this host. Its data is kept unless deleteData is set.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.server.remove/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.server.remove/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `deleteData` | boolean | no | Also delete the data: every device would have to be signed in again. It is kept when absent. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `domain` | string | yes | The name of the server that is gone. |
| `keptVolume` | string | yes | The volume that still holds its data; empty when that was deleted too. |

## headscale.server.restart v1

Restart the Headscale server of this host, and make its container anew when it is gone.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.server.restart/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.server.restart/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `address` | string | yes | The address on its host where the server listens, at port 8080. |
| `baseDomain` | string | yes | What the names of its devices end in. |
| `busy` | string | yes | What the server is stopped for; empty when it is not. Values: , backup, restore. |
| `cacheLine` | boolean or null | yes |  |
| `container` | string | yes | restarting: it ends again and again; missing: it is gone, though nobody removed the server. Values: , running, stopped, restarting, missing. |
| `dataMissing` | boolean | yes | Whether the server's data is gone too, so that it cannot be started again before a backup is restored. |
| `deployed` | boolean | yes | Whether the host runs a Headscale server. Without one the facts about it are empty. |
| `domain` | string | yes | The server's name. |
| `healthy` | boolean | yes | Whether the server answers on its host. |
| `image` | string | yes | The image it runs. |
| `keptData` | object or null | yes |  |
| `key` | string | yes | The API key that Darkpanel holds and renews by itself. expiring: a renewal is due, since it ends soon or an older key is still to be deleted; unknown: the server does not answer. Values: , ok, expiring, refused, unknown. |
| `keyExpires` | string (date-time) or null | yes |  |
| `lastError` | string | yes | Why the server does not run, such as the last line of its log; at most 300 characters. |
| `network` | string | yes | The Docker network of the server, which a proxy in a container has to join. |
| `nodes` | integer or null | yes |  |
| `nodesOnline` | integer or null | yes |  |
| `otherConfig` | boolean | yes | Whether the server runs with other relays or settings than Darkpanel gave it, such as those of a restored backup. A restart puts that right. |
| `phase` | string | yes | creating: it is being set up; updating: it is being updated. Values: , creating, ready, updating. |
| `pinnedImage` | string | yes | The image that this release of Darkpanel runs. An update is due when it is another one. |
| `proxy` | string | yes | npm: Darkpanel publishes it through Nginx Proxy Manager; own: a proxy of yours does. Values: , npm, own. |
| `relays` | array of object | yes | The DERP servers of the fleet that its devices use. |
| `relays[].certName` | string | no | The pin of its certificate, sha256-raw: and 64 hexadecimal digits, when no authority signed it. |
| `relays[].code` | string | yes | The code of its region, such as home. |
| `relays[].hostId` | string | yes | Id of the host that runs the relay. |
| `relays[].hostName` | string | yes | The relay's DNS name, or its public IP address. |
| `relays[].ipv4` | string | no | Its IPv4 address, when devices are not to look the name up. |
| `relays[].ipv6` | string | no | Its IPv6 address, when devices are not to look the name up. |
| `relays[].name` | string | yes | The name of its region. |
| `relays[].regionId` | integer | yes | The id of its region, 900 to 999. |
| `relaysFrom` | string (date-time) or null | yes |  |
| `serverKey` | string | yes | The server's public key. A name leads to this server only when it shows this key. |
| `url` | string | yes | Where devices sign in, such as https://hs.example.com. |
| `users` | integer or null | yes |  |
| `version` | string | yes | The release of Headscale it runs, such as 0.29.9. |

## headscale.server.run v1

Run a Headscale server in a container on this host.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.server.run/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.server.run/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `baseDomain` | string | no | What the names of its devices end in; tailnet.internal when absent. It cannot be changed later. |
| `domain` | string | yes | The server's name, a lower-case DNS name. It cannot be changed later. |
| `useExisting` | boolean | no | Take over the data that an earlier server of this name left, with its devices, keys, policy and relays. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `address` | string | yes | The address on the host where the server listens, at port 8080. |
| `container` | string | yes | The name of its container. |
| `network` | string | yes | The Docker network it is in. |
| `url` | string | yes | Where devices sign in once the name is published. |

## headscale.server.status v1

Show the Headscale server of this host, and what it says of itself.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/headscale.server.status/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `address` | string | yes | The address on its host where the server listens, at port 8080. |
| `baseDomain` | string | yes | What the names of its devices end in. |
| `busy` | string | yes | What the server is stopped for; empty when it is not. Values: , backup, restore. |
| `cacheLine` | boolean or null | yes |  |
| `container` | string | yes | restarting: it ends again and again; missing: it is gone, though nobody removed the server. Values: , running, stopped, restarting, missing. |
| `dataMissing` | boolean | yes | Whether the server's data is gone too, so that it cannot be started again before a backup is restored. |
| `deployed` | boolean | yes | Whether the host runs a Headscale server. Without one the facts about it are empty. |
| `domain` | string | yes | The server's name. |
| `healthy` | boolean | yes | Whether the server answers on its host. |
| `image` | string | yes | The image it runs. |
| `keptData` | object or null | yes |  |
| `key` | string | yes | The API key that Darkpanel holds and renews by itself. expiring: a renewal is due, since it ends soon or an older key is still to be deleted; unknown: the server does not answer. Values: , ok, expiring, refused, unknown. |
| `keyExpires` | string (date-time) or null | yes |  |
| `lastError` | string | yes | Why the server does not run, such as the last line of its log; at most 300 characters. |
| `network` | string | yes | The Docker network of the server, which a proxy in a container has to join. |
| `nodes` | integer or null | yes |  |
| `nodesOnline` | integer or null | yes |  |
| `otherConfig` | boolean | yes | Whether the server runs with other relays or settings than Darkpanel gave it, such as those of a restored backup. A restart puts that right. |
| `phase` | string | yes | creating: it is being set up; updating: it is being updated. Values: , creating, ready, updating. |
| `pinnedImage` | string | yes | The image that this release of Darkpanel runs. An update is due when it is another one. |
| `proxy` | string | yes | npm: Darkpanel publishes it through Nginx Proxy Manager; own: a proxy of yours does. Values: , npm, own. |
| `relays` | array of object | yes | The DERP servers of the fleet that its devices use. |
| `relays[].certName` | string | no | The pin of its certificate, sha256-raw: and 64 hexadecimal digits, when no authority signed it. |
| `relays[].code` | string | yes | The code of its region, such as home. |
| `relays[].hostId` | string | yes | Id of the host that runs the relay. |
| `relays[].hostName` | string | yes | The relay's DNS name, or its public IP address. |
| `relays[].ipv4` | string | no | Its IPv4 address, when devices are not to look the name up. |
| `relays[].ipv6` | string | no | Its IPv6 address, when devices are not to look the name up. |
| `relays[].name` | string | yes | The name of its region. |
| `relays[].regionId` | integer | yes | The id of its region, 900 to 999. |
| `relaysFrom` | string (date-time) or null | yes |  |
| `serverKey` | string | yes | The server's public key. A name leads to this server only when it shows this key. |
| `url` | string | yes | Where devices sign in, such as https://hs.example.com. |
| `users` | integer or null | yes |  |
| `version` | string | yes | The release of Headscale it runs, such as 0.29.9. |

## headscale.server.unpublish v1

Take back what publishes the Headscale server of a host through Nginx Proxy Manager; the certificate stays there.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/headscale.server.unpublish/v1/plan` |
| apply | `POST /api/v1/actions/headscale.server.unpublish/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostId` | string | yes | Id of the host that runs the server. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `domain` | string | yes | The name that Nginx Proxy Manager no longer serves. |

## headscale.server.update v1

Update the Headscale server of this host to the release that this version of Darkpanel runs. Its data is copied first.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.server.update/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.server.update/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `from` | string | yes | The release before, such as 0.29.8. |
| `to` | string | yes | The release that runs now. |

## headscale.user.create v1

Add a user, who can own laptops and phones.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.user.create/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.user.create/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | yes | A lower-case letter, then at most 30 lower-case letters, digits or hyphens. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `createdAt` | string (date-time) | yes | When the user was added. |
| `devices` | integer | yes | How many devices belong to the user. |
| `id` | string | yes | The user's id. |
| `name` | string | yes | The user's name, which the policy writes with an @ after it. |

## headscale.user.delete v1

Delete a user without devices, and the user's keys.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/headscale.user.delete/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/headscale.user.delete/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `user` | string | yes | The user's id. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `createdAt` | string (date-time) | yes | When the user was added. |
| `devices` | integer | yes | How many devices belong to the user. |
| `id` | string | yes | The user's id. |
| `name` | string | yes | The user's name, which the policy writes with an @ after it. |

## headscale.user.list v1

List the users of the Headscale server of this host.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/headscale.user.list/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `truncated` | boolean | yes | Whether there are more than the 1,000 listed. |
| `users` | array of object | yes | The users by name. |
| `users[].createdAt` | string (date-time) | yes | When the user was added. |
| `users[].devices` | integer | yes | How many devices belong to the user. |
| `users[].id` | string | yes | The user's id. |
| `users[].name` | string | yes | The user's name, which the policy writes with an @ after it. |
