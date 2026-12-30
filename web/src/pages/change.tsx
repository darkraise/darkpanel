import { useState } from "react"
import { Link, useParams } from "react-router"
import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Label } from "darkraise-ui/components/label"
import { RadioGroup, RadioGroupItem } from "darkraise-ui/components/radio-group"
import { Spinner } from "darkraise-ui/components/spinner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { History, Minus, Pencil, Plus, type LucideIcon } from "lucide-react"
import {
  ApiError,
  changeQueryKey,
  effectsQueryKey,
  errorMessage,
  getChange,
  listEffects,
  listSteps,
  observeEffect,
  readAction,
  resolveEffect,
  stepsQueryKey,
} from "@/api/client"
import type { AuditList, Change, ChangeError, Effect, EffectKind, StateDoc } from "@/api/types"
import { CommandBlock } from "@/components/command-block"
import { PageNotFound } from "@/components/page-not-found"
import { Refusal } from "@/components/refusal"
import { RegistryHelp } from "@/components/registry-help"
import { Fact } from "@/components/visual/fact"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusDot } from "@/components/visual/status-dot"
import { Stepper } from "@/components/visual/stepper"
import { statusText, type Status } from "@/components/visual/status"
import { useAbout } from "@/lib/audited"
import { stepReason } from "@/lib/change-failure"
import { stateLabel, stateStatus } from "@/lib/change-state"
import { formatTime } from "@/lib/format"
import { usePageTitle } from "@/lib/page-title"
import { useActionTitle } from "@/lib/use-action-title"
import { useNames } from "@/lib/use-names"
import { hasWords, inWordsFor, ownWordsFor } from "@/lib/refusal"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { visible } from "@/lib/visible"
import { moduleRegistry } from "@/modules/registry"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"
import { ChangeActions, OPEN_EFFECT } from "./change-actions"

function StateText({ state, text = stateLabel(state) }: { state: string; text?: string }) {
  return (
    <span className="inline-flex items-center gap-1.5">
      <StatusDot status={stateStatus(state)} label={text} />
      <span aria-hidden>{text}</span>
    </span>
  )
}

const KIND: Record<EffectKind, { icon: LucideIcon; label: string; status: Status }> = {
  create: { icon: Plus, label: "Create", status: "ok" },
  modify: { icon: Pencil, label: "Modify", status: "warn" },
  delete: { icon: Minus, label: "Delete", status: "error" },
}

const STEPS = [
  { id: "plan", label: "Plan" },
  { id: "confirm", label: "Confirm" },
  { id: "apply", label: "Apply" },
]
const UNDO = { id: "undo", label: "Undo" }

// A stored change was planned and confirmed already; it settles once its
// state is final, failed when the apply did not hold. One that is taken back
// without an error did hold until then.
function ChangeProgress({ state, error }: Change) {
  const status = stateStatus(state)
  if (error === null && (state === "undoing" || state === "reverted")) {
    return <Stepper steps={[...STEPS, UNDO]} current={UNDO.id} done={state === "reverted"} />
  }
  const failed = status === "error" || state === "reverted" || state === "abandoned"
  return <Stepper steps={STEPS} current="apply" failed={failed} done={status === "ok"} />
}

function ChangeLink({ id }: { id: string }) {
  return (
    <Link to={`/changes/${encodeURIComponent(id)}`} className="font-mono underline underline-offset-4">
      {id}
    </Link>
  )
}

function Doc({ label, doc }: { label: string; doc: StateDoc | null }) {
  return (
    <div className="flex flex-col gap-1">
      <span className="text-sm font-medium">{label}</span>
      <pre aria-label={label} className="overflow-x-auto rounded-md bg-muted p-2 font-mono text-xs">
        {/* Its values can come from others, such as the comment of a DNS record. */}
        {doc === null ? "—" : JSON.stringify(doc.state, null, 2).split("\n").map(visible).join("\n")}
      </pre>
    </div>
  )
}

function LinkFact({ label, id }: { label: string; id: string }) {
  return (
    <Badge variant="outline" className="max-w-full gap-1.5 whitespace-normal">
      <span className="text-muted-foreground shrink-0">{label}</span>
      <span className="min-w-0 break-all">
        <ChangeLink id={id} />
      </span>
    </Badge>
  )
}

