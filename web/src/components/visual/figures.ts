// The share of value in max as a whole percentage, clamped to 0-100; a zero
// limit is 0%.
export function percent(value: number, max: number): number {
  if (max <= 0) return 0
  return Math.round(Math.min(100, Math.max(0, (value / max) * 100)))
}

export function figureLabel(label: string, value: number, max: number, unit?: string, pct = percent(value, max)): string {
  return `${label}: ${value} of ${max}${unit ? ` ${unit}` : ""} (${pct}%)`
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
