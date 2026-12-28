import type { Host, Plan } from "@/api/types"
import type { DerpServers, DerpServerView, ServerStatus as DerpStatus } from "@/modules/derp/types"
import type { InstancesOutput, InstanceStatus } from "@/modules/npm/types"
import type { Device, Devices, Facts, HostOption, HostOptions, JoinKey, JoinKeys, Joined, NewJoinKey, Policy, Registered, Server, Servers, ServerStatus, User, Users } from "./types"

// What the reads of the Headscale servers answer in every state that a page shows, for the
// tests and for the browser's mock API.

export const headscaleNow = "2026-12-22T13:02:40Z"

const DAY = 86_400
const at = (secondsAgo: number) => new Date(Date.parse(headscaleNow) - secondsAgo * 1000).toISOString().replace(".000", "")
const pad = (n: number, length: number) => String(n).padStart(length, "0")

// web-1 is the host with this name in the browser's mock API too.
const hostIds = new Map([["web-1", "01JE00000000000000000000H1"]])
// hostIdOf is the id of the host with this name, the same in every fixture.
export function hostIdOf(host: string): string {
  const id = hostIds.get(host) ?? `01KE${pad(hostIds.size, 22)}`
  hostIds.set(host, id)
  return id
}

// ---- A server in each of its states

const IMAGE = "ghcr.io/juanfont/headscale:0.29.9@sha256:283bc78297214ae91da36c90ac0ee71c81a98afc2d47e0f4bd1eecde049ae1c8"

const facts: Facts = {
  deployed: true, phase: "ready", url: "https://hs.example.com", domain: "hs.example.com", baseDomain: "tailnet.internal", address: "172.31.254.242", proxy: "npm", container: "running", busy: "", healthy: true,
  serverKey: "mkey:8468e0a0334155d8d7c64e2bfec70e990a81df8fcd97deea61b85a895a729c1c", version: "0.29.9", key: "ok", keyExpires: at(-89 * DAY), nodes: 7, nodesOnline: 5, cacheLine: true, relays: [],
}
// What only a server that answers tells.
const unread: Partial<Facts> = { healthy: false, serverKey: "", key: "unknown", nodes: null, nodesOnline: null, cacheLine: null }

type Own = Omit<ServerStatus, keyof Facts>
const own: Own = { network: "darkpanel-headscale", image: IMAGE, pinnedImage: IMAGE, users: 3, relaysFrom: at(2 * DAY), lastError: "", dataMissing: false, otherConfig: false, keptData: null }

// Found is a server as the controller knows it, and what its host answers; null when that is
// not asked or does not answer.
export interface Found {
  server: Server
  status: ServerStatus | null
}

function found(of: Partial<Facts> = {}, row: Partial<Server> = {}, status: Partial<Own> | null = {}): Found {
  const now = { ...facts, ...of }
  return {
    server: {
      hostId: hostIdOf("web-1"), host: "web-1", online: true, off: false, recorded: true, ...now, updateAvailable: "", keptDomain: "", relayDrift: [],
      public: { state: "ok", detail: "", checkedAt: at(260) }, checkedAt: at(20), error: "", ...row,
    },
    status: status === null ? null : { ...now, ...own, ...(now.healthy ? {} : { users: null }), ...status },
  }
}

const named = (state: Server["public"]["state"], detail = "", of: Partial<Facts> = {}) => found(of, { public: { state, detail, checkedAt: at(75) } })
const down = (of: Partial<Facts>, lastError = "", status: Partial<Own> = {}) => found({ ...unread, ...of }, {}, { lastError, ...status })

const LAST_LINE = "initialize derp map: no DERPMap regions found, headscale requires at least one"
const relay = { hostId: hostIdOf("edge-1"), regionId: 900, code: "home", name: "edge-1", hostName: "203.0.113.31", ipv4: "203.0.113.31", certName: `sha256-raw:${"c4".repeat(32)}` }

