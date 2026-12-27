import { useEffect, useState, type FormEvent, type ReactNode } from "react"
import { useMutation, useQueryClient, type InfiniteData } from "@tanstack/react-query"
import { RotateCw } from "lucide-react"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { RadioGroup, RadioGroupItem } from "darkraise-ui/components/radio-group"
import { toast } from "darkraise-ui/components/sonner"
import { Textarea } from "darkraise-ui/components/textarea"
import { ApiError, changeError, errorMessage, planAction } from "@/api/client"
import type { Change, Plan } from "@/api/types"
import { BusyButton } from "@/components/busy-button"
import { ChangeDialog } from "@/components/change-dialog"
import { useStepUp } from "@/components/step-up-dialog"
import { StatusPill } from "@/components/visual/status-pill"
import { useChangeEnd } from "@/lib/change-output"
import { focusFirstInvalid } from "@/lib/focus-invalid"
import { lines } from "@/lib/form"
import { formatBytes, formatTime } from "@/lib/format"
import { useReopenFocus } from "@/lib/return-focus"
import { useSlow } from "@/lib/use-slow"
import { backupsKey, KIND_TEXT, restoreKind, shortId, sourceName, type RestoredCopy, type RestoredInplace, type RestoreKind, type Snapshot, type SnapshotPage } from "./backups"
import { SuperuserChoice, type Needs } from "./superuser-choice"

// What the agent accepts.
const MAX_PATHS = 100
const DATABASE_NAME = /^[a-z_][a-z0-9_]{0,62}$/
// How many of the chosen paths the warning lists.
const LISTED = 5
// Said when a plan takes long, which an apply makes once more.
const READING = "Reading the snapshot. This can take a minute or two."

const SUPERUSER_NEEDED = "backups.superuser_needed"

// What a failed restore is called by the code of its error.
const FAILED: Record<string, string> = {
  "backups.no_space": "Not enough space",
  [SUPERUSER_NEEDED]: "This dump needs superuser rights",
}

// RestoreOf is the snapshot to restore. A browser page opened by its address
// knows the id alone, which is enough for a copy only.
export interface RestoreOf {
  repo: string
  snapshot: Pick<Snapshot, "id"> & Partial<Snapshot>
  // folder is the one the snapshot browser shows.
  folder?: string
}

type Mode = "copy" | "inplace" | "new"

const WORDS: Record<Mode, { title: string; doing: string; done: string; note: string }> = {
  copy: { title: "Restore a copy", doing: "Restoring a copy", done: "Restored a copy", note: "Files go to a new folder; nothing on the host changes." },
  inplace: { title: "Restore in place", doing: "Restoring in place", done: "Restored in place", note: "Overwrites the originals after a pre-restore snapshot." },
  new: { title: "Restore into a new database", doing: "Restoring into a new database", done: "Restored into a new database", note: "Creates a database and loads the dump; no other one changes." },
}

const HOLDS: Record<RestoreKind, string> = {
  files: "the replaced files",
  volume: "the volume as it was",
  database: "the database as it was",
  globals: "the users and grants as they were",
}

const distinct = (text: string) => [...new Set(lines(text))]

function known(s: RestoreOf["snapshot"]): s is Snapshot {
  return s.kind !== undefined && s.source !== undefined && s.time !== undefined && s.size !== undefined
}

function SnapshotSummary({ snapshot }: { snapshot: RestoreOf["snapshot"] }) {
  const rows: [string, string, boolean][] = [["Snapshot", shortId(snapshot.id), true]]
  if (known(snapshot)) {
    rows.push(["Taken", formatTime(snapshot.time), false], ["Source", `${KIND_TEXT[snapshot.kind]} ${sourceName(snapshot)}`, true], ["Size", formatBytes(snapshot.size), false])
  }
  if (snapshot.preRestoreOf !== undefined) rows.push(["Pre-restore", `The state just before a restore, not a backup of plan ${snapshot.preRestoreOf}`, false])
  if (snapshot.otherHost === true) rows.push(["Host", "Another one, or this one before it was enrolled anew", false])
  return (
    <dl className="grid grid-cols-[auto_1fr] gap-x-6 gap-y-1 rounded-md border border-border p-3 text-sm">
      {rows.map(([label, value, mono]) => (
        <div key={label} className="contents">
          <dt className="text-muted-foreground">{label}</dt>
          <dd className={`min-w-0 wrap-anywhere ${mono ? "font-mono text-xs leading-5" : ""}`}>{value}</dd>
        </div>
      ))}
    </dl>
  )
}

