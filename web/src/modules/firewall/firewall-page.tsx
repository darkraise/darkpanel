import { useRef } from "react"
import { Link } from "react-router"
import { useQuery } from "@tanstack/react-query"
import { Card, CardContent, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { readResource } from "@/api/client"
import { ReadState } from "@/components/section"
import { DockerPanel } from "./docker-panel"
import { AddRule } from "./rule-form"
import { RulesTable } from "./rules-table"
import { SnapshotsPanel } from "./snapshots-panel"
import { StateControls } from "./state-controls"
import { StatusBanners, StatusSummary } from "./status-panel"
import { FIREWALL_MODULE, statusQueryKey, type FirewallStatus } from "./types"

// FirewallPage is /hosts/:hostId/firewall: the configured and loaded
// state with its banners, the settings, and the rules.
export function FirewallPage({ hostId }: { hostId: string }) {
  const stateRegion = useRef<HTMLDivElement>(null)
  const status = useQuery({
    queryKey: statusQueryKey(hostId),
    queryFn: () => readResource<FirewallStatus>(hostId, FIREWALL_MODULE, "status"),
  })
  const state = <ReadState what="the firewall" read={status} />
  const s = status.data
  if (s === undefined) return state
  return (
    <div className="flex flex-col gap-4">
      {state}
      <div ref={stateRegion} role="region" aria-label="Firewall state" tabIndex={-1} className="flex flex-col gap-4">
        <StatusBanners hostId={hostId} status={s} fallbackFocus={stateRegion} />
        <StatusSummary status={s} />
      </div>
      <StateControls hostId={hostId} status={s} />
      <Card>
        <CardHeader>
          <CardTitle className="flex items-center justify-between gap-4">
            Rules
            <AddRule hostId={hostId} />
          </CardTitle>
        </CardHeader>
        <CardContent>
          <RulesTable hostId={hostId} rules={s.rules} />
        </CardContent>
      </Card>
      <DockerPanel hostId={hostId} ufwOn={s.active && s.configured.enabled} />
      <div className="flex gap-4">
        <Link to="snapshots" className="text-sm underline-offset-4 hover:underline">
          Snapshots
        </Link>
        <Link to="exposure" className="text-sm underline-offset-4 hover:underline">
          Exposure
        </Link>
      </div>
    </div>
  )
}

// SnapshotsPage is /hosts/:hostId/firewall/snapshots.
export function SnapshotsPage({ hostId }: { hostId: string }) {
  return (
    <div className="flex flex-col gap-4">
      <Link to=".." relative="path" className="text-sm underline-offset-4 hover:underline">
        Back to the firewall
      </Link>
      <Card>
        <CardHeader>
          <CardTitle>Snapshots</CardTitle>
        </CardHeader>
        <CardContent>
          <SnapshotsPanel hostId={hostId} />
        </CardContent>
      </Card>
    </div>
  )
}
