import { useState, type ReactNode } from "react"
import { Copy } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { Checkbox } from "darkraise-ui/components/checkbox"
import { Clipboard, ClipboardTrigger } from "darkraise-ui/components/clipboard"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { SegmentGroup, SegmentGroupIndicator, SegmentGroupItem } from "darkraise-ui/components/segment-group"
import { Textarea } from "darkraise-ui/components/textarea"
import { Ticks, type TicksProps } from "@/components/form-dialog"
import { FormDialog } from "@/components/form-frame"
import { StatusPill } from "@/components/visual/status-pill"
import { hostStates, recipients, type BackupDestination, type DestinationKind } from "@/lib/backup-destinations"
import { useFormPlan } from "@/lib/form-plan"
import type { Review } from "@/lib/reviews"

const NAME = /^[A-Za-z0-9][A-Za-z0-9 ._-]{0,47}$/
const B2_REGION = /^[a-z]{2}-[a-z]+-[0-9]{3}$/

const PAIR = "grid gap-3 sm:grid-cols-2"

type Errors = Record<string, string>

const LABELS: Record<string, string> = {
  name: "Name", endpoint: "Endpoint", bucket: "Bucket", prefix: "Prefix", region: "Region", accessKeyId: "Access key ID", secretKey: "Secret access key",
  keyId: "Key ID", applicationKey: "Application key", host: "Host", port: "Port", user: "User", basePath: "Base path", knownHosts: "Host key line",
  newKeyPair: "New key pair",
}

// The controller says of most settings what they are, without naming them.
const refusal = (of: string, message: string) => (/^(is|holds|names) /.test(message) ? `${of} ${message}` : message)

function Field({ id, label, hint, error, children }: { id: string; label: ReactNode; hint?: string; error?: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      {children}
      {(error ?? hint) !== undefined && (
        <p id={`${id}-note`} className={error !== undefined ? "text-sm text-destructive-text" : "text-xs text-muted-foreground"}>
          {error ?? hint}
        </p>
      )}
    </div>
  )
}

function note(id: string, errors: Errors, key: string, hint: boolean) {
  const bad = errors[key] !== undefined
  return { id, "aria-invalid": bad, "aria-describedby": bad || hint ? `${id}-note` : undefined }
}

// PublicKey shows an SFTP destination's public key with Copy; it is not a
// secret, so it stays readable.
function PublicKey({ value }: { value: string }) {
  return (
    <div className="flex flex-col gap-2">
      <Label htmlFor="dst-publicKey">Public key</Label>
      <Clipboard value={value} className="min-w-0 flex-row items-center gap-2">
        <Input id="dst-publicKey" readOnly value={value} className="min-w-0 flex-1 font-mono text-xs" />
        <ClipboardTrigger aria-label="Copy public key" className="shrink-0">
          <Copy aria-hidden />
        </ClipboardTrigger>
      </Clipboard>
    </div>
  )
}

// NewKeyPair is what an edit of an SFTP destination does in place of a new
// secret, since Darkpanel makes the key.
function NewKeyPair({ checked, needed, errors, onChange }: { checked: boolean; needed?: string; errors: Errors; onChange: (on: boolean) => void }) {
  const id = "dst-newKeyPair"
  return (
    <div className="flex items-start gap-2">
      <Checkbox {...note(id, errors, "newKeyPair", true)} className="mt-0.5" checked={checked} onCheckedChange={(on) => onChange(on === true)} />
      <div className="flex min-w-0 flex-col gap-1">
        <Label htmlFor={id}>Make a new key pair</Label>
        {errors.newKeyPair !== undefined ? (
          <p id={`${id}-note`} className="text-sm wrap-anywhere text-destructive-text">
            {errors.newKeyPair}
          </p>
        ) : (
          <p id={`${id}-note`} className="text-xs wrap-anywhere text-muted-foreground">
            {needed !== undefined && `Needed: ${needed}. `}
            Once saved, Edit shows the public key: add it to the server at once, or backups fail.
          </p>
        )}
      </div>
    </div>
  )
}

