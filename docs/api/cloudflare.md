# cloudflare API

Back to the [API reference](README.md).

## cloudflare.account.connect v1

Connect the Cloudflare account with an API token.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/cloudflare.account.connect/v1/plan` |
| apply | `POST /api/v1/actions/cloudflare.account.connect/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `accountId` | string | yes |  |
| `apiToken` | string | yes | Secret. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `accountId` | string | yes |  |
| `capabilities` | array of object | yes |  |
| `capabilities[].detail` | string | no |  |
| `capabilities[].name` | string | yes |  |
| `capabilities[].state` | string | yes |  |
| `connectedAt` | string (date-time) | yes |  |

## cloudflare.account.disconnect v1

Disconnect the Cloudflare account and delete the stored token.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/cloudflare.account.disconnect/v1/plan` |
| apply | `POST /api/v1/actions/cloudflare.account.disconnect/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `abandonCleanup` | boolean | no |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `abandoned` | array of string | yes |  |

## cloudflare.account.get v1

Show the connected Cloudflare account.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/cloudflare.account.get/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `account` | object or null | no |  |
| `connected` | boolean | yes |  |

## cloudflare.connector.deploy v1

Run a tunnel's connector on a host, creating the tunnel first when none is named.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/cloudflare.connector.deploy/v1/plan` |
| apply | `POST /api/v1/actions/cloudflare.connector.deploy/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostId` | string | yes |  |
| `tunnel` | string | no |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `connector` | object | yes |  |
| `connector.container` | string | yes |  |
| `connector.containerId` | string | yes |  |
| `connector.state` | string | yes |  |
| `connector.tunnel` | string | yes |  |
| `created` | boolean | yes |  |
| `tunnel` | string | yes |  |

## cloudflare.connector.list v1

List the Cloudflare tunnel connectors of this host and the state of their containers.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/cloudflare.connector.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `connectors` | array of object | yes |  |
| `connectors[].container` | string | yes |  |
| `connectors[].containerId` | string | yes |  |
| `connectors[].state` | string | yes |  |
| `connectors[].tunnel` | string | yes |  |

## cloudflare.connector.run v1

Run the cloudflared connector of a tunnel in a Darkpanel-owned container on this host.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/cloudflare.connector.run/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/cloudflare.connector.run/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `token` | string | yes | Secret. |
| `tunnel` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `container` | string | yes |  |
| `containerId` | string | yes |  |
| `state` | string | yes |  |
| `tunnel` | string | yes |  |

## cloudflare.connector.stop v1

Stop the cloudflared connector of a tunnel and remove its container, token file and record from this host.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/cloudflare.connector.stop/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/cloudflare.connector.stop/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `tunnel` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `removed` | boolean | yes |  |
| `tunnel` | string | yes |  |

## cloudflare.expose.container v1

Attach a tunnel's connector to a container's network and route a hostname of the tunnel to the container.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/cloudflare.expose.container/v1/plan` |
| apply | `POST /api/v1/actions/cloudflare.expose.container/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `container` | string | yes |  |
| `hostId` | string | yes |  |
| `hostname` | string | yes |  |
| `network` | string | yes |  |
| `port` | integer | yes |  |
| `tunnel` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostname` | string | yes |  |
| `network` | string | yes |  |
| `service` | string | yes |  |

## cloudflare.expose.remove v1

Remove an exposed container's hostname and the network claims of its exposure.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/cloudflare.expose.remove/v1/plan` |
| apply | `POST /api/v1/actions/cloudflare.expose.remove/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostId` | string | yes |  |
| `hostname` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostname` | string | yes |  |

## cloudflare.hostname.add v1

Route a public hostname to a service through a managed Cloudflare tunnel.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/cloudflare.hostname.add/v1/plan` |
| apply | `POST /api/v1/actions/cloudflare.hostname.add/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostname` | string | yes |  |
| `noTLSVerify` | boolean | no |  |
| `service` | string | yes |  |
| `tunnel` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `checkedAt` | string (date-time) or null | no |  |
| `health` | string | yes |  |
| `hostname` | string | yes |  |
| `phase` | string | yes |  |
| `recordId` | string | no |  |
| `service` | string | yes |  |
| `tunnel` | string | yes |  |

