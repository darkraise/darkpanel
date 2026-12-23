import type { Plan } from "@/api/types"
import type { Connection, Device, DeviceMember, DeviceState, HostList, HostOption, Member, Network, NetworkDetails, NetworkList, PairState, Removal } from "./types"

// What the reads of the WireGuard networks answer in every state that a page shows, for
// the tests and for the browser's mock API. Counts, states and connections follow from
// the members in the words of internal/modules/wireguard/mesh/state.go.

export const wireguardNow = "2026-12-22T13:02:40Z"

const at = (secondsAgo: number) => new Date(Date.parse(wireguardNow) - secondsAgo * 1000).toISOString().replace(".000", "")
const hours = (n: number) => n * 3600
const pad = (n: number, length: number) => String(n).padStart(length, "0")

const hostIds = new Map<string, string>()
// hostIdOf is the id of the host with this name, the same in every fixture.
export function hostIdOf(host: string): string {
  const id = hostIds.get(host) ?? `01KD${pad(hostIds.size + 1, 22)}`
  hostIds.set(host, id)
  return id
}

// keyOf looks like the public key of whoever has this name: 32 bytes in base64.
function keyOf(name: string): string {
  const signs = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
  let x = [...name].reduce((sum, c) => (Math.imul(sum, 31) + c.charCodeAt(0)) >>> 0, 7)
  let out = ""
  for (let i = 0; i < 43; i++) {
    x = (Math.imul(x, 1103515245) + 12345) >>> 0
    // The last sign holds four bits only.
    out += signs[i < 42 ? (x >>> 16) & 63 : ((x >>> 16) & 15) * 4]
  }
  return `${out}=`
}

// ---- Members and their connections

function memberOf(n: number, host: string, endpoint: string, over: Partial<Member> = {}): Member {
  return {
    hostId: hostIdOf(host), host, address: `10.83.7.${n}`, port: 51820, endpoint, endpointKind: endpoint === "" ? "" : "own", publicKey: keyOf(host),
    state: "current", since: null, detail: "Up to date", retryAt: null, firewall: "on", portState: endpoint === "" ? "none" : "open", portRule: endpoint === "" ? "none" : "placed", hostsRule: "placed", devicesRule: "none",
    docker: "absent", controllerPath: false, suggestEndpoint: "", suggestMtu: 0, readAt: at(20), peers: [], ...over,
  }
}

type Said = Pick<Connection, "state" | "why" | "hint">

const ABSENT: Partial<Record<Member["state"], (host: string) => string>> = {
  revoked: (host) => `${host} is revoked`,
  offline: (host) => `${host} is offline`,
  old: (host) => `The agent of ${host} is too old`,
  off: (host) => `WireGuard is turned off on ${host}`,
}
const BEHIND: Member["state"][] = ["key", "refused", "working"]

function pairOf(a: Member, b: Member, given: Record<string, Said>): Said {
  const said = (state: PairState, why = "", hint = ""): Said => ({ state, why, hint })
  const own = given[`${a.host} ${b.host}`]
  if (own !== undefined) return own
  const absent = [a, b].find((m) => ABSENT[m.state] !== undefined)
  if (absent !== undefined) return said("unknown", ABSENT[absent.state]!(absent.host))
  const behind = [a, b].find((m) => BEHIND.includes(m.state))
  if (behind !== undefined) return said("waiting", behind.state === "key" ? `${behind.host} uses a key the others do not know` : `${behind.host} has not taken the last change yet`)
  if (a.endpoint === "" && b.endpoint === "") return said("impossible", "Neither host has an address the other can reach", "Give one of them an address, or use Tailscale, which can relay.")
  return said("connected")
}

function connectionTo(other: { host?: string; device?: string }, said: Said, endpoint: string, n: number): Connection {
  const traffic = said.state === "connected" ? { endpoint, handshakeAt: at(30 + (n % 90)), rx: 48_213_004 + n * 7919, tx: 12_004_118 + n * 5393 } : { endpoint: "", handshakeAt: null, rx: 0, tx: 0 }
  return { host: "", device: "", ...other, ...said, ...traffic }
}

// ---- Devices

const ORDER: DeviceState[] = ["removed", "connected", "old-key", "old-address", "blocked", "seen", "never"]

