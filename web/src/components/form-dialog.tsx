import type { FormEvent, ReactNode } from "react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { Checkbox } from "darkraise-ui/components/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "darkraise-ui/components/select"
import { Textarea } from "darkraise-ui/components/textarea"
import { useReopenFocus } from "@/lib/return-focus"
import { BusyButton } from "./busy-button"

export interface FormDialogProps {
  title: string
  description: string
  // Hidden while the change it asks for is reviewed.
  hidden: boolean
  busy?: boolean
  // What the agent refused that belongs to no field.
  refused?: string
  // A second button in place of Cancel.
  other?: ReactNode
  onCancel: () => void
  onSubmit: (form: HTMLFormElement) => void
  children: ReactNode
}

// FormDialog asks what a change needs; ChangeDialog then shows its plan.
export function FormDialog({ title, description, hidden, busy = false, refused, other, onCancel, onSubmit, children }: FormDialogProps) {
  const review = useReopenFocus(hidden)
  return (
    // While the plan is made the code dialog may stand on top, and one Escape
    // would close both.
    <Dialog open={!hidden} onOpenChange={(open) => (open || busy ? undefined : onCancel())}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto">
        <form
          className="flex min-w-0 flex-col gap-4"
          noValidate
          onSubmit={(e: FormEvent<HTMLFormElement>) => {
            e.preventDefault()
            onSubmit(e.currentTarget)
          }}
        >
          <DialogHeader>
            <DialogTitle>{title}</DialogTitle>
            <DialogDescription>{description}</DialogDescription>
          </DialogHeader>
          {children}
          {refused !== undefined && (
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
            <BusyButton ref={review} type="submit" busy={busy}>
              Review change
            </BusyButton>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

export interface TextFieldProps {
  id: string
  label: string
  value: string
  error?: string
  note?: string
  numeric?: boolean
  // Masks what is typed.
  secret?: boolean
  // Makes it a field of several lines.
  rows?: number
  onChange: (value: string) => void
}

export function TextField({ id, label, value, error, note, numeric = false, secret = false, rows, onChange }: TextFieldProps) {
  const said = error ?? note
  const shared = {
    id,
    value,
    className: "font-mono text-xs",
    // Browsers fill a saved password into a masked field unless it is a new one.
    autoComplete: secret ? "new-password" : "off",
    spellCheck: false,
    "aria-invalid": error !== undefined,
    "aria-describedby": said !== undefined ? `${id}-note` : undefined,
  }
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      {rows === undefined ? (
        <Input {...shared} type={secret ? "password" : undefined} inputMode={numeric ? "numeric" : undefined} onChange={(e) => onChange(e.target.value)} />
      ) : (
        <Textarea {...shared} rows={rows} onChange={(e) => onChange(e.target.value)} />
      )}
      {said !== undefined && (
        <p id={`${id}-note`} className={error !== undefined ? "text-sm wrap-anywhere text-destructive-text" : "text-xs text-muted-foreground"}>
          {said}
        </p>
      )}
    </div>
  )
}

export function Picker({ id, label, value, options, error, onChange }: { id: string; label: string; value: string; options: [value: string, label: string][]; error?: string; onChange: (value: string) => void }) {
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger id={id} className="w-full min-w-0" aria-invalid={error !== undefined} aria-describedby={error !== undefined ? `${id}-note` : undefined}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {options.map(([v, text]) => (
            <SelectItem key={v} value={v}>
              {text}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      {error !== undefined && (
        <p id={`${id}-note`} className="text-sm wrap-anywhere text-destructive-text">
          {error}
        </p>
      )}
    </div>
  )
}

export function CheckField({ id, label, note, checked, disabled, onChange }: { id: string; label: string; note: string; checked: boolean; disabled?: boolean; onChange: (on: boolean) => void }) {
  return (
    <div className="flex items-start gap-2">
      <Checkbox id={id} className="mt-0.5" checked={checked} disabled={disabled} onCheckedChange={(c) => onChange(c === true)} aria-describedby={`${id}-note`} />
      <div className="flex min-w-0 flex-col">
        <Label htmlFor={id}>{label}</Label>
        <span id={`${id}-note`} className="text-xs text-muted-foreground">
          {note}
        </span>
      </div>
    </div>
  )
}
