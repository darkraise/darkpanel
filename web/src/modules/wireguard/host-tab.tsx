import { useQuery } from "@tanstack/react-query"
import { Cable } from "lucide-react"
import { Link } from "react-router"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { BusyButton } from "@/components/busy-button"
import { ReviewDialog } from "@/components/review-dialog"
import { ReadState } from "@/components/section"
import { SectionHeader } from "@/components/visual/section-header"
import { FALLBACK_FOCUS, useFocusFallback } from "@/lib/return-focus"
import { useReviews } from "@/lib/reviews"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { MemberView } from "./member-view"
import { ActionsHead, News, RemovalsTable, type OnReview } from "./parts"
import type { HostDetails, UnknownNetwork, Unmanaged } from "./types"
import { askHost, askHostKey, clearUnknownOf, memberPill, networkPath, removalPill } from "./wireguard"

const UNKNOWN = "Not part of a network here"
const OTHER = "Other interfaces"

function UnknownNetworks({ hostId, networks, onReview }: { hostId: string; networks: UnknownNetwork[]; onReview: OnReview }) {
  return (
    <section aria-label={UNKNOWN} className="flex flex-col gap-3">
      <SectionHeader title={UNKNOWN} />
      <div className={STACKED_FRAME}>
        <Table aria-label={UNKNOWN} ref={focusableScroller(`${UNKNOWN} table`)} className={STACKED_TABLE}>
          <TableHeader className={STACKED_HEAD}>
            <TableRow>
              <TableHead>Network</TableHead>
              <TableHead>Range</TableHead>
              <ActionsHead />
            </TableRow>
          </TableHeader>
          <TableBody className={STACKED_BODY}>
            {networks.map((n) => (
              <TableRow key={n.network} className={STACKED_ROW}>
                <TableCell data-label="Network" className={`h-auto py-1 whitespace-normal ${STACKED_CELL}`}>
                  <div className="flex min-w-0 flex-col @max-3xl:items-end">
                    <span className="font-medium">{n.name}</span>
                    {n.foreign && <span className="text-xs text-muted-foreground @max-3xl:text-right">Made for another host, of which this one is a copy</span>}
                  </div>
                </TableCell>
                <TableCell data-label="Range" className={STACKED_CELL}>
                  <span className="font-mono text-xs">{n.range}</span>
                </TableCell>
                <TableCell className={STACKED_CELL}>
                  <div className="flex w-full justify-end">
                    <Button className="text-destructive-text" size="sm" variant="outline" aria-label={`Remove ${n.name}`} onClick={() => onReview(clearUnknownOf(n, hostId))}>
                      Remove
                    </Button>
                  </div>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </section>
  )
}

function OtherInterfaces({ interfaces }: { interfaces: Unmanaged[] }) {
  return (
    <section aria-label={OTHER} className="flex flex-col gap-2">
      <SectionHeader title={OTHER} />
      <p className="text-sm text-muted-foreground">Made outside Darkpanel and left alone.</p>
      <ul className="flex flex-col gap-1 text-sm">
        {interfaces.map((i) => (
          <li key={i.interface} className="wrap-anywhere">{`${i.interface}, port ${i.port}, ${i.peers} ${i.peers === 1 ? "peer" : "peers"}`}</li>
        ))}
      </ul>
    </section>
  )
}

function Held({ hostId, held, onReview }: { hostId: string; held: HostDetails; onReview: OnReview }) {
  const { networks, removals, others, unmanaged, unread } = held
  return (
    <>
      <News lines={[...networks.map((n) => `${n.name}: ${memberPill(n).label}`), ...removals.map((r) => `${r.name}: ${removalPill(r).label}`)]} />
      {unread !== "" && (
        <Alert variant="warning" role="status">
          <AlertDescription className="wrap-anywhere">{`${unread}. What else it holds cannot be read.`}</AlertDescription>
        </Alert>
      )}
      {networks.length === 0 && (
        <EmptyState
          icon={<Cable aria-hidden />}
          title="Not in a network"
          description="Add it to a network on the WireGuard page."
          action={
            <Button asChild variant="outline">
              <Link to="/wireguard">WireGuard</Link>
            </Button>
          }
        />
      )}
      {networks.map((n) => (
        <section key={n.network} aria-label={n.name} className="flex flex-col gap-4">
          <SectionHeader
            title={n.name}
            status={memberPill(n)}
            actions={
              <Button asChild size="sm" variant="outline">
                <Link to={networkPath(n.name)} aria-label={`Open network ${n.name}`}>
                  Open network
                </Link>
              </Button>
            }
          />
          <MemberView network={n} member={n} onReview={onReview} />
        </section>
      ))}
      {removals.length > 0 && (
        <section aria-label="Still to be removed" className="flex flex-col gap-3">
          <SectionHeader title="Still to be removed" />
          <RemovalsTable removals={removals} onReview={onReview} />
        </section>
      )}
      {others.length > 0 && <UnknownNetworks hostId={hostId} networks={others} onReview={onReview} />}
      {unmanaged.length > 0 && <OtherInterfaces interfaces={unmanaged} />}
    </>
  )
}

// HostTab shows the WireGuard networks of a host. It asks the host when it opens and
// after a change that is made here, else only when it is told to.
export function HostTab({ hostId }: { hostId: string }) {
  const read = useQuery({ queryKey: askHostKey(hostId), queryFn: () => askHost(hostId), staleTime: Infinity, gcTime: 0 })
  const reviews = useReviews({ queryKey: askHostKey(hostId), onLeave: () => undefined })
  useFocusFallback(reviews.review !== null)
  return (
    <div className="flex flex-col gap-6">
      <SectionHeader
        icon={Cable}
        title="WireGuard"
        actions={
          <BusyButton size="sm" variant="outline" busy={read.isFetching} {...{ [FALLBACK_FOCUS]: "" }} onClick={() => void read.refetch()}>
            Check now
          </BusyButton>
        }
      />
      <ReadState what="WireGuard" read={read} />
      {read.data !== undefined && <Held hostId={hostId} held={read.data} onReview={reviews.open} />}
      <ReviewDialog reviews={reviews} />
    </div>
  )
}
