import { useEffect, useState } from "react"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { CheckField, FormDialog, Picker, TextField } from "@/components/form-dialog"
import { formatDay } from "@/lib/format"
import { useFormPlan } from "@/lib/form-plan"
import { refusedWhole, useStanding, type ServerReview } from "./headscale"
import { deleteOf, deviceNameProblem, expiryOf, linked, renameOf, routesOf, signedOut, signOutOf, tagsOf, waysOf } from "./manage"
import { Warning } from "./parts"
import { TagsField, useTags } from "./tags-field"
import type { Device, Server } from "./types"

export interface DeviceFormProps {
  server: Server
  device: Device
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: ServerReview) => void
}

function RenameForm({ server, device, hidden, onCancel, onReview }: DeviceFormProps) {
  const [name, setName] = useState(device.name)
  const [submitted, setSubmitted] = useState(false)
  const review = renameOf(server, device, name)
  const plan = useFormPlan({ action: review.action, hostId: server.hostId, fields: ["name"], onPlanned: (made) => onReview({ ...review, plan: made }) })
  const problem = deviceNameProblem(name, device)
  return (
    <FormDialog
      title={`Rename ${device.name}`}
      description="The name by which other devices reach it."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, problem === undefined ? review.input : null)
      }}
    >
      <TextField
        id="hs-device-name"
        label="Name"
        value={name}
        error={(submitted ? problem : undefined) ?? plan.refused.name}
        note={`Names of this network end in ${server.baseDomain}.`}
        onChange={(typed) => {
          setName(typed.trim().toLowerCase())
          plan.forget()
        }}
      />
    </FormDialog>
  )
}

const TAGS = "hs-device-tags"

function TagsForm({ server, device, hidden, onCancel, onReview }: DeviceFormProps) {
  const choice = useTags(server.hostId, device.tags)
  const { policy, known, tags } = choice
  const [submitted, setSubmitted] = useState(false)
  const review = tagsOf(server, device, tags)
  const plan = useFormPlan({ action: review.action, hostId: server.hostId, fields: ["tags"], onPlanned: (made) => onReview({ ...review, plan: made }) })
  const lost = policy.data === undefined ? [] : device.tags.filter((t) => !known.includes(t))
  // The dialog may open before there is a tag to choose.
  const first = known[0]
  useEffect(() => {
    if (first !== undefined) document.getElementById(`${TAGS}-${first}`)?.focus()
  }, [first])
  return (
    <FormDialog
      title={`Tags of ${device.name}`}
      description="The access policy says what devices with a tag reach."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""] ?? refusedWhole(plan.refused, "tags")}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, tags.length === 0 ? null : review.input)
      }}
    >
      {device.tags.length === 0 && <Warning lines={[`With a tag it no longer belongs to ${device.user}.`, "That cannot be undone."]} />}
      {lost.length > 0 && <Warning lines={[`The policy no longer names ${lost.join(", ")}.`, "The device loses that with this change."]} />}
      <TagsField id={TAGS} of={choice} submitted={submitted} refused={plan.refused} onChange={plan.forget} />
    </FormDialog>
  )
}

function RoutesForm({ server, device, hidden, onCancel, onReview }: DeviceFormProps) {
  const ways = waysOf(device)
  const [allowed, setAllowed] = useState(ways.filter((w) => w.approved).map((w) => w.route))
  const review = routesOf(server, device, allowed)
  const plan = useFormPlan({ action: review.action, hostId: server.hostId, fields: ["routes"], onPlanned: (made) => onReview({ ...review, plan: made }) })
  return (
    <FormDialog
      title={`Routes of ${device.name}`}
      description="Tick what other devices may reach through it."
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""] ?? plan.refused.routes}
      onCancel={onCancel}
      onSubmit={(form) => plan.submit(form, review.input)}
    >
      {ways.map(({ route, label, serving }) => (
        <CheckField
          key={route}
          id={`hs-route-${route}`}
          label={label}
          note={serving ? "In use now" : undefined}
          checked={allowed.includes(route)}
          onChange={(on) => {
            setAllowed((all) => (on ? [...all, route] : all.filter((r) => r !== route)))
            plan.forget()
          }}
        />
      ))}
    </FormDialog>
  )
}

const DAY_MS = 86_400_000
const NEVER = "never"
const ON_A_DAY = "day"
const TERMS: [string, string][] = [
  [NEVER, "Never"],
  ["30", "In 30 days"],
  ["90", "In 90 days"],
  ["180", "In 180 days"],
  [ON_A_DAY, "On a day"],
]

// endOf is the last second of a day, where the page is read.
const endOf = (day: string) => new Date(`${day}T23:59:59`)

