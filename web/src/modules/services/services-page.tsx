import { useRef, useState } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { useLocation, useNavigationType, useSearchParams } from "react-router"
import { Cog, MoreHorizontal, ScrollText, Search, SearchX } from "lucide-react"
import { Alert, AlertDescription } from "darkraise-ui/components/alert"
import { Button } from "darkraise-ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "darkraise-ui/components/dropdown-menu"
import { Input } from "darkraise-ui/components/input"
import { Label } from "darkraise-ui/components/label"
import { Skeleton } from "darkraise-ui/components/skeleton"
import { toast } from "darkraise-ui/components/sonner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "darkraise-ui/components/table"
import { Picker } from "@/components/form-dialog"
import { readAction } from "@/api/client"
import type { Change } from "@/api/types"
import { ChangeDialog } from "@/components/change-dialog"
import { ReadState } from "@/components/section"
import { Empty } from "@/components/visual/empty"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusPill } from "@/components/visual/status-pill"
import type { Status } from "@/components/visual/status"
import { applied } from "@/lib/users"
import { FALLBACK_FOCUS, useFocusFallback, useMenuDialogFocus } from "@/lib/return-focus"
import { useCanOnHost } from "@/session/can"
import { JournalSheet } from "./journal-sheet"
import { focusableScroller, STACKED_BODY, STACKED_CELL, STACKED_FRAME, STACKED_HEAD, STACKED_ROW, STACKED_TABLE } from "@/lib/table"

// Unit is one row of services.unit.list.
export interface Unit {
  name: string
  type: string
  description: string
  load: string
  active: string
  sub: string
  enabled: string
  mainPid?: number
}

export const OWN_UNITS_REASON = "Darkpanel manages its own units"

const TYPES: [string, string][] = [
  ["service", "Services"],
  ["timer", "Timers"],
  ["socket", "Sockets"],
  ["all", "All units"],
]
const PAGE = 100

function stateOf(u: Unit): [Status, string] {
  if (u.active === "failed") return ["error", "Failed"]
  if (u.sub === "running") return ["ok", "Running"]
  if (u.sub === "exited") return ["info", "Exited"]
  if (u.active === "inactive") return ["off", "Inactive"]
  return ["info", u.sub === "" ? u.active : u.sub.charAt(0).toUpperCase() + u.sub.slice(1)]
}

// rank puts what failed first, then what runs, and what is off last.
function rank(state: string): number {
  const at = ["Failed", "Running"].indexOf(state)
  return at >= 0 ? at : state === "Inactive" ? 4 : state === "Exited" ? 3 : 2
}

const byRank = (a: string, b: string) => rank(a) - rank(b) || a.localeCompare(b)

function atBoot(enabled: string): string {
  if (enabled === "") return "No unit file"
  return enabled.charAt(0).toUpperCase() + enabled.slice(1)
}

type Op = "start" | "stop" | "restart" | "reload" | "enable" | "disable"
const OP_LABEL: Record<Op, string> = { start: "Start", stop: "Stop", restart: "Restart", reload: "Reload", enable: "Enable", disable: "Disable" }
const DONE: Record<Op, string> = { start: "started", stop: "stopped", restart: "restarted", reload: "reloaded", enable: "enabled at boot", disable: "disabled at boot" }

// never says why op can never work on u, or "". The agent refuses it too.
function never(u: Unit, op: Op): string {
  if (u.name.startsWith("darkpanel-")) return OWN_UNITS_REASON
  if (!["service", "socket", "timer"].includes(u.type)) return "Only services, sockets and timers can be changed"
  // systemd does not load a masked unit that nothing uses, so load alone does not say it.
  if (op !== "stop" && (u.load === "masked" || u.enabled.startsWith("masked"))) return "Masked on the host"
  if (op === "reload" && u.type !== "service") return "Only a service can reload"
  if (op === "enable" || op === "disable") {
    if (u.enabled === "static") return "Static: no [Install] section in its unit file"
    if (u.enabled !== "enabled" && u.enabled !== "disabled") return `At boot: ${atBoot(u.enabled)}`
  }
  return ""
}

