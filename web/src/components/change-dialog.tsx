import { useEffect, useLayoutEffect, useRef, useState, type ReactNode, type RefObject } from "react"
import { Link } from "react-router"
import { LoaderCircle, Minus, Pencil, Plus, TriangleAlert, type LucideIcon } from "lucide-react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Checkbox } from "darkraise-ui/components/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Spinner } from "darkraise-ui/components/spinner"
import {
  applyPlan,
  changeQueryKey,
  confirmChange,
  errorMessage,
  getAvailability,
  getChange,
  HOSTS_QUERY_KEY,
  listHosts,
  listSteps,
  planAction,
  revertChange,
  stepsQueryKey,
} from "@/api/client"
import type { Change, DiffLine, Guard, Plan } from "@/api/types"
import { BusyButton } from "@/components/busy-button"
import { Refusal } from "@/components/refusal"
import { RegistryHelp } from "@/components/registry-help"
import { StatusPill } from "@/components/visual/status-pill"
import { Stepper } from "@/components/visual/stepper"
import { isBlank } from "@/lib/blank"
import { failureOf, stepReason, useChangeFailure, type Failure } from "@/lib/change-failure"
import { awaitsWord, lastStepDeadline, stateLabel, stateStatus } from "@/lib/change-state"
import { verbOf } from "@/lib/change-verb"
import { useFormBehind, useWayBack } from "@/lib/form-behind"
import { useSlow } from "@/lib/use-slow"

export interface ChangeTarget {
  name: string
  version: number
  hostId?: string
  module?: string // checked against getAvailability when hostId is set
  revertible?: boolean // asks for the revert timeout, sent as confirmTimeoutSeconds
  revertSeconds?: number // the revert timeout offered first; CONFIRM_TIMEOUT_DEFAULT otherwise
  confirmLabel?: string // the label of the button that keeps a change awaiting confirmation; "Confirm" otherwise
  applyLabel?: string // the verb on the button that applies the plan, such as "Install"; what verbOf says of name otherwise
  destructive?: boolean // draws that button in the destructive colour; what verbOf says of name otherwise
}

// The revert timeout an apply request accepts, in seconds.
const CONFIRM_TIMEOUT_DEFAULT = 60
const CONFIRM_TIMEOUT_MIN = 10
const CONFIRM_TIMEOUT_MAX = 900

// confirmTimeout is the whole number of seconds typed, or null when it is
// not one within the range the apply request accepts.
function confirmTimeout(typed: string): number | null {
  if (!/^[0-9]+$/.test(typed.trim())) return null
  const seconds = Number(typed.trim())
  return seconds >= CONFIRM_TIMEOUT_MIN && seconds <= CONFIRM_TIMEOUT_MAX ? seconds : null
}

export interface ChangeDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  note?: ReactNode // shown above the plan, such as what the change takes away
  choices?: ReactNode // fields that change input, above the plan until it is applied
  target: ChangeTarget
  // What the dialog plans, with "overrides" added: on open, or beside plan once a
  // guard is overridden. It has to be whole then, so a form that keeps a secret
  // out of it fits only an action without such guards.
  input?: Record<string, unknown>
  plan?: Plan // a plan already made, such as a form's or a repair's: applied as it is unless a guard is overridden
  applying?: string // said when the apply has no answer for a while, such as what is read again before the change begins; "" keeps it back
  doing?: string // said while the applied change runs, such as what it waits for
  // What a page says of a refused plan or apply and of a failed change, unless it
  // is nothing. Words stand in the alert in place of the error's own; an element
  // takes the place of the alert, so it has to bring one.
  refusal?: (failure: Failure) => ReactNode
  onApplied?: (change: Change) => void
  // The way back, until the change is applied, to the form that asked for it, with what was
  // typed there. It serves Escape and the X as well while that is a FormDialog that stays
  // mounted, hidden, behind the review. Where closing the review brings the form back anyway,
  // none is needed.
  onBack?: () => void
  after?: ReactNode // shown once the applied change is done, such as what it left out
}

