import { useRef, useState } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { CalendarClock, MoreHorizontal, Plus } from "lucide-react"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { toast } from "darkraise-ui/components/sonner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { errorMessage, HOSTS_QUERY_KEY, listHosts } from "@/api/client"
import type { Change } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import { DeleteItem } from "@/components/delete-item"
import { Empty } from "@/components/visual/empty"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import { formatAgo, formatTime, zoneNote } from "@/lib/format"
import { FALLBACK_FOCUS, useFocusFallback, useMenuDialogFocus } from "@/lib/return-focus"
import { applied } from "@/lib/users"
import { JournalSheet } from "@/modules/services/journal-sheet"
import { useCanOnHost } from "@/session/can"
import { JobForm, type JobInput } from "./job-form"
import { jobList, jobUnit, lastResult, type Job, type JobList } from "./jobs"
import { scheduleText } from "./schedule"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE, STACKED_WIDE_CELL } from "@/lib/table"

// Pending is one change a menu or the form asks for, planned in ChangeDialog.
interface Pending {
  action: string
  title: string
  input: Record<string, unknown>
  done: string
  // The job as it was before a run was asked for.
  job?: Job
}

const RUN = "jobs.job.run"

type Pick = Pending | "edit" | "output"

function menuOf(job: Job): [string, Pick][] {
  const s = job.slug
  return [
    ["Run now", { action: RUN, title: `Run ${s} now`, input: { slug: s }, done: `${s} started`, job }],
    ["View output", "output"],
    ["Edit", "edit"],
    job.enabled
      ? ["Disable", { action: "jobs.job.disable", title: `Disable ${s}`, input: { slug: s }, done: `${s} disabled` }]
      : ["Enable", { action: "jobs.job.enable", title: `Enable ${s}`, input: { slug: s }, done: `${s} enabled` }],
  ]
}

