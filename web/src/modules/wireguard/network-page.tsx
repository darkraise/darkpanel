import { useState } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowLeft, Cable, MoreHorizontal } from "lucide-react"
import { Link, useNavigate, useParams } from "react-router"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { toast } from "darkraise-ui/components/sonner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { ApiError } from "@/api/client"
import { LeavingButton } from "@/components/busy-button"
import { ReviewDialog } from "@/components/review-dialog"
import { ReadState, ShowMore, Truncated } from "@/components/section"
import { Fact } from "@/components/visual/fact"
import { InfoTip } from "@/components/visual/info-tip"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import { usePageTitle } from "@/lib/page-title"
import { FALLBACK_FOCUS, useFocusFallback, useMenuDialogFocus } from "@/lib/return-focus"
import { useReviews, type Review } from "@/lib/reviews"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { useFailure } from "@/lib/use-failure"
import { AsOf, News } from "./parts"
import type { Device, Member, Network, NetworkDetails } from "./types"
import { connectionsText, deleteNetworkOf, deviceNotes, devicePill, memberPill, networkPill, networkRefresh, portText, reachOf, readNetwork, removeDeviceOf, removeHostOf, stepsOf, syncOf, wireguardKey, type Reach, type Step } from "./wireguard"

const FIRST_STEPS = 5
const DEVICES_AT_ONCE = 50
const EXCEPTIONS_AT_ONCE = 10

type OnReview = (review: Review) => void

