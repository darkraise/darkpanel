import { useId, useLayoutEffect, useRef, useState, type ReactNode } from "react"
import { Link } from "react-router"
import { useQueryClient } from "@tanstack/react-query"
import { Globe, LoaderCircle } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { DialogFooter } from "darkraise-ui/components/dialog"
import { Spinner } from "darkraise-ui/components/spinner"
import { verbOf } from "@/lib/change-verb"
import { stateLabel, stateStatus } from "@/lib/change-state"
import { ApiError } from "@/api/client"
import type { ChangeError, Plan } from "@/api/types"
import { BusyButton } from "@/components/busy-button"
import { ChangeDialogBody } from "@/components/change-dialog"
import { TextField } from "@/components/form-dialog"
import { Refusal } from "@/components/refusal"
import { Loading, ReadState } from "@/components/section"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import { Stepper } from "@/components/visual/stepper"
import { inWords } from "@/lib/dns-refusal"
import { formatTime } from "@/lib/format"
import type { Read } from "@/lib/use-failure"
import { visible } from "@/lib/visible"
import { CloudflareHead } from "@/modules/cloudflare/head"
import { ChangesList } from "@/modules/cloudflare/dns/changes-list"
import { FIRST_VIEW, hostText, noAddressText, reviewTitle, rowItems, whyLocked, WRITING, type Filter, type NoAddress } from "@/modules/cloudflare/dns/dns"
import * as fx from "@/modules/cloudflare/dns/fixtures"
import { HostAddress, type HostAddressProps } from "@/modules/cloudflare/dns/host-address"
import { RecordDetails } from "@/modules/cloudflare/dns/record-details"
import { draftOf, NEW_RECORD, type RecordDraft, type RecordErrors, type RecordField } from "@/modules/cloudflare/dns/record-draft"
import { RecordFields } from "@/modules/cloudflare/dns/record-fields"
import { RecordsView, RowItemText } from "@/modules/cloudflare/dns/records-view"
import { ReviewFailure } from "@/modules/cloudflare/dns/refusal"
import { ServedBy } from "@/modules/cloudflare/dns/served-by"
import type { DnsRecord, RecordChange, Zone, ZoneList } from "@/modules/cloudflare/dns/types"
import { AllDomains, ZoneFacts, ZoneHeader, ZoneNotices } from "@/modules/cloudflare/dns/zone-view"
import { NotConnected, ZonesHeader, ZonesView } from "@/modules/cloudflare/dns/zones-view"
import { Boards, Bubble, DialogFrame, MenuFrame, MenuItemFrame, PAGE, Tag, type Views } from "./frames"

// The boards of the DNS pages: the domains, a domain with its records, and the form, the
// details, the review and the recent changes in every state, fed by the fixtures.

const nothing = () => undefined

const loading: Read = { error: null, errorUpdatedAt: 0, isPending: true, isFetching: true, isLoadingError: false, isRefetchError: false, refetch: async () => ({ isError: false }) }
const failed: Read = { ...loading, error: inWords(new ApiError(503, "cloud.unavailable", "Provider unavailable")) as Error, errorUpdatedAt: 1, isPending: false, isFetching: false, isLoadingError: true }
const stale: Read = { ...failed, error: inWords(new ApiError(503, "cloud.rate_limited", "Provider rate limit")) as Error, isLoadingError: false, isRefetchError: true }

const LINKS = [
  { to: "/cloudflare", label: "Account", end: true },
  { to: "/cloudflare/tunnels", label: "Tunnels" },
  { to: "/cloudflare/connectors", label: "Connectors" },
  { to: "/cloudflare/hostnames", label: "Hostnames" },
  // The address of the boards, so that the link looks as on its own page.
  { to: "/__boards/m14-dns", label: "DNS" },
]

// ---- The pages

function Domains({ zones, read, head = false, children }: { zones?: ZoneList; read?: Read; head?: boolean; children?: ReactNode }) {
  return (
    <div className={PAGE}>
      {head && <CloudflareHead links={LINKS} />}
      <ZonesHeader read={zones && { at: zones.readAt, busy: false, onRefresh: nothing }} />
      {read !== undefined && <ReadState what="the domains" read={read} loading={<Loading label="Loading domains" />} />}
      {zones !== undefined && <ZonesView zones={zones.zones} />}
      {children}
    </div>
  )
}

