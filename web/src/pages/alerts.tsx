import { useState } from "react"
import { Link } from "react-router"
import { useQuery, useQueryClient, type UseQueryResult } from "@tanstack/react-query"
import { AlertTriangle, BellRing, MoreHorizontal, OctagonAlert } from "lucide-react"
import { PageHeader } from "darkraise-ui/layout"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { Switch } from "darkraise-ui/components/switch"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { readAction } from "@/api/client"
import type { AlertList, AlertRule, AlertRuleList, AlertSeverity, ChannelList } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import { NoHosts } from "@/components/no-hosts"
import { ReadState } from "@/components/section"
import { backTo } from "@/lib/back-to"
import { FALLBACK_FOCUS, useFocusFallback, useMenuDialogFocus } from "@/lib/return-focus"
import {
  ALERTS_QUERY_KEY, ALERT_RULES_QUERY_KEY, MONITOR_ALERTS_QUERY_KEY, SEVERITY_LABELS, conditionText, hostPath, minutesText, monitorRow, newestFirst, ruleRow, targetText, type AlertRow,
} from "@/lib/alerts"
import { formatTime } from "@/lib/format"
import { CHANNELS_QUERY_KEY, untold } from "@/lib/notify"
import { usePageTitle } from "@/lib/page-title"
import { useSeenHosts } from "@/lib/seen-hosts"
import { STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE, WRAPPED } from "@/lib/table"
import { applied } from "@/lib/users"
import type { MonitorAlertList } from "@/modules/monitors/types"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"
import { RuleForm } from "./rule-dialog"

// Alerts change when the evaluator runs after each minute's poll, and those of
// monitors with their checks, which the events stream does not announce. So both
// lists refetch every minute.
const ALERTS_REFRESH_MS = 60_000

interface FormDialogue {
  kind: "form"
  rule: AlertRule | null
}

// The form that asked for a change stays mounted, hidden, with what was typed in it.
type Dialogue = FormDialogue | { kind: "change"; title: string; name: string; input: Record<string, unknown>; form?: FormDialogue }

function listAlerts(): Promise<AlertList> {
  return readAction<AlertList>("metrics.alert.list", 1)
}

function listMonitorAlerts(): Promise<MonitorAlertList> {
  return readAction<MonitorAlertList>("monitors.alert.list", 1)
}

function listRules(): Promise<AlertRuleList> {
  return readAction<AlertRuleList>("metrics.alert.list-rules", 1)
}

function SeverityBadge({ level }: { level: AlertSeverity }) {
  const Icon = level === "critical" ? OctagonAlert : AlertTriangle
  return (
    <Badge variant={level === "critical" ? "destructive" : "warning"}>
      <Icon aria-hidden className="size-3.5" />
      {SEVERITY_LABELS[level]}
    </Badge>
  )
}

function Loading({ label }: { label: string }) {
  return (
    <div className="flex flex-col gap-2" role="status" aria-label={label}>
      <Skeleton className="h-8 w-full" />
      <Skeleton className="h-8 w-full" />
      <Skeleton className="h-8 w-2/3" />
    </div>
  )
}

const LINK = "underline-offset-4 hover:underline"

