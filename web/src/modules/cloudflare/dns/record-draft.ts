import { whole } from "@/lib/form"
import { ascii, beforeZone, FORM_KINDS, fullName, ownValue, ttlText, type FormKind } from "./dns"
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
  // Of a CAA record: the authority that may issue certificates, and beside it the
  // address for reports, which one with the tag iodef has instead.
  value: string
  report: string
  strict: boolean
  proxied: boolean
  // In seconds; "1" is automatic.
  ttl: string
  comment: string
}

export const NEW_RECORD: RecordDraft = {
  type: FORM_KINDS[0], name: "", content: "", priority: "", weight: "", port: "", target: "", tag: "issue", value: LETS_ENCRYPT, report: "", strict: false, proxied: false, ttl: "1", comment: "",
}

const text = (n: number | null) => (n === null ? "" : String(n))

// draftOf is what the form of a record opens with.
export function draftOf(record: DnsRecord, zone: Zone): RecordDraft {
  const { type, name, priority, weight, port, target, flags, tag, proxied, ttl, comment } = record
  const [value, report] = tag === "iodef" ? ["", record.value] : [record.value, ""]
  return {
    type: type as FormKind, name: beforeZone(name, zone), content: ownValue(record), priority: text(priority), weight: text(weight), port: text(port), target, tag, value, report,
    strict: ((flags ?? 0) & STRICT) !== 0, proxied, ttl: String(ttl), comment,
  }
}

// nameOf is the full name that a draft asks for. As long as the field holds what it
// opened with, that is the name the record has: of one that repeats the domain, such as
// www.example.com.example.com, the part before the domain would read as another name.
export const nameOf = (draft: RecordDraft, zone: Zone, record?: DnsRecord) =>
  record !== undefined && draft.name === beforeZone(record.name, zone) ? record.name : fullName(draft.name, zone)

const TTLS = [1, 60, 120, 300, 600, 900, 1800, 3600, 7200, 18000, 43200, 86400]

// ttlOptions are the times to choose from, and the one that the record has.
export function ttlOptions(present: string): [value: string, label: string][] {
  return [...new Set([...TTLS, Number(present)])].sort((a, b) => a - b).map((s) => [String(s), ttlText(s)])
}

// The input fields in which the controller finds a fault; a new name's is name.
export type RecordField = "name" | "content" | "priority" | "weight" | "port" | "target" | "flags" | "tag" | "value" | "ttl" | "proxied" | "comment"
export type RecordErrors = Partial<Record<RecordField, string>>

type Fields = Record<string, string | number | boolean>

// fieldsOf are the input fields of a draft: what its kind has, its TTL and its comment.
function fieldsOf(draft: RecordDraft, zone: Zone, record?: DnsRecord): Fields {
  const { type, proxied, comment, tag } = draft
  const flags = record?.flags ?? 0
  const [priority, weight, port, ttl] = [draft.priority, draft.weight, draft.port, draft.ttl].map(Number) as [number, number, number, number]
  // Spaces at the ends of a text belong to it.
  const content = type === "TXT" ? draft.content : ascii(draft.content.trim())
  const value: Record<FormKind, Fields> = {
    A: { content, proxied },
    AAAA: { content, proxied },
    CNAME: { content, proxied },
    MX: { content, priority },
    TXT: { content },
    SRV: { priority, weight, port, target: ascii(draft.target.trim()) },
    CAA: { flags: draft.strict ? flags | STRICT : flags & ~STRICT, tag, value: (tag === "iodef" ? draft.report : draft.value).trim() },
    NS: { content },
  }
  return { name: nameOf(draft, zone, record), ...value[type], ttl, comment }
}

// inputOf is the input of the change that a draft asks for, null when it differs in
// nothing from the record it was opened with. A proxied record has no TTL of its own.
export function inputOf(draft: RecordDraft, zone: Zone, record?: DnsRecord): Fields | null {
  const { ttl, ...rest } = fieldsOf(draft, zone, record)
  const fields = rest.proxied === true ? rest : { ...rest, ttl: ttl! }
  if (record === undefined) return { zone: zone.id, type: draft.type, ...fields }
  const opened = fieldsOf(draftOf(record, zone), zone, record)
  const { name, ...changed } = Object.fromEntries(Object.entries(fields).filter(([field, value]) => value !== opened[field]))
  if (name !== undefined) changed.newName = name
  return Object.keys(changed).length === 0 ? null : { zone: zone.id, record: record.id, name: record.name, ...changed }
}

const NUMBERS: Partial<Record<FormKind, ("priority" | "weight" | "port")[]>> = { MX: ["priority"], SRV: ["priority", "weight", "port"] }

// wrongNumbers are the errors of the fields that hold no number the record could have.
export const wrongNumbers = (draft: RecordDraft): RecordErrors =>
  Object.fromEntries((NUMBERS[draft.type] ?? []).filter((field) => whole(draft[field].trim(), 0, 65535) === null).map((field) => [field, "a number from 0 to 65535 is expected here"]))

// shownFields are the input fields that the form of a draft shows.
export function shownFields(draft: RecordDraft, zone: Zone, record?: DnsRecord): string[] {
  return (record?.lock ?? null) === null ? ["newName", ...Object.keys(fieldsOf(draft, zone))] : ["ttl", "comment"]
}
