// What the reads of the monitors answer, in their API shapes, for the tests of the
// pages and the e2e mock API: each state the pages can be in. A test holds every
// answer to its schema. The worst cases hold what the pages must hold: 500 monitors
// with names of 64 and addresses of 2,048 characters, six places with problems, 90
// days of every kind, 1,000 changes and three faults of a certificate.

import type { Host } from "@/api/types"
import type {
  Certificate, Checked, Day, Definition, EventList, History, Last, Monitor, MonitorAlert, MonitorAlertList, MonitorDetails, MonitorList, Place, Range, State, Suggestion, SuggestionList, Tested,
  TestResult, Uptime,
} from "./types"

// The time the answers count from.
export const monitorsNow = "2026-12-22T14:33:00Z"

const MINUTE = 60
const HOUR = 60 * MINUTE
const DAY = 24 * HOUR
const SO_FAR = 14 * HOUR + 33 * MINUTE // of today
const at = (secondsAgo: number) => new Date(Date.parse(monitorsNow) - secondsAgo * 1000).toISOString().replace(".000Z", "Z")
const long = (prefix: string, length: number) => (prefix + "-segment".repeat(Math.ceil(length / 8))).slice(0, length)

// ---- Hosts

type Named = Pick<Host, "id" | "name">
const CONTROL = { id: "h-control-1", name: "control-1" }
const WEB1 = { id: "h-web-1", name: "web-1" }
const WEB2 = { id: "h-web-2", name: "web-2" }
const DB1 = { id: "h-db-1", name: "db-1" }
const EDGE1 = { id: "h-edge-1", name: "edge-1" }
const OLD1 = { id: "h-old-1", name: "old-1" }
const OFF1 = { id: "h-off-1", name: "off-1" }

const ofHost = ({ id, name }: Named) => ({ hostId: id, hostName: name })
const from = ({ id, name }: Named) => ({ placeId: id, placeName: name })
const NOBODY = { hostId: "", hostName: "" }
const UNSEEN = { placeId: "", placeName: "" }

const host = ({ id, name }: Named, over: Partial<Host> = {}): Host => ({
  id, name, scope: "admin", isLocal: id === CONTROL.id, state: "enrolled", online: true, lastSeenAt: at(30), agentVersion: "1.0.0", protocolVersion: 1, os: "debian-12",
  arch: "amd64", supported: true, modules: [{ id: "monitors", version: 1, enabled: true, available: true, reason: null, checkedAt: at(60) }], ingestion: null, controllerAddress: null, updatePolicy: null, ...over,
})

export const monitorHosts: Host[] = [host(CONTROL), host(DB1), host(WEB1), host(WEB2, { online: false, lastSeenAt: at(31 * MINUTE) })]

const OFF: Partial<Host> = { modules: monitorHosts[0]!.modules.map((m) => ({ ...m, enabled: false })) }

// formHosts are the hosts that a form offers; the last two cannot check.
export const formHosts: Host[] = [...monitorHosts, host(OFF1, OFF), host(OLD1, { modules: [] })]

// noPlaces are hosts of which none can check.
export const noPlaces: Host[] = [host(CONTROL, OFF), host(OLD1, { modules: [] })]

// manyHosts are 500 hosts with the longest names, of which every third cannot check.
export const manyHosts: Host[] = [host(CONTROL), ...Array.from({ length: 499 }, (_, i) => host({ id: `h-many-${i}`, name: long(`host-${i}`, 64) }, i % 3 === 0 ? OFF : {}))]

// memberHosts are the hosts of the member in the operator and viewer states.
export const memberHosts = (scope: "operate" | "read") => [host(DB1, { scope }), host(WEB1, { scope })]

// ---- Monitors

const passed = (ago: number, ms: number, status = 0): Last => ({ at: at(ago), passed: true, detail: "", ms, status })
const failed = (ago: number, detail: string, status = 0): Last => ({ at: at(ago), passed: false, detail, ms: 0, status })

// certificate ends in days, after a life of 90 days: it warns at 15 % of that
// before the end and takes the last step at 5 %.
function certificate(days: number, over: Partial<Certificate> = {}): Certificate {
  const level = days <= 0 ? "ended" : days <= 4.5 ? "critical" : days <= 13.5 ? "warning" : "fine"
  return { level, issuer: "Let's Encrypt R12", notAfter: at(-days * DAY), warnsAt: at((13.5 - days) * DAY), criticalAt: at((4.5 - days) * DAY), newer: null, faults: [], ...over }
}

