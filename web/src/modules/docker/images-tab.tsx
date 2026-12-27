import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { Layers2, Trash2 } from "lucide-react"
import { FormDialog } from "@/components/form-frame"
import { ReadState } from "@/components/section"
import { Empty } from "@/components/visual/empty"
import { formatBytes, formatDay } from "@/lib/format"
import { DockerChange } from "./docker-change"
import { dockerList, type DockerImage } from "./types"
import { Can } from "@/session/can"

interface Pending {
  action: string
  title: string
  input: Record<string, unknown>
}

// imageName is what the daemon is asked about: the first tag, else the id.
function imageName(i: DockerImage): string {
  return i.tags[0] ?? i.id
}

function ImageTable({ images, onRemove }: { images: DockerImage[]; onRemove: (i: DockerImage) => void }) {
  return (
    <Table aria-label="Docker images">
      <TableHeader>
        <TableRow>
          <TableHead>Image</TableHead>
          <TableHead>ID</TableHead>
          <TableHead>Size</TableHead>
          <TableHead>Created</TableHead>
          <TableHead>Used by</TableHead>
          <TableHead>
            <span className="sr-only">Actions</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {images.map((i) => (
          <TableRow key={i.id}>
            <TableCell className="font-mono">
              {i.tags.length === 0 ? "<none>" : i.tags.join(", ")}
              {i.dangling ? (
                <Badge variant="secondary" size="sm" className="ml-2">
                  dangling
                </Badge>
              ) : null}
            </TableCell>
            <TableCell className="font-mono">{i.id.replace(/^sha256:/, "").slice(0, 12)}</TableCell>
            <TableCell>{formatBytes(i.size)}</TableCell>
            <TableCell>{formatDay(i.created, true)}</TableCell>
            <TableCell>{i.containers.length === 0 ? "—" : i.containers.join(", ")}</TableCell>
            <TableCell>
              <Can need="operate"><Button size="sm" variant="outline" aria-label={`Remove image ${imageName(i)}`} disabled={i.containers.length > 0} onClick={() => onRemove(i)}>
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

// ImagesTab lists the host's Docker images and pulls, removes or prunes
// through the change dialog.
export function ImagesTab({ hostId }: { hostId: string }) {
  const [pending, setPending] = useState<Pending | null>(null)
  const [pulling, setPulling] = useState(false)
  const [image, setImage] = useState("")
  const query = useQuery(dockerList<{ images: DockerImage[] }>(hostId, "images"))

  const images = query.data?.images ?? []
  const prunable = images.some((i) => i.dangling && i.containers.length === 0)
  const reference = image.trim()

  function submit() {
    setPending({ action: "docker.image.pull", title: `Pull ${reference}`, input: { image: reference } })
  }

  let content
  if (query.data?.images.length === 0) {
    content = <Empty icon={Layers2} title="No images" />
  } else if (query.data !== undefined) {
    content = (
      <ImageTable
        images={images}
        onRemove={(i) => setPending({ action: "docker.image.remove", title: `Remove image ${imageName(i)}`, input: { image: imageName(i) } })}
      />
    )
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex justify-end gap-2">
        <Can need="operate"><Button onClick={() => setPulling(true)}>Pull image</Button>
        <Button variant="outline" disabled={!prunable} onClick={() => setPending({ action: "docker.image.prune", title: "Prune dangling images", input: {} })}>
          Prune images
        </Button></Can>
      </div>
      <ReadState what="the images" read={query} />
      {content}
      {pulling && (
        <FormDialog
          title="Pull an image"
          description="The next step shows what the pull changes before anything is applied."
          hidden={pending !== null}
          missing={reference === "" ? "Enter an image" : undefined}
          onCancel={() => {
          setPulling(false)
          setImage("")
        }}
          onSubmit={submit}
        >
          <div className="flex flex-col gap-2">
            <Label htmlFor="image-pull-reference">Image</Label>
            <Input id="image-pull-reference" value={image} placeholder="nginx:1.27" autoComplete="off" onChange={(e) => setImage(e.target.value)} />
          </div>
        </FormDialog>
      )}
      {pending ? (
        <DockerChange
          hostId={hostId}
          action={pending.action}
          title={pending.title}
          input={pending.input}
          onClose={() => {
            setImage("")
            setPulling(false)
            setPending(null)
          }}
          onBack={pulling ? () => setPending(null) : undefined}
        />
      ) : null}
    </div>
  )
}
