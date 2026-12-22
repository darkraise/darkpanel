import { useState, type FormEvent, type ReactNode } from "react"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Checkbox } from "darkraise-ui/components/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { RadioGroup, RadioGroupItem } from "darkraise-ui/components/radio-group"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "darkraise-ui/components/select"
import { whole } from "@/lib/form"
import { useFormPlan } from "@/lib/form-plan"
import { formatAgo } from "@/lib/format"
import { useReopenFocus } from "@/lib/return-focus"
import { windowErrors } from "@/lib/update-window"
import { ENGINES, identProblem, instanceNameProblem, isUp, manageable, type Access, type Instance, type InstanceDetail, type InstanceList, type Review } from "./databases"

const PORT_MIN = 1024
const PORT_MAX = 65535
const MEMORY_MIN = 256
const MEMORY_MAX = 65536

interface FormProps {
  hostId: string
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: Review) => void
}

interface FrameProps {
  title: string
  description: string
  hidden: boolean
  busy?: boolean
  // What the agent refused that belongs to no field.
  refused?: string
  // A second button in place of Cancel.
  other?: ReactNode
  onCancel: () => void
  onSubmit: (form: HTMLFormElement) => void
  children: ReactNode
}

function FormFrame({ title, description, hidden, busy = false, refused, other, onCancel, onSubmit, children }: FrameProps) {
  const review = useReopenFocus(hidden)
  return (
    // While the plan is made the code dialog may stand on top, and one Escape
    // would close both.
    <Dialog open={!hidden} onOpenChange={(open) => (open || busy ? undefined : onCancel())}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto">
        <form
          className="flex min-w-0 flex-col gap-4"
          noValidate
          onSubmit={(e: FormEvent<HTMLFormElement>) => {
            e.preventDefault()
            onSubmit(e.currentTarget)
          }}
        >
          <DialogHeader>
            <DialogTitle>{title}</DialogTitle>
            <DialogDescription>{description}</DialogDescription>
          </DialogHeader>
          {children}
          {refused !== undefined && (
            <Alert variant="destructive" role="alert">
              <AlertDescription className="wrap-anywhere">{refused}</AlertDescription>
            </Alert>
          )}
          <DialogFooter>
            {other ?? (
              <Button type="button" variant="outline" onClick={onCancel}>
                Cancel
              </Button>
            )}
            <Button ref={review} type="submit" loading={busy}>
              Review change
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

function TextField({ id, label, value, error, note, numeric = false, onChange }: { id: string; label: string; value: string; error?: string; note?: string; numeric?: boolean; onChange: (value: string) => void }) {
  const said = error ?? note
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      <Input
        id={id}
        value={value}
        className="font-mono text-xs"
        autoComplete="off"
        spellCheck={false}
        inputMode={numeric ? "numeric" : undefined}
        aria-invalid={error !== undefined}
        aria-describedby={said !== undefined ? `${id}-note` : undefined}
        onChange={(e) => onChange(e.target.value)}
      />
      {said !== undefined && (
        <p id={`${id}-note`} className={error !== undefined ? "text-sm wrap-anywhere text-destructive-text" : "text-xs text-muted-foreground"}>
          {said}
        </p>
      )}
    </div>
  )
}

function Picker({ id, label, value, options, error, onChange }: { id: string; label: string; value: string; options: [value: string, label: string][]; error?: string; onChange: (value: string) => void }) {
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger id={id} className="w-full min-w-0" aria-invalid={error !== undefined} aria-describedby={error !== undefined ? `${id}-note` : undefined}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {options.map(([v, text]) => (
            <SelectItem key={v} value={v}>
              {text}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      {error !== undefined && (
        <p id={`${id}-note`} className="text-sm wrap-anywhere text-destructive-text">
          {error}
        </p>
      )}
    </div>
  )
}

const CREATE = "databases.instance.create"
const CREATE_FIELDS = ["name", "engine", "major", "database", "owner", "loopbackPort", "memoryMiB"] as const
type CreateField = (typeof CREATE_FIELDS)[number]

// CreateForm asks for a new instance (UI-5, UX-6).
export function CreateForm({ hostId, hostName, list, hidden, onCancel, onReview }: FormProps & { hostName: string; list: InstanceList }) {
  const engines = [...new Set(list.offered.map((o) => o.engine))]
  const majorsOf = (engine: string) => list.offered.filter((o) => o.engine === engine).map((o) => o.major)
  const newest = (engine: string) => majorsOf(engine).slice(-1)[0] ?? ""
  const [draft, setDraft] = useState<Record<CreateField, string>>(() => {
    const engine = engines[0] ?? ""
    return { name: "", engine, major: newest(engine), database: "", owner: "", loopbackPort: "", memoryMiB: "" }
  })
  const [submitted, setSubmitted] = useState(false)
  const plan = useFormPlan({
    action: CREATE,
    hostId,
    fields: CREATE_FIELDS,
    onPlanned: (made, input) =>
      onReview({
        action: CREATE,
        title: `Add the database instance ${draft.name}`,
        input,
        done: `${draft.name} added`,
        plan: made,
        passwordOf: { instance: draft.name, user: draft.owner },
      }),
  })

  const port = draft.loopbackPort === "" ? undefined : whole(draft.loopbackPort, PORT_MIN, PORT_MAX)
  const memory = draft.memoryMiB === "" ? undefined : whole(draft.memoryMiB, MEMORY_MIN, MEMORY_MAX)
  const portOwner = port === undefined ? undefined : list.instances.find((i) => i.loopbackPort === port)
  const problems: Partial<Record<CreateField, string>> = {
    name: instanceNameProblem(draft.name, list),
    database: identProblem(draft.database),
    owner: identProblem(draft.owner, ENGINES[draft.engine]?.userChars),
    loopbackPort: port === null ? `Use a port from ${PORT_MIN} to ${PORT_MAX}` : portOwner !== undefined ? `${portOwner.name} already uses port ${port}` : undefined,
    memoryMiB: memory === null ? `Use ${MEMORY_MIN} to ${MEMORY_MAX}` : undefined,
  }
  const error = (field: CreateField) => (submitted || draft[field] !== "" ? problems[field] : undefined) ?? plan.refused[field]

  function set(change: Partial<Record<CreateField, string>>) {
    setDraft((d) => ({ ...d, ...change }))
    plan.forget()
  }
  const field = (name: CreateField) => ({ id: `db-new-${name}`, value: draft[name], error: error(name), onChange: (v: string) => set({ [name]: v }) })

  return (
    <FormFrame
      title={`Add a database instance on ${hostName}`}
      description="A container of its own, with a first database and the user that owns it."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        const { name, engine, major, database, owner } = draft
        const sound = Object.values(problems).every((p) => p === undefined)
        plan.submit(form, sound ? { name, engine, major, database, owner, ...(port !== undefined && { loopbackPort: port }), ...(memory !== undefined && { memoryMiB: memory }) } : null)
      }}
    >
      <TextField label="Name" {...field("name")} />
      <div className="grid grid-cols-2 gap-3">
        <Picker label="Engine" {...field("engine")} options={engines.map((e) => [e, ENGINES[e]?.label ?? e])} onChange={(engine) => set({ engine, major: newest(engine) })} />
        <Picker label="Version" {...field("major")} options={majorsOf(draft.engine).map((m) => [m, m])} />
      </div>
      <div className="grid grid-cols-2 gap-3">
        <TextField label="First database" {...field("database")} />
        <TextField label="Its owner" {...field("owner")} />
      </div>
      <TextField label="Loopback port (optional)" {...field("loopbackPort")} numeric note="Opens the instance to this host at 127.0.0.1, never to the network." />
      <TextField label="Memory limit in MiB (optional)" {...field("memoryMiB")} numeric />
    </FormFrame>
  )
}

const ADD_DATABASE = "databases.database.create"

// AddDatabaseForm asks for a new database of an instance.
export function AddDatabaseForm({ hostId, instance, detail, hidden, onCancel, onReview }: FormProps & { instance: Instance; detail: InstanceDetail }) {
  const [name, setName] = useState("")
  const [submitted, setSubmitted] = useState(false)
  const plan = useFormPlan({
    action: ADD_DATABASE,
    hostId,
    fields: ["database"],
    onPlanned: (made, input) => onReview({ action: ADD_DATABASE, title: `Add a database to ${instance.name}`, input, done: `${name} added to ${instance.name}`, plan: made }),
  })
  const problem = identProblem(name) ?? (detail.databases.some((d) => d.name === name) ? `${name} already exists` : undefined)
  return (
    <FormFrame
      title={`Add a database to ${instance.name}`}
      description="Only users you give access to it can open it."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, problem === undefined ? { name: instance.name, database: name } : null)
      }}
    >
      <TextField
        id="db-add-database"
        label="Name"
        value={name}
        error={(submitted || name !== "" ? problem : undefined) ?? plan.refused.database}
        onChange={(v) => {
          setName(v)
          plan.forget()
        }}
      />
    </FormFrame>
  )
}

