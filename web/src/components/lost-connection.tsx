import { useEffect, useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { ApiError, rawRequest } from "@/api/client"
import { formatClock } from "@/lib/format"

// The stream ends and opens again by itself, within a few seconds.
const PATIENCE_MS = 10_000

// tooManyTabs asks for a stream of its own and drops it: an EventSource does not tell why
// it was refused.
async function tooManyTabs(): Promise<boolean> {
  try {
    const answer = await rawRequest("GET", "/api/v1/events")
    await answer.body?.cancel()
    return false
  } catch (err) {
    return err instanceof ApiError && err.status === 429
  }
}

// LostConnection says on every page that the event stream has been gone since a time, so
// that nobody takes what the page shows for the present state.
export function LostConnection({ since }: { since: string }) {
  const [shown, setShown] = useState(false)
  useEffect(() => {
    const timer = window.setTimeout(() => setShown(true), PATIENCE_MS)
    return () => window.clearTimeout(timer)
  }, [])
  const refused = useQuery({
    queryKey: ["live-refused", since],
    queryFn: tooManyTabs,
    enabled: shown,
    refetchInterval: 30_000,
    gcTime: 0,
    networkMode: "always",
  })
  // A controller that does not answer at all leaves the question open for minutes.
  if (!shown) return null
  return (
    <Alert variant="warning" role="status" className="mb-4">
      <AlertTitle>{refused.data === true ? "This tab gets no live updates" : `No connection to the controller since ${formatClock(since)}`}</AlertTitle>
      <AlertDescription>
        {refused.data === true ? "Too many tabs of Darkpanel are open. Close one, or reload to see the current state." : "What this page shows can be old. It goes on by itself once the controller answers."}
      </AlertDescription>
    </Alert>
  )
}
