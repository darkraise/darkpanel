import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Cable } from "lucide-react"
import { Link, useNavigate } from "react-router"
import { PageHeader } from "darkraise-ui/layout"
import { Button } from "darkraise-ui/components/button"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { toast } from "darkraise-ui/components/sonner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { ReviewDialog } from "@/components/review-dialog"
import { ReadState } from "@/components/section"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import { usePageTitle } from "@/lib/page-title"
import { FALLBACK_FOCUS, useFocusFallback } from "@/lib/return-focus"
import { useReviews } from "@/lib/reviews"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { CreateDialog } from "./create-dialog"
import { AsOf, News, RemovalsTable } from "./parts"
import type { Network } from "./types"
import { listRefresh, networkPath, networkPill, pairsText, readNetworks, removalPill, wireguardKey } from "./wireguard"

function NetworksTable({ networks }: { networks: Network[] }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Networks" ref={focusableScroller("Networks table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Network</TableHead>
            <TableHead>Range</TableHead>
            <TableHead>Hosts</TableHead>
            <TableHead>Connections</TableHead>
            <TableHead>Devices</TableHead>
            <TableHead>State</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {networks.map((n) => (
            <TableRow key={n.name} className={STACKED_ROW}>
              <TableCell data-label="Network" className={`font-medium ${STACKED_CELL}`}>
                <Link to={networkPath(n.name)} className="underline-offset-4 hover:underline">
                  {n.name}
                </Link>
              </TableCell>
              <TableCell data-label="Range" className={STACKED_CELL}>
                <span className="font-mono text-xs">{n.range}</span>
              </TableCell>
              <TableCell data-label="Hosts" className={`tabular-nums ${STACKED_CELL}`}>
                {n.hosts}
              </TableCell>
              <TableCell data-label="Connections" className={`whitespace-nowrap tabular-nums ${STACKED_CELL}`}>
                {pairsText(n)}
              </TableCell>
              <TableCell data-label="Devices" className={`tabular-nums ${STACKED_CELL}`}>
                {n.devices}
              </TableCell>
              <TableCell data-label="State" className={`h-auto min-w-48 py-1 whitespace-normal ${STACKED_CELL}`}>
                <div className="flex min-w-0 flex-col items-start gap-1 @max-3xl:items-end">
                  <StatusPill {...networkPill(n)} />
                  {n.stateDetail !== "" && <span className="max-w-[52ch] text-xs wrap-anywhere text-muted-foreground @max-3xl:text-right">{n.stateDetail}</span>}
                </div>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

export function NetworksPage() {
  usePageTitle("WireGuard")
  const navigate = useNavigate()
  const list = useQuery({
    queryKey: wireguardKey("networks"),
    queryFn: readNetworks,
    refetchInterval: ({ state }) => listRefresh(state.data),
  })
  const [creating, setCreating] = useState(false)
  const reviews = useReviews({ queryKey: wireguardKey(), onLeave: () => setCreating(false) })
  useFocusFallback(creating || reviews.review !== null)

  const create = (
    <Button {...{ [FALLBACK_FOCUS]: "" }} onClick={() => setCreating(true)}>
      Create network
    </Button>
  )
  const { networks, removals } = list.data ?? { networks: [], removals: [] }
  const empty = list.data !== undefined && networks.length === 0
  return (
    <>
      <PageHeader title="WireGuard" description="Private networks between your hosts, kept by Darkpanel." actions={empty ? undefined : create} />
      <div className="flex flex-col gap-4">
        <ReadState what="the networks" read={list} />
        {empty && (
          <>
            <h2 className="sr-only">Network list</h2>
            <EmptyState icon={<Cable aria-hidden />} title="No networks yet" description="Connect your hosts to each other through encrypted tunnels." action={create} />
          </>
        )}
        {networks.length > 0 && <NetworksTable networks={networks} />}
        {removals.length > 0 && (
          <section aria-label="Still to be removed" className="flex flex-col gap-3">
            <SectionHeader title="Still to be removed" />
            <RemovalsTable removals={removals} onReview={reviews.open} />
          </section>
        )}
        {list.data !== undefined && (
          <>
            <AsOf at={list.data.asOf} />
            <News lines={[...networks.map((n) => `${n.name}: ${networkPill(n).label}`), ...removals.map((r) => `${r.name} on ${r.host}: ${removalPill(r).label}`)]} />
          </>
        )}
      </div>
      {creating && (
        <CreateDialog
          hidden={reviews.review !== null}
          onCancel={() => setCreating(false)}
          onReview={(review) =>
            reviews.open({
              ...review,
              next: () => {
                toast.success(review.done)
                void navigate(networkPath(String(review.input.name)))
              },
            })
          }
        />
      )}
      <ReviewDialog reviews={reviews} />
    </>
  )
}
