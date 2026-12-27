import { useState } from "react"
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "darkraise-ui/components/sheet"
import { JournalPanel, type JournalPanelProps } from "./journal-panel"

// JournalSheet shows a journal beside the page that opened it: that of unit, or the
// host's with a field for the unit.
export function JournalSheet({ title, description, unit, onClose, ...panel }: Omit<JournalPanelProps, "unit" | "onUnitChange"> & {
  title: string
  description: string
  unit?: string
  onClose: () => void
}) {
  const [typed, setTyped] = useState("")
  return (
    <Sheet open onOpenChange={(open) => (open ? undefined : onClose())}>
      <SheetContent side="end" className="w-full sm:max-w-3xl">
        <SheetHeader>
          <SheetTitle className="px-7 wrap-anywhere sm:ps-0">{title}</SheetTitle>
          <SheetDescription className="wrap-anywhere">{description}</SheetDescription>
        </SheetHeader>
        <SheetBody>
          <JournalPanel {...panel} unit={unit ?? typed} onUnitChange={unit === undefined ? setTyped : undefined} />
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}
