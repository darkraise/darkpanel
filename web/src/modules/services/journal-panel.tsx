import { memo, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { ArrowDown, ScrollText } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { Switch } from "darkraise-ui/components/switch"
import { Picker } from "@/components/form-dialog"
import { errorMessage, readAction } from "@/api/client"
import { Empty } from "@/components/visual/empty"
import { StatusPill } from "@/components/visual/status-pill"
import { StreamEndNotice } from "@/modules/docker/stream-end"
import { streamEnd, streamUrl, type StreamEnd } from "@/modules/docker/stream"
import { FIRST_LINES, MAX_LINES, reconnectDelay, resume, RESUME_LINES, type JournalEntry, type JournalLine } from "./journal"

const PRIORITIES = ["emerg", "alert", "crit", "err", "warning", "notice", "info", "debug"]
const SINCE: [string, string, number][] = [
  ["15m", "Last 15 minutes", 15 * 60],
  ["1h", "Last hour", 3600],
  ["1d", "Last day", 86400],
  ["all", "Any time", 0],
]
// The choice that starts where the page that opens the journal says.
const FROM = "from"

const DRAW_MS = 100
// A stream that lasted this long was no failure to connect.
const STEADY_MS = 10_000

type FollowStatus = "connecting" | "following" | "reconnecting" | "ended"

interface Filters {
  unit: string
  priority: string // "" for every priority
  since: string
  from?: string
}

function params(f: Filters, now: number): Record<string, string> {
  const p: Record<string, string> = {}
  if (f.unit !== "") p.unit = f.unit
  if (f.priority !== "") p.priority = f.priority
  const window = SINCE.find(([id]) => id === f.since)?.[2] ?? 0
  if (window > 0) p.since = String(Math.floor(now / 1000) - window)
  if (f.since === FROM && f.from !== undefined) p.since = String(Math.floor(Date.parse(f.from) / 1000))
  return p
}

interface Followed {
  lines: JournalLine[]
  status: FollowStatus
  end: StreamEnd | null
  goOn: () => void
}

// useFollow follows the journal with f, reconnecting a dropped stream with a
// growing delay from the last entry it holds. A stream that the host or the
// controller ended goes on with goOn, or by itself after its time ran out and
// after an error once it had begun, such as a restart of the agent. A stream
// without a line has begun when it lasted: a refusal comes at once.
function useFollow(hostId: string, f: Filters, on: boolean): Followed {
  const [lines, setLines] = useState<JournalLine[]>([])
  const [status, setStatus] = useState<FollowStatus>("connecting")
  const [end, setEnd] = useState<StreamEnd | null>(null)
  const goOn = useRef(() => {})
  const key = `${hostId} ${f.unit} ${f.priority} ${f.since} ${f.from ?? ""} ${String(on)}`
  const [seen, setSeen] = useState(key)
  if (seen !== key) {
    setSeen(key)
    setLines([])
    setStatus("connecting")
    setEnd(null)
  }

  useEffect(() => {
    if (!on) return
    let live = true
    let source: EventSource | null = null
    let timer: ReturnType<typeof setTimeout> | undefined
    let draw: ReturnType<typeof setTimeout> | undefined
    let failures = 0
    let held: JournalLine[] = []
    let nextId = 0
    const open = () => {
      const p = params(f, Date.now())
      const last = held[held.length - 1]
      let resuming = last !== undefined
      let began = false
      const opened = Date.now()
      const steady = () => Date.now() - opened > STEADY_MS
      const again = () => {
        if (steady()) failures = 0
        setStatus("reconnecting")
        timer = setTimeout(open, reconnectDelay(failures++))
      }
      if (last !== undefined) {
        p.since = String(Math.floor(last.time / 1_000_000))
        p.lines = String(RESUME_LINES)
      }
      source = new EventSource(streamUrl(hostId, "services", "journal-follow", p))
      source.addEventListener("data", (event) => {
        if (!live) return
        let entry: JournalEntry
        try {
          entry = JSON.parse((event as MessageEvent<string>).data) as JournalEntry
        } catch {
          return
        }
        const line: JournalLine = { ...entry, id: nextId++ }
        if (resuming) {
          resuming = false
          const kept = resume(held, entry)
          held = kept.held
          line.gap = kept.gap
        }
        held = [...held.slice(1 - MAX_LINES), line]
        began = true
        setStatus("following")
        // A burst brings thousands of lines a second; drawing each one would
        // leave the page behind the stream.
        if (draw !== undefined) return
        setLines(held)
        draw = setTimeout(() => {
          draw = undefined
          setLines(held)
        }, DRAW_MS)
      })
      source.addEventListener("open", () => {
        if (live) setStatus("following")
      })
      source.addEventListener("end", (event) => {
        if (!live) return
        source?.close()
        const ended = streamEnd(event)
        if (ended.reason === "expired" || (ended.reason === "error" && (began || steady()))) return again()
        setEnd(ended)
        setStatus("ended")
      })
      source.addEventListener("error", () => {
        if (!live) return
        source?.close()
        again()
      })
    }
    goOn.current = () => {
      setEnd(null)
      setStatus("connecting")
      open()
    }
    open()
    return () => {
      live = false
      clearTimeout(timer)
      clearTimeout(draw)
      source?.close()
    }
    // f's fields are in key.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key])

  const resumeNow = () => goOn.current()
  return seen === key ? { lines, status, end, goOn: resumeNow } : { lines: [], status: "connecting", end: null, goOn: resumeNow }
}

function time(us: number): string {
  return new Date(us / 1000).toLocaleTimeString([], { hour12: false })
}

// Line is one entry; memo spares the thousands in view when some are added.
const Line = memo(function Line({ line: e }: { line: JournalLine }) {
  return (
    <>
      {e.gap === true && <li className="my-1 border-y border-border py-1 text-muted-foreground">Lines may be missing here: too many came at once.</li>}
      <li className="grid grid-cols-[9ch_8ch_minmax(0,1fr)] gap-x-2 @xl:grid-cols-[9ch_8ch_minmax(0,16ch)_1fr]">
        <span>{time(e.time)}</span>
        <span>{e.priority === null ? "" : (PRIORITIES[e.priority] ?? String(e.priority))}</span>
        <span className="truncate" title={e.unit}>
          {/* What systemd itself says comes from the scope that it runs in. */}
          {e.unit === "init.scope" ? "systemd" : (e.unit ?? "")}
        </span>
        {/* In a frame under 36rem the message takes its own line, full
            width: the frame, not the viewport, decides, because the
            sidebar takes a third of a 768 px screen. */}
        <span className="col-span-3 break-all whitespace-pre-wrap @xl:col-span-1">{e.truncated ? `${e.message}… (truncated)` : e.message}</span>
      </li>
    </>
  )
})

function Lines({ entries, follow, onPaused }: { entries: JournalLine[]; follow: boolean; onPaused: (paused: boolean) => void }) {
  const box = useRef<HTMLDivElement>(null)
  const pinned = useRef(true)
  useLayoutEffect(() => {
    const el = box.current
    if (el !== null && follow && pinned.current) el.scrollTop = el.scrollHeight
  }, [entries, follow])
  return (
    <div
      ref={box}
      role="log"
      aria-label="Journal entries"
      aria-live="off"
      tabIndex={0}
      onScroll={(e) => {
        const el = e.currentTarget
        const bottom = el.scrollHeight - el.scrollTop - el.clientHeight <= 4
        pinned.current = bottom
        if (follow) onPaused(!bottom)
      }}
      className="max-h-[max(16rem,calc(100dvh-20rem))] overflow-auto rounded-md bg-muted p-3 font-mono text-xs"
    >
      <ol className="@container">
        {entries.map((e) => (
          <Line key={e.id} line={e} />
        ))}
      </ol>
    </div>
  )
}

export interface JournalPanelProps {
  hostId: string
  unit: string
  // Without it the journal stays with unit, and the panel has no field for another.
  onUnitChange?: (unit: string) => void
  // A time to start from, offered under label beside the usual ranges and chosen first.
  from?: { time: string; label: string }
  // The range chosen first where from is not given.
  range?: string
}

// JournalPanel lists journal entries by unit, priority and time, and follows
// new ones (UI-2, UX-3).
export function JournalPanel({ hostId, unit, onUnitChange, from, range = "1h" }: JournalPanelProps) {
  const [priority, setPriority] = useState("6")
  const [since, setSince] = useState(from === undefined ? range : FROM)
  const [follow, setFollow] = useState(true)
  const [paused, setPaused] = useState(false)
  const [jump, setJump] = useState(0)
  const filters: Filters = { unit, priority, since, from: from?.time }
  const followed = useFollow(hostId, filters, follow)
  const page = useQuery({
    queryKey: ["journal", hostId, unit, priority, since, from?.time],
    queryFn: () => readAction<{ entries: JournalEntry[]; more: boolean }>("services.journal.query", 1, { ...numeric(params(filters, Date.now())) }, hostId),
    enabled: !follow,
  })
  const read = page.data?.entries
  const readLines = useMemo(() => [...(read ?? [])].reverse().map((e, id) => ({ ...e, id })), [read])
  const entries = follow ? followed.lines : readLines

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-end gap-3">
        {onUnitChange !== undefined && (
          <div className="flex flex-col gap-2">
            <Label htmlFor="journal-unit">Unit</Label>
            <Input id="journal-unit" value={unit} placeholder="Every unit" onChange={(e) => onUnitChange(e.target.value.trim())} />
          </div>
        )}
        <div className="w-60">
          <Picker
            id="journal-priority"
            label="Priority"
            value={priority === "" ? "all" : priority}
            options={[["all", "Every priority"], ...PRIORITIES.map((p, i): [string, string] => [String(i), `${p.charAt(0).toUpperCase()}${p.slice(1)} and more urgent`])]}
            onChange={(v) => setPriority(v === "all" ? "" : v)}
          />
        </div>
        <div className="w-40">
          <Picker id="journal-since" label="Since" value={since} options={[...(from === undefined ? [] : [[FROM, from.label] as [string, string]]), ...SINCE.map(([id, label]): [string, string] => [id, label])]} onChange={setSince} />
        </div>
        <div className="flex items-center gap-2 pb-2">
          <Switch
            id="journal-follow"
            checked={follow}
            onCheckedChange={(on) => {
              setFollow(on)
              setPaused(false)
            }}
          />
          <Label htmlFor="journal-follow">Follow</Label>
        </div>
      </div>
      {follow && followed.status === "following" && !paused && (
        <div>
          <StatusPill status="ok" label="Following" />
        </div>
      )}
      {follow && followed.status === "reconnecting" && (
        <div>
          <StatusPill status="warn" label="Reconnecting…" live />
        </div>
      )}
      {follow && followed.end !== null && <StreamEndNotice end={followed.end} done="The journal stream ended." onReconnect={followed.goOn} />}
      {follow && paused && (
        <Alert role="status">
          <AlertDescription className="flex flex-wrap items-center gap-2">
            Following paused
            <Button
              size="sm"
              variant="outline"
              onClick={() => {
                setPaused(false)
                setJump((n) => n + 1)
              }}
            >
              <ArrowDown aria-hidden="true" />
              Jump to latest
            </Button>
          </AlertDescription>
        </Alert>
      )}
      {!follow && page.isPending ? (
        <div className="flex flex-col gap-2" role="status" aria-label="Loading the journal">
          <Skeleton className="h-5 w-full" />
          <Skeleton className="h-5 w-full" />
        </div>
      ) : !follow && page.isError ? (
        <Alert variant="destructive" role="alert">
          <AlertDescription className="flex flex-col items-start gap-2">
            <span>{`Couldn't load the journal: ${errorMessage(page.error)}`}</span>
            <Button size="sm" variant="outline" onClick={() => void page.refetch()}>
              Retry
            </Button>
          </AlertDescription>
        </Alert>
      ) : entries.length === 0 && follow && followed.status === "connecting" ? (
        <div className="flex flex-col gap-2" role="status" aria-label="Connecting to the journal">
          <Skeleton className="h-5 w-full" />
          <Skeleton className="h-5 w-full" />
        </div>
      ) : entries.length === 0 ? (
        <Empty icon={ScrollText} title="No journal entries match" description="Widen the priority or the time range." />
      ) : (
        <>
          <Lines key={jump} entries={entries} follow={follow} onPaused={setPaused} />
          {follow && <p className="text-xs text-muted-foreground">{`Starts with the last ${FIRST_LINES} lines; the last ${MAX_LINES} stay in view.`}</p>}
          {!follow && page.data?.more === true && (
            <p className="text-xs text-muted-foreground">{`Only the last ${entries.length} lines are shown. Choose a unit or a shorter time for others.`}</p>
          )}
        </>
      )}
    </div>
  )
}

// numeric turns the stream's string parameters into the query's numbers.
function numeric(p: Record<string, string>): Record<string, string | number> {
  const out: Record<string, string | number> = { ...p }
  if (p.priority !== undefined) out.priority = Number(p.priority)
  if (p.since !== undefined) out.since = Number(p.since)
  return out
}