const ACCESS: Record<Access, { label: string; note: string }> = {
  "read-only": { label: "Read-only", note: "Reads every table, later ones too." },
  owner: { label: "Owner", note: "Reads, writes and creates tables." },
}

const ADD_USER = "databases.user.create"

// AddUserForm asks for a new user of an instance, whose password is made and
// shown once.
export function AddUserForm({ hostId, instance, detail, hidden, onCancel, onReview }: FormProps & { instance: Instance; detail: InstanceDetail }) {
  const databases = detail.databases.map((d) => d.name).filter(manageable)
  const [user, setUser] = useState("")
  const [database, setDatabase] = useState(databases[0] ?? "")
  const [access, setAccess] = useState<Access>("read-only")
  const [submitted, setSubmitted] = useState(false)
  const plan = useFormPlan({
    action: ADD_USER,
    hostId,
    fields: ["user", "database", "access"],
    onPlanned: (made, input) =>
      onReview({ action: ADD_USER, title: `Add a user to ${instance.name}`, input, done: `${user} added to ${instance.name}`, plan: made, passwordOf: { instance: instance.name, user } }),
  })
  const problem = identProblem(user, ENGINES[instance.engine]?.userChars) ?? (detail.users.some((u) => u.name === user) ? `${user} already exists` : undefined)
  return (
    <FormFrame
      title={`Add a user to ${instance.name}`}
      description="Darkpanel makes the password and shows it once."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, problem === undefined ? { name: instance.name, user, database, access } : null)
      }}
    >
      <TextField
        id="db-add-user"
        label="Name"
        value={user}
        error={(submitted || user !== "" ? problem : undefined) ?? plan.refused.user}
        onChange={(v) => {
          setUser(v)
          plan.forget()
        }}
      />
      <Picker
        id="db-add-user-database"
        label="Database"
        value={database}
        options={databases.map((d) => [d, d])}
        error={plan.refused.database}
        onChange={(v) => {
          setDatabase(v)
          plan.forget()
        }}
      />
      <RadioGroup value={access} onValueChange={(v) => setAccess(v as Access)} aria-label="Access" className="flex flex-col gap-2">
        {(Object.keys(ACCESS) as Access[]).map((a) => (
          <Label key={a} htmlFor={`db-access-${a}`} className="flex cursor-pointer items-start gap-2 font-normal">
            <RadioGroupItem id={`db-access-${a}`} value={a} aria-label={ACCESS[a].label} aria-describedby={`db-access-${a}-note`} className="mt-0.5 shrink-0" />
            <span className="flex min-w-0 flex-col">
              <span>{ACCESS[a].label}</span>
              <span id={`db-access-${a}-note`} className="text-xs text-muted-foreground">
                {ACCESS[a].note}
              </span>
            </span>
          </Label>
        ))}
      </RadioGroup>
      <p className="text-xs text-muted-foreground">Adding a user asks for your authenticator code first.</p>
    </FormFrame>
  )
}

