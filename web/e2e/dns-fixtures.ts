import type { Change, DiffLine, Effect, EffectKind, Guard, Plan } from "../src/api/types"
import { ownValue, valueText } from "../src/modules/cloudflare/dns/dns"
import * as fx from "../src/modules/cloudflare/dns/fixtures"
import type { ChangeKind, DnsRecord } from "../src/modules/cloudflare/dns/types"
import type { ProxyHostList } from "../src/modules/npm/types"

// DnsState names the state in which the DNS pages find example.com.
export type DnsState = keyof typeof fx.domains

type Input = Record<string, unknown>

// Step is a change of a record from before to after; one that adds has no before, and
// one that deletes no after.
interface Step {
  kind: ChangeKind
  before?: DnsRecord
  after?: DnsRecord
}

const ACTION = /\/actions\/([^/]+)\/v1\/(read|plan|apply)$/
const CHANGE = /^\/api\/v1\/changes\/([^/]+)(?:\/(effects|undo))?$/
const EFFECT: Record<ChangeKind, EffectKind> = { create: "create", update: "modify", delete: "delete" }

const NEW: DnsRecord = {
  id: "", type: "A", name: "", content: "", priority: null, weight: null, port: null, target: "", flags: null, tag: "", value: "", ttl: 1, proxied: false,
  throughProxy: false, proxiable: true, comment: "", changeId: "", hiddenBy: "", createdOn: fx.dnsNow, modifiedOn: fx.dnsNow, lock: null,
}

// What is left of a change whose answer was lost.
const LOST = /cloudflare\.record:\S+/.exec(fx.ended.lost.error.message)![0]

// The undo of what was last done to these names is refused.
const REFUSED_UNDO: Record<string, fx.Refusal> = { "blog.example.com": fx.refusedUndo.changed, "relay.example.com": fx.refusedUndo.later }

const PROXY_HOSTS: ProxyHostList = {
  items: [{ id: 1, domains: ["blog.example.com", "example.com"], forwardScheme: "http", forwardHost: "127.0.0.1", forwardPort: 8080, certificateId: 0, accessListId: 0, sslForced: false, hsts: false, websockets: false, enabled: true, reserved: "", unclaimed: false }],
}

// written is the record that a create asks for, or that before becomes by an update.
function written(input: Input, before: DnsRecord): DnsRecord {
  const given = Object.fromEntries(Object.entries(input).filter(([field]) => field in before))
  const r = { ...before, ...given, name: input.newName ?? input.name, modifiedOn: fx.dnsNow } as DnsRecord
  if (r.type === "SRV") r.content = `${r.weight} ${r.port} ${r.target}`
  if (r.type === "CAA") r.content = `${r.flags} ${r.tag} "${r.value}"`
  if (r.type === "TXT" && !r.content.startsWith('"')) r.content = `"${r.content}"`
  return { ...r, ttl: r.proxied ? 1 : r.ttl }
}

const line = (r: DnsRecord) => `${r.type} ${r.name} -> ${valueText(r)}${r.proxied ? ", proxied" : ""}`
const fieldsOf = (r: DnsRecord) => ({ name: r.name, value: ownValue(r), priority: String(r.priority ?? ""), TTL: r.ttl === 1 ? "automatic" : String(r.ttl), proxy: r.proxied ? "on" : "off", comment: r.comment })

function diffOf({ before, after }: Step): DiffLine[] {
  if (before === undefined) return [{ op: "+", text: line(after!) }]
  if (after === undefined) return [{ op: "-", text: line(before) }]
  const to = fieldsOf(after)
  const changed = Object.entries(fieldsOf(before)).flatMap(([field, from]): DiffLine[] => {
    const next = to[field as keyof typeof to]
    return from === next ? [] : [{ op: "-", text: `${field} ${from}` }, { op: "+", text: `${field} ${next}` }].filter(({ text }) => text !== `${field} `)
  })
  return changed.length === 0 ? [] : [{ op: " ", text: line(before) }, ...changed]
}

