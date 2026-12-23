import { Link } from "react-router"
import { History } from "lucide-react"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { StatusPill } from "@/components/visual/status-pill"
import { stateLabel, stateStatus } from "@/lib/change-state"
import { formatTime } from "@/lib/format"
import { STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { changeText } from "./dns"
import type { RecordChange } from "./types"

// ChangesList lists the newest changes of a domain's records that were made here. Each
// leads to its page, which is where it can be undone.
export function ChangesList({ changes }: { changes: RecordChange[] }) {
  return (
    <div className="flex min-w-0 flex-col gap-3">
      {changes.length === 0 ? (
        <EmptyState icon={<History aria-hidden />} title="No changes made here yet" />
      ) : (
        <div className={STACKED_FRAME}>
          <Table aria-label="Recent changes" className={STACKED_TABLE}>
            <TableHeader className={STACKED_HEAD}>
              <TableRow>
                <TableHead>Name</TableHead>
                <TableHead>Change</TableHead>
                <TableHead>When</TableHead>
                <TableHead>State</TableHead>
                <TableHead>
                  <span className="sr-only">Actions</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody className={STACKED_BODY}>
              {changes.map((c) => (
                <TableRow key={c.changeId} className={STACKED_ROW}>
                  <TableCell data-label="Name" className={`w-full whitespace-normal ${STACKED_CELL}`}>
                    <span className="min-w-0 wrap-anywhere">{c.name}</span>
                  </TableCell>
                  <TableCell data-label="Change" className={STACKED_CELL}>
                    {changeText(c)}
                  </TableCell>
                  <TableCell data-label="When" className={STACKED_CELL}>
                    {formatTime(c.at)}
                  </TableCell>
                  <TableCell data-label="State" className={STACKED_CELL}>
                    <StatusPill status={stateStatus(c.state)} label={stateLabel(c.state)} />
                  </TableCell>
                  <TableCell className={STACKED_CELL}>
                    <Link to={`/changes/${encodeURIComponent(c.changeId)}`} aria-label={`View change: ${changeText(c)} ${c.name}, ${formatTime(c.at)}`} className="underline underline-offset-4">
                      View change
                    </Link>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
      )}
      <p className="text-sm text-muted-foreground">Changes made at Cloudflare are not listed.</p>
    </div>
  )
}
