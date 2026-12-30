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
  // Where it happened, for a change: a composite's own may name no host.
  hostId?: string | null
  // The change that failed and the state that it ended in; a refused plan or apply has
  // neither.
  changeId?: string
  state?: string
}

export function failureOf(err: unknown): Failure {
  const message = errorMessage(err)
  return err instanceof ApiError ? { code: err.code, message, fields: err.fields } : { code: "", message, fields: [] }
}

// stepReason is what a step's error says without the engine's account of it, such as
// "step attach (backups.repo.attach/v1 on host h1): child c2 is failed: docker.in_use: ",
// which names the step by ids that say nothing beside its name.
export function stepReason(message: string): string {
  return /^step \S+ \([^()]+\): (?:child \S+ is \w+: )?[a-z_]+(?:\.[a-z_]+)*: (?:[a-z_]+(?:\.[a-z_]+)+: )?(.+)$/s.exec(message)?.[1] ?? message
}

// endOf is the change that says why change ended with an error. A composite's own
// error says which step failed, in the engine's words; the reason is in that step's
// own change, when it came to one. An internal error gives none: its words are in
// the log only.
async function endOf(change: Change): Promise<Change> {
  if (change.class !== "composite") return change
  // An undo on the way back that got stuck gives an earlier step an error too, and
  // that is where the composite ended.
  const step = (await listSteps(change.id)).find((s) => s.error !== null)
  if (step === undefined || step.childChangeId === "") return change
  const own = await getChange(step.childChangeId)
  return own.error === null || (own.error.cause ?? own.error.code) === "internal" ? change : own
}

export const endError = async (change: Change): Promise<ChangeError | null> => (await endOf(change)).error

// useChangeFailure is what a change failed with, null when it did not, and
// undefined while a composite's reason is read.
export function useChangeFailure(change: Change): Failure | null | undefined {
  const message = changeError(change)
  const composite = message !== null && change.class === "composite"
  const end = useQuery({
    queryKey: ["composite-failure", change.id, change.error?.message],
    queryFn: () => endOf(change),
    enabled: composite,
    retry: false,
  })
  if (message === null) return null
  if (composite && end.isPending) return undefined
  const { error, hostId } = end.data ?? change
  return { code: "", message, ...error, fields: [], hostId, changeId: change.id, state: change.state }
}
