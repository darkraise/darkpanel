import { Link } from "react-router"
import { Lock } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import type { Failure } from "@/lib/change-failure"
import { lockText, pageOf, providerText } from "./dns"
import type { RecordLock } from "./types"

function Managed({ text, page, pageTitle }: { text: string; page: string; pageTitle: string }) {
  return (
    <>
      {`${text}; managed on the page `}
      <Link to={page} className="underline underline-offset-4">
        {pageTitle}
      </Link>
    </>
  )
}

// Refusal is a refusal of the controller. The page that it ends with is a link.
export function Refusal({ text }: { text: string }) {
  const managed = pageOf(text)
  return managed === null ? text : <Managed {...managed} />
}

// ReviewFailure is what a review says of a refused plan or apply and of a failed change.
export function ReviewFailure({ failure: { code, cause, message } }: { failure: Failure }) {
  return (
    <Alert variant="destructive" role="alert">
      <AlertDescription className="wrap-anywhere">
        <Refusal text={providerText(cause) ?? providerText(code) ?? message} />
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
