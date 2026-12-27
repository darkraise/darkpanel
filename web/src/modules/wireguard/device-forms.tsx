import { useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { toast } from "darkraise-ui/components/sonner"
import { changeError, changeInProgress } from "@/api/client"
import type { Change, Plan } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import { CheckField, FormDialog, TextField } from "@/components/form-dialog"
import { CopyField } from "@/components/secret-clipboard"
import { useChangeEnd } from "@/lib/change-output"
import { useFormPlan } from "@/lib/form-plan"
import { DeviceConfig, type NewDevice } from "./device-config"
import type { DeviceAdded, Member, Network } from "./types"
import { deviceNameProblem, keyProblem, NO_HOST, wireguardKey, type NewValue } from "./wireguard"

const ADD = "wireguard.device.add"
const MOST_HOSTS = 8

// whyNot is what keeps a device from having a host, or nothing.
function whyNot({ state, endpoint, publicKey }: Member): string | undefined {
  if (state === "revoked") return "Revoked"
  if (endpoint === "") return "No address"
  return publicKey === "" ? "Not set up yet" : undefined
}

interface Planned {
  name: string
  plan: Plan
  input: Record<string, unknown>
}

interface DeviceFormProps {
  network: string
  members: Member[]
  // Hidden while its change is reviewed.
  hidden: boolean
  onAddress: (hostId: string) => void
  onCancel: () => void
  onPlanned: (planned: Planned) => void
}

function DeviceForm({ network, members, hidden, onAddress, onCancel, onPlanned }: DeviceFormProps) {
  const free = members.filter((m) => whyNot(m) === undefined)
  const [name, setName] = useState("")
  const [chosen, setChosen] = useState<string[]>(free.length === 1 ? [free[0]!.hostId] : [])
  const [ownKey, setOwnKey] = useState(false)
  const [key, setKey] = useState("")
  const [submitted, setSubmitted] = useState(false)
  const plan = useFormPlan({ action: ADD, fields: ownKey ? ["name", "hosts", "publicKey"] : ["name", "hosts"], onPlanned: (made, input) => onPlanned({ name, plan: made, input }) })

  // A host can lose its address while the dialog is open.
  const hosts = free.filter((m) => chosen.includes(m.hostId)).map((m) => m.hostId)
  const problems = {
    name: name === "" ? "Enter a name" : deviceNameProblem(name),
    hosts: hosts.length === 0 ? NO_HOST : undefined,
    key: ownKey ? keyProblem(key.trim()) : undefined,
  }

  // changing is set, which also takes back what the last plan refused.
  function changing<T>(set: (value: T) => void) {
    return (value: T) => {
      set(value)
      plan.forget()
    }
  }

  // A refusal of one host stands at its check box, and that nothing is chosen at the first.
  function hostError(m: Member): string | undefined {
    if (submitted && problems.hosts !== undefined && m === free[0]) return problems.hosts
    const i = hosts.indexOf(m.hostId)
    return i === -1 ? undefined : plan.refused[`hosts/${i}`]
  }
  const oneRefused = Object.keys(plan.refused).some((at) => at.startsWith("hosts/"))
  const refused = plan.refused[""] ?? (oneRefused ? undefined : plan.refused.hosts) ?? (submitted && free.length === 0 ? problems.hosts : undefined)

  return (
    <FormDialog
      title="Add a device"
      description={`A phone or laptop with a WireGuard app that reaches hosts of ${network}.`}
      hidden={hidden}
      busy={plan.busy}
      refused={refused}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        const sound = Object.values(problems).every((p) => p === undefined)
        plan.submit(form, sound ? { network, name, hosts, ...(ownKey && { publicKey: key.trim() }) } : null)
      }}
    >
      <TextField id="wg-device-name" label="Name" value={name} error={(submitted || name !== "" ? problems.name : undefined) ?? plan.refused.name} onChange={changing(setName)} />
      <div role="group" aria-labelledby="wg-device-hosts" className="flex min-w-0 flex-col gap-3">
        <span id="wg-device-hosts" className="text-sm font-medium">
          Hosts it reaches
        </span>
        {members.every((m) => m.endpoint === "") && <p className="text-sm">No host has an address a device can reach.</p>}
        {members.map((m) => {
          const reason = whyNot(m)
          const checked = hosts.includes(m.hostId)
          const full = hosts.length === MOST_HOSTS && !checked
          const note = reason ?? (full ? `A device reaches up to ${MOST_HOSTS} hosts` : m.endpointKind === "private" ? "Only in the same network" : undefined)
          return (
            <CheckField
              key={m.hostId}
              id={`wg-device-host-${m.hostId}`}
              label={m.host}
              note={note}
              error={hostError(m)}
              checked={checked}
              disabled={reason !== undefined || full}
              onChange={changing((on) => setChosen((all) => (on ? [...all, m.hostId] : all.filter((id) => id !== m.hostId))))}
            >
              {reason !== undefined && m.endpoint === "" && (
                <Button type="button" variant="link" size="sm" className="h-auto self-start p-0" aria-label={`Change address of ${m.host}`} onClick={() => onAddress(m.hostId)}>
                  Change address
                </Button>
              )}
            </CheckField>
          )
        })}
        <p className="text-xs text-muted-foreground">A host that joins later needs a new configuration.</p>
      </div>
      <CheckField id="wg-device-own" label="The device made its own key" note="Then Darkpanel never sees the private one." checked={ownKey} onChange={changing(setOwnKey)}>
        {ownKey && <TextField id="wg-device-key" label="Public key of the device" value={key} error={(submitted ? problems.key : undefined) ?? plan.refused.publicKey} onChange={changing(setKey)} />}
      </CheckField>
    </FormDialog>
  )
}

