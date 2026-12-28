import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Archive, MoreHorizontal } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { toast } from "darkraise-ui/components/sonner"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { Label } from "darkraise-ui/components/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "darkraise-ui/components/select"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { HOSTS_QUERY_KEY, errorMessage, listHosts, readAction } from "@/api/client"
import type { Change, Host } from "@/api/types"
import { BusyButton } from "@/components/busy-button"
import { DeleteItem } from "@/components/delete-item"
import { CopyField } from "@/components/secret-clipboard"
import { ReviewDialog } from "@/components/review-dialog"
import { Loading, ReadState } from "@/components/section"
import { Empty } from "@/components/visual/empty"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import type { Status } from "@/components/visual/status"
import { DESTINATIONS_QUERY_KEY, hostNames, hostStates, KIND_LABELS, listDestinations, mustForget, type BackupDestination } from "@/lib/backup-destinations"
import { FALLBACK_FOCUS, useFocusFallback, useHandOver, useMenuDialogFocus } from "@/lib/return-focus"
import { usePageTitle } from "@/lib/page-title"
import { useReviews, type Review } from "@/lib/reviews"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE, STACKED_WIDE_CELL } from "@/lib/table"
import { DestinationForm } from "./destination-form"
import { DestinationHosts } from "./destination-hosts"

type Dialogue =
  | { kind: "form"; destination: BackupDestination | null }
  | { kind: "test"; destination: BackupDestination }
  | { kind: "key"; destination: BackupDestination }
  | { kind: "delete"; destination: BackupDestination }

// How often the list is read while hosts still have to be sent the credentials,
// which happens after the change that made them has ended.
const STALE_POLL_MS = 10_000
// How often it is read otherwise: the controller checks once a minute which
// hosts still have their repositories, and no event says that one is gone.
const IDLE_POLL_MS = 60_000

type ProbeResult = { result: "reachable" | "unauthorised" | "host_key_mismatch" | "unreachable"; detail?: string }

// The four answers of backups.destination.test, in words (spec UX-2).
// The test only reads, so a reachable destination may still refuse writes.
const PROBE: Record<ProbeResult["result"], [Status, string, (host: string) => string]> = {
  reachable: ["ok", "Reachable", (host) => `the destination accepted the credentials from ${host}`],
  unauthorised: ["error", "Unauthorised", (host) => `the destination refused the credentials from ${host}`],
  host_key_mismatch: ["error", "Host key mismatch", (host) => `the server's key as ${host} sees it is not the stored one`],
  unreachable: ["warn", "Unreachable", (host) => `${host} could not connect to the destination`],
}

function Truncated({ text, width }: { text: string; width: string }) {
  return (
    <span className="block truncate" style={{ maxWidth: width }} title={text}>
      {text}
    </span>
  )
}

