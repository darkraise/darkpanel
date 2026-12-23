import type { Change, Plan } from "../src/api/types"
import * as fx from "../src/modules/wireguard/fixtures"
import type { NetworkList } from "../src/modules/wireguard/types"

// WireguardState names what the WireGuard pages find: which list, what in the network
// that is opened, and which hosts a new one can have.
export interface WireguardState {
  list?: keyof typeof fx.networkLists
  network?: keyof typeof fx.networks
  hosts?: keyof typeof fx.hostLists
  // Two of the hosts refuse to join a new network.
  refuse?: boolean
}

type Input = Record<string, unknown>
interface Answer {
  status?: number
  json: unknown
}

const ACTION = /\/actions\/(wireguard\.[^/]+)\/v1\/(read|plan|apply)$/
const CHANGE = /^\/api\/v1\/changes\/([^/]+)$/

const problem = (status: number, code: string, detail: string, errors?: { path: string; message: string }[]): Answer => ({ status, json: { type: "about:blank", title: detail, status, detail, code, errors } })

// wireguardMock answers for the networks as the controller does. A network that is
// deleted is gone from then on.
export function wireguardMock({ list = "default", network = "connected", hosts = "default", refuse = false }: WireguardState) {
  const plans = new Map<string, { action: string; input: Input }>()
  const changes = new Map<string, Change>()
  const deleted = new Set<unknown>()

  function read(action: string, input: Input): Answer | null {
    switch (action) {
      case "wireguard.network.list": {
        const all: NetworkList = fx.networkLists[list]
        return { json: { output: { ...all, networks: all.networks.filter((n) => !deleted.has(n.name)) } } }
      }
      case "wireguard.network.get": {
        const found = fx.networks[network]
        if (input.network !== found.network.name || deleted.has(input.network)) return problem(404, "not_found", `there is no network ${String(input.network)}`)
        return { json: { output: found } }
      }
      case "wireguard.host.list":
        return { json: { output: fx.hostLists[hosts] } }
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
    plans.set(planId, { action, input })
    const made: Plan = action === fx.createPlan.action ? { ...fx.createPlan, planId } : { ...fx.createPlan, planId, action, diff: [{ op: "~", text: Object.values(input).map(String).join(" ") }] }
    return { json: { ...made, confirmation: action === "wireguard.network.delete" ? String(input.network) : null } }
  }

  function apply(planId: string): Answer {
    const { action, input } = plans.get(planId)!
    if (action === "wireguard.network.delete") deleted.add(input.network)
    const change: Change = {
      id: `01MWG${String(changes.size + 1).padStart(21, "0")}`, hostId: null, action, version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: fx.wireguardNow, updatedAt: fx.wireguardNow, revertDeadline: null,
      output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null,
    }
    changes.set(change.id, change)
    return { json: change }
  }

  // answer is the reply to a request of the WireGuard pages, null for any other.
  return function answer(path: string, body: { input?: Input; planId?: string }): Answer | null {
    const [, action, op] = ACTION.exec(path) ?? []
    if (action !== undefined) return op === "read" ? read(action, body.input ?? {}) : op === "plan" ? plan(action, body.input ?? {}) : apply(body.planId ?? "")
    const change = changes.get(CHANGE.exec(path)?.[1] ?? "")
    return change === undefined ? null : { json: change }
  }
}
