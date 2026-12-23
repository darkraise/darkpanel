import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { ApiError, readAction } from "@/api/client"
import { CheckField, FormDialog } from "@/components/form-dialog"
import { ReadState } from "@/components/section"
import { useFormPlan } from "@/lib/form-plan"
import type { DerpServers, DerpServerView, ServerStatus as DerpStatus } from "@/modules/derp/types"
import { askHosts, askKey, refusedWhole, type ServerReview } from "./headscale"
import { relayChoices, relaysOf } from "./manage"
import { NewTab } from "./parts"
import type { Seen } from "./states"

// Option is a DERP server of the fleet, and why the devices of a server cannot use it.
type Option = DerpServerView & { reason?: string }

const MOST = 100

// askRelays asks each DERP server whether it admits every device. One that admits only its own
// network turns the devices of a server away whose network its host is not in.
async function askRelays(serverHostId: string): Promise<Option[]> {
  const [{ servers }, { hosts }] = await Promise.all([readAction<DerpServers>("derp.server.list", 1), askHosts(serverHostId)])
  const joined = new Set(hosts.filter((h) => h.state === "joined").map((h) => h.hostId))
  return Promise.all(
    servers.map(async (server): Promise<Option> => {
      const { hostId, host } = server
      try {
        const { verifyClients } = await readAction<DerpStatus>("derp.server.status", 1, {}, hostId)
        return verifyClients && !joined.has(hostId) ? { ...server, reason: `${host} is not in this network. Add it first.` } : server
      } catch (err) {
        return { ...server, reason: err instanceof ApiError && err.code === "host.offline" ? `${host} is offline` : `${host} does not answer` }
      }
    }),
  )
}

export interface RelaysDialogProps {
  server: Seen
  // Whether it was opened to bring a list up to date that no longer fits.
  outdated: boolean
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: ServerReview) => void
}

// RelaysDialog asks which relays the devices of a server may use.
export function RelaysDialog({ server, outdated, hidden, onCancel, onReview }: RelaysDialogProps) {
  // It asks once, so that nothing changes under whoever fills in the form, and again only when
  // somebody who found no relay comes back.
  const ask = useQuery({
    queryKey: askKey(server.hostId, "relays"), queryFn: () => askRelays(server.hostId), staleTime: Infinity, gcTime: 0,
    refetchOnWindowFocus: ({ state }) => state.data?.length === 0 && "always",
  })
  const [tailscale, setTailscale] = useState(server.relaysFrom !== null)
  const [chosen, setChosen] = useState(server.relays.map((r) => r.hostId))
  const [submitted, setSubmitted] = useState(false)
  const options = ask.data ?? []
  const relays = relayChoices(options.filter((o) => chosen.includes(o.hostId)), server.relays)
  const gone = ask.data === undefined ? [] : server.relays.filter((r) => options.every((o) => o.hostId !== r.hostId))
  const none = !tailscale && relays.length === 0
  const review = relaysOf(server, tailscale, relays)
  const plan = useFormPlan({ action: review.action, fields: ["relays"], onPlanned: (made) => onReview({ ...review, plan: made }) })

  // A refusal of one relay stands at its check box.
  function errorOf({ hostId }: Option): string | undefined {
    const i = relays.findIndex((r) => r.hostId === hostId)
    return i === -1 ? undefined : plan.refused[`relays/${i}`]
  }

  return (
    <FormDialog
      title="Relays"
      description="Devices that cannot reach each other directly go through a relay."
      hidden={hidden}
      busy={plan.busy}
      waiting={ask.isPending}
      refused={plan.refused[""] ?? refusedWhole(plan.refused, "relays")}
      submit={outdated ? "Update the relay list" : undefined}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, none || ask.data === undefined ? null : review.input)
      }}
    >
      <CheckField
        id="hs-relays-tailscale"
        label="Tailscale's public relays"
        note="They see addresses and amounts of traffic, never contents."
        error={submitted && none ? "Choose at least one relay." : undefined}
        checked={tailscale}
        onChange={(on) => {
          setTailscale(on)
          plan.forget()
        }}
      />
      <div role="group" aria-labelledby="hs-relays-own" className="flex min-w-0 flex-col gap-3">
        <span id="hs-relays-own" className="text-sm font-medium">
          Relays of this fleet
        </span>
        <ReadState
          what="the relays"
          read={ask}
          loading={
            <p role="status" className="text-sm text-muted-foreground">
              Asking the hosts, up to 10 s
            </p>
          }
        />
        {gone.map(({ hostId, name }) => (
          <p key={hostId} className="text-sm wrap-anywhere">{`Relay ${name} no longer exists and leaves the list.`}</p>
        ))}
        {ask.data?.length === 0 && (
          <p className="text-sm">
            <span>No host runs a DERP server.</span> <NewTab to="/derp">DERP servers</NewTab>
          </p>
        )}
        {options.map((option) => {
          const { hostId, host, reason } = option
          const checked = chosen.includes(hostId)
          return (
            <CheckField
              key={hostId}
              id={`hs-relay-${hostId}`}
              label={host}
              note={reason}
              error={errorOf(option)}
              checked={checked}
              // One that is in the list can be taken out all the same.
              disabled={!checked && (reason !== undefined || relays.length >= MOST)}
              onChange={(on) => {
                setChosen((all) => (on ? [...all, hostId] : all.filter((id) => id !== hostId)))
                plan.forget()
              }}
            />
          )
        })}
      </div>
    </FormDialog>
  )
}
