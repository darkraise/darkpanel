// What the reads of the DNS pages answer.

export interface Zone {
  id: string
  // In Punycode, as the names of its records.
  name: string
  // Cloudflare's word: initializing, pending, active or moved.
  status: string
  // full is Cloudflare alone; partial, secondary and internal are others.
  type: string
  paused: boolean
  editable: boolean
  // Why its records cannot be changed here: status, partial, secondary, internal,
  // and only where its records were read, large or names. Empty when they can.
  reason: string
}

export interface ZoneList {
  zones: Zone[]
  readAt: string
}

export type ChangeKind = "create" | "update" | "delete"

// RecordChange is a change of a record that was made here.
export interface RecordChange {
  changeId: string
  kind: ChangeKind
  type: string
  name: string
  state: string
  at: string
}

export interface ZoneDetails {
  zone: Zone
  nameServers: string[]
  // Null when Cloudflare did not say.
  records: number | null
  quota: number | null
  dnssec: string
  changes: RecordChange[]
  readAt: string
}

// RecordLock is why a record cannot be changed here: nothing of it, or all but its
// TTL and its comment.
export interface RecordLock {
  scope: "all" | "value"
  reason: string
  // The page that manages the record; empty when none does.
  page: string
  pageTitle: string
}

export interface DnsRecord {
  id: string
  type: string
  name: string
  // That of a TXT record is quoted strings.
  content: string
  priority: number | null
  weight: number | null
  port: number | null
  target: string
  flags: number | null
  tag: string
  value: string
  // In seconds; 1 is automatic.
  ttl: number
  proxied: boolean
  // Whether visitors of the name pass the proxy now.
  throughProxy: boolean
  // Whether Cloudflare can proxy the value the record has.
  proxiable: boolean
  comment: string
  // The change that made the record here; empty when none did.
  changeId: string
  // The delegated name whose name servers answer instead; empty when none does.
  hiddenBy: string
  createdOn: string
  modifiedOn: string
  lock: RecordLock | null
}

export interface RecordList {
  zone: Zone
  records: DnsRecord[]
  total: number
  truncated: boolean
  readAt: string
}

export interface ZoneExport {
  zone: Zone
  text: string
  readAt: string
}
