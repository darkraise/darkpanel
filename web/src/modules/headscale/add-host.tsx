import { useState } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { FormDialog, Picker } from "@/components/form-dialog"
import { ReadState } from "@/components/section"
import { useFormPlan } from "@/lib/form-plan"
import { useFocusFallback } from "@/lib/return-focus"
import { askHosts, askKey, atFields, beforeJoining, DEFAULT_TAG, leftOut, readyFirst, refusedWhole, useServerReviews, type ServerReview } from "./headscale"
import { ReviewServer, Warning } from "./parts"
import { stateOf } from "./states"
import { TagsField } from "./tags-field"
import type { Joined, Server } from "./types"
import { useFirstField } from "./use-first-field"
import { useTags } from "./use-tags"

const JOIN = "headscale.host.join"
const FIRST = "hs-join-host"

// A server that does not answer takes no host.
const silent = (server: Server) => (server.online && !server.off && server.healthy ? undefined : stateOf(server, { docker: true }).label)

interface JoinFormProps {
  servers: Server[]
  hostId?: string
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: ServerReview, server: Server, host: string) => void
}

function JoinForm({ servers, hostId, hidden, onCancel, onReview }: JoinFormProps) {
  // One whose last look failed may not answer now, whatever an earlier look found.
  // What was chosen stays when it can be chosen no more, and says why: the form never goes on
  // with another server or host by itself.
  const [entered, setEntered] = useState(servers.find((s) => silent(s) === undefined && s.error === "") ?? servers.find((s) => silent(s) === undefined) ?? servers[0]!)
  const offered = servers.find((s) => s.hostId === entered.hostId)
  const server = offered ?? entered
  // It asks once, so that nothing changes under whoever fills in the form.
  const ask = useQuery({ queryKey: askKey(server.hostId, "join"), queryFn: () => askHosts(server.hostId), staleTime: Infinity, gcTime: 0 })
  const choice = useTags(server.hostId, [DEFAULT_TAG])
  const { tags } = choice
  const [chosen, setChosen] = useState("")
  const [submitted, setSubmitted] = useState(false)

  // The page of a host offers this host alone.
  const hosts = readyFirst((ask.data?.hosts ?? []).filter((h) => hostId === undefined || h.hostId === hostId))
  const proposed = hosts.find((h) => leftOut(h, server) === undefined)
  if (chosen === "" && proposed !== undefined) setChosen(proposed.hostId)
  const host = hosts.find((h) => h.hostId === chosen)
  const reason = host && leftOut(host, server)
  const lost = host === undefined ? "This host is gone. Choose another one." : reason && `${host.name}: ${reason}`
  const notes = host === undefined || reason !== undefined ? [] : beforeJoining(host)
  const several = servers.length > 1 || offered === undefined

  const plan = useFormPlan({
    action: JOIN,
    fields: ["hostId", "tags"],
    explain: atFields({ "tailscale.other_network": "hostId", "tailscale.unavailable": "hostId", "tailscale.control_unreachable": "hostId", "tailscale.client_too_old": "hostId" }),
    onPlanned: (made, input) =>
      onReview(
        {
          hostId: server.hostId, action: JOIN, title: `Add ${host!.name} to ${server.domain}`, input, plan: made, done: `${host!.name} is in the network`,
          // A sign-in that ended is not as easily renewed after another was tried.
          unchanged: `${host!.name} is ${host!.notes.includes("expired") ? "still signed out" : "as it was before"}.`,
          doing: host!.state === "missing" ? "Installing Tailscale, then signing the host in." : "Signing the host in.",
        },
        server,
        host!.name,
      ),
  })
  useFirstField(FIRST, ask.isSuccess && !several)

  // changing is set, which also takes back what the last plan refused.
  function changing<T>(set: (value: T) => void) {
    return (value: T) => {
      set(value)
      plan.forget()
    }
  }

  return (
    <FormDialog
      title={`Add a host to ${server.domain}`}
      description={`Signs the host in with a key that works once. The server runs on ${server.host}.`}
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""] ?? refusedWhole(plan.refused, "tags") ?? (submitted && chosen === "" ? "Choose a host." : undefined)}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, offered === undefined || host === undefined || lost !== undefined || tags.length === 0 ? null : { serverHostId: server.hostId, hostId: host.hostId, tags, ...(host.state === "missing" && { install: true }) })
      }}
    >
      {several && (
        <Picker
          id="hs-join-server"
          label="Network"
          value={server.hostId}
          options={servers.map((s): [string, string, string?] => [s.hostId, s.domain, silent(s)])}
          error={offered === undefined ? `${server.domain} is gone. Choose another network.` : undefined}
          onChange={changing((id: string) => {
            setEntered(servers.find((s) => s.hostId === id)!)
            setChosen("")
          })}
        />
      )}
      <ReadState
        what="the hosts"
        read={ask}
        loading={
          <p role="status" className="text-sm text-muted-foreground">
            Asking the hosts, up to 10 s
          </p>
        }
      />
      {ask.data !== undefined && chosen === "" && (
        <div className="flex flex-col gap-1 text-sm">
          <p>{hostId === undefined ? "No host can be added" : "This host cannot be added"}</p>
          <ul aria-label="Why no host can be added" className="flex flex-col gap-1 text-muted-foreground">
            {hosts.map((h) => (
              <li key={h.hostId} className="wrap-anywhere">
                {`${h.name}: ${leftOut(h, server)}`}
              </li>
            ))}
          </ul>
        </div>
      )}
      {ask.data !== undefined && chosen !== "" && (
        <div className="flex min-w-0 flex-col gap-2">
          <Picker
            id={FIRST}
            label="Host"
            value={chosen}
            options={hosts.map((h): [string, string, string?] => [h.hostId, h.name, leftOut(h, server)])}
            error={lost ?? plan.refused.hostId}
            onChange={changing(setChosen)}
          />
          {host?.state === "missing" && <p className="text-xs text-muted-foreground">Tailscale will be installed first.</p>}
          {notes.length > 0 && <Warning lines={notes} label={`Before ${host!.name} joins`} />}
        </div>
      )}
      <TagsField id="hs-join-tags" of={choice} submitted={submitted} refused={plan.refused} onChange={plan.forget} />
    </FormDialog>
  )
}

