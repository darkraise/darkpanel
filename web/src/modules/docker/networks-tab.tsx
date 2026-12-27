import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Button } from "darkraise-ui/components/button"
import { Checkbox } from "darkraise-ui/components/checkbox"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { Lock, Network, Trash2 } from "lucide-react"
import { FormDialog } from "@/components/form-frame"
import { ReadState } from "@/components/section"
import { Empty } from "@/components/visual/empty"
import { DockerChange } from "./docker-change"
import { dockerList, type DockerNetwork } from "./types"
import { Can } from "@/session/can"

interface Pending {
  action: string
  title: string
  input: Record<string, unknown>
}

interface Draft {
  name: string
  driver: string
  subnet: string
  gateway: string
  internal: boolean
  attachable: boolean
  ipv6: boolean
}

const EMPTY: Draft = { name: "", driver: "", subnet: "", gateway: "", internal: false, attachable: false, ipv6: false }

// createInput is the docker.network.create input a draft describes; an empty
// optional field and an unticked box are left out.
function createInput(d: Draft): Record<string, unknown> {
  const input: Record<string, unknown> = { name: d.name.trim() }
  if (d.driver.trim() !== "") input.driver = d.driver.trim()
  if (d.subnet.trim() !== "") input.subnet = d.subnet.trim()
  if (d.gateway.trim() !== "") input.gateway = d.gateway.trim()
  if (d.internal) input.internal = true
  if (d.attachable) input.attachable = true
  if (d.ipv6) input.ipv6 = true
  return input
}

function flags(n: DockerNetwork): string {
  const set: string[] = []
  if (n.internal) set.push("internal")
  if (n.ipv6) set.push("IPv6")
  return set.join(", ")
}

function Text({ id, label, value, placeholder, onChange }: {
  id: string
  label: string
  value: string
  placeholder?: string
  onChange: (value: string) => void
}) {
  return (
    <div className="flex flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      <Input id={id} value={value} placeholder={placeholder} autoComplete="off" onChange={(e) => onChange(e.target.value)} />
    </div>
  )
}

function Flag({ id, label, checked, onChange }: { id: string; label: string; checked: boolean; onChange: (checked: boolean) => void }) {
  return (
    <div className="flex items-center gap-2">
      <Checkbox id={id} checked={checked} onCheckedChange={(c) => onChange(c === true)} />
      <Label htmlFor={id}>{label}</Label>
    </div>
  )
}

// NetworkForm holds one opening's draft; it mounts when the dialog opens, so
// the next opening starts empty.
function NetworkForm({ hidden, onCancel, onPlan }: { hidden: boolean; onCancel: () => void; onPlan: (draft: Draft) => void }) {
  const [draft, setDraft] = useState<Draft>(EMPTY)
  const set = <K extends keyof Draft>(key: K, value: Draft[K]) => setDraft((d) => ({ ...d, [key]: value }))

  return (
    <FormDialog
      title="Create a network"
      description="The next step shows what the network changes before anything is applied."
      hidden={hidden}
      missing={draft.name.trim() === "" ? "Enter a name" : undefined}
      onCancel={onCancel}
      onSubmit={() => onPlan(draft)}
    >
      <Text id="network-name" label="Name" value={draft.name} onChange={(v) => set("name", v)} />
      <Text id="network-driver" label="Driver" value={draft.driver} placeholder="bridge" onChange={(v) => set("driver", v)} />
      <Text id="network-subnet" label="Subnet" value={draft.subnet} placeholder="10.20.0.0/24" onChange={(v) => set("subnet", v)} />
      <Text id="network-gateway" label="Gateway" value={draft.gateway} placeholder="10.20.0.1" onChange={(v) => set("gateway", v)} />
      <Flag id="network-internal" label="Internal" checked={draft.internal} onChange={(v) => set("internal", v)} />
      <Flag id="network-attachable" label="Attachable" checked={draft.attachable} onChange={(v) => set("attachable", v)} />
      <Flag id="network-ipv6" label="IPv6" checked={draft.ipv6} onChange={(v) => set("ipv6", v)} />
    </FormDialog>
  )
}

function NetworkTable({ networks, onRemove }: { networks: DockerNetwork[]; onRemove: (n: DockerNetwork) => void }) {
  if (networks.length === 0) return <Empty icon={Network} title="No networks" />
  return (
    <Table aria-label="Docker networks">
      <TableHeader>
        <TableRow>
          <TableHead>Name</TableHead>
          <TableHead>Driver</TableHead>
          <TableHead>Scope</TableHead>
          <TableHead>Flags</TableHead>
          <TableHead>Subnets</TableHead>
          <TableHead>Containers</TableHead>
          <TableHead>Owner</TableHead>
          <TableHead>
            <span className="sr-only">Actions</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {networks.map((n) => (
          <TableRow key={n.id}>
            <TableCell>{n.name}</TableCell>
            <TableCell>{n.driver}</TableCell>
            <TableCell>{n.scope}</TableCell>
            <TableCell>{flags(n)}</TableCell>
            <TableCell className="font-mono">{n.subnets.join(", ")}</TableCell>
            <TableCell>{n.containers.join(", ")}</TableCell>
            <TableCell>
              {n.owner ? (
                <span className="inline-flex items-center gap-1">
                  <Lock aria-hidden className="text-muted-foreground size-3.5" />
                  {n.owner}
                </span>
              ) : null}
            </TableCell>
            <TableCell>
              <Can need="operate"><Button
                size="sm"
                variant="outline"
                aria-label={`Remove ${n.name}`}
                disabled={n.owner !== undefined && n.owner !== ""}
                onClick={() => onRemove(n)}
              >
                <Trash2 aria-hidden />
                Remove
              </Button></Can>
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

// NetworksTab lists the host's Docker networks and creates or removes one
// through the change dialog.
export function NetworksTab({ hostId }: { hostId: string }) {
  const [pending, setPending] = useState<Pending | null>(null)
  const [creating, setCreating] = useState(false)
  const query = useQuery(dockerList<{ networks: DockerNetwork[] }>(hostId, "networks"))

  let content
  if (query.data !== undefined) {
    content = (
      <NetworkTable
        networks={query.data.networks}
        onRemove={(n) => setPending({ action: "docker.network.remove", title: `Remove network ${n.name}`, input: { network: n.name } })}
      />
    )
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex justify-end">
        <Can need="operate"><Button onClick={() => setCreating(true)}>Create network</Button></Can>
      </div>
      {creating && (
        <NetworkForm
          hidden={pending !== null}
          onCancel={() => setCreating(false)}
          onPlan={(draft) => setPending({ action: "docker.network.create", title: `Create network ${draft.name.trim()}`, input: createInput(draft) })}
        />
      )}
      <ReadState what="the networks" read={query} />
      {content}
      <DockerChange
        hostId={hostId}
        action={pending?.action ?? "docker.network.create"}
        title={pending?.title ?? ""}
        input={pending?.input ?? null}
        onClose={() => {
          setPending(null)
          setCreating(false)
        }}
        onBack={creating ? () => setPending(null) : undefined}
      />
    </div>
  )
}
