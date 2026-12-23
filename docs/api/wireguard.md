# wireguard API

Back to the [API reference](README.md).

## wireguard.device.add v1

Add a phone or another machine without an agent to a network. The answer holds its configuration, once.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/wireguard.device.add/v1/plan` |
| apply | `POST /api/v1/actions/wireguard.device.add/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hosts` | array of string | yes | The ids of the hosts it reaches. Each needs an address the device can reach. |
| `name` | string | yes | Up to 31 lower-case letters, digits and hyphens, starting with a letter or digit; unique in the network. |
| `network` | string | yes | The network's name. |
| `publicKey` | string | no | The public key of a pair the device made itself, 44 characters. Left out, Darkpanel makes the pair and shows the private key once, in the configuration. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `address` | string | yes | Its address in the network. |
| `config` | string | yes | The configuration for the device's WireGuard app. It is shown once: Darkpanel does not keep the private key in it. Secret. |
| `hosts` | array of object | yes |  |
| `hosts[].endpoint` | string | yes | Where the device reaches it. |
| `hosts[].host` | string | yes | Its name. |
| `hosts[].publicKey` | string | yes |  |
| `name` | string | yes |  |

## wireguard.device.remove v1

Take a device out of a network.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/wireguard.device.remove/v1/plan` |
| apply | `POST /api/v1/actions/wireguard.device.remove/v1/apply` |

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
| `name` | string | yes | The device's name. |
| `network` | string | yes | The network's name. |
| `overrides` | array of string | no |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `address` | string | yes | Its address in the network. |
| `createdAt` | string (date-time) | yes |  |
| `detail` | string | yes | The state in words. |
| `hosts` | array of object | yes | The hosts it is attached to, by name. |
| `hosts[].hint` | string | yes | What to do about it, or what may be the cause. |
| `hosts[].host` | string | yes | The host's name. |
| `hosts[].hostId` | string | yes |  |
| `hosts[].rx` | integer | yes | The bytes the host received from it. |
| `hosts[].seenAt` | string (date-time) or null | yes |  |
| `hosts[].state` | string | yes | Values: removed, connected, old-key, old-address, blocked, seen, never. |
| `hosts[].tx` | integer | yes | The bytes the host sent to it. |
| `hosts[].why` | string | yes | The state in words. |
| `name` | string | yes |  |
| `publicKey` | string | yes |  |
| `seenAt` | string (date-time) or null | yes |  |
| `state` | string | yes | removed: a host still lets it in; old-key and old-address: its configuration names an old key or address of a host; blocked: it cannot reach a host now; seen: it was connected before. Values: removed, connected, old-key, old-address, blocked, seen, never. |

## wireguard.host.add v1

Add a host to a network.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/wireguard.host.add/v1/plan` |
| apply | `POST /api/v1/actions/wireguard.host.add/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `endpoint` | string | no | Where the other hosts reach it: a public or private IP address, with or without a port, such as 203.0.113.7:51820 or [2001:db8::7]:51820, or none for a host that only connects to others. Left out, the first one that wireguard.host.list proposes. |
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
| `hostId` | string | yes | A host that is online and not in the network. |
| `network` | string | yes | The network's name. |
| `overrides` | array of string | no |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `address` | string | yes | Its address in the network. |
| `controllerPath` | boolean | yes | Whether its agent reaches the controller through this network. |
| `detail` | string | yes | The state in words, with what the host said. |
| `devicesRule` | string | yes | The rule that lets its devices in to every port. Values: placed, other, deleted, refused, none. |
| `docker` | string | yes | Whether it runs Docker, whose published ports the switches of the network do not close; empty until it has answered. Values: , absent, present, silent. |
| `endpoint` | string | yes | Where the others reach it; empty for a host that only connects to them. |
| `endpointKind` | string | yes | own: on an interface of the host; private: in a private network; seen: of the router or provider in front of it, which has to pass the port on. Values: , own, private, seen. |
| `firewall` | string | yes | What keeps the others from ports that are not open to everyone. off: nothing does; unmanaged: Darkpanel does not manage its firewall, or it has none; empty until it has answered. Values: , on, off, unmanaged. |
| `host` | string | yes | Its name. |
| `hostId` | string | yes |  |
| `hostsRule` | string | yes | The rule that lets the other hosts in to every port. Values: placed, other, deleted, refused, none. |
| `peers` | array of object | yes | Its connections, to the hosts first. |
| `peers[].device` | string | yes | The name of the device; empty for a host. |
| `peers[].endpoint` | string | yes | Where the host reaches the other end now; empty when it does not know. |
| `peers[].handshakeAt` | string (date-time) or null | yes |  |
| `peers[].hint` | string | yes | What to do about it, or what may be the cause. |
| `peers[].host` | string | yes | The name of the other host; empty for a device. |
| `peers[].rx` | integer | yes | The bytes received since the interface was made. |
| `peers[].state` | string | yes | For a host connected, unknown, waiting, impossible, connecting or down; for a device removed, connected, old-key, old-address, blocked, seen or never. |
| `peers[].tx` | integer | yes | The bytes sent since the interface was made. |
| `peers[].why` | string | yes | Why it is not connected, in words. |
| `port` | integer | yes | The UDP port it listens on. |
| `portRule` | string | yes | The firewall rule for its UDP port. other: another rule has the same content; deleted: somebody deleted it; none: it needs no such rule. Values: placed, other, deleted, refused, none. |
| `portState` | string | yes | Whether its firewall lets the others in. other: by another rule than Darkpanel's; off: the firewall is off; unmanaged: Darkpanel does not manage it; none: it has no address, so nobody has to. Values: open, other, closed, unknown, off, unmanaged, none. |
| `publicKey` | string | yes | Empty until the host has made its key. |
| `readAt` | string (date-time) or null | yes |  |
| `retryAt` | string (date-time) or null | yes |  |
| `since` | string (date-time) or null | yes |  |
| `state` | string | yes | offline: the agent is not connected; silent: it is connected and does not answer; old: it does not know this module, or the controller does not support its version; off: the module is turned off there; key: it uses a key the others do not know; refused: it refused the change; firewall: its firewall refused a rule; working: it is being set up. Values: revoked, offline, silent, old, off, key, refused, firewall, working, current. |
| `suggestEndpoint` | string | yes | Where the others reach it instead of at its address; empty without such a place. |
| `suggestMtu` | integer | yes | The MTU the network would need for this host; 0 when the one it has will do. |

