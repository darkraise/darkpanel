import { readAction } from "@/api/client"
import type { Status } from "@/components/visual/status"
import { formatAgo, formatClock, formatTime } from "@/lib/format"
import type { Review } from "@/lib/reviews"
import type { Device, DeviceState, Endpoint, HostList, HostOption, Member, MemberState, Network, NetworkDetails, NetworkList, PortState, RuleState } from "./types"

// The start of every stored read's key. api/events.ts knows it, so that a change reads
// them again.
export const wireguardKey = (...parts: string[]) => ["wireguard", ...parts] as const

// What asks the hosts has a key of its own: no event asks them again.
export const askKey = (network = "") => ["wireguard-ask", "hosts", network] as const

export const readNetworks = () => readAction<NetworkList>("wireguard.network.list", 1)
export const readNetwork = (network: string) => readAction<NetworkDetails>("wireguard.network.get", 1, { network })
export const askHosts = () => readAction<HostList>("wireguard.host.list", 1)

const MOVING_REFRESH_MS = 5000
const IDLE_REFRESH_MS = 60_000

const refreshOf = (moving: boolean) => (moving ? MOVING_REFRESH_MS : IDLE_REFRESH_MS)

export const listRefresh = (list?: NetworkList) => refreshOf(list !== undefined && [...list.networks, ...list.removals].some((n) => n.state === "working"))

export const networkRefresh = (of?: NetworkDetails) =>
  refreshOf(of !== undefined && (of.network.state === "working" || of.members.some((m) => m.state === "working" || m.peers.some((p) => p.state === "connecting"))))

export const networkPath = (name: string) => `/wireguard/${encodeURIComponent(name)}`

const hostPath = (hostId: string, page = "") => `/hosts/${encodeURIComponent(hostId)}${page}`

// when is a time of day, with its day when that is not today.
export function when(iso: string): string {
  return new Date(iso).toDateString() === new Date().toDateString() ? formatClock(iso) : formatTime(iso)
}

export interface Pill {
  status: Status
  label: string
}

const ABSENT: MemberState[] = ["revoked", "offline", "old", "off"]

// networkPill is the state of a network in a word or two. Only its members tell which
// hosts it waits for.
export function networkPill({ state, hosts }: Network, members: Member[] = []): Pill {
  switch (state) {
    case "attention":
      return { status: "error", label: "Needs attention" }
    case "working":
      return { status: "info", label: "Setting up" }
    case "waiting": {
      const absent = members.filter((m) => ABSENT.includes(m.state))
      return { status: "warn", label: absent.length === 0 ? "Waiting" : `Waiting for ${absent.length === 1 ? absent[0]!.host : `${absent.length} hosts`}` }
    }
    case "ok":
      return { status: "ok", label: hosts < 2 ? "Ready" : "Connected" }
  }
}

const MEMBER: Record<MemberState, Pill> = {
  revoked: { status: "warn", label: "Revoked" },
  offline: { status: "warn", label: "Offline" },
  old: { status: "warn", label: "Update its agent" },
  off: { status: "warn", label: "Turned off on this host" },
  key: { status: "error", label: "Uses another key" },
  refused: { status: "error", label: "Refused" },
  firewall: { status: "error", label: "Firewall refused" },
  working: { status: "info", label: "Setting up" },
  current: { status: "ok", label: "Up to date" },
}

export function memberPill({ state, since }: Member): Pill {
  const pill = MEMBER[state]
  return state === "offline" && since !== null ? { ...pill, label: `${pill.label} since ${when(since)}` } : pill
}

const DEVICE: Record<DeviceState, Pill> = {
  removed: { status: "warn", label: "Removed" },
  connected: { status: "ok", label: "Connected" },
  "old-key": { status: "warn", label: "Needs a new key" },
  "old-address": { status: "warn", label: "Needs a new address" },
  blocked: { status: "warn", label: "Cannot connect" },
  seen: { status: "off", label: "Last seen" },
  never: { status: "off", label: "Never connected" },
}

