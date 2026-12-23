import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Card, CardContent, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { Spinner } from "darkraise-ui/components/spinner"
import { errorMessage, readAction } from "@/api/client"
import { PolicyEditor } from "@/components/policy-editor"
import { TailnetChange } from "./tailnet-change"
import { TAILNET_ACTION_VERSION, tailnetKey, type TailnetPolicy } from "./types"

interface PolicyDraft {
  etag: string
  text: string
}

export function PolicyPage() {
  const query = useQuery({
    queryKey: tailnetKey("policy"),
    queryFn: () => readAction<TailnetPolicy>("tailnet.policy.get", TAILNET_ACTION_VERSION),
  })
  const [draft, setDraft] = useState<PolicyDraft | null>(null)
  const [pending, setPending] = useState<string | null>(null)

  if (query.isPending) return <Spinner aria-label="Loading the policy" />
  if (query.isError) {
    return (
      <Alert variant="destructive" role="alert">
        <AlertDescription>{errorMessage(query.error)}</AlertDescription>
      </Alert>
    )
  }
  const stored = query.data
  const replaced = draft !== null && draft.etag !== stored.etag && draft.text !== stored.text

  return (
    <>
      <Card>
        <CardHeader>
          <CardTitle>Policy file</CardTitle>
        </CardHeader>
        <CardContent>
          {replaced && (
            <Alert role="status" className="mb-4">
              <AlertDescription>
                {`Changed on Tailscale since you began editing; your edits were replaced by version ${stored.etag}.`}
              </AlertDescription>
              <Button type="button" variant="outline" size="sm" onClick={() => setDraft(null)}>
                Dismiss
              </Button>
            </Alert>
          )}
          <PolicyEditor
            label="Policy file (HuJSON)"
            hint="HuJSON, comments kept. Review checks it with Tailscale and shows the changes first."
            saved={`Version ${stored.etag}`}
            text={stored.text}
            draft={draft !== null && draft.etag === stored.etag ? draft.text : null}
            onEdit={(text) => setDraft(text === null ? null : { etag: stored.etag, text })}
            onReview={setPending}
          />
        </CardContent>
      </Card>
      {pending !== null && (
        <TailnetChange action="tailnet.policy.set" title="Apply the policy file" input={{ text: pending }} onClose={() => setPending(null)} />
      )}
    </>
  )
}
