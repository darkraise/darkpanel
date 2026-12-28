import { useState, type ReactNode } from "react"
import { useNavigate } from "react-router"
import { useQueryClient, type QueryKey } from "@tanstack/react-query"
import { toast } from "darkraise-ui/components/sonner"
import { changeError, changeInProgress, changeQueryKey } from "@/api/client"
import type { Change, Plan } from "@/api/types"
import { refetchAfter } from "./change-end"
import type { Failure } from "./change-failure"

// Review is a change a page shows in ChangeDialog, and what it says of it.
export interface Review {
  action: string
  title: string
  input: Record<string, unknown>
  done: string
  note?: ReactNode
  // What the dialog says while the change runs.
  doing?: string
  // The plan a form made already. Once a guard is overridden, input is planned in
  // its place.
  plan?: Plan
  // What follows once the change went through, such as the next step of a flow:
  // called in place of the toast, unless the dialog was closed before.
  next?: (change: Change) => void
}

export interface ReviewsOptions<R> {
  // The reads a change makes stale.
  queryKey: QueryKey
  // Called when the dialog closes on a change that went through or still runs:
  // the form that asked for it is done.
  onLeave: () => void
  // Answers true for a completed change whose end the page tells itself, such as in
  // a dialog of its own; any other one is told in a toast.
  onCompleted?: (id: string, review: R) => boolean
  // Called when a change has ended, whatever came of it.
  onEnded?: (review: R) => void
  // What to expect of a change whose dialog closes while it runs.
  later?: (review: R) => string | undefined
  // What a toast says of one that failed after that, unless it is nothing: words in
  // place of the first line of the error's own.
  explain?: (failure: Failure) => ReactNode
}

// useReviews holds the change a page reviews and follows each one it applied
// until it ends, also after its dialog was closed. ReviewDialog renders it.
export function useReviews<R extends Review>({ queryKey, onLeave, onCompleted, onEnded, later, explain }: ReviewsOptions<R>) {
  const client = useQueryClient()
  const navigate = useNavigate()
  const [review, setReview] = useState<R | null>(null)
  // The change the open dialog applied, and all that still run. One that ended within its
  // apply has its output in the answer to that alone.
  const [shown, setShown] = useState<string | null>(null)
  const [running, setRunning] = useState<{ id: string; review: R; output: unknown }[]>([])

  function close() {
    setReview(null)
    setShown(null)
  }

  function applied(change: Change, of: R) {
    setShown(change.id)
    setRunning((all) => [...all, { id: change.id, review: of, output: change.output }])
  }

  function ended(change: Change, of: R) {
    setRunning((all) => all.filter((a) => a.id !== change.id))
    refetchAfter(client, change, [queryKey])
    onEnded?.(of)
    const failure = changeError(change)
    if (failure !== null) {
      if (shown === change.id) return
      toast.error(`Failed: ${of.title}`, {
        description: explain?.({ code: "", message: failure, ...change.error, fields: [], hostId: change.hostId, changeId: change.id, state: change.state }) ?? failure.split("\n", 1)[0],
        action: { label: "View change", onClick: () => void navigate(`/changes/${encodeURIComponent(change.id)}`) },
        // Nothing else on the page says it.
        duration: Infinity,
        closeButton: true,
      })
      return
    }
    if (change.state !== "completed") return
    if (of.next !== undefined && shown === change.id) {
      close()
      of.next(change)
      return
    }
    if (onCompleted?.(change.id, of) !== true) {
      toast.success(of.done)
      return
    }
    if (shown === change.id) {
      close()
      onLeave()
    }
  }

  // leave closes the dialog. The form behind it comes back unless its change
  // went through or still runs.
  function leave() {
    const change = shown === null ? undefined : client.getQueryData<Change>(changeQueryKey(shown))
    if (shown !== null && (change === undefined || changeError(change) === null)) {
      onLeave()
      if (review !== null && (change === undefined || changeInProgress(change))) toast(`Still running: ${review.title}`, { description: later?.(review) })
    }
    close()
  }

  return { review, running, open: setReview, applied, ended, leave }
}

export type Reviews<R extends Review> = ReturnType<typeof useReviews<R>>
