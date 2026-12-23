// What the reads and changes of the headscale module answer.
// internal/modules/headscale/wire/wire.go says what each field means.

export interface Relay {
  hostId: string
  regionId: number
  code: string
  name: string
  hostName: string
  ipv4?: string
  ipv6?: string
  certName?: string
}

// Facts is what both the host of a server and the controller's list say of it.
export interface Facts {
  deployed: boolean
  phase: "" | "creating" | "ready" | "updating"
  url: string
  domain: string
  baseDomain: string
  address: string
  proxy: "" | "npm" | "own"
  container: "" | "running" | "stopped" | "restarting" | "missing"
  busy: "" | "backup" | "restore"
  healthy: boolean
  serverKey: string
  version: string
  key: "" | "ok" | "expiring" | "refused" | "unknown"
  keyExpires: string | null
  nodes: number | null
  nodesOnline: number | null
  cacheLine: boolean | null
  relays: Relay[]
}

export interface KeptData {
  domain: string
  version: string
  usable: boolean
  reason: string
}

export interface ServerStatus extends Facts {
  network: string
  image: string
  pinnedImage: string
  users: number | null
  relaysFrom: string | null
  lastError: string
  dataMissing: boolean
  otherConfig: boolean
  keptData: KeptData | null
}

export type PublicState = "unknown" | "ok" | "dns" | "unreachable" | "certificate" | "upgrade" | "proxy" | "other" | "cloudflare" | "unpublished"

export interface Server extends Facts {
  hostId: string
  host: string
  online: boolean
  off: boolean
  recorded: boolean
  updateAvailable: string
  keptDomain: string
  relayDrift: { name: string; state: "changed" | "gone" }[]
  public: { state: PublicState; detail: string; checkedAt: string | null }
  checkedAt: string | null
  error: string
}

export interface Servers {
  servers: Server[]
}

export type HostNote = "ssh" | "controller" | "serverHost" | "client" | "expired" | "agentOverTailnet"

// HostOption is where a host of the fleet stands towards a server.
export interface HostOption {
  hostId: string
  name: string
  state: "joined" | "ready" | "missing" | "elsewhere" | "starting" | "offline" | "old" | "off"
  server: string
  node: string
  notes: HostNote[]
}

export interface HostOptions {
  hosts: HostOption[]
  // Why the server's devices could not be listed, empty when they could. Until then no host has
  // its device here, and one that does not answer may lack the note agentOverTailnet.
  unread: string
}

export interface Joined {
  dnsName: string
  addresses: string[]
}

export interface Policy {
  text: string
  hash: string
  updatedAt: string
  tags: string[]
  cacheLine: boolean
}

export interface Route {
  prefix: string
  approved: boolean
  serving: boolean
}

// Device is what the server calls a node: a host, a laptop or a phone.
export interface Device {
  id: string
  name: string
  hostname: string
  user: string
  tags: string[]
  addresses: string[]
  nodeKey: string
  online: boolean
  lastSeen: string | null
  expires: string | null
  routes: Route[]
  exitNode: { offered: boolean; approved: boolean }
  createdAt: string
}

export interface Devices {
  nodes: Device[]
  truncated: boolean
}

export interface Registered extends Device {
  again: boolean
}

export interface User {
  id: string
  name: string
  devices: number
  createdAt: string
}

export interface Users {
  users: User[]
  truncated: boolean
}

export interface JoinKey {
  id: string
  prefix: string
  user: string
  tags: string[]
  reusable: boolean
  ephemeral: boolean
  used: boolean
  expires: string
  createdAt: string
}

export interface JoinKeys {
  keys: JoinKey[]
  truncated: boolean
}

export interface NewJoinKey extends JoinKey {
  key: string
}

export interface Relays {
  relays: Relay[]
  relaysFrom: string | null
}

// RelayChoice is a DERP server of the fleet and the region it becomes in the list.
export type RelayChoice = Pick<Relay, "hostId" | "regionId" | "code" | "name">
