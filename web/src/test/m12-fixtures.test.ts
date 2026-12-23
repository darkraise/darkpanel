/// <reference types="node" />
import { existsSync, globSync, readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, test } from "vitest"
import * as fx from "@/modules/m12-fixtures"
import { M12_READS } from "../../e2e/fixtures"
import { problems, schemaFile, schemaOf, type Schema } from "./schema-check"

const web = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..")
const read = (file: string) => readFileSync(path.join(web, "..", file), "utf8")

// choices are the values the input of action takes for field, where the read
// that answers the same field names none.
function choices(action: string, field: string): unknown[] {
  return Object.values(schemaOf(action, "input").$defs ?? {}).flatMap((d) => d.properties?.[field]?.enum ?? [])
}

// The exports that are no whole output: texts and errors the tests below hold,
// TestQuotedTexts of web/m12_fixtures_test.go and TestWebTexts of
// internal/modules/backups.
const PARTS = ["m12Now", "sftpPublicKey", "sftpKnownHosts", "planRestored", "planWithheld", "withholdRefusal", "newKeyPairRefusal", "locationRefusal", "destinationTests", "restoreNoSpace", "restorePlans", "restoreRefusals", "restoreFailures", "restrictedRefusal", "registryPlans", "signInRefusals", "refusedDeploys"]

