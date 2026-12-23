# headscale API

Back to the [API reference](README.md).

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
| `key` | string | yes | The API key that Darkpanel holds and renews by itself; unknown while the server does not answer. Values: , ok, expiring, refused, unknown. |
| `keyExpires` | string (date-time) or null | yes |  |
| `lastError` | string | yes | Why the server does not run, such as the last line of its log; at most 300 characters. |
| `network` | string | yes | The Docker network of the server, which a proxy in a container has to join. |
| `nodes` | integer or null | yes |  |
| `nodesOnline` | integer or null | yes |  |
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
| `useExisting` | boolean | no | Take over the data that an earlier server of this name left, with its devices, keys and policy. |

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
| `key` | string | yes | The API key that Darkpanel holds and renews by itself; unknown while the server does not answer. Values: , ok, expiring, refused, unknown. |
| `keyExpires` | string (date-time) or null | yes |  |
| `lastError` | string | yes | Why the server does not run, such as the last line of its log; at most 300 characters. |
| `network` | string | yes | The Docker network of the server, which a proxy in a container has to join. |
| `nodes` | integer or null | yes |  |
| `nodesOnline` | integer or null | yes |  |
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
