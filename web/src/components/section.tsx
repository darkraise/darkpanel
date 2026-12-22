import { useRef, useState, type ReactNode } from "react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { errorMessage } from "@/api/client"
import { useFailure, type Read } from "@/lib/use-failure"
import { LeavingButton } from "./busy-button"

export function SectionTitle({ id, title, action }: { id: string; title: string; action?: ReactNode }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <h3 id={id} className="text-base font-semibold wrap-anywhere">
        {title}
      </h3>
      {action}
    </div>
  )
}

// Section is one part of a sheet.
export function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="flex flex-col gap-2">
      <h3 className="text-sm font-semibold">{title}</h3>
      {children}
    </section>
  )
}

export function Loading({ label }: { label: string }) {
  return (
    <div className="flex flex-col gap-2" role="status" aria-label={label}>
      {[0, 1, 2].map((i) => (
        <Skeleton key={i} className="h-10 w-full" />
      ))}
    </div>
  )
}

function LoadError({ what, failure, read }: { what: string; failure: Error; read: Read }) {
  // An alert whose text stays the same is not read out again, so a Retry that
  // failed puts it there anew. A poll that fails again says nothing.
  const [retries, setRetries] = useState(0)
  async function retry() {
    const { isError } = await read.refetch()
    if (isError) setRetries((n) => n + 1)
  }
  return (
    <Alert variant="destructive" role="alert">
      <AlertDescription className="flex flex-col items-start gap-2">
        <span key={retries}>{`Couldn't load ${what}: ${errorMessage(failure)}`}</span>
        <LeavingButton size="sm" variant="outline" busy={read.isFetching} onClick={() => void retry()}>
          Retry
        </LeavingButton>
      </AlertDescription>
    </Alert>
  )
}

// ReadState says of a read, above what it showed before, why its last answer
// failed, with Retry, or that its first one is still to come.
export function ReadState({ what, read, loading = <Loading label={`Loading ${what}`} /> }: { what: string; read: Read; loading?: ReactNode }) {
  const failure = useFailure(read)
  if (failure !== null) return <LoadError what={what} failure={failure} read={read} />
  return read.isPending ? loading : null
}

export function Truncated({ text, width }: { text: string; width: string }) {
  return (
    <span className="block truncate" style={{ maxWidth: width }} title={text}>
      {text}
    </span>
  )
}

export interface ShowMoreProps {
  shown: number
  // How many there are, where the read gives a total.
  of?: number
  thing: string
  // Whether more follow. The button goes when none do, and the text beside it
  // takes its focus.
  more: boolean
  busy?: boolean
  label?: string
  onMore: () => void
}

// ShowMore is the foot of a list that did not fit on its first page.
export function ShowMore({ shown, of, thing, more, busy = false, label = "Show more", onMore }: ShowMoreProps) {
  const text = useRef<HTMLParagraphElement>(null)
  return (
    <div className="flex items-center justify-between gap-2">
      <p ref={text} tabIndex={-1} role={of === undefined ? undefined : "status"} className="text-xs text-muted-foreground">
        {of === undefined ? `Showing ${more ? "" : "all "}${shown} ${thing}` : `Showing ${shown} of ${of} ${thing}`}
      </p>
      {more && (
        <LeavingButton next={text} variant="outline" size="sm" busy={busy} onClick={onMore}>
          {label}
        </LeavingButton>
      )}
    </div>
  )
}

interface PagedRead {
  data: { pages: unknown[] } | undefined
  error: Error | null
  errorUpdatedAt: number
  hasNextPage: boolean
  isFetchingNextPage: boolean
  isFetchNextPageError: boolean
  fetchNextPage: () => Promise<unknown>
}

// MorePages is the ShowMore of a list read by pages. A page that cannot be read
// says why, and the same button asks for it again.
export function MorePages({ shown, thing, list }: { shown: number; thing: string; list: PagedRead }) {
  if (!list.hasNextPage && (list.data?.pages.length ?? 0) < 2) return null
  const failed = list.isFetchNextPageError
  return (
    <>
      {failed && (
        <Alert variant="destructive" role="alert">
          <AlertDescription key={list.errorUpdatedAt}>{`Couldn't load more ${thing}: ${errorMessage(list.error)}`}</AlertDescription>
        </Alert>
      )}
      <ShowMore shown={shown} thing={thing} more={list.hasNextPage} busy={list.isFetchingNextPage} label={failed ? "Retry" : undefined} onMore={() => void list.fetchNextPage()} />
    </>
  )
}
