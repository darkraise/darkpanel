import { CircleAlert, Info, OctagonAlert, TriangleAlert, type LucideIcon } from "lucide-react"
import type { Status } from "@/components/visual/status"
import { formatClock, formatDay } from "@/lib/format"
import { moduleRegistry } from "@/modules/registry"
import { useCanOnHost } from "@/session/can"
import type { Acceptance, Attempt, Check, Finding, Report, ReportState, Row, Severities, Severity } from "./types"

// What the pages read of the security check stands under this key.
export const BASELINE_QUERY_KEY = ["baseline"] as const

// Item is what a row of the tab opens: a finding, or a check without one.
export interface Item {
  check: Check
  finding?: Finding
}

export interface Pill {
  status: Status
  label: string
  icon?: LucideIcon
}

export const SEVERITIES: Record<Severity, { status: Status; label: string; icon: LucideIcon }> = {
  critical: { status: "error", label: "Critical", icon: OctagonAlert },
  high: { status: "warn", label: "High", icon: TriangleAlert },
  medium: { status: "info", label: "Medium", icon: CircleAlert },
  low: { status: "off", label: "Low", icon: Info },
}
export const WORST_FIRST = Object.keys(SEVERITIES) as Severity[]

const rank = (s: Severity) => WORST_FIRST.indexOf(s)
export const openCount = (counts: Severities) => WORST_FIRST.reduce((n, s) => n + counts[s], 0)
export const checksText = (n: number, rest: string) => `${n} ${n === 1 ? "check" : "checks"} ${rest}`

const OLD_MS = 48 * 3_600_000

// isOld says that a report tells too little of how the host stands now.
export const isOld = (checkedAt: string, now: number = Date.now()) => now - Date.parse(checkedAt) > OLD_MS

export const isAccepted = (f: Finding) => f.acceptance?.ended === ""

export const REPORT_TABS = ["open", "accepted", "unknown", "passed", "not-applicable"] as const
export type ReportTab = (typeof REPORT_TABS)[number]

// itemsOf is what a tab of the report lists; openRows is that of the open ones. A
// check that has findings and a reason is unknown in part, and stands among the
// unknown ones as well.
export function itemsOf({ checks }: Report, tab: Exclude<ReportTab, "open">): Item[] {
  switch (tab) {
    case "accepted":
      return checks.flatMap((check) => check.findings.filter(isAccepted).map((finding) => ({ check, finding })))
    case "unknown":
      return checks.filter((c) => c.outcome === "unknown" || (c.outcome === "finding" && c.reason !== "")).map((check) => ({ check }))
    case "passed":
      return checks.filter((c) => c.outcome === "passed").map((check) => ({ check }))
    case "not-applicable":
      return checks.filter((c) => c.outcome === "not_applicable").map((check) => ({ check }))
  }
}

// unmadeText says how many of the unknown checks could not be made, and how many
// only in part.
export function unmadeText(unknown: Item[]): string {
  const part = unknown.filter(({ check }) => check.outcome === "finding").length
  const none = unknown.length - part
  if (none === 0) return checksText(part, "could only be made in part")
  return `${checksText(none, "could not be made")}${part === 0 ? "" : `, ${part} more only in part`}`
}

// OpenRow is an open finding, or how many more a check has after the last one
// that is listed of it.
export type OpenRow = { check: Check; finding: Finding } | { check: Check; more: number }

// openRows are the open findings, the worst first, else in the order of the checks.
export function openRows({ checks }: Report): OpenRow[] {
  const rows: [rank: number, row: OpenRow][] = []
  for (const check of checks) {
    const { more } = check
    const open = check.findings.filter((f) => !isAccepted(f))
    for (const finding of open) rows.push([rank(finding.severity), { check, finding }])
    // Those listed are the worst, so the others stand after the last of them.
    if (more !== null) rows.push([rank(open[open.length - 1]?.severity ?? WORST_FIRST.find((s) => more[s] > 0)!), { check, more: openCount(more) }])
  }
  return rows.sort(([a], [b]) => a - b).map(([, row]) => row)
}