function JobMenu({ job, onPick }: { job: Job; onPick: (j: Job, p: Pick) => void }) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus((p: Pick) => onPick(job, p))
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} variant="ghost" size="icon" aria-label={`Actions for ${job.slug}`}>
          <MoreHorizontal aria-hidden="true" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        {menuOf(job).map(([label, item]) => (
          <DropdownMenuItem key={label} onSelect={() => pick(item)}>
            {label}
          </DropdownMenuItem>
        ))}
        <DeleteItem onSelect={() => pick({ action: "jobs.job.delete", title: `Delete ${job.slug}`, input: { slug: job.slug }, done: `${job.slug} deleted` })}>Delete</DeleteItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function JobsTable({ jobs, admin, onPick }: { jobs: Job[]; admin: boolean; onPick: (j: Job, p: Pick) => void }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Darkpanel jobs" ref={focusableScroller("Darkpanel jobs table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Schedule</TableHead>
            <TableHead>User</TableHead>
            <TableHead>Last result</TableHead>
            <TableHead>Next run</TableHead>
            {admin && (
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            )}
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {jobs.map((j) => {
            const [status, label] = lastResult(j)
            const words = scheduleText(j.schedule)
            return (
              <TableRow key={j.slug} className={STACKED_ROW}>
                <TableCell data-label="Name" className={`max-w-[24rem] min-w-40 whitespace-normal wrap-anywhere ${STACKED_WIDE_CELL}`}>
                  <span className="font-mono text-sm">{j.slug}</span>
                  {(j.description ?? "") !== "" && <span className="block text-xs text-muted-foreground">{j.description}</span>}
                  {(j.command ?? "") !== "" && <span className="block max-w-48 truncate font-mono text-xs text-muted-foreground md:max-w-96" title={j.command}>{j.command}</span>}
                </TableCell>
                <TableCell data-label="Schedule" className={STACKED_WIDE_CELL}>
                  {words !== "" && <span className="block">{words}</span>}
                  <span className="block font-mono text-xs text-muted-foreground">{j.schedule}</span>
                </TableCell>
                <TableCell data-label="User" className={STACKED_CELL}>{j.user}</TableCell>
                <TableCell data-label="Last result" className={STACKED_CELL}>
                  <span className="flex flex-col items-start @max-3xl:items-end">
                    <StatusPill status={status} label={label} />
                    {(j.lastStart ?? "") !== "" && (
                      <span className="text-xs text-muted-foreground" title={formatTime(j.lastStart ?? null)}>
                        {j.running ? `Started ${formatAgo(j.lastStart ?? "").toLowerCase()}` : formatAgo(j.lastStart ?? "")}
                      </span>
                    )}
                  </span>
                </TableCell>
                <TableCell data-label="Next run" className={`whitespace-nowrap ${STACKED_CELL}`}>{!j.enabled ? "Disabled" : (j.nextRun ?? "") === "" ? "—" : formatTime(j.nextRun ?? null)}</TableCell>
                {admin && (
                  <TableCell className={STACKED_CELL}>
                    <JobMenu job={j} onPick={onPick} />
                  </TableCell>
                )}
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
    </div>
  )
}

function OtherTasks({ list }: { list: JobList }) {
  if (list.timers.length === 0 && list.cron.length === 0) return null
  return (
    <section aria-labelledby="jobs-other" className="flex flex-col gap-2">
      <h3 id="jobs-other" className="text-sm font-semibold">
        Other scheduled tasks
      </h3>
      <p className="text-xs text-muted-foreground">Timers and cron entries outside Darkpanel; change them in their files.</p>
      <div className={STACKED_FRAME}>
        <Table aria-label="Other scheduled tasks" ref={focusableScroller("Other scheduled tasks table")} className={STACKED_TABLE}>
          <TableHeader className={STACKED_HEAD}>
            <TableRow>
              <TableHead>Task</TableHead>
              <TableHead>Schedule</TableHead>
              <TableHead>User</TableHead>
              <TableHead>Source</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={STACKED_BODY}>
            {list.timers.map((t) => (
              <TableRow key={t.name} className={STACKED_ROW}>
                <TableCell data-label="Task" className={`min-w-40 whitespace-normal wrap-anywhere font-mono text-xs ${STACKED_WIDE_CELL}`}>{t.name}</TableCell>
                <TableCell data-label="Schedule" className={`whitespace-nowrap ${STACKED_CELL}`}>{(t.nextRun ?? "") === "" ? "Not scheduled" : `Next ${formatTime(t.nextRun ?? null)}`}</TableCell>
                <TableCell data-label="User" className={STACKED_CELL}>root</TableCell>
                <TableCell data-label="Source" className={`min-w-40 whitespace-normal wrap-anywhere font-mono text-xs ${STACKED_WIDE_CELL}`}>{t.source}</TableCell>
              </TableRow>
            ))}
            {list.cron.map((c, i) => (
              <TableRow key={`${c.source}-${i}`} className={STACKED_ROW}>
                <TableCell data-label="Task" className={`max-w-[24rem] min-w-40 whitespace-normal wrap-anywhere font-mono text-xs ${STACKED_WIDE_CELL}`}>{c.command ?? "Cron entry"}</TableCell>
                <TableCell data-label="Schedule" className={`font-mono text-xs ${STACKED_CELL}`}>{c.schedule}</TableCell>
                <TableCell data-label="User" className={STACKED_CELL}>{c.user}</TableCell>
                <TableCell data-label="Source" className={`min-w-40 whitespace-normal wrap-anywhere font-mono text-xs ${STACKED_WIDE_CELL}`}>{c.source}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </section>
  )
}

// RunOutcome follows the run that was started, which goes on after its change is completed.
function RunOutcome({ hostId, before, onOutput }: { hostId: string; before: Job; onOutput: (job: Job) => void }) {
  const waits = (list?: JobList) => {
    const now = list?.jobs.find((j) => j.slug === before.slug)
    return now !== undefined && (now.running || now.lastStart === before.lastStart)
  }
  const list = useQuery({ ...jobList(hostId), refetchInterval: (q) => (waits(q.state.data) ? 2000 : false) })
  const job = list.data?.jobs.find((j) => j.slug === before.slug)
  if (job === undefined) return null
  const [status, label] = waits(list.data) ? (["info", "Running"] as const) : lastResult(job)
  return (
    <div className="flex flex-wrap items-center gap-2 rounded-md border border-border p-3">
      <span className="text-sm">This run</span>
      <StatusPill status={status} label={label} live />
      <Button size="sm" variant="outline" className="ms-auto" onClick={() => onOutput(job)}>
        View output
      </Button>
    </div>
  )
}

function Loading() {
  return (
    <div className="flex flex-col gap-2" role="status" aria-label="Loading the jobs">
      {[0, 1, 2].map((i) => (
        <Skeleton key={i} className="h-10 w-full" />
      ))}
    </div>
  )
}

// JobsPage is the Jobs tab (UI-7, UX-10): Darkpanel's jobs, which admins add,
// change and run, and the host's other timers and cron entries read-only.
export function JobsPage({ hostId }: { hostId: string }) {
  const admin = useCanOnHost("admin")
  const client = useQueryClient()
  // Nothing tells the page that a run ended.
  const list = useQuery({ ...jobList(hostId), refetchInterval: (q) => (q.state.data?.jobs.some((j) => j.running) === true ? 5000 : false) })
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const zone = zoneNote(list.data?.timeZone)
  const hostName = hosts.data?.hosts.find((h) => h.id === hostId)?.name ?? hostId
  const [form, setForm] = useState<{ job?: Job; round?: number } | null>(null)
  const [pending, setPending] = useState<Pending | null>(null)
  // The job as it was when its output was opened: another run does not move the range.
  const [output, setOutput] = useState<Job | null>(null)
  useFocusFallback(form !== null || pending !== null || output !== null)

  function onPick(job: Job, p: Pick) {
    if (p === "edit") setForm({ job })
    else if (p === "output") setOutput(job)
    else setPending(p)
  }

  // Whether the reviewed change applied: only then does the form close.
  const done = useRef(false)

  function review(input: JobInput, job?: Job) {
    done.current = false
    setPending(
      job === undefined
        ? { action: "jobs.job.create", title: `Add ${input.slug}`, input: { ...input }, done: `${input.slug} added` }
        : { action: "jobs.job.update", title: `Change ${input.slug}`, input: { ...input }, done: `${input.slug} changed` },
    )
  }

  const jobs = list.data?.jobs ?? []
  const failed = jobs.filter((j) => lastResult(j)[0] === "error").length
  const addButton = (
    <Button {...{ [FALLBACK_FOCUS]: "" }} onClick={() => setForm({})}>
      <Plus aria-hidden="true" />
      Add job
    </Button>
  )

  return (
    <div className="flex flex-col gap-6">
      <SectionHeader
        icon={CalendarClock}
        title="Jobs"
        status={jobs.length === 0 ? undefined : failed > 0 ? { status: "error", label: `${failed} failed` } : { status: "ok", label: "None failed" }}
        actions={admin && jobs.length > 0 ? addButton : undefined}
      />
      {list.isPending ? (
        <Loading />
      ) : list.isError ? (
        <Alert variant="destructive" role="alert">
          <AlertTitle as="h3">Couldn't load the jobs</AlertTitle>
          <AlertDescription className="flex flex-col items-start gap-2">
            {errorMessage(list.error)}
            <Button size="sm" variant="outline" onClick={() => void list.refetch()}>
              Try again
            </Button>
          </AlertDescription>
        </Alert>
      ) : (
        <>
          {list.data.jobs.length === 0 ? (
            <Empty icon={CalendarClock} title="No Darkpanel jobs yet" description="A job runs a command on a schedule as the user you pick." action={admin ? addButton : undefined} />
          ) : (
            <JobsTable jobs={list.data.jobs} admin={admin} onPick={onPick} />
          )}
          <OtherTasks list={list.data} />
          {zone !== null && <p className="text-xs text-muted-foreground">{zone}</p>}
        </>
      )}
      {output !== null && (
        <JournalSheet
          hostId={hostId}
          title={`Output of ${output.slug}`}
          description="What its runs wrote."
          unit={jobUnit(output.slug)}
          from={(output.lastStart ?? "") === "" ? undefined : { time: output.lastStart ?? "", label: "The last run" }}
          range="all"
          onClose={() => setOutput(null)}
        />
      )}
      {form !== null && (
        <JobForm
          key={form.round}
          hostId={hostId}
          hostName={hostName}
          job={form.job}
          hidden={pending !== null}
          onCancel={() => setForm(null)}
          onReview={(input) => review(input, form.job)}
          onReload={(job) => setForm({ job, round: (form.round ?? 0) + 1 })}
        />
      )}
      {pending !== null && (
        <ChangeDialog
          open
          onOpenChange={(open) => {
            if (open) return
            setPending(null)
            if (done.current) setForm(null)
          }}
          title={pending.title}
          target={{ name: pending.action, version: 1, hostId, module: "jobs" }}
          input={pending.input}
          after={
            pending.job !== undefined && (
              <RunOutcome
                hostId={hostId}
                before={pending.job}
                onOutput={(job) => {
                  setPending(null)
                  setOutput(job)
                }}
              />
            )
          }
          onApplied={(c: Change) => {
            void client.invalidateQueries({ queryKey: jobList(hostId).queryKey })
            if (applied(c)) {
              done.current = true
              toast.success(pending.done)
            }
          }}
        />
      )}
    </div>
  )
}
