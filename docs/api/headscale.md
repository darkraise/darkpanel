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
| `hosts[].notes` | array of string | yes | What to know before it joins or leaves. ssh: Tailscale SSH is on, so the server's policy decides who gets a shell; controller: the controller runs there; serverHost: the server itself runs there; client: its Tailscale is older than 1.104 and loses its addresses when it restarts while the server is down; agentOverTailnet: its agent last reached the controller through this network. |
| `hosts[].server` | string | yes | The control server it is signed in to; empty when it is signed out or was not asked. |
| `hosts[].state` | string | yes | joined: it is in this network; ready: it can join; missing: Tailscale is not installed; elsewhere: it is signed in to another server, or to an earlier one of this name; starting: Tailscale is still starting; old: its agent does not know the module; off: the Tailscale module is turned off there. Values: joined, ready, missing, elsewhere, starting, offline, old, off. |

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
| `key` | string | yes | The API key that Darkpanel holds and renews by itself; unknown while the server does not answer. Values: , ok, expiring, refused, unknown. |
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
| `public.state` | string | yes | unknown: not checked yet; dns: the name does not resolve; unreachable: nothing answers; certificate: it is not valid; upgrade: the proxy drops the upgrade that a device signs in with; proxy: the proxy does not reach the server; other: another program or another server answers; cloudflare: Cloudflare's proxy is in between; unpublished: Nginx Proxy Manager has no proxy host for it. Values: unknown, ok, dns, unreachable, certificate, upgrade, proxy, other, cloudflare, unpublished. |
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
| `useExisting` | boolean | no | Take over the data that an earlier server of this name left, with its devices, keys and policy. |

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
| `servers[].key` | string | yes | The API key that Darkpanel holds and renews by itself; unknown while the server does not answer. Values: , ok, expiring, refused, unknown. |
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
| `servers[].public.state` | string | yes | unknown: not checked yet; dns: the name does not resolve; unreachable: nothing answers; certificate: it is not valid; upgrade: the proxy drops the upgrade that a device signs in with; proxy: the proxy does not reach the server; other: another program or another server answers; cloudflare: Cloudflare's proxy is in between; unpublished: Nginx Proxy Manager has no proxy host for it. Values: unknown, ok, dns, unreachable, certificate, upgrade, proxy, other, cloudflare, unpublished. |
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