function ModeChoice({ modes, mode, onMode }: { modes: Mode[]; mode: Mode; onMode: (m: Mode) => void }) {
  return (
    <RadioGroup value={mode} onValueChange={(m) => onMode(m as Mode)} orientation="horizontal" aria-label="Mode" className="grid grid-cols-1 gap-2 sm:grid-cols-2">
      {modes.map((m) => (
        <Label
          key={m}
          htmlFor={`restore-mode-${m}`}
          className={`flex cursor-pointer items-start gap-2 rounded-md border p-3 font-normal ${mode === m ? "border-primary bg-accent" : "border-border"}`}
        >
          <RadioGroupItem id={`restore-mode-${m}`} value={m} aria-label={WORDS[m].title} aria-describedby={`restore-mode-${m}-note`} className="mt-0.5 shrink-0" />
          <span className="flex min-w-0 flex-col gap-1">
            <span className="font-medium">{WORDS[m].title}</span>
            <span id={`restore-mode-${m}-note`} className="text-xs text-muted-foreground">
              {WORDS[m].note}
            </span>
          </span>
        </Label>
      ))}
    </RadioGroup>
  )
}

// Overwritten says what a restore in place takes away. folder is what the form
// was asked for as a copy, which a volume cannot be restored to in place.
function Overwritten({ snapshot, kind, paths, folder }: { snapshot: Snapshot; kind: RestoreKind; paths: string[]; folder?: string }) {
  const name = sourceName(snapshot)
  const slash = name.indexOf("/")
  const listed = kind !== "files" ? [] : paths.length === 0 ? [name] : paths.slice(0, LISTED)
  const [title, ...notes] = {
    files: [
      "These files are overwritten",
      "Containers that use them keep running; the review names those that can write there.",
      "Darkpanel first takes a pre-restore snapshot that holds the files replaced.",
    ],
    volume: [
      `Volume ${name} is replaced`,
      ...(folder === undefined ? [] : [`The whole volume, not only ${folder}: a folder is restored alone only as a copy.`]),
      snapshot.incomplete === true ? "Files the snapshot does not hold are deleted, also those restic could not read." : "Files the snapshot does not hold are deleted.",
      "Containers that use the volume stop meanwhile.",
      "Darkpanel first takes a pre-restore snapshot of the volume.",
    ],
    database: [
      `Database ${name.slice(slash + 1)} on ${name.slice(0, slash)} is overwritten`,
      "Tables in the dump lose what was added to them since, such as indexes and triggers.",
      "Tables and other objects that are not in the dump stay.",
      "The review names partitions that do not.",
      "Darkpanel first dumps the current database into a pre-restore snapshot.",
    ],
    globals: [
      `Users and grants on ${name.replace(/ globals$/, "")} are overwritten`,
      "Those the snapshot does not hold stay.",
      "Darkpanel first dumps the current ones into a pre-restore snapshot.",
    ],
  }[kind]
  return (
    <Alert variant="warning">
      <AlertTitle as="h3" className="wrap-anywhere">
        {title}
      </AlertTitle>
      <AlertDescription>
        {listed.map((p) => (
          <span key={p} className="block font-mono text-xs wrap-anywhere">
            {p}
          </span>
        ))}
        {paths.length > listed.length && <span className="block text-xs">{`and ${paths.length - listed.length} more`}</span>}
        {[...notes, "It cannot be undone: that snapshot is the way back."].map((note) => (
          <span key={note} className="block">
            {note}
          </span>
        ))}
      </AlertDescription>
    </Alert>
  )
}

interface Planned {
  mode: Mode
  plan: Plan
}

