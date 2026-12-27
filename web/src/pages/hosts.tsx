import { Link, useSearchParams } from "react-router"
import { useQuery } from "@tanstack/react-query"
import { RotateCcw, Server } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { SegmentGroup, SegmentGroupIndicator, SegmentGroupItem } from "darkraise-ui/components/segment-group"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { HOSTS_QUERY_KEY, errorMessage, listHosts } from "@/api/client"
import { NoHosts } from "@/components/no-hosts"
import { NeedList } from "@/components/visual/attention"
import { Empty } from "@/components/visual/empty"
import { InfoTip } from "@/components/visual/info-tip"
import { SectionHeader } from "@/components/visual/section-header"
import { SkeletonTiles } from "@/components/visual/skeleton-tiles"
import { StatusPill } from "@/components/visual/status-pill"
import { formatTime } from "@/lib/format"
import { useFleetNeeds } from "@/lib/needs"
import { usePageTitle } from "@/lib/page-title"
import { useSeenHosts } from "@/lib/seen-hosts"
import { STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE, STACKED_WIDE_CELL } from "@/lib/table"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"
import { CreateHostDialog } from "./create-host-dialog"
import { HostCard, HostNeeds, MemoryCell } from "./host-card"
import { hostStatus } from "./host-status"

type View = "cards" | "table"

const GRID = "grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-4"

function HostsBody({ view }: { view: View }) {
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const { none } = useSeenHosts()
  if (none) return <NoHosts />
  if (hosts.isPending) return <SkeletonTiles count={4} label="Loading the hosts" />
  if (hosts.isError) {
    return (
      <div className="flex flex-col items-start gap-2">
        <Alert variant="destructive" role="alert">
          <AlertDescription>{errorMessage(hosts.error)}</AlertDescription>
        </Alert>
        <Button size="sm" variant="outline" onClick={() => void hosts.refetch()}>
          <RotateCcw aria-hidden />
          Retry
        </Button>
      </div>
    )
  }
  if (hosts.data.hosts.length === 0) {
    return <Empty icon={Server} title="No hosts yet" description="Add host enrolls the first server." heading="Host list" />
  }
  if (view === "cards") {
    return (
      <section aria-label="Host list" className={GRID}>
        {hosts.data.hosts.map((h) => (
          <HostCard key={h.id} host={h} />
        ))}
      </section>
    )
  }
  return (
    <div className={STACKED_FRAME}>
      <Table className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Host</TableHead>
            <TableHead>Status</TableHead>
            <TableHead>Attention</TableHead>
            <TableHead>System</TableHead>
            <TableHead>Memory</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {hosts.data.hosts.map((h) => (
            <TableRow key={h.id} className={STACKED_ROW}>
              <TableCell className="max-w-48 @max-3xl:h-auto @max-3xl:max-w-none @max-3xl:p-0">
                <div className="flex flex-col items-start gap-1">
                  <Link
                    to={`/hosts/${encodeURIComponent(h.id)}`}
                    title={h.name}
                    className="block max-w-full truncate font-medium underline underline-offset-4"
                  >
                    {h.name}
                  </Link>
                  {h.isLocal && (
                    <Badge variant="secondary" size="sm">
                      This controller
                    </Badge>
                  )}
                </div>
              </TableCell>
              <TableCell data-label="Status" className={STACKED_CELL}>
                <div className="flex flex-col items-start gap-1 @max-3xl:items-end">
                  <StatusPill {...hostStatus(h)} />
                  {h.state === "enrolled" && !h.online && (
                    <span className="text-xs text-muted-foreground">{h.lastSeenAt === null ? "Never seen" : `Last seen ${formatTime(h.lastSeenAt)}`}</span>
                  )}
                  {!h.supported && h.agentVersion !== null && <StatusPill status="error" label="Unsupported" />}
                  {h.ingestion !== null && !h.ingestion.ok && (
                    <span className="inline-flex items-center">
                      <StatusPill status="warn" label="Journal ingestion failing" />
                      {h.ingestion.error !== null && <InfoTip label="Why journal ingestion fails">{h.ingestion.error}</InfoTip>}
                    </span>
                  )}
                </div>
              </TableCell>
              <TableCell data-label="Attention" className={`min-w-56 whitespace-normal ${STACKED_WIDE_CELL}`}>
                <HostNeeds host={h} />
              </TableCell>
              <TableCell data-label="System" className={STACKED_CELL}>{h.os === null || h.arch === null ? "—" : `${h.os} · ${h.arch}`}</TableCell>
              <TableCell className="min-w-40 @max-3xl:h-auto @max-3xl:p-0">
                <MemoryCell host={h} />
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

// FleetNeeds is what fires for no host, and so stands on no card.
function FleetNeeds() {
  const { hosts } = useSeenHosts()
  const needs = useFleetNeeds(hosts.some((h) => h.state === "enrolled"))
  return needs.length === 0 ? null : <NeedList needs={needs} />
}

export function HostsPage() {
  usePageTitle("Hosts")
  const admin = isAdmin(useSession().session)
  const [params, setParams] = useSearchParams()
  const view: View = params.get("view") === "table" ? "table" : "cards"
  function choose(next: string) {
    if (next !== "cards" && next !== "table") return
    setParams(
      (prev) => {
        const out = new URLSearchParams(prev)
        if (next === "table") out.set("view", "table")
        else out.delete("view")
        return out
      },
      { replace: true },
    )
  }
  return (
    <div className="flex flex-col gap-6">
      <SectionHeader
        level={1}
        icon={Server}
        title="Hosts"
        actions={
          <>
            <SegmentGroup value={view} onValueChange={choose} aria-label="View" variant="outline">
              <SegmentGroupIndicator />
              <SegmentGroupItem value="cards">Cards</SegmentGroupItem>
              <SegmentGroupItem value="table">Table</SegmentGroupItem>
            </SegmentGroup>
            {admin && <CreateHostDialog />}
          </>
        }
      />
      <FleetNeeds />
      <HostsBody view={view} />
    </div>
  )
}