export const servers = {
  fine: found(),
  creating: down({ phase: "creating", container: "running" }),
  updating: down({ phase: "updating", container: "stopped", version: "0.29.8" }),
  backup: down({ container: "stopped", busy: "backup" }),
  restore: down({ container: "stopped", busy: "restore" }),
  stopped: down({ container: "stopped" }, "shutting down gracefully"),
  restarting: down({ container: "restarting" }, LAST_LINE),
  containerGone: down({ container: "missing" }, "the container is gone; the data is still there"),
  dataGone: down({ container: "missing" }, "the data is gone", { dataMissing: true }),
  silent: down({}, "the container runs, but does not answer at 172.31.254.242:8080"),
  keyRefused: found({ key: "refused", nodes: null, nodesOnline: null, cacheLine: null }, {}, { users: null }),
  // The controller did not get another key the last time, and the one that it has still works.
  notRenewed: found({ key: "expiring", keyExpires: at(-6 * DAY) }, { error: "the API key was not renewed: the host did not answer in time" }),
  // It got one, and the server still has one from before.
  olderKey: found({ key: "expiring" }, { error: "an older API key could not be deleted: the server did not answer in time" }),
  neitherKey: found({ key: "refused", nodes: null, nodesOnline: null, cacheLine: null }, { error: "the API key was not renewed: another change is under way on web-1" }, { users: null }),
  notRead: found({}, { checkedAt: at(4000), error: "web-1 did not answer in time" }),
  // Its health answers, and its lists do not.
  halfRead: found({ key: "unknown", nodes: null, nodesOnline: null, cacheLine: null }, {}, { users: null, lastError: "the server did not answer in time" }),
  otherConfig: found({}, {}, { otherConfig: true }),
  lineMissing: found({ cacheLine: false }),
  relayChanged: found({ relays: [relay] }, { relayDrift: [{ name: relay.name, state: "changed" }] }),
  relayGone: found({ relays: [relay] }, { relayDrift: [{ name: relay.name, state: "gone" }] }),
  updateAvailable: found({ version: "0.29.8" }, { updateAvailable: "0.29.9" }, { image: IMAGE.replace("0.29.9", "0.29.8") }),
  offline: found({}, { online: false, checkedAt: at(3 * 3600), error: "web-1 is offline" }, null),
  off: found({}, { off: true, checkedAt: at(DAY) }, null),
  docker: found({}, { checkedAt: at(600), error: "the Docker Engine does not answer" }, null),
  unknown: named("unknown"),
  dns: named("dns", "the name does not resolve"),
  unreachable: named("unreachable", "the connection was refused"),
  expired: named("certificate", "the certificate expired on 3 Dec 2026"),
  otherName: named("certificate", "the certificate is for another name"),
  untrusted: named("certificate", "the certificate is not trusted"),
  websocketsOff: named("upgrade", "the proxy there drops the upgrade that a device signs in with"),
  badGateway: named("proxy", "the proxy there answers 502 and does not reach the server"),
  otherProgram: named("other", "another program answers there"),
  otherServer: named("other", "another Headscale server answers there"),
  cloudflare: named("cloudflare", "Cloudflare's proxy is in between"),
  unpublished: named("unpublished", "Nginx Proxy Manager has no proxy host for it"),
  proxyHostOff: named("unpublished", "its proxy host is turned off in Nginx Proxy Manager"),
} satisfies Record<string, Found>

// behindOwn is the same server behind a proxy of the admin's.
export const behindOwn = ({ server, status }: Found): Found => ({ server: { ...server, proxy: "own" }, status: status && { ...status, proxy: "own" } })

// ---- Lists

const listed = ({ server }: Found, host: string, domain: string, over: Partial<Server> = {}): Server => ({ ...server, hostId: hostIdOf(host), host, domain, url: `https://${domain}`, ...over })

// A host that has only the data of an earlier server.
const NONE: Facts = { ...facts, ...unread, deployed: false, phase: "", url: "", domain: "", baseDomain: "", address: "", proxy: "", container: "", version: "", key: "", keyExpires: null }
const kept = (host: string, keptDomain: string): Server => ({ ...found().server, ...NONE, hostId: hostIdOf(host), host, recorded: false, keptDomain, public: { state: "unknown", detail: "", checkedAt: null } })

const long = (name: string, n: number) => `${name}-${pad(n, 2)}-`.padEnd(63, "x")