// itemIn is what report says of an item that an earlier one listed, or undefined
// when it lists it no more.
export function itemIn({ checks }: Report, { check, finding }: Item): Item | undefined {
  const now = checks.find((c) => c.id === check.id)
  if (now === undefined) return undefined
  if (finding === undefined) return now.outcome === "finding" && now.reason === "" ? undefined : { check: now }
  const found = now.findings.find((f) => f.object === finding.object)
  return found && { check: now, finding: found }
}

const openObjects = (check: Check | undefined) => check?.findings.filter((f) => !isAccepted(f)).map((f) => f.object) ?? []
const unlisted = (check: Check | undefined) => (check?.more ? openCount(check.more) : 0)

// changesText says how many findings of after were not open in before, and how many
// of those that were are gone, which one that was accepted is not. Where a check
// has more than are listed, only their numbers are compared: one that moved up into
// the list is not new.
export function changesText(before: Report, after: Report): string {
  let added = 0
  let fixed = 0
  for (const check of after.checks) {
    const last = before.checks.find((c) => c.id === check.id)
    const [was, is] = [openObjects(last), openObjects(check)]
    if (unlisted(last) + unlisted(check) > 0) {
      const more = is.length + unlisted(check) - was.length - unlisted(last)
      added += Math.max(more, 0)
      fixed += Math.max(-more, 0)
    } else {
      added += is.filter((o) => !was.includes(o)).length
      fixed += was.filter((o) => !check.findings.some((f) => f.object === o)).length
    }
  }
  const parts = []
  if (added > 0) parts.push(`${added} new ${added === 1 ? "finding" : "findings"}`)
  if (fixed > 0) parts.push(`${fixed} fixed`)
  return parts.length === 0 ? "Nothing changed" : parts.join(", ")
}

// headline is what the last check comes to, in one word. It is green only while
// nothing is open, no check is unknown and the report is fresh.
export function headline(report: Report, now?: number): Pill {
  const { state, checkedAt, counts } = report
  if (checkedAt === "") {
    if (state === "failed") return { status: "warn", label: "Check failed" }
    return { status: "off", label: state === "revoked" ? "Never checked" : "Not checked yet" }
  }
  const worst = WORST_FIRST.find((s) => counts[s] > 0)
  if (isOld(checkedAt, now) && worst !== "critical" && worst !== "high") return { status: "warn", label: "Old report" }
  if (worst !== undefined) return { ...SEVERITIES[worst], label: `${counts[worst]} ${worst}` }
  const unknown = itemsOf(report, "unknown").length
  return unknown > 0 ? { status: "warn", label: checksText(unknown, "unknown") } : { status: "ok", label: "Nothing open" }
}

// aboutCheck explains the check, with the time of day at which the host is due.
export function aboutCheck({ nextAt }: Report): string {
  const when = nextAt === "" ? "" : `, here at about ${formatClock(nextAt)}`
  return `Darkpanel reads settings, accounts, updates, ports and containers once a day${when}. It changes nothing.`
}

// failureText says why the last check failed and when the next one is made, unless
// one is under way or the host is not checked again.
export function failureText({ state, checking }: Report, { reason, nextAt }: Attempt): string {
  if (checking !== "") return reason
  if (nextAt !== "") return `${reason} The next try is at ${formatClock(nextAt)}.`
  return state === "checked" || state === "failed" ? `${reason} The next check starts as soon as it is connected.` : reason
}

// useCanCheck says whether the caller has the button Check now.
export function useCanCheck(state: ReportState | undefined): boolean {
  return useCanOnHost("operate") && state !== "revoked"
}

const OUTCOMES: Record<Check["outcome"], string> = {
  passed: "Passed",
  finding: "Unknown in part",
  unknown: "Unknown",
  not_applicable: "Does not apply",
}

export const itemTitle = ({ check, finding }: Item) => (finding ?? check).title

export function itemSummary({ check, finding }: Item): string {
  if (finding === undefined) return `${OUTCOMES[check.outcome]}, ${check.group}`
  return `${SEVERITIES[finding.severity].label}, ${check.group}, first seen ${formatDay(finding.firstSeen)}`
}

const capital = (word: string) => word.charAt(0).toUpperCase() + word.slice(1)