// secondsLeft is the whole seconds until deadline, never below zero.
function secondsLeft(deadline: string, now: number): number {
  return Math.max(0, Math.ceil((Date.parse(deadline) - now) / 1000))
}

// useSecondsLeft is the whole seconds until deadline, counted once a
// second, or null while there is no deadline. readAt is when the data that
// carries deadline was read.
function useSecondsLeft(deadline: string | null, readAt: number): number | null {
  // The time is kept with the deadline it was read for. Until the first tick
  // for a deadline that appears after mounting, it is measured from readAt,
  // so the countdown shows at once rather than a second later.
  const [now, setNow] = useState(() => ({ deadline, at: Date.now() }))
  useEffect(() => {
    if (deadline === null) return
    const timer = setInterval(() => setNow({ deadline, at: Date.now() }), 1000)
    return () => clearInterval(timer)
  }, [deadline])
  if (deadline === null) return null
  return secondsLeft(deadline, now.deadline === deadline ? now.at : readAt)
}

// The seconds left at which the countdown is announced again.
const ANNOUNCE_AT = [30, 10]

// shouldAnnounce reports whether the seconds left have reached a point to
// announce since spoken was announced, or nothing was announced yet.
function shouldAnnounce(spoken: number | null, left: number | null): boolean {
  if (left === null) return false
  return spoken === null || ANNOUNCE_AT.some((at) => spoken > at && left <= at)
}

// Countdown is never a live region itself: one that changed every second
// would be read out every second.
function Countdown({ left }: { left: number }) {
  return <p role="timer" aria-live="off">{`Reverts automatically in ${left} s unless confirmed.`}</p>
}

function GuardList({ guards, overrides, canOverride, onToggle }: {
  guards: Guard[]
  overrides: string[]
  canOverride: boolean
  onToggle: (id: string, on: boolean) => void
}) {
  if (guards.length === 0) return null
  return (
    <ul aria-label="Guards" className="flex flex-col gap-2">
      {guards.map((g) => (
        <li key={g.id} className="flex flex-col gap-1">
          <div className="flex items-center gap-2">
            <StatusPill status={g.overridden ? "warn" : g.ok ? "ok" : "error"} label={g.overridden ? "Overridden" : g.ok ? "Passed" : "Failed"} />
            <span className="font-mono text-sm">{g.id}</span>
          </div>
          <p className="text-sm wrap-anywhere text-muted-foreground">{g.message}</p>
          {canOverride && g.overridable && (!g.ok || g.overridden) && (
            <div className="flex items-center gap-2">
              <Checkbox
                id={`override-${g.id}`}
                checked={overrides.includes(g.id)}
                onCheckedChange={(checked) => onToggle(g.id, checked === true)}
              />
              <Label htmlFor={`override-${g.id}`}>{`Override ${g.id}`}</Label>
            </div>
          )}
        </li>
      ))}
    </ul>
  )
}

function FailureAlert({ failure, refusal }: { failure: Failure } & Pick<ChangeDialogProps, "refusal">) {
  const own = refusal?.(failure)
  const told = isBlank(own) ? failure.message : own
  if (typeof told !== "string") return told
  return (
    <Alert variant="destructive" role="alert">
      <AlertDescription className="whitespace-pre-line wrap-anywhere">
        <Refusal text={told} />
      </AlertDescription>
    </Alert>
  )
}

function Steps({ changeId }: { changeId: string }) {
  const steps = useQuery({ queryKey: stepsQueryKey(changeId), queryFn: () => listSteps(changeId) })
  if (steps.isPending) return <Spinner aria-label="Loading the steps" />
  if (steps.isError) {
    return (
      <Alert variant="destructive" role="alert">
        <AlertDescription>{errorMessage(steps.error)}</AlertDescription>
      </Alert>
    )
  }
  return (
    <ol aria-label="Steps" className="flex flex-col gap-1 text-sm">
      {[...steps.data].sort((a, b) => a.ordinal - b.ordinal).map((s) => (
        <li key={s.id} className="flex flex-wrap items-center gap-2">
          <span className="font-mono">{`${s.id} (${s.action})`}</span>
          <StatusPill status={stateStatus(s.state)} label={stateLabel(s.state)} />
          {s.error !== null && <span className="whitespace-pre-line wrap-anywhere text-destructive-text">{stepReason(s.error.message)}</span>}
        </li>
      ))}
    </ol>
  )
}

