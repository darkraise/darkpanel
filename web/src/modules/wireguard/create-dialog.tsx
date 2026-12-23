import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { BusyButton } from "@/components/busy-button"
import { CheckField, FormDialog, TextField } from "@/components/form-dialog"
import { ReadState } from "@/components/section"
import { InfoTip } from "@/components/visual/info-tip"
import { whole } from "@/lib/form"
import { useFormPlan } from "@/lib/form-plan"
import type { Review } from "@/lib/reviews"
import { EndpointField } from "./endpoint-field"
import type { HostOption } from "./types"
import { askHosts, askKey, endpointOf, endpointProblem, nameProblem, OPTION, rangeProblem, reachedAt, type Reached } from "./wireguard"

const CREATE = "wireguard.network.create"
const PORT_MIN = 1024
const PORT_MAX = 65535

const NO_HOST = "Choose at least one host."
const SWITCH_NOTE = "Off: only open ports, and published container ports where Docker runs."

interface HostFieldProps {
  host: HostOption
  // Where the others reach it, undefined while it is not chosen.
  reached: Reached | undefined
  port?: number
  error?: string
  // What is wrong with the address that is typed for it.
  typedError?: string
  onChange: (reached: Reached | undefined) => void
}

function HostField({ host, reached, port, error, typedError, onChange }: HostFieldProps) {
  const { hostId, name, state, reason } = host
  const id = `wg-new-host-${hostId}`
  return (
    <CheckField
      id={id}
      label={name}
      note={state === "ready" ? undefined : OPTION[state]}
      error={error}
      checked={reached !== undefined}
      disabled={state !== "ready"}
      onChange={(on) => onChange(on ? reachedAt(host) : undefined)}
    >
      {reached !== undefined && (
        <div role="group" aria-label={`Address of ${name}`} className="flex min-w-0 flex-col gap-2">
          <EndpointField id={`${id}-at`} label="Reached at" host={host} value={reached} port={port} error={typedError} onChange={onChange} />
        </div>
      )}
      {(state === "container" || state === "unsupported") && reason !== "" && <InfoTip label={`What ${name} needs`}>{reason}</InfoTip>}
    </CheckField>
  )
}

export interface CreateDialogProps {
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: Review) => void
}

