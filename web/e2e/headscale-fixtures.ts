import type { Change, Plan, Step } from "../src/api/types"
import * as fx from "../src/modules/headscale/fixtures"
import type { HostOptions, Server, ServerStatus } from "../src/modules/headscale/types"
import { statusLoggedOut, statusRunning } from "../src/modules/tailscale/fixtures"

// HeadscaleState names what the Headscale pages find at first. What is changed there shows in
// what is read from then on.
export interface HeadscaleState {
  // The rows of the list, or else the one server of web-1 and how it stands.
  list?: keyof typeof fx.serverLists
  server?: keyof typeof fx.servers
  // Whether that is behind a proxy of the admin's.
  own?: boolean
  // What a host without a server answers.
  without?: keyof typeof fx.empties
  hosts?: keyof typeof fx.hostLists
  policy?: keyof typeof fx.policies
  // The step fails that asks for the certificate, or that signs a host in.
  fail?: boolean
  // Whether web-1 is signed in, and to which control server.
  node?: "signedOut" | "tailscale" | "headscale" | "elsewhere"
  // Whether the caller is an operator of the hosts, who may read nothing of the module.
  member?: boolean
}

type Input = Record<string, unknown>
interface Answer {
  status?: number
  json: unknown
}

const ACTION = /^\/api\/v1\/(?:hosts\/([^/]+)\/)?actions\/([^/]+)\/v1\/(read|plan|apply)$/
const NODE = /^\/api\/v1\/hosts\/([^/]+)\/resources\/tailscale\/status$/
const CHANGE = /^\/api\/v1\/changes\/([^/]+)(\/steps)?$/
// The changes of the module; npm and the core have more, which other pages use.
const OURS = /^(headscale\.|npm\.proxyhost\.websockets$|core\.module\.enable$)/
const WEB_1 = fx.hostIdOf("web-1")
const PHRASES: Record<string, string> = { "headscale.server.remove": "hs.example.com", "headscale.data.delete": "darkpanel-headscale-data" }

const problem = (status: number, code: string, detail: string): Answer => ({ status, json: { type: "about:blank", title: detail, status, detail, code } })
const output = (json: unknown): Answer => ({ json: { output: json } })

const nodes = {
  signedOut: statusLoggedOut,
  tailscale: statusRunning,
  headscale: { ...statusRunning, controlServer: "https://hs.example.com", tailnet: "hs.example.com", magicDNSSuffix: "tailnet.internal" },
  elsewhere: { ...statusRunning, controlServer: "https://hs.other.example" },
}

