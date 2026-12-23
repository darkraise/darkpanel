import { BusyButton } from "@/components/busy-button"
import { formatTime } from "@/lib/format"

export interface ReadAtProps {
  // When Cloudflare answered.
  at: string
  busy: boolean
  onRefresh: () => void
}

// ReadAt says how old what a page shows is, since nothing is read again by itself, and
// reads it again.
export function ReadAt({ at, busy, onRefresh }: ReadAtProps) {
  return (
    <>
      <span role="status" className="text-sm text-muted-foreground">
        {`Read ${formatTime(at)}`}
      </span>
      <BusyButton size="sm" variant="outline" busy={busy} onClick={onRefresh}>
        Refresh
      </BusyButton>
    </>
  )
}