// configOf is the configuration in the answer of a change, or null without one. The
// controller gives it once, and a placeholder to whoever applies the plan again because
// the first answer was lost.
function configOf(change: Change): string | null {
  const config = (change.output as Partial<DeviceAdded> | null)?.config
  return config?.startsWith("[Interface]") === true ? config : null
}

export interface AddDeviceProps {
  network: Network
  members: Member[]
  // Hidden while the address of a host is changed.
  hidden: boolean
  onAddress: (hostId: string) => void
  onRemove: (device: string) => void
  onClose: () => void
}

// AddDevice asks for a new device, shows the plan, and then the configuration. That is
// in the answer of the change alone, so it stays in the state of this component.
export function AddDevice({ network: { name: network }, members, hidden, onAddress, onRemove, onClose }: AddDeviceProps) {
  const client = useQueryClient()
  const [planned, setPlanned] = useState<Planned | null>(null)
  const [made, setMade] = useState<NewDevice | null>(null)
  // The change when it was not through at its answer, and whether its dialog was closed
  // since. Its end is told all the same.
  const [running, setRunning] = useState<string | null>(null)
  const [left, setLeft] = useState(false)

  function added(change: Change) {
    if (planned === null) return
    void client.invalidateQueries({ queryKey: wireguardKey() })
    setMade({ name: planned.name, ownKey: planned.input.publicKey !== undefined, config: configOf(change) })
  }
  useChangeEnd(running, (change) => {
    const failure = changeError(change)
    if (failure === null) return added(change)
    setRunning(null)
    if (!left) return
    toast.error(`Failed: Add ${planned?.name} to ${network}`, { description: failure })
    onClose()
  })

  if (made !== null) return <DeviceConfig network={network} device={made} onRemove={() => onRemove(made.name)} onClose={onClose} />
  return (
    <>
      <DeviceForm network={network} members={members} hidden={hidden || planned !== null} onAddress={onAddress} onCancel={onClose} onPlanned={setPlanned} />
      {planned !== null && (
        <ChangeDialog
          open={!left}
          onOpenChange={(open) => {
            if (open) return
            if (running === null) setPlanned(null)
            else setLeft(true)
          }}
          title={`Add ${planned.name} to ${network}`}
          target={{ name: ADD, version: 1 }}
          input={planned.input}
          plan={planned.plan}
          onApplied={(change) => {
            if (changeInProgress(change)) setRunning(change.id)
            else if (changeError(change) === null) added(change)
          }}
        />
      )}
    </>
  )
}

// WhatToChange gives the values to copy into the configuration of a device whose hosts
// have a new key or address.
export function WhatToChange({ device, values, onClose }: { device: string; values: NewValue[]; onClose: () => void }) {
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onClose())}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle className="wrap-anywhere">{`What to change on ${device}`}</DialogTitle>
          <DialogDescription>Change it in the WireGuard app of the device, then connect again.</DialogDescription>
        </DialogHeader>
        <ul className="flex min-w-0 flex-col gap-4">
          {values.map(({ host, what, value, maybe }, i) => (
            <li key={`${host} ${what}`} className="flex min-w-0 flex-col gap-1">
              <CopyField id={`wg-new-value-${i}`} label={`${what === "endpoint" ? "Endpoint" : "Public key"} of ${host}`} value={value} />
              <p className="text-xs wrap-anywhere text-muted-foreground">{`Replace the ${what} of ${host} in the device's configuration${maybe ? ", if it is another one" : ""}.`}</p>
            </li>
          ))}
        </ul>
        <DialogFooter>
          <Button onClick={onClose}>Done</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
