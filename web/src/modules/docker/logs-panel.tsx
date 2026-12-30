import { Checkbox } from "darkraise-ui/components/checkbox"
import { Label } from "darkraise-ui/components/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "darkraise-ui/components/select"
import { useEffect, useEffectEvent, useLayoutEffect, useRef, useState } from "react"
import { StreamEndNotice } from "./stream-end"
import { streamUrl, useStream } from "./stream"
import { DOCKER_MODULE } from "./types"
import type { LogEvent } from "./types"

const MAX_LINES = 1000
const TAILS = ["50", "200", String(MAX_LINES)]

// What a program writes for the colours, the links and the title of a terminal: the
// sequences that start with ESC [ or ESC ], and those of two characters.
// eslint-disable-next-line no-control-regex -- they are control characters
const ESCAPES = /\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\^_])/g

const lineText = (text: string) => text.replace(/\r?\n$/, "").replace(ESCAPES, "")

function LogFeed({
  hostId,
  containerId,
  follow,
  tail,
  onReconnect,
  onEnd,
}: {
  hostId: string
  containerId: string
  follow: boolean
  tail: string
  onReconnect?: () => void
  onEnd: () => void
}) {
  const params: Record<string, string> = { container: containerId, tail }
  if (follow) params.live = "true"
  const { events, dropped, end } = useStream<LogEvent>(streamUrl(hostId, DOCKER_MODULE, "logs", params), MAX_LINES)
  const tell = useEffectEvent(onEnd)
  const ended = end?.reason === "done"
  useEffect(() => {
    if (ended) tell()
  }, [ended])
  const box = useRef<HTMLDivElement>(null)
  // Whoever scrolls up reads on undisturbed until they are back at the end.
  const pinned = useRef(true)
  useLayoutEffect(() => {
    const el = box.current
    if (el !== null && follow && pinned.current) el.scrollTop = el.scrollHeight
  }, [events, follow])

  return (
    <>
      {dropped && <p className="text-xs text-muted-foreground">{`Only the last ${MAX_LINES} lines are kept here. On the host, docker logs has them all.`}</p>}
      <div
        ref={box}
        onScroll={(e) => {
          const el = e.currentTarget
          pinned.current = el.scrollHeight - el.scrollTop - el.clientHeight <= 4
        }}
        role="log"
        aria-label="Container logs"
        aria-live="off"
        tabIndex={0}
        className="max-h-96 overflow-auto rounded-md bg-muted p-3 font-mono text-xs"
      >
        {events.map((event, i) => (
          <div key={i} data-stream={event.stream} className={event.stream === "stderr" ? "whitespace-pre-wrap text-destructive-text" : "whitespace-pre-wrap"}>
            {lineText(event.text)}
          </div>
        ))}
      </div>
      {events.length === 0 && end === null && <p className="text-sm text-muted-foreground">Waiting for output</p>}
      {events.length === 0 && end !== null && <p className="text-sm text-muted-foreground">No log output.</p>}
      {end !== null && <StreamEndNotice end={end} done="The log ended." onReconnect={onReconnect} />}
    </>
  )
}

// onEnd hears that the log has ended, as it does when the container stops. The lines of
// one that is gone stay, with nothing that would read them anew.
export function LogsPanel({ hostId, containerId, gone = false, onEnd = () => undefined }: { hostId: string; containerId: string; gone?: boolean; onEnd?: () => void }) {
  const [follow, setFollow] = useState(true)
  const [tail, setTail] = useState("200")
  const [attempt, setAttempt] = useState(0)

  return (
    <div className="flex flex-col gap-3">
      <div hidden={gone} className="flex items-center gap-4">
        <div className="flex items-center gap-2">
          <Checkbox id="logs-follow" checked={follow} onCheckedChange={(checked) => setFollow(checked === true)} />
          <Label htmlFor="logs-follow">Follow</Label>
        </div>
        <div className="flex items-center gap-2">
          <Label htmlFor="logs-tail">Tail</Label>
          <Select value={tail} onValueChange={setTail}>
            <SelectTrigger id="logs-tail" className="w-24">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {TAILS.map((t) => (
                <SelectItem key={t} value={t}>
                  {t}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
      </div>
      <LogFeed
        key={attempt}
        hostId={hostId}
        containerId={containerId}
        follow={follow}
        tail={tail}
        onReconnect={gone ? undefined : () => setAttempt((a) => a + 1)}
        onEnd={onEnd}
      />
    </div>
  )
}