function EngineError({ error }: { error: ChangeError }) {
  return (
    <>
      <p className="whitespace-pre-line">
        <span className="font-mono">{error.code}</span>
        {`: ${error.message}`}
      </p>
      {error.cause !== undefined && error.cause !== "" && (
        <p>
          {"Cause: "}
          <span className="font-mono">{error.cause}</span>
        </p>
      )}
    </>
  )
}

// ChangeErrorAlert says what a change failed with. The engine's own text names internal
// ids, so it stands behind Details where the action has words for people.
function ChangeErrorAlert({ action, error }: { action: string; error: ChangeError }) {
  const words = useQuery({
    queryKey: ["change-error-words", action, error],
    queryFn: () => ownWordsFor(action, error),
    enabled: hasWords(action),
    staleTime: Infinity,
  })
  if (words.isLoading) return null
  const own = words.data === undefined || words.data === error.message ? stepReason(error.message) : words.data
  return (
    <Alert variant="destructive" role="alert">
      <AlertDescription className="wrap-anywhere">
        {own === error.message ? (
          <EngineError error={error} />
        ) : (
          <>
            <p className="whitespace-pre-line">
              <Refusal text={own} />
            </p>
            <details className="mt-1">
              <summary className="w-fit cursor-pointer rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring">Details</summary>
              <EngineError error={error} />
            </details>
          </>
        )}
      </AlertDescription>
    </Alert>
  )
}

function classText({ class: kind, noUndo, nothingLeft }: Change): string {
  if (nothingLeft === true) return "Nothing left to undo"
  if (kind === "irreversible" || (kind === "compensable" && noUndo === true)) return "Cannot be undone"
  if (kind === "compensable") return "Can be undone"
  if (kind === "revertible") return "Reverts unless confirmed"
  return kind === "composite" ? "Made of several steps" : stateLabel(kind)
}

interface WayBack {
  // The page of a host where the action that takes the change back is found.
  to?: string
  command?: string
}

// wayBackOf tells where the action that takes a change back is found. input is that of the
// change.
function wayBackOf({ hostId, compensatedBy }: Change, input: unknown): WayBack {
  if (compensatedBy === null) return {}
  const { hostId: host, moduleId } = (typeof input === "object" && input !== null ? input : {}) as Partial<Record<string, unknown>>
  const pageOf = (id: string, module: string) => `/hosts/${encodeURIComponent(id)}/${encodeURIComponent(module)}`
  if (compensatedBy.startsWith("core.module.")) {
    if (typeof host !== "string" || typeof moduleId !== "string") return {}
    // Only a module that is off by default is turned on and off on its page.
    if (moduleRegistry.some((m) => m.id === moduleId && m.off !== undefined)) return { to: pageOf(host, moduleId) }
    return { command: `darkpanel module ${compensatedBy.slice("core.module.".length)} --host-id ${host} --module-id ${moduleId}` }
  }
  const module = compensatedBy.slice(0, compensatedBy.indexOf("."))
  return hostId !== null && moduleRegistry.some((m) => m.id === module && m.routes !== undefined) ? { to: pageOf(hostId, module) } : {}
}

