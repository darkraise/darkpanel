import { useState } from "react"
import { useMutation } from "@tanstack/react-query"
import { ApiError, errorMessage, planAction } from "@/api/client"
import type { Plan } from "@/api/types"
import { focusFirstInvalid } from "./focus-invalid"

export interface FormPlanOptions {
  action: string
  hostId?: string
  // The inputs the form shows.
  fields: readonly string[]
  onPlanned: (plan: Plan, input: Record<string, unknown>) => void
  // Answers what is told of an error: an ApiError in words of the page's own, or
  // the error as it came.
  explain?: (err: unknown) => unknown
}

// useFormPlan plans a form's change itself, before ChangeDialog shows it, so a
// refused field shows its error beside it. refused holds the errors by field,
// those of a list's items also by their place, such as "hosts/2", and any other
// error under "".
export function useFormPlan({ action, hostId, fields, onPlanned, explain }: FormPlanOptions) {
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
        const told = explain === undefined ? err : explain(err)
        const next: Record<string, string> = {}
        for (const f of told instanceof ApiError ? told.fields : []) {
          // A refused item of a list shows at the list's field too, unless the
          // form has a field for it, such as "hosts/0", and a setting inside a
          // group at its own.
          const own = fields.find((n) => f.path === `/${n}`)
          if (own !== undefined) {
            next[own] ??= f.message
            continue
          }
          const parts = f.path.split("/")
          const at = parts.findIndex((p) => fields.includes(p))
          if (at === -1) continue
          const name = parts[at]!
          next[name] ??= f.message
          const item = parts[at + 1] ?? ""
          if (/^\d+$/.test(item)) next[`${name}/${item}`] ??= f.message
        }
        if (Object.keys(next).length === 0) next[""] = errorMessage(told)
        setRefused(next)
        focusFirstInvalid(form)
      },
    })
  }

  return { refused, busy: plan.isPending, submit, forget: () => setRefused({}) }
}
