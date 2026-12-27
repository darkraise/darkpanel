import { useId, useState, type ChangeEvent, type ReactNode, type SyntheticEvent } from "react"
import { Checkbox } from "darkraise-ui/components/checkbox"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "darkraise-ui/components/select"
import { Textarea } from "darkraise-ui/components/textarea"
import { cn } from "darkraise-ui/lib"
import { isBlank } from "@/lib/blank"
import { severalLines } from "@/lib/form"

export { FormDialog, type FormDialogProps } from "./form-frame"
export { Segments } from "./segments"

export interface TextFieldProps {
  id: string
  label: string
  value: string
  error?: string
  note?: string
  numeric?: boolean
  // Masks what is typed. A pasted text of several lines is left out, since nobody
  // would see that it lost its line breaks, and FormDialog is not sent until
  // something is typed or deleted in the field.
  secret?: boolean
  // Makes it a field of several lines.
  rows?: number
  onChange: (value: string) => void
}

const SEVERAL_LINES = "The pasted text has several lines and was left out: a password is one line"

export function TextField({ id, label, value, error, note, numeric = false, secret = false, rows, onChange }: TextFieldProps) {
  const [leftOut, setLeftOut] = useState(false)
  const wrong = leftOut ? SEVERAL_LINES : error
  const said = wrong ?? note
  function insert(e: SyntheticEvent, data: DataTransfer) {
    if (!secret || !severalLines(data)) return
    e.preventDefault()
    setLeftOut(true)
  }
  const shared = {
    id,
    value,
    className: "font-mono text-xs",
    // Browsers fill a saved password into a masked field unless it is a new one.
    autoComplete: secret ? "new-password" : "off",
    spellCheck: false,
    "aria-invalid": wrong !== undefined,
    "aria-describedby": said !== undefined ? `${id}-note` : undefined,
    onChange: (e: ChangeEvent<HTMLInputElement | HTMLTextAreaElement>) => {
      setLeftOut(false)
      onChange(e.target.value)
    },
  }
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id} className="wrap-anywhere">
        {label}
      </Label>
      {rows === undefined ? (
        <Input
          {...shared}
          type={secret ? "password" : undefined}
          inputMode={numeric ? "numeric" : undefined}
          data-left-out={leftOut || undefined}
          // An empty field does not change, but whoever deletes in it wants it empty.
          onKeyDown={(e) => {
            if (value === "" && (e.key === "Backspace" || e.key === "Delete")) setLeftOut(false)
          }}
          onPaste={(e) => insert(e, e.clipboardData)}
          onDrop={(e) => insert(e, e.dataTransfer)}
        />
      ) : (
        <Textarea {...shared} rows={rows} />
      )}
      {/* The key makes the alert a new element: a note that turns into one is not reliably read out. */}
      {said !== undefined && (
        <p key={String(leftOut)} id={`${id}-note`} role={leftOut ? "alert" : undefined} className={wrong !== undefined ? "text-sm wrap-anywhere text-destructive-text" : "text-xs wrap-anywhere text-muted-foreground"}>
          {said}
        </p>
      )}
    </div>
  )
}

export interface PickerProps {
  id: string
  label: string
  value: string
  // One with a reason cannot be chosen, and says why.
  options: [value: string, label: string, reason?: string][]
  error?: string
  note?: string
  onChange: (value: string) => void
}

export function Picker({ id, label, value, options, error, note, onChange }: PickerProps) {
  const said = error ?? note
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id} className="wrap-anywhere">
        {label}
      </Label>
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger id={id} className="w-full min-w-0" aria-invalid={error !== undefined} aria-describedby={said !== undefined ? `${id}-note` : undefined}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {options.map(([v, text, reason]) => (
            <SelectItem key={v} value={v} disabled={reason !== undefined}>
              {reason === undefined ? text : `${text}: ${reason}`}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      {said !== undefined && (
        <p id={`${id}-note`} className={error !== undefined ? "text-sm wrap-anywhere text-destructive-text" : "text-xs wrap-anywhere text-muted-foreground"}>
          {said}
        </p>
      )}
    </div>
  )
}

export interface TicksProps {
  legend: string
  hint: string
  items: { id: string; label: string }[]
  value: Set<string>
  // Limits the height of a list that may be long: its last items are then out of
  // sight where scrollbars are not drawn.
  scroll?: boolean
  // The item that was refused, and why.
  refused?: { id: string; text: string }
  // Set when the list takes the place of what asked for it.
  autoFocus?: boolean
  onChange: (value: Set<string>) => void
}

// Ticks picks any number of items.
export function Ticks({ legend, hint, items, scroll = false, value, refused, autoFocus = false, onChange }: TicksProps) {
  const id = useId()
  return (
    <fieldset className="flex min-w-0 flex-col gap-2" aria-describedby={`${id}-hint`}>
      <legend className="mb-1 text-sm font-medium">{legend}</legend>
      <p id={`${id}-hint`} className="text-xs text-muted-foreground">
        {hint}
      </p>
      <div className={cn("relative flex flex-col gap-2", scroll && "max-h-40 overflow-y-auto")}>
        {items.map((it, i) => (
          <div key={it.id} className="flex min-w-0 items-center gap-2 text-sm">
            <Checkbox
              id={`${id}-${it.id}`}
              checked={value.has(it.id)}
              autoFocus={autoFocus && i === 0}
              aria-invalid={it.id === refused?.id}
              aria-describedby={it.id === refused?.id ? `${id}-refused` : undefined}
              onCheckedChange={(on) => {
                const next = new Set(value)
                if (on === true) next.add(it.id)
                else next.delete(it.id)
                onChange(next)
              }}
            />
            <Label htmlFor={`${id}-${it.id}`} className="min-w-0 font-normal wrap-anywhere">
              {it.label}
            </Label>
          </div>
        ))}
      </div>
      {refused !== undefined && (
        <p id={`${id}-refused`} className="text-sm wrap-anywhere text-destructive-text">
          {refused.text}
        </p>
      )}
    </fieldset>
  )
}

export interface CheckFieldProps {
  id: string
  label: string
  note?: ReactNode
  // Stands in place of the note.
  error?: string
  checked: boolean
  disabled?: boolean
  onChange: (on: boolean) => void
  // What the choice opens, or what helps where it cannot be made.
  children?: ReactNode
}

export function CheckField({ id, label, note, error, checked, disabled, onChange, children }: CheckFieldProps) {
  const said = error ?? note
  return (
    <div className="flex items-start gap-2">
      <Checkbox
        id={id}
        className="mt-0.5"
        checked={checked}
        disabled={disabled}
        onCheckedChange={(c) => onChange(c === true)}
        aria-invalid={error !== undefined}
        aria-describedby={isBlank(said) ? undefined : `${id}-note`}
      />
      <div className="flex min-w-0 flex-1 flex-col">
        <Label htmlFor={id} className="wrap-anywhere">
          {label}
        </Label>
        {!isBlank(said) && (
          <div id={`${id}-note`} className={error !== undefined ? "text-sm wrap-anywhere text-destructive-text" : "text-xs wrap-anywhere text-muted-foreground"}>
            {said}
          </div>
        )}
        <div className="mt-2 flex min-w-0 flex-col gap-3 empty:hidden">{children}</div>
      </div>
    </div>
  )
}
