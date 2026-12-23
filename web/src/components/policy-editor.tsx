import { useId } from "react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Label } from "darkraise-ui/components/label"
import { Textarea } from "darkraise-ui/components/textarea"
import { BusyButton } from "./busy-button"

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
  // Said once somebody else has stored another text, with the button that loads it.
  changedElsewhere?: string
  onLoad?: () => void
  onReview: (text: string) => void
}

// PolicyEditor edits an access policy as text.
export function PolicyEditor({ label, hint, saved, text, draft, onEdit, busy = false, disabled = false, refused, changedElsewhere, onLoad, onReview }: PolicyEditorProps) {
  const id = useId()
  const typed = draft ?? text
  const unchanged = typed === text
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
            <Button type="button" variant="outline" size="sm" onClick={onLoad}>
              Load it
            </Button>
          </AlertDescription>
        </Alert>
      )}
      <div className="flex min-w-0 flex-col gap-2">
        <Label htmlFor={`${id}-text`}>{label}</Label>
        <Textarea
          id={`${id}-text`}
          rows={24}
          spellCheck={false}
          className="font-mono"
          value={typed}
          aria-invalid={refused !== undefined}
          aria-describedby={refused === undefined ? `${id}-hint` : `${id}-refused ${id}-hint`}
          onChange={(e) => onEdit(e.target.value)}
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
      <div className="flex flex-wrap gap-2">
        <BusyButton type="submit" busy={busy} disabled={disabled || unchanged}>
          Review changes
        </BusyButton>
        <Button type="button" variant="outline" disabled={unchanged} onClick={() => onEdit(null)}>
          Discard edits
        </Button>
      </div>
    </form>
  )
}