function monitor(name: string, over: Partial<Monitor> = {}): Monitor {
  return {
    id: `m-${name}`, name, kind: "http", address: `https://${name}.example.com/`, ...ofHost(WEB1), ...from(CONTROL), placeGone: false, severity: "critical", intervalSeconds: 60,
    createdAt: at(210 * DAY), state: "up", detail: "", since: at(9 * DAY), last: passed(20, 120, 200), run: null, finalHost: "", uptime30: 99.98, measured30: 100, certificate: null,
    pausedUntil: null, mayCheck: true, ...over,
  }
}

const shop = monitor("shop", { address: "https://shop.example.com/health?token=8c1f0a", certificate: certificate(74) })
const api = monitor("api", {
  address: "https://api.example.com/v1/status", certificate: certificate(41), last: failed(12, "no answer within 10 s"), run: { failed: true, count: 1, needs: 3 },
})
const wiki = monitor("wiki", { state: "down", detail: "the server answered 503", since: at(28 * MINUTE), last: failed(41, "the server answered 503", 503), certificate: certificate(62), uptime30: 99.93 })
const blog = monitor("blog", {
  state: "down", detail: "the connection was refused", since: at(3 * HOUR), last: passed(9, 210, 200), run: { failed: false, count: 1, needs: 2 }, certificate: certificate(30), uptime30: 98.41,
})
const database = monitor("database", { kind: "tcp", address: "db.lan:5432", ...ofHost(DB1), ...from(WEB1), last: passed(33, 2), uptime30: 100 })
const mail = monitor("mail", { kind: "tls", address: "mail.example.com:465", ...NOBODY, certificate: certificate(13), last: passed(48, 88), uptime30: 100 })
const portal = monitor("portal", {
  ...NOBODY, state: "down", detail: "the certificate has expired", since: at(5 * HOUR), last: failed(17, "the certificate has expired"), certificate: certificate(-0.2, { faults: ["the certificate has expired"] }),
  uptime30: 99.12,
})
const router = monitor("router", { kind: "ping", address: "192.168.1.1", ...NOBODY, last: passed(5, 1), uptime30: 100, severity: "warning" })
const status = monitor("status", { ...NOBODY, state: "waiting", detail: "the first check runs now", createdAt: at(4), since: at(4), last: null, uptime30: null, measured30: null })
const backup = monitor("backup-nas", {
  kind: "ping", address: "nas.lan", ...ofHost(WEB2), ...from(WEB2), state: "unmeasured", detail: "web-2 is offline", since: at(28 * MINUTE), last: passed(31 * MINUTE, 3), uptime30: 100, measured30: 62.4,
})
const printer = monitor("printer", { kind: "ping", address: "10.0.0.40", ...NOBODY, state: "paused", since: at(3 * MINUTE), pausedUntil: at(-57 * MINUTE), last: passed(4 * MINUTE, 4) })
const legacy = monitor("legacy", { state: "paused", since: at(12 * DAY), last: passed(12 * DAY, 640, 200), uptime30: null, measured30: null })
const intranet = monitor("intranet", {
  ...NOBODY, ...UNSEEN, placeGone: true, state: "unmeasured", detail: "the host it was checked from was deleted", since: at(2 * DAY), last: passed(2 * DAY, 95, 200), uptime30: 100, measured30: 93.2,
})
const docs = monitor("docs", { createdAt: at(HOUR), since: at(HOUR), certificate: certificate(3), uptime30: 100, measured30: 100 })

const DEFAULT = [shop, api, wiki, blog, database, mail, portal, router, status, backup, printer, legacy, intranet, docs]

// ---- Lists

type Trouble = Pick<Place, "problem" | "detail" | "since">
const trouble = (problem: string, detail: string, ago: number): Trouble => ({ problem, detail, since: at(ago) })
const NO_TROUBLE: Trouble = { problem: "", detail: "", since: null }

