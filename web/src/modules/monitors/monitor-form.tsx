import { useState } from "react"
import { useMutation, useQuery } from "@tanstack/react-query"
import { ChevronRight } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "darkraise-ui/components/collapsible"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { HOSTS_QUERY_KEY, listHosts, readAction } from "@/api/client"
import type { Host } from "@/api/types"
import { BusyButton } from "@/components/busy-button"
import { CheckField, FormDialog, Picker, Segments, TextField } from "@/components/form-dialog"
import { statusIcon, statusText, type Status } from "@/components/visual/status"
import { ReadState } from "@/components/section"
import { Fact } from "@/components/visual/fact"
import { focusFirstInvalid } from "@/lib/focus-invalid"
import { refusedFields, useFormPlan } from "@/lib/form-plan"
import type { Review } from "@/lib/reviews"
import {
  addressIn, checkIn, definitionIn, draftOf, edited, EXAMPLES, hasCertificate, mistakesOf, nameIn, problemsOf, testedText, TIMING, TIMING_FIELDS, timingOf, type Draft,
  type TimingField,
} from "./definition"
import { KINDS } from "./monitors"
import { PlacePicker } from "./place-picker"
import { hostNamed } from "./places"
import type { Definition, Kind, Monitor, MonitorDetails, Severity, TestResult } from "./types"

const CREATE = "monitors.monitor.create"
const UPDATE = "monitors.monitor.update"
const FIELDS: (keyof Definition)[] = [
  "kind", "target", "name", "hostId", "placeId", "severity", "expectStatus", "expectText", "noRedirects", "serverName", "acceptUntrusted", ...TIMING_FIELDS,
]
// What a test cannot do without.
const TESTED = ["target", "placeId", "timeoutSeconds"] as const

// The kit's Select has no empty value.
const NO_HOST = "none"

const PAIR = "grid gap-4 sm:grid-cols-2"

interface FrameProps {
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: Review) => void
}

export interface MonitorFormProps extends FrameProps {
  // The monitor to edit; none adds one.
  monitor?: Monitor
}

const textsOf = (monitor: Monitor | undefined) =>
  monitor === undefined
    ? { title: "Add monitor", description: "One of your hosts checks it, and your notification channels tell you when it fails." }
    : { title: `Edit ${monitor.name}`, description: "A change of what is checked starts the monitor over." }

// MonitorForm asks for a monitor's settings, and tests them on request.
export function MonitorForm({ monitor, ...frame }: MonitorFormProps) {
  const id = monitor?.id ?? ""
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  // Read anew for each form and only once: a later answer must not take back what
  // was typed meanwhile.
  const stored = useQuery({
    queryKey: ["monitor-form", id],
    queryFn: () => readAction<MonitorDetails>("monitors.monitor.get", 1, { id }),
    enabled: id !== "",
    staleTime: Infinity,
    gcTime: 0,
  })
  const definition = stored.data?.definition
  if (hosts.data !== undefined && (id === "" || definition !== undefined)) return <Settings {...frame} monitor={monitor} definition={definition} hosts={hosts.data.hosts} />
  const { title, description } = textsOf(monitor)
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : frame.onCancel())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <ReadState what="the hosts" read={hosts} />
        {id !== "" && <ReadState what="the monitor" read={stored} loading={hosts.isPending ? null : undefined} />}
      </DialogContent>
    </Dialog>
  )
}

