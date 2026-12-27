import { useEffect, useRef, useState } from "react"
import { queryOptions, useQuery, useQueryClient } from "@tanstack/react-query"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Checkbox } from "darkraise-ui/components/checkbox"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "darkraise-ui/components/select"
import { Textarea } from "darkraise-ui/components/textarea"
import { FormDialog } from "@/components/form-frame"
import { errorMessage, readAction } from "@/api/client"
import { useSettled, whole } from "@/lib/form"
import { formatTime, zoneNote } from "@/lib/format"
import type { Account } from "@/modules/users/keys"
import { fromCron, SCHEDULE_EXAMPLES, scheduleProblem } from "./schedule"
import { jobList, sameDefinition, SLUG_PATTERN, type Job } from "./jobs"

// JobInput is the input of jobs.job.create and jobs.job.update.
export interface JobInput {
  slug: string
  description: string
  schedule: string
  user: string
  command: string
  timeoutSeconds: number
  catchUp: boolean
  randomDelaySeconds: number
}

function FieldError({ id, children }: { id: string; children: string }) {
  return (
    <p id={id} className="text-sm text-destructive-text">
      {children}
    </p>
  )
}

export interface JobFormProps {
  hostId: string
  hostName: string
  // job is the job being edited; none adds one.
  job?: Job
  // hidden keeps the form, as typed, while its change is reviewed.
  hidden?: boolean
  onCancel: () => void
  onReview: (input: JobInput) => void
  // onReload opens the form anew with job as it is now.
  onReload: (job: Job) => void
}

// scheduleCheck asks the host for a schedule's next runs; an answer serves the field and
// the button.
const scheduleCheck = (hostId: string, schedule: string) =>
  queryOptions({
    queryKey: ["resource", hostId, "jobs.schedule.check", schedule],
    queryFn: () => readAction<{ next: string[]; timeZone?: string }>("jobs.schedule.check", 1, { schedule }, hostId),
    retry: false,
    staleTime: 60_000,
  })

