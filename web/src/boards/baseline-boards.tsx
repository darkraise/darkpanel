import { lazy, useLayoutEffect, useState, type FormEvent, type ReactNode } from "react"
import { useSearchParams } from "react-router"
import { ShieldCheck, X } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { DialogFooter, DialogHeader } from "darkraise-ui/components/dialog"
import { SheetFooter, SheetHeader } from "darkraise-ui/components/sheet"
import { ApiError } from "@/api/client"
import type { Host, Plan, Scope } from "@/api/types"
import { ChangeDialogBody } from "@/components/change-dialog"
import { ReadState } from "@/components/section"
import { SectionHeader } from "@/components/visual/section-header"
import type { Read } from "@/lib/use-failure"
import { AcceptFields } from "@/modules/baseline/accept-fields"
import { AgentTooOld } from "@/modules/baseline/agent-too-old"
import { aboutCheck, asTyped, draftProblems, itemSummary, itemTitle, type AcceptDraft, type Item, type ReportTab } from "@/modules/baseline/baseline"
import { Decisions, FindingView } from "@/modules/baseline/finding-view"
import { FleetLoading, FleetView, NoHosts } from "@/modules/baseline/fleet-view"
import { ReportBody, ReportHeader, ReportLoading } from "@/modules/baseline/report-view"
import type { Report, Row } from "@/modules/baseline/types"
import * as fx from "@/modules/baseline-fixtures"
import { ModuleOff } from "@/modules/module-off"
import { HostScope } from "@/session/can"

// The boards of the security check: the tab, the sheet, the dialogs and the page
// Security in every state, made of the parts the pages are made of and fed by the
// fixtures. Sheets and dialogs are drawn open in place, as frames.

const NOW = Date.parse(fx.baselineNow)
const nothing = () => undefined

// The width that the sidebar and the frame of the page leave to a page.
const PAGE = "flex w-[calc(100vw-66px)] max-w-[1126px] flex-col gap-6 max-md:mx-[33px] md:w-[calc(100vw-314px)]"

function Tag({ children }: { children: string }) {
  return <span className="font-mono text-xs text-muted-foreground max-md:mx-[33px]">{children}</span>
}

// ---- The tab

interface TabProps {
  report?: Report
  tab?: ReportTab
  scope?: Scope
  read?: Read
}

function Tab({ report, tab = "open", scope = "admin", read }: TabProps) {
  const [shown, setShown] = useState(tab)
  return (
    <HostScope value={scope}>
      <div className={PAGE}>
        <ReportHeader report={report} now={NOW} onCheck={nothing} />
        {read !== undefined && <ReadState what="the security check" read={read} loading={<ReportLoading />} />}
        {report !== undefined && <ReportBody report={report} now={NOW} tab={shown} onTab={setShown} onOpen={nothing} />}
      </div>
    </HostScope>
  )
}

const loading: Read = { error: null, errorUpdatedAt: 0, isPending: true, isFetching: true, isLoadingError: false, isRefetchError: false, refetch: async () => ({ isError: false }) }
const failed: Read = { ...loading, error: new ApiError(503, "unavailable", "The controller is busy; try again"), errorUpdatedAt: 1, isPending: false, isFetching: false, isLoadingError: true }
const stale: Read = { ...failed, isLoadingError: false, isRefetchError: true }

const HOST: Host = {
  id: "h1", name: "web-1", scope: "admin", isLocal: false, state: "enrolled", online: true, lastSeenAt: fx.baselineNow, agentVersion: "1.0.0", protocolVersion: 1,
  os: "debian-12", arch: "amd64", supported: true, modules: [], ingestion: null,
}
const ENTRY = { id: "baseline", label: "Security", icon: ShieldCheck, routes: lazy(async () => ({ default: () => null })), off: { allows: "Turning it on checks this host once a day. It changes nothing." } }

function Off({ scope }: { scope: Scope }) {
  return (
    <HostScope value={scope}>
      <div className={PAGE}>
        <ModuleOff host={HOST} entry={ENTRY} />
      </div>
    </HostScope>
  )
}

