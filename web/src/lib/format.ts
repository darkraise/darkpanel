const BYTE_UNITS = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"]

const TIME_PARTS = { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" } as const
const timeFormat = new Intl.DateTimeFormat(undefined, TIME_PARTS)
const yearTimeFormat = new Intl.DateTimeFormat(undefined, { ...TIME_PARTS, year: "numeric" })
const secondFormat = new Intl.DateTimeFormat(undefined, { ...TIME_PARTS, second: "2-digit" })
const yearSecondFormat = new Intl.DateTimeFormat(undefined, { ...TIME_PARTS, second: "2-digit", year: "numeric" })
const clockFormat = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" })

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "—"
  let value = bytes
  let unit = 0
  while (value >= 1024 && unit < BYTE_UNITS.length - 1) {
    value /= 1024
    unit++
  }
  const digits = unit === 0 || value >= 100 ? 0 : 1
  return `${value.toFixed(digits)} ${BYTE_UNITS[unit]}`
}

export function formatDuration(totalSeconds: number): string {
  if (!Number.isFinite(totalSeconds) || totalSeconds < 0) return "—"
  const seconds = Math.floor(totalSeconds)
  const days = Math.floor(seconds / 86400)
  const hours = Math.floor((seconds % 86400) / 3600)
  const minutes = Math.floor((seconds % 3600) / 60)
  if (days > 0) return `${days} d ${hours} h ${minutes} min`
  if (hours > 0) return `${hours} h ${minutes} min`
  if (minutes > 0) return `${minutes} min`
  return `${seconds} s`
}

// formatUptime fits a tile's figure on one line: past a day, minutes are dropped.
export function formatUptime(totalSeconds: number): string {
  if (!Number.isFinite(totalSeconds) || totalSeconds < 86400) return formatDuration(totalSeconds)
  const seconds = Math.floor(totalSeconds)
  return `${Math.floor(seconds / 86400)} d ${Math.floor((seconds % 86400) / 3600)} h`
}

export function formatTime(iso: string | null): string {
  if (iso === null) return "—"
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return iso
  return (date.getFullYear() === new Date().getFullYear() ? timeFormat : yearTimeFormat).format(date)
}

// zoneNote says whose time a schedule and the dates beside it are in, or
// nothing when they are the same or the host does not name its zone.
export function zoneNote(hostZone: string | undefined): string | null {
  const own = new Intl.DateTimeFormat().resolvedOptions().timeZone
  if (hostZone === undefined || hostZone === own || browserName(hostZone) === own) return null
  return `Schedules are in the host's time zone, ${hostZone}. Dates here are in yours, ${own}.`
}

// browserName is the name that the browser gives a zone. A host has the current
// one of tzdata, such as Asia/Ho_Chi_Minh, and many browsers still answer the
// former one, Asia/Saigon.
function browserName(zone: string): string {
  try {
    return new Intl.DateTimeFormat(undefined, { timeZone: zone }).resolvedOptions().timeZone
  } catch {
    return zone
  }
}

// formatTimeExact is formatTime with the seconds, where several things of one
// minute have to be told apart.
export function formatTimeExact(iso: string): string {
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return iso
  return (date.getFullYear() === new Date().getFullYear() ? secondFormat : yearSecondFormat).format(date)
}

// formatClock is the time of day alone, for a moment less than a day away.
export function formatClock(iso: string): string {
  const date = new Date(iso)
  return Number.isNaN(date.getTime()) ? iso : clockFormat.format(date)
}

// formatDay is the day alone, with its year when that is another than this one or
// withYear asks for it. A text without a time, such as the last day of something
// that ends in UTC, is that day in every time zone.
export function formatDay(iso: string, withYear = false): string {
  const date = new Date(iso)
  if (Number.isNaN(date.getTime())) return iso
  const inUTC = !iso.includes("T")
  const year = inUTC ? date.getUTCFullYear() : date.getFullYear()
  return new Intl.DateTimeFormat(undefined, {
    month: "short",
    day: "numeric",
    year: withYear || year !== new Date().getFullYear() ? "numeric" : undefined,
    timeZone: inUTC ? "UTC" : undefined,
  }).format(date)
}

// formatAgo says how long before now a time was: "9 h ago".
export function formatAgo(iso: string, now: number = Date.now()): string {
  const at = Date.parse(iso)
  if (Number.isNaN(at)) return iso
  const minutes = Math.floor((now - at) / 60_000)
  if (minutes < 1) return "Just now"
  if (minutes < 60) return `${minutes} min ago`
  if (minutes < 60 * 24) return `${Math.floor(minutes / 60)} h ago`
  return `${Math.floor(minutes / (60 * 24))} d ago`
}
