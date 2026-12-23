import { useEffect, useRef } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { ApiError } from "@/api/client"
import { PolicyEditor } from "@/components/policy-editor"
import { SectionHeader } from "@/components/visual/section-header"
import { formatClock, formatDay } from "@/lib/format"
import { useFormPlan } from "@/lib/form-plan"
import { draftOf, useDraft } from "@/lib/policy-draft"
import { FALLBACK_FOCUS, useFocusFallback } from "@/lib/return-focus"
import { askStanding, usePolicy, useServerReviews, useStanding } from "./headscale"
import { policyReach } from "./manage"
import { ListState, ReviewServer, type OfServer } from "./parts"

const SET = "headscale.policy.set"

// PolicyPage edits the access policy of a server as text.
export function PolicyPage({ server, live }: OfServer) {
  const { hostId, domain } = server
  const client = useQueryClient()
  const policy = usePolicy(hostId, live)
  const standing = useStanding(hostId, live)
  const stored = policy.data
  const editor = useRef<HTMLDivElement>(null)
  const [kept, setDraft] = useDraft(hostId)
  // It is stored, or nothing was changed.
  const done = kept !== null && kept.text === stored?.text
  useEffect(() => {
    if (done) setDraft(null)
  }, [done, setDraft])
  const draft = done ? null : kept
  const reviews = useServerReviews(() => undefined)
  useFocusFallback(reviews.review !== null)
  const plan = useFormPlan({
    action: SET,
    hostId,
    fields: ["text"],
    explain: (err) => {
      // The page says it in its own words once it has the other text.
      if (err instanceof ApiError && err.code === "headscale.policy_changed") void policy.refetch()
      return err
    },
    onPlanned: async (made, input) => {
      // A policy can take an hour to type, and other hosts come through the network meanwhile.
      const note = policyReach(await askStanding(client, hostId))
      // Whoever typed on until they had answered is not done.
      if (draftOf(client, hostId)?.text !== input.text) return
      reviews.open({ hostId, agent: true, action: SET, title: `Change the policy of ${domain}`, input, plan: made, note, done: "The policy is saved" })
    },
  })
  const changed = draft !== null && stored !== undefined && draft.base !== stored.hash

  function review(base: string, text: string) {
    setDraft({ base, text })
    plan.submit(editor.current!.querySelector("form")!, { base, text })
  }

  return (
    <section aria-label="Policy" className="flex min-w-0 flex-col gap-4">
      {/* It takes the focus when a change has disabled the button that asked for it. */}
      <div tabIndex={-1} className="outline-none" {...{ [FALLBACK_FOCUS]: "" }}>
        <SectionHeader title="Policy" />
      </div>
      <ListState what="the policy" read={policy} live={live} />
      {stored !== undefined && (
        <div ref={editor}>
          <PolicyEditor
            label="Access policy (HuJSON)"
            hint="Comments are kept. Review checks it on the server first."
            saved={`Saved ${formatDay(stored.updatedAt, true)}, ${formatClock(stored.updatedAt)}`}
            text={stored.text}
            draft={draft?.text ?? null}
            onEdit={(text) => {
              setDraft(text === null ? null : { base: draft?.base ?? stored.hash, text })
              plan.forget()
            }}
            busy={plan.busy || (draft !== null && standing.isFetching)}
            disabled={!live}
            refused={changed ? undefined : (plan.refused.text ?? plan.refused[""])}
            changedElsewhere={changed ? "The policy changed since you opened it." : undefined}
            onCompare={(text) => review(stored.hash, text)}
            onReview={(text) => review(draft?.base ?? stored.hash, text)}
          />
        </div>
      )}
      <ReviewServer reviews={reviews} />
    </section>
  )
}