export const serverLists = {
  empty: { servers: [] },
  one: { servers: [servers.fine.server] },
  // One server, and the data of another on web-2.
  kept: { servers: [servers.fine.server, kept("web-2", "old.example.com")] },
  onlyKept: { servers: [kept("web-2", "old.example.com")] },
  states: {
    servers: [
      listed(servers.offline, "db-1", "db.example.com", { error: "db-1 is offline" }),
      listed(servers.stopped, "edge-1", "edge.example.com"),
      listed(servers.off, "mail-1", "mail.example.com"),
      listed(servers.docker, "nas-1", "nas.example.com"),
      listed(servers.updateAvailable, "web-1", "hs.example.com", { recorded: false }),
      kept("web-2", "old.example.com"),
      listed(servers.dns, "web-3", "lab.example.com"),
      listed(servers.unpublished, "web-4", "spare.example.com"),
    ],
  },
  worst: {
    servers: Array.from({ length: 5 }, (_, i) =>
      listed(i % 2 === 0 ? servers.expired : servers.otherServer, long("host", i + 1), `${long("hs", i + 1)}.example.com`, { nodes: 1000, nodesOnline: 998, updateAvailable: "0.29.10", recorded: i % 2 === 0, error: `${long("host", i + 1)} did not answer in time` }),
    ),
  },
} satisfies Record<string, Servers>

// ---- The hosts of the fleet

function hostOf(name: string, module: Partial<Host["modules"][number]> = {}, over: Partial<Host> = {}): Host {
  const state = (id: string, more: Partial<Host["modules"][number]> = {}) => ({ id, version: 1, enabled: true, available: true, reason: null, checkedAt: at(60), ...more })
  return {
    id: hostIdOf(name), name, scope: "admin", isLocal: false, state: "enrolled", online: true, lastSeenAt: at(5), agentVersion: "1.0.0", protocolVersion: 1, os: "debian-13", arch: "amd64", supported: true,
    modules: [state("hostinfo"), state("docker"), state("tailscale"), state("headscale", module), state("npm"), state("backups")], ingestion: null, controllerAddress: null, updatePolicy: null, ...over,
  }
}

const NO_DOCKER = "Install Docker to run a Headscale server: the Docker Engine does not answer"

// Every reason that keeps a server off a host, beside hosts that can have one. The controller
// runs on web-1.
export const hosts: Host[] = [
  hostOf("db-1", {}, { online: false }),
  hostOf("mail-1", { enabled: false, reason: "disabled" }),
  hostOf("nas-1", { available: false, reason: NO_DOCKER }),
  hostOf("old-1", { enabled: false, available: false, reason: "not reported by the host yet" }),
  hostOf("web-1", {}, { isLocal: true }),
  hostOf("web-2"),
  hostOf("web-3"),
  hostOf("web-4"),
]

// What a host without a server answers, by what an earlier one left there.
const without = (keptData: ServerStatus["keptData"]): ServerStatus => ({ ...NONE, ...own, network: "", image: "", users: null, relaysFrom: null, keptData })

export const empties = {
  none: without(null),
  kept: without({ domain: "old.example.com", version: "0.29.9", usable: true, reason: "" }),
  newer: without({ domain: "old.example.com", version: "0.31.0", usable: false, reason: "Headscale 0.31.0 wrote it, and this release of Darkpanel runs 0.29.9" }),
  unnamed: without({ domain: "", version: "", usable: false, reason: "it does not say whose data it holds" }),
} satisfies Record<string, ServerStatus>

const NPM_IMAGE = `jc21/nginx-proxy-manager:2.16.0@sha256:${"ab".repeat(32)}`
const instance = (over: Partial<InstanceStatus>): InstanceStatus => ({
  deployed: true, containerId: "c0ffee00".repeat(8), image: NPM_IMAGE, pinnedImage: NPM_IMAGE, running: true, apiReady: true, public: "confirmed", adminEmail: "ops@example.com", adminExposure: null, upgradeAvailable: false, ...over,
})
// web-1 is ready to publish a server. Nobody has confirmed web-2, and web-3 has no Nginx Proxy
// Manager.
export const instances: InstancesOutput = {
  instances: [
    { hostId: hostIdOf("web-1"), hostName: "web-1", status: instance({}) },
    { hostId: hostIdOf("web-2"), hostName: "web-2", status: instance({ public: "no" }) },
    { hostId: hostIdOf("web-3"), hostName: "web-3", status: instance({ deployed: false, containerId: "", image: "", running: false, apiReady: false, public: "no", adminEmail: "" }) },
  ],
  unreadable: [hostIdOf("db-1")],
}