// KeyDialog shows the key that a new SFTP destination, or a new key pair of one, waits for.
function KeyDialog({ destination, onClose }: { destination: BackupDestination; onClose: () => void }) {
  const { user = "", host = "", publicKey = "" } = destination.sftp ?? {}
  return (
    <Dialog open onOpenChange={(next) => (next ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{`Add this key for ${destination.name}`}</DialogTitle>
          <DialogDescription>{`Append it to authorized_keys of ${user} on ${host}. Until then no host can back up there. Edit shows it again.`}</DialogDescription>
        </DialogHeader>
        <CopyField id="dst-new-key" label="Public key" value={publicKey} />
        <DialogFooter>
          <Button onClick={onClose}>Done</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function TestDialog({ destination, hosts, onClose }: { destination: BackupDestination; hosts: Host[]; onClose: () => void }) {
  const online = hosts.filter((h) => h.state === "enrolled")
  const [hostId, setHostId] = useState(online[0]?.id ?? "")
  const [state, setState] = useState<{ pending: true } | { pending: false; host: string; result: ProbeResult | null; error?: string } | null>(null)
  const pending = state?.pending === true

  async function run() {
    const host = online.find((h) => h.id === hostId)?.name ?? hostId
    setState({ pending: true })
    try {
      const result = await readAction<ProbeResult>("backups.destination.test", 1, { destination: destination.id, hostId })
      setState({ pending: false, host, result })
    } catch (err) {
      setState({ pending: false, host, result: null, error: errorMessage(err) })
    }
  }

  const done = state !== null && !state.pending ? state : null
  const probe = done?.result != null ? PROBE[done.result.result] : null
  return (
    <Dialog open onOpenChange={(next) => (next ? undefined : onClose())}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{`Test ${destination.name}`}</DialogTitle>
          <DialogDescription>Darkpanel gives the host you pick the destination's credentials and has it reach the destination with them.</DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-2">
          <Label htmlFor="dst-test-host">Host</Label>
          <Select value={hostId} onValueChange={setHostId}>
            <SelectTrigger id="dst-test-host" className="w-full min-w-0">
              <SelectValue placeholder="Pick a host" />
            </SelectTrigger>
            <SelectContent>
              {online.map((h) => (
                <SelectItem key={h.id} value={h.id}>
                  {h.name}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
        <div role="status" aria-live="polite" className="flex min-h-6 items-start gap-2 text-sm">
          {pending && <span className="text-muted-foreground">Testing…</span>}
          {probe !== null && done?.result != null && (
            <>
              <StatusPill status={probe[0]} label={probe[1]} />
              <div className="flex min-w-0 flex-1 flex-col gap-1">
                <span>{`${probe[1]}: ${probe[2](done.host)}`}</span>
                {done.result.detail !== undefined && done.result.detail !== "" && (
                  <span className="font-mono text-xs wrap-anywhere text-muted-foreground">{done.result.detail}</span>
                )}
              </div>
            </>
          )}
          {done?.error !== undefined && <span className="font-medium">{`The test failed: ${done.error}`}</span>}
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={onClose}>
            Close
          </Button>
          <BusyButton busy={pending} disabled={hostId === ""} onClick={() => void run()}>
            {done === null ? "Test" : "Test again"}
          </BusyButton>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function RowActions({ destination, hosts, onPick }: { destination: BackupDestination; hosts: Host[] | undefined; onPick: (d: Dialogue) => void }) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus(onPick)
  useHandOver(trigger)
  const holders = hostNames(mustForget(destination), hosts)
  return (
    <div className="flex w-full justify-end">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="icon" ref={trigger} aria-label={`Actions for ${destination.name}`}>
            <MoreHorizontal aria-hidden />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
          <DropdownMenuItem onSelect={() => pick({ kind: "form", destination })}>Edit</DropdownMenuItem>
          <DropdownMenuItem onSelect={() => pick({ kind: "test", destination })}>Test</DropdownMenuItem>
          <DeleteItem disabled={holders.length > 0} onSelect={() => pick({ kind: "delete", destination })}>
            <span className="flex flex-col">
              Delete
              {holders.length > 0 && <span className="max-w-[32ch] text-xs wrap-anywhere whitespace-normal">{`Used by ${holders.join(", ")}`}</span>}
            </span>
          </DeleteItem>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

// kitOnly says of the hosts named what the plan of a delete does not: it names
// only those whose passwords the controller holds.
function kitOnly(names: string[]): string | undefined {
  if (names.length === 0) return undefined
  return `Darkpanel holds no password for ${names.join(", ")}. Afterwards only ${names.length === 1 ? "its recovery kit opens its" : "their recovery kits open their"} backups.`
}

function DestinationsTable({ destinations, hosts, onPick }: { destinations: BackupDestination[]; hosts: Host[] | undefined; onPick: (d: Dialogue) => void }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Backup destinations" ref={focusableScroller("Backup destinations table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Kind</TableHead>
            <TableHead>Location</TableHead>
            <TableHead>Hosts using it</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {destinations.map((d) => (
            <TableRow key={d.id} className={STACKED_ROW}>
              <TableCell data-label="Name" className={`font-medium ${STACKED_CELL}`}>
                <Truncated text={d.name} width="24ch" />
              </TableCell>
              <TableCell data-label="Kind" className={STACKED_CELL}>
                {KIND_LABELS[d.kind]}
              </TableCell>
              <TableCell data-label="Location" className={STACKED_WIDE_CELL}>
                <span className="block max-w-[40ch] truncate font-mono text-xs @max-3xl:max-w-none @max-3xl:whitespace-normal" title={d.location}>
                  {d.location}
                </span>
                {d.sftp != null && d.sftp.port !== 22 && <span className="block text-xs text-muted-foreground">{`Port ${d.sftp.port}`}</span>}
              </TableCell>
              <TableCell data-label="Hosts using it" className={STACKED_WIDE_CELL}>
                <DestinationHosts destination={d} hosts={hosts} onEdit={(destination) => onPick({ kind: "form", destination })} />
              </TableCell>
              <TableCell className={STACKED_CELL}>
                <RowActions destination={d} hosts={hosts} onPick={onPick} />
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

export function BackupDestinationsPage() {
  usePageTitle("Backup destinations")
  const destinations = useQuery({
    queryKey: DESTINATIONS_QUERY_KEY,
    queryFn: listDestinations,
    refetchInterval: ({ state }) => (state.data?.destinations.some((d) => hostStates(d).behind.length > 0) ? STALE_POLL_MS : IDLE_POLL_MS),
  })
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const [dialogue, setDialogue] = useState<Exclude<Dialogue, { kind: "delete" }> | null>(null)
  const close = () => setDialogue(null)
  const reviews = useReviews({ queryKey: DESTINATIONS_QUERY_KEY, onLeave: close })
  useFocusFallback(dialogue !== null || reviews.review !== null)
  function pick(d: Dialogue) {
    if (d.kind !== "delete") return setDialogue(d)
    const { id, name, hosts: giveUp } = d.destination
    const input = { id, ...(giveUp.length > 0 && { giveUp }) }
    reviews.open({ action: "backups.destination.delete", title: `Delete ${name}`, input, note: kitOnly(hostNames(d.destination.withoutPassword ?? [], hosts.data?.hosts)), done: `${name} deleted` })
  }
  // The hosts can change while the form is open, and its plan names those of now.
  const current = (of: BackupDestination | null) => destinations.data?.destinations.find((d) => d.id === of?.id) ?? of
  // review shows the key at the end of a change that made one.
  function review(of: Review) {
    if (of.input.kind !== "sftp" || (of.input.id !== undefined && of.input.newKeyPair !== true)) return reviews.open(of)
    reviews.open({
      ...of,
      next: ({ output }: Change) => {
        toast.success(of.done)
        const made = output as BackupDestination | null
        setDialogue(made?.sftp == null ? null : { kind: "key", destination: made })
      },
    })
  }
  const add = () => setDialogue({ kind: "form", destination: null })
  const empty = destinations.data?.destinations.length === 0

  let body
  if (empty) {
    body = (
      <Empty
        icon={Archive}
        heading="Destination list"
        title="No backup destinations yet"
        description="A destination is where hosts send backups: S3, B2 or an SFTP server."
        action={<Button onClick={add}>Add destination</Button>}
      />
    )
  } else if (destinations.data !== undefined) {
    body = <DestinationsTable destinations={destinations.data.destinations} hosts={hosts.data?.hosts} onPick={pick} />
  }

  return (
    <div className="flex flex-col gap-6">
      <SectionHeader
        level={1}
        icon={Archive}
        title="Backup destinations"
        description="Where hosts send their backups. Each host keeps its own repository there."
        actions={
          empty ? undefined : (
            <Button {...{ [FALLBACK_FOCUS]: "" }} onClick={add}>
              Add destination
            </Button>
          )
        }
      />
      <div className="flex flex-col gap-4">
        <ReadState what="the backup destinations" read={destinations} loading={<Loading label="Loading the destinations" />} />
        {body}
      </div>
      {dialogue?.kind === "form" && (
        <DestinationForm destination={current(dialogue.destination)} hidden={reviews.review !== null} onCancel={close} onReview={review} />
      )}
      {dialogue?.kind === "key" && <KeyDialog destination={dialogue.destination} onClose={close} />}
      {dialogue?.kind === "test" && <TestDialog destination={dialogue.destination} hosts={hosts.data?.hosts ?? []} onClose={close} />}
      <ReviewDialog reviews={reviews} />
    </div>
  )
}
