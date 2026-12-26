import { useLayoutEffect, type ReactNode } from "react"
import { useSearchParams } from "react-router"
import { ChevronRight, Copy, MoreHorizontal, RotateCw } from "lucide-react"
import { Alert, AlertDescription, AlertTitle } from "darkraise-ui/components/alert"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { Checkbox } from "darkraise-ui/components/checkbox"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { Switch } from "darkraise-ui/components/switch"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { Tabs, TabsList, TabsTrigger } from "darkraise-ui/components/tabs"
import { Textarea } from "darkraise-ui/components/textarea"
import type { DiffLine } from "@/api/types"
import { BusyButton } from "@/components/busy-button"
import { Ticks } from "@/components/form-dialog"
import { StatusPill } from "@/components/visual/status-pill"
import type { Status } from "@/components/visual/status"
import { formatBytes } from "@/lib/format"
import { STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE, STACKED_WIDE_CELL } from "@/lib/table"
import { sourceName } from "@/modules/backups/backups"
import { SuperuserChoice, type Needs } from "@/modules/backups/superuser-choice"
import { ROLE_STATUS } from "@/modules/databases/databases"
import * as fx from "@/modules/m12-fixtures"
import { DestinationHosts } from "@/pages/destination-hosts"

// The M12 boards (spec UI-1 to UI-7): every page and state the wave adds,
// drawn from kit components with the M12 fixtures, so each can be judged
// against the UI/UX contract before the pages are built. Dialogs and sheets
// are drawn open in place, as frames, so several show at once. A worst case
// shows its first rows and says how many the list holds.

export type M12BoardId = "destinations" | "backups" | "restore" | "databases" | "stacks" | "docker-updates"

const SAMPLE = 6

function Tag({ ids }: { ids: string }) {
  return <span className="font-mono text-xs text-muted-foreground">{ids}</span>
}

function State({ id, heading, children }: { id: string; heading: string; children: ReactNode }) {
  return (
    <section aria-labelledby={id} className="flex flex-col gap-4 rounded-lg border border-border p-4">
      <h2 id={id} className="text-sm font-semibold uppercase tracking-wide text-muted-foreground">
        {heading}
      </h2>
      {children}
    </section>
  )
}

function Frames({ children }: { children: ReactNode }) {
  return <div className="grid grid-cols-1 gap-3 md:grid-cols-2">{children}</div>
}

function Frame({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-3 rounded-md border border-dashed border-border p-3">
      <Tag ids={label} />
      {children}
    </div>
  )
}

// DialogFrame draws an open dialog in place; SheetFrame an open side sheet.
function DialogFrame({ title, description, children }: { title: string; description?: string; children: ReactNode }) {
  return (
    <div role="group" aria-label={title} className="flex max-w-lg flex-col gap-4 rounded-lg border border-border bg-card p-5 shadow-md">
      <div className="flex flex-col gap-1">
        <h3 className="text-base font-semibold">{title}</h3>
        {description !== undefined && <p className="text-sm text-muted-foreground">{description}</p>}
      </div>
      {children}
    </div>
  )
}

function SheetFrame({ title, description, children }: { title: string; description?: string; children: ReactNode }) {
  return (
    <div role="group" aria-label={title} className="ml-auto flex w-full max-w-2xl flex-col gap-5 rounded-lg border border-border bg-card p-5 shadow-md">
      <div className="flex flex-col gap-1">
        <h3 className="text-base font-semibold">{title}</h3>
        {description !== undefined && <p className="text-sm text-muted-foreground">{description}</p>}
      </div>
      {children}
    </div>
  )
}

function SheetSection({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-2">
      <h4 className="text-sm font-semibold">{title}</h4>
      {children}
    </div>
  )
}

// MenuFrame draws an open row menu; a disabled item carries its reason.
function MenuFrame({ items }: { items: { label: string; reason?: string }[] }) {
  return (
    <div role="group" aria-label="Row menu" className="flex w-64 flex-col rounded-md border border-border bg-popover p-1 text-sm shadow-md">
      {items.map((item) => (
        <div key={item.label} className={item.reason === undefined ? "rounded px-2 py-1.5" : "rounded px-2 py-1.5 text-muted-foreground"}>
          {item.label}
          {item.reason !== undefined && <span className="block text-xs">{item.reason}</span>}
        </div>
      ))}
    </div>
  )
}

// ToastFrame draws a toast as the kit's sonner shows it.
function ToastFrame({ text }: { text: string }) {
  return (
    <div role="status" className="w-72 rounded-md border border-border bg-popover px-4 py-3 text-sm shadow-md">
      {text}
    </div>
  )
}

function RowMenu({ name }: { name: string }) {
  return (
    <Button size="icon" variant="ghost" aria-label={`Actions for ${name}`}>
      <MoreHorizontal aria-hidden="true" />
    </Button>
  )
}

function Count({ shown, total, thing }: { shown: number; total: number; thing: string }) {
  return <p className="text-xs text-muted-foreground">{`Showing ${shown} of ${total} ${thing}`}</p>
}

function Truncated({ text, width = "28ch" }: { text: string; width?: string }) {
  return (
    <span className="block truncate" style={{ maxWidth: width }} title={text}>
      {text}
    </span>
  )
}

function FieldError({ id, children }: { id: string; children: ReactNode }) {
  return (
    <p id={id} className="text-sm text-destructive-text">
      {children}
    </p>
  )
}

function Field({ id, label, value, mono, children }: { id: string; label: string; value?: string; mono?: boolean; children?: ReactNode }) {
  return (
    <div className="flex flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      <Input id={id} readOnly value={value ?? ""} className={mono ? "font-mono text-xs" : undefined} />
      {children}
    </div>
  )
}

// StoredField is a write-only secret: its value is never read back, so a set
// one shows "Stored" and an empty box that replaces it when typed in.
function StoredField({ id, label, stored }: { id: string; label: string; stored: boolean }) {
  return (
    <div className="flex flex-col gap-2">
      <div className="flex items-center gap-2">
        <Label htmlFor={id}>{label}</Label>
        {stored && <StatusPill status="ok" label="Stored" />}
      </div>
      <Input id={id} type="password" readOnly value="" placeholder={stored ? "Type to replace" : ""} aria-describedby={`${id}-note`} />
      <p id={`${id}-note`} className="text-xs text-muted-foreground">
        Write-only: Darkpanel never shows it again.
      </p>
    </div>
  )
}

// CopyField is a value to copy, in a box of its own.
function CopyField({ id, label, value }: { id: string; label: string; value: string }) {
  return (
    <div className="flex flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      <div className="flex gap-2">
        <Input id={id} readOnly value={value} className="font-mono text-xs" />
        <Button variant="outline" size="icon" aria-label={`Copy ${label.toLowerCase()}`}>
          <Copy aria-hidden="true" />
        </Button>
      </div>
    </div>
  )
}

function CheckField({ id, label, note, checked }: { id: string; label: string; note: string; checked: boolean }) {
  return (
    <div className="flex items-start gap-2">
      <Checkbox id={id} checked={checked} aria-describedby={`${id}-note`} />
      <div className="flex flex-col gap-1">
        <Label htmlFor={id}>{label}</Label>
        <p id={`${id}-note`} className="text-xs text-muted-foreground">
          {note}
        </p>
      </div>
    </div>
  )
}

function Phrase({ id, phrase, value }: { id: string; phrase: string; value: string }) {
  return (
    <div className="flex flex-col gap-2">
      <Label htmlFor={id}>{`Type ${phrase} to confirm`}</Label>
      <Input id={id} readOnly value={value} className="font-mono" />
    </div>
  )
}

function Picker({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex flex-col gap-2">
      <span className="text-sm font-medium">{label}</span>
      <Button variant="outline" className="justify-start" aria-label={`${label}: ${value}`}>
        {value}
      </Button>
    </div>
  )
}

function Actions({ children }: { children: ReactNode }) {
  return <div className="flex flex-wrap justify-end gap-2">{children}</div>
}

function StepUpNote({ what }: { what: string }) {
  return <p className="text-xs text-muted-foreground">{`${what} asks for your authenticator code first.`}</p>
}

const short = (hash: string) => hash.slice(0, 7)

function ago(iso: string): string {
  if (iso === "") return "Never"
  const minutes = Math.round((Date.parse(fx.m12Now) - Date.parse(iso)) / 60_000)
  if (minutes < 1) return "Just now"
  if (minutes < 60) return `${minutes} min ago`
  if (minutes < 60 * 24) return `${Math.round(minutes / 60)} h ago`
  return `${Math.round(minutes / (60 * 24))} d ago`
}

function at(iso: string): string {
  return iso === "" ? "—" : iso.slice(0, 16).replace("T", " ")
}

// ---- UI-1 Backup destinations

const KIND_LABEL: Record<string, string> = { s3: "S3", b2: "B2", sftp: "SFTP" }

const HOSTS = ["app-1", "app-2", "db-1", "mail-1", "web-1"].map((name) => ({ id: name, name }))