const attached = (host: string, state: DeviceState, why: string, hint = "", secondsAgo?: number): DeviceMember => ({
  hostId: hostIdOf(host), host, state, why, hint, seenAt: state === "connected" ? at(40) : secondsAgo === undefined ? null : at(secondsAgo), rx: state === "never" ? 0 : 5_120_000, tx: state === "never" ? 0 : 91_300_000,
})

function deviceOf(n: number, name: string, ...hosts: DeviceMember[]): Device {
  const ordered = [...hosts].sort((a, b) => ORDER.indexOf(a.state) - ORDER.indexOf(b.state))
  const first = ordered[0]!
  const reasons = ordered.filter((h) => ["old-key", "old-address", "blocked"].includes(h.state)).map((h) => h.why)
  const seen = hosts.flatMap((h) => (h.seenAt === null ? [] : [h.seenAt])).sort()
  return { name, address: `10.83.7.${n}`, publicKey: keyOf(name), state: first.state, detail: reasons.join("; ") || first.why, seenAt: seen[seen.length - 1] ?? null, createdAt: at(hours(30)), hosts }
}

const phone = deviceOf(130, "phone", attached("web-1", "connected", "Connected"), attached("web-2", "connected", "Connected"))
const laptop = deviceOf(131, "laptop", attached("web-1", "seen", "Last seen 3 h ago", "", hours(3)))
const tablet = deviceOf(132, "tablet", attached("web-3", "never", "Never connected", "Nothing from it has arrived at web-3."))

// ---- Networks

interface Parts {
  members: Member[]
  devices?: Device[]
  // The pairs that stand otherwise than their hosts say, by both names in the order of the members.
  pairs?: Record<string, Said>
  over?: Partial<Network>
}

function networkOf({ members, devices = [], pairs = {}, over = {} }: Parts): NetworkDetails {
  // Both ends of a pair say the same of it.
  const between = (i: number, j: number) => pairOf(members[Math.min(i, j)]!, members[Math.max(i, j)]!, pairs)
  const all = members.flatMap((a, i) => members.slice(i + 1).map((b, k) => ({ a, b, said: between(i, i + 1 + k) })))
  const counted = all.filter((p) => p.said.state !== "impossible")
  const names = ({ a, b }: { a: Member; b: Member }) => `${a.host} and ${b.host}`

  function stateOf(): [Network["state"], string] {
    const failed = members.find((m) => ["key", "refused", "firewall"].includes(m.state))
    if (failed !== undefined) return ["attention", failed.state === "key" ? `${failed.host} uses another key` : failed.state === "refused" ? `${failed.host} refused the change` : `The firewall of ${failed.host} refused the rule for ${failed.port}/udp`]
    const down = all.find((p) => p.said.state === "down")
    if (down !== undefined) return ["attention", `${names(down)} are not connected`]
    if (members.some((m) => m.state === "working") || all.some((p) => p.said.state === "waiting" || p.said.state === "connecting")) return ["working", `${members.filter((m) => m.state === "current").length} of ${members.length} hosts ready`]
    const away = members.flatMap((m) => ABSENT[m.state]?.(m.host) ?? [])
    if (away.length > 0) return ["waiting", away[0]! + (away.length === 1 ? "" : `, and ${away.length === 2 ? "1 more host is" : `${away.length - 1} more hosts are`} not there`)]
    if (members.length === 1) return ["ok", devices.length === 0 ? "No other host yet" : `${devices.length} devices, ${devices.filter((d) => d.state === "connected").length} connected`]
    const apart = all.find((p) => p.said.state === "impossible")
    return ["ok", apart === undefined ? "" : `${names(apart)} cannot reach each other`]
  }

  const [state, stateDetail] = stateOf()
  const network: Network = {
    name: "office", range: "10.83.7.0/24", port: 51820, mtu: 1420, hostsOpen: true, devicesOpen: false, hosts: members.length, devices: devices.filter((d) => d.state !== "removed").length,
    connected: counted.filter((p) => p.said.state === "connected").length, pairs: counted.length, state, stateDetail, createdAt: at(hours(48)), ...over,
  }
  const withPeers = members.map((m, i): Member => {
    const hosts = members.flatMap((other, j) => (i === j ? [] : [connectionTo({ host: other.host }, between(i, j), other.endpoint || `198.51.100.${20 + j}:40512`, i * 64 + j)]))
    const own = devices.flatMap((d, j) => d.hosts.filter((h) => h.hostId === m.hostId).map((h) => connectionTo({ device: d.name }, { state: h.state, why: h.why, hint: h.hint }, `100.72.4.${1 + j}:49152`, i + j)))
    return { ...m, peers: [...hosts, ...own] }
  })
  return { network, members: withPeers, devices, asOf: at(20) }
}