## cloudflare.hostname.list v1

List the public hostnames of the managed Cloudflare tunnels.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/cloudflare.hostname.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostnames` | array of object | yes |  |
| `hostnames[].checkedAt` | string (date-time) or null | no |  |
| `hostnames[].health` | string | yes |  |
| `hostnames[].hostname` | string | yes |  |
| `hostnames[].phase` | string | yes |  |
| `hostnames[].recordId` | string | no |  |
| `hostnames[].service` | string | yes |  |
| `hostnames[].tunnel` | string | yes |  |

## cloudflare.hostname.remove v1

Remove a public hostname's DNS record and ingress rule.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/cloudflare.hostname.remove/v1/plan` |
| apply | `POST /api/v1/actions/cloudflare.hostname.remove/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostname` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `checkedAt` | string (date-time) or null | no |  |
| `health` | string | yes |  |
| `hostname` | string | yes |  |
| `phase` | string | yes |  |
| `recordId` | string | no |  |
| `service` | string | yes |  |
| `tunnel` | string | yes |  |

## cloudflare.network.attach v1

Join the tunnel's connector to a Docker network and record the claimant that needs it.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/cloudflare.network.attach/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/cloudflare.network.attach/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `address` | string (ip-address) | no |  |
| `claimant` | string | yes |  |
| `network` | string | yes |  |
| `target` | string | no |  |
| `tunnel` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `attached` | boolean | yes |  |
| `claimant` | string | yes |  |
| `network` | string | yes |  |
| `preexisting` | boolean | yes |  |
| `tunnel` | string | yes |  |

## cloudflare.network.detach v1

