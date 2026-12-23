import { ApiError } from "@/api/client"
import type { Host } from "@/api/types"
import type { Review } from "@/lib/reviews"
import type { StateView } from "../types"
import type { ChangeKind, DnsRecord, RecordChange, RecordLock, Zone } from "./types"

// ---- Domains

const STATES: Record<string, StateView> = {
  active: { status: "ok", label: "Active" },
  pending: { status: "warn", label: "Waiting for name servers" },
  initializing: { status: "warn", label: "Not set up" },
  moved: { status: "error", label: "Moved away" },
}

export function zoneState({ status, paused }: Zone): StateView {
  if (status === "active" && paused) return { status: "info", label: "Paused at Cloudflare" }
  return STATES[status] ?? { status: "off", label: status.charAt(0).toUpperCase() + status.slice(1) }
}

const ANSWERED_BY: Record<string, string> = {
  full: "Cloudflare",
  partial: "Another provider",
  secondary: "A copy of another server",
  internal: "Cloudflare, in private networks",
}

export const answeredBy = ({ type }: Zone) => ANSWERED_BY[type] ?? type

const DNSSEC: Record<string, string> = {
  active: "On",
  pending: "Waiting for your registrar",
  "pending-disabled": "Being turned off",
  disabled: "Off",
  error: "Error",
}

export const dnssecText = (state: string) => DNSSEC[state] ?? "Unknown"

export interface Notice {
  variant: "info" | "warning" | "destructive"
  sentences: string[]
}

export const count = (n: number) => n.toLocaleString("en-US")

// whyClosed says why no record of the domain can be changed here, null when they can.
function whyClosed({ status, reason }: Zone, nameServers: string[], total: number): Notice | null {
  switch (reason) {
    case "":
      return null
    case "partial":
      return { variant: "info", sentences: ["Another provider answers for this domain.", "Change its records there."] }
    case "secondary":
      return { variant: "info", sentences: ["This domain is copied from another server.", "Change its records there."] }
    case "internal":
      return { variant: "info", sentences: ["This domain answers in private networks only; its records are shown only."] }
    case "large":
      return { variant: "info", sentences: [`This domain has ${count(total)} records.`, "Darkpanel shows the first 5,000 and changes none."] }
    case "names":
      return { variant: "warning", sentences: ["Darkpanel cannot read which names it uses itself, so it changes no record now."] }
  }
  switch (status) {
    case "pending":
      return {
        variant: "warning",
        sentences: [
          "This domain does not use Cloudflare name servers yet; its records are shown only.",
          ...(nameServers.length === 0 ? [] : [`Enter ${nameServers.join(" and ")} at your registrar.`]),
        ],
      }
    case "initializing":
      return { variant: "warning", sentences: ["Cloudflare has not set this domain up yet; its records are shown only."] }
    case "moved":
      return { variant: "destructive", sentences: ["Your registrar no longer points this domain to Cloudflare.", "These records are unused."] }
  }
  return { variant: "info", sentences: ["This domain is not active at Cloudflare; its records are shown only."] }
}

// noticesOf is what stands above the records of a domain. total is how many it holds.
export function noticesOf(zone: Zone, nameServers: string[], total: number): Notice[] {
  const closed = whyClosed(zone, nameServers, total)
  const notices = closed === null ? [] : [closed]
  if (zone.paused && zone.status === "active") notices.push({ variant: "warning", sentences: ["Paused at Cloudflare: all records answer as DNS only, so server addresses are public."] })
  return notices
}

// ---- Records

// The kinds that can be added and changed here; the others are shown and can be deleted.
export const FORM_KINDS = ["A", "AAAA", "CNAME", "MX", "TXT", "SRV", "CAA", "NS"] as const
export type FormKind = (typeof FORM_KINDS)[number]

const hasForm = (kind: string) => (FORM_KINDS as readonly string[]).includes(kind)

