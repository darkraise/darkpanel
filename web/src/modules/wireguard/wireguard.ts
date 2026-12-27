import { useQuery } from "@tanstack/react-query"
import { readAction } from "@/api/client"
import type { Status } from "@/components/visual/status"
import { formatAgo, formatClock, formatTime } from "@/lib/format"
import { whole } from "@/lib/form"
import type { Review } from "@/lib/reviews"
import type { Connection, Device, DeviceState, Endpoint, HostDetails, HostList, HostOption, Member, MemberState, Network, NetworkDetails, NetworkList, PairState, PortState, Removal, RuleState, UnknownNetwork } from "./types"

// The start of every stored read's key. api/events.ts knows it, so that a change reads
// them again.
export const wireguardKey = (...parts: string[]) => ["wireguard", ...parts] as const

// What asks the hosts has a key of its own: no event asks them again.
export const askKey = (network = "") => ["wireguard-ask", "hosts", network] as const
export const askHostKey = (hostId: string) => ["wireguard-ask", "host", hostId] as const

export const readNetworks = () => readAction<NetworkList>("wireguard.network.list", 1)
export const readNetwork = (network: string) => readAction<NetworkDetails>("wireguard.network.get", 1, { network })
export const askHost = (hostId: string) => readAction<HostDetails>("wireguard.host.get", 1, { hostId })

// useAskedHosts asks every host whether it can join a new network, or the one that is
// named. It asks once, and again only when it is told to, so that nothing changes under
// whoever fills in a form.
export const useAskedHosts = (network?: string) =>
  useQuery({ queryKey: askKey(network), queryFn: () => readAction<HostList>("wireguard.host.list", 1, { network }), staleTime: Infinity, gcTime: 0 })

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

const nextTry = ({ retryAt }: Pick<Member, "retryAt">) => (retryAt === null ? "" : `Next try at ${when(retryAt)}.`)
const sentences = (...parts: string[]) => parts.filter((p) => p !== "").join(" ")

// The hosts that cannot be told anything now.
const UNREACHED: MemberState[] = ["offline", "silent", "old", "off"]
const ABSENT: MemberState[] = ["revoked", ...UNREACHED]

// networkPill is the state of a network in a word or two. Only its members tell which
// hosts it waits for.
export function networkPill({ state, hosts, pairs }: Network, members: Member[] = []): Pill {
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
      if (hosts < 2) return { status: "ok", label: "Ready" }
      return pairs === 0 ? { status: "warn", label: "No connection possible" } : { status: "ok", label: "Connected" }
  }
}