describe("M12 fixtures", () => {
  // Each fixture by its export's name, as the output it stands in.
  const CASES: Record<string, [action: string, output: unknown]> = {
    destinationsDefault: ["backups.destination.list", { destinations: fx.destinationsDefault }],
    destinationsRestored: ["backups.destination.list", { destinations: fx.destinationsRestored }],
    reposDefault: ["backups.repo.list", { repos: fx.reposDefault }],
    reposWorst: ["backups.repo.list", { repos: fx.reposWorst }],
    recoveryKit: ["backups.repo.init", fx.recoveryKit],
    recoveryKitUnchanged: ["backups.repo.init", fx.recoveryKitUnchanged],
    plansDefault: ["backups.plan.list", { plans: fx.plansDefault }],
    plansRunning: ["backups.plan.list", { plans: fx.plansRunning }],
    plansWorst: ["backups.plan.list", { plans: fx.plansWorst }],
    runsDefault: ["backups.run.list", { runs: fx.runsDefault, cursor: "", module: "on", plans: [] }],
    scheduleNext: ["backups.schedule.check", fx.scheduleNext],
    snapshotsDefault: ["backups.snapshot.list", { snapshots: fx.snapshotsDefault }],
    snapshotsShared: ["backups.snapshot.list", { snapshots: fx.snapshotsShared }],
    snapshotsIncomplete: ["backups.snapshot.list", { snapshots: fx.snapshotsIncomplete }],
    snapshotsRebuilt: ["backups.snapshot.list", { snapshots: fx.snapshotsRebuilt }],
    snapshotsRefused: ["backups.snapshot.list", { snapshots: fx.snapshotsRefused }],
    snapshotsWorst: ["backups.snapshot.list", { snapshots: fx.snapshotsWorst }],
    snapshotLs: ["backups.snapshot.ls", fx.snapshotLs],
    restoreCopyResult: ["backups.restore.copy", fx.restoreCopyResult],
    restoreInplaceResult: ["backups.restore.inplace", fx.restoreInplaceResult],
    restoreNewDatabaseResult: ["backups.restore.inplace", fx.restoreNewDatabaseResult],
    restoreEmptyViewsResult: ["backups.restore.inplace", fx.restoreEmptyViewsResult],
    restoresDefault: ["backups.restore.list", { restores: fx.restoresDefault }],
    restoresWorst: ["backups.restore.list", { restores: fx.restoresWorst }],
    instancesDefault: ["databases.instance.list", fx.instancesDefault],
    instancesUnhealthy: ["databases.instance.list", { instances: fx.instancesUnhealthy, keptVolumes: [], offered: [] }],
    instanceDetail: ["databases.instance.get", fx.instanceDetail],
    instanceDetailMarked: ["databases.instance.get", fx.instanceDetailMarked],
    instanceCreated: ["databases.instance.create", fx.instanceCreated],
    instancesWorst: ["databases.instance.list", fx.instancesWorst],
    instanceDetailWorst: ["databases.instance.get", fx.instanceDetailWorst],
    userPassword: ["databases.user.create", fx.userPassword],
    superuserPassword: ["databases.superuser.reveal", fx.superuserPassword],
    stacksDefault: ["stacks.stack.list", { stacks: fx.stacksDefault }],
    stacksBehind: ["stacks.stack.list", { stacks: fx.stacksBehind }],
    stacksWorst: ["stacks.stack.list", { stacks: fx.stacksWorst }],
    stackDetail: ["stacks.stack.get", fx.stackDetail],
    stackDetailWorst: ["stacks.stack.get", fx.stackDetailWorst],
    deployKey: ["stacks.stack.create", fx.deployKey],
    imagesNeverChecked: ["docker.images.updates", fx.imagesNeverChecked],
    imagesCurrent: ["docker.images.updates", fx.imagesCurrent],
    imagesEvery: ["docker.images.updates", fx.imagesEvery],
    imagesRefused: ["docker.images.updates", fx.imagesRefused],
    imagesLookAlike: ["docker.images.updates", fx.imagesLookAlike],
    imagesAskedAgain: ["docker.images.updates", fx.imagesAskedAgain],
    imagesRefusedWorst: ["docker.images.updates", fx.imagesRefusedWorst],
    signInsDefault: ["docker.registry.list", { registries: fx.signInsDefault }],
    signInsWorst: ["docker.registry.list", { registries: fx.signInsWorst }],
    autoUpdateWindow: ["docker.project.autoupdate", fx.autoUpdateWindow],
  }

  test("every export is checked", () => {
    expect([...Object.keys(CASES), ...PARTS].sort()).toEqual(Object.keys(fx).sort())
  })

  test.each(Object.entries(CASES))("%s is what its action answers", (_, [action, output]) => {
    expect(problems(schemaOf(action, "output"), output)).toEqual([])
  })

  test("values a read leaves open are ones the form can send", () => {
    const all = [...fx.stacksDefault, ...fx.stacksBehind, ...fx.stacksWorst]
    for (const s of all) expect(choices("stacks.stack.create", "auth")).toContain(s.auth)
    // Only a repository read over SSH has a host key.
    for (const s of all) expect(s.hostKey === undefined, s.name).toBe(s.auth !== "key")
    for (const d of fx.destinationsDefault) expect(choices("backups.destination.create", "kind")).toContain(d.kind)
    for (const i of [...fx.instancesDefault.instances, ...fx.instancesDefault.offered]) expect(choices("databases.instance.create", "engine")).toContain(i.engine)
  })

  test("what a destination says of its hosts names its own", () => {
    for (const { name, hosts, outOfDate, newerCredentials = [], credentialsWithheld = [], withoutPassword = [], elsewhere = [], cannotForget = [] } of [...fx.destinationsDefault, ...fx.destinationsRestored]) {
      expect([outOfDate, newerCredentials, credentialsWithheld, withoutPassword, elsewhere, cannotForget].flat().filter((h) => !hosts.includes(h)), name).toEqual([])
      expect(newerCredentials.filter((h) => outOfDate.includes(h)), `${name}: both newer and out of date`).toEqual([])
    }
  })

  test("the destination tests are the answers of the test", () => {
    const results = Object.values(schemaOf("backups.destination.test", "output").$defs!).flatMap((d) => d.properties?.result?.enum ?? [])
    expect(fx.destinationTests.map((t) => t.result)).toEqual(results)
  })

  test("the images are in every state a check finds, for every reason", () => {
    const { properties } = Object.values(schemaOf("docker.images.updates", "output").$defs!).find((d) => d.properties?.reason !== undefined)!
    for (const field of ["status", "reason"] as const) {
      expect([...new Set(fx.imagesEvery.references.map((r) => r[field]))].sort()).toEqual([...properties![field]!.enum!].sort())
    }
  })
})