## wireguard.host.check v1

Whether this host can join a WireGuard network, and where others may reach it.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/wireguard.host.check/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `name` | string | no |  |
| `port` | integer | no |  |
| `range` | string (ip-prefix) | no |  |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `addresses` | array of object | yes | Its addresses, without those of loopback, WireGuard, Tailscale and Docker's networks. |
| `addresses[].address` | string (ip-prefix) | yes | With the length of its network. |
| `addresses[].default` | boolean | yes | Whether the default route leaves through the interface. |
| `addresses[].interface` | string | yes |  |
| `addresses[].mtu` | integer | yes | Of the interface. |
| `docker` | string | yes | Values: absent, present, silent. |
| `families` | array of string | yes | The address families it has a default route for. |
| `firewall` | object | yes |  |
| `firewall.active` | boolean | yes |  |
| `firewall.installed` | boolean | yes |  |
| `kernel` | string | yes | Whether the kernel has WireGuard. container: this host is a container, and the machine it runs on has not loaded it. Values: yes, container, no. |
| `networks` | array of object | yes | The networks it holds. |
| `networks[].name` | string | yes |  |
| `networks[].network` | string | yes | The network's id. |
| `networks[].sshSessions` | integer | yes | How many SSH sessions to the host run through it. |
| `problems` | array of object | yes | What keeps it from joining the asked network. wireguard.port_in_use keeps it from nothing, since it gets another port, and says who has the asked one. |
| `problems[].code` | string | yes | Such as wireguard.range_in_use. |
| `problems[].detail` | string | yes | In words. |
| `taken` | array of string (ip-prefix) | yes | The networks it uses, and as /32 the addresses it has to go on reaching. |
| `udpPorts` | array of integer | yes | The UDP ports in use from the asked one on. |

## wireguard.host.clear v1

Take a network off a host that is no part of it here.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/wireguard.host.clear/v1/plan` |
| apply | `POST /api/v1/actions/wireguard.host.clear/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostId` | string | yes | The host that still has it. |
| `network` | string | yes | The id of the network, as wireguard.host.get shows it. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `detail` | string | yes | The state in words. |
| `host` | string | yes | The host's name. |
| `hostId` | string | yes |  |
| `name` | string | yes | The network's name. |
| `network` | string | yes | The network's id. |
| `retryAt` | string (date-time) or null | yes |  |
| `state` | string | yes | working: the host is about to be told; the others as for a host of a network. Values: working, offline, silent, old, off, refused, revoked. |

## wireguard.host.get v1

Show the networks of a host, and what WireGuard interfaces it has beside them.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/wireguard.host.get/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostId` | string | yes |  |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `networks` | array of object | yes | The networks it is in. |
| `networks[].address` | string | yes | Its address in the network. |
| `networks[].controllerPath` | boolean | yes | Whether its agent reaches the controller through this network. |
| `networks[].detail` | string | yes | The state in words, with what the host said. |
| `networks[].devicesRule` | string | yes | The rule that lets its devices in to every port. Values: placed, other, deleted, refused, none. |
| `networks[].docker` | string | yes | Whether it runs Docker, whose published ports the switches of the network do not close; empty until it has answered. Values: , absent, present, silent. |
| `networks[].endpoint` | string | yes | Where the others reach it; empty for a host that only connects to them. |
| `networks[].endpointKind` | string | yes | own: on an interface of the host; private: in a private network; seen: of the router or provider in front of it, which has to pass the port on. Values: , own, private, seen. |
| `networks[].firewall` | string | yes | What keeps the others from ports that are not open to everyone. off: nothing does; unmanaged: Darkpanel does not manage its firewall, or it has none; empty until it has answered. Values: , on, off, unmanaged. |
| `networks[].host` | string | yes | Its name. |
| `networks[].hostId` | string | yes |  |
| `networks[].hostsRule` | string | yes | The rule that lets the other hosts in to every port. Values: placed, other, deleted, refused, none. |
| `networks[].name` | string | yes | The network's name. |
| `networks[].network` | string | yes | The network's id. |
| `networks[].peers` | array of object | yes | Its connections, to the hosts first. |
| `networks[].peers[].device` | string | yes | The name of the device; empty for a host. |
| `networks[].peers[].endpoint` | string | yes | Where the host reaches the other end now; empty when it does not know. |
| `networks[].peers[].handshakeAt` | string (date-time) or null | yes |  |
| `networks[].peers[].hint` | string | yes | What to do about it, or what may be the cause. |
| `networks[].peers[].host` | string | yes | The name of the other host; empty for a device. |
| `networks[].peers[].rx` | integer | yes | The bytes received since the interface was made. |
| `networks[].peers[].state` | string | yes | For a host connected, unknown, waiting, impossible, connecting or down; for a device removed, connected, old-key, old-address, blocked, seen or never. |
| `networks[].peers[].tx` | integer | yes | The bytes sent since the interface was made. |
| `networks[].peers[].why` | string | yes | Why it is not connected, in words. |
| `networks[].port` | integer | yes | The UDP port it listens on. |
| `networks[].portRule` | string | yes | The firewall rule for its UDP port. other: another rule has the same content; deleted: somebody deleted it; none: it needs no such rule. Values: placed, other, deleted, refused, none. |
| `networks[].portState` | string | yes | Whether its firewall lets the others in. other: by another rule than Darkpanel's; off: the firewall is off; unmanaged: Darkpanel does not manage it; none: it has no address, so nobody has to. Values: open, other, closed, unknown, off, unmanaged, none. |
| `networks[].publicKey` | string | yes | Empty until the host has made its key. |
| `networks[].range` | string | yes |  |
| `networks[].readAt` | string (date-time) or null | yes |  |
| `networks[].retryAt` | string (date-time) or null | yes |  |
| `networks[].since` | string (date-time) or null | yes |  |
| `networks[].state` | string | yes | offline: the agent is not connected; silent: it is connected and does not answer; old: it does not know this module, or the controller does not support its version; off: the module is turned off there; key: it uses a key the others do not know; refused: it refused the change; firewall: its firewall refused a rule; working: it is being set up. Values: revoked, offline, silent, old, off, key, refused, firewall, working, current. |
| `networks[].suggestEndpoint` | string | yes | Where the others reach it instead of at its address; empty without such a place. |
| `networks[].suggestMtu` | integer | yes | The MTU the network would need for this host; 0 when the one it has will do. |
| `others` | array of object | yes | Networks it holds that are no part of this fleet, such as those of another controller. |
| `others[].foreign` | boolean | yes | Whether it was set up for another host, of which this one is a copy. |
| `others[].name` | string | yes | The network's name. |
| `others[].network` | string | yes | The network's id. |
| `others[].range` | string | yes |  |
| `removals` | array of object | yes | What it still has to take down. |
| `removals[].detail` | string | yes | The state in words. |
| `removals[].host` | string | yes | The host's name. |
| `removals[].hostId` | string | yes |  |
| `removals[].name` | string | yes | The network's name. |
| `removals[].network` | string | yes | The network's id. |
| `removals[].retryAt` | string (date-time) or null | yes |  |
| `removals[].state` | string | yes | working: the host is about to be told; the others as for a host of a network. Values: working, offline, silent, old, off, refused, revoked. |
| `unmanaged` | array of object | yes | WireGuard interfaces made outside Darkpanel, which it leaves alone. |
| `unmanaged[].interface` | string | yes |  |
| `unmanaged[].peers` | integer | yes | How many peers it has. |
| `unmanaged[].port` | integer | yes | Its UDP port. |
| `unread` | string | yes | Why the host did not answer, so that others and unmanaged say nothing; empty when it did. |