const MEMBER: Record<MemberState, Pill> = {
  revoked: { status: "warn", label: "Revoked" },
  offline: { status: "warn", label: "Offline" },
  silent: { status: "warn", label: "No answer" },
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
  return since === null ? pill : { ...pill, label: `${pill.label} since ${when(since)}` }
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

const lastSeen = (pill: Pill, at: string | null): Pill => (pill === DEVICE.seen && at !== null ? { ...pill, label: `${pill.label} ${formatAgo(at).toLowerCase()}` } : pill)

export const devicePill = ({ state, seenAt }: Device) => lastSeen(DEVICE[state], seenAt)

const CONNECTION: Record<PairState | DeviceState, Pill> = {
  ...DEVICE,
  unknown: { status: "warn", label: "Unknown" },
  waiting: { status: "info", label: "Waiting" },
  impossible: { status: "off", label: "Not possible" },
  connecting: { status: "info", label: "Connecting" },
  down: { status: "error", label: "Not connected" },
}

export const connectionPill = ({ state, handshakeAt }: Connection) => lastSeen(CONNECTION[state], handshakeAt)

// connectionReason is why a connection does not stand, or nothing. In these states the
// why of a device only repeats the state.
export const connectionReason = ({ state, why }: Connection) => (["connected", "seen", "never"].includes(state) ? "" : why)

const TROUBLE: Status[] = ["error", "warn", "info", "ok", "off"]
const troubleOf = (c: Connection) => TROUBLE.indexOf(CONNECTION[c.state].status)

// byTrouble puts the connections that do not stand first.
export const byTrouble = (connections: Connection[]) => [...connections].sort((a, b) => troubleOf(a) - troubleOf(b))

export const removalPill = ({ state }: Removal): Pill => (state === "working" ? { status: "info", label: "Being removed" } : MEMBER[state])

// removalNotes say what a host that has to drop a network waits for, where its pill does
// not say it all.
export const removalNotes = (r: Removal) => [r.detail === removalPill(r).label ? "" : r.detail, nextTry(r)].filter((note) => note !== "")

export interface DeviceNote {
  host: string
  said: string
  hint: string
}

const IN_THE_WAY: DeviceState[] = ["old-key", "old-address", "blocked"]

// deviceNotes say what is wrong with a device at each of its hosts. One that sleeps
// sends nothing, so that a host has not heard from it lately is no fault.
export function deviceNotes({ name }: Pick<Network, "name">, { hosts }: Device, members: Member[]): DeviceNote[] {
  const told = (hostId: string) => members.every((m) => m.hostId !== hostId || !UNREACHED.includes(m.state))
  return hosts.flatMap(({ hostId, host, state, why, hint }) => {
    if (state !== "removed") return IN_THE_WAY.includes(state) ? [{ host, said: why, hint }] : []
    const byHand = `${hint}. To cut it off there by hand: systemctl disable --now darkpanel-wg-${name}. That takes ${host} out of the whole network until Darkpanel sets it up again.`
    return [{ host, said: `${host} still lets it in`, hint: hint === "" || told(hostId) ? hint : byHand }]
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

const hasDevice = ({ peers }: Member) => peers.some((p) => p.device !== "" && p.state !== "removed")

// reachOf says what hosts or devices may reach, and at which hosts that is not so: what
// a host lets in is said as it is and not as the network wants it.
export function reachOf({ network, members }: NetworkDetails, who: "hosts" | "devices"): Reach {
  const [open, every] = who === "hosts" ? [network.hostsOpen, "every port of each other"] : [network.devicesOpen, "every port of their hosts"]
  const reached = who === "hosts" ? members : members.filter(hasDevice)
  const exceptions = reached.flatMap((m) => {
    const why = exceptionOf(m, open, who === "hosts" ? m.hostsRule : m.devicesRule)
    return why === null ? [] : [`${m.host}: ${why}`]
  })
  return { text: open ? every : "open ports only", exceptions }
}

// ---- The changes that need no form

type Of = Pick<Network, "name">

// canTryAgain is whether it changes anything to tell a host its part again: it waits for
// its next try, a rule of it was deleted, or the others do not know its key.
export const canTryAgain = ({ state, retryAt, portRule, hostsRule, devicesRule }: Member) =>
  retryAt !== null || state === "key" || [portRule, hostsRule, devicesRule].includes("deleted")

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

export const removeDeviceOf = ({ name }: Of, device: string): Review => ({
  action: "wireguard.device.remove",
  title: `Remove ${device} from ${name}`,
  input: { network: name, name: device },
  done: `${device} removed`,
})

export const deleteNetworkOf = ({ name }: Of): Review => ({
  action: "wireguard.network.delete",
  title: `Delete the network ${name}`,
  input: { network: name },
  done: `Network ${name} deleted`,
})

const CLEAR = "wireguard.host.clear"

export const clearAgainOf = ({ network, name, host, hostId }: Removal): Review => ({
  action: CLEAR,
  title: `Try again to remove ${name} from ${host}`,
  input: { network, hostId },
  done: `${host} is told again`,
})

export const clearUnknownOf = ({ network, name }: UnknownNetwork, hostId: string): Review => ({
  action: CLEAR,
  title: `Remove the network ${name}`,
  input: { network, hostId },
  done: `${name} is being removed`,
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

// Switches are what a network wants to let in. A host's own page does not know them.
export type Switches = Of & Partial<Pick<Network, "hostsOpen" | "devicesOpen">>

function rulesOf({ hostsOpen, devicesOpen }: Switches, m: Member): { state: RuleState; rule: string; wanted: boolean | undefined }[] {
  return [
    { state: m.portRule, rule: `the rule for ${m.port}/udp`, wanted: m.endpoint !== "" },
    { state: m.hostsRule, rule: "the rule that lets hosts in", wanted: hostsOpen },
    { state: m.devicesRule, rule: "the rule that lets devices in", wanted: devicesOpen && hasDevice(m) },
  ]
}

function firewallLine(of: Switches, m: Member): string {
  const refused = rulesOf(of, m).filter((r) => r.state === "refused")
  const said = [
    ["refused", refused.filter((r) => r.wanted === true)],
    ["keeps", refused.filter((r) => r.wanted === false)],
  ] as const
  const parts = said.flatMap(([verb, rules]) => (rules.length === 0 ? [] : [`${verb} ${rules.map((r) => r.rule).join(" and ")}`]))
  return `The firewall of ${m.host} ${parts.join(" and ") || "refused a rule"}.`
}

const tryAgain = (of: Of, m: Member) => ({ label: "Try again", review: syncOf(of, m) })
// The host is told again then too, which brings every deleted rule back.
const putBack = (of: Of, m: Member) => ({ label: "Put it back", review: { ...syncOf(of, m), title: `Put the rules back on ${m.host}`, done: `The rules come back on ${m.host}` } })
const upper = (text: string) => text[0]!.toUpperCase() + text.slice(1)

type StepOf = (of: Switches, m: Member) => Omit<Step, "id" | "host">[]

function keySteps(of: Switches, m: Member): ReturnType<StepOf> {
  if (m.state !== "key") return []
  const change = tryAgain(of, m)
  // A key that nobody asked for is taken over by itself, and the detail says when.
  if (m.retryAt === null) return [{ status: "error", line: m.detail, change }]
  const line = `${m.host} uses a key it must not use`
  return [{ status: "error", line: sentences(`${line}.`, nextTry(m)), said: m.detail.replace(line, "").replace(/^: /, ""), change }]
}

// The steps in the order in which they matter.
const STEPS: StepOf[] = [
  (of, m) => (m.state === "refused" ? [{ status: "error", line: sentences(`${m.host} refused the change.`, nextTry(m)), said: m.detail, change: tryAgain(of, m) }] : []),
  (of, m) =>
    m.state === "firewall"
      ? [{ status: "error", line: sentences(firewallLine(of, m), nextTry(m)), said: m.detail, change: tryAgain(of, m), link: { label: "Open its firewall", to: hostPath(m.hostId, "/firewall") } }]
      : [],
  keySteps,
  (of, m) => (m.state === "working" && m.retryAt !== null ? [{ status: "warn", line: sentences(`${m.detail}.`, nextTry(m)), change: tryAgain(of, m) }] : []),
  (of, m) =>
    rulesOf(of, m)
      .filter((r) => r.state === "deleted")
      .map((r) => ({ status: "warn", line: `${upper(r.rule)} was deleted on ${m.host}.`, change: putBack(of, m) })),
  ({ name }, { host, hostId, suggestEndpoint: endpoint }) =>
    endpoint === ""
      ? []
      : [
          {
            status: "warn",
            line: `The others reach ${host} at ${endpoint}.`,
            change: { label: "Use it", review: { action: "wireguard.host.update", title: `Change the address of ${host}`, input: { network: name, hostId, endpoint }, done: `The others reach ${host} at ${endpoint}` } },
          },
        ],
  ({ name }, { host, suggestMtu: mtu }) =>
    mtu === 0
      ? []
      : [
          {
            status: "warn",
            line: `${host} needs an MTU of ${mtu} or less.`,
            change: { label: "Change it", review: { action: "wireguard.network.update", title: `Change the MTU of ${name}`, input: { network: name, mtu }, done: `The MTU of ${name} is ${mtu}` } },
          },
        ],
  (_, { host, hostId, state, detail }) => {
    switch (state) {
      case "silent":
        return [{ status: "warn", line: `${host} is connected and does not answer.`, said: detail, link: { label: "Open the host", to: hostPath(hostId) } }]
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

export const stepsOf = (of: Switches, members: Member[]): Step[] => STEPS.flatMap((stepOf, kind) => members.flatMap((m) => stepOf(of, m).map((step, i) => ({ ...step, id: `${kind}-${m.hostId}-${i}`, host: m.host }))))

// ---- What forms ask

export const NAME_RULE = "Use up to 12 small letters, digits and dashes, starting with a letter."
export const nameProblem = (name: string) => (/^[a-z]([a-z0-9-]{0,10}[a-z0-9])?$/.test(name) ? undefined : NAME_RULE)

export const rangeProblem = (range: string) => (/^\d+\.\d+\.\d+\.\d+\/2[2-7]$/.test(range) ? undefined : "Enter a private range from /22 to /27, such as 10.83.7.0/24.")

export const NO_HOST = "Choose at least one host"
export const HOSTS_OPEN = "Hosts may reach every port of each other"
export const DEVICES_OPEN = "Devices may reach every port of their hosts"
export const SWITCH_NOTE = "Off: only open ports, and published container ports where Docker runs."

const MTU_MIN = 1280
const MTU_MAX = 1420
export const mtuOf = (text: string) => whole(text, MTU_MIN, MTU_MAX)
export const MTU_PROBLEM = `Enter an MTU from ${MTU_MIN} to ${MTU_MAX}`

export const deviceNameProblem = (name: string) => (/^[a-z0-9][a-z0-9-]{0,30}$/.test(name) ? undefined : "Use up to 31 small letters, digits and dashes, starting with a letter or digit.")

export const keyProblem = (key: string) => (/^[A-Za-z0-9+/]{43}=$/.test(key) ? undefined : "Enter the 44 characters of a WireGuard public key.")

const LEFT_OUT: Record<Exclude<HostOption["state"], "ready">, string> = {
  member: "In this network already",
  offline: "Offline",
  silent: "No answer",
  old: "Update its agent",
  off: "Turned off on this host",
  container: "WireGuard is not loaded on the machine this container runs on",
  unsupported: "Its kernel has no WireGuard",
  refused: "This network does not fit there",
}

// leftOut is why a host cannot be added, or nothing. That a network does not fit there
// only the host can explain.
export const leftOut = ({ state, reason }: HostOption) => (state === "ready" ? undefined : state === "refused" && reason !== "" ? reason : LEFT_OUT[state])

// needs is what has to be done on a host, or on the machine it runs on, before it can be
// added.
export const needs = ({ state, reason }: HostOption) => (state === "container" || state === "unsupported" ? reason : "")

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

// reachedAt is what is chosen for a host: at first the address that it has, or else the
// one that Darkpanel proposes first, and that again when the chosen one is gone.
export function reachedAt({ endpoints }: Pick<HostOption, "endpoints">, chosen?: Reached, now: Reached = { choice: endpoints[0]?.value ?? NOWHERE, typed: "" }): Reached {
  return chosen !== undefined && [NOWHERE, OTHER, ...endpoints.map((e) => e.value)].includes(chosen.choice) ? chosen : now
}

// reachedNow is the address that a host of a network has, as a form has it: one that
// Darkpanel proposes, when it is at the host's own port, else as if it was typed.
export function reachedNow({ endpoint, port }: Member, proposed: Endpoint[]): Reached {
  if (endpoint === "") return { choice: NOWHERE, typed: "" }
  const same = proposed.find(({ value }) => endpoint === `${value.includes(":") ? `[${value}]` : value}:${port}`)
  return same === undefined ? { choice: OTHER, typed: endpoint } : { choice: same.value, typed: "" }
}

export const endpointOf = ({ choice, typed }: Reached) => (choice === OTHER ? typed.trim() : choice)

export const endpointProblem = (reached: Reached) => (endpointOf(reached) === "" ? "Enter an address other machines can use, such as 203.0.113.7." : undefined)

// NewValue is a value of a host that a device has to know anew.
export interface NewValue {
  host: string
  what: "public key" | "endpoint"
  value: string
  // It may be the one that the device knows already.
  maybe: boolean
}

// newValuesOf are the values to change in the configuration of a device. Of a host with
// a new key the controller does not say whether its address is new too.
export function newValuesOf({ hosts }: Pick<Device, "hosts">, members: Member[]): NewValue[] {
  return hosts.flatMap(({ hostId, host, state }): NewValue[] => {
    const now = members.find((m) => m.hostId === hostId)
    if (now === undefined || (state !== "old-key" && state !== "old-address")) return []
    const endpoint: NewValue = { host, what: "endpoint", value: now.endpoint, maybe: state === "old-key" }
    const values: NewValue[] = state === "old-key" ? [{ host, what: "public key", value: now.publicKey, maybe: false }, endpoint] : [endpoint]
    return values.filter((v) => v.value !== "")
  })
}
