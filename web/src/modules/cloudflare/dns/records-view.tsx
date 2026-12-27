import { useId, useRef, type RefObject } from "react"
import { Link } from "react-router"
import { Cloud, CloudOff, Lock, MoreHorizontal, NotebookText, SearchX } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { DeleteItem } from "@/components/delete-item"
import { Picker } from "@/components/form-dialog"
import { ShowMore, Truncated } from "@/components/section"
import { InfoTip } from "@/components/visual/info-tip"
import { StatusPill } from "@/components/visual/status-pill"
import { FALLBACK_FOCUS, useHandOver, useMenuDialogFocus } from "@/lib/return-focus"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { visible } from "@/lib/visible"
import { beforeZone, count, findRecords, FIRST_VIEW, namesIn, PAGE_SIZE, proxyText, rowItems, ttlText, valueText, whyLocked, type Filter, type RecordPick, type RowItem, type View } from "./dns"
import type { DnsRecord, RecordList, Zone } from "./types"

type OnPick = (record: DnsRecord, pick: RecordPick) => void

export function RowItemText({ label, reason }: RowItem) {
  return (
    <span className="flex max-w-64 flex-col">
      {label}
      {reason !== undefined && <span className="text-xs">{reason}</span>}
    </span>
  )
}

interface RowProps {
  zone: Zone
  // What to call a record in the name of a button.
  called: (record: DnsRecord) => string
  onPick: OnPick
  // What takes the focus of a row that goes.
  next: RefObject<HTMLElement | null>
}

function RecordMenu({ record, zone, called, onPick, next }: RowProps & { record: DnsRecord }) {
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus((p: RecordPick) => onPick(record, p))
  useHandOver(trigger, next)
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} variant="ghost" size="icon" aria-label={`Actions for the ${record.type} record ${called(record)}`}>
          <MoreHorizontal aria-hidden />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        {rowItems(record, zone).map((item) => {
          const Item = item.pick === "delete" ? DeleteItem : DropdownMenuItem
          return item.to !== undefined ? (
            <DropdownMenuItem key={item.label} asChild>
              <Link to={item.to}>{item.label}</Link>
            </DropdownMenuItem>
          ) : (
            <Item key={item.label} disabled={item.reason !== undefined} onSelect={() => pick(item.pick)}>
              <RowItemText {...item} />
            </Item>
          )
        })}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function Name({ record, zone, called }: Pick<RowProps, "zone" | "called"> & { record: DnsRecord }) {
  const { name, type, lock, hiddenBy } = record
  const own = beforeZone(name, zone)
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-x-1 @max-3xl:justify-end">
      <span className="min-w-0 font-medium wrap-anywhere">
        {visible(own)}
        <span className={own === "" ? undefined : "font-normal text-muted-foreground"}>{own === "" ? name : name.slice(own.length)}</span>
      </span>
      {lock !== null && (
        <InfoTip icon={Lock} label={`Why the ${type} record ${called(record)} is locked`}>
          {whyLocked(lock)}
        </InfoTip>
      )}
      {hiddenBy !== "" && (
        <span className="inline-flex items-center">
          <StatusPill status="warn" label="Not answered here" />
          <InfoTip label={`Why the ${type} record ${called(record)} is not answered here`}>{`${hiddenBy} is delegated to other name servers.`}</InfoTip>
        </span>
      )}
    </div>
  )
}

function Proxy({ record, zone }: { record: DnsRecord; zone: Zone }) {
  const text = proxyText(record, zone)
  if (text === null) return "—"
  const Icon = record.throughProxy ? Cloud : CloudOff
  return (
    <span className="flex items-center gap-1.5">
      <Icon aria-hidden className="size-4 shrink-0 text-muted-foreground" />
      {/* The name needs the room more, so the longest text stands on two lines. */}
      <span className={zone.paused || zone.status !== "active" ? "whitespace-nowrap" : "@3xl:min-w-26"}>{text}</span>
    </span>
  )
}

