import { useState, type FormEvent, type ReactNode } from "react"
import { Copy } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { Clipboard, ClipboardTrigger } from "darkraise-ui/components/clipboard"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { SegmentGroup, SegmentGroupIndicator, SegmentGroupItem } from "darkraise-ui/components/segment-group"
import { Textarea } from "darkraise-ui/components/textarea"
import { StatusPill } from "@/components/visual/status-pill"
import type { BackupDestination, DestinationKind } from "@/lib/backup-destinations"
import { focusFirstInvalid } from "@/lib/focus-invalid"

const NAME = /^[A-Za-z0-9][A-Za-z0-9 ._-]{0,47}$/
const B2_REGION = /^[a-z]{2}-[a-z]+-[0-9]{3}$/

const PAIR = "grid gap-3 sm:grid-cols-2"

type Errors = Record<string, string>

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

// DestinationForm collects a destination for backups.destination.create, or
// for backups.destination.update when destination is set. The fields follow
// the kind; secrets are write-only and a blank one keeps the stored value.
export function DestinationForm({ destination, onCancel, onPlan }: { destination: BackupDestination | null; onCancel: () => void; onPlan: (input: Record<string, unknown>) => void }) {
  const editing = destination !== null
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
  const [errors, setErrors] = useState<Errors>({})
  const set = (key: string) => (e: { target: { value: string } }) => setF((cur) => ({ ...cur, [key]: e.target.value }))
  const v = (key: string) => (f[key] ?? "").trim()
  const publicKey = kind === "sftp" ? (sftp?.publicKey ?? "") : ""
  const stored = (on: boolean | undefined) => editing && kind === destination.kind && on === true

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
        secret("secretKey", out, stored(s3?.secretKeyStored), "Enter the secret access key.")
        break
      case "b2":
        need("bucket", "Enter the bucket.")
        if (!B2_REGION.test(v("region"))) found.region = "Enter the bucket's region, such as us-west-004."
        need("keyId", "Enter the key ID.")
        Object.assign(out, { bucket: v("bucket"), prefix: v("prefix"), region: v("region"), keyId: v("keyId") })
        secret("applicationKey", out, stored(b2?.applicationKeyStored), "Enter the application key.")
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

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const found: Errors = {}
    if (!NAME.test(name.trim())) found.name = "A name is 1 to 48 letters, digits, spaces, dots, underscores or hyphens."
    const kindSettings = settings(found)
    setErrors(found)
    if (Object.keys(found).length > 0) {
      focusFirstInvalid(event.currentTarget)
      return
    }
    const common = { name: name.trim(), kind, [kind]: kindSettings }
    onPlan(editing ? { id: destination.id, ...common } : common)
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
      hint="Write-only: Darkpanel never shows it again."
      error={errors[key]}
    >
      <Input {...note(`dst-${key}`, errors, key, true)} type="password" autoComplete="new-password" placeholder={isStored ? "Type to replace" : undefined} value={f[key] ?? ""} onChange={set(key)} />
    </Field>
  )

  return (
    <Dialog open onOpenChange={(next) => (next ? undefined : onCancel())}>
      <DialogContent className="max-h-[90vh] overflow-y-auto">
        <DialogHeader>
          <DialogTitle>{editing ? `Edit destination ${destination.name}` : "Add a backup destination"}</DialogTitle>
          <DialogDescription>
            {publicKey !== "" ? "Add the public key below to the SFTP account before the first backup." : "The fields follow the kind. Secret fields are write-only."}
          </DialogDescription>
        </DialogHeader>
        <form className="flex flex-col gap-4" noValidate onSubmit={submit}>
          <div className="flex flex-col gap-1.5">
            <span id="dst-kind" className="text-sm font-medium">
              Kind
            </span>
            <SegmentGroup value={kind} onValueChange={(k) => setKind(k as DestinationKind)} aria-labelledby="dst-kind" variant="outline">
              <SegmentGroupIndicator />
              <SegmentGroupItem value="s3">S3</SegmentGroupItem>
              <SegmentGroupItem value="b2">B2</SegmentGroupItem>
              <SegmentGroupItem value="sftp">SFTP</SegmentGroupItem>
            </SegmentGroup>
          </div>
          <Field id="dst-name" label="Name" error={errors.name}>
            <Input {...note("dst-name", errors, "name", false)} value={name} autoComplete="off" autoFocus maxLength={48} onChange={(e) => setName(e.target.value)} />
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
                <PublicKey value={publicKey} />
              ) : (
                <p className="text-xs text-muted-foreground">Darkpanel makes a key pair; once saved, Edit shows its public key.</p>
              )}
            </>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={onCancel}>
              Cancel
            </Button>
            <Button type="submit">Review change</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
