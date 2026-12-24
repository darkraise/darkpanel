import type { Change, Guard, Plan } from "../src/api/types"
import * as fx from "../src/modules/wireguard/fixtures"
import type { Device, Member, Network, NetworkDetails, NetworkList, Removal } from "../src/modules/wireguard/types"

// WireguardState names what the WireGuard pages find: which list, what in the network
// that is opened, which hosts can join one, and what the host's tab shows.
export interface WireguardState {
  list?: keyof typeof fx.networkLists
  network?: keyof typeof fx.networks
  hosts?: keyof typeof fx.hostLists
  held?: keyof typeof fx.hostDetails
  // Two of the hosts refuse to join a new network.
  refuse?: boolean
  // The caller uses the panel through the network, which a change would end.
  lockout?: boolean
  // web-2 reaches the controller through the network, so nothing may cut it off.
  agentPath?: boolean
  // The answer of the change that adds a device comes without its configuration.
  noConfig?: boolean
}

type Input = Record<string, unknown>
interface Answer {
  status?: number
  json: unknown
}

const ACTION = /\/actions\/(wireguard\.[^/]+)\/v1\/(read|plan|apply)$/
const CHANGE = /^\/api\/v1\/changes\/([^/]+)$/
const LOCKOUT = "wireguard.lockout"
// The changes that can end the way of whoever uses the panel through the network.
const GUARDED = /^wireguard\.(network\.(update|delete)|(host|device)\.remove)$/

const problem = (status: number, code: string, detail: string, errors?: { path: string; message: string }[]): Answer => ({ status, json: { type: "about:blank", title: detail, status, detail, code, errors } })

const lockout = (overridden: boolean): Guard => ({
  id: LOCKOUT, ok: overridden, overridable: true, overridden,
  message: "You use the panel from 10.83.7.130, through this network. This change ends that.",
})

// reachedAt is the place of a host whose address was given as endpoint.
function reachedAt(endpoint: string, port: number): string {
  if (endpoint === "none" || endpoint === "") return ""
  if (/^(\[.*\]|[^:]*):\d+$/.test(endpoint)) return endpoint
  return endpoint.includes(":") ? `[${endpoint}]:${port}` : `${endpoint}:${port}`
}

