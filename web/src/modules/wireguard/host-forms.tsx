import { useEffect, useState } from "react"
import { CheckField, FormDialog, Picker, TextField } from "@/components/form-dialog"
import { useFormPlan } from "@/lib/form-plan"
import type { Review } from "@/lib/reviews"
import { EndpointField } from "./endpoint-field"
import { AskedHosts, Needs } from "./parts"
import type { HostOption, Member, Network } from "./types"
import { DEVICES_OPEN, endpointOf, endpointProblem, HOSTS_OPEN, leftOut, MTU_PROBLEM, mtuOf, NOWHERE, OTHER, reachedAt, reachedNow, SWITCH_NOTE, useAskedHosts, type Reached } from "./wireguard"

const NAMES_AT_ONCE = 5
const CHOOSE_HOST = "Choose a host."

export interface NetworkFormProps {
  network: Network
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: Review) => void
}

// namesOf lists the first few of some hosts.
function namesOf(members: Member[]): string {
  const more = members.length - NAMES_AT_ONCE
  return members.slice(0, NAMES_AT_ONCE).map((m) => m.host).join(", ") + (more > 0 ? ` and ${more} more` : "")
}

// useFirstField gives the focus to the first field of a dialog that opened before it had
// one, because the hosts were still to answer.
function useFirstField(id: string, there: boolean) {
  useEffect(() => {
    if (there) document.getElementById(id)?.focus()
  }, [id, there])
}

function LeftOut({ hosts }: { hosts: HostOption[] }) {
  return (
    <div className="flex flex-col gap-1 text-sm">
      <p>No host can be added</p>
      <ul aria-label="Why no host can be added" className="flex flex-col gap-1 text-muted-foreground">
        {hosts.map((h) => (
          <li key={h.hostId} className="flex min-w-0 items-center gap-1">
            <span className="min-w-0 wrap-anywhere">{`${h.name}: ${leftOut(h)}`}</span>
            <Needs host={h} />
          </li>
        ))}
      </ul>
    </div>
  )
}

// AddHostDialog asks which host joins a network, and where the others reach it.
export function AddHostDialog({ network: { name, port }, members, hidden, onCancel, onReview }: NetworkFormProps & { members: Member[] }) {
  const action = "wireguard.host.add"
  const ask = useAskedHosts(name)
  const [hostId, setHostId] = useState<string>()
  const [chosen, setChosen] = useState<Reached>()
  const [submitted, setSubmitted] = useState(false)
  const hosts = ask.data?.hosts ?? []
  // Whoever chose a host keeps it, also when it cannot be added any more.
  const host = hosts.find((h) => (hostId === undefined ? h.state === "ready" : h.hostId === hostId))
  const why = host === undefined ? CHOOSE_HOST : leftOut(host)
  const reached = why === undefined && host !== undefined ? reachedAt(host, chosen) : undefined
  const plan = useFormPlan({
    action,
    fields: ["hostId", "endpoint"],
    onPlanned: (made, input) => onReview({ action, title: `Add ${host?.name} to ${name}`, input, done: `${host?.name} joins ${name}`, plan: made }),
  })
  useFirstField("wg-add-host", ask.isSuccess)
  const problem = reached && endpointProblem(reached)
  const apart = members.filter((m) => m.endpoint === "")
  const nobody = hostId === undefined && host === undefined

  return (
    <FormDialog
      title="Add a host"
      description={`It gets an encrypted connection to every other host of ${name}.`}
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""] ?? (submitted && nobody ? CHOOSE_HOST : undefined)}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, host === undefined || reached === undefined || problem !== undefined ? null : { network: name, hostId: host.hostId, endpoint: endpointOf(reached) })
      }}
    >
      <div role="group" aria-labelledby="wg-add-hosts" className="flex min-w-0 flex-col gap-3">
        <AskedHosts id="wg-add-hosts" ask={ask} onAgain={plan.forget} />
        {ask.data !== undefined && nobody && <LeftOut hosts={hosts} />}
        {ask.data !== undefined && !nobody && (
          <Picker
            id="wg-add-host"
            label="Host"
            value={host?.hostId ?? ""}
            options={hosts.map((h): [string, string, string?] => [h.hostId, h.name, leftOut(h)])}
            error={why ?? plan.refused.hostId}
            onChange={(next) => {
              setHostId(next)
              setChosen(undefined)
              plan.forget()
            }}
          />
        )}
        {host !== undefined && reached !== undefined && (
          <>
            <EndpointField
              id="wg-add-at"
              label="Other hosts reach it at"
              host={host}
              value={reached}
              port={port}
              error={(submitted ? problem : undefined) ?? plan.refused.endpoint}
              onChange={(next) => {
                setHostId(host.hostId) // whose address this is
                setChosen(next)
                plan.forget()
              }}
            />
            {reached.choice === NOWHERE && apart.length > 0 && <p className="text-xs wrap-anywhere text-muted-foreground">{`Hosts that have none either cannot be connected to it: ${namesOf(apart)}.`}</p>}
          </>
        )}
      </div>
    </FormDialog>
  )
}

