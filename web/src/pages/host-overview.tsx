import { useId, type ReactNode } from "react"
import { useQuery } from "@tanstack/react-query"
import { Clock, Cpu, RefreshCw, ShieldCheck, ShieldOff } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Badge } from "darkraise-ui/components/badge"
import { Card, CardContent, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { Spinner } from "darkraise-ui/components/spinner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { ApiError, errorMessage, readAction, readResource } from "@/api/client"
import type { Host, UpdateStatus } from "@/api/types"
import { Attention } from "@/components/visual/attention"
import { Empty } from "@/components/visual/empty"
import { amount } from "@/components/visual/figures"
import { Gauge } from "@/components/visual/gauge"
import { InfoTip } from "@/components/visual/info-tip"
import { StatTile } from "@/components/visual/stat-tile"
import type { Status } from "@/components/visual/status"
import { StatusDonut } from "@/components/visual/status-donut"
import { StatusDot } from "@/components/visual/status-dot"
import { hostPath } from "@/lib/alerts"
import { stateVariant } from "@/lib/badges"
import { formatTime, formatUptime } from "@/lib/format"
import { useNeeds } from "@/lib/needs"
import { absence, tailscaleState } from "@/lib/not-installed"
import { focusableScroller } from "@/lib/table"
import { policyText } from "@/lib/update-policy"
import { isOlder, useControllerVersion } from "@/lib/versions"
import { DOCKER_MODULE, containerSegments, dockerKey, type DockerContainer, type DockerEngine } from "@/modules/docker/types"
import { FIREWALL_MODULE, statusQueryKey, type FirewallStatus } from "@/modules/firewall/types"
import type { Summary } from "@/modules/hostinfo/summary-page"
import { Tile, TileSkeleton } from "@/modules/system/tile"
import { SYSTEM_MODULE, type DockerState, type RebootState, type Updates } from "@/modules/system/types"
import { TAILSCALE_MODULE, type TailscaleStatus } from "@/modules/tailscale/types"
import { useCanOnHost } from "@/session/can"
import { MetricsSection } from "./host-metrics"
import { HostRemoval } from "./host-removal"
import { UpdateNowButton } from "./update-now-dialog"
import { UpdatePolicyButton } from "./update-policy-dialog"

const ROW = "grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-4"
const DASH = "—"

function OverviewCard({ title, children }: { title: string; children: ReactNode }) {
  const id = useId()
  return (
    <section aria-labelledby={id}>
      <Card>
        <CardHeader>
          <CardTitle>
            <h2 id={id}>{title}</h2>
          </CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">{children}</CardContent>
      </Card>
    </section>
  )
}

// Absent is a tool that the host does not have, or that does not run there: no
// failure of anything.
function Absent({ what, label, tip }: { what: string; label: string; tip?: string | null }) {
  return (
    <div className="flex items-center gap-1 text-sm">
      <StatusDot status="off" label={`${what}: ${label}`} />
      <span aria-hidden>{label}</span>
      {tip && <InfoTip label={`Why ${what.toLowerCase()} is unavailable`}>{tip}</InfoTip>}
    </div>
  )
}

function NoTailscale({ what, detail }: { what: string; detail: string }) {
  const state = tailscaleState(detail)
  if (state !== "stopped") return <Absent what={what} label={state === "missing" ? "Not installed" : "Not installed or not running"} />
  return (
    <div className="flex items-center gap-1 text-sm">
      <StatusDot status="warn" label={`${what}: Not running`} />
      <span aria-hidden>Not running</span>
      <InfoTip label={`Why ${what.toLowerCase()} is unavailable`}>{detail}</InfoTip>
    </div>
  )
}

// Unavailable is a read or module that gives a tile nothing to show: the
// error icon, and the reason behind a tip.
function Unavailable({ what, reason }: { what: string; reason: string | null }) {
  return (
    <div className="flex items-center gap-1 text-sm">
      <StatusDot status="error" label={`${what} unavailable`} />
      <span aria-hidden>Unavailable</span>
      {reason !== null && <InfoTip label={`Why ${what.toLowerCase()} is unavailable`}>{reason}</InfoTip>}
    </div>
  )
}

function Muted({ children }: { children: ReactNode }) {
  return <p className="text-muted-foreground text-sm">{children}</p>
}

function lastSeen(host: Host): string {
  return host.lastSeenAt === null ? "Never seen" : `Last seen ${formatTime(host.lastSeenAt)}`
}

// The first row: memory, disk and swap gauges, then load per core and uptime,
// all from one hostinfo summary read; offline, last seen stands in for them.
function FigureRow({ host }: { host: Host }) {
  const summary = useQuery({
    queryKey: ["resource", host.id, "hostinfo.summary"],
    queryFn: () => readResource<Summary>(host.id, "hostinfo", "summary"),
    enabled: host.online,
  })
  const seen = <Muted>{lastSeen(host)}</Muted>
  const s = summary.data
  const gauge = (title: string, figure: (s: Summary) => ReactNode) => (
    <Tile title={title} greyed={!host.online}>
      {!host.online && seen}
      {host.online && summary.isPending && <TileSkeleton />}
      {host.online && summary.isError && <Unavailable what={title} reason={errorMessage(summary.error)} />}
      {host.online && s !== undefined && <div className="flex justify-center">{figure(s)}</div>}
    </Tile>
  )
  const whole = s?.load.ofMachine === true
  const load = !host.online || s === undefined || (!whole && s.cpu.logicalCount <= 0) ? DASH : (whole ? s.load.one : s.load.one / s.cpu.logicalCount).toFixed(2)
  return (
    <div className={ROW}>
      {gauge("Memory", ({ memory: m }) => <Gauge {...amount(m.totalBytes - m.availableBytes, m.totalBytes)} label="Memory" titled />)}
      {gauge("Disk", ({ rootFs: d }) => <Gauge {...amount(d.totalBytes - d.availableBytes, d.totalBytes)} label="Disk" titled />)}
      {gauge("Swap", ({ swap: w }) =>
        w.totalBytes === 0 ? <Muted>No swap</Muted> : <Gauge {...amount(w.totalBytes - w.freeBytes, w.totalBytes)} label="Swap" titled />,
      )}
      <div className="flex flex-col gap-4">
        <StatTile icon={Cpu} figure={load} caption={whole ? "Load of the whole machine" : "Load per core"} />
        <StatTile icon={Clock} figure={!host.online || s === undefined ? DASH : formatUptime(s.uptimeSeconds)} caption="Uptime" />
      </div>
    </div>
  )
}

type ModuleGate = { kind: "absent" } | { kind: "off" } | { kind: "unavailable"; reason: string | null } | { kind: "on" }

function gate(host: Host, id: string): ModuleGate {
  const m = host.modules.find((x) => x.id === id)
  if (m === undefined) return { kind: "absent" }
  if (!m.enabled) return { kind: "off" }
  if (!m.available) return { kind: "unavailable", reason: m.reason }
  return { kind: "on" }
}

// GatedTile is one service tile. It is a region in every state, so the row
// keeps its shape: offline, not enabled, unavailable, loading, failed or read.
// Offline, a value read earlier in the session stays with the offline pill.
function GatedTile({
  host,
  module,
  page = module,
  title,
  absent,
  status,
  offlineStatus,
  read,
  children,
}: {
  host: Host
  module: string
  // Where its title leads, below the host's address.
  page?: string
  title: string
  absent?: ReactNode
  status?: { status: Status; label: string }
  offlineStatus?: { status: Status; label: string }
  read: { pending: boolean; error: unknown; known: boolean }
  children?: ReactNode
}) {
  const g = gate(host, module)
  const lacks = g.kind === "unavailable" ? absence(g.reason) : null
  let body: ReactNode
  let pill: { status: Status; label: string } | undefined
  if (!host.online) {
    body = read.known ? children : <Muted>{lastSeen(host)}</Muted>
    pill = read.known ? (offlineStatus ?? status) : undefined
  } else if (g.kind === "absent") body = absent ?? <Muted>Not enabled</Muted>
  else if (g.kind === "off") body = <Muted>Not enabled</Muted>
  else if (g.kind === "unavailable" && lacks !== null) body = <Absent what={title} label={lacks} tip={g.reason} />
  else if (g.kind === "unavailable") body = <Unavailable what={title} reason={g.reason} />
  else if (read.pending) body = <TileSkeleton />
  else if (read.error instanceof ApiError && read.error.code === "tailscale.unavailable") body = <NoTailscale what={title} detail={read.error.message} />
  else if (read.error !== null) body = <Unavailable what={title} reason={errorMessage(read.error)} />
  else {
    body = children
    pill = status
  }
  return (
    <Tile title={title} to={g.kind === "on" || g.kind === "unavailable" ? `${hostPath(host.id)}/${page}` : undefined} status={pill} greyed={!host.online}>
      {body}
    </Tile>
  )
}

function readable(host: Host, module: string): boolean {
  return host.online && gate(host, module).kind === "on"
}

function UpdatesTile({ host }: { host: Host }) {
  const enabled = readable(host, "system")
  const updates = useQuery({ queryKey: ["resource", host.id, "system.updates"], queryFn: () => readResource<Updates>(host.id, "system", "updates"), enabled })
  const reboot = useQuery({ queryKey: ["resource", host.id, "system.reboot"], queryFn: () => readResource<RebootState>(host.id, "system", "reboot"), enabled })
  const u = updates.data
  const security = u?.upgradable.filter((p) => p.security).length ?? 0
  return (
    <GatedTile
      host={host}
      module="system"
      page="system/updates"
      title="Updates"
      absent={
        <div className="flex flex-col items-start gap-1 text-sm">
          <span>Agent update needed</span>
          <span className="text-muted-foreground">This agent predates package management.</span>
        </div>
      }
      status={reboot.data?.required ? { status: "warn", label: "Reboot needed" } : security > 0 ? { status: "warn", label: "Security updates" } : undefined}
      read={{ pending: updates.isPending, error: updates.error, known: u !== undefined }}
    >
      {u !== undefined && (
        <div className="flex flex-wrap items-baseline gap-x-4 gap-y-1">
          <span>
            <span className="font-mono text-2xl font-semibold tabular-nums">{u.upgradable.length}</span> <span className="text-muted-foreground text-sm">pending</span>
          </span>
          <span>
            <span className="font-mono text-2xl font-semibold tabular-nums">{security}</span>{" "}
            <span className="text-muted-foreground text-sm">security</span>
          </span>
        </div>
      )}
    </GatedTile>
  )
}

function DockerTile({ host }: { host: Host }) {
  // The module's own reads start a Docker that somebody has stopped; this one says
  // that it is. Without its answer they are made all the same.
  const asks = readable(host, DOCKER_MODULE) && readable(host, SYSTEM_MODULE)
  const daemon = useQuery({
    queryKey: ["resource", host.id, "system.docker"],
    queryFn: () => readResource<DockerState>(host.id, SYSTEM_MODULE, "docker"),
    enabled: asks,
  })
  const stopped = asks && daemon.data?.running === false
  const reads = readable(host, DOCKER_MODULE) && !stopped && !(asks && daemon.isPending)
  const containers = useQuery({
    queryKey: dockerKey(host.id, "containers"),
    queryFn: () => readResource<{ containers: DockerContainer[] }>(host.id, DOCKER_MODULE, "containers"),
    enabled: reads,
  })
  const engine = useQuery({
    queryKey: dockerKey(host.id, "engine"),
    queryFn: () => readResource<DockerEngine>(host.id, DOCKER_MODULE, "engine"),
    enabled: reads,
  })
  const issue = engine.data?.composeIssue
  if (stopped) {
    return (
      <GatedTile host={host} module={DOCKER_MODULE} title="Docker" read={{ pending: false, error: null, known: true }}>
        <Absent what="Docker" label="Not running" />
      </GatedTile>
    )
  }
  return (
    <GatedTile host={host} module={DOCKER_MODULE} title="Docker" read={{ pending: containers.isPending, error: containers.error, known: containers.data !== undefined }}>
      {containers.data !== undefined && <StatusDonut label="Containers" segments={containerSegments(containers.data.containers)} />}
      {issue !== undefined && (
        <p className="flex items-center gap-1 text-sm">
          <StatusDot status="warn" label="Warning" />
          Compose cannot run
          <InfoTip label="Why Compose cannot run">{issue.command === undefined ? issue.reason : `${issue.reason}. Run on the host: ${issue.command}`}</InfoTip>
        </p>
      )}
    </GatedTile>
  )
}

function FirewallTile({ host }: { host: Host }) {
  const status = useQuery({
    queryKey: statusQueryKey(host.id),
    queryFn: () => readResource<FirewallStatus>(host.id, FIREWALL_MODULE, "status"),
    enabled: readable(host, FIREWALL_MODULE),
  })
  const f = status.data
  const pill: { status: Status; label: string } | undefined =
    f === undefined ? undefined : !f.supported ? { status: "error", label: "Unsupported" } : f.active ? { status: "ok", label: "Active" } : { status: "warn", label: "Inactive" }
  const Shield = f?.active ? ShieldCheck : ShieldOff
  return (
    <GatedTile
      host={host}
      module={FIREWALL_MODULE}
      title="Firewall"
      status={pill}
      offlineStatus={{ status: "off", label: "Last known" }}
      read={{ pending: status.isPending, error: status.error, known: f !== undefined }}
    >
      {f !== undefined && (
        <span className="flex items-center gap-2 text-sm">
          <Shield aria-hidden className={f.active ? "text-success-text size-5" : "text-muted-foreground size-5"} />
          <span className="font-mono tabular-nums">{f.rules.length}</span> {f.rules.length === 1 ? "rule" : "rules"}
        </span>
      )}
    </GatedTile>
  )
}

function tailscalePill(state: string): { status: Status; label: string } {
  switch (state) {
    case "Running":
      return { status: "ok", label: "Connected" }
    case "NeedsLogin":
    case "NeedsMachineAuth":
      return { status: "warn", label: "Needs login" }
    case "Stopped":
      return { status: "off", label: "Stopped" }
    default:
      return { status: "info", label: state }
  }
}

function TailscaleTile({ host }: { host: Host }) {
  const status = useQuery({
    queryKey: ["resource", host.id, "tailscale.status"],
    queryFn: () => readResource<TailscaleStatus>(host.id, TAILSCALE_MODULE, "status"),
    enabled: readable(host, TAILSCALE_MODULE),
  })
  const t = status.data
  return (
    <GatedTile
      host={host}
      module={TAILSCALE_MODULE}
      title="Tailscale"
      status={t === undefined ? undefined : tailscalePill(t.backendState)}
      offlineStatus={{ status: "off", label: "Unknown" }}
      read={{ pending: status.isPending, error: status.error, known: t !== undefined }}
    >
      {t !== undefined && <span className="font-mono text-sm tabular-nums break-all">{t.self?.addresses[0] ?? DASH}</span>}
    </GatedTile>
  )
}

// dialled is what the page says of the address an agent dials; the agent of the
// controller's own host need not say one.
function dialled({ controllerAddress, state, isLocal }: Host): string | null {
  if (typeof controllerAddress === "string") return `Dials ${controllerAddress}`
  return controllerAddress === null && state === "enrolled" && !isLocal ? "Does not say which address it dials" : null
}

// AgentTile folds the agent's facts and its update actions into one tile.
function AgentTile({ host }: { host: Host }) {
  const admin = useCanOnHost("admin")
  const dials = admin ? dialled(host) : null
  const policy = admin ? policyText(host) : null
  const own = useControllerVersion()
  const behind = own !== null && host.agentVersion !== null && isOlder(host.agentVersion, own)
  return (
    <Tile
      title="Agent"
      status={
        !host.supported && host.agentVersion !== null
          ? { status: "error", label: "Unsupported" }
          : behind
            ? { status: "warn", label: "Older than the controller" }
            : undefined
      }
      actions={
        admin && (
          <>
            <UpdateNowButton host={host} label="Update agent" size="sm" quiet={!behind} disabled={!host.online} />
            <UpdatePolicyButton host={host} label="Change policy" size="sm" />
          </>
        )
      }
    >
      <span className="font-mono text-sm tabular-nums break-all">{host.agentVersion ?? "Not reported"}</span>
      {!host.isLocal && own !== null && own === host.agentVersion && <span className="text-muted-foreground text-sm">The controller runs the same</span>}
      {host.protocolVersion !== null && <span className="text-muted-foreground text-sm">{`Protocol ${host.protocolVersion}`}</span>}
      {policy !== null && <span className="text-muted-foreground text-sm">{policy}</span>}
      {dials !== null && <span className="text-muted-foreground text-sm wrap-anywhere">{dials}</span>}
    </Tile>
  )
}

function UpdateHistory({ hostId }: { hostId: string }) {
  const status = useQuery({
    queryKey: ["update-status", hostId],
    queryFn: () => readAction<UpdateStatus>("core.update.status", 1, {}, hostId),
  })
  if (status.isPending) return <Spinner aria-label="Loading the update history" />
  if (status.isError) {
    return (
      <Alert variant="destructive" role="alert">
        <AlertDescription>{errorMessage(status.error)}</AlertDescription>
      </Alert>
    )
  }
  if (status.data.transactions.length === 0) return <Empty icon={RefreshCw} title="No updates yet" />
  return (
    <div className="@container">
      <div className="hidden overflow-x-auto @min-[40rem]:block">
        {/* darkraise-ui lets table cells break anywhere, so without a minimum width
            a narrow table squeezes its words apart instead of scrolling. */}
        <Table aria-label="Update history" className="min-w-[40rem]" ref={focusableScroller("Update history")}>
          <TableHeader>
            <TableRow>
              <TableHead>Started</TableHead>
              <TableHead>Kind</TableHead>
              <TableHead>Version</TableHead>
              <TableHead>State</TableHead>
              <TableHead>Error</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {status.data.transactions.map((t) => (
              <TableRow key={t.id}>
                <TableCell>{formatTime(t.startedAt)}</TableCell>
                <TableCell className="whitespace-nowrap">{t.kind}</TableCell>
                <TableCell className="whitespace-normal break-all">{`${t.fromVersion} → ${t.toVersion}`}</TableCell>
                <TableCell className="whitespace-nowrap">
                  <Badge variant={stateVariant(t.state)} size="sm">
                    {t.state}
                  </Badge>
                </TableCell>
                <TableCell>{t.error?.message ?? "—"}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
      <ul aria-label="Update history" className="flex flex-col divide-y rounded-md border @min-[40rem]:hidden">
        {status.data.transactions.map((t) => (
          <li key={t.id} className="flex flex-col gap-1 px-3 py-2">
            <div className="flex flex-wrap items-center gap-2">
              <Badge variant={stateVariant(t.state)} size="sm">
                {t.state}
              </Badge>
              <span className="break-all">{`${t.fromVersion} → ${t.toVersion}`}</span>
            </div>
            <p className="text-xs text-muted-foreground">{`${formatTime(t.startedAt)} · ${t.kind}`}</p>
            {t.error !== null && <p className="text-sm wrap-anywhere">{`Error: ${t.error.message}`}</p>}
          </li>
        ))}
      </ul>
    </div>
  )
}

export function HostOverview({ host }: { host: Host }) {
  const admin = useCanOnHost("admin")
  return (
    <div className="flex flex-col gap-4">
      {/* The tiles are h3s under the page's h1; this keeps the levels from skipping one. */}
      <h2 className="sr-only">Overview</h2>
      <Attention {...useNeeds(host)} reads={host.state === "enrolled" && host.online} />
      <FigureRow host={host} />
      <div className={ROW}>
        <UpdatesTile host={host} />
        <DockerTile host={host} />
        <div className="flex flex-col gap-4">
          <FirewallTile host={host} />
          <TailscaleTile host={host} />
        </div>
        <AgentTile host={host} />
      </div>
      <MetricsSection host={host} />
      <OverviewCard title="Agent update history">
        {host.online ? (
          <UpdateHistory hostId={host.id} />
        ) : (
          <p className="text-sm text-muted-foreground">The update history is unavailable while the host is offline.</p>
        )}
      </OverviewCard>
      {admin && (
        <OverviewCard title="Enrollment and removal">
          {host.isLocal ? (
            <p className="text-sm text-muted-foreground">The controller's own host cannot be revoked, deleted or given a new enrollment token.</p>
          ) : (
            <div className="flex flex-wrap gap-2">
              <HostRemoval host={host} />
            </div>
          )}
        </OverviewCard>
      )}
    </div>
  )
}
