import { useState, type ReactNode } from "react"
import { Button } from "darkraise-ui/components/button"
import { FormDialog, TextField } from "@/components/form-dialog"
import { useFormPlan } from "@/lib/form-plan"
import type { Review } from "@/lib/reviews"
import { windowErrors } from "@/lib/update-window"

export interface UpdateWindowFormProps {
  hostId: string
  // The action that sets the window, and the input that says of what.
  action: string
  target: Record<string, unknown>
  name: string
  // The window now, both empty when off.
  start: string
  end: string
  description: string
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: Review) => void
  children?: ReactNode
}

// UpdateWindowForm sets the daily window in which something's images are
// updated, or turns it off.
export function UpdateWindowForm({ hostId, action, target, name, start: startNow, end: endNow, description, hidden, onCancel, onReview, children }: UpdateWindowFormProps) {
  const [start, setStart] = useState(startNow)
  const [end, setEnd] = useState(endNow)
  const [submitted, setSubmitted] = useState(false)
  const title = `Automatic updates for ${name}`
  const plan = useFormPlan({
    action,
    hostId,
    fields: ["start", "end"],
    onPlanned: (made, input) => onReview({ action, title, input, done: `${title} ${input.start === undefined ? "are off" : "saved"}`, plan: made }),
  })
  const problems = windowErrors(start, end)
  // A half typed time is no mistake yet.
  const error = (field: "start" | "end", value: string) => (submitted || value.length >= 5 ? problems[field] : undefined) ?? plan.refused[field]
  const set = (change: () => void) => {
    change()
    plan.forget()
  }
  return (
    <FormDialog
      title={title}
      description={description}
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      other={
        startNow === "" ? undefined : (
          <Button type="button" variant="outline" aria-disabled={plan.busy} onClick={(e) => plan.submit(e.currentTarget.form!, target)}>
            Turn off
          </Button>
        )
      }
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, problems.start === undefined && problems.end === undefined ? { ...target, start, end } : null)
      }}
    >
      <div className="grid grid-cols-2 gap-3">
        <TextField id="update-window-start" label="From" value={start} error={error("start", start)} onChange={(v) => set(() => setStart(v))} />
        <TextField id="update-window-end" label="To" value={end} error={error("end", end)} onChange={(v) => set(() => setEnd(v))} />
      </div>
      {children}
    </FormDialog>
  )
}
