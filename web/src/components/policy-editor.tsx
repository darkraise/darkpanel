import { useId, useRef, useState, type RefObject } from "react"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Label } from "darkraise-ui/components/label"
import { Textarea } from "darkraise-ui/components/textarea"
import { BusyButton, LeavingButton } from "./busy-button"

export interface PolicyEditorProps {
  label: string
  hint: string
  // When the text was stored, or as which version.
  saved: string
  // The stored text.
  text: string
  // What is typed in its place, null for nothing. The page holds it, because the page
  // decides what becomes of it once another text is stored.
  draft: string | null
  onEdit: (draft: string | null) => void
  busy?: boolean
  // Whether nothing can be changed now.
  disabled?: boolean
  // Why the text was not accepted.
  refused?: string
  // Said once somebody else has stored another text, with a button that reviews what is
  // typed against that text, and one that loads it.
  changedElsewhere?: string
  onCompare?: (text: string) => void
  onReview: (text: string) => void
}

// Drop asks before what is typed is dropped. The text has the focus afterwards.
function Drop({ next, onDrop, onKeep }: { next: RefObject<HTMLElement | null>; onDrop: () => void; onKeep: () => void }) {
  return (
    <Alert variant="warning" role="alert">
      <AlertTitle as="h3">Discard what you typed?</AlertTitle>
      <AlertDescription className="flex flex-wrap gap-2">
        <LeavingButton next={next} type="button" size="sm" variant="destructive" busy={false} onClick={onDrop}>
          Discard
        </LeavingButton>
        <LeavingButton next={next} type="button" size="sm" variant="outline" busy={false} onClick={onKeep}>
          Keep editing
        </LeavingButton>
      </AlertDescription>
    </Alert>
  )
}

// PolicyEditor edits an access policy as text.
export function PolicyEditor({ label, hint, saved, text, draft, onEdit, busy = false, disabled = false, refused, changedElsewhere, onCompare, onReview }: PolicyEditorProps) {
  const id = useId()
  const area = useRef<HTMLTextAreaElement>(null)
  // The button that waits for a yes.
  const [asked, setAsked] = useState<"load" | "discard" | null>(null)
  const typed = draft ?? text
  const unchanged = typed === text
  const drop = (
    <Drop
      next={area}
      onDrop={() => {
        setAsked(null)
        onEdit(null)
      }}
      onKeep={() => setAsked(null)}
    />
  )
  return (
    <form
      className="flex min-w-0 flex-col gap-4"
      onSubmit={(e) => {
        e.preventDefault()
        onReview(typed)
      }}
    >
      {changedElsewhere !== undefined && (
        <Alert variant="warning" role="status">
          <AlertDescription className="flex flex-col items-start gap-2">
            <span>{changedElsewhere}</span>
            <span>Loading it replaces what you typed.</span>
            <div className="flex flex-wrap gap-2">
              <BusyButton type="button" variant="outline" size="sm" busy={busy} disabled={disabled} onClick={() => onCompare?.(typed)}>
                Review mine against it
              </BusyButton>
              <Button type="button" variant="outline" size="sm" onClick={() => setAsked("load")}>
                Load it
              </Button>
            </div>
          </AlertDescription>
        </Alert>
      )}
      {asked === "load" && changedElsewhere !== undefined && !unchanged && drop}
      <div className="flex min-w-0 flex-col gap-2">
        <Label htmlFor={`${id}-text`}>{label}</Label>
        <Textarea
          ref={area}
          id={`${id}-text`}
          rows={24}
          spellCheck={false}
          className="font-mono"
          value={typed}
          aria-invalid={refused !== undefined}
          aria-describedby={refused === undefined ? `${id}-hint` : `${id}-refused ${id}-hint`}
          onChange={(e) => {
            setAsked(null)
            onEdit(e.target.value)
          }}
        />
        {refused !== undefined && (
          <p id={`${id}-refused`} role="alert" className="text-sm wrap-anywhere text-destructive-text">
            {refused}
          </p>
        )}
        <p id={`${id}-hint`} className="text-xs text-muted-foreground">
          {hint}
        </p>
        <p className="text-sm text-muted-foreground">{saved}</p>
      </div>
      {asked === "discard" && !unchanged && drop}
      <div className="flex flex-wrap gap-2">
        <BusyButton type="submit" busy={busy} disabled={disabled || unchanged || changedElsewhere !== undefined}>
          Review changes
        </BusyButton>
        <Button type="button" variant="outline" disabled={unchanged} onClick={() => setAsked("discard")}>
          Discard edits
        </Button>
      </div>
    </form>
  )
}
