import type { Host, Plan } from "@/api/types"
import type { InstancesOutput, InstanceStatus } from "@/modules/npm/types"
import type { Facts, HostOption, HostOptions, Joined, Policy, Server, Servers, ServerStatus } from "./types"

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
const own: Own = { network: "darkpanel-headscale", image: IMAGE, pinnedImage: IMAGE, users: 2, relaysFrom: at(2 * DAY), lastError: "", dataMissing: false, keptData: null }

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
    modules: [state("hostinfo"), state("docker"), state("tailscale"), state("headscale", module), state("npm"), state("backups")], ingestion: null, controllerAddress: null, ...over,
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
      option("web-4", "ready", { notes: ["client"] }),
    ].sort((a, b) => a.name.localeCompare(b.name)),
  },
  none: { hosts: cannot },
  empty: { hosts: [] },
  worst: { hosts: Array.from({ length: 64 }, (_, i) => option(long("host", i + 1), i % 2 === 0 ? "ready" : "elsewhere", i % 2 === 0 ? { notes: ["ssh", "controller", "serverHost", "client"] } : { server: `https://${long("other", i)}.example.com` })) },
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
  worst: policy({ tags: Array.from({ length: 50 }, (_, i) => `tag:${long("team", i + 1)}`) }),
} satisfies Record<string, Policy>

export const joined: Joined = { dnsName: "web-2.tailnet.internal", addresses: ["100.64.0.5", "fd7a:115c:a1e0::5"] }

// ---- Plans, and what a step of a change that failed said

const planOf = (action: string, diff: Plan["diff"]): Plan => ({
  planId: `plan-${action}`, hostId: null, action, version: 1, inputHash: "sha256:fixture", diff, guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: null,
})

export const deployPlan = planOf("headscale.server.deploy", [
  { op: " ", text: "public: npm.public.check" },
  { op: "+", text: "server: Headscale server hs.example.com" },
  { op: "+", text: "server: container darkpanel-headscale, ghcr.io/juanfont/headscale:0.29.9, reachable at 172.31.254.242:8080 on this host only" },
  { op: " ", text: "server: hs.example.com leads to 203.0.113.7, which is this host" },
  { op: "+", text: "cert: certificate for hs.example.com from Let's Encrypt" },
])

export const joinPlan = planOf("headscale.host.join", [
  { op: "+", text: "key: a key for tag:server that works once, for an hour" },
  { op: " ", text: 'login: tailscale.node.login {"authKey":"${steps.key.output.key}","loginServer":"https://hs.example.com"}' },
])

export const certificateRefused = "Let's Encrypt did not issue a certificate for hs.example.com; its DNS record must point at this host, and port 80 must be reachable from the internet"
export const loginRefused = "no sign-in within 20 s: hs.example.com refused the connection"
