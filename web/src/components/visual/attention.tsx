import { Link } from "react-router"
import { Skeleton } from "darkraise-ui/components/skeleton"
import type { Need, Needs } from "@/lib/needs"
import { BusyButton } from "@/components/busy-button"
import { StatusDot } from "./status-dot"
import { statusIcon, statusText } from "./status"

const LOOK = { error: "border-destructive-text/40 bg-destructive-subtle", warn: "border-warning-text/40 bg-warning-subtle" }

export function NeedList({ needs, pending }: { needs: Need[]; pending?: boolean }) {
  return (
    <ul aria-label="Needs attention" aria-busy={pending || undefined} className="flex flex-wrap gap-2">
      {needs.map(({ key, status, label, to }) => {
        const Icon = statusIcon[status]
        return (
          <li key={key} className="max-w-full">
            <Link
              to={to}
              className={`flex min-h-7 items-center gap-1.5 rounded-md border px-2 py-0.5 text-sm underline-offset-4 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring ${LOOK[status]}`}
            >
              <Icon aria-hidden className={`size-4 shrink-0 ${statusText[status]}`} />
              <span className="min-w-0 wrap-anywhere">{label}</span>
            </Link>
          </li>
        )
      })}
      {pending && (
        <li aria-hidden>
          <Skeleton className="h-7 w-28" />
        </li>
      )}
    </ul>
  )
}

// Attention is what needs attention on a host, each a link to where it is dealt with,
// or a calm line. It says that all is well only when everything was asked for.
export function Attention({ needs, pending, unknown, marked, retry, retrying, reads }: Needs & { reads: boolean }) {
  const missed = unknown.length > 0 && !pending && (
    <div className="flex min-h-7 flex-wrap items-center gap-x-3 gap-y-1">
      <p className="flex items-center gap-1.5 text-sm text-muted-foreground">
        <StatusDot status="off" label="Unknown" />
        {`Could not check: ${unknown.join(", ")}`}
      </p>
      {retry !== undefined && (
        <BusyButton size="sm" variant="outline" busy={retrying} onClick={retry}>
          Retry
        </BusyButton>
      )}
    </div>
  )
  if (needs.length > 0)
    return (
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <NeedList needs={needs} pending={pending} />
        {missed}
      </div>
    )
  if (!reads) return null
  if (pending)
    return (
      <div aria-busy="true" className="flex h-7 items-center">
        <span className="sr-only">Checking what needs attention</span>
        <Skeleton className="h-5 w-40" />
      </div>
    )
  if (marked && !missed) return null
  return (
    missed || (
      <p className="flex min-h-7 items-center gap-1.5 text-sm">
        <StatusDot status="ok" label="All well" />
        Nothing needs attention
      </p>
    )
  )
}