// dnsMock answers for example.com as the controller does. Its records follow the changes
// that are applied to them, and the undo of a change takes it back.
export function dnsMock(state: DnsState) {
  const { details, list } = fx.domains[state]
  const { zone } = list
  let records = list.records
  let recent = details.changes
  const plans = new Map<string, Step>()
  const changes = new Map<string, Step & { change: Change; effect: Effect }>()

  const total = () => list.total - list.records.length + records.length

  function keep(id: string, step: Step, over: Partial<Change>): Change {
    const { kind, before, after } = step
    const change: Change = {
      id, hostId: null, action: `cloudflare.record.${kind}`, version: 1, class: "compensable", state: "completed", actor: "user:admin", createdAt: fx.dnsNow, updatedAt: fx.dnsNow, revertDeadline: null,
      output: null, error: null, compensatedBy: null, parentChangeId: null, owner: null, repairedBy: null, repairOutcome: null, override: null, ...over,
    }
    const lost = change.state === "needs_repair"
    const effect: Effect = {
      changeId: id, seq: 1, kind: EFFECT[kind], resource: lost ? LOST : `cloudflare.record:${zone.id}/${(after ?? before)?.id ?? id.slice(-6).padStart(32, "0")}`, local: false, inverseLocal: false, commitBy: null,
      state: lost ? "unresolved" : change.state === "reverted" ? "undone" : "made", reason: lost ? "uncertain" : "",
      before: { state: null }, after: null, post: null, undoTo: null, undoResource: "", current: null, resolution: "", resolvedBy: "", resolvedAt: null,
    }
    changes.set(id, { ...step, change, effect })
    return change
  }
  for (const { changeId, kind, type, name, state: ended, at } of recent) {
    const after = records.find((r) => r.type === type && r.name === name)
    keep(changeId, { kind, after, before: kind === "update" ? after : undefined }, { state: ended, createdAt: at, updatedAt: at, error: ended === "needs_repair" ? fx.ended.lost.error : null })
  }

  function read(action: string): unknown {
    switch (action) {
      case "cloudflare.zone.list":
        return state === "worst" ? fx.zonesWorst : { ...fx.zonesDefault, zones: [details.zone, ...fx.zonesDefault.zones.slice(1)] }
      case "cloudflare.zone.get":
        return { ...details, records: details.records === null ? null : total(), changes: recent.slice(0, 10) }
      case "cloudflare.zone.export":
        return { zone, text: records.map((r) => `${r.name}.\t${r.ttl}\tIN\t${r.type}\t${r.priority === null ? "" : `${r.priority} `}${r.content}\n`).join(""), readAt: fx.dnsNow }
      case "cloudflare.record.list":
        return { ...list, records, total: total() }
      case "npm.proxyhost.list":
        return PROXY_HOSTS
    }
    return undefined
  }

  function plan(action: string, input: Input): Plan {
    const kind = action.split(".")[2] as ChangeKind
    const before = records.find((r) => r.id === input.record)
    const step: Step = { kind, before, after: kind === "delete" ? undefined : written(input, before ?? NEW) }
    const guards: Guard[] = []
    if (before?.proxied === true && step.after?.proxied === false) {
      const overridden = Array.isArray(input.overrides) && input.overrides.includes("cloudflare.origin")
      guards.push({ id: "cloudflare.origin", ok: overridden, message: `${step.after.content} becomes public. An undo cannot hide it again.`, overridable: true, overridden })
    }
    const planId = `plan-dns-${plans.size + 1}`
    plans.set(planId, step)
    const diff = diffOf(step)
    // A change that changes nothing has no notes either.
    if (diff.length > 0) diff.push({ op: " ", text: "a change made at Cloudflare between this check and the write is not detected" })
    return { planId, hostId: null, action, version: 1, inputHash: "sha256:fixture", diff, guards, expiresAt: "2099-01-01T00:00:00Z", confirmation: null }
  }

  function apply(planId: string): Change {
    const { kind, before, after } = plans.get(planId)!
    const n = String(changes.size)
    const id = `01MDNS${n.padStart(20, "0")}`
    const record = after && { ...after, id: before?.id ?? n.padStart(32, "0"), changeId: before?.changeId ?? id, throughProxy: after.proxied && !zone.paused }
    const { type, name, id: recordId } = (record ?? before)!
    records = [...records.filter((r) => r.id !== before?.id), ...(record === undefined ? [] : [record])]
    recent = [{ changeId: id, kind, type, name, state: "completed", at: fx.dnsNow }, ...recent]
    return keep(id, { kind, before, after: record }, { output: record === undefined ? { zone, id: recordId, type, name } : { zone, record } })
  }

  function undo(id: string): Change | fx.Refusal {
    const why = REFUSED_UNDO[details.changes.find((c) => c.changeId === id)?.name ?? ""]
    if (why !== undefined) return why
    const { before, after, change, ...step } = changes.get(id)!
    // Cloudflare gives a record that is created again a new id.
    const back = before && { ...before, id: after?.id ?? `b${id.slice(-31)}`.toLowerCase().padEnd(32, "0") }
    records = [...records.filter((r) => r.id !== after?.id), ...(back === undefined ? [] : [back])]
    recent = recent.map((c) => (c.changeId === id ? { ...c, state: "reverted" } : c))
    return keep(id, { ...step, before, after }, { ...change, state: "reverted", updatedAt: fx.dnsNow })
  }

  // answer is the reply to a request of the DNS pages, null for any other.
  return function answer(path: string, body: { input?: Input; planId?: string }): { status?: number; json: unknown } | null {
    const [, action = "", op] = ACTION.exec(path) ?? []
    if (op === "read") {
      const output = read(action)
      return output === undefined ? null : { json: { output } }
    }
    if (action.startsWith("cloudflare.record.")) return { json: op === "plan" ? plan(action, body.input ?? {}) : apply(body.planId ?? "") }
    const [, id = "", part] = CHANGE.exec(path) ?? []
    const found = changes.get(decodeURIComponent(id))
    if (found === undefined) return null
    if (part === "effects") return { json: { effects: [found.effect] } }
    const reply = part === "undo" ? undo(found.change.id) : found.change
    return "id" in reply ? { json: reply } : { status: 409, json: { type: "about:blank", title: "Conflict", status: 409, detail: reply.message, code: reply.code } }
  }
}
