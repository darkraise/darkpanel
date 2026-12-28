import { useState, type ReactNode } from "react"
import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Checkbox } from "darkraise-ui/components/checkbox"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "darkraise-ui/components/select"
import { Switch } from "darkraise-ui/components/switch"
import { Textarea } from "darkraise-ui/components/textarea"
import { FormDialog } from "@/components/form-frame"
import { ApiError, errorMessage, readAction, readResource } from "@/api/client"
import { ReadState } from "@/components/section"
import { lines, useSettled, whole } from "@/lib/form"
import { formatTime, zoneNote } from "@/lib/format"
import { fromCron, SCHEDULE_EXAMPLES, scheduleProblem, UNREAD_CRON } from "@/lib/schedule"
import { durationText, PERIODS, type BackupPlan, type Period, type Repo } from "./backups"

const SLUG = /^[a-z0-9][a-z0-9-]{0,39}$/
// What the agent uses for a field a new plan leaves out.
const DEFAULT_KEEP: Partial<Record<Period, number>> = { daily: 7, weekly: 4, monthly: 6 }
const DEFAULT_TIMEOUT = 6 * 3600
const DEFAULT_DELAY = 3600
const MAX_EXCLUDES = 50

// PlanInput is a whole plan, as backups.plan.create and backups.plan.update take it.
export type PlanInput = Pick<BackupPlan, "slug" | "repo" | "sources" | "excludes" | "schedule" | "retention" | "timeoutSeconds"> & { randomDelaySeconds?: number }

// listed joins names in a sentence: "a, b and c".
const listed = (names: string[]) => (names.length < 2 ? names.join("") : `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]}`)

function Note({ id, error, children }: { id: string; error?: string; children?: ReactNode }) {
  if (error !== undefined) {
    return (
      <p id={id} className="text-sm text-destructive-text">
        {error}
      </p>
    )
  }
  return (
    <p id={id} className="text-xs text-muted-foreground">
      {children}
    </p>
  )
}

interface UsedBy {
  name: string
  running: boolean
}

// stopNote says what a volume's stop switch does: a run stops the running
// containers that mount the volume, and only those start again. usedBy is
// undefined until the host has told which run. That one cannot be stopped, or
// others go down with it, only the plan of the change tells.
function stopNote(usedBy: UsedBy[] | undefined): string {
  if (usedBy?.length === 0) return "No container uses it now."
  const running = usedBy?.filter((c) => c.running).map((c) => c.name)
  if (running?.length === 0) return "No running container uses it now."
  return `Stops ${running === undefined ? "the running containers that use it," : `${listed(running)} for the read,`} then starts ${running?.length === 1 ? "it" : "them"} again. The review says when that is not possible.`
}

// Docker names a volume that nobody named by 64 hexadecimal digits.
const UNNAMED = /^[0-9a-f]{64}$/

interface VolumeRowProps {
  index: number
  name: string
  usedBy: UsedBy[] | undefined
  // The containers that mount the volume, running or not.
  mountedBy: string[]
  gone: boolean
  picked: boolean
  stop: boolean
  onPick: (on: boolean) => void
  onStop: (on: boolean) => void
}

function VolumeRow({ index, name, usedBy, mountedBy, gone, picked, stop, onPick, onStop }: VolumeRowProps) {
  const id = `plan-volume-${index}`
  const unnamed = UNNAMED.test(name)
  const whose = !gone && unnamed ? (mountedBy.length > 0 ? `An unnamed volume of ${listed(mountedBy)}.` : "An unnamed volume that no container uses now.") : null
  const described = [whose !== null && `${id}-whose`, gone && `${id}-note`].filter((d) => d !== false).join(" ")
  const note = gone ? "Not on this host now." : stop ? stopNote(usedBy) : null
  return (
    <li className="flex flex-col gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-2">
          <Checkbox id={id} checked={picked} onCheckedChange={(on) => onPick(on === true)} aria-describedby={described || undefined} />
          <Label id={`${id}-name`} htmlFor={id} title={unnamed ? name : undefined} className="min-w-0 font-mono text-xs wrap-anywhere">
            {unnamed ? name.slice(0, 12) : name}
          </Label>
        </div>
        {picked && (
          <div className="flex items-center gap-2">
            <Switch id={`${id}-stop`} checked={stop} onCheckedChange={onStop} aria-labelledby={`${id}-stop-label ${id}-name`} aria-describedby={note !== null ? `${id}-note` : undefined} />
            <Label id={`${id}-stop-label`} htmlFor={`${id}-stop`}>
              Stop containers while reading
            </Label>
          </div>
        )}
      </div>
      {whose !== null && <Note id={`${id}-whose`}>{whose}</Note>}
      {note !== null && (gone || picked) && <Note id={`${id}-note`}>{note}</Note>}
    </li>
  )
}

