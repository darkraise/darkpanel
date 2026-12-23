import { ReviewDialog } from "@/components/review-dialog"
import type { useAsk } from "./ask"
import { MonitorForm } from "./monitor-form"
import { PauseDialog } from "./pause-dialog"
import { SuggestDialog } from "./suggest-dialog"
import type { MonitorList } from "./types"

export interface MonitorDialogsProps {
  asked: ReturnType<typeof useAsk>
  // What there is already, where the page knows it.
  list?: MonitorList
}

// MonitorDialogs shows what useAsk holds. A form stays, as it was filled in, behind
// the review of its change.
export function MonitorDialogs({ asked: { ask, form, close, reviews }, list }: MonitorDialogsProps) {
  const frame = { hidden: reviews.review !== null, onCancel: close, onReview: reviews.open }
  return (
    <>
      {form?.kind === "add" && <MonitorForm {...frame} />}
      {form?.kind === "edit" && <MonitorForm monitor={form.monitor} {...frame} />}
      {form?.kind === "pause" && <PauseDialog monitors={form.monitors} {...frame} />}
      {form?.kind === "suggest" && <SuggestDialog list={list} onAdd={() => ask({ kind: "add" })} {...frame} />}
      <ReviewDialog reviews={reviews} />
    </>
  )
}