// JobForm asks a job's fields (UI-7, UX-10); the schedule shows the agent's
// next three runs, or its error, as it is typed.
export function JobForm({ hostId, hostName, job, hidden = false, onCancel, onReview, onReload }: JobFormProps) {
  const [slug, setSlug] = useState(job?.slug ?? "")
  const [description, setDescription] = useState(job?.description ?? "")
  const [schedule, setSchedule] = useState(job?.schedule ?? "")
  const [user, setUser] = useState(job?.user ?? "root")
  const [command, setCommand] = useState(job?.command ?? "")
  const [timeoutText, setTimeoutText] = useState(String(job?.timeoutSeconds ?? 3600))
  const [delay, setDelay] = useState(String(job?.randomDelaySeconds ?? 0))
  const [catchUp, setCatchUp] = useState(job?.catchUp ?? false)
  const [submitted, setSubmitted] = useState(false)
  const [busy, setBusy] = useState(false)
  // The job as another change left it since the form was opened.
  const [changed, setChanged] = useState<Job | null>(null)
  const client = useQueryClient()
  // Counts the edits and the end of the form: a review that waits for the host is of the
  // fields as they were at the click.
  const edition = useRef(0)
  useEffect(
    () => () => {
      edition.current += 1
    },
    [slug, description, schedule, user, command, timeoutText, delay, catchUp],
  )

  // What the host is asked for: a schedule of cron as systemd writes it, null where there is none.
  const cron = fromCron(schedule)
  const calendar = cron === null ? schedule.trim() : cron.calendar
  const settled = useSettled(calendar ?? "", 400)
  const check = useQuery({ ...scheduleCheck(hostId, settled), enabled: settled !== "" })
  const zone = zoneNote(check.data?.timeZone)
  const accounts = useQuery({
    queryKey: ["resource", hostId, "users.user.list"],
    queryFn: () => readAction<{ accounts: Account[] }>("users.user.list", 1, {}, hostId),
    retry: false,
  })
  const users = ["root", ...(accounts.data?.accounts ?? []).map((a) => a.name).filter((n) => n !== "root")]
  if (!users.includes(user)) users.push(user)

  const errors = {
    slug: job !== undefined ? null : slug === "" ? "Enter a name" : SLUG_PATTERN.test(slug) ? null : "Use lower case letters, digits and hyphens, at most 40",
    schedule:
      calendar === null
        ? "This cron form cannot be read here. Use one such as Mon..Fri 04:00"
        : calendar === ""
          ? "Enter a schedule"
          : check.isError && settled === calendar
            ? scheduleProblem(errorMessage(check.error))
            : null,
    command: command.trim() === "" ? "Enter the command to run" : new TextEncoder().encode(command).length > 16384 ? "A command is at most 16 KiB" : null,
    timeout: whole(timeoutText, 60, 86400) === null ? "Use 60 to 86400 seconds" : null,
    delay: whole(delay, 0, 3600) === null ? "Use 0 to 3600 seconds" : null,
  }
  const show = (field: keyof typeof errors, value: string, initial: string) => (submitted || value !== initial ? errors[field] : null)
  const scheduleError = errors.schedule !== null && (submitted || check.isError || calendar === null) ? errors.schedule : null

  async function submit() {
    setSubmitted(true)
    if (Object.values(errors).some((v) => v !== null) || calendar === null || busy) return
    const asked = edition.current
    setBusy(true)
    try {
      await client.fetchQuery(scheduleCheck(hostId, calendar))
      if (job !== undefined) {
        // Without an answer the plan still says each field that the change replaces.
        const list = await client.fetchQuery(jobList(hostId)).catch(() => undefined)
        const now = list?.jobs.find((j) => j.slug === job.slug)
        if (now !== undefined && !sameDefinition(now, job)) {
          setChanged(now)
          return
        }
      }
    } catch {
      return // The field shows the host's error.
    } finally {
      setBusy(false)
    }
    if (edition.current !== asked) return
    onReview({
      slug,
      description: description.trim(),
      schedule: calendar,
      user,
      command,
      timeoutSeconds: Number(timeoutText),
      catchUp,
      randomDelaySeconds: Number(delay),
    })
  }

  const described = (id: string, error: string | null, extra?: string) => [error !== null ? `${id}-error` : "", extra ?? ""].filter((s) => s !== "").join(" ") || undefined
  const slugError = show("slug", slug, job?.slug ?? "")
  const commandError = show("command", command, job?.command ?? "")
  const timeoutError = show("timeout", timeoutText, String(job?.timeoutSeconds ?? 3600))
  const delayError = show("delay", delay, String(job?.randomDelaySeconds ?? 0))

  return (
    <FormDialog
      title={job === undefined ? `Add a job on ${hostName}` : `Edit ${job.slug}`}
      description="Runs a command on a schedule as the user you pick."
      hidden={hidden}
      busy={busy}
      onCancel={onCancel}
      onSubmit={() => void submit()}
    >
      <div className="flex flex-col gap-2">
        <Label htmlFor="job-slug">Name</Label>
        <Input
          id="job-slug"
          value={slug}
          disabled={job !== undefined}
          onChange={(e) => setSlug(e.target.value)}
          className="font-mono"
          spellCheck={false}
          aria-invalid={slugError !== null}
          aria-describedby={described("job-slug", slugError)}
        />
        {slugError !== null && <FieldError id="job-slug-error">{slugError}</FieldError>}
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor="job-description">Description</Label>
        <Input id="job-description" value={description} maxLength={200} onChange={(e) => setDescription(e.target.value)} />
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor="job-schedule">Schedule</Label>
        <Input
          id="job-schedule"
          value={schedule}
          onChange={(e) => setSchedule(e.target.value)}
          placeholder="02:30"
          className="font-mono"
          spellCheck={false}
          aria-invalid={scheduleError !== null}
          aria-describedby={described("job-schedule", scheduleError, scheduleError === null ? "job-schedule-note job-schedule-next" : "job-schedule-next")}
        />
        {scheduleError !== null ? (
          <FieldError id="job-schedule-error">{scheduleError}</FieldError>
        ) : (
          <p id="job-schedule-note" className="text-xs text-muted-foreground">
            {SCHEDULE_EXAMPLES}
          </p>
        )}
        <div id="job-schedule-next" aria-live="polite" className="text-xs text-muted-foreground">
          {check.data !== undefined && settled === calendar && !check.isError && (
            <>
              {cron !== null && <span className="block">{`Saved as ${calendar}`}</span>}
              <span>Next runs</span>
              <ul aria-label="Next runs" className="list-disc ps-4">
                {check.data.next.map((t) => (
                  <li key={t}>{formatTime(t)}</li>
                ))}
              </ul>
              {zone !== null && <span>{zone}</span>}
            </>
          )}
        </div>
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor="job-user">User</Label>
        <Select value={user} onValueChange={setUser}>
          <SelectTrigger id="job-user" className="w-full min-w-0">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {users.map((u) => (
              <SelectItem key={u} value={u}>
                {u}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor="job-command">Command</Label>
        <Textarea
          id="job-command"
          value={command}
          onChange={(e) => setCommand(e.target.value)}
          rows={3}
          className="font-mono text-xs"
          spellCheck={false}
          aria-invalid={commandError !== null}
          aria-describedby={described("job-command", commandError, "job-command-note")}
        />
        <p id="job-command-note" className="text-xs text-muted-foreground">
          The last command decides the result. With set -e first, a failing one ends the job.
        </p>
        {commandError !== null && <FieldError id="job-command-error">{commandError}</FieldError>}
      </div>
      <div className="grid gap-3 sm:grid-cols-2">
        <div className="flex flex-col gap-1">
          <Label htmlFor="job-timeout">Timeout (seconds)</Label>
          <Input
            id="job-timeout"
            inputMode="numeric"
            value={timeoutText}
            onChange={(e) => setTimeoutText(e.target.value)}
            aria-invalid={timeoutError !== null}
            aria-describedby={described("job-timeout", timeoutError)}
          />
          {timeoutError !== null && <FieldError id="job-timeout-error">{timeoutError}</FieldError>}
        </div>
        <div className="flex flex-col gap-1">
          <Label htmlFor="job-delay">Random delay (seconds)</Label>
          <Input
            id="job-delay"
            inputMode="numeric"
            value={delay}
            onChange={(e) => setDelay(e.target.value)}
            aria-invalid={delayError !== null}
            aria-describedby={described("job-delay", delayError)}
          />
          {delayError !== null && <FieldError id="job-delay-error">{delayError}</FieldError>}
        </div>
      </div>
      <div className="flex items-center gap-2">
        <Checkbox id="job-catch-up" checked={catchUp} onCheckedChange={(v) => setCatchUp(v === true)} />
        <Label htmlFor="job-catch-up">Catch up a run missed while the host was off</Label>
      </div>
      {changed !== null && (
        <Alert variant="warning" role="alert">
          <AlertTitle as="h3">This job was changed since you opened it</AlertTitle>
          <AlertDescription className="flex flex-col items-start gap-2">
            Load it again to edit the new state. What you typed here is lost then.
            <Button type="button" size="sm" variant="outline" onClick={() => onReload(changed)}>
              Load again
            </Button>
          </AlertDescription>
        </Alert>
      )}
    </FormDialog>
  )
}