// Applied shows a change after its apply and follows it: the event stream
// invalidates its query, so a confirmation, a revert by the timer or a
// composite's progress shows without a reload.
type Outcome = "running" | "done" | "failed"

const DONE_STATES = new Set(["completed", "confirmed", "kept", "repaired"])
const FAILED_STATES = new Set(["failed", "reverted", "needs_repair", "interrupted", "abandoned"])

function Applied({ applied, revertible, confirmLabel, doing, refusal, closeButton, close, onError, onProgress, onOutcome }: {
  applied: Change
  revertible: boolean
  confirmLabel: string
  doing?: string
  refusal: ChangeDialogProps["refusal"]
  closeButton: RefObject<HTMLButtonElement | null>
  close: () => void
  onError: (error: Failure | null) => void
  onProgress: (text: string) => void
  onOutcome: (outcome: Outcome) => void
}) {
  const client = useQueryClient()
  // The apply answer may carry a secret output, such as an enrollment token,
  // that onApplied shows once; the shared query cache must not keep it.
  const change = useQuery({
    queryKey: changeQueryKey(applied.id),
    queryFn: () => getChange(applied.id),
    initialData: { ...applied, output: null },
  })
  const [busy, setBusy] = useState(false)
  const current = change.data
  const steps = useQuery({
    queryKey: stepsQueryKey(applied.id),
    queryFn: () => listSteps(applied.id),
    enabled: current.class === "composite",
  })
  const awaitingComposite = current.class === "composite" && current.state === "awaiting_confirmation"
  const deadline = current.state === "pending" ? current.revertDeadline : awaitingComposite ? lastStepDeadline(steps.data) : null
  const readAt = awaitingComposite ? steps.dataUpdatedAt : change.dataUpdatedAt
  const counting = deadline !== null
  const left = useSecondsLeft(deadline, readAt)
  const [spoken, setSpoken] = useState(left)
  if (shouldAnnounce(spoken, left)) setSpoken(left)
  const progress =
    counting && spoken !== null
      ? `Reverts automatically in ${spoken} ${spoken === 1 ? "second" : "seconds"} unless confirmed.`
      : `Change ${current.state.replace(/_/g, " ")}.`
  useEffect(() => {
    onProgress(progress)
  }, [progress, onProgress])

  async function decide(confirm: boolean) {
    if (busy) return
    setBusy(true)
    onError(null)
    try {
      const next = await (confirm ? confirmChange(current.id) : revertChange(current.id))
      client.setQueryData(changeQueryKey(current.id), { ...next, output: null })
      if (current.class === "composite") void client.invalidateQueries({ queryKey: stepsQueryKey(current.id) })
    } catch (err) {
      onError(failureOf(err))
    } finally {
      setBusy(false)
    }
  }

  const failure = useChangeFailure(current)
  const outcome: Outcome =
    FAILED_STATES.has(current.state) || (failure !== null && current.state !== "applying" && current.state !== "awaiting_confirmation")
      ? "failed"
      : DONE_STATES.has(current.state)
        ? "done"
        : "running"
  useEffect(() => {
    onOutcome(outcome)
  }, [outcome, onOutcome])

  // The button that applied the change is Close now. While the change runs or
  // waits for Confirm, which only this dialog offers, one more Enter must not
  // press it. Confirm and Revert take the focus with them when they go.
  const waits = awaitsWord(current)
  const region = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const active = document.activeElement
    const lost = active === null || active === document.body
    if (outcome !== "running") {
      if (lost) closeButton.current?.focus()
    } else if (lost || active === closeButton.current) region.current?.focus()
  }, [outcome, waits, closeButton])
  return (
    <div
      ref={region}
      role="group"
      aria-label="Applied change"
      tabIndex={-1}
      className="flex flex-col gap-3 rounded-md outline-none focus-visible:ring-2 focus-visible:ring-ring"
      data-testid={outcome === "done" ? "change-done" : undefined}
    >
      <div>
        <StatusPill status={stateStatus(current.state)} label={stateLabel(current.state)} />
      </div>
      {outcome === "running" && (doing !== undefined || !waits) && (
        <p className="flex items-center gap-2 text-sm">
          <LoaderCircle aria-hidden className="size-4 shrink-0 animate-spin text-info-text" />
          {doing ?? (revertible ? `Working. Keep this open: press ${confirmLabel} at the end, or the change is taken back.` : "Working. You can close this.")}
        </p>
      )}
      {failure !== null && failure !== undefined && (
        <>
          <FailureAlert failure={failure} refusal={refusal} />
          <RegistryHelp error={failure} hostId={failure.hostId} onFollow={close} />
        </>
      )}
      {waits && (
        <div className="flex flex-col gap-2">
          {left !== null && <Countdown left={left} />}
          <div className="flex gap-2">
            <BusyButton busy={busy} onClick={() => void decide(true)}>
              {confirmLabel}
            </BusyButton>
            <Button variant="outline" aria-disabled={busy} onClick={() => void decide(false)}>
              Revert
            </Button>
          </div>
        </div>
      )}
      {current.class === "composite" && <Steps changeId={current.id} />}
      <Link to={`/changes/${encodeURIComponent(current.id)}`} className="text-sm underline underline-offset-4">
        View change
      </Link>
    </div>
  )
}