describe("the fixtures of the registry sign-ins", () => {
  const { schemas } = (JSON.parse(read("docs/api/openapi.json")) as { components: { schemas: Record<"Plan" | "Change", Schema> } }).components
  const plans = Object.entries(fx.registryPlans)
  const refusals = Object.entries(fx.signInRefusals)
  const propertiesOf = (action: string, side: "input" | "output", field: string) => Object.values(schemaOf(action, side).$defs!).find((d) => d.properties?.[field] !== undefined)!.properties!
  const files = ["registry_login.go", "registry_logout.go", ...["answer", "ask", "explain", "file", "host", "reference"].map((f) => `registryauth/${f}.go`)]
  const agent = files.map((f) => read(`internal/modules/docker/${f}`)).join("\n").replace(/" ?\+\s*"/g, "")
  // limit is a number that the agent keeps to.
  const limit = (name: string) => Number(new RegExp(`\\b${name}\\s+= (\\d+)`).exec(agent)?.[1])

  test("the sign-ins are in every state and in the order of their registries", () => {
    expect([...new Set(fx.signInsDefault.map((s) => s.state))].sort()).toEqual([...propertiesOf("docker.registry.list", "output", "state").state!.enum!].sort())
    for (const list of [fx.signInsDefault, fx.signInsWorst]) expect(list.map((s) => s.registry)).toEqual([...new Set(list.map((s) => s.registry))].sort())
  })

  test("the worst case is as many sign-ins as a host keeps, with the longest names", () => {
    expect(fx.signInsWorst).toHaveLength(limit("Max"))
    for (const { registry, user } of fx.signInsWorst) {
      expect([registry.length, user.length]).toEqual([limit("maxRegistry"), limit("maxRegistryUser")])
      for (const label of registry.split(".")) expect(label).toMatch(/^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/)
    }
  })

  // A reason tells which sign-in the host holds for the registry: none that it can
  // read, one that is set aside, or one that the registry takes.
  test("what the images say of a registry fits the sign-in stored for it", () => {
    const fits: Record<string, (fx.M12SignIn["state"] | undefined)[]> = {
      "needs registry sign-in": [undefined, "unreadable"],
      "registry sign-in refused": ["refused"],
      "registry sign-in lacks access": ["accepted", "unchecked"],
    }
    for (const { references, refusedSignIns } of [fx.imagesEvery, fx.imagesRefused]) {
      expect(refusedSignIns).toEqual(fx.signInsDefault.filter((s) => s.state === "refused").map((s) => s.registry))
      const asked = references.filter((r) => r.reason in fits)
      expect(asked).not.toEqual([])
      for (const { ref, registry, reason } of asked) expect(fits[reason], ref).toContain(fx.signInsDefault.find((s) => s.registry === registry)?.state)
    }
  })

  test("the refused images have every reason that a sign-in can end, and one project has two of their registries", () => {
    const { references, projects } = fx.imagesRefused
    for (const reason of ["needs registry sign-in", "registry sign-in refused", "registry sign-in lacks access", "rate limited"]) expect(references.map((r) => r.reason)).toContain(reason)
    const registries = projects.map((p) => new Set(references.filter((r) => r.status === "unknown" && r.projects.includes(p.project)).map((r) => r.registry)).size)
    expect(Math.max(...registries)).toBe(2)
  })

  test("after a sign-in the images of its registry are due, those that are known too, and no others", () => {
    const { references, retryDue } = fx.imagesAskedAgain
    expect(retryDue).toBe(true)
    const due = references.filter((r) => r.due)
    expect(due).toEqual(references.filter((r) => r.retryAfter !== undefined && Date.parse(r.retryAfter) <= Date.parse(fx.m12Now)))
    expect([...new Set(due.map((r) => r.registry))]).toEqual(["ghcr.io"])
    expect(due).toEqual(references.filter((r) => r.registry === "ghcr.io"))
    expect(new Set(due.map((r) => r.status))).toEqual(new Set(["unknown", "current"]))
  })

  test.each(plans)("the plan %s is one of an action that exists", (name, plan) => {
    expect(problems(schemas.Plan, plan)).toEqual([])
    for (const { op, text } of plan.diff) expect([op, text]).toEqual([expect.stringMatching(/^[-+ ]$/), expect.stringMatching(/^\S/)])
    const signsOut = name === "signOut"
    expect(plan.action).toBe(signsOut ? "docker.registry.logout" : "docker.registry.login")
    // Only a sign-out asks for the registry's name.
    expect(plan.confirmation).toBe(signsOut ? "ghcr.io" : null)
  })

  test.each(refusals)("the refusal %s has a code that exists, and is at a field of the form unless the host is in the way", (name, { code, detail, errors }) => {
    expect(read("internal/core/errcode/errcode.go")).toContain(`Code = "${code}"`)
    const fields = Object.keys(propertiesOf("docker.registry.login", "input", "registry")).map((f) => `/${f}`)
    for (const { path } of errors) expect(fields).toContain(path)
    expect(errors.length === 0).toBe(name === "directory")
    if (errors.length > 0) expect(detail).toBe(errors.map((e) => e.message).join("; "))
  })

  test.each(Object.entries(fx.refusedDeploys))("the deploy %s is a change that a registry's refusal ended", (_, change) => {
    expect(problems(schemas.Change, change)).toEqual([])
    expect([change.state, change.error?.code, existsSync(schemaFile(change.action))]).toEqual(["failed", "docker.registry_refused", true])
  })

  // The boards and the pages' tests show the words an admin reads, so what stands
  // between two names has to be in the agent's code as it is.
  test("the plans and refusals say what the agent says", () => {
    const { registry, user } = fx.signInsWorst[0]!
    const names = [registry, user, ...fx.signInsDefault.flatMap((s) => [s.registry, s.user]), ...refusals.map(([, r]) => r.typed)]
    names.push("Docker Hub", "ghcr.io", "acme-bot", "old-bot", "proxies", "/var/lib/darkpanel/agent/docker-config")
    const literal = names.sort((a, b) => b.length - a.length).map((n) => n.replace(/[.$+]/g, "\\$&"))
    const variable = new RegExp(`${literal.join("|")}|\\b[a-z]+(?:-[a-z]+)*-[0-9]\\b|[0-9]+`)
    const texts = [...plans.flatMap(([, p]) => p.diff.map((d) => d.text)), ...refusals.flatMap(([, r]) => (r.errors.length === 0 ? [r.detail] : r.errors.map((e) => e.message)))]
    // A refused deploy is told in parts, which the agent puts together.
    const parts = Object.values(fx.refusedDeploys).flatMap((c) => c.error!.message.split(/ghcr\.io|(?<= refused )|(?= of service )|web in project shop|: |; |(?= under )/))
    expect([...texts.flatMap((t) => t.split(variable)), ...parts].filter((part) => !agent.includes(part))).toEqual([])
    expect([fx.signInRefusals.slow.detail, fx.signInRefusals.full.detail]).toEqual([
      expect.stringContaining(`within ${limit("registryAskLimit")} s`),
      expect.stringContaining(`holds ${limit("Max")} sign-ins`),
    ])
  })
})

describe("M12 mock API", () => {
  const actions = Object.keys(M12_READS)

  test.each(actions)("%s answers as its schema says", (action) => {
    for (const worstCase of [false, true]) expect(problems(schemaOf(action, "output"), M12_READS[action]!(worstCase)), `worst case ${worstCase}`).toEqual([])
  })

  test("every M12 action a test or page names exists", () => {
    const files = globSync("{src,e2e}/**/*.{ts,tsx}", { cwd: web })
    const named = new Set(files.flatMap((f) => readFileSync(path.join(web, f), "utf8").match(/\b(?:backups|databases|stacks)\.[a-z]+\.[a-z]+(?:-[a-z]+)*\b/g) ?? []))
    expect(named.size).toBeGreaterThan(actions.length - 1)
    expect([...named].filter((a) => !existsSync(schemaFile(a)))).toEqual([])
  })
})
