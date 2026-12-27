import { useState } from "react"
import { MoreHorizontal } from "lucide-react"
import { Link } from "react-router"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { BusyButton, LeavingButton } from "@/components/busy-button"
import { DeleteItem } from "@/components/delete-item"
import { ReadState, ShowMore, Truncated } from "@/components/section"
import { InfoTip } from "@/components/visual/info-tip"
import { StatusPill } from "@/components/visual/status-pill"
import { useMenuDialogFocus } from "@/lib/return-focus"
import type { Review } from "@/lib/reviews"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import type { Read } from "@/lib/use-failure"
import type { HostOption, Removal } from "./types"
import { clearAgainOf, needs, removalNotes, removalPill, when, type Step } from "./wireguard"

const FIRST_STEPS = 5

export type OnReview = (review: Review) => void

// AsOf says how old the state that a page shows is.
export function AsOf({ at }: { at: string | null }) {
  return at === null ? null : <span className="text-sm text-muted-foreground">{`As of ${when(at)}`}</span>
}

// News reads out what became of the lines since the last reading, in one message.
export function News({ lines }: { lines: string[] }) {
  const [last, setLast] = useState({ lines, news: "" })
  if (lines.join("\n") !== last.lines.join("\n")) setLast({ lines, news: lines.filter((l) => !last.lines.includes(l)).join(". ") })
  return (
    <p role="status" className="sr-only">
      {last.news}
    </p>
  )
}

export function ActionsHead() {
  return (
    <TableHead>
      <span className="sr-only">Actions</span>
    </TableHead>
  )
}

export type MenuEntry = [label: string, open: () => void]

export interface DialogMenuProps {
  of: string
  items: MenuEntry[]
  // The one that takes the thing away.
  last?: MenuEntry
}

// DialogMenu is a menu whose items each open a dialog.
export function DialogMenu({ of, items, last }: DialogMenuProps) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus((open: () => void) => open())
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} variant="ghost" size="icon" aria-label={`Actions for ${of}`}>
          <MoreHorizontal aria-hidden />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        {items.map(([label, open]) => (
          <DropdownMenuItem key={label} onSelect={() => pick(open)}>
            {label}
          </DropdownMenuItem>
        ))}
        {last !== undefined && <DeleteItem onSelect={() => pick(last[1])}>{last[0]}</DeleteItem>}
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

export function Steps({ steps, onReview }: { steps: Step[]; onReview: OnReview }) {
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

// RemovalsTable lists the hosts that still have to drop a network.
export function RemovalsTable({ removals, onReview }: { removals: Removal[]; onReview: OnReview }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="Still to be removed" ref={focusableScroller("Still to be removed table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Network</TableHead>
            <TableHead>Host</TableHead>
            <TableHead>State</TableHead>
            <ActionsHead />
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {removals.map((r) => (
            <TableRow key={`${r.network} ${r.hostId}`} className={STACKED_ROW}>
              <TableCell data-label="Network" className={`font-medium ${STACKED_CELL}`}>
                {r.name}
              </TableCell>
              <TableCell data-label="Host" className={STACKED_CELL}>
                <Truncated text={r.host} width="24ch" />
              </TableCell>
              <TableCell data-label="State" className={`h-auto min-w-48 py-1 whitespace-normal ${STACKED_CELL}`}>
                <div className="flex min-w-0 flex-col items-start gap-1 @max-3xl:items-end">
                  <StatusPill {...removalPill(r)} />
                  {removalNotes(r).map((note) => (
                    <span key={note} className="max-w-[52ch] text-xs wrap-anywhere text-muted-foreground @max-3xl:text-right">
                      {note}
                    </span>
                  ))}
                </div>
              </TableCell>
              <TableCell className={r.retryAt === null ? "@max-3xl:hidden" : STACKED_CELL}>
                {r.retryAt !== null && (
                  <div className="flex w-full justify-end">
                    <DialogMenu of={`${r.name} on ${r.host}`} items={[["Try again", () => onReview(clearAgainOf(r))]]} />
                  </div>
                )}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

export interface AskedHostsProps {
  id: string
  ask: Read
  // Before the hosts are asked again.
  onAgain: () => void
}

// AskedHosts heads what a form shows of the hosts that it asked: how that stands, and a
// button that asks them again.
export function AskedHosts({ id, ask, onAgain }: AskedHostsProps) {
  return (
    <>
      <div className="flex items-center justify-between gap-2">
        <span id={id} className="text-sm font-medium">
          Hosts
        </span>
        <BusyButton
          type="button"
          size="sm"
          variant="outline"
          busy={ask.isFetching}
          onClick={() => {
            onAgain()
            void ask.refetch()
          }}
        >
          Check now
        </BusyButton>
      </div>
      <ReadState
        what="the hosts"
        read={ask}
        loading={
          <p role="status" className="text-sm text-muted-foreground">
            Asking the hosts, up to 10 s
          </p>
        }
      />
    </>
  )
}

export function Needs({ host }: { host: HostOption }) {
  const what = needs(host)
  return what === "" ? null : <InfoTip label={`What ${host.name} needs`}>{what}</InfoTip>
}
