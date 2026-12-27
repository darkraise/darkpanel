import { useEffect, useRef, useState, type FormEvent, type KeyboardEvent, type ReactNode } from "react"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { isBlank } from "@/lib/blank"
import { focusFirstInvalid } from "@/lib/focus-invalid"
import { useStandsBehind, wayBack } from "@/lib/form-behind"
import { useLeaveQuestion } from "@/lib/leave-question"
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
  // What the wait is for, said above the buttons once there is something to say. Pass ""
  // before that, so that it is read out.
  doing?: string
  // What the agent refused that belongs to no field.
  refused?: ReactNode
  // What still has to be filled in, such as "Enter a name", for a form whose fields do not say
  // it themselves. It is told in place of sending the form.
  missing?: string
  // The form comes back with what was typed, though it was not kept mounted meanwhile.
  filled?: boolean
  // The words of the button that sends the form; "Review change" otherwise.
  submit?: string
  // A second button in place of Cancel.
  other?: ReactNode
  // Makes room for a table.
  wide?: boolean
  onCancel: () => void
  onSubmit: (form: HTMLFormElement) => void
  children: ReactNode
}

// stateOf is what the fields of form hold, those that the kit builds of buttons included.
function stateOf(form: HTMLFormElement): string {
  const fields = form.querySelectorAll<HTMLElement>("input, textarea, select, [aria-checked], [aria-pressed], [role=combobox]")
  return JSON.stringify(
    [...fields].map((f) => {
      if (f instanceof HTMLInputElement && (f.type === "checkbox" || f.type === "radio")) return f.checked
      if (f instanceof HTMLInputElement || f instanceof HTMLTextAreaElement || f instanceof HTMLSelectElement) return f.value
      return [f.getAttribute("aria-checked"), f.getAttribute("aria-pressed"), f.textContent]
    }),
  )
}

// useUnsaved tells whether a field of the form was changed since the first press or key in
// it. What came before that, such as a list that was still loading, was nobody's work.
function useUnsaved(filled: boolean) {
  const form = useRef<HTMLFormElement>(null)
  const before = useRef<string | null>(null)
  const [touched, setTouched] = useState(false)
  // Whether something was changed at the last press or send: the fields are gone while the
  // change is reviewed.
  const sent = useRef(false)
  const changed = () => form.current !== null && (filled || (touched && before.current !== null && stateOf(form.current) !== before.current))
  function look() {
    if (!touched && form.current !== null) before.current = stateOf(form.current)
  }
  function touch() {
    look()
    setTouched(true)
  }
  return {
    form,
    touched: touched || filled,
    changed,
    changedWhenSent: () => sent.current,
    handlers: {
      onPointerDownCapture: touch,
      onKeyDownCapture: (e: KeyboardEvent) => {
        if (e.key !== "Tab" && e.key !== "Escape") touch()
      },
      // A text can come without either, such as by voice or from a password manager: then
      // what the form held when the field got the focus counts.
      onFocusCapture: look,
      onInputCapture: () => setTouched(true),
      onClickCapture: () => {
        sent.current = changed()
      },
      onSubmitCapture: () => {
        sent.current = changed()
      },
    },
  }
}