function Summary({ change }: { change: Change }) {
  const names = useNames()
  const titleOf = useActionTitle()
  // The input, which says what the change is about, is in its entries of the audit log alone.
  const log = useQuery({
    queryKey: ["audit", "change", change.id],
    queryFn: () => readAction<AuditList>("core.audit.list", 1, { changeId: change.id, limit: 20 }),
  })
  const entries = log.data?.entries ?? []
  const about = useAbout(entries, names)
  const wayBack = wayBackOf(change, entries.find((e) => e.changeId === change.id && e.input !== null)?.input)
  const { object, id, hosts } = entries.map(about).find((a) => a.object !== undefined || a.hosts !== undefined) ?? {}
  return (
    <div className="flex flex-col gap-4">
      <ChangeProgress {...change} />
      <div className="flex flex-wrap gap-1">
        {object !== undefined && <Fact label="Object" value={object} title={id} mono />}
        {change.hostId === null ? <Fact label="Host" value={hosts ?? "The controller"} /> : <Fact label="Host" value={names.host(change.hostId)} title={change.hostId} mono />}
        <Fact label="User" value={names.actor(change.actor)} title={change.actor} mono />
        {change.compensatedBy === null && <Fact label="Kind" value={classText(change)} />}
        <Fact label="Created" value={formatTime(change.createdAt)} />
        <Fact label="Updated" value={formatTime(change.updatedAt)} />
        {change.revertDeadline !== null && <Fact label="Revert deadline" value={formatTime(change.revertDeadline)} />}
        {change.owner !== null && <Fact label="Running now" value={stateLabel(change.owner)} />}
        {change.parentChangeId !== null && <LinkFact label="Step of" id={change.parentChangeId} />}
        {change.repairedBy !== null && <LinkFact label="Repaired by" id={change.repairedBy} />}
        {change.repairOutcome !== null && <Fact label="Repair outcome" value={stateLabel(change.repairOutcome)} />}
        {change.compensatedBy !== null && <Fact label="Way back" value={titleOf(change.compensatedBy)} title={change.compensatedBy} to={wayBack.to} />}
        <Fact label="Action" value={change.action} mono />
        <Fact label="Change" value={change.id} mono />
      </div>
      {wayBack.command !== undefined && <CommandBlock label="Way back, on the command line" text={wayBack.command} />}
      {change.error !== null && <ChangeErrorAlert action={change.action} error={change.error} />}
      {change.error !== null && <RegistryHelp error={change.error} hostId={change.hostId} />}
    </div>
  )
}

