import type { Change, Plan, SignInSettings, Step } from "../src/api/types"
import * as fx from "../src/modules/headscale/fixtures"
import type { Device, HostOptions, Policy, RelayChoice, Server, ServerStatus } from "../src/modules/headscale/types"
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
  devices?: keyof typeof fx.deviceLists
  users?: keyof typeof fx.userLists
  keys?: keyof typeof fx.keyLists
  // The step fails that asks for the certificate, or that signs a host in; no code is known,
  // and no policy good.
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
const OUTPUT = /^\/api\/v1\/changes\/([^/]+)\/output$/
const NODE = /^\/api\/v1\/hosts\/([^/]+)\/resources\/tailscale\/status$/
const CHANGE = /^\/api\/v1\/changes\/([^/]+)(\/steps|\/effects)?$/
// The changes of the module; npm and the core have more, which other pages use.
const OURS = /^(headscale\.|npm\.proxyhost\.websockets$|core\.module\.enable$)/
const WEB_1 = fx.hostIdOf("web-1")
const PHRASES: Record<string, string> = { "headscale.server.remove": "hs.example.com", "headscale.data.delete": "darkpanel-headscale-data" }

const problem = (status: number, code: string, detail: string): Answer => ({ status, json: { type: "about:blank", title: detail, status, detail, code } })
const output = (json: unknown): Answer => ({ json: { output: json } })

const tailscales = {
  signedOut: statusLoggedOut,
  tailscale: statusRunning,
  headscale: { ...statusRunning, controlServer: "https://hs.example.com", tailnet: "hs.example.com", magicDNSSuffix: "tailnet.internal" },
  elsewhere: { ...statusRunning, controlServer: "https://hs.other.example" },
}

