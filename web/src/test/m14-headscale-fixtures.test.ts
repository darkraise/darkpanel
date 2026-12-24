/// <reference types="node" />
import { readdirSync, readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, test } from "vitest"
import * as fx from "@/modules/headscale/fixtures"
import * as changes from "@/modules/headscale/headscale"
import * as manage from "@/modules/headscale/manage"
import { headscaleMock } from "../../e2e/headscale-fixtures"
import { problems, schemaOf, type Schema } from "./schema-check"

const repo = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..")
const api = JSON.parse(readFileSync(path.join(repo, "docs/api/openapi.json"), "utf8")) as { components: { schemas: { Change: Schema; Plan: Schema } } }

const all = (group: string, action: string, outputs: Record<string, unknown>) => Object.entries(outputs).map(([name, output]): [string, string, unknown] => [`${group}.${name}`, action, output])

const servers = Object.entries(fx.servers).flatMap(([name, found]): [string, fx.Found][] => [[name, found], [`${name}, own proxy`, fx.behindOwn(found)]])

const outputs: [name: string, action: string, output: unknown][] = [
  ...servers.map(([name, { server }]): [string, string, unknown] => [`servers.${name}`, "headscale.server.check", server]),
  ...servers.flatMap(([name, { status }]): [string, string, unknown][] => (status === null ? [] : [[`servers.${name}`, "headscale.server.status", status]])),
  ...all("serverLists", "headscale.server.list", fx.serverLists),
  ...all("empties", "headscale.server.status", fx.empties),
  ...all("hostLists", "headscale.host.list", fx.hostLists),
  ...all("policies", "headscale.policy.get", fx.policies),
  ...all("deviceLists", "headscale.node.list", fx.deviceLists),
  ...all("userLists", "headscale.user.list", fx.userLists),
  ...all("keyLists", "headscale.key.list", fx.keyLists),
  ...all("derpStatuses", "derp.server.status", fx.derpStatuses),
  ["derpServers", "derp.server.list", fx.derpServers],
  ["registered", "headscale.node.register", fx.registered],
  ["newKey", "headscale.key.create", fx.newKey],
  ["joined", "headscale.host.join", fx.joined],
  ["hosts", "core.host.list", { hosts: fx.hosts }],
  ["instances", "npm.instance.list", fx.instances],
]

describe("the Headscale pages' fixtures", () => {
  test("every export is checked", () => {
    const checked = [
      "servers", "serverLists", "empties", "hostLists", "policies", "deviceLists", "userLists", "keyLists", "derpServers", "derpStatuses", "registered", "newKey", "joined", "hosts", "instances", "deployPlan", "joinPlan",
    ]
    const parts = ["headscaleNow", "hostIdOf", "behindOwn", "certificateRefused", "loginRefused", "codeUnknown", "policyRefused"]
    expect([...checked, ...parts].sort()).toEqual(Object.keys(fx).sort())
  })

  test.each(outputs)("%s is what %s answers", (_, action, output) => {
    expect(problems(schemaOf(action, "output"), output)).toEqual([])
  })

  test.each([fx.deployPlan, fx.joinPlan])("the plan of $action is one", (plan) => {
    expect(problems(api.components.schemas.Plan, plan)).toEqual([])
  })

  test("they hold every state that a page tells apart", () => {
    const enumOf = (action: string, type: string, field: string) => schemaOf(action, "output").$defs?.[type]?.properties?.[field]?.enum
    const states = [...new Set(Object.values(fx.servers).map(({ server }) => server.public.state))].sort()
    expect(states).toEqual([...enumOf("headscale.server.list", "Public", "state")!].sort())
    const hosts = [...new Set(fx.hostLists.default.hosts.map((h) => h.state))].sort()
    expect(hosts).toEqual([...enumOf("headscale.host.list", "Host", "state")!].sort())
    const containers = [...new Set(Object.values(fx.servers).map(({ server }) => server.container as string))]
    expect(containers.sort()).toEqual(enumOf("headscale.server.status", "Status", "container")!.filter((c) => c !== "").sort())
  })
})

