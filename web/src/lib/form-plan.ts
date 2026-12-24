import { useState } from "react"
import { useMutation } from "@tanstack/react-query"
import { ApiError, errorMessage, fieldReasons, planAction } from "@/api/client"
import type { FieldError, Plan } from "@/api/types"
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

// refusedFields are the messages of an error by the form's field, those of a
// list's items also by their place, such as "hosts/2", or by that alone when the
// form has a field for it, and under "" what the form has no field for: the
// error's own text when it names none of the fields.
export function refusedFields(err: unknown, fields: readonly string[]): Record<string, string> {
  const found: Record<string, string> = {}
  const elsewhere: FieldError[] = []
  for (const f of err instanceof ApiError ? err.fields : []) {
    const own = fields.find((n) => f.path === `/${n}`)
    if (own !== undefined) {
      found[own] ??= f.message
      continue
    }
    // A setting inside a group shows at its own field.
    const parts = f.path.split("/")
    const at = parts.findIndex((p) => fields.includes(p))
    if (at === -1) {
      elsewhere.push(f)
      continue
    }
    const name = parts[at]!
    found[name] ??= f.message
    const item = parts[at + 1] ?? ""
    if (/^\d+$/.test(item)) found[`${name}/${item}`] ??= f.message
  }
  if (Object.keys(found).length === 0) found[""] = errorMessage(err)
  else if (elsewhere.length > 0) found[""] = fieldReasons(elsewhere)
  return found
}

// useFormPlan plans a form's change itself, before ChangeDialog shows it, so a
// refused field shows its error beside it. refused holds the errors as
// refusedFields does.
export function useFormPlan({ action, hostId, fields, onPlanned, explain }: FormPlanOptions) {
  const [refused, setRefused] = useState<Record<string, string>>({})
  const plan = useMutation({
    mutationFn: ({ input, stop }: { input: Record<string, unknown>; stop: AbortController }) => planAction(action, 1, input, hostId, stop.signal),
  })

  // submit plans input, or, when the form found a problem and gives none, moves
  // the focus to the first field with one.
  function submit(form: HTMLFormElement, input: Record<string, unknown> | null) {
    if (plan.isPending) return
    setRefused({})
    if (input === null) {
      focusFirstInvalid(form)
      return
    }
    plan.mutate({ input, stop: new AbortController() }, {
      onSuccess: (made) => onPlanned(made, input),
      onError: (err) => {
        // The caller closed the step-up dialog.
        if (err instanceof ApiError && err.code === "auth.step_up_required") return
        setRefused(refusedFields(explain === undefined ? err : explain(err), fields))
        focusFirstInvalid(form)
      },
    })
  }

  // forget is for whatever makes it another question than the one that was asked:
  // what was refused, or is still being planned, does not hold for this one. The
  // request is stopped, or it could still ask for a code that nobody waits for.
  function forget() {
    plan.variables?.stop.abort()
    plan.reset()
    setRefused({})
  }

  return { refused, busy: plan.isPending, submit, forget }
}
