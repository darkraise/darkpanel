// The controller API's JSON shapes (spec section 12).
export type Scope = "read" | "operate" | "admin"
export type Role = "admin" | "member"
export interface User { id: string; username: string; role: Role; state: string; createdAt: string }
// allHosts is the scope the session holds on every host: admin for an admin, "" when no grant covers them all.
export interface SessionUser extends User { allHosts: Scope | "" }
export interface TokenInfo { id: string; name: string; scope: string; createdAt: string; expiresAt: string; lastUsedAt: string | null; revokedAt: string | null }
export interface NewToken extends TokenInfo { token: string }
export interface TokenList { tokens: TokenInfo[] }
export interface Session { user: SessionUser; csrfToken: string | null; expiresAt: string | null; token: TokenInfo | null }
export interface ModuleState { id: string; version: number; enabled: boolean; available: boolean; reason: string | null; checkedAt: string | null }
export type HostState = "pending" | "enrolled" | "revoked"
// scope is what the caller may do on the host. controllerAddress is where its agent dials the controller:
// null below admin and while the agent does not say it, left out by a controller that does not know it. updatePolicy is null below admin.
export interface Host { id: string; name: string; scope: Scope | ""; isLocal: boolean; state: HostState; online: boolean; lastSeenAt: string | null; agentVersion: string | null; protocolVersion: number | null; os: string | null; arch: string | null; supported: boolean; modules: ModuleState[]; ingestion: { ok: boolean; since: string; error: string | null } | null; controllerAddress?: string | null; updatePolicy?: { channel: Channel; schedule: { days: string[]; time: string } | null } | null }
export interface ErrorDetail { code: string; message: string }
export interface EnrollmentGrant { host: Host; token: string; expiresAt: string; bundle?: string }
export type Channel = "stable" | "beta"
export interface UpdateSchedule { days: string[]; time: string }
export interface UpdatePolicy { hostId: string; channel: Channel; schedule: UpdateSchedule | null }
export interface UpdateTransaction { id: string; operationId: string; parentId: string | null; kind: "update" | "rollback"; fromVersion: string; toVersion: string; targetVersion: string; state: string; error: ErrorDetail | null; startedAt: string; updatedAt: string }
export interface UpdateStatus { transactions: UpdateTransaction[] }
export interface RolloutHost { hostId: string; position: number; state: string; planId: string | null; operationId: string | null; error: ErrorDetail | null }
export interface Rollout { id: string; version: string; channel: Channel; state: string; error: ErrorDetail | null; createdAt: string; updatedAt: string; hosts: RolloutHost[] }
export interface RolloutList { rollouts: Rollout[] }
export interface HostList { hosts: Host[] }
export interface DiffLine { op: string; text: string }
export interface Guard { id: string; ok: boolean; message: string; overridable: boolean; overridden: boolean }
export interface Plan { planId: string; hostId: string | null; action: string; version: number; inputHash: string; diff: DiffLine[]; guards: Guard[]; expiresAt: string; confirmation: string | null }
export interface ChangeError { code: string; message: string; cause?: string }
export interface Change<O = unknown> { id: string; hostId: string | null; action: string; object?: string; version: number; class: string; state: string; actor: string; createdAt: string; updatedAt: string; revertDeadline: string | null; output: O | null; error: ChangeError | null; compensatedBy: string | null; parentChangeId: string | null; owner: string | null; repairedBy: string | null; repairOutcome: string | null; override: unknown; noUndo?: boolean; nothingLeft?: boolean; needsAdmin?: boolean }
// The lifecycle shapes of spec 1.3's wire contract.
export interface StateDoc { state: unknown; version?: unknown }
export type EffectKind = "create" | "modify" | "delete"
export type EffectState = "intended" | "made" | "skipped" | "unresolved" | "undoing" | "undone" | "accepted" | "abandoned"
export type Resolution = "accept" | "reconcile"
export interface Effect { changeId: string; seq: number; kind: EffectKind; resource: string; local: boolean; inverseLocal: boolean; commitBy: string | null; state: EffectState; reason: string; before: StateDoc; after: StateDoc | null; post: StateDoc | null; undoTo: StateDoc | null; undoResource: string; current: StateDoc | null; resolution: string; resolvedBy: string; resolvedAt: string | null }
export interface Candidate { resource: string; state: StateDoc }
export interface Observation { current: StateDoc; resource: string; matches: number; candidates: Candidate[] | null; exclusive: boolean }
export interface ObserveResult { effect: Effect; observation: Observation; allowed: Resolution[] | null }
// A step's action is core.ActionRef, which the controller encodes as one "<name>/v<version>" string.
export interface Step { id: string; ordinal: number; host: string; action: string; state: string; attempt: number; childChangeId: string; earlierChildChangeIds: string[] | null; childDeadline: string | null; error: ChangeError | null }
export type RepairBody = { input?: Record<string, unknown> } | { step: string; as: "reverted" | "applied" }
export interface RepairResult { change?: Change; plan?: Plan }
export interface ReleaseResult { change: Change; abandoned: Effect[] }
export interface ActionAvailability { name: string; available: boolean; reason: string | null }
export interface ModuleAvailability { module: string; available: boolean; reason: string | null; actions: ActionAvailability[] }
export interface AuditEntry { id: string; at: string; actor: string; hostId: string | null; action: string; version: number; phase: string; changeId: string | null; input: unknown; result: string; errorCode: string | null; source: string | null; object?: string | null }
export interface AuditList { entries: AuditEntry[]; nextBefore: string | null }
export interface ListenerState { tailscaleBound: boolean; message: string }
export interface FieldError { path: string; message: string }
export interface Problem { type: string; title: string; status: number; detail: string; code: string; errors?: FieldError[] }
// The user and group shapes of the M10 access actions.
export type GrantRole = "viewer" | "operator"
// target is "*" for every host, else a host group's id.
export interface Grant { role: GrantRole; target: string }
export type SignInMethod = "password" | "oidc" | "tailscale"
export interface DirectoryUser { id: string; username: string; role: Role; state: string; createdAt: string; disabled: boolean; grants: Grant[]; email: string; tailnetLogin: string; signIn: SignInMethod[]; inviteExpiresAt: string | null }
export interface Directory { users: DirectoryUser[] }
export interface HostGroup { id: string; name: string; hostIds: string[]; hostCount: number; grantCount: number; createdAt: string }
export interface GroupList { groups: HostGroup[] }
export interface Invitation { user: User; token: string; expiresAt: string }
export interface OIDCSettings { issuer: string; clientId: string; displayName: string; redirectBase: string; requireTotp: boolean; clientSecretSet: boolean }
export interface TailscaleSettings { enabled: boolean; requireTotp: boolean }
export interface SignInSettings { oidc: OIDCSettings | null; tailscale: TailscaleSettings }
export interface SignInMethods { oidc: { displayName: string } | null; tailscale: boolean }
export interface TailscaleMatch { username: string; loginName: string; nodeName: string; remembered: boolean; codeReady: boolean }
// TailscaleCodeStep is the Continue-as answer while the code step waits;
// remember is true when a right code will remember the node.
export interface TailscaleCodeStep { totp: true; remember: boolean }
export interface TailnetDevice { stableId: string; nodeName: string; rememberedAt: string; lastUsedAt: string }
export type ChannelKind = "ntfy" | "telegram" | "discord" | "email" | "webhook"
export type Severity = "info" | "warning" | "critical"
export interface Delivery { state: "sent" | "failed"; at: string; error?: string }
export interface NotifyChannel {
  id: string; kind: ChannelKind; name: string; minSeverity: Severity; kinds: string[]; groupIds: string[]; enabled: boolean; createdAt: string
  ntfy?: { server: string; topic: string; tokenSet: boolean } | null
  telegram?: { chatId: string } | null
  discord?: Record<string, never> | null
  email?: { host: string; port: number; security: "starttls" | "tls" | "none"; username: string; passwordSet: boolean; from: string; recipients: string[] } | null
  webhook?: { url: string; secretSet: boolean } | null
  lastDelivery: Delivery | null
}
export interface ChannelList { channels: NotifyChannel[] }
export interface ChannelTestResult { delivered: boolean; code: string }
export interface EnrollmentStart { username: string; secret: string; uri: string; expiresAt: string }
export type AlertMetric = "cpu" | "memory" | "swap" | "disk" | "load" | "offline"
export type AlertSeverity = "warning" | "critical"
export interface AlertRule {
  id: string; name: string; metric: AlertMetric; comparator: ">" | "<"; threshold: number; durationMin: number; severity: AlertSeverity
  target: string; targetName: string; enabled: boolean; createdAt: string; updatedAt: string
}
export interface AlertRuleList { rules: AlertRule[] }
export interface FiredAlert {
  ruleId: string; ruleName: string; metric: AlertMetric; severity: AlertSeverity; hostId: string; hostName: string; subject: string
  state: "firing" | "resolved"; since: string; value: number
}
export interface AlertList { alerts: FiredAlert[] }
export type MetricsRange = "1h" | "24h" | "7d" | "30d" | "90d"
export interface MetricsPoint {
  ts: string; cpu: number; memUsed: number; memTotal: number; swapUsed: number; swapTotal: number; load1: number; load5: number; load15: number
  fs: { mount: string; used: number; total: number }[]; net: { iface: string; rxBps: number; txBps: number }[]
}
export interface PollStatus { lastOk: string | null; lastErrorCode: string | null; lastErrorAt: string | null; clockSkewS: number | null }
export interface MetricsHistory { hostId: string; range: MetricsRange; resolution: "1m" | "1h"; points: MetricsPoint[]; status: PollStatus | null }

// ComposeIssue is why no Compose action can run on a host, and the command that
// puts it right where one does. Older agents do not answer it.
export interface ComposeIssue {
  reason: string
  command?: string
}
