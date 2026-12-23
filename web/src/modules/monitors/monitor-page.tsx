import { useId, useMemo, useState, type ReactNode } from "react"
import { Link, useParams } from "react-router"
import { keepPreviousData, useInfiniteQuery, useQuery } from "@tanstack/react-query"
import { Clock, SearchX } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { SegmentGroup, SegmentGroupIndicator, SegmentGroupItem } from "darkraise-ui/components/segment-group"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { ApiError, MONITORS_QUERY_KEY, readAction } from "@/api/client"
import { BusyButton } from "@/components/busy-button"
import { MorePages, ReadState } from "@/components/section"
import { DayStrip } from "@/components/visual/day-strip"
import { Fact } from "@/components/visual/fact"
import { InfoTip } from "@/components/visual/info-tip"
import { MetricChart } from "@/components/visual/metric-chart"
import { StatTile } from "@/components/visual/stat-tile"
import { StatusPill } from "@/components/visual/status-pill"
import { formatDay, formatDuration, formatTime } from "@/lib/format"
import { RANGE_TEXT, type ChartData } from "@/lib/metrics"
import { usePageTitle } from "@/lib/page-title"
import { FALLBACK_FOCUS } from "@/lib/return-focus"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"
import { useAsk, type Ask } from "./ask"
import { useCheckNow } from "./check-now"
import { MonitorDialogs } from "./dialogs"
import {
  answerText, dayText, detailsKey, endText, everyText, isOpen, isYounger, KINDS, LEVELS, measuredText, momentText, percentText, placeText, RANGES, sentence, STATES,
  stateWords,
} from "./monitors"
import { MonitorMenu, StatePill } from "./parts"
import type { Certificate, Day, Definition, EventList, History, Monitor, MonitorDetails, Range, Uptime } from "./types"

const REFRESH_MS = 15_000
const OPEN_REFRESH_MS = 5000
// How many days the controller answers of a monitor that is old enough.
const DAYS = 90

const LINK = "underline underline-offset-4"
const NOTE = "text-sm text-muted-foreground"
const TILES = "grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-4"

function BackLink() {
  return (
    <Link to="/monitors" className="self-start text-sm underline-offset-4 hover:underline">
      All monitors
    </Link>
  )
}

function Part({ title, action, children }: { title: string; action?: ReactNode; children: ReactNode }) {
  const id = useId()
  return (
    <section aria-labelledby={id} className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h2 id={id} className="text-lg font-semibold">
          {title}
        </h2>
        {action}
      </div>
      {children}
    </section>
  )
}

function PageLoading() {
  return (
    <div role="status" aria-label="Loading the monitor" className="flex flex-col gap-6">
      <div className={TILES}>
        {[0, 1, 2, 3].map((i) => (
          <Skeleton key={i} className="h-28 w-full" />
        ))}
      </div>
      <Skeleton className="h-60 w-full" />
      <div className="flex flex-col gap-2">
        {[0, 1, 2].map((i) => (
          <Skeleton key={i} className="h-10 w-full" />
        ))}
      </div>
    </div>
  )
}

interface HeaderProps {
  monitor: Monitor
  admin: boolean
  busy: boolean
  // What the last check brought.
  said: string
  onCheck: (m: Monitor) => void
  onAsk: (a: Ask) => void
}