// WARNING is the op of a line that says what the plan risks.
const WARNING = "!"

const DIFF_ICON: Partial<Record<string, { icon: LucideIcon; label: string; className: string }>> = {
  [WARNING]: { icon: TriangleAlert, label: "Warning", className: "font-semibold text-warning-text" },
  "+": { icon: Plus, label: "Add", className: "text-success-text" },
  "-": { icon: Minus, label: "Remove", className: "text-destructive-text" },
  "~": { icon: Pencil, label: "Change", className: "text-info-text" },
}

// DiffLineView names its op by an icon; the op character stays in the text
// for copying but is hidden from sight and from screen readers, which hear
// the icon's name.
function DiffLineView({ line }: { line: DiffLine }) {
  const kind = DIFF_ICON[line.op]
  const Icon = kind?.icon
  return (
    <div className={`flex items-start gap-1.5 ${kind?.className ?? ""}`}>
      <span role={kind ? "img" : undefined} aria-label={kind?.label} className="inline-flex size-3.5 shrink-0 translate-y-px">
        {Icon && <Icon aria-hidden className="size-3.5" />}
      </span>
      <span className="whitespace-pre-wrap wrap-anywhere">
        <span aria-hidden className="sr-only">{`${line.op} `}</span>
        {line.text}
      </span>
    </div>
  )
}

const STEPS = [
  { id: "plan", label: "Plan" },
  { id: "confirm", label: "Confirm" },
  { id: "apply", label: "Apply" },
]

// planQueryKey identifies one plan request. connectEvents never refetches a
// query under "plan", because refetching it would post a new plan.
function planQueryKey(target: ChangeTarget, input: string, overrides: string[]) {
  return ["plan", target.name, target.version, target.hostId ?? null, input, overrides] as const
}

interface BodyProps extends Omit<ChangeDialogProps, "open" | "onOpenChange" | "title"> {
  busy: boolean
  setBusy: (busy: boolean) => void
  close: () => void
}

