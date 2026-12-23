// What the reads of the monitors module answer.

export type Kind = "http" | "tcp" | "tls" | "ping"
export type State = "waiting" | "up" | "down" | "unmeasured" | "paused"
export type Range = "24h" | "7d" | "30d" | "90d"
export type Severity = "warning" | "critical"

// Last is a monitor's last check that brought a result.
export interface Last {
  at: string
  passed: boolean
  // Why it failed; empty when it passed.
  detail: string
  ms: number
  // 0 without an HTTP answer.
  status: number
}

// Run is a row of equal checks that has not changed the state yet.
export interface Run {
  failed: boolean
  count: number
  needs: number
}

export interface Certificate {
  level: "fine" | "warning" | "critical" | "ended"
  issuer: string
  notAfter: string
  warnsAt: string
  criticalAt: string
  // The later end that the last check showed, while this one still counts.
  newer: string | null
  faults: string[]
}

export interface Monitor {
  id: string
  name: string
  kind: Kind
  // Below admin a URL without its path and query.
  address: string
  // Empty for no host.
  hostId: string
  hostName: string
  // The host that checks it; empty when the caller may not see that host, and when it was deleted.
  placeId: string
  placeName: string
  placeGone: boolean
  severity: Severity
  intervalSeconds: number
  createdAt: string
  state: State
  // Why it is in that state; empty when it is up or paused.
  detail: string
  since: string
  last: Last | null
  run: Run | null
  finalHost: string
  // Percentages; null when nothing was measured.
  uptime30: number | null
  measured30: number | null
  certificate: Certificate | null
  pausedUntil: string | null
  mayCheck: boolean
}

// Place is a host that checks monitors.
export interface Place {
  id: string
  name: string
  // Empty for none.
  problem: string
  detail: string
  since: string | null
  monitors: number
  unmeasured: number
}

export interface MonitorList {
  monitors: Monitor[]
  places: Place[]
  running: boolean
  // How many monitors have alerts that no channel takes; null below admin.
  untold: number | null
  // Of how many others no channel takes the warnings about the certificate; null below admin.
  unwarned: number | null
}

// Definition is a monitor's settings; one that is left out is off or not of its kind.
export interface Definition {
  name: string
  kind: Kind
  target: string
  serverName?: string
  expectStatus?: string
  expectText?: string
  noRedirects?: boolean
  acceptUntrusted?: boolean
  intervalSeconds?: number
  timeoutSeconds?: number
  downAfter?: number
  upAfter?: number
  certDays?: number
  severity?: Severity
  hostId?: string
  placeId?: string
}

export interface Uptime {
  range: Range
  percent: number | null
  measuredPercent: number | null
  downSeconds: number
}

// Day is how many seconds of a day in UTC a monitor was in each state.
export interface Day {
  day: string
  up: number
  down: number
  unmeasured: number
  paused: number
}

export interface MonitorDetails {
  monitor: Monitor
  definition: Definition
  uptime: Uptime[]
  days: Day[]
}

export interface Point {
  at: string
  avgMs: number | null
  maxMs: number | null
  checks: number
  failed: number
}

export interface History {
  stepSeconds: number
  points: Point[]
}

// MonitorEvent is one change of state.
export interface MonitorEvent {
  at: string
  state: State
  detail: string
  seconds: number
}

export interface EventList {
  events: MonitorEvent[]
  next: string | null
}

export interface Checked {
  id: string
  // Why it was not checked; empty when it was.
  problem: string
  monitor: Monitor
}

// Tested is how one check of a test went.
export interface Tested {
  id: string
  passed: boolean
  // Why it did not pass; empty when it did.
  detail: string
  ms: number
  // 0 without an HTTP answer.
  status: number
  // Null when no certificate was seen.
  certificateEnds: string | null
}

export interface TestResult {
  // Why nothing was checked; empty when the host checked.
  problem: string
  results: Tested[]
}

// Suggestion is a website Darkpanel knows and no monitor watches.
export interface Suggestion {
  name: string
  target: string
  // Empty for none, or when several hosts have it.
  hostId: string
  hostName: string
  // Empty for the default. Only a site behind an access list has another: there the
  // proxy answers a check itself.
  expectStatus: string
  acceptUntrusted: boolean
  // Where it is known from, in words.
  sources: string[]
}

export interface SuggestionList {
  suggestions: Suggestion[]
  // How many names were left out because a monitor watches them already.
  monitored: number
  // How many proxy hosts were left out because they are turned off.
  turnedOff: number
  // The hosts whose names are missing.
  unreadable: string[]
  // Where there are more names than the list holds, in words as in sources.
  unlisted: string[]
}

// MonitorAlert is an alert about a monitor, or about a host that checks: then
// monitorId is empty.
export interface MonitorAlert {
  kind: "down" | "certificate" | "cut_off" | "no_result"
  monitorId: string
  // The host the monitor belongs to, or the one that checks; empty for none.
  hostId: string
  hostName: string
  title: string
  detail: string
  severity: Severity
  state: "firing" | "resolved"
  // When it fired, or when it was resolved.
  since: string
  // How many monitors it is about, of those the caller may see.
  monitors: number
}

export interface MonitorAlertList {
  alerts: MonitorAlert[]
}