// list counts the monitors of each place, as the controller does.
function list(monitors: Monitor[], troubles: Record<string, Trouble> = {}, over: Partial<MonitorList> = {}): MonitorList {
  const places = new Map<string, Place>()
  for (const { placeId, placeName, state } of monitors) {
    if (placeId === "") continue
    const p = places.get(placeId) ?? { id: placeId, name: placeName, ...(troubles[placeId] ?? NO_TROUBLE), monitors: 0, unmeasured: 0 }
    places.set(placeId, { ...p, monitors: p.monitors + 1, unmeasured: p.unmeasured + (state === "unmeasured" ? 1 : 0) })
  }
  const byName = (a: { name: string }, b: { name: string }) => (a.name < b.name ? -1 : 1)
  return { monitors: [...monitors].sort(byName), places: [...places.values()].sort(byName), running: true, untold: 0, unwarned: 0, ...over }
}

const OFFLINE = { [WEB2.id]: trouble("place_offline", "web-2 is offline", 31 * MINUTE) }

// Below admin an address ends at its host, and an unseen place has no name.
const seenByMember = (m: Monitor, mayCheck: boolean): Monitor => ({
  ...m, address: m.kind === "http" ? new URL(m.address).origin : m.address, ...([WEB1.id, DB1.id].includes(m.placeId) ? {} : UNSEEN), mayCheck,
})
const NO_ADMIN = { untold: null, unwarned: null }
const ofMember = (mayCheck: boolean) => list(DEFAULT.filter((m) => [WEB1.id, DB1.id].includes(m.hostId)).map((m) => seenByMember(m, mayCheck)), {}, NO_ADMIN)

// Six places cannot check. The one that has just gone offline still shows its last
// results.
const troubled: [Named, Trouble, number, stillMeasured: boolean][] = [
  [WEB1, trouble("place_offline", "web-1 is offline", 2 * MINUTE), 5, true],
  [WEB2, trouble("module_off", "the monitors module is off on web-2", 2 * HOUR), 4, false],
  [EDGE1, trouble("cut_public", "edge-1 reaches no address on the internet", 12 * MINUTE), 3, false],
  [OLD1, trouble("agent_old", "the agent of old-1 is too old to check", 3 * DAY), 2, false],
  [{ id: "h-lab-1", name: "lab-1" }, trouble("place_revoked", "lab-1 was revoked", 6 * DAY), 1, false],
  [DB1, trouble("place_failed", "db-1 did not answer", 20 * MINUTE), 1, false],
]
const behind = troubled.flatMap(([place, { detail, since }, n, stillMeasured]) =>
  Array.from({ length: n }, (_, i) => {
    const m = monitor(`${place.name}-site-${i + 1}`, from(place))
    return stillMeasured ? { ...m, last: passed(3 * MINUTE, 120, 200) } : { ...m, state: "unmeasured" as const, detail, since: since!, last: passed(4 * DAY, 120, 200) }
  }),
)
const troubles = Object.fromEntries(troubled.map(([place, t]) => [place.id, t]))

const STATES: State[] = ["up", "up", "up", "down", "unmeasured", "waiting", "paused", "up"]

function worstList(): MonitorList {
  const places = Array.from({ length: 8 }, (_, i) => ({ id: `h-worst-${i}`, name: long(`place-${i}`, 64) }))
  const monitors = Array.from({ length: 500 }, (_, i) => {
    const state = STATES[i % STATES.length]!
    const place = places[i % places.length]!
    const name = long(`monitor-${String(i).padStart(3, "0")}`, 64)
    const why = `${place.name} is offline`
    return monitor(name, {
      id: `m-worst-${i}`, address: `https://${long("shop", 60)}.example.com/${"path-".repeat(500)}`.slice(0, 2048), ...ofHost(places[(i + 3) % places.length]!), ...from(place), state,
      detail: { up: "", paused: "", down: "a redirect leads from a public address to a private one or to the checking host's network", unmeasured: why, waiting: `${why}: the first check runs when it is back` }[state],
      last: state === "waiting" ? null : state === "down" ? failed(30, "a redirect leads from a public address to a private one or to the checking host's network", 302) : passed(30, 29_999, 200),
      certificate: certificate([74, 13, 3, -1][i % 4]!), uptime30: state === "waiting" ? null : 99.99, measured30: state === "waiting" ? null : 61.7, createdAt: at((i % 60) * DAY + HOUR),
      pausedUntil: state === "paused" ? at(-3 * DAY) : null,
    })
  })
  return list(monitors, Object.fromEntries(places.slice(0, 6).map((p) => [p.id, trouble("place_offline", `${p.name} is offline`, 3 * DAY)])), { running: false, untold: 200, unwarned: 300 })
}

