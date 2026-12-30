// The share of value in max as a whole percentage, clamped to 0-100; a zero
// limit is 0%.
export function percent(value: number, max: number): number {
  if (max <= 0) return 0
  return Math.round(Math.min(100, Math.max(0, (value / max) * 100)))
}

// From here on a limit is near: the share above which the rule that every installation
// starts with calls a disk almost full.
const NEARLY_FULL = 90

export const nearlyFull = (pct: number) => pct > NEARLY_FULL

export function figureLabel(label: string, value: number, max: number, unit?: string, pct = percent(value, max), full = nearlyFull(pct)): string {
  return `${label}: ${value} of ${max}${unit ? ` ${unit}` : ""} (${pct}%${full ? ", almost full" : ""})`
}

export interface Amount {
  value: number
  max: number
  unit: string
  pct: number
}

// amount is used of total bytes as a gauge shows it: in GiB, or in MiB when
// the total is less than one, with the share worked out before the rounding.
export function amount(used: number, total: number): Amount {
  const small = total < 2 ** 30
  const round = (bytes: number) => (small ? Math.round(bytes / 2 ** 20) : Math.round((bytes / 2 ** 30) * 10) / 10)
  return { value: round(used), max: round(total), unit: small ? "MiB" : "GiB", pct: percent(used, total) }
}

// swapAmount is the swap in use. The kernel leaves pages there that nobody asks for
// again, so a full swap is a sign of trouble only while memory is short too.
export function swapAmount({ swap, memory }: { swap: { totalBytes: number; freeBytes: number }; memory: { totalBytes: number; availableBytes: number } }): Amount & { full: boolean } {
  const used = amount(swap.totalBytes - swap.freeBytes, swap.totalBytes)
  return { ...used, full: nearlyFull(used.pct) && nearlyFull(percent(memory.totalBytes - memory.availableBytes, memory.totalBytes)) }
}
