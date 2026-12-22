import type { Change } from "@/api/types"
import { ChangeDialog, type ChangeDialogProps } from "@/components/change-dialog"
import { useChangeEnd } from "@/lib/change-output"
import type { Review, Reviews } from "@/lib/reviews"

function Followed({ id, onEnd }: { id: string; onEnd: (change: Change) => void }) {
  useChangeEnd(id, onEnd)
  return null
}

// ReviewDialog shows the change a page reviews and follows the ones it applied.
export function ReviewDialog<R extends Review>({ reviews, hostId, module, refusal }: { reviews: Reviews<R>; hostId?: string; module?: string } & Pick<ChangeDialogProps, "refusal">) {
  const { review, running, applied, ended, leave } = reviews
  return (
    <>
      {review !== null && (
        <ChangeDialog
          open
          onOpenChange={(open) => (open ? undefined : leave())}
          title={review.title}
          note={review.note}
          doing={review.doing}
          refusal={refusal}
          target={{ name: review.action, version: 1, hostId, module }}
          input={review.input}
          plan={review.plan}
          onApplied={(change) => applied(change, review)}
        />
      )}
      {running.map((a) => (
        <Followed key={a.id} id={a.id} onEnd={(change) => ended(change, a.review)} />
      ))}
    </>
  )
}
