/// <reference types="node" />
import { existsSync, readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, test } from "vitest"
import * as fx from "@/modules/wireguard/fixtures"
import type { NetworkDetails } from "@/modules/wireguard/types"
import { wireguardMock, type WireguardState } from "../../e2e/wireguard-fixtures"
import { problems, schemaFile, schemaOf, type Schema } from "./schema-check"

// The exports that are no whole answer.
const PARTS = ["wireguardNow", "hostIdOf", "refusals"]

const api = JSON.parse(readFileSync(path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../docs/api/openapi.json"), "utf8")) as { components: { schemas: { Change: Schema; Plan: Schema } } }

const outputs: [name: string, action: string, output: unknown][] = [
  ...Object.entries(fx.networkLists).map(([name, output]): [string, string, unknown] => [`networkLists.${name}`, "wireguard.network.list", output]),
  ...Object.entries(fx.networks).map(([name, output]): [string, string, unknown] => [`networks.${name}`, "wireguard.network.get", output]),
  ...Object.entries(fx.hostLists).map(([name, output]): [string, string, unknown] => [`hostLists.${name}`, "wireguard.host.list", output]),
]

// The schemas come with the actions; until then only the types hold the fixtures.
const known = (action: string) => existsSync(schemaFile(action))

describe("the WireGuard pages' fixtures", () => {
  test("every export is checked", () => {
    expect([...PARTS, "networkLists", "networks", "hostLists", "createPlan"].sort()).toEqual(Object.keys(fx).sort())
  })

  test.each(outputs)("%s is what %s answers", (_, action, output) => {
    if (known(action)) expect(problems(schemaOf(action, "output"), output)).toEqual([])
  })

  test("the plan of a new network is one", () => {
    expect(problems(api.components.schemas.Plan, fx.createPlan)).toEqual([])
  })

  test.each(Object.entries<NetworkDetails>(fx.networks))("the network %s says the same of a pair at both ends, and counts it once", (_, { network, members }) => {
    const pairs = new Map<string, string>()
    for (const m of members) {
      expect(m.peers.filter((p) => p.host !== "").map((p) => p.host)).toEqual(members.flatMap((other) => (other === m ? [] : [other.host])))
      for (const p of m.peers) {
        const pair = [m.host, p.host].sort().join(" ")
        if (p.host !== "") expect(pairs.get(pair) ?? p.state, pair).toBe(p.state)
        if (p.host !== "") pairs.set(pair, p.state as string)
      }
    }
    const states = [...pairs.values()]
    expect([network.hosts, network.pairs, network.connected]).toEqual([members.length, states.filter((s) => s !== "impossible").length, states.filter((s) => s === "connected").length])
  })

  test("the worst cases are as long as the pages have to hold", () => {
    const { members, devices } = fx.networks.worst
    expect([members.length, members.flatMap((m) => m.peers.filter((p) => p.host !== "")).length / 2, devices.length]).toEqual([64, 2016, 100])
    expect([Math.max(...members.map((m) => m.host.length)), Math.max(...members.map((m) => m.detail.length))]).toEqual([63, 300])
    const { networks, removals } = fx.networkLists.worst
    expect([networks.length, Math.max(...networks.map((n) => n.name.length)), removals.length]).toEqual([20, 12, 30])
    expect(fx.hostLists.worst.hosts).toHaveLength(64)
  })
})

describe("the WireGuard mock API", () => {
  const pathOf = (action: string, op: string) => `/api/v1/actions/${action}/v1/${op}`
  const answers = (state: WireguardState, action: string, op: string, body: object) => wireguardMock(state)(pathOf(action, op), body)

  test.each([
    ["wireguard.network.list", {}],
    ["wireguard.network.get", { network: "office" }],
    ["wireguard.host.list", {}],
  ])("%s answers as its schema says", (action, input) => {
    const { output } = answers({}, action, "read", { input })!.json as { output: unknown }
    if (known(action)) expect(problems(schemaOf(action, "output"), output)).toEqual([])
  })

  test("a new network is refused at each host that cannot join, and a deleted one is gone", () => {
    const hosts = ["web-1", "web-2", "home-1"].map((name) => ({ hostId: fx.hostIdOf(name), endpoint: "none" }))
    expect(answers({ refuse: true }, "wireguard.network.create", "plan", { input: { hosts } })).toMatchObject({ status: 400, json: { errors: [{ path: "/hosts/1" }, { path: "/hosts/2" }] } })

    const mock = wireguardMock({})
    const input = { network: "office" }
    const { planId, confirmation } = mock(pathOf("wireguard.network.delete", "plan"), { input })!.json as { planId: string; confirmation: string }
    expect(confirmation).toBe("office")
    const change = mock(pathOf("wireguard.network.delete", "apply"), { planId })!.json as { id: string }
    expect(problems(api.components.schemas.Change, change)).toEqual([])
    expect(mock(`/api/v1/changes/${change.id}`, {})).toEqual({ json: change })
    expect(mock(pathOf("wireguard.network.get", "read"), { input })).toMatchObject({ status: 404, json: { code: "not_found" } })
    expect([mock("/api/v1/changes/other", {}), mock(pathOf("core.host.list", "read"), {})]).toEqual([null, null])
  })
})
