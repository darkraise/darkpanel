import { describe, expect, test } from "vitest"
import { stacksBehind, stacksDefault } from "@/modules/m12-fixtures"
import { actionsOf, actorText, behindText, deployRange, deployResult, envNameProblem, envValueProblem, gitHost, isSSH, nameProblem, stacksStatus, stoppedAt, unfetched, violation, type Deploy, type Stack } from "./stacks"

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
  expect(labels({}, true)).toEqual(["Deploy", "Check now", "Update", "Edit secrets", "Rotate key", "Trust", "Edit", "Delete"])
  expect(labels({ trusted: true }, true)).toEqual(["Deploy", "Check now", "Update", "Edit secrets", "Rotate key", "Untrust", "Edit", "Delete"])
})

// The forms of a URL that parseRepoURL in internal/modules/stacks/validate.go takes.
test.each<[string, string, boolean]>([
  ["https://github.com/acme/shop.git", "github.com", false],
  ["https://git.acme.dev:8443/shop", "git.acme.dev", false],
  ["git@github.com:acme/shop.git", "github.com", true],
  ["ssh://git@git.acme.dev:2222/shop.git", "git.acme.dev", true],
  ["ssh://git@[2001:db8::1]:22/shop.git", "[2001:db8::1]", true],
])("%s is on %s", (url, host, ssh) => {
  expect(gitHost(url)).toBe(host)
  expect(isSSH(url)).toBe(ssh)
})

test.each<[string, string | undefined]>([
  ["shop-2", undefined],
  ["", "Enter a name"],
  ["Shop", "Use lower case letters, digits and hyphens"],
  ["-shop", "Start with a letter or a digit"],
  ["s".repeat(40), undefined],
  ["s".repeat(41), "Use at most 40 characters"],
  ["darkpanel-x", "Names that start with darkpanel are Darkpanel's own"],
  ["shop", "shop already exists"],
])("a new stack named %j: %s", (name, problem) => expect(nameProblem(name, [{ name: "shop" }])).toBe(problem))

// The rules of checkEnv in internal/modules/stacks/envfile.go.
describe("an env value", () => {
  test.each<[string, string | undefined]>([
    ["DATABASE_URL", undefined],
    ["_x9", undefined],
    ["", "Enter a name"],
    ["MY-VAR", "Use letters, digits and underscores"],
    ["9LIVES", "Start with a letter or an underscore"],
    ["DARKPANEL_X", "Names that start with DARKPANEL_ are Darkpanel's own"],
    ["TAKEN", "TAKEN is listed twice"],
  ])("named %j: %s", (name, problem) => expect(envNameProblem(name, ["TAKEN"])).toBe(problem))

  test.each<[string, boolean]>([
    ["postgresql://shop:p$w#\"@db/shop", true],
    ["it's", false],
    ["C:\\dir", true],
    ["C:\\dir\\", false],
  ])("%j can be written: %s", (value, fine) => expect(envValueProblem(value) === undefined).toBe(fine))
})

describe("a first fetch that read nothing", () => {
  const github = "git@github.com:acme/shop.git"

  test.each<[Stack["auth"], string]>([
    ["key", "github.com did not accept the key yet."],
    ["token", "github.com did not accept the user and token."],
    ["none", "github.com asks for a sign-in. For a private repository, set one with Edit."],
  ])("names what the host refused of the sign-in %s", (auth, text) => expect(unfetched({ repository: github, auth }, "auth_failed")).toEqual(["Sign-in refused", text]))

  test("says why otherwise, and that another fetch runs", () => {
    expect(unfetched({ repository: github, auth: "key" }, "host_key_mismatch")).toEqual(["Host key mismatch", "The server showed another host key than the one this stack trusts."])
    expect(unfetched({ repository: github, auth: "key" }, "")).toEqual(["Another fetch is running", "Try again when it has ended."])
  })
})

describe("how the stacks of a host stand together", () => {
  const good = stack({ head: "a1", deployed: "a1", behind: 0, fetchResult: "ok", auto: null, running: 2, containers: 2 })

  test("says what went wrong before what waits", () => {
    expect(stacksStatus([])).toBeUndefined()
    expect(stacksStatus([good, { ...good, running: null, containers: null }])?.label).toBe("Up to date")
    expect(stacksStatus([good, { ...good, head: "b2" }, { ...good, head: "", deployed: "" }])).toEqual({ status: "info", label: "2 to deploy" })
    expect(stacksStatus([{ ...good, running: 1 }, { ...good, head: "b2" }])).toEqual({ status: "warn", label: "1 needs attention" })
    expect(stacksStatus([{ ...good, running: 1 }, { ...good, fetchResult: "unreachable" }])?.label).toBe("2 need attention")
  })
})
