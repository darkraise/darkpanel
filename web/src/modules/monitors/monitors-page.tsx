import { useId, useRef, useState, type RefObject } from "react"
import { Link, useSearchParams } from "react-router"
import { useQuery } from "@tanstack/react-query"
import { Activity, CircleCheck, CircleX, FileBadge, ListFilter, SearchX, TriangleAlert } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { readAction } from "@/api/client"
import type { Host } from "@/api/types"
import { LeavingButton } from "@/components/busy-button"
import { Picker } from "@/components/form-dialog"
import { NoHosts } from "@/components/no-hosts"
import { ReadState, ShowMore, Truncated } from "@/components/section"
import { Empty } from "@/components/visual/empty"
import { SectionHeader } from "@/components/visual/section-header"
import { StatTile } from "@/components/visual/stat-tile"
import { StatusPill } from "@/components/visual/status-pill"
import { formatAgo } from "@/lib/format"
import { usePageTitle } from "@/lib/page-title"
import { FALLBACK_FOCUS } from "@/lib/return-focus"
import { useSeenHosts } from "@/lib/seen-hosts"
import { STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE, WRAPPED } from "@/lib/table"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"
import { useAsk, type Ask } from "./ask"
import { useCheckNow } from "./check-now"
import { MonitorDialogs } from "./dialogs"
import { DELETED_HOST } from "./links"
import {
  dayText, DUE, endText, filterOf, isDue, isOpen, isYounger, KINDS, LEVELS, LIST_KEY, matching, measuredText, NO_HOST, percentText, pillOf, placeText,
  STATES, stateWords, type Filter,
} from "./monitors"
import { Notices } from "./notices"
import { MonitorMenu, type Item } from "./parts"
import type { Monitor, MonitorList, State } from "./types"

const REFRESH_MS = 30_000
const OPEN_REFRESH_MS = 5000
const PAGE_ROWS = 100
// The most monitors one pause takes.
const MOST = 200

const TILES = "grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-4"