## wireguard.host.list v1

Ask the hosts whether they can join a network, and where the others may reach them.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/wireguard.host.list/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `network` | string | no | The name of a network to add a host to: each host then says whether the network fits there. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `hosts` | array of object | yes | The enrolled hosts, by name. |
| `hosts[].endpoints` | array of object | yes | Where the other hosts may reach it, the best first. |
| `hosts[].endpoints[].kind` | string | yes | own: on an interface of the host; private: in a private network it shares with another host; seen: of the router or provider in front of it, which has to pass the port on. Values: own, private, seen. |
| `hosts[].endpoints[].value` | string | yes | An IP address, without a port. |
| `hosts[].hostId` | string | yes |  |
| `hosts[].name` | string | yes |  |
| `hosts[].reason` | string | yes | Why it cannot be added, in words; empty when it can. |
| `hosts[].state` | string | yes | member: it is in the network; silent: it did not answer in time; old: its agent does not know this module; off: the module is turned off there; container: the machine it runs on has not loaded WireGuard; unsupported: its kernel has none; refused: the network's range or name does not fit there. Values: ready, member, offline, silent, old, off, container, unsupported, refused. |

## wireguard.host.remove v1

Take a host out of a network, and the devices with it that have no other host.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/wireguard.host.remove/v1/plan` |
| apply | `POST /api/v1/actions/wireguard.host.remove/v1/apply` |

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
| `hostId` | string | yes | A host of the network. |
| `network` | string | yes | The network's name. |
| `overrides` | array of string | no |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `address` | string | yes | Its address in the network. |
| `controllerPath` | boolean | yes | Whether its agent reaches the controller through this network. |
| `detail` | string | yes | The state in words, with what the host said. |
| `devicesRule` | string | yes | The rule that lets its devices in to every port. Values: placed, other, deleted, refused, none. |
| `docker` | string | yes | Whether it runs Docker, whose published ports the switches of the network do not close; empty until it has answered. Values: , absent, present, silent. |
| `endpoint` | string | yes | Where the others reach it; empty for a host that only connects to them. |
| `endpointKind` | string | yes | own: on an interface of the host; private: in a private network; seen: of the router or provider in front of it, which has to pass the port on. Values: , own, private, seen. |
| `firewall` | string | yes | What keeps the others from ports that are not open to everyone. off: nothing does; unmanaged: Darkpanel does not manage its firewall, or it has none; empty until it has answered. Values: , on, off, unmanaged. |
| `host` | string | yes | Its name. |
| `hostId` | string | yes |  |
| `hostsRule` | string | yes | The rule that lets the other hosts in to every port. Values: placed, other, deleted, refused, none. |
| `peers` | array of object | yes | Its connections, to the hosts first. |
| `peers[].device` | string | yes | The name of the device; empty for a host. |
| `peers[].endpoint` | string | yes | Where the host reaches the other end now; empty when it does not know. |
| `peers[].handshakeAt` | string (date-time) or null | yes |  |
| `peers[].hint` | string | yes | What to do about it, or what may be the cause. |
| `peers[].host` | string | yes | The name of the other host; empty for a device. |
| `peers[].rx` | integer | yes | The bytes received since the interface was made. |
| `peers[].state` | string | yes | For a host connected, unknown, waiting, impossible, connecting or down; for a device removed, connected, old-key, old-address, blocked, seen or never. |
| `peers[].tx` | integer | yes | The bytes sent since the interface was made. |
| `peers[].why` | string | yes | Why it is not connected, in words. |
| `port` | integer | yes | The UDP port it listens on. |
| `portRule` | string | yes | The firewall rule for its UDP port. other: another rule has the same content; deleted: somebody deleted it; none: it needs no such rule. Values: placed, other, deleted, refused, none. |
| `portState` | string | yes | Whether its firewall lets the others in. other: by another rule than Darkpanel's; off: the firewall is off; unmanaged: Darkpanel does not manage it; none: it has no address, so nobody has to. Values: open, other, closed, unknown, off, unmanaged, none. |
| `publicKey` | string | yes | Empty until the host has made its key. |
| `readAt` | string (date-time) or null | yes |  |
| `retryAt` | string (date-time) or null | yes |  |
| `since` | string (date-time) or null | yes |  |
| `state` | string | yes | offline: the agent is not connected; silent: it is connected and does not answer; old: it does not know this module, or the controller does not support its version; off: the module is turned off there; key: it uses a key the others do not know; refused: it refused the change; firewall: its firewall refused a rule; working: it is being set up. Values: revoked, offline, silent, old, off, key, refused, firewall, working, current. |
| `suggestEndpoint` | string | yes | Where the others reach it instead of at its address; empty without such a place. |
| `suggestMtu` | integer | yes | The MTU the network would need for this host; 0 when the one it has will do. |

## wireguard.host.status v1

The WireGuard networks this host holds, with their peers and firewall rules.

| Operation | Request |
|---|---|
| read | `POST /api/v1/hosts/{host}/actions/wireguard.host.status/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `addresses` | array of object | yes | As wireguard.host.check lists them; none from a host without a network and without a WireGuard interface. |
| `addresses[].address` | string (ip-prefix) | yes | With the length of its network. |
| `addresses[].default` | boolean | yes | Whether the default route leaves through the interface. |
| `addresses[].interface` | string | yes |  |
| `addresses[].mtu` | integer | yes | Of the interface. |
| `docker` | string | yes | Values: absent, present, silent. |
| `families` | array of string | yes | The address families it has a default route for. |
| `firewall` | object | yes |  |
| `firewall.active` | boolean | yes |  |
| `firewall.installed` | boolean | yes |  |
| `networks` | array of object | yes | The networks it holds. |
| `networks[].address` | string (ip-prefix) | yes |  |
| `networks[].bootUnit` | boolean | yes | Whether the unit that brings it back at boot is as this version of Darkpanel writes it, turned on and active. |
| `networks[].difference` | string | yes | In what it differs, in words. |
| `networks[].foreign` | boolean | yes | Whether the host's record of it was made for another host, of which this one is a copy. |
| `networks[].hasUnit` | boolean | yes | Whether that unit has a file at all. An uninstall takes it away, with the firewall rules. |
| `networks[].mtu` | integer | yes |  |
| `networks[].name` | string | yes |  |
| `networks[].network` | string | yes | The network's id. |
| `networks[].pathMtu` | integer | yes | The smallest MTU of the interfaces through which it reaches its peers; 0 without a peer that has an address. |
| `networks[].peers` | array of object | yes |  |
| `networks[].peers[].endpoint` | string (ip-address-port) | no | Where the kernel reaches it; left out when it does not know. |
| `networks[].peers[].handshakeAge` | integer or null | yes |  |
| `networks[].peers[].publicKey` | string | yes |  |
| `networks[].peers[].rx` | integer | yes | The bytes received from it since the interface was made. |
| `networks[].peers[].tx` | integer | yes | The bytes sent to it since the interface was made. |
| `networks[].port` | integer | yes |  |
| `networks[].portOpen` | string | yes | Whether the firewall lets the peers in to the port. Values: yes, no, unknown. |
| `networks[].publicKey` | string | yes | The public key it uses. |
| `networks[].revision` | string | yes | The revision it was last given; empty after a cut. |
| `networks[].rules` | object | yes |  |
| `networks[].rules.devices` | string | yes | The rule that lets devices in to every port. Values: held, other, part, changed, missing. |
| `networks[].rules.hosts` | string | yes | The rule that lets hosts in to every port. Values: held, other, part, changed, missing. |
| `networks[].rules.port` | string | yes | The rule for the UDP port. other: another rule of the host has the same content; part: it is there for IPv4 or for IPv6 alone; changed: it is there with another content, such as the port of before. Values: held, other, part, changed, missing. |
| `networks[].state` | string | yes | Whether the interface is as the record has it. Values: up, missing, different. |
| `strayRules` | array of object | yes | Darkpanel's firewall rules of WireGuard networks that it does not hold. |
| `strayRules[].id` | string | yes |  |
| `strayRules[].label` | string | yes |  |
| `unmanaged` | array of object | yes | WireGuard interfaces made outside Darkpanel. |
| `unmanaged[].interface` | string | yes |  |
| `unmanaged[].peers` | integer | yes | How many peers it has. |
| `unmanaged[].port` | integer | yes | Its UDP port. |

