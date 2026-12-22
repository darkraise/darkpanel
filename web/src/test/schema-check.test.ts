/// <reference types="node" />
import { globSync, readFileSync } from "node:fs"
import { describe, expect, test } from "vitest"
import { problems, schemaOf, type Schema } from "./schema-check"

describe("the schema checker", () => {
  const restore = { id: "r", snapshot: "s", paths: [], path: "/p", size: 1, createdAt: "2026-12-12T09:40:00Z" }
  test.each<[string, unknown, string]>([
    ["a missing property", { ...restore, size: undefined }, "/restores/0: lacks size"],
    ["a property no schema names", { ...restore, files: 2 }, "/restores/0: has files, which the schema does not name"],
    ["another type", { ...restore, size: "1" }, "/restores/0/size: not integer"],
    ["a time that is none", { ...restore, createdAt: "yesterday" }, "/restores/0/createdAt: yesterday is no date and time"],
  ])("finds %s", (_, r, want) => {
    expect(problems(schemaOf("backups.restore.list", "output"), { restores: [r] })).toEqual([want])
  })

  test.each<[Schema, unknown[], unknown[]]>([
    [{ type: "number" }, [0.5, -2], ["0.5", NaN]],
    [{ type: "array", items: { type: "string" }, minItems: 1, uniqueItems: true }, [["a", "b"]], [[], ["a", "a"]]],
    [{ type: "string", format: "ip-address" }, ["10.0.0.5", "2001:db8::1"], ["", "10.0.0", "10.0.0.5/24"]],
    [{ type: "string", format: "ip-prefix" }, ["10.0.0.0/8", "2001:db8::/32"], ["10.0.0.5", "10.0.0.0/33", "10.0.0.0/x", "10.0.0.0/8/8"]],
    [{ type: "string", format: "ip-address-port" }, ["10.0.0.5:443", "[2001:db8::1]:443"], ["10.0.0.5", "2001:db8::1:443", "10.0.0.5:65536", ":443"]],
  ])("holds a value to %j", (schema, right, wrong) => {
    expect(right.map((v) => problems(schema, v))).toEqual(right.map(() => []))
    expect(wrong.map((v) => problems(schema, v).length)).toEqual(wrong.map(() => 1))
  })

  test("knows every keyword, type and format of the schemas", () => {
    const parts = (s: Schema): Schema[] => [
      s,
      ...[...Object.values(s.$defs ?? {}), ...Object.values(s.properties ?? {}), ...(s.oneOf ?? []), s.items, s.additionalProperties].flatMap((p) => (typeof p === "object" ? parts(p) : [])),
    ]
    const files = globSync("../schemas/*/v*.json")
    expect(files.length).toBeGreaterThan(300)
    const sides = files.flatMap((f) => Object.values(JSON.parse(readFileSync(f, "utf8")) as Record<string, unknown>)).filter((s): s is Schema => typeof s === "object" && s !== null)
    // A text is asked for its format too, and anything else is refused by its type.
    for (const root of sides) for (const s of parts(root)) problems({ $defs: root.$defs, ...s }, "text")
  })
})
