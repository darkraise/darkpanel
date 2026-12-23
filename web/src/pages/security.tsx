import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { ShieldCheck } from "lucide-react"
import { ApiError, HOSTS_QUERY_KEY, listHosts, readAction } from "@/api/client"
import { ReadState } from "@/components/section"
import { SectionHeader } from "@/components/visual/section-header"
import { usePageTitle } from "@/lib/page-title"
import { useFailure } from "@/lib/use-failure"
import { BASELINE_QUERY_KEY } from "@/modules/baseline/baseline"
import { FleetLoading, FleetView, NoHosts } from "@/modules/baseline/fleet-view"
import type { Row } from "@/modules/baseline/types"
import { isAdmin } from "@/session/can"
import { useSession } from "@/session/use-session"

const REFRESH_MS = 60_000

function Fleet() {
  const { session } = useSession()
  const [filter, setFilter] = useState("")
  const hosts = useQuery({ queryKey: HOSTS_QUERY_KEY, queryFn: listHosts })
  const failure = useFailure(hosts)
  // Who has no host is refused the list of them, and would be refused the reports.
  const none = hosts.data?.hosts.length === 0 || (failure instanceof ApiError && failure.code === "auth.forbidden")
  const reports = useQuery({
    queryKey: [...BASELINE_QUERY_KEY, "fleet"],
    queryFn: () => readAction<{ hosts: Row[] }>("baseline.report.list", 1),
    enabled: !none && (hosts.data !== undefined || failure !== null),
    refetchInterval: REFRESH_MS,
  })
  const noHosts = <NoHosts admin={isAdmin(session)} />
  if (none) return noHosts
  const offline = hosts.data?.hosts.filter((h) => h.state === "enrolled" && !h.online).map((h) => h.id) ?? []
  const rows = reports.data?.hosts
  return (
    <>
      <ReadState what="the security checks" read={reports} loading={<FleetLoading />} />
      {/* The list of hosts can be older than the reports, or not be there. */}
      {rows !== undefined && (rows.length === 0 ? noHosts : <FleetView rows={rows} offline={offline} now={reports.dataUpdatedAt} filter={filter} onFilter={setFilter} />)}
    </>
  )
}

// SecurityPage is how all hosts of the caller stand, the worst first.
export function SecurityPage() {
  usePageTitle("Security")
  return (
    <div className="flex flex-col gap-6">
      <SectionHeader level={1} icon={ShieldCheck} title="Security" />
      <Fleet />
    </div>
  )
}