type Over = Partial<Member>

const web1 = (over?: Over) => memberOf(1, "web-1", "203.0.113.7:51820", over)
const web2 = (over?: Over) => memberOf(2, "web-2", "203.0.113.25:51820", over)
const web3 = (over?: Over) => memberOf(3, "web-3", "203.0.113.31:51821", { port: 51821, ...over })
const home1 = (over?: Over) => memberOf(4, "home-1", "", over)
const home2 = (over?: Over) => memberOf(5, "home-2", "", over)

const OVERLAP = "10.83.7.0/24 overlaps 10.83.0.0/16, which this host already uses"
const GUARD = "the change would cut ssh from 192.0.2.44 to 203.0.113.25:22 on eth0"

const worstHost = (n: number) => `web-${pad(n, 2)}-`.padEnd(63, "x")
const worstText = (`${OVERLAP}, `.repeat(5) + "x".repeat(300)).slice(0, 300)

// networks is the network office, by what its page shows of it.
export const networks = {
  connected: networkOf({ members: [web1({ docker: "present" }), web2(), web3(), home1(), home2()], devices: [phone, laptop, tablet] }),
  settingUp: networkOf({
    members: [web1(), web2(), web3({ state: "working", detail: "Setting up", publicKey: "", firewall: "", docker: "", hostsRule: "none", portRule: "none", portState: "unknown", readAt: null })],
    pairs: { "web-1 web-2": { state: "connecting", why: "", hint: "" } },
  }),
  waiting: networkOf({
    members: [web1(), web2({ state: "offline", detail: "Offline", since: at(hours(2)), readAt: at(hours(2)) }), web3({ state: "off", detail: "Turned off on this host" }), home1({ state: "old", detail: "Update its agent" }), home2({ state: "revoked", detail: "Revoked" })],
    devices: [deviceOf(130, "phone", attached("web-1", "connected", "Connected"), attached("web-2", "blocked", "web-2 is offline"))],
  }),
  refused: networkOf({ members: [web1(), web2({ state: "refused", detail: OVERLAP, retryAt: at(-hours(2)) }), web3()] }),
  firewallRefused: networkOf({
    members: [web1({ hostsRule: "none" }), web2({ state: "firewall", detail: GUARD, retryAt: at(-hours(2)), portRule: "refused", portState: "closed", hostsRule: "none" }), web3({ state: "firewall", detail: GUARD, retryAt: at(-hours(2)), hostsRule: "refused" })],
    over: { hostsOpen: false },
    pairs: { "web-1 web-2": { state: "down", why: "The firewall of web-2 does not let 51820/udp in", hint: "Put the rule back, or allow the port yourself." } },
  }),
  anotherKey: networkOf({
    members: [web1(), web2({ state: "key", detail: "web-2 uses another key than Darkpanel knows. It is taken over in 19 h." }), web3({ state: "key", detail: "web-3 uses a key it must not use: 51821/udp is in use by dnsmasq", retryAt: at(-hours(2)) })],
  }),
  ruleDeleted: networkOf({
    members: [web1(), web2({ portRule: "deleted", portState: "closed" }), web3({ hostsRule: "deleted", devicesRule: "deleted" })],
    devices: [tablet],
    over: { devicesOpen: true },
    pairs: { "web-1 web-2": { state: "down", why: "The firewall of web-2 does not let 51820/udp in", hint: "Put the rule back, or allow the port yourself." } },
  }),
  anotherAddress: networkOf({ members: [web1(), web2({ suggestEndpoint: "198.51.100.9:51820" }), web3()] }),
  smallerMtu: networkOf({ members: [web1(), web2(), web3({ suggestMtu: 1370 })] }),
  // What the hosts let in is not what the network wants.
  exceptions: networkOf({
    members: [
      web1({ docker: "present", hostsRule: "none" }),
      web2({ hostsRule: "other", portRule: "other", portState: "other" }),
      web3({ hostsRule: "none", firewall: "off", portState: "off" }),
      memberOf(6, "web-4", "203.0.113.40:51820", { hostsRule: "none", portRule: "none", firewall: "unmanaged", portState: "unmanaged" }),
      memberOf(7, "web-5", "203.0.113.41:51820", { hostsRule: "none", portState: "unknown" }),
      home1({ hostsRule: "none", firewall: "off" }),
    ],
    devices: [phone],
    over: { hostsOpen: false },
  }),
  oneHost: networkOf({ members: [web1()] }),
  noDevices: networkOf({ members: [web1(), web2()] }),
  deviceStates: networkOf({
    members: [web1(), web2({ portRule: "deleted", portState: "closed" }), web3({ state: "offline", detail: "Offline", since: at(hours(30)), readAt: at(hours(30)) })],
    devices: [
      deviceOf(129, "camera", attached("web-2", "blocked", "The firewall of web-2 does not let 51820/udp in", "Put the rule back, or allow the port yourself.")),
      deviceOf(130, "desktop", attached("web-1", "old-key", "Needs the new key of web-1", "", hours(5)), attached("web-2", "seen", "Last seen 5 h ago", "", hours(5))),
      { ...laptop, address: "10.83.7.131" },
      deviceOf(133, "old-phone", attached("web-3", "removed", "Removed; web-3 still lets it in", "web-3 is offline", hours(40))),
      deviceOf(134, "phone", attached("web-1", "connected", "Connected"), attached("web-3", "blocked", "web-3 is offline", "", hours(31))),
      deviceOf(135, "printer", attached("web-2", "old-address", "Needs the new address of web-2", "", hours(9))),
      deviceOf(136, "tablet", attached("web-1", "never", "Never connected", "Nothing from it has arrived at web-1.")),
    ],
  }),
  // 64 hosts that all refused, 100 devices with 8 hosts each, and the longest names and texts.
  worst: networkOf({
    members: Array.from({ length: 64 }, (_, i) =>
      memberOf(i + 1, worstHost(i + 1), `[2001:db8:ffff:ffff:ffff:ffff:ffff:${(0xff00 + i).toString(16)}]:51820`, { state: "refused", detail: worstText, retryAt: at(-hours(1 + (i % 24))), address: `172.31.252.${i + 1}`, docker: "present", firewall: "unmanaged", portState: "unmanaged", portRule: "none", hostsRule: "none" }),
    ),
    devices: Array.from({ length: 100 }, (_, i) => ({
      ...deviceOf(1, `device-${pad(i + 1, 3)}-`.padEnd(31, "x"), ...Array.from({ length: 8 }, (_, h) => attached(worstHost(h + 1), "old-key", `Needs the new key of ${worstHost(h + 1)}`, "", hours(20)))),
      address: `172.31.254.${i + 1}`,
    })),
    over: { name: "datacenter-x", range: "172.31.252.0/22" },
  }),
} satisfies Record<string, NetworkDetails>