// lists is what monitors.monitor.list answers in each state of the list.
export const lists = {
  empty: list([]),
  emptyMember: list([], {}, NO_ADMIN),
  default: list(DEFAULT, OFFLINE),
  problems: list([...behind, shop, router], troubles),
  notRunning: list([shop, database, mail].map((m) => ({ ...m, state: "unmeasured", detail: "the controller was not checking", since: at(20 * MINUTE), last: passed(23 * MINUTE, 120) })), {}, { running: false }),
  noChannel: list([shop, database, mail], {}, { untold: 3 }),
  criticalOnly: list([shop, database, mail], {}, { untold: 1, unwarned: 2 }),
  operator: ofMember(true),
  viewer: ofMember(false),
  // control-1 has room for 12 more.
  crowded: list(Array.from({ length: 188 }, (_, i) => monitor(`site-${String(i).padStart(3, "0")}`))),
  worst: worstList(),
} satisfies Record<string, MonitorList>

// checks is what monitors.monitor.check answers for each thing its page says.
export const checks = {
  passed: { id: shop.id, problem: "", monitor: { ...shop, last: passed(0, 120, 200) } },
  passedOpen: { id: blog.id, problem: "", monitor: { ...blog, last: passed(0, 120, 200) } },
  failed: { id: shop.id, problem: "", monitor: { ...shop, last: failed(0, "no answer within 10 s"), run: { failed: true, count: 1, needs: 3 } } },
  notChecked: { id: backup.id, problem: "web-2 is offline", monitor: backup },
  recovered: { id: wiki.id, problem: "", monitor: { ...wiki, state: "up", detail: "", since: at(0), last: passed(0, 95, 200) } },
} satisfies Record<string, Checked>

// ---- One monitor

type Mark = Partial<Omit<Day, "day" | "up">>

// daysOf are the last n days, today included. marks say, by how many days ago it
// was, how many seconds of a day were not up. The first day lasts first seconds.
function daysOf(n: number, marks: Record<number, Mark> = {}, first = DAY): Day[] {
  return Array.from({ length: n }, (_, i) => {
    const ago = n - 1 - i
    const whole = Math.min(ago === 0 ? SO_FAR : DAY, i === 0 ? first : DAY)
    const { down = 0, unmeasured = 0, paused = 0 } = marks[ago] ?? {}
    return { day: at(ago * DAY).slice(0, 10), up: whole - down - unmeasured - paused, down, unmeasured, paused }
  })
}

const RANGE_DAYS: [Range, number][] = [["24h", 1], ["7d", 7], ["30d", 30], ["90d", 90]]

function uptimeOf(days: Day[]): Uptime[] {
  return RANGE_DAYS.map(([range, n]) => {
    const sum = (of: keyof Mark | "up") => days.slice(-n).reduce((all, d) => all + d[of], 0)
    const [up, down] = [sum("up"), sum("down")]
    const share = (part: number, whole: number) => (whole === 0 ? null : Math.floor((10_000 * part) / whole) / 100)
    return { range, percent: share(up, up + down), measuredPercent: share(up + down, up + down + sum("unmeasured")), downSeconds: down }
  })
}

function details(m: Monitor, days: Day[], over: Partial<Definition> = {}): MonitorDetails {
  const uptime = uptimeOf(days)
  const { percent, measuredPercent } = uptime[2]!
  return {
    monitor: { ...m, uptime30: percent, measured30: percent === null ? null : measuredPercent },
    definition: {
      name: m.name, kind: m.kind, target: m.address, expectStatus: m.kind === "http" ? "200-299" : undefined, intervalSeconds: m.intervalSeconds, timeoutSeconds: 10, downAfter: 3, upAfter: 2,
      severity: m.severity, hostId: m.hostId || undefined, placeId: m.placeId || undefined, ...over,
    },
    uptime,
    days,
  }
}

type Change = [ago: number, state: State, detail?: string]

// eventsOf are changes of state, the newest first: each lasted until the one before
// it in the list.
function eventsOf(changes: Change[]): EventList {
  return { events: changes.map(([ago, state, detail = ""], i) => ({ at: at(ago), state, detail, seconds: ago - (changes[i - 1]?.[0] ?? 0) })), next: null }
}