// opsOf are the actions that fit the state of u; one that can never work on it stays,
// with its reason.
function opsOf(u: Unit, admin: boolean): Op[] {
  const on = !["failed", "inactive"].includes(u.active)
  const ops: Op[] = on ? ["stop", "restart"] : ["start"]
  if (on && u.type === "service") ops.push("reload")
  if (admin) ops.push(u.enabled === "enabled" ? "disable" : "enable")
  return ops
}

// UnitMenu is a row's menu: operators drive the unit, admins also enable and
// disable it at boot.
function UnitMenu({ unit, admin, onPick }: { unit: Unit; admin: boolean; onPick: (p: Op | "logs") => void }) {
  const ops = opsOf(unit, admin)
  const reasons = new Set(ops.map((op) => never(unit, op)))
  // One reason that holds for every action is said once.
  const all = reasons.size === 1 ? [...reasons][0] : ""
  const { trigger, pick, onCloseAutoFocus } = useMenuDialogFocus(onPick)
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} variant="ghost" size="icon" aria-label={`Actions for ${unit.name}`}>
          <MoreHorizontal aria-hidden="true" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" onCloseAutoFocus={onCloseAutoFocus}>
        <DropdownMenuItem onSelect={() => pick("logs")}>View logs</DropdownMenuItem>
        <DropdownMenuSeparator />
        {all !== "" ? (
          <DropdownMenuItem disabled>{all}</DropdownMenuItem>
        ) : (
          ops.map((op) => {
            const reason = never(unit, op)
            return (
              <DropdownMenuItem key={op} disabled={reason !== ""} onSelect={() => pick(op)}>
                <span className="flex flex-col">
                  {OP_LABEL[op]}
                  {reason !== "" && <span className="text-xs text-muted-foreground">{reason}</span>}
                </span>
              </DropdownMenuItem>
            )
          })
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function Loading() {
  return (
    <div className="flex flex-col gap-2" role="status" aria-label="Loading the services">
      <Skeleton className="h-8 w-full" />
      <Skeleton className="h-8 w-full" />
      <Skeleton className="h-8 w-2/3" />
    </div>
  )
}

function UnitsTable({ units, operate, admin, onPick }: { units: Unit[]; operate: boolean; admin: boolean; onPick: (u: Unit, p: Op | "logs") => void }) {
  return (
    <div className={STACKED_FRAME}>
      <Table ref={focusableScroller("Units table")} className={STACKED_TABLE}>
        <TableHeader className={STACKED_HEAD}>
          <TableRow>
            <TableHead>Unit</TableHead>
            <TableHead>Description</TableHead>
            <TableHead>State</TableHead>
            <TableHead>At boot</TableHead>
            {operate && (
              <TableHead>
                <span className="sr-only">Actions</span>
              </TableHead>
            )}
          </TableRow>
        </TableHeader>
        <TableBody className={STACKED_BODY}>
          {units.map((u) => {
            const [status, label] = stateOf(u)
            return (
              <TableRow key={u.name} className={STACKED_ROW}>
                <TableCell data-label="Unit" className={`max-w-[16rem] font-mono text-xs sm:max-w-[24rem] ${STACKED_CELL}`}>
                  <span className="block truncate @max-3xl:whitespace-normal" title={u.name}>
                    {u.name}
                  </span>
                </TableCell>
                <TableCell data-label="Description" className={`max-w-[20rem] ${STACKED_CELL}`}>
                  <span className="block truncate @max-3xl:whitespace-normal" title={u.description}>
                    {u.description}
                  </span>
                </TableCell>
                <TableCell data-label="State" className={STACKED_CELL}>
                  <StatusPill status={status} label={label} />
                </TableCell>
                <TableCell data-label="At boot" className={STACKED_CELL}>
                  {atBoot(u.enabled)}
                </TableCell>
                {operate && (
                  <TableCell data-label="Actions" className={STACKED_CELL}>
                    <UnitMenu unit={u} admin={admin} onPick={(p) => onPick(u, p)} />
                  </TableCell>
                )}
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
    </div>
  )
}

// ServicesPage lists the host's units with their state and drives them (UI-1,
// UX-2); their logs open beside it (UI-2). The address keeps the filters.
export function ServicesPage({ hostId }: { hostId: string }) {
  const operate = useCanOnHost("operate")
  const admin = useCanOnHost("admin")
  const client = useQueryClient()
  const key = ["resource", hostId, "services.unit.list"]
  const units = useQuery({ queryKey: key, queryFn: () => readAction<{ units: Unit[] }>("services.unit.list", 1, {}, hostId) })
  const [params, setParams] = useSearchParams()
  // The router takes a new address in a transition, which would drop letters of a field that
  // waits for it.
  const asked = params.get("q") ?? ""
  const [search, setSearch] = useState(asked)
  const type = params.get("type") ?? "service"
  const state = params.get("state") ?? "all"
  const [limit, setLimit] = useState(PAGE)
  // The page itself replaces the address. One that came by a link or by Back counts.
  const came = useNavigationType()
  const { key: place } = useLocation()
  const [seen, setSeen] = useState(place)
  if (place !== seen) {
    setSeen(place)
    if (came !== "REPLACE") {
      setSearch(asked)
      setLimit(PAGE)
    }
  }
  const [change, setChange] = useState<{ unit: Unit; op: Op } | null>(null)
  // The unit whose logs are open; "" is the journal of the host.
  const [logs, setLogs] = useState<string | null>(null)
  const count = useRef<HTMLSpanElement>(null)

  useFocusFallback(change !== null || logs !== null)

  function filter(next: { q?: string; type?: string; state?: string }) {
    const { q, type: t, state: st } = { q: search, type, state, ...next }
    const kept = { ...(q !== "" && { q }), ...(t !== "service" && { type: t }), ...(st !== "all" && { state: st }) }
    setSearch(q)
    setParams(kept, { replace: true })
    setLimit(PAGE)
  }

  const list = units.data?.units ?? []
  const failed = list.filter((u) => stateOf(u)[1] === "Failed")
  const ofType = list.filter((u) => type === "all" || u.type === type)
  const states = [...new Set([...ofType.map((u) => stateOf(u)[1]), ...(state === "all" ? [] : [state])])].sort(byRank)
  const needle = search.trim().toLowerCase()
  const matches = (u: Unit) => needle === "" || u.name.toLowerCase().includes(needle) || u.description.toLowerCase().includes(needle)
  const found = ofType.filter((u) => (state === "all" || stateOf(u)[1] === state) && matches(u)).sort((a, b) => byRank(stateOf(a)[1], stateOf(b)[1]) || a.name.localeCompare(b.name))

  let body
  if (units.isPending) body = <Loading />
  else if (units.isError) body = <ReadState what="the services" read={units} />
  else {
    const shown = found.slice(0, limit)
    const elsewhere = type !== "all" && list.some(matches)
    // Those that the choice of a type leaves out still have to be seen.
    const hidden = failed.length - failed.filter((u) => ofType.includes(u)).length
    body = (
      <>
        {hidden > 0 && (
          <Alert variant="warning" role="status">
            <AlertDescription className="flex flex-wrap items-center gap-2">
              {`${hidden} failed ${hidden === 1 ? "unit is" : "units are"} of another type.`}
              <Button size="sm" variant="outline" onClick={() => filter({ q: "", type: "all", state: "Failed" })}>
                Show failed units
              </Button>
            </AlertDescription>
          </Alert>
        )}
        {found.length === 0 ? (
          <Empty
            icon={SearchX}
            title={needle === "" ? "No units in this state" : `No units match '${search.trim()}'`}
            action={
              elsewhere && needle !== "" ? (
                <Button variant="outline" onClick={() => filter({ type: "all", state: "all" })}>
                  Search all units
                </Button>
              ) : (
                <Button variant="outline" onClick={() => filter({ q: "", type: "service", state: "all" })}>
                  Clear filter
                </Button>
              )
            }
          />
        ) : (
          <div className="flex flex-col gap-3">
            <UnitsTable units={shown} operate={operate} admin={admin} onPick={(u, p) => (p === "logs" ? setLogs(u.name) : setChange({ unit: u, op: p }))} />
            <div className="flex flex-wrap items-center gap-2">
              <span ref={count} tabIndex={-1} className="text-sm text-muted-foreground tabular-nums outline-none">{`Showing ${shown.length} of ${found.length}`}</span>
              {shown.length < found.length && (
                <Button
                  size="sm"
                  variant="outline"
                  onClick={() => {
                    // The button goes with the last page, and the focus would go with it.
                    if (limit + PAGE >= found.length) count.current?.focus()
                    setLimit(limit + PAGE)
                  }}
                >
                  Show more
                </Button>
              )}
            </div>
          </div>
        )}
      </>
    )
  }

  return (
    <div className="flex flex-col gap-6">
      <SectionHeader
        icon={Cog}
        title="Services"
        status={units.data === undefined ? undefined : failed.length > 0 ? { status: "error", label: `${failed.length} failed` } : { status: "ok", label: "None failed" }}
        actions={
          <Button variant="outline" {...{ [FALLBACK_FOCUS]: "" }} onClick={() => setLogs("")}>
            <ScrollText aria-hidden="true" />
            Journal
          </Button>
        }
      />
      <div className="flex flex-wrap items-end gap-3">
        <div className="flex w-full flex-col gap-2 sm:w-72">
          <Label htmlFor="services-search">Search units</Label>
          <Input id="services-search" value={search} placeholder="Name or description" prefix={<Search aria-hidden="true" />} onChange={(e) => filter({ q: e.target.value })} />
        </div>
        <div className="min-w-0 flex-1 sm:w-40 sm:flex-none">
          <Picker id="services-type" label="Type" value={type} options={TYPES} onChange={(v) => filter({ type: v, state: "all" })} />
        </div>
        <div className="min-w-0 flex-1 sm:w-40 sm:flex-none">
          <Picker id="services-state" label="State" value={state} options={[["all", "All states"], ...states.map((s): [string, string] => [s, s])]} onChange={(v) => filter({ state: v })} />
        </div>
        {units.data !== undefined && <p className="basis-full text-sm text-muted-foreground tabular-nums sm:basis-auto sm:pb-1.5">{`${found.length} of ${list.length} units`}</p>}
      </div>
      {body}
      {logs !== null && (
        <JournalSheet
          hostId={hostId}
          title={logs === "" ? "Journal" : `Logs of ${logs}`}
          description={logs === "" ? "What the host's services write." : "What the unit wrote."}
          unit={logs === "" ? undefined : logs}
          onClose={() => setLogs(null)}
        />
      )}
      {change !== null && (
        <ChangeDialog
          open
          onOpenChange={(open) => (open ? undefined : setChange(null))}
          title={`${OP_LABEL[change.op]} ${change.unit.name}`}
          target={{ name: `services.unit.${change.op}`, version: 1, hostId, module: "services" }}
          input={{ unit: change.unit.name }}
          refusal={(f) =>
            f.code === "services.unit_failed" && (
              <Alert variant="destructive" role="alert">
                <AlertDescription className="flex flex-col items-start gap-2">
                  <span className="wrap-anywhere">{f.message}</span>
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={() => {
                      setLogs(change.unit.name)
                      setChange(null)
                    }}
                  >
                    View logs
                  </Button>
                </AlertDescription>
              </Alert>
            )
          }
          onApplied={(c: Change) => {
            void client.invalidateQueries({ queryKey: key })
            if (applied(c)) toast.success(`${change.unit.name} ${DONE[change.op]}`)
          }}
        />
      )}
    </div>
  )
}