// ---- Hosts that join

const option = (name: string, state: HostOption["state"], over: Partial<HostOption> = {}): HostOption => ({ hostId: hostIdOf(name), name, state, server: "", node: "", notes: [], ...over })

const cannot = [
  option("db-1", "offline", { notes: ["agentOverTailnet"], node: "4" }),
  option("lab-1", "elsewhere", { server: "https://controlplane.tailscale.com" }),
  option("lab-2", "elsewhere", { server: facts.url }),
  option("mail-1", "off"),
  option("old-1", "old"),
  option("web-3", "joined", { server: facts.url, node: "3" }),
  option("web-5", "starting"),
]

export const hostLists = {
  // Every host state, and a host with each note.
  default: {
    hosts: [
      ...cannot,
      option("edge-1", "missing"),
      option("web-1", "ready", { notes: ["ssh", "controller", "serverHost"] }),
      option("web-2", "ready"),
      option("web-4", "ready", { server: "https://controlplane.tailscale.com", notes: ["client", "expired"] }),
    ].sort((a, b) => a.name.localeCompare(b.name)),
    unread: "",
  },
  // Two hosts whose agents came through the network last.
  linked: { hosts: [option("web-2", "joined", { server: facts.url, node: "7", notes: ["agentOverTailnet"] }), option("web-3", "joined", { server: facts.url, node: "3", notes: ["agentOverTailnet"] })], unread: "" },
  // The same through the controller's own host, web-1, which is in the network too.
  hub: {
    hosts: [
      option("web-1", "joined", { server: facts.url, node: "9", notes: ["controller", "serverHost"] }),
      option("web-2", "joined", { server: facts.url, node: "7", notes: ["agentOverTailnet"] }), option("web-3", "joined", { server: facts.url, node: "3", notes: ["agentOverTailnet"] }),
    ],
    unread: "",
  },
  // The server did not list its devices, so none is known to be a host.
  unread: { hosts: [option("web-2", "offline"), option("web-3", "joined", { server: facts.url, notes: ["agentOverTailnet"] })], unread: "the server did not answer in time" },
  none: { hosts: cannot, unread: "" },
  empty: { hosts: [], unread: "" },
  worst: {
    hosts: Array.from({ length: 64 }, (_, i) => option(long("host", i + 1), i % 2 === 0 ? "ready" : "elsewhere", i % 2 === 0 ? { notes: ["ssh", "controller", "serverHost", "client"] } : { server: `https://${long("other", i)}.example.com` })),
    unread: "",
  },
} satisfies Record<string, HostOptions>

const FIRST_POLICY = `// Written by Darkpanel when the server was deployed.
{
	// Tags a device may carry. Only an admin of this server gives them out.
	"tagOwners": {"tag:server": []},
	"grants": [
		// People's devices reach everything.
		{"src": ["autogroup:member"], "dst": ["*"], "ip": ["*"]},
		// Servers reach each other, not people's devices.
		{"src": ["autogroup:tagged"], "dst": ["autogroup:tagged"], "ip": ["*"]},
	],
	// Keep a device's addresses when it restarts while this server is down.
	"nodeAttrs": [{"target": ["autogroup:member", "autogroup:tagged"], "attr": ["cache-network-maps"]}],
}
`
const policy = (over: Partial<Policy> = {}): Policy => ({ text: FIRST_POLICY, hash: "5d41402abc4b2a76", updatedAt: at(2 * DAY), tags: ["tag:server"], cacheLine: true, ...over })