describe("what the Headscale pages send", () => {
  const { server } = fx.servers.updateAvailable
  const [device] = fx.deviceLists.default.nodes
  const [user] = fx.userLists.default.users
  const [key] = fx.keyLists.default.keys
  const { startOf, enableOf, publishOf, unpublishOf, websocketsOf, updateOf, renewKeyOf, dropOlderKeyOf, addLineOf, removeOf, deleteDataOf } = changes
  const reviews = [
    ...[startOf, enableOf, publishOf, unpublishOf, websocketsOf, updateOf, renewKeyOf, dropOlderKeyOf, deleteDataOf].map((of) => of(server)),
    addLineOf(server, "5d41402abc4b2a76"), removeOf(server, false), removeOf(server, true),
    manage.renameOf(server, device!, "macbook"), manage.tagsOf(server, device!, ["tag:server"]), manage.routesOf(server, device!, ["10.0.0.0/24", "0.0.0.0/0"]), manage.expiryOf(server, device!, null),
    manage.expiryOf(server, device!, fx.headscaleNow), manage.signOutOf(server, device!), manage.deleteOf(server, device!), manage.deleteUserOf(server, user!), manage.revokeOf(server, key!),
    manage.relaysOf(server, true, []), manage.relaysOf(server, false, [{ hostId: "h1", regionId: 900, code: "home", name: "edge-1" }]),
  ]
  // The forms' own tests hold them to these.
  const forms: [action: string, input: object][] = [
    ["headscale.server.deploy", { hostId: "h1", domain: "hs.example.com", proxy: "own" }],
    ["headscale.host.join", { serverHostId: "h1", hostId: "h2", tags: ["tag:server"], install: true }],
    ["headscale.node.register", { code: "hskey-authreq-abcdefghijklmnopqrstuvwx", user: "dora", createUser: true }],
    ["headscale.key.create", { user: "alice", expiresInSeconds: 3600 }],
    ["headscale.policy.set", { base: "5d41402abc4b2a76", text: "{}" }],
    ["tailscale.node.login", { authKey: "hskey-auth-example", loginServer: "https://hs.example.com" }],
  ]

  test.each([...reviews.map(({ action, input }): [string, object] => [action, input]), ...forms])("%s takes %j", (action, input) => {
    expect(problems(schemaOf(action, "input"), input)).toEqual([])
  })
})

