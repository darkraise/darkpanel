// What the reads of the security check answer.

export type Severity = "critical" | "high" | "medium" | "low"
export type Severities = Record<Severity, number>

export interface Counts extends Severities {
  accepted: number
  unknown: number
  passed: number
  notApplicable: number
}

// Attempt is a check of a host that failed as a whole.
export interface Attempt {
  at: string
  reason: string
  // Empty when the host is checked again once it is connected, or not any more.
  nextAt: string
}

export interface Remedy {
  cause: string
  // The names of a page's controls stand between two asterisks each.
  text: string
  // Below the host's address; empty for none.
  page: string
  scope: "operate" | "admin"
  // Empty for callers below admin.
  commands: { label: string; text: string }[]
}

export interface Acceptance {
  reason: string
  value: string
  // A day in UTC; empty for no end.
  until: string
  by: string
  at: string
  // Empty while it holds.
  ended: "" | "changed" | "worse" | "expired" | "withdrawn"
  endedAt: string
}

export interface Finding {
  // Such as port:tcp/6379; empty for the host as a whole.
  object: string
  title: string
  severity: Severity
  value: string
  read: string
  firstSeen: string
  seenAt: string
  fingerprint: string
  // Given where it is not what the check expects.
  expected?: string
  // The last check could not look again.
  unconfirmed: boolean
  remedy: Remedy
  // When it becomes more severe by time alone.
  rises: { severity: Severity; at: string } | null
  acceptance: Acceptance | null
}

export interface Check {
  id: string
  title: string
  group: string
  outcome: "passed" | "finding" | "unknown" | "not_applicable"
  // Why it is unknown or does not apply; beside findings, why there may be more.
  reason: string
  read: string
  expected: string
  why: string
  findings: Finding[]
  // How many findings there are beyond those listed.
  more: Severities | null
}

export type ReportState = "checked" | "never" | "failed" | "off" | "old_agent" | "pending" | "revoked"
export type Checking = "" | "waiting" | "running"

// Report is what baseline.report.get answers: the last check of a host.
export interface Report {
  hostId: string
  state: ReportState
  checking: Checking
  // Empty before the first check that succeeded.
  checkedAt: string
  nextAt: string
  ruleSet: number
  failed: Attempt | null
  counts: Counts
  checks: Check[]
}

// Row is one host's report in short, as baseline.report.list answers it.
export interface Row {
  hostId: string
  hostName: string
  state: ReportState
  checking: Checking
  checkedAt: string
  lastSeenAt: string
  failed: Attempt | null
  counts: Counts
  worst: { title: string; severity: Severity; unconfirmed: boolean } | null
}