// wireguardMock answers for the networks as the controller does. What is added, removed
// or deleted shows in what is read from then on.
export function wireguardMock({ list = "default", network = "connected", hosts, held = "default", refuse, lockout: locks, agentPath, noConfig }: WireguardState) {
  const plans = new Map<string, { action: string; input: Input }>()
  const changes = new Map<string, Change>()
  const deleted = new Set<unknown>()
  const gone = new Set<unknown>()
  const removed = new Set<unknown>()
  const added: Device[] = []

  function read(action: string, input: Input): Answer | null {
    switch (action) {
      case "wireguard.network.list": {
        const all: NetworkList = fx.networkLists[list]
        return { json: { output: { ...all, networks: all.networks.filter((n) => !deleted.has(n.name)) } } }
      }
      case "wireguard.network.get": {
        const found: NetworkDetails = fx.networks[network]
        if (input.network !== found.network.name || deleted.has(input.network)) return problem(404, "not_found", `there is no network ${String(input.network)}`)
        const devices = [...found.devices, ...added].map((d) => (removed.has(d.name) ? fx.removedDevice(d) : d))
        return { json: { output: { ...found, members: found.members.filter((m) => !gone.has(m.hostId)), devices } } }
      }
      case "wireguard.host.list":
        return { json: { output: fx.hostLists[hosts ?? (input.network === undefined ? "default" : "joining")] } }
      case "wireguard.host.get":
        return { json: { output: fx.hostDetails[held] } }
    }
    return null
  }

  function plan(action: string, input: Input): Answer {
    const planId = `plan-wireguard-${plans.size + 1}`
    const chosen = (input.hosts ?? []) as { hostId: string }[]
    if (action === fx.createPlan.action && refuse) {
      const errors = chosen.flatMap(({ hostId }, i) => (fx.refusals[hostId] === undefined ? [] : [{ path: `/hosts/${i}`, message: fx.refusals[hostId] }]))
      if (errors.length > 0) return problem(400, "request.invalid_input", "2 hosts cannot join", errors)
    }
    if (action === "wireguard.host.remove" && agentPath) {
      return problem(409, "wireguard.agent_path", "web-2 reaches the controller through the network office, and this change would cut it off. Enroll it again with another controller address, or revoke it")
    }
    plans.set(planId, { action, input })
    const made: Plan = action === fx.createPlan.action ? { ...fx.createPlan, planId } : { ...fx.createPlan, planId, action, diff: [{ op: "~", text: Object.values(input).map(String).join(" ") }] }
    const overridden = ((input.overrides ?? []) as string[]).includes(LOCKOUT)
    return { json: { ...made, guards: locks && GUARDED.test(action) ? [lockout(overridden)] : [], confirmation: action === "wireguard.network.delete" ? String(input.network) : null } }
  }

  // joined is a host that was just added, which has not been told yet.
  function joined(hostId: string, endpoint?: string): Member {
    const { name, endpoints } = fx.hostLists.joining.hosts.find((h) => h.hostId === hostId)!
    const setUp = fx.networks.settingUp.members.find((m) => m.state === "working")!
    const at = reachedAt(endpoint ?? endpoints[0]?.value ?? "none", 51820)
    return { ...setUp, hostId, host: name, address: "10.83.7.6", port: 51820, endpoint: at, endpointKind: at === "" ? "" : (endpoints[0]?.kind ?? "own") }
  }

  // cleared is a network that a host was told to drop: one that waited for that, or one
  // that is no part of any here. Those are on the tab of web-1.
  function cleared({ network: id, hostId }: Input): Removal {
    const waiting = [...fx.networkLists[list].removals, ...fx.hostDetails[held].removals].find((r) => r.network === id && r.hostId === hostId)
    const name = fx.hostDetails[held].others.find((n) => n.network === id)?.name ?? ""
    return waiting ?? { network: String(id), name, hostId: String(hostId), host: "web-1", state: "working", detail: "Being removed", retryAt: null }
  }

  // changed is what a change answers beside that of a new device.
  function changed(action: string, input: Input): Network | Member | Removal | Device {
    const { network: of, members, devices } = fx.networks[network]
    const member = members.find((m) => m.hostId === input.hostId)
    switch (action) {
      case "wireguard.network.create":
        return { ...of, name: String(input.name) }
      case "wireguard.network.update":
        return { ...of, mtu: (input.mtu ?? of.mtu) as number, hostsOpen: (input.hostsOpen ?? of.hostsOpen) as boolean, devicesOpen: (input.devicesOpen ?? of.devicesOpen) as boolean }
      case "wireguard.network.delete":
        return of
      case "wireguard.host.add":
        return joined(input.hostId as string, input.endpoint as string | undefined)
      case "wireguard.host.update":
        return { ...member!, endpoint: reachedAt(input.endpoint as string, member!.port) }
      case "wireguard.host.remove":
      case "wireguard.host.sync":
        return member!
      case "wireguard.host.clear":
        return cleared(input)
      case "wireguard.device.remove":
        return fx.removedDevice([...devices, ...added].find((d) => d.name === input.name)!)
    }
    throw new Error(`the mock does not know what ${action} answers`)
  }

  // addDevice answers what the change that adds a device does, and lists it from now on.
  function addDevice({ name, hosts: ids, publicKey }: Input): unknown {
    const members = fx.networks[network].members.filter((m) => (ids as string[]).includes(m.hostId))
    added.push(fx.newDevice(String(name), members.map((m) => m.host)))
    const answer = publicKey !== undefined ? fx.devicesAdded.ownKey : members.length > 1 ? fx.devicesAdded.eightHosts : fx.devicesAdded.oneHost
    return noConfig ? null : { ...answer, name }
  }

  function apply(planId: string): Answer {
    const { action, input } = plans.get(planId)!
    if (action === "wireguard.network.delete") deleted.add(input.network)
    if (action === "wireguard.host.remove") gone.add(input.hostId)
    if (action === "wireguard.device.remove") removed.add(input.name)
    const change: Change = {
      id: `01MWG${String(changes.size + 1).padStart(21, "0")}`, hostId: null, action, version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: fx.wireguardNow, updatedAt: fx.wireguardNow, revertDeadline: null,
      output: action === "wireguard.device.add" ? null : changed(action, input), error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null,
    }
    // The configuration of a new device is in the first answer alone.
    changes.set(change.id, change)
    return { json: action === "wireguard.device.add" ? { ...change, output: addDevice(input) } : change }
  }

  // answer is the reply to a request of the WireGuard pages, null for any other.
  return function answer(path: string, body: { input?: Input; planId?: string }): Answer | null {
    const [, action, op] = ACTION.exec(path) ?? []
    if (action !== undefined) return op === "read" ? read(action, body.input ?? {}) : op === "plan" ? plan(action, body.input ?? {}) : apply(body.planId ?? "")
    const change = changes.get(CHANGE.exec(path)?.[1] ?? "")
    return change === undefined ? null : { json: change }
  }
}