// ChangeDialogBody holds one opening's state; it mounts when the dialog
// opens, so closing forgets the plan, the overrides and the outcome.
export function ChangeDialogBody({ target, note, choices, input, plan: given, applying, doing, refusal, onApplied, onBack, after, busy, setBusy, close }: BodyProps) {
  const [overrides, setOverrides] = useState<string[]>([])
  const [typed, setTyped] = useState("")
  // Whether the field was left since the last letter: a word half typed is no mistake.
  const [left, setLeft] = useState(false)
  const [timeoutText, setTimeoutText] = useState(String(target.revertSeconds ?? CONFIRM_TIMEOUT_DEFAULT))
  const [error, setError] = useState<Failure | null>(null)
  const [applied, setApplied] = useState<Change | null>(null)
  const [progress, setProgress] = useState("")
  const [outcome, setOutcome] = useState<Outcome>("running")
  const closeButton = useRef<HTMLButtonElement>(null)
  const firstButton = useRef<HTMLButtonElement>(null)
  // The kit gives the focus to the first thing that takes it, which is the plan where it is
  // there at once. Its effect comes after this one.
  useEffect(() => queueMicrotask(() => firstButton.current?.focus()), [])
  const failed = useRef<HTMLDivElement>(null)
  const formBehind = useFormBehind()
  // The overrides are part of the plan's query key, so a toggle starts a
  // query with no data. Showing the last plan that was on the screen meanwhile
  // keeps the override checkbox mounted and focused, and lets it be unticked
  // when the replan is refused.
  const [lastPlan, setLastPlan] = useState<Plan | null>(null)
  const inputKey = JSON.stringify(input ?? {})
  const plansItself = given === undefined || overrides.length > 0

  const planned = useQuery({
    queryKey: planQueryKey(target, inputKey, overrides),
    queryFn: () => {
      const body = JSON.parse(inputKey) as Record<string, unknown>
      if (overrides.length > 0) body.overrides = overrides
      return planAction(target.name, target.version, body, target.hostId)
    },
    enabled: plansItself,
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
  })
  const checksAvailability = target.hostId !== undefined && target.module !== undefined
  const availability = useQuery({
    queryKey: ["availability", target.hostId, target.module],
    queryFn: () => getAvailability(target.hostId ?? "", target.module ?? ""),
    enabled: checksAvailability,
  })

  // The plan for the overrides now selected, once there is one. Only it may be
  // applied, never the last one kept on the screen.
  const current = plansItself ? planned.data : given
  if (current !== undefined && current !== lastPlan) setLastPlan(current)
  const plan = current ?? lastPlan
  const replanning = applied === null && plan !== null && planned.isFetching
  const planError = plansItself && planned.isError ? failureOf(planned.error) : null

  function toggleOverride(id: string, on: boolean) {
    setOverrides((cur) => (on ? [...cur.filter((x) => x !== id), id] : cur.filter((x) => x !== id)))
  }

  let unavailable: string | null = null
  if (availability.data !== undefined) {
    const action = availability.data.actions.find((a) => a.name === target.name)
    if (!availability.data.available) unavailable = availability.data.reason ?? "The module is unavailable on this host."
    else if (action !== undefined && !action.available) unavailable = action.reason ?? "The action is unavailable on this host."
  }
  const guardsOk = plan !== null && plan.guards.every((g) => g.ok)
  const confirmed = plan === null || plan.confirmation === null || typed === plan.confirmation
  const mismatch = left && typed !== "" && !confirmed
  const revertible = target.revertible === true
  const timeoutSeconds = confirmTimeout(timeoutText)
  const timeoutOk = !revertible || timeoutSeconds !== null
  // Until the availability check has answered, nothing says the action may run.
  const availabilityKnown = !checksAvailability || availability.isSuccess
  const canApply = current !== undefined && !planned.isFetching && guardsOk && confirmed && timeoutOk && availabilityKnown && unavailable === null

  async function apply() {
    if (plan === null || !canApply) return
    setBusy(true)
    setError(null)
    try {
      const options = revertible && timeoutSeconds !== null ? { confirmTimeoutSeconds: timeoutSeconds } : {}
      const change = await applyPlan(plan, plan.confirmation === null ? undefined : typed, options)
      setApplied(change)
      onApplied?.(change)
    } catch (err) {
      setError(failureOf(err))
    } finally {
      setBusy(false)
    }
  }

  const slow = useSlow(busy && applied === null && !isBlank(applying))
  const shownError = error ?? planError
  // It stands under the plan, which may fill all that is in sight.
  useEffect(() => {
    if (shownError !== null) failed.current?.scrollIntoView({ block: "nearest" })
  }, [shownError])
  const verb = verbOf(target.name)
  let step = "plan"
  let stepFailed = false
  if (applied !== null) {
    step = "apply"
    stepFailed = outcome === "failed"
  } else if (busy || (plan !== null && error !== null)) {
    step = "apply"
    stepFailed = error !== null
  } else if (plan !== null) {
    step = "confirm"
  } else {
    stepFailed = planError !== null
  }
  return (
    <>
      <Stepper steps={STEPS} current={step} failed={stepFailed} done={applied !== null && outcome === "done"} />
      <div className="-mx-6 min-h-0 overflow-y-auto px-6 py-1">
        <div className="flex min-w-0 flex-col gap-4">
          {!isBlank(note) && (
            <Alert variant="warning">
              <AlertDescription>{note}</AlertDescription>
            </Alert>
          )}
          {unavailable !== null && (
            <Alert variant="warning" role="status">
              <AlertTitle as="h3">Unavailable</AlertTitle>
              <AlertDescription>{unavailable}</AlertDescription>
            </Alert>
          )}
          {checksAvailability && availability.isError && (
            <Alert variant="warning" role="status">
              <AlertTitle as="h3">Availability unknown</AlertTitle>
              <AlertDescription>{`Whether the action is available could not be checked: ${errorMessage(availability.error)}`}</AlertDescription>
            </Alert>
          )}
          {applied !== null && outcome === "done" && after}
          {applied === null && !isBlank(choices) && <fieldset disabled={busy}>{choices}</fieldset>}
          {applied !== null ? (
            <Applied applied={applied} revertible={revertible} confirmLabel={target.confirmLabel ?? "Confirm"} doing={doing} refusal={refusal} closeButton={closeButton} close={close} onError={setError} onProgress={setProgress} onOutcome={setOutcome} />
          ) : plan === null ? (
            shownError === null && <Spinner aria-label="Planning the change" />
          ) : (
            <div className="flex min-w-0 flex-col gap-4">
              <pre aria-label="Planned changes" tabIndex={0} className="overflow-x-auto rounded-md bg-muted p-3 font-mono text-xs">
                {[...plan.diff.filter((d) => d.op === WARNING), ...plan.diff.filter((d) => d.op !== WARNING)].map((d, i) => (
                  <DiffLineView key={i} line={d} />
                ))}
              </pre>
              <GuardList guards={plan.guards} overrides={overrides} canOverride={given === undefined || input !== undefined} onToggle={toggleOverride} />
              {revertible && (
                <div className="flex flex-col gap-2">
                  <Label htmlFor="change-confirm-timeout">Revert after (seconds)</Label>
                  <Input
                    id="change-confirm-timeout"
                    type="number"
                    inputMode="numeric"
                    min={CONFIRM_TIMEOUT_MIN}
                    max={CONFIRM_TIMEOUT_MAX}
                    step={1}
                    value={timeoutText}
                    aria-describedby="change-confirm-timeout-help"
                    aria-invalid={timeoutSeconds === null}
                    onChange={(e) => setTimeoutText(e.target.value)}
                  />
                  <span id="change-confirm-timeout-help" className={timeoutSeconds === null ? "text-xs text-destructive-text" : "text-xs text-muted-foreground"}>
                    {timeoutSeconds === null
                      ? `Enter a whole number of seconds from ${CONFIRM_TIMEOUT_MIN} to ${CONFIRM_TIMEOUT_MAX}`
                      : "Unless you confirm the change within this time, it is reverted on the host."}
                  </span>
                </div>
              )}
            </div>
          )}
          {shownError !== null && (
            <div ref={failed}>
              <FailureAlert failure={shownError} refusal={refusal} />
            </div>
          )}
        </div>
      </div>
      {/* Beside the button that waits for it, however long the plan is. */}
      {applied === null && plan !== null && plan.confirmation !== null && (
        <div className="flex flex-col gap-2">
          <Label htmlFor="change-confirmation" className="wrap-anywhere">{`Type ${plan.confirmation} to confirm`}</Label>
          <Input
            id="change-confirmation"
            autoComplete="off"
            value={typed}
            aria-invalid={mismatch}
            aria-describedby={mismatch ? "change-confirmation-error" : undefined}
            onChange={(e) => {
              setTyped(e.target.value)
              setLeft(false)
            }}
            onBlur={() => setLeft(true)}
          />
          {mismatch && (
            <p id="change-confirmation-error" className="text-sm text-destructive-text">
              Does not match
            </p>
          )}
        </div>
      )}
      {/* Mounted before the first announcement: a live region inserted
          together with its text is not reliably read out. */}
      <p role="status" aria-label="Change progress" aria-live="polite" className="sr-only">
        {replanning ? "Planning the change" : progress}
      </p>
      {applying !== undefined && applied === null && (
        <p role="status" aria-live="polite" className="text-sm empty:absolute">
          {slow && applying}
        </p>
      )}
      <DialogFooter>
        {applied === null && (
          <Button ref={firstButton} type="button" variant="outline" disabled={busy} onClick={onBack ?? close}>
            {onBack !== undefined || formBehind ? "Back" : "Cancel"}
          </Button>
        )}
        {/* One button, so the focus stays in the dialog when Apply turns into Close. */}
        <BusyButton
          ref={closeButton}
          variant={applied !== null ? "outline" : (target.destructive ?? verb.destructive) ? "destructive" : "default"}
          busy={busy || replanning}
          disabled={applied === null && !busy && !canApply}
          onClick={(event) => {
            if (applied === null) void apply()
            // The second click of a double click on Apply comes here too.
            else if (event.detail < 2) close()
          }}
        >
          {applied === null ? (target.applyLabel ?? verb.label) : "Close"}
        </BusyButton>
      </DialogFooter>
    </>
  )
}

