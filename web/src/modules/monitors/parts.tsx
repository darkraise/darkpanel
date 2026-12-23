import { LoaderCircle, MoreHorizontal } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { StatusPill } from "@/components/visual/status-pill"
import { useHandOver, useMenuDialogFocus } from "@/lib/return-focus"
import type { Ask } from "./ask"
import { momentText, STATES } from "./monitors"
import type { Monitor } from "./types"

// WRAPPED is text of a table's cell that wraps. With a share of the frame as its
// greatest width it neither squeezes another column nor is squeezed.
export const WRAPPED = "w-max whitespace-normal wrap-anywhere @max-3xl:w-auto @max-3xl:max-w-none"

export function StatePill({ monitor: { state, pausedUntil }, live }: { monitor: Monitor; live?: boolean }) {
  const { status, label } = STATES[state]
  return <StatusPill live={live} status={status} label={state === "paused" && pausedUntil !== null ? `Paused until ${momentText(pausedUntil)}` : label} />
}

const ITEMS = { check: "Check now", edit: "Edit", pause: "Pause", resume: "Resume", delete: "Delete" }
export type Item = keyof typeof ITEMS

export interface MonitorMenuProps {
  monitor: Monitor
  items: Item[]
  busy: boolean
  onCheck: (m: Monitor) => void
  onAsk: (a: Ask) => void
}

// MonitorMenu holds what the caller may do with a monitor. Its button shows a
// check that runs, and has the focus meanwhile.
export function MonitorMenu({ monitor, items, busy, onCheck, onAsk }: MonitorMenuProps) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus(onAsk)
  // A check can take the row out of a filtered list.
  useHandOver(trigger)
  function choose(item: Item) {
    if (item === "check") onCheck(monitor)
    else if (item === "pause" || item === "resume") pick({ kind: item, monitors: [monitor] })
    else pick({ kind: item, monitor })
  }
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} variant="ghost" size="icon" aria-label={`Actions for ${monitor.name}`} aria-busy={busy}>
          {busy ? <LoaderCircle aria-hidden className="animate-spin" /> : <MoreHorizontal aria-hidden />}
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        {items.map((item) => (
          <DropdownMenuItem key={item} disabled={item === "check" && busy} onSelect={() => choose(item)}>
            {ITEMS[item]}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
