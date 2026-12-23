import { useState } from "react"
import { ApiError } from "@/api/client"
import { FormDialog } from "@/components/form-frame"
import { useFormPlan } from "@/lib/form-plan"
import type { Review } from "@/lib/reviews"
import { AcceptFields } from "./accept-fields"
import { asTyped, draftProblems, isAccepted, type AcceptDraft } from "./baseline"
import type { Finding } from "./types"

const ACCEPT = "baseline.finding.accept"
const TITLE = "Accept this finding"

export interface AcceptDialogProps {
  hostId: string
  // The id of its check.
  check: string
  // As it was when the form opened: nobody accepts what he has not seen.
  finding: Finding
  // Hidden while its change is reviewed.
  hidden: boolean
  // Called when the finding is another by now.
  onChanged: () => void
  onCancel: () => void
  onReview: (review: Review) => void
}

// AcceptDialog asks why a finding is accepted and until when.
export function AcceptDialog({ hostId, check, finding, hidden, onChanged, onCancel, onReview }: AcceptDialogProps) {
  const [draft, setDraft] = useState<AcceptDraft>(() => {
    const { reason, until } = isAccepted(finding) ? finding.acceptance! : { reason: "", until: "" }
    return { reason, until }
  })
  const [sent, setSent] = useState(false)
  const plan = useFormPlan({
    action: ACCEPT,
    fields: ["reason", "until"],
    onPlanned: (made, input) => onReview({ action: ACCEPT, title: TITLE, input, done: "Finding accepted", plan: made }),
    explain: (err) => {
      if (err instanceof ApiError && err.code === "baseline.finding_changed") onChanged()
      return err
    },
  })

  function send(form: HTMLFormElement) {
    const typed = asTyped(draft, form)
    setDraft(typed)
    setSent(true)
    const { object, fingerprint, severity } = finding
    const sound = Object.keys(draftProblems(typed)).length === 0
    plan.submit(form, sound ? { hostId, check, object, reason: typed.reason, until: typed.until, fingerprint, severity } : null)
  }

  const errors = { ...plan.refused, ...(sent ? draftProblems(draft) : {}) }
  return (
    <FormDialog title={TITLE} description={finding.title} hidden={hidden} busy={plan.busy} refused={plan.refused[""]} onCancel={onCancel} onSubmit={send}>
      <AcceptFields
        finding={finding}
        draft={draft}
        errors={errors}
        onChange={(next) => {
          setDraft(next)
          plan.forget()
        }}
      />
    </FormDialog>
  )
}
