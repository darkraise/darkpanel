import { MONITORS_QUERY_KEY } from "@/api/client"
import type { AlertMetric, AlertRule, AlertSeverity, FiredAlert } from "@/api/types"
import { monitorPath, placePath } from "@/modules/monitors/links"
import type { MonitorAlert } from "@/modules/monitors/types"

export const ALERTS_QUERY_KEY = ["alerts"] as const
export const MONITOR_ALERTS_QUERY_KEY = [...MONITORS_QUERY_KEY, "alerts"] as const
export const ALERT_RULES_QUERY_KEY = ["alert-rules"] as const

export const METRICS: AlertMetric[] = ["cpu", "memory", "swap", "disk", "load", "offline"]

export const METRIC_LABELS: Record<AlertMetric, string> = {
  cpu: "CPU",
  memory: "Memory",
  swap: "Swap",
  disk: "Disk",
  load: "Load",
  offline: "Offline",
}

export const SEVERITY_LABELS = { warning: "Warning", critical: "Critical" } as const

// thresholdMax is the highest threshold the controller accepts: a percent
// for every metric but load, which is per logical CPU.
export function thresholdMax(metric: AlertMetric): number {
  return metric === "load" ? 1000 : 100
}

export function thresholdUnit(metric: AlertMetric): string {
  return metric === "load" ? "per CPU" : "%"
}

function figure(n: number): string {
  return Number.isInteger(n) ? String(n) : n.toFixed(1)
}

export function minutesText(n: number): string {
  return n === 1 ? "1 minute" : `${n} minutes`
}

export function conditionText(rule: Pick<AlertRule, "metric" | "comparator" | "threshold">): string {
  if (rule.metric === "offline") return "Offline"
  const side = rule.comparator === "<" ? "below" : "above"
  return `${METRIC_LABELS[rule.metric]} ${side} ${figure(rule.threshold)} ${thresholdUnit(rule.metric)}`
}

export function targetText(rule: Pick<AlertRule, "target" | "targetName">): string {
  return rule.target === "*" ? "All hosts" : `Group ${rule.targetName}`
}

// valueText is the figure an alert carries: a percent, load per logical
// CPU, or, for offline, the minutes without a connection.
export function valueText(alert: Pick<FiredAlert, "metric" | "value">): string {
  if (alert.metric === "offline") return `No connection for ${minutesText(Math.round(alert.value))}`
  return `${alert.value.toFixed(1)} ${thresholdUnit(alert.metric)}`
}

export function alertTitle(alert: Pick<FiredAlert, "ruleName" | "subject">): string {
  return alert.subject === "" ? alert.ruleName : `${alert.ruleName} on ${alert.subject}`
}

// AlertRow is an alert as the Alerts page lists it.
export interface AlertRow {
  key: string
  state: "firing" | "resolved"
  severity: AlertSeverity
  // Empty for no host.
  hostId: string
  hostName: string
  title: string
  // Where the title leads, if anywhere.
  to?: string
  // How many monitors the caller sees behind an alert about the host that checks
  // them, if any.
  monitors?: number
  value: string
  // Whether value is a reason in words and not a figure.
  words: boolean
  since: string
}

export const hostPath = (id: string) => `/hosts/${encodeURIComponent(id)}`

export function ruleRow(alert: FiredAlert): AlertRow {
  const { ruleId, hostId, hostName, subject, state, severity, since } = alert
  return { key: `rule/${ruleId}/${hostId}/${subject}`, state, severity, hostId, hostName, title: alertTitle(alert), value: valueText(alert), words: false, since }
}

export function monitorRow({ kind, monitorId, hostId, hostName, title, detail, severity, state, since, monitors }: MonitorAlert): AlertRow {
  const row = { key: `${kind}/${monitorId || hostId}`, state, severity, hostId, hostName, title, value: detail, words: true, since }
  if (monitorId !== "") return { ...row, to: monitorPath(monitorId) }
  if (monitors > 0) return { ...row, monitors, to: placePath(hostId) }
  return { ...row, to: hostId === "" ? undefined : hostPath(hostId) }
}

export const newestFirst = (rows: AlertRow[]) => [...rows].sort((a, b) => Date.parse(b.since) - Date.parse(a.since))