// readStrings reads the quoted strings of a TXT record, or answers null for anything
// else. A longer text is split at 255 bytes, so a string that is full goes on in the
// next one; every other border between two strings has a meaning.
function readStrings(content: string): string[] | null {
  const parts = content.match(/ *"(?:[^"\\]|\\\d{3}|\\\D)*" */g) ?? []
  if (parts.length === 0 || parts.join("") !== content) return null
  const list: string[] = []
  let last: string | undefined
  for (const part of parts) {
    const text = part.trim().slice(1, -1).replace(/\\(\d{3}|\D)/g, (_, c: string) => (c.length === 3 ? String.fromCharCode(Number(c)) : c))
    if (last !== undefined && last !== "" && last.length % 255 === 0) list[list.length - 1] = last += text
    else list.push((last = text))
  }
  return list
}

// showText is the content of a TXT record as a person reads and types it: the text
// itself when it is one string that can be typed as it stands, else the content.
export function showText(content: string): string {
  const [text = "", ...more] = readStrings(content) ?? []
  return more.length > 0 || !/^[ !#-~][ -~]*$/.test(text) ? content : text
}

// ownValue is the value of a record as the form asks for it.
export const ownValue = ({ type, content }: DnsRecord) => (type === "TXT" ? showText(content) : content)

export const valueText = (record: DnsRecord) => `${record.priority === null ? "" : `${record.priority} `}${ownValue(record)}`

const HIDDEN = /[^\p{L}\p{M}\p{N}\p{P}\p{S} ]/gu
const escaped = (char: string) => {
  const code = char.codePointAt(0)!.toString(16)
  return code.length > 4 ? `\\u{${code}}` : `\\u${code.padStart(4, "0")}`
}

// visible writes the characters that a reader does not see, or that turn the direction
// of a text, as \u202e. Whoever may edit a domain can put them there.
export const visible = (text: string) => text.replace(HIDDEN, escaped)

// hiddenIn lists these characters of text, each once.
export const hiddenIn = (text: string) => [...new Set(text.match(HIDDEN) ?? [])].map(escaped)

// proxyText says whether visitors of a record's name pass the proxy, null for a kind
// that cannot be proxied.
export function proxyText({ type, proxied, throughProxy }: DnsRecord, { paused }: Zone): string | null {
  if (!["A", "AAAA", "CNAME"].includes(type)) return null
  if (proxied) return paused ? "DNS only while paused" : "Proxied"
  return throughProxy ? "Proxied with another record" : "DNS only"
}

const UNITS: [size: number, name: string][] = [[86400, "day"], [3600, "hour"], [60, "minute"], [1, "second"]]

export function ttlText(seconds: number): string {
  if (seconds === 1) return "Automatic"
  const [size, name] = UNITS.find(([s]) => seconds % s === 0)!
  const n = seconds / size
  return `${n} ${name}${n === 1 ? "" : "s"}`
}

// ---- Names

// ascii is a name as Cloudflare holds it, its international labels in Punycode. What is
// no name stays as it is: of an address, a browser would keep the host alone.
export function ascii(name: string): string {
  if (/^[\x20-\x7e]*$|[/\\?#@:%[\]]/.test(name)) return name
  try {
    return new URL(`http://${name}`).hostname
  } catch {
    return name
  }
}

// beforeZone is the part of a name before the domain, empty for the domain itself.
export const beforeZone = (name: string, { name: zone }: Zone) => (name === zone ? "" : name.endsWith(`.${zone}`) ? name.slice(0, -zone.length - 1) : name)

// fullName is the name of a record whose part before the domain is typed. "@" and
// nothing stand for the domain itself, and whoever types the domain as well means the
// same name.
export function fullName(typed: string, zone: Zone): string {
  const own = beforeZone(ascii(typed.trim().toLowerCase().replace(/\.$/, "")), zone)
  return own === "" || own === "@" ? zone.name : ascii(`${own}.${zone.name}`)
}

// ---- The list

export interface Filter {
  text: string
  // Empty for all kinds.
  kind: string
}

export const PAGE_SIZE = 100

// View is what of the records is on the page.
export interface View extends Filter {
  shown: number
}
export const FIRST_VIEW: View = { text: "", kind: "", shown: PAGE_SIZE }

const compare = (a: string, b: string) => (a < b ? -1 : a > b ? 1 : 0)

// findRecords are the records of a domain that match, those on the domain itself first.
export function findRecords(records: DnsRecord[], zone: Zone, { text, kind }: Filter): DnsRecord[] {
  const typed = text.trim().toLowerCase()
  const name = ascii(typed.replace(/\.$/, ""))
  const found = records.filter(
    (r) => (kind === "" || r.type === kind) && (r.name.includes(name) || [r.name, valueText(r), r.comment].some((t) => t.toLowerCase().includes(typed))),
  )
  const part = new Map(found.map((r) => [r, beforeZone(r.name, zone)]))
  return found.sort((a, b) => compare(part.get(a)!, part.get(b)!) || compare(a.type, b.type))
}

// viewWith is view as it shows record too: without a filter that would hide it, and
// with all the rows up to it.
export function viewWith(record: DnsRecord, records: DnsRecord[], zone: Zone, view: View): View {
  const kept = findRecords(records, zone, view).includes(record) ? view : FIRST_VIEW
  const place = findRecords(records, zone, kept).indexOf(record) + 1
  return { ...kept, shown: Math.max(kept.shown, Math.ceil(place / PAGE_SIZE) * PAGE_SIZE) }
}

// ---- What keeps a record from being changed

// lockText is the reason of a lock. The controller gives it as the refusal of a change,
// and here nobody has asked for one yet.
export const lockText = ({ reason }: RecordLock) => visible(reason.replace(", and this change would take its address away", ""))

// whyLocked is the reason in one sentence, without what helps.
export const whyLocked = (lock: RecordLock) => lockText(lock).split("; ")[0]!

export function lockWords(lock: RecordLock): string {
  if (lock.scope === "all") return lock.page === "" ? "Managed by Cloudflare" : "Tunnel host name"
  const user = / is in use by (.+?)(?:, which cannot pass Cloudflare's proxy)?$/.exec(whyLocked(lock))?.[1]
  return user === undefined ? "Needed by a tunnel host name" : `In use by ${user}`
}

export type RecordPick = "details" | "edit" | "delete"

// RowItem is an item of a record's menu: one that opens a dialog, or a page. One with a
// reason cannot be chosen, and says why.
export type RowItem = { label: string; reason?: string } & ({ pick: RecordPick; to?: undefined } | { to: string; pick?: undefined })

export function rowItems({ type, lock }: DnsRecord, { editable }: Zone): RowItem[] {
  const items: RowItem[] = [{ label: "Details", pick: "details" }]
  if (!editable) return items
  const reason = lock === null ? undefined : lockWords(lock)
  if (hasForm(type)) items.push({ label: "Edit", pick: "edit", reason: lock?.scope === "all" ? reason : undefined })
  items.push({ label: "Delete", pick: "delete", reason })
  if (lock !== null && lock.page !== "") items.push({ label: `Open ${lock.pageTitle}`, to: lock.page })
  return items
}

// pageOf splits a refusal of the controller from the page that it ends with, null when
// it names none.
export function pageOf(refusal: string): { text: string; page: string; pageTitle: string } | null {
  const [, text = "", pageTitle = "", page] = /^(.*); managed on the page "([^"]+)" \((\/[a-z][^\s()]*)\)$/s.exec(refusal) ?? []
  return page === undefined ? null : { text, page, pageTitle }
}

// ---- Changes

const VERBS: Record<ChangeKind, [done: string, wanted: string]> = { create: ["Added", "Add"], update: ["Changed", "Change"], delete: ["Deleted", "Delete"] }

// changeText says what a change did to its record, or what it was to do.
export function changeText({ kind, type, state }: RecordChange): string {
  const [done, wanted] = VERBS[kind]
  return `${state === "completed" || state === "reverted" ? done : wanted} ${type} record`
}

export type AddressedHost = Pick<Host, "id" | "name" | "online">

// hostText is a host whose address is offered; one that is offline cannot be asked.
export const hostText = ({ name, online }: AddressedHost) => (online ? name : `${name}: Offline`)

// NoAddress is why a host that was asked gives no address: it has none, its agent is too
// old to say, it could not read them, its module is off, or the read failed.
export type NoAddress = "none" | "old" | "unread" | "off" | "failed"

export function noAddressText(why: NoAddress, host: string, type: string): string {
  switch (why) {
    case "none":
      return `${host} has no public ${type === "AAAA" ? "IPv6" : "IPv4"} address of its own. Type the address your provider shows.`
    case "old":
      return `${host} runs an older Darkpanel that reports no addresses. Update it or type the address.`
    case "unread":
      return `${host} could not read its addresses. Type the address.`
    case "off":
      return `Host information is off on ${host}. Type the address.`
    case "failed":
      return `Reading the addresses of ${host} failed. Type the address.`
  }
}

// reviewTitle is the title under which a change of a record is reviewed.
export const reviewTitle = (kind: ChangeKind, type: string, name: string) => (kind === "update" ? `Change ${visible(name)}` : `${VERBS[kind][1]} ${type} record ${visible(name)}`)

const DONE: Record<ChangeKind, string> = { create: "Record added", update: "Record changed", delete: "Record deleted" }

export const WRITING = "Writing the record at Cloudflare"

// RecordReview is a change of a record that is reviewed.
export interface RecordReview extends Review {
  kind: ChangeKind
  // The record as it is; undefined for a new one.
  record?: DnsRecord
}

// reviewOf is the review of a change of the record type and name, with the plan that a
// form made already.
export const reviewOf = (kind: ChangeKind, type: string, name: string, change: Pick<RecordReview, "input" | "plan" | "record">): RecordReview => ({
  ...change, kind, action: `cloudflare.record.${kind}`, title: reviewTitle(kind, type, name), doing: WRITING, done: DONE[kind],
})

// serves tells whether one of domains, those of a proxy host, answers for name. A
// wildcard, on either side, stands for all the names below it.
export function serves(domains: string[], name: string): boolean {
  const holds = (wild: string, other: string) => wild.startsWith("*.") && other.endsWith(wild.slice(1))
  return domains.map((d) => d.toLowerCase()).some((d) => d === name || holds(d, name) || holds(name, d))
}

// serverLines say which hosts serve the name of a record through Nginx Proxy Manager,
// and which could not be asked.
export function serverLines(name: string, serving: string[], unasked: string[]): string[] {
  const what = name.startsWith("*.") ? `names below ${name.slice(2)}` : "this name"
  return [...serving.map((host) => `Nginx Proxy Manager on ${host} serves ${what}.`), ...unasked.map((host) => `${host} could not be asked whether it serves ${what}.`)]
}

// The API hides what is behind an answer of 500 and above, so these have words here.
const PROVIDER: Record<string, string> = {
  "cloud.auth_failed": "Cloudflare rejected the stored token. Connect the account again.",
  "cloud.permission_missing": "The stored token may not do this. It needs Zone Read and DNS: Edit for this domain.",
  "cloud.rate_limited": "Cloudflare was asked too often. Try again in 5 minutes.",
  "cloud.unavailable": "Cloudflare did not answer. Try again.",
  "cloud.uncertain_outcome": "Cloudflare did not say whether it stored the change. Open the change to check.",
}

export const providerText = (code: string | undefined): string | undefined => PROVIDER[code ?? ""]

// inWords is err with the words for what the provider answered, or as it came.
export function inWords(err: unknown): unknown {
  const text = err instanceof ApiError ? providerText(err.code) : undefined
  return text === undefined ? err : Object.assign(new ApiError(0, "", text), err, { message: text })
}