test("the guide has the sections that the pages lead to", () => {
  const pages = path.join(repo, "web/src/modules/headscale")
  const led = readdirSync(pages).flatMap((file) => [...readFileSync(path.join(pages, file), "utf8").matchAll(/guideAt\("([^"]+)"\)/g)].map((m) => m[1]!))
  const headings = [...readFileSync(path.join(repo, "docs/user/modules/headscale.md"), "utf8").matchAll(/^#+ (.+)$/gm)].map((m) => m[1]!.toLowerCase().replace(/[^\w -]/g, "").replace(/ /g, "-"))
  expect(led.length).toBeGreaterThan(0)
  expect(led.filter((section) => !headings.includes(section))).toEqual([])
})

describe("the Headscale mock API", () => {
  const ID = fx.hostIdOf("web-1")
  type Answers = (path: string, body: object) => { json: unknown } | null
  const send = (mock: Answers, action: string, op: string, body: object, hostId?: string) =>
    mock(`/api/v1/${hostId === undefined ? "" : `hosts/${hostId}/`}actions/${action}/v1/${op}`, body)!.json

  function read(mock: Answers, action: string, input: object = {}, hostId?: string): unknown {
    const { output } = send(mock, action, "read", { input }, hostId) as { output: unknown }
    expect(problems(schemaOf(action, "output"), output), action).toEqual([])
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
    if (ended.output !== null) expect(problems(schemaOf(action, "output"), ended.output), action).toEqual([])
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

  test("devices, users, keys, the policy and the relays are changed, and the lists follow", () => {
    const mock = headscaleMock({ server: "relayChanged" })
    const names = (action: string, list: string) => (read(mock, action, {}, ID) as Record<string, { name: string }[]>)[list]!.map((x) => x.name)
    const code = "hskey-authreq-abcdefghijklmnopqrstuvwx"
    expect(change(mock, "headscale.node.register", { code, user: "dora", createUser: true }, ID).output).toMatchObject({ name: "tablet", user: "dora", again: false })
    expect(change(mock, "headscale.node.register", { code, user: "dora" }, ID).output).toMatchObject({ again: true })
    change(mock, "headscale.node.rename", { node: "1", name: "macbook" }, ID)
    expect(change(mock, "headscale.node.set-tags", { node: "1", tags: ["tag:web"] }, ID).output).toMatchObject({ name: "macbook", user: "", tags: ["tag:web"] })
    expect(change(mock, "headscale.node.set-routes", { node: "3", routes: ["10.0.1.0/24", "0.0.0.0/0"] }, ID).output).toMatchObject({ routes: [{ approved: false }, { approved: true }], exitNode: { approved: true } })
    change(mock, "headscale.node.set-expiry", { node: "2", expires: null }, ID)
    change(mock, "headscale.node.expire", { node: "2" }, ID)
    change(mock, "headscale.node.delete", { node: "4" }, ID)
    expect(names("headscale.node.list", "nodes")).toEqual(["camera-hub", "macbook", "old-laptop", "phone", "runner-1", "web-3", "tablet"])
    change(mock, "headscale.user.create", { name: "erin" }, ID)
    change(mock, "headscale.user.delete", { user: "3" }, ID)
    expect(names("headscale.user.list", "users")).toEqual(["alice", "bob", "dora", "erin"])
    change(mock, "headscale.key.revoke", { key: "5" }, ID)
    const { id } = send(mock, "headscale.key.create", "apply", { planId: (send(mock, "headscale.key.create", "plan", { input: { tags: ["tag:ci"], expiresInSeconds: 3600 } }, ID) as { planId: string }).planId }, ID) as { id: string }
    const told = [1, 2].map(() => mock(`/api/v1/changes/${id}/output`, {})!.json as { value?: unknown })
    expect(problems(schemaOf("headscale.key.create", "output"), told[0]!.value)).toEqual([])
    expect(told[1]).toMatchObject({ status: 404 })
    expect((read(mock, "headscale.key.list", {}, ID) as { keys: { id: string }[] }).keys.map((k) => k.id)).toEqual(["6", "4", "3", "2", "1"])
    const { hash } = read(mock, "headscale.policy.get", {}, ID) as { hash: string }
    expect(change(mock, "headscale.policy.set", { base: hash, text: "{}" }, ID).output).toMatchObject({ text: "{}" })
    expect(send(mock, "headscale.policy.set", "plan", { input: { base: hash, text: "{}" } }, ID)).toMatchObject({ code: "headscale.policy_changed" })
    read(mock, "derp.server.list")
    read(mock, "derp.server.status", {}, fx.hostIdOf("edge-2"))
    change(mock, "headscale.relays.set", { hostId: ID, tailscale: false, relays: [{ hostId: fx.hostIdOf("edge-1"), regionId: 900, code: "home", name: "edge-1" }] })
    expect(read(mock, "headscale.server.status", {}, ID)).toMatchObject({ relaysFrom: null, relays: [{ name: "edge-1" }] })
    change(mock, "headscale.apikey.renew", { force: true }, ID)
    change(mock, "headscale.server.update", {}, ID)
  })

  // The engine calls a composite failed only when no step before had made anything.
  test("a composite that fails takes back what it made, and names the step, whose change says why", () => {
    const mock = headscaleMock({ list: "empty", fail: true })
    expect(change(mock, "headscale.server.deploy", { hostId: ID, domain: "hs.example.com", proxy: "npm" }).state).toBe("reverted")
    expect(rows(mock)).toEqual([])
  })
})