interface Result {
  server: Server
  host: string
  // null when the answer came without it.
  output: Joined | null
}

function JoinedDialog({ result: { server, host, output }, onAgain, onDone }: { result: Result; onAgain?: () => void; onDone: () => void }) {
  return (
    <Dialog open onOpenChange={(open) => (open ? undefined : onDone())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle className="wrap-anywhere">{`Add a host to ${server.domain}`}</DialogTitle>
          <DialogDescription className="wrap-anywhere">
            {output === null ? `${host} is in the network.` : `${host} is in the network as ${[output.dnsName, output.addresses[0]].filter(Boolean).join(", ")}.`}
          </DialogDescription>
        </DialogHeader>
        <DialogFooter>
          {onAgain !== undefined && (
            <Button variant="outline" onClick={onAgain}>
              Add another host
            </Button>
          )}
          <Button onClick={onDone}>Done</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export interface AddHostProps {
  open: boolean
  // The servers whose network can be joined; there is at least one.
  servers: Server[]
  // The host that joins, on a page about one.
  hostId?: string
  onClose: () => void
}

// AddHost signs a host in to a server. It stays mounted while it is closed, because it
// follows a change whose dialog was closed early.
export function AddHost({ open, servers, hostId, onClose }: AddHostProps) {
  const client = useQueryClient()
  const [result, setResult] = useState<Result | null>(null)
  const reviews = useServerReviews(onClose)
  useFocusFallback(open)

  function close() {
    setResult(null)
    onClose()
  }

  function review(next: ServerReview, server: Server, host: string) {
    reviews.open({
      ...next,
      next: (change) => {
        setResult({ server, host, output: change.output as Joined | null })
        // Its Tailscale tab shows another state now, and the list of devices names it.
        void client.invalidateQueries({ queryKey: ["resource", String(next.input.hostId)] })
        void client.invalidateQueries({ queryKey: askKey(server.hostId, "standing") })
      },
    })
  }

  return (
    <>
      {open && result === null && <JoinForm servers={servers} hostId={hostId} hidden={reviews.review !== null} onCancel={close} onReview={review} />}
      {open && result !== null && <JoinedDialog result={result} onAgain={hostId === undefined ? () => setResult(null) : undefined} onDone={close} />}
      <ReviewServer reviews={reviews} />
    </>
  )
}
