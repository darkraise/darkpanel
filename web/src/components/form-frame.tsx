import type { FormEvent, ReactNode } from "react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { isBlank } from "@/lib/blank"
import { useReopenFocus } from "@/lib/return-focus"
import { BusyButton } from "./busy-button"

export interface FormDialogProps {
  title: string
  description: string
  // Hidden while the change it asks for is reviewed.
  hidden: boolean
  busy?: boolean
  // Whether the form cannot be sent yet. Unlike a busy one it can still be closed.
  waiting?: boolean
  // What the agent refused that belongs to no field.
  refused?: ReactNode
  // The words of the button that sends the form; "Review change" otherwise.
  submit?: string
  // A second button in place of Cancel.
  other?: ReactNode
  // Makes room for a table: only what stands between the title and the buttons
  // scrolls then.
  wide?: boolean
  onCancel: () => void
  onSubmit: (form: HTMLFormElement) => void
  children: ReactNode
}

// FormDialog asks what a change needs; ChangeDialog then shows its plan. It has a
// file without the fields, which the scripts loaded at start then do not hold.
export function FormDialog({ title, description, hidden, busy = false, waiting = false, refused, submit = "Review change", other, wide = false, onCancel, onSubmit, children }: FormDialogProps) {
  const review = useReopenFocus(hidden)
  return (
    // While the plan is made the code dialog may stand on top, and one Escape
    // would close both.
    <Dialog open={!hidden} onOpenChange={(open) => (open || busy ? undefined : onCancel())}>
      <DialogContent className={wide ? "flex max-h-[90dvh] flex-col overflow-hidden sm:max-w-5xl" : "max-h-[90dvh] overflow-y-auto"}>
        <form
          className={`flex min-w-0 flex-col gap-4 ${wide ? "min-h-0" : ""}`}
          noValidate
          onSubmit={(e: FormEvent<HTMLFormElement>) => {
            e.preventDefault()
            // A secret TextField that left a pasted text out holds something else
            // than whoever pasted it believes.
            const leftOut = e.currentTarget.querySelector<HTMLElement>("[data-left-out]")
            if (leftOut === null) onSubmit(e.currentTarget)
            else leftOut.focus()
          }}
        >
          <DialogHeader>
            <DialogTitle>{title}</DialogTitle>
            <DialogDescription>{description}</DialogDescription>
          </DialogHeader>
          {/* The padding keeps the focus rings of what stands at the edge whole. */}
          {wide ? <div className="-mx-1 flex min-h-0 flex-col gap-4 overflow-y-auto px-1 py-1">{children}</div> : children}
          {!isBlank(refused) && (
            <Alert variant="destructive" role="alert">
              <AlertDescription className="wrap-anywhere">{refused}</AlertDescription>
            </Alert>
          )}
          <DialogFooter>
            {other ?? (
              <Button type="button" variant="outline" onClick={onCancel}>
                Cancel
              </Button>
            )}
            <BusyButton ref={review} type="submit" busy={busy || waiting}>
              {submit}
            </BusyButton>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
