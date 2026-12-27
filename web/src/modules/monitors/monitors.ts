import { MONITORS_QUERY_KEY } from "@/api/client"
import type { Status } from "@/components/visual/status"
import { formatClock, formatDay, formatTime } from "@/lib/format"
import { DELETED_HOST } from "./links"
import type { Certificate, Checked, Kind, Monitor, Range, Run, State } from "./types"

export const LIST_KEY = [...MONITORS_QUERY_KEY, "list"] as const
export const detailsKey = (id: string) => [...MONITORS_QUERY_KEY, "get", id] as const

const HOUR = 3_600_000
const DAY = 24 * HOUR

// What needs a look comes first; the list is sorted by this order.
export const STATES: Record<State, { status: Status; label: string }> = {
  down: { status: "error", label: "Down" },
  unmeasured: { status: "warn", label: "Not measured" },
  waiting: { status: "info", label: "Waiting" },
  up: { status: "ok", label: "Up" },
  paused: { status: "off", label: "Paused" },
}
const ORDER = Object.keys(STATES)

export const pillOf = ({ state, pausedUntil }: Monitor) =>
  state === "paused" && pausedUntil !== null ? { ...STATES[state], label: `Paused until ${momentText(pausedUntil)}` } : STATES[state]

export const KINDS: Record<Kind, string> = { http: "Website", tcp: "TCP port", tls: "Certificate", ping: "Ping" }

export const RANGES: Record<Range, { label: string; short: string; days: number }> = {
  "24h": { label: "24 hours", short: "24 h", days: 1 },
  "7d": { label: "7 days", short: "7 d", days: 7 },
  "30d": { label: "30 days", short: "30 d", days: 30 },
  "90d": { label: "90 days", short: "90 d", days: 90 },
}

// isOpen reports whether the next checks may change the state, so the page reads more often.
export const isOpen = (m: Monitor) => m.state === "waiting" || m.run !== null

export const isDue = ({ certificate }: Monitor) => certificate !== null && certificate.level !== "fine"

// Filter is what the address of the list asks for; "" is everything.
export interface Filter {
  q: string
  // A state, or DUE.
  state: string
  // A host's id, or NO_HOST.
  host: string
  // A host's id, or DELETED_HOST.
  place: string
}
export const DUE = "certificate"
export const NO_HOST = "none"

export function filterOf(params: URLSearchParams): Filter {
  const of = (name: string) => params.get(name) ?? ""
  return { q: of("q"), state: of("state"), host: of("host"), place: of("place") }
}

// matching are the monitors a filter leaves, the worst state first; the controller answers them by name.
export function matching(monitors: Monitor[], { q, state, host, place }: Filter): Monitor[] {
  const needle = q.trim().toLowerCase()
  return monitors
    .filter(
      (m) =>
        (needle === "" || `${m.name} ${m.address}`.toLowerCase().includes(needle)) &&
        (state === "" || (state === DUE ? isDue(m) : m.state === state)) &&
        (host === "" || (m.hostId || NO_HOST) === host) &&
        (place === "" || (m.placeGone ? DELETED_HOST : m.placeId) === place),
    )
    .sort((a, b) => ORDER.indexOf(a.state) - ORDER.indexOf(b.state))
}

// placeText is the host that checks m, as the caller may know it.
export function placeText({ placeGone, placeName }: Monitor): string {
  return placeGone ? "Deleted host" : placeName || "Another host"
}

// sentence starts a reason with a capital, unless it starts with the name of a host.
export function sentence(text: string, host = ""): string {
  const first = text.split(" ")[0]!
  return text === "" || host.startsWith(first) ? text : text[0]!.toUpperCase() + text.slice(1)
}

const upAfter = ({ count, needs }: Run) => `Up after ${needs - count} more passed ${needs - count === 1 ? "check" : "checks"}.`

// stateWords says why a monitor is in its state, or what is about to change it.
export function stateWords({ run, last, detail, placeName }: Monitor): string {
  if (run === null) return sentence(detail, placeName)
  return run.failed ? `Failed ${run.count} of ${run.needs} checks: ${last?.detail ?? ""}` : `Passed. ${upAfter(run)}`
}

// answerText is what a check that passed brought: "200 in 120 ms".
export function answerText({ status, ms }: { status: number; ms: number }): string {
  return status === 0 ? `${ms} ms` : `${status} in ${ms} ms`
}

// checkedText is what "Check now" says of its result.
export function checkedText({ problem, monitor: { name, last, run } }: Checked): string {
  if (problem !== "" || last === null) return `${name} could not be checked: ${problem}`
  if (!last.passed) return `${name} failed: ${last.detail}`
  const passed = `${name} passed: ${answerText(last)}`
  return run === null ? passed : `${passed}. ${upAfter(run)}`
}

const isToday = (iso: string) => new Date(iso).toDateString() === new Date().toDateString()

// momentText is a time of today as the time of day, and any other with its day.
export const momentText = (iso: string) => (isToday(iso) ? formatClock(iso) : formatTime(iso))

export const dayText = (iso: string) => (isToday(iso) ? formatClock(iso) : formatDay(iso))

// isYounger reports whether a monitor was added less than days ago.
export const isYounger = ({ createdAt }: Monitor, days: number) => Date.now() - Date.parse(createdAt) < days * DAY

export function percentText(percent: number | null): string {
  if (percent === null) return "—"
  return `${percent === 100 ? 100 : percent.toFixed(2)} %`
}

// measuredText does not round up to the whole.
export const measuredText = (percent: number) => `${Math.floor(percent)} %`

export function everyText(seconds: number): string {
  return seconds > 60 && seconds % 60 === 0 ? `Every ${seconds / 60} min` : `Every ${seconds} s`
}

export const LEVELS: Record<Certificate["level"], Status> = { fine: "ok", warning: "warn", critical: "error", ended: "error" }

// endText says when a certificate ends, in the days its alert names.
export function endText({ level, notAfter }: Certificate): string {
  const left = Date.parse(notAfter) - Date.now()
  if (level === "ended" || left <= 0) return "Ended"
  return left < DAY ? `Ends in ${Math.ceil(left / HOUR)} h` : `Ends in ${Math.round(left / DAY)} d`
}
