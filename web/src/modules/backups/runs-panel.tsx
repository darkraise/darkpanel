import { useState, type RefObject } from "react"
import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { readAction } from "@/api/client"
import { Loading, LoadError, SectionTitle, ShowMore } from "@/components/section"
import { StatusPill } from "@/components/visual/status-pill"
import { formatBytes, formatTime } from "@/lib/format"
import { backupsKey, KIND_TEXT, runStatus, sourceName, type Run, type SnapshotRun } from "./backups"

const PAGE = 10

const ENDED: Record<string, string> = { failed: "The run failed", partial: "Some sources failed", skipped: "The run was skipped" }

// headline says how a run with an error ended. A partial run whose sources all
// succeeded failed in what comes after them: its retention or its check.
function headline(run: Run, label: string): string {
  if (run.state === "partial" && run.snapshots.every((s) => s.state === "succeeded")) return "The sources are stored, but a later step failed"
  return ENDED[run.state] ?? label
}

// span is a run's start and end; an end on the same day is its time alone.
function span(run: Run): string {
  const start = formatTime(run.start)
  const end = formatTime(run.end)
  const day = start.slice(0, start.lastIndexOf(" ") + 1)
  return `${start} to ${end.startsWith(day) ? end.slice(day.length) : end}`
}

function SnapshotLine({ s, cause }: { s: SnapshotRun; cause?: string }) {
  const [status, label] = runStatus(s.state)
  const own = [s.errorCode, s.cause].filter((v) => (v ?? "") !== "").join(": ")
  return (
    <li className="flex flex-col gap-1">
      <div className="flex flex-wrap items-center gap-2">
        <StatusPill status={status} label={label} />
        <span className="min-w-0 wrap-anywhere">{`${KIND_TEXT[s.kind]} ${sourceName(s)}`}</span>
        {s.state !== "failed" && <span className="text-muted-foreground">{`${s.files} ${s.files === 1 ? "file" : "files"}, ${formatBytes(s.bytesAdded)} added`}</span>}
      </div>
      {own !== "" && s.cause !== cause && <p className="font-mono text-xs wrap-anywhere text-muted-foreground">{own}</p>}
    </li>
  )
}

function RunItem({ run }: { run: Run }) {
  const [status, label] = runStatus(run.state)
  const code = run.errorCode ?? ""
  const cause = run.cause ?? ""
  return (
    <li className="flex flex-col gap-2 rounded-md border border-border p-3">
      <div className="flex flex-wrap items-center gap-2 text-sm">
        <StatusPill status={status} label={label} />
        <span className="text-muted-foreground">{span(run)}</span>
      </div>
      {run.snapshots.length > 0 && (
        <ul className="flex flex-col gap-1 text-sm">
          {run.snapshots.map((s, i) => (
            <SnapshotLine key={`${s.kind} ${s.source} ${i}`} s={s} cause={run.cause} />
          ))}
        </ul>
      )}
      {(code !== "" || cause !== "") && (
        <Alert variant={run.state === "failed" ? "destructive" : "warning"}>
          <AlertTitle as="h4">{`${headline(run, label)}${code === "" ? "" : `: ${code}`}`}</AlertTitle>
          {cause !== "" && <AlertDescription className="font-mono text-xs wrap-anywhere">{cause}</AlertDescription>}
        </Alert>
      )}
    </li>
  )
}

// RunsPanel lists a plan's runs, newest first, with each snapshot's outcome.
// The read answers all the runs the host keeps, 200 at most, oldest first.
export function RunsPanel({ hostId, plan, ref, onClose }: { hostId: string; plan: string; ref: RefObject<HTMLElement | null>; onClose: () => void }) {
  const [shown, setShown] = useState(PAGE)
  const list = useQuery({
    queryKey: backupsKey(hostId, "run.list", plan),
    queryFn: () => readAction<{ runs: Run[] }>("backups.run.list", 1, { plan }, hostId),
  })
  const runs = list.data === undefined ? [] : [...list.data.runs].reverse()
  return (
    <section ref={ref} tabIndex={-1} aria-labelledby="backup-runs" className="flex flex-col gap-3 rounded-md outline-none focus-visible:ring-2 focus-visible:ring-ring">
      <SectionTitle
        id="backup-runs"
        title={`Runs of ${plan}`}
        action={
          <Button size="sm" variant="outline" onClick={onClose}>
            Close runs
          </Button>
        }
      />
      {list.isPending ? (
        <Loading label="Loading the runs" />
      ) : list.isError ? (
        <LoadError what="the runs" error={list.error} onRetry={() => void list.refetch()} />
      ) : runs.length === 0 ? (
        <p className="text-sm text-muted-foreground">No runs yet.</p>
      ) : (
        <>
          <ul aria-label={`Runs of ${plan}`} className="flex flex-col gap-3">
            {runs.slice(0, shown).map((r) => (
              <RunItem key={r.id} run={r} />
            ))}
          </ul>
          {runs.length > PAGE && <ShowMore shown={Math.min(shown, runs.length)} thing="runs" more={runs.length > shown} onMore={() => setShown((n) => n + PAGE)} />}
        </>
      )}
    </section>
  )
}
