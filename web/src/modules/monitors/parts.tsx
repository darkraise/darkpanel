import { useRef } from "react"
import { LoaderCircle, MoreHorizontal } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { DeleteItem } from "@/components/delete-item"
import { StatusPill } from "@/components/visual/status-pill"
import { useHandOver, useMenuDialogFocus } from "@/lib/return-focus"
import type { Ask } from "./ask"
import { momentText, STATES } from "./monitors"
import type { Monitor } from "./types"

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
  // A check can take the row out of a filtered list, and an answer can come at once.
  // So it waits until the menu has given the focus back to its button.
  useHandOver(trigger)
  const checks = useRef(false)
  function onClosed(event: Event) {
    onCloseAutoFocus(event)
    if (!checks.current) return
    checks.current = false
    onCheck(monitor)
  }
  function choose(item: Item) {
    if (item === "check") checks.current = true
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
      <DropdownMenuContent align="end" onCloseAutoFocus={onClosed}>
        {items.map((item) => {
          const Item = item === "delete" ? DeleteItem : DropdownMenuItem
          return (
            <Item key={item} disabled={item === "check" && busy} onSelect={() => choose(item)}>
              {ITEMS[item]}
            </Item>
          )
        })}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