// RestoreForm asks how to restore and plans it. The plan is made here and not
// in the ChangeDialog, so a refused path or name shows at its field.
function RestoreForm({ hostId, of, hidden, onCancel, onPlanned }: { hostId: string; of: RestoreOf; hidden: boolean; onCancel: () => void; onPlanned: (p: Planned) => void }) {
  const { repo, snapshot, folder } = of
  const full = known(snapshot) ? snapshot : null
  const kind = full === null ? null : restoreKind(full)
  const unconfirmed = snapshot.unconfirmed === true
  // A volume goes back in place only whole.
  const partOfVolume = kind === "volume" && folder !== undefined && folder !== "/"
  // Unconfirmed users and grants are restored only as a copy.
  const other: Mode | null = kind === null || partOfVolume || (unconfirmed && kind === "globals") ? null : unconfirmed && kind === "database" ? "new" : "inplace"

  const [picked, setPicked] = useState<Mode>("copy")
  const [pathsText, setPathsText] = useState(folder === undefined || folder === "/" ? "" : folder)
  const [newName, setNewName] = useState("")
  const [submitted, setSubmitted] = useState(false)
  // What the agent refused of the last plan, by field; "" is the rest.
  const [refused, setRefused] = useState<Record<string, string>>({})
  // What the dump holds that needs superuser rights, and whether the restore is
  // to have them. What else is refused later leaves both as they are.
  const [needs, setNeeds] = useState<Needs | null>(null)
  const [superuser, setSuperuser] = useState(false)
  const review = useReopenFocus(hidden)
  const { asking } = useStepUp()

  const named = picked !== "copy" && kind === "database"
  const offered = named && (needs !== null || snapshot.superuserNeeded !== undefined)
  // A name turns a restore in place into one into a new database.
  const mode: Mode = named && newName !== "" ? "new" : picked
  const takesPaths = kind === null || kind === "files" || (kind === "volume" && mode === "copy")
  const paths = takesPaths ? distinct(pathsText) : []
  const pathsProblem = paths.some((p) => !p.startsWith("/")) ? "Use absolute paths, one on each line" : paths.length > MAX_PATHS ? `Use at most ${MAX_PATHS} paths` : undefined
  const pathsError = pathsProblem ?? refused.paths
  let nameProblem: string | undefined
  if (named && newName !== "" && !DATABASE_NAME.test(newName)) nameProblem = "Use lower case letters, digits and underscores, at most 63"
  if (picked === "new" && newName === "") nameProblem = "Enter a name"
  const nameError = (submitted || newName !== "" ? nameProblem : undefined) ?? refused.newName

  const plan = useMutation({
    mutationFn: () => {
      const input = { repo, snapshot: snapshot.id, ...(paths.length > 0 && { paths }) }
      return mode === "copy"
        ? planAction("backups.restore.copy", 1, input, hostId)
        : planAction("backups.restore.inplace", 1, { ...input, kind, ...(mode === "new" && { newName }), ...(offered && superuser && { superuser }) }, hostId)
    },
  })
  const slow = useSlow(plan.isPending && !asking)

  // changed is for whatever makes it another restore than the one that a plan was
  // asked for: what that said, or still answers, does not hold for this one.
  function changed() {
    plan.reset()
    setRefused({})
  }

  // startOver is for another mode or name, for which nobody has said or chosen
  // anything about superuser rights yet.
  function startOver() {
    changed()
    setNeeds(null)
    setSuperuser(false)
  }

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (plan.isPending) return
    const form = event.currentTarget
    setSubmitted(true)
    setRefused({})
    if (pathsProblem !== undefined || nameProblem !== undefined) {
      focusFirstInvalid(form)
      return
    }
    plan.mutate(undefined, {
      onSuccess: (made) => onPlanned({ mode, plan: made }),
      onError: (err) => {
        // The caller closed the step-up dialog.
        if (err instanceof ApiError && err.code === "auth.step_up_required") return
        if (err instanceof ApiError && err.code === SUPERUSER_NEEDED) {
          setNeeds((before) => ({ objects: err.fields.map((f) => f.message), times: (before?.times ?? 0) + 1 }))
          return
        }
        const next: Record<string, string> = {}
        for (const f of err instanceof ApiError ? err.fields : []) {
          if (takesPaths && f.path.startsWith("/paths")) next.paths ??= f.message
          else if (named && f.path === "/newName") next.newName ??= f.message
        }
        if (Object.keys(next).length === 0) next[""] = errorMessage(err)
        setRefused(next)
        focusFirstInvalid(form)
      },
    })
  }

  return (
    // While the plan is made the code dialog may stand on top, and one Escape
    // would close both.
    <Dialog open={!hidden} onOpenChange={(open) => (open || plan.isPending ? undefined : onCancel())}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto">
        <form onSubmit={submit} className="flex min-w-0 flex-col gap-4" noValidate>
          <DialogHeader>
            <DialogTitle>Restore a snapshot</DialogTitle>
            <DialogDescription className="sr-only">Pick how the snapshot is restored.</DialogDescription>
          </DialogHeader>
          <SnapshotSummary snapshot={snapshot} />
          {snapshot.incomplete === true && (
            <Alert variant="warning">
              <AlertTitle as="h3">Incomplete snapshot</AlertTitle>
              <AlertDescription>It lacks files that restic could not read, or a container used the volume meanwhile. An older one may be whole.</AlertDescription>
            </Alert>
          )}
          {unconfirmed && (
            <Alert variant="warning">
              <AlertTitle as="h3">Not confirmed complete</AlertTitle>
              <AlertDescription>
                {kind === "globals" ? (
                  "This host has no record that the dump finished, so it is restored only as a copy."
                ) : (
                  <>
                    <span className="block">This host has no record that the dump finished, so it never replaces an existing database.</span>
                    <span className="block">If it was cut short, the new database lacks data.</span>
                    <span className="block">PostgreSQL's restore then says so, MySQL's may not.</span>
                  </>
                )}
              </AlertDescription>
            </Alert>
          )}
          {partOfVolume && <p className="text-sm">A folder of a volume is restored as a copy. Only the whole volume can be restored in place.</p>}
          {other !== null && (
            <ModeChoice
              modes={["copy", other]}
              mode={picked}
              onMode={(m) => {
                setPicked(m)
                startOver()
              }}
            />
          )}
          {takesPaths && (
            <div className="flex flex-col gap-2">
              <Label htmlFor="restore-paths">Paths to restore</Label>
              <Textarea
                id="restore-paths"
                rows={2}
                value={pathsText}
                onChange={(e) => {
                  setPathsText(e.target.value)
                  changed()
                }}
                className="font-mono text-xs"
                spellCheck={false}
                aria-invalid={pathsError !== undefined}
                aria-describedby="restore-paths-note"
              />
              <p id="restore-paths-note" className={pathsError !== undefined ? "text-sm wrap-anywhere text-destructive-text" : "text-xs text-muted-foreground"}>
                {pathsError ?? "One path on each line. Leave empty for the whole snapshot."}
              </p>
            </div>
          )}
          {named && full !== null && (
            <div className="flex flex-col gap-2">
              <Label htmlFor="restore-name">{picked === "new" ? "New database name" : "New database name (optional)"}</Label>
              <Input
                id="restore-name"
                value={newName}
                onChange={(e) => {
                  setNewName(e.target.value)
                  startOver()
                }}
                className="font-mono text-xs"
                autoComplete="off"
                spellCheck={false}
                aria-invalid={nameError !== undefined}
                aria-describedby="restore-name-note"
              />
              <p id="restore-name-note" className={nameError !== undefined ? "text-sm wrap-anywhere text-destructive-text" : "text-xs wrap-anywhere text-muted-foreground"}>
                {nameError ?? (picked === "new" ? "No database of the instance may have it." : `With a name, the dump goes into a new database and ${full.source.slice(full.source.indexOf("/") + 1)} stays as it is.`)}
              </p>
            </div>
          )}
          {mode === "copy" && <p className="text-sm wrap-anywhere">The copy goes to a new folder under /var/lib/darkpanel-data/restores.</p>}
          {mode === "inplace" && full !== null && kind !== null && <Overwritten snapshot={full} kind={kind} paths={paths} folder={kind === "volume" ? distinct(pathsText)[0] : undefined} />}
          {mode !== "copy" && <p className="text-xs text-muted-foreground">{`${WORDS[mode].doing} asks for your authenticator code first.`}</p>}
          {offered && full !== null && (
            <SuperuserChoice
              instance={full.source.slice(0, full.source.indexOf("/"))}
              needs={needs}
              before={snapshot.superuserNeeded}
              checked={superuser}
              onChange={(on) => {
                setSuperuser(on)
                changed()
              }}
            />
          )}
          {refused[""] !== undefined && (
            <Alert variant="destructive" role="alert">
              <AlertDescription className="wrap-anywhere">{refused[""]}</AlertDescription>
            </Alert>
          )}
          <p role="status" aria-live="polite" className="text-sm empty:absolute">
            {slow && READING}
          </p>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onCancel}>
              Cancel
            </Button>
            <BusyButton ref={review} type="submit" busy={plan.isPending}>
              Review change
            </BusyButton>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// useMinutes counts the whole minutes since it was mounted.
