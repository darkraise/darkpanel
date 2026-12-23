import { formatDay, formatDuration } from "@/lib/format"

// StripDay is how many seconds of a day in UTC were in each state.
export interface StripDay {
  day: string
  up: number
  down: number
  unmeasured: number
  paused: number
}

type Kind = "up" | "down" | "unmeasured" | "paused"

// Each kind has a height of its own beside its colour. A day with downtime is
// split: its red part stands on what is left of the green one.
const BAR: Record<Exclude<Kind, "down">, string> = {
  up: "h-full bg-(--color-success-solid)",
  unmeasured: "h-1/2 bg-(--color-warning-solid)",
  paused: "h-1 bg-muted-foreground",
}
const WORDS: Record<Kind, string> = { up: "up", down: "with downtime", unmeasured: "not measured", paused: "paused" }

function kindOf({ up, down, unmeasured, paused }: StripDay): Kind {
  if (down > 0) return "down"
  if (up >= Math.max(unmeasured, paused)) return "up"
  return unmeasured >= paused ? "unmeasured" : "paused"
}

// A minute of downtime would not be seen at its true height.
const redPart = ({ up, down }: StripDay) => Math.max(25, (100 * down) / (up + down))

// DayStrip draws a bar for each day, the oldest first. Its name counts the days
// of each kind.
export function DayStrip({ days, label }: { days: StripDay[]; label: string }) {
  const kinds = days.map(kindOf)
  const counts = (Object.keys(WORDS) as Kind[]).map((k) => [WORDS[k], kinds.filter((of) => of === k).length] as const).filter(([, n]) => n > 0)
  return (
    <div role="img" aria-label={`${label}: ${counts.map(([words, n]) => `${n} ${words}`).join(", ")}`} className="flex h-8 items-end gap-px">
      {days.map((d, i) => {
        const kind = kinds[i]!
        return (
          <div key={d.day} data-day={kind} title={`${formatDay(d.day)}: ${kind === "down" ? `down ${formatDuration(d.down)}` : WORDS[kind]}`} className="flex h-full min-w-px max-w-3 flex-1 flex-col justify-end gap-0.5">
            {kind === "down" ? (
              <>
                <div className="rounded-xs bg-(--color-destructive-solid)" style={{ height: `${redPart(d)}%` }} />
                {d.up > 0 && <div className="flex-1 rounded-xs bg-(--color-success-solid)" />}
              </>
            ) : (
              <div className={`rounded-xs ${BAR[kind]}`} />
            )}
          </div>
        )
      })}
    </div>
  )
}
