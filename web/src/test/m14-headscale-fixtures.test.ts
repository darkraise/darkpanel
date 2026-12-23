/// <reference types="node" />
import { existsSync, readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, test } from "vitest"
import * as fx from "@/modules/headscale/fixtures"
import { headscaleMock } from "../../e2e/headscale-fixtures"
import { problems, schemaFile, schemaOf, type Schema } from "./schema-check"

const api = JSON.parse(readFileSync(path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../docs/api/openapi.json"), "utf8")) as { components: { schemas: { Change: Schema; Plan: Schema } } }

const all = (group: string, action: string, outputs: Record<string, unknown>) => Object.entries(outputs).map(([name, output]): [string, string, unknown] => [`${group}.${name}`, action, output])

const servers = Object.entries(fx.servers).flatMap(([name, found]): [string, fx.Found][] => [[name, found], [`${name}, own proxy`, fx.behindOwn(found)]])

const outputs: [name: string, action: string, output: unknown][] = [
  ...servers.map(([name, { server }]): [string, string, unknown] => [`servers.${name}`, "headscale.server.check", server]),
  ...servers.flatMap(([name, { status }]): [string, string, unknown][] => (status === null ? [] : [[`servers.${name}`, "headscale.server.status", status]])),
  ...all("serverLists", "headscale.server.list", fx.serverLists),
  ...all("empties", "headscale.server.status", fx.empties),
  ...all("hostLists", "headscale.host.list", fx.hostLists),
  ...all("policies", "headscale.policy.get", fx.policies),
  ["joined", "headscale.host.join", fx.joined],
  ["hosts", "core.host.list", { hosts: fx.hosts }],
  ["instances", "npm.instance.list", fx.instances],
]

// The schemas come with the actions; until then only the types hold the fixtures.
const known = (action: string) => existsSync(schemaFile(action))

describe("the Headscale pages' fixtures", () => {
  test("every export is checked", () => {
    const checked = ["servers", "serverLists", "empties", "hostLists", "policies", "joined", "hosts", "instances", "deployPlan", "joinPlan"]
    const parts = ["headscaleNow", "hostIdOf", "behindOwn", "certificateRefused", "loginRefused"]
    expect([...checked, ...parts].sort()).toEqual(Object.keys(fx).sort())
  })

  test.each(outputs)("%s is what %s answers", (_, action, output) => {
    if (known(action)) expect(problems(schemaOf(action, "output"), output)).toEqual([])
  })

  test.each([fx.deployPlan, fx.joinPlan])("the plan of $action is one", (plan) => {
    expect(problems(api.components.schemas.Plan, plan)).toEqual([])
  })

  test("they hold every state that a page tells apart", () => {
    const enumOf = (action: string, type: string, field: string) => (known(action) ? schemaOf(action, "output").$defs?.[type]?.properties?.[field]?.enum : undefined)
    const states = [...new Set(Object.values(fx.servers).map(({ server }) => server.public.state))].sort()
    expect(states).toEqual([...(enumOf("headscale.server.list", "Public", "state") ?? states)].sort())
    const hosts = [...new Set(fx.hostLists.default.hosts.map((h) => h.state))].sort()
    expect(hosts).toEqual([...(enumOf("headscale.host.list", "Host", "state") ?? hosts)].sort())
    const containers = [...new Set(Object.values(fx.servers).map(({ server }) => server.container as string))]
    expect(containers.sort()).toEqual(enumOf("headscale.server.status", "Status", "container")!.filter((c) => c !== "").sort())
  })
})

describe("the Headscale mock API", () => {
  const ID = fx.hostIdOf("web-1")
  type Answers = (path: string, body: object) => { json: unknown } | null
  const send = (mock: Answers, action: string, op: string, body: object, hostId?: string) =>
    mock(`/api/v1/${hostId === undefined ? "" : `hosts/${hostId}/`}actions/${action}/v1/${op}`, body)!.json

  function read(mock: Answers, action: string, input: object = {}, hostId?: string): unknown {
    const { output } = send(mock, action, "read", { input }, hostId) as { output: unknown }
    if (known(action)) expect(problems(schemaOf(action, "output"), output), action).toEqual([])
    return output
  }

  // change plans and applies one change, checks both answers, and gives the change at its end.
  function change(mock: Answers, action: string, input: object, hostId?: string): { state: string; output: unknown } {
    const plan = send(mock, action, "plan", { input }, hostId) as { planId: string }
    expect(problems(api.components.schemas.Plan, plan), action).toEqual([])
    const { id } = send(mock, action, "apply", { planId: plan.planId }, hostId) as { id: string }
    const ended = mock(`/api/v1/changes/${id}`, {})!.json as { state: string; output: unknown }
    // The schema of a change knows nothing of the output of an action.
    expect(problems(api.components.schemas.Change, { ...ended, output: null }), action).toEqual([])
    if (ended.output !== null && known(action)) expect(problems(schemaOf(action, "output"), ended.output), action).toEqual([])
    return ended
  }

  const rows = (mock: Answers) => (read(mock, "headscale.server.list") as { servers: { domain: string; proxy: string; keptDomain: string }[] }).servers.map((s) => [s.domain, s.proxy, s.keptDomain])

  test("a server is deployed, unpublished and removed, and what each host answers follows", () => {
    const mock = headscaleMock({ list: "empty" })
    expect(change(mock, "headscale.server.deploy", { hostId: ID, domain: "hs.example.com", proxy: "npm" }).output).toEqual({ url: "https://hs.example.com" })
    expect(rows(mock)).toEqual([["hs.example.com", "npm", ""]])
    read(mock, "headscale.server.status", {}, ID)
    read(mock, "headscale.server.check", { hostId: ID })
    read(mock, "headscale.policy.get", {}, ID)
    read(mock, "npm.instance.list")
    read(mock, "cloudflare.account.get")
    read(mock, "core.host.list")
    change(mock, "headscale.host.join", { serverHostId: ID, hostId: fx.hostIdOf("web-2"), tags: ["tag:server"] })
    expect((read(mock, "headscale.host.list", { hostId: ID }) as { hosts: { name: string; state: string }[] }).hosts.find((h) => h.name === "web-2")!.state).toBe("joined")
    change(mock, "headscale.server.unpublish", { hostId: ID })
    expect(rows(mock)).toEqual([["hs.example.com", "own", ""]])
    change(mock, "headscale.server.remove", {}, ID)
    expect(rows(mock)).toEqual([["", "", "hs.example.com"]])
    expect(read(mock, "headscale.server.status", {}, ID)).toMatchObject({ deployed: false, keptData: { domain: "hs.example.com", usable: true } })
    change(mock, "headscale.data.delete", {}, ID)
    expect(rows(mock)).toEqual([])
    read(mock, "headscale.server.check", { hostId: ID })
    expect([mock("/api/v1/changes/other", {}), mock("/api/v1/actions/core.token.list/v1/read", {})]).toEqual([null, null])
  })

  test("a composite that fails names the step, whose change says why", () => {
    const mock = headscaleMock({ list: "empty", fail: true })
    expect(change(mock, "headscale.server.deploy", { hostId: ID, domain: "hs.example.com", proxy: "npm" }).state).toBe("failed")
    expect(rows(mock)).toEqual([])
  })
})