// headscaleMock answers for the Headscale servers, and for what their pages read beside them, as
// the controller and the hosts do.
export function headscaleMock({ list, server = "fine", own = false, without = "none", hosts = "default", policy = "tags", fail = false, node = "tailscale", member = false }: HeadscaleState) {
  const plans = new Map<string, { hostId: string | null; action: string; input: Input }>()
  const changes = new Map<string, Change>()
  const steps = new Map<string, Step[]>()
  const now = own ? fx.behindOwn(fx.servers[server]) : fx.servers[server]
  const { fine } = fx.servers
  // A host without a server, but with the data of one.
  const [bare] = fx.serverLists.onlyKept.servers
  let rows: Server[] = list === undefined ? [now.server] : fx.serverLists[list].servers
  const statuses = new Map<string, ServerStatus | null>(list === undefined ? [[WEB_1, now.status]] : [])
  let options: HostOptions = fx.hostLists[hosts]
  let at: keyof typeof nodes = node

  // become is what the server of a host is from now on, or that it is gone.
  function become(hostId: string, next: fx.Found | null) {
    const host = fx.hosts.find((h) => h.id === hostId)!
    const others = rows.filter((s) => s.hostId !== hostId)
    rows = next === null ? others : [...others, { ...next.server, hostId, host: host.name }]
    statuses.set(hostId, next?.status ?? fx.empties.none)
  }

  function read(action: string, hostId: string, input: Input): Answer | null {
    if (member && action.startsWith("headscale.")) return problem(403, "auth.forbidden", "this needs the admin scope")
    switch (action) {
      case "core.host.list": {
        const [off, docker] = [rows.some((s) => s.hostId === WEB_1 && s.off), server !== "docker" || list !== undefined]
        const module = (m: (typeof fx.hosts)[number]["modules"][number]) => (m.id === "headscale" ? { ...m, enabled: !off, available: docker } : m)
        const online = rows.find((s) => s.hostId === WEB_1)?.online ?? true
        const scope = member ? "operate" : "admin"
        return output({ hosts: fx.hosts.map((h) => (h.id === WEB_1 ? { ...h, scope, online, modules: h.modules.map(module) } : { ...h, scope })) })
      }
      case "headscale.server.list":
        return output({ servers: rows })
      case "headscale.server.check":
        return output(rows.find((s) => s.hostId === input.hostId) ?? { ...bare, hostId: input.hostId, keptDomain: "" })
      case "headscale.server.status": {
        const status = statuses.get(hostId)
        return status === null ? problem(409, "module.unavailable", "the module is unavailable") : output(status ?? fx.empties[without])
      }
      case "headscale.host.list":
        return output(options)
      case "headscale.policy.get":
        return output(fx.policies[policy])
      case "npm.instance.list":
        return output(fx.instances)
      case "cloudflare.account.get":
        return output({ connected: true })
    }
    return null
  }

  function plan(action: string, hostId: string | null, input: Input): Answer {
    const planId = `plan-headscale-${plans.size + 1}`
    plans.set(planId, { hostId, action, input })
    const like = action === fx.joinPlan.action ? fx.joinPlan : fx.deployPlan
    const diff: Plan["diff"] = action === like.action ? like.diff : [{ op: "~", text: [action, ...Object.values(input).map(String)].join(" ") }]
    return { json: { ...like, planId, hostId, action, diff, confirmation: PHRASES[action] ?? null } satisfies Plan }
  }

  // does makes a change that went through, and answers its output.
  function does(action: string, hostId: string | null, input: Input): unknown {
    const id = String(hostId ?? input.hostId)
    switch (action) {
      case "headscale.server.deploy": {
        const found = input.proxy === "own" ? fx.behindOwn(fine) : fine
        become(id, { ...found, server: { ...found.server, domain: String(input.domain), url: `https://${String(input.domain)}` }, status: { ...found.status!, domain: String(input.domain), url: `https://${String(input.domain)}` } })
        return { url: `https://${String(input.domain)}` }
      }
      case "headscale.server.unpublish":
        become(id, fx.behindOwn(fine))
        return { domain: fine.server.domain }
      case "headscale.server.remove":
        become(id, null)
        if (input.deleteData !== true) {
          rows = [...rows, { ...bare!, hostId: id, host: "web-1", keptDomain: fine.server.domain }]
          statuses.set(id, { ...fx.empties.kept, keptData: { ...fx.empties.kept.keptData!, domain: fine.server.domain } })
        }
        return { domain: fine.server.domain, keptVolume: input.deleteData === true ? "" : "darkpanel-headscale-data" }
      case "headscale.data.delete":
        become(id, null)
        return { volume: "darkpanel-headscale-data" }
      case "headscale.host.join":
        options = { hosts: options.hosts.map((h) => (h.hostId === input.hostId ? { ...h, state: "joined", notes: [] } : h)) }
        if (input.hostId === WEB_1) at = "headscale"
        return { ...fx.joined, dnsName: `${options.hosts.find((h) => h.hostId === input.hostId)!.name}.tailnet.internal` }
    }
    // Every other change mends the server.
    become(id, own && action !== "headscale.server.publish" ? fx.behindOwn(fine) : fine)
    return null
  }

  const make = (action: string, hostId: string | null, more: Partial<Change>): Change => {
    const change: Change = {
      id: `01MHS${String(changes.size + 1).padStart(21, "0")}`, hostId, action, version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: fx.headscaleNow, updatedAt: fx.headscaleNow, revertDeadline: null,
      output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null, ...more,
    }
    changes.set(change.id, change)
    return change
  }

  function apply(planId: string): Answer {
    const { action, hostId, input } = plans.get(planId)!
    const composite = /^headscale\.(server\.(deploy|publish|unpublish)|host\.join)$/.test(action)
    if (!composite) return { json: make(action, hostId, { output: does(action, hostId, input) }) }
    // The controller answers at once and goes on; the next read finds the change at its end.
    if (!fail) return { status: 202, json: { ...make(action, null, { class: "composite", output: does(action, null, input) }), state: "applying", output: null } }
    const join = action === "headscale.host.join"
    const [step, error] = join ? ["login", { code: "tailscale.login_failed", message: fx.loginRefused }] : ["cert", { code: "npm.certificate_failed", message: fx.certificateRefused }]
    const child = make(join ? "tailscale.node.login" : "npm.certificate.request", WEB_1, { state: "failed", error })
    const change = make(action, null, { class: "composite", state: "failed", error: { code: error.code, message: `step ${step} failed: ${error.message}` } })
    steps.set(change.id, [{ id: step, ordinal: 1, host: WEB_1, action: `${child.action}/v1`, state: "failed", attempt: 1, childChangeId: child.id, earlierChildChangeIds: null, childDeadline: null, error }])
    return { status: 202, json: { ...change, state: "applying", error: null } }
  }

  // answer is the reply to a request of the Headscale pages, null for any other.
  return function answer(path: string, body: { input?: Input; planId?: string }): Answer | null {
    const [, hostId, action = "", op] = ACTION.exec(path) ?? []
    if (op === "read") return read(action, hostId ?? "", body.input ?? {})
    if (op !== undefined && OURS.test(action)) return op === "plan" ? plan(action, hostId ?? null, body.input ?? {}) : apply(body.planId ?? "")
    if (NODE.exec(path)?.[1] === WEB_1) return { json: nodes[at] }
    const [, id = "", ofSteps] = CHANGE.exec(path) ?? []
    const change = changes.get(id)
    return change === undefined ? null : { json: ofSteps === undefined ? change : { steps: steps.get(id) ?? [] } }
  }
}
