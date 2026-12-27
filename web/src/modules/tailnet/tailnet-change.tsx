import { useQueryClient } from "@tanstack/react-query"
import type { Change } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import { TAILNET_ACTION_VERSION } from "./types"

export function TailnetChange({ action, title, input, onApplied, onClose, onBack }: {
  action: string
  title: string
  input: Record<string, unknown> | null
  onApplied?: (change: Change) => void
  onClose: () => void
  onBack?: () => void
}) {
  const client = useQueryClient()
  function changeOpen(open: boolean) {
    if (open) return
    onClose()
    void client.invalidateQueries({ queryKey: ["tailnet"] })
  }
  return (
    <ChangeDialog
      open={input !== null}
      onOpenChange={changeOpen}
      title={title}
      target={{ name: action, version: TAILNET_ACTION_VERSION }}
      input={input ?? undefined}
      onApplied={onApplied}
      onBack={onBack}
    />
  )
}
