// The DNS pages' fixture data: what their reads answer, in their API shapes, for the
// boards, the unit tests and the e2e mock API. What is said of example.com, its plans
// and refusals included, is what the controller answers for it: a Go test writes
// answers.json. Another test holds every answer to its schema. The worst cases hold
// what the pages must hold: 40 domains, one with a name of 253 characters, 3,500
// records and a text of 4,000 characters.

import type { ChangeError, FieldError, Host, Plan } from "@/api/types"
import answers from "./answers.json" with { type: "json" }
import type { DnsRecord, RecordList, Zone, ZoneDetails, ZoneList } from "./types"

export const dnsNow = answers.zone.readAt

const example = answers.zone as ZoneDetails
const records = answers.records as DnsRecord[]

const idOf = (n: number) => n.toString(16).padStart(32, "0")
const zoneOf = (name: string, n: number, over: Partial<Zone> = {}): Zone => ({ ...example.zone, id: idOf(n), name, ...over })
const closed = (reason: string, over: Partial<Zone> = {}): Partial<Zone> => ({ ...over, editable: false, reason })
const inStatus = (status: string) => closed("status", { status })
const ofType = (type: string) => closed(type, { type })

export const zonesDefault: ZoneList = {
  zones: [
    example.zone,
    zoneOf("example.net", 2, { paused: true }),
    zoneOf("example.org", 3, inStatus("pending")),
    zoneOf("legacy-shop.com", 4, inStatus("moved")),
    zoneOf("mirror.example.net", 5, ofType("secondary")),
    zoneOf("parked.example.org", 6, inStatus("read only")),
    zoneOf("partner.example.org", 7, ofType("partial")),
    zoneOf("xn--bcher-kva.example.net", 8, inStatus("initializing")),
  ],
  readAt: dnsNow,
}

export const zonesNone: ZoneList = { zones: [], readAt: dnsNow }

const label = (word: string, length = 63) => word.repeat(length).slice(0, length - 1) + "x"
export const zonesWorst: ZoneList = {
  zones: [
    zoneOf([label("customer-portal-"), label("production-"), label("second-region-"), label("a", 57), "com"].join("."), 9),
    ...Array.from({ length: 39 }, (_, i) => zoneOf(`tenant-${String(i + 1).padStart(2, "0")}.example.com`, i + 10, i % 13 === 5 ? inStatus("pending") : {})),
  ],
  readAt: dnsNow,
}

// Domain is what the page of a domain reads.
export interface Domain {
  details: ZoneDetails
  list: RecordList
}

// domainOf is example.com with other records, or in another state.
function domainOf(list: DnsRecord[], over: Partial<Zone> = {}, total = list.length): Domain {
  const zone = { ...example.zone, ...over }
  // Only where its records are read is it known that there are too many, or that the
  // names in use are not known.
  const unknown = zone.reason === "large" || zone.reason === "names"
  return {
    details: { ...example, zone: unknown ? example.zone : zone, records: total },
    // A domain that is paused or not active proxies nothing.
    list: { zone, records: list.map((r) => ({ ...r, throughProxy: r.throughProxy && !zone.paused && zone.status === "active" })), total, truncated: total > list.length, readAt: dnsNow },
  }
}

const withDetails = ({ details, list }: Domain, over: Partial<ZoneDetails>): Domain => ({ details: { ...details, ...over }, list })

const quoted = (text: string) => text.match(/.{1,255}/g)!.map((part) => `"${part}"`).join(" ")

// many are n records as a tool writes them for its tenants. Some have the longest
// names and comments, and one a text of 4,000 characters.
function many(n: number): DnsRecord[] {
  const address = records.find((r) => r.name === "mail.example.com")!
  const text = records.find((r) => r.name === "_dmarc.example.com")!
  const below = `${label("a-label-as-long-as-can-be-")}.${label("and-one-more-below-it-")}`
  return Array.from({ length: n }, (_, i): DnsRecord => {
    const [id, tenant] = [idOf(i + 1000), `tenant-${String(i + 1).padStart(4, "0")}`]
    if (i === 1) return { ...text, id, name: `${tenant}.example.com`, content: quoted("0123456789abcdef".repeat(250)) }
    if (i % 25 === 2) return { ...address, id, name: `${tenant}.${below}.example.com`, comment: label("comment ", 100) }
    const proxied = i % 3 === 0
    return { ...address, id, name: `${tenant}.example.com`, content: `203.0.113.${i % 256}`, ttl: proxied ? 1 : 3600, proxied, throughProxy: proxied }
  })
}

export const domains = {
  default: domainOf(records),
  empty: withDetails(domainOf([]), { changes: [] }),
  many: domainOf(many(171)),
  locked: domainOf(records.filter((r) => r.lock !== null)),
  worst: withDetails(domainOf(many(3500)), { quota: 3500 }),
  pending: withDetails(domainOf(records, inStatus("pending")), { dnssec: "disabled" }),
  initializing: withDetails(domainOf(records, inStatus("initializing")), { dnssec: "disabled" }),
  moved: withDetails(domainOf(records, inStatus("moved")), { dnssec: "disabled" }),
  inactive: domainOf(records, inStatus("read only")),
  partial: withDetails(domainOf(records, ofType("partial")), { nameServers: [], dnssec: "disabled" }),
  secondary: domainOf(records, ofType("secondary")),
  internal: withDetails(domainOf(records, ofType("internal")), { nameServers: [], dnssec: "disabled" }),
  paused: domainOf(records, { paused: true }),
  large: withDetails(domainOf(many(5000), closed("large"), 12400), { quota: null }),
  names: domainOf(records, closed("names")),
  noQuota: withDetails(domainOf(records), { quota: null }),
  // Of the domain itself no more than its state could be read.
  unread: withDetails(domainOf(records), { records: null, quota: null, dnssec: "unknown" }),
} satisfies Record<string, Domain>

type PlanName = keyof typeof answers.plans
const planNames = Object.keys(answers.plans) as PlanName[]
export const plans = Object.fromEntries(
  planNames.map((name): [PlanName, Plan] => [
    name,
    { planId: `plan-${name}`, hostId: null, version: 1, inputHash: "sha256:fixture", expiresAt: "2099-01-01T00:00:00Z", confirmation: null, ...answers.plans[name] },
  ]),
) as Record<PlanName, Plan>

// crowdedPlan is fuller than the plan of any one change can be: a guard of each kind has
// failed, and it has twelve notes. The first line without a sign names the record.
export const crowdedPlan: Plan = {
  ...plans.worst,
  diff: [...plans.worst.diff, ...plans.worst.diff.filter(({ op }) => op === " ").slice(1)],
  guards: [...plans.worst.guards, ...plans.certificates.guards],
}

// Refusal is what the API answers in place of a plan or an undo.
export interface Refusal {
  code: string
  message: string
  fields: FieldError[]
}

export const refused: Record<keyof typeof answers.refused, Refusal> = answers.refused
export const refusedUndo: Record<keyof typeof answers.refusedUndo, Refusal> = answers.refusedUndo

// ended are changes that did not end well: the answer to one's write was lost, and
// Cloudflare stored the record of the other with another TTL.
export const ended: Record<keyof typeof answers.ended, { state: string; error: ChangeError }> = answers.ended

// The hosts whose addresses the form offers.
export const hosts: Pick<Host, "id" | "name" | "online">[] = [
  { id: "h-db-1", name: "db-1", online: true },
  { id: "h-vps-1", name: "vps-1", online: true },
  { id: "h-web-1", name: "web-1", online: true },
  { id: "h-web-3", name: "web-3", online: false },
]
