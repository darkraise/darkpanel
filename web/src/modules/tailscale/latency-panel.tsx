import { useQuery } from "@tanstack/react-query"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Spinner } from "darkraise-ui/components/spinner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { RadioTower, RefreshCw } from "lucide-react"
import { readResource } from "@/api/client"
import { BusyButton } from "@/components/busy-button"
import { Empty } from "@/components/visual/empty"
import { InfoTip } from "@/components/visual/info-tip"
import { useFailure } from "@/lib/use-failure"
import { isTailscaleLatency, TAILSCALE_MODULE, type Measurement, type TailscaleLatency } from "./types"

function readLatency(hostId: string): Promise<TailscaleLatency> {
  return readResource<unknown>(hostId, TAILSCALE_MODULE, "latency").then((body) => {
    if (!isTailscaleLatency(body)) throw new Error("The host answered with an unexpected latency measurement.")
    return body
  })
}

function measurementText(m: Measurement): string {
  if (m.available) return `${m.medianMs.toFixed(1)} ms`
  return m.reason === "" ? "Unavailable" : `Unavailable: ${m.reason}`
}

// LatencyPanel measures the latency from the host to each DERP region. Every
// read sends probes, so it does not refresh on window focus.
export function LatencyPanel({ hostId }: { hostId: string }) {
  const query = useQuery({
    queryKey: ["resource", hostId, "tailscale.latency"],
    queryFn: () => readLatency(hostId),
    refetchOnWindowFocus: false,
  })
  const failure = useFailure(query)

  if (query.isPending && failure === null) return <Spinner aria-label="Measuring the latency" />
  const regions = query.data?.regions ?? []
  let result
  if (failure !== null) {
    result = (
      <Alert variant="destructive" role="alert">
        <AlertDescription key={query.errorUpdatedAt}>{failure.message}</AlertDescription>
      </Alert>
    )
  } else if (regions.length === 0) result = <Empty icon={RadioTower} title="No DERP regions" />
  else {
    result = (
      <Table aria-label="DERP latency">
        <TableHeader>
          <TableRow>
            <TableHead>Region</TableHead>
            <TableHead>STUN latency</TableHead>
            <TableHead>DERP HTTPS probe latency</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {regions.map((r) => (
            <TableRow key={r.regionId}>
              <TableCell>{`${r.name} (${r.code})`}</TableCell>
              <TableCell>{measurementText(r.stun)}</TableCell>
              <TableCell>{measurementText(r.https)}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    )
  }
  return (
    <div className="flex flex-col gap-3">
      {result}
      {/* In the same place under every result, so it keeps the focus from one to the next. */}
      <div className="flex items-center gap-2">
        <BusyButton variant="outline" busy={query.isFetching} onClick={() => void query.refetch()}>
          {!query.isFetching && <RefreshCw aria-hidden />}
          Measure again
        </BusyButton>
        {failure === null && (
          <InfoTip label="About the latency figures">
            STUN latency is the median of three STUN binding requests from the host. The DERP HTTPS probe measures reaching the server, not a relayed peer path.
          </InfoTip>
        )}
      </div>
    </div>
  )
}