function AlertsTable({ label, alerts, when }: { label: string; alerts: AlertRow[]; when: string }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label={label} className={`${STACKED_TABLE} @3xl:@max-5xl:[&_td]:px-2 @3xl:@max-5xl:[&_th]:px-2`}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Severity</TableHead>
            <TableHead>Host</TableHead>
            <TableHead>Alert</TableHead>
            <TableHead className="text-right">Value</TableHead>
            <TableHead>{when}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {alerts.map((a) => (
            <TableRow className={STACKED_ROW} key={a.key}>
              <TableCell data-label="Severity" className={STACKED_CELL}>
                <SeverityBadge level={a.severity} />
              </TableCell>
              <TableCell data-label="Host" className={`font-medium ${STACKED_CELL}`}>
                <div className={`max-w-[13cqi] ${WRAPPED}`}>
                  {a.hostId === "" ? (
                    "—"
                  ) : (
                    <Link to={hostPath(a.hostId)} className={LINK}>
                      {a.hostName}
                    </Link>
                  )}
                </div>
              </TableCell>
              <TableCell data-label="Alert" className={STACKED_CELL}>
                <div className={`max-w-[27cqi] ${WRAPPED}`}>
                  {a.to === undefined ? (
                    a.title
                  ) : (
                    <Link to={a.to} className={LINK}>
                      {a.title}
                    </Link>
                  )}
                  {a.monitors !== undefined && <div className="text-xs text-muted-foreground">{`${a.monitors} ${a.monitors === 1 ? "monitor" : "monitors"}`}</div>}
                </div>
              </TableCell>
              <TableCell data-label="Value" className={`${a.words ? "" : "text-right tabular-nums"} ${STACKED_CELL}`}>
                {a.words ? <div className={`max-w-[23cqi] ${WRAPPED}`}>{a.value}</div> : a.value}
              </TableCell>
              <TableCell data-label={when} className={`tabular-nums ${STACKED_CELL}`}>{formatTime(a.since)}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

interface Reads {
  ofRules: UseQueryResult<AlertList>
  ofMonitors: UseQueryResult<MonitorAlertList>
}

// AlertsSection lists the alerts of both reads together. When one fails, the
// alerts of the other stay under its error.
function AlertsSection({ ofRules, ofMonitors }: Reads) {
  if (!ofRules.isFetched || !ofMonitors.isFetched) return <Loading label="Loading the alerts" />
  const rows = newestFirst([...(ofRules.data?.alerts ?? []).map(ruleRow), ...(ofMonitors.data?.alerts ?? []).map(monitorRow)])
  const firing = rows.filter((a) => a.state === "firing")
  const resolved = rows.filter((a) => a.state === "resolved")
  return (
    <>
      <ReadState what="alerts" read={ofRules} loading={null} />
      <ReadState what="the alerts of monitors" read={ofMonitors} loading={null} />
      {(firing.length > 0 || (ofRules.isSuccess && ofMonitors.isSuccess)) && (
        <section aria-labelledby="alerts-firing" className="flex flex-col gap-3">
          <h2 id="alerts-firing" className="text-base font-semibold">
            Firing
          </h2>
          {firing.length === 0 ? <p className="text-sm text-muted-foreground">No alerts are firing.</p> : <AlertsTable label="Firing alerts" alerts={firing} when="Since" />}
        </section>
      )}
      {resolved.length > 0 && (
        <section aria-labelledby="alerts-resolved" className="flex flex-col gap-3">
          <h2 id="alerts-resolved" className="text-base font-semibold">
            Resolved in the last 24 hours
          </h2>
          <AlertsTable label="Resolved alerts" alerts={resolved} when="Resolved" />
        </section>
      )}
    </>
  )
}

function RuleMenu({ rule, onPick }: { rule: AlertRule; onPick: (d: Dialogue) => void }) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus(onPick)
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" size="icon" ref={trigger} aria-label={`Actions for ${rule.name}`}>
          <MoreHorizontal aria-hidden />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        <DropdownMenuItem onSelect={() => pick({ kind: "form", rule })}>Edit</DropdownMenuItem>
        <DropdownMenuItem onSelect={() => pick({ kind: "change", title: `Delete ${rule.name}`, name: "metrics.alert.delete", input: { id: rule.id } })}>
          Delete
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

// ruleInput is a rule as metrics.alert.update takes it, with enabled set;
// offline rules leave out the comparator and threshold they ignore.
function ruleInput(rule: AlertRule, enabled: boolean): Record<string, unknown> {
  const input: Record<string, unknown> = { id: rule.id, name: rule.name, metric: rule.metric, durationMin: rule.durationMin, severity: rule.severity, target: rule.target, enabled }
  if (rule.metric !== "offline") {
    input.comparator = rule.comparator
    input.threshold = rule.threshold
  }
  return input
}

// hold keeps the section out of the page, its read already running, until the
// firing lists above it were read or refused, so that a list growing never pushes
// a drawn skeleton down (a layout shift).
function RulesSection({ onPick, hold }: { onPick: (d: Dialogue) => void; hold: boolean }) {
  const rules = useQuery({ queryKey: ALERT_RULES_QUERY_KEY, queryFn: listRules })
  const channels = useQuery({ queryKey: CHANNELS_QUERY_KEY, queryFn: () => readAction<ChannelList>("notify.channel.list", 1), retry: false })
  if (hold) return null
  const silent = untold(rules.data?.rules ?? [], channels.data?.channels ?? []).length
  let body
  if (rules.data?.rules.length === 0) body = <EmptyState icon={<BellRing aria-hidden />} title="No alert rules" description="Add one to hear about busy or full hosts." />
  // The note about the channels stands above the table, which it would push down.
  else if (rules.data !== undefined && !channels.isFetched) body = <Loading label="Loading the alert rules" />
  else if (rules.data !== undefined)
    body = (
      <div className={STACKED_FRAME}>
        <Table aria-label="Alert rules" className={STACKED_TABLE}>
          <TableHeader className={STACKED_HEAD}>
            <TableRow>
              <TableHead>Name</TableHead>
              <TableHead>Condition</TableHead>
              <TableHead>For</TableHead>
              <TableHead>Severity</TableHead>
              <TableHead>Hosts</TableHead>
              <TableHead>Enabled</TableHead>
              <TableHead className="w-10">
                <span className="sr-only">Actions</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={STACKED_BODY}>
            {rules.data.rules.map((r) => (
              <TableRow className={STACKED_ROW} key={r.id}>
                <TableCell data-label="Name" className={`max-w-72 font-medium whitespace-normal wrap-anywhere ${STACKED_CELL}`}>{r.name}</TableCell>
                <TableCell data-label="Condition" className={STACKED_CELL}>{conditionText(r)}</TableCell>
                <TableCell data-label="For" className={STACKED_CELL}>{minutesText(r.durationMin)}</TableCell>
                <TableCell data-label="Severity" className={STACKED_CELL}>
                  <SeverityBadge level={r.severity} />
                </TableCell>
                <TableCell data-label="Hosts" className={`max-w-72 whitespace-normal wrap-anywhere ${STACKED_CELL}`}>{targetText(r)}</TableCell>
                <TableCell data-label="Enabled" className={STACKED_CELL}>
                  <div className="flex items-center gap-2">
                    <Switch
                      checked={r.enabled}
                      aria-label={`${r.name} enabled`}
                      onCheckedChange={(on) =>
                        onPick({ kind: "change", title: on ? `Turn on ${r.name}` : `Turn off ${r.name}`, name: "metrics.alert.update", input: ruleInput(r, on) })
                      }
                    />
                    <span className="text-sm text-muted-foreground">{r.enabled ? "On" : "Off"}</span>
                  </div>
                </TableCell>
                <TableCell data-label="Actions" className={STACKED_CELL}>
                  <RuleMenu rule={r} onPick={onPick} />
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    )
  return (
    <section aria-labelledby="alerts-rules" className="flex flex-col gap-3">
      <h2 id="alerts-rules" className="text-base font-semibold">
        Rules
      </h2>
      <ReadState what="alert rules" read={rules} loading={<Loading label="Loading the alert rules" />} />
      {channels.isSuccess && silent > 0 && (
        <Alert variant="warning">
          <AlertDescription>
            {`No channel takes the alerts of ${silent} ${silent === 1 ? "rule" : "rules"}; this page alone shows them. `}
            <Link to="/settings/notifications" className="underline underline-offset-4">
              Notifications
            </Link>
          </AlertDescription>
        </Alert>
      )}
      {body}
    </section>
  )
}

// AlertsPage lists firing alerts first, those of rules and of monitors, then those
// resolved in the last day; an admin also gets the rules. Members cannot read the
// rules (fleet data), so they see only the alerts of the hosts they can see.
export function AlertsPage() {
  usePageTitle("Alerts")
  const client = useQueryClient()
  const { session } = useSession()
  const admin = isAdmin(session)
  const [dialogue, setDialogue] = useState<Dialogue | null>(null)
  useFocusFallback(dialogue !== null)
  const close = () => setDialogue(null)
  const form = dialogue?.kind === "change" ? dialogue.form : dialogue
  const { none, ready } = useSeenHosts()
  const ofRules = useQuery({ queryKey: ALERTS_QUERY_KEY, queryFn: listAlerts, refetchInterval: ALERTS_REFRESH_MS, enabled: ready })
  const ofMonitors = useQuery({ queryKey: MONITOR_ALERTS_QUERY_KEY, queryFn: listMonitorAlerts, refetchInterval: ALERTS_REFRESH_MS, enabled: ready })

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title="Alerts"
        description={admin ? "Firing alerts, and the rules that raise them." : "Firing alerts on the hosts you can see."}
        actions={admin ? <Button {...{ [FALLBACK_FOCUS]: "" }} onClick={() => setDialogue({ kind: "form", rule: null })}>New rule</Button> : undefined}
      />
      {none ? <NoHosts /> : <AlertsSection ofRules={ofRules} ofMonitors={ofMonitors} />}
      {admin && <RulesSection onPick={setDialogue} hold={!ofRules.isFetched || !ofMonitors.isFetched} />}
      {form && (
        <RuleForm
          rule={form.rule}
          hidden={dialogue?.kind === "change"}
          onCancel={close}
          onPlan={(input) =>
            setDialogue(
              form.rule === null
                ? { kind: "change", title: `Create the rule ${String(input.name)}`, name: "metrics.alert.create", input, form }
                : { kind: "change", title: `Edit ${form.rule.name}`, name: "metrics.alert.update", input, form },
            )
          }
        />
      )}
      {dialogue?.kind === "change" && (
        <ChangeDialog
          open
          onOpenChange={(next) => (next ? undefined : close())}
          title={dialogue.title}
          target={{ name: dialogue.name, version: 1 }}
          input={dialogue.input}
          onBack={backTo(dialogue.form, setDialogue)}
          onApplied={(change) => {
            if (!applied(change)) return
            void client.invalidateQueries({ queryKey: ALERT_RULES_QUERY_KEY })
            void client.invalidateQueries({ queryKey: ALERTS_QUERY_KEY })
          }}
        />
      )}
    </div>
  )
}