const ADDED: Change[] = [[210 * DAY - 6, "up"], [210 * DAY, "waiting"]]
const GAP: Change[] = [[20 * DAY - 2 * HOUR, "up"], [20 * DAY, "unmeasured", "the host it is checked from is offline"]]
const usual = daysOf(90, { 9: { down: 12 * MINUTE }, 20: { unmeasured: 2 * HOUR }, 47: { down: 2 * HOUR + 5 * MINUTE }, 48: { paused: DAY } })
const usualEvents = eventsOf([[9 * DAY, "up"], [9 * DAY + 12 * MINUTE, "down", "no answer within 10 s"], ...GAP, ...ADDED])
const downNow = daysOf(90, { 0: { down: 28 * MINUTE } })

// Every kind of day, and the longest texts, at once.
function worst(): { details: MonitorDetails; events: EventList } {
  const place = { id: "h-worst-0", name: long("place-0", 64) }
  const kinds: Mark[] = [{}, { down: 7 * HOUR }, { unmeasured: 20 * HOUR }, { paused: DAY }, { down: MINUTE, unmeasured: HOUR, paused: HOUR }, { down: DAY }]
  const m = monitor(long("monitor-000", 64), {
    id: "m-worst", address: `https://${long("shop", 60)}.example.com/${"path-".repeat(500)}`.slice(0, 2048), ...ofHost({ id: "h-worst-1", name: long("host-1", 64) }), ...from(place), state: "down",
    detail: "the certificate comes from an unknown authority", since: at(2 * HOUR), last: failed(12, "the certificate comes from an unknown authority"), finalHost: `${"segment.".repeat(31)}example`.slice(0, 253),
    certificate: certificate(-2, {
      issuer: long("Internal Issuing Authority", 64), newer: at(-88 * DAY),
      faults: ["the certificate has expired", "the certificate is for another name", "the certificate comes from an unknown authority"],
    }),
  })
  const definition = {
    expectStatus: "200-204,206,208,226,300-304,307,308,401,403,410", expectText: "expected ".repeat(23).slice(0, 200), noRedirects: true, acceptUntrusted: true, timeoutSeconds: 30, downAfter: 10, upAfter: 5, certDays: 90,
  }
  return { details: details(m, daysOf(90, Object.fromEntries(Array.from({ length: 89 }, (_, i) => [i + 1, kinds[i % kinds.length]!]))), definition), events: eventsWorst() }
}

const CHANGES = eventsOf(
  Array.from({ length: 1000 }, (_, i): Change => (i % 2 === 0 ? [(i + 1) * 2 * HOUR, "down", "a redirect leads from a public address to a private one or to the checking host's network"] : [(i + 1) * 2 * HOUR, "up"])),
).events

// eventsWorst is a page of 1,000 changes, those before a time or the newest.
export function eventsWorst(before?: string): EventList {
  const first = before === undefined ? 0 : CHANGES.findIndex((e) => e.at < before)
  const events = CHANGES.slice(first, first + 50)
  return { events, next: first + 50 < CHANGES.length ? events[49]!.at : null }
}

