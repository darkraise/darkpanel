import { useState, type ChangeEvent, type FormEvent, type ReactNode } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Link } from "react-router"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "darkraise-ui/components/select"
import { toast } from "darkraise-ui/components/sonner"
import { changeError, changeInProgress, changeQueryKey, type ApiError, errorMessage, getChange, listSteps } from "@/api/client"
import type { Change } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import { Loading, ReadState } from "@/components/section"
import { DESTINATIONS_QUERY_KEY, KIND_LABELS, listDestinations, type BackupDestination } from "@/lib/backup-destinations"
import { takeChangeOutput, useChangeEnd } from "@/lib/change-output"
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

// The changes of a setup. "existing" uses the repository found there with the
// password the controller holds; "adopt" gives the controller a pasted one.
type Op = "create" | "existing" | "adopt"
type Problem = { of: "password" | "location"; text: string }
type Stage = { at: "pick" } | { at: "exists" } | { at: "password"; problem?: Problem } | { at: "change"; op: Op }

const BEFORE: Record<Op, Stage> = { create: { at: "pick" }, existing: { at: "exists" }, adopt: { at: "password" } }

// endCode is the error code a change ended with. A composite's own code says
// only that a step failed; the step's child change has the reason.
async function endCode(change: Change): Promise<string | undefined> {
  if (change.class !== "composite") return change.error?.code
  const failed = (await listSteps(change.id)).find((s) => s.error !== null && s.childChangeId !== "")
  return failed === undefined ? change.error?.code : (await getChange(failed.childChangeId)).error?.code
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

function PickForm({ hostName, taken, picked, onPick, onCancel, onReview }: { hostName: string; taken: string[]; picked: string; onPick: (id: string) => void; onCancel: () => void; onReview: (d: BackupDestination) => void }) {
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
              <span className="font-mono text-xs wrap-anywhere">{`${destination.location}/${hostName}`}</span>
            </div>
            <p className="text-sm">Darkpanel makes its password and shows it once, in the recovery kit.</p>
            <p className="text-xs text-muted-foreground">If Darkpanel holds the password of an earlier one, its place and password are used.</p>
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
  // Where the repository is under the host's present name.
  expected: string
  // The location entered before.
  place: string
  problem?: Problem
  onCancel: () => void
  onUse: (password: string, location: string) => void
}

function PasswordForm({ title, description, action, hint, children, expected, place, problem: given, onCancel, onUse }: PasswordFormProps) {
  const [password, setPassword] = useState("")
  const [location, setLocation] = useState(place)
  const [problem, setProblem] = useState(given)

  function submit(event: FormEvent) {
    event.preventDefault()
    if (password === "") {
      setProblem({ of: "password", text: "Paste the password from the recovery kit" })
      document.getElementById("setup-password")?.focus()
      return
    }
    onUse(password, location.trim())
  }

  const where = `Only if the recovery kit names another one than ${expected}, as when the host was renamed since.`
  const field = (of: Problem["of"], onChange: (value: string) => void, note: string | undefined) => ({
    id: `setup-${of}`,
    autoComplete: "off",
    "aria-invalid": problem?.of === of,
    "aria-describedby": problem?.of === of || note !== undefined ? `setup-${of}-note` : undefined,
    onChange: (e: ChangeEvent<HTMLInputElement>) => {
      onChange(e.target.value)
      setProblem(undefined)
    },
  })
  const said = (of: Problem["of"], note: string | undefined) =>
    problem?.of === of ? (
      <p id={`setup-${of}-note`} role="alert" className="text-sm text-destructive-text">
        {problem.text}
      </p>
    ) : (
      note !== undefined && (
        <p id={`setup-${of}-note`} className="text-xs text-muted-foreground wrap-anywhere">
          {note}
        </p>
      )
    )

  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onCancel())}>
      <DialogContent>
        <form className="flex flex-col gap-4" noValidate onSubmit={submit}>
          <DialogHeader className="pe-7">
            <DialogTitle>{title}</DialogTitle>
            <DialogDescription>{description}</DialogDescription>
          </DialogHeader>
          {children}
          <div className="flex flex-col gap-2">
            <Label htmlFor="setup-password">Repository password</Label>
            <Input type="password" autoFocus value={password} {...field("password", setPassword, hint)} />
            {said("password", hint)}
          </div>
          <div className="flex flex-col gap-2">
            <Label htmlFor="setup-location">Location (optional)</Label>
            <Input type="text" spellCheck={false} className="font-mono" value={location} {...field("location", setLocation, where)} />
            {said("location", where)}
          </div>
          <p className="text-xs text-muted-foreground">Using a pasted password asks for your authenticator code first.</p>
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onCancel}>
              Cancel
            </Button>
            <Button type="submit">{action}</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// adoptRefusal shows what is wrong with the pasted password or location, which
