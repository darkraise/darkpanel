import { TriangleAlert } from "lucide-react"
import { figureLabel, nearlyFull, percent } from "./figures"

const SEGMENTS = 10

// A bar whose total is an aim and no limit, such as the hosts that are done, is progress.
export function UsageBar({ used, total, label, unit, pct = percent(used, total), progress = false }: { used: number; total: number; label: string; unit?: string; pct?: number; progress?: boolean }) {
  const full = !progress && nearlyFull(pct)
  return (
    <div role="img" aria-label={figureLabel(label, used, total, unit, pct, full)} className="flex min-w-0 flex-col gap-1">
      <div className="flex items-baseline justify-between gap-2 text-sm">
        <span className="text-muted-foreground truncate">{label}</span>
        <span className="flex shrink-0 items-center gap-1 font-mono tabular-nums">
          {full && <TriangleAlert className="size-3.5 text-warning-text" />}
          {`${used} / ${total}${unit ? ` ${unit}` : ""}`}
        </span>
      </div>
      <div className="flex gap-0.5" aria-hidden>
        {Array.from({ length: SEGMENTS }, (_, i) => {
          const fill = Math.min(100, Math.max(0, (pct - i * (100 / SEGMENTS)) * SEGMENTS))
          return (
            <div key={i} className="bg-border h-2 flex-1 overflow-hidden rounded-sm">
              <div className={`h-full ${full ? "bg-warning-solid" : "bg-primary"}`} style={{ width: `${fill}%` }} />
            </div>
          )
        })}
      </div>
    </div>
  )
}
