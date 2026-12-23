import { useEffect, useState } from "react"
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "darkraise-ui/components/sheet"
import { useCanOnHost } from "@/session/can"
import { itemSummary, itemTitle } from "./baseline"
import { Decisions, FindingView, type FindingViewProps } from "./finding-view"

export interface FindingSheetProps extends FindingViewProps {
  // Whether a dialog stands above the sheet.
  covered: boolean
  onClose: () => void
  onAccept: () => void
  onWithdraw: () => void
}

// FindingSheet shows a finding, or a check without one, and lets an admin decide
// about it.
export function FindingSheet({ covered, onClose, onAccept, onWithdraw, ...view }: FindingSheetProps) {
  const { item } = view
  const admin = useCanOnHost("admin")
  // The kit's focus trap picks the first control once the content is there. Kept as
  // state, the title is known only after that, and gets the focus last.
  const [title, setTitle] = useState<HTMLHeadingElement | null>(null)
  useEffect(() => title?.focus(), [title])
  return (
    // The kit takes a dialog for one above the sheet only when it is rendered in
    // the sheet's content; without this one Escape would close both.
    <Sheet open onOpenChange={(open) => (open || covered ? undefined : onClose())}>
      <SheetContent side="end" className="w-full sm:max-w-2xl">
        <SheetHeader>
          <SheetTitle ref={setTitle} tabIndex={-1} className="px-7 wrap-anywhere sm:ps-0">
            {itemTitle(item)}
          </SheetTitle>
          <SheetDescription>{itemSummary(item)}</SheetDescription>
        </SheetHeader>
        <SheetBody className="flex flex-col gap-6">
          <FindingView {...view} />
        </SheetBody>
        {admin && item.finding !== undefined && (
          <SheetFooter>
            <Decisions finding={item.finding} onAccept={onAccept} onWithdraw={onWithdraw} />
          </SheetFooter>
        )}
      </SheetContent>
    </Sheet>
  )
}