const REMOVAL: Record<Removal["state"], string> = {
  working: "Being removed",
  offline: "When db-1 is back",
  old: "Update its agent",
  off: "Turned off on this host",
  refused: "this host reaches the controller through the network lab, and this change would cut it off",
  revoked: "Revoked: it keeps the interface until Darkpanel is uninstalled there",
}

const removalOf = (n: number, name: string, host: string, state: Removal["state"]): Removal => ({
  network: `01KDNET${pad(n, 19)}`, name, hostId: hostIdOf(host), host, state, detail: REMOVAL[state], retryAt: state === "refused" ? at(-hours(1)) : null,
})

const listed = ({ network }: NetworkDetails, name: string, over: Partial<Network> = {}): Network => ({ ...network, name, ...over })

export const networkLists = {
  // One network in each state, and a removal in each.
  default: {
    networks: [
      listed(networks.refused, "backup", { range: "10.70.12.0/24", port: 51821 }),
      listed(networks.waiting, "cluster", { range: "10.66.3.0/25", port: 51822 }),
      listed(networks.settingUp, "lab", { range: "10.91.40.0/24", port: 51823 }),
      listed(networks.connected, "office"),
      listed(networks.oneHost, "phones", { range: "10.72.8.0/27", port: 51824, devices: 2, stateDetail: "2 devices, 1 connected" }),
      listed(networks.oneHost, "spare", { range: "10.88.1.0/24", port: 51825 }),
    ],
    removals: (Object.keys(REMOVAL) as Removal["state"][]).map((state, i) => removalOf(i + 1, i % 2 === 0 ? "lab" : "test", ["db-1", "web-2", "web-3"][i % 3]!, state)),
    asOf: at(20),
  },
  empty: { networks: [], removals: [], asOf: null },
  worst: {
    networks: Array.from({ length: 20 }, (_, i) => listed(networks.worst, `datacenter${pad(i + 1, 2)}`, { range: `172.${16 + (i % 16)}.252.0/22`, port: 51820 + i, stateDetail: `${worstHost(i + 1)} refused the change` })),
    removals: Array.from({ length: 30 }, (_, i) => ({ ...removalOf(i + 1, `datacenter${pad(i + 40, 2)}`, worstHost(i + 1), "refused"), detail: worstText })),
    asOf: at(20),
  },
} satisfies Record<string, NetworkList>

