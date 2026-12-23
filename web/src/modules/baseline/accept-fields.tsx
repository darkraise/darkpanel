import { useId, type ReactNode } from "react"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Textarea } from "darkraise-ui/components/textarea"
import { formatDay } from "@/lib/format"
import { lastDays, type AcceptDraft, type AcceptProblems } from "./baseline"
import type { Finding } from "./types"

interface FieldProps {
  label: string
  note: string
  // Stands in place of the note.
  error?: string
  children: (control: { id: string; "aria-invalid": boolean; "aria-describedby": string }) => ReactNode
}

function Field({ label, note, error, children }: FieldProps) {
  const id = useId()
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      {children({ id, "aria-invalid": error !== undefined, "aria-describedby": `${id}-note` })}
      <p id={`${id}-note`} className={error !== undefined ? "text-sm wrap-anywhere text-destructive-text" : "text-xs text-muted-foreground"}>
        {error ?? note}
      </p>
    </div>
  )
}

export interface AcceptFieldsProps {
  finding: Finding
  draft: AcceptDraft
  errors: AcceptProblems
  now?: number
  onChange: (draft: AcceptDraft) => void
}

// AcceptFields asks why a finding is accepted and until when, and says what ends
// that before.
export function AcceptFields({ finding: { value, rises }, draft, errors, now, onChange }: AcceptFieldsProps) {
  const { first, last } = lastDays(now)
  // An acceptance that is over by then does not end there.
  const rise = rises !== null && (draft.until === "" || draft.until >= rises.at.slice(0, 10)) ? rises : null
  return (
    <>
      <Field label="Reason" note="Everybody who may see this host can read it." error={errors.reason}>
        {(control) => <Textarea {...control} rows={3} maxLength={500} value={draft.reason} onChange={(e) => onChange({ ...draft, reason: e.target.value })} />}
      </Field>
      <Field label="Ends on" note="Until the end of that day in UTC. Leave empty for no end date." error={errors.until}>
        {(control) => (
          <Input
            {...control}
            type="date"
            name="until"
            min={first}
            max={last}
            value={draft.until}
            onChange={(e) => onChange({ ...draft, until: e.target.value, badDay: e.target.validity.badInput })}
          />
        )}
      </Field>
      <div className="flex min-w-0 flex-col gap-1 text-sm">
        <p className="wrap-anywhere">
          It ends earlier when this changes: <span className="font-mono text-xs">{value}</span>
        </p>
        <p>or when it becomes more severe</p>
        {rise !== null && <p>{`It becomes ${rise.severity} on ${formatDay(rise.at.slice(0, 10))}, which ends it.`}</p>}
      </div>
    </>
  )
}