Release a claimant's network claims on the tunnel's connector.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/cloudflare.network.detach/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/cloudflare.network.detach/v1/apply` |

Minimum scope: `operate`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `claimant` | string | yes |  |
| `network` | string | yes |  |
| `tunnel` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `attached` | boolean | yes |  |
| `claimant` | string | yes |  |
| `network` | string | yes |  |
| `preexisting` | boolean | yes |  |
| `tunnel` | string | yes |  |

## cloudflare.record.create v1

Add a DNS record to a domain of the connected Cloudflare account.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/cloudflare.record.create/v1/plan` |
| apply | `POST /api/v1/actions/cloudflare.record.create/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `comment` | string | no | A comment of at most 100 characters, seen here and in the Cloudflare account; an empty one is removed. |
| `content` | string | no | The value of an A, AAAA, CNAME, MX, TXT or NS record: an address, a host name or a text. A text that begins with a quote is read as quoted strings. |
| `flags` | integer | no | The flags of a CAA record, 0 to 255. A new one has 0 unless told otherwise. |
| `guard` | object | no |  |
| `guard.agentListen` | array of string (ip-address-port) | no |  |
| `guard.agentPeers` | array of string (ip-address) | no |  |
| `guard.client` | object | no |  |
| `guard.client.addr` | string (ip-address) | yes |  |
| `guard.client.port` | integer | yes |  |
| `guard.complete` | boolean | no |  |
| `guard.panelListen` | array of string (ip-address-port) | no |  |
| `guard.via` | object | no |  |
| `guard.via.exposureId` | string | yes |  |
| `guard.via.kind` | string | yes |  |
| `guard.via.listenerAddr` | string (ip-address-port) | yes |  |
| `guard.via.proxyAddr` | string (ip-address) | yes |  |
| `guard.via.public` | array of string (ip-address-port) | yes |  |
| `name` | string | yes | The record's full name, such as www.example.com. |
| `overrides` | array of string | no |  |
| `port` | integer | no | The port of an SRV record, 0 to 65535. |
| `priority` | integer | no | The priority of an MX or SRV record, 0 to 65535. |
| `proxied` | boolean | no | Whether visitors of an A, AAAA or CNAME record go through Cloudflare's proxy. A new record is not proxied unless told otherwise. |
| `tag` | string | no | What a CAA record is about: certificates, wildcard certificates, or where refused requests are reported. Values: issue, issuewild, iodef. |
| `target` | string | no | The host of an SRV record; a single dot says that there is no such service. |
| `ttl` | integer | no | How many seconds resolvers may keep the record, 60 to 86400; 1 is automatic, which a new record has and a proxied one always has. |
| `type` | string | yes | The record's kind. Values: A, AAAA, CNAME, MX, TXT, SRV, CAA, NS. |
| `value` | string | no | The value of a CAA record, such as letsencrypt.org; for iodef a mailto:, http: or https: address. |
| `weight` | integer | no | The weight of an SRV record, 0 to 65535. |
| `zone` | string | yes | The domain: its name or its id at Cloudflare. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `record` | object | yes | The record as Cloudflare stored it. |
| `record.changeId` | string | yes | The change that made the record here; empty when none did. |
| `record.comment` | string | yes | The comment, without the mark that Darkpanel puts on its own records. |
| `record.content` | string | yes | Its value as text. That of a TXT record is quoted strings. |
| `record.createdOn` | string (date-time) | yes | When it was made. |
| `record.flags` | integer or null | yes |  |
| `record.hiddenBy` | string | yes | The delegated name whose name servers answer instead of this record; empty when none does. |
| `record.id` | string | yes | The record's id at Cloudflare. |
| `record.lock` | object or null | yes |  |
| `record.modifiedOn` | string (date-time) | yes | When it was changed last. |
| `record.name` | string | yes | Its full name. |
| `record.port` | integer or null | yes |  |
| `record.priority` | integer or null | yes |  |
| `record.proxiable` | boolean | yes | Whether Cloudflare can proxy the value the record has. |
| `record.proxied` | boolean | yes | Whether the record asks for Cloudflare's proxy. |
| `record.tag` | string | yes | The tag of a CAA record. |
| `record.target` | string | yes | The host of an SRV record. |
| `record.throughProxy` | boolean | yes | Whether visitors of the name pass the proxy now: a domain that is paused or not active proxies nothing, and one proxied record is enough for all addresses of its name. |
| `record.ttl` | integer | yes | How many seconds resolvers may keep it; 1 is automatic. |
| `record.type` | string | yes | Its kind, such as A. |
| `record.value` | string | yes | The value of a CAA record. |
| `record.weight` | integer or null | yes |  |
| `zone` | object | yes | The domain. |
| `zone.editable` | boolean | yes | Whether records of the domain can be changed here. |
| `zone.id` | string | yes | The domain's id at Cloudflare. |
| `zone.name` | string | yes | The domain's name; an international one in Punycode, as in the names of its records. |
| `zone.paused` | boolean | yes | Cloudflare answers for the domain, but proxies none of its records. |
| `zone.reason` | string | yes | Why they cannot: status, partial, secondary or internal, and from cloudflare.record.list also large (more than 5,000 records) or names (it is not known which names Darkpanel uses itself). Empty when they can. |
| `zone.status` | string | yes | Cloudflare's word for the domain's state: initializing, pending, active or moved. |
| `zone.type` | string | yes | Who answers for the domain: full is Cloudflare alone; partial, secondary and internal are others. |

## cloudflare.record.delete v1

Delete a DNS record of a domain of the connected Cloudflare account.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/cloudflare.record.delete/v1/plan` |
| apply | `POST /api/v1/actions/cloudflare.record.delete/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `guard` | object | no |  |
| `guard.agentListen` | array of string (ip-address-port) | no |  |
| `guard.agentPeers` | array of string (ip-address) | no |  |
| `guard.client` | object | no |  |
| `guard.client.addr` | string (ip-address) | yes |  |
| `guard.client.port` | integer | yes |  |
| `guard.complete` | boolean | no |  |
| `guard.panelListen` | array of string (ip-address-port) | no |  |
| `guard.via` | object | no |  |
| `guard.via.exposureId` | string | yes |  |
| `guard.via.kind` | string | yes |  |
| `guard.via.listenerAddr` | string (ip-address-port) | yes |  |
| `guard.via.proxyAddr` | string (ip-address) | yes |  |
| `guard.via.public` | array of string (ip-address-port) | yes |  |
| `name` | string | yes | The full name the record has now. |
| `overrides` | array of string | no |  |
| `record` | string | yes | The record's id, as cloudflare.record.list gives it. |
| `zone` | string | yes | The domain: its name or its id at Cloudflare. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes | The id the record had. |
| `name` | string | yes | Its full name. |
| `type` | string | yes | Its kind. |
| `zone` | object | yes | The domain. |
| `zone.editable` | boolean | yes | Whether records of the domain can be changed here. |
| `zone.id` | string | yes | The domain's id at Cloudflare. |
| `zone.name` | string | yes | The domain's name; an international one in Punycode, as in the names of its records. |
| `zone.paused` | boolean | yes | Cloudflare answers for the domain, but proxies none of its records. |
| `zone.reason` | string | yes | Why they cannot: status, partial, secondary or internal, and from cloudflare.record.list also large (more than 5,000 records) or names (it is not known which names Darkpanel uses itself). Empty when they can. |
| `zone.status` | string | yes | Cloudflare's word for the domain's state: initializing, pending, active or moved. |
| `zone.type` | string | yes | Who answers for the domain: full is Cloudflare alone; partial, secondary and internal are others. |

## cloudflare.record.list v1

List the DNS records of a domain.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/cloudflare.record.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | no | Only the records of this full name. |
| `type` | string | no | Only the records of this kind, such as A. |
| `zone` | string | yes | The domain: its name or its id at Cloudflare. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `readAt` | string (date-time) | yes | When Cloudflare answered. |
| `records` | array of object | yes | Its records in the order of their names, at most 5,000. |
| `records[].changeId` | string | yes | The change that made the record here; empty when none did. |
| `records[].comment` | string | yes | The comment, without the mark that Darkpanel puts on its own records. |
| `records[].content` | string | yes | Its value as text. That of a TXT record is quoted strings. |
| `records[].createdOn` | string (date-time) | yes | When it was made. |
| `records[].flags` | integer or null | yes |  |
| `records[].hiddenBy` | string | yes | The delegated name whose name servers answer instead of this record; empty when none does. |
| `records[].id` | string | yes | The record's id at Cloudflare. |
| `records[].lock` | object or null | yes |  |
| `records[].modifiedOn` | string (date-time) | yes | When it was changed last. |
| `records[].name` | string | yes | Its full name. |
| `records[].port` | integer or null | yes |  |
| `records[].priority` | integer or null | yes |  |
| `records[].proxiable` | boolean | yes | Whether Cloudflare can proxy the value the record has. |
| `records[].proxied` | boolean | yes | Whether the record asks for Cloudflare's proxy. |
| `records[].tag` | string | yes | The tag of a CAA record. |
| `records[].target` | string | yes | The host of an SRV record. |
| `records[].throughProxy` | boolean | yes | Whether visitors of the name pass the proxy now: a domain that is paused or not active proxies nothing, and one proxied record is enough for all addresses of its name. |
| `records[].ttl` | integer | yes | How many seconds resolvers may keep it; 1 is automatic. |
| `records[].type` | string | yes | Its kind, such as A. |
| `records[].value` | string | yes | The value of a CAA record. |
| `records[].weight` | integer or null | yes |  |
| `total` | integer | yes | How many records the domain holds. |
| `truncated` | boolean | yes | The domain holds more records than were read. |
| `zone` | object | yes | The domain. |
| `zone.editable` | boolean | yes | Whether records of the domain can be changed here. |
| `zone.id` | string | yes | The domain's id at Cloudflare. |
| `zone.name` | string | yes | The domain's name; an international one in Punycode, as in the names of its records. |
| `zone.paused` | boolean | yes | Cloudflare answers for the domain, but proxies none of its records. |
| `zone.reason` | string | yes | Why they cannot: status, partial, secondary or internal, and from cloudflare.record.list also large (more than 5,000 records) or names (it is not known which names Darkpanel uses itself). Empty when they can. |
| `zone.status` | string | yes | Cloudflare's word for the domain's state: initializing, pending, active or moved. |
| `zone.type` | string | yes | Who answers for the domain: full is Cloudflare alone; partial, secondary and internal are others. |

## cloudflare.record.update v1

Change a DNS record of a domain of the connected Cloudflare account.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/cloudflare.record.update/v1/plan` |
| apply | `POST /api/v1/actions/cloudflare.record.update/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `comment` | string | no | A comment of at most 100 characters, seen here and in the Cloudflare account; an empty one is removed. |
| `content` | string | no | The value of an A, AAAA, CNAME, MX, TXT or NS record: an address, a host name or a text. A text that begins with a quote is read as quoted strings. |
| `flags` | integer | no | The flags of a CAA record, 0 to 255. A new one has 0 unless told otherwise. |
| `guard` | object | no |  |
| `guard.agentListen` | array of string (ip-address-port) | no |  |
| `guard.agentPeers` | array of string (ip-address) | no |  |
| `guard.client` | object | no |  |
| `guard.client.addr` | string (ip-address) | yes |  |
| `guard.client.port` | integer | yes |  |
| `guard.complete` | boolean | no |  |
| `guard.panelListen` | array of string (ip-address-port) | no |  |
| `guard.via` | object | no |  |
| `guard.via.exposureId` | string | yes |  |
| `guard.via.kind` | string | yes |  |
| `guard.via.listenerAddr` | string (ip-address-port) | yes |  |
| `guard.via.proxyAddr` | string (ip-address) | yes |  |
| `guard.via.public` | array of string (ip-address-port) | yes |  |
| `name` | string | yes | The full name the record has now. |
| `newName` | string | no | The full name it gets. |
| `overrides` | array of string | no |  |
| `port` | integer | no | The port of an SRV record, 0 to 65535. |
| `priority` | integer | no | The priority of an MX or SRV record, 0 to 65535. |
| `proxied` | boolean | no | Whether visitors of an A, AAAA or CNAME record go through Cloudflare's proxy. A new record is not proxied unless told otherwise. |
| `record` | string | yes | The record's id, as cloudflare.record.list gives it. |
| `tag` | string | no | What a CAA record is about: certificates, wildcard certificates, or where refused requests are reported. Values: issue, issuewild, iodef. |
| `target` | string | no | The host of an SRV record; a single dot says that there is no such service. |
| `ttl` | integer | no | How many seconds resolvers may keep the record, 60 to 86400; 1 is automatic, which a new record has and a proxied one always has. |
| `value` | string | no | The value of a CAA record, such as letsencrypt.org; for iodef a mailto:, http: or https: address. |
| `weight` | integer | no | The weight of an SRV record, 0 to 65535. |
| `zone` | string | yes | The domain: its name or its id at Cloudflare. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `record` | object | yes | The record as Cloudflare stored it. |
| `record.changeId` | string | yes | The change that made the record here; empty when none did. |
| `record.comment` | string | yes | The comment, without the mark that Darkpanel puts on its own records. |
| `record.content` | string | yes | Its value as text. That of a TXT record is quoted strings. |
| `record.createdOn` | string (date-time) | yes | When it was made. |
| `record.flags` | integer or null | yes |  |
| `record.hiddenBy` | string | yes | The delegated name whose name servers answer instead of this record; empty when none does. |
| `record.id` | string | yes | The record's id at Cloudflare. |
| `record.lock` | object or null | yes |  |
| `record.modifiedOn` | string (date-time) | yes | When it was changed last. |
| `record.name` | string | yes | Its full name. |
| `record.port` | integer or null | yes |  |
| `record.priority` | integer or null | yes |  |
| `record.proxiable` | boolean | yes | Whether Cloudflare can proxy the value the record has. |
| `record.proxied` | boolean | yes | Whether the record asks for Cloudflare's proxy. |
| `record.tag` | string | yes | The tag of a CAA record. |
| `record.target` | string | yes | The host of an SRV record. |
| `record.throughProxy` | boolean | yes | Whether visitors of the name pass the proxy now: a domain that is paused or not active proxies nothing, and one proxied record is enough for all addresses of its name. |
| `record.ttl` | integer | yes | How many seconds resolvers may keep it; 1 is automatic. |
| `record.type` | string | yes | Its kind, such as A. |
| `record.value` | string | yes | The value of a CAA record. |
| `record.weight` | integer or null | yes |  |
| `zone` | object | yes | The domain. |
| `zone.editable` | boolean | yes | Whether records of the domain can be changed here. |
| `zone.id` | string | yes | The domain's id at Cloudflare. |
| `zone.name` | string | yes | The domain's name; an international one in Punycode, as in the names of its records. |
| `zone.paused` | boolean | yes | Cloudflare answers for the domain, but proxies none of its records. |
| `zone.reason` | string | yes | Why they cannot: status, partial, secondary or internal, and from cloudflare.record.list also large (more than 5,000 records) or names (it is not known which names Darkpanel uses itself). Empty when they can. |
| `zone.status` | string | yes | Cloudflare's word for the domain's state: initializing, pending, active or moved. |
| `zone.type` | string | yes | Who answers for the domain: full is Cloudflare alone; partial, secondary and internal are others. |

## cloudflare.tunnel.adopt v1

Accept a Cloudflare tunnel's current configuration as expected.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/cloudflare.tunnel.adopt/v1/plan` |
| apply | `POST /api/v1/actions/cloudflare.tunnel.adopt/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `tunnel` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes |  |
| `name` | string | yes |  |

## cloudflare.tunnel.create v1

Create a remotely managed Cloudflare tunnel.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/cloudflare.tunnel.create/v1/plan` |
| apply | `POST /api/v1/actions/cloudflare.tunnel.create/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes |  |
| `name` | string | yes |  |

## cloudflare.tunnel.delete v1

Delete a managed Cloudflare tunnel.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/cloudflare.tunnel.delete/v1/plan` |
| apply | `POST /api/v1/actions/cloudflare.tunnel.delete/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `tunnel` | string | yes |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes |  |
| `name` | string | yes |  |

## cloudflare.tunnel.list v1

List the managed Cloudflare tunnels.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/cloudflare.tunnel.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `tunnels` | array of object | yes |  |
| `tunnels[].connections` | array of object or null | yes |  |
| `tunnels[].createdAt` | string (date-time) | yes |  |
| `tunnels[].drift` | boolean | yes |  |
| `tunnels[].hostnames` | integer | yes |  |
| `tunnels[].id` | string | yes |  |
| `tunnels[].name` | string | yes |  |
| `tunnels[].status` | string | yes |  |

## cloudflare.zone.export v1

Export the DNS records of a domain as a BIND zone file.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/cloudflare.zone.export/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `zone` | string | yes | The domain: its name or its id at Cloudflare. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `readAt` | string (date-time) | yes | When Cloudflare answered. |
| `text` | string | yes | Its records as a BIND zone file, without the SOA record and the domain's own NS records. |
| `zone` | object | yes | The domain. |
| `zone.editable` | boolean | yes | Whether records of the domain can be changed here. |
| `zone.id` | string | yes | The domain's id at Cloudflare. |
| `zone.name` | string | yes | The domain's name; an international one in Punycode, as in the names of its records. |
| `zone.paused` | boolean | yes | Cloudflare answers for the domain, but proxies none of its records. |
| `zone.reason` | string | yes | Why they cannot: status, partial, secondary or internal, and from cloudflare.record.list also large (more than 5,000 records) or names (it is not known which names Darkpanel uses itself). Empty when they can. |
| `zone.status` | string | yes | Cloudflare's word for the domain's state: initializing, pending, active or moved. |
| `zone.type` | string | yes | Who answers for the domain: full is Cloudflare alone; partial, secondary and internal are others. |

## cloudflare.zone.get v1

Show a domain of the connected Cloudflare account and the last changes of its records.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/cloudflare.zone.get/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `zone` | string | yes | The domain: its name or its id at Cloudflare. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `changes` | array of object | yes | The 10 newest changes of the domain's records made here, newest first, those of tunnel host names included. |
| `changes[].at` | string (date-time) | yes | When it was made. |
| `changes[].changeId` | string | yes | The change's id. |
| `changes[].kind` | string | yes | What it does to the record. Values: create, update, delete. |
| `changes[].name` | string | yes | The record's name after the change, or before its deletion. |
| `changes[].state` | string | yes | The state of the change. |
| `changes[].type` | string | yes | The kind of the record, such as A. |
| `dnssec` | string | yes | The state of DNSSEC: active, pending, pending-disabled, disabled, error or unknown. |
| `nameServers` | array of string | yes | The name servers Cloudflare gave the domain. |
| `quota` | integer or null | yes |  |
| `readAt` | string (date-time) | yes | When Cloudflare answered. |
| `records` | integer or null | yes |  |
| `zone` | object | yes | The domain. |
| `zone.editable` | boolean | yes | Whether records of the domain can be changed here. |
| `zone.id` | string | yes | The domain's id at Cloudflare. |
| `zone.name` | string | yes | The domain's name; an international one in Punycode, as in the names of its records. |
| `zone.paused` | boolean | yes | Cloudflare answers for the domain, but proxies none of its records. |
| `zone.reason` | string | yes | Why they cannot: status, partial, secondary or internal, and from cloudflare.record.list also large (more than 5,000 records) or names (it is not known which names Darkpanel uses itself). Empty when they can. |
| `zone.status` | string | yes | Cloudflare's word for the domain's state: initializing, pending, active or moved. |
| `zone.type` | string | yes | Who answers for the domain: full is Cloudflare alone; partial, secondary and internal are others. |

## cloudflare.zone.list v1

List the domains of the connected Cloudflare account.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/cloudflare.zone.list/v1/read` |

Minimum scope: `read`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `readAt` | string (date-time) | yes | When Cloudflare answered. |
| `zones` | array of object | yes | The domains the token may read, in the order of their names. |
| `zones[].editable` | boolean | yes | Whether records of the domain can be changed here. |
| `zones[].id` | string | yes | The domain's id at Cloudflare. |
| `zones[].name` | string | yes | The domain's name; an international one in Punycode, as in the names of its records. |
| `zones[].paused` | boolean | yes | Cloudflare answers for the domain, but proxies none of its records. |
| `zones[].reason` | string | yes | Why they cannot: status, partial, secondary or internal, and from cloudflare.record.list also large (more than 5,000 records) or names (it is not known which names Darkpanel uses itself). Empty when they can. |
| `zones[].status` | string | yes | Cloudflare's word for the domain's state: initializing, pending, active or moved. |
| `zones[].type` | string | yes | Who answers for the domain: full is Cloudflare alone; partial, secondary and internal are others. |
