// JournalEntry is one entry of services.journal.query and the
// services.journal-follow stream.
export interface JournalEntry {
  time: number // microseconds since the epoch
  priority: number | null
  unit?: string
  pid?: number
  message: string
  truncated?: boolean
}

export const MAX_LINES = 2000
// A follow starts with FIRST_LINES entries, the most a resumed one asks for
// are RESUME_LINES.
export const FIRST_LINES = 100
export const RESUME_LINES = 500

// JournalLine is an entry in view. gap says that entries before it may be
// missing.
export interface JournalLine extends JournalEntry {
  id: number
  gap?: boolean
}

function same(a: JournalEntry, b: JournalEntry): boolean {
  return a.time === b.time && a.message === b.message && a.unit === b.unit && a.pid === b.pid && a.priority === b.priority
}

// resume is what stays of held when a resumed follow, which gives the entries
// from the second of the last held one on, starts with first. Entries have no
// id and many share one time, so the resumed follow's take the place of the
// held ones. When it left older entries out, first follows a gap.
export function resume(held: JournalLine[], first: JournalEntry): { held: JournalLine[]; gap: boolean } {
  const at = held.findIndex((e) => same(e, first))
  if (at >= 0) return { held: held.slice(0, at), gap: false }
  const start = held[0]
  if (start === undefined) return { held: [], gap: false }
  // All of one time: first may stand before or after them, and in either case
  // the page says that lines may be missing.
  if (held.every((e) => e.time === first.time)) return { held: [], gap: true }
  // With later lines held too, one of start's time that is not held is one of
  // those before start.
  if (first.time <= start.time) return { held: [], gap: false }
  return { held, gap: true }
}

// reconnectDelay is the wait before the n-th reconnect of a dropped follow:
// 1 s, doubling to at most 30 s.
export function reconnectDelay(n: number): number {
  return Math.min(1000 * 2 ** n, 30_000)
}