interface WithholdProps extends Pick<TicksProps, "items" | "value" | "refused" | "onChange"> {
  open: boolean
  onOpen: () => void
}

// Withhold ends what an edit sends to hosts. Few edits need it, so it is one
// line until it is asked for.
function Withhold({ open, onOpen, ...ticks }: WithholdProps) {
  if (!open) {
    return (
      <Button type="button" variant="link" className="h-auto justify-start self-start p-0 text-start whitespace-normal" onClick={onOpen}>
        Withhold the credentials from a host
      </Button>
    )
  }
  return (
    <Ticks
      {...ticks}
      autoFocus
      legend="Withhold the credentials from"
      hint="A ticked host is sent none, even after an undo, until an admin sets it up here again."
      scroll
    />
  )
}

// DestinationForm collects a destination for backups.destination.create, or
// for backups.destination.update when destination is set. The fields follow
// the kind; secrets are write-only and a blank one keeps the stored value.
export function DestinationForm({ destination, hidden, onCancel, onReview }: { destination: BackupDestination | null; hidden: boolean; onCancel: () => void; onReview: (review: Review) => void }) {
  const editing = destination !== null
  const action = editing ? "backups.destination.update" : "backups.destination.create"
  const [kind, setKind] = useState<DestinationKind>(destination?.kind ?? "s3")
  const [name, setName] = useState(destination?.name ?? "")
  const s3 = destination?.s3
  const b2 = destination?.b2
  const sftp = destination?.sftp
  const [f, setF] = useState<Record<string, string>>(() => ({
    endpoint: s3?.endpoint ?? "",
    bucket: s3?.bucket ?? b2?.bucket ?? "",
    prefix: s3?.prefix ?? b2?.prefix ?? "",
    region: s3?.region ?? b2?.region ?? "",
    accessKeyId: s3?.accessKeyId ?? "",
    keyId: b2?.keyId ?? "",
    host: sftp?.host ?? "",
    port: String(sftp?.port ?? 22),
    user: sftp?.user ?? "",
    basePath: sftp?.basePath ?? "",
    knownHosts: sftp?.knownHosts ?? "",
    secretKey: "",
    applicationKey: "",
  }))
  const [newKeyPair, setNewKeyPair] = useState(false)
  const [withholding, setWithholding] = useState(false)
  const [leftOut, setLeftOut] = useState<Set<string>>(new Set())
  const sent = editing ? recipients(destination) : []
  const withhold = sent.filter((h) => leftOut.has(h))
  // Each host left out is a field of its own, so that a refusal names it.
  const labels: Record<string, string> = { ...LABELS, ...Object.fromEntries(withhold.map((h, i) => [`withhold/${i}`, h])) }
  const [found, setFound] = useState<Errors>({})
  const plan = useFormPlan({
    action,
    fields: Object.keys(labels),
    onPlanned: (made, input) => {
      const wanted = String(input.name)
      const asks = made.diff.some((line) => line.text.includes("name the host in withhold"))
      const note = asks ? "To leave a host out, close this and withhold the credentials from it in the form." : undefined
      onReview({ action, title: editing ? `Edit ${destination.name}` : `Add the destination ${wanted}`, input, plan: made, note, done: editing ? `${wanted} saved` : `${wanted} added` })
    },
  })
  const { "": unplaced, ...refused } = plan.refused
  const errors: Errors = { ...Object.fromEntries(Object.entries(refused).map(([key, message]) => [key, refusal(labels[key]!, message)])), ...found }
  const denied = withhold.findIndex((_, i) => errors[`withhold/${i}`] !== undefined)
  const edited = () => {
    setFound({})
    plan.forget()
  }
  const set = (key: string) => (e: { target: { value: string } }) => {
    setF((cur) => ({ ...cur, [key]: e.target.value }))
    edited()
  }
  const v = (key: string) => (f[key] ?? "").trim()
  const publicKey = kind === "sftp" ? (sftp?.publicKey ?? "") : ""
  // The hosts that would be sent back to the older key stored here.
  const newer = editing && kind === destination.kind ? hostStates(destination).newer.filter((h) => !leftOut.has(h)) : []
  const older = newer.length === 0 ? undefined : `Darkpanel holds an older key than ${newer.length > 3 ? `${newer.length} hosts` : newer.join(", ")}`
  const stored = (on: boolean | undefined) => editing && kind === destination.kind && on === true && older === undefined
  const current = older !== undefined ? `${older}. Enter the current one, or withhold it below from a host that is to have none.` : undefined

  function settings(found: Errors): Record<string, unknown> {
    const need = (key: string, text: string) => {
      if (v(key) === "") found[key] = text
    }
    const secret = (key: string, out: Record<string, unknown>, isStored: boolean, text: string) => {
      if (f[key] !== "") out[key] = f[key]
      else if (!isStored) found[key] = text
    }
    const out: Record<string, unknown> = {}
    switch (kind) {
      case "s3":
        if (!/^https:\/\/[^/\s]+\/?$/.test(v("endpoint"))) found.endpoint = "Enter an https URL of a host, such as https://s3.example.com."
        need("bucket", "Enter the bucket.")
        need("accessKeyId", "Enter the access key ID.")
        Object.assign(out, { endpoint: v("endpoint"), bucket: v("bucket"), prefix: v("prefix"), region: v("region"), accessKeyId: v("accessKeyId") })
        secret("secretKey", out, stored(s3?.secretKeyStored), current ?? "Enter the secret access key.")
        break
      case "b2":
        need("bucket", "Enter the bucket.")
        if (!B2_REGION.test(v("region"))) found.region = "Enter the bucket's region, such as us-west-004."
        need("keyId", "Enter the key ID.")
        Object.assign(out, { bucket: v("bucket"), prefix: v("prefix"), region: v("region"), keyId: v("keyId") })
        secret("applicationKey", out, stored(b2?.applicationKeyStored), current ?? "Enter the application key.")
        break
      case "sftp": {
        need("host", "Enter the server's host name or address.")
        const port = Number(v("port"))
        if (!/^[0-9]+$/.test(v("port")) || port < 1 || port > 65535) found.port = "Port must be 1 to 65535."
        need("user", "Enter the user to sign in as.")
        if (!v("basePath").startsWith("/")) found.basePath = "Enter an absolute path, such as /backups."
        need("knownHosts", "Paste the server's known_hosts line.")
        Object.assign(out, { host: v("host"), port, user: v("user"), basePath: v("basePath"), knownHosts: v("knownHosts") })
        break
      }
    }
    return out
  }

  function submit(form: HTMLFormElement) {
    const wrong: Errors = {}
    if (name.trim() === "") wrong.name = "Enter a name"
    else if (!NAME.test(name.trim())) wrong.name = "A name is 1 to 48 letters from A to Z, digits, spaces, dots, underscores or hyphens."
    const input = { ...(editing && { id: destination.id }), name: name.trim(), kind, [kind]: settings(wrong), ...(publicKey !== "" && newKeyPair && { newKeyPair }), ...(withhold.length > 0 && { withhold }) }
    setFound(wrong)
    plan.submit(form, Object.keys(wrong).length > 0 ? null : input)
  }

  const input = (key: string, label: string, opts: { hint?: string; mono?: boolean; placeholder?: string } = {}) => (
    <Field id={`dst-${key}`} label={label} hint={opts.hint} error={errors[key]}>
      <Input
        {...note(`dst-${key}`, errors, key, opts.hint !== undefined)}
        value={f[key] ?? ""}
        autoComplete="off"
        placeholder={opts.placeholder}
        className={opts.mono === false ? undefined : "font-mono text-xs"}
        onChange={set(key)}
      />
    </Field>
  )
  const secretInput = (key: string, label: string, isStored: boolean) => (
    <Field
      id={`dst-${key}`}
      label={
        <span className="flex items-center gap-2">
          {label}
          {isStored && <StatusPill status="ok" label="Stored" />}
        </span>
      }
      hint={current ?? "Write-only: Darkpanel never shows it again."}
      error={errors[key]}
    >
      <Input {...note(`dst-${key}`, errors, key, true)} type="password" autoComplete="new-password" placeholder={isStored ? "Type to replace" : undefined} value={f[key] ?? ""} onChange={set(key)} />
    </Field>
  )

  return (
    <FormDialog
      title={editing ? `Edit destination ${destination.name}` : "Add a backup destination"}
      description={publicKey !== "" ? "Add the public key below to the SFTP account before the first backup." : "The fields follow the kind. Secret fields are write-only."}
      hidden={hidden}
      busy={plan.busy}
      refused={unplaced}
      onCancel={onCancel}
      onSubmit={submit}
    >
          <div className="flex flex-col gap-1.5">
            <span id="dst-kind" className="text-sm font-medium">
              Kind
            </span>
            <SegmentGroup
              value={kind}
              onValueChange={(k) => {
                setKind(k as DestinationKind)
                edited()
              }}
              aria-labelledby="dst-kind" variant="outline">
              <SegmentGroupIndicator />
              <SegmentGroupItem value="s3">S3</SegmentGroupItem>
              <SegmentGroupItem value="b2">B2</SegmentGroupItem>
              <SegmentGroupItem value="sftp">SFTP</SegmentGroupItem>
            </SegmentGroup>
          </div>
          <Field id="dst-name" label="Name" error={errors.name}>
            <Input {...note("dst-name", errors, "name", false)} value={name} autoComplete="off" autoFocus maxLength={48} onChange={(e) => {
              setName(e.target.value)
              edited()
            }} />
          </Field>
          {kind === "s3" && (
            <>
              {input("endpoint", "Endpoint", { placeholder: "https://s3.eu-central-1.amazonaws.com" })}
              <div className={PAIR}>
                {input("bucket", "Bucket")}
                {input("prefix", "Prefix (optional)")}
              </div>
              <div className={PAIR}>
                {input("region", "Region (optional)")}
                {input("accessKeyId", "Access key ID")}
              </div>
              {secretInput("secretKey", "Secret access key", stored(s3?.secretKeyStored))}
            </>
          )}
          {kind === "b2" && (
            <>
              <div className={PAIR}>
                {input("bucket", "Bucket")}
                {input("prefix", "Prefix (optional)")}
              </div>
              <div className={PAIR}>
                {input("region", "Region", { placeholder: "us-west-004" })}
                {input("keyId", "Key ID")}
              </div>
              {secretInput("applicationKey", "Application key", stored(b2?.applicationKeyStored))}
            </>
          )}
          {kind === "sftp" && (
            <>
              <div className="grid grid-cols-[1fr_6rem] gap-3">
                {input("host", "Host", { placeholder: "backup.example.com" })}
                {input("port", "Port")}
              </div>
              <div className={PAIR}>
                {input("user", "User")}
                {input("basePath", "Base path", { placeholder: "/backups" })}
              </div>
              <Field id="dst-knownHosts" label="Host key line" hint="The server's line from known_hosts; ssh-keyscan prints it." error={errors.knownHosts}>
                <Textarea {...note("dst-knownHosts", errors, "knownHosts", true)} rows={2} className="font-mono text-xs" value={f.knownHosts ?? ""} onChange={set("knownHosts")} />
              </Field>
              {publicKey !== "" ? (
                <>
                  <PublicKey value={publicKey} />
                  <NewKeyPair
                    checked={newKeyPair}
                    needed={older}
                    errors={errors}
                    onChange={(on) => {
                      setNewKeyPair(on)
                      edited()
                    }}
                  />
                </>
              ) : (
                <p className="text-xs text-muted-foreground">Darkpanel makes a key pair; once saved, Edit shows its public key.</p>
              )}
            </>
          )}
          {sent.length > 0 && (
            <Withhold
              open={withholding}
              onOpen={() => setWithholding(true)}
              items={sent.map((id) => ({ id, label: destination?.settingUp?.includes(id) === true ? `${id}, being set up` : id }))}
              value={leftOut}
              refused={denied < 0 ? undefined : { id: withhold[denied]!, text: errors[`withhold/${denied}`]! }}
              onChange={(picked) => {
                setLeftOut(picked)
                edited()
              }}
            />
          )}
    </FormDialog>
  )
}