export function devicePill({ state, seenAt }: Device): Pill {
  const pill = DEVICE[state]
  return state === "seen" && seenAt !== null ? { ...pill, label: `${pill.label} ${formatAgo(seenAt).toLowerCase()}` } : pill
}

export interface DeviceNote {
  host: string
  said: string
  hint: string
}

const IN_THE_WAY: DeviceState[] = ["old-key", "old-address", "blocked"]

// deviceNotes say what is wrong with a device at each of its hosts. One that sleeps
// sends nothing, so that a host has not heard from it lately is no fault.
export function deviceNotes({ name }: Pick<Network, "name">, { hosts }: Device): DeviceNote[] {
  return hosts.flatMap(({ host, state, why, hint }) => {
    if (state === "removed") return [{ host, said: `${host} still lets it in`, hint: hint === "" ? "" : `${hint}. To cut it off there by hand: systemctl disable --now darkpanel-wg-${name}` }]
    return IN_THE_WAY.includes(state) ? [{ host, said: why, hint }] : []
  })
}

// The pairs that cannot reach each other are known from the start and not counted.
export const pairsText = ({ connected, pairs }: Network) => (pairs === 0 ? "—" : `${connected} of ${pairs}`)

export function connectionsText({ peers }: Member): string {
  const hosts = peers.filter((p) => p.host !== "" && p.state !== "impossible")
  return hosts.length === 0 ? "—" : `${hosts.filter((p) => p.state === "connected").length} of ${hosts.length}`
}

const PORT: Record<Exclude<PortState, "none">, string> = {
  open: ", open",
  other: ", opened by another rule",
  closed: ", closed",
  off: ", firewall off",
  unmanaged: ", firewall not managed",
  unknown: "",
}

export const portText = ({ port, portState }: Member) => (portState === "none" ? "Not needed" : `${port}${PORT[portState]}`)

function exceptionOf({ firewall, docker }: Member, open: boolean, rule: RuleState): string | null {
  if (firewall === "unmanaged") return "every port it leaves open, Darkpanel manages no firewall there"
  if (firewall === "off") return open ? null : "every port, its firewall is off"
  if (open) {
    if (rule === "deleted") return "not every port, the rule was deleted"
    return rule === "refused" ? "not every port, its firewall refused the rule" : null
  }
  if (rule === "other") return "every port, by another rule"
  if (rule === "refused" || rule === "placed") return "every port, the rule is still there"
  return docker === "present" || docker === "silent" ? "also the ports its containers publish" : null
}

export interface Reach {
  text: string
  exceptions: string[]
}

const reaches = (devices: Device[], { hostId }: Member) => devices.some((d) => d.state !== "removed" && d.hosts.some((h) => h.hostId === hostId))

// reachOf says what hosts or devices may reach, and at which hosts that is not so: what
// a host lets in is said as it is and not as the network wants it.
export function reachOf({ network, members, devices }: NetworkDetails, who: "hosts" | "devices"): Reach {
  const [open, every] = who === "hosts" ? [network.hostsOpen, "every port of each other"] : [network.devicesOpen, "every port of their hosts"]
  const reached = who === "hosts" ? members : members.filter((m) => reaches(devices, m))
  const exceptions = reached.flatMap((m) => {
    const why = exceptionOf(m, open, who === "hosts" ? m.hostsRule : m.devicesRule)
    return why === null ? [] : [`${m.host}: ${why}`]
  })
  return { text: open ? every : "open ports only", exceptions }
}

// ---- The changes that need no form

type Of = Pick<Network, "name">

export const syncOf = ({ name }: Of, { host, hostId }: Member): Review => ({
  action: "wireguard.host.sync",
  title: `Try again on ${host}`,
  input: { network: name, hostId },
  done: `${host} is told again`,
})

