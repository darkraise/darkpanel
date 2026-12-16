import { useState } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { Archive, MoreHorizontal } from "lucide-react"
import { PageHeader } from "darkraise-ui/layout"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Label } from "darkraise-ui/components/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "darkraise-ui/components/select"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { HOSTS_QUERY_KEY, errorMessage, listHosts, readAction } from "@/api/client"
import type { Host } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import { StatusPill } from "@/components/visual/status-pill"
import type { Status } from "@/components/visual/status"
import { DESTINATIONS_QUERY_KEY, KIND_LABELS, type BackupDestination } from "@/lib/backup-destinations"
import { FALLBACK_FOCUS, useFocusFallback, useMenuDialogFocus } from "@/lib/return-focus"
import { usePageTitle } from "@/lib/page-title"
import { applied } from "@/lib/users"
import { DestinationForm } from "./destination-form"

type Dialogue =
  | { kind: "form"; destination: BackupDestination | null }
  | { kind: "test"; destination: BackupDestination }
  | { kind: "change"; title: string; name: string; input: Record<string, unknown> }

type ProbeResult = { result: "reachable" | "unauthorised" | "host_key_mismatch" | "unreachable"; detail?: string }

// The four answers of backups.destination.test, in words (spec UX-2).
// The test only reads, so a reachable destination may still refuse writes.
const PROBE: Record<ProbeResult["result"], [Status, string, (host: string) => string]> = {
  reachable: ["ok", "Reachable", (host) => `the destination accepted the credentials from ${host}`],
  unauthorised: ["error", "Unauthorised", (host) => `the destination refused the credentials from ${host}`],
  host_key_mismatch: ["error", "Host key mismatch", (host) => `the server's key as ${host} sees it is not the stored one`],
  unreachable: ["warn", "Unreachable", (host) => `${host} could not connect to the destination`],
}

function listDestinations(): Promise<{ destinations: BackupDestination[] }> {
  return readAction("backups.destination.list", 1)
}

function hostNames(ids: string[], hosts: Host[] | undefined): string[] {
  return ids.map((id) => hosts?.find((h) => h.id === id || h.name === id)?.name ?? id)
}

