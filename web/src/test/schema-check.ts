/// <reference types="node" />
import { readFileSync } from "node:fs"
import { isIP } from "node:net"
import path from "node:path"
import { fileURLToPath } from "node:url"

const schemas = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..", "..", "schemas")

export const schemaFile = (name: string) => path.join(schemas, name, "v1.json")

export interface Schema {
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
  minItems?: number
  maxItems?: number
  uniqueItems?: boolean
}

// Keywords that say nothing about a value; any other unknown one fails, so a
// new keyword in the schemas is never passed over in silence.
const SILENT = new Set(["$schema", "$defs", "description", "x-secret", "writeOnly", "readOnly"])
const KNOWN = new Set([
  "$ref", "type", "enum", "oneOf", "properties", "required", "additionalProperties", "items", "pattern", "format",
  "minLength", "maxLength", "minimum", "maximum", "minItems", "maxItems", "uniqueItems",
])

function isType(type: string, v: unknown): boolean {
  switch (type) {
    case "object":
      return typeof v === "object" && v !== null && !Array.isArray(v)
    case "array":
      return Array.isArray(v)
    case "integer":
      return Number.isInteger(v)
    case "number":
      return Number.isFinite(v)
    case "null":
      return v === null
    case "string":
    case "boolean":
      return typeof v === type
  }
  throw new Error(`the checker does not know the type ${type}`)
}

function isPrefix(text: string): boolean {
  const [, address = "", bits] = /^(.+)\/(\d+)$/.exec(text) ?? []
  return isIP(address) !== 0 && Number(bits) <= (isIP(address) === 4 ? 32 : 128)
}

function isAddressPort(text: string): boolean {
  const [, six = "", four = "", port] = /^(?:\[(.+)\]|([^:]+)):(\d+)$/.exec(text) ?? []
  return (isIP(six) === 6 || isIP(four) === 4) && Number(port) <= 65535
}

const FORMATS: Record<string, [holds: (text: string) => boolean, thing: string]> = {
  "date-time": [(text) => /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)$/.test(text), "date and time"],
  "ip-address": [(text) => isIP(text) !== 0, "address"],
  "ip-address-port": [isAddressPort, "address with a port"],
  "ip-prefix": [isPrefix, "address range"],
}

function differences(root: Schema, s: Schema, v: unknown, at: string): string[] {
  for (const k of Object.keys(s)) if (!SILENT.has(k) && !KNOWN.has(k)) throw new Error(`the checker does not know the keyword ${k}`)
  if (s.$ref !== undefined) {
    const def = root.$defs?.[s.$ref.replace("#/$defs/", "")]
    if (def === undefined) throw new Error(`no definition ${s.$ref}`)
    return differences(root, def, v, at)
  }
  if (s.oneOf !== undefined) {
    const each = s.oneOf.map((o) => differences(root, o, v, at))
    return each.some((p) => p.length === 0) ? [] : v === null ? [`${at}: null`] : each[0]!
  }
  if (s.type !== undefined && !isType(s.type, v)) return [`${at || "/"}: not ${s.type}`]
  const out: string[] = []
  const bad = (why: string) => out.push(`${at || "/"}: ${why}`)
  if (s.enum !== undefined && !s.enum.includes(v)) bad(`${JSON.stringify(v)} is not one of ${s.enum.join(", ")}`)
  if (typeof v === "string") {
    if (s.pattern !== undefined && !new RegExp(s.pattern).test(v)) bad(`${v} does not match ${s.pattern}`)
    if (s.format !== undefined) {
      const format = FORMATS[s.format]
      if (format === undefined) throw new Error(`the checker does not know the format ${s.format}`)
      if (!format[0](v)) bad(`${v} is no ${format[1]}`)
    }
    if (v.length < (s.minLength ?? 0) || v.length > (s.maxLength ?? Infinity)) bad(`has ${v.length} characters`)
  }
  if (typeof v === "number" && (v < (s.minimum ?? -Infinity) || v > (s.maximum ?? Infinity))) bad(`${v} is out of range`)
  if (Array.isArray(v)) {
    if (v.length < (s.minItems ?? 0) || v.length > (s.maxItems ?? Infinity)) bad(`has ${v.length} items`)
    if (s.uniqueItems === true && new Set(v.map((item) => JSON.stringify(item))).size < v.length) bad("has an item twice")
    v.forEach((item, i) => out.push(...differences(root, s.items ?? {}, item, `${at}/${i}`)))
  } else if (typeof v === "object" && v !== null) {
    const extra = typeof s.additionalProperties === "object" ? s.additionalProperties : undefined
    // A property that is undefined does not reach the page: JSON leaves it out.
    const given = Object.entries(v).filter(([, value]) => value !== undefined)
    for (const k of s.required ?? []) if (!given.some(([name]) => name === k)) bad(`lacks ${k}`)
    for (const [k, value] of given) {
      const p = s.properties?.[k] ?? extra
      if (p === undefined) bad(`has ${k}, which the schema does not name`)
      else out.push(...differences(root, p, value, `${at}/${k}`))
    }
  }
  return out
}

// schemaOf is the committed schema of what an action takes or answers, or of
// what a resource answers.
export function schemaOf(name: string, side: "input" | "output"): Schema {
  return (JSON.parse(readFileSync(schemaFile(name), "utf8")) as Record<string, Schema>)[side]!
}

// problems lists how value differs from schema. A property the schema does not
// name is a problem even where the schema allows it: no read answers it.
export function problems(schema: Schema, value: unknown): string[] {
  return differences(schema, schema, value, "")
}
