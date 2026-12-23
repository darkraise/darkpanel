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

export type HostNote = "ssh" | "controller" | "serverHost" | "client" | "agentOverTailnet"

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
