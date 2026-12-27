import { useEffect, useRef, useState } from "react"
import { Link, useSearchParams } from "react-router"
import { useInfiniteQuery } from "@tanstack/react-query"
import { History, SearchX } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Spinner } from "darkraise-ui/components/spinner"
import { Timeline, TimelineConnector, TimelineContent, TimelineIndicator, TimelineItem, TimelineTime, TimelineTitle } from "darkraise-ui/components/timeline"
import { errorMessage, readAction } from "@/api/client"
import type { AuditEntry, AuditList } from "@/api/types"
import { BusyButton } from "@/components/busy-button"
import { NoHosts } from "@/components/no-hosts"
import { Empty } from "@/components/visual/empty"
import { Fact } from "@/components/visual/fact"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusDot } from "@/components/visual/status-dot"
import type { Status } from "@/components/visual/status"
import { eventTitle, FILTERS, phaseText, useAbout, type About, type AuditFilter } from "@/lib/audited"
import { formatClock, formatDay, formatTime } from "@/lib/format"
import { usePageTitle } from "@/lib/page-title"
import { useSeenHosts } from "@/lib/seen-hosts"
import { useActionTitle } from "@/lib/use-action-title"
import { useNames, type Names } from "@/lib/use-names"
import { AuditFilters } from "./audit-filters"

const PAGE_SIZE = 50

const RESULT: Record<string, { status: Status; label: string }> = {
  ok: { status: "ok", label: "Succeeded" },
  error: { status: "error", label: "Failed" },
  override: { status: "warn", label: "Overridden" },
}

// The controller socket serves root on its host alone. The API answers for a
// change made there as for one that does not exist, so a link would lead nowhere.
function madeOnSocket(e: AuditEntry): boolean {
  return e.hostId === null && e.actor.startsWith("local:")
}

interface Words {
  names: Names
  about: (e: AuditEntry) => About
  titleOf: (action: string) => string
}

function Entry({ entry: e, words: { names, about, titleOf } }: { entry: AuditEntry; words: Words }) {
  const { object, id, hosts } = about(e)
  const result = RESULT[e.result] ?? { status: "off", label: e.result }
  const title = eventTitle(e.action, titleOf)
  const phase = phaseText(e)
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
            <span className="wrap-anywhere">{title}</span>
          ) : (
            <Link to={`/changes/${encodeURIComponent(e.changeId)}`} className="py-0.5 wrap-anywhere underline underline-offset-4">
              {title}
            </Link>
          )}
          {phase !== "" && <span className="font-normal text-muted-foreground">{phase}</span>}
        </TimelineTitle>
        <div className="flex flex-wrap items-center gap-x-1 gap-y-1">
          {object !== undefined && <Fact label="Object" value={object} title={id} mono />}
          <Fact label="User" value={names.actor(e.actor)} title={e.actor} mono />
          {e.hostId !== null && <Fact label="Host" value={names.host(e.hostId)} title={e.hostId} mono />}
          {e.hostId === null && hosts !== undefined && <Fact label="Host" value={hosts} mono />}
          {e.errorCode !== null && <Fact label="Error" value={e.errorCode} mono />}
          <TimelineTime dateTime={e.at} title={formatTime(e.at)} className="ms-1">
            {formatClock(e.at)}
          </TimelineTime>
          <span className="ms-1 font-mono text-xs break-all text-muted-foreground">{e.action}</span>
        </div>
      </TimelineContent>
    </TimelineItem>
  )
}

// byDay parts the entries where the day changes. The log is in the order in which the
// controller received them, so a day can come twice.
function byDay(entries: AuditEntry[]): { key: string; day: string; entries: AuditEntry[] }[] {
  const days: { key: string; day: string; entries: AuditEntry[] }[] = []
  for (const e of entries) {
    const day = formatDay(e.at)
    const last = days[days.length - 1]
    if (last?.day === day) last.entries.push(e)
    else days.push({ key: e.id, day, entries: [e] })
  }
  return days
}

function AuditBody() {
  const names = useNames()
  const titleOf = useActionTitle()
  const { hosts, none, ready } = useSeenHosts()
  const [params, setParams] = useSearchParams()
  const filter = Object.fromEntries(FILTERS.map((name) => [name, params.get(name) ?? ""])) as AuditFilter
  const filtered = FILTERS.some((name) => filter[name] !== "")
  const narrow = (changed: Partial<AuditFilter>) =>
    setParams(Object.entries({ ...filter, ...changed }).filter(([, value]) => value !== ""), { replace: true })
  const audit = useInfiniteQuery({
    queryKey: ["audit", "list", filter],
    queryFn: ({ pageParam }) =>
      readAction<AuditList>("core.audit.list", 1, {
        limit: PAGE_SIZE,
        ...(pageParam !== null && { before: pageParam }),
        ...(filter.host !== "" && { hostId: filter.host }),
        ...(filter.user !== "" && { actor: filter.user }),
        ...(filter.action !== "" && { action: filter.action }),
      }),
    enabled: ready,
    initialPageParam: null as string | null,
    getNextPageParam: (last) => last.nextBefore,
  })
  const entries = audit.data?.pages.flatMap((page) => page.entries) ?? []
  const about = useAbout(entries, names)
  // The last page takes the button away, so the text in its place takes the focus.
  const endRef = useRef<HTMLParagraphElement>(null)
  const [refocus, setRefocus] = useState(false)

  useEffect(() => {
    if (!refocus || endRef.current === null) return
    endRef.current.focus()
    setRefocus(false)
  }, [refocus, audit.hasNextPage])

  if (none) return <NoHosts />
  if (!filtered && audit.isSuccess && entries.length === 0) return <Empty icon={History} title="No audit entries yet" heading="Audit entries" />
  let body
  if (audit.isPending) body = <Spinner aria-label="Loading the audit log" />
  else if (audit.data === undefined)
    body = (
      <Alert variant="destructive" role="alert">
        <AlertDescription>{errorMessage(audit.error)}</AlertDescription>
      </Alert>
    )
  else if (entries.length === 0)
    body = (
      <Empty
        icon={SearchX}
        title="No entry matches"
        heading="Audit entries"
        action={
          <Button variant="outline" onClick={() => narrow({ host: "", user: "", action: "" })}>
            Clear the filters
          </Button>
        }
      />
    )
  return (
    <div className="flex flex-col gap-4">
      <AuditFilters hosts={hosts} seen={entries.map((e) => e.actor)} filter={filter} onFilter={narrow} />
      {body}
      {byDay(entries).map(({ key, day, entries: ofDay }) => (
        <section key={key} aria-labelledby={`day-${key}`} className="flex flex-col gap-3">
          <h2 id={`day-${key}`} className="text-base font-semibold">
            {day}
          </h2>
          <Timeline aria-labelledby={`day-${key}`}>
            {ofDay.map((e) => (
              <Entry key={e.id} entry={e} words={{ names, about, titleOf }} />
            ))}
          </Timeline>
        </section>
      ))}
      {entries.length > 0 && audit.isError && (
        <Alert variant="destructive" role="alert">
          <AlertDescription>{errorMessage(audit.error)}</AlertDescription>
        </Alert>
      )}
      {entries.length > 0 &&
        (audit.hasNextPage ? (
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
        ))}
    </div>
  )
}

export function AuditPage() {
  usePageTitle("Audit log")
  return (
    <div className="flex flex-col gap-6">
      <SectionHeader level={1} icon={History} title="Audit log" description="Who did what, newest first." />
      <AuditBody />
    </div>
  )
}
