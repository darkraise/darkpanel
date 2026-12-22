import type { ReactNode } from "react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { errorMessage } from "@/api/client"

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

// ShowMore is the foot of a list read by pages; the reads give no total.
export function ShowMore({ shown, thing, busy, onMore }: { shown: number; thing: string; busy: boolean; onMore: () => void }) {
  return (
    <div className="flex items-center justify-between gap-2">
      <p className="text-xs text-muted-foreground">{`Showing ${shown} ${thing}`}</p>
      <Button variant="outline" size="sm" loading={busy} onClick={onMore}>
        Show more
      </Button>
    </div>
  )
}
