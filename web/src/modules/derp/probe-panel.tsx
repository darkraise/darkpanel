import { useQuery } from "@tanstack/react-query"
import { RadioTower } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Spinner } from "darkraise-ui/components/spinner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { readAction } from "@/api/client"
import { BusyButton } from "@/components/busy-button"
import { Empty } from "@/components/visual/empty"
import { Fact } from "@/components/visual/fact"
import { InfoTip } from "@/components/visual/info-tip"
import { StatusPill } from "@/components/visual/status-pill"
import { useFailure } from "@/lib/use-failure"
import { DERP_ACTION_VERSION, derpKey, isServerProbe, type ProbeResult, type ProbeSource, type RegionDiagnostics, type ServerProbe } from "./types"

function readProbe(hostId: string): Promise<ServerProbe> {
  return readAction<unknown>("derp.server.probe", DERP_ACTION_VERSION, { hostId }).then((body) => {
    if (!isServerProbe(body)) throw new Error("The controller answered with an unexpected probe result.")
    return body
  })
}

function measurementText(r: ProbeResult): string {
  if (r.ok) return `OK, ${r.latencyMs.toFixed(1)} ms`
  return r.error === "" ? "Failed" : `Failed: ${r.error}`
}

function yesNo(v: boolean): string {
  return v ? "Yes" : "No"
}

function ReportList({ label, name, items }: { label: string; name: string; items: string[] }) {
  if (items.length === 0) return null
  return (
    <div className="flex flex-col gap-1">
      <p className="text-sm font-medium">{label}</p>
      <ul aria-label={name} className="list-disc pl-4 text-sm">
        {items.map((item, i) => (
          <li key={i}>{item}</li>
        ))}
      </ul>
    </div>
  )
}

function RegionReport({ name, report }: { name: string; report: RegionDiagnostics }) {
  const title = `Connectivity diagnostics from ${name}`
  return (
    <section aria-label={title} className="flex flex-col gap-2">
      <h3 className="text-sm font-medium">{title}</h3>
      <ReportList label="Information" name={`Information from ${name}`} items={report.info} />
      <ReportList label="Warnings" name={`Warnings from ${name}`} items={report.warnings} />
      <ReportList label="Errors" name={`Errors from ${name}`} items={report.errors} />
    </section>
  )
}

function SourcesTable({ sources }: { sources: ProbeSource[] }) {
  return (
    <Table aria-label="Probe sources">
      <TableHeader>
        <TableRow>
          <TableHead>Source</TableHead>
          <TableHead>TLS</TableHead>
          <TableHead>STUN</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {sources.map((s) => (
          <TableRow key={s.source}>
            <TableCell>{s.name}</TableCell>
            <TableCell>{measurementText(s.tls)}</TableCell>
            <TableCell>{measurementText(s.stun)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

function Report({ probe }: { probe: ServerProbe }) {
  return (
    <>
      <div className="flex flex-wrap items-center gap-2">
        <StatusPill status={probe.ready ? "ok" : "warn"} label={probe.ready ? "Ready to publish" : "Not ready"} />
        <StatusPill status={probe.server.unitActive ? "ok" : "error"} label={probe.server.unitActive ? "Unit active" : "Unit inactive"} />
      </div>
      <div className="flex flex-wrap gap-1">
        <Fact label="Region" value={probe.regionId === 0 ? "not published" : `${probe.regionCode} (${probe.regionId})`} />
        <Fact label="Server name" value={probe.server.hostName} mono />
        <Fact label="derper" value={probe.server.derperVersion} mono />
      </div>
      <ReportList label="Warnings" name="Warnings" items={probe.warnings} />
      <SourcesTable sources={probe.sources} />
      {probe.sources.map((s) => s.region !== null && <RegionReport key={s.source} name={s.name} report={s.region} />)}
      {probe.sources.some((s) => s.region !== null) && (
        <div className="text-muted-foreground flex items-center gap-1 text-sm">
          What the diagnostics prove
          <InfoTip label="About the connectivity diagnostics">
            Connectivity diagnostics show that the region answers a throwaway node key. They do not prove that two nodes can relay through it.
          </InfoTip>
        </div>
      )}
      {probe.nodes.length === 0 ? (
        <Empty icon={RadioTower} title="No nodes" />
      ) : (
        <Table aria-label="Nodes">
          <TableHeader>
            <TableRow>
              <TableHead>Node</TableHead>
              <TableHead>Address</TableHead>
              <TableHead>Visible</TableHead>
              <TableHead>Preferred region</TableHead>
              <TableHead>Relayed through this region</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {probe.nodes.map((n) => (
              <TableRow key={n.address}>
                <TableCell>{n.name}</TableCell>
                <TableCell className="font-mono">{n.address}</TableCell>
                <TableCell>{yesNo(n.visible)}</TableCell>
                <TableCell>{n.preferred === "" ? "Unknown" : n.preferred}</TableCell>
                <TableCell>{yesNo(n.observed)}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </>
  )
}

// ProbePanel probes the DERP server of a host from the controller and its
// agents. Every read sends probes, so it does not refresh on window focus.
export function ProbePanel({ hostId }: { hostId: string }) {
  const query = useQuery({
    queryKey: derpKey("probe", hostId),
    queryFn: () => readProbe(hostId),
    refetchOnWindowFocus: false,
  })
  const failure = useFailure(query)

  if (query.isPending && failure === null) return <Spinner aria-label="Probing the server" />
  return (
    <div className="flex flex-col gap-3">
      {failure !== null ? (
        <Alert variant="destructive" role="alert">
          <AlertDescription key={query.errorUpdatedAt}>{failure.message}</AlertDescription>
        </Alert>
      ) : (
        query.data !== undefined && <Report probe={query.data} />
      )}
      {/* In the same place under every result, so it keeps the focus from one to the next. */}
      <div>
        <BusyButton variant="outline" busy={query.isFetching} onClick={() => void query.refetch()}>
          Probe again
        </BusyButton>
      </div>
    </div>
  )
}