// ChangeDialog plans one action, shows what it will do and the guards it
// ran, and applies it. A failed guard the action marks overridable can be
// overridden, which plans again with the guard listed in "overrides".
export function ChangeDialog({ open, onOpenChange, title, ...body }: ChangeDialogProps) {
  const [busy, setBusy] = useState(false)
  const [sent, setSent] = useState(false)
  if (!open && sent) setSent(false)
  const formBehind = useFormBehind()

  // While an apply is in flight the dialog stays open, so its outcome
  // cannot be lost. One that has closed still reports a press outside it until
  // its exit animation ends, such as in the form that Back leads to.
  function changeOpen(next: boolean) {
    if (!next && (busy || !open)) return
    // What was typed is not lost to an Escape.
    if (!next && !sent && formBehind && body.onBack !== undefined) body.onBack()
    else onOpenChange(next)
  }

  useWayBack(open && formBehind && !busy && !sent, () => changeOpen(false))

  const { hostId } = body.target
  // Only what the page has read already: the name is not worth a request.
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts, enabled: false })
  const where = hostId === undefined ? "On the controller" : `On host ${hosts.data?.hosts.find((h) => h.id === hostId)?.name ?? hostId}`
  return (
    <Dialog open={open} onOpenChange={changeOpen}>
      <DialogContent className="flex max-h-[90dvh] flex-col overflow-hidden">
        <DialogHeader className="pe-7">
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{where}</DialogDescription>
        </DialogHeader>
        {open && (
          <ChangeDialogBody
            {...body}
            onApplied={(change) => {
              setSent(true)
              body.onApplied?.(change)
            }}
            busy={busy}
            setBusy={setBusy}
            close={() => changeOpen(false)}
          />
        )}
      </DialogContent>
    </Dialog>
  )
}
