import { useQueries, useQuery } from "@tanstack/react-query"
import { readAction, readResource } from "@/api/client"
import type { Host } from "@/api/types"
import type { Status } from "@/components/visual/status"
import type { Row } from "@/modules/baseline/types"
import type { BackupPlan } from "@/modules/backups/backups"
import type { DockerContainer } from "@/modules/docker/types"
import type { JobList } from "@/modules/jobs/jobs"
import type { DockerState, Updates } from "@/modules/system/types"
import { hostPath, monitorAlerts, monitorRow, newestFirst, ruleAlerts, ruleRow, type AlertRow } from "./alerts"
import type { Lane } from "./lane"

// Need is one thing that somebody should look at, and where.
export interface Need {
  key: string
  status: Extract<Status, "error" | "warn">
  label: string
  to: string
}

export interface Needs {
  needs: Need[]
  pending: boolean
  // What could not be asked for, in words: without it nobody can say that all is well.
  unknown: string[]
  // The host carries a mark of its own, such as Unsupported, so it is not all well.
  marked: boolean
  // Asks again for what failed; none where asking again would change nothing.
  retry?: () => void
  retrying: boolean
}

const MAX_ALERTS = 3
// A host works out its updates and its containers anew for every answer. One that does not
// answer would hold back the others while it is asked three times.
const HOST_READS = { staleTime: 60_000, refetchInterval: 300_000, retry: false }

const direct: Lane = (read, signal) => read(signal)

