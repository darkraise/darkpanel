import { useState } from "react"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { CopyField } from "@/components/secret-clipboard"
import { Section, ShowMore, Truncated } from "@/components/section"
import { Fact } from "@/components/visual/fact"
import { InfoTip } from "@/components/visual/info-tip"
import { StatusPill } from "@/components/visual/status-pill"
import { formatAgo, formatBytes } from "@/lib/format"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { Steps, type OnReview } from "./parts"
import type { Connection, Member } from "./types"
import { byTrouble, connectionPill, connectionReason, portText, stepsOf, when, type Switches } from "./wireguard"

const FIRST_CONNECTIONS = 20

function ConnectionState({ connection }: { connection: Connection }) {
  const { host, device, hint } = connection
  const reason = connectionReason(connection)
  return (
    <div className="flex min-w-0 flex-col items-start gap-1 @max-3xl:items-end">
      <span className="inline-flex items-center">
        <StatusPill {...connectionPill(connection)} />
        {hint !== "" && <InfoTip label={`About the connection to ${host || device}`}>{hint}</InfoTip>}
      </span>
      {reason !== "" && <span className="text-xs wrap-anywhere text-muted-foreground @max-3xl:text-right">{reason}</span>}
    </div>
  )
}

function ConnectionsTable({ label, connections }: { label: string; connections: Connection[] }) {
  const [all, setAll] = useState(false)
  const sorted = byTrouble(connections)
  const shown = all ? sorted : sorted.slice(0, FIRST_CONNECTIONS)
  return (
    <>
      <div className={STACKED_FRAME}>
        <Table aria-label={label} ref={focusableScroller(`${label} table`)} className={STACKED_TABLE}>
          <TableHeader className={STACKED_HEAD}>
            <TableRow>
              <TableHead>To</TableHead>
              <TableHead>State</TableHead>
              <TableHead>Reached at</TableHead>
              <TableHead>Last handshake</TableHead>
              <TableHead>Received</TableHead>
              <TableHead>Sent</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={STACKED_BODY}>
            {shown.map((c) => (
              <TableRow key={`${c.host} ${c.device}`} className={STACKED_ROW}>
                <TableCell data-label="To" className={STACKED_CELL}>
                  <div className="flex min-w-0 flex-col @max-3xl:items-end">
                    <span className="font-medium">
                      <Truncated text={c.host || c.device} width="20ch" />
                    </span>
                    {c.device !== "" && <span className="text-xs text-muted-foreground">Device</span>}
                  </div>
                </TableCell>
                <TableCell data-label="State" className={`h-auto min-w-48 py-1 whitespace-normal ${STACKED_CELL}`}>
                  <ConnectionState connection={c} />
                </TableCell>
                <TableCell data-label="Reached at" className={`min-w-36 whitespace-normal ${STACKED_CELL}`}>
                  {c.endpoint === "" ? "—" : <span className="min-w-0 font-mono text-xs wrap-anywhere @max-3xl:text-right">{c.endpoint}</span>}
                </TableCell>
                <TableCell data-label="Last handshake" className={`whitespace-nowrap ${STACKED_CELL}`}>
                  {c.handshakeAt === null ? "—" : formatAgo(c.handshakeAt)}
                </TableCell>
                <TableCell data-label="Received" className={`whitespace-nowrap tabular-nums ${STACKED_CELL}`}>
                  {formatBytes(c.rx)}
                </TableCell>
                <TableCell data-label="Sent" className={`whitespace-nowrap tabular-nums ${STACKED_CELL}`}>
                  {formatBytes(c.tx)}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
      {sorted.length > FIRST_CONNECTIONS && <ShowMore shown={shown.length} of={sorted.length} thing="connections" more={!all} onMore={() => setAll(true)} />}
    </>
  )
}

export interface MemberViewProps {
  network: Switches
  member: Member
  onReview: OnReview
}

// MemberView is the part of a host in a network: what needs a step there, its facts and
// its connections.
export function MemberView({ network, member, onReview }: MemberViewProps) {
  const { hostId, host, address, endpoint, publicKey, controllerPath, readAt, peers } = member
  return (
    <>
      <Steps steps={stepsOf(network, [member])} onReview={onReview} />
      <div role="group" aria-label={`${host} in ${network.name}`} className="flex min-w-0 flex-col gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <Fact label="Tunnel address" value={address} mono />
          <Fact label="Address" value={endpoint === "" ? "None" : endpoint} mono={endpoint !== ""} />
          <Fact label="UDP port" value={portText(member)} />
          {readAt !== null && <Fact label="Read at" value={when(readAt)} />}
        </div>
        {controllerPath && <p className="text-sm">Reaches the controller through this network</p>}
        {publicKey !== "" && (
          <div>
            <CopyField id={`wg-key-${network.name}-${hostId}`} label="Public key" value={publicKey} />
          </div>
        )}
      </div>
      <Section title="Connections">
        {peers.length === 0 ? <p className="text-sm text-muted-foreground">No other host yet</p> : <ConnectionsTable label={`Connections in ${network.name}`} connections={peers} />}
      </Section>
    </>
  )
}