function Truncated({ text, width }: { text: string; width: string }) {
  return (
    <span className="block truncate" style={{ maxWidth: width }} title={text}>
      {text}
    </span>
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
          <DialogDescription>Darkpanel asks one host to reach the destination with its credentials.</DialogDescription>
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
          <Button loading={pending} disabled={pending || hostId === ""} onClick={() => void run()}>
            {done === null ? "Test" : "Test again"}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function RowActions({ destination, hosts, onPick }: { destination: BackupDestination; hosts: Host[] | undefined; onPick: (d: Dialogue) => void }) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus(onPick)
  const users = hostNames(destination.hosts, hosts)
  return (
    <div className="flex justify-end">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="icon" ref={trigger} aria-label={`Actions for ${destination.name}`}>
            <MoreHorizontal aria-hidden />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
          <DropdownMenuItem onSelect={() => pick({ kind: "form", destination })}>Edit</DropdownMenuItem>
          <DropdownMenuItem onSelect={() => pick({ kind: "test", destination })}>Test</DropdownMenuItem>
          <DropdownMenuItem
            disabled={users.length > 0}
            onSelect={() => pick({ kind: "change", title: `Delete ${destination.name}`, name: "backups.destination.delete", input: { id: destination.id } })}
          >
            <span className="flex flex-col">
              Delete
              {users.length > 0 && <span className="max-w-[32ch] text-xs wrap-anywhere whitespace-normal">{`Used by ${users.join(", ")}`}</span>}
            </span>
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}

function DestinationsTable({ destinations, hosts, onPick }: { destinations: BackupDestination[]; hosts: Host[] | undefined; onPick: (d: Dialogue) => void }) {
  return (
    <Table>
      <TableHeader>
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
      <TableBody>
        {destinations.map((d) => {
          const stale = hostNames(d.outOfDate, hosts)
          return (
            <TableRow key={d.id}>
              <TableCell className="font-medium">
                <Truncated text={d.name} width="24ch" />
              </TableCell>
              <TableCell>{KIND_LABELS[d.kind]}</TableCell>
              <TableCell className="font-mono text-xs">
                <Truncated text={d.location} width="40ch" />
              </TableCell>
              <TableCell>
                <div className="flex w-max max-w-[36ch] flex-col items-start gap-1 wrap-anywhere whitespace-normal">
                  <span>{d.hosts.length === 0 ? "None" : hostNames(d.hosts, hosts).join(", ")}</span>
                  {stale.length > 0 && <StatusPill status="warn" label={`Credentials out of date on ${stale.length === 1 ? stale[0] : `${stale.length} hosts`}`} />}
                  {stale.length > 1 && <span className="text-xs text-muted-foreground">{`Out of date: ${stale.join(", ")}`}</span>}
                </div>
              </TableCell>
              <TableCell>
                <RowActions destination={d} hosts={hosts} onPick={onPick} />
              </TableCell>
            </TableRow>
          )
        })}
      </TableBody>
    </Table>
  )
}

export function BackupDestinationsPage() {
  usePageTitle("Backup destinations")
  const client = useQueryClient()
  const destinations = useQuery({ queryKey: DESTINATIONS_QUERY_KEY, queryFn: listDestinations })
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const [dialogue, setDialogue] = useState<Dialogue | null>(null)
  useFocusFallback(dialogue !== null)
  const close = () => setDialogue(null)
  const add = () => setDialogue({ kind: "form", destination: null })
  const empty = destinations.data?.destinations.length === 0

  let body
  if (destinations.isPending) {
    body = (
      <div className="flex flex-col gap-2" role="status" aria-label="Loading the destinations">
        <Skeleton className="h-10 w-full" />
        <Skeleton className="h-10 w-full" />
        <Skeleton className="h-10 w-full" />
      </div>
    )
  } else if (destinations.isError) {
    body = (
      <Alert variant="destructive" role="alert">
        <AlertDescription className="flex flex-col items-start gap-2">
          <span>{`Couldn't load the backup destinations: ${errorMessage(destinations.error)}`}</span>
          <Button size="sm" variant="outline" onClick={() => void destinations.refetch()}>
            Retry
          </Button>
        </AlertDescription>
      </Alert>
    )
  } else if (empty) {
    // darkraise-ui's EmptyState title is an h3; the hidden h2 keeps the
    // heading levels from skipping one.
    body = (
      <>
        <h2 className="sr-only">Destination list</h2>
        <EmptyState
          icon={<Archive aria-hidden />}
          title="No backup destinations yet"
          description="A destination is where hosts send backups: S3, B2 or an SFTP server."
          action={<Button onClick={add}>Add destination</Button>}
        />
      </>
    )
  } else {
    body = <DestinationsTable destinations={destinations.data.destinations} hosts={hosts.data?.hosts} onPick={setDialogue} />
  }

  return (
    <>
      <PageHeader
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
      {body}
      {dialogue?.kind === "form" && (
        <DestinationForm
          destination={dialogue.destination}
          onCancel={close}
          onPlan={(input) =>
            setDialogue(
              dialogue.destination === null
                ? { kind: "change", title: `Add the destination ${String(input.name)}`, name: "backups.destination.create", input }
                : { kind: "change", title: `Edit ${dialogue.destination.name}`, name: "backups.destination.update", input },
            )
          }
        />
      )}
      {dialogue?.kind === "test" && <TestDialog destination={dialogue.destination} hosts={hosts.data?.hosts ?? []} onClose={close} />}
      {dialogue?.kind === "change" && (
        <ChangeDialog
          open
          onOpenChange={(next) => (next ? undefined : close())}
          title={dialogue.title}
          target={{ name: dialogue.name, version: 1 }}
          input={dialogue.input}
          onApplied={(change) => {
            if (applied(change)) void client.invalidateQueries({ queryKey: DESTINATIONS_QUERY_KEY })
          }}
        />
      )}
    </>
  )
}
