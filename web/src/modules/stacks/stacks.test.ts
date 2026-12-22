import { describe, expect, test } from "vitest"
import { stacksBehind, stacksDefault } from "@/modules/m12-fixtures"
import { actionsOf, actorText, behindText, deployRange, deployResult, stoppedAt, violation, type Deploy, type Stack } from "./stacks"

const A = "a".repeat(40)
const B = "b".repeat(40)
const stack = (over: Partial<Stack>): Stack => ({ ...stacksDefault[0]!, ...over })

describe("behindText", () => {
  test.each<[string, Pick<Stack, "deployed" | "head" | "behind">, string]>([
    ["a stack never fetched", { deployed: A, head: "", behind: null }, "Not fetched yet"],
    ["a stack never deployed", { deployed: "", head: A, behind: null }, "Ready to deploy"],
    ["a commit the fetch did not list", { deployed: B, head: A, behind: null }, "Unknown"],
    ["the head", { deployed: A, head: A, behind: 0 }, "Up to date"],
    ["a branch reset to an older commit", { deployed: B, head: A, behind: 0 }, "Branch moved back"],
    ["one commit", { deployed: B, head: A, behind: 1 }, "1 behind"],
    ["the most a read lists", { deployed: B, head: A, behind: 50 }, "50+ behind"],
  ])("%s", (_, s, text) => expect(behindText(s)).toBe(text))
})

describe("stoppedAt", () => {
  const auto = stacksBehind[0]!.auto!

  test.each(["failed", "refused"] as const)("a %s attempt at the branch head stops automatic deploys", (result) => {
    expect(stoppedAt(stack({ head: auto.commit, auto: { ...auto, result } }))?.code).toBe("stacks.restricted")
  })

  test.each<[string, Partial<Stack>]>([
    ["a new branch head", { head: B }],
    ["auto-deploy turned off", { autoDeploy: false }],
    ["an attempt that runs", { auto: { ...auto, result: "started" } }],
    ["one that succeeded", { auto: { ...auto, result: "succeeded" } }],
    ["a deploy by a person", { auto: null }],
  ])("%s clears it", (_, over) => expect(stoppedAt(stack({ autoDeploy: true, head: auto.commit, auto, ...over }))).toBeNull())
})

describe("a deploy of the history", () => {
  const deploy = (over: Partial<Deploy>): Deploy => ({ changeId: "c", actor: "user:u1", from: A, to: B, result: "succeeded", at: "", ...over })

  test.each<[string, Partial<Deploy>, string, string]>([
    ["one that succeeded", {}, "Deployed", "aaaaaaa → bbbbbbb"],
    ["the first", { from: "" }, "Deployed", "bbbbbbb"],
    ["one that failed", { result: "failed" }, "Rolled back to aaaaaaa", "aaaaaaa → bbbbbbb"],
    ["a first one that failed", { from: "", result: "failed" }, "Failed", "bbbbbbb"],
    ["one undone", { result: "undone" }, "Undone", "bbbbbbb → aaaaaaa"],
  ])("%s", (_, over, label, range) => {
    expect(deployResult(deploy(over))[1]).toBe(label)
    expect(deployRange(deploy(over))).toBe(range)
  })

  test.each([
    ["system:auto-deploy", "Auto-deploy"],
    ["user:u1", "You"],
    ["user:u2", "mira"],
    ["user:u3", "Another user"],
    ["token:t1", "API token"],
    ["local:root@h1", "local:root@h1"],
  ])("by %s reads %s", (actor, text) => expect(actorText(actor, "u1", [{ id: "u2", username: "mira" }])).toBe(text))
})

// The paths are those of Violation.field in internal/modules/stacks/policy.go.
test.each<[string, string, string]>([
  ["/services/agent/privileged", "agent", "privileged"],
  ["/services/web/volumes[0].type", "web", "volumes[0].type"],
  ["/services/a~1b/x~0y", "a/b", "x~y"],
  ["/volumes/data.driver", "—", "volumes.data.driver"],
  ["/include/[0].path", "—", "include[0].path"],
  ["/name", "—", "name"],
])("the refusal of %s names its service and key", (path, service, key) => {
  expect(violation({ path, message: "compose.yaml" })).toEqual({ file: "compose.yaml", service, key })
})

test("a stack offers what it can do: no Deploy before a fetch, no Update before a deploy", () => {
  const labels = (over: Partial<Stack>, admin = false) => actionsOf(stack(over), admin).map(([label]) => label)
  expect(labels({ head: "", deployed: "" })).toEqual(["Check now"])
  expect(labels({ deployed: "" })).toEqual(["Deploy", "Check now"])
  expect(labels({})).toEqual(["Deploy", "Check now", "Update"])
  expect(labels({}, true)).toEqual(["Deploy", "Check now", "Update", "Trust", "Edit", "Delete"])
  expect(labels({ trusted: true }, true)).toEqual(["Deploy", "Check now", "Update", "Untrust", "Edit", "Delete"])
})
