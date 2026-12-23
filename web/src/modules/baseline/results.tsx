import { useLayoutEffect, useRef, type ReactNode } from "react"
import { CircleCheck, CircleHelp, Clock } from "lucide-react"
import { Button } from "darkraise-ui/components/button"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "darkraise-ui/components/tabs"
import { StatusPill } from "@/components/visual/status-pill"
import { formatAgo, formatDay } from "@/lib/format"
import { FALLBACK_FOCUS } from "@/lib/return-focus"
import { STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"
import { checksText, isAccepted, isOld, itemsOf, openCount, openRows, SEVERITIES, unmadeText, type Item, type ReportTab } from "./baseline"
import type { Report } from "./types"

interface Line {
  id: string
  title: string
  // What the title opens. A line without one only says something.
  item?: Item
  cells: ReactNode[]
}

interface LinesProps {
  label: string
  columns: string[]
  lines: Line[]
  onOpen: (item: Item) => void
}

// The title is the heading of its card where the table stands as cards.
const TITLE_CELL = "whitespace-normal @max-3xl:h-auto @max-3xl:p-0"

function Lines({ label, columns, lines, onOpen }: LinesProps) {
  return (
    <div className={STACKED_FRAME}>
      <Table aria-label={label} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            {columns.map((c) => (
              <TableHead key={c}>{c}</TableHead>
            ))}
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {lines.map(({ id, title, item, cells }) => (
            <TableRow key={id} className={STACKED_ROW}>
              {item === undefined ? (
                <TableCell colSpan={columns.length} className={`text-muted-foreground ${TITLE_CELL}`}>
                  {title}
                </TableCell>
              ) : (
                <TableCell className={TITLE_CELL}>
                  <Button variant="link" className="h-auto justify-start p-0 text-start whitespace-normal wrap-anywhere" onClick={() => onOpen(item)}>
                    {title}
                  </Button>
                </TableCell>
              )}
              {cells.map((cell, i) => (
                <TableCell key={i} data-label={columns[i + 1]} className={STACKED_CELL}>
                  {cell}
                </TableCell>
              ))}
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

function NothingOpen({ report, now, onShow }: { report: Report; now?: number; onShow: () => void }) {
  const { checkedAt, counts } = report
  const old = isOld(checkedAt, now)
  const unknown = itemsOf(report, "unknown")
  const one = unknown.length === 1
  let title = old ? `Nothing was open ${formatAgo(checkedAt, now)}` : "Nothing open"
  if (unknown.length > 0) title += `, ${checksText(unknown.length, "unknown")}`
  let text
  if (old) text = "That is too long ago to say how the host stands now."
  // A check that has findings, if only accepted ones, does not pass.
  else if (unknown.some(({ check }) => check.outcome === "finding")) text = "There may be more to find."
  else if (unknown.length > 0) text = `Nobody knows whether ${one ? "it" : "they"} would pass.`
  else {
    text = `${checksText(counts.passed, "passed")}.`
    if (counts.notApplicable > 0) text += ` ${counts.notApplicable} ${counts.notApplicable === 1 ? "does" : "do"} not apply here.`
  }
  const Icon = old ? Clock : unknown.length > 0 ? CircleHelp : CircleCheck
  return (
    <EmptyState
      icon={<Icon aria-hidden />}
      title={title}
      description={text}
      action={
        unknown.length > 0 && (
          <Button variant="outline" onClick={onShow}>
            {one ? "Show it" : "Show them"}
          </Button>
        )
      }
    />
  )
}

function OpenFindings({ report, now, onOpen, onShow }: { report: Report; now?: number; onOpen: (item: Item) => void; onShow: () => void }) {
  const lines = openRows(report).map((row): Line => {
    const { check } = row
    if (!("finding" in row)) {
      // Once all that are listed were accepted, no other of its kind stands above it.
      const title = check.findings.every(isAccepted) ? `${row.more} more: ${check.title}` : `and ${row.more} more of this kind`
      return { id: check.id, title, cells: [] }
    }
    const { finding } = row
    return {
      id: `${check.id} ${finding.object}`,
      title: finding.title,
      item: row,
      cells: [
        <div className="flex gap-1 @max-3xl:flex-wrap @max-3xl:justify-end">
          <StatusPill {...SEVERITIES[finding.severity]} />
          {finding.unconfirmed && <StatusPill status="warn" icon={CircleHelp} label="Not confirmed" />}
        </div>,
        check.group,
        formatDay(finding.firstSeen),
      ],
    }
  })
  if (lines.length === 0) return <NothingOpen report={report} now={now} onShow={onShow} />
  const unknown = itemsOf(report, "unknown")
  return (
    <div className="flex flex-col gap-3">
      {unknown.length > 0 && (
        <p className="flex items-center gap-2 text-sm">
          <CircleHelp aria-hidden className="size-4 shrink-0 text-warning-text" />
          {unmadeText(unknown)}
        </p>
      )}
      <Lines label="Open findings" columns={["Finding", "Severity", "Group", "First seen"]} lines={lines} onOpen={onOpen} />
    </div>
  )
}

const acceptedLine = ({ check, finding }: Item): Line => {
  const { until, by } = finding!.acceptance!
  return { id: `${check.id} ${finding!.object}`, title: finding!.title, item: { check, finding }, cells: [until === "" ? "No end date" : formatDay(until, true), by] }
}

const checkLine = ({ check }: Item): Line => ({ id: check.id, title: check.title, item: { check }, cells: [check.group] })

const NONE: Record<Exclude<ReportTab, "open">, string> = {
  accepted: "No accepted findings.",
  unknown: "Every check could be made.",
  passed: "No check passed.",
  "not-applicable": "Every check applies here.",
}

export interface ResultsProps {
  report: Report
  now?: number
  tab: ReportTab
  onTab: (tab: ReportTab) => void
  onOpen: (item: Item) => void
}

// Results lists the findings and checks of a report, a tab for each kind.
export function Results({ report, now, tab, onTab, onOpen }: ResultsProps) {
  const { counts } = report
  const list = useRef<HTMLDivElement>(null)
  const unknownTab = useRef<HTMLButtonElement>(null)
  // On a phone the chosen tab may lie outside the frame of the list.
  useLayoutEffect(() => {
    const frame = list.current
    const chosen = frame?.querySelector<HTMLElement>("[aria-selected=true]")
    if (frame && chosen) frame.scrollLeft = chosen.offsetLeft - (frame.clientWidth - chosen.offsetWidth) / 2
  }, [tab])

  const tabs: [ReportTab, label: string, n: number][] = [
    ["open", "Open", openCount(counts)],
    ["accepted", "Accepted", counts.accepted],
    ["unknown", "Unknown", itemsOf(report, "unknown").length],
    ["passed", "Passed", counts.passed],
    ["not-applicable", "Not applicable", counts.notApplicable],
  ]

  let content
  if (tab === "open") {
    const showUnknown = () => {
      // The button goes with the tab it stands in, and the focus would go with it.
      unknownTab.current?.focus()
      onTab("unknown")
    }
    content = <OpenFindings report={report} now={now} onOpen={onOpen} onShow={showUnknown} />
  } else {
    const items = itemsOf(report, tab)
    if (items.length === 0) content = <p className="text-sm text-muted-foreground">{NONE[tab]}</p>
    else if (tab === "accepted") content = <Lines label="Accepted findings" columns={["Finding", "Until", "By"]} lines={items.map(acceptedLine)} onOpen={onOpen} />
    else content = <Lines label="Checks" columns={["Check", "Group"]} lines={items.map(checkLine)} onOpen={onOpen} />
  }

  return (
    <Tabs value={tab} onValueChange={(v) => onTab(v as ReportTab)}>
      <TabsList ref={list} aria-label="Results" className="max-w-full justify-start overflow-x-auto">
        {tabs.map(([value, label, n]) => (
          <TabsTrigger key={value} value={value} ref={value === "unknown" ? unknownTab : undefined} {...(value === tab && { [FALLBACK_FOCUS]: "" })}>
            {`${label} (${n})`}
          </TabsTrigger>
        ))}
      </TabsList>
      <TabsContent value={tab} tabIndex={-1} className="mt-4">
        {content}
      </TabsContent>
    </Tabs>
  )
}
