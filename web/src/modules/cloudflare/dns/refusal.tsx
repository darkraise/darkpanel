import { Lock } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Managed, Refusal } from "@/components/refusal"
import type { Failure } from "@/lib/change-failure"
import { failureText } from "@/lib/dns-refusal"
import { lockText } from "./dns"
import type { RecordLock } from "./types"

// ReviewFailure is what a review says of a refused plan or apply and of a failed change.
export function ReviewFailure({ failure }: { failure: Failure }) {
  return (
    <Alert variant="destructive" role="alert">
      <AlertDescription className="wrap-anywhere">
        <Refusal text={failureText(failure)} />
      </AlertDescription>
    </Alert>
  )
}

// LockNote says why a record is locked, and leads to the page that manages it.
export function LockNote({ lock }: { lock: RecordLock }) {
  const { page, pageTitle } = lock
  const text = lockText(lock)
  return (
    <Alert variant="info" role="note">
      <Lock aria-hidden />
      <AlertDescription className="wrap-anywhere">{page === "" ? text : <Managed text={text} page={page} pageTitle={pageTitle} />}</AlertDescription>
    </Alert>
  )
}
