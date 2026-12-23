import { Link } from "react-router"
import { Globe, Unplug } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { answeredBy, zoneState } from "./dns"
import { ReadAt, type ReadAtProps } from "./read-at"
import type { Zone } from "./types"

// ZonesHeader says how old the list is once there is one.
export const ZonesHeader = ({ read }: { read?: ReadAtProps }) => <SectionHeader icon={Globe} title="Domains" actions={read && <ReadAt {...read} />} />

// NotConnected stands in place of the domains and of one domain while no account is
// connected.
export function NotConnected() {
  return (
    <EmptyState
      icon={<Unplug aria-hidden />}
      title="No Cloudflare account is connected"
      action={
        <Button asChild>
          <Link to="/cloudflare">Connect an account</Link>
        </Button>
      }
    />
  )
}

// ZonesView lists the domains that the token may read.
export function ZonesView({ zones }: { zones: Zone[] }) {
  if (zones.length === 0) {
    return <EmptyState icon={<Globe aria-hidden />} title="The token sees no domains" description="Add one at Cloudflare, or give the token Zone Read for it." />
  }
  return (
    <div className="flex flex-col gap-3">
      <div className={STACKED_FRAME}>
        <Table aria-label="Domains" ref={focusableScroller("Domains table")} className={STACKED_TABLE}>
          <TableHeader className={STACKED_HEAD}>
            <TableRow>
              <TableHead>Domain</TableHead>
              <TableHead>State</TableHead>
              <TableHead>Answered by</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody className={STACKED_BODY}>
            {zones.map((zone) => (
              <TableRow key={zone.id} className={STACKED_ROW}>
                <TableCell data-label="Domain" className={`font-medium whitespace-normal ${STACKED_CELL}`}>
                  <Link to={`/cloudflare/dns/${encodeURIComponent(zone.id)}`} className="min-w-0 wrap-anywhere underline-offset-4 hover:underline">
                    {zone.name}
                  </Link>
                </TableCell>
                <TableCell data-label="State" className={STACKED_CELL}>
                  <StatusPill {...zoneState(zone)} />
                </TableCell>
                <TableCell data-label="Answered by" className={STACKED_CELL}>
                  {answeredBy(zone)}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
      <p className="text-sm text-muted-foreground">Only domains the token may read are listed.</p>
    </div>
  )
}
