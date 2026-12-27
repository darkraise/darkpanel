import type { Status } from "@/components/visual/status"

// The reads of the backups module as the page uses them. Times are RFC 3339,
// "" when there is none.

export interface Repo {
  destination: string
  destinationName: string
  kind: string
  // Only an admin's answer has it.
  location?: string
  credentialsVersion: number
  // The whole repository's bytes; 0 until they are first read.
  size: number
  snapshots: number
  lastCheck?: string | null
}

export const PERIODS = ["last", "hourly", "daily", "weekly", "monthly", "yearly"] as const
export type Period = (typeof PERIODS)[number]

export interface BackupPlan {
  slug: string
  repo: string
  sources: { paths?: string[]; volumes?: { name: string; stopContainers?: boolean }[]; instances?: string[] }
  excludes: string[]
  schedule: string
  scheduleText: string
  randomDelaySeconds: number
  retention: Partial<Record<Period, number>>
  timeoutSeconds: number
  enabled: boolean
  nextRun?: string
  lastRunState?: string
  lastRunAt?: string
  running: boolean
}

export type SnapshotKind = "files" | "volume" | "db"

export interface SnapshotRun {
  id?: string
  kind: SnapshotKind
  source: string
  files: number
  bytesAdded: number
  state: string
  errorCode?: string
  cause?: string
}

export interface Run {
  id: string
  plan: string
  start: string
  end: string
  state: string
  snapshots: SnapshotRun[]
  errorCode?: string
  cause?: string
}

export interface Snapshot {
  id: string
  time: string
  plan?: string
  kind: SnapshotKind
  source: string
  size: number
  preRestoreOf?: string
  // Another host at the repository took it, or this one before it was enrolled anew.
  otherHost?: boolean
  // restic could not read every file when it was taken, or a container used the volume meanwhile.
  incomplete?: boolean
  unconfirmed?: boolean
  // What PostgreSQL refused, for want of rights, in the last restore of it. Only
  // an admin's answer has it.
  superuserNeeded?: string
}

export interface SnapshotPage {
  snapshots: Snapshot[]
  cursor?: string
}

// RestoredCopy is what backups.restore.copy made and backups.restore.list lists.
export interface RestoredCopy {
  id: string
  snapshot: string
  // The chosen paths, none for the whole snapshot.
  paths: string[]
  path: string
  size: number
  createdAt: string
}

export interface RestoredInplace {
  snapshot: string
  kind: RestoreKind
  targets: string[]
  preRestoreSnapshot?: string
  // The materialized views that were restored without their rows.
  viewsNotFilled?: string[]
  // That no grant of MySQL is for the database, and how to give one.
  noGrants?: string
}

// RestoreKind is what backups.restore.inplace calls a snapshot's kind.
export type RestoreKind = "files" | "volume" | "database" | "globals"

export interface SnapshotEntry {
  name: string
  type: string
  size: number
  mtime: string
}

export interface RecoveryKit {
  // What of the kit only its host vouches for.
  caution?: string
  location: string
  password: string
  resticVersion: string
  restoreCommand: string
  alsoNeeded: string
}

export const KIND_TEXT: Record<SnapshotKind, string> = { files: "Files", volume: "Volume", db: "Database" }

// A database's source is "<instance>/<database>", its users' and grants' is
// "<instance> globals"; no instance name holds a slash.
export function restoreKind(s: Pick<Snapshot, "kind" | "source">): RestoreKind {
  if (s.kind !== "db") return s.kind
  return s.source.includes("/") ? "database" : "globals"
}

// sourceName is a snapshot's source without the "volume" its kind says already.
export function sourceName(s: Pick<Snapshot, "kind" | "source">): string {
  return s.kind === "volume" ? s.source.replace(/^volume /, "") : s.source
}

const RUN_STATUS: Record<string, [Status, string]> = {
  succeeded: ["ok", "Succeeded"],
  partial: ["warn", "Partial"],
  failed: ["error", "Failed"],
  skipped: ["off", "Skipped"],
}

export function runStatus(state: string): [Status, string] {
  return RUN_STATUS[state] ?? ["off", state]
}

export function planStatus(plan: BackupPlan): [Status, string] {
  if (plan.running) return ["info", "Running"]
  return (plan.lastRunState ?? "") === "" ? ["off", "Not run yet"] : runStatus(plan.lastRunState ?? "")
}

// plansStatus is how the plans of a host stand together: the worst of their last runs.
// Without a run there is nothing to say.
export function plansStatus(plans: BackupPlan[]): { status: Status; label: string } | undefined {
  if (plans.some((p) => p.running)) return { status: "info", label: "Backup running" }
  const ran = plans.filter((p) => p.enabled && (p.lastRunState ?? "") !== "")
  for (const [state, status, label] of [
    ["failed", "error", "failed"],
    ["partial", "warn", "incomplete"],
  ] as const) {
    const n = ran.filter((p) => p.lastRunState === state).length
    if (n > 0) return { status, label: `${n} of ${ran.length} last runs ${label}` }
  }
  return ran.some((p) => p.lastRunState === "succeeded") ? { status: "ok", label: "Last runs succeeded" } : undefined
}

function counted(n: number, one: string, many: string): string[] {
  return n === 0 ? [] : [`${n} ${n === 1 ? one : many}`]
}

// sourcesSummary counts what a plan backs up: "2 paths, 1 volume".
export function sourcesSummary({ sources }: Pick<BackupPlan, "sources">): string {
  return [
    ...counted(sources.paths?.length ?? 0, "path", "paths"),
    ...counted(sources.volumes?.length ?? 0, "volume", "volumes"),
    ...counted(sources.instances?.length ?? 0, "database instance", "database instances"),
  ].join(", ")
}

// durationText is a whole number of the largest unit that fits: "1 hour".
export function durationText(seconds: number): string {
  const [size, unit] = seconds % 3600 === 0 ? [3600, "hour"] : seconds % 60 === 0 ? [60, "minute"] : [1, "second"]
  const n = seconds / size
  return `${n} ${unit}${n === 1 ? "" : "s"}`
}

export function backupsKey(hostId: string, read: string, ...rest: string[]) {
  return ["resource", hostId, `backups.${read}`, ...rest]
}

export function shortId(id: string): string {
  return id.slice(0, 8)
}

export function snapshotPath(hostId: string, repo: string, snapshot: string): string {
  return `/hosts/${encodeURIComponent(hostId)}/backups/snapshots/${encodeURIComponent(repo)}/${encodeURIComponent(snapshot)}`
}