function useMinutes(on: boolean): number {
  const [since] = useState(() => Date.now())
  const [minutes, setMinutes] = useState(0)
  useEffect(() => {
    if (!on) return
    const id = window.setInterval(() => setMinutes(Math.floor((Date.now() - since) / 60_000)), 5000)
    return () => window.clearInterval(id)
  }, [on, since])
  return minutes
}

// summary is a finished restore's result in a line, for a toast.
function summary(mode: Mode, output: unknown): string | undefined {
  if (output === null) return undefined
  if (mode === "copy") return (output as RestoredCopy).path
  const { targets, preRestoreSnapshot: before } = output as RestoredInplace
  return before === undefined ? targets[0] : `Pre-restore snapshot ${shortId(before)}`
}

const emptyViews = (output: unknown) => (output as Partial<RestoredInplace> | null)?.viewsNotFilled ?? []
const noGrants = (output: unknown) => (output as Partial<RestoredInplace> | null)?.noGrants

function EmptyViews({ views }: { views: string[] }) {
  return (
    <>
      <span className="block">{`These materialized views are empty, because their query failed: ${views.join(", ")}.`}</span>
      <span className="block">Their owner may lack a right on a table they read.</span>
    </>
  )
}

const TOAST = "restore-ended"

// A toast that says what to do next stays until it is closed or the next restore
// is begun. Its text can be longer than the window: the change's page has it all.
const lasting = (said: ReactNode) => ({ id: TOAST, description: <span className="line-clamp-15">{said}</span>, duration: Infinity, closeButton: true })

