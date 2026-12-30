import { useEffect, useRef, useState, type FormEvent } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Label } from "darkraise-ui/components/label"
import { RadioGroup, RadioGroupItem } from "darkraise-ui/components/radio-group"
import { Textarea } from "darkraise-ui/components/textarea"
import {
  ApiError,
  HOSTS_QUERY_KEY,
  changeQueryKey,
  effectsQueryKey,
  errorMessage,
  listHosts,
  listSteps,
  releaseChange,
  repairChange,
  stepsQueryKey,
  undoChange,
} from "@/api/client"
import type { Change, Plan } from "@/api/types"
import { BusyButton, LeavingButton } from "@/components/busy-button"
import { Confirmation } from "@/components/change-confirmation"
import { ChangeDialog } from "@/components/change-dialog"
import { ManualConsent } from "@/components/manual-consent"
import { Refusal } from "@/components/refusal"
import { awaitsWord, lastStepDeadline } from "@/lib/change-state"
import { inWordsFor } from "@/lib/refusal"
import { undoOffered } from "@/lib/undo"
import { canOnHost, HostScope, isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"

const MAX_RELEASE_REASON = 500

// OPEN_EFFECT is the id of the button that resolves a change's first open effect.
export const OPEN_EFFECT = "open-effect"

// The actions whose undo starts the images of before on the data as it is now.
const PUTS_IMAGES_BACK = new Set(["stacks.stack.deploy", "stacks.stack.update", "docker.compose.update", "databases.instance.update"])

function UndoDialog({ change, onClose, onDone }: { change: Change; onClose: () => void; onDone: (message: string) => void }) {
  const client = useQueryClient()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [conflict, setConflict] = useState(false) // whether another try would be refused as well

  async function undo() {
    setBusy(true)
    setError(null)
    try {
      const next = await undoChange(change.id)
      client.setQueryData(changeQueryKey(change.id), next)
      void client.invalidateQueries({ queryKey: effectsQueryKey(change.id) })
      onDone("Undo started.")
      onClose()
    } catch (err) {
      setConflict(err instanceof ApiError && err.code === "core.undo_conflict")
      setError(errorMessage(await inWordsFor(change.action, err)))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={(next) => (next || busy ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Undo this change?</DialogTitle>
          <DialogDescription>
            Darkpanel runs the change's inverse. It refuses when something since then stands in the way.
          </DialogDescription>
        </DialogHeader>
        {PUTS_IMAGES_BACK.has(change.action) && (
          <Alert variant="warning">
            <AlertDescription>
              An undo puts no data back. A database that a newer version converted needs its backup from before this change: restore it after the
              undo.
            </AlertDescription>
          </Alert>
        )}
        {error !== null && (
          <Alert variant="destructive" role="alert">
            <AlertDescription className="wrap-anywhere">
              <Refusal text={error} />
            </AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={onClose}>
            {conflict ? "Close" : "Cancel"}
          </Button>
          {!conflict && (
            <BusyButton busy={busy} onClick={() => void undo()}>
              Undo
            </BusyButton>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// waitsForAHost reports whether change is a composite that still runs. Nothing
// bounds how long a host takes for a step of one, so it can be given up as it
// is; the controller refuses that while the step is its own.
function waitsForAHost(change: Change): boolean {
  return change.class === "composite" && ["applying", "undoing", "recovering"].includes(change.state)
}

function ReleaseDialog({ change, onClose, onDone }: { change: Change; onClose: () => void; onDone: (message: string) => void }) {
  const client = useQueryClient()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const reason = String(new FormData(event.currentTarget).get("reason") ?? "").trim()
    if (reason === "") {
      setError("Enter why the change is given up")
      return
    }
    setBusy(true)
    setError(null)
    try {
      const res = await releaseChange(change.id, reason)
      client.setQueryData(changeQueryKey(change.id), res.change)
      void client.invalidateQueries({ queryKey: effectsQueryKey(change.id) })
      const n = res.abandoned.length
      onDone(`Released. ${n} ${n === 1 ? "effect" : "effects"} abandoned.`)
      onClose()
    } catch (err) {
      setError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={(next) => (next || busy ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Release this change?</DialogTitle>
          <DialogDescription>
            {waitsForAHost(change)
              ? "Releasing gives the change up: it runs no further step and its lock is freed. What its host is still doing is not stopped."
              : "Releasing gives the change up: its locks are freed and every effect it could not settle is abandoned as it is."}
          </DialogDescription>
        </DialogHeader>
        <form className="flex flex-col gap-4" onSubmit={(event) => void submit(event)}>
          <div className="flex flex-col gap-2">
            <Label htmlFor="release-reason">Reason</Label>
            <Textarea id="release-reason" name="reason" required maxLength={MAX_RELEASE_REASON} rows={3} />
          </div>
          {error !== null && (
            <Alert variant="destructive" role="alert">
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          )}
          <DialogFooter>
            <BusyButton type="submit" variant="destructive" busy={busy}>
              Release
            </BusyButton>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

// StepDecision repairs a composite by deciding one step: the operator says
// whether its work counts as reverted or as applied. Only the step at the
// composite's cursor can be decided, which the engine checks.
function StepDecision({ change, onError }: { change: Change; onError: (m: string | null) => void }) {
  const client = useQueryClient()
  const steps = useQuery({ queryKey: stepsQueryKey(change.id), queryFn: () => listSteps(change.id) })
  const [step, setStep] = useState("")
  const [as, setAs] = useState<"reverted" | "applied">("reverted")
  const [busy, setBusy] = useState(false)

  async function decide() {
    setBusy(true)
    onError(null)
    try {
      const res = await repairChange(change.id, { step, as })
      if (res.change !== undefined) client.setQueryData(changeQueryKey(res.change.id), res.change)
      void client.invalidateQueries({ queryKey: changeQueryKey(change.id) })
      void client.invalidateQueries({ queryKey: stepsQueryKey(change.id) })
    } catch (err) {
      onError(errorMessage(err))
    } finally {
      setBusy(false)
    }
  }

  if (steps.data === undefined || steps.data.length === 0) return null
  return (
    <fieldset className="flex flex-col gap-3 rounded-md border p-3">
      <legend className="px-1 text-sm font-medium">Decide a step</legend>
      <RadioGroup value={step} onValueChange={setStep} aria-label="Step">
        {[...steps.data].sort((a, b) => a.ordinal - b.ordinal).map((s) => (
          <div key={s.id} className="flex items-center gap-2">
            <RadioGroupItem id={`decide-step-${s.id}`} value={s.id} />
            <Label htmlFor={`decide-step-${s.id}`}>{`${s.id} (${s.state})`}</Label>
          </div>
        ))}
      </RadioGroup>
      <RadioGroup value={as} onValueChange={(v) => setAs(v as "reverted" | "applied")} aria-label="Count it as">
        {(["reverted", "applied"] as const).map((v) => (
          <div key={v} className="flex items-center gap-2">
            <RadioGroupItem id={`decide-as-${v}`} value={v} />
            <Label htmlFor={`decide-as-${v}`}>{v === "reverted" ? "Reverted" : "Applied"}</Label>
          </div>
        ))}
      </RadioGroup>
      <LeavingButton className="self-start" variant="outline" disabled={step === ""} busy={busy} onClick={() => void decide()}>
        Decide step
      </LeavingButton>
    </fieldset>
  )
}

// useCanOperate reports whether the caller may undo or repair change: a
// change on a host needs operate there, a controller change needs admin, and so
// does one whose action is an admin's.
function useCanOperate(change: Change): boolean {
  const admin = isAdmin(useSession().session)
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts, enabled: !admin && change.hostId !== null })
  const host = hosts.data?.hosts.find((h) => h.id === change.hostId)
  return admin || (change.needsAdmin !== true && host !== undefined && canOnHost(host, "operate"))
}

// ChangeActions offers what can be done to a change: Confirm and Revert on
// one that waits for a word, Undo on an undoable one, Release on a composite that may wait for its host, and Repair, Release
// and, for a composite, a step decision on one that needs repair.
export function ChangeActions({ change }: { change: Change }) {
  const client = useQueryClient()
  const admin = isAdmin(useSession().session)
  const operate = useCanOperate(change)
  const [dialog, setDialog] = useState<"undo" | "release" | null>(null)
  const [repairPlan, setRepairPlan] = useState<Plan | null>(null)
  const [repairing, setRepairing] = useState(false)
  const [refused, setRefused] = useState<string | null>(null) // a repair that needs the operator's consent
  const [error, setError] = useState<string | null>(null)
  const [leads, setLeads] = useState(false) // whether the error is about an open effect that this page can resolve
  const [notice, setNotice] = useState<string | null>(null)
  const [repaired, setRepaired] = useState(false)
  const noticeRef = useRef<HTMLParagraphElement>(null)
  const needsRepair = change.state === "needs_repair"
  // A step waits for the word that its composite gets.
  const waits = change.parentChangeId === null && awaitsWord(change)
  const steps = useQuery({ queryKey: stepsQueryKey(change.id), queryFn: () => listSteps(change.id), enabled: waits && change.class === "composite" })
  const releasable = admin && (needsRepair || waitsForAHost(change))

  // The button that opened a dialog may be gone once its action has moved
  // the change on, and the dialog can only give focus back to an element
  // still on the page, so the notice takes it. This effect runs after the
  // closing dialog's own focus restore, as cleanups run before effects.
  useEffect(() => {
    if (notice !== null) noticeRef.current?.focus()
  }, [notice])

  async function repair(manual = false) {
    setRefused(null)
    setRepaired(false)
    setRepairing(true)
    setError(null)
    setLeads(false)
    setNotice(null)
    try {
      const res = await repairChange(change.id, manual ? { input: { manual } } : {})
      if (res.plan !== undefined) setRepairPlan(res.plan)
      if (res.change !== undefined) client.setQueryData(changeQueryKey(res.change.id), res.change)
      void client.invalidateQueries({ queryKey: changeQueryKey(change.id) })
    } catch (err) {
      if (!manual && err instanceof ApiError && err.code === "firewall.manual_required") setRefused(err.message)
      else {
        setLeads(err instanceof ApiError && err.code === "core.needs_repair" && document.getElementById(OPEN_EFFECT) !== null)
        setError(errorMessage(await inWordsFor(change.action, err)))
      }
    } finally {
      setRepairing(false)
    }
  }

  // A release moves the change out of needs_repair; the report of what it
  // abandoned must outlive that.
  if (!operate || (!waits && !undoOffered(change) && !needsRepair && !releasable && notice === null)) return null
  return (
    <section aria-label="Actions" className="flex flex-col gap-3">
      {waits && (
        <HostScope value="operate">
          <p className="text-sm">This change is taken back unless somebody confirms it.</p>
          <Confirmation
            changeId={change.id}
            deadline={change.class === "composite" ? lastStepDeadline(steps.data) : change.revertDeadline}
            keepLabel="Confirm"
            onDecided={(kept) => {
              void client.invalidateQueries({ queryKey: effectsQueryKey(change.id) })
              setNotice(kept ? "Confirmed. The change stays." : "Revert started.")
            }}
          />
        </HostScope>
      )}
      <div className="flex flex-wrap gap-2">
        {undoOffered(change) && (
          <Button variant="outline" onClick={() => setDialog("undo")}>
            Undo
          </Button>
        )}
        {needsRepair && (
          <LeavingButton busy={repairing} onClick={() => void repair()}>
            Repair
          </LeavingButton>
        )}
        {releasable && (
          <Button variant="destructive" onClick={() => setDialog("release")}>
            Release
          </Button>
        )}
      </div>
      {needsRepair && change.class === "composite" && <StepDecision change={change} onError={setError} />}
      {error !== null && (
        <Alert variant="destructive" role="alert">
          <AlertDescription className="wrap-anywhere">
            <Refusal text={error} />
            {leads && (
              <div className="mt-2">
                <Button size="sm" variant="outline" onClick={() => document.getElementById(OPEN_EFFECT)?.click()}>
                  Preview the open effect
                </Button>
              </div>
            )}
          </AlertDescription>
        </Alert>
      )}
      {notice !== null && (
        <p ref={noticeRef} role="status" tabIndex={-1} className="text-sm">
          {notice}
        </p>
      )}
      {dialog === "undo" && <UndoDialog change={change} onClose={() => setDialog(null)} onDone={setNotice} />}
      {dialog === "release" && <ReleaseDialog change={change} onClose={() => setDialog(null)} onDone={setNotice} />}
      <ManualConsent refused={refused} onCancel={() => setRefused(null)} onAgree={() => void repair(true)} />
      {repairPlan !== null && (
        <ChangeDialog
          open
          onOpenChange={(next) => {
            if (next) return
            setRepairPlan(null)
            if (repaired) setNotice("The repair was applied.")
          }}
          title="Repair the change"
          target={{ name: repairPlan.action, version: repairPlan.version, hostId: repairPlan.hostId ?? undefined }}
          plan={repairPlan}
          onApplied={() => {
            setRepaired(true)
            void client.invalidateQueries({ queryKey: changeQueryKey(change.id) })
          }}
        />
      )}
    </section>
  )
}
