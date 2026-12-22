import { useRef, type ReactNode } from "react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { errorMessage } from "@/api/client"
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

export function LoadError({ what, error, onRetry }: { what: string; error: unknown; onRetry: () => void }) {
  return (
    <Alert variant="destructive" role="alert">
      <AlertDescription className="flex flex-col items-start gap-2">
        <span>{`Couldn't load ${what}: ${errorMessage(error)}`}</span>
        <Button size="sm" variant="outline" onClick={onRetry}>
          Retry
        </Button>
      </AlertDescription>
    </Alert>
  )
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
  thing: string
  // Whether more follow. The button goes when none do, and the text beside it
  // takes its focus.
  more: boolean
  busy?: boolean
  label?: string
  onMore: () => void
}

// ShowMore is the foot of a list that did not fit on its first page; the reads
// give no total.
export function ShowMore({ shown, thing, more, busy = false, label = "Show more", onMore }: ShowMoreProps) {
  const text = useRef<HTMLParagraphElement>(null)
  return (
    <div className="flex items-center justify-between gap-2">
      <p ref={text} tabIndex={-1} className="text-xs text-muted-foreground">
        {`Showing ${more ? "" : "all "}${shown} ${thing}`}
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
