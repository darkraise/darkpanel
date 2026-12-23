import { useState } from "react"
import { useMutation } from "@tanstack/react-query"
import { ApiError, errorMessage, planAction } from "@/api/client"
import type { Plan } from "@/api/types"
import { focusFirstInvalid } from "./focus-invalid"

// useFormPlan plans a form's change itself, before ChangeDialog shows it, so a
// refused field shows its error beside it. fields are the inputs the form
// shows; refused holds their errors by name, and any other error under "".
export function useFormPlan({ action, hostId, fields, onPlanned }: { action: string; hostId?: string; fields: readonly string[]; onPlanned: (plan: Plan, input: Record<string, unknown>) => void }) {
  const [refused, setRefused] = useState<Record<string, string>>({})
  const plan = useMutation({ mutationFn: (input: Record<string, unknown>) => planAction(action, 1, input, hostId) })

  // submit plans input, or, when the form found a problem and gives none, moves
  // the focus to the first field with one.
  function submit(form: HTMLFormElement, input: Record<string, unknown> | null) {
    if (plan.isPending) return
    setRefused({})
    if (input === null) {
      focusFirstInvalid(form)
      return
    }
    plan.mutate(input, {
      onSuccess: (made) => onPlanned(made, input),
      onError: (err) => {
        // The caller closed the step-up dialog.
        if (err instanceof ApiError && err.code === "auth.step_up_required") return
        const next: Record<string, string> = {}
        for (const f of err instanceof ApiError ? err.fields : []) {
          // A refused item of a list shows at the list's field unless the form
          // has one for it, such as "hosts/0", and a setting inside a group at
          // its own.
          const name = fields.find((n) => f.path === `/${n}`) ?? f.path.split("/").find((p) => fields.includes(p))
          if (name !== undefined) next[name] ??= f.message
        }
        if (Object.keys(next).length === 0) next[""] = errorMessage(err)
        setRefused(next)
        focusFirstInvalid(form)
      },
    })
  }

  return { refused, busy: plan.isPending, submit, forget: () => setRefused({}) }
}
