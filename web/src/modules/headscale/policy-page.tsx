import { useRef, useState } from "react"
import { ApiError } from "@/api/client"
import { PolicyEditor } from "@/components/policy-editor"
import { SectionHeader } from "@/components/visual/section-header"
import { formatClock, formatDay } from "@/lib/format"
import { useFormPlan } from "@/lib/form-plan"
import { FALLBACK_FOCUS, useFocusFallback } from "@/lib/return-focus"
import { usePolicy, useServerReviews, useStanding } from "./headscale"
import { linked } from "./manage"
import { ListState, ReviewServer, type OfServer } from "./parts"

const SET = "headscale.policy.set"

const listed = (names: string[]) => [names.slice(0, -1).join(", "), names[names.length - 1]].filter((part) => part !== "").join(" and ")

// reachNote says which hosts a policy may cut off for good, or nothing.
function reachNote({ data, isError }: ReturnType<typeof useStanding>): string | undefined {
  if (isError) return "Could not tell which hosts Darkpanel reaches through this network."
  const hosts = linked(data?.hosts ?? []).map((h) => h.name)
  if (hosts.length === 0) return undefined
  return `Darkpanel last reached ${listed(hosts)} through this network. A policy that blocks ${hosts.length === 1 ? "it can only be undone on that host" : "them can only be undone on those hosts"}.`
}

// PolicyPage edits the access policy of a server as text.
export function PolicyPage({ server, live }: OfServer) {
  const { hostId, domain } = server
  const policy = usePolicy(hostId, live)
  const standing = useStanding(hostId, live)
  const stored = policy.data
  const editor = useRef<HTMLDivElement>(null)
  // What is typed, and the hash of the text that it started from.
  const [draft, setDraft] = useState<{ base: string; text: string } | null>(null)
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
    onPlanned: (made, input) => reviews.open({ hostId, agent: true, action: SET, title: `Change the policy of ${domain}`, input, plan: made, note: reachNote(standing), done: "The policy is saved" }),
  })
  // It is stored, or nothing was changed.
  if (draft !== null && draft.text === stored?.text) setDraft(null)
  const changed = draft !== null && stored !== undefined && draft.base !== stored.hash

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
            disabled={!live || changed}
            refused={changed ? undefined : (plan.refused.text ?? plan.refused[""])}
            changedElsewhere={changed ? "The policy changed since you opened it." : undefined}
            onLoad={() => {
              setDraft(null)
              plan.forget()
            }}
            onReview={(text) => plan.submit(editor.current!.querySelector("form")!, { base: draft?.base ?? stored.hash, text })}
          />
        </div>
      )}
      <ReviewServer reviews={reviews} />
    </section>
  )
}
