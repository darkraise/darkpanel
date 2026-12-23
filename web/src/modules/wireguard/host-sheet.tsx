import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "darkraise-ui/components/sheet"
import { FALLBACK_FOCUS } from "@/lib/return-focus"
import { MemberView, type MemberViewProps } from "./member-view"
import { memberPill } from "./wireguard"

export interface HostSheetProps extends MemberViewProps {
  // Whether a dialog stands above the sheet.
  covered: boolean
  onClose: () => void
}

// HostSheet shows a host of a network and its connections.
export function HostSheet({ covered, onClose, ...view }: HostSheetProps) {
  return (
    // Escape in a dialog above the sheet would close both: the kit takes only one that
    // is rendered in the sheet's content for one above it.
    <Sheet open onOpenChange={(open) => (open || covered ? undefined : onClose())}>
      <SheetContent side="end" className="w-full sm:max-w-5xl">
        <SheetHeader>
          <SheetTitle tabIndex={-1} className="wrap-anywhere" {...{ [FALLBACK_FOCUS]: "" }}>
            {`${view.member.host} in ${view.network.name}`}
          </SheetTitle>
          <SheetDescription>{memberPill(view.member).label}</SheetDescription>
        </SheetHeader>
        <SheetBody className="flex flex-col gap-6">
          <MemberView {...view} />
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}
