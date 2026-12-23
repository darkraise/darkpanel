import type { ReactNode } from "react"
import type { Change } from "@/api/types"
import { ChangeDialog, type ChangeDialogProps } from "@/components/change-dialog"
import { isBlank } from "@/lib/blank"
import { useChangeEnd } from "@/lib/change-output"
import type { Review, Reviews } from "@/lib/reviews"

function Followed({ id, onEnd }: { id: string; onEnd: (change: Change) => void }) {
  useChangeEnd(id, onEnd)
  return null
}

export interface ReviewDialogProps<R extends Review> extends Pick<ChangeDialogProps, "refusal"> {
  reviews: Reviews<R>
  hostId?: string
  module?: string
  // What the page learns while the dialog is open, under the review's own note.
  note?: ReactNode
}

// ReviewDialog shows the change a page reviews and follows the ones it applied.
export function ReviewDialog<R extends Review>({ reviews, hostId, module, note, refusal }: ReviewDialogProps<R>) {
  const { review, running, applied, ended, leave } = reviews
  const notes = isBlank(note) ? (
    review?.note
  ) : (
    <div className="flex flex-col gap-2">
      {!isBlank(review?.note) && <div>{review?.note}</div>}
      {note}
    </div>
  )
  return (
    <>
      {review !== null && (
        <ChangeDialog
          open
          onOpenChange={(open) => (open ? undefined : leave())}
          title={review.title}
          note={notes}
          doing={review.doing}
          refusal={refusal}
          target={{ name: review.action, version: 1, hostId, module }}
          input={review.input}
          plan={review.plan}
          onApplied={(change) => applied(change, review)}
        />
      )}
      {running.map((a) => (
        <Followed key={a.id} id={a.id} onEnd={(change) => ended({ ...change, output: change.output ?? a.output }, a.review)} />
      ))}
    </>
  )
}
