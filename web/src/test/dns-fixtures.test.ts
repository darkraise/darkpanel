/// <reference types="node" />
import { readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, test } from "vitest"
import type { Change, Plan } from "@/api/types"
import * as fx from "@/modules/cloudflare/dns/fixtures"
import type { RecordList, Zone, ZoneDetails, ZoneList } from "@/modules/cloudflare/dns/types"
import { dnsMock, type DnsState } from "../../e2e/dns-fixtures"
import { problems, schemaOf, type Schema } from "./schema-check"

const lists = Object.entries(fx).filter(([name]) => name.startsWith("zones")) as [string, ZoneList][]
const domains = Object.entries(fx.domains) as [string, fx.Domain][]
const plans = Object.entries(fx.plans) as [string, Plan][]

// The exports that are no answer of a read or a plan: the time they are read at, the
// refusals and the ends of changes, which the controller writes itself, and the hosts as
// far as the form shows them.
const PARTS = ["dnsNow", "refused", "refusedUndo", "ended", "hosts", "crowdedPlan"]

const api = JSON.parse(readFileSync(path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../docs/api/openapi.json"), "utf8")) as { components: { schemas: { Change: Schema; Plan: Schema } } }

// reasonOf is why the controller changes no record of a domain, as far as the domain
// itself tells.
function reasonOf({ status, type }: Zone): string {
  if (status !== "active") return "status"
  return type === "full" ? "" : type
}

describe("the DNS pages' fixtures", () => {
  test("every export is checked", () => {
    expect([...PARTS, ...lists.map(([name]) => name), "domains", "plans"].sort()).toEqual(Object.keys(fx).sort())
  })

  test.each(lists)("%s is what cloudflare.zone.list answers", (_, list) => {
    expect(problems(schemaOf("cloudflare.zone.list", "output"), list)).toEqual([])
    for (const zone of list.zones) expect([zone.reason, zone.editable], zone.name).toEqual([reasonOf(zone), reasonOf(zone) === ""])
    const names = list.zones.map((z) => z.name)
    expect(names).toEqual([...names].sort())
  })

  test.each(domains)("the domain %s is what cloudflare.zone.get and cloudflare.record.list answer", (_, { details, list }) => {
    expect(problems(schemaOf("cloudflare.zone.get", "output"), details)).toEqual([])
    expect(problems(schemaOf("cloudflare.record.list", "output"), list)).toEqual([])
  })

  test.each(domains)("the domain %s holds only what the controller can say", (_, { details, list }) => {
    const { zone, records, total, truncated } = list
    expect(details.zone.reason).toBe(reasonOf(details.zone))
    const more = total > 5000 ? "large" : ["", "names"]
    expect([details.zone.reason === "" ? more : details.zone.reason].flat()).toContain(zone.reason)
    for (const z of [zone, details.zone]) expect(z.editable).toBe(z.reason === "")
    expect({ ...zone, editable: true, reason: "" }).toEqual({ ...details.zone, editable: true, reason: "" })
    expect([null, total]).toContain(details.records)
    // Both come from one answer.
    if (details.records === null) expect(details.quota).toBeNull()
    expect([records.length <= 5000, truncated]).toEqual([true, total > records.length])
    expect(new Set(records.map((r) => r.id)).size).toBe(records.length)
    for (const r of records) {
      if (r.proxied) expect([r.ttl, r.proxiable, ["A", "AAAA", "CNAME"].includes(r.type)], r.name).toEqual([1, true, true])
      if (zone.paused || zone.status !== "active") expect(r.throughProxy, r.name).toBe(false)
      else if (r.proxied && r.hiddenBy === "") expect(r.throughProxy, r.name).toBe(true)
    }
  })

  test("the default domain has a record of each kind with a form, of others, and of each kind of lock", () => {
    const { records } = fx.domains.default.list
    expect(records.map((r) => r.type)).toEqual(expect.arrayContaining(["A", "AAAA", "CNAME", "MX", "TXT", "SRV", "CAA", "NS", "LOC", "TLSA", "SSHFP", "NAPTR"]))
    expect([...new Set(records.flatMap((r) => (r.lock === null ? [] : [`${r.lock.scope} ${r.lock.pageTitle}`])))].sort()).toEqual(["all ", "all Hostnames", "value ", "value DERP", "value Panel exposure"])
    expect(records.filter((r) => r.hiddenBy !== "").map((r) => r.name)).toEqual(["a.sub.example.com"])
    expect(records.filter((r) => r.throughProxy && !r.proxied && r.type === "A").map((r) => r.name)).toEqual(["cdn.example.com"])
  })

  test.each(plans)("the plan %s is one", (_, plan) => {
    expect(problems(api.components.schemas.Plan, plan)).toEqual([])
    for (const { op, text } of plan.diff) expect([op, text]).toEqual([expect.stringMatching(/^[-+ ]$/), expect.stringMatching(/^\S/)])
  })

  // The limits of Cloudflare and of the controller, which no schema names.
  test("the worst cases are as long as they get", () => {
    expect(fx.zonesWorst.zones).toHaveLength(40)
    const longest = (names: string[]) => Math.max(...names.map((n) => n.length))
    const names = fx.zonesWorst.zones.map((z) => z.name)
    expect([longest(names), longest(names.flatMap((n) => n.split(".")))]).toEqual([253, 63])
    const { records } = fx.domains.worst.list
    expect(records).toHaveLength(3500)
    expect([longest(records.map((r) => r.comment)), longest(records.flatMap((r) => r.name.split(".")))]).toEqual([100, 63])
    const text = records.find((r) => r.type === "TXT")!.content
    expect([text.split('" "').join("").length - 2, longest(text.split('" "')) <= 256]).toEqual([4000, true])
    expect(fx.domains.large.list).toMatchObject({ total: 12400, truncated: true })
    expect(fx.plans.worst.guards.map((g) => [g.id, g.ok])).toEqual([["cloudflare.mail", false], ["cloudflare.names", false], ["cloudflare.origin", false]])
    expect([fx.crowdedPlan.guards.filter((g) => !g.ok).length, fx.crowdedPlan.diff.filter((line) => line.op === " ").length - 1]).toEqual([4, 12])
  })
})

describe("the DNS mock API", () => {
  const input = { zone: fx.domains.default.details.zone.id }
  const pathOf = (action: string, op: string) => `/api/v1/actions/${action}/v1/${op}`

  // mock asks one, and fails on an answer that is not of the schema.
  function mock(state: DnsState = "default") {
    const answer = dnsMock(state)
    const ask = (path: string, body: object = {}) => answer(path, body)!
    const read = <T>(action: string): T => {
      const { output } = ask(pathOf(action, "read"), { input }).json as { output: T }
      expect(problems(schemaOf(action, "output"), output), action).toEqual([])
      return output
    }
    const planned = (action: string, fields: object): Plan => {
      const plan = ask(pathOf(action, "plan"), { input: { ...input, ...fields } }).json as Plan
      expect(problems(api.components.schemas.Plan, plan)).toEqual([])
      return plan
    }
    const apply = (plan: Plan): Change => {
      const change = ask(pathOf(plan.action, "apply"), { planId: plan.planId }).json as Change
      expect(problems(api.components.schemas.Change, { ...change, output: null })).toEqual([])
      expect(problems(schemaOf(plan.action, "output"), change.output)).toEqual([])
      return change
    }
    const undo = (id: string) => ask(`/api/v1/changes/${id}/undo`)
    const names = () => read<RecordList>("cloudflare.record.list").records.map((r) => `${r.type} ${r.name} ${r.content}`)
    const changes = () => read<ZoneDetails>("cloudflare.zone.get").changes
    return { answer, ask, read, planned, apply, undo, names, changes }
  }

  test.each(Object.keys(fx.domains) as DnsState[])("answers every read as its schema says for the domain %s", (state) => {
    const { read } = mock(state)
    for (const action of ["cloudflare.zone.list", "cloudflare.zone.get", "cloudflare.record.list", "cloudflare.zone.export", "npm.proxyhost.list"]) read(action)
  })

  test("keeps what a change did, and takes it back", () => {
    const { read, planned, apply, undo, names, changes } = mock()
    const before = names()
    const add = planned("cloudflare.record.create", { type: "TXT", name: "status.example.com", content: "up", ttl: 300, comment: "Status page" })
    expect(add.diff[0]).toEqual({ op: "+", text: "TXT status.example.com -> up" })
    const added = apply(add)
    expect(names()).toEqual([...before, 'TXT status.example.com "up"'])
    expect(changes()[0]).toMatchObject({ changeId: added.id, kind: "create", name: "status.example.com", state: "completed" })

    const mail = fx.domains.default.list.records.find((r) => r.type === "A" && r.name === "mail.example.com")!
    const removed = apply(planned("cloudflare.record.delete", { record: mail.id, name: mail.name }))
    expect(names()).not.toContain("A mail.example.com 203.0.113.25")
    expect(undo(removed.id)).toMatchObject({ json: { id: removed.id, state: "reverted" } })
    expect([...names()].sort()).toEqual([...before, 'TXT status.example.com "up"'].sort())
    // Cloudflare gives a record that is made again another id.
    const back = read<RecordList>("cloudflare.record.list").records.find((r) => r.type === "A" && r.name === "mail.example.com")!
    expect([back.id === mail.id, { ...back, id: mail.id }]).toEqual([false, mail])
    expect(changes().slice(0, 2).map((c) => [c.name, c.state])).toEqual([["mail.example.com", "reverted"], ["status.example.com", "completed"]])
  })

  test("plans nothing for an edit that changes nothing", () => {
    const { planned } = mock()
    const mail = fx.domains.default.list.records.find((r) => r.type === "A" && r.name === "mail.example.com")!
    expect(planned("cloudflare.record.update", { record: mail.id, name: mail.name, ttl: mail.ttl })).toMatchObject({ diff: [], guards: [] })
  })

  test("asks for the override before a server's address becomes public", () => {
    const { planned, apply } = mock()
    const blog = fx.domains.default.list.records.find((r) => r.name === "blog.example.com")!
    const off = { record: blog.id, name: blog.name, proxied: false }
    // Without the notes, which this one leaves out, it is what the controller answers.
    const { diff, guards } = planned("cloudflare.record.update", off)
    expect([diff.slice(0, 3), guards]).toEqual([fx.plans.guard.diff.slice(0, 3), fx.plans.guard.guards])
    const overridden = planned("cloudflare.record.update", { ...off, overrides: ["cloudflare.origin"] })
    expect(overridden.guards).toEqual(fx.plans.overridden.guards)
    expect(apply(overridden).output).toMatchObject({ record: { id: blog.id, proxied: false, throughProxy: false } })
  })

  test("refuses the undo of what was changed since, and knows the changes of the domain", () => {
    const { ask, undo, changes } = mock()
    const idOf = (name: string) => changes().find((c) => c.name === name)!.changeId
    expect(undo(idOf("blog.example.com"))).toMatchObject({ status: 409, json: { code: "cloud.conflict", detail: fx.refusedUndo.changed.message } })
    expect(undo(idOf("relay.example.com"))).toMatchObject({ status: 409, json: { detail: fx.refusedUndo.later.message } })
    expect(ask(`/api/v1/changes/${idOf("vpn.example.com")}`).json).toMatchObject({ state: "needs_repair", error: fx.ended.lost.error })
    expect(ask(`/api/v1/changes/${idOf("vpn.example.com")}/effects`).json).toMatchObject({ effects: [{ state: "unresolved" }] })
  })

  test("leaves every other request to others", () => {
    const { answer } = mock()
    expect([answer("/api/v1/changes/other", {}), answer(pathOf("core.host.list", "read"), {}), answer("/api/v1/auth/session", {})]).toEqual([null, null, null])
  })
})
