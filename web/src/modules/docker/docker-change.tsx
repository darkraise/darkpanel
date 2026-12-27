import { useQuery, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { changeQueryKey, getChange } from "@/api/client"
import { ChangeDialog } from "@/components/change-dialog"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { DOCKER_ACTION_VERSION, DOCKER_MODULE } from "./types"

export interface DockerChangeProps {
  hostId: string
  action: string // a mutating docker action, such as "docker.network.remove"
  title: string
  input: Record<string, unknown> | null // null keeps the dialog closed
  loses?: string // the verb of an action that takes something away, where its name does not say it
  onClose: () => void
  onBack?: () => void
}

// Ended says which containers an up or a restart started that did not go on running.
function Ended({ change: id }: { change: string }) {
  const change = useQuery({ queryKey: changeQueryKey(id), queryFn: () => getChange(id) })
  const ended = (change.data?.output as { ended?: string[] } | null | undefined)?.ended ?? []
  if (ended.length === 0) return null
  return (
    <Alert variant="destructive" role="alert">
      <AlertTitle>Not everything goes on running</AlertTitle>
      <AlertDescription>
        <ul>{ended.map((line) => <li key={line} className="wrap-anywhere">{line}</li>)}</ul>
        <p>The log on the container's page says why.</p>
      </AlertDescription>
    </Alert>
  )
}

// DockerChange plans and applies one Docker action through the change
// dialog. A Docker change is not reverted by a timer, so no revert timeout is
// asked. The host's resources are read again when the dialog closes.
export function DockerChange({ hostId, action, title, input, loses, onClose, onBack }: DockerChangeProps) {
  const client = useQueryClient()
  const [applied, setApplied] = useState<string | null>(null)
  return (
    <ChangeDialog
      open={input !== null}
      onOpenChange={(open) => {
        if (open) return
        onClose()
        void client.invalidateQueries({ queryKey: ["resource", hostId] })
      }}
      title={title}
      target={{ name: action, version: DOCKER_ACTION_VERSION, hostId, module: DOCKER_MODULE, ...(loses !== undefined && { applyLabel: loses, destructive: true }) }}
      input={input ?? undefined}
      onBack={onBack}
      onApplied={(change) => setApplied(change.id)}
      after={applied !== null && <Ended change={applied} />}
    />
  )
}
