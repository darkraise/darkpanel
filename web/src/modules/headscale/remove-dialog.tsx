import { useState } from "react"
import { CheckField, FormDialog } from "@/components/form-dialog"
import { useFormPlan } from "@/lib/form-plan"
import { removeOf, useStanding, type ServerReview } from "./headscale"
import { serverReach } from "./manage"
import { Reach } from "./reach"
import type { Server } from "./types"

export interface RemoveDialogProps {
  server: Server
  // Whether the end of its publication came before.
  second: boolean
  // Hidden while its change is reviewed.
  hidden: boolean
  onCancel: () => void
  onReview: (review: ServerReview) => void
}

// RemoveDialog asks what becomes of the data of a server that is removed.
export function RemoveDialog({ server, second, hidden, onCancel, onReview }: RemoveDialogProps) {
  const standing = useStanding(server.hostId)
  const [deleteData, setDeleteData] = useState(false)
  const removal = removeOf(server, deleteData)
  const plan = useFormPlan({
    action: removal.action,
    hostId: server.hostId,
    fields: ["deleteData"],
    onPlanned: (made) => onReview({ ...removal, plan: made, note: second ? "Step 2 of 2." : undefined }),
  })
  return (
    <FormDialog
      title={`Remove the server ${server.domain}`}
      description={`${second ? "Step 2 of 2. " : ""}Its devices lose their network.`}
      hidden={hidden}
      busy={plan.busy}
      waiting={standing.isFetching}
      refused={plan.refused[""]}
      onCancel={onCancel}
      onSubmit={(form) => plan.submit(form, removal.input)}
    >
      <CheckField
        id="hs-delete-data"
        label="Also delete the data"
        note="Every device would have to be signed in again."
        error={plan.refused.deleteData}
        checked={deleteData}
        onChange={(on) => {
          setDeleteData(on)
          plan.forget()
        }}
      />
      <Reach standing={standing} lines={serverReach} />
    </FormDialog>
  )
}