## wireguard.host.sync v1

Set a host of a network up again now: end the wait after a refusal, put its firewall rules back and accept the key it uses.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/wireguard.host.sync/v1/plan` |
| apply | `POST /api/v1/actions/wireguard.host.sync/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `hostId` | string | yes | A host of the network. |
| `network` | string | yes | The network's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `address` | string | yes | Its address in the network. |
| `controllerPath` | boolean | yes | Whether its agent reaches the controller through this network. |
| `detail` | string | yes | The state in words, with what the host said. |
| `devicesRule` | string | yes | The rule that lets its devices in to every port. Values: placed, other, deleted, refused, none. |
| `docker` | string | yes | Whether it runs Docker, whose published ports the switches of the network do not close; empty until it has answered. Values: , absent, present, silent. |
| `endpoint` | string | yes | Where the others reach it; empty for a host that only connects to them. |
| `endpointKind` | string | yes | own: on an interface of the host; private: in a private network; seen: of the router or provider in front of it, which has to pass the port on. Values: , own, private, seen. |
| `firewall` | string | yes | What keeps the others from ports that are not open to everyone. off: nothing does; unmanaged: Darkpanel does not manage its firewall, or it has none; empty until it has answered. Values: , on, off, unmanaged. |
| `host` | string | yes | Its name. |
| `hostId` | string | yes |  |
| `hostsRule` | string | yes | The rule that lets the other hosts in to every port. Values: placed, other, deleted, refused, none. |
| `peers` | array of object | yes | Its connections, to the hosts first. |
| `peers[].device` | string | yes | The name of the device; empty for a host. |
| `peers[].endpoint` | string | yes | Where the host reaches the other end now; empty when it does not know. |
| `peers[].handshakeAt` | string (date-time) or null | yes |  |
| `peers[].hint` | string | yes | What to do about it, or what may be the cause. |
| `peers[].host` | string | yes | The name of the other host; empty for a device. |
| `peers[].rx` | integer | yes | The bytes received since the interface was made. |
| `peers[].state` | string | yes | For a host connected, unknown, waiting, impossible, connecting or down; for a device removed, connected, old-key, old-address, blocked, seen or never. |
| `peers[].tx` | integer | yes | The bytes sent since the interface was made. |
| `peers[].why` | string | yes | Why it is not connected, in words. |
| `port` | integer | yes | The UDP port it listens on. |
| `portRule` | string | yes | The firewall rule for its UDP port. other: another rule has the same content; deleted: somebody deleted it; none: it needs no such rule. Values: placed, other, deleted, refused, none. |
| `portState` | string | yes | Whether its firewall lets the others in. other: by another rule than Darkpanel's; off: the firewall is off; unmanaged: Darkpanel does not manage it; none: it has no address, so nobody has to. Values: open, other, closed, unknown, off, unmanaged, none. |
| `publicKey` | string | yes | Empty until the host has made its key. |
| `readAt` | string (date-time) or null | yes |  |
| `retryAt` | string (date-time) or null | yes |  |
| `since` | string (date-time) or null | yes |  |
| `state` | string | yes | offline: the agent is not connected; silent: it is connected and does not answer; old: it does not know this module, or the controller does not support its version; off: the module is turned off there; key: it uses a key the others do not know; refused: it refused the change; firewall: its firewall refused a rule; working: it is being set up. Values: revoked, offline, silent, old, off, key, refused, firewall, working, current. |
| `suggestEndpoint` | string | yes | Where the others reach it instead of at its address; empty without such a place. |
| `suggestMtu` | integer | yes | The MTU the network would need for this host; 0 when the one it has will do. |