// Bubble draws an open info tip, or, with a title, a toast.
function Bubble({ title, children }: { title?: string; children?: ReactNode }) {
  return (
    <div className="flex w-[309px] flex-col gap-1 rounded-md border border-border bg-popover px-4 py-3 text-sm shadow-md max-md:mx-[33px]">
      {title !== undefined && <span className="font-medium">{title}</span>}
      {children !== undefined && <span className={title === undefined ? undefined : "text-muted-foreground"}>{children}</span>}
    </div>
  )
}

// ---- The sheet and the dialogs

const FRAME = "relative flex flex-col gap-4 overflow-hidden border-(--dialog-border) bg-(--dialog-fill) p-6 shadow-md"

function Close() {
  return <X aria-hidden className="absolute end-5 top-5 size-4 text-muted-foreground" />
}

function SheetFrame({ item, scope = "admin", report = fx.reportDefault }: { item: Item; scope?: Scope; report?: Report }) {
  return (
    <HostScope value={scope}>
      <div role="group" aria-label={itemTitle(item)} className={`${FRAME} w-[min(100vw,42rem)] max-md:border-y md:rounded-lg md:border`}>
        <SheetHeader>
          <h3 className="dr-dialog-title px-6 sm:ps-0">{itemTitle(item)}</h3>
          <p className="dr-overlay-description">{itemSummary(item)}</p>
        </SheetHeader>
        <Close />
        <div className="flex flex-col gap-6">
          <FindingView item={item} of={report} now={NOW} />
        </div>
        {item.finding !== undefined && scope === "admin" && (
          <SheetFooter>
            <Decisions finding={item.finding} onAccept={nothing} onWithdraw={nothing} />
          </SheetFooter>
        )}
      </div>
    </HostScope>
  )
}

function DialogFrame({ title, description, children }: { title: string; description: string; children: ReactNode }) {
  return (
    <div role="group" aria-label={title} className={`${FRAME} w-[min(100vw,32rem)] rounded-lg border`}>
      <DialogHeader>
        <h3 className="dr-dialog-title px-6 sm:ps-0">{title}</h3>
        <p className="dr-overlay-description">{description}</p>
      </DialogHeader>
      <Close />
      {children}
    </div>
  )
}

function AcceptForm({ item, draft = { reason: "", until: "" }, sent = false, refused }: { item: Item; draft?: AcceptDraft; sent?: boolean; refused?: string }) {
  const [typed, setTyped] = useState(draft)
  const [tried, setTried] = useState(sent)
  function send(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    setTyped(asTyped(typed, event.currentTarget))
    setTried(true)
  }
  return (
    <DialogFrame title="Accept this finding" description={itemTitle(item)}>
      <form noValidate onSubmit={send} className="contents">
        <AcceptFields finding={item.finding!} draft={typed} errors={tried ? draftProblems(typed, NOW) : {}} now={NOW} onChange={setTyped} />
        {refused !== undefined && (
          <Alert variant="destructive">
            <AlertDescription className="wrap-anywhere">{refused}</AlertDescription>
          </Alert>
        )}
        <DialogFooter>
          <Button type="button" variant="outline">
            Cancel
          </Button>
          <Button type="submit">Review change</Button>
        </DialogFooter>
      </form>
    </DialogFrame>
  )
}

function Review({ title, plan }: { title: string; plan: Plan }) {
  const { action: name, version } = plan
  return (
    <DialogFrame title={title} description={`${name}/v${version} on the controller`}>
      <ChangeDialogBody target={{ name, version }} plan={plan} busy={false} setBusy={nothing} close={nothing} />
    </DialogFrame>
  )
}

// itemOf is what the row of a check in report opens, or that of its finding whose
// object ends so.
function itemOf(report: Report, id: string, object = ""): Item {
  const check = report.checks.find((c) => c.id === id)!
  return { check, finding: check.findings.find((f) => f.object.endsWith(object)) }
}

const password = itemOf(fx.reportDefault, "ssh.password")
const proxy = itemOf(fx.reportDefault, "docker.socket-mount")
const program = itemOf(fx.reportDefault, "files.root-runs-writable")
const supplier = fx.reportWorst.checks.flatMap((check) => check.findings.map((finding) => ({ check, finding }))).find(({ finding }) => finding.acceptance !== null)!