// pages is what monitors.monitor.get and the first monitors.monitor.events answer
// in each state of a monitor's page.
export const pages = {
  up: { details: details({ ...shop, finalHost: "login.example.com" }, usual, { expectText: "ready", certDays: 21 }), events: usualEvents },
  waiting: { details: details(status, daysOf(1, { 0: { unmeasured: 4 } }, 4)), events: eventsOf([[4, "waiting"]]) },
  down: { details: details(wiki, downNow), events: eventsOf([[28 * MINUTE, "down", "the server answered 503"], ...ADDED]) },
  failing: { details: details(api, usual), events: usualEvents },
  passing: { details: details(blog, daysOf(90, { 0: { down: 3 * HOUR } })), events: eventsOf([[3 * HOUR, "down", "the connection was refused"], ...ADDED]) },
  unmeasured: { details: details(backup, daysOf(90, { 0: { unmeasured: 28 * MINUTE } })), events: eventsOf([[28 * MINUTE, "unmeasured", "the host it is checked from is offline"], ...ADDED]) },
  deletedHost: {
    details: details(intranet, daysOf(90, { 0: { unmeasured: SO_FAR }, 1: { unmeasured: DAY }, 2: { unmeasured: 9 * HOUR + 27 * MINUTE } })),
    events: eventsOf([[2 * DAY, "unmeasured", "the host it was checked from was deleted"], ...ADDED]),
  },
  paused: { details: details(printer, daysOf(90, { 0: { paused: 3 * MINUTE } })), events: eventsOf([[3 * MINUTE, "paused"], ...ADDED]) },
  young: { details: details(docs, daysOf(1, {}, HOUR)), events: eventsOf([[HOUR - 6, "up"], [HOUR, "waiting"]]) },
  slow: { details: details({ ...shop, id: "m-slow", name: "slow", intervalSeconds: 300, last: passed(4 * MINUTE, 120, 200) }, usual), events: usualEvents },
  due: { details: details(mail, daysOf(90), { serverName: "mail.example.com" }), events: eventsOf(ADDED) },
  ended: { details: details(portal, daysOf(90, { 0: { down: 5 * HOUR } })), events: eventsOf([[5 * HOUR, "down", "the certificate has expired"], ...ADDED]) },
  renewed: { details: details({ ...shop, id: "m-renewed", name: "renewed", certificate: certificate(10, { newer: at(-89 * DAY) }) }, usual), events: usualEvents },
  operator: { details: details(seenByMember(shop, true), usual), events: usualEvents },
  viewer: { details: details(seenByMember(shop, false), usual), events: usualEvents },
  worst: worst(),
} satisfies Record<string, { details: MonitorDetails; events: EventList }>

// historyOf is what monitors.monitor.history answers of a monitor whose checks
// fail for a few steps, and have no result in some others.
export function historyOf(range: Range, { intervalSeconds, createdAt }: Monitor = shop): History {
  const [span, least] = { "24h": [DAY, 2 * MINUTE], "7d": [7 * DAY, HOUR], "30d": [30 * DAY, HOUR], "90d": [90 * DAY, 3 * HOUR] }[range] as [number, number]
  const stepSeconds = Math.max(least, 2 * intervalSeconds)
  const n = span / stepSeconds
  const points = Array.from({ length: n }, (_, i) => {
    const start = at((n - 1 - i) * stepSeconds)
    const none = start < createdAt || (i > n * 0.8 && i < n * 0.83)
    const checks = none ? 0 : Math.round(stepSeconds / intervalSeconds)
    const down = !none && i > n * 0.4 && i < n * 0.41
    const avgMs = none || down ? null : 110 + Math.round(30 * Math.sin(i / 9)) + ((i * 37) % 11)
    return { at: start, avgMs, maxMs: avgMs === null ? null : avgMs + 40 + ((i * 53) % 90), checks, failed: down ? checks : 0 }
  })
  return { stepSeconds, points }
}

// ---- The forms

const tested = (id: string, over: Partial<Tested> = {}): Tested => ({ id, passed: true, detail: "", ms: 120, status: 200, certificateEnds: at(-82 * DAY), ...over })

// tests is what monitors.monitor.test answers of the check in the form.
export const tests = {
  passed: { problem: "", results: [tested("test")] },
  failed: { problem: "", results: [tested("test", { passed: false, detail: "the server answered 503", status: 503 })] },
  notRun: { problem: "web-1 is offline", results: [] },
} satisfies Record<string, TestResult>

// testsOf is what it answers of several checks, of which every third fails.
export const testsOf = (ids: string[]): TestResult => ({
  problem: "",
  results: ids.map((id, i) => tested(id, i % 3 === 1 ? { passed: false, detail: "the server answered 404", status: 404 } : { ms: 80 })),
})

const suggestion = (name: string, over: Partial<Suggestion> = {}): Suggestion => ({
  name, target: `https://${name}/`, ...NOBODY, expectStatus: "", acceptUntrusted: false, sources: ["Cloudflare tunnel"], ...over,
})
const PROXY = "Nginx Proxy Manager on web-1"
const SUGGESTED = [
  suggestion("198.51.100.7", { target: "https://198.51.100.7/derp/probe", ...ofHost(WEB2), acceptUntrusted: true, sources: ["DERP server on web-2"] }),
  suggestion("admin.example.com", { ...ofHost(WEB1), expectStatus: "200-299,401,403", sources: [PROXY] }),
  suggestion("git.example.com"),
  suggestion("panel.example.com", { target: "https://panel.example.com/healthz", ...ofHost(CONTROL), sources: ["This panel"] }),
  suggestion("photos.example.com", { ...ofHost(WEB1), sources: ["Cloudflare tunnel", PROXY] }),
]
const ALL_READ = { monitored: 0, turnedOff: 0, unreadable: [], unlisted: [] }

