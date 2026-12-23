/// <reference types="node" />
import { existsSync, globSync, readFileSync } from "node:fs"
import path from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, test } from "vitest"
import * as fx from "@/modules/m12-fixtures"
import { M12_READS } from "../../e2e/fixtures"

const web = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..")
const schemaFile = (action: string) => path.join(web, "..", "schemas", action, "v1.json")

interface Schema {
  $ref?: string
  $defs?: Record<string, Schema>
  type?: string
  enum?: unknown[]
  oneOf?: Schema[]
  properties?: Record<string, Schema>
  required?: string[]
  additionalProperties?: boolean | Schema
  items?: Schema
  pattern?: string
  format?: string
  minLength?: number
  maxLength?: number
  minimum?: number
  maximum?: number
  maxItems?: number
}

// Keywords that say nothing about a value; any other unknown one fails, so a
// new keyword in the schemas is never passed over in silence.
const SILENT = new Set(["$schema", "$defs", "description", "x-secret", "writeOnly"])
const KNOWN = new Set(["$ref", "type", "enum", "oneOf", "properties", "required", "additionalProperties", "items", "pattern", "format", "minLength", "maxLength", "minimum", "maximum", "maxItems"])

function isType(type: string, v: unknown): boolean {
  switch (type) {
    case "object":
      return typeof v === "object" && v !== null && !Array.isArray(v)
    case "array":
      return Array.isArray(v)
    case "integer":
      return Number.isInteger(v)
    case "null":
      return v === null
    case "string":
    case "boolean":
      return typeof v === type
  }
  throw new Error(`the checker does not know the type ${type}`)
}

// problems lists how v differs from schema s of the document root. A property
// the schema does not name is a problem even where the schema allows it: no
// read answers it.
function problems(root: Schema, s: Schema, v: unknown, at = ""): string[] {
  for (const k of Object.keys(s)) if (!SILENT.has(k) && !KNOWN.has(k)) throw new Error(`the checker does not know the keyword ${k}`)
  if (s.$ref !== undefined) {
    const def = root.$defs?.[s.$ref.replace("#/$defs/", "")]
    if (def === undefined) throw new Error(`no definition ${s.$ref}`)
    return problems(root, def, v, at)
  }
  if (s.oneOf !== undefined) {
    const each = s.oneOf.map((o) => problems(root, o, v, at))
    return each.some((p) => p.length === 0) ? [] : v === null ? [`${at}: null`] : each[0]!
  }
  if (s.type !== undefined && !isType(s.type, v)) return [`${at || "/"}: not ${s.type}`]
  const out: string[] = []
  const bad = (why: string) => out.push(`${at || "/"}: ${why}`)
  if (s.enum !== undefined && !s.enum.includes(v)) bad(`${JSON.stringify(v)} is not one of ${s.enum.join(", ")}`)
  if (typeof v === "string") {
    if (s.pattern !== undefined && !new RegExp(s.pattern).test(v)) bad(`${v} does not match ${s.pattern}`)
    if (s.format !== undefined && s.format !== "date-time") throw new Error(`the checker does not know the format ${s.format}`)
    if (s.format === "date-time" && !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)$/.test(v)) bad(`${v} is no date and time`)
    if (v.length < (s.minLength ?? 0) || v.length > (s.maxLength ?? Infinity)) bad(`has ${v.length} characters`)
  }
  if (typeof v === "number" && (v < (s.minimum ?? -Infinity) || v > (s.maximum ?? Infinity))) bad(`${v} is out of range`)
  if (Array.isArray(v)) {
    if (v.length > (s.maxItems ?? Infinity)) bad(`has ${v.length} items`)
    v.forEach((item, i) => out.push(...problems(root, s.items ?? {}, item, `${at}/${i}`)))
  } else if (typeof v === "object" && v !== null) {
    const extra = typeof s.additionalProperties === "object" ? s.additionalProperties : undefined
    for (const k of s.required ?? []) if (!(k in v)) bad(`lacks ${k}`)
    for (const [k, value] of Object.entries(v)) {
      if (value === undefined) continue
      const p = s.properties?.[k] ?? extra
      if (p === undefined) bad(`has ${k}, which the schema does not name`)
      else out.push(...problems(root, p, value, `${at}/${k}`))
    }
  }
  return out
}