// objectOf is what a finding is about, with its whole name, which the title cuts
// when it is long. The end of a unit's name tells two programs of it apart and
// means nothing to a reader.
export function objectOf(object: string): string {
  return object.replace(/^port:(\w+)\/(.*)$/s, "port $2/$1").replace(/^unit:(.*)#[0-9a-f]{8}$/s, "unit $1").replace(/^(\w+):/, "$1 ")
}

// pageName is the name of the page a remedy leads to.
export function pageName(page: string): string {
  const [module = "", part] = page.split("/")
  return part !== undefined ? capital(part) : (moduleRegistry.find((m) => m.id === module)?.label ?? module)
}

export function acceptedText({ by, at, until }: Acceptance): string {
  return `By ${by} on ${formatDay(at, true)} ${until === "" ? "without an end date" : `until ${formatDay(until, true)}`}`
}

const ENDED = { changed: "the value changed", worse: "it became more severe", expired: "its last day passed", withdrawn: "it was withdrawn" }

// endedText says why a finding that was accepted is open again, or null for any other.
export function endedText({ acceptance }: Finding): string | null {
  if (acceptance === null || acceptance.ended === "") return null
  return `The acceptance by ${acceptance.by} ended on ${formatDay(acceptance.endedAt, true)}: ${ENDED[acceptance.ended]}`
}

const dayOf = (time: Date) => time.toISOString().slice(0, 10)

// lastDays are the first and the last day an acceptance may end on, in UTC.
export function lastDays(now: number = Date.now()): { first: string; last: string } {
  const last = new Date(now)
  last.setUTCFullYear(last.getUTCFullYear() + 5)
  return { first: dayOf(new Date(now + 24 * 3_600_000)), last: dayOf(last) }
}

export interface AcceptDraft {
  reason: string
  // Empty for no end.
  until: string
  // The day is typed only in part, or there is no such day: until is empty then.
  badDay?: boolean
}

// asTyped is draft with what only the form knows when it is sent: a browser sends
// no event for a day that is typed only in part.
export function asTyped(draft: AcceptDraft, form: HTMLFormElement): AcceptDraft {
  return { ...draft, badDay: form.querySelector<HTMLInputElement>("[name=until]")!.validity.badInput }
}

export type AcceptProblems = Partial<Record<"reason" | "until", string>>

// draftProblems is what is wrong with an acceptance as it is typed.
export function draftProblems({ reason, until, badDay }: AcceptDraft, now?: number): AcceptProblems {
  const { first, last } = lastDays(now)
  const problems: AcceptProblems = {}
  if (reason.trim() === "") problems.reason = "Say why this is fine here"
  if (badDay) problems.until = "Enter a whole date that exists, or leave it empty"
  else if (until !== "" && until < first) problems.until = `Choose a day from ${formatDay(first)} on`
  else if (until > last) problems.until = `Choose a day up to ${formatDay(last)}`
  return problems
}

export const isChecked = ({ state }: Row) => state === "checked"

// dropped says that nobody checks the host any more, so that its findings count nowhere.
const dropped = ({ state }: Row) => state === "off" || state === "revoked"

// fleetCounts are the figures above the hosts of the page Security.
export function fleetCounts(rows: Row[]): { grave: number; unknown: number; unchecked: number } {
  const checked = rows.filter(isChecked)
  return {
    grave: checked.filter(({ counts }) => counts.critical + counts.high > 0).length,
    unknown: checked.filter(({ counts }) => counts.unknown > 0).length,
    unchecked: rows.filter((r) => !isChecked(r) && !dropped(r)).length,
  }
}

// worstHostsFirst puts the hosts with the most severe findings first, then those
// without any by how little is known of them, and last those that are not checked
// any more. Hosts that are alike keep their order, which is that of their names.
export function worstHostsFirst(rows: Row[], now?: number): Row[] {
  const place = (row: Row): number[] => {
    if (dropped(row)) return [0, 0, 0, 0, 0]
    if (!isChecked(row)) return [0, 0, 0, 0, 3]
    const { critical, high, medium, low, unknown } = row.counts
    return [critical, high, medium, low, unknown > 0 || isOld(row.checkedAt, now) ? 2 : 1]
  }
  const placed = rows.map((row) => ({ row, place: place(row) }))
  placed.sort((a, b) => {
    const i = a.place.findIndex((n, at) => n !== b.place[at])
    return i === -1 ? 0 : b.place[i]! - a.place[i]!
  })
  return placed.map(({ row }) => row)
}
