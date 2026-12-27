import { useState, type ReactNode } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { ArrowLeft, Cable } from "lucide-react"
import { Link, useNavigate, useParams } from "react-router"
import { Button } from "darkraise-ui/components/button"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { toast } from "darkraise-ui/components/sonner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { ApiError } from "@/api/client"
import { ReviewDialog } from "@/components/review-dialog"
import { ReadState, ShowMore, Truncated } from "@/components/section"
import { Fact } from "@/components/visual/fact"
import { InfoTip } from "@/components/visual/info-tip"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import { usePageTitle } from "@/lib/page-title"
import { FALLBACK_FOCUS, useFocusFallback } from "@/lib/return-focus"
import { useReviews, type Review } from "@/lib/reviews"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { useFailure } from "@/lib/use-failure"
import { AddDevice, WhatToChange } from "./device-forms"
import { AddHostDialog, AddressDialog, SettingsDialog } from "./host-forms"
import { HostSheet } from "./host-sheet"
import { ActionsHead, AsOf, DialogMenu, News, Steps, type OnReview } from "./parts"
import type { Device, Member, Network, NetworkDetails } from "./types"
import {
  canTryAgain, connectionsText, deleteNetworkOf, deviceNotes, devicePill, memberPill, networkPill, networkRefresh, newValuesOf, portText, reachOf, readNetwork, removeDeviceOf, removeHostOf, stepsOf, syncOf, wireguardKey, type Reach,
} from "./wireguard"

const DEVICES_AT_ONCE = 50
const EXCEPTIONS_AT_ONCE = 10

// Open is the dialog or sheet of the page that is open, and what it is about.
type Open =
  | { kind: "sheet" | "address"; hostId: string }
  | { kind: "what"; device: string }
  | { kind: "add-host" | "settings" }
  // hostId is the host whose address is changed before the device goes on.
  | { kind: "add-device"; hostId?: string }

type OnOpen = (open: Open) => void

const closed = (open: Open | null): Open | null => (open?.kind === "add-device" && open.hostId !== undefined ? { kind: "add-device" } : null)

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