## wireguard.host.update v1

Change where the other hosts of a network reach a host.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/wireguard.host.update/v1/plan` |
| apply | `POST /api/v1/actions/wireguard.host.update/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `endpoint` | string | yes | Where the other hosts reach it from now on, as wireguard.host.add takes it. |
| `hostId` | string | yes | A host of the network. |
| `network` | string | yes | The network's name. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `address` | string | yes | Its address in the network. |
| `controllerPath` | boolean | yes | Whether its agent reaches the controller through this network. |
| `detail` | string | yes | The state in words, with what the host said. |
| `devicesRule` | string | yes | The rule that lets its devices in to every port. Values: placed, other, deleted, refused, none. |
| `docker` | string | yes | Whether it runs Docker, whose published ports the switches of the network do not close; empty until it has answered. Values: , absent, present, silent. |
| `endpoint` | string | yes | Where the others reach it; empty for a host that only connects to them. |
| `endpointKind` | string | yes | own: on an interface of the host; private: in a private network; seen: of the router or provider in front of it, which has to pass the port on. Values: , own, private, seen. |
| `firewall` | string | yes | What keeps the others from ports that are not open to everyone. off: nothing does; unmanaged: Darkpanel does not manage its firewall, or it has none; empty until it has answered. Values: , on, off, unmanaged. |
| `host` | string | yes | Its name. |
| `hostId` | string | yes |  |
| `hostsRule` | string | yes | The rule that lets the other hosts in to every port. Values: placed, other, deleted, refused, none. |
| `peers` | array of object | yes | Its connections, to the hosts first. |
| `peers[].device` | string | yes | The name of the device; empty for a host. |
| `peers[].endpoint` | string | yes | Where the host reaches the other end now; empty when it does not know. |
| `peers[].handshakeAt` | string (date-time) or null | yes |  |
| `peers[].hint` | string | yes | What to do about it, or what may be the cause. |
| `peers[].host` | string | yes | The name of the other host; empty for a device. |
| `peers[].rx` | integer | yes | The bytes received since the interface was made. |
| `peers[].state` | string | yes | For a host connected, unknown, waiting, impossible, connecting or down; for a device removed, connected, old-key, old-address, blocked, seen or never. |
| `peers[].tx` | integer | yes | The bytes sent since the interface was made. |
| `peers[].why` | string | yes | Why it is not connected, in words. |
| `port` | integer | yes | The UDP port it listens on. |
| `portRule` | string | yes | The firewall rule for its UDP port. other: another rule has the same content; deleted: somebody deleted it; none: it needs no such rule. Values: placed, other, deleted, refused, none. |
| `portState` | string | yes | Whether its firewall lets the others in. other: by another rule than Darkpanel's; off: the firewall is off; unmanaged: Darkpanel does not manage it; none: it has no address, so nobody has to. Values: open, other, closed, unknown, off, unmanaged, none. |
| `publicKey` | string | yes | Empty until the host has made its key. |
| `readAt` | string (date-time) or null | yes |  |
| `retryAt` | string (date-time) or null | yes |  |
| `since` | string (date-time) or null | yes |  |
| `state` | string | yes | offline: the agent is not connected; silent: it is connected and does not answer; old: it does not know this module, or the controller does not support its version; off: the module is turned off there; key: it uses a key the others do not know; refused: it refused the change; firewall: its firewall refused a rule; working: it is being set up. Values: revoked, offline, silent, old, off, key, refused, firewall, working, current. |
| `suggestEndpoint` | string | yes | Where the others reach it instead of at its address; empty without such a place. |
| `suggestMtu` | integer | yes | The MTU the network would need for this host; 0 when the one it has will do. |