function dayProblem(day: string): string | undefined {
  const end = endOf(day).getTime()
  if (Number.isNaN(end)) return "Choose a day."
  return end > Date.now() ? undefined : "This day has passed."
}

function expiryNow(device: Device): string {
  if (signedOut(device)) return "It is signed out. With a later expiry it comes back by itself."
  return device.expires === null ? "It never has to sign in again now." : `It has to sign in again on ${formatDay(device.expires, true)} now.`
}

function ExpiryForm({ server, device, hidden, onCancel, onReview }: DeviceFormProps) {
  const [term, setTerm] = useState(device.expires === null ? "90" : NEVER)
  const [day, setDay] = useState("")
  const [submitted, setSubmitted] = useState(false)
  const plan = useFormPlan({
    action: expiryOf(server, device, null).action,
    hostId: server.hostId,
    fields: ["expires"],
    onPlanned: (made, { expires }) => onReview({ ...expiryOf(server, device, expires as string | null), plan: made }),
  })
  const problem = term === ON_A_DAY ? dayProblem(day) : undefined
  const wrong = (submitted ? problem : undefined) ?? plan.refused.expires

  function input() {
    const at = term === NEVER ? null : term === ON_A_DAY ? endOf(day) : new Date(Date.now() + Number(term) * DAY_MS)
    return { node: device.id, expires: at?.toISOString() ?? null }
  }
  return (
    <FormDialog
      title={`Expiry of ${device.name}`}
      description={expiryNow(device)}
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, problem === undefined ? input() : null)
      }}
    >
      <Picker
        id="hs-expiry"
        label="It has to sign in again"
        value={term}
        options={TERMS}
        error={term === ON_A_DAY ? undefined : wrong}
        onChange={(to) => {
          setTerm(to)
          plan.forget()
        }}
      />
      {term === ON_A_DAY && (
        <div className="flex min-w-0 flex-col gap-2">
          <Label htmlFor="hs-expiry-day">Last day</Label>
          <Input
            id="hs-expiry-day"
            type="date"
            value={day}
            aria-invalid={wrong !== undefined}
            aria-describedby={wrong === undefined ? undefined : "hs-expiry-day-note"}
            onChange={(e) => {
              setDay(e.target.value)
              plan.forget()
            }}
          />
          {wrong !== undefined && (
            <p id="hs-expiry-day-note" className="text-sm wrap-anywhere text-destructive-text">
              {wrong}
            </p>
          )}
        </div>
      )}
    </FormDialog>
  )
}

const LEAVING = {
  "sign-out": { title: "Sign out", description: "It leaves the network at once. Its name and its addresses stay.", of: signOutOf },
  delete: { title: "Delete", description: "It leaves the network at once. Its name and its addresses are forgotten.", of: deleteOf },
}

// LeaveForm says what a device loses that is signed out or deleted. Darkpanel may reach a host
// of the fleet only through the network that this takes it out of, so it waits until that is
// known.
function LeaveForm({ how, server, device, hidden, onCancel, onReview }: DeviceFormProps & { how: keyof typeof LEAVING }) {
  const standing = useStanding(server.hostId)
  const host = linked(standing.data?.hosts ?? []).find((h) => h.node === device.id)
  const { title, description, of } = LEAVING[how]
  const review = of(server, device)
  const plan = useFormPlan({ action: review.action, hostId: server.hostId, fields: [], onPlanned: (made) => onReview({ ...review, plan: made }) })
  return (
    <FormDialog
      title={`${title} ${device.name}`}
      description={description}
      hidden={hidden}
      busy={plan.busy}
      waiting={standing.isFetching}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => plan.submit(form, review.input)}
    >
      <div role="status" className="empty:hidden">
        {standing.isFetching ? (
          <p className="text-sm text-muted-foreground">Asking the hosts, up to 10 s</p>
        ) : standing.isError ? (
          <Warning lines={["Could not tell whether Darkpanel reaches this host through this network."]} />
        ) : (
          host !== undefined && (
            <Warning lines={[`Darkpanel last reached ${host.name} through this network.`, `If it still does, ${host.name} goes offline here until it is signed in again on the host itself.`]} />
          )
        )}
      </div>
    </FormDialog>
  )
}

export type DeviceChange = "rename" | "tags" | "routes" | "expiry" | keyof typeof LEAVING

// DeviceForm asks what a change of a device needs.
export function DeviceForm({ change, ...form }: DeviceFormProps & { change: DeviceChange }) {
  switch (change) {
    case "rename":
      return <RenameForm {...form} />
    case "tags":
      return <TagsForm {...form} />
    case "routes":
      return <RoutesForm {...form} />
    case "expiry":
      return <ExpiryForm {...form} />
    default:
      return <LeaveForm how={change} {...form} />
  }
}
