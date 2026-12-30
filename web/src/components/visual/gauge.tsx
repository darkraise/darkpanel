import { TriangleAlert } from "lucide-react"
import { figureLabel, nearlyFull, percent } from "./figures"

const R = 40
const ARC = 2 * Math.PI * R * 0.75

// The label is shown unless titled says that what stands around the gauge names it already.
// full says whether to warn, where the share alone does not tell.
export function Gauge({ value, max, label, unit, titled, pct = percent(value, max), full = nearlyFull(pct) }: { value: number; max: number; label: string; unit?: string; titled?: boolean; pct?: number; full?: boolean }) {
  return (
    <div role="img" aria-label={figureLabel(label, value, max, unit, pct, full)} className="flex flex-col items-center gap-1">
      <div className="relative size-24">
        <svg viewBox="0 0 100 100" className="size-full rotate-[135deg]" aria-hidden>
          <circle cx="50" cy="50" r={R} fill="none" strokeWidth="10" strokeLinecap="round" strokeDasharray={`${ARC} 1000`} className="stroke-border" />
          <circle
            cx="50"
            cy="50"
            r={R}
            fill="none"
            strokeWidth="10"
            strokeLinecap="round"
            strokeDasharray={`${(ARC * pct) / 100} 1000`}
            className={pct === 0 ? "hidden" : full ? "stroke-warning-solid" : "stroke-primary"}
          />
        </svg>
        <span className="absolute inset-0 flex items-center justify-center font-mono text-lg font-semibold tabular-nums">{pct}%</span>
      </div>
      {!titled && <span className="text-muted-foreground text-sm">{label}</span>}
      <span className="flex items-center gap-1 font-mono text-xs tabular-nums">
        {full && <TriangleAlert className="size-3.5 text-warning-text" />}
        {`${value} / ${max}${unit ? ` ${unit}` : ""}`}
      </span>
    </div>
  )
}