function Header({ monitor: m, admin, busy, said, onCheck, onAsk }: HeaderProps) {
  const paused = m.state === "paused"
  const words = stateWords(m)
  const { last } = m
  let place: ReactNode = <Link to={`/hosts/${encodeURIComponent(m.placeId)}`} className={LINK}>{m.placeName}</Link>
  if (m.placeGone) place = "a deleted host"
  else if (m.placeId === "") place = "another host"
  return (
    <div className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center gap-2">
        <h1 className="min-w-0 text-lg font-semibold wrap-anywhere">{m.name}</h1>
        <StatePill live monitor={m} />
        {m.certificate !== null && <StatusPill status={LEVELS[m.certificate.level]} label={`Certificate ${endText(m.certificate).toLowerCase()}`} />}
        <div className="ms-auto flex items-center gap-2">
          {admin && paused && (
            <Button {...{ [FALLBACK_FOCUS]: "" }} onClick={() => onAsk({ kind: "resume", monitors: [m] })}>
              Resume
            </Button>
          )}
          {m.mayCheck && !paused && (
            <BusyButton {...{ [FALLBACK_FOCUS]: "" }} busy={busy} onClick={() => onCheck(m)}>
              Check now
            </BusyButton>
          )}
          {admin && <MonitorMenu monitor={m} items={paused ? ["edit", "delete"] : ["edit", "pause", "delete"]} busy={false} onCheck={onCheck} onAsk={onAsk} />}
        </div>
      </div>
      {words !== "" && <p className="text-sm wrap-anywhere">{words}</p>}
      <p className={`wrap-anywhere ${NOTE}`}>
        {`${everyText(m.intervalSeconds)} from `}
        {place}
        {last === null ? ". No check yet." : `. Last check ${momentText(last.at)}: ${last.passed ? answerText(last) : last.detail}.`}
      </p>
      <p className="flex flex-wrap items-baseline gap-x-3 gap-y-1 text-sm">
        <span className="line-clamp-4 min-w-0 font-mono text-xs wrap-anywhere" title={m.address}>
          {m.address}
        </span>
        {m.kind === "http" && (
          <a href={m.address} target="_blank" rel="noreferrer" aria-label={`Open ${m.name}`} className={LINK}>
            Open
          </a>
        )}
        {m.finalHost !== "" && <span className="min-w-0 wrap-anywhere text-muted-foreground">{`Ends at ${m.finalHost}`}</span>}
      </p>
      <p role="status" className="text-sm wrap-anywhere">
        {said}
      </p>
    </div>
  )
}

function UptimeTile({ monitor, uptime: { range, percent, measuredPercent, downSeconds } }: { monitor: Monitor; uptime: Uptime }) {
  const { label, days } = RANGES[range]
  const lines =
    percent === null || measuredPercent === null
      ? ["Nothing measured"]
      : [`Measured ${measuredText(measuredPercent)}`, downSeconds > 0 ? `Down ${formatDuration(downSeconds)}` : "No downtime"]
  if (isYounger(monitor, days)) lines.push(`since ${dayText(monitor.createdAt)}`)
  return (
    <StatTile icon={Clock} figure={percentText(percent)} caption={label}>
      {lines.map((line) => (
        <div key={line} className="text-xs text-muted-foreground">
          {line}
        </div>
      ))}
    </StatTile>
  )
}

// The times a check took, as the chart takes them.
function chartOf({ points }: History): ChartData {
  return {
    times: points.map((p) => Date.parse(p.at)),
    series: [
      { key: "avg", label: "Average", values: points.map((p) => p.avgMs) },
      { key: "max", label: "Longest", values: points.map((p) => p.maxMs) },
    ],
    hidden: null,
  }
}

function Response({ id, every }: { id: string; every: number }) {
  const [range, setRange] = useState<Range>("24h")
  const history = useQuery({
    queryKey: [...MONITORS_QUERY_KEY, "history", id, range],
    queryFn: async () => ({ range, ...(await readAction<History>("monitors.monitor.history", 1, { id, range })) }),
    refetchInterval: every,
    placeholderData: keepPreviousData,
  })
  const { data, isPlaceholderData: stale } = history
  const chart = useMemo(() => data && chartOf(data), [data])
  let body
  if (data !== undefined && chart !== undefined) {
    // While another range loads, the previous one stays, labelled as what it is.
    const text = RANGE_TEXT[data.range]
    const sum = (of: "checks" | "failed") => data.points.reduce((n, p) => n + p[of], 0)
    const checks = sum("checks")
    body = (
      <div className="flex flex-col gap-2" aria-busy={stale}>
        {stale && <p role="status" className={NOTE}>{`Loading the ${RANGE_TEXT[range]}…`}</p>}
        {data.points.some((p) => p.avgMs !== null) && <MetricChart title="Response (ms)" unit=" ms" data={chart} daily={data.range !== "24h"} rangeText={text} />}
        <p className={NOTE}>{checks === 0 ? `No check in the ${text}.` : `${sum("failed")} of ${checks} checks failed in the ${text}.`}</p>
      </div>
    )
  }
  return (
    <Part
      title="Response"
      action={
        <SegmentGroup value={range} onValueChange={(r) => setRange(r as Range)} aria-label="Range" variant="outline">
          <SegmentGroupIndicator />
          {Object.entries(RANGES).map(([value, { short }]) => (
            <SegmentGroupItem key={value} value={value}>
              {short}
            </SegmentGroupItem>
          ))}
        </SegmentGroup>
      }
    >
      <ReadState
        what="the response times"
        read={history}
        loading={
          <div role="status" aria-label="Loading the response times">
            <Skeleton className="h-60 w-full" />
          </div>
        }
      />
      {body}
    </Part>
  )
}

