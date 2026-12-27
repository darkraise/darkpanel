import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Button } from "darkraise-ui/components/button"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { HardDrive, Lock, Trash2 } from "lucide-react"
import { FormDialog } from "@/components/form-frame"
import { ReadState } from "@/components/section"
import { Empty } from "@/components/visual/empty"
import { formatTime } from "@/lib/format"
import { DockerChange } from "./docker-change"
import { dockerList, type DockerVolume } from "./types"
import { Can } from "@/session/can"

interface Pending {
  action: string
  title: string
  input: Record<string, unknown>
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

// VolumeForm holds one opening's draft; it mounts when the dialog opens, so
// the next opening starts empty.
function VolumeForm({ hidden, onCancel, onPlan }: { hidden: boolean; onCancel: () => void; onPlan: (input: Record<string, unknown>) => void }) {
  const [name, setName] = useState("")
  const [driver, setDriver] = useState("")

  function submit() {
    const input: Record<string, unknown> = { name: name.trim() }
    if (driver.trim() !== "") input.driver = driver.trim()
    onPlan(input)
  }

  return (
    <FormDialog
      title="Create a volume"
      description="The next step shows what the volume changes before anything is applied."
      hidden={hidden}
      missing={name.trim() === "" ? "Enter a name" : undefined}
      onCancel={onCancel}
      onSubmit={submit}
    >
      <Text id="volume-name" label="Name" value={name} onChange={setName} />
      <Text id="volume-driver" label="Driver" value={driver} placeholder="local" onChange={setDriver} />
    </FormDialog>
  )
}

function VolumeTable({ volumes, onRemove }: { volumes: DockerVolume[]; onRemove: (v: DockerVolume) => void }) {
  if (volumes.length === 0) return <Empty icon={HardDrive} title="No volumes" />
  return (
    <Table aria-label="Docker volumes">
      <TableHeader>
        <TableRow>
          <TableHead>Name</TableHead>
          <TableHead>Driver</TableHead>
          <TableHead>Mountpoint</TableHead>
          <TableHead>Created</TableHead>
          <TableHead>Containers</TableHead>
          <TableHead>Owner</TableHead>
          <TableHead>
            <span className="sr-only">Actions</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {volumes.map((v) => (
          <TableRow key={v.name}>
            <TableCell>{v.name}</TableCell>
            <TableCell>{v.driver}</TableCell>
            <TableCell className="font-mono">{v.mountpoint}</TableCell>
            <TableCell>{formatTime(v.created)}</TableCell>
            <TableCell>{v.containers.join(", ")}</TableCell>
            <TableCell>
              {v.owner ? (
                <span className="inline-flex items-center gap-1">
                  <Lock aria-hidden className="text-muted-foreground size-3.5" />
                  {v.owner}
                </span>
              ) : null}
            </TableCell>
            <TableCell>
              <Can need="operate"><Button
                size="sm"
                variant="outline"
                aria-label={`Remove ${v.name}`}
                disabled={v.owner !== undefined && v.owner !== ""}
                onClick={() => onRemove(v)}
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

// VolumesTab lists the host's Docker volumes and creates or removes one
// through the change dialog.
export function VolumesTab({ hostId }: { hostId: string }) {
  const [pending, setPending] = useState<Pending | null>(null)
  const [creating, setCreating] = useState(false)
  const query = useQuery(dockerList<{ volumes: DockerVolume[] }>(hostId, "volumes"))

  let content
  if (query.data !== undefined) {
    content = (
      <VolumeTable
        volumes={query.data.volumes}
        onRemove={(v) => setPending({ action: "docker.volume.remove", title: `Remove volume ${v.name}`, input: { volume: v.name } })}
      />
    )
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex justify-end">
        <Can need="operate"><Button onClick={() => setCreating(true)}>Create volume</Button></Can>
      </div>
      {creating && (
        <VolumeForm
          hidden={pending !== null}
          onCancel={() => setCreating(false)}
          onPlan={(input) => setPending({ action: "docker.volume.create", title: `Create volume ${String(input.name)}`, input })}
        />
      )}
      <ReadState what="the volumes" read={query} />
      {content}
      <DockerChange
        hostId={hostId}
        action={pending?.action ?? "docker.volume.create"}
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