## wireguard.interface.apply v1

Set up this host's end of a WireGuard network, or change it.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/wireguard.interface.apply/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/wireguard.interface.apply/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `address` | string (ip-prefix) | yes | The host's address in the network, with the length of the range. |
| `cut` | boolean | no | Only take away the peers that are not in the list. |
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
| `mtu` | integer | yes |  |
| `name` | string | yes | The network's name. The interface is called wg-\<name\>. |
| `network` | string | yes | The network's id. |
| `overrides` | array of string | no |  |
| `peers` | array of object | yes |  |
| `peers[].address` | string (ip-address) | yes | Its address in the network, the only one it may use. |
| `peers[].endpoint` | string (ip-address-port) | no | Where it is reached; left out when it has to connect by itself. |
| `peers[].keepalive` | integer | no | Seconds between two packets that keep firewalls on the way open; none when left out. |
| `peers[].name` | string | yes | The name of the host or device, for people. |
| `peers[].publicKey` | string | yes |  |
| `port` | integer | yes |  |
| `retireKey` | string | no | A public key the host must not use any more. If it does, it makes a new pair. |
| `revision` | string | yes | Stands for these settings. The host keeps it and answers it, without a meaning for itself. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `network` | string | yes |  |
| `publicKey` | string | yes | The host's public key. The private one stays on the host. |
| `revision` | string | yes | The revision the host holds now; empty after a cut. |

## wireguard.interface.remove v1

Take down this host's end of a WireGuard network.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/hosts/{host}/actions/wireguard.interface.remove/v1/plan` |
| apply | `POST /api/v1/hosts/{host}/actions/wireguard.interface.remove/v1/apply` |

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
| `name` | string | no | The network's name, by which the host finds it when its own record cannot be read. |
| `network` | string | yes | The network's id. |
| `overrides` | array of string | no |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `network` | string | yes |  |

## wireguard.network.create v1

Connect hosts with each other through encrypted tunnels.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/wireguard.network.create/v1/plan` |
| apply | `POST /api/v1/actions/wireguard.network.create/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `devicesOpen` | boolean | no | Whether a device may reach every port of its hosts; false when left out. |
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
| `hosts` | array of object | yes | The hosts to connect. Each has to be online. |
| `hosts[].endpoint` | string | no | Where the other hosts reach it, as wireguard.host.add takes it. |
| `hosts[].hostId` | string | yes |  |
| `hostsOpen` | boolean | no | Whether the hosts may reach every port of each other; true when left out. With false only ports that are open to everyone, and the published ports of containers as the firewall's Docker integration has it. |
| `mtu` | integer | no | The largest packet inside the tunnels. Left out, 80 less than the smallest MTU of the interfaces the hosts reach each other through. |
| `name` | string | yes | Up to 12 lower-case letters, digits and hyphens, starting with a letter and not ending with a hyphen; unique. Each host names its interface after it: wg-office. |
| `overrides` | array of string | no |  |
| `port` | integer | no | The UDP port the hosts listen on. A host where it is taken gets the next free one. Left out, the lowest from 51820 that no other network uses. |
| `range` | string | no | A private IPv4 network from /22 to /27 that no host and no other network uses, such as 10.83.7.0/24. The lower half is for hosts, the upper one for devices. Left out, Darkpanel picks a free /24. |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `connected` | integer | yes | How many pairs of hosts are connected. |
| `createdAt` | string (date-time) | yes |  |
| `devices` | integer | yes | How many devices it has. |
| `devicesOpen` | boolean | yes | Whether a device may reach every port of its hosts. |
| `hosts` | integer | yes | How many hosts it has. |
| `hostsOpen` | boolean | yes | Whether the hosts may reach every port of each other. |
| `mtu` | integer | yes |  |
| `name` | string | yes |  |
| `pairs` | integer | yes | How many pairs of hosts there are, without those that cannot reach each other. |
| `port` | integer | yes | The UDP port of the hosts, but for those where it was taken. |
| `range` | string | yes |  |
| `state` | string | yes | attention: something needs a step; working: a host is being set up; waiting: a host is not there. Values: attention, working, waiting, ok. |
| `stateDetail` | string | yes | What the state is about, in words; empty when there is nothing to add. |