function Days({ days }: { days: Day[] }) {
  if (days.length === 0) return null
  const young = days.length < DAYS
  const since = formatDay(days[0]!.day)
  const label = young ? `Since ${since}, in UTC` : `Last ${DAYS} days, in UTC`
  const down = days.filter((d) => d.down > 0).reverse()
  let text = young ? `No downtime since ${since}.` : `No downtime in the last ${DAYS} days.`
  if (days.every((d) => d.up + d.down === 0)) text = "Nothing was measured."
  return (
    <Part title={label}>
      <DayStrip days={days} label={label} />
      {down.length === 0 ? (
        <p className={NOTE}>{text}</p>
      ) : (
        <div className="flex flex-col gap-2">
          <p className={NOTE}>{`Downtime on ${down.length} ${down.length === 1 ? "day" : "days"}`}</p>
          <div className="flex flex-wrap gap-1">
            {down.map((d) => (
              <Fact key={d.day} label={formatDay(d.day)} value={formatDuration(d.down)} />
            ))}
          </div>
        </div>
      )}
    </Part>
  )
}

function CertificatePart({ certificate: { issuer, notAfter, warnsAt, newer, faults } }: { certificate: Certificate }) {
  return (
    <Part title="Certificate">
      <div className="flex flex-wrap gap-1">
        <Fact label="Issuer" value={issuer || "Unknown"} />
        <Fact label="Ends" value={formatTime(notAfter)} />
        <Fact label="Warns from" value={formatDay(warnsAt)} />
      </div>
      {faults.length > 0 && (
        <ul className="flex flex-col gap-1">
          {faults.map((fault) => (
            <li key={fault} className="text-sm">
              {sentence(fault)}
            </li>
          ))}
        </ul>
      )}
      {newer !== null && (
        <p className="flex items-center text-sm">
          {`The last check showed one that ends on ${formatDay(newer)}.`}
          <InfoTip label="Why the earlier one counts">
            A server behind this name may still use the earlier one. It counts until its address shows a later one twice in a row, or until 60 checks and an hour have not seen it.
          </InfoTip>
        </p>
      )}
    </Part>
  )
}

