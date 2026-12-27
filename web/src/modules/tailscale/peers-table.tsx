import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { ArrowLeftRight, LogOut, Network, RadioTower, type LucideIcon, Unplug, Waypoints } from "lucide-react"
import { Empty } from "@/components/visual/empty"
import { StatusPill } from "@/components/visual/status-pill"
import { formatTime } from "@/lib/format"
import type { TailscalePeer } from "./types"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"

function connectionText(p: TailscalePeer): string {
  if (p.connection === "direct") return `direct ${p.endpoint}`
  if (p.connection === "derp") return `derp ${p.region}`
  return p.connection
}

const connectionIcon: Record<string, LucideIcon> = {
  direct: ArrowLeftRight,
  derp: RadioTower,
  "peer-relay": Waypoints,
}

function Connection({ peer }: { peer: TailscalePeer }) {
  const Icon = connectionIcon[peer.connection] ?? Unplug
  return (
    <span className="inline-flex items-center gap-1.5">
      <Icon aria-hidden className="text-muted-foreground size-4 shrink-0" />
      {connectionText(peer)}
    </span>
  )
}

function exitNodeText(p: TailscalePeer): string {
  if (p.exitNode) return "In use"
  return p.exitNodeOption ? "Available" : "—"
}

// PeersTable lists the tailnet peers in the order given.
export function PeersTable({ peers }: { peers: TailscalePeer[] }) {
  if (peers.length === 0) return <Empty icon={Network} title="No peers" description="Other devices of the network show here." />
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Tailscale peers" ref={focusableScroller("Tailscale peers table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Addresses</TableHead>
            <TableHead>Status</TableHead>
            <TableHead>Connection</TableHead>
            <TableHead>Exit node</TableHead>
            <TableHead>Last handshake</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {peers.map((p) => (
            <TableRow key={p.id} className={STACKED_ROW}>
              <TableCell data-label="Name" className={`wrap-anywhere ${STACKED_CELL}`}>{p.dnsName === "" ? p.hostName : p.dnsName}</TableCell>
              <TableCell data-label="Addresses" className={`wrap-anywhere ${STACKED_CELL}`}>{p.addresses.join(", ")}</TableCell>
              <TableCell data-label="Status" className={STACKED_CELL}>
                <StatusPill status={p.online ? "ok" : "off"} label={p.online ? "Online" : "Offline"} />
              </TableCell>
              <TableCell data-label="Connection" className={STACKED_CELL}>
                <Connection peer={p} />
              </TableCell>
              <TableCell data-label="Exit node" className={STACKED_CELL}>
                {p.exitNode ? (
                  <span className="inline-flex items-center gap-1.5">
                    <LogOut aria-hidden className="text-muted-foreground size-4 shrink-0" />
                    {exitNodeText(p)}
                  </span>
                ) : (
                  exitNodeText(p)
                )}
              </TableCell>
              <TableCell data-label="Last handshake" className={STACKED_CELL}>{formatTime(p.lastHandshake)}</TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}
