import { beforeZone, FORM_KINDS, ownValue, ttlText, type FormKind } from "./dns"
import type { DnsRecord, Zone } from "./types"

export const LETS_ENCRYPT = "letsencrypt.org"

// The flag of a CAA record that an authority which does not know its tag must refuse.
const STRICT = 128

// RecordDraft is a record as it is typed.
export interface RecordDraft {
  type: FormKind
  // The part before the domain.
  name: string
  content: string
  priority: string
  weight: string
  port: string
  target: string
  tag: string
  value: string
  strict: boolean
  proxied: boolean
  // In seconds; "1" is automatic.
  ttl: string
  comment: string
}

export const NEW_RECORD: RecordDraft = {
  type: FORM_KINDS[0], name: "", content: "", priority: "", weight: "", port: "", target: "", tag: "issue", value: LETS_ENCRYPT, strict: false, proxied: false, ttl: "1", comment: "",
}

const text = (n: number | null) => (n === null ? "" : String(n))

// draftOf is what the form of a record opens with.
export function draftOf(record: DnsRecord, zone: Zone): RecordDraft {
  const { type, name, priority, weight, port, target, flags, tag, value, proxied, ttl, comment } = record
  return {
    type: type as FormKind, name: beforeZone(name, zone), content: ownValue(record), priority: text(priority), weight: text(weight), port: text(port), target, tag, value,
    strict: ((flags ?? 0) & STRICT) !== 0, proxied, ttl: String(ttl), comment,
  }
}

const TTLS = [1, 60, 120, 300, 600, 900, 1800, 3600, 7200, 18000, 43200, 86400]

// ttlOptions are the times to choose from, and the one that the record has.
export function ttlOptions(present: string): [value: string, label: string][] {
  return [...new Set([...TTLS, Number(present)])].sort((a, b) => a - b).map((s) => [String(s), ttlText(s)])
}

// The input fields in which the controller finds a fault; a new name's is name.
export type RecordField = "name" | "content" | "priority" | "weight" | "port" | "target" | "flags" | "tag" | "value" | "ttl" | "proxied" | "comment"
export type RecordErrors = Partial<Record<RecordField, string>>