function Steps({ changeId }: { changeId: string }) {
  const titleOf = useActionTitle()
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
    <section aria-label="Steps" className="flex flex-col gap-2">
      <h2 className="text-lg font-semibold">Steps</h2>
      <div className={STACKED_FRAME}>
        <Table aria-label="Steps" ref={focusableScroller("Steps table")} className={STACKED_TABLE}>
          <TableHeader className={STACKED_HEAD}>
            <TableRow>
              <TableHead>#</TableHead>
              <TableHead>Step</TableHead>
              <TableHead>Action</TableHead>
              <TableHead>State</TableHead>
              <TableHead>Change</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={STACKED_BODY}>
            {[...steps.data].sort((a, b) => a.ordinal - b.ordinal).map((s) => (
              <TableRow key={s.id} className={STACKED_ROW}>
                <TableCell data-label="#" className={STACKED_CELL}>
                  {s.ordinal}
                </TableCell>
                <TableCell data-label="Step" className={STACKED_CELL}>
                  <span className="font-mono">{s.id}</span>
                </TableCell>
                <TableCell data-label="Action" className={STACKED_CELL}>
                  <span title={s.action}>{titleOf(s.action.replace(/\/v\d+$/, ""))}</span>
                </TableCell>
                <TableCell data-label="State" className={`whitespace-normal ${STACKED_CELL}`}>
                  <div className="min-w-0">
                    <StateText state={s.error !== null ? "failed" : s.state} text={stateLabel(s.state)} />
                    {s.error !== null && <p className="text-xs text-destructive-text">{stepReason(s.error.message)}</p>}
                  </div>
                </TableCell>
                <TableCell data-label="Change" className={`whitespace-normal ${STACKED_CELL}`}>
                  {s.childChangeId === "" ? "—" : <ChangeLink id={s.childChangeId} />}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </section>
  )
}

// ResolveDialog shows what an unresolved effect's resource looks like now,
// read without changing anything, and only then offers the resolutions the
// module allows.
function ResolveDialog({ action, effect, onClose }: { action: string; effect: Effect; onClose: () => void }) {
  const client = useQueryClient()
  const observed = useQuery({
    queryKey: ["observe", effect.changeId, effect.seq],
    queryFn: () =>
      observeEffect(effect.changeId, effect.seq).catch(async (err: unknown) => {
        throw await inWordsFor(action, err)
      }),
    staleTime: 0,
    gcTime: 0,
  })
  const [resource, setResource] = useState("")
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  async function resolve(resolution: "accept" | "reconcile") {
    if (busy) return
    setBusy(true)
    setError(null)
    try {
      // The picked candidate tells reconcile which object to act on; accept
      // takes the resource as it is, so it sends none.
      await resolveEffect(effect.changeId, effect.seq, resolution === "reconcile" && resource !== "" ? { resolution, resource } : { resolution })
      void client.invalidateQueries({ queryKey: effectsQueryKey(effect.changeId) })
      void client.invalidateQueries({ queryKey: changeQueryKey(effect.changeId) })
      onClose()
    } catch (err) {
      setError(errorMessage(await inWordsFor(action, err)))
    } finally {
      setBusy(false)
    }
  }

  const obs = observed.data?.observation
  const allowed = observed.data?.allowed ?? ["accept", "reconcile"]
  const candidates = obs?.candidates ?? []
  const needsChoice = candidates.length > 1 && resource === ""
  return (
    <Dialog open onOpenChange={(next) => (next || busy ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{`Resolve effect ${effect.seq}`}</DialogTitle>
          <DialogDescription>{`${effect.kind} ${effect.resource}`}</DialogDescription>
        </DialogHeader>
        {observed.isPending ? (
          <Spinner aria-label="Observing the resource" />
        ) : observed.isError ? (
          <Alert variant="destructive" role="alert">
            <AlertDescription>{errorMessage(observed.error)}</AlertDescription>
          </Alert>
        ) : (
          <div className="flex flex-col gap-3">
            <Doc label="Before" doc={effect.before} />
            <Doc label="Intended" doc={effect.after} />
            <Doc label="Now" doc={obs?.current ?? null} />
            {candidates.length > 1 && (
              <fieldset className="flex flex-col gap-2">
                <legend className="text-sm font-medium">{`${obs?.matches ?? candidates.length} objects match; pick the one this change made`}</legend>
                <RadioGroup value={resource} onValueChange={setResource} aria-label="Matching objects">
                  {candidates.map((c) => (
                    <div key={c.resource} className="flex items-center gap-2">
                      <RadioGroupItem id={`candidate-${c.resource}`} value={c.resource} />
                      <Label htmlFor={`candidate-${c.resource}`} className="font-mono">
                        {c.resource}
                      </Label>
                    </div>
                  ))}
                </RadioGroup>
              </fieldset>
            )}
          </div>
        )}
        {error !== null && (
          <Alert variant="destructive" role="alert">
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          {allowed.includes("accept") && (
            <Button variant="outline" disabled={observed.data === undefined} aria-disabled={busy} onClick={() => void resolve("accept")}>
              Accept as it is
            </Button>
          )}
          {allowed.includes("reconcile") && (
            <Button disabled={observed.data === undefined || needsChoice} aria-disabled={busy} onClick={() => void resolve("reconcile")}>
              Reconcile
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function EffectKindCell({ kind }: { kind: EffectKind }) {
  const k = KIND[kind]
  return (
    <span className="inline-flex items-center gap-1.5">
      <span role="img" aria-label={k.label} className={`inline-flex shrink-0 ${statusText[k.status]}`}>
        <k.icon aria-hidden className="size-4" />
      </span>
      <span aria-hidden>{k.label}</span>
    </span>
  )
}

function Effects({ change }: { change: Change }) {
  // Change events refetch the change, not its effects; keying the effects
  // on the change's last update refetches them whenever the change moved on.
  // The previous effects stay shown meanwhile, so an open resolve dialog is
  // not unmounted with its pick.
  const effects = useQuery({
    queryKey: [...effectsQueryKey(change.id), change.updatedAt, change.state],
    queryFn: () => listEffects(change.id),
    placeholderData: keepPreviousData,
  })
  const [resolving, setResolving] = useState<Effect | null>(null)
  const admin = isAdmin(useSession().session)

  if (effects.isPending) return <Spinner aria-label="Loading the effects" />
  if (effects.isError) {
    return (
      <Alert variant="destructive" role="alert">
        <AlertDescription>{errorMessage(effects.error)}</AlertDescription>
      </Alert>
    )
  }
  const open = effects.data.find((e) => e.state === "unresolved")
  return (
    <section aria-label="Effects" className="flex flex-col gap-2">
      <h2 className="text-lg font-semibold">Effects</h2>
      {change.state === "needs_repair" && open !== undefined && (
        <div className="text-sm">
          <p>{`How effect ${open.seq} ended is open, and what it is about stays locked until an admin settles it.`}</p>
          <p>Preview it and press Accept as it is, which keeps what is there now.</p>
          <p>Reconcile only after you removed the cause: Repair then undoes what is not back yet.</p>
          <p>Then press Repair, which finishes this change and frees the lock.</p>
        </div>
      )}
      {change.state === "needs_repair" && change.class !== "composite" && open === undefined && (
        <div className="text-sm">
          {effects.data.some((e) => e.state === "made") ? (
            <>
              <p>The undo did not get through. Remove the cause and press Repair, which runs it again.</p>
              <p>Or an admin presses Release, which frees the lock and leaves everything as it is.</p>
            </>
          ) : (
            <p>Press Repair, which finishes this change and frees the lock.</p>
          )}
        </div>
      )}
      {effects.data.length === 0 ? (
        <p className="text-sm text-muted-foreground">No single steps were recorded.</p>
      ) : (
        <div className={STACKED_FRAME}>
          <Table aria-label="Effects" ref={focusableScroller("Effects table")} className={STACKED_TABLE}>
            <TableHeader className={STACKED_HEAD}>
              <TableRow>
                <TableHead>#</TableHead>
                <TableHead>Kind</TableHead>
                <TableHead>Resource</TableHead>
                <TableHead>State</TableHead>
                <TableHead>Resolution</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody className={STACKED_BODY}>
              {effects.data.map((e) => (
                <TableRow key={`${e.changeId}-${e.seq}`} className={STACKED_ROW}>
                  <TableCell data-label="#" className={STACKED_CELL}>
                    {e.seq}
                  </TableCell>
                  <TableCell data-label="Kind" className={STACKED_CELL}>
                    <EffectKindCell kind={e.kind} />
                  </TableCell>
                  <TableCell data-label="Resource" className={`whitespace-normal ${STACKED_CELL}`}>
                    <span className="font-mono wrap-anywhere">{e.resource}</span>
                  </TableCell>
                  <TableCell data-label="State" className={STACKED_CELL}>
                    <StateText state={e.state} text={e.reason === "" ? stateLabel(e.state) : `${stateLabel(e.state)}: ${e.reason}`} />
                  </TableCell>
                  <TableCell data-label="Resolution" className={STACKED_CELL}>
                    {e.state === "unresolved" && admin ? (
                      <Button id={e === open ? OPEN_EFFECT : undefined} size="sm" variant="outline" onClick={() => setResolving(e)}>
                        {`Preview effect ${e.seq}`}
                      </Button>
                    ) : e.resolution === "" ? (
                      "—"
                    ) : (
                      `${e.resolution} by ${e.resolvedBy}`
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      {resolving !== null && <ResolveDialog action={change.action} effect={resolving} onClose={() => setResolving(null)} />}
    </section>
  )
}

// ChangePage shows one change: its state and error, a composite's steps,
// and its effects, each unresolved one with a read-only preview before it
// can be resolved.
export function ChangePage() {
  const { changeId = "" } = useParams()
  const titleOf = useActionTitle()
  const change = useQuery({ queryKey: changeQueryKey(changeId), queryFn: () => getChange(changeId) })
  const missing = change.error instanceof ApiError && change.error.code === "change.not_found"
  usePageTitle(missing ? "Change not found" : change.data === undefined ? `Change ${changeId.slice(-8)}` : titleOf(change.data.action))

  if (change.isPending) return <Spinner aria-label="Loading the change" />
  if (missing) {
    return <PageNotFound icon={History} title="Change not found" description={`No change has the id ${changeId}.`} to="/audit" label="Open the audit log" />
  }
  if (change.isError) {
    return (
      <Alert variant="destructive" role="alert">
        <AlertDescription>{errorMessage(change.error)}</AlertDescription>
      </Alert>
    )
  }
  const c = change.data
  return (
    <div className="flex flex-col gap-6">
      <SectionHeader
        level={1}
        icon={History}
        title={titleOf(c.action)}
        status={{ status: stateStatus(c.state), label: stateLabel(c.state), live: true }}
        breadcrumbs={[{ label: "Audit log", to: "/audit" }]}
      />
      <Summary change={c} />
      <ChangeActions key={c.id} change={c} />
      {c.class === "composite" && <Steps changeId={c.id} />}
      <Effects change={c} />
    </div>
  )
}
