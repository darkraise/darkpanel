// The one hint on what a schedule field takes.
export const SCHEDULE_EXAMPLES = "Such as 02:30, Mon 04:00, hourly or cron's 0 2 * * *"

const DAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"]
const MONTHS = ["", "Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"]

// Cron's own words; its week begins on Sunday, that of systemd's weekly on Monday.
const WORDS: Partial<Record<string, string>> = {
  "@hourly": "hourly",
  "@daily": "daily",
  "@midnight": "daily",
  "@weekly": "Sun *-*-* 00:00:00",
  "@monthly": "monthly",
  "@yearly": "yearly",
  "@annually": "yearly",
}

const two = (n: number) => String(n).padStart(2, "0")

// valuesOf are the values that a field of cron names, sorted, or null when it cannot be read.
function valuesOf(field: string, min: number, max: number, names: string[] = []): number[] | null {
  const read = (text: string) => {
    const named = names.findIndex((n) => n !== "" && n.toLowerCase() === text.toLowerCase())
    return named >= 0 ? named : /^\d{1,2}$/.test(text) ? Number(text) : NaN
  }
  const values = new Set<number>()
  for (const part of field.split(",")) {
    const m = /^(?:\*|(\w+)(?:-(\w+))?)(?:\/(\d{1,2}))?$/.exec(part)
    if (m === null) return null
    const from = m[1] === undefined ? min : read(m[1])
    const to = m[1] === undefined ? max : m[2] === undefined ? from : read(m[2])
    const step = m[3] === undefined ? 1 : Number(m[3])
    // Cron reads a step after a single value in more than one way.
    if (!(from >= min && to <= max && from <= to && step > 0) || (m[3] !== undefined && m[1] !== undefined && m[2] === undefined)) return null
    for (let n = from; n <= to; n += step) values.add(n)
  }
  return [...values].sort((a, b) => a - b)
}

// listOf writes values as systemd reads them, evenly spaced ones to the end of the field as
// a start and a step.
function listOf(values: number[], min: number, max: number): string {
  if (values.length === max - min + 1) return "*"
  const [first = min, second = min] = values
  const step = second - first
  if (values.length > 2 && values.every((v, i) => v === first + i * step) && (values[values.length - 1] ?? max) + step > max) return `${two(first)}/${step}`
  return values.map(two).join(",")
}

export interface CronReading {
  // The same schedule as systemd writes it, or null when there is none.
  calendar: string | null
}

// fromCron reads what looks like a schedule of cron, and answers null for anything else. A
// calendar expression has at most four parts, so five are always meant for cron.
export function fromCron(text: string): CronReading | null {
  const parts = text.trim().split(/\s+/)
  if (parts.length === 1 && parts[0]?.startsWith("@")) return { calendar: WORDS[parts[0].toLowerCase()] ?? null }
  if (parts.length !== 5) return null
  const [m = "", h = "", d = "", mo = "", w = ""] = parts
  const minutes = valuesOf(m, 0, 59)
  const hours = valuesOf(h, 0, 23)
  const days = valuesOf(d, 1, 31)
  const months = valuesOf(mo, 1, 12, MONTHS)
  const week = valuesOf(w, 0, 7, DAYS)
  // With a day of the month and one of the week cron runs on either, systemd only on both.
  if (minutes === null || hours === null || days === null || months === null || week === null || (d !== "*" && w !== "*")) return { calendar: null }
  // 7 is Sunday too.
  const named = [1, 2, 3, 4, 5, 6, 7].filter((n) => week.includes(n) || (n === 7 && week.includes(0)))
  const run = named.length > 2 && named.every((n, i) => n === (named[0] ?? 0) + i)
  const name = (n = 0) => DAYS[n % 7] ?? ""
  const on = named.length === 7 ? "" : `${run ? `${name(named[0])}..${name(named[named.length - 1])}` : named.map(name).join(",")} `
  return { calendar: `${on}*-${listOf(months, 1, 12)}-${listOf(days, 1, 31)} ${listOf(hours, 0, 23)}:${listOf(minutes, 0, 59)}:00` }
}

// What is told of a schedule of cron that has no such reading.
export const UNREAD_CRON = "This cron form cannot be read here. Use one such as Mon..Fri 04:00"

// scheduleProblem says why a schedule is refused: systemd's own words for one that it cannot
// read name no form that it takes.
export function scheduleProblem(message: string): string {
  return message.startsWith("Failed to parse") ? "This is no schedule. Use a form such as 02:30, Mon..Fri 04:00, hourly or 0 2 * * *" : message
}

const DAY_WORDS: Partial<Record<string, string>> = {
  Mon: "Mondays",
  Tue: "Tuesdays",
  Wed: "Wednesdays",
  Thu: "Thursdays",
  Fri: "Fridays",
  Sat: "Saturdays",
  Sun: "Sundays",
  "Mon..Fri": "Weekdays",
}

// scheduleText says a calendar expression in words for the shapes most jobs
// use, "" for any other, which is shown as the expression alone.
export function scheduleText(expr: string): string {
  const named: Partial<Record<string, string>> = { minutely: "Every minute", "*-*-* *:*:00": "Every minute", hourly: "Every hour", daily: "Every day at 00:00", weekly: "Mondays at 00:00", monthly: "On the 1st at 00:00" }
  const e = expr.trim()
  if (named[e] !== undefined) return named[e]
  const often = /^(?:\*-\*-\* )?\*:(?:(\d{2})|0?0\/(\d+))(?::00)?$/.exec(e)
  if (often !== null) return often[1] === undefined ? `Every ${often[2] ?? ""} minutes` : `Every hour at :${often[1]}`
  const m = /^(?:([A-Z][a-z]{2}(?:\.\.[A-Z][a-z]{2})?) )?(?:\*-\*-\* )?(\d{1,2}):(\d{2})(?::00)?$/.exec(e)
  if (m === null) return ""
  const at = `${(m[2] ?? "").padStart(2, "0")}:${m[3] ?? ""}`
  if (m[1] === undefined) return `Every day at ${at}`
  const days = DAY_WORDS[m[1]]
  return days === undefined ? "" : `${days} at ${at}`
}
