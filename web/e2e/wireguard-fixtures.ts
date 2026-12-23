import type { Change, Guard, Plan } from "../src/api/types"
import * as fx from "../src/modules/wireguard/fixtures"
import type { Device, NetworkDetails, NetworkList } from "../src/modules/wireguard/types"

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
      output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null,
    }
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