// headscaleMock answers for the Headscale servers, and for what their pages read beside them, as
// the controller and the hosts do.
export function headscaleMock({ list, server = "fine", own = false, without = "none", hosts = "default", policy = "tags", devices = "default", users = "default", keys = "default", fail = false, node = "tailscale", member = false }: HeadscaleState) {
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
  let stored: Policy = fx.policies[policy]
  let nodes: Device[] = fx.deviceLists[devices].nodes
  let people = fx.userLists[users].users
  let joinKeys = fx.keyLists[keys].keys
  // The outputs that are told once.
  const secrets = new Map<string, unknown>()
  let at: keyof typeof tailscales = node

  // become is what the server of a host is from now on, or that it is gone.
  function become(hostId: string, next: fx.Found | null) {
    const host = fx.hosts.find((h) => h.id === hostId)!
    const others = rows.filter((s) => s.hostId !== hostId)
    rows = next === null ? others : [...others, { ...next.server, hostId, host: host.name }]
    statuses.set(hostId, next?.status ?? fx.empties.none)
  }

  function read(action: string, hostId: string, input: Input): Answer | null {
    if (action === "auth.settings.get") return output({ oidc: null, tailscale: { enabled: true, requireTotp: true } } satisfies SignInSettings)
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
        return output(stored)
      case "headscale.node.list":
        return output({ nodes, truncated: fx.deviceLists[devices].truncated })
      case "headscale.user.list":
        return output({ users: people.map((u) => ({ ...u, devices: Math.max(u.devices, nodes.filter((n) => n.user === u.name).length) })), truncated: false })
      case "headscale.key.list":
        return output({ keys: joinKeys, truncated: fx.keyLists[keys].truncated })
      case "derp.server.list":
        return output(server === "relayGone" ? { ...fx.derpServers, servers: fx.derpServers.servers.filter((s) => s.host !== "edge-1") } : fx.derpServers)
      case "derp.server.status": {
        const status = fx.derpStatuses[hostId]
        return status === undefined ? problem(503, "host.offline", "the host is offline") : output(status)
      }
      case "npm.instance.list":
        return output(fx.instances)
      case "cloudflare.account.get":
        return output({ connected: true })
    }
    return null
  }

  function phraseOf(action: string, input: Input): string | null {
    if (/^headscale\.node\.(expire|delete)$/.test(action)) return nodes.find((n) => n.id === input.node)!.name
    if (action === "headscale.user.delete") return people.find((u) => u.id === input.user)!.name
    return PHRASES[action] ?? null
  }

  function plan(action: string, hostId: string | null, input: Input): Answer {
    if (fail && action === "headscale.policy.set") return problem(422, "headscale.policy_invalid", fx.policyRefused)
    if (action === "headscale.policy.set" && input.base !== stored.hash) return problem(409, "headscale.policy_changed", "somebody changed the policy since you opened it")
    const planId = `plan-headscale-${plans.size + 1}`
    plans.set(planId, { hostId, action, input })
    const like = action === fx.joinPlan.action ? fx.joinPlan : fx.deployPlan
    const diff: Plan["diff"] = action === like.action ? like.diff : [{ op: "~", text: [action, ...Object.values(input).map(String)].join(" ") }]
    return { json: { ...like, planId, hostId, action, diff, confirmation: phraseOf(action, input) } satisfies Plan }
  }

  // edit changes a device, and answers it.
  function edit(id: unknown, over: Partial<Device>): Device {
    nodes = nodes.map((n) => (n.id === id ? { ...n, ...over } : n))
    return nodes.find((n) => n.id === id)!
  }

  // manages changes what the server of a host holds, and answers the output, or undefined for
  // any other change.
  function manages(action: string, input: Input): unknown {
    switch (action) {
      case "headscale.node.register": {
        if (input.createUser === true) people = [...people, { id: "9", name: String(input.user), devices: 0, createdAt: fx.headscaleNow }]
        const known = nodes.some((n) => n.id === fx.registered.id)
        const { again, ...device } = { ...fx.registered, user: String(input.user), again: known }
        if (!known) nodes = [...nodes, device]
        return { ...device, again }
      }
      case "headscale.node.rename":
        return edit(input.node, { name: String(input.name) })
      case "headscale.node.set-tags":
        return edit(input.node, { tags: input.tags as string[], user: "" })
      case "headscale.node.set-routes": {
        const allowed = input.routes as string[]
        const { routes, exitNode } = nodes.find((n) => n.id === input.node)!
        return edit(input.node, { routes: routes.map((r) => ({ ...r, approved: allowed.includes(r.prefix) })), exitNode: { ...exitNode, approved: allowed.includes("0.0.0.0/0") } })
      }
      case "headscale.node.set-expiry":
        return edit(input.node, { expires: input.expires as string | null })
      case "headscale.node.expire":
        return edit(input.node, { expires: fx.headscaleNow, online: false })
      case "headscale.node.delete": {
        const gone = nodes.find((n) => n.id === input.node)
        nodes = nodes.filter((n) => n !== gone)
        return gone
      }
      case "headscale.user.create": {
        const added = { id: "9", name: String(input.name), devices: 0, createdAt: fx.headscaleNow }
        people = [...people, added]
        return added
      }
      case "headscale.user.delete": {
        const gone = people.find((u) => u.id === input.user)
        people = people.filter((u) => u !== gone)
        return gone
      }
      case "headscale.key.revoke":
        joinKeys = joinKeys.filter((k) => k.id !== input.key)
        return { id: input.key }
      case "headscale.policy.set":
        if (input.addCacheLine === true) return undefined
        stored = { ...stored, text: String(input.text), hash: "c81e728d9d4c2f63", updatedAt: fx.headscaleNow }
        return stored
    }
    return undefined
  }

  // does makes a change that went through, and answers its output.
  function does(action: string, hostId: string | null, input: Input): unknown {
    const id = String(hostId ?? input.hostId)
    const managed = manages(action, input)
    if (managed !== undefined) return managed
    switch (action) {
      case "headscale.relays.set": {
        const present = rows.find((s) => s.hostId === id)!
        const relays = (input.relays as RelayChoice[]).map((r) => ({ ...r, hostName: fx.derpServers.servers.find((s) => s.hostId === r.hostId)!.hostName }))
        const relaysFrom = input.tailscale === true ? fx.headscaleNow : null
        become(id, { server: { ...present, relays, relayDrift: [] }, status: { ...fine.status!, relays, relaysFrom } })
        return { relays, relaysFrom }
      }
      case "headscale.server.update":
        become(id, own ? fx.behindOwn(fine) : fine)
        return { from: "0.29.8", to: "0.29.9" }
      case "headscale.apikey.renew":
        become(id, own ? fx.behindOwn(fine) : fine)
        return { renewed: true, expires: fine.server.keyExpires }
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
        options = { ...options, hosts: options.hosts.map((h) => (h.hostId === input.hostId ? { ...h, state: "joined", notes: [] } : h)) }
        if (input.hostId === WEB_1) at = "headscale"
        return { ...fx.joined, dnsName: `${options.hosts.find((h) => h.hostId === input.hostId)!.name}.tailnet.internal` }
    }
    if (action === "headscale.policy.set") stored = { ...stored, cacheLine: true }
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
    if (fail && action === "headscale.node.register") return { json: make(action, hostId, { state: "failed", error: { code: "headscale.code_unknown", message: fx.codeUnknown } }) }
    if (action === "headscale.key.create") {
      const change = make(action, hostId, {})
      const { key, ...known } = { ...fx.newKey, tags: (input.tags as string[] | undefined) ?? [], user: String(input.user ?? "") }
      joinKeys = [known, ...joinKeys]
      secrets.set(change.id, { ...known, key })
      return { status: 202, json: { ...change, state: "applying" } }
    }
    const composite = /^headscale\.(server\.(deploy|publish|unpublish)|host\.join|relays\.set)$/.test(action)
    if (!composite) return { json: make(action, hostId, { output: does(action, hostId, input) }) }
    // The controller answers at once and goes on; the next read finds the change at its end.
    if (!fail) return { status: 202, json: { ...make(action, null, { class: "composite", output: does(action, null, input) }), state: "applying", output: null } }
    const join = action === "headscale.host.join"
    const [step, error] = join ? ["login", { code: "tailscale.login_failed", message: fx.loginRefused }] : ["cert", { code: "npm.certificate_failed", message: fx.certificateRefused }]
    const child = make(join ? "tailscale.node.login" : "npm.certificate.request", WEB_1, { state: "failed", error })
    // What the steps before it made was taken back, which is another end than one without any.
    const change = make(action, null, { class: "composite", state: "reverted", error: { code: error.code, message: `step ${step} failed: ${error.message}` } })
    steps.set(change.id, [{ id: step, ordinal: 1, host: WEB_1, action: `${child.action}/v1`, state: "undone", attempt: 1, childChangeId: child.id, earlierChildChangeIds: null, childDeadline: null, error }])
    return { status: 202, json: { ...change, state: "applying", error: null } }
  }

  // answer is the reply to a request of the Headscale pages, null for any other.
  return function answer(path: string, body: { input?: Input; planId?: string }): Answer | null {
    const [, hostId, action = "", op] = ACTION.exec(path) ?? []
    if (op === "read") return read(action, hostId ?? "", body.input ?? {})
    if (op !== undefined && OURS.test(action)) return op === "plan" ? plan(action, hostId ?? null, body.input ?? {}) : apply(body.planId ?? "")
    if (NODE.exec(path)?.[1] === WEB_1) return { json: tailscales[at] }
    const [, told = ""] = OUTPUT.exec(path) ?? []
    if (told !== "") {
      const value = secrets.get(told)
      secrets.delete(told)
      return value === undefined ? problem(404, "not_found", "this output was taken before") : { json: { value } }
    }
    const [, id = "", of] = CHANGE.exec(path) ?? []
    const change = changes.get(id)
    if (change === undefined) return null
    return { json: of === undefined ? change : of === "/steps" ? { steps: steps.get(id) ?? [] } : { effects: [] } }
  }
}
