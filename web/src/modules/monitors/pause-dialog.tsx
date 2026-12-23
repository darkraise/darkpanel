import { useState } from "react"
import { Label } from "darkraise-ui/components/label"
import { RadioGroup, RadioGroupItem } from "darkraise-ui/components/radio-group"
import { FormDialog } from "@/components/form-dialog"
import type { Review } from "@/lib/reviews"
import { pauseOf } from "./ask"
import type { Monitor } from "./types"

const LENGTHS: [minutes: number, label: string][] = [
  [0, "Until I resume it"],
  [60, "1 hour"],
  [4 * 60, "4 hours"],
  [24 * 60, "1 day"],
  [7 * 24 * 60, "7 days"],
]

export interface PauseDialogProps {
  monitors: Monitor[]
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: Review) => void
}

// PauseDialog asks for how long; the plan then names the monitors.
export function PauseDialog({ monitors, hidden, onCancel, onReview }: PauseDialogProps) {
  const [minutes, setMinutes] = useState(0)
  const review = pauseOf(monitors, minutes)
  return (
    <FormDialog title={review.title} description="No checks and no alerts meanwhile." hidden={hidden} onCancel={onCancel} onSubmit={() => onReview(review)}>
      <RadioGroup value={String(minutes)} onValueChange={(v) => setMinutes(Number(v))} aria-label="How long">
        {LENGTHS.map(([n, label]) => (
          <div key={n} className="flex items-center gap-2">
            <RadioGroupItem id={`pause-${n}`} value={String(n)} />
            <Label htmlFor={`pause-${n}`}>{label}</Label>
          </div>
        ))}
      </RadioGroup>
    </FormDialog>
  )
}
