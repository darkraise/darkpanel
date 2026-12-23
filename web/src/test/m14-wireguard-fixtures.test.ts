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
const PARTS = ["wireguardNow", "hostIdOf", "newDevice", "removedDevice", "refusals"]

const api = JSON.parse(readFileSync(path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../../docs/api/openapi.json"), "utf8")) as { components: { schemas: { Change: Schema; Plan: Schema } } }

const outputs: [name: string, action: string, output: unknown][] = [
  ...Object.entries(fx.networkLists).map(([name, output]): [string, string, unknown] => [`networkLists.${name}`, "wireguard.network.list", output]),
  ...Object.entries(fx.networks).map(([name, output]): [string, string, unknown] => [`networks.${name}`, "wireguard.network.get", output]),
  ...Object.entries(fx.hostLists).map(([name, output]): [string, string, unknown] => [`hostLists.${name}`, "wireguard.host.list", output]),
  ...Object.entries(fx.hostDetails).map(([name, output]): [string, string, unknown] => [`hostDetails.${name}`, "wireguard.host.get", output]),
  ...Object.entries(fx.devicesAdded).map(([name, output]): [string, string, unknown] => [`devicesAdded.${name}`, "wireguard.device.add", output]),
]

// The schemas come with the actions; until then only the types hold the fixtures.
const known = (action: string) => existsSync(schemaFile(action))

describe("the WireGuard pages' fixtures", () => {
  test("every export is checked", () => {
    expect([...PARTS, "networkLists", "networks", "hostLists", "hostDetails", "devicesAdded", "createPlan"].sort()).toEqual(Object.keys(fx).sort())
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
    const held = fx.hostDetails.worst
    expect([held.networks.length, held.networks[0]!.peers.filter((p) => p.state === "down" && p.hint !== "").length, held.unmanaged.length]).toEqual([8, 63, 20])
  })
})

describe("the WireGuard mock API", () => {
  const pathOf = (action: string, op: string) => `/api/v1/actions/${action}/v1/${op}`
  const answers = (state: WireguardState, action: string, op: string, body: object) => wireguardMock(state)(pathOf(action, op), body)

  test.each([
    ["wireguard.network.list", {}],
    ["wireguard.network.get", { network: "office" }],
    ["wireguard.host.list", {}],
    ["wireguard.host.list", { network: "office" }],
    ["wireguard.host.get", { hostId: "h1" }],
  ])("%s answers as its schema says", (action, input) => {
    const { output } = answers({}, action, "read", { input })!.json as { output: unknown }
    if (known(action)) expect(problems(schemaOf(action, "output"), output)).toEqual([])
  })

  // change plans and applies one change, and checks both answers.
  function change(mock: ReturnType<typeof wireguardMock>, action: string, input: object): unknown {
    const plan = mock(pathOf(action, "plan"), { input: { ...input } })!.json as { planId: string }
    expect(problems(api.components.schemas.Plan, plan)).toEqual([])
    const made = mock(pathOf(action, "apply"), { planId: plan.planId })!.json as { output: unknown }
    // The schema of a change knows nothing of the output of an action.
    expect(problems(api.components.schemas.Change, { ...made, output: null })).toEqual([])
    return made.output
  }

  test("a device that is added is listed, and one that is removed is let in until its hosts were told; a host that is removed is gone", () => {
    const mock = wireguardMock({})
    const page = () => (mock(pathOf("wireguard.network.get", "read"), { input: { network: "office" } })!.json as { output: NetworkDetails }).output
    const output = change(mock, "wireguard.device.add", { network: "office", name: "watch", hosts: [fx.hostIdOf("web-1")] })
    expect(output).toMatchObject({ name: "watch", config: fx.devicesAdded.oneHost.config })
    if (known("wireguard.device.add")) expect(problems(schemaOf("wireguard.device.add", "output"), output)).toEqual([])
    change(mock, "wireguard.device.remove", { network: "office", name: "phone" })
    change(mock, "wireguard.host.remove", { network: "office", hostId: fx.hostIdOf("web-2") })
    expect(page().devices.map((d) => `${d.name} ${d.state}`)).toEqual(["phone removed", "laptop seen", "tablet never", "watch never"])
    expect(page().members.map((m) => m.host)).toEqual(["web-1", "web-3", "home-1", "home-2"])
    if (known("wireguard.network.get")) expect(problems(schemaOf("wireguard.network.get", "output"), page())).toEqual([])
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