function HostsTable({ network, members, onOpen, onReview }: { network: Network; members: Member[]; onOpen: OnOpen; onReview: OnReview }) {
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
                <Button variant="link" className="h-auto justify-start p-0" onClick={() => onOpen({ kind: "sheet", hostId: m.hostId })}>
                  <Truncated text={m.host} width="24ch" />
                </Button>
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
                  <DialogMenu
                    of={m.host}
                    items={[
                      ["Change address", () => onOpen({ kind: "address", hostId: m.hostId })],
                      ...(canTryAgain(m) ? [["Try again", () => onReview(syncOf(network, m))] satisfies [string, () => void]] : []),
                      ["Remove", () => onReview(removeHostOf(network, m))],
                    ]}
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

function DeviceStatus({ of: { network, members }, device }: { of: NetworkDetails; device: Device }) {
  const never = device.state === "never" ? device.hosts.map((h) => h.hint).filter((hint) => hint !== "") : []
  return (
    <div className="flex min-w-0 flex-col items-start gap-1 @max-3xl:items-end">
      <span className="inline-flex items-center">
        <StatusPill {...devicePill(device)} />
        {never.length > 0 && <InfoTip label={`Why ${device.name} is not connected`}>{never.join(" ")}</InfoTip>}
      </span>
      {deviceNotes(network, device, members).map(({ host, said, hint }) => (
        <span key={host} className="inline-flex min-w-0 items-center text-xs text-muted-foreground">
          <span className="min-w-0 wrap-anywhere @max-3xl:text-right">{said}</span>
          {hint !== "" && <InfoTip label={`About ${device.name} at ${host}`}>{hint}</InfoTip>}
        </span>
      ))}
    </div>
  )
}

function DevicesTable({ of, onOpen, onReview }: { of: NetworkDetails; onOpen: OnOpen; onReview: OnReview }) {
  const { network, members, devices } = of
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
                  <DeviceStatus of={of} device={d} />
                </TableCell>
                <TableCell className={d.state === "removed" ? "@max-3xl:hidden" : STACKED_CELL}>
                  {d.state !== "removed" && (
                    <div className="flex w-full justify-end">
                      <DialogMenu
                        of={d.name}
                        items={[
                          ...(newValuesOf(d, members).length > 0 ? [["What to change", () => onOpen({ kind: "what", device: d.name })] satisfies [string, () => void]] : []),
                          ["Remove", () => onReview(removeDeviceOf(network, d.name))],
                        ]}
                      />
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

interface NetworkBodyProps {
  of: NetworkDetails
  addDevice: ReactNode
  onOpen: OnOpen
  onReview: OnReview
}

function NetworkBody({ of, addDevice, onOpen, onReview }: NetworkBodyProps) {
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
      <Steps steps={stepsOf(network, members)} onReview={onReview} />
      <Facts of={of} />
      <section aria-label="Hosts" className="flex flex-col gap-3">
        <SectionHeader title="Hosts" />
        {members.length === 0 ? <EmptyState title="No hosts" description="Every host of this network is gone." /> : <HostsTable network={network} members={members} onOpen={onOpen} onReview={onReview} />}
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
          <EmptyState title="No devices" description={members.length === 1 ? "Add another host or a device." : "Add a phone or laptop."} action={addDevice} />
        ) : (
          <DevicesTable of={of} onOpen={onOpen} onReview={onReview} />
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
  const [open, setOpen] = useState<Open | null>(null)
  // Whether the dialog that was opened last is about a device: the button of that table
  // takes the focus when the row that had it is gone.
  const [ofDevice, setOfDevice] = useState(false)
  const close = () => setOpen(closed)
  // The sheet stays below the changes that are made from it.
  const reviews = useReviews({ queryKey: wireguardKey(), onLeave: () => setOpen((o) => (o?.kind === "sheet" ? o : closed(o))) })
  const hidden = reviews.review !== null
  const details = gone ? undefined : read.data
  const member = open !== null && "hostId" in open ? details?.members.find((m) => m.hostId === open.hostId) : undefined
  const sheet = open?.kind === "sheet" ? member : undefined
  const covered = hidden || (open !== null && open.kind !== "sheet")
  useFocusFallback(covered)
  useFocusFallback(sheet !== undefined)

  function show(next: Open) {
    setOfDevice(next.kind === "add-device" || next.kind === "what")
    setOpen(next)
  }
  function review(next: Review) {
    if (open === null) setOfDevice(next.action.startsWith("wireguard.device."))
    reviews.open(next)
  }

  const removal = deleteNetworkOf({ name })
  const removed: Review = {
    ...removal,
    next: () => {
      toast.success(removal.done)
      client.removeQueries({ queryKey })
      void navigate("/wireguard")
    },
  }
  const fallback = (here: boolean) => here && sheet === undefined && { [FALLBACK_FOCUS]: "" }
  const addDevice = (
    <Button variant="outline" {...fallback(ofDevice)} onClick={() => show({ kind: "add-device" })}>
      Add device
    </Button>
  )
  const actions = details && (
    <>
      <Button variant="outline" {...fallback(!ofDevice)} onClick={() => show({ kind: "add-host" })}>
        Add host
      </Button>
      {details.devices.length > 0 && addDevice}
      <DialogMenu
        of={name}
        items={[
          ["Settings", () => show({ kind: "settings" })],
          ["Delete network", () => review(removed)],
        ]}
      />
    </>
  )
  const form = { hidden, onCancel: close, onReview: review }
  return (
    <div className="flex flex-col gap-4">
      <AllNetworks />
      {gone ? (
        <Unknown name={name} />
      ) : (
        <>
          <SectionHeader level={1} icon={Cable} title={name} actions={actions} />
          <ReadState what="the network" read={read} />
        </>
      )}
      {details !== undefined && (
        <>
          <NetworkBody of={details} addDevice={addDevice} onOpen={show} onReview={review} />
          {sheet !== undefined && <HostSheet key={sheet.hostId} network={details.network} member={sheet} covered={covered} onClose={close} onReview={review} />}
          {open?.kind === "add-host" && <AddHostDialog {...form} network={details.network} members={details.members} />}
          {(open?.kind === "address" || open?.kind === "add-device") && member !== undefined && <AddressDialog key={member.hostId} {...form} network={details.network} member={member} />}
          {open?.kind === "settings" && <SettingsDialog {...form} network={details.network} />}
          {open?.kind === "add-device" && (
            <AddDevice
              network={details.network}
              members={details.members}
              hidden={member !== undefined}
              onAddress={(hostId) => setOpen({ kind: "add-device", hostId })}
              onRemove={(device) => {
                close()
                review(removeDeviceOf({ name }, device))
              }}
              onClose={close}
            />
          )}
          {open?.kind === "what" && <WhatToChange device={open.device} values={newValuesOf(details.devices.find((d) => d.name === open.device) ?? { hosts: [] }, details.members)} onClose={close} />}
        </>
      )}
      <ReviewDialog reviews={reviews} />
    </div>
  )
}

// What is open on the page of one network does not carry over to that of another.
export function NetworkPage() {
  const { network = "" } = useParams()
  return <NamedNetwork key={network} name={network} />
}
