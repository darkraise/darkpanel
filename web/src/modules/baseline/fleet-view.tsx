import { useId, useRef, useState } from "react"
import { Link } from "react-router"
import { CircleHelp, Clock, RotateCw, SearchX, Server, ShieldAlert } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { InfoTip } from "@/components/visual/info-tip"
import { StatTile } from "@/components/visual/stat-tile"
import { StatusPill } from "@/components/visual/status-pill"
import { formatAgo } from "@/lib/format"
import { STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { checksText, fleetCounts, isChecked, isOld, SEVERITIES, WORST_FIRST, worstHostsFirst } from "./baseline"
import type { Checking, ReportState, Row } from "./types"

const TILES = "grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-3"
// The number of hosts from which on they can be filtered.
const MANY = 10

export function FleetLoading() {
  return (
    <div role="status" aria-label="Loading the hosts" className="flex flex-col gap-6">
      <div className={TILES}>
        {[0, 1, 2].map((i) => (
          <Skeleton key={i} className="h-20 w-full" />
        ))}
      </div>
      <div className="flex flex-col gap-2">
        {[0, 1, 2].map((i) => (
          <Skeleton key={i} className="h-10 w-full" />
        ))}
      </div>
    </div>
  )
}

// The title of an empty state is an h3: without this one the levels under the h1 of
// the page would skip one.
const LIST_HEADING = <h2 className="sr-only">Host list</h2>

export function NoHosts({ admin }: { admin: boolean }) {
  return (
    <>
      {LIST_HEADING}
      <EmptyState
        icon={<Server aria-hidden />}
        title="No hosts yet"
        description={admin ? undefined : "An admin can give you access to hosts."}
        action={
          admin ? (
            <Button asChild>
              <Link to="/">Add host</Link>
            </Button>
          ) : undefined
        }
      />
    </>
  )
}

const UNCHECKED: Partial<Record<ReportState, string>> = { off: "Turned off on this host", pending: "Not enrolled yet", revoked: "Revoked" }

// WhyUnchecked says why a host has no report that counts.
function WhyUnchecked({ row: { hostId, hostName, state, failed }, offline }: { row: Row; offline: boolean }) {
  if (state === "old_agent") {
    return (
      <Link to={`/hosts/${encodeURIComponent(hostId)}`} className="underline underline-offset-4">
        Update this host's agent
      </Link>
    )
  }
  if (state === "failed") {
    return (
      <span className="inline-flex items-center">
        <StatusPill status="warn" label="Check failed" />
        <InfoTip label={`Why the check of ${hostName} failed`}>{failed?.reason}</InfoTip>
      </span>
    )
  }
  return <StatusPill status="off" label={UNCHECKED[state] ?? (offline ? "Offline, never checked" : "Not checked yet")} />
}

function WorstFinding({ row: { worst, counts, checkedAt }, now }: { row: Row; now?: number }) {
  if (worst !== null) {
    return (
      <div className="flex min-w-0 flex-wrap items-center gap-2 @max-3xl:flex-col @max-3xl:flex-nowrap @max-3xl:items-start @max-3xl:gap-1">
        <span className="min-w-0 wrap-anywhere">{worst.title}</span>
        {worst.unconfirmed && <StatusPill status="warn" icon={CircleHelp} label="Not confirmed" />}
      </div>
    )
  }
  if (counts.unknown > 0) return <StatusPill status="warn" label={checksText(counts.unknown, "unknown")} />
  return isOld(checkedAt, now) ? <StatusPill status="off" label="Nothing was open" /> : <StatusPill status="ok" label="Nothing open" />
}

const CHECKING: Record<Exclude<Checking, "">, string> = { waiting: "Waiting", running: "Checking" }

// Where the table stands as cards, the four counts of a host share a line, each
// under its name.
const CARD = `${STACKED_ROW} @max-3xl:grid @max-3xl:grid-cols-4`
const LINE = `${STACKED_CELL} @max-3xl:col-span-4`
const COUNT = `${STACKED_CELL} @max-3xl:flex-col @max-3xl:items-start @max-3xl:justify-start @max-3xl:gap-0`
// Where it is a table, long names of hosts share with the findings what the figures
// leave of its width. In a frame that just holds it, a pill stands below the time.
const NAME = "w-max max-w-[calc(40cqi-170px)] wrap-anywhere @max-3xl:w-auto @max-3xl:max-w-none"
const TIME = "flex items-center gap-2 @3xl:@max-5xl:flex-col @3xl:@max-5xl:items-start @3xl:@max-5xl:gap-1"

function Checked({ row, now }: { row: Row; now?: number }) {
  const { checkedAt, checking } = row
  return (
    <div className={TIME}>
      <span>{checkedAt === "" ? "Never" : formatAgo(checkedAt, now)}</span>
      {isChecked(row) && isOld(checkedAt, now) && <StatusPill status="warn" label="Old report" />}
      {checking !== "" && <StatusPill status="info" label={CHECKING[checking]} icon={RotateCw} />}
    </div>
  )
}

function Hosts({ rows, offline, now }: { rows: Row[]; offline: string[]; now?: number }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Hosts" className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Host</TableHead>
            {WORST_FIRST.map((s) => (
              <TableHead key={s} align="end">
                {SEVERITIES[s].label}
              </TableHead>
            ))}
            <TableHead>Worst finding</TableHead>
            <TableHead align="end">Unknown</TableHead>
            <TableHead>Checked</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {rows.map((row) => {
            const { hostId, hostName, state, counts } = row
            const page = `/hosts/${encodeURIComponent(hostId)}`
            const count = (label: string, n: number, layout: string) => (
              <TableCell key={label} data-label={label} align="end" className={layout}>
                <span className={n === 0 ? "text-muted-foreground" : "font-semibold"}>{n}</span>
              </TableCell>
            )
            return (
              <TableRow key={hostId} className={CARD}>
                <TableCell className="font-medium whitespace-normal @max-3xl:col-span-4 @max-3xl:h-auto @max-3xl:p-0">
                  <div className={NAME}>
                    {/* These have no tab. */}
                    <Link to={state === "old_agent" || state === "pending" ? page : `${page}/baseline`} className="underline-offset-4 hover:underline">
                      {hostName}
                    </Link>
                  </div>
                </TableCell>
                {isChecked(row) ? (
                  <>
                    {WORST_FIRST.map((s) => count(SEVERITIES[s].label, counts[s], COUNT))}
                    <TableCell data-label="Worst finding" className={`w-full whitespace-normal ${LINE}`}>
                      <WorstFinding row={row} now={now} />
                    </TableCell>
                    {count("Unknown", counts.unknown, LINE)}
                  </>
                ) : (
                  <TableCell colSpan={6} data-label="Report" className={LINE}>
                    <WhyUnchecked row={row} offline={offline.includes(hostId)} />
                  </TableCell>
                )}
                <TableCell data-label="Checked" className={LINE}>
                  <Checked row={row} now={now} />
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
    </div>
  )
}

export interface FleetViewProps {
  // As baseline.report.list answers them, by name.
  rows: Row[]
  // The ids of the hosts that are offline.
  offline: string[]
  now?: number
  filter: string
  onFilter: (filter: string) => void
}

// FleetView is the page Security below its title: how many hosts need a look, and
// each host with its worst finding.
export function FleetView({ rows, offline, now, filter, onFilter }: FleetViewProps) {
  const id = useId()
  const field = useRef<HTMLInputElement>(null)
  // The field stays once it is there: something may be typed in it, and it may have
  // the focus.
  const [filterable, setFilterable] = useState(false)
  if (!filterable && (rows.length >= MANY || filter !== "")) setFilterable(true)
  const { grave, unknown, unchecked } = fleetCounts(rows)
  const needle = filter.trim().toLowerCase()
  const shown = worstHostsFirst(rows, now).filter((r) => r.hostName.toLowerCase().includes(needle))
  return (
    <div className="flex flex-col gap-6">
      <div className={TILES}>
        <StatTile icon={ShieldAlert} figure={grave} caption="Hosts with critical or high findings" />
        <StatTile icon={CircleHelp} figure={unknown} caption="Hosts with unknown checks" />
        <StatTile icon={Clock} figure={unchecked} caption="Hosts not checked" />
      </div>
      <div className="flex flex-col gap-3">
        {filterable && (
          <>
            <Label htmlFor={id} className="sr-only">
              Filter hosts
            </Label>
            <Input ref={field} id={id} placeholder="Filter hosts" autoComplete="off" spellCheck={false} className="max-w-64" value={filter} onChange={(e) => onFilter(e.target.value)} />
          </>
        )}
        {shown.length === 0 ? (
          <>
            {LIST_HEADING}
            <EmptyState
              icon={<SearchX aria-hidden />}
              title={`No host matches “${filter.trim()}”`}
              action={
                <Button
                  variant="outline"
                  onClick={() => {
                    // The button goes, and the focus would go with it.
                    field.current?.focus()
                    onFilter("")
                  }}
                >
                  Clear filter
                </Button>
              }
            />
          </>
        ) : (
          <Hosts rows={shown} offline={offline} now={now} />
        )}
      </div>
    </div>
  )
}