interface DomainProps {
  domain?: fx.Domain
  // How the read of what is known of the domain beside its records failed.
  facts?: Read
  find?: Partial<Filter>
  read?: Read
  head?: boolean
}

function Domain({ domain, facts, find, read, head = false }: DomainProps) {
  const [view, setView] = useState({ ...FIRST_VIEW, ...find })
  const list = domain?.list
  const details = facts?.isLoadingError ? undefined : domain?.details
  return (
    <div className={PAGE}>
      {head && <CloudflareHead links={LINKS} />}
      <AllDomains />
      {list === undefined ? (
        <SectionHeader icon={Globe} title="Domain" />
      ) : (
        <ZoneHeader zone={list.zone} at={list.readAt} busy={false} onRefresh={nothing} onAdd={nothing} onChanges={details && nothing} onCopy={nothing} />
      )}
      {read !== undefined && <ReadState what="the records" read={read} loading={<Loading label="Loading records" />} />}
      {list !== undefined && (
        <>
          <ZoneNotices zone={list.zone} details={details} total={list.total} />
          {facts !== undefined && <ReadState what="the facts of the domain" read={facts} />}
          <ZoneFacts details={details} total={list.total} />
          <RecordsView list={list} view={view} onView={setView} onPick={nothing} onAdd={nothing} />
        </>
      )}
    </div>
  )
}

const example = fx.domains.default.list.zone
const records = fx.domains.default.list.records
const recordOf = (type: string, name: string) => records.find((r) => r.type === type && r.name === name)!

function RowMenu({ record, zone = example }: { record: DnsRecord; zone?: Zone }) {
  return (
    <MenuFrame>
      {rowItems(record, zone).map((item) => (
        <MenuItemFrame key={item.label} disabled={item.reason !== undefined}>
          {item.to === undefined ? <RowItemText {...item} /> : item.label}
        </MenuItemFrame>
      ))}
    </MenuFrame>
  )
}

// ---- The dialogs

interface FormProps {
  draft?: Partial<RecordDraft>
  record?: DnsRecord
  zone?: Zone
  errors?: RecordErrors
  refused?: string
  busy?: boolean
  host?: Partial<HostAddressProps>
}