function load(action: string, side: "input" | "output"): Schema {
  return (JSON.parse(readFileSync(schemaFile(action), "utf8")) as Record<string, Schema>)[side]!
}

function check(action: string, side: "input" | "output", v: unknown): string[] {
  const root = load(action, side)
  return problems(root, root, v)
}

// choices are the values the input of action takes for field, where the read
// that answers the same field names none.
function choices(action: string, field: string): unknown[] {
  return Object.values(load(action, "input").$defs ?? {}).flatMap((d) => d.properties?.[field]?.enum ?? [])
}

// The exports that are no whole output: texts and errors the tests below hold,
// and TestQuotedTexts of web/m12_fixtures_test.go.
const PARTS = ["m12Now", "sftpPublicKey", "sftpKnownHosts", "planRestored", "planWithheld", "withholdRefusal", "newKeyPairRefusal", "locationRefusal", "destinationTests", "restoreNoSpace", "restrictedRefusal"]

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
    snapshotsWorst: ["backups.snapshot.list", { snapshots: fx.snapshotsWorst }],
    snapshotLs: ["backups.snapshot.ls", fx.snapshotLs],
    restoreCopyResult: ["backups.restore.copy", fx.restoreCopyResult],
    restoreInplaceResult: ["backups.restore.inplace", fx.restoreInplaceResult],
    restoreNewDatabaseResult: ["backups.restore.inplace", fx.restoreNewDatabaseResult],
    restoresDefault: ["backups.restore.list", { restores: fx.restoresDefault }],
    restoresWorst: ["backups.restore.list", { restores: fx.restoresWorst }],
    instancesDefault: ["databases.instance.list", fx.instancesDefault],
    instancesUnhealthy: ["databases.instance.list", { instances: fx.instancesUnhealthy, keptVolumes: [], offered: [] }],
    instanceDetail: ["databases.instance.get", fx.instanceDetail],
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
    expect(check(action, "output", output)).toEqual([])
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
    const results = Object.values(load("backups.destination.test", "output").$defs!).flatMap((d) => d.properties?.result?.enum ?? [])
    expect(fx.destinationTests.map((t) => t.result)).toEqual(results)
  })

  test("the images are in every state a check finds, for every reason", () => {
    const { properties } = Object.values(load("docker.images.updates", "output").$defs!).find((d) => d.properties?.reason !== undefined)!
    for (const field of ["status", "reason"] as const) {
      expect([...new Set(fx.imagesEvery.references.map((r) => r[field]))].sort()).toEqual([...properties![field]!.enum!].sort())
    }
  })
})

describe("M12 mock API", () => {
  const actions = Object.keys(M12_READS)

  test.each(actions)("%s answers as its schema says", (action) => {
    for (const worstCase of [false, true]) expect(check(action, "output", M12_READS[action]!(worstCase)), `worst case ${worstCase}`).toEqual([])
  })

  test("every M12 action a test or page names exists", () => {
    const files = globSync("{src,e2e}/**/*.{ts,tsx}", { cwd: web })
    const named = new Set(files.flatMap((f) => readFileSync(path.join(web, f), "utf8").match(/\b(?:backups|databases|stacks)\.[a-z]+\.[a-z]+(?:-[a-z]+)*\b/g) ?? []))
    expect(named.size).toBeGreaterThan(actions.length - 1)
    expect([...named].filter((a) => !existsSync(schemaFile(a)))).toEqual([])
  })
})

describe("the schema checker", () => {
  const restore = { id: "r", snapshot: "s", paths: [], path: "/p", size: 1, createdAt: "2026-12-12T09:40:00Z" }
  test.each<[string, unknown, string]>([
    ["a missing property", { ...restore, size: undefined }, "/restores/0: lacks size"],
    ["a property no schema names", { ...restore, files: 2 }, "/restores/0: has files, which the schema does not name"],
    ["another type", { ...restore, size: "1" }, "/restores/0/size: not integer"],
    ["a time that is none", { ...restore, createdAt: "yesterday" }, "/restores/0/createdAt: yesterday is no date and time"],
  ])("finds %s", (_, r, want) => {
    expect(check("backups.restore.list", "output", { restores: [JSON.parse(JSON.stringify(r))] })).toEqual([want])
  })
})