// the error itself only counts.
function adoptRefusal(error: ApiError) {
  if (error.fields.length === 0) return null
  return (
    <Alert variant="destructive" role="alert">
      <AlertDescription>{error.fields.map((f) => f.message).join("; ")}</AlertDescription>
    </Alert>
  )
}

// passwordRefusal leads on from a setup that was refused since the controller
// keeps no password for the repository.
function passwordRefusal(error: ApiError, onEnter: () => void) {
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
  const [password, setPassword] = useState("")
  const [place, setPlace] = useState("")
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
    if (failure === null && op === "adopt" && again === undefined) {
      setPassword("")
      go({ at: "change", op: "existing" })
      return
    }
    if (failure === null) {
      for (const read of ["repo.list", "snapshot.list"]) void client.invalidateQueries({ queryKey: backupsKey(hostId, read) })
      void client.invalidateQueries({ queryKey: DESTINATIONS_QUERY_KEY })
      if (again === undefined) onKit({ destination: destination.id, ...(await takeKit(change.id)) })
      else {
        toast(`${destination.name} set up again`)
        onClose()
      }
      return
    }
    const code = await endCode(change).catch(() => undefined)
    if (op === "create" && code === "backups.repo_exists") go({ at: "exists" })
    else if (op === "existing" && code === "backups.wrong_password") go({ at: "password" })
    else if (op === "existing" && code === "not_found") {
      go({ at: "password", problem: { of: "location", text: "There is no repository where Darkpanel looked. Enter the location from the recovery kit." } })
    } else if (op === "adopt" && (code === "backups.wrong_password" || code === "not_found")) {
      setPassword("")
      go({
        at: "password",
        problem: code === "not_found" ? { of: "location", text: "There is no repository at this location" } : { of: "password", text: "The password does not open the repository" },
      })
    } else if (away) {
      toast.error("Couldn't set up the repository", { description: failure })
      onClose()
    }
  }
  useChangeEnd(changeId, (change) => void ended(change))

  function closeChange() {
    if (op === null) return
    const change = changeId === null ? undefined : client.getQueryData<Change>(changeQueryKey(changeId))
    if (changeId === null || (change !== undefined && changeError(change) !== null)) {
      setPassword("")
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
        />
      )
    case "exists":
      return <ExistsDialog hostName={hostName} destinationName={destination.name} onCancel={onClose} onUse={() => go({ at: "change", op: "existing" })} />
    case "password": {
      const form = {
        expected: `${destination.location}/${hostName}`,
        place,
        problem: stage.problem,
        onCancel: onClose,
        onUse: (pasted: string, location: string) => {
          setPassword(pasted)
          setPlace(location)
          go({ at: "change", op: "adopt" })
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
          input={{ hostId, destination: destination.id, ...(adopt && { password }), ...(adopt && place !== "" && { location: place }), ...(stage.op === "existing" && { existing: true }) }}
          refusal={adopt ? adoptRefusal : (error) => passwordRefusal(error, () => go({ at: "password" }))}
          onApplied={(change) => setChangeId(change.id)}
        />
      )
    }
  }
}