export const policies = {
  first: policy(),
  tags: policy({ tags: ["tag:ci", "tag:server", "tag:web"] }),
  noTags: policy({ text: "{}\n", tags: [], cacheLine: false }),
  lineMissing: policy({ text: `${FIRST_POLICY.slice(0, FIRST_POLICY.indexOf("\t// Keep a device"))}}\n`, hash: "7d793037a0760186", cacheLine: false }),
  // What somebody else saved meanwhile.
  changed: policy({ text: FIRST_POLICY.replace("when the server was deployed.", "when the server was deployed, and changed by bob."), hash: "e4da3b7fbbce2345", updatedAt: at(40) }),
  long: policy({ text: FIRST_POLICY + "// A line of a policy that is as long as one can be.\n".repeat(4950) }),
  worst: policy({ tags: Array.from({ length: 50 }, (_, i) => `tag:${long("team", i + 1)}`) }),
} satisfies Record<string, Policy>

// ---- Devices, users and keys

function deviceOf(id: number, name: string, over: Partial<Device>): Device {
  return {
    id: String(id), name, hostname: name, user: "", tags: [], addresses: [`100.64.${id >> 8}.${id & 255}`, `fd7a:115c:a1e0::${id.toString(16)}`], nodeKey: `nodekey:${id.toString(16).padStart(64, "0")}`, online: true, lastSeen: at(5),
    expires: null, routes: [], exitNode: { offered: false, approved: false }, createdAt: at(30 * DAY), ...over,
  }
}

export const deviceLists = {
  empty: { nodes: [], truncated: false },
  // One in each state. db-1 and web-3 are hosts of the fleet.
  default: {
    nodes: [
      deviceOf(6, "camera-hub", { tags: ["tag:iot"] }),
      deviceOf(4, "db-1", { tags: ["tag:server"], online: false, lastSeen: at(3 * 3600) }),
      deviceOf(1, "laptop", { hostname: "Alices-MacBook", user: "alice" }),
      deviceOf(5, "old-laptop", { user: "bob", online: false, lastSeen: at(2 * DAY), expires: at(2 * DAY) }),
      deviceOf(2, "phone", { user: "alice", expires: at(-88 * DAY) }),
      deviceOf(7, "runner-1", { tags: ["tag:ci"] }),
      deviceOf(3, "web-3", {
        tags: ["tag:server", "tag:web"], routes: [{ prefix: "10.0.0.0/24", approved: true, serving: true }, { prefix: "10.0.1.0/24", approved: false, serving: false }], exitNode: { offered: true, approved: false },
      }),
    ],
    truncated: false,
  },
  worst: {
    nodes: Array.from({ length: 1000 }, (_, i) =>
      deviceOf(i + 1, long("device", i + 1), {
        ...(i % 2 === 0 ? { tags: [`tag:${long("team", i % 50)}`, `tag:${long("role", i % 7)}`] } : { user: long("user", i % 50).slice(0, 31) }),
        online: i % 3 !== 0, lastSeen: i % 6 === 0 ? null : at(i * 3600),
        routes: Array.from({ length: i === 0 ? 20 : 0 }, (_, r) => ({ prefix: `10.${r}.0.0/16`, approved: r % 2 === 0, serving: r % 4 === 0 })),
      }),
    ),
    truncated: true,
  },
} satisfies Record<string, Devices>

export const registered: Registered = { ...deviceOf(8, "tablet", { user: "alice", createdAt: headscaleNow }), again: false }

const userOf = (id: number, name: string, devices: number): User => ({ id: String(id), name, devices, createdAt: at((40 - id) * DAY) })

export const userLists = {
  empty: { users: [], truncated: false },
  default: { users: [userOf(1, "alice", 2), userOf(2, "bob", 1), userOf(3, "carol", 0)], truncated: false },
  worst: { users: Array.from({ length: 250 }, (_, i) => userOf(i + 1, long("user", i + 1).slice(0, 31), i % 4)), truncated: false },
} satisfies Record<string, Users>

const HOUR = 3600
const keyOf = (id: number, over: Partial<JoinKey>): JoinKey => ({
  id: String(id), prefix: `hskey-auth-${pad(id, 4)}nW4tR8vX`, user: "", tags: ["tag:server"], reusable: false, ephemeral: false, used: false, expires: at(-HOUR), createdAt: at(60), ...over,
})

const spentKeys = [keyOf(2, { used: true, expires: at(-20 * 60) }), keyOf(1, { tags: ["tag:web"], expires: at(DAY), createdAt: at(2 * DAY) })]