// ---- The page Security

function Fleet({ children }: { children: ReactNode }) {
  return (
    <div className={PAGE}>
      <SectionHeader icon={ShieldCheck} title="Security" />
      {children}
    </div>
  )
}

function Hosts({ rows, offline = [], filter = "" }: { rows: Row[]; offline?: string[]; filter?: string }) {
  const [typed, setTyped] = useState(filter)
  return (
    <Fleet>
      <FleetView rows={rows} offline={offline} now={NOW} filter={typed} onFilter={setTyped} />
    </Fleet>
  )
}

type Views = Record<string, [heading: string, view: ReactNode]>

const BOARDS: Record<string, Views> = {
  report: {
    default: ["Tab: findings of every severity", <Tab report={fx.reportDefault} />],
    clean: ["Tab: nothing open", <Tab report={fx.reportClean} />],
    unknown: ["Tab: nothing open, twelve checks unknown", <Tab report={fx.reportUnknown} />],
    partly: ["Tab: nothing open, a check made only in part", <Tab report={fx.reportPartly} />],
    unconfirmed: ["Tab: findings the last check could not confirm", <Tab report={fx.reportUnconfirmed} />],
    many: ["Tab: 62 findings of one kind", <Tab report={fx.reportMany} />],
    never: [
      "Tab: never checked",
      <>
        <Tag>before the first check</Tag>
        <Tab report={fx.reportNever} />
        <Tag>while it runs</Tag>
        <Tab report={fx.reportFirstRunning} />
      </>,
    ],
    "first-failed": [
      "Tab: the first check failed",
      <>
        <Tag>the host was connected</Tag>
        <Tab report={fx.reportFirstFailed} />
        <Tag>the host was offline</Tag>
        <Tab report={fx.reportFirstOffline} />
      </>,
    ],
    waiting: ["Tab: a check waits", <Tab report={fx.reportWaiting} />],
    checking: ["Tab: a check runs", <Tab report={fx.reportRunning} />],
    failed: ["Tab: the last check failed", <Tab report={fx.reportFailed} />],
    retrying: [
      "Tab: a check runs after a failed one",
      <>
        <Tag>there is a report</Tag>
        <Tab report={fx.reportRetrying} />
        <Tag>there is none</Tag>
        <Tab report={fx.reportFirstRetrying} />
      </>,
    ],
    offline: ["Tab: the host is offline", <Tab report={fx.reportOffline} />],
    old: ["Tab: an old report", <Tab report={fx.reportOld} />],
    "old-clean": ["Tab: an old report with nothing open", <Tab report={fx.reportOldClean} />],
    "old-unknown": ["Tab: an old report, nothing open, checks unknown", <Tab report={fx.reportOldUnknown} />],
    accepted: ["Tab: accepted findings", <Tab report={fx.reportDefault} tab="accepted" />],
    "unknown-checks": ["Tab: unknown checks", <Tab report={fx.reportUnknown} tab="unknown" />],
    passed: ["Tab: passed checks", <Tab report={fx.reportDefault} tab="passed" />],
    "not-applicable": ["Tab: checks that do not apply", <Tab report={fx.reportDefault} tab="not-applicable" />],
    "none-accepted": ["Tab: a list without anything", <Tab report={fx.reportClean} tab="accepted" />],
    worst: ["Tab: the worst case", <Tab report={fx.reportWorst} />],
    viewer: ["Tab: a viewer", <Tab report={fx.reportMember} scope="read" />],
    loading: ["Tab: loading", <Tab read={loading} />],
    error: ["Tab: the read failed", <Tab read={failed} />],
    stale: ["Tab: a later read failed", <Tab report={{ ...fx.reportWaiting, checking: "" }} read={stale} />],
    off: [
      "Tab: turned off on this host",
      <>
        <Tag>an admin</Tag>
        <Off scope="admin" />
        <Tag>anybody else</Tag>
        <Off scope="operate" />
      </>,
    ],
    "old-agent": [
      "Tab: an agent that is too old",
      <div className={PAGE}>
        <AgentTooOld host={HOST} />
      </div>,
    ],
    revoked: [
      "Tab: a revoked host",
      <>
        <Tag>it was checked before</Tag>
        <Tab report={fx.reportRevoked} />
        <Tag>it was never checked</Tag>
        <Tab report={fx.reportRevokedNever} />
      </>,
    ],
    messages: [
      "Tab: words that open or pass by",
      <>
        <Tag>the info button beside Check now</Tag>
        <Bubble>{aboutCheck(fx.reportDefault)}</Bubble>
        <Tag>at the end of a check</Tag>
        <Bubble title="Check finished">1 new finding, 2 fixed</Bubble>
        <Bubble title="Check finished">Nothing changed</Bubble>
        <Tag>a check ended less than 10 seconds ago</Tag>
        <Bubble title="Checked just now" />
        <Tag>a refusal</Tag>
        <Bubble title="Couldn't start the check">The controller is starting or restoring a backup. Try again in a minute.</Bubble>
        <Tag>after a decision</Tag>
        <Bubble title="Finding accepted" />
        <Bubble title="Acceptance withdrawn" />
      </>,
    ],
  },
  finding: {
    page: ["Sheet: a page repairs it", <SheetFrame item={password} />],
    command: ["Sheet: a command repairs it", <SheetFrame item={itemOf(fx.reportDefault, "net.rp-filter")} />],
    both: ["Sheet: a page and a command", <SheetFrame item={itemOf(fx.reportReopened, "firewall.off")} />],
    "no-command": ["Sheet: a name without a command", <SheetFrame item={itemOf(fx.reportReopened, "files.root-runs-writable", "\u00e9t\u00e9.sh")} />],
    operator: ["Sheet: an operator, who may repair it", <SheetFrame item={itemOf(fx.reportMember, "ports.no-login-service")} scope="operate" />],
    "operator-admin": ["Sheet: an operator, a repair for admins", <SheetFrame item={itemOf(fx.reportMember, "kernel.ptrace")} scope="operate" />],
    viewer: ["Sheet: a viewer", <SheetFrame item={itemOf(fx.reportMember, "ports.no-login-service")} scope="read" />],
    "unit-viewer": ["Sheet: the program of a unit, a viewer", <SheetFrame item={itemOf(fx.reportMember, "files.root-runs-writable")} scope="read" />],
    "unit-admin": ["Sheet: the program of a unit, an admin", <SheetFrame item={program} />],
    unconfirmed: ["Sheet: not confirmed", <SheetFrame item={itemOf(fx.reportUnconfirmed, "ports.no-login-service")} />],
    partly: ["Sheet: there may be more", <SheetFrame item={itemOf(fx.reportReopened, "files.setuid-unowned")} />],
    accepted: ["Sheet: accepted until a day", <SheetFrame item={proxy} />],
    "accepted-no-end": ["Sheet: accepted without an end date", <SheetFrame item={itemOf(fx.reportDefault, "docker.privileged")} />],
    changed: ["Sheet: open again, the value changed", <SheetFrame item={itemOf(fx.reportReopened, "ssh.password")} />],
    worse: ["Sheet: open again, more severe", <SheetFrame item={itemOf(fx.reportReopened, "updates.security")} />],
    expired: ["Sheet: open again, the last day passed", <SheetFrame item={itemOf(fx.reportReopened, "docker.socket-mount")} />],
    withdrawn: ["Sheet: open again, withdrawn", <SheetFrame item={itemOf(fx.reportReopened, "docker.privileged")} />],
    passed: ["Sheet: a check that passed", <SheetFrame item={itemOf(fx.reportDefault, "kernel.links")} />],
    unknown: ["Sheet: an unknown check", <SheetFrame item={itemOf(fx.reportUnknown, "ssh.password")} />],
    "not-applicable": ["Sheet: a check that does not apply", <SheetFrame item={itemOf(fx.reportDefault, "net.redirects")} />],
    worst: ["Sheet: the worst case", <SheetFrame item={supplier} />],
  },
  accept: {
    empty: ["Accept: empty", <AcceptForm item={password} />],
    errors: ["Accept: field errors", <AcceptForm item={password} draft={{ reason: " ", until: "2026-12-22" }} sent />],
    "part-day": ["Accept: a day typed only in part", <AcceptForm item={password} draft={{ reason: "Both sign in from the office only.", until: "", badDay: true }} sent />],
    rises: ["Accept: a finding that will rise", <AcceptForm item={itemOf(fx.reportDefault, "updates.reboot")} draft={{ reason: "The restart waits for the maintenance window in January.", until: "2027-01-15" }} />],
    changed: [
      "Accept: the finding changed meanwhile",
      <AcceptForm
        item={password}
        draft={{ reason: "Both sign in from the office only.", until: "" }}
        refused="The finding has changed since you opened it. Look at it again before you accept it."
      />,
    ],
    review: ["Accept: review", <Review title="Accept this finding" plan={fx.acceptPlan} />],
    change: ["Accept: change an acceptance", <AcceptForm item={proxy} draft={proxy.finding!.acceptance!} />],
    "change-review": ["Accept: review of a change", <Review title="Accept this finding" plan={fx.changePlan} />],
    withdraw: ["Accept: withdraw", <Review title="Withdraw the acceptance" plan={fx.withdrawPlan} />],
    worst: ["Accept: the worst case", <AcceptForm item={supplier} draft={supplier.finding.acceptance!} />],
  },
  fleet: {
    default: ["Page: default", <Hosts rows={fx.fleetDefault} />],
    one: ["Page: one host", <Hosts rows={fx.fleetOne} />],
    none: [
      "Page: no hosts",
      <>
        <Tag>an admin</Tag>
        <Fleet>
          <NoHosts admin />
        </Fleet>
        <Tag>a member</Tag>
        <Fleet>
          <NoHosts admin={false} />
        </Fleet>
      </>,
    ],
    unchecked: ["Page: hosts without a report", <Hosts rows={fx.fleetUnchecked} offline={fx.fleetOffline} />],
    old: ["Page: old reports", <Hosts rows={fx.fleetOld} />],
    filtered: ["Page: a filter", <Hosts rows={fx.fleetWorst} filter="tenant-00" />],
    "no-match": ["Page: no host matches", <Hosts rows={fx.fleetWorst} filter="web" />],
    many: ["Page: 200 hosts", <Hosts rows={fx.fleetWorst} />],
    loading: [
      "Page: loading",
      <Fleet>
        <ReadState what="the security checks" read={loading} loading={<FleetLoading />} />
      </Fleet>,
    ],
    error: [
      "Page: the read failed",
      <Fleet>
        <ReadState what="the security checks" read={failed} />
      </Fleet>,
    ],
    stale: [
      "Page: a later read failed",
      <Fleet>
        <ReadState what="the security checks" read={stale} />
        <FleetView rows={fx.fleetOne} offline={[]} now={NOW} filter="" onFilter={nothing} />
      </Fleet>,
    ],
  },
}

export function BaselineBoards() {
  const [params] = useSearchParams()
  const only = params.get("board") ?? ""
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
  const boards = only in BOARDS ? [only] : Object.keys(BOARDS)
  return (
    <main className="min-h-screen bg-background text-foreground md:p-6">
      <h1 className="sr-only">Security check boards</h1>
      {boards.map((board) => (
        <div key={board} data-testid={`baseline-board-${board}`} className="mx-auto mb-6 flex max-w-[1176px] flex-col items-start gap-6">
          {Object.entries(BOARDS[board]!).map(([state, [heading, view]]) => (
            <section key={state} id={`${board}-${state}`} aria-labelledby={`${board}-${state}-title`} className="flex w-full max-w-full flex-col gap-4 border-border bg-primary/8 py-6 max-md:border-y md:w-fit md:rounded-lg md:border md:px-6">
              <h2 id={`${board}-${state}-title`} className="text-sm font-semibold tracking-wide text-muted-foreground uppercase max-md:mx-[33px]">
                {heading}
              </h2>
              {view}
            </section>
          ))}
        </div>
      ))}
    </main>
  )
}