const AUTO_UPDATE = "databases.instance.autoupdate"

// AutoUpdateForm sets the daily window in which an instance's image is updated.
export function AutoUpdateForm({ hostId, instance, hidden, onCancel, onReview }: FormProps & { instance: Instance }) {
  const { autoUpdateStart, autoUpdateEnd } = instance.update
  const [start, setStart] = useState(autoUpdateStart)
  const [end, setEnd] = useState(autoUpdateEnd)
  const [submitted, setSubmitted] = useState(false)
  const plan = useFormPlan({
    action: AUTO_UPDATE,
    hostId,
    fields: ["start", "end"],
    onPlanned: (made, input) =>
      onReview({ action: AUTO_UPDATE, title: `Automatic updates for ${instance.name}`, input, done: `Automatic updates for ${instance.name} ${input.start === undefined ? "are off" : "saved"}`, plan: made }),
  })
  const problems = windowErrors(start, end)
  // A half typed time is no mistake yet.
  const error = (field: "start" | "end", value: string) => (submitted || value.length >= 5 ? problems[field] : undefined) ?? plan.refused[field]
  const set = (change: () => void) => {
    change()
    plan.forget()
  }
  return (
    <FormFrame
      title={`Automatic updates for ${instance.name}`}
      description="Darkpanel updates the image in this daily window, on the host's clock."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      other={
        autoUpdateStart === "" ? undefined : (
          <Button type="button" variant="outline" disabled={plan.busy} onClick={(e) => plan.submit(e.currentTarget.form!, { name: instance.name })}>
            Turn off
          </Button>
        )
      }
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, problems.start === undefined && problems.end === undefined ? { name: instance.name, start, end } : null)
      }}
    >
      <div className="grid grid-cols-2 gap-3">
        <TextField id="db-auto-start" label="From" value={start} error={error("start", start)} onChange={(v) => set(() => setStart(v))} />
        <TextField id="db-auto-end" label="To" value={end} error={error("end", end)} onChange={(v) => set(() => setEnd(v))} />
      </div>
      <Alert variant="warning">
        <AlertTitle as="h3">An update restarts the database</AlertTitle>
        <AlertDescription>Its connections drop while the container is replaced.</AlertDescription>
      </Alert>
    </FormFrame>
  )
}

