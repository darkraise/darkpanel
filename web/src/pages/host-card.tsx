import { Link } from "react-router"
import { useQuery } from "@tanstack/react-query"
import { Server } from "lucide-react"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { errorMessage, readResource } from "@/api/client"
import type { Host } from "@/api/types"
import { Attention } from "@/components/visual/attention"
import { InfoTip } from "@/components/visual/info-tip"
import { ResourceCard } from "@/components/visual/resource-card"
import { StatusDot } from "@/components/visual/status-dot"
import { StatusPill } from "@/components/visual/status-pill"
import { amount } from "@/components/visual/figures"
import { UsageBar } from "@/components/visual/usage-bar"
import { formatTime } from "@/lib/format"
import { lane } from "@/lib/lane"
import { useNeeds } from "@/lib/needs"
import type { Summary } from "@/modules/hostinfo/summary-page"
import { hostStatus } from "./host-status"

type Usage = Pick<Summary, "memory" | "rootFs">

// A fleet of slow agents must not open one request per card at once: summary reads share
// six slots across the page. What a host has to work out waits in a lane of its own.
const usageLane = lane(6, 5000, "The host information read timed out after 5 seconds.")
const needsLane = lane(3, 20_000, "The read timed out after 20 seconds.")

// BytesBar is a bar of bytes used of a total.
function BytesBar({ used, total, label }: { used: number; total: number; label: string }) {
  const { value, max, ...rest } = amount(used, total)
  return <UsageBar used={value} total={max} label={label} {...rest} />
}

function useUsage(hostId: string) {
  return useQuery({
    queryKey: ["resource", hostId, "hostinfo.summary"],
    queryFn: ({ signal }) => usageLane((s) => readResource<Usage>(hostId, "hostinfo", "summary", s), signal),
    staleTime: 30_000,
    refetchInterval: 60_000,
    retry: false,
  })
}

function UsageError({ error }: { error: unknown }) {
  return (
    <div className="flex items-center gap-1 text-sm">
      <StatusDot status="error" label="Host information unavailable" />
      <span aria-hidden>Usage unavailable</span>
      <InfoTip label="Why unavailable">{errorMessage(error)}</InfoTip>
    </div>
  )
}

const memoryBar = (memory: Usage["memory"]) => (
  <BytesBar used={memory.totalBytes - memory.availableBytes} total={memory.totalBytes} label="Memory" />
)

function UsageFigures({ hostId }: { hostId: string }) {
  const usage = useUsage(hostId)
  if (usage.isPending) {
    return (
      <div aria-busy="true" className="flex flex-col gap-3">
        <span className="sr-only">Loading the usage</span>
        <Skeleton className="h-6 w-full" />
        <Skeleton className="h-6 w-full" />
      </div>
    )
  }
  if (usage.isError) return <UsageError error={usage.error} />
  const { memory, rootFs } = usage.data
  return (
    <>
      {memoryBar(memory)}
      <BytesBar used={rootFs.totalBytes - rootFs.availableBytes} total={rootFs.totalBytes} label="Disk" />
    </>
  )
}

function LiveMemory({ hostId }: { hostId: string }) {
  const usage = useUsage(hostId)
  if (usage.isPending) {
    return (
      <div aria-busy="true">
        <span className="sr-only">Loading the usage</span>
        <Skeleton className="h-6 w-full" />
      </div>
    )
  }
  if (usage.isError) return <UsageError error={usage.error} />
  return memoryBar(usage.data.memory)
}

export function MemoryCell({ host }: { host: Host }) {
  if (host.state !== "enrolled" || !host.online) return <span className="text-muted-foreground">—</span>
  return <LiveMemory hostId={host.id} />
}

export function HostNeeds({ host }: { host: Host }) {
  return <Attention {...useNeeds(host, needsLane)} reads={host.state === "enrolled" && host.online} />
}

export function HostCard({ host }: { host: Host }) {
  const reads = host.state === "enrolled" && host.online
  return (
    <ResourceCard
      icon={Server}
      title={host.name}
      status={hostStatus(host)}
      actions={
        <Button asChild variant="outline" size="sm">
          <Link to={`/hosts/${encodeURIComponent(host.id)}`} aria-label={`Open ${host.name}`}>
            Open
          </Link>
        </Button>
      }
      figures={
        <>
          <div className="flex flex-wrap items-center gap-1">
            {host.os !== null && <Badge variant="outline">{host.os}</Badge>}
            {host.arch !== null && <Badge variant="outline">{host.arch}</Badge>}
            {host.isLocal && <Badge variant="secondary">This controller</Badge>}
            {!host.supported && host.agentVersion !== null && <StatusPill status="error" label="Unsupported" />}
            {host.ingestion !== null && !host.ingestion.ok && (
              <span className="inline-flex items-center">
                <StatusPill status="warn" label="Journal ingestion failing" />
                {host.ingestion.error !== null && <InfoTip label="Why journal ingestion fails">{host.ingestion.error}</InfoTip>}
              </span>
            )}
          </div>
          <HostNeeds host={host} />
          {reads ? (
            <UsageFigures hostId={host.id} />
          ) : (
            <span className="text-muted-foreground text-sm">
              {host.lastSeenAt === null ? "Never seen" : `Last seen ${formatTime(host.lastSeenAt)}`}
            </span>
          )}
        </>
      }
    />
  )
}