export interface PlanFormProps {
  hostId: string
  hostName: string
  repos: Repo[]
  // plan is the plan being edited; none adds one.
  plan?: BackupPlan
  // hidden keeps the form, as typed, while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (input: PlanInput) => void
}

// PlanForm asks a plan's sources, schedule and limits (UI-3, UX-4); the
// schedule shows the agent's next three runs, or its error, as it is typed.
export function PlanForm({ hostId, hostName, repos, plan, hidden, onCancel, onReview }: PlanFormProps) {
  const [slug, setSlug] = useState(plan?.slug ?? "")
  const [repo, setRepo] = useState(plan?.repo ?? repos[0]?.destination ?? "")
  const [pathsText, setPathsText] = useState((plan?.sources.paths ?? []).join("\n"))
  // The picked volumes, each with its stop switch.
  const [volumes, setVolumes] = useState<Record<string, boolean>>(() => Object.fromEntries((plan?.sources.volumes ?? []).map((v) => [v.name, v.stopContainers === true])))
  const [instances, setInstances] = useState(plan?.sources.instances ?? [])
  const [excludesText, setExcludesText] = useState((plan?.excludes ?? []).join("\n"))
  const [schedule, setSchedule] = useState(plan?.schedule ?? "daily")
  const [keep, setKeep] = useState(() => {
    const from = plan?.retention ?? DEFAULT_KEEP
    return Object.fromEntries(PERIODS.map((p) => [p, String(from[p] ?? 0)])) as Record<Period, string>
  })
  const storedTimeout = plan?.timeoutSeconds ?? DEFAULT_TIMEOUT
  const storedMinutes = String(Math.ceil(storedTimeout / 60))
  const [minutes, setMinutes] = useState(storedMinutes)
  const [submitted, setSubmitted] = useState(false)
  const [leftShown, setLeftShown] = useState(false)

  // What the host is asked for: a schedule of cron as systemd writes it, "" where there is none.
  const cron = fromCron(schedule)
  const wanted = cron === null ? schedule.trim() : (cron.calendar ?? "")
  const settled = useSettled(wanted, 400)
  const check = useQuery({
    queryKey: ["resource", hostId, "backups.schedule.check", settled],
    queryFn: () => readAction<{ next: string[]; timeZone?: string; defaultDelaySeconds?: number | null }>("backups.schedule.check", 1, { schedule: settled }, hostId),
    enabled: settled !== "",
    retry: false,
  })
  const onHost = useQuery({
    queryKey: ["resource", hostId, "docker.volumes"],
    queryFn: () => readResource<{ volumes: { name: string; containers: string[] }[] }>(hostId, "docker", "volumes"),
    retry: false,
  })
  // The volumes name every container that mounts them, running or not. This
  // read measures each running container, so a plan without volumes skips it.
  const containers = useQuery({
    queryKey: ["resource", hostId, "docker.containers"],
    queryFn: () => readResource<{ containers: { name: string; state: string }[] }>(hostId, "docker", "containers"),
    enabled: Object.keys(volumes).length > 0,
    retry: false,
  })
  const managed = useQuery({
    queryKey: ["resource", hostId, "databases.instance.list"],
    queryFn: () => readAction<{ instances: { name: string }[] }>("databases.instance.list", 1, {}, hostId),
    retry: false,
  })

  // What the plan names and the host no longer has stays listed, to be unpicked.
  const mounted = (name: string) => onHost.data?.volumes.some((v) => v.name === name && v.containers.length > 0) === true
  const planned = (plan?.sources.volumes ?? []).map((v) => v.name)
  const all = [...new Set([...planned, ...(onHost.data?.volumes ?? []).map((v) => v.name)])].sort()
  // One that nobody named and no container uses is hardly what is looked for.
  const left = all.filter((n) => UNNAMED.test(n) && !mounted(n) && !planned.includes(n))
  const first = (n: string) => (UNNAMED.test(n) ? 2 : 0) + (mounted(n) ? 0 : 1)
  const volumeNames = [...all.filter((n) => !left.includes(n)).sort((a, b) => first(a) - first(b)), ...(leftShown ? left : [])]
  const running = containers.data && new Set(containers.data.containers.filter((c) => ["running", "paused", "restarting"].includes(c.state)).map((c) => c.name))
  const instanceNames = [...new Set([...(plan?.sources.instances ?? []), ...(managed.data?.instances ?? []).map((i) => i.name)])].sort()

  const paths = lines(pathsText)
  const excludes = lines(excludesText)
  const checked = settled === wanted && !check.isFetching
  // A check the host could not make says nothing about the schedule, which the
  // change's plan checks again.
  const refused = checked && check.error instanceof ApiError && check.error.code === "request.invalid_input"
  const errors: Record<string, string | undefined> = {
    slug: plan !== undefined || SLUG.test(slug) ? undefined : slug === "" ? "Enter a name" : "Use lower case letters, digits and hyphens, at most 40",
    paths: paths.some((p) => !p.startsWith("/"))
      ? "Use absolute paths, one on each line"
      : paths.length + Object.keys(volumes).length + instances.length === 0
        ? "Add at least one path, volume or database instance"
        : undefined,
    excludes: excludes.length > MAX_EXCLUDES ? `Use at most ${MAX_EXCLUDES} patterns` : undefined,
    schedule: cron?.calendar === null ? UNREAD_CRON : wanted === "" ? "Enter a schedule" : refused ? scheduleProblem(errorMessage(check.error)) : undefined,
    keep: PERIODS.some((p) => whole(keep[p], 0, 10_000) === null) ? "Use whole numbers from 0 to 10000" : PERIODS.every((p) => Number(keep[p]) === 0) ? "Keep at least one snapshot" : undefined,
    minutes: minutes === storedMinutes || whole(minutes, 10, 1440) !== null ? undefined : "Use 10 to 1440 minutes",
  }
  const shown = (field: string, touched: boolean) => (submitted || touched ? errors[field] : undefined)
  const slugError = shown("slug", slug !== "")
  const pathsError = shown("paths", paths.length > 0)
  const excludesError = shown("excludes", true)
  const scheduleError = shown("schedule", schedule.trim() !== "")
  const keepError = shown("keep", true)
  const minutesError = shown("minutes", true)
  const keepsLess = plan !== undefined && errors.keep === undefined && PERIODS.some((p) => Number(keep[p]) < (plan.retention[p] ?? 0))
  const delay = plan?.randomDelaySeconds ?? check.data?.defaultDelaySeconds ?? DEFAULT_DELAY

  function submit() {
    setSubmitted(true)
    if (Object.values(errors).some((e) => e !== undefined)) return
    onReview({
      slug,
      repo,
      sources: { paths, volumes: Object.entries(volumes).map(([name, stopContainers]) => ({ name, stopContainers })), instances },
      excludes,
      schedule: wanted,
      retention: Object.fromEntries(PERIODS.map((p) => [p, Number(keep[p])])),
      timeoutSeconds: minutes === storedMinutes ? storedTimeout : Number(minutes) * 60,
      ...(plan !== undefined && { randomDelaySeconds: plan.randomDelaySeconds }),
    })
  }

  return (
    <FormDialog
      title={plan === undefined ? `Add a backup plan on ${hostName}` : `Edit ${plan.slug}`}
      description="Backs up what you pick into the host's repository, on a schedule."
      hidden={hidden}
      onCancel={onCancel}
      onSubmit={submit}
    >
      <div className="flex flex-col gap-2">
        <Label htmlFor="plan-slug">Name</Label>
        <Input id="plan-slug" value={slug} disabled={plan !== undefined} onChange={(e) => setSlug(e.target.value)} className="font-mono text-xs" autoComplete="off" spellCheck={false} aria-invalid={slugError !== undefined} aria-describedby={slugError !== undefined ? "plan-slug-note" : undefined} />
        {slugError !== undefined && <Note id="plan-slug-note" error={slugError} />}
      </div>
      {repos.length > 1 && (
        <div className="flex flex-col gap-2">
          <Label htmlFor="plan-repo">Repository</Label>
          <Select value={repo} onValueChange={setRepo}>
            <SelectTrigger id="plan-repo" className="w-full min-w-0">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {repos.map((r) => (
                <SelectItem key={r.destination} value={r.destination}>
                  {r.destinationName}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
      )}
      <div className="flex flex-col gap-2">
        <Label htmlFor="plan-paths">Paths</Label>
        <Textarea id="plan-paths" rows={2} value={pathsText} onChange={(e) => setPathsText(e.target.value)} className="font-mono text-xs" spellCheck={false} aria-invalid={pathsError !== undefined} aria-describedby="plan-paths-note" />
        <Note id="plan-paths-note" error={pathsError}>
          One absolute path on each line.
        </Note>
      </div>
      <div role="group" aria-labelledby="plan-volumes" className="flex flex-col gap-2">
        <span id="plan-volumes" className="text-sm font-medium">
          Volumes
        </span>
        {volumeNames.length > 0 && (
          <ul className="relative flex max-h-60 flex-col gap-3 overflow-y-auto rounded-md border border-border p-3">
            {volumeNames.map((name, i) => {
              const found = onHost.data?.volumes.find((v) => v.name === name)
              return (
                <VolumeRow
                  key={name}
                  index={i}
                  name={name}
                  mountedBy={found?.containers ?? []}
                  usedBy={running && found?.containers.map((c) => ({ name: c, running: running.has(c) }))}
                  gone={onHost.data !== undefined && found === undefined}
                  picked={name in volumes}
                  stop={volumes[name] === true}
                  onPick={(on) => setVolumes((cur) => (on ? { ...cur, [name]: false } : Object.fromEntries(Object.entries(cur).filter(([n]) => n !== name))))}
                  onStop={(on) => setVolumes((cur) => ({ ...cur, [name]: on }))}
                />
              )
            })}
          </ul>
        )}
        <ReadState what="the volumes" read={onHost} loading={<Note id="plan-volumes-note">Loading the volumes…</Note>} />
        {left.length > 0 && !leftShown && (
          <div>
            <Button type="button" size="sm" variant="outline" onClick={() => setLeftShown(true)}>
              {left.length === 1 ? "Show 1 unnamed volume that is not in use" : `Show ${left.length} unnamed volumes that are not in use`}
            </Button>
          </div>
        )}
        {onHost.data !== undefined && all.length === 0 && <Note id="plan-volumes-note">No Docker volume on this host.</Note>}
      </div>
      <div role="group" aria-labelledby="plan-instances" className="flex flex-col gap-2">
        <span id="plan-instances" className="text-sm font-medium">
          Database instances
        </span>
        {instanceNames.map((name, i) => {
          const gone = managed.data !== undefined && !managed.data.instances.some((d) => d.name === name)
          return (
            <div key={name} className="flex items-center gap-2">
              <Checkbox id={`plan-instance-${i}`} checked={instances.includes(name)} onCheckedChange={(on) => setInstances((cur) => (on === true ? [...cur, name] : cur.filter((n) => n !== name)))} />
              <Label htmlFor={`plan-instance-${i}`} className="min-w-0 wrap-anywhere">
                {gone ? `${name}, not on this host now` : `${name}, every database`}
              </Label>
            </div>
          )
        })}
        <ReadState what="the database instances" read={managed} loading={<Note id="plan-instances-note">Loading the database instances…</Note>} />
        {managed.data !== undefined && instanceNames.length === 0 && <Note id="plan-instances-note">No managed database instance on this host.</Note>}
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor="plan-excludes">Excludes</Label>
        <Textarea id="plan-excludes" rows={2} value={excludesText} onChange={(e) => setExcludesText(e.target.value)} className="font-mono text-xs" spellCheck={false} aria-invalid={excludesError !== undefined} aria-describedby="plan-excludes-note" />
        <Note id="plan-excludes-note" error={excludesError}>
          One pattern on each line, such as *.tmp.
        </Note>
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor="plan-schedule">Schedule</Label>
        <Input id="plan-schedule" value={schedule} onChange={(e) => setSchedule(e.target.value)} placeholder="*-*-* 02:30" className="font-mono" autoComplete="off" spellCheck={false} aria-invalid={scheduleError !== undefined} aria-describedby={scheduleError === undefined ? "plan-schedule-examples plan-schedule-note" : "plan-schedule-note"} />
        {scheduleError === undefined && <Note id="plan-schedule-examples">{SCHEDULE_EXAMPLES}</Note>}
        <div id="plan-schedule-note" aria-live="polite" className={scheduleError !== undefined ? "text-sm text-destructive-text" : "text-xs text-muted-foreground"}>
          {scheduleError ??
            (checked && check.data !== undefined ? (
              <>
                {cron !== null && <span className="block">{`Saved as ${wanted}`}</span>}
                <span className="block">{`Next runs: ${check.data.next.map((t) => formatTime(t)).join("; ")}`}</span>
                {zoneNote(check.data.timeZone) !== null && <span className="block">{zoneNote(check.data.timeZone)}</span>}
                {delay > 0 && <span className="block">{`Each starts up to ${durationText(delay)} later.`}</span>}
              </>
            ) : checked && check.isError ? (
              `Couldn't check the schedule: ${errorMessage(check.error)}`
            ) : (
              "Checking the schedule…"
            ))}
        </div>
      </div>
      <div role="group" aria-labelledby="plan-keep" aria-describedby="plan-keep-note" className="flex flex-col gap-2">
        <span id="plan-keep" className="text-sm font-medium">
          Keep
        </span>
        <div className="grid grid-cols-3 gap-3">
          {PERIODS.map((p) => (
            <div key={p} className="flex min-w-0 flex-col gap-1">
              <Label htmlFor={`plan-keep-${p}`}>{p[0]!.toUpperCase() + p.slice(1)}</Label>
              <Input
                id={`plan-keep-${p}`}
                inputMode="numeric"
                value={keep[p]}
                onChange={(e) => setKeep((cur) => ({ ...cur, [p]: e.target.value }))}
                aria-invalid={keepError !== undefined && (whole(keep[p], 0, 10_000) === null || Number(keep[p]) === 0)}
                aria-describedby={keepError !== undefined ? "plan-keep-error" : undefined}
              />
            </div>
          ))}
        </div>
        {keepError !== undefined && <Note id="plan-keep-error" error={keepError} />}
        <Note id="plan-keep-note">
          A run removes only snapshots this plan took of the same sources.
          {" Others stay until you remove them."}
        </Note>
        {keepsLess && (
          <Alert variant="warning" role="status">
            <AlertDescription>The next run removes what this no longer keeps. An undo does not bring it back.</AlertDescription>
          </Alert>
        )}
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor="plan-timeout">Timeout (minutes)</Label>
        <Input id="plan-timeout" inputMode="numeric" value={minutes} onChange={(e) => setMinutes(e.target.value)} aria-invalid={minutesError !== undefined} aria-describedby={minutesError !== undefined ? "plan-timeout-note" : undefined} />
        {minutesError !== undefined && <Note id="plan-timeout-note" error={minutesError} />}
      </div>
    </FormDialog>
  )
}