// AddressDialog asks where the others reach a host of a network from now on.
export function AddressDialog({ network: { name }, member, hidden, onCancel, onReview }: NetworkFormProps & { member: Member }) {
  const action = "wireguard.host.update"
  const { hostId, host, port } = member
  const ask = useAskedHosts(name)
  const [chosen, setChosen] = useState<Reached>()
  const [submitted, setSubmitted] = useState(false)
  // A host that does not answer has no address to propose, and can still be given one.
  const endpoints = ask.data?.hosts.find((h) => h.hostId === hostId)?.endpoints ?? []
  // The chosen address stays, typed, when the host does not answer any more.
  const reached = reachedAt({ endpoints }, chosen, chosen === undefined ? reachedNow(member, endpoints) : { choice: OTHER, typed: chosen.choice })
  const plan = useFormPlan({
    action,
    fields: ["endpoint"],
    onPlanned: (made, input) => onReview({ action, title: `Change the address of ${host}`, input, done: `The address of ${host} is changed`, plan: made }),
  })
  useFirstField("wg-at", !ask.isPending)
  const problem = endpointProblem(reached)

  return (
    <FormDialog
      title={`Address of ${host}`}
      description={`Where the other hosts of ${name}, and its devices, reach it.`}
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, ask.isPending || problem !== undefined ? null : { network: name, hostId, endpoint: endpointOf(reached) })
      }}
    >
      <div role="group" aria-labelledby="wg-at-hosts" className="flex min-w-0 flex-col gap-3">
        <AskedHosts id="wg-at-hosts" ask={ask} onAgain={plan.forget} />
        {!ask.isPending && (
          <EndpointField
            id="wg-at"
            label="Other hosts reach it at"
            host={{ endpoints }}
            value={reached}
            port={port}
            error={(submitted ? problem : undefined) ?? plan.refused.endpoint}
            onChange={(next) => {
              setChosen(next)
              plan.forget()
            }}
          />
        )}
      </div>
    </FormDialog>
  )
}

// SettingsDialog changes what a network lets in, and its MTU. It sends what differs from
// what it showed at first, so that it takes back nothing that others change meanwhile.
export function SettingsDialog({ network, hidden, onCancel, onReview }: NetworkFormProps) {
  const action = "wireguard.network.update"
  const { name } = network
  const [was] = useState(network)
  const [hostsOpen, setHostsOpen] = useState(was.hostsOpen)
  const [devicesOpen, setDevicesOpen] = useState(was.devicesOpen)
  const [mtuText, setMtuText] = useState(String(was.mtu))
  const [submitted, setSubmitted] = useState(false)
  const mtu = mtuOf(mtuText)
  const plan = useFormPlan({
    action,
    fields: ["hostsOpen", "devicesOpen", "mtu"],
    onPlanned: (made, input) => onReview({ action, title: `Change the settings of ${name}`, input, done: `Settings of ${name} changed`, plan: made }),
  })

  function changing<T>(set: (value: T) => void) {
    return (value: T) => {
      set(value)
      plan.forget()
    }
  }

  return (
    <FormDialog
      title={`Settings of ${name}`}
      description="Every host takes them over within a minute, or when it is back."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        const changed = { ...(hostsOpen !== was.hostsOpen && { hostsOpen }), ...(devicesOpen !== was.devicesOpen && { devicesOpen }), ...(mtu !== was.mtu && { mtu }) }
        plan.submit(form, mtu === null ? null : { network: name, ...changed })
      }}
    >
      <CheckField id="wg-set-hosts" label={HOSTS_OPEN} note={SWITCH_NOTE} error={plan.refused.hostsOpen} checked={hostsOpen} onChange={changing(setHostsOpen)} />
      <CheckField id="wg-set-devices" label={DEVICES_OPEN} note={SWITCH_NOTE} error={plan.refused.devicesOpen} checked={devicesOpen} onChange={changing(setDevicesOpen)} />
      <TextField id="wg-set-mtu" label="MTU" value={mtuText} numeric error={(submitted && mtu === null ? MTU_PROBLEM : undefined) ?? plan.refused.mtu} note="The largest packet inside the tunnels." onChange={changing(setMtuText)} />
    </FormDialog>
  )
}
