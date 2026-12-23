// What the reads of the WireGuard networks answer. internal/modules/wireguard/mesh/wire.go
// says what each field means.

export interface Network {
  name: string
  range: string
  port: number
  mtu: number
  hostsOpen: boolean
  devicesOpen: boolean
  hosts: number
  devices: number
  connected: number
  pairs: number
  state: "attention" | "working" | "waiting" | "ok"
  stateDetail: string
  createdAt: string
}

export interface Removal {
  network: string
  name: string
  hostId: string
  host: string
  state: "working" | "offline" | "silent" | "old" | "off" | "refused" | "revoked"
  detail: string
  retryAt: string | null
}

export interface NetworkList {
  networks: Network[]
  removals: Removal[]
  asOf: string | null
}

export interface NetworkDetails {
  network: Network
  members: Member[]
  devices: Device[]
  asOf: string | null
}

export type MemberState = "revoked" | "offline" | "silent" | "old" | "off" | "key" | "refused" | "firewall" | "working" | "current"
export type PortState = "open" | "other" | "closed" | "unknown" | "off" | "unmanaged" | "none"
export type RuleState = "placed" | "other" | "deleted" | "refused" | "none"

export interface Member {
  hostId: string
  host: string
  address: string
  port: number
  endpoint: string
  endpointKind: "" | Endpoint["kind"]
  publicKey: string
  state: MemberState
  since: string | null
  detail: string
  retryAt: string | null
  firewall: "" | "on" | "off" | "unmanaged"
  portState: PortState
  portRule: RuleState
  hostsRule: RuleState
  devicesRule: RuleState
  docker: "" | "absent" | "present" | "silent"
  controllerPath: boolean
  suggestEndpoint: string
  suggestMtu: number
  readAt: string | null
  peers: Connection[]
}

export type PairState = "connected" | "unknown" | "waiting" | "impossible" | "connecting" | "down"
export type DeviceState = "removed" | "connected" | "old-key" | "old-address" | "blocked" | "seen" | "never"

// Connection names either a host or a device; the name of the other is empty.
export interface Connection {
  host: string
  device: string
  state: PairState | DeviceState
  why: string
  hint: string
  endpoint: string
  handshakeAt: string | null
  rx: number
  tx: number
}

export interface Device {
  name: string
  address: string
  publicKey: string
  state: DeviceState
  detail: string
  seenAt: string | null
  createdAt: string
  hosts: DeviceMember[]
}

export interface DeviceMember {
  hostId: string
  host: string
  state: DeviceState
  why: string
  hint: string
  seenAt: string | null
  rx: number
  tx: number
}

export interface HostList {
  hosts: HostOption[]
}

export interface HostOption {
  hostId: string
  name: string
  state: "ready" | "member" | "offline" | "silent" | "old" | "off" | "container" | "unsupported" | "refused"
  reason: string
  endpoints: Endpoint[]
}

export interface Endpoint {
  value: string
  kind: "own" | "private" | "seen"
}

// DeviceAdded is the answer of the change that adds a device, the only place with its
// configuration.
export interface DeviceAdded {
  name: string
  address: string
  hosts: { host: string; publicKey: string; endpoint: string }[]
  config: string
}

export interface HostDetails {
  networks: HostNetwork[]
  removals: Removal[]
  others: UnknownNetwork[]
  unmanaged: Unmanaged[]
  // Why the host did not answer, or nothing.
  unread: string
}

// HostNetwork is a network of a host with the host's part in it; network is the id.
export interface HostNetwork extends Member {
  network: string
  name: string
  range: string
}

export interface UnknownNetwork {
  network: string
  name: string
  range: string
  foreign: boolean
}

export interface Unmanaged {
  interface: string
  port: number
  peers: number
}