// suggestions is what monitors.suggestion.list answers in each state of its dialog.
export const suggestions = {
  default: { suggestions: SUGGESTED, ...ALL_READ },
  notes: { suggestions: SUGGESTED, monitored: 3, turnedOff: 2, unreadable: ["web-3"], unlisted: [PROXY] },
  none: { suggestions: [], monitored: 9, turnedOff: 0, unreadable: ["web-3", "web-4"], unlisted: [] },
  worst: {
    suggestions: Array.from({ length: 300 }, (_, i) => {
      const name = `${long(`name-${String(i).padStart(3, "0")}`, 60)}.${long("label", 60)}.${long("label", 60)}.${long("label", 57)}.example.com`
      return suggestion(name.slice(0, 64), { target: `https://${name}/`, ...ofHost({ id: `h-worst-${i % 8}`, name: long(`place-${i % 8}`, 64) }), sources: [`Nginx Proxy Manager on ${long(`place-${i % 8}`, 64)}`, "Cloudflare tunnel"] })
    }),
    monitored: 200, turnedOff: 40, unreadable: Array.from({ length: 12 }, (_, i) => long(`silent-${i}`, 64)),
    unlisted: Array.from({ length: 8 }, (_, i) => `Nginx Proxy Manager on ${long(`place-${i}`, 64)}`),
  },
} satisfies Record<string, SuggestionList>

// ---- Alerts

const alertOf = ({ id, hostId, hostName, name }: Monitor, over: Partial<MonitorAlert> = {}): MonitorAlert => ({
  kind: "down", monitorId: id, hostId, hostName, title: `${name} is down`, detail: "The connection was refused", severity: "critical", state: "firing", since: at(28 * MINUTE), monitors: 1, ...over,
})
const placeAlert = (place: Named, title: string, over: Partial<MonitorAlert> = {}): MonitorAlert => ({
  kind: "cut_off", monitorId: "", ...ofHost(place), title, detail: "Its internet connection is the likely cause", severity: "critical", state: "firing", since: at(12 * MINUTE), monitors: 3, ...over,
})

// alerts is what monitors.alert.list answers in each state of the Alerts page.
export const alerts = {
  default: {
    alerts: [
      placeAlert(EDGE1, "edge-1 reaches no address on the internet"),
      alertOf(wiki, { detail: "The server answered 503" }),
      placeAlert(WEB2, "Monitors checked from web-2 get no result", { kind: "no_result", detail: "The monitors module is off on web-2", severity: "warning", since: at(110 * MINUTE), monitors: 0 }),
      alertOf(portal, { title: "portal has no valid certificate", detail: "The certificate has expired", since: at(5 * HOUR) }),
      alertOf(mail, { kind: "certificate", title: "The certificate of mail ends in 13 days", detail: "Valid until 2027-01-04 14:33 UTC", severity: "warning", since: at(12 * HOUR) }),
      placeAlert({ id: "", name: "" }, "Monitors have no host that checks them", {
        kind: "no_result", detail: "Each has lost the host that checked it", since: at(2 * DAY), monitors: 1,
      }),
      alertOf(shop, { title: "shop is up again", detail: "Lasted 12 minutes", state: "resolved", since: at(HOUR) }),
      alertOf(docs, { kind: "certificate", title: "The certificate of docs was renewed", detail: "Valid until 2027-03-22 09:00 UTC", severity: "warning", state: "resolved", since: at(3 * HOUR) }),
    ],
  },
  none: { alerts: [] },
  worst: {
    alerts: Array.from({ length: 200 }, (_, i) => {
      const name = long(`monitor-${String(i).padStart(3, "0")}`, 64)
      const m = monitor(name, { id: `m-worst-${i}`, ...ofHost({ id: `h-worst-${i % 8}`, name: long(`place-${i % 8}`, 64) }) })
      return alertOf(m, { detail: "A redirect leads from a public address to a private one or to the checking host's network", since: at((i + 1) * MINUTE) })
    }),
  },
} satisfies Record<string, MonitorAlertList>
