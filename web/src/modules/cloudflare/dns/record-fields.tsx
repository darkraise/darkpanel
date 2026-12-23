import type { ReactNode } from "react"
import { CheckField, Picker, TextField } from "@/components/form-dialog"
import { hiddenIn, visible } from "@/lib/visible"
import { FORM_KINDS, ownValue, type FormKind } from "./dns"
import { nameOf, ttlOptions, type RecordDraft, type RecordErrors, type RecordField } from "./record-draft"
import { LockNote } from "./refusal"
import type { DnsRecord, Zone } from "./types"

const CONTENT: Partial<Record<FormKind, string>> = { A: "IPv4 address", AAAA: "IPv6 address", CNAME: "Target", MX: "Mail server", TXT: "Text", NS: "Name server" }

const TAGS: [tag: string, label: string][] = [["issue", "Certificates"], ["issuewild", "Wildcard certificates"], ["iodef", "Reports of refused requests"]]

// hiddenNote names the characters of a typed text that nobody sees.
function hiddenNote(text: string): string | undefined {
  const hidden = hiddenIn(text)
  return hidden.length === 0 ? undefined : `Holds characters that are not seen: ${hidden.join(" ")}`
}

export interface RecordFieldsProps {
  // What the ids of the fields begin with; <id>-content is that of the value.
  id: string
  zone: Zone
  draft: RecordDraft
  // The record as it is; undefined for a new one.
  record?: DnsRecord
  errors: RecordErrors
  onChange: (change: Partial<RecordDraft>) => void
  // What stands under the field of an address, such as the offer of a host's own.
  below?: ReactNode
}

// RecordFields asks for a record: what its kind needs, and of one that something here
// cannot do without only its TTL and its comment.
export function RecordFields({ id, zone, draft, record, errors, onChange, below }: RecordFieldsProps) {
  const { type, proxied, tag } = draft
  // An error comes under the name of an input field; of holds what is typed there.
  const field = (name: RecordField & keyof RecordDraft, note?: string, of: keyof RecordDraft = name) => ({
    id: `${id}-${name}`,
    value: String(draft[of]),
    error: errors[name],
    note: hiddenNote(String(draft[of])) ?? note,
    onChange: (value: string) => onChange({ [of]: value }),
  })
  const lock = record?.lock ?? null
  const content = CONTENT[type]
  const canProxy = type === "A" || type === "AAAA" || type === "CNAME"
  const isReport = tag === "iodef"
  // What Cloudflare says about the proxy holds for the value that the record has.
  const unproxiable = record !== undefined && !record.proxiable && !record.proxied && draft.content === ownValue(record)
  return (
    <>
      {lock !== null && <LockNote lock={lock} />}
      {lock === null && (
        <>
          {record === undefined ? (
            <Picker id={`${id}-type`} label="Type" value={type} options={FORM_KINDS.map((k) => [k, k])} onChange={(kind) => onChange({ type: kind as FormKind })} />
          ) : (
            <div className="flex flex-col gap-1">
              <p className="text-sm font-medium">{`Type: ${type}`}</p>
              <p className="text-xs text-muted-foreground">To change the type, delete this record and add a new one.</p>
            </div>
          )}
          <TextField label="Name" {...field("name", `Full name: ${visible(nameOf(draft, zone, record))}`)} />
          {content !== undefined && <TextField label={content} rows={type === "TXT" ? 3 : undefined} {...field("content", type === "TXT" ? "Text in quotation marks is read as quoted strings." : undefined)} />}
          {(type === "A" || type === "AAAA") && below}
          {type === "MX" && <TextField label="Priority" numeric {...field("priority")} />}
          {type === "SRV" && (
            <>
              <div className="grid grid-cols-3 gap-3">
                <TextField label="Priority" numeric {...field("priority")} />
                <TextField label="Weight" numeric {...field("weight")} />
                <TextField label="Port" numeric {...field("port")} />
              </div>
              <TextField label="Target" {...field("target")} />
            </>
          )}
          {type === "CAA" && (
            <>
              <Picker id={`${id}-tag`} label="Applies to" value={tag} options={TAGS} error={errors.tag} onChange={(next) => onChange({ tag: next })} />
              {/* An authority is no address to report to, so each has a value of its own. */}
              {isReport ? <TextField label="Report to" {...field("value", "An address that begins with mailto:, http: or https:", "report")} /> : <TextField label="Authority" {...field("value")} />}
              <CheckField id={`${id}-strict`} label="Strict" note="Authorities that do not know this rule must refuse." error={errors.flags} checked={draft.strict} onChange={(strict) => onChange({ strict })} />
            </>
          )}
          {canProxy && (
            <CheckField
              id={`${id}-proxied`}
              label="Send traffic through Cloudflare"
              note={unproxiable ? "Cloudflare cannot proxy this record." : zone.paused ? "Takes effect when the domain is no longer paused at Cloudflare." : "HTTP and HTTPS only. Hides the server address."}
              error={errors.proxied}
              checked={proxied}
              // A tick from another value that was tried has to come off.
              disabled={unproxiable && !proxied}
              onChange={(on) => onChange({ proxied: on })}
            />
          )}
        </>
      )}
      {!(canProxy && proxied) && <Picker id={`${id}-ttl`} label="TTL" value={draft.ttl} options={ttlOptions(draft.ttl)} error={errors.ttl} onChange={(ttl) => onChange({ ttl })} />}
      <TextField label="Comment" {...field("comment", "Seen in Darkpanel and in your Cloudflare account. At most 100 characters.")} />
    </>
  )
}