## wireguard.network.delete v1

Delete a network with its devices; the confirmation phrase is its name.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/wireguard.network.delete/v1/plan` |
| apply | `POST /api/v1/actions/wireguard.network.delete/v1/apply` |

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
| `network` | string | yes | The network's name. |
| `overrides` | array of string | no |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `connected` | integer | yes | How many pairs of hosts are connected. |
| `createdAt` | string (date-time) | yes |  |
| `devices` | integer | yes | How many devices it has. |
| `devicesOpen` | boolean | yes | Whether a device may reach every port of its hosts. |
| `hosts` | integer | yes | How many hosts it has. |
| `hostsOpen` | boolean | yes | Whether the hosts may reach every port of each other. |
| `mtu` | integer | yes |  |
| `name` | string | yes |  |
| `pairs` | integer | yes | How many pairs of hosts there are, without those that cannot reach each other. |
| `port` | integer | yes | The UDP port of the hosts, but for those where it was taken. |
| `range` | string | yes |  |
| `state` | string | yes | attention: something needs a step; working: a host is being set up; waiting: a host is not there. Values: attention, working, waiting, ok. |
| `stateDetail` | string | yes | What the state is about, in words; empty when there is nothing to add. |

## wireguard.network.get v1

Show a network with its hosts, its devices and their connections.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/wireguard.network.get/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `network` | string | yes | The network's name. |

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `asOf` | string (date-time) or null | yes |  |
| `devices` | array of object | yes | By name, with those that a host still lets in after they were removed. |
| `devices[].address` | string | yes | Its address in the network. |
| `devices[].createdAt` | string (date-time) | yes |  |
| `devices[].detail` | string | yes | The state in words. |
| `devices[].hosts` | array of object | yes | The hosts it is attached to, by name. |
| `devices[].hosts[].hint` | string | yes | What to do about it, or what may be the cause. |
| `devices[].hosts[].host` | string | yes | The host's name. |
| `devices[].hosts[].hostId` | string | yes |  |
| `devices[].hosts[].rx` | integer | yes | The bytes the host received from it. |
| `devices[].hosts[].seenAt` | string (date-time) or null | yes |  |
| `devices[].hosts[].state` | string | yes | Values: removed, connected, old-key, old-address, blocked, seen, never. |
| `devices[].hosts[].tx` | integer | yes | The bytes the host sent to it. |
| `devices[].hosts[].why` | string | yes | The state in words. |
| `devices[].name` | string | yes |  |
| `devices[].publicKey` | string | yes |  |
| `devices[].seenAt` | string (date-time) or null | yes |  |
| `devices[].state` | string | yes | removed: a host still lets it in; old-key and old-address: its configuration names an old key or address of a host; blocked: it cannot reach a host now; seen: it was connected before. Values: removed, connected, old-key, old-address, blocked, seen, never. |
| `members` | array of object | yes | Its hosts, by name. |
| `members[].address` | string | yes | Its address in the network. |
| `members[].controllerPath` | boolean | yes | Whether its agent reaches the controller through this network. |
| `members[].detail` | string | yes | The state in words, with what the host said. |
| `members[].devicesRule` | string | yes | The rule that lets its devices in to every port. Values: placed, other, deleted, refused, none. |
| `members[].docker` | string | yes | Whether it runs Docker, whose published ports the switches of the network do not close; empty until it has answered. Values: , absent, present, silent. |
| `members[].endpoint` | string | yes | Where the others reach it; empty for a host that only connects to them. |
| `members[].endpointKind` | string | yes | own: on an interface of the host; private: in a private network; seen: of the router or provider in front of it, which has to pass the port on. Values: , own, private, seen. |
| `members[].firewall` | string | yes | What keeps the others from ports that are not open to everyone. off: nothing does; unmanaged: Darkpanel does not manage its firewall, or it has none; empty until it has answered. Values: , on, off, unmanaged. |
| `members[].host` | string | yes | Its name. |
| `members[].hostId` | string | yes |  |
| `members[].hostsRule` | string | yes | The rule that lets the other hosts in to every port. Values: placed, other, deleted, refused, none. |
| `members[].peers` | array of object | yes | Its connections, to the hosts first. |
| `members[].peers[].device` | string | yes | The name of the device; empty for a host. |
| `members[].peers[].endpoint` | string | yes | Where the host reaches the other end now; empty when it does not know. |
| `members[].peers[].handshakeAt` | string (date-time) or null | yes |  |
| `members[].peers[].hint` | string | yes | What to do about it, or what may be the cause. |
| `members[].peers[].host` | string | yes | The name of the other host; empty for a device. |
| `members[].peers[].rx` | integer | yes | The bytes received since the interface was made. |
| `members[].peers[].state` | string | yes | For a host connected, unknown, waiting, impossible, connecting or down; for a device removed, connected, old-key, old-address, blocked, seen or never. |
| `members[].peers[].tx` | integer | yes | The bytes sent since the interface was made. |
| `members[].peers[].why` | string | yes | Why it is not connected, in words. |
| `members[].port` | integer | yes | The UDP port it listens on. |
| `members[].portRule` | string | yes | The firewall rule for its UDP port. other: another rule has the same content; deleted: somebody deleted it; none: it needs no such rule. Values: placed, other, deleted, refused, none. |
| `members[].portState` | string | yes | Whether its firewall lets the others in. other: by another rule than Darkpanel's; off: the firewall is off; unmanaged: Darkpanel does not manage it; none: it has no address, so nobody has to. Values: open, other, closed, unknown, off, unmanaged, none. |
| `members[].publicKey` | string | yes | Empty until the host has made its key. |
| `members[].readAt` | string (date-time) or null | yes |  |
| `members[].retryAt` | string (date-time) or null | yes |  |
| `members[].since` | string (date-time) or null | yes |  |
| `members[].state` | string | yes | offline: the agent is not connected; silent: it is connected and does not answer; old: it does not know this module, or the controller does not support its version; off: the module is turned off there; key: it uses a key the others do not know; refused: it refused the change; firewall: its firewall refused a rule; working: it is being set up. Values: revoked, offline, silent, old, off, key, refused, firewall, working, current. |
| `members[].suggestEndpoint` | string | yes | Where the others reach it instead of at its address; empty without such a place. |
| `members[].suggestMtu` | integer | yes | The MTU the network would need for this host; 0 when the one it has will do. |
| `network` | object | yes |  |
| `network.connected` | integer | yes | How many pairs of hosts are connected. |
| `network.createdAt` | string (date-time) | yes |  |
| `network.devices` | integer | yes | How many devices it has. |
| `network.devicesOpen` | boolean | yes | Whether a device may reach every port of its hosts. |
| `network.hosts` | integer | yes | How many hosts it has. |
| `network.hostsOpen` | boolean | yes | Whether the hosts may reach every port of each other. |
| `network.mtu` | integer | yes |  |
| `network.name` | string | yes |  |
| `network.pairs` | integer | yes | How many pairs of hosts there are, without those that cannot reach each other. |
| `network.port` | integer | yes | The UDP port of the hosts, but for those where it was taken. |
| `network.range` | string | yes |  |
| `network.state` | string | yes | attention: something needs a step; working: a host is being set up; waiting: a host is not there. Values: attention, working, waiting, ok. |
| `network.stateDetail` | string | yes | What the state is about, in words; empty when there is nothing to add. |

## wireguard.network.list v1

List the networks with their states, and what hosts still have to take down.

| Operation | Request |
|---|---|
| read | `POST /api/v1/actions/wireguard.network.list/v1/read` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

This action takes no input fields.

### Output

Returned in the `output` field of the response.

| Field | Type | Required | Description |
|---|---|---|---|
| `asOf` | string (date-time) or null | yes |  |
| `networks` | array of object | yes |  |
| `networks[].connected` | integer | yes | How many pairs of hosts are connected. |
| `networks[].createdAt` | string (date-time) | yes |  |
| `networks[].devices` | integer | yes | How many devices it has. |
| `networks[].devicesOpen` | boolean | yes | Whether a device may reach every port of its hosts. |
| `networks[].hosts` | integer | yes | How many hosts it has. |
| `networks[].hostsOpen` | boolean | yes | Whether the hosts may reach every port of each other. |
| `networks[].mtu` | integer | yes |  |
| `networks[].name` | string | yes |  |
| `networks[].pairs` | integer | yes | How many pairs of hosts there are, without those that cannot reach each other. |
| `networks[].port` | integer | yes | The UDP port of the hosts, but for those where it was taken. |
| `networks[].range` | string | yes |  |
| `networks[].state` | string | yes | attention: something needs a step; working: a host is being set up; waiting: a host is not there. Values: attention, working, waiting, ok. |
| `networks[].stateDetail` | string | yes | What the state is about, in words; empty when there is nothing to add. |
| `removals` | array of object | yes | What hosts still have to take down of networks they are no longer in. |
| `removals[].detail` | string | yes | The state in words. |
| `removals[].host` | string | yes | The host's name. |
| `removals[].hostId` | string | yes |  |
| `removals[].name` | string | yes | The network's name. |
| `removals[].network` | string | yes | The network's id. |
| `removals[].retryAt` | string (date-time) or null | yes |  |
| `removals[].state` | string | yes | working: the host is about to be told; the others as for a host of a network. Values: working, offline, silent, old, off, refused, revoked. |

## wireguard.network.update v1

Change what hosts and devices of a network may reach, or its MTU.

| Operation | Request |
|---|---|
| plan | `POST /api/v1/actions/wireguard.network.update/v1/plan` |
| apply | `POST /api/v1/actions/wireguard.network.update/v1/apply` |

Minimum scope: `admin`.

### Input

Sent in the `input` field of the request body.

| Field | Type | Required | Description |
|---|---|---|---|
| `devicesOpen` | boolean | no | Whether a device may reach every port of its hosts. |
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
| `hostsOpen` | boolean | no | Whether the hosts may reach every port of each other. |
| `mtu` | integer | no | The largest packet inside the tunnels. |
| `network` | string | yes | The network's name. |
| `overrides` | array of string | no |  |

### Output

Returned in the `output` field of the change that apply returns.

| Field | Type | Required | Description |
|---|---|---|---|
| `connected` | integer | yes | How many pairs of hosts are connected. |
| `createdAt` | string (date-time) | yes |  |
| `devices` | integer | yes | How many devices it has. |
| `devicesOpen` | boolean | yes | Whether a device may reach every port of its hosts. |
| `hosts` | integer | yes | How many hosts it has. |
| `hostsOpen` | boolean | yes | Whether the hosts may reach every port of each other. |
| `mtu` | integer | yes |  |
| `name` | string | yes |  |
| `pairs` | integer | yes | How many pairs of hosts there are, without those that cannot reach each other. |
| `port` | integer | yes | The UDP port of the hosts, but for those where it was taken. |
| `range` | string | yes |  |
| `state` | string | yes | attention: something needs a step; working: a host is being set up; waiting: a host is not there. Values: attention, working, waiting, ok. |
| `stateDetail` | string | yes | What the state is about, in words; empty when there is nothing to add. |
