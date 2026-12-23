import { useId, useRef, useState } from "react"
import { Laptop, SearchX } from "lucide-react"
import { Link } from "react-router"
import { Button } from "darkraise-ui/components/button"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { Truncated } from "@/components/section"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import { useFocusFallback } from "@/lib/return-focus"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { DeviceForm, type DeviceChange } from "./device-forms"
import { hostPath, useDevices, useServerReviews, useStanding } from "./headscale"
import { devicePill, expiryText, ownerText, routesText, signedOut, waysOf } from "./manage"
import { AT_ONCE, DialogMenu, ListState, More, ReviewServer, type OfServer } from "./parts"
import type { Device, HostOption } from "./types"

interface Row {
  device: Device
  // The host of the fleet that it is.
  host?: HostOption
}

const matches = ({ device, host }: Row, needle: string) => [device.name, device.hostname, ownerText(device), ...device.addresses, host?.name ?? ""].some((text) => text.toLowerCase().includes(needle))

function DevicesTable({ rows, live, onOpen }: { rows: Row[]; live: boolean; onOpen: (change: DeviceChange, device: Device) => void }) {
  // Only what a device can be asked for stands in its menu.
  const items = (device: Device): [string, () => void][] => {
    const open = (change: DeviceChange) => () => onOpen(change, device)
    return [
      ["Rename", open("rename")],
      ["Tags", open("tags")],
      ...(waysOf(device).length === 0 ? [] : [["Routes", open("routes")] satisfies [string, () => void]]),
      ["Expiry", open("expiry")],
      ...(signedOut(device) ? [] : [["Sign out", open("sign-out")] satisfies [string, () => void]]),
      ["Delete", open("delete")],
    ]
  }
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Devices" ref={focusableScroller("Devices table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Owner</TableHead>
            <TableHead>Addresses</TableHead>
            <TableHead>State</TableHead>
            <TableHead>Expires</TableHead>
            <TableHead>Routes</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {rows.map(({ device, host }) => (
            <TableRow key={device.id} className={STACKED_ROW}>
              <TableCell data-label="Name" className={`h-auto py-1 font-medium ${STACKED_CELL}`}>
                <div className="flex min-w-0 flex-col @max-3xl:items-end">
                  <Truncated text={device.name} width="24ch" />
                  {host !== undefined && (
                    <span className="flex gap-1 text-xs font-normal text-muted-foreground">
                      Host
                      <Link to={hostPath(host.hostId)} className="underline underline-offset-4">
                        <Truncated text={host.name} width="24ch" />
                      </Link>
                    </span>
                  )}
                </div>
              </TableCell>
              <TableCell data-label="Owner" className={`h-auto max-w-[32ch] min-w-32 py-1 whitespace-normal ${STACKED_CELL}`}>
                <span className="min-w-0 wrap-anywhere @max-3xl:text-right">{ownerText(device)}</span>
              </TableCell>
              <TableCell data-label="Addresses" className={`h-auto py-1 ${STACKED_CELL}`}>
                <span className="flex min-w-0 flex-col font-mono text-xs @max-3xl:items-end">
                  {device.addresses.map((a) => (
                    <span key={a}>{a}</span>
                  ))}
                </span>
              </TableCell>
              <TableCell data-label="State" className={STACKED_CELL}>
                <StatusPill {...devicePill(device)} />
              </TableCell>
              <TableCell data-label="Expires" className={`whitespace-nowrap tabular-nums ${STACKED_CELL}`}>
                {expiryText(device)}
              </TableCell>
              <TableCell data-label="Routes" className={`whitespace-nowrap tabular-nums ${STACKED_CELL}`}>
                {routesText(device)}
              </TableCell>
              <TableCell className={STACKED_CELL}>
                <div className="flex w-full justify-end">
                  <DialogMenu of={device.name} disabled={!live} items={items(device)} />
                </div>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

// DevicesPage lists the devices in the network of a server.
export function DevicesPage({ server, live }: OfServer) {
  const id = useId()
  const field = useRef<HTMLInputElement>(null)
  const list = useDevices(server.hostId, live)
  const standing = useStanding(server.hostId, live)
  const [text, setText] = useState("")
  const [limit, setLimit] = useState(AT_ONCE)
  const [open, setOpen] = useState<{ change: DeviceChange; device: Device } | null>(null)
  const close = () => setOpen(null)
  const reviews = useServerReviews(close)
  useFocusFallback(open !== null || reviews.review !== null)

  const hosts = new Map((standing.data?.hosts ?? []).filter((h) => h.node !== "").map((h) => [h.node, h]))
  const rows = (list.data?.nodes ?? []).map((device): Row => ({ device, host: hosts.get(device.id) }))
  const needle = text.trim().toLowerCase()
  const found = rows.filter((row) => matches(row, needle))

  function find(typed: string) {
    setText(typed)
    setLimit(AT_ONCE)
  }

  return (
    <section aria-label="Devices" className="flex min-w-0 flex-col gap-4">
      <SectionHeader title="Devices" />
      <ListState what="the devices" read={list} live={live} truncated={list.data?.truncated} />
      {list.data !== undefined && rows.length === 0 && <EmptyState icon={<Laptop aria-hidden />} title="No devices" description="Add a host, a laptop or a phone." />}
      {rows.length > 0 && (
        <>
          <div className="flex max-w-80 flex-col gap-2">
            <Label htmlFor={id}>Find a device</Label>
            <Input ref={field} id={id} autoComplete="off" spellCheck={false} value={text} onChange={(e) => find(e.target.value)} />
          </div>
          {found.length === 0 ? (
            <EmptyState
              icon={<SearchX aria-hidden />}
              title="No device matches"
              action={
                <Button
                  variant="outline"
                  onClick={() => {
                    // The button goes, and the focus would go with it.
                    field.current?.focus()
                    find("")
                  }}
                >
                  Clear
                </Button>
              }
            />
          ) : (
            <>
              <DevicesTable rows={found.slice(0, limit)} live={live} onOpen={(change, device) => setOpen({ change, device })} />
              <More limit={limit} of={found.length} thing="devices" onMore={() => setLimit((n) => n + AT_ONCE)} />
            </>
          )}
        </>
      )}
      {open !== null && <DeviceForm {...open} server={server} hidden={reviews.review !== null} onCancel={close} onReview={reviews.open} />}
      <ReviewServer reviews={reviews} />
    </section>
  )
}