// CreateDialog asks for a new network and its hosts. It asks the hosts once, and again
// only when it is told to, so that nothing changes under whoever fills it in.
export function CreateDialog({ hidden, onCancel, onReview }: CreateDialogProps) {
  const ask = useQuery({ queryKey: askKey(), queryFn: askHosts, staleTime: Infinity, gcTime: 0 })
  const [name, setName] = useState("")
  const [chosen, setChosen] = useState<Record<string, Reached | undefined>>({})
  const [hostsOpen, setHostsOpen] = useState(true)
  const [devicesOpen, setDevicesOpen] = useState(false)
  const [own, setOwn] = useState(false)
  const [range, setRange] = useState("")
  const [portText, setPortText] = useState("")
  const [submitted, setSubmitted] = useState(false)
  const plan = useFormPlan({
    action: CREATE,
    fields: own ? ["name", "hosts", "range", "port"] : ["name", "hosts"],
    onPlanned: (made, input) => onReview({ action: CREATE, title: `Create the network ${name}`, input, done: `Network ${name} created`, plan: made }),
  })

  const hosts = ask.data?.hosts ?? []
  const ready = hosts.filter((h) => h.state === "ready")
  const reachedOf = (h: HostOption) => (h.state === "ready" && chosen[h.hostId] !== undefined ? reachedAt(h, chosen[h.hostId]) : undefined)
  const picked = ready.flatMap((h) => {
    const reached = reachedOf(h)
    return reached === undefined ? [] : [{ hostId: h.hostId, reached }]
  })
  const port = own && portText !== "" ? whole(portText, PORT_MIN, PORT_MAX) : undefined
  const problems = {
    name: nameProblem(name),
    hosts: picked.length === 0 ? NO_HOST : undefined,
    typed: picked.map(({ reached }) => endpointProblem(reached)).find((p) => p !== undefined),
    range: own && range !== "" ? rangeProblem(range) : undefined,
    port: port === null ? `Enter a port from ${PORT_MIN} to ${PORT_MAX}.` : undefined,
  }

  // changing is set, which also takes back what the last plan refused.
  function changing<T>(set: (value: T) => void) {
    return (value: T) => {
      set(value)
      plan.forget()
    }
  }

  // A refusal of one host stands at its check box, and that nothing is chosen at the first.
  function hostError(h: HostOption): string | undefined {
    if (submitted && problems.hosts !== undefined && h === ready[0]) return problems.hosts
    const i = picked.findIndex((p) => p.hostId === h.hostId)
    return i === -1 ? undefined : plan.refused[`hosts/${i}`]
  }
  const oneRefused = Object.keys(plan.refused).some((at) => at.startsWith("hosts/"))
  const refused = plan.refused[""] ?? (oneRefused ? undefined : plan.refused.hosts) ?? (submitted && ready.length === 0 ? problems.hosts : undefined)

  return (
    <FormDialog
      title="Create a network"
      description="Its hosts reach each other through encrypted tunnels."
      hidden={hidden}
      busy={plan.busy}
      refused={refused}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        const sound = Object.values(problems).every((p) => p === undefined)
        plan.submit(
          form,
          sound
            ? {
                name,
                ...(own && range !== "" && { range }),
                ...(port !== undefined && { port }),
                hostsOpen,
                devicesOpen,
                hosts: picked.map(({ hostId, reached }) => ({ hostId, endpoint: endpointOf(reached) })),
              }
            : null,
        )
      }}
    >
      <TextField
        id="wg-new-name"
        label="Name"
        value={name}
        error={(submitted || name !== "" ? problems.name : undefined) ?? plan.refused.name}
        note={`Also the name of the interface: wg-${name === "" ? "office" : name}`}
        onChange={changing(setName)}
      />
      <div role="group" aria-labelledby="wg-new-hosts" className="flex flex-col gap-3">
        <div className="flex items-center justify-between gap-2">
          <span id="wg-new-hosts" className="text-sm font-medium">
            Hosts
          </span>
          <BusyButton
            type="button"
            size="sm"
            variant="outline"
            busy={ask.isFetching}
            onClick={() => {
              plan.forget()
              void ask.refetch()
            }}
          >
            Check now
          </BusyButton>
        </div>
        <ReadState
          what="the hosts"
          read={ask}
          loading={
            <p role="status" className="text-sm text-muted-foreground">
              Asking the hosts, up to 10 s
            </p>
          }
        />
        {ask.data !== undefined && ready.length === 0 && <p className="text-sm">No host can be added</p>}
        {hosts.map((h) => {
          const reached = reachedOf(h)
          return (
            <HostField
              key={h.hostId}
              host={h}
              reached={reached}
              port={port ?? undefined}
              error={hostError(h)}
              typedError={submitted && reached !== undefined ? endpointProblem(reached) : undefined}
              onChange={changing((next) => setChosen((all) => ({ ...all, [h.hostId]: next })))}
            />
          )
        })}
      </div>
      <CheckField id="wg-new-hosts-open" label="Hosts may reach every port of each other" note={SWITCH_NOTE} checked={hostsOpen} onChange={changing(setHostsOpen)} />
      <CheckField id="wg-new-devices-open" label="Devices may reach every port of their hosts" note={SWITCH_NOTE} checked={devicesOpen} onChange={changing(setDevicesOpen)} />
      <CheckField id="wg-new-own" label="Choose the address range or the port" note="Off: Darkpanel picks free ones." checked={own} onChange={changing(setOwn)}>
        {own && (
          <>
            <TextField
              id="wg-new-range"
              label="Address range"
              value={range}
              error={(submitted ? problems.range : undefined) ?? plan.refused.range}
              note="From /22 to /27, such as 10.83.7.0/24."
              onChange={changing(setRange)}
            />
            <TextField
              id="wg-new-port"
              label="Port"
              value={portText}
              numeric
              error={(submitted ? problems.port : undefined) ?? plan.refused.port}
              note="A host where it is taken gets the next free one."
              onChange={changing(setPortText)}
            />
          </>
        )}
      </CheckField>
    </FormDialog>
  )
}