function MonitorsLoading() {
  return (
    <div role="status" aria-label="Loading the monitors" className="flex flex-col gap-6">
      <div className={TILES}>
        {[0, 1, 2, 3].map((i) => (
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

function Tiles({ monitors }: { monitors: Monitor[] }) {
  const inState = (state: State) => monitors.filter((m) => m.state === state).length
  const tiles = [
    { state: "up", icon: CircleCheck, figure: inState("up"), caption: "Up" },
    { state: "down", icon: CircleX, figure: inState("down"), caption: "Down" },
    { state: "unmeasured", icon: TriangleAlert, figure: inState("unmeasured"), caption: "Not measured" },
    { state: DUE, icon: FileBadge, figure: monitors.filter(isDue).length, caption: "Certificates due" },
  ]
  return (
    <div className={TILES}>
      {tiles.map(({ state, ...tile }) => (
        <Link key={state} to={{ search: `?state=${state}` }} className="rounded-lg outline-none focus-visible:ring-2 focus-visible:ring-ring">
          <StatTile {...tile} />
        </Link>
      ))}
    </div>
  )
}

type Choice = [value: string, label: string]

// The kit's Select has no empty value.
const ALL = "all"

// named are the hosts that of finds in the monitors, by name. The chosen one stays
// when its last monitor is gone.
function named(monitors: Monitor[], of: (m: Monitor) => Choice, chosen: string, hosts: Host[]): Choice[] {
  const found = new Map(monitors.map(of))
  if (![...found.keys(), "", NO_HOST, DELETED_HOST].includes(chosen)) found.set(chosen, hosts.find((h) => h.id === chosen)?.name ?? "Unknown host")
  found.delete("")
  return [...found].sort(([, a], [, b]) => a.localeCompare(b))
}

interface FiltersProps {
  monitors: Monitor[]
  hosts: Host[]
  filter: Filter
  find: RefObject<HTMLInputElement | null>
  onFilter: (changed: Partial<Filter>) => void
}

function Filters({ monitors, hosts, filter, find, onFilter }: FiltersProps) {
  const id = useId()
  const picker = (name: "state" | "host" | "place", label: string, choices: Choice[]) => (
    <Picker id={`${id}-${name}`} label={label} value={filter[name] || ALL} options={choices} onChange={(v) => onFilter({ [name]: v === ALL ? "" : v })} />
  )
  // On a phone the choices would push the first monitor out of sight.
  const [open, setOpen] = useState(false)
  const chosen = [filter.state, filter.host, filter.place].filter((v) => v !== "").length
  const states = Object.entries(STATES).map(([state, { label }]): Choice => [state, label])
  return (
    <div role="search" aria-label="Monitors" className="grid grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-4">
      <div className="flex min-w-0 items-end gap-2">
        <div className="flex min-w-0 flex-1 flex-col gap-2">
          <Label htmlFor={`${id}-q`}>Find a monitor</Label>
          <Input ref={find} id={`${id}-q`} autoComplete="off" spellCheck={false} value={filter.q} onChange={(e) => onFilter({ q: e.target.value })} />
        </div>
        <Button variant="outline" className="sm:hidden" aria-expanded={open} aria-controls={`${id}-choices`} onClick={() => setOpen(!open)}>
          <ListFilter aria-hidden />
          {chosen === 0 ? "Filter" : `Filter (${chosen})`}
        </Button>
      </div>
      <div id={`${id}-choices`} className={open ? "contents" : "contents max-sm:hidden"}>
        {picker("state", "State", [[ALL, "All states"], ...states, [DUE, "Certificate due"]])}
        {picker("host", "Belongs to", [[ALL, "All hosts"], [NO_HOST, "No host"], ...named(monitors, (m) => [m.hostId, m.hostName], filter.host, hosts)])}
        {picker("place", "Checked from", [
          [ALL, "All hosts"],
          ...(monitors.some((m) => m.placeGone) ? [[DELETED_HOST, "Deleted host"] as Choice] : []),
          ...named(monitors, (m) => [m.placeId, m.placeName], filter.place, hosts),
        ])}
      </div>
    </div>
  )
}

const SMALL = "text-xs text-muted-foreground"
// The words of a cell stand below its figure or pill, at the end of its line in a
// card.
const STACK = "flex flex-col items-start gap-1 @max-3xl:items-end @max-3xl:text-right"
// A share of the frame for each column, so that nine fit beside each other.
const MONITOR = `max-w-[15cqi] ${WRAPPED}`
const WORDS = `max-w-[max(14cqi,9rem)] ${WRAPPED}`
const HOST = `max-w-[11cqi] ${WRAPPED}`
// The columns that go where the frame holds no more than seven. The page of the
// monitor has them too.
const SPARE = "@3xl:@max-[59rem]:hidden"

function menuItems({ state, mayCheck }: Monitor, admin: boolean): Item[] {
  const paused = state === "paused"
  return [...(mayCheck && !paused ? (["check"] as const) : []), ...(admin ? (["edit", paused ? "resume" : "pause", "delete"] as const) : [])]
}

interface RowProps {
  monitor: Monitor
  admin: boolean
  // Whether any row has a menu.
  menu: boolean
  busy: boolean
  onCheck: (m: Monitor) => void
  onAsk: (a: Ask) => void
}

function Row({ monitor: m, admin, menu, busy, onCheck, onAsk }: RowProps) {
  const words = stateWords(m)
  const items = menuItems(m, admin)
  return (
    <TableRow className={STACKED_ROW}>
      <TableCell className="@max-3xl:h-auto @max-3xl:p-0">
        <Link to={encodeURIComponent(m.id)} className={`block font-medium underline-offset-4 hover:underline ${MONITOR}`}>
          {m.name}
        </Link>
        <span className={SMALL}>
          <Truncated text={`${KINDS[m.kind]} · ${m.address}`} width="max(15cqi, 24ch)" />
        </span>
      </TableCell>
      <TableCell data-label="State" className={STACKED_CELL}>
        <div className={STACK}>
          <StatusPill {...pillOf(m)} />
          {words !== "" && <span className={`${WORDS} ${SMALL}`}>{words}</span>}
        </div>
      </TableCell>
      <TableCell data-label="Uptime 30 days" align="end" className={STACKED_CELL}>
        <div className={`${STACK} @3xl:items-end`}>
          <span>{percentText(m.uptime30)}</span>
          {isYounger(m, 30) && <span className={SMALL}>{`since ${dayText(m.createdAt)}`}</span>}
          {m.measured30 !== null && m.measured30 < 99 && <span className={SMALL}>{`${measuredText(m.measured30)} measured`}</span>}
        </div>
      </TableCell>
      <TableCell data-label="Response" align="end" className={`${STACKED_CELL} ${SPARE}`}>
        {m.last?.passed === true ? `${m.last.ms} ms` : "—"}
      </TableCell>
      <TableCell data-label="Certificate" className={STACKED_CELL}>
        {m.certificate === null ? "—" : isDue(m) ? <StatusPill status={LEVELS[m.certificate.level]} label={endText(m.certificate)} /> : endText(m.certificate)}
      </TableCell>
      <TableCell data-label="Checked from" className={STACKED_CELL}>
        <div className={HOST}>{placeText(m)}</div>
      </TableCell>
      <TableCell data-label="Belongs to" className={STACKED_CELL}>
        <div className={HOST}>{m.hostName || "—"}</div>
      </TableCell>
      <TableCell data-label="Checked" className={`${STACKED_CELL} ${SPARE}`}>
        {m.last === null ? "Never" : formatAgo(m.last.at)}
      </TableCell>
      {menu && (
        <TableCell className={`${STACKED_CELL} @max-3xl:empty:hidden`}>
          {items.length > 0 && (
            <div className="flex w-full justify-end">
              <MonitorMenu monitor={m} items={items} busy={busy} onCheck={onCheck} onAsk={onAsk} />
            </div>
          )}
        </TableCell>
      )}
    </TableRow>
  )
}

function MonitorsTable({ monitors, menu, checking, ...row }: Omit<RowProps, "monitor" | "busy"> & { monitors: Monitor[]; checking: string[] }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Monitors" className={`${STACKED_TABLE} @3xl:[&_td]:px-2 @3xl:[&_th]:px-2`}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Monitor</TableHead>
            <TableHead>State</TableHead>
            <TableHead align="end">Uptime 30 days</TableHead>
            <TableHead align="end" className={SPARE}>
              Response
            </TableHead>
            <TableHead>Certificate</TableHead>
            <TableHead>Checked from</TableHead>
            <TableHead>Belongs to</TableHead>
            <TableHead className={SPARE}>Checked</TableHead>
            {menu && (
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            )}
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {monitors.map((m) => (
            <Row key={m.id} monitor={m} menu={menu} busy={checking.includes(m.id)} {...row} />
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

// Bulk pauses and resumes the monitors the filters leave. Paused ones stand last,
// so of too many each button takes those it changes something for. Both go when no
// monitor has the chosen state any more.
function Bulk({ monitors, onAsk }: { monitors: Monitor[]; onAsk: (a: Ask) => void }) {
  const these = monitors.length === 1 ? "this one" : `these ${Math.min(monitors.length, MOST)}`
  return (
    <div className="flex flex-wrap gap-2">
      <LeavingButton busy={false} size="sm" variant="outline" onClick={() => onAsk({ kind: "pause", monitors: monitors.slice(0, MOST) })}>
        {`Pause ${these}`}
      </LeavingButton>
      <LeavingButton busy={false} size="sm" variant="outline" onClick={() => onAsk({ kind: "resume", monitors: monitors.slice(-MOST) })}>
        {`Resume ${these}`}
      </LeavingButton>
    </div>
  )
}

// Monitors is the page below its title once there is a monitor. The address keeps
// the filters.
function Monitors({ list, admin, hosts, onAsk }: { list: MonitorList; admin: boolean; hosts: Host[]; onAsk: (a: Ask) => void }) {
  const { checking, said, check } = useCheckNow()
  const [params, setParams] = useSearchParams()
  const [limit, setLimit] = useState(PAGE_ROWS)
  const find = useRef<HTMLInputElement>(null)
  const filter = filterOf(params)
  const found = matching(list.monitors, filter)
  const ofHost = filter.host !== "" || filter.place !== ""

  function onFilter(changed: Partial<Filter>) {
    const next = Object.entries({ ...filter, ...changed }).filter(([, v]) => v !== "")
    setParams(next, { replace: true })
  }

  return (
    <>
      <Tiles monitors={list.monitors} />
      <Notices list={list} admin={admin} onAsk={onAsk} />
      <section aria-labelledby="monitor-list" className="flex flex-col gap-3">
        <h2 id="monitor-list" className="sr-only">
          Monitor list
        </h2>
        <Filters monitors={list.monitors} hosts={hosts} filter={filter} find={find} onFilter={onFilter} />
        <div className="flex flex-wrap items-center justify-between gap-2">
          <p role="status" className="min-h-5 min-w-0 text-sm wrap-anywhere">
            {said}
          </p>
          {admin && ofHost && found.length > 0 && <Bulk monitors={found} onAsk={onAsk} />}
        </div>
        {found.length === 0 ? (
          <Empty
            icon={SearchX}
            title="No monitor matches"
            action={
              <Button
                variant="outline"
                onClick={() => {
                  // The button goes, and the focus would go with it.
                  find.current?.focus()
                  setParams([], { replace: true })
                }}
              >
                Clear
              </Button>
            }
          />
        ) : (
          <>
            <MonitorsTable monitors={found.slice(0, limit)} admin={admin} menu={admin || list.monitors.some((m) => m.mayCheck)} checking={checking} onCheck={(m) => void check(m)} onAsk={onAsk} />
            {found.length > PAGE_ROWS && (
              <ShowMore shown={Math.min(limit, found.length)} of={found.length} thing="monitors" more={limit < found.length} onMore={() => setLimit(limit + PAGE_ROWS)} />
            )}
          </>
        )}
      </section>
    </>
  )
}

// MonitorsPage is the list of the monitors the caller may see.
export function MonitorsPage() {
  usePageTitle("Monitors")
  const admin = isAdmin(useSession().session)
  const { hosts, none, ready } = useSeenHosts()
  const list = useQuery({
    queryKey: LIST_KEY,
    queryFn: () => readAction<MonitorList>("monitors.monitor.list", 1),
    enabled: ready,
    refetchInterval: ({ state }) => (state.data?.monitors.some(isOpen) === true ? OPEN_REFRESH_MS : REFRESH_MS),
  })
  const asked = useAsk()
  const empty = list.data?.monitors.length === 0

  // The first monitor takes the button from the middle of the page to its top.
  const button = useRef<HTMLButtonElement>(null)
  const add = { [FALLBACK_FOCUS]: "", onClick: () => asked.ask({ kind: "add" }), children: "Add monitor" }
  let body
  if (none) body = <NoHosts />
  else {
    body = (
      <>
        <ReadState what="the monitors" read={list} loading={<MonitorsLoading />} />
        {empty && (
          <Empty
            icon={Activity}
            heading="Monitor list"
            title={admin ? "No monitors yet" : "No monitors on your hosts"}
            description={admin ? "Add a website, a port, a certificate or a ping." : undefined}
            action={admin ? <LeavingButton busy={false} next={button} {...add} /> : undefined}
          />
        )}
        {list.data !== undefined && !empty && <Monitors list={list.data} admin={admin} hosts={hosts} onAsk={asked.ask} />}
      </>
    )
  }

  return (
    <div className="flex flex-col gap-6">
      <SectionHeader
        level={1}
        icon={Activity}
        title="Monitors"
        description={admin ? "Websites, services and certificates, checked from your hosts." : "Websites and services of the hosts you can see."}
        actions={
          admin ? (
            <>
              <Button variant="outline" onClick={() => asked.ask({ kind: "suggest" })}>
                Suggest monitors
              </Button>
              {!empty && <Button ref={button} {...add} />}
            </>
          ) : undefined
        }
      />
      {body}
      <MonitorDialogs asked={asked} list={list.data} />
    </div>
  )
}
