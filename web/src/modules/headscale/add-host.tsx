import { useEffect, useState } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { CheckField, FormDialog, Picker } from "@/components/form-dialog"
import { ReadState } from "@/components/section"
import { useFormPlan } from "@/lib/form-plan"
import { useFocusFallback } from "@/lib/return-focus"
import { askHosts, askKey, atFields, beforeJoining, DEFAULT_TAG, headscaleKey, leftOut, readPolicy, readyFirst, useServerReviews, type ServerReview } from "./headscale"
import { ReviewServer } from "./parts"
import { stateOf } from "./states"
import type { HostOption, Joined, Server } from "./types"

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
  onReview: (review: ServerReview, host: string) => void
}

function JoinForm({ servers, hostId, hidden, onCancel, onReview }: JoinFormProps) {
  const [serverId, setServerId] = useState((servers.find((s) => silent(s) === undefined) ?? servers[0]!).hostId)
  const server = servers.find((s) => s.hostId === serverId) ?? servers[0]!
  // It asks once, so that nothing changes under whoever fills in the form.
  const ask = useQuery({ queryKey: askKey(server.hostId), queryFn: () => askHosts(server.hostId), staleTime: Infinity, gcTime: 0 })
  const policy = useQuery({ queryKey: headscaleKey("policy", server.hostId), queryFn: () => readPolicy(server.hostId) })
  const [chosen, setChosen] = useState("")
  const [ticked, setTicked] = useState([DEFAULT_TAG])
  const [submitted, setSubmitted] = useState(false)

  // The page of a host offers this host alone.
  const hosts = readyFirst((ask.data?.hosts ?? []).filter((h) => hostId === undefined || h.hostId === hostId))
  const free = hosts.filter((h) => leftOut(h, server) === undefined)
  const host: HostOption | undefined = free.find((h) => h.hostId === chosen) ?? free[0]
  const notes = host === undefined ? [] : beforeJoining(host)
  const known = policy.data?.tags ?? []
  const tags = known.filter((t) => ticked.includes(t))
  const several = servers.length > 1

  const plan = useFormPlan({
    action: JOIN,
    fields: ["hostId", "tags"],
    explain: atFields({ "tailscale.other_network": "hostId", "tailscale.unavailable": "hostId", "tailscale.control_unreachable": "hostId", "tailscale.client_too_old": "hostId" }),
    onPlanned: (made, input) =>
      onReview(
        {
          hostId: server.hostId, action: JOIN, title: `Add ${host!.name} to ${server.domain}`, input, plan: made, done: `${host!.name} is in the network`, unchanged: `${host!.name} is as it was before.`,
          doing: host!.state === "missing" ? "Installing Tailscale, then signing the host in." : "Signing the host in.",
        },
        host!.name,
      ),
  })
  // The dialog opens before there is a host to choose.
  const there = ask.isSuccess && !several
  useEffect(() => {
    if (there) document.getElementById(FIRST)?.focus()
  }, [there])

  // changing is set, which also takes back what the last plan refused.
  function changing<T>(set: (value: T) => void) {
    return (value: T) => {
      set(value)
      plan.forget()
    }
  }

  // A refusal of one tag stands at its check box, and that nothing is chosen at the first.
  function tagError(tag: string): string | undefined {
    if (submitted && tags.length === 0 && tag === known[0]) return "Choose at least one tag."
    const i = tags.indexOf(tag)
    return i === -1 ? undefined : plan.refused[`tags/${i}`]
  }
  const oneRefused = Object.keys(plan.refused).some((f) => f.startsWith("tags/"))

  return (
    <FormDialog
      title={`Add a host to ${server.domain}`}
      description={`Signs the host in with a key that works once. The server runs on ${server.host}.`}
      hidden={hidden}
      busy={plan.busy}
      refused={plan.refused[""] ?? (oneRefused ? undefined : plan.refused.tags) ?? (submitted && host === undefined ? "Choose a host." : undefined)}
      onCancel={onCancel}
      onSubmit={(form) => {
        setSubmitted(true)
        plan.submit(form, host === undefined || tags.length === 0 ? null : { serverHostId: server.hostId, hostId: host.hostId, tags, ...(host.state === "missing" && { install: true }) })
      }}
    >
      {several && <Picker id="hs-join-server" label="Network" value={server.hostId} options={servers.map((s): [string, string, string?] => [s.hostId, s.domain, silent(s)])} onChange={changing(setServerId)} />}
      <ReadState
        what="the hosts"
        read={ask}
        loading={
          <p role="status" className="text-sm text-muted-foreground">
            Asking the hosts, up to 10 s
          </p>
        }
      />
      {ask.data !== undefined && host === undefined && (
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
      {host !== undefined && (
        <div className="flex min-w-0 flex-col gap-2">
          <Picker
            id={FIRST}
            label="Host"
            value={host.hostId}
            options={hosts.map((h): [string, string, string?] => [h.hostId, h.name, leftOut(h, server)])}
            error={plan.refused.hostId}
            onChange={changing(setChosen)}
          />
          {host.state === "missing" && <p className="text-xs text-muted-foreground">Tailscale will be installed first.</p>}
          {notes.length > 0 && (
            <Alert variant="warning" role="note" aria-label={`Before ${host.name} joins`}>
              <AlertDescription>
                <ul className="flex flex-col gap-1">
                  {notes.map((line) => (
                    <li key={line} className="wrap-anywhere">
                      {line}
                    </li>
                  ))}
                </ul>
              </AlertDescription>
            </Alert>
          )}
        </div>
      )}
      <div role="group" aria-labelledby="hs-join-tags" className="flex min-w-0 flex-col gap-3">
        <span id="hs-join-tags" className="text-sm font-medium">
          Tags
        </span>
        <ReadState what="the tags" read={policy} />
        {policy.data !== undefined && known.length === 0 && <p className="text-sm">The policy names no tag. Add one to its tagOwners first.</p>}
        {known.map((tag) => (
          <CheckField
            key={tag}
            id={`hs-join-tag-${tag}`}
            label={tag}
            error={tagError(tag)}
            checked={tags.includes(tag)}
            onChange={changing((on: boolean) => setTicked((all) => (on ? [...all, tag] : all.filter((t) => t !== tag))))}
          />
        ))}
      </div>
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

  function review(next: ServerReview, host: string) {
    const server = servers.find((s) => s.hostId === next.hostId)!
    reviews.open({
      ...next,
      next: (change) => {
        setResult({ server, host, output: change.output as Joined | null })
        // Its Tailscale tab shows another state now.
        void client.invalidateQueries({ queryKey: ["resource", String(next.input.hostId)] })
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