export const keyLists = {
  empty: { keys: [], truncated: false },
  // Three that work, one of them used already, and two that do not.
  default: { keys: [keyOf(5, {}), keyOf(4, { user: "alice", tags: [], expires: at(-90 * DAY) }), keyOf(3, { tags: ["tag:ci"], reusable: true, ephemeral: true, used: true, expires: at(-6 * DAY) }), ...spentKeys], truncated: false },
  spent: { keys: spentKeys, truncated: false },
  worst: { keys: Array.from({ length: 1000 }, (_, i) => keyOf(1000 - i, { tags: [`tag:${long("team", i % 50)}`, `tag:${long("role", i % 7)}`, `tag:${long("site", i % 9)}`] })), truncated: true },
} satisfies Record<string, JoinKeys>

export const newKey: NewJoinKey = { ...keyOf(6, { createdAt: headscaleNow }), key: `hskey-auth-0006nW4tR8vX-${"Lq7_".repeat(16)}` }

// ---- Relays

const DERPER = "v1.104.1"
const derpServer = (host: string, over: Partial<DerpServerView> = {}): DerpServerView => ({
  hostId: hostIdOf(host), host, mode: "letsencrypt", hostName: `${host}.example.com`, regionId: 0, regionCode: "", derperVersion: DERPER, certName: "", certNotAfter: null, unitActive: true, health: "ok", reasons: [], checkedAt: at(30), error: "", ...over,
})

export const derpServers: DerpServers = {
  servers: [derpServer("db-1"), derpServer("edge-1", { mode: "ip", hostName: relay.hostName, regionId: 900, regionCode: "home", certName: `sha256-raw:${"d5".repeat(32)}`, certNotAfter: at(-300 * DAY) }), derpServer("edge-2"), derpServer("web-3")],
  availableVersion: DERPER,
}

const derpStatus = (host: string, verifyClients: boolean): [hostId: string, status: DerpStatus] => {
  const { hostId, mode, hostName, certName, certNotAfter } = derpServers.servers.find((s) => s.host === host)!
  return [hostId, { installed: true, mode, hostName, verifyClients, derperVersion: DERPER, unitActive: true, certName, certNotAfter, availableVersion: DERPER, linkViaTailnet: false, onTailnet: verifyClients, tags: [], addresses: [], visible: [] }]
}

// What the hosts of these say. db-1 is offline, and edge-2 admits only a network that it is in,
// which is not the server's.
export const derpStatuses: Record<string, DerpStatus> = Object.fromEntries([derpStatus("edge-1", false), derpStatus("edge-2", true), derpStatus("web-3", true)])

export const joined: Joined = { dnsName: "web-2.tailnet.internal", addresses: ["100.64.0.5", "fd7a:115c:a1e0::5"] }

// ---- Plans, and what a step of a change that failed said

const planOf = (action: string, diff: Plan["diff"]): Plan => ({
  planId: `plan-${action}`, hostId: null, action, version: 1, inputHash: "sha256:fixture", diff, guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: null,
})

export const deployPlan = planOf("headscale.server.deploy", [
  { op: " ", text: "[public] checks that Nginx Proxy Manager on the host is known to be reachable from the internet" },
  { op: "+", text: "server: Headscale server hs.example.com" },
  { op: "+", text: "server: container darkpanel-headscale, ghcr.io/juanfont/headscale:0.29.9, reachable at 172.31.254.242:8080 on this host only" },
  { op: " ", text: "server: hs.example.com leads to 203.0.113.7, which is this host" },
  { op: "+", text: "cert: certificate for hs.example.com from Let's Encrypt" },
])

export const joinPlan = planOf("headscale.host.join", [
  { op: "+", text: "key: a key for tag:server that works once, for an hour" },
  { op: " ", text: "[login] logs db-1 in at https://hs.example.com with that key (planned after step key)" },
])

export const certificateRefused = "Let's Encrypt did not issue a certificate for hs.example.com; its DNS record must point at this host, and port 80 must be reachable from the internet"
export const codeUnknown = "the code is used up or older than 15 minutes; start the sign-in on the device again"
export const policyRefused = 'the server refuses this policy: tag "tag:db" is used but has no owner'
export const loginRefused = "no sign-in within 20 s: hs.example.com refused the connection"
