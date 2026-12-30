import { useEffect, useState, type ComponentProps, type ReactNode } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Link } from "react-router"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "darkraise-ui/components/select"
import { toast } from "darkraise-ui/components/sonner"
import { FormDialog } from "@/components/form-frame"
import { changeError, changeInProgress, changeQueryKey, errorMessage } from "@/api/client"
import type { Change, ChangeError, Plan } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import { Loading, ReadState } from "@/components/section"
import { CopyField } from "@/components/secret-clipboard"
import { DESTINATIONS_QUERY_KEY, KIND_LABELS, listDestinations, withPort, type BackupDestination } from "@/lib/backup-destinations"
import { endError, stepReason, type Failure } from "@/lib/change-failure"
import { takeChangeOutput, useChangeEnd } from "@/lib/change-output"
import { focusFirstInvalid } from "@/lib/focus-invalid"
import { useFormPlan } from "@/lib/form-plan"
import { backupsKey, type RecoveryKit } from "./backups"

// NewKit is how a finished setup leaves its kit: the kit, or why there is none.
export interface NewKit {
  destination: string
  kit: RecoveryKit | null
  missing?: string
}

// Again is a repository the host has already and an admin sets up again, since
// no setup of it counts any more. held says whether the controller holds a
// password for it.
export interface Again {
  destination: Pick<BackupDestination, "id" | "name" | "location">
  held: boolean
}

// What the recovery kit says of a repository.
interface Typed {
  password: string
  location: string
}
type Problem = { of: keyof Typed; text: string }

// The changes of a setup. "existing" uses the repository found there with the
// password the controller holds; "adopt" gives the controller a pasted one, and
// its form has planned it.
type Op = "create" | "existing" | "adopt"
type Stage = { at: "pick" } | { at: "exists" } | { at: "password"; problem?: Problem } | { at: "change"; op: Op; plan?: Plan }

const BEFORE: Record<Op, Stage> = { create: { at: "pick" }, existing: { at: "exists" }, adopt: { at: "password" } }

// openProblem is why the host could not open the repository, which names the
// one it looked for, and what to try next. location is the one entered.
function openProblem({ code, message }: ChangeError, location: string): Problem {
  const said = `${message.charAt(0).toUpperCase()}${message.slice(1)}.`
  if (code === "not_found") return { of: "location", text: `${said} ${location === "" ? "Enter the location from the recovery kit." : "Compare the location with the recovery kit."}` }
  return { of: "password", text: location === "" ? `${said} If the recovery kit names another location, enter that too.` : said }
}

async function takeKit(changeId: string): Promise<Omit<NewKit, "destination">> {
  try {
    const kit = await takeChangeOutput<RecoveryKit>(changeId)
    return { kit, missing: kit === null ? "This kit was already shown. Reveal shows it again." : undefined }
  } catch (err) {
    return { kit: null, missing: `Couldn't read the kit: ${errorMessage(err)}. Reveal shows it.` }
  }
}

// holdsPassword reports whether the controller holds the password of a
// repository that the host had at d. It does not tell so of one the host forgot.
function holdsPassword(d: BackupDestination, hostName: string): boolean {
  return d.hosts.includes(hostName) && d.withoutPassword?.includes(hostName) !== true
}

interface PickFormProps {
  hostName: string
  taken: string[]
  picked: string
  onPick: (id: string) => void
  onCancel: () => void
  onReview: (d: BackupDestination) => void
  // Takes the recovery kit of a repository that is there: one under another name
  // is in the way of nothing, and a new one would be made beside it.
  onEnterKit: (d: BackupDestination) => void
}