// ReviewMenu is a menu whose items each open the plan of a change.
function ReviewMenu({ of, items, fallback = false, onReview }: { of: string; items: [string, Review][]; fallback?: boolean; onReview: OnReview }) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus(onReview)
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} variant="ghost" size="icon" aria-label={`Actions for ${of}`} {...(fallback && { [FALLBACK_FOCUS]: "" })}>
          <MoreHorizontal aria-hidden />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        {items.map(([label, review]) => (
          <DropdownMenuItem key={label} onSelect={() => pick(review)}>
            {label}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function StepNote({ step: { host, status, line, said, change, link }, onReview }: { step: Step; onReview: OnReview }) {
  return (
    <Alert variant={status === "error" ? "destructive" : "warning"} role="note">
      <AlertDescription className="flex flex-col items-start gap-2">
        <p className="font-medium wrap-anywhere">{line}</p>
        {said !== undefined && said !== "" && <p className="wrap-anywhere">{said}</p>}
        <div className="flex flex-wrap gap-2">
          {change !== undefined && (
            <LeavingButton busy={false} size="sm" variant="outline" aria-label={`${change.label}: ${host}`} onClick={() => onReview(change.review)}>
              {change.label}
            </LeavingButton>
          )}
          {link !== undefined && (
            <Button asChild size="sm" variant="outline">
              <Link to={link.to} aria-label={`${link.label}: ${host}`}>
                {link.label}
              </Link>
            </Button>
          )}
        </div>
      </AlertDescription>
    </Alert>
  )
}

function Steps({ steps, onReview }: { steps: Step[]; onReview: OnReview }) {
  const [all, setAll] = useState(false)
  if (steps.length === 0) return null
  const shown = all ? steps : steps.slice(0, FIRST_STEPS)
  return (
    <section aria-label="What needs a step" className="flex flex-col gap-2">
      {shown.map((step) => (
        <StepNote key={step.id} step={step} onReview={onReview} />
      ))}
      {steps.length > FIRST_STEPS && <ShowMore shown={shown.length} of={steps.length} thing="notes" more={!all} onMore={() => setAll(true)} />}
    </section>
  )
}

function ReachFact({ who, reach: { text, exceptions } }: { who: "Hosts" | "Devices"; reach: Reach }) {
  const count = exceptions.length
  if (count === 0) return <Fact label={`${who} reach`} value={text} />
  return (
    <span className="inline-flex max-w-full items-center">
      <Fact label={`${who} reach`} value={`${text}, with ${count} ${count === 1 ? "exception" : "exceptions"}`} />
      <InfoTip label={`Where ${who.toLowerCase()} reach something else`}>
        <ul className="flex flex-col gap-1">
          {exceptions.slice(0, EXCEPTIONS_AT_ONCE).map((e) => (
            <li key={e} className="wrap-anywhere">
              {e}
            </li>
          ))}
          {count > EXCEPTIONS_AT_ONCE && <li>{`and ${count - EXCEPTIONS_AT_ONCE} more`}</li>}
        </ul>
      </InfoTip>
    </span>
  )
}

function Facts({ of }: { of: NetworkDetails }) {
  const { range, port, mtu } = of.network
  return (
    <div role="group" aria-label="About the network" className="flex flex-wrap items-center gap-2">
      <Fact label="Range" value={range} mono />
      <Fact label="Port" value={`${port}/udp`} mono />
      <Fact label="MTU" value={String(mtu)} mono />
      <ReachFact who="Hosts" reach={reachOf(of, "hosts")} />
      <ReachFact who="Devices" reach={reachOf(of, "devices")} />
    </div>
  )
}

const ActionsHead = () => (
  <TableHead>
    <span className="sr-only">Actions</span>
  </TableHead>
)

function HostsTable({ network, members, onReview }: { network: Network; members: Member[]; onReview: OnReview }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Hosts" ref={focusableScroller("Hosts table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Host</TableHead>
            <TableHead>Tunnel address</TableHead>
            <TableHead>Address</TableHead>
            <TableHead>Connections</TableHead>
            <TableHead>UDP port</TableHead>
            <TableHead>State</TableHead>
            <ActionsHead />
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {members.map((m) => (
            <TableRow key={m.hostId} className={STACKED_ROW}>
              <TableCell data-label="Host" className={`font-medium ${STACKED_CELL}`}>
                <Truncated text={m.host} width="24ch" />
              </TableCell>
              <TableCell data-label="Tunnel address" className={STACKED_CELL}>
                <span className="font-mono text-xs">{m.address}</span>
              </TableCell>
              <TableCell data-label="Address" className={`min-w-36 whitespace-normal ${STACKED_CELL}`}>
                {m.endpoint === "" ? "None" : <span className="min-w-0 font-mono text-xs wrap-anywhere @max-3xl:text-right">{m.endpoint}</span>}
              </TableCell>
              <TableCell data-label="Connections" className={`whitespace-nowrap tabular-nums ${STACKED_CELL}`}>
                {connectionsText(m)}
              </TableCell>
              <TableCell data-label="UDP port" className={`min-w-28 whitespace-normal ${STACKED_CELL}`}>
                {portText(m)}
              </TableCell>
              <TableCell data-label="State" className={STACKED_CELL}>
                <StatusPill {...memberPill(m)} />
              </TableCell>
              <TableCell className={STACKED_CELL}>
                <div className="flex w-full justify-end">
                  <ReviewMenu
                    of={m.host}
                    items={[
                      ["Try again", syncOf(network, m)],
                      ["Remove", removeHostOf(network, m)],
                    ]}
                    onReview={onReview}
                  />
                </div>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

function DeviceStatus({ network, device }: { network: Network; device: Device }) {
  const never = device.state === "never" ? device.hosts.map((h) => h.hint).filter((hint) => hint !== "") : []
  return (
    <div className="flex min-w-0 flex-col items-start gap-1 @max-3xl:items-end">
      <span className="inline-flex items-center">
        <StatusPill {...devicePill(device)} />
        {never.length > 0 && <InfoTip label={`Why ${device.name} is not connected`}>{never.join(" ")}</InfoTip>}
      </span>
      {deviceNotes(network, device).map(({ host, said, hint }) => (
        <span key={host} className="inline-flex min-w-0 items-center text-xs text-muted-foreground">
          <span className="min-w-0 wrap-anywhere @max-3xl:text-right">{said}</span>
          {hint !== "" && <InfoTip label={`About ${device.name} at ${host}`}>{hint}</InfoTip>}
        </span>
      ))}
    </div>
  )
}

function DevicesTable({ network, devices, onReview }: { network: Network; devices: Device[]; onReview: OnReview }) {
  const [limit, setLimit] = useState(DEVICES_AT_ONCE)
  const shown = devices.slice(0, limit)
  return (
    <>
      <div className={STACKED_FRAME}>
        <Table aria-label="Devices" ref={focusableScroller("Devices table")} className={STACKED_TABLE}>
          <TableHeader className={STACKED_HEAD}>
            <TableRow>
              <TableHead>Device</TableHead>
              <TableHead>Hosts</TableHead>
              <TableHead>Tunnel address</TableHead>
              <TableHead>State</TableHead>
              <ActionsHead />
            </TableRow>
          </TableHeader>
          <TableBody className={STACKED_BODY}>
            {shown.map((d) => (
              <TableRow key={d.name} className={STACKED_ROW}>
                <TableCell data-label="Device" className={`font-medium ${STACKED_CELL}`}>
                  <Truncated text={d.name} width="24ch" />
                </TableCell>
                <TableCell data-label="Hosts" className={`h-auto max-w-[40ch] min-w-40 py-1 whitespace-normal ${STACKED_CELL}`}>
                  <span className="min-w-0 wrap-anywhere @max-3xl:text-right">{d.hosts.map((h) => h.host).join(", ")}</span>
                </TableCell>
                <TableCell data-label="Tunnel address" className={STACKED_CELL}>
                  <span className="font-mono text-xs">{d.address}</span>
                </TableCell>
                <TableCell data-label="State" className={`h-auto min-w-48 py-1 whitespace-normal ${STACKED_CELL}`}>
                  <DeviceStatus network={network} device={d} />
                </TableCell>
                <TableCell className={d.state === "removed" ? "@max-3xl:hidden" : STACKED_CELL}>
                  {d.state !== "removed" && (
                    <div className="flex w-full justify-end">
                      <ReviewMenu of={d.name} items={[["Remove", removeDeviceOf(network, d)]]} onReview={onReview} />
                    </div>
                  )}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
      {devices.length > DEVICES_AT_ONCE && (
        <ShowMore shown={shown.length} of={devices.length} thing="devices" more={shown.length < devices.length} onMore={() => setLimit((n) => n + DEVICES_AT_ONCE)} />
      )}
    </>
  )
}

function AllNetworks() {
  return (
    <Link to="/wireguard" className="inline-flex items-center gap-1 self-start text-sm underline-offset-4 hover:underline">
      <ArrowLeft aria-hidden className="size-4" />
      All networks
    </Link>
  )
}

function Unknown({ name }: { name: string }) {
  return (
    <div className="dr-empty-state">
      <h1 className="dr-empty-state-title wrap-anywhere">{`There is no network ${name}.`}</h1>
    </div>
  )
}

function NetworkBody({ of, onReview }: { of: NetworkDetails; onReview: OnReview }) {
  const { network, members, devices, asOf } = of
  const pill = networkPill(network, members)
  return (
    <>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm wrap-anywhere">
        <StatusPill {...pill} />
        {network.stateDetail !== "" && <span>{network.stateDetail}</span>}
        <AsOf at={asOf} />
      </div>
      {/* A device that sleeps comes and goes without anything having happened. */}
      <News lines={[`${network.name}: ${pill.label}. ${network.stateDetail}`, ...members.map((m) => `${m.host}: ${memberPill(m).label}`), ...devices.filter((d) => d.state !== "seen").map((d) => `${d.name}: ${devicePill(d).label}`)]} />
      <Steps steps={stepsOf(of)} onReview={onReview} />
      <Facts of={of} />
      <section aria-label="Hosts" className="flex flex-col gap-3">
        <SectionHeader title="Hosts" />
        {members.length === 0 ? <EmptyState title="No hosts" description="Every host of this network is gone." /> : <HostsTable network={network} members={members} onReview={onReview} />}
        <div className="text-sm text-muted-foreground">
          <p>To be told when a host drops out, add a ping monitor for its tunnel address.</p>
          <p>
            <span>Check it from another host of this network.</span>{" "}
            <Link to="/monitors" className="underline underline-offset-4">
              Monitors
            </Link>
          </p>
        </div>
      </section>
      <section aria-label="Devices" className="flex flex-col gap-3">
        <SectionHeader title="Devices" />
        {devices.length === 0 ? (
          <EmptyState title="No devices" description={members.length === 1 ? "Add another host or a device." : "Add a phone or laptop."} />
        ) : (
          <DevicesTable network={network} devices={devices} onReview={onReview} />
        )}
      </section>
    </>
  )
}

function NamedNetwork({ name }: { name: string }) {
  usePageTitle(`${name} · WireGuard`)
  const navigate = useNavigate()
  const client = useQueryClient()
  const queryKey = wireguardKey("network", name)
  const read = useQuery({ queryKey, queryFn: () => readNetwork(name), refetchInterval: ({ state }) => networkRefresh(state.data) })
  const failure = useFailure(read)
  // Somebody may delete the network while its page is open.
  const gone = failure instanceof ApiError && failure.code === "not_found"
  const reviews = useReviews({ queryKey: wireguardKey(), onLeave: () => undefined })
  useFocusFallback(reviews.review !== null)

  const removal = deleteNetworkOf({ name })
  const removed: Review = {
    ...removal,
    next: () => {
      toast(removal.done)
      client.removeQueries({ queryKey })
      void navigate("/wireguard")
    },
  }
  const details = gone ? undefined : read.data
  return (
    <div className="flex flex-col gap-4">
      <AllNetworks />
      {gone ? (
        <Unknown name={name} />
      ) : (
        <>
          <SectionHeader level={1} icon={Cable} title={name} actions={details && <ReviewMenu of={name} items={[["Delete network", removed]]} fallback onReview={reviews.open} />} />
          <ReadState what="the network" read={read} />
        </>
      )}
      {details !== undefined && <NetworkBody of={details} onReview={reviews.open} />}
      <ReviewDialog reviews={reviews} />
    </div>
  )
}

// What is open on the page of one network does not carry over to that of another.
export function NetworkPage() {
  const { network = "" } = useParams()
  return <NamedNetwork key={network} name={network} />
}