function Result({ mode, output }: { mode: Mode; output: unknown }) {
  if (mode === "copy") {
    const copy = output as RestoredCopy
    return (
      <>
        <p className="text-sm">{`${formatBytes(copy.size)} restored to:`}</p>
        <p className="font-mono text-xs wrap-anywhere">{copy.path}</p>
      </>
    )
  }
  const { kind, targets, preRestoreSnapshot: before } = output as RestoredInplace
  const views = emptyViews(output)
  const grants = noGrants(output)
  return (
    <>
      {before !== undefined ? (
        <p className="text-sm">{`Pre-restore snapshot ${shortId(before)} holds ${HOLDS[kind]}.`}</p>
      ) : kind !== "database" ? (
        <p className="text-sm">Nothing was there to overwrite, so there is no pre-restore snapshot.</p>
      ) : (
        <>
          <p className="text-sm">The dump was loaded into:</p>
          <p className="font-mono text-xs wrap-anywhere">{targets.join(", ")}</p>
          <p className="text-sm">Check who can open it in the Databases tab.</p>
        </>
      )}
      {views.length > 0 && (
        <Alert variant="warning" role="status">
          <AlertDescription className="wrap-anywhere">
            <EmptyViews views={views} />
          </AlertDescription>
        </Alert>
      )}
      {grants !== undefined && (
        <Alert variant="warning" role="status">
          <AlertDescription className="wrap-anywhere">{grants}</AlertDescription>
        </Alert>
      )}
    </>
  )
}