function Form({ draft, record, zone = example, errors = {}, refused, busy = false, host }: FormProps) {
  const [typed, setTyped] = useState<RecordDraft>({ ...(record === undefined ? NEW_RECORD : draftOf(record, zone)), ...draft })
  const change = (c: Partial<RecordDraft>) => setTyped((t) => ({ ...t, ...c }))
  return (
    <DialogFrame title={record === undefined ? "Add record" : `Edit ${visible(record.name)}`} description="Nothing is written before you have reviewed the change.">
      <form noValidate onSubmit={(e) => e.preventDefault()} className="contents">
        <RecordFields
          id={useId()}
          zone={zone}
          draft={typed}
          record={record}
          errors={errors}
          onChange={change}
          below={<HostAddress hosts={fx.hosts} value={typed.content} onAsk={nothing} onAddress={(content) => change({ content })} {...host} />}
        />
        {refused !== undefined && (
          <Alert variant="destructive" role="alert">
            <AlertDescription className="wrap-anywhere">
              <Refusal text={refused} />
            </AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          <Button type="button" variant="outline">
            Cancel
          </Button>
          <BusyButton type="submit" busy={busy}>
            Review change
          </BusyButton>
        </DialogFooter>
      </form>
    </DialogFrame>
  )
}

// Address is the field of an address alone, under which a host is asked for its own.
function Address({ type = "A", content = "", ...host }: { type?: "A" | "AAAA"; content?: string } & Partial<HostAddressProps>) {
  const [typed, setTyped] = useState(content)
  return (
    <div className="flex w-[min(100vw,32rem)] flex-col gap-4 border-y border-(--dialog-border) bg-(--dialog-fill) p-6 md:rounded-lg md:border">
      <TextField id={useId()} label={type === "A" ? "IPv4 address" : "IPv6 address"} value={typed} onChange={setTyped} />
      <HostAddress hosts={fx.hosts} value={typed} onAsk={nothing} onAddress={setTyped} {...host} />
    </div>
  )
}

const NO_ADDRESS: NoAddress[] = ["none", "old", "unread", "off", "failed"]

// errorsOf are the errors of the fields, as the controller refuses them.
const errorsOf = (...fields: (RecordField & keyof typeof fx.refused)[]): RecordErrors => Object.fromEntries(fields.map((f) => [f, fx.refused[f].message]))

function Details({ record, zone = example }: { record: DnsRecord; zone?: Zone }) {
  return (
    <DialogFrame title={visible(record.name)} description={`DNS record of ${zone.name}`}>
      <RecordDetails record={record} zone={zone} />
    </DialogFrame>
  )
}

interface ReviewProps {
  title: string
  plan: Plan
  note?: ReactNode
  // Whether the guard that failed is ticked. The answer to that is overridden.
  overridden?: Plan
}

function Review({ title, plan, note, overridden }: ReviewProps) {
  const client = useQueryClient()
  const frame = useRef<HTMLDivElement>(null)
  const { action: name, version } = plan
  useLayoutEffect(() => {
    if (overridden === undefined) return
    client.setQueryData(["plan", name, version, null, "{}", overridden.guards.map((g) => g.id)], overridden)
    const box = frame.current!.querySelector<HTMLElement>("[role=checkbox]")!
    if (box.ariaChecked !== "true") box.click()
  }, [client, name, version, overridden])
  return (
    <DialogFrame title={title} description="On the controller">
      <div ref={frame} className="contents">
        <ChangeDialogBody target={{ name, version }} note={note} input={{}} plan={plan} busy={false} setBusy={nothing} close={nothing} />
      </div>
    </DialogFrame>
  )
}

const STEPS = [
  { id: "plan", label: "Plan" },
  { id: "confirm", label: "Confirm" },
  { id: "apply", label: "Apply" },
]

// Answered draws a review that waits for an answer of the controller, or that such an
// answer led to. Without a state nothing was applied yet.
function Answered({ title, action, state, error }: { title: string; action: string; state?: string; error?: ChangeError }) {
  const failure = error && { ...error, fields: [] }
  const done = state === "completed"
  const verb = verbOf(action)
  return (
    <DialogFrame title={title} description="On the controller">
      <Stepper steps={STEPS} current={state === undefined ? "plan" : "apply"} failed={failure !== undefined} done={done} />
      {state === undefined ? (
        failure === undefined && <Spinner aria-label="Planning the change" />
      ) : (
        <div className="flex flex-col gap-3">
          <div>
            <StatusPill status={stateStatus(state)} label={stateLabel(state)} />
          </div>
          {!done && failure === undefined && (
            <p className="flex items-center gap-2 text-sm">
              <LoaderCircle aria-hidden className="size-4 shrink-0 animate-spin text-info-text" />
              {WRITING}
            </p>
          )}
          {failure !== undefined && <ReviewFailure failure={failure} />}
          <Link to="/changes" className="text-sm underline-offset-4 hover:underline">
            View change
          </Link>
        </div>
      )}
      {state === undefined && failure !== undefined && <ReviewFailure failure={failure} />}
      <DialogFooter>
        {state === undefined ? (
          <>
            <Button variant="outline">Cancel</Button>
            <Button variant={verb.destructive ? "destructive" : "default"} disabled>
              {verb.label}
            </Button>
          </>
        ) : (
          <Button variant="outline">Close</Button>
        )}
      </DialogFooter>
    </DialogFrame>
  )
}

function Changes({ changes, read }: { changes: RecordChange[]; read?: Read }) {
  return (
    <DialogFrame wide title="Recent changes" description={`The newest changes of the records of ${example.name}, read ${formatTime(fx.dnsNow)}`}>
      {read !== undefined && <ReadState what="the newest changes" read={read} />}
      <ChangesList changes={changes} />
    </DialogFrame>
  )
}

const CREATE = "cloudflare.record.create"
const UPDATE = "cloudflare.record.update"
const DELETE = "cloudflare.record.delete"
const status = reviewTitle("create", "A", "status.example.com")
const blog = { change: reviewTitle("update", "A", "blog.example.com"), remove: reviewTitle("delete", "A", "blog.example.com") }

const lockOf = (record: DnsRecord) => whyLocked(record.lock!)
const app = recordOf("CNAME", "app.example.com")
const api = recordOf("AAAA", "api.example.com")
const panel = recordOf("A", "panel.example.com")
const agents = recordOf("A", "agents.example.com")
const longText = fx.domains.worst.list.records.find((r) => r.type === "TXT")!

const BOARDS: Record<string, Views> = {
  domains: {
    default: ["Domains: in every state", <Domains zones={fx.zonesDefault} head />],
    loading: ["Domains: loading", <Domains read={loading} />],
    error: ["Domains: the read failed", <Domains read={failed} />],
    stale: ["Domains: a later read failed", <Domains zones={fx.zonesDefault} read={stale} />],
    "not-connected": [
      "Domains: no account",
      <Domains>
        <NotConnected />
      </Domains>,
    ],
    none: ["Domains: none", <Domains zones={fx.zonesNone} />],
    worst: ["Domains: the worst case", <Domains zones={fx.zonesWorst} />],
  },
  zone: {
    default: ["Domain: records with every kind of lock", <Domain domain={fx.domains.default} head />],
    loading: ["Domain: loading", <Domain read={loading} />],
    error: ["Domain: the read failed", <Domain read={failed} />],
    stale: ["Domain: a later read failed", <Domain domain={fx.domains.default} read={stale} find={{ kind: "MX" }} />],
    empty: ["Domain: no records", <Domain domain={fx.domains.empty} />],
    filtered: ["Domain: a filter", <Domain domain={fx.domains.default} find={{ text: "bücher" }} />],
    "no-match": [
      "Domain: no record matches",
      <>
        <Domain domain={fx.domains.default} find={{ text: "intranet" }} />
        <Tag>not all records were searched</Tag>
        <Domain domain={fx.domains.large} find={{ text: "intranet" }} />
      </>,
    ],
    pending: ["Domain: waiting for name servers", <Domain domain={fx.domains.pending} find={{ text: "www" }} />],
    initializing: ["Domain: not set up", <Domain domain={fx.domains.initializing} find={{ text: "www" }} />],
    moved: ["Domain: moved away", <Domain domain={fx.domains.moved} find={{ text: "www" }} />],
    inactive: ["Domain: another state", <Domain domain={fx.domains.inactive} find={{ text: "www" }} />],
    partial: ["Domain: answered by another provider", <Domain domain={fx.domains.partial} find={{ text: "www" }} />],
    secondary: ["Domain: a copy", <Domain domain={fx.domains.secondary} find={{ text: "www" }} />],
    internal: ["Domain: for private networks", <Domain domain={fx.domains.internal} find={{ text: "www" }} />],
    paused: ["Domain: paused", <Domain domain={fx.domains.paused} find={{ text: "cdn" }} />],
    large: ["Domain: over 5,000 records", <Domain domain={fx.domains.large} find={{ text: "tenant-0100" }} />],
    names: ["Domain: the names in use are not known", <Domain domain={fx.domains.names} find={{ text: "www" }} />],
    "no-quota": ["Domain: no limit is known", <Domain domain={fx.domains.noQuota} find={{ text: "www" }} />],
    unread: [
      "Domain: facts that could not be read",
      <>
        <Tag>Cloudflare said nothing of them</Tag>
        <Domain domain={fx.domains.unread} find={{ text: "www" }} />
        <Tag>the read failed</Tag>
        <Domain domain={fx.domains.default} facts={failed} find={{ text: "www" }} />
        <Tag>a later read failed</Tag>
        <Domain domain={fx.domains.default} facts={stale} find={{ text: "www" }} />
      </>,
    ],
    locked: ["Domain: all records locked", <Domain domain={fx.domains.locked} />],
    worst: ["Domain: the worst case", <Domain domain={fx.domains.worst} />],
    menus: [
      "Domain: menus and tips",
      <>
        <Tag>a record</Tag>
        <RowMenu record={recordOf("A", "mail.example.com")} />
        <Tag>a kind without a form</Tag>
        <RowMenu record={recordOf("LOC", "office.example.com")} />
        <Tag>a record of Cloudflare, and the tip of its lock</Tag>
        <RowMenu record={api} />
        <Bubble>{lockOf(api)}</Bubble>
        <Tag>a tunnel host name</Tag>
        <RowMenu record={app} />
        <Bubble>{lockOf(app)}</Bubble>
        <Tag>a name in use</Tag>
        <RowMenu record={panel} />
        <Bubble>{lockOf(panel)}</Bubble>
        <RowMenu record={agents} />
        <Bubble>{lockOf(agents)}</Bubble>
        <Tag>a domain that cannot be changed</Tag>
        <RowMenu record={panel} zone={fx.domains.pending.list.zone} />
        <Tag>a name below a delegated one</Tag>
        <Bubble>sub.example.com is delegated to other name servers.</Bubble>
      </>,
    ],
  },
  form: {
    a: ["Form: A", <Form draft={{ name: "www", content: "203.0.113.7", proxied: true }} />],
    aaaa: ["Form: AAAA", <Form draft={{ type: "AAAA", name: "@", content: "2001:db8::7" }} />],
    cname: ["Form: CNAME", <Form draft={{ type: "CNAME", name: "bücher", content: "example.com" }} />],
    mx: ["Form: MX", <Form draft={{ type: "MX", content: "mail.example.com", priority: "10" }} />],
    txt: ["Form: TXT", <Form draft={{ type: "TXT", content: "v=spf1 include:_spf.example.net ~all", ttl: "3600" }} />],
    srv: ["Form: SRV", <Form draft={{ type: "SRV", name: "_sip._tls", priority: "100", weight: "1", port: "443", target: "sip.example.net" }} />],
    caa: ["Form: CAA", <Form draft={{ type: "CAA" }} />],
    "caa-report": ["Form: CAA, reports", <Form draft={{ type: "CAA", tag: "iodef", report: "mailto:security@example.com", strict: true }} />],
    ns: ["Form: NS", <Form draft={{ type: "NS", name: "lab", content: "ns1.example.net", ttl: "86400" }} />],
    errors: [
      "Form: field errors",
      <>
        <Tag>the controller names one at a time</Tag>
        <Form draft={{ name: "www", content: "203.0.113", comment: "Status page ".repeat(9) }} errors={errorsOf("name", "content", "comment")} />
        <Form draft={{ type: "SRV", name: "_sip._tcp", priority: "70000", weight: "70000", port: "70000", target: "sip example.net" }} errors={errorsOf("priority", "weight", "port", "target")} />
        <Form draft={{ type: "CAA", tag: "iodef", report: "security@example.com", strict: true }} errors={errorsOf("value", "flags")} />
      </>,
    ],
    edit: ["Form: a record that is changed", <Form record={recordOf("A", "mail.example.com")} />],
    hidden: ["Form: characters that are not seen", <Form record={recordOf("A", "ssh.example.com")} />],
    "in-use": [
      "Form: a record in use",
      <>
        <Form record={agents} />
        <Form record={panel} />
      </>,
    ],
    "no-proxy": [
      "Form: a value that cannot be proxied",
      <>
        <Form record={recordOf("A", "*.dev.example.com")} />
        <Form draft={{ name: "status", content: "10.20.0.7", proxied: true }} errors={errorsOf("proxied")} />
      </>,
    ],
    paused: ["Form: a paused domain", <Form record={recordOf("CNAME", "www.example.com")} zone={fx.domains.paused.list.zone} />],
    hosts: [
      "Form: the address of a host",
      <>
        <Tag>the hosts to choose from</Tag>
        <MenuFrame>
          {fx.hosts.map((host) => (
            <MenuItemFrame key={host.id} disabled={!host.online}>
              {hostText(host)}
            </MenuItemFrame>
          ))}
        </MenuFrame>
        <Tag>one is asked</Tag>
        <Address asking="vps-1" />
        <Tag>it has several</Tag>
        <Address content="203.0.113.7" answered={{ host: "vps-1", addresses: ["203.0.113.7", "203.0.113.8"] }} />
        <Tag>another address was typed meanwhile</Tag>
        <Address content="198.51.100.9" answered={{ host: "vps-1", addresses: ["203.0.113.7"] }} />
      </>,
    ],
    "no-address": [
      "Form: a host without an address",
      <>
        {NO_ADDRESS.map((why) => (
          <Address key={why} trouble={noAddressText(why, "vps-1", "A")} />
        ))}
        <Address type="AAAA" trouble={noAddressText("none", "vps-1", "AAAA")} />
      </>,
    ],
    same: ["Form: nothing changed", <Form record={recordOf("A", "mail.example.com")} refused="Nothing to change." />],
    busy: ["Form: the change is planned", <Form draft={{ name: "status", content: "203.0.113.7" }} busy />],
    refused: ["Form: refused", <Form draft={{ name: "derp", content: "203.0.113.31", proxied: true }} refused={fx.refused.proxiedInUse.message} />],
    worst: ["Form: the longest refusal", <Form draft={{ type: "TXT", name: "darkpanel.customer-portal-production", content: "v=spf1 -all" }} refused={fx.refused.longest.message} />],
  },
  details: {
    text: ["Details: a text of 4,000 characters", <Details record={longText} />],
    srv: ["Details: SRV", <Details record={recordOf("SRV", "_sip._tls.example.com")} />],
    caa: ["Details: CAA", <Details record={recordOf("CAA", "example.com")} />],
    loc: ["Details: LOC", <Details record={recordOf("LOC", "office.example.com")} />],
    naptr: ["Details: NAPTR", <Details record={recordOf("NAPTR", "voice.example.com")} />],
    tlsa: ["Details: TLSA", <Details record={recordOf("TLSA", "_25._tcp.mail.example.com")} />],
    locked: [
      "Details: a locked record",
      <>
        <Details record={panel} />
        <Details record={agents} />
      </>,
    ],
    made: ["Details: a record made here", <Details record={recordOf("CNAME", "www.example.com")} />],
    hidden: ["Details: characters that are not seen", <Details record={recordOf("A", "ssh.example.com")} />],
  },
  review: {
    create: ["Review: add", <Review title={status} plan={fx.plans.create} />],
    change: ["Review: change", <Review title={reviewTitle("update", "A", "ssh.example.com")} plan={fx.plans.change} />],
    guard: ["Review: a guard failed", <Review title={blog.change} plan={fx.plans.guard} />],
    overridden: ["Review: the guard is overridden", <Review title={blog.change} plan={fx.plans.guard} overridden={fx.plans.overridden} />],
    delete: ["Review: delete a name that hosts serve", <Review title={blog.remove} plan={fx.plans.delete} note={<ServedBy name="blog.example.com" serving={["vps-1", "web-1"]} unasked={["db-1"]} />} />],
    planning: ["Review: planning", <Answered title={blog.remove} action={DELETE} />],
    refused: ["Review: refused", <Answered title={reviewTitle("delete", "A", "panel.example.com")} action={DELETE} error={fx.refused.inUse} />],
    writing: ["Review: writing", <Answered title={status} action={CREATE} state="applying" />],
    done: ["Review: done", <Answered title={status} action={CREATE} state="completed" />],
    lost: ["Review: a lost answer", <Answered title={reviewTitle("create", "A", "vpn.example.com")} action={CREATE} {...fx.ended.lost} />],
    differs: ["Review: stored differently", <Answered title={reviewTitle("update", "A", "ssh.example.com")} action={UPDATE} {...fx.ended.differs} />],
    worst: ["Review: the worst case", <Review title={reviewTitle("update", "A", "example.com")} plan={fx.crowdedPlan} note={<ServedBy name="example.com" serving={["vps-1", "web-1"]} unasked={["db-1"]} />} />],
    toasts: [
      "Review: words that pass by",
      <>
        <Bubble title="Record added" />
        <Bubble title="Record changed" />
        <Bubble title="Record deleted" />
      </>,
    ],
  },
  changes: {
    default: ["Changes: ten", <Changes changes={fx.domains.default.details.changes} />],
    stale: ["Changes: a later read failed", <Changes changes={fx.domains.default.details.changes.slice(0, 1)} read={stale} />],
    empty: ["Changes: none", <Changes changes={[]} />],
  },
}

export const M14DnsBoards = () => <Boards name="m14-dns" title="DNS boards" boards={BOARDS} />