// ---- The hosts a network can be made of

const option = (name: string, state: HostOption["state"], reason = "", ...endpoints: HostOption["endpoints"]): HostOption => ({ hostId: hostIdOf(name), name, state, reason, endpoints })

const cannot = [
  option("ct-1", "container", `this container's machine has not loaded WireGuard: run "modprobe wireguard" there, and add wireguard to a file in its /etc/modules-load.d`),
  option("db-1", "offline", "It is offline"),
  option("db-2", "silent", "It did not answer in time"),
  option("mail-1", "off", "WireGuard is turned off there"),
  option("nas-1", "unsupported", "the kernel of this host has no WireGuard. After a kernel update restart the host first"),
  option("old-1", "old", "Its agent does not know WireGuard"),
]

const byName = (a: HostOption, b: HostOption) => a.name.localeCompare(b.name)

export const hostLists = {
  // Every reason that keeps a host out, beside hosts with each kind of address and with none.
  default: {
    hosts: [
      ...cannot,
      option("home-1", "ready", "", { value: "192.168.1.10", kind: "private" }, { value: "198.51.100.4", kind: "seen" }),
      option("home-2", "ready"),
      option("home-3", "ready", "", { value: "198.51.100.77", kind: "seen" }),
      option("web-1", "ready", "", { value: "203.0.113.7", kind: "own" }, { value: "10.0.0.4", kind: "private" }),
      option("web-2", "ready", "", { value: "203.0.113.25", kind: "own" }, { value: "10.0.0.5", kind: "private" }, { value: "2001:db8::25", kind: "own" }),
    ].sort(byName),
  },
  none: { hosts: cannot },
  empty: { hosts: [] },
  worst: {
    hosts: Array.from({ length: 64 }, (_, i) =>
      i % 2 === 0
        ? option(worstHost(i + 1), "ready", "", { value: `2001:db8:ffff:ffff:ffff:ffff:ffff:${(0xff00 + i).toString(16)}`, kind: "own" }, { value: `172.31.200.${i + 1}`, kind: "private" })
        : option(worstHost(i + 1), "unsupported", worstText),
    ),
  },
} satisfies Record<string, HostList>

// createPlan is the plan of the network office of web-1, web-2 and home-1.
export const createPlan: Plan = {
  planId: "plan-wireguard-create", hostId: null, action: "wireguard.network.create", version: 1, inputHash: "sha256:fixture", guards: [], expiresAt: "2099-01-01T00:00:00Z", confirmation: null,
  diff: [
    { op: "+", text: "network office, 10.83.7.0/24, 51820/udp, MTU 1420" },
    { op: "+", text: "home-1 as 10.83.7.1, reached at 192.168.1.10:51820" },
    { op: "+", text: "web-1 as 10.83.7.2, reached at 203.0.113.7:51820" },
    { op: "+", text: "web-2 as 10.83.7.3, reached at 203.0.113.25:51821" },
    { op: "+", text: "on each host: allow in on wg-office from 10.83.7.0/25" },
    { op: "+", text: "on each host: allow in to its UDP port" },
    { op: " ", text: "web-1 runs Docker: private addresses, this network's too, may reach published container ports as set on the Docker tab" },
    { op: " ", text: "web-2 listens on 51821/udp: 51820/udp is in use there by the WireGuard interface wg0" },
  ],
}

// refusals are what keeps two hosts out of a new network, by their ids.
export const refusals: Record<string, string> = {
  [hostIdOf("home-1")]: "home-1: 10.83.7.0/24 holds 10.83.7.53, a DNS server of this host",
  [hostIdOf("web-2")]: `web-2: ${OVERLAP}`,
}