function PickForm({ hostName, taken, picked, onPick, onCancel, onReview, onEnterKit }: PickFormProps) {
  const list = useQuery({ queryKey: DESTINATIONS_QUERY_KEY, queryFn: listDestinations })
  const free = list.data?.destinations.filter((d) => !taken.includes(d.id)) ?? []
  const destination = free.find((d) => d.id === picked) ?? free[0]

  let body
  if (list.data === undefined) body = <ReadState what="the backup destinations" read={list} loading={<Loading label="Loading the destinations" />} />
  else if (destination === undefined) {
    body = (
      <p className="text-sm">
        {list.data.destinations.length === 0 ? "There is no backup destination yet. " : "This host has a repository at every destination. "}
        <Link to="/settings/backup-destinations" className="underline underline-offset-4">
          Add a destination
        </Link>
      </p>
    )
  } else {
    body = (
      <>
        <div className="flex flex-col gap-2">
          <Label htmlFor="setup-destination">Destination</Label>
          <Select value={destination.id} onValueChange={onPick}>
            <SelectTrigger id="setup-destination" className="w-full min-w-0">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {free.map((d) => (
                <SelectItem key={d.id} value={d.id}>
                  {`${d.name} (${KIND_LABELS[d.kind]})`}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        {holdsPassword(destination, hostName) ? (
          <div className="flex flex-col gap-1 text-sm">
            <p>Darkpanel holds the password of the repository this host had here.</p>
            <p>The setup uses its place and password.</p>
          </div>
        ) : (
          <>
            <div className="flex flex-col gap-1 text-sm">
              <span className="text-muted-foreground">A new repository is created at</span>
              <span className="font-mono text-xs wrap-anywhere">{withPort(destination, `${destination.location}/${hostName}`)}</span>
            </div>
            <p className="text-sm">Darkpanel makes its password and shows it once, in the recovery kit.</p>
            <p className="text-xs text-muted-foreground">If Darkpanel holds the password of an earlier one, its place and password are used.</p>
            <Button variant="link" className="h-auto justify-start self-start p-0 text-start whitespace-normal" onClick={() => onEnterKit(destination)}>
              Use an existing repository with its recovery kit
            </Button>
          </>
        )}
      </>
    )
  }

  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onCancel())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{`Set up a repository on ${hostName}`}</DialogTitle>
          <DialogDescription className="sr-only">Pick the backup destination that holds this host's snapshots.</DialogDescription>
        </DialogHeader>
        <div className="flex min-w-0 flex-col gap-4">{body}</div>
        <DialogFooter>
          <Button variant="outline" onClick={onCancel}>
            Cancel
          </Button>
          {destination !== undefined && <Button onClick={() => onReview(destination)}>Review change</Button>}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// The controller goes by the name the host had when an admin set the repository
// up, which no read tells.
function ExistsDialog({ hostName, destinationName, onCancel, onUse }: { hostName: string; destinationName: string; onCancel: () => void; onUse: () => void }) {
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onCancel())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{`Set up a repository on ${hostName}`}</DialogTitle>
          <DialogDescription className="sr-only">A repository already exists at the destination.</DialogDescription>
        </DialogHeader>
        <Alert variant="warning">
          <AlertTitle as="h3">A repository already exists there</AlertTitle>
          <AlertDescription>
            <span className="block">{`It is at ${destinationName}, under this host's name or the one it had when the repository was made.`}</span>
            <span className="block">Nothing was changed. Using it brings back its old snapshots.</span>
          </AlertDescription>
        </Alert>
        <DialogFooter>
          <Button variant="outline" onClick={onCancel}>
            Cancel
          </Button>
          <Button onClick={onUse}>Use the existing repository</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

interface PasswordFormProps {
  title: string
  description: string
  // The button that hands the password over.
  action: string
  hint?: string
  children?: ReactNode
  hostId: string
  hostName: string
  destination: Pick<BackupDestination, "id" | "location">
  // What was entered before, and what was wrong with it.
  typed: Typed
  problem?: Problem
  onCancel: () => void
  onPlanned: (plan: Plan, typed: Typed) => void
}

// refusalText names the field, which some refusals leave out, and says of a
// location that is not at d where one is.
function refusalText(of: keyof Typed, message: string, d: Pick<BackupDestination, "location">): string {
  if (!message.startsWith("is ")) return message
  const text = `The ${of} ${message}`
  return of === "password" ? text : `${text}. One there begins with ${d.location}/. If the destination was moved after the backup Darkpanel was restored from, move it there again first.`
}

// PasswordForm takes the password of a repository from its recovery kit, and its
// location when the controller would look for it elsewhere: it goes by the name
// the host has, or had when an admin set the repository up.
function PasswordForm({ title, description, action, hint, children, hostId, hostName, destination, typed: before, problem: given, onCancel, onPlanned }: PasswordFormProps) {
  const [typed, setTyped] = useState(before)
  const [problem, setProblem] = useState(given)
  const plan = useFormPlan({ action: "backups.repo.adopt", fields: ["password", "location"], onPlanned: (made) => onPlanned(made, typed) })
  const { "": unplaced, ...refused } = plan.refused
  // The dialog renders its content later than this, and its focus trap picks the
  // first field, whichever is in error.
  const [fields, setFields] = useState<HTMLDivElement | null>(null)
  useEffect(() => {
    if (given !== undefined && fields !== null) focusFirstInvalid(fields)
  }, [given, fields])

  function submit(form: HTMLFormElement) {
    const missing = typed.password === ""
    setProblem(missing ? { of: "password", text: "Paste the password from the recovery kit" } : undefined)
    const location = typed.location.trim()
    plan.submit(form, missing ? null : { hostId, destination: destination.id, password: typed.password, ...(location !== "" && { location }) })
  }

  const field = (of: keyof Typed, label: string, note: string | undefined, input: ComponentProps<typeof Input>) => {
    const refusal = refused[of]
    const error = refusal !== undefined ? refusalText(of, refusal, destination) : problem?.of === of ? problem.text : undefined
    return (
      <div className="flex flex-col gap-2">
        <Label htmlFor={`setup-${of}`}>{label}</Label>
        <Input
          {...input}
          id={`setup-${of}`}
          autoComplete="off"
          autoFocus={of === "password"}
          value={typed[of]}
          aria-invalid={error !== undefined}
          aria-describedby={error !== undefined || note !== undefined ? `setup-${of}-note` : undefined}
          onChange={(e) => {
            setTyped({ ...typed, [of]: e.target.value })
            setProblem(undefined)
            plan.forget()
          }}
        />
        {error !== undefined ? (
          <p id={`setup-${of}-note`} role="alert" className="text-sm wrap-anywhere text-destructive-text">
            {error}
          </p>
        ) : (
          note !== undefined && (
            <p id={`setup-${of}-note`} className="text-xs wrap-anywhere text-muted-foreground">
              {note}
            </p>
          )
        )}
      </div>
    )
  }

  return (
    // The code dialog may stand on top, and one Escape would close both.
    <FormDialog
      title={title}
      description={description}
      hidden={false}
      busy={plan.busy}
      refused={unplaced}
      submit={action}
      onCancel={onCancel}
      onSubmit={submit}
    >
      <div ref={setFields} className="flex min-w-0 flex-col gap-4">
        {children}
        {field("password", "Repository password", hint, { type: "password" })}
        {field("location", "Location (optional)", `Only if the recovery kit names another one than ${destination.location}/${hostName}, as when the host was renamed since.`, { spellCheck: false, className: "font-mono text-xs" })}
        <p className="text-xs text-muted-foreground">Using a pasted password asks for your authenticator code first.</p>
      </div>
    </FormDialog>
  )
}

// passwordRefusal leads on from a setup that was refused since the controller
// keeps no password for the repository.
function passwordRefusal(error: Failure, onEnter: () => void) {
  if (error.code !== "backups.wrong_password") return null
  return (
    <Alert variant="warning" role="alert">
      <AlertTitle as="h3">Darkpanel has no password for this repository</AlertTitle>
      <AlertDescription className="flex flex-col items-start gap-2">
        <span>Its recovery kit has the password.</span>
        <Button variant="outline" size="sm" onClick={onEnter}>
          Enter the password
        </Button>
      </AlertDescription>
    </Alert>
  )
}

// keyRefused reports whether the SFTP server let the host in with none of the keys it has.
// ssh names in the brackets what the server lets one sign in with: without publickey no key helps.
const keyRefused = ({ code, message }: Pick<ChangeError, "code" | "message">) => code === "backups.restic_failed" && /\bssh: (\S+: )?Permission denied \([^)]*\bpublickey\b/.test(message)

function KeyRefused({ id, name }: Pick<BackupDestination, "id" | "name">) {
  const list = useQuery({ queryKey: DESTINATIONS_QUERY_KEY, queryFn: listDestinations })
  const sftp = list.data?.destinations.find((d) => d.id === id)?.sftp
  return (
    <Alert variant="warning" role="alert">
      <AlertTitle as="h3" className="wrap-anywhere">{`The server refused the key of ${name}`}</AlertTitle>
      <AlertDescription className="flex flex-col gap-3">
        <span className="wrap-anywhere">
          {sftp ? `Add this key to authorized_keys of ${sftp.user} on ${sftp.host}, then try again.` : "Add its public key to authorized_keys on the server, then try again."}
        </span>
        {sftp && <CopyField id="setup-key" label="Public key" value={sftp.publicKey} />}
        <Link to="/settings/backup-destinations" className="self-start underline underline-offset-4">
          Open the backup destinations
        </Link>
      </AlertDescription>
    </Alert>
  )
}

export interface RepoSetupProps {
  hostId: string
  hostName: string
  // The destinations the host has a repository at.
  taken: string[]
  again?: Again
  onClose: () => void
  onKit: (kit: NewKit) => void
}

// RepoSetup makes the host's repository at a destination, or uses the one
// already there (UX-3), and hands the recovery kit to onKit. With again it only
// takes the password of the repository the host has, which keeps its plans.
export function RepoSetup({ hostId, hostName, taken, again, onClose, onKit }: RepoSetupProps) {
  const client = useQueryClient()
  const [stage, setStage] = useState<Stage>(again === undefined ? { at: "pick" } : { at: "password" })
  const [destination, setDestination] = useState<Pick<BackupDestination, "id" | "name" | "location">>(again?.destination ?? { id: "", name: "", location: "" })
  const [typed, setTyped] = useState<Typed>({ password: "", location: "" })
  const [changeId, setChangeId] = useState<string | null>(null)
  // The dialog of a change that still runs was closed.
  const [away, setAway] = useState(false)
  const op = stage.at === "change" ? stage.op : null

  function go(next: Stage) {
    setChangeId(null)
    setAway(false)
    setStage(next)
  }

  async function ended(change: Change) {
    const failure = changeError(change)
    // A change that an operator gave up has no failure, and no kit either.
    if (failure === null && change.state !== "completed") {
      toast("The setup was given up", { description: `${again === undefined ? "There is no recovery kit. " : ""}Set the repository up again once the host answers.` })
      onClose()
      return
    }
    if (failure === null && op === "adopt" && again === undefined) {
      setTyped({ ...typed, password: "" })
      go({ at: "change", op: "existing" })
      return
    }
    if (failure === null) {
      for (const read of ["repo.list", "snapshot.list"]) void client.invalidateQueries({ queryKey: backupsKey(hostId, read) })
      void client.invalidateQueries({ queryKey: DESTINATIONS_QUERY_KEY })
      if (again === undefined) onKit({ destination: destination.id, ...(await takeKit(change.id)) })
      else {
        toast.success(`${destination.name} set up again`)
        onClose()
      }
      return
    }
    const error = await endError(change).catch(() => null)
    const unopened = error?.code === "backups.wrong_password" || error?.code === "not_found"
    if (op === "create" && error?.code === "backups.repo_exists") go({ at: "exists" })
    else if (op === "existing" && error?.code === "backups.wrong_password") go({ at: "password" })
    else if ((op === "existing" || op === "adopt") && unopened) {
      if (error.code === "backups.wrong_password") setTyped({ ...typed, password: "" })
      go({ at: "password", problem: openProblem(error, typed.location) })
    } else if (away) {
      const why = error !== null && keyRefused(error) ? `The server refused the key of ${destination.name}. Add its public key to authorized_keys there.` : stepReason(failure)
      toast.error("Couldn't set up the repository", { description: why })
      onClose()
    }
  }
  useChangeEnd(changeId, (change) => void ended(change))

  function closeChange() {
    if (op === null) return
    const change = changeId === null ? undefined : client.getQueryData<Change>(changeQueryKey(changeId))
    if (changeId === null || (change !== undefined && changeError(change) !== null)) {
      go(BEFORE[op])
      return
    }
    setAway(true)
    if (change === undefined || changeInProgress(change)) toast("Still setting up the repository", { description: again === undefined ? "The recovery kit opens when it is ready." : undefined })
  }

  const againTitle = `Set up the repository on ${hostName} again`
  switch (stage.at) {
    case "pick":
      return (
        <PickForm
          hostName={hostName}
          taken={taken}
          picked={destination.id}
          onPick={(id) => setDestination({ id, name: "", location: "" })}
          onCancel={onClose}
          onReview={(d) => {
            setDestination(d)
            go({ at: "change", op: "create" })
          }}
          onEnterKit={(d) => {
            setDestination(d)
            go({ at: "password" })
          }}
        />
      )
    case "exists":
      return <ExistsDialog hostName={hostName} destinationName={destination.name} onCancel={onClose} onUse={() => go({ at: "change", op: "existing" })} />
    case "password": {
      const form = {
        hostId,
        hostName,
        destination,
        typed,
        problem: stage.problem,
        onCancel: onClose,
        onPlanned: (plan: Plan, entered: Typed) => {
          setTyped(entered)
          go({ at: "change", op: "adopt", plan })
        },
      }
      if (again === undefined) {
        return <PasswordForm {...form} title="Use the existing repository" description="Darkpanel holds no password that opens it. Paste the one from the recovery kit." action="Use the existing repository" />
      }
      return (
        <PasswordForm
          {...form}
          title={againTitle}
          description={`Darkpanel then ${again.held ? "" : "holds its password and "}sends this host new credentials. The plans stay.`}
          action="Set up again"
          hint="It is in the recovery kit. Reveal recovery kit shows it while the host is online."
        >
          <p className="text-sm">{`Do this only for a host you trust: with the credentials it can delete every backup at ${destination.name}.`}</p>
        </PasswordForm>
      )
    }
    case "change": {
      if (away) return null
      const adopt = stage.op === "adopt"
      return (
        <ChangeDialog
          key={stage.op}
          open
          onOpenChange={(open) => (open ? undefined : closeChange())}
          title={stage.op === "create" ? `Set up a repository on ${hostName}` : again !== undefined ? againTitle : adopt ? "Check the repository password" : "Use the existing repository"}
          target={{ name: adopt ? "backups.repo.adopt" : "backups.repo.init", version: 1 }}
          input={{ hostId, destination: destination.id, ...(stage.op === "existing" && { existing: true }) }}
          plan={stage.plan}
          refusal={(error) => (keyRefused(error) ? <KeyRefused id={destination.id} name={destination.name} /> : passwordRefusal(error, () => go({ at: "password" })))}
          onApplied={(change) => setChangeId(change.id)}
        />
      )
    }
  }
}