export const removeHostOf = ({ name }: Of, { host, hostId }: Member): Review => ({
  action: "wireguard.host.remove",
  title: `Remove ${host} from ${name}`,
  input: { network: name, hostId },
  done: `${host} leaves ${name}`,
})

export const removeDeviceOf = ({ name }: Of, device: Device): Review => ({
  action: "wireguard.device.remove",
  title: `Remove ${device.name} from ${name}`,
  input: { network: name, name: device.name },
  done: `${device.name} removed`,
})

export const deleteNetworkOf = ({ name }: Of): Review => ({
  action: "wireguard.network.delete",
  title: `Delete the network ${name}`,
  input: { network: name },
  done: `Network ${name} deleted`,
})

// ---- What needs a step

// Step is something wrong at a host, and what to do about it.
export interface Step {
  id: string
  host: string
  status: "error" | "warn"
  line: string
  // What the host or its firewall said.
  said?: string
  change?: { label: string; review: Review }
  link?: { label: string; to: string }
}

function rulesOf({ network, devices }: NetworkDetails, m: Member): { state: RuleState; rule: string; wanted: boolean }[] {
  return [
    { state: m.portRule, rule: `the rule for ${m.port}/udp`, wanted: m.endpoint !== "" },
    { state: m.hostsRule, rule: "the rule that lets hosts in", wanted: network.hostsOpen },
    { state: m.devicesRule, rule: "the rule that lets devices in", wanted: network.devicesOpen && reaches(devices, m) },
  ]
}

function firewallLine(of: NetworkDetails, m: Member): string {
  const refused = rulesOf(of, m).filter((r) => r.state === "refused")
  const said = [
    ["refused", refused.filter((r) => r.wanted)],
    ["keeps", refused.filter((r) => !r.wanted)],
  ] as const
  const parts = said.flatMap(([verb, rules]) => (rules.length === 0 ? [] : [`${verb} ${rules.map((r) => r.rule).join(" and ")}`]))
  return `The firewall of ${m.host} ${parts.join(" and ") || "refused a rule"}.`
}

const nextTry = ({ retryAt }: Member) => (retryAt === null ? "" : ` Next try at ${when(retryAt)}.`)
const tryAgain = ({ network }: NetworkDetails, m: Member) => ({ label: "Try again", review: syncOf(network, m) })
// The host is told again then too, which brings every deleted rule back.
const putBack = ({ network }: NetworkDetails, m: Member) => ({ label: "Put it back", review: { ...syncOf(network, m), title: `Put the rules back on ${m.host}`, done: `The rules come back on ${m.host}` } })
const upper = (text: string) => text[0]!.toUpperCase() + text.slice(1)

type StepOf = (of: NetworkDetails, m: Member) => Omit<Step, "id" | "host">[]

function keySteps(of: NetworkDetails, m: Member): ReturnType<StepOf> {
  if (m.state !== "key") return []
  const change = tryAgain(of, m)
  // A key that nobody asked for is taken over by itself, and the detail says when.
  if (m.retryAt === null) return [{ status: "error", line: m.detail, change }]
  const line = `${m.host} uses a key it must not use`
  return [{ status: "error", line: `${line}.${nextTry(m)}`, said: m.detail.replace(line, "").replace(/^: /, ""), change }]
}

