import { useQuery } from "@tanstack/react-query"
import { ApiError, changeError, errorMessage, getChange, listSteps } from "@/api/client"
import type { Change, ChangeError, FieldError } from "@/api/types"

// Failure is what is known of a refused plan or apply, or of a failed change.
export interface Failure {
  code: string
  message: string
  // The code that led to a change that needs repair; code says only that it does.
  cause?: string
  fields: FieldError[]
}

export function failureOf(err: unknown): Failure {
  return err instanceof ApiError ? { code: err.code, message: err.message, fields: err.fields } : { code: "", message: errorMessage(err), fields: [] }
}

// endError is the error a change ended with. A composite's own says which step
// failed, in the engine's words; the reason is in that step's own change, when it
// came to one. An internal error gives none: its words are in the log only.
export async function endError(change: Change): Promise<ChangeError | null> {
  if (change.class !== "composite") return change.error
  // An undo on the way back that got stuck gives an earlier step an error too, and
  // that is where the composite ended.
  const step = (await listSteps(change.id)).find((s) => s.error !== null)
  const own = step === undefined || step.childChangeId === "" ? null : (await getChange(step.childChangeId)).error
  return own === null || (own.cause ?? own.code) === "internal" ? change.error : own
}

// useChangeFailure is what a change failed with, null when it did not, and
// undefined while a composite's reason is read.
export function useChangeFailure(change: Change): Failure | null | undefined {
  const message = changeError(change)
  const composite = message !== null && change.class === "composite"
  const end = useQuery({
    queryKey: ["composite-failure", change.id, change.error?.message],
    queryFn: () => endError(change),
    enabled: composite,
    retry: false,
  })
  if (message === null) return null
  if (composite && end.isPending) return undefined
  return { code: "", message, ...(end.data ?? change.error), fields: [] }
}