function Events({ id, every }: { id: string; every: number }) {
  const list = useInfiniteQuery({
    queryKey: [...MONITORS_QUERY_KEY, "events", id],
    queryFn: ({ pageParam }) => readAction<EventList>("monitors.monitor.events", 1, pageParam === null ? { id } : { id, before: pageParam }),
    initialPageParam: null as string | null,
    getNextPageParam: (last) => last.next,
    refetchInterval: every,
  })
  const events = list.data?.pages.flatMap((p) => p.events) ?? []
  return (
    <Part title="What happened">
      <ReadState what="what happened" read={list} />
      {list.data !== undefined && (
        <div className={STACKED_FRAME}>
          <Table aria-label="What happened" ref={focusableScroller("What happened table")} className={STACKED_TABLE}>
            <TableHeader className={STACKED_HEAD}>
              <TableRow>
                <TableHead>When</TableHead>
                <TableHead>State</TableHead>
                <TableHead>Why</TableHead>
                <TableHead>Lasted</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody className={STACKED_BODY}>
              {events.map((e, i) => (
                <TableRow key={e.at} className={STACKED_ROW}>
                  <TableCell data-label="When" className={STACKED_CELL}>
                    {formatTime(e.at)}
                  </TableCell>
                  <TableCell data-label="State" className={STACKED_CELL}>
                    <StatusPill {...STATES[e.state]} />
                  </TableCell>
                  <TableCell data-label="Why" className={`w-full min-w-48 whitespace-normal wrap-anywhere ${STACKED_CELL}`}>
                    {sentence(e.detail) || "—"}
                  </TableCell>
                  <TableCell data-label="Lasted" className={STACKED_CELL}>
                    {i === 0 ? `${formatDuration(e.seconds)} so far` : formatDuration(e.seconds)}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      <MorePages shown={events.length} thing="changes" list={list} />
    </Part>
  )
}

// settings are what the definition says that the header does not.
function settings(d: Definition, m: Monitor): [label: string, value: string][] {
  const yes = (on: boolean) => (on ? "Yes" : "No")
  const all: [string, string | false | undefined][] = [
    ["What to check", KINDS[d.kind]],
    ["Belongs to", m.hostName || "No host"],
    ["Checked from", placeText(m)],
    ["Severity", m.severity === "critical" ? "Critical" : "Warning"],
    ["Expected status", d.expectStatus],
    ["Text in the answer", d.expectText],
    ["Follow redirects", d.kind === "http" && yes(d.noRedirects !== true)],
    ["Name to ask for", d.serverName],
    ["Accept a certificate that is not trusted", (d.kind === "tls" || d.target.startsWith("https:")) && yes(d.acceptUntrusted === true)],
    ["Interval", `${m.intervalSeconds} s`],
    ["Timeout", d.timeoutSeconds !== undefined && `${d.timeoutSeconds} s`],
    ["Down after", d.downAfter !== undefined && `${d.downAfter} failed`],
    ["Up after", d.upAfter !== undefined && `${d.upAfter} passed`],
    ["Warn about the certificate", (d.certDays ?? 0) > 0 && `${d.certDays} days before`],
  ]
  return all.flatMap(([label, value]): [string, string][] => (value ? [[label, value]] : []))
}

function Details({ of: { monitor, definition, uptime, days } }: { of: MonitorDetails }) {
  const every = isOpen(monitor) ? OPEN_REFRESH_MS : REFRESH_MS
  return (
    <>
      <section aria-label="Uptime" className={TILES}>
        {uptime.map((u) => (
          <UptimeTile key={u.range} monitor={monitor} uptime={u} />
        ))}
      </section>
      <Response id={monitor.id} every={every} />
      <Days days={days} />
      {monitor.certificate !== null && <CertificatePart certificate={monitor.certificate} />}
      <Events id={monitor.id} every={every} />
      <Part title="Settings">
        <div className="flex flex-wrap gap-1">
          {settings(definition, monitor).map(([label, value]) => (
            <Fact key={label} label={label} value={value} />
          ))}
        </div>
      </Part>
    </>
  )
}

function Page({ id }: { id: string }) {
  const admin = isAdmin(useSession().session)
  const details = useQuery({
    queryKey: detailsKey(id),
    queryFn: () => readAction<MonitorDetails>("monitors.monitor.get", 1, { id }),
    refetchInterval: ({ state }) => (state.data !== undefined && isOpen(state.data.monitor) ? OPEN_REFRESH_MS : REFRESH_MS),
  })
  const { checking, said, check } = useCheckNow()
  const asked = useAsk({ leave: true })
  const { data, error } = details
  const unknown = error instanceof ApiError && error.code === "not_found"
  usePageTitle(unknown ? "No such monitor" : (data?.monitor.name ?? "Monitor"))

  let body
  if (unknown) {
    body = (
      <>
        <h1 className="sr-only">Monitor</h1>
        <h2 className="sr-only">Monitor</h2>
        <EmptyState icon={<SearchX aria-hidden />} title="No such monitor" description="It was deleted, or you may not see it." />
      </>
    )
  } else {
    body = (
      <>
        {data === undefined ? (
          <h1 className="sr-only">Monitor</h1>
        ) : (
          <Header monitor={data.monitor} admin={admin} busy={checking.includes(id)} said={said} onCheck={(m) => void check(m)} onAsk={asked.ask} />
        )}
        <ReadState what="the monitor" read={details} loading={<PageLoading />} />
        {data !== undefined && <Details of={data} />}
      </>
    )
  }
  return (
    <>
      <div className="flex flex-col gap-6">
        <BackLink />
        {body}
      </div>
      <MonitorDialogs asked={asked} />
    </>
  )
}

// MonitorPage is the page of the monitor its address names.
export function MonitorPage() {
  const { id = "" } = useParams()
  return <Page key={id} id={id} />
}