function Settings({ monitor, definition, hosts, hidden, onCancel, onReview }: MonitorFormProps & { definition?: Definition; hosts: Host[] }) {
  const [draft, setDraft] = useState(() => draftOf(definition, hosts))
  const [submitted, setSubmitted] = useState(false)
  const [timing, setTiming] = useState(false)
  const { kind, hostId, placeId } = draft
  const name = nameIn(draft)
  const place = hostNamed(hosts, placeId)
  const texts = textsOf(monitor)

  const plan = useFormPlan({
    action: monitor === undefined ? CREATE : UPDATE,
    fields: FIELDS,
    onPlanned: (made, input) => {
      const named = String(input.name)
      onReview(
        monitor === undefined
          ? { action: CREATE, title: `Add ${named}`, input, plan: made, done: `Monitor ${named} added` }
          : { action: UPDATE, title: texts.title, input, plan: made, done: `Monitor ${named} changed` },
      )
    },
  })

  // A result is told as long as the form holds what was tested.
  const asked = JSON.stringify({ placeId, checks: [{ id: "test", ...checkIn(draft) }] })
  const test = useMutation({ mutationFn: (input: string) => readAction<TestResult>("monitors.monitor.test", 1, JSON.parse(input) as object) })
  const current = test.variables === asked
  const untested = current && test.error !== null ? refusedFields(test.error, FIELDS) : {}
  let said = ""
  if (current && test.isPending) said = `Testing from ${place}…`
  else if (current && test.data !== undefined) said = testedText(test.data)
  else if (untested[""] !== undefined) said = `The test could not run: ${untested[""]}`

  const ended: Status | null = said === "" || test.isPending ? null : test.data?.results[0]?.passed === true ? "ok" : "error"
  const Ended = statusIcon[ended ?? "info"]

  const problems = problemsOf(draft)
  const errors: Partial<Record<keyof Definition, string>> = { ...untested, ...plan.refused, ...(submitted ? problems : mistakesOf(draft)) }
  // The focus goes to the first field with an error, so that one has to be there.
  if (!timing && TIMING_FIELDS.some((f) => errors[f] !== undefined)) setTiming(true)

  function set(change: Partial<Draft>) {
    setDraft((d) => edited(d, change))
    plan.forget()
  }
  const text = (f: "target" | "serverName" | "expectStatus" | "expectText" | TimingField) => ({
    id: `monitor-${f}`,
    value: draft[f],
    error: errors[f],
    onChange: (v: string) => set({ [f]: v }),
  })

  function runTest(form: HTMLFormElement) {
    if (TESTED.some((f) => problems[f] !== undefined)) {
      setSubmitted(true)
      focusFirstInvalid(form)
      return
    }
    test.mutate(asked, {
      onError: (err) => {
        if (refusedFields(err, FIELDS)[""] === undefined) focusFirstInvalid(form)
      },
    })
  }

  return (
    <FormDialog
      {...texts}
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        const sound = Object.keys(problems).length === 0
        plan.submit(form, sound ? { ...(monitor !== undefined && { id: monitor.id }), ...definitionIn(draft) } : null)
      }}
    >
      {monitor === undefined ? (
        <Picker id="monitor-kind" label="What to check" value={kind} options={Object.entries(KINDS)} error={errors.kind} onChange={(v) => set({ kind: v as Kind })} />
      ) : (
        <div>
          <Fact label="What to check" value={KINDS[kind]} />
        </div>
      )}
      <TextField
        label="Address"
        {...text("target")}
        note={addressIn(draft).includes("?") ? "The change record keeps this address, for admins. Use one without a token." : `Such as ${EXAMPLES[kind]}`}
      />
      <TextField id="monitor-name" label="Name" value={name} error={errors.name} onChange={(v) => set({ name: v })} />
      <div className={PAIR}>
        <Picker
          id="monitor-hostId"
          label="Belongs to"
          value={hostId || NO_HOST}
          options={[[NO_HOST, "No host"], ...hosts.map((h): [string, string] => [h.id, h.name])]}
          error={errors.hostId}
          note="Its members see the monitor, and its groups' channels get the alerts."
          onChange={(v) => set({ hostId: v === NO_HOST ? "" : v })}
        />
        <PlacePicker
          id="monitor-placeId"
          hosts={hosts}
          value={placeId}
          error={errors.placeId}
          note={placeId !== "" && placeId === hostId ? `When ${place} is down, this monitor is silent. Another host can check it.` : undefined}
          onChange={(v) => set({ placeId: v })}
        />
      </div>
      <Segments
        id="monitor-severity"
        label="Severity"
        value={draft.severity}
        options={[["warning", "Warning"], ["critical", "Critical"]]}
        error={errors.severity}
        onChange={(v) => set({ severity: v as Severity })}
      />
      {kind === "http" && (
        <>
          <div className={PAIR}>
            <TextField label="Expected status" {...text("expectStatus")} note="Codes and ranges, such as 200-299,401" />
            <TextField label="Text in the answer (optional)" {...text("expectText")} />
          </div>
          <CheckField id="monitor-follow" label="Follow redirects" checked={draft.follow} error={errors.noRedirects} onChange={(follow) => set({ follow })} />
        </>
      )}
      {kind === "tls" && <TextField label="Name to ask for (optional)" {...text("serverName")} note="Empty: the host of the address" />}
      {hasCertificate(draft) && (
        <CheckField
          id="monitor-accept"
          label="Accept a certificate that is not trusted"
          note={
            <>
              <span className="block">For self-signed services inside your network.</span>
              <span className="block">Anybody in between could answer for it.</span>
              <span className="block">Its end is still watched.</span>
            </>
          }
          error={errors.acceptUntrusted}
          checked={draft.accept}
          onChange={(accept) => set({ accept })}
        />
      )}
      <Collapsible open={timing} onOpenChange={setTiming}>
        <CollapsibleTrigger asChild>
          <Button type="button" variant="ghost" size="sm" className="-ms-2">
            <ChevronRight aria-hidden className={`transition-transform ${timing ? "rotate-90" : ""}`} />
            Timing
          </Button>
        </CollapsibleTrigger>
        <CollapsibleContent>
          {/* The content is cut at its edge, and the focus rings with it. */}
          <div className={`p-1 pt-3 ${PAIR}`}>
            {timingOf(draft).map((f) => (
              <TextField key={f} numeric label={TIMING[f].label} note={TIMING[f].note} {...text(f)} />
            ))}
          </div>
        </CollapsibleContent>
      </Collapsible>
      <div className="flex flex-col items-start gap-2">
        <BusyButton type="button" variant="outline" busy={current && test.isPending} onClick={(e) => runTest(e.currentTarget.form!)}>
          Test
        </BusyButton>
        <p role="status" className="flex min-h-5 items-start gap-1.5 text-sm">
          {ended !== null && <Ended aria-hidden className={`mt-0.5 size-4 shrink-0 ${statusText[ended]}`} />}
          <span className="min-w-0 wrap-anywhere">{said}</span>
        </p>
      </div>
    </FormDialog>
  )
}