function Rows({ rows, zone, ...menu }: RowProps & { rows: DnsRecord[] }) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label="DNS records" ref={focusableScroller("DNS records table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Name</TableHead>
            <TableHead>Type</TableHead>
            <TableHead>Value</TableHead>
            <TableHead>Proxy</TableHead>
            <TableHead>TTL</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {rows.map((r) => (
            <TableRow key={r.id} className={STACKED_ROW}>
              <TableCell data-label="Name" className={`w-full whitespace-normal ${STACKED_CELL}`}>
                <Name record={r} zone={zone} called={menu.called} />
              </TableCell>
              <TableCell data-label="Type" className={STACKED_CELL}>
                {r.type}
              </TableCell>
              <TableCell data-label="Value" className={STACKED_CELL}>
                <span className="min-w-0 font-mono text-xs [--cut:40ch] @3xl:[--cut:min(40ch,36cqi-7.5rem)]">
                  <Truncated text={visible(valueText(r))} width="var(--cut)" />
                </span>
              </TableCell>
              <TableCell data-label="Proxy" className={`whitespace-normal ${STACKED_CELL}`}>
                <Proxy record={r} zone={zone} />
              </TableCell>
              <TableCell data-label="TTL" className={STACKED_CELL}>
                {ttlText(r.ttl)}
              </TableCell>
              <TableCell className={STACKED_CELL}>
                <div className="flex w-full justify-end">
                  <RecordMenu record={r} zone={zone} {...menu} />
                </div>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

export interface RecordsViewProps {
  list: RecordList
  view: View
  onView: (view: View) => void
  onPick: OnPick
  onAdd: () => void
}

// RecordsView lists the records of a domain, the first hundred of those that match.
export function RecordsView({ list: { zone, records, total, truncated }, view, onView, onPick, onAdd }: RecordsViewProps) {
  const id = useId()
  const field = useRef<HTMLInputElement>(null)
  if (records.length === 0) {
    return (
      <EmptyState
        icon={<NotebookText aria-hidden />}
        title="No records yet"
        action={
          zone.editable && (
            <Button onClick={onAdd} {...{ [FALLBACK_FOCUS]: "" }}>
              Add record
            </Button>
          )
        }
      />
    )
  }
  const found = findRecords(records, zone, view)
  const kinds = [...new Set(records.map((r) => r.type))].sort()
  const find = (filter: Partial<Filter>) => onView({ ...view, ...filter, shown: PAGE_SIZE })
  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap gap-3">
        <div className="flex min-w-0 grow flex-col gap-2 sm:max-w-80">
          <Label htmlFor={id}>Find records</Label>
          <Input ref={field} id={id} autoComplete="off" spellCheck={false} value={view.text} onChange={(e) => find({ text: e.target.value })} {...{ [FALLBACK_FOCUS]: "" }} />
        </div>
        <div className="w-36">
          <Picker id={`${id}-kind`} label="Type" value={view.kind === "" ? "all" : view.kind} options={[["all", "All types"], ...kinds.map((k): [string, string] => [k, k])]} onChange={(kind) => find({ kind: kind === "all" ? "" : kind })} />
        </div>
      </div>
      {found.length === 0 ? (
        <EmptyState
          icon={<SearchX aria-hidden />}
          title="No record matches"
          description={truncated ? `Only the first ${count(records.length)} records of this domain were searched.` : undefined}
          action={
            <Button
              variant="outline"
              onClick={() => {
                // The button goes, and the focus would go with it.
                field.current?.focus()
                onView(FIRST_VIEW)
              }}
            >
              Clear
            </Button>
          }
        />
      ) : (
        <>
          <Rows rows={found.slice(0, view.shown)} zone={zone} called={namesIn(records)} onPick={onPick} next={field} />
          <ShowMore shown={Math.min(view.shown, found.length)} of={total} thing="records" more={found.length > view.shown} onMore={() => onView({ ...view, shown: view.shown + PAGE_SIZE })} />
        </>
      )}
    </div>
  )
}