const count = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`

// told names a single thing, and counts several.
const told = (names: string[], one: (name: string) => string, many: string) => (names.length === 1 ? one(names[0] ?? "") : `${names.length} ${many}`)

function alertNeeds(rows: AlertRow[]): Need[] {
  if (rows.length > MAX_ALERTS)
    return [{ key: "alerts", status: rows.some((r) => r.severity === "critical") ? "error" : "warn", label: `${rows.length} alerts are firing`, to: "/alerts" }]
  return newestFirst(rows).map((r) => ({ key: r.key, status: r.severity === "critical" ? "error" : "warn", label: r.title, to: r.to === undefined || r.to === hostPath(r.hostId) ? "/alerts" : r.to }))
}

// useFiring is the firing alerts, of rules and of monitors. The Alerts page reads the same.
function useFiring(enabled: boolean) {
  const reads = [useQuery({ ...ruleAlerts, enabled }), useQuery({ ...monitorAlerts, enabled })] as const
  const [rules, monitors] = reads
  const rows = [...(rules.data?.alerts ?? []).map(ruleRow), ...(monitors.data?.alerts ?? []).map(monitorRow)].filter((a) => a.state === "firing")
  return { rows, reads, pending: enabled && reads.some((r) => r.isPending), failed: reads.some((r) => r.isError) }
}

// useFleetNeeds is what belongs to no host, such as a monitor of the controller's that is down.
export function useFleetNeeds(enabled: boolean): Need[] {
  return alertNeeds(useFiring(enabled).rows.filter((a) => a.hostId === ""))
}

// The states of a report that say nothing about the host. "off" is somebody's choice.
const UNREAD: (string | undefined)[] = [undefined, "old_agent", "pending"]

function findingNeeds(row: Row | undefined, page: string): Need[] {
  if (row === undefined) return []
  const { critical, high } = row.counts
  const to = `${page}/baseline`
  return [
    ...(critical > 0 ? [{ key: "critical", status: "error" as const, label: count(critical, "critical security finding", "critical security findings"), to }] : []),
    ...(high > 0 ? [{ key: "high", status: "warn" as const, label: count(high, "high security finding", "high security findings"), to }] : []),
    ...(row.state === "never" ? [{ key: "check", status: "warn" as const, label: "Security never checked", to }] : []),
    ...(row.state === "failed" ? [{ key: "check", status: "warn" as const, label: "Security check failed", to }] : []),
  ]
}

function containerNeeds(containers: DockerContainer[], page: string): Need[] {
  const bad = containers.filter((c) => c.state === "running" && c.health === "unhealthy")
  if (bad.length === 0) return []
  const to = bad.length === 1 && bad[0] !== undefined ? `${page}/docker/containers/${encodeURIComponent(bad[0].id)}` : `${page}/docker`
  return [{ key: "containers", status: "warn", label: told(bad.map((c) => c.name), (name) => `${name} is unhealthy`, "containers are unhealthy"), to }]
}

function backupNeeds(plans: BackupPlan[], page: string): Need[] {
  const ended = (state: string) => plans.filter((p) => p.enabled && !p.running && p.lastRunState === state).map((p) => p.slug)
  const [failed, partial] = [ended("failed"), ended("partial")]
  const to = `${page}/backups`
  return [
    ...(failed.length > 0 ? [{ key: "backups", status: "error" as const, label: told(failed, (name) => `Backup ${name} failed`, "backups failed"), to }] : []),
    ...(partial.length > 0 ? [{ key: "partial", status: "warn" as const, label: told(partial, (name) => `Backup ${name} is partial`, "backups are partial"), to }] : []),
  ]
}

function jobNeeds({ jobs }: JobList, page: string): Need[] {
  const failed = jobs.filter((j) => j.enabled && !j.running && !["", "success"].includes(j.lastResult ?? "")).map((j) => j.slug)
  return failed.length === 0 ? [] : [{ key: "jobs", status: "error", label: told(failed, (name) => `Job ${name} failed`, "jobs failed"), to: `${page}/jobs` }]
}

function updateNeeds({ upgradable }: Updates, page: string): Need[] {
  const n = upgradable.filter((p) => p.security).length
  return n === 0 ? [] : [{ key: "updates", status: "warn", label: count(n, "security update", "security updates"), to: `${page}/system/updates` }]
}

// useNeeds is what needs attention on host: its alerts and security findings, which the
// controller knows for all hosts in one answer each, and what the host itself says in
// one answer for each module it has. run paces what many hosts are asked at once.
export function useNeeds(host: Host, run: Lane = direct): Needs {
  const page = hostPath(host.id)
  const enrolled = host.state === "enrolled"
  const on = (id: string) => enrolled && host.online && host.modules.some((m) => m.id === id && m.enabled)
  const has = (id: string) => on(id) && host.modules.some((m) => m.id === id && m.available)
  const away = (id: string) => on(id) && !has(id)
  const firing = useFiring(enrolled)
  const reports = useQuery({
    // As the Security page reads it.
    queryKey: ["baseline", "fleet"],
    queryFn: () => readAction<{ hosts: Row[] }>("baseline.report.list", 1),
    enabled: enrolled,
    refetchInterval: 60_000,
  })
  // Docker's own reads start one that somebody has stopped, so its containers are asked
  // for only where the host says that it runs. That says as well whether there is one at all.
  const asksDocker = on("docker") && has("system")
  const docker = useQuery({
    queryKey: ["resource", host.id, "system.docker"],
    queryFn: ({ signal }) => run((s) => readResource<DockerState>(host.id, "system", "docker", s), signal),
    enabled: asksDocker,
    ...HOST_READS,
  })
  const read = <T,>(module: string, name: string, enabled: boolean, ask: (signal: AbortSignal) => Promise<T>) => ({
    queryKey: ["resource", host.id, `${module}.${name}`],
    queryFn: ({ signal }: { signal: AbortSignal }) => run(ask, signal),
    enabled,
    ...HOST_READS,
  })
  const [updates, containers, plans, jobs] = useQueries({
    queries: [
      read("system", "updates", has("system"), (s) => readResource<Updates>(host.id, "system", "updates", s)),
      read("docker", "containers", docker.data?.running === true && asksDocker && has("docker"), (s) =>
        readResource<{ containers: DockerContainer[] }>(host.id, "docker", "containers", s),
      ),
      read("backups", "plan.list", has("backups"), (s) => readAction<{ plans: BackupPlan[] }>("backups.plan.list", 1, {}, host.id, s)),
      read("jobs", "job.list", has("jobs"), (s) => readAction<JobList>("jobs.job.list", 1, {}, host.id, s)),
    ],
  })
  const row = reports.data?.hosts.find((r) => r.hostId === host.id)
  const needs = [
    ...alertNeeds(firing.rows.filter((a) => a.hostId === host.id)),
    ...(updates.data === undefined ? [] : updateNeeds(updates.data, page)),
    ...findingNeeds(row, page),
    ...(docker.data?.running === false ? [{ key: "docker", status: "warn" as const, label: "Docker is not running", to: `${page}/docker` }] : []),
    ...(containers.data === undefined ? [] : containerNeeds(containers.data.containers, page)),
    ...(plans.data === undefined ? [] : backupNeeds(plans.data.plans, page)),
    ...(jobs.data === undefined ? [] : jobNeeds(jobs.data, page)),
  ]
  const unknown: [string, boolean][] = [
    ["alerts", firing.failed],
    ["security findings", reports.isError || (reports.data !== undefined && UNREAD.includes(row?.state))],
    ["updates", updates.isError || away("system")],
    ["containers", containers.isError || (on("docker") && containers.data === undefined && docker.data?.state !== "absent" && docker.data?.running !== false)],
    ["backups", plans.isError || away("backups")],
    ["jobs", jobs.isError || away("jobs")],
  ]
  const failed = [...firing.reads, reports, docker, updates, containers, plans, jobs].filter((q) => q.isError)
  return {
    needs: [...needs.filter((n) => n.status === "error"), ...needs.filter((n) => n.status === "warn")],
    pending: firing.pending || [reports, docker, updates, containers, plans, jobs].some((q) => q.isLoading),
    unknown: unknown.filter(([, missed]) => missed).map(([what]) => what),
    marked: (!host.supported && host.agentVersion !== null) || host.ingestion?.ok === false,
    retry: failed.length === 0 ? undefined : () => failed.forEach((q) => void q.refetch()),
    retrying: failed.some((q) => q.isFetching),
  }
}
