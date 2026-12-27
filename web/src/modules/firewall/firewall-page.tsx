import { useRef } from "react"
import { Link } from "react-router"
import { useQuery } from "@tanstack/react-query"
import { BrickWall, History } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { Card, CardContent, CardHeader, CardTitle } from "darkraise-ui/components/card"
import { readResource } from "@/api/client"
import { ReadState } from "@/components/section"
import { SectionHeader } from "@/components/visual/section-header"
import { DockerPanel } from "./docker-panel"
import { AddRule } from "./rule-form"
import { RulesTable } from "./rules-table"
import { SnapshotsPanel } from "./snapshots-panel"
import { StateControls } from "./state-controls"
import { StatusBanners, StatusSummary } from "./status-panel"
import { backToFirewall, FIREWALL_MODULE, dockerQueryKey, statusQueryKey, type DockerStatus, type FirewallStatus } from "./types"

// FirewallPage is /hosts/:hostId/firewall: the configured and loaded
// state with its banners, the settings, and the rules. The links to the other
// pages come first, because the rest grows with the host.
export function FirewallPage({ hostId }: { hostId: string }) {
  const stateRegion = useRef<HTMLDivElement>(null)
  const status = useQuery({
    queryKey: statusQueryKey(hostId),
    queryFn: () => readResource<FirewallStatus>(hostId, FIREWALL_MODULE, "status"),
  })
  // DockerPanel reads it.
  const docker = useQuery({
    queryKey: dockerQueryKey(hostId),
    queryFn: () => readResource<DockerStatus>(hostId, FIREWALL_MODULE, "docker"),
    enabled: false,
  })
  const state = <ReadState what="the firewall" read={status} />
  const s = status.data
  const header = (
    <SectionHeader
      icon={BrickWall}
      title="Firewall"
      status={s === undefined ? undefined : !s.inSync ? { status: "warn", label: "Out of sync" } : s.active ? { status: "ok", label: "Active" } : { status: "off", label: "Off" }}
      actions={
        <>
          <Button asChild size="sm" variant="outline">
            <Link to="snapshots">Snapshots</Link>
          </Button>
          <Button asChild size="sm" variant="outline">
            <Link to="exposure">Exposure</Link>
          </Button>
        </>
      }
    />
  )
  if (s === undefined)
    return (
      <div className="flex flex-col gap-6">
        {header}
        {state}
      </div>
    )
  return (
    <div className="flex flex-col gap-6">
      {header}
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
          <RulesTable hostId={hostId} rules={s.rules} containers={docker.data?.rules} />
        </CardContent>
      </Card>
      <DockerPanel hostId={hostId} ufwOn={s.active && s.configured.enabled} ufwRules={s.rules} />
    </div>
  )
}

// SnapshotsPage is /hosts/:hostId/firewall/snapshots.
export function SnapshotsPage({ hostId }: { hostId: string }) {
  return (
    <div className="flex flex-col gap-6">
      <SectionHeader icon={History} title="Snapshots" description="One is taken before every change of the firewall." breadcrumbs={backToFirewall(hostId)} />
      <Card>
        <CardContent>
          <SnapshotsPanel hostId={hostId} />
        </CardContent>
      </Card>
    </div>
  )
}
