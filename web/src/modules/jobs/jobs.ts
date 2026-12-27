import { queryOptions } from "@tanstack/react-query"
import { readAction } from "@/api/client"
import type { Status } from "@/components/visual/status"

// Job is one Darkpanel job as jobs.job.list answers it; command is only in an
// admin's answer. Times are RFC 3339, "" when there is none.
export interface Job {
  slug: string
  description?: string
  schedule: string
  user: string
  command?: string
  timeoutSeconds: number
  catchUp: boolean
  randomDelaySeconds: number
  enabled: boolean
  running: boolean
  nextRun?: string
  lastStart?: string
  lastResult?: string
  exitStatus?: number | null
}

export interface OtherTimer {
  name: string
  unit: string
  source: string
  nextRun?: string
  lastRun?: string
}

export interface CronEntry {
  source: string
  schedule: string
  user: string
  command?: string
}

export interface JobList {
  jobs: Job[]
  timers: OtherTimer[]
  cron: CronEntry[]
  timeZone?: string
}

export const jobList = (hostId: string) =>
  queryOptions({ queryKey: ["resource", hostId, "jobs.job.list"], queryFn: () => readAction<JobList>("jobs.job.list", 1, {}, hostId) })

// sameDefinition says that two reads of a job have the same fields to edit.
export function sameDefinition(a: Job, b: Job): boolean {
  const fields = (j: Job) => [j.description ?? "", j.schedule, j.user, j.command, j.timeoutSeconds, j.catchUp, j.randomDelaySeconds]
  return JSON.stringify(fields(a)) === JSON.stringify(fields(b))
}

// jobUnit is the service a job's runs log under.
export function jobUnit(slug: string): string {
  return `darkpanel-job-${slug}.service`
}

export const SLUG_PATTERN = /^[a-z0-9][a-z0-9-]{0,39}$/

// lastResult is the status and text of a job's last run.
export function lastResult(job: Job): [Status, string] {
  if (job.running) return ["info", "Running"]
  const exit = job.exitStatus ?? null
  switch (job.lastResult ?? "") {
    case "success":
      return ["ok", "Succeeded"]
    case "exit-code":
      return ["error", exit === null ? "Failed" : `Failed (exit ${exit})`]
    case "timeout":
      return ["error", "Timed out"]
    case "":
      return ["off", "Not run yet"]
    default:
      return ["error", `Failed: ${job.lastResult ?? ""}`]
  }
}
