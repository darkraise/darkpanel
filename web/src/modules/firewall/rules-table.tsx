import { useRef, useState } from "react"
import { Badge } from "darkraise-ui/components/badge"
import { Button } from "darkraise-ui/components/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "darkraise-ui/components/dialog"
import { EmptyState } from "darkraise-ui/components/empty-state"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { FirewallChange } from "./firewall-change"
import { ArrowDownLeft, ArrowLeftRight, ArrowUpRight, Ban, Check, Gauge as Limit, X } from "lucide-react"
import type { ContainerRule, Rule } from "./types"
import { STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE, STACKED_WIDE_CELL, WRAPPED } from "@/lib/table"
import { Can } from "@/session/can"

const ACTION_ICON = { allow: Check, deny: X, reject: Ban, limit: Limit } as const
const ACTION_CLASS = { allow: "text-success-text", deny: "text-destructive-text", reject: "text-destructive-text", limit: "text-warning-text" } as const

// The cell text stays the value; the icon is its picture.
function ActionCell({ action }: { action: Rule["action"] }) {
  const Icon = ACTION_ICON[action as keyof typeof ACTION_ICON] ?? Check
  return (
    <span className="inline-flex items-center gap-1.5">
      <Icon aria-hidden className={`size-4 ${ACTION_CLASS[action as keyof typeof ACTION_CLASS] ?? ""}`} />
      {action}
    </span>
  )
}

function DirectionCell({ direction }: { direction: Rule["direction"] }) {
  const Icon = direction === "out" ? ArrowUpRight : direction === "route" ? ArrowLeftRight : ArrowDownLeft
  return (
    <span className="inline-flex items-center gap-1.5">
      <Icon aria-hidden className="text-muted-foreground size-4" />
      {direction}
    </span>
  )
}

// endpoint is a rule's source or destination with its port, as UFW shows it.
function endpoint(addr: string, port: string | undefined): string {
  return port === undefined || port === "" ? addr : `${addr} port ${port}`
}

function iface(r: Rule): string {
  const parts: string[] = []
  if (r.inIface) parts.push(`in on ${r.inIface}`)
  if (r.outIface) parts.push(`out on ${r.outIface}`)
  return parts.join(", ")
}

// ruleSummary is one line naming what a rule does, for titles and labels.
function ruleSummary(r: Rule): string {
  return [r.action, r.direction, r.proto, "from", endpoint(r.from, r.fromPort), "to", endpoint(r.to, r.toPort), iface(r)]
    .filter((p) => p !== "")
    .join(" ")
}

function OriginBadge({ rule }: { rule: Rule }) {
  if (rule.raw !== undefined && rule.raw !== "") return <Badge variant="outline" size="sm">read-only</Badge>
  if (rule.origin === "manual") return <Badge variant="secondary" size="sm">manual</Badge>
  return <Badge size="sm">darkpanel</Badge>
}

