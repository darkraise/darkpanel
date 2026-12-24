import { useEffect, useState } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Card, CardContent, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { Spinner } from "darkraise-ui/components/spinner"
import { ApiError, errorMessage, readAction } from "@/api/client"
import type { Change } from "@/api/types"
import { NotConnected } from "@/components/not-connected"
import { PolicyEditor } from "@/components/policy-editor"
import { useDraft } from "@/lib/policy-draft"
import { TailnetChange } from "./tailnet-change"
import { TAILNET_ACTION_VERSION, tailnetKey, type TailnetPolicy } from "./types"

export function PolicyPage() {
  const client = useQueryClient()
  const query = useQuery({
    queryKey: tailnetKey("policy"),
    queryFn: () => readAction<TailnetPolicy>("tailnet.policy.get", TAILNET_ACTION_VERSION),
  })
  const stored = query.data
  const [kept, setDraft] = useDraft("tailnet")
  const [pending, setPending] = useState<string | null>(null)
  // It is stored, or nothing was changed.
  const done = kept !== null && kept.text === stored?.text
  useEffect(() => {
    if (done) setDraft(null)
  }, [done, setDraft])
  const draft = done ? null : kept

  // What was applied is what Tailscale holds now, so it is no draft any more, nor
  // somebody else's change.
  function applied(change: Change) {
    const etag = (change.output as { etag?: unknown } | null)?.etag
    if (change.state === "completed" && pending !== null && typeof etag === "string") {
      client.setQueryData<TailnetPolicy>(tailnetKey("policy"), { text: pending, etag })
    }
  }

  if (query.isPending) return <Spinner aria-label="Loading the policy" />
  const failure =
    query.error instanceof ApiError && query.error.code === "cloud.not_connected" ? (
      <NotConnected account="tailnet" to="/tailnet" />
    ) : query.isError ? (
      <Alert variant="destructive" role="alert">
        <AlertDescription>{errorMessage(query.error)}</AlertDescription>
      </Alert>
    ) : null
  if (stored === undefined) return failure
  const changed = draft !== null && draft.base !== stored.etag

  return (
    <>
      <Card>
        <CardHeader>
          <CardTitle>Policy file</CardTitle>
        </CardHeader>
        <CardContent>
          {failure !== null && <div className="mb-4">{failure}</div>}
          <PolicyEditor
            label="Policy file (HuJSON)"
            hint="HuJSON, comments kept. Review checks it with Tailscale and shows the changes first."
            saved={`Version ${stored.etag}`}
            text={stored.text}
            draft={draft?.text ?? null}
            onEdit={(text) => setDraft(text === null ? null : { base: draft?.base ?? stored.etag, text })}
            changedElsewhere={changed ? "The policy changed on Tailscale since you began to type." : undefined}
            onCompare={(text) => {
              setDraft({ base: stored.etag, text })
              setPending(text)
            }}
            onReview={setPending}
          />
        </CardContent>
      </Card>
      {pending !== null && (
        <TailnetChange
          action="tailnet.policy.set"
          title="Apply the policy file"
          input={{ text: pending }}
          onApplied={applied}
          onClose={() => setPending(null)}
        />
      )}
    </>
  )
}