const REMOVE = "databases.instance.remove"

// RemoveForm asks whether an instance's data goes with it; ChangeDialog then
// asks for its name.
export function RemoveForm({ instance, hidden, onCancel, onReview }: Omit<FormProps, "hostId"> & { instance: Instance }) {
  const { name, lastDump } = instance
  const [deleteVolume, setDeleteVolume] = useState(false)
  return (
    <FormFrame
      title={`Remove instance ${name}`}
      description="Its container and its superuser password are removed for good."
      hidden={hidden}
      onCancel={onCancel}
      onSubmit={() =>
        onReview({
          action: REMOVE,
          title: deleteVolume ? `Remove ${name} and its data` : `Remove instance ${name}`,
          input: { name, ...(deleteVolume && { deleteVolume }) },
          done: `${name} removed`,
          note: deleteVolume ? "Every database in its data volume is deleted for good." : undefined,
        })
      }
    >
      <div className="flex items-start gap-2">
        <Checkbox id="db-remove-volume" className="mt-0.5" checked={deleteVolume} onCheckedChange={(c) => setDeleteVolume(c === true)} aria-describedby="db-remove-volume-note" />
        <div className="flex min-w-0 flex-col">
          <Label htmlFor="db-remove-volume">Also delete the data volume</Label>
          <span id="db-remove-volume-note" className="text-xs text-muted-foreground">
            {deleteVolume ? "Every database in it is lost." : "Left off, the volume stays and can be deleted later."}
          </span>
        </div>
      </div>
      {deleteVolume && (
        <Alert variant="destructive">
          <AlertTitle as="h3">{lastDump === "" ? "The databases cannot be restored" : `Last dump: ${formatAgo(lastDump)}`}</AlertTitle>
          <AlertDescription>{lastDump === "" ? "No backup run has dumped this instance." : "What was written since then cannot be restored."}</AlertDescription>
        </Alert>
      )}
      {isUp(instance) && <p className="text-sm">It is running now; whatever uses it loses its connection.</p>}
    </FormFrame>
  )
}