// The steps in the order in which they matter.
const STEPS: StepOf[] = [
  (of, m) => (m.state === "refused" ? [{ status: "error", line: `${m.host} refused the change.${nextTry(m)}`, said: m.detail, change: tryAgain(of, m) }] : []),
  (of, m) =>
    m.state === "firewall"
      ? [{ status: "error", line: firewallLine(of, m) + nextTry(m), said: m.detail, change: tryAgain(of, m), link: { label: "Open its firewall", to: hostPath(m.hostId, "/firewall") } }]
      : [],
  keySteps,
  (of, m) =>
    rulesOf(of, m)
      .filter((r) => r.state === "deleted")
      .map((r) => ({ status: "warn", line: `${upper(r.rule)} was deleted on ${m.host}.`, change: putBack(of, m) })),
  ({ network }, { host, hostId, suggestEndpoint: endpoint }) =>
    endpoint === ""
      ? []
      : [
          {
            status: "warn",
            line: `The others reach ${host} at ${endpoint}.`,
            change: { label: "Use it", review: { action: "wireguard.host.update", title: `Address of ${host}`, input: { network: network.name, hostId, endpoint }, done: `The others reach ${host} at ${endpoint}` } },
          },
        ],
  ({ network: { name } }, { host, suggestMtu: mtu }) =>
    mtu === 0
      ? []
      : [
          {
            status: "warn",
            line: `${host} needs an MTU of ${mtu} or less.`,
            change: { label: "Change it", review: { action: "wireguard.network.update", title: `MTU of ${name}`, input: { network: name, mtu }, done: `The MTU of ${name} is ${mtu}` } },
          },
        ],
  (_, { host, hostId, state }) => {
    switch (state) {
      case "off":
        return [{ status: "warn", line: `WireGuard is turned off on ${host}.`, link: { label: "Turn it on", to: hostPath(hostId, "/wireguard") } }]
      case "old":
        return [{ status: "warn", line: `The agent of ${host} is too old for WireGuard.`, link: { label: "Update its agent", to: hostPath(hostId) } }]
      case "revoked":
        return [{ status: "warn", line: `${host} is revoked, so the others drop it.`, link: { label: "Open the host", to: hostPath(hostId) } }]
    }
    return []
  },
]

export const stepsOf = (of: NetworkDetails): Step[] => STEPS.flatMap((stepOf, kind) => of.members.flatMap((m) => stepOf(of, m).map((step, i) => ({ ...step, id: `${kind}-${m.hostId}-${i}`, host: m.host }))))

// ---- Creating a network

export const nameProblem = (name: string) => (/^[a-z]([a-z0-9-]{0,10}[a-z0-9])?$/.test(name) ? undefined : "Use up to 12 small letters, digits and dashes, starting with a letter.")

export const rangeProblem = (range: string) => (/^\d+\.\d+\.\d+\.\d+\/2[2-7]$/.test(range) ? undefined : "Enter a private range from /22 to /27, such as 10.83.7.0/24.")

// Why a host cannot be added. What two of them need is longer and comes from the host.
export const OPTION: Record<Exclude<HostOption["state"], "ready">, string> = {
  member: "In this network already",
  offline: "Offline",
  silent: "No answer",
  old: "Update its agent",
  off: "Turned off on this host",
  container: "WireGuard is not loaded on the machine this container runs on",
  unsupported: "Its kernel has no WireGuard",
  refused: "This network does not fit there",
}

export const ENDPOINT_KIND: Record<Endpoint["kind"], string> = {
  own: "its own address",
  private: "in a private network",
  seen: "its router's or provider's address",
}

// Reached is where the others reach a host, as a form has it: the value of an address
// that Darkpanel proposes, NOWHERE, or OTHER for the one that is typed.
export interface Reached {
  choice: string
  typed: string
}

export const NOWHERE = "none"
export const OTHER = "other"

// reachedAt is what is chosen for a host: at first the address that Darkpanel proposes
// first, and that again when the chosen one is gone.
export function reachedAt({ endpoints }: HostOption, chosen?: Reached): Reached {
  if (chosen !== undefined && [NOWHERE, OTHER, ...endpoints.map((e) => e.value)].includes(chosen.choice)) return chosen
  return { choice: endpoints[0]?.value ?? NOWHERE, typed: "" }
}

export const endpointOf = ({ choice, typed }: Reached) => (choice === OTHER ? typed.trim() : choice)

export const endpointProblem = (reached: Reached) => (endpointOf(reached) === "" ? "Enter an address other machines can use, such as 203.0.113.7." : undefined)