// FormDialog asks what a change needs; ChangeDialog then shows its plan. Its title and its
// buttons stay in sight while the fields scroll, and it asks before it throws away what was
// typed. It has a file without the fields, which the scripts loaded at start then do not hold.
export function FormDialog({ title, description, hidden, busy = false, waiting = false, doing, refused, missing, filled = false, submit = "Review change", other, wide = false, onCancel, onSubmit, children }: FormDialogProps) {
  const review = useReopenFocus(hidden)
  useStandsBehind(hidden)
  const { form, touched, changed, changedWhenSent, handlers } = useUnsaved(filled)
  // What throws the form away, while it waits for a yes, and what had the focus before.
  const [asking, setAsking] = useState<(() => void) | null>(null)
  const from = useRef<Element | null>(null)
  const keeping = useRef<HTMLButtonElement>(null)
  const [wasHidden, setWasHidden] = useState(hidden)
  if (hidden !== wasHidden) {
    setWasHidden(hidden)
    if (hidden) setAsking(null)
  }
  // After a review the dialog gives the focus to its first field.
  useEffect(() => {
    if (!hidden && asking !== null) keeping.current?.focus()
  }, [hidden, asking])
  const [pressed, setPressed] = useState(false)
  const told = pressed && missing !== undefined ? missing : refused

  function unlessChanged(leave: () => void) {
    if (!changed()) {
      leave()
      return
    }
    from.current = document.activeElement
    setAsking(() => leave)
  }
  function keep() {
    setAsking(null)
    // The buttons are there again only once this is drawn.
    requestAnimationFrame(() => {
      if (from.current instanceof HTMLElement && from.current !== document.body) from.current.focus()
      else review.current?.focus()
    })
  }
  useLeaveQuestion(
    touched,
    (leave) => {
      const go = () => {
        onCancel()
        leave()
      }
      if (!hidden) {
        unlessChanged(go)
        return
      }
      // The form comes back with the question.
      from.current = null
      setAsking(() => go)
      wayBack()?.()
    },
    () => (hidden ? changedWhenSent() && wayBack() !== null : changed()),
  )

  function close() {
    if (busy) return
    if (asking !== null) keep()
    else unlessChanged(onCancel)
  }
  return (
    // While the plan is made the code dialog may stand on top, and one Escape
    // would close both.
    <Dialog open={!hidden} onOpenChange={(open) => (open ? undefined : close())}>
      <DialogContent className={`flex max-h-[90dvh] flex-col overflow-hidden ${wide ? "sm:max-w-5xl" : ""}`}>
        <form
          ref={form}
          {...handlers}
          className="flex min-h-0 min-w-0 flex-col gap-4"
          noValidate
          onSubmit={(e: FormEvent<HTMLFormElement>) => {
            e.preventDefault()
            setAsking(null)
            // A secret TextField that left a pasted text out holds something else
            // than whoever pasted it believes.
            const leftOut = e.currentTarget.querySelector<HTMLElement>("[data-left-out]")
            setPressed(true)
            if (leftOut !== null) leftOut.focus()
            else if (missing === undefined) {
              onSubmit(e.currentTarget)
              focusFirstInvalid(e.currentTarget)
            }
          }}
        >
          <DialogHeader className="pe-7">
            <DialogTitle>{title}</DialogTitle>
            <DialogDescription>{description}</DialogDescription>
          </DialogHeader>
          {/* The padding keeps the focus rings of what stands at the edge whole. */}
          <div className="-mx-6 min-h-0 overflow-y-auto px-6 py-1">
            <div className="flex min-w-0 flex-col gap-4">{children}</div>
          </div>
          {doing !== undefined && (
            <p role="status" aria-live="polite" className="text-sm empty:absolute">
              {doing}
            </p>
          )}
          {!isBlank(told) && (
            <Alert variant="destructive" role="alert" className="max-h-[30dvh] shrink-0 overflow-y-auto">
              <AlertDescription className="wrap-anywhere">{told}</AlertDescription>
            </Alert>
          )}
          {asking !== null && (
            <>
              <Alert variant="warning" role="alert" className="shrink-0">
                <AlertTitle as="h3">Discard your changes?</AlertTitle>
              </Alert>
              <DialogFooter>
                <Button ref={keeping} type="button" variant="outline" onClick={keep}>
                  Keep editing
                </Button>
                <Button type="button" variant="destructive" onClick={asking}>
                  Discard changes
                </Button>
              </DialogFooter>
            </>
          )}
          <DialogFooter className={asking === null ? undefined : "hidden"}>
            {/* Whoever calls off a plan that is still being made has said so. */}
            {other ?? (
              <Button type="button" variant="outline" onClick={() => (busy ? onCancel() : unlessChanged(onCancel))}>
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
