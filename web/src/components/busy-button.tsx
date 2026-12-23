import { useRef, type RefObject } from "react"
import { LoaderCircle } from "lucide-react"
import { Button, type ButtonProps } from "darkraise-ui/components/button"
import { useHandOver } from "@/lib/return-focus"

export interface BusyButtonProps extends Omit<ButtonProps, "asChild" | "loading"> {
  busy: boolean
}

// BusyButton is a button that does its work itself and shows it. It stands in
// for the kit's loading, which disables the button: a disabled button drops the
// keyboard focus, and the focus does not come back when the work has ended.
export function BusyButton({ busy, onClick, onKeyDown, children, ...props }: BusyButtonProps) {
  return (
    <Button
      {...props}
      data-loading={busy ? "" : undefined}
      aria-busy={busy}
      aria-disabled={busy}
      onClick={(event) => {
        // Enter in a field of a form presses its submit button as well.
        if (busy) event.preventDefault()
        else onClick?.(event)
      }}
      onKeyDown={(event) => {
        // Enter that is held down would press again as soon as the work ends.
        if (event.key === "Enter" && event.repeat) event.preventDefault()
        // A menu that it opens hears them too, but stays closed while it works.
        if (!busy) onKeyDown?.(event)
      }}
    >
      {busy && <LoaderCircle aria-hidden className="animate-spin" />}
      {children}
    </Button>
  )
}

// LeavingButton is a BusyButton that goes once its work is done, such as Retry
// when the read went through. next takes its focus then, or what held it.
export function LeavingButton({ next, ...props }: Omit<BusyButtonProps, "ref"> & { next?: RefObject<HTMLElement | null> }) {
  const button = useRef<HTMLButtonElement>(null)
  useHandOver(button, next)
  return <BusyButton {...props} ref={button} />
}