// Progress follows a restore that was applied. One dialog holds its states, so
// the focus stays on its button and the status is read out when it changes.
function Progress({ mode, snapshot, ended, onClose }: { mode: Mode; snapshot: RestoreOf["snapshot"]; ended: Change | null; onClose: () => void }) {
  const failure = ended === null ? null : changeError(ended)
  const done = ended !== null && failure === null
  const minutes = useMinutes(ended === null)
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{ended === null ? WORDS[mode].doing : done ? WORDS[mode].done : "Restore a snapshot"}</DialogTitle>
          <DialogDescription className="sr-only">{`Snapshot ${shortId(snapshot.id)}`}</DialogDescription>
        </DialogHeader>
        <div className="flex min-w-0 flex-col gap-4">
          {failure === null ? (
            <StatusPill status={done ? "ok" : "info"} label={done ? "Restored" : minutes === 0 ? "Restoring" : `Restoring: ${minutes} min so far`} icon={done ? undefined : RotateCw} live />
          ) : (
            <>
              <SnapshotSummary snapshot={snapshot} />
              <Alert variant="destructive" role="alert">
                <AlertTitle as="h3">{FAILED[ended?.error?.code ?? ""] ?? "The restore failed"}</AlertTitle>
                <AlertDescription className="wrap-anywhere">{failure}</AlertDescription>
              </Alert>
            </>
          )}
          {ended === null && <p className="text-sm">You can close this dialog. The restore goes on; while this page is open, a message tells how it ends.</p>}
          {done && ended.output !== null && <Result mode={mode} output={ended.output} />}
        </div>
        <DialogFooter>
          <Button variant={done ? "default" : "outline"} onClick={onClose}>
            {done ? "Done" : "Close"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// Restore restores the snapshot of (UI-4, UX-5), null while none is picked. It
// stays mounted: a restore whose dialog was closed goes on, and its end is told
// in a toast. A host runs one restore at a time.
export function Restore({ hostId, of, onClose }: { hostId: string; of: RestoreOf | null; onClose: () => void }) {
  const client = useQueryClient()
  const [planned, setPlanned] = useState<Planned | null>(null)
  const [run, setRun] = useState<{ id: string; mode: Mode; snapshot: RestoreOf["snapshot"] } | null>(null)
  const [ended, setEnded] = useState<Change | null>(null)
  const [left, setLeft] = useState(false)
  const { asking } = useStepUp()

  // It would cover the form, and a click on it would close that as well.
  useEffect(() => {
    if (of !== null) toast.dismiss(TOAST)
  }, [of])

  useChangeEnd(run?.id ?? null, (change) => {
    const { error } = change
    if (error?.code === SUPERUSER_NEEDED) {
      // The list says so as well once it is read anew, which takes a while.
      const told = (s: Snapshot) => (s.id === run?.snapshot.id ? { ...s, superuserNeeded: error.message } : s)
      client.setQueriesData<InfiniteData<SnapshotPage>>(
        { queryKey: backupsKey(hostId, "snapshot.list") },
        (list) => list && { ...list, pages: list.pages.map((p) => ({ ...p, snapshots: p.snapshots.map(told) })) },
      )
    }
    for (const read of ["restore.list", "snapshot.list", "repo.list"]) void client.invalidateQueries({ queryKey: backupsKey(hostId, read) })
    if (!left || run === null) {
      setEnded(change)
      return
    }
    const failure = changeError(change)
    const views = emptyViews(change.output)
    const grants = noGrants(change.output)
    toast.dismiss(TOAST)
    if (failure !== null) toast.error("The restore failed", lasting(failure))
    else if (views.length > 0) toast.warning(WORDS[run.mode].done, lasting(<EmptyViews views={views} />))
    else if (grants !== undefined) toast.warning(WORDS[run.mode].done, lasting(grants))
    else toast.success(WORDS[run.mode].done, { description: summary(run.mode, change.output) })
    setRun(null)
  })

  if (run !== null && !left) {
    return (
      <Progress
        mode={run.mode}
        snapshot={run.snapshot}
        ended={ended}
        onClose={() => {
          if (ended === null) setLeft(true)
          else setRun(null)
          onClose()
        }}
      />
    )
  }
  if (of === null) return null
  return (
    <>
      <RestoreForm key={`${of.repo} ${of.snapshot.id} ${of.folder ?? ""}`} hostId={hostId} of={of} hidden={planned !== null} onCancel={onClose} onPlanned={setPlanned} />
      {planned !== null && (
        <ChangeDialog
          open
          onOpenChange={(open) => (open ? undefined : setPlanned(null))}
          title={WORDS[planned.mode].title}
          target={{ name: planned.plan.action, version: 1, hostId, module: "backups" }}
          plan={planned.plan}
          applying={asking ? "" : READING}
          onApplied={(change) => {
            setRun({ id: change.id, mode: planned.mode, snapshot: of.snapshot })
            setEnded(null)
            setLeft(false)
            setPlanned(null)
          }}
        />
      )}
    </>
  )
}
