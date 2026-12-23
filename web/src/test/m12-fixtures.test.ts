/// <reference types="node" />
import { existsSync, globSync, readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, test } from "vitest"
import * as fx from "@/modules/m12-fixtures"
import { M12_READS } from "../../e2e/fixtures"
import { problems, schemaFile, schemaOf } from "./schema-check"

const web = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..")

// choices are the values the input of action takes for field, where the read
// that answers the same field names none.
function choices(action: string, field: string): unknown[] {
  return Object.values(schemaOf(action, "input").$defs ?? {}).flatMap((d) => d.properties?.[field]?.enum ?? [])
}

// The exports that are no whole output: texts and errors the tests below hold,
// TestQuotedTexts of web/m12_fixtures_test.go and TestWebTexts of
// internal/modules/backups.
const PARTS = ["m12Now", "sftpPublicKey", "sftpKnownHosts", "planRestored", "planWithheld", "withholdRefusal", "newKeyPairRefusal", "locationRefusal", "destinationTests", "restoreNoSpace", "restorePlans", "restoreRefusals", "restoreFailures", "restrictedRefusal"]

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