function DestinationsTable({ destinations }: { destinations: fx.M12Destination[] }) {
  return (
    <div className={STACKED_FRAME}>
      <Table className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Kind</TableHead>
            <TableHead>Location</TableHead>
            <TableHead>Hosts using it</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {destinations.map((d) => (
            <TableRow key={d.id} className={STACKED_ROW}>
              <TableCell data-label="Name" className={`font-medium ${STACKED_CELL}`}>
                <Truncated text={d.name} />
              </TableCell>
              <TableCell data-label="Kind" className={STACKED_CELL}>
                {KIND_LABEL[d.kind]}
              </TableCell>
              <TableCell data-label="Location" className={STACKED_WIDE_CELL}>
                <span className="block max-w-[40ch] truncate font-mono text-xs @max-3xl:max-w-none @max-3xl:whitespace-normal" title={d.location}>
                  {d.location}
                </span>
              </TableCell>
              <TableCell data-label="Hosts using it" className={STACKED_WIDE_CELL}>
                <DestinationHosts destination={d} hosts={HOSTS} onEdit={() => undefined} />
              </TableCell>
              <TableCell className={STACKED_CELL}>
                <div className="flex w-full justify-end">
                  <RowMenu name={d.name} />
                </div>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

// Planned draws the plan a change dialog shows before Apply.
function Planned({ lines }: { lines: [op: string, text: string][] }) {
  return (
    <ul aria-label="Planned changes" className="flex flex-col gap-0.5 rounded-md bg-muted p-3 font-mono text-xs wrap-anywhere">
      {lines.map(([op, text]) => (
        <li key={`${op}${text}`} className="flex gap-2">
          <span className="w-2 shrink-0">{op}</span>
          <span className="min-w-0">{text}</span>
        </li>
      ))}
    </ul>
  )
}

function Warning({ children }: { children: ReactNode }) {
  return (
    <Alert variant="warning">
      <AlertDescription>{children}</AlertDescription>
    </Alert>
  )
}

// NotedField says below it what it is for, or what was wrong with it.
function NotedField({ id, label, value = "", secret = false, note, error }: { id: string; label: string; value?: string; secret?: boolean; note?: string; error?: string }) {
  return (
    <div className="flex flex-col gap-2">
      <Label htmlFor={id}>{label}</Label>
      <Input id={id} type={secret ? "password" : "text"} readOnly value={value} className={secret ? undefined : "font-mono text-xs"} aria-invalid={error !== undefined} aria-describedby={(error ?? note) === undefined ? undefined : `${id}-note`} />
      {error !== undefined ? (
        <FieldError id={`${id}-note`}>{error}</FieldError>
      ) : (
        note !== undefined && (
          <p id={`${id}-note`} className="text-xs wrap-anywhere text-muted-foreground">
            {note}
          </p>
        )
      )}
    </div>
  )
}

const OLDER_KEY = "Darkpanel holds an older key than db-1. Enter the current one, or withhold it below from a host that is to have none."

const NEW_PAIR = "Once saved, Edit shows the public key: add it to the server at once, or backups fail."

function KindTabs({ value }: { value: string }) {
  return (
    <Tabs value={value}>
      <TabsList aria-label="Kind">
        <TabsTrigger value="s3">S3</TabsTrigger>
        <TabsTrigger value="b2">B2</TabsTrigger>
        <TabsTrigger value="sftp">SFTP</TabsTrigger>
      </TabsList>
    </Tabs>
  )
}

// WithholdLine stands at the end of an edit until the choice is asked for.
function WithholdLine() {
  return (
    <Button variant="link" className="h-auto justify-start self-start p-0">
      Withhold the credentials from a host
    </Button>
  )
}

// WithholdState leaves a host out of an edit, which its plan may ask for.
function WithholdState() {
  const plans: [frame: string, plan: fx.M12PlanLine[]][] = [
    ["UX-2 the plan of the first edit after a restore of the controller", fx.planRestored],
    ["UX-2 the plan of the same edit without db-1", fx.planWithheld],
  ]
  return (
    <State id="m12-dst-withhold" heading="UI-1 Destinations: credentials withheld from a host">
      <Frames>
        <Frame label="UX-2 the end of an edit while hosts are sent the credentials, until it is asked for">
          <WithholdLine />
        </Frame>
        <Frame label="UX-2 asked for, and db-1 has given its repository up meanwhile">
          <Ticks
            legend="Withhold the credentials from"
            hint="A ticked host is sent none, even after an undo, until an admin sets it up here again."
            items={["app-1", "db-1", "mail-1", "new-1, being set up"].map((label) => ({ id: label, label }))}
            scroll
            value={new Set(["db-1"])}
            refused={{ id: "db-1", text: `db-1 ${fx.withholdRefusal}` }}
            onChange={() => undefined}
          />
        </Frame>
        {plans.map(([frame, plan]) => (
          <Frame key={frame} label={frame}>
            <DialogFrame title="Edit Offsite S3" description="backups.destination.update/v1 on the controller">
              <Warning>To leave a host out, close this and withhold the credentials from it in the form.</Warning>
              <Planned lines={plan.map(({ op, text }) => [op, text])} />
              <Actions>
                <Button>Apply</Button>
              </Actions>
            </DialogFrame>
          </Frame>
        ))}
      </Frames>
    </State>
  )
}

function DestinationsBoard() {
  const s3 = fx.destinationsDefault[0]!
  const sftp = fx.destinationsDefault[2]!
  return (
    <>
      <State id="m12-dst-empty" heading="UI-1 Destinations: empty">
        <EmptyState title="No backup destinations yet" description="A destination is where hosts send backups: S3, B2 or an SFTP server." action={<Button>Add destination</Button>} />
      </State>
      <State id="m12-dst-default" heading="UI-1 Destinations: default">
        <Actions>
          <Button>Add destination</Button>
        </Actions>
        <DestinationsTable destinations={fx.destinationsDefault} />
        <Frames>
          <Frame label="UX-2 row menu, destination in use">
            <MenuFrame items={[{ label: "Edit" }, { label: "Test" }, { label: "Delete", reason: "Used by web-1, db-1" }]} />
          </Frame>
        </Frames>
      </State>
      <State id="m12-dst-hosts" heading="UI-1 Destinations: hosts to act on">
        <DestinationsTable destinations={fx.destinationsRestored} />
      </State>
      <State id="m12-dst-giveup" heading="UI-1 Destinations: deleted with its hosts given up">
        <Frames>
          <Frame label="UX-2 only the hosts that have to forget their repository hold Delete up">
            <MenuFrame items={[{ label: "Edit" }, { label: "Test" }, { label: "Delete", reason: "Used by app-1, db-1, mail-1" }]} />
          </Frame>
          <Frame label="UX-2 every host is revoked, or has its repository without a setup">
            <DialogFrame title="Delete Backblaze archive" description="backups.destination.delete/v1 on the controller">
              <Warning>Darkpanel holds no password for web-1. Afterwards only its recovery kit opens its backups.</Warning>
              <Planned
                lines={[
                  ["-", `b2 destination Backblaze archive: ${fx.destinationsRestored[1]!.location}`],
                  [" ", "repositories already at this location are not touched"],
                  ["-", "the repository passwords the controller still holds for old-1"],
                  [" ", "afterwards only the recovery kits of these hosts open their backups; a deleted password cannot be brought back"],
                  [" ", "given up without having forgotten their repository, so they may need the password again: old-1, web-1"],
                ]}
              />
              <Phrase id="d-giveup-phrase" phrase="Backblaze archive" value="" />
              <Actions>
                <Button disabled>Apply</Button>
              </Actions>
            </DialogFrame>
          </Frame>
        </Frames>
      </State>
      <State id="m12-dst-s3" heading="UI-1 Destinations: S3 form">
        <DialogFrame title="Edit destination Offsite S3" description="The fields follow the kind. Secret fields are write-only.">
          <KindTabs value="s3" />
          <Field id="d-s3-name" label="Name" value={s3.name} />
          <Field id="d-s3-endpoint" label="Endpoint" value={s3.s3!.endpoint} mono />
          <div className="grid grid-cols-2 gap-3">
            <Field id="d-s3-bucket" label="Bucket" value={s3.s3!.bucket} mono />
            <Field id="d-s3-prefix" label="Prefix" value={s3.s3!.prefix} mono />
          </div>
          <div className="grid grid-cols-2 gap-3">
            <Field id="d-s3-region" label="Region" value={s3.s3!.region} mono />
            <Field id="d-s3-key" label="Access key ID" value={s3.s3!.accessKeyId} mono />
          </div>
          <StoredField id="d-s3-secret" label="Secret access key" stored={s3.s3!.secretKeyStored} />
          <WithholdLine />
          <Actions>
            <Button variant="outline">Cancel</Button>
            <Button>Review change</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-dst-sftp" heading="UI-1 Destinations: SFTP form with key">
        <DialogFrame title="Edit destination Storage box" description="Add the public key below to the SFTP account before the first backup.">
          <KindTabs value="sftp" />
          <Field id="d-sftp-name" label="Name" value={sftp.name} />
          <div className="grid grid-cols-[1fr_6rem] gap-3">
            <Field id="d-sftp-host" label="Host" value={sftp.sftp!.host} mono />
            <Field id="d-sftp-port" label="Port" value={String(sftp.sftp!.port)} mono />
          </div>
          <div className="grid grid-cols-2 gap-3">
            <Field id="d-sftp-user" label="User" value={sftp.sftp!.user} mono />
            <Field id="d-sftp-path" label="Base path" value={sftp.sftp!.basePath} mono />
          </div>
          <div className="flex flex-col gap-2">
            <Label htmlFor="d-sftp-known">Host key line</Label>
            <Textarea id="d-sftp-known" readOnly rows={2} className="font-mono text-xs" value={sftp.sftp!.knownHosts} aria-describedby="d-sftp-known-note" />
            <p id="d-sftp-known-note" className="text-xs text-muted-foreground">
              The server's line from known_hosts; ssh-keyscan prints it.
            </p>
          </div>
          <CopyField id="d-sftp-pub" label="Public key" value={sftp.sftp!.publicKey} />
          <CheckField id="d-sftp-pair" label="Make a new key pair" note={NEW_PAIR} checked={false} />
          <Actions>
            <Button variant="outline">Cancel</Button>
            <Button>Review change</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-dst-newer" heading="UI-1 Destinations: newer credentials on a host">
        <Frames>
          <Frame label="S3 and B2: the secret is required, before and after a submit without it">
            <NotedField id="d-newer-secret" label="Secret access key" secret note={OLDER_KEY} />
            <NotedField id="d-newer-secret-error" label="Secret access key" secret error={OLDER_KEY} />
          </Frame>
          <Frame label="SFTP: the new key pair, before and after the controller refused an edit without it">
            <CheckField id="d-newer-pair" label="Make a new key pair" note={`Needed: Darkpanel holds an older key than db-1, mail-1. ${NEW_PAIR}`} checked={false} />
            <div className="flex items-start gap-2">
              <Checkbox id="d-newer-pair-error" checked={false} aria-invalid aria-describedby="d-newer-pair-refused" />
              <div className="flex flex-col gap-1">
                <Label htmlFor="d-newer-pair-error">Make a new key pair</Label>
                <FieldError id="d-newer-pair-refused">{fx.newKeyPairRefusal}</FieldError>
              </div>
            </div>
          </Frame>
        </Frames>
      </State>
      <WithholdState />
      <State id="m12-dst-test" heading="UI-1 Destinations: test results">
        <DialogFrame title="Test Offsite S3" description="Darkpanel gives the host you pick the destination's credentials and has it reach the destination with them.">
          <Picker label="Host" value="web-1" />
          <ul className="flex flex-col gap-3">
            {fx.destinationTests.map((t) => (
              <li key={t.result} className="flex items-start gap-2">
                <StatusPill status={t.status as Status} label={t.text.slice(0, t.text.indexOf(":"))} />
                <p className="text-sm">{t.text}</p>
              </li>
            ))}
          </ul>
          <Actions>
            <Button variant="outline">Close</Button>
            <Button>Test again</Button>
          </Actions>
        </DialogFrame>
      </State>
    </>
  )
}

// ---- UI-2 and UI-3 Backups

const RUN_STATUS: Record<string, [Status, string]> = {
  succeeded: ["ok", "Succeeded"],
  partial: ["warn", "Partial"],
  failed: ["error", "Failed"],
  skipped: ["off", "Skipped"],
}

// states are the warnings of a repository that can be set up again; expected is
// its destination's location when the repository is not there.
function RepoCard({ repo, states = [], expected }: { repo: fx.M12Repo; states?: string[]; expected?: string }) {
  return (
    <Card>
      <CardHeader className="flex flex-col items-start gap-1">
        <CardTitle>Repository</CardTitle>
        <CardDescription>{`${repo.destinationName} (${KIND_LABEL[repo.kind]})`}</CardDescription>
        {states.map((label) => (
          <StatusPill key={label} status="warn" label={label} />
        ))}
        {states.length > 0 && (
          <Button size="sm" variant="outline" className="mt-1">
            Set up again
          </Button>
        )}
      </CardHeader>
      <CardContent>
        <dl className="grid grid-cols-2 gap-x-6 gap-y-2 text-sm md:grid-cols-4">
          <div className="col-span-2 min-w-0 md:col-span-4">
            <dt className="text-muted-foreground">Location</dt>
            <dd className="font-mono text-xs wrap-anywhere">{repo.location}</dd>
          </div>
          {expected !== undefined && (
            <div className="col-span-2 min-w-0 md:col-span-4">
              <dt className="text-muted-foreground">Location of the destination</dt>
              <dd className="font-mono text-xs wrap-anywhere">{expected}</dd>
            </div>
          )}
          <div>
            <dt className="text-muted-foreground">Size</dt>
            <dd>{formatBytes(repo.size)}</dd>
          </div>
          <div>
            <dt className="text-muted-foreground">Snapshots</dt>
            <dd>{repo.snapshots}</dd>
          </div>
          <div>
            <dt className="text-muted-foreground">Last check</dt>
            <dd>{repo.lastCheck === null ? "Never" : ago(repo.lastCheck)}</dd>
          </div>
        </dl>
      </CardContent>
    </Card>
  )
}

function sourcesSummary(p: fx.M12Plan): string {
  const parts: string[] = []
  const paths = p.sources.paths ?? []
  const volumes = p.sources.volumes ?? []
  const instances = p.sources.instances ?? []
  if (paths.length > 0) parts.push(`${paths.length} ${paths.length === 1 ? "path" : "paths"}`)
  if (volumes.length > 0) parts.push(`${volumes.length} ${volumes.length === 1 ? "volume" : "volumes"}`)
  if (instances.length > 0) parts.push(`${instances.length} ${instances.length === 1 ? "database instance" : "database instances"}`)
  return parts.join(", ")
}

function PlansTable({ plans, total }: { plans: fx.M12Plan[]; total?: number }) {
  return (
    <>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Sources</TableHead>
            <TableHead>Schedule</TableHead>
            <TableHead>Next run</TableHead>
            <TableHead>Last run</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {plans.map((p) => {
            const [status, label] = p.running ? (["info", "Running"] as [Status, string]) : RUN_STATUS[p.lastRunState ?? "skipped"]!
            return (
              <TableRow key={p.slug}>
                <TableCell className="font-mono text-xs">
                  <Truncated text={p.slug} width="24ch" />
                </TableCell>
                <TableCell>{sourcesSummary(p)}</TableCell>
                <TableCell>{p.scheduleText}</TableCell>
                <TableCell>{at(p.nextRun ?? "")}</TableCell>
                <TableCell>
                  <StatusPill status={status} label={label} icon={p.running ? RotateCw : undefined} live={p.running} />
                </TableCell>
                <TableCell>
                  <div className="flex justify-end gap-1">
                    <Button size="sm" variant="outline" disabled={p.running}>
                      Run now
                    </Button>
                    <RowMenu name={p.slug} />
                  </div>
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
      {total !== undefined && <Count shown={plans.length} total={total} thing="plans" />}
    </>
  )
}

const KIND_TEXT: Record<string, string> = { files: "Files", volume: "Volume", db: "Database" }

function SnapshotsTable({ snapshots, total }: { snapshots: fx.M12Snapshot[]; total?: number }) {
  return (
    <>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Time</TableHead>
            <TableHead>Plan</TableHead>
            <TableHead>Kind</TableHead>
            <TableHead>Source</TableHead>
            <TableHead>Size</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {snapshots.map((s) => (
            <TableRow key={s.id}>
              <TableCell>{at(s.time)}</TableCell>
              <TableCell>
                <div className="flex flex-col items-start gap-1">
                  {s.preRestoreOf !== undefined ? (
                    <Badge variant="outline">Pre-restore</Badge>
                  ) : (
                    <span className="font-mono text-xs">
                      <Truncated text={s.plan ?? ""} width="24ch" />
                    </span>
                  )}
                  {s.otherHost === true && <Badge variant="outline">Other host</Badge>}
                </div>
              </TableCell>
              <TableCell>{KIND_TEXT[s.kind]}</TableCell>
              <TableCell>
                <div className="flex flex-col items-start gap-1">
                  <span className="font-mono text-xs">
                    <Truncated text={sourceName(s)} />
                  </span>
                  {s.incomplete === true && <StatusPill status="warn" label="Incomplete" />}
                  {s.unconfirmed === true && <StatusPill status="warn" label="Not confirmed complete" />}
                </div>
              </TableCell>
              <TableCell>{formatBytes(s.size)}</TableCell>
              <TableCell>
                <div className="flex justify-end gap-1">
                  {s.kind !== "db" && (
                    <Button size="sm" variant="ghost">
                      Browse
                    </Button>
                  )}
                  <Button size="sm" variant="outline">
                    Restore
                  </Button>
                </div>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {total !== undefined && (
        <div className="flex items-center justify-between">
          <Count shown={snapshots.length} total={total} thing="snapshots" />
          <Button variant="outline" size="sm">
            Show more
          </Button>
        </div>
      )}
    </>
  )
}

function SectionTitle({ title, action }: { title: string; action?: ReactNode }) {
  return (
    <div className="flex items-center justify-between gap-2">
      <h3 className="text-base font-semibold">{title}</h3>
      {action}
    </div>
  )
}

function RunsList({ runs }: { runs: fx.M12Run[] }) {
  return (
    <ul className="flex flex-col gap-3">
      {runs.map((r) => {
        const [status, label] = RUN_STATUS[r.state]!
        return (
          <li key={r.id} className="flex flex-col gap-2 rounded-md border border-border p-3">
            <div className="flex flex-wrap items-center gap-2 text-sm">
              <StatusPill status={status} label={label} />
              <span className="font-mono text-xs">{r.plan}</span>
              <span className="text-muted-foreground">{`${at(r.start)} to ${at(r.end).slice(11)}`}</span>
            </div>
            <ul className="flex flex-col gap-1 text-sm">
              {r.snapshots.map((s) => {
                const [ss, sl] = RUN_STATUS[s.state]!
                return (
                  <li key={s.source} className="flex flex-wrap items-center gap-2">
                    <StatusPill status={ss} label={sl} />
                    <span>{`${KIND_TEXT[s.kind]} ${sourceName(s)}`}</span>
                    {s.state !== "failed" && <span className="text-muted-foreground">{`${s.files} ${s.files === 1 ? "file" : "files"}, ${formatBytes(s.bytesAdded)} added`}</span>}
                  </li>
                )
              })}
            </ul>
            {r.cause !== undefined && (
              <Alert variant="destructive">
                <AlertTitle>{`The run failed: ${r.errorCode}`}</AlertTitle>
                <AlertDescription className="font-mono text-xs">{r.cause}</AlertDescription>
              </Alert>
            )}
          </li>
        )
      })}
    </ul>
  )
}

function RestoredCopies({ restores, total }: { restores: fx.M12Restore[]; total?: number }) {
  return (
    <>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Restored</TableHead>
            <TableHead>Snapshot</TableHead>
            <TableHead>What</TableHead>
            <TableHead>Path on the host</TableHead>
            <TableHead>Size</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {restores.map((r) => (
            <TableRow key={r.id}>
              <TableCell>{at(r.createdAt)}</TableCell>
              <TableCell className="font-mono text-xs">{r.snapshot.slice(0, 8)}</TableCell>
              <TableCell>{r.paths.length === 0 ? "Whole snapshot" : `${r.paths.length} ${r.paths.length === 1 ? "path" : "paths"}`}</TableCell>
              <TableCell>
                <span className="block max-w-[52ch] font-mono text-xs whitespace-normal wrap-anywhere">{r.path}</span>
              </TableCell>
              <TableCell>{formatBytes(r.size)}</TableCell>
              <TableCell className="text-right">
                <Button size="sm" variant="outline">
                  Delete
                </Button>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {total !== undefined && <Count shown={restores.length} total={total} thing="restored copies" />}
    </>
  )
}

function KitDialog({ kit }: { kit: typeof fx.recoveryKit }) {
  const unchanged = kit.password === ""
  const id = unchanged ? "kit-unchanged" : "kit"
  return (
    <DialogFrame title="Recovery kit of web-1" description="Store this outside Darkpanel; without it the backups cannot be read.">
      <CopyField id={`${id}-location`} label="Location" value={kit.location} />
      {unchanged ? <p className="text-sm">The password is unchanged; Reveal shows it (step-up).</p> : <CopyField id={`${id}-password`} label="Password" value={kit.password} />}
      <CopyField id={`${id}-command`} label="Restore command" value={kit.restoreCommand} />
      <dl className="grid grid-cols-[8rem_1fr] gap-y-1 text-sm">
        <dt className="text-muted-foreground">Also needed</dt>
        <dd className="wrap-anywhere">{kit.alsoNeeded}</dd>
        <dt className="text-muted-foreground">restic version</dt>
        <dd className="font-mono text-xs">{kit.resticVersion}</dd>
      </dl>
      <Actions>
        {unchanged && <Button variant="outline">Reveal</Button>}
        <Button variant="outline">Download</Button>
        <Button>Done</Button>
      </Actions>
    </DialogFrame>
  )
}

const ELSEWHERE = "Only if the recovery kit names another one than s3:https://s3.eu-central-1.amazonaws.com/acme-backups/darkpanel/web-1, as when the host was renamed since."
const OLDER_PLACE = "s3:https://s3.eu-central-1.amazonaws.com/acme-backups/darkpanel/old-name"

function SetupState({ location }: { location: string }) {
  const kits: [frame: string, id: string, wrong: { password?: string; location?: string }][] = [
    [
      "UX-3 the controller holds no password that opens it, and the pasted one is wrong",
      "adopt",
      { password: "The password does not open the repository named web-1 at the destination. If the recovery kit names another location, enter that too." },
    ],
    ["UX-3 the host had another name when the repository was made", "adopt-place", { location: "There is no repository named web-1 at the destination. Enter the location from the recovery kit." }],
  ]
  return (
    <State id="m12-bk-setup" heading="UI-2 Backups: repository setup">
      <Frames>
        <Frame label="UX-3 new repository">
          <DialogFrame title="Set up a repository on web-1">
            <Picker label="Destination" value="Offsite S3 (S3)" />
            <div className="flex flex-col gap-1 text-sm">
              <span className="text-muted-foreground">A new repository is created at</span>
              <span className="break-all font-mono text-xs">{location}</span>
            </div>
            <p className="text-sm">Darkpanel makes its password and shows it once, in the recovery kit.</p>
            <p className="text-xs text-muted-foreground">If Darkpanel holds the password of an earlier one, its place and password are used.</p>
            <Button variant="link" className="h-auto justify-start self-start p-0">
              Use an existing repository with its recovery kit
            </Button>
            <Actions>
              <Button variant="outline">Cancel</Button>
              <Button>Review change</Button>
            </Actions>
          </DialogFrame>
        </Frame>
        <Frame label="UX-3 the host lacks the repository whose password the controller holds">
          <DialogFrame title="Set up a repository on web-1">
            <Picker label="Destination" value="Offsite S3 (S3)" />
            <div className="flex flex-col gap-1 text-sm">
              <p>Darkpanel holds the password of the repository this host had here.</p>
              <p>The setup uses its place and password.</p>
            </div>
            <Actions>
              <Button variant="outline">Cancel</Button>
              <Button>Review change</Button>
            </Actions>
          </DialogFrame>
        </Frame>
        <Frame label="UX-3 a repository is already there, the controller holds its password">
          <DialogFrame title="Set up a repository on web-1">
            <Alert variant="warning">
              <AlertTitle>A repository already exists there</AlertTitle>
              <AlertDescription>
                <span className="block">It is at Offsite S3, under this host's name or the one it had when the repository was made.</span>
                <span className="block">Nothing was changed. Using it brings back its old snapshots.</span>
              </AlertDescription>
            </Alert>
            <Actions>
              <Button variant="outline">Cancel</Button>
              <Button>Use the existing repository</Button>
            </Actions>
          </DialogFrame>
        </Frame>
        {kits.map(([frame, id, wrong]) => (
          <Frame key={id} label={frame}>
            <DialogFrame title="Use the existing repository" description="Darkpanel holds no password that opens it. Paste the one from the recovery kit.">
              <NotedField id={`${id}-pw`} label="Repository password" secret error={wrong.password} />
              <NotedField id={`${id}-at`} label="Location (optional)" note={ELSEWHERE} error={wrong.location} />
              <StepUpNote what="Using a pasted password" />
              <Actions>
                <Button variant="outline">Cancel</Button>
                <Button>Use the existing repository</Button>
              </Actions>
            </DialogFrame>
          </Frame>
        ))}
        <Frame label="UX-1 an admin of this host who is no fleet admin">
          <EmptyState title="No repository on this host" description="Ask a fleet admin to set up a repository." />
        </Frame>
      </Frames>
    </State>
  )
}

// AgainState is a repository the controller knows only from its host.
function AgainState({ repo }: { repo: fx.M12Repo }) {
  const [s3] = fx.destinationsRestored
  const both = "Darkpanel then holds its password and sends this host new credentials. The plans stay."
  const forms: [frame: string, id: string, description: string, refused?: string][] = [
    ["UX-3 the controller holds no password", "again", both],
    ["UX-3 the controller holds the password", "again-held", "Darkpanel then sends this host new credentials. The plans stay."],
    ["UX-3 the host has it under another name than the controller looks for", "again-place", both, fx.locationRefusal],
  ]
  return (
    <State id="m12-bk-again" heading="UI-2 Backups: repository to set up again">
      <Frames>
        <Frame label="UX-1 the card, for a fleet admin only">
          <RepoCard repo={repo} states={["Password not held by Darkpanel", "No new credentials"]} />
        </Frame>
        <Frame label="UX-1 the card of a repository that lies elsewhere">
          <RepoCard
            repo={{ ...repo, location: "s3:https://s3.eu-central-1.amazonaws.com/acme-new/darkpanel/app-2" }}
            states={["Not where Darkpanel expects it", "Password not held by Darkpanel", "No new credentials"]}
            expected={s3!.location}
          />
        </Frame>
        <Frame label="UX-1 the card of a repository that is not the one an admin set up">
          <RepoCard repo={{ ...repo, location: OLDER_PLACE }} states={["Under another name", "No new credentials"]} />
        </Frame>
        {forms.map(([frame, id, description, refused]) => (
          <Frame key={id} label={frame}>
            <DialogFrame title="Set up the repository on web-1 again" description={description}>
              <p className="text-sm">Do this only for a host you trust: with the credentials it can delete every backup at Offsite S3.</p>
              <NotedField id={`${id}-pw`} label="Repository password" secret value={refused === undefined ? "" : "pasted"} note="It is in the recovery kit. Reveal recovery kit shows it while the host is online." />
              <NotedField id={`${id}-at`} label="Location (optional)" note={ELSEWHERE} error={refused} />
              <StepUpNote what="Using a pasted password" />
              <Actions>
                <Button variant="outline">Cancel</Button>
                <Button>Set up again</Button>
              </Actions>
            </DialogFrame>
          </Frame>
        ))}
        <Frame label="UX-3 Forget, the controller holds no password">
          <DialogFrame title="Forget Offsite S3" description="backups.repo.forget/v1 on the host">
            <Warning>Save the recovery kit first: Darkpanel does not hold the password, and forgetting deletes the host's copy. The data at the destination stays.</Warning>
            <Phrase id="again-forget-phrase" phrase="web-1" value="" />
            <Actions>
              <Button disabled>Apply</Button>
            </Actions>
          </DialogFrame>
        </Frame>
      </Frames>
    </State>
  )
}

function PlanForm({ kind }: { kind: "default" | "invalid" | "fewer" }) {
  const p = fx.plansDefault[0]!
  const invalid = kind === "invalid"
  const keep: typeof p.retention = kind === "fewer" ? { ...p.retention, daily: 3 } : p.retention
  return (
    <DialogFrame title={kind === "fewer" ? `Edit ${p.slug}` : "Add a backup plan on web-1"}>
      <Field id={`p-name-${kind}`} label="Name" value={p.slug} mono />
      <div className="flex flex-col gap-2">
        <Label htmlFor={`p-paths-${kind}`}>Paths</Label>
        <Textarea id={`p-paths-${kind}`} readOnly rows={2} className="font-mono text-xs" value={(p.sources.paths ?? []).join("\n")} />
      </div>
      <div className="flex flex-col gap-2">
        <span className="text-sm font-medium">Volumes</span>
        <div className="flex flex-col gap-2 rounded-md border border-border p-3">
          <div className="flex items-center justify-between gap-2">
            <span className="font-mono text-xs">shop_uploads</span>
            <div className="flex items-center gap-2">
              <Switch id={`p-stop-${kind}`} checked aria-describedby={`p-stop-note-${kind}`} />
              <Label htmlFor={`p-stop-${kind}`}>Stop containers while reading</Label>
            </div>
          </div>
          <p id={`p-stop-note-${kind}`} className="text-xs text-muted-foreground">
            Stops shop-web-1 and shop-worker-1 for the read, then starts them again. The review says when that is not possible.
          </p>
        </div>
      </div>
      <div className="flex flex-col gap-2">
        <span className="text-sm font-medium">Database instances</span>
        <div className="flex flex-col gap-2">
          {fx.instancesDefault.instances.map((i, n) => (
            <div key={i.name} className="flex items-center gap-2">
              <Checkbox id={`p-inst-${i.name}-${kind}`} checked={n === 0} />
              <Label htmlFor={`p-inst-${i.name}-${kind}`}>{`${i.name}, every database`}</Label>
            </div>
          ))}
        </div>
      </div>
      <Field id={`p-excl-${kind}`} label="Excludes" value={p.excludes.join(", ")} mono />
      <div className="flex flex-col gap-2">
        <Label htmlFor={`p-sched-${kind}`}>Schedule</Label>
        {invalid ? (
          <>
            <Input id={`p-sched-${kind}`} readOnly value="*-*-* 25:30" className="font-mono" aria-invalid aria-describedby="p-sched-error" />
            <FieldError id="p-sched-error">systemd cannot read this schedule: hour 25 is out of range</FieldError>
          </>
        ) : (
          <>
            <Input id={`p-sched-${kind}`} readOnly value={p.schedule} className="font-mono" aria-describedby={`p-sched-next-${kind}`} />
            <p id={`p-sched-next-${kind}`} className="text-xs text-muted-foreground">
              {`Next runs: ${fx.scheduleNext.next.map(at).join(", ")}`}
            </p>
          </>
        )}
      </div>
      <div className="flex flex-col gap-2">
        <span className="text-sm font-medium">Keep</span>
        <div className="grid grid-cols-3 gap-3">
          {(["last", "hourly", "daily", "weekly", "monthly", "yearly"] as const).map((k) => (
            <div key={k} className="flex flex-col gap-1">
              <Label htmlFor={`p-keep-${k}-${kind}`}>{k[0]!.toUpperCase() + k.slice(1)}</Label>
              <Input id={`p-keep-${k}-${kind}`} readOnly value={String(keep[k] ?? 0)} />
            </div>
          ))}
        </div>
        <p className="text-xs text-muted-foreground">
          A run removes only snapshots this plan took of the same sources.
          {" Others stay until you remove them."}
        </p>
        {kind === "fewer" && (
          <Alert variant="warning">
            <AlertDescription>The next run removes what this no longer keeps. An undo does not bring it back.</AlertDescription>
          </Alert>
        )}
      </div>
      <Field id={`p-timeout-${kind}`} label="Timeout (minutes)" value={String(p.timeoutSeconds / 60)} />
      <Actions>
        <Button variant="outline">Cancel</Button>
        <Button disabled={invalid}>Review change</Button>
      </Actions>
    </DialogFrame>
  )
}

function BackupsBoard() {
  const repo = fx.reposDefault[0]!
  const failed = fx.runsDefault.filter((r) => r.plan === "databases")
  return (
    <>
      <State id="m12-bk-norepo" heading="UI-2 Backups: no repository">
        <EmptyState title="No repository on this host" description="A repository holds this host's snapshots at a backup destination." action={<Button>Set up a repository</Button>} />
      </State>
      <SetupState location={repo.location!} />
      <AgainState repo={repo} />
      <State id="m12-bk-kit" heading="UI-2 Backups: recovery kit">
        <Frames>
          <Frame label="UX-3 shown once after setup">
            <KitDialog kit={fx.recoveryKit} />
          </Frame>
          <Frame label="UX-3 existing repository, the password Darkpanel held">
            <KitDialog kit={fx.recoveryKitUnchanged} />
          </Frame>
          <Frame label="UX-3 the kit was taken before">
            <DialogFrame title="Recovery kit of web-1">
              <p className="text-sm">This kit was already shown. Reveal shows it again.</p>
              <StepUpNote what="Reveal" />
              <Actions>
                <Button variant="outline">Close</Button>
                <Button>Reveal</Button>
              </Actions>
            </DialogFrame>
          </Frame>
        </Frames>
      </State>
      <State id="m12-bk-noplans" heading="UI-2 Backups: no plans">
        <RepoCard repo={repo} />
        <EmptyState title="No backup plans yet" description="A plan backs up paths, volumes and databases on a schedule." action={<Button>Add plan</Button>} />
      </State>
      <State id="m12-bk-default" heading="UI-2 Backups: default">
        <RepoCard repo={repo} />
        <SectionTitle title="Plans" action={<Button>Add plan</Button>} />
        <PlansTable plans={fx.plansDefault} />
        <SectionTitle title="Snapshots" />
        <SnapshotsTable snapshots={fx.snapshotsDefault} />
        <Frames>
          <Frame label="UX-1 viewer: location and actions hidden">
            <Card>
              <CardHeader>
                <CardTitle>Repository</CardTitle>
                <CardDescription>Offsite S3 (S3)</CardDescription>
              </CardHeader>
              <CardContent className="text-sm">{`${formatBytes(repo.size)}, ${repo.snapshots} snapshots`}</CardContent>
            </Card>
          </Frame>
        </Frames>
      </State>
      <State id="m12-bk-running" heading="UI-2 Backups: running">
        <PlansTable plans={fx.plansRunning} />
        <Frames>
          <Frame label="UX-4 Run now">
            <ToastFrame text="Started" />
          </Frame>
        </Frames>
      </State>
      <State id="m12-bk-failed" heading="UI-2 Backups: failed run">
        <SectionTitle title="Runs of databases" />
        <RunsList runs={failed} />
      </State>
      <State id="m12-bk-browser" heading="UI-2 Backups: snapshot browser">
        <p className="text-sm text-muted-foreground">Snapshot a81d33e0, nightly-files, 2026-12-12 02:40</p>
        <nav aria-label="Path" className="flex flex-wrap items-center gap-1 font-mono text-sm">
          {["/", "srv", "www", "shop"].map((seg, i, all) => (
            <span key={seg} className="flex items-center gap-1">
              {i > 0 && <ChevronRight aria-hidden="true" className="size-3.5 text-muted-foreground" />}
              {i === all.length - 1 ? (
                <span aria-current="page">{seg}</span>
              ) : (
                <Button size="sm" variant="ghost">
                  {seg}
                </Button>
              )}
            </span>
          ))}
        </nav>
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead>Type</TableHead>
              <TableHead>Size</TableHead>
              <TableHead>Modified</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {fx.snapshotLs.entries.map((e) => (
              <TableRow key={e.name}>
                <TableCell className="font-mono text-xs">{e.type === "dir" ? `${e.name}/` : e.name}</TableCell>
                <TableCell>{e.type === "dir" ? "Folder" : e.type === "symlink" ? "Link" : "File"}</TableCell>
                <TableCell>{e.type === "file" ? formatBytes(e.size) : "—"}</TableCell>
                <TableCell>{at(e.mtime)}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
        <Actions>
          <Button variant="outline">Restore this folder</Button>
        </Actions>
      </State>
      <State id="m12-bk-shared" heading="UI-2 Backups: snapshots of two hosts">
        <SectionTitle title="Snapshots" />
        <SnapshotsTable snapshots={fx.snapshotsShared} />
        <p className="text-sm text-muted-foreground">Other host: another one uses this repository, or this host was enrolled anew since.</p>
      </State>
      <State id="m12-bk-incomplete" heading="UI-2 Backups: incomplete snapshots">
        <SectionTitle title="Snapshots" />
        <SnapshotsTable snapshots={fx.snapshotsIncomplete} />
        <p className="text-sm text-muted-foreground">Incomplete: restic could not read every file, or a container used the volume meanwhile.</p>
      </State>
      <State id="m12-bk-unconfirmed" heading="UI-2 Backups: unconfirmed database snapshots">
        <SectionTitle title="Snapshots" />
        <SnapshotsTable snapshots={fx.snapshotsRebuilt} />
        <p className="text-sm text-muted-foreground">This host has no record of these dumps, so nothing tells whether they finished.</p>
      </State>
      <State id="m12-bk-copies" heading="UI-2 Backups: restored copies">
        <SectionTitle title="Restored copies" />
        <RestoredCopies restores={fx.restoresDefault} />
        <DialogFrame title="Delete the restored copy" description="The copy's folder is deleted. The snapshot stays in the repository.">
          <p className="break-all font-mono text-xs">{fx.restoreCopyResult.path}</p>
          <Phrase id="rc-phrase" phrase={fx.restoreCopyResult.id} value="" />
          <Actions>
            <Button variant="outline">Cancel</Button>
            <Button variant="destructive" disabled>
              Delete copy
            </Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-bk-loading" heading="UI-2 Backups: loading and error">
        <Frames>
          <Frame label="UX-10 every table while it loads">
            <SectionTitle title="Plans" />
            <div role="status" aria-label="Loading the plans" className="flex flex-col gap-2">
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
              <Skeleton className="h-10 w-full" />
            </div>
          </Frame>
          <Frame label="UX-10 every table that could not be read">
            <SectionTitle title="Plans" />
            <Alert variant="destructive">
              <AlertDescription className="flex flex-col items-start gap-2">
                <span>Couldn't load the backup plans: the host did not answer in time</span>
                <Button size="sm" variant="outline">
                  Retry
                </Button>
              </AlertDescription>
            </Alert>
          </Frame>
        </Frames>
      </State>
      <State id="m12-bk-worst" heading="UI-2 Backups: worst case">
        <PlansTable plans={fx.plansWorst.slice(0, SAMPLE)} total={fx.plansWorst.length} />
        <SnapshotsTable snapshots={fx.snapshotsWorst.slice(0, SAMPLE)} total={fx.snapshotsWorst.length} />
        <RestoredCopies restores={fx.restoresWorst.slice(0, SAMPLE)} total={fx.restoresWorst.length} />
      </State>
      <State id="m12-plan-form" heading="UI-3 Plan form: default">
        <PlanForm kind="default" />
      </State>
      <State id="m12-plan-invalid" heading="UI-3 Plan form: invalid schedule">
        <PlanForm kind="invalid" />
      </State>
      <State id="m12-plan-fewer" heading="UI-3 Plan form: fewer snapshots kept">
        <PlanForm kind="fewer" />
      </State>
    </>
  )
}

// ---- UI-4 Restore dialog

function SnapshotSummary({ s }: { s: fx.M12Snapshot }) {
  return (
    <dl className="grid grid-cols-2 gap-x-4 gap-y-1 rounded-md border border-border p-3 text-sm">
      <dt className="text-muted-foreground">Snapshot</dt>
      <dd className="font-mono text-xs">{s.id.slice(0, 8)}</dd>
      <dt className="text-muted-foreground">Taken</dt>
      <dd>{at(s.time)}</dd>
      <dt className="text-muted-foreground">Source</dt>
      <dd className="font-mono text-xs">{`${KIND_TEXT[s.kind]} ${sourceName(s)}`}</dd>
      <dt className="text-muted-foreground">Size</dt>
      <dd>{formatBytes(s.size)}</dd>
    </dl>
  )
}

function ModeChoice({ inplace, newDatabase = false }: { inplace: boolean; newDatabase?: boolean }) {
  const options: [string, string, boolean][] = [
    ["Restore a copy", "Files go to a new folder; nothing on the host changes.", !inplace],
    newDatabase
      ? ["Restore into a new database", "Creates a database and loads the dump; no other one changes.", inplace]
      : ["Restore in place", "Overwrites the originals after a pre-restore snapshot.", inplace],
  ]
  return (
    <div role="radiogroup" aria-label="Mode" className="grid grid-cols-1 gap-2 sm:grid-cols-2">
      {options.map(([label, note, checked]) => (
        <button
          key={label}
          type="button"
          role="radio"
          aria-checked={checked}
          aria-label={label}
          className={`flex flex-col items-start gap-1 rounded-md border p-3 text-left text-sm ${checked ? "border-primary bg-accent" : "border-border"}`}
        >
          <span className="font-medium">{label}</span>
          <span className="text-xs text-muted-foreground">{note}</span>
        </button>
      ))}
    </div>
  )
}

const nothing = () => undefined

const needsOf = (refusal: { errors: { message: string }[] }): Needs => ({ objects: refusal.errors.map((e) => e.message), times: 1 })

function Overwritten({ s }: { s: fx.M12Snapshot }) {
  const [instance, database] = s.source.split("/")
  return (
    <Alert variant="warning">
      <AlertTitle className="wrap-anywhere">{`Database ${database} on ${instance} is overwritten`}</AlertTitle>
      <AlertDescription>
        <span className="block">Tables in the dump lose what was added to them since, such as indexes and triggers.</span>
        <span className="block">Tables and other objects that are not in the dump stay.</span>
        <span className="block">The review names partitions that do not.</span>
        <span className="block">Darkpanel first dumps the current database into a pre-restore snapshot.</span>
        <span className="block">It cannot be undone: that snapshot is the way back.</span>
      </AlertDescription>
    </Alert>
  )
}

// DatabaseForm draws the form for a dump, which goes into a new database when
// that has a name; children stand above its buttons.
function DatabaseForm({ s, id, newName = "", busy = false, children }: { s: fx.M12Snapshot; id: string; newName?: string; busy?: boolean; children: ReactNode }) {
  return (
    <DialogFrame title="Restore a snapshot">
      <SnapshotSummary s={s} />
      <ModeChoice inplace />
      <Field id={id} label="New database name (optional)" value={newName} mono />
      {newName === "" && <Overwritten s={s} />}
      <StepUpNote what={newName === "" ? "Restoring in place" : "Restoring into a new database"} />
      {children}
      <Actions>
        <Button variant="outline">Cancel</Button>
        <BusyButton busy={busy}>Review change</BusyButton>
      </Actions>
    </DialogFrame>
  )
}

function Refused({ children }: { children: string }) {
  return (
    <Alert variant="destructive">
      <AlertDescription className="wrap-anywhere">{children}</AlertDescription>
    </Alert>
  )
}

function Review({ title, lines, id }: { title: string; lines: DiffLine[]; id: string }) {
  return (
    <DialogFrame title={title} description="backups.restore.inplace/v1">
      <Planned lines={lines.map((l) => [l.op, l.text])} />
      <Phrase id={id} phrase="databases" value="" />
      <Actions>
        <Button disabled>Apply</Button>
      </Actions>
    </DialogFrame>
  )
}

function Failed({ s, title = "The restore failed", of }: { s: fx.M12Snapshot; title?: string; of: { message: string } }) {
  return (
    <DialogFrame title="Restore a snapshot">
      <SnapshotSummary s={s} />
      <Alert variant="destructive">
        <AlertTitle>{title}</AlertTitle>
        <AlertDescription className="wrap-anywhere">{of.message}</AlertDescription>
      </Alert>
      <Actions>
        <Button variant="outline">Close</Button>
      </Actions>
    </DialogFrame>
  )
}

function RestoreBoard() {
  const files = fx.snapshotsDefault[0]!
  const db = fx.snapshotsDefault[2]!
  return (
    <>
      <State id="m12-rs-copy" heading="UI-4 Restore: copy">
        <DialogFrame title="Restore a snapshot">
          <SnapshotSummary s={files} />
          <ModeChoice inplace={false} />
          <Field id="rs-copy-paths" label="Paths to restore" value="/srv/www/shop/config" mono>
            <p className="text-xs text-muted-foreground">Leave empty for the whole snapshot.</p>
          </Field>
          <p className="text-sm">The copy goes to a new folder under /var/lib/darkpanel-data/restores.</p>
          <Actions>
            <Button variant="outline">Cancel</Button>
            <Button>Review change</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-rs-files" heading="UI-4 Restore: in place files">
        <DialogFrame title="Restore a snapshot">
          <SnapshotSummary s={files} />
          <ModeChoice inplace />
          <Field id="rs-in-paths" label="Paths to restore" value="/srv/www/shop/config" mono />
          <Alert variant="warning">
            <AlertTitle>These files are overwritten</AlertTitle>
            <AlertDescription>
              <span className="block font-mono text-xs">/srv/www/shop/config</span>
              <span className="block">Containers that use them keep running; the review names those that can write there.</span>
              <span className="block">Darkpanel first takes a pre-restore snapshot that holds the files replaced.</span>
              <span className="block">It cannot be undone: that snapshot is the way back.</span>
            </AlertDescription>
          </Alert>
          <div className="flex flex-col gap-2">
            <Label htmlFor="rs-in-phrase">Type nightly-files to confirm</Label>
            <Input id="rs-in-phrase" readOnly value="nightly-files" className="font-mono" />
          </div>
          <StepUpNote what="Restoring in place" />
          <Actions>
            <Button variant="outline">Cancel</Button>
            <Button variant="destructive">Restore in place</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-rs-db" heading="UI-4 Restore: in place database">
        <DialogFrame title="Restore a snapshot">
          <SnapshotSummary s={db} />
          <ModeChoice inplace />
          <Field id="rs-db-new" label="New database name (optional)" mono>
            <p className="text-xs text-muted-foreground">With a name, the dump goes into a new database and shop stays as it is.</p>
          </Field>
          <Overwritten s={db} />
          <div className="flex flex-col gap-2">
            <Label htmlFor="rs-db-phrase">Type databases to confirm</Label>
            <Input id="rs-db-phrase" readOnly value="databa" className="font-mono" />
          </div>
          <StepUpNote what="Restoring in place" />
          <Actions>
            <Button variant="outline">Cancel</Button>
            <Button variant="destructive" disabled>
              Restore in place
            </Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-rs-incomplete" heading="UI-4 Restore: incomplete volume">
        <DialogFrame title="Restore a snapshot">
          <SnapshotSummary s={fx.snapshotsIncomplete[1]!} />
          <Alert variant="warning">
            <AlertTitle>Incomplete snapshot</AlertTitle>
            <AlertDescription>It lacks files that restic could not read, or a container used the volume meanwhile. An older one may be whole.</AlertDescription>
          </Alert>
          <ModeChoice inplace />
          <Alert variant="warning">
            <AlertTitle>Volume shop_uploads is replaced</AlertTitle>
            <AlertDescription>
              <span className="block">Files the snapshot does not hold are deleted, also those restic could not read.</span>
              <span className="block">Containers that use the volume stop meanwhile.</span>
              <span className="block">Darkpanel first takes a pre-restore snapshot of the volume.</span>
              <span className="block">It cannot be undone: that snapshot is the way back.</span>
            </AlertDescription>
          </Alert>
          <StepUpNote what="Restoring in place" />
          <Actions>
            <Button variant="outline">Cancel</Button>
            <Button>Review change</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-rs-unconfirmed" heading="UI-4 Restore: unconfirmed database">
        <DialogFrame title="Restore a snapshot">
          <SnapshotSummary s={fx.snapshotsRebuilt[1]!} />
          <Alert variant="warning">
            <AlertTitle>Not confirmed complete</AlertTitle>
            <AlertDescription>
              <span className="block">This host has no record that the dump finished, so it never replaces an existing database.</span>
              <span className="block">If it was cut short, the new database lacks data.</span>
              <span className="block">PostgreSQL's restore then says so, MySQL's may not.</span>
            </AlertDescription>
          </Alert>
          <ModeChoice inplace newDatabase />
          <div className="flex flex-col gap-2">
            <Label htmlFor="rs-un-new">New database name</Label>
            <Input id="rs-un-new" readOnly value="shop" className="font-mono text-xs" aria-invalid aria-describedby="rs-un-error" />
            <FieldError id="rs-un-error">Instance shop-db already has a database shop</FieldError>
          </div>
          <Phrase id="rs-un-phrase" phrase="databases" value="databases" />
          <StepUpNote what="Restoring into a new database" />
          <Actions>
            <Button variant="outline">Cancel</Button>
            <Button disabled>Restore into a new database</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-rs-reading" heading="UI-4 Restore: reading the snapshot">
        <DatabaseForm s={db} id="rs-reading" busy>
          <p role="status" className="text-sm">
            Reading the snapshot. This can take a minute or two.
          </p>
        </DatabaseForm>
      </State>
      <State id="m12-rs-superuser" heading="UI-4 Restore: superuser rights">
        <Frames>
          <Frame label="refused, the box is empty">
            <DatabaseForm s={db} id="rs-su-refused">
              <SuperuserChoice instance="shop-db" needs={needsOf(fx.restoreRefusals.superuser)} checked={false} onChange={nothing} />
            </DatabaseForm>
          </Frame>
          <Frame label="the box is ticked, for a new database">
            <DatabaseForm s={db} id="rs-su-ticked" newName="shop_copy">
              <SuperuserChoice instance="shop-db" needs={needsOf(fx.restoreRefusals.superuser)} checked onChange={nothing} />
            </DatabaseForm>
          </Frame>
          <Frame label="opened again after a load that failed">
            <DatabaseForm s={db} id="rs-su-before">
              <SuperuserChoice instance="shop-db" needs={null} before={fx.restoreFailures.superuser.superuserNeeded} checked={false} onChange={nothing} />
            </DatabaseForm>
          </Frame>
          <Frame label="worst case">
            <DatabaseForm s={fx.snapshotsWorst[2]!} id="rs-su-worst">
              <SuperuserChoice instance="shop-db" needs={needsOf(fx.restoreRefusals.superuserWorst)} checked={false} onChange={nothing} />
            </DatabaseForm>
          </Frame>
        </Frames>
      </State>
      <State id="m12-rs-load-refused" heading="UI-4 Restore: dump refused">
        <Frames>
          <Frame label="users are missing">
            <DatabaseForm s={db} id="rs-no-users">
              <Refused>{fx.restoreRefusals.users.detail}</Refused>
            </DatabaseForm>
          </Frame>
          <Frame label="a dump of a newer release">
            <DatabaseForm s={db} id="rs-newer">
              <Refused>{fx.restoreRefusals.newerRelease.detail}</Refused>
            </DatabaseForm>
          </Frame>
        </Frames>
      </State>
      <State id="m12-rs-owners" heading="UI-4 Restore: review of a database">
        <Frames>
          <Frame label="in place, partitions go">
            <Review title="Restore in place" lines={fx.restorePlans.inPlace} id="rs-plan-in" />
          </Frame>
          <Frame label="into a new database">
            <Review title="Restore into a new database" lines={fx.restorePlans.newDatabase} id="rs-plan-new" />
          </Frame>
          <Frame label="with superuser rights">
            <Review title="Restore in place" lines={fx.restorePlans.superuser} id="rs-plan-su" />
          </Frame>
          <Frame label="worst case">
            <Review title="Restore in place" lines={fx.restorePlans.worst} id="rs-plan-worst" />
          </Frame>
        </Frames>
      </State>
      <State id="m12-rs-load-failed" heading="UI-4 Restore: failed load">
        <Frames>
          <Frame label="superuser rights are missing">
            <Failed s={db} title="This dump needs superuser rights" of={fx.restoreFailures.superuser} />
          </Frame>
          <Frame label="a statement failed, in place">
            <Failed s={db} of={fx.restoreFailures.asItWas} />
          </Frame>
          <Frame label="a new database lacks two statements">
            <Failed s={db} of={fx.restoreFailures.newDatabase} />
          </Frame>
          <Frame label="an application held the load up">
            <Failed s={db} of={fx.restoreFailures.heldUp} />
          </Frame>
          <Frame label="the restore was cut off">
            <Failed s={db} of={fx.restoreFailures.cutOff} />
          </Frame>
          <Frame label="the disk had too little room left">
            <Failed s={db} title="Not enough space" of={fx.restoreFailures.noRoom} />
          </Frame>
          <Frame label="a user gained rights meanwhile">
            <Failed s={db} of={fx.restoreFailures.gained} />
          </Frame>
          <Frame label="worst case">
            <Failed s={fx.snapshotsWorst[2]!} of={fx.restoreFailures.worst} />
          </Frame>
        </Frames>
      </State>
      <State id="m12-rs-nospace" heading="UI-4 Restore: no space">
        <DialogFrame title="Restore a snapshot">
          <SnapshotSummary s={files} />
          <Alert variant="destructive">
            <AlertTitle>Not enough space</AlertTitle>
            <AlertDescription>{fx.restoreNoSpace.detail}</AlertDescription>
          </Alert>
          <Actions>
            <Button variant="outline">Close</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-rs-running" heading="UI-4 Restore: running">
        <DialogFrame title="Restoring a copy">
          <StatusPill status="info" label="Restoring: 3 min so far" icon={RotateCw} live />
          <p className="text-sm">You can close this dialog. The restore goes on; while this page is open, a message tells how it ends.</p>
          <Actions>
            <Button variant="outline">Close</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-rs-finished" heading="UI-4 Restore: finished">
        <Frames>
          <Frame label="UX-5 copy">
            <DialogFrame title="Restored a copy">
              <div>
                <StatusPill status="ok" label="Restored" />
              </div>
              <p className="text-sm">{`${formatBytes(fx.restoreCopyResult.size)} restored to:`}</p>
              <p className="break-all font-mono text-xs">{fx.restoreCopyResult.path}</p>
              <Actions>
                <Button>Done</Button>
              </Actions>
            </DialogFrame>
          </Frame>
          <Frame label="UX-5 in place">
            <DialogFrame title="Restored in place">
              <div>
                <StatusPill status="ok" label="Restored" />
              </div>
              <p className="text-sm">{`Pre-restore snapshot ${fx.restoreInplaceResult.preRestoreSnapshot.slice(0, 8)} holds the replaced files.`}</p>
              <Actions>
                <Button>Done</Button>
              </Actions>
            </DialogFrame>
          </Frame>
          <Frame label="UX-5 into a new database">
            <DialogFrame title="Restored into a new database">
              <div>
                <StatusPill status="ok" label="Restored" />
              </div>
              <p className="text-sm">The dump was loaded into:</p>
              <p className="break-all font-mono text-xs">{fx.restoreNewDatabaseResult.targets[0]}</p>
              <p className="text-sm">Check who can open it in the Databases tab.</p>
              <Actions>
                <Button>Done</Button>
              </Actions>
            </DialogFrame>
          </Frame>
          <Frame label="views without rows">
            <DialogFrame title="Restored in place">
              <div>
                <StatusPill status="ok" label="Restored" />
              </div>
              <p className="text-sm">{`Pre-restore snapshot ${fx.restoreEmptyViewsResult.preRestoreSnapshot.slice(0, 8)} holds the database as it was.`}</p>
              <Alert variant="warning">
                <AlertDescription>
                  <span className="block">{`These materialized views are empty, because their query failed: ${fx.restoreEmptyViewsResult.viewsNotFilled.join(", ")}.`}</span>
                  <span className="block">Their owner may lack a right on a table they read.</span>
                </AlertDescription>
              </Alert>
              <Actions>
                <Button>Done</Button>
              </Actions>
            </DialogFrame>
          </Frame>
        </Frames>
      </State>
    </>
  )
}

// ---- UI-5 Databases

const ENGINE: Record<string, string> = { postgres: "PostgreSQL", mysql: "MySQL" }

function stateStatus(i: fx.M12Instance): [Status, string] {
  if (i.state === "running") return ["ok", "Running"]
  if (i.state === "missing") return ["error", "No container"]
  return ["off", i.state[0]!.toUpperCase() + i.state.slice(1)]
}

const HEALTH: Record<string, [Status, string]> = {
  healthy: ["ok", "Healthy"],
  starting: ["info", "Starting"],
  unhealthy: ["error", "Unhealthy"],
}

function InstancesTable({ instances }: { instances: fx.M12Instance[] }) {
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>Name</TableHead>
          <TableHead>Engine</TableHead>
          <TableHead>State</TableHead>
          <TableHead>Size</TableHead>
          <TableHead>Loopback port</TableHead>
          <TableHead>Last dump</TableHead>
          <TableHead>
            <span className="sr-only">Actions</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {instances.map((i) => {
          const [ss, sl] = stateStatus(i)
          const health = HEALTH[i.health]
          return (
            <TableRow key={i.name}>
              <TableCell className="font-mono text-xs">{i.name}</TableCell>
              <TableCell>{`${ENGINE[i.engine]} ${i.version || i.major}`}</TableCell>
              <TableCell>
                <div className="flex flex-wrap gap-1">
                  <StatusPill status={ss} label={sl} />
                  {health !== undefined && <StatusPill status={health[0]} label={health[1]} />}
                </div>
              </TableCell>
              <TableCell>{i.dataBytes === null ? <span title={i.dataBytesNote}>Unknown</span> : formatBytes(i.dataBytes)}</TableCell>
              <TableCell className="font-mono text-xs">{i.loopbackPort === undefined ? "Not published" : `127.0.0.1:${i.loopbackPort}`}</TableCell>
              <TableCell>{ago(i.lastDump)}</TableCell>
              <TableCell>
                <RowMenu name={i.name} />
              </TableCell>
            </TableRow>
          )
        })}
      </TableBody>
    </Table>
  )
}

function KeptVolumes() {
  return (
    <>
      <SectionTitle title="Kept data volumes" />
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Volume</TableHead>
            <TableHead>Instance it blocks</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {fx.instancesDefault.keptVolumes.map((v) => (
            <TableRow key={v.name}>
              <TableCell className="font-mono text-xs">{v.name}</TableCell>
              <TableCell className="font-mono text-xs">{v.instance}</TableCell>
              <TableCell className="text-right">
                <Button size="sm" variant="outline">
                  Delete
                </Button>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </>
  )
}

function DatabasesBoard() {
  const d = fx.instanceDetailMarked
  return (
    <>
      <State id="m12-db-docker" heading="UI-5 Databases: Docker missing">
        <EmptyState title="Install Docker to use databases" description="Database instances run as containers on this host." />
      </State>
      <State id="m12-db-empty" heading="UI-5 Databases: empty">
        <EmptyState title="No database instances yet" description="An instance is a PostgreSQL or MySQL container Darkpanel manages." action={<Button>Add database instance</Button>} />
      </State>
      <State id="m12-db-default" heading="UI-5 Databases: default">
        <Actions>
          <Button>Add database instance</Button>
        </Actions>
        <InstancesTable instances={fx.instancesDefault.instances} />
        <KeptVolumes />
        <Frames>
          <Frame label="UX-6 add instance form, invalid name and port">
            <DialogFrame title="Add a database instance on web-1">
              <div className="flex flex-col gap-2">
                <Label htmlFor="db-new-name">Name</Label>
                <Input id="db-new-name" readOnly value="Shop_DB" className="font-mono text-xs" aria-invalid aria-describedby="db-new-name-error" />
                <FieldError id="db-new-name-error">Use lower case letters, digits and hyphens</FieldError>
              </div>
              <div className="grid grid-cols-2 gap-3">
                <Picker label="Engine" value="PostgreSQL" />
                <Picker label="Version" value="17" />
              </div>
              <div className="grid grid-cols-2 gap-3">
                <Field id="db-new-db" label="First database" value="shop" mono />
                <Field id="db-new-owner" label="Its owner" value="shop" mono />
              </div>
              <div className="flex flex-col gap-2">
                <Label htmlFor="db-new-port">Loopback port (optional)</Label>
                <Input id="db-new-port" readOnly value="15432" className="font-mono text-xs" aria-invalid aria-describedby="db-new-port-error" />
                <FieldError id="db-new-port-error">shop-db already uses port 15432</FieldError>
              </div>
              <Field id="db-new-mem" label="Memory limit in MiB (optional)" value="1024" />
              <Actions>
                <Button variant="outline">Cancel</Button>
                <Button disabled>Review change</Button>
              </Actions>
            </DialogFrame>
          </Frame>
        </Frames>
      </State>
      <State id="m12-db-unhealthy" heading="UI-5 Databases: unhealthy">
        <InstancesTable instances={fx.instancesUnhealthy} />
      </State>
      <State id="m12-db-sheet" heading="UI-5 Databases: instance sheet">
        <SheetFrame title="shop-db" description="PostgreSQL 17.2, running and healthy">
          <SheetSection title="Connection">
            <dl className="grid grid-cols-[10rem_1fr] gap-y-1 text-sm">
              <dt className="text-muted-foreground">From containers</dt>
              <dd className="font-mono text-xs">{`${d.host}:${d.port}`}</dd>
              <dt className="text-muted-foreground">From the host</dt>
              <dd className="font-mono text-xs">127.0.0.1:15432</dd>
            </dl>
            <div>
              <Button size="sm" variant="outline">
                Reveal superuser password
              </Button>
            </div>
            <StepUpNote what="Reveal" />
          </SheetSection>
          <SheetSection title="Databases">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Name</TableHead>
                  <TableHead>Size</TableHead>
                  <TableHead>
                    <span className="sr-only">Actions</span>
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {d.databases.map((db) => (
                  <TableRow key={db.name}>
                    <TableCell className="font-mono text-xs">{db.name}</TableCell>
                    <TableCell>{formatBytes(db.bytes)}</TableCell>
                    <TableCell className="text-right">
                      <Button size="sm" variant="ghost">
                        Drop
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            <div>
              <Button size="sm" variant="outline">
                Add database
              </Button>
            </div>
          </SheetSection>
          <SheetSection title="Users">
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>Name</TableHead>
                  <TableHead>Access</TableHead>
                  <TableHead>
                    <span className="sr-only">Actions</span>
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {d.users.map((u) => (
                  <TableRow key={u.name}>
                    <TableCell className="h-auto py-1">
                      <div className="flex flex-col items-start gap-1">
                        <span className="font-mono text-xs">
                          <Truncated text={u.name} width="18ch" />
                        </span>
                        {u.role !== undefined && <StatusPill status={ROLE_STATUS[u.role]![0]} label={ROLE_STATUS[u.role]![1]} />}
                      </div>
                    </TableCell>
                    <TableCell>{u.grants.map((g) => `${g.database} (${g.access})`).join(", ")}</TableCell>
                    <TableCell>
                      {u.role === undefined && (
                        <div className="flex justify-end gap-1">
                          <Button size="sm" variant="ghost">
                            Reset password
                          </Button>
                          <Button size="sm" variant="ghost">
                            Drop
                          </Button>
                        </div>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
            <div>
              <Button size="sm" variant="outline">
                Add user
              </Button>
            </div>
          </SheetSection>
        </SheetFrame>
      </State>
      <State id="m12-db-once" heading="UI-5 Databases: password shown once">
        <DialogFrame title="Password for shop on shop-db" description="This is the only time Darkpanel shows this password. Copy it now.">
          <CopyField id="db-once-pw" label="Password" value={fx.instanceCreated.password} />
          <CopyField id="db-once-conn" label="Connection string" value={fx.instanceCreated.connectionString} />
          <Actions>
            <Button>Done</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-db-shown" heading="UI-5 Databases: password already shown">
        <DialogFrame title="Password for shop on shop-db">
          <p className="text-sm">This password was already shown. Reset the password to get a new one.</p>
          <Actions>
            <Button variant="outline">Close</Button>
            <Button>Reset password</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-db-stopped" heading="UI-5 Databases: stopped instance sheet">
        <SheetFrame title="analytics" description="MySQL 8.4.3, stopped">
          <div className="flex flex-wrap gap-2">
            <Button>Start</Button>
            <Button variant="outline">Remove</Button>
          </div>
          <SheetSection title="Connection">
            <dl className="grid grid-cols-[10rem_1fr] gap-y-1 text-sm">
              <dt className="text-muted-foreground">From containers</dt>
              <dd className="font-mono text-xs">darkpanel-db-analytics:3306</dd>
              <dt className="text-muted-foreground">From the host</dt>
              <dd>Not published</dd>
            </dl>
          </SheetSection>
          <SheetSection title="Databases and users">
            <p className="text-sm text-muted-foreground">The instance is not running. Start it to see its databases and users.</p>
          </SheetSection>
        </SheetFrame>
      </State>
      <State id="m12-db-auto" heading="UI-5 Databases: auto-update window">
        <DialogFrame title="Automatic updates for shop-db" description="Darkpanel updates the image in this daily window, on the host's clock.">
          <div className="grid grid-cols-2 gap-3">
            <Field id="db-auto-start" label="From" value={fx.instancesDefault.instances[0]!.update.autoUpdateStart} mono />
            <Field id="db-auto-end" label="To" value={fx.instancesDefault.instances[0]!.update.autoUpdateEnd} mono />
          </div>
          <Alert variant="warning">
            <AlertTitle>An update restarts the database</AlertTitle>
            <AlertDescription>Its connections drop while the container is replaced.</AlertDescription>
          </Alert>
          <Actions>
            <Button variant="outline">Turn off</Button>
            <Button>Review change</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-db-remove" heading="UI-5 Databases: remove an instance">
        <Frames>
          <Frame label="UX-6 the data volume is kept">
            <DialogFrame title="Remove instance analytics" description="Its container and its superuser password are removed for good.">
              <CheckField id="db-rm-keep" label="Also delete the data volume" note="Left off, the volume stays and can be deleted later." checked={false} />
              <Phrase id="db-rm-keep-phrase" phrase="analytics" value="" />
              <Actions>
                <Button variant="outline">Cancel</Button>
                <Button variant="destructive" disabled>
                  Remove instance
                </Button>
              </Actions>
            </DialogFrame>
          </Frame>
          <Frame label="UX-6 the data volume goes too">
            <DialogFrame title="Remove instance analytics" description="Its container and its superuser password are removed for good.">
              <CheckField id="db-rm-all" label="Also delete the data volume" note="Every database in it is lost." checked />
              <Alert variant="destructive">
                <AlertTitle>The databases cannot be restored</AlertTitle>
                <AlertDescription>No backup run has dumped this instance.</AlertDescription>
              </Alert>
              <Phrase id="db-rm-all-phrase" phrase="analytics" value="analytics" />
              <Actions>
                <Button variant="outline">Cancel</Button>
                <Button variant="destructive">Remove instance and data</Button>
              </Actions>
            </DialogFrame>
          </Frame>
        </Frames>
      </State>
    </>
  )
}

// ---- UI-6 Stacks

function behindText(n: number | null): string {
  if (n === null) return "Unknown"
  if (n === 0) return "Up to date"
  return n >= 50 ? "50+ behind" : `${n} behind`
}

const FETCH: Record<string, [Status, string]> = {
  ok: ["ok", "Fetched"],
  auth_failed: ["error", "Sign-in refused"],
  host_key_mismatch: ["error", "Host key mismatch"],
  timeout: ["warn", "Timed out"],
  unreachable: ["warn", "Unreachable"],
  "": ["off", "Not fetched yet"],
}

// violation reads a refusal's field error: the JSON pointer names the service
// and key, and the message the file.
function violation(e: { path: string; message: string }): { file: string; service: string; key: string } {
  const [section, name, key] = e.path
    .split("/")
    .slice(1)
    .map((part) => part.replace(/~1/g, "/").replace(/~0/g, "~"))
  return section === "services" && key !== undefined ? { file: e.message, service: name!, key } : { file: e.message, service: "—", key: [section, name].filter(Boolean).join(".") }
}

function StacksTable({ stacks, total }: { stacks: fx.M12Stack[]; total?: number }) {
  return (
    <>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Repository</TableHead>
            <TableHead>Branch</TableHead>
            <TableHead>Deployed</TableHead>
            <TableHead>Behind</TableHead>
            <TableHead>Auto-deploy</TableHead>
            <TableHead>Running</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {stacks.map((s) => (
            <TableRow key={s.name}>
              <TableCell>
                <div className="flex flex-wrap items-center gap-1">
                  <span className="font-mono text-xs">
                    <Truncated text={s.name} width="22ch" />
                  </span>
                  {s.trusted && <StatusPill status="warn" label="Trusted with root" />}
                </div>
              </TableCell>
              <TableCell className="font-mono text-xs">
                <Truncated text={s.repository} />
              </TableCell>
              <TableCell className="font-mono text-xs">{s.branch}</TableCell>
              <TableCell className="font-mono text-xs">{s.deployed === "" ? "Not deployed" : short(s.deployed)}</TableCell>
              <TableCell>{s.behind !== null && s.behind > 0 ? <StatusPill status="info" label={behindText(s.behind)} /> : behindText(s.behind)}</TableCell>
              <TableCell>{s.autoDeploy ? "On" : "Off"}</TableCell>
              <TableCell>{s.running === null ? "Unknown" : `${s.running} of ${s.containers}`}</TableCell>
              <TableCell>
                <RowMenu name={s.name} />
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {total !== undefined && <Count shown={stacks.length} total={total} thing="stacks" />}
    </>
  )
}

type StackDetail = typeof fx.stackDetail | typeof fx.stackDetailWorst

function StackSheet({ s }: { s: StackDetail }) {
  const [fs, fl] = FETCH[s.fetchResult]!
  const commits = s.commits.slice(0, SAMPLE)
  return (
    <SheetFrame title={s.name} description={`${s.repository}, branch ${s.branch}`}>
      <div className="flex flex-wrap gap-2">
        <Button>Deploy</Button>
        <Button variant="outline">Check now</Button>
        <Button variant="outline">Update</Button>
        <Button variant="outline">Edit secrets</Button>
        <Button variant="outline">Rotate key</Button>
        <Button variant="outline">Trust</Button>
        <Button variant="outline">Edit</Button>
        <Button variant="outline">Delete</Button>
      </div>
      {s.auto !== null && s.auto.result !== "succeeded" && (
        <Alert variant="warning">
          <AlertTitle>{`Auto-deploy stopped at ${short(s.auto.commit)}`}</AlertTitle>
          <AlertDescription>{`${s.auto.code}: deploy by hand to start it again.`}</AlertDescription>
        </Alert>
      )}
      <SheetSection title={`Commits behind: ${behindText(s.behind)}`}>
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <StatusPill status={fs} label={fl} />
          <span className="text-muted-foreground">{`Last fetch ${ago(s.fetchedAt)}`}</span>
        </div>
        <ul className="flex flex-col gap-1 text-sm">
          {commits.map((c) => (
            <li key={c.hash} className="flex gap-2">
              <span className="font-mono text-xs">{short(c.hash)}</span>
              <span className="truncate" title={c.subject}>
                {c.subject}
              </span>
              <span className="ml-auto shrink-0 text-muted-foreground">
                <Truncated text={c.author} width="16ch" />
              </span>
            </li>
          ))}
        </ul>
        {s.commits.length > commits.length && <Count shown={commits.length} total={s.commits.length} thing="commits" />}
      </SheetSection>
      <SheetSection title="Deploy history">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>When</TableHead>
              <TableHead>By</TableHead>
              <TableHead>Commit</TableHead>
              <TableHead>Result</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {s.deploys.map((h) => (
              <TableRow key={h.changeId}>
                <TableCell>{at(h.at)}</TableCell>
                <TableCell>
                  <Truncated text={h.actor === "system:auto-deploy" ? "Auto-deploy" : "mira"} width="12ch" />
                </TableCell>
                <TableCell className="font-mono text-xs">{h.from === "" ? short(h.to) : `${short(h.from)} → ${short(h.to)}`}</TableCell>
                <TableCell>
                  {h.result === "succeeded" ? <StatusPill status="ok" label="Deployed" /> : <StatusPill status="error" label={`Rolled back to ${short(h.from)}`} />}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </SheetSection>
      <SheetSection title="Repository access">
        <CopyField id={`st-key-${s.name}`} label="Deploy key" value={s.publicKey} />
        <dl className="grid grid-cols-[10rem_1fr] gap-y-1 text-sm">
          <dt className="text-muted-foreground">{s.hostKey}</dt>
          <dd className="break-all font-mono text-xs">{s.hostKeyFingerprint}</dd>
        </dl>
      </SheetSection>
      <SheetSection title="Secrets">
        <ul className="flex flex-wrap gap-1">
          {s.envNames.map((n) => (
            <li key={n}>
              <Badge variant="outline" className="max-w-full font-mono text-xs">
                <Truncated text={n} />
              </Badge>
            </li>
          ))}
        </ul>
        <p className="text-xs text-muted-foreground">Values are never shown again after you save.</p>
      </SheetSection>
    </SheetFrame>
  )
}

function StackForm({ edit }: { edit: boolean }) {
  const id = edit ? "st-edit" : "st-add"
  return (
    <DialogFrame title={edit ? "Edit stack traefik" : "Add a stack on web-1"} description={edit ? "The next fetch and deploy use the new values." : "Step 1 of 3: the repository. Next: its secrets, then the first deploy."}>
      {!edit && <Field id={`${id}-name`} label="Name" value="shop" mono />}
      <Field id={`${id}-repo`} label="Repository" value={edit ? "git@github.com:acme/edge-next.git" : "git@github.com:acme/shop-deploy.git"} mono />
      <div className="grid grid-cols-2 gap-3">
        <Field id={`${id}-branch`} label="Branch" value="main" mono />
        <Field id={`${id}-dir`} label="Directory (optional)" mono />
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${id}-files`}>Compose files, one a line</Label>
        <Textarea id={`${id}-files`} readOnly rows={2} className="font-mono text-xs" value={"compose.yaml\ncompose.override.yaml"} />
      </div>
      <Picker label="Sign-in" value="Deploy key (SSH)" />
      <div className="flex flex-col gap-2">
        <Label htmlFor={`${id}-known`}>Host key line (optional)</Label>
        <Textarea id={`${id}-known`} readOnly rows={2} className="font-mono text-xs" value="" aria-describedby={`${id}-known-note`} />
        <p id={`${id}-known-note`} className="text-xs text-muted-foreground">
          Left empty, the first fetch trusts the key the server shows.
        </p>
      </div>
      <div className="grid grid-cols-2 gap-3">
        <Field id={`${id}-poll`} label="Check every (minutes)" value="15" />
        <Field id={`${id}-health`} label="Wait for health (minutes)" value="3" />
      </div>
      <div className="flex items-center gap-2">
        <Switch id={`${id}-auto`} checked={false} />
        <Label htmlFor={`${id}-auto`}>Deploy new commits automatically</Label>
      </div>
      {edit && (
        <Alert variant="warning">
          <AlertTitle>A new repository clears the stack's trust</AlertTitle>
          <AlertDescription>The next deploy is checked by the policy for untrusted stacks. A stored HTTPS user and token are cleared too.</AlertDescription>
        </Alert>
      )}
      <Actions>
        <Button variant="outline">Cancel</Button>
        <Button>Review change</Button>
      </Actions>
    </DialogFrame>
  )
}

function StacksBoard() {
  const commits = fx.stackDetail.commits
  return (
    <>
      <State id="m12-st-docker" heading="UI-6 Stacks: Docker missing">
        <EmptyState title="Install Docker to use stacks" description="Stacks run as Compose projects on this host." />
      </State>
      <State id="m12-st-empty" heading="UI-6 Stacks: empty">
        <EmptyState title="No stacks yet" description="A stack deploys a Compose project from a Git repository." action={<Button>Add stack</Button>} />
      </State>
      <State id="m12-st-default" heading="UI-6 Stacks: default">
        <Actions>
          <Button>Add stack</Button>
        </Actions>
        <StacksTable stacks={fx.stacksDefault} />
        <Frames>
          <Frame label="UX-7 add stack, first step">
            <StackForm edit={false} />
          </Frame>
          <Frame label="UX-7 add stack, after create with SSH auth">
            <DialogFrame title="Add this deploy key to the Git host" description="The first fetch works once the repository accepts this key.">
              <CopyField id="st-new-key" label="Deploy key" value={fx.deployKey.publicKey} />
              <p className="text-sm">Host key trusted on first use</p>
              <Alert variant="destructive">
                <AlertTitle>Sign-in refused</AlertTitle>
                <AlertDescription>github.com did not accept the key yet.</AlertDescription>
              </Alert>
              <Actions>
                <Button variant="outline">Later</Button>
                <Button>Try again</Button>
              </Actions>
            </DialogFrame>
          </Frame>
          <Frame label="UX-7 add stack, secrets step">
            <DialogFrame title="Stack secrets" description="Values are masked and never shown again after you save.">
              <div className="grid grid-cols-[1fr_1fr] gap-2">
                <Input readOnly aria-label="Variable 1 name" value="DATABASE_URL" className="font-mono text-xs" />
                <Input readOnly aria-label="Variable 1 value" type="password" value="postgresql://shop:secret@db/shop" />
                <Input readOnly aria-label="Variable 2 name" value="SMTP_PASSWORD" className="font-mono text-xs" />
                <Input readOnly aria-label="Variable 2 value" type="password" value="secret-value" />
              </div>
              <StepUpNote what="Saving secrets" />
              <Actions>
                <Button variant="outline">Back</Button>
                <Button>Review change</Button>
              </Actions>
            </DialogFrame>
          </Frame>
        </Frames>
      </State>
      <State id="m12-st-behind" heading="UI-6 Stacks: behind">
        <StacksTable stacks={fx.stacksBehind} />
        <StackSheet s={fx.stackDetail} />
      </State>
      <State id="m12-st-edit" heading="UI-6 Stacks: edit">
        <StackForm edit />
      </State>
      <State id="m12-st-delete" heading="UI-6 Stacks: delete">
        <DialogFrame title="Delete stack shop" description="Its record, deploy key and stored secrets are removed for good.">
          <CheckField id="st-rm-containers" label="Stop and remove the containers" note="Left off, they keep running and the name shop stays taken." checked />
          <CheckField id="st-rm-volumes" label="Also delete the volumes" note="Everything in its named volumes is lost. The review lists unnamed ones, which stay." checked />
          <CheckField id="st-rm-data" label="Also delete the stack's data" note="Left off, its data directory and what containers wrote in its checkout stay on the host." checked={false} />
          <Alert variant="destructive">
            <AlertTitle>Deleting the volumes cannot be undone</AlertTitle>
            <AlertDescription>The review shows when each was last backed up.</AlertDescription>
          </Alert>
          <Phrase id="st-rm-phrase" phrase="shop" value="" />
          <Actions>
            <Button variant="outline">Cancel</Button>
            <Button variant="destructive" disabled>
              Delete stack
            </Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-st-deploying" heading="UI-6 Stacks: deploying">
        <DialogFrame title={`Deploy shop at ${short(commits[0]!.hash)}`}>
          <SheetSection title="4 commits">
            <ul className="flex flex-col gap-1 text-sm">
              {commits.map((c) => (
                <li key={c.hash} className="flex gap-2">
                  <span className="font-mono text-xs">{short(c.hash)}</span>
                  <span className="truncate">{c.subject}</span>
                </li>
              ))}
            </ul>
          </SheetSection>
          <SheetSection title="Services">
            <ul className="flex flex-col gap-1 text-sm">
              <li>service api: configuration changed (healthcheck, volumes)</li>
              <li>service redis: image changed</li>
              <li>service worker: configuration changed (deploy)</li>
            </ul>
          </SheetSection>
          <StatusPill status="info" label="Deploying: waiting for health, up to 2 min" icon={RotateCw} live />
          <Actions>
            <Button variant="outline">Close</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-st-restricted" heading="UI-6 Stacks: restricted refusal">
        <Alert variant="destructive">
          <AlertTitle>The policy for untrusted stacks refused this deploy</AlertTitle>
          <AlertDescription>Remove these keys, or trust the stack to let its containers hold root.</AlertDescription>
        </Alert>
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>File</TableHead>
              <TableHead>Service</TableHead>
              <TableHead>Key</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {fx.restrictedRefusal.errors.map(violation).map((v) => (
              <TableRow key={`${v.file} ${v.service} ${v.key}`}>
                <TableCell className="font-mono text-xs">{v.file}</TableCell>
                <TableCell className="font-mono text-xs">{v.service}</TableCell>
                <TableCell className="font-mono text-xs">{v.key}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </State>
      <State id="m12-st-trusted" heading="UI-6 Stacks: trusted">
        <StacksTable stacks={fx.stacksDefault.filter((s) => s.trusted)} />
        <DialogFrame title="Trust stack traefik" description="A trusted stack skips the policy: its containers can hold root on this host.">
          <p className="text-sm">Untrust puts the policy back; the next deploy is checked again.</p>
          <StepUpNote what="Trust" />
          <Actions>
            <Button variant="outline">Cancel</Button>
            <Button>Trust stack</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-st-worst" heading="UI-6 Stacks: worst case">
        <StacksTable stacks={fx.stacksWorst.slice(0, SAMPLE)} total={fx.stacksWorst.length} />
        <StackSheet s={fx.stackDetailWorst} />
      </State>
    </>
  )
}

// ---- UI-7 Docker image updates

const IMAGE_STATUS: Record<string, [Status, string]> = {
  current: ["ok", "Current"],
  update_available: ["info", "Update available"],
  pinned: ["off", "Pinned"],
  local: ["off", "Local"],
  unknown: ["warn", "Unknown"],
  "": ["off", "Not checked"],
}

function imageLabel(status: string, reason = ""): string {
  const label = IMAGE_STATUS[status]![1]
  return status === "unknown" && reason !== "" ? `${label}: ${reason}` : label
}

function UpdatesToolbar({ checkedAt }: { checkedAt: string }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-2">
      <Tabs value="all">
        <TabsList aria-label="Updates filter">
          <TabsTrigger value="all">All</TabsTrigger>
          <TabsTrigger value="update">Update available</TabsTrigger>
          <TabsTrigger value="unknown">Unknown</TabsTrigger>
        </TabsList>
      </Tabs>
      <div className="flex items-center gap-2 text-sm">
        <span className="text-muted-foreground">{checkedAt === "" ? "Not checked yet" : `Checked ${ago(checkedAt)}`}</span>
        <Button size="sm" variant="outline">
          Check now
        </Button>
      </div>
    </div>
  )
}

function ContainerUpdates({ data }: { data: fx.M12ImageUpdates }) {
  const reasons = new Map(data.references.map((r) => [r.ref, r.reason]))
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>Container</TableHead>
          <TableHead>Image</TableHead>
          <TableHead>Updates</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {data.containers.map((c) => (
          <TableRow key={c.name}>
            <TableCell className="font-mono text-xs">{c.name}</TableCell>
            <TableCell className="font-mono text-xs">
              <Truncated text={c.ref} width="36ch" />
            </TableCell>
            <TableCell>
              <StatusPill status={IMAGE_STATUS[c.status]![0]} label={imageLabel(c.status, reasons.get(c.ref))} />
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

const OWNER: Record<string, string> = { docker: "Compose", stacks: "Stack", databases: "Database" }

function ProjectUpdates({ data }: { data: fx.M12ImageUpdates }) {
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>Project</TableHead>
          <TableHead>Owner</TableHead>
          <TableHead>Updates</TableHead>
          <TableHead>
            <span className="sr-only">Actions</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {data.projects.map((p) => (
          <TableRow key={p.project}>
            <TableCell className="font-mono text-xs">{p.project}</TableCell>
            <TableCell>{`${OWNER[p.owner]} ${p.target}`}</TableCell>
            <TableCell>{p.updateAvailable ? <StatusPill status="info" label="Update available" /> : "No updates"}</TableCell>
            <TableCell className="text-right">
              {p.updateAvailable && (
                <Button size="sm" variant="outline">
                  Update
                </Button>
              )}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

function DockerUpdatesBoard() {
  const unknown = fx.imagesEvery.references.filter((r) => r.status === "unknown")
  return (
    <>
      <State id="m12-du-never" heading="UI-7 Docker updates: never checked">
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border p-3">
          <span className="text-sm">Not checked yet</span>
          <Button size="sm" variant="outline">
            Check now
          </Button>
        </div>
      </State>
      <State id="m12-du-current" heading="UI-7 Docker updates: all current">
        <UpdatesToolbar checkedAt={fx.imagesCurrent.checkedAt} />
        <ContainerUpdates data={fx.imagesCurrent} />
      </State>
      <State id="m12-du-available" heading="UI-7 Docker updates: updates available">
        <UpdatesToolbar checkedAt={fx.imagesEvery.checkedAt} />
        <ProjectUpdates data={fx.imagesEvery} />
        <ContainerUpdates data={fx.imagesEvery} />
        <DialogFrame title="Update project shop" description="Pulls new images and recreates the services that use them.">
          <ul className="flex flex-col gap-1 text-sm">
            <li>
              <span className="font-mono text-xs">web</span>: nginx:1.27, new image {`${fx.imagesEvery.references[0]!.registryDigest.slice(7, 19)}`}
            </li>
          </ul>
          <p className="text-sm">Undo puts back the images the services run now.</p>
          <Actions>
            <Button variant="outline">Cancel</Button>
            <Button>Update</Button>
          </Actions>
        </DialogFrame>
      </State>
      <State id="m12-du-unknown" heading="UI-7 Docker updates: unknown reasons">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>Image</TableHead>
              <TableHead>Updates</TableHead>
              <TableHead>Used by</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {unknown.map((r) => (
              <TableRow key={r.ref}>
                <TableCell className="font-mono text-xs">
                  <Truncated text={r.ref} width="40ch" />
                </TableCell>
                <TableCell>
                  <div className="flex flex-col items-start gap-1">
                    <StatusPill status="warn" label={imageLabel(r.status, r.reason)} />
                    {r.retryAfter !== undefined && <span className="text-xs text-muted-foreground">{`Asked again at ${at(r.retryAfter).slice(11)}`}</span>}
                  </div>
                </TableCell>
                <TableCell className="font-mono text-xs">{r.containers.join(", ")}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </State>
      <State id="m12-du-auto" heading="UI-7 Docker updates: auto-update set">
        <Frames>
          <Frame label="UX-8 window set">
            <SheetFrame title="shop" description="Compose project of stack shop">
              <SheetSection title="Automatic updates">
                <div className="grid grid-cols-2 gap-3">
                  <Field id="du-start" label="From" value={fx.autoUpdateWindow.start} mono />
                  <Field id="du-end" label="To" value={fx.autoUpdateWindow.end} mono />
                </div>
                <p className="text-xs text-muted-foreground">On the host's clock. Darkpanel updates once per new image.</p>
                <div className="flex flex-wrap items-center gap-2 text-sm">
                  <StatusPill status="ok" label="Window open now" />
                  <StatusPill status="error" label="Last attempt failed" />
                  <span className="font-mono text-xs">docker.image_gone</span>
                </div>
              </SheetSection>
            </SheetFrame>
          </Frame>
          <Frame label="UX-8 window too short">
            <DialogFrame title="Automatic updates for shop">
              <div className="grid grid-cols-2 gap-3">
                <Field id="du-bad-start" label="From" value="03:00" mono />
                <div className="flex flex-col gap-2">
                  <Label htmlFor="du-bad-end">To</Label>
                  <Input id="du-bad-end" readOnly value="03:30" className="font-mono text-xs" aria-invalid aria-describedby="du-bad-error" />
                </div>
              </div>
              <FieldError id="du-bad-error">The window must be at least 1 hour long</FieldError>
              <Actions>
                <Button variant="outline">Cancel</Button>
                <Button disabled>Review change</Button>
              </Actions>
            </DialogFrame>
          </Frame>
        </Frames>
      </State>
    </>
  )
}

const BOARDS: Record<M12BoardId, () => ReactNode> = {
  destinations: DestinationsBoard,
  backups: BackupsBoard,
  restore: RestoreBoard,
  databases: DatabasesBoard,
  stacks: StacksBoard,
  "docker-updates": DockerUpdatesBoard,
}

export function M12Boards() {
  const [params] = useSearchParams()
  const only = params.get("board") as M12BoardId | null
  // The kit pins html and body to the viewport for its app shell; a board
  // taller than the viewport would be screenshotted blank below the fold.
  useLayoutEffect(() => {
    const els = [document.documentElement, document.body]
    const saved = els.map((el) => [el.style.height, el.style.overflow] as const)
    for (const el of els) {
      el.style.height = "auto"
      el.style.overflow = "visible"
    }
    return () =>
      els.forEach((el, i) => {
        el.style.height = saved[i]![0]
        el.style.overflow = saved[i]![1]
      })
  }, [])
  const ids = only && only in BOARDS ? [only] : (Object.keys(BOARDS) as M12BoardId[])
  return (
    <main className="min-h-screen bg-background p-6 text-foreground">
      <h1 className="sr-only">M12 boards</h1>
      {ids.map((id) => {
        const Board = BOARDS[id]
        return (
          <div key={id} data-testid={`m12-board-${id}`} className="mx-auto mb-6 flex max-w-6xl flex-col gap-6 bg-background">
            <Board />
          </div>
        )
      })}
    </main>
  )
}
