import { useEffect, useRef, useState } from "react"
import { Link } from "react-router"
import { useInfiniteQuery } from "@tanstack/react-query"
import { PageHeader } from "darkraise-ui/layout"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Spinner } from "darkraise-ui/components/spinner"
import { Timeline, TimelineConnector, TimelineContent, TimelineIndicator, TimelineItem, TimelineTime, TimelineTitle } from "darkraise-ui/components/timeline"
import { errorMessage, readAction } from "@/api/client"
import type { AuditEntry, AuditList } from "@/api/types"
import { BusyButton } from "@/components/busy-button"
import { NoHosts } from "@/components/no-hosts"
import { Fact } from "@/components/visual/fact"
import { StatusDot } from "@/components/visual/status-dot"
import type { Status } from "@/components/visual/status"
import { formatTime } from "@/lib/format"
import { usePageTitle } from "@/lib/page-title"
import { useSeenHosts } from "@/lib/seen-hosts"
import { useNames, type Names } from "@/lib/use-names"

const PAGE_SIZE = 50

const RESULT: Record<string, { status: Status; label: string }> = {
  ok: { status: "ok", label: "Succeeded" },
  error: { status: "error", label: "Failed" },
  override: { status: "warn", label: "Overridden" },
}

// The members of an input that name what an action is about, the first of them
// that an input has. No other member is shown: only the CLI prints whole inputs.
const OBJECT = ["username", "name", "container", "containerId", "project", "stack", "unit", "service", "hostname", "domain", "network", "database", "image", "repo", "jail", "package", "moduleId", "slug", "volume", "registry", "tunnel", "device", "node", "destination", "user", "object", "names", "domains", "path", "id"]
const MAX_LISTED = 3

// textOf is a value of an input as text: a list by its first members.
function textOf(value: unknown): string | undefined {
  if (typeof value === "number") return String(value)
  if (typeof value === "string") return value === "" ? undefined : value
  if (!Array.isArray(value)) return undefined
  const all = value.filter((v) => typeof v === "string")
  if (all.length === 0) return undefined
  const more = all.length - MAX_LISTED
  return all.slice(0, MAX_LISTED).join(", ") + (more > 0 ? ` and ${more} more` : "")
}

// The object of an action and the hosts that a controller's own action names in
// its input, since its entry has no host.
function aboutOf(e: AuditEntry, names: Names): { object?: string; hosts?: string } {
  if (typeof e.input !== "object" || e.input === null) return {}
  const values = e.input as Record<string, unknown>
  const hosts = [values.hostId, values.hosts, values.hostIds].flat().filter((id) => typeof id === "string" && id !== "")
  const key = OBJECT.find((k) => textOf(values[k]) !== undefined)
  const text = key === undefined ? undefined : textOf(values[key])
  return {
    object: key === "id" && text !== undefined ? names.named(e.action, text) : text,
    hosts: textOf(hosts.map((id) => names.host(id as string))),
  }
}

// The controller socket serves root on its host alone. The API answers for a
// change made there as for one that does not exist, so a link would lead nowhere.
function madeOnSocket(e: AuditEntry): boolean {
  return e.hostId === null && e.actor.startsWith("local:")
}

function Entry({ entry: e, names }: { entry: AuditEntry; names: Names }) {
  const { object, hosts } = aboutOf(e, names)
  const result = RESULT[e.result] ?? { status: "off", label: e.result }
  const action = `${e.action}/v${e.version}`
  return (
    <TimelineItem>
      {/* The kit hides the indicator as decoration; here it carries the entry's result. */}
      <TimelineIndicator aria-hidden={false}>
        <StatusDot status={result.status} label={result.label} />
      </TimelineIndicator>
      <TimelineConnector />
      <TimelineContent>
        <TimelineTitle className="flex-wrap gap-x-2">
          {e.changeId === null || madeOnSocket(e) ? (
            <span className="font-mono break-all">{action}</span>
          ) : (
            <Link to={`/changes/${encodeURIComponent(e.changeId)}`} className="font-mono break-all underline-offset-4 hover:underline">
              {action}
            </Link>
          )}
          <span className="text-muted-foreground font-normal">{e.phase}</span>
        </TimelineTitle>
        <div className="flex flex-wrap gap-1">
          {object !== undefined && <Fact label="Object" value={object} mono />}
          <Fact label="Actor" value={names.actor(e.actor)} title={e.actor} mono />
          {e.hostId !== null && <Fact label="Host" value={names.host(e.hostId)} title={e.hostId} mono />}
          {e.hostId === null && hosts !== undefined && <Fact label="Host" value={hosts} mono />}
          {e.errorCode !== null && <Fact label="Error" value={e.errorCode} mono />}
        </div>
        <TimelineTime dateTime={e.at}>{formatTime(e.at)}</TimelineTime>
      </TimelineContent>
    </TimelineItem>
  )
}

function AuditBody() {
  const names = useNames()
  const { none, ready } = useSeenHosts()
  const audit = useInfiniteQuery({
    queryKey: ["audit"],
    queryFn: ({ pageParam }) =>
      readAction<AuditList>("core.audit.list", 1, pageParam === null ? { limit: PAGE_SIZE } : { limit: PAGE_SIZE, before: pageParam }),
    enabled: ready,
    initialPageParam: null as string | null,
    getNextPageParam: (last) => last.nextBefore,
  })
  // The last page takes the button away, so the text in its place takes the focus.
  const endRef = useRef<HTMLParagraphElement>(null)
  const [refocus, setRefocus] = useState(false)

  useEffect(() => {
    if (!refocus || endRef.current === null) return
    endRef.current.focus()
    setRefocus(false)
  }, [refocus, audit.hasNextPage])

  if (none) return <NoHosts />
  if (audit.isPending) return <Spinner aria-label="Loading the audit log" />
  if (audit.data === undefined) {
    return (
      <Alert variant="destructive" role="alert">
        <AlertDescription>{errorMessage(audit.error)}</AlertDescription>
      </Alert>
    )
  }
  const entries = audit.data.pages.flatMap((page) => page.entries)
  if (entries.length === 0) {
    // darkraise-ui's EmptyState title is an h3, so a hidden h2 keeps the
    // heading levels under the page's h1 from skipping one.
    return (
      <>
        <h2 className="sr-only">Audit entries</h2>
        <EmptyState title="No audit entries yet" />
      </>
    )
  }
  return (
    <div className="flex flex-col gap-4">
      <Timeline aria-label="Timeline">
        {entries.map((e) => (
          <Entry key={e.id} entry={e} names={names} />
        ))}
      </Timeline>
      {audit.isError && (
        <Alert variant="destructive" role="alert">
          <AlertDescription>{errorMessage(audit.error)}</AlertDescription>
        </Alert>
      )}
      {audit.hasNextPage ? (
        <BusyButton
          variant="outline"
          className="self-start"
          busy={audit.isFetchingNextPage}
          onClick={async () => {
            const result = await audit.fetchNextPage()
            setRefocus(!result.hasNextPage)
          }}
        >
          Load older entries
        </BusyButton>
      ) : (
        <p ref={endRef} tabIndex={-1} className="text-sm text-muted-foreground">
          No older entries.
        </p>
      )}
    </div>
  )
}

export function AuditPage() {
  usePageTitle("Audit log")
  return (
    <>
      <PageHeader title="Audit log" description="Who did what, newest first." />
      <AuditBody />
    </>
  )
}