// ManualConsent asks before a manual rule is changed: Darkpanel did not
// make it, and the action refuses it unless the input says manual: true.
function ManualConsent({ rule, onCancel, onConfirm }: { rule: Rule | null; onCancel: () => void; onConfirm: () => void }) {
  return (
    <Dialog open={rule !== null} onOpenChange={(open) => !open && onCancel()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete a manual rule?</DialogTitle>
          <DialogDescription>
            {`Darkpanel did not make the rule "${rule === null ? "" : ruleSummary(rule)}"; someone added it by hand. Deleting it may cut access that rule exists for.`}
          </DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button variant="outline" onClick={onCancel}>
            Cancel
          </Button>
          <Button variant="destructive" onClick={onConfirm}>
            Delete it anyway
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// containerRuleOf is the container rule that a rule stands for, whose comment is
// "ctr <id>". Somebody can type the same comment on a manual rule.
function containerRuleOf(rule: Rule, containers: ContainerRule[]): ContainerRule | undefined {
  return rule.origin === "manual" ? undefined : containers.find((c) => rule.comment === `ctr ${c.id}`)
}

function commentText(rule: Rule, containers: ContainerRule[]): string {
  const row = containerRuleOf(rule, containers)
  return row === undefined ? (rule.comment ?? "") : `container ${row.binding.selector}`
}

// removalTitle names a container rule by what it does. One of them can stand behind
// several rules of the table, and all of these go with it.
function removalTitle({ kind, from, binding: b }: ContainerRule): string {
  const addr = b.hostAddr === undefined ? "" : `${b.hostAddr.includes(":") ? `[${b.hostAddr}]` : b.hostAddr}:`
  return `Remove container rule: ${kind} ${from ?? "any source"} to ${b.selector} on ${addr}${b.hostPort}/${b.proto}`
}

// Held keeps a long address or name from pushing the last columns out of the frame.
function Held({ children }: { children: string }) {
  return <div className={`max-w-[max(12cqi,7rem)] ${WRAPPED}`}>{children}</div>
}

// RulesTable lists UFW's rules in file order with who made each. A rule
// the model cannot express is shown read-only with its raw tuple; every
// other rule can be deleted through the change dialog. For a rule that stands for a
// container rule that one goes, because the rule alone would be drawn again.
export function RulesTable({ hostId, rules, containers = [] }: { hostId: string; rules: Rule[]; containers?: ContainerRule[] }) {
  const [asking, setAsking] = useState<Rule | null>(null)
  const [deleting, setDeleting] = useState<{ rule: Rule; manual: boolean; container?: ContainerRule } | null>(null)
  const region = useRef<HTMLElement>(null)

  function startDelete(rule: Rule) {
    if (rule.origin === "manual") setAsking(rule)
    else setDeleting({ rule, manual: false, container: containerRuleOf(rule, containers) })
  }

  const container = deleting?.container
  const input = deleting === null ? null : deleting.manual ? { id: deleting.rule.id, manual: true } : { id: container?.id ?? deleting.rule.id }
  return (
    <section aria-label="Rules" tabIndex={-1} ref={region}>
      {rules.length === 0 ? (
        <EmptyState title="No rules" description="UFW has no rules on this host." />
      ) : (
      <div className={STACKED_FRAME}>
      <Table aria-label="Firewall rules" className={`[--density-container-p:0.5rem] ${STACKED_TABLE}`}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>#</TableHead>
            <TableHead>Action</TableHead>
            <TableHead>Direction</TableHead>
            <TableHead>Protocol</TableHead>
            <TableHead>From</TableHead>
            <TableHead>To</TableHead>
            <TableHead>Interface</TableHead>
            <TableHead>Family</TableHead>
            <TableHead>Log</TableHead>
            <TableHead>Comment</TableHead>
            <TableHead>Origin</TableHead>
            <TableHead>
              <span className="sr-only">Actions</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {rules.map((r, i) => {
            const readOnly = r.raw !== undefined && r.raw !== ""
            return (
              <TableRow key={r.id ?? `row-${i}`} className={STACKED_ROW}>
                <TableCell data-label="#" className={STACKED_CELL}>{i + 1}</TableCell>
                {readOnly ? (
                  <TableCell colSpan={9} data-label="Rule" className={STACKED_WIDE_CELL}>
                    <code className="font-mono text-xs whitespace-normal wrap-anywhere">{r.raw}</code>
                  </TableCell>
                ) : (
                  <>
                    <TableCell data-label="Action" className={`font-medium ${STACKED_CELL}`}>
                      <ActionCell action={r.action} />
                    </TableCell>
                    <TableCell data-label="Direction" className={STACKED_CELL}>
                      <DirectionCell direction={r.direction} />
                    </TableCell>
                    <TableCell data-label="Protocol" className={STACKED_CELL}>{r.proto}</TableCell>
                    <TableCell data-label="From" className={`font-mono text-xs ${STACKED_CELL}`}><Held>{endpoint(r.from, r.fromPort)}</Held></TableCell>
                    <TableCell data-label="To" className={`font-mono text-xs ${STACKED_CELL}`}><Held>{endpoint(r.to, r.toPort)}</Held></TableCell>
                    <TableCell data-label="Interface" className={`font-mono text-xs ${STACKED_CELL} ${iface(r) === "" ? "@max-3xl:hidden" : ""}`}><Held>{iface(r)}</Held></TableCell>
                    <TableCell data-label="Family" className={STACKED_CELL}>{r.family}</TableCell>
                    <TableCell data-label="Log" className={STACKED_CELL}>{r.log ?? "off"}</TableCell>
                    <TableCell title={r.comment} data-label="Comment" className={STACKED_CELL}><Held>{commentText(r, containers)}</Held></TableCell>
                  </>
                )}
                <TableCell data-label="Origin" className={STACKED_CELL}>
                  <OriginBadge rule={r} />
                </TableCell>
                <TableCell className={STACKED_CELL}>
                  <Can need="operate">{!readOnly && r.id !== undefined && (
                    <Button variant="outline" size="sm" aria-label={`Delete rule ${i + 1}`} onClick={() => startDelete(r)}>
                      Delete
                    </Button>
                  )}</Can>
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
      </div>
      )}
      <ManualConsent
        rule={asking}
        onCancel={() => setAsking(null)}
        onConfirm={() => {
          if (asking !== null) setDeleting({ rule: asking, manual: true })
          setAsking(null)
        }}
      />
      <FirewallChange
        hostId={hostId}
        action={container === undefined ? "firewall.rule.delete" : "firewall.container.remove"}
        title={deleting === null ? "Delete a rule" : container === undefined ? `Delete rule: ${ruleSummary(deleting.rule)}` : removalTitle(container)}
        input={input}
        onClose={() => setDeleting(null)}
        fallbackFocus={region}
      />
    </section>
  )
}
